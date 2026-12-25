package engine

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/media"
	"github.com/fabsau/sweeparr/internal/preview/mpg"
)

// resolvePreviewPaths translates a Plex part path into a validated local file
// path and an MPG path inside pp.MediaRoot. Rejects cloud-only missing files,
// non-regular files, path traversal, and symlinks escaping the media root.
func resolvePreviewPaths(partPath string, cfg config.ScannerConfig, pp *config.PreviewProviderConfig) (localPath string, mpgPath string, info os.FileInfo, err error) {
	if strings.TrimSpace(partPath) == "" {
		return "", "", nil, errors.New("media part path is empty")
	}
	localPath = translatePath(partPath, cfg.PathMappings)
	rootPath, _ := mediaCheckRoot(localPath, cfg.PathMappings)
	if rootPath == "" {
		return "", "", nil, errors.New("media path is outside configured local path mappings")
	}
	realRoot, err := filepath.EvalSymlinks(rootPath)
	if err != nil {
		return "", "", nil, fmt.Errorf("local media root unavailable: %w", err)
	}
	realLocal, err := filepath.EvalSymlinks(localPath)
	if err != nil {
		return "", "", nil, fmt.Errorf("local media file unavailable (cloud-only or missing): %w", err)
	}
	rel, err := filepath.Rel(realRoot, realLocal)
	if err != nil || rel == "." || !filepath.IsLocal(rel) {
		return "", "", nil, errors.New("media file resolves outside configured local media root")
	}
	info, err = os.Stat(realLocal)
	if err != nil || !info.Mode().IsRegular() {
		return "", "", nil, errors.New("media file must be a regular local file")
	}

	if len(pp.PathMappings) > 0 {
		mpgPath = translatePath(localPath, pp.PathMappings)
	} else {
		mpgPath = localPath
	}
	mpgRoot := filepath.Clean(pp.MediaRoot)
	mpgClean := filepath.Clean(mpgPath)
	mpgRel, err := filepath.Rel(mpgRoot, mpgClean)
	if err != nil || mpgRel == "." || !filepath.IsLocal(mpgRel) {
		return "", "", nil, errors.New("translated preview path escapes configured media_root")
	}
	// If the local and MPG roots coincide, ensure the resolved symlink path also stays inside mpgRoot.
	if filepath.Clean(rootPath) == mpgRoot {
		if realRel, rErr := filepath.Rel(realRoot, realLocal); rErr != nil || realRel == "." || !filepath.IsLocal(realRel) {
			return "", "", nil, errors.New("symlink target escapes configured media_root")
		}
		mpgClean = filepath.Join(mpgRoot, mpgRel)
	}
	return realLocal, mpgClean, info, nil
}

func (w *ServerWorker) previewPartForItem(current *db.MediaItem, cfg config.ScannerConfig, jobs []db.UploadJob) (db.MediaFilePart, bool) {
	if len(jobs) == 1 {
		if p, ok := matchPart(current, cfg, jobs[0]); ok {
			return p, true
		}
	}
	if len(current.FileParts) == 1 {
		return current.FileParts[0], true
	}
	for _, p := range current.FileParts {
		if missing, ok := current.VersionMissing[p.Key]; ok && slices.Contains(missing, "previews") {
			return p, true
		}
	}
	return db.MediaFilePart{}, false
}

// checkExternalPreviewBusy returns an error if MPG cannot be polled (fail closed)
// or a busy detail if an active MPG job already exists.
func (w *ServerWorker) checkExternalPreviewBusy(ctx context.Context, cfg config.ScannerConfig) (string, error) {
	pp := cfg.PreviewProvider
	client := w.mpgClientFor(pp)
	if client == nil {
		return "", nil
	}
	jobs, err := client.ActiveJobs(ctx)
	if err != nil {
		return "", fmt.Errorf("preview provider unavailable: %w", err)
	}
	for _, j := range jobs {
		st := j.NormalizedStatus()
		switch st {
		case "completed", "completed_with_warnings", "complete", "done", "succeeded", "failed", "cancelled", "canceled":
			continue
		default:
			// Block on all known active states AND any ambiguous/unknown active status (e.g. initializing).
			return fmt.Sprintf("MPG job %s (%s)", j.ID, st), nil
		}
	}
	return "", nil
}

func (w *ServerWorker) dispatchMPGJob(ctx context.Context, item, current *db.MediaItem, cfg config.ScannerConfig, jobs []db.UploadJob, res db.AnalysisReservation, p db.AnalysisProgress, seasonDecision seasonIntroDecision, started time.Time, added []string) {
	capName := res.Capability
	pp := cfg.PreviewProvider
	client := w.mpgClientFor(pp)
	if client == nil {
		_ = w.db.ReleaseAnalysisReservation(w.rec.ID, res.OperationID)
		w.deferWithoutAttempt(item, current, "Waiting: preview provider disabled in demo mode", 30, added, started)
		return
	}
	part, ok := w.previewPartForItem(current, cfg, jobs)
	if !ok {
		_ = w.db.ReleaseAnalysisReservation(w.rec.ID, res.OperationID)
		w.recordMPGError(item, current, capName, p, "no unambiguous local media part for "+capName+" generation", started, added)
		return
	}
	localPath, mpgPath, info, err := resolvePreviewPaths(part.Path, cfg, pp)
	if err != nil {
		_ = w.db.ReleaseAnalysisReservation(w.rec.ID, res.OperationID)
		if errors.Is(err, os.ErrNotExist) {
			w.recordMPGCloudOnlyUnavailable(item, current, cfg, capName, part.Key, p, err.Error(), started, added)
			return
		}
		w.recordMPGError(item, current, capName, p, err.Error(), started, added)
		return
	}
	id := uploadIdentity(info)
	if len(jobs) == 1 && jobs[0].Identity != "" && id != jobs[0].Identity {
		_ = w.db.ReleaseAnalysisReservation(w.rec.ID, res.OperationID)
		w.recordMPGError(item, current, capName, p, "local file identity changed before submission", started, added)
		return
	}

	// For season-scoped intro marker detection, gather all validated local paths
	// in the season so MPG can cross-compare episodes within the season.
	markerPaths := []string{mpgPath}
	if capName == "intro" && current.SeasonKey != "" {
		if members, mErr := w.db.SeasonMembers(w.rec.ID, current.Library, current.SeasonKey); mErr == nil {
			seenPath := map[string]bool{mpgPath: true}
			for _, m := range members {
				if len(m.FileParts) == 0 {
					continue
				}
				if _, mp, _, pErr := resolvePreviewPaths(m.FileParts[0].Path, cfg, pp); pErr == nil && !seenPath[mp] {
					seenPath[mp] = true
					markerPaths = append(markerPaths, mp)
				}
			}
		}
	}

	now := time.Now()
	res.Provider = config.PreviewProviderMPG
	res.PartKey = part.Key
	res.FilePath = localPath
	res.FileIdentity = id
	res.Detail = "Submitting " + capName + " job to Media Preview Generator"
	res.SubmittedAt = now.Unix()
	res.StartDeadlineAt = now.Unix() + int64(w.startDeadline/time.Second)
	res.CompleteDeadlineAt = now.Unix() + int64(cfg.MaxItemScanMinutes*60)
	if err := w.db.UpdateAnalysisReservation(res); err != nil {
		_ = w.db.ReleaseAnalysisReservation(w.rec.ID, res.OperationID)
		w.recordScanFailure(item, cfg, "error:cannot update MPG reservation", added, current.Missing, started)
		return
	}

	a := p.Caps[capName]
	a.Attempts = res.Attempt
	a.Requested = now.Unix()
	a.Error = ""
	if p.Caps == nil {
		p.Caps = map[string]db.CapabilityAttempt{}
	}
	p.Caps[capName] = a
	if err := w.db.SaveAnalysisProgress(w.rec.ID, item.Key, p); err != nil {
		_ = w.db.ReleaseAnalysisReservation(w.rec.ID, res.OperationID)
		w.recordScanFailure(item, cfg, "error:cannot save MPG progress", added, current.Missing, started)
		return
	}
	if capName == "intro" && current.SeasonKey != "" && seasonDecision.batch != nil {
		b := *seasonDecision.batch
		b.ActiveOperationID = res.OperationID
		b.Attempts++
		b.LastRequestedAt = now.Unix()
		b.LastError = ""
		if err := w.db.UpsertSeasonBatch(b); err != nil {
			_ = w.db.ReleaseAnalysisReservation(w.rec.ID, res.OperationID)
			w.recordScanFailure(item, cfg, "error:cannot save season batch checkpoint", added, current.Missing, started)
			return
		}
	}

	reqCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	var job mpg.Job
	var submitErr error
	switch capName {
	case "previews":
		job, submitErr = client.SubmitManualJob(reqCtx, mpgPath, pp.ServerID)
	case "intro", "credits":
		job, submitErr = client.SubmitMarkerJob(reqCtx, markerPaths, pp.ServerID)
	case "loudness":
		job, submitErr = client.SubmitLoudnessJob(reqCtx, []string{mpgPath}, pp.ServerID)
	default:
		cancel()
		_ = w.db.ReleaseAnalysisReservation(w.rec.ID, res.OperationID)
		w.recordMPGError(item, current, capName, p, "capability "+capName+" is not supported by Media Preview Generator", started, added)
		return
	}
	cancel()
	if submitErr != nil {
		safeErr := config.RedactSecret(submitErr.Error(), pp.Token)
		var httpErr *mpg.HTTPStatusError
		definiteClientReject := errors.As(submitErr, &httpErr) && httpErr.StatusCode >= 400 && httpErr.StatusCode < 500 && httpErr.StatusCode != http.StatusRequestTimeout && httpErr.StatusCode != http.StatusTooManyRequests
		if !definiteClientReject {
			// Ambiguous timeout, 408/429/5xx, EOF, connection reset, or truncated 2xx
			// response after POST: the job may already be running on MPG. Keep slot
			// held and reconcile by path; never submit a duplicate job.
			res.Lifecycle = "submitted"
			res.Detail = "MPG submission outcome uncertain (" + safeErr + "); reconciling by path"
			_ = w.db.UpdateAnalysisReservation(res)
			a.Error = safeErr
			p.Caps[capName] = a
			_ = w.db.SaveAnalysisProgress(w.rec.ID, item.Key, p)
			_ = w.db.MarkItemResult(w.rec.ID, item.Key, "retry", max(1, item.Attempts), now.Unix()+30, res.Detail, current.Missing)
			w.db.AddEvent(w.rec.ID, "warning", "scan", item.Title+" — "+res.Detail)
			w.bumpVersion(true)
			return
		}
		// Definite failure or offline: never fall back to native Plex endpoints.
		_ = w.db.ReleaseAnalysisReservation(w.rec.ID, res.OperationID)
		if capName == "intro" && current.SeasonKey != "" && seasonDecision.batch != nil {
			b := *seasonDecision.batch
			b.ActiveOperationID = ""
			b.LastError = safeErr
			_ = w.db.UpsertSeasonBatch(b)
		}
		w.recordMPGError(item, current, capName, p, "MPG unavailable: "+safeErr, started, added)
		return
	}

	res.ExternalJobID = job.ID
	if job.ID != "" {
		res.ExternalJobChain = []string{job.ID}
	}
	res.Lifecycle = "submitted"
	res.Detail = fmt.Sprintf("MPG %s job %s submitted, awaiting completion", capName, job.ID)
	_ = w.db.UpdateAnalysisReservation(res)
	w.db.AddEvent(w.rec.ID, "info", "scan", item.Title+" — "+res.Detail)
	_ = w.db.MarkItemResult(w.rec.ID, item.Key, "pending", max(1, item.Attempts), now.Unix()+30, res.Detail, current.Missing)
	w.db.AddScanHistory(db.HistoryRow{ServerID: w.rec.ID, ItemKey: item.Key, Title: item.Title, Library: item.Library, Kind: item.Kind, Status: "waiting", Detail: res.Detail, AddedCaps: added, MissingCaps: current.Missing, Bytes: current.Bytes, QueuedBy: item.QueuedBy, QueuedReason: item.QueuedReason, DurationMs: time.Since(started).Milliseconds(), FinishedAt: time.Now().Unix()})
	w.bumpVersion(true)
}

func (w *ServerWorker) recordMPGError(item, current *db.MediaItem, capName string, p db.AnalysisProgress, msg string, started time.Time, added []string) {
	now := time.Now().Unix()
	if p.Caps == nil {
		p.Caps = map[string]db.CapabilityAttempt{}
	}
	a := p.Caps[capName]
	a.Error = msg
	p.Caps[capName] = a
	_ = w.db.SaveAnalysisProgress(w.rec.ID, item.Key, p)
	_ = w.db.MarkItemResult(w.rec.ID, item.Key, "retry", max(1, item.Attempts), now+60, capName+": "+msg, current.Missing)
	w.db.AddEvent(w.rec.ID, "warning", "scan", item.Title+" — "+capName+": "+msg)
	w.db.AddScanHistory(db.HistoryRow{ServerID: w.rec.ID, ItemKey: item.Key, Title: item.Title, Library: item.Library, Kind: item.Kind, Status: "retry", Detail: capName + ": " + msg, AddedCaps: added, MissingCaps: current.Missing, Bytes: current.Bytes, QueuedBy: item.QueuedBy, QueuedReason: item.QueuedReason, DurationMs: time.Since(started).Milliseconds(), FinishedAt: now})
	w.bumpVersion(true)
}

func (w *ServerWorker) reconcileMPGReservation(ctx context.Context, cfg config.ScannerConfig, res *db.AnalysisReservation) {
	pp := cfg.PreviewProvider
	client := w.mpgClientFor(pp)
	if client == nil {
		w.finishMPGError(res, "preview provider disabled or unavailable in demo mode", "failed")
		return
	}
	now := time.Now().Unix()

	// Reconcile lost-response submissions by looking up the exact server,
	// capability kind, submission time window, file path, and file version.
	if res.ExternalJobID == "" {
		if res.FilePath != "" && res.FileIdentity != "" {
			info, statErr := os.Stat(res.FilePath)
			if statErr != nil || !info.Mode().IsRegular() || uploadIdentity(info) != res.FileIdentity {
				w.finishMPGError(res, "file identity changed during "+res.Capability+" reconciliation", "retry")
				return
			}
		}
		mpgPath := res.FilePath
		if len(pp.PathMappings) > 0 {
			mpgPath = translatePath(res.FilePath, pp.PathMappings)
		}
		windowStart := res.SubmittedAt
		if windowStart == 0 {
			windowStart = res.ReservedAt
		}
		var notBefore time.Time
		if windowStart > 0 {
			notBefore = time.Unix(windowStart-60, 0).UTC()
		}
		findCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		matches, err := client.FindMatchingJobs(findCtx, mpg.JobMatchFilter{
			FilePath:   mpgPath,
			ServerID:   pp.ServerID,
			Capability: res.Capability,
			NotBefore:  notBefore,
		})
		cancel()
		if err != nil {
			if res.CompleteDeadlineAt > 0 && now >= res.CompleteDeadlineAt {
				res.Lifecycle = "unresolved"
				res.Detail = "MPG reconciliation unavailable past completion deadline: " + config.RedactSecret(err.Error(), pp.Token)
			} else {
				res.Detail = "MPG reconciliation unavailable: " + config.RedactSecret(err.Error(), pp.Token)
			}
			_ = w.db.UpdateAnalysisReservation(*res)
			return
		}
		// Collapse retry-chain siblings so a parent + child retry count as one logical job.
		unique := collapseRetryChainMatches(matches)
		if len(unique) == 1 {
			j := unique[0]
			res.ExternalJobID = j.ID
			res.ExternalJobChain = append(res.ExternalJobChain, j.ID)
			res.Detail = fmt.Sprintf("Attached to existing MPG job %s", j.ID)
			_ = w.db.UpdateAnalysisReservation(*res)
		} else if len(unique) > 1 {
			// Ambiguous match must remain unresolved rather than guessing.
			if now < res.StartDeadlineAt {
				res.Detail = fmt.Sprintf("Ambiguous MPG job match (%d candidates); awaiting resolution", len(unique))
				_ = w.db.UpdateAnalysisReservation(*res)
				return
			}
			w.finishMPGError(res, fmt.Sprintf("uncertain: ambiguous MPG job match (%d candidates)", len(unique)), "retry")
			return
		} else {
			if now < res.StartDeadlineAt {
				res.Detail = "Awaiting MPG job appearance after uncertain submission"
				_ = w.db.UpdateAnalysisReservation(*res)
				return
			}
			w.finishMPGError(res, "uncertain: MPG submission not found after deadline", "retry")
			return
		}
	}

	// Follow retry chains (bounded to avoid cycles).
	var job mpg.Job
	var err error
	for hops := 0; hops < 16; hops++ {
		getCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		job, err = client.GetJob(getCtx, res.ExternalJobID)
		cancel()
		if err != nil {
			w.recordReservationPollErr(res.OperationID)
			if res.CompleteDeadlineAt > 0 && now >= res.CompleteDeadlineAt {
				res.Lifecycle = "unresolved"
				res.Detail = "MPG job overdue past completion deadline (poll unavailable): " + config.RedactSecret(err.Error(), pp.Token)
			} else {
				res.Detail = "MPG job poll unavailable: " + config.RedactSecret(err.Error(), pp.Token)
			}
			_ = w.db.UpdateAnalysisReservation(*res)
			return
		}
		w.clearReservationPollErr(res.OperationID)
		nextID := job.NextJobID()
		if nextID == "" && (job.NormalizedStatus() == "failed" || job.NormalizedStatus() == "waiting_retry") {
			attCtx, attCancel := context.WithTimeout(ctx, 10*time.Second)
			attempts, attErr := client.GetJobAttempts(attCtx, res.ExternalJobID)
			attCancel()
			if attErr == nil && len(attempts) > 0 {
				latest := attempts[len(attempts)-1]
				if latest.ID != "" && latest.ID != res.ExternalJobID {
					nextID = latest.ID
				}
			}
		}
		if nextID == "" || nextID == res.ExternalJobID || slices.Contains(res.ExternalJobChain, nextID) {
			break
		}
		res.ExternalJobID = nextID
		res.ExternalJobChain = append(res.ExternalJobChain, nextID)
		_ = w.db.UpdateAnalysisReservation(*res)
	}

	switch job.NormalizedStatus() {
	case "paused":
		res.Lifecycle = "paused"
		if job.PausedBySchedule {
			res.Detail = fmt.Sprintf("MPG job %s paused by schedule", res.ExternalJobID)
		} else {
			res.Detail = fmt.Sprintf("MPG job %s paused", res.ExternalJobID)
		}
		if res.CompleteDeadlineAt > 0 && now >= res.CompleteDeadlineAt {
			res.Detail += " — overdue past completion deadline"
		}
		_ = w.db.UpdateAnalysisReservation(*res)
		w.bumpVersion(false)
	case "pending", "queued", "running", "retrying", "waiting_retry":
		res.Lifecycle = "running"
		if job.NormalizedStatus() == "waiting_retry" || job.NormalizedStatus() == "retrying" {
			res.Lifecycle = "retrying"
		}
		if res.StartedAt == 0 {
			res.StartedAt = now
		}
		res.LastSeenAt = now
		res.Detail = fmt.Sprintf("MPG job %s (%s)", res.ExternalJobID, job.NormalizedStatus())
		if res.CompleteDeadlineAt > 0 && now >= res.CompleteDeadlineAt {
			res.Detail += " — overdue past completion deadline"
		}
		_ = w.db.UpdateAnalysisReservation(*res)
		w.bumpVersion(false)
	case "cancelled":
		w.finishMPGError(res, fmt.Sprintf("MPG job %s cancelled", res.ExternalJobID), "retry")
	case "failed":
		msg := strings.TrimSpace(job.Error)
		if msg == "" {
			msg = strings.TrimSpace(job.Message)
		}
		if msg == "" {
			msg = "job failed"
		}
		w.finishMPGError(res, fmt.Sprintf("MPG job %s failed: %s", res.ExternalJobID, config.RedactSecret(msg, pp.Token)), "retry")
	case "completed", "completed_with_warnings", "complete", "done", "succeeded":
		w.verifyCompletedMPG(ctx, cfg, res, job)
	default:
		if res.CompleteDeadlineAt > 0 && now >= res.CompleteDeadlineAt {
			res.Lifecycle = "unresolved"
			res.Detail = fmt.Sprintf("MPG job %s overdue past completion deadline (unknown status: %s)", res.ExternalJobID, job.NormalizedStatus())
		} else {
			res.Detail = fmt.Sprintf("MPG job %s status: %s", res.ExternalJobID, job.NormalizedStatus())
		}
		_ = w.db.UpdateAnalysisReservation(*res)
	}
}

func collapseRetryChainMatches(matches []mpg.Job) []mpg.Job {
	if len(matches) <= 1 {
		return matches
	}
	superseded := map[string]bool{}
	for _, j := range matches {
		if p := strings.TrimSpace(string(j.ParentJobID)); p != "" {
			superseded[p] = true
		}
		if next := j.NextJobID(); next != "" && j.ID != "" {
			superseded[j.ID] = true
		}
	}
	var out []mpg.Job
	for _, j := range matches {
		if j.ID != "" && superseded[j.ID] {
			continue
		}
		out = append(out, j)
	}
	if len(out) == 0 {
		return matches
	}
	return out
}

// checkMPGFileOutcome inspects the completed MPG job's per-file outcome for the
// exact target file and configured server_id. Returns ("published"|"failed"|"unknown", detail).
func (w *ServerWorker) checkMPGFileOutcome(ctx context.Context, cfg config.ScannerConfig, res *db.AnalysisReservation, job mpg.Job) (string, string) {
	pp := cfg.PreviewProvider
	mpgPath := res.FilePath
	if pp != nil && len(pp.PathMappings) > 0 && res.FilePath != "" {
		mpgPath = translatePath(res.FilePath, pp.PathMappings)
	}
	if mpgPath == "" {
		return "unknown", "missing target file path for MPG outcome check"
	}
	files := job.Files
	if len(files) == 0 && res.ExternalJobID != "" {
		client := w.mpgClientFor(pp)
		if client == nil {
			return "unknown", "preview provider client unavailable"
		}
		fCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		fetched, err := client.GetJobFiles(fCtx, res.ExternalJobID)
		cancel()
		if err != nil {
			return "unknown", "MPG file list unavailable: " + config.RedactSecret(err.Error(), pp.Token)
		}
		files = fetched
	}
	var matchedStates []string
	var matchedDetail string
	for _, f := range files {
		p := f.EffectivePath()
		if p == "" || (p != mpgPath && filepath.Clean(p) != filepath.Clean(mpgPath)) {
			continue
		}
		state, detail := f.EvaluateForServer(pp.ServerID)
		safeDetail := config.RedactSecret(detail, pp.Token)
		if state == "failed" {
			return "failed", safeDetail
		}
		matchedStates = append(matchedStates, state)
		if matchedDetail == "" && safeDetail != "" {
			matchedDetail = safeDetail
		}
	}
	if len(matchedStates) == 0 {
		return "unknown", "requested file not found in MPG job file outcomes"
	}
	first := matchedStates[0]
	for _, st := range matchedStates[1:] {
		if st != first {
			return "unknown", "conflicting MPG file outcomes for requested path"
		}
	}
	return first, matchedDetail
}

// plexPartVerified verifies exact-part evidence in Plex for ANY capability.
// If partKey is set, that exact part must still exist in updated.FileParts even
// when only one part remains; a replacement part never satisfies an earlier
// reservation. When multiple parts exist, positive per-part evidence from
// updated.VersionMissing[partKey] is required for every capability — never
// falling back to unscoped item-level markers or letting a sibling satisfy or
// veto the target part.
func plexPartVerified(updated *db.MediaItem, capName, partKey string) (verified bool, partMissing bool) {
	if updated == nil {
		return false, true
	}
	if partKey != "" {
		found := false
		for _, fp := range updated.FileParts {
			if fp.Key == partKey {
				found = true
				break
			}
		}
		if !found {
			return false, true
		}
	}
	if len(updated.FileParts) > 1 {
		if partKey == "" {
			return false, true
		}
		pm, ok := updated.VersionMissing[partKey]
		if !ok {
			return false, false
		}
		return !slices.Contains(pm, capName), false
	}
	return !slices.Contains(updated.Missing, capName), false
}

func (w *ServerWorker) verifyCompletedMPG(ctx context.Context, cfg config.ScannerConfig, res *db.AnalysisReservation, job mpg.Job) {
	now := time.Now().Unix()
	capName := res.Capability
	// Check per-file outcome on completed MPG job before waiting for Plex.
	fileOutcome, fileDetail := w.checkMPGFileOutcome(ctx, cfg, res, job)
	if fileOutcome == "failed" {
		w.finishMPGError(res, fmt.Sprintf("MPG job %s file failed: %s", res.ExternalJobID, fileDetail), "retry")
		return
	}
	// Strict local file identity check: reject swapped files at identical path.
	if res.FilePath != "" && res.FileIdentity != "" {
		info, err := os.Stat(res.FilePath)
		if err != nil || !info.Mode().IsRegular() || uploadIdentity(info) != res.FileIdentity {
			w.finishMPGError(res, "file identity changed during "+capName+" generation", "retry")
			return
		}
	}
	// For season-scoped intro markers, refresh every season member individually
	// and update durable season exhaustion without sharing verification.
	if capName == "intro" && res.SeasonKey != "" {
		disabled := w.db.GetDisabledCapsMap(w.rec.ID)[res.Library]
		modes := w.db.GetCapModesMap(w.rec.ID)[res.Library]
		w.finishSeasonIntroReservation(ctx, cfg, res, disabled, modes, "", now, reservationDiag{})
		w.mu.Lock()
		delete(w.lastVerifyMissing, res.OperationID)
		w.mu.Unlock()
		_ = w.db.ReleaseAnalysisReservation(w.rec.ID, res.OperationID)
		w.bumpVersion(true)
		return
	}

	inspectCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	updated, err := w.inspectItem(inspectCtx, res.RatingKey, res.Library, media.InspectOptions{VerifyChapters: false})
	cancel()
	if err != nil || updated == nil || updated.RatingKey != res.RatingKey {
		if res.CompleteDeadlineAt > 0 && now >= res.CompleteDeadlineAt {
			res.Lifecycle = "unresolved"
			res.Detail = "MPG completed; Plex metadata unavailable past completion deadline"
		} else {
			res.Lifecycle = "verifying"
			res.Detail = "MPG completed; awaiting Plex metadata check"
		}
		_ = w.db.UpdateAnalysisReservation(*res)
		return
	}
	prevItem, _ := w.db.GetItem(w.rec.ID, res.ItemKey)
	preserveUncheckedChapters(prevItem, updated)
	// Verify the EXACT Plex part and evidence — never accept a replacement part or sibling index.
	capVerified, partMissing := plexPartVerified(updated, capName, res.PartKey)
	if partMissing {
		w.finishMPGError(res, "Plex part changed during "+capName+" generation (requires fresh inspection)", "retry")
		return
	}

	if !capVerified {
		w.mu.Lock()
		if w.lastVerifyMissing == nil {
			w.lastVerifyMissing = map[string]int64{}
		}
		since := w.lastVerifyMissing[res.OperationID]
		if since == 0 {
			since = now
			w.lastVerifyMissing[res.OperationID] = now
		}
		w.mu.Unlock()
		if now-since < int64(w.verifyGrace/time.Second) {
			res.Lifecycle = "verifying"
			res.Detail = "MPG completed; waiting for Plex to recognize " + capName
			_ = w.db.UpdateAnalysisReservation(*res)
			return
		}
		if capName == "previews" && fileOutcome == "published" {
			// Persist published-but-unverified state ONLY when MPG positively
			// confirmed publication for the target server. Release the heavy
			// slot so other items can proceed while Plex recognizes the BIF.
			disabled := w.db.GetDisabledCapsMap(w.rec.ID)[res.Library]
			modes := w.db.GetCapModesMap(w.rec.ID)[res.Library]
			updated.Status, updated.Missing = evaluateItemStatus(*updated, cfg, disabled, modes)
			_ = w.db.UpsertItems(w.rec.ID, []db.MediaItem{*updated})
			p, _ := w.db.AnalysisProgress(w.rec.ID, updated.Key, res.FileVersion)
			if p.Caps == nil {
				p.Caps = map[string]db.CapabilityAttempt{}
			}
			a := p.Caps[capName]
			a.PublishedAt = now
			a.PublishedJobID = res.ExternalJobID
			a.PublishedPartKey = res.PartKey
			a.PublishedFilePath = res.FilePath
			a.PublishedIdentity = res.FileIdentity
			a.PendingJobID = ""
			a.PendingServerID = ""
			a.PendingPartKey = ""
			a.PendingFilePath = ""
			a.PendingIdentity = ""
			a.Error = "awaiting_publication: MPG published previews; awaiting Plex index recognition"
			p.Caps[capName] = a
			_ = w.db.SaveAnalysisProgress(w.rec.ID, updated.Key, p)
			_ = w.db.MarkItemResult(w.rec.ID, updated.Key, "pending", max(0, updated.Attempts), now+60, a.Error, updated.Missing)
			w.mu.Lock()
			delete(w.lastVerifyMissing, res.OperationID)
			w.mu.Unlock()
			_ = w.db.ReleaseAnalysisReservation(w.rec.ID, res.OperationID)
			w.db.AddEvent(w.rec.ID, "info", "scan", fmt.Sprintf("%s — %s", updated.Title, a.Error))
			w.bumpVersion(true)
			return
		}
		if capName == "previews" && fileOutcome == "excluded" {
			detail := "MPG server excluded file"
			if fileDetail != "" {
				detail += ": " + fileDetail
			}
			w.finishMPGError(res, detail, "retry")
			return
		}
		if capName == "previews" && (fileOutcome == "unknown" || fileOutcome == "existing_output") {
			// Preserve the completed job checkpoint BEFORE releasing the slot so
			// retries and restarts reconcile this job's report and Plex evidence
			// rather than submitting a duplicate generator job.
			detail := "uncertain: MPG completed without confirmed publication for target server"
			if fileOutcome == "existing_output" {
				detail = "uncertain: MPG reported existing preview output; awaiting Plex index verification"
			}
			if fileDetail != "" {
				detail += " (" + fileDetail + ")"
			}
			disabled := w.db.GetDisabledCapsMap(w.rec.ID)[res.Library]
			modes := w.db.GetCapModesMap(w.rec.ID)[res.Library]
			updated.Status, updated.Missing = evaluateItemStatus(*updated, cfg, disabled, modes)
			_ = w.db.UpsertItems(w.rec.ID, []db.MediaItem{*updated})
			p, _ := w.db.AnalysisProgress(w.rec.ID, updated.Key, res.FileVersion)
			if p.Caps == nil {
				p.Caps = map[string]db.CapabilityAttempt{}
			}
			a := p.Caps[capName]
			a.PendingJobID = res.ExternalJobID
			if cfg.PreviewProvider != nil {
				a.PendingServerID = cfg.PreviewProvider.ServerID
			}
			a.PendingPartKey = res.PartKey
			a.PendingFilePath = res.FilePath
			a.PendingIdentity = res.FileIdentity
			a.Error = detail
			p.Caps[capName] = a
			_ = w.db.SaveAnalysisProgress(w.rec.ID, updated.Key, p)
			status := "retry"
			backoff := int64(min(cfg.RetryMaxSeconds, max(60, cfg.RetryInitialSeconds)*(1<<max(0, min(a.Attempts-1, 6)))))
			nextRetry := now + backoff
			if a.Attempts >= cfg.MaxAttempts {
				status = "exhausted"
				nextRetry = 0
				detail = "unresolved: " + detail
				a.Error = detail
				p.Caps[capName] = a
				_ = w.db.SaveAnalysisProgress(w.rec.ID, updated.Key, p)
			}
			_ = w.db.MarkItemResult(w.rec.ID, updated.Key, status, max(1, updated.Attempts), nextRetry, capName+": "+detail, updated.Missing)
			w.mu.Lock()
			delete(w.lastVerifyMissing, res.OperationID)
			w.mu.Unlock()
			_ = w.db.ReleaseAnalysisReservation(w.rec.ID, res.OperationID)
			w.db.AddEvent(w.rec.ID, "warning", "scan", fmt.Sprintf("%s — %s: %s", updated.Title, capName, detail))
			w.bumpVersion(true)
			return
		}
		w.finishMPGError(res, "MPG completed, but Plex has not recognized "+capName+" on exact part", "retry")
		return
	}

	// Verified exact evidence in Plex AND unchanged local file identity!
	disabled := w.db.GetDisabledCapsMap(w.rec.ID)[res.Library]
	modes := w.db.GetCapModesMap(w.rec.ID)[res.Library]
	updated.Status, updated.Missing = evaluateItemStatus(*updated, cfg, disabled, modes)
	_ = w.db.UpsertItems(w.rec.ID, []db.MediaItem{*updated})
	p, _ := w.db.AnalysisProgress(w.rec.ID, updated.Key, res.FileVersion)
	delete(p.Caps, capName)
	_ = w.db.SaveAnalysisProgress(w.rec.ID, updated.Key, p)
	if len(updated.Missing) == 0 {
		_ = w.db.MarkItemResult(w.rec.ID, updated.Key, "complete", max(0, updated.Attempts), 0, "", updated.Missing)
	} else {
		_ = w.db.MarkItemResult(w.rec.ID, updated.Key, "pending", max(0, updated.Attempts), 0, "Verified "+capName+"; awaiting remaining: "+strings.Join(updated.Missing, ", "), updated.Missing)
	}
	w.mu.Lock()
	delete(w.lastVerifyMissing, res.OperationID)
	w.mu.Unlock()
	_ = w.db.ReleaseAnalysisReservation(w.rec.ID, res.OperationID)
	w.db.AddEvent(w.rec.ID, "info", "scan", fmt.Sprintf("Verified MPG %s for %s", capName, updated.Title))
	w.bumpVersion(true)
}

func (w *ServerWorker) finishMPGError(res *db.AnalysisReservation, detail, status string) {
	now := time.Now().Unix()
	capName := res.Capability
	if capName == "" {
		capName = "previews"
	}
	if p, err := w.db.AnalysisProgress(w.rec.ID, res.ItemKey, res.FileVersion); err == nil {
		if p.Caps == nil {
			p.Caps = map[string]db.CapabilityAttempt{}
		}
		a := p.Caps[capName]
		a.Error = detail
		p.Caps[capName] = a
		_ = w.db.SaveAnalysisProgress(w.rec.ID, res.ItemKey, p)
	}
	if capName == "intro" && res.SeasonKey != "" {
		if batch, err := w.db.GetSeasonBatch(w.rec.ID, res.Library, res.SeasonKey); err == nil && batch != nil {
			batch.ActiveOperationID = ""
			batch.LastError = detail
			_ = w.db.UpsertSeasonBatch(*batch)
		}
	}
	if item, _ := w.db.GetItem(w.rec.ID, res.ItemKey); item != nil {
		nextAt := now + 60
		if status == "failed" {
			status = "retry"
		}
		_ = w.db.MarkItemResult(w.rec.ID, item.Key, status, max(1, item.Attempts), nextAt, capName+": "+detail, item.Missing)
	}
	w.mu.Lock()
	delete(w.lastVerifyMissing, res.OperationID)
	w.mu.Unlock()
	_ = w.db.ReleaseAnalysisReservation(w.rec.ID, res.OperationID)
	w.db.AddEvent(w.rec.ID, "warning", "scan", res.ItemKey+" — "+capName+": "+detail)
	w.bumpVersion(true)
}

// pendingJobValid rechecks local file identity and Plex part identity for a
// persisted uncertain MPG job checkpoint.
func pendingJobValid(current *db.MediaItem, a db.CapabilityAttempt) bool {
	if a.PendingJobID == "" {
		return false
	}
	if a.PendingFilePath != "" && a.PendingIdentity != "" {
		info, err := os.Stat(a.PendingFilePath)
		if err != nil || !info.Mode().IsRegular() || uploadIdentity(info) != a.PendingIdentity {
			return false
		}
	}
	if a.PendingPartKey != "" && current != nil && len(current.FileParts) > 0 {
		found := false
		for _, fp := range current.FileParts {
			if fp.Key == a.PendingPartKey {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// reconcilePendingMPGJob polls a previously submitted MPG job whose file report
// was unavailable/uncertain WITHOUT occupying the heavy slot and WITHOUT
// submitting a duplicate generator job.
// Returns (done, promotedToPublished):
//   - done=true: caller should stop processing this capability for now
//   - promotedToPublished=true: checkpoint was promoted to PublishedAt (or
//     existing_output ready for targeted Analyze) and caller may proceed with
//     at most one targeted Plex Analyze.
func (w *ServerWorker) reconcilePendingMPGJob(ctx context.Context, cfg config.ScannerConfig, item, current *db.MediaItem, capName string, p *db.AnalysisProgress, started time.Time, added []string) (done bool, promotedToPublished bool) {
	a := p.Caps[capName]
	if a.PendingJobID == "" {
		return false, false
	}
	if !pendingJobValid(current, a) {
		a.PendingJobID = ""
		a.PendingServerID = ""
		a.PendingPartKey = ""
		a.PendingFilePath = ""
		a.PendingIdentity = ""
		a.Error = ""
		p.Caps[capName] = a
		_ = w.db.SaveAnalysisProgress(w.rec.ID, item.Key, *p)
		return false, false
	}
	pp := cfg.PreviewProvider
	client := w.mpgClientFor(pp)
	if client == nil {
		w.deferWithoutAttempt(item, current, "Waiting: preview provider unavailable to reconcile job "+a.PendingJobID, 60, added, started)
		return true, false
	}
	now := time.Now().Unix()

	// Follow any retry chain on the known job ID.
	jobID := a.PendingJobID
	visited := []string{jobID}
	var job mpg.Job
	var err error
	for hops := 0; hops < 16; hops++ {
		gCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		job, err = client.GetJob(gCtx, jobID)
		cancel()
		if err != nil {
			break
		}
		nextID := job.NextJobID()
		if nextID == "" && (job.NormalizedStatus() == "failed" || job.NormalizedStatus() == "waiting_retry") {
			aCtx, aCancel := context.WithTimeout(ctx, 10*time.Second)
			attempts, aErr := client.GetJobAttempts(aCtx, jobID)
			aCancel()
			if aErr == nil && len(attempts) > 0 {
				latest := attempts[len(attempts)-1]
				if latest.ID != "" && latest.ID != jobID {
					nextID = latest.ID
				}
			}
		}
		if nextID == "" || nextID == jobID || slices.Contains(visited, nextID) {
			break
		}
		jobID = nextID
		visited = append(visited, nextID)
	}
	if err != nil {
		detail := "uncertain: could not reconcile MPG job " + jobID + ": " + config.RedactSecret(err.Error(), pp.Token)
		w.deferPendingMPGJob(item, current, cfg, capName, p, detail, now)
		return true, false
	}
	a.PendingJobID = jobID

	switch job.NormalizedStatus() {
	case "pending", "queued", "running", "retrying", "waiting_retry", "paused":
		a.Error = fmt.Sprintf("MPG job %s still %s", jobID, job.NormalizedStatus())
		p.Caps[capName] = a
		_ = w.db.SaveAnalysisProgress(w.rec.ID, item.Key, *p)
		w.deferWithoutAttempt(item, current, a.Error, 30, added, started)
		return true, false
	case "failed", "cancelled":
		// Explicit terminal failure from MPG: clear pending checkpoint so normal retry can proceed.
		msg := strings.TrimSpace(job.Error)
		if msg == "" {
			msg = strings.TrimSpace(job.Message)
		}
		if msg == "" {
			msg = "job " + job.NormalizedStatus()
		}
		a.PendingJobID = ""
		a.PendingServerID = ""
		a.PendingPartKey = ""
		a.PendingFilePath = ""
		a.PendingIdentity = ""
		a.Error = fmt.Sprintf("MPG job %s failed: %s", jobID, config.RedactSecret(msg, pp.Token))
		p.Caps[capName] = a
		_ = w.db.SaveAnalysisProgress(w.rec.ID, item.Key, *p)
		w.recordMPGError(item, current, capName, *p, a.Error, started, added)
		return true, false
	}

	// Completed job: inspect file report for exact path and target server.
	probeRes := &db.AnalysisReservation{
		ExternalJobID: jobID,
		FilePath:      a.PendingFilePath,
		PartKey:       a.PendingPartKey,
		FileIdentity:  a.PendingIdentity,
	}
	fileOutcome, fileDetail := w.checkMPGFileOutcome(ctx, cfg, probeRes, job)
	switch fileOutcome {
	case "published":
		a.PublishedAt = now
		a.PublishedJobID = jobID
		a.PublishedPartKey = a.PendingPartKey
		a.PublishedFilePath = a.PendingFilePath
		a.PublishedIdentity = a.PendingIdentity
		a.PendingJobID = ""
		a.PendingServerID = ""
		a.PendingPartKey = ""
		a.PendingFilePath = ""
		a.PendingIdentity = ""
		a.Error = "awaiting_publication: MPG published previews; awaiting Plex index recognition"
		p.Caps[capName] = a
		_ = w.db.SaveAnalysisProgress(w.rec.ID, item.Key, *p)
		w.db.AddEvent(w.rec.ID, "info", "scan", fmt.Sprintf("%s — Recovered published MPG job %s", item.Title, jobID))
		return false, true
	case "failed", "excluded":
		a.PendingJobID = ""
		a.PendingServerID = ""
		a.PendingPartKey = ""
		a.PendingFilePath = ""
		a.PendingIdentity = ""
		detail := fmt.Sprintf("MPG job %s %s: %s", jobID, fileOutcome, fileDetail)
		a.Error = detail
		p.Caps[capName] = a
		_ = w.db.SaveAnalysisProgress(w.rec.ID, item.Key, *p)
		w.recordMPGError(item, current, capName, *p, detail, started, added)
		return true, false
	case "existing_output":
		// Existing BIF reported on disk: do not claim new publication and do not regenerate.
		// Allow at most one targeted Plex Analyze via the published-analyze path if not yet tried.
		if a.AnalyzeAttemptedAt == 0 {
			a.PublishedPartKey = a.PendingPartKey
			a.PublishedFilePath = a.PendingFilePath
			a.PublishedIdentity = a.PendingIdentity
			p.Caps[capName] = a
			_ = w.db.SaveAnalysisProgress(w.rec.ID, item.Key, *p)
			return false, true
		}
		detail := "uncertain: MPG reported existing output; Plex index still absent"
		w.deferPendingMPGJob(item, current, cfg, capName, p, detail, now)
		return true, false
	default:
		detail := fmt.Sprintf("uncertain: MPG job %s outcome still unavailable (%s)", jobID, fileDetail)
		w.deferPendingMPGJob(item, current, cfg, capName, p, detail, now)
		return true, false
	}
}

func (w *ServerWorker) deferPendingMPGJob(item, current *db.MediaItem, cfg config.ScannerConfig, capName string, p *db.AnalysisProgress, detail string, now int64) {
	a := p.Caps[capName]
	a.Attempts++
	a.Requested = now
	a.Error = detail
	status := "retry"
	backoff := int64(min(cfg.RetryMaxSeconds, max(60, cfg.RetryInitialSeconds)*(1<<max(0, min(a.Attempts-1, 6)))))
	nextRetry := now + backoff
	if a.Attempts >= cfg.MaxAttempts {
		status = "exhausted"
		nextRetry = 0
		detail = "unresolved: " + detail
		a.Error = detail
	}
	p.Caps[capName] = a
	_ = w.db.SaveAnalysisProgress(w.rec.ID, item.Key, *p)
	_ = w.db.MarkItemResult(w.rec.ID, item.Key, status, max(1, item.Attempts), nextRetry, capName+": "+detail, current.Missing)
	w.db.AddEvent(w.rec.ID, "warning", "scan", fmt.Sprintf("%s — %s: %s", item.Title, capName, detail))
	w.bumpVersion(true)
}

// publishedArtifactValid rechecks local file identity and Plex part identity
// for a persisted published-but-unverified MPG preview artifact.
func publishedArtifactValid(current *db.MediaItem, a db.CapabilityAttempt) bool {
	if a.PublishedAt <= 0 {
		return false
	}
	if a.PublishedFilePath != "" && a.PublishedIdentity != "" {
		info, err := os.Stat(a.PublishedFilePath)
		if err != nil || !info.Mode().IsRegular() || uploadIdentity(info) != a.PublishedIdentity {
			return false
		}
	}
	if a.PublishedPartKey != "" && current != nil && len(current.FileParts) > 0 {
		found := false
		for _, fp := range current.FileParts {
			if fp.Key == a.PublishedPartKey {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// finishPublishedAnalyzeReservation completes the single targeted Plex Analyze
// scheduled for a published-but-unverified MPG preview artifact. If Plex now
// exposes indexes=sd on the exact part, the capability is verified; otherwise
// the slot is released and lightweight rechecks continue until maintenance.
func (w *ServerWorker) finishPublishedAnalyzeReservation(ctx context.Context, cfg config.ScannerConfig, res *db.AnalysisReservation) {
	now := time.Now().Unix()
	defer func() {
		w.mu.Lock()
		delete(w.lastVerifyMissing, res.OperationID)
		w.mu.Unlock()
		_ = w.db.ReleaseAnalysisReservation(w.rec.ID, res.OperationID)
		w.bumpVersion(true)
	}()

	// Revalidate local file identity before accepting deferred Analyze verification.
	if res.FilePath != "" && res.FileIdentity != "" {
		info, statErr := os.Stat(res.FilePath)
		if statErr != nil || !info.Mode().IsRegular() || uploadIdentity(info) != res.FileIdentity {
			if p, pErr := w.db.AnalysisProgress(w.rec.ID, res.ItemKey, res.FileVersion); pErr == nil {
				delete(p.Caps, "previews")
				_ = w.db.SaveAnalysisProgress(w.rec.ID, res.ItemKey, p)
			}
			if item, _ := w.db.GetItem(w.rec.ID, res.ItemKey); item != nil {
				_ = w.db.MarkItemResult(w.rec.ID, item.Key, "retry", max(1, item.Attempts), now+60, "previews: file identity changed before Plex publication verified", item.Missing)
			}
			return
		}
	}

	inspectCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	updated, err := w.inspectItem(inspectCtx, res.RatingKey, res.Library, media.InspectOptions{VerifyChapters: false})
	cancel()
	if err != nil || updated == nil || updated.RatingKey != res.RatingKey {
		if item, _ := w.db.GetItem(w.rec.ID, res.ItemKey); item != nil {
			_ = w.db.MarkItemResult(w.rec.ID, item.Key, "pending", item.Attempts, now+300, "awaiting_publication: Plex metadata unavailable during recheck", item.Missing)
		}
		return
	}
	prevItem, _ := w.db.GetItem(w.rec.ID, res.ItemKey)
	preserveUncheckedChapters(prevItem, updated)
	disabled := w.db.GetDisabledCapsMap(w.rec.ID)[res.Library]
	modes := w.db.GetCapModesMap(w.rec.ID)[res.Library]
	updated.Status, updated.Missing = evaluateItemStatus(*updated, cfg, disabled, modes)
	_ = w.db.UpsertItems(w.rec.ID, []db.MediaItem{*updated})

	verified, partMissing := plexPartVerified(updated, "previews", res.PartKey)
	if partMissing {
		if p, pErr := w.db.AnalysisProgress(w.rec.ID, updated.Key, res.FileVersion); pErr == nil {
			delete(p.Caps, "previews")
			_ = w.db.SaveAnalysisProgress(w.rec.ID, updated.Key, p)
		}
		_ = w.db.MarkItemResult(w.rec.ID, updated.Key, "retry", max(1, updated.Attempts), now+60, "previews: Plex part changed before publication verified (requires fresh inspection)", updated.Missing)
		return
	}

	p, _ := w.db.AnalysisProgress(w.rec.ID, updated.Key, res.FileVersion)
	if verified {
		delete(p.Caps, "previews")
		_ = w.db.SaveAnalysisProgress(w.rec.ID, updated.Key, p)
		if len(updated.Missing) == 0 {
			_ = w.db.MarkItemResult(w.rec.ID, updated.Key, "complete", max(0, updated.Attempts), 0, "", updated.Missing)
		} else {
			_ = w.db.MarkItemResult(w.rec.ID, updated.Key, "pending", max(0, updated.Attempts), 0, "Verified previews; awaiting remaining: "+strings.Join(updated.Missing, ", "), updated.Missing)
		}
		w.db.AddEvent(w.rec.ID, "info", "scan", fmt.Sprintf("Verified published MPG previews for %s", updated.Title))
		return
	}

	if p.Caps == nil {
		p.Caps = map[string]db.CapabilityAttempt{}
	}
	a := p.Caps["previews"]
	a.Error = "awaiting_publication: MPG published previews; awaiting scheduled Plex maintenance recheck"
	p.Caps["previews"] = a
	_ = w.db.SaveAnalysisProgress(w.rec.ID, updated.Key, p)
	_ = w.db.MarkItemResult(w.rec.ID, updated.Key, "pending", max(0, updated.Attempts), now+900, a.Error, updated.Missing)
	w.db.AddEvent(w.rec.ID, "info", "scan", fmt.Sprintf("%s — %s", updated.Title, a.Error))
}

// cancelOwnedMPGJob cancels ONLY an active MPG job started by Sweeparr itself.
func (w *ServerWorker) cancelOwnedMPGJob(ctx context.Context) bool {
	res, err := w.db.GetAnalysisReservation(w.rec.ID)
	if err != nil || res == nil || res.Provider != config.PreviewProviderMPG || res.ExternalJobID == "" {
		return false
	}
	client := w.mpgClientFor(w.getCfgSnapshot().PreviewProvider)
	if client == nil {
		return false
	}
	cCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	err = client.CancelJob(cCtx, res.ExternalJobID)
	cancel()
	return err == nil
}
