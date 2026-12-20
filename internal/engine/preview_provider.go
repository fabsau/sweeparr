package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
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
		if st == "running" || st == "pending" || st == "queued" || st == "retrying" {
			return fmt.Sprintf("MPG job %s (%s)", j.ID, st), nil
		}
	}
	return "", nil
}

func (w *ServerWorker) dispatchMPGPreview(ctx context.Context, item, current *db.MediaItem, cfg config.ScannerConfig, jobs []db.UploadJob, res db.AnalysisReservation, p db.AnalysisProgress, started time.Time, added []string) {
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
		w.recordMPGError(item, current, p, "no unambiguous local media part for preview generation", started, added)
		return
	}
	localPath, mpgPath, info, err := resolvePreviewPaths(part.Path, cfg, pp)
	if err != nil {
		_ = w.db.ReleaseAnalysisReservation(w.rec.ID, res.OperationID)
		w.recordMPGError(item, current, p, err.Error(), started, added)
		return
	}
	id := uploadIdentity(info)
	if len(jobs) == 1 && jobs[0].Identity != "" && id != jobs[0].Identity {
		_ = w.db.ReleaseAnalysisReservation(w.rec.ID, res.OperationID)
		w.recordMPGError(item, current, p, "local file identity changed before preview submission", started, added)
		return
	}

	now := time.Now()
	res.Provider = config.PreviewProviderMPG
	res.PartKey = part.Key
	res.FilePath = localPath
	res.FileIdentity = id
	res.Detail = "Submitting preview job to Media Preview Generator"
	res.SubmittedAt = now.Unix()
	res.StartDeadlineAt = now.Unix() + int64(w.startDeadline/time.Second)
	res.CompleteDeadlineAt = now.Unix() + int64(cfg.MaxItemScanMinutes*60)
	if err := w.db.UpdateAnalysisReservation(res); err != nil {
		_ = w.db.ReleaseAnalysisReservation(w.rec.ID, res.OperationID)
		w.recordScanFailure(item, cfg, "error:cannot update preview reservation", added, current.Missing, started)
		return
	}

	a := p.Caps["previews"]
	a.Attempts = res.Attempt
	a.Requested = now.Unix()
	a.Error = ""
	if p.Caps == nil {
		p.Caps = map[string]db.CapabilityAttempt{}
	}
	p.Caps["previews"] = a
	if err := w.db.SaveAnalysisProgress(w.rec.ID, item.Key, p); err != nil {
		_ = w.db.ReleaseAnalysisReservation(w.rec.ID, res.OperationID)
		w.recordScanFailure(item, cfg, "error:cannot save preview progress", added, current.Missing, started)
		return
	}

	reqCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	job, submitErr := client.SubmitManualJob(reqCtx, mpgPath, pp.ServerID)
	cancel()
	if submitErr != nil {
		safeErr := config.RedactSecret(submitErr.Error(), pp.Token)
		if errors.Is(submitErr, context.DeadlineExceeded) {
			// Ambiguous timeout after POST: keep slot held and reconcile by path.
			res.Lifecycle = "submitted"
			res.Detail = "MPG submission timed out; reconciling by path"
			_ = w.db.UpdateAnalysisReservation(res)
			a.Error = safeErr
			p.Caps["previews"] = a
			_ = w.db.SaveAnalysisProgress(w.rec.ID, item.Key, p)
			_ = w.db.MarkItemResult(w.rec.ID, item.Key, "retry", max(1, item.Attempts), now.Unix()+30, res.Detail, current.Missing)
			w.db.AddEvent(w.rec.ID, "warning", "scan", item.Title+" — "+res.Detail)
			w.bumpVersion(true)
			return
		}
		// Definite failure or offline: never fall back to native Plex index.
		_ = w.db.ReleaseAnalysisReservation(w.rec.ID, res.OperationID)
		w.recordMPGError(item, current, p, "MPG unavailable: "+safeErr, started, added)
		return
	}

	res.ExternalJobID = job.ID
	if job.ID != "" {
		res.ExternalJobChain = []string{job.ID}
	}
	res.Lifecycle = "submitted"
	res.Detail = fmt.Sprintf("MPG job %s submitted, awaiting completion", job.ID)
	_ = w.db.UpdateAnalysisReservation(res)
	w.db.AddEvent(w.rec.ID, "info", "scan", item.Title+" — "+res.Detail)
	_ = w.db.MarkItemResult(w.rec.ID, item.Key, "pending", max(1, item.Attempts), now.Unix()+30, res.Detail, current.Missing)
	w.db.AddScanHistory(db.HistoryRow{ServerID: w.rec.ID, ItemKey: item.Key, Title: item.Title, Library: item.Library, Kind: item.Kind, Status: "waiting", Detail: res.Detail, AddedCaps: added, MissingCaps: current.Missing, Bytes: current.Bytes, QueuedBy: item.QueuedBy, QueuedReason: item.QueuedReason, DurationMs: time.Since(started).Milliseconds(), FinishedAt: time.Now().Unix()})
	w.bumpVersion(true)
}

func (w *ServerWorker) recordMPGError(item, current *db.MediaItem, p db.AnalysisProgress, msg string, started time.Time, added []string) {
	now := time.Now().Unix()
	if p.Caps == nil {
		p.Caps = map[string]db.CapabilityAttempt{}
	}
	a := p.Caps["previews"]
	a.Error = msg
	p.Caps["previews"] = a
	_ = w.db.SaveAnalysisProgress(w.rec.ID, item.Key, p)
	_ = w.db.MarkItemResult(w.rec.ID, item.Key, "retry", max(1, item.Attempts), now+60, "previews: "+msg, current.Missing)
	w.db.AddEvent(w.rec.ID, "warning", "scan", item.Title+" — previews: "+msg)
	w.db.AddScanHistory(db.HistoryRow{ServerID: w.rec.ID, ItemKey: item.Key, Title: item.Title, Library: item.Library, Kind: item.Kind, Status: "retry", Detail: "previews: " + msg, AddedCaps: added, MissingCaps: current.Missing, Bytes: current.Bytes, QueuedBy: item.QueuedBy, QueuedReason: item.QueuedReason, DurationMs: time.Since(started).Milliseconds(), FinishedAt: now})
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

	// Reconcile lost-response submissions by looking up the mapped file path.
	if res.ExternalJobID == "" {
		mpgPath := res.FilePath
		if len(pp.PathMappings) > 0 {
			mpgPath = translatePath(res.FilePath, pp.PathMappings)
		}
		findCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		matches, err := client.FindJobsByPath(findCtx, mpgPath, pp.ServerID)
		cancel()
		if err != nil {
			res.Detail = "MPG reconciliation unavailable: " + config.RedactSecret(err.Error(), pp.Token)
			_ = w.db.UpdateAnalysisReservation(*res)
			return
		}
		if len(matches) > 0 {
			j := matches[len(matches)-1]
			res.ExternalJobID = j.ID
			res.ExternalJobChain = append(res.ExternalJobChain, j.ID)
			res.Detail = fmt.Sprintf("Attached to existing MPG job %s", j.ID)
			_ = w.db.UpdateAnalysisReservation(*res)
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
			res.Detail = "MPG job poll unavailable: " + config.RedactSecret(err.Error(), pp.Token)
			_ = w.db.UpdateAnalysisReservation(*res)
			return
		}
		nextID := job.NextJobID()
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
		res.Detail = fmt.Sprintf("MPG job %s paused", res.ExternalJobID)
		_ = w.db.UpdateAnalysisReservation(*res)
		w.bumpVersion(false)
	case "pending", "queued", "running", "retrying":
		res.Lifecycle = "running"
		if res.StartedAt == 0 {
			res.StartedAt = now
		}
		res.LastSeenAt = now
		res.Detail = fmt.Sprintf("MPG job %s (%s)", res.ExternalJobID, job.NormalizedStatus())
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
	case "completed", "complete", "done", "succeeded":
		w.verifyCompletedMPG(ctx, cfg, res)
	default:
		res.Detail = fmt.Sprintf("MPG job %s status: %s", res.ExternalJobID, job.NormalizedStatus())
		_ = w.db.UpdateAnalysisReservation(*res)
	}
}

func (w *ServerWorker) verifyCompletedMPG(ctx context.Context, cfg config.ScannerConfig, res *db.AnalysisReservation) {
	now := time.Now().Unix()
	// Strict local file identity check: reject swapped files at identical path.
	if res.FilePath != "" && res.FileIdentity != "" {
		info, err := os.Stat(res.FilePath)
		if err != nil || !info.Mode().IsRegular() || uploadIdentity(info) != res.FileIdentity {
			w.finishMPGError(res, "file identity changed during preview generation", "retry")
			return
		}
	}
	inspectCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	updated, err := w.adapter.InspectItem(inspectCtx, res.RatingKey, res.Library)
	cancel()
	if err != nil || updated == nil || updated.RatingKey != res.RatingKey {
		res.Lifecycle = "verifying"
		res.Detail = "MPG completed; awaiting Plex metadata check"
		_ = w.db.UpdateAnalysisReservation(*res)
		return
	}
	// Verify the EXACT Plex Media.Part has indexes="sd" — never trust job success or sibling index.
	partHasPreview := false
	if len(updated.FileParts) > 1 && res.PartKey != "" {
		if pm, ok := updated.VersionMissing[res.PartKey]; ok && !slices.Contains(pm, "previews") {
			partHasPreview = true
		}
	} else if !slices.Contains(updated.Missing, "previews") {
		partHasPreview = true
	}

	if !partHasPreview {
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
			res.Detail = "MPG completed; waiting for Plex to recognize preview index"
			_ = w.db.UpdateAnalysisReservation(*res)
			return
		}
		w.finishMPGError(res, "MPG completed, but Plex has not recognized preview index on exact part", "retry")
		return
	}

	// Verified exact part in Plex AND unchanged local file identity!
	disabled := w.db.GetDisabledCapsMap(w.rec.ID)[res.Library]
	modes := w.db.GetCapModesMap(w.rec.ID)[res.Library]
	updated.Status, updated.Missing = evaluateItemStatus(*updated, cfg, disabled, modes)
	_ = w.db.UpsertItems(w.rec.ID, []db.MediaItem{*updated})
	p, _ := w.db.AnalysisProgress(w.rec.ID, updated.Key, res.FileVersion)
	delete(p.Caps, "previews")
	_ = w.db.SaveAnalysisProgress(w.rec.ID, updated.Key, p)
	if len(updated.Missing) == 0 {
		_ = w.db.MarkItemResult(w.rec.ID, updated.Key, "complete", max(0, updated.Attempts), 0, "", updated.Missing)
	} else {
		_ = w.db.MarkItemResult(w.rec.ID, updated.Key, "pending", max(0, updated.Attempts), 0, "Verified previews; awaiting remaining: "+strings.Join(updated.Missing, ", "), updated.Missing)
	}
	w.mu.Lock()
	delete(w.lastVerifyMissing, res.OperationID)
	w.mu.Unlock()
	_ = w.db.ReleaseAnalysisReservation(w.rec.ID, res.OperationID)
	w.db.AddEvent(w.rec.ID, "info", "scan", fmt.Sprintf("Verified MPG previews for %s", updated.Title))
	w.bumpVersion(true)
}

func (w *ServerWorker) finishMPGError(res *db.AnalysisReservation, detail, status string) {
	now := time.Now().Unix()
	if p, err := w.db.AnalysisProgress(w.rec.ID, res.ItemKey, res.FileVersion); err == nil {
		if p.Caps == nil {
			p.Caps = map[string]db.CapabilityAttempt{}
		}
		a := p.Caps["previews"]
		a.Error = detail
		p.Caps["previews"] = a
		_ = w.db.SaveAnalysisProgress(w.rec.ID, res.ItemKey, p)
	}
	if item, _ := w.db.GetItem(w.rec.ID, res.ItemKey); item != nil {
		nextAt := now + 60
		if status == "failed" {
			status = "retry"
		}
		_ = w.db.MarkItemResult(w.rec.ID, item.Key, status, max(1, item.Attempts), nextAt, "previews: "+detail, item.Missing)
	}
	w.mu.Lock()
	delete(w.lastVerifyMissing, res.OperationID)
	w.mu.Unlock()
	_ = w.db.ReleaseAnalysisReservation(w.rec.ID, res.OperationID)
	w.db.AddEvent(w.rec.ID, "warning", "scan", res.ItemKey+" — previews: "+detail)
	w.bumpVersion(true)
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
