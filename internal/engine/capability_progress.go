package engine

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
)

func analysisVersion(current *db.MediaItem, jobs []db.UploadJob) string {
	version := fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%#v", current.FileParts))))
	for _, j := range jobs {
		version += ":" + j.Identity
	}
	return version
}

// Only an exact, locked upload may recover exhausted native analysis.
// Preserve attempt counters and checkpoints across restarts. A day without
// a request permits one more attempt, never an entire fresh retry cycle.
func localRecoveryDue(jobs []db.UploadJob, requested, now int64) bool {
	return len(jobs) == 1 && jobs[0].Identity != "" && requested > 0 && requested <= now-24*3600
}

func capabilityOrder(cap string) int {
	switch cap {
	case "intro":
		return 0
	case "credits":
		return 1
	default:
		return 2
	}
}

// A successful PUT only means Plex accepted a request. Route every heavy
// dispatch through the server's durable single-slot reservation, fresh activity
// check (fail closed), and season intro coordination. Waiting never counts as
// a failed analysis.
func (w *ServerWorker) requestMissing(ctx context.Context, item, current *db.MediaItem, cfg config.ScannerConfig, jobs []db.UploadJob, started time.Time) {
	w.coordMu.Lock()
	defer w.coordMu.Unlock()

	version := analysisVersion(current, jobs)
	p, err := w.db.AnalysisProgress(w.rec.ID, item.Key, version)
	if err != nil {
		w.recordScanFailure(item, cfg, "error:cannot load analysis checkpoint", nil, current.Missing, started)
		return
	}
	now := w.now()
	for cap := range p.Caps {
		if p.Caps[cap].MarkerCheckedAt == 0 && !slices.Contains(current.Missing, cap) && !slices.Contains(cfg.BestEffort[current.Library], cap) {
			delete(p.Caps, cap)
		}
	}
	added := diffCapabilities(item.Missing, current.Missing)

	// Fail closed immediately if another reservation already owns the single slot.
	if existing, err := w.db.GetAnalysisReservation(w.rec.ID); err != nil {
		w.deferWithoutAttempt(item, current, "Waiting: analysis slot state unavailable", 15, added, started)
		return
	} else if existing != nil {
		detail := fmt.Sprintf("Waiting for active %s %s (%s)", existing.Provider, existing.Capability, existing.Lifecycle)
		w.deferWithoutAttempt(item, current, detail, 15, added, started)
		return
	}

	// Deterministic serial selection: intro (coordinated per season) -> credits
	// (per item) -> remaining capabilities serially.
	selected := ""
	selectedPublishedAnalyze := false
	earliest := int64(0)
	deferReason := ""
	var seasonDecision seasonIntroDecision
	hasSeasonNoMatch := false
	seasonNoMatchReason := ""
	optional := cfg.BestEffort[current.Library]

	orderedCaps := slices.Clone(current.Missing)
	slices.SortStableFunc(orderedCaps, func(a, b string) int {
		oa, ob := capabilityOrder(a), capabilityOrder(b)
		if oa != ob {
			return oa - ob
		}
		optA, optB := slices.Contains(optional, a), slices.Contains(optional, b)
		if optA != optB {
			if optA {
				return 1
			}
			return -1
		}
		return p.Caps[a].Attempts - p.Caps[b].Attempts
	})

	for _, cap := range orderedCaps {
		if cap == "intro" && current.SeasonKey != "" {
			dec, sErr := w.evaluateSeasonIntro(current, cfg, jobs, now)
			if sErr != nil {
				w.deferWithoutAttempt(item, current, "Waiting: season batch state unavailable", 30, added, started)
				return
			}
			if dec.noMatch {
				hasSeasonNoMatch = true
				seasonNoMatchReason = dec.reason
				continue
			}
			if !dec.ready {
				if earliest == 0 || now.Unix()+dec.deferFor < earliest {
					earliest = now.Unix() + dec.deferFor
					deferReason = dec.reason
				}
				continue
			}
			seasonDecision = dec
			selected = cap
			break
		}

		a := p.Caps[cap]
		if cap == "previews" && a.PendingJobID != "" {
			done, promoted := w.reconcilePendingMPGJob(ctx, cfg, item, current, cap, &p, started, added)
			if done {
				return
			}
			a = p.Caps[cap]
			if promoted && a.AnalyzeAttemptedAt == 0 {
				selected = cap
				selectedPublishedAnalyze = true
				break
			}
		}
		if cap == "previews" && a.PublishedAt > 0 {
			if !publishedArtifactValid(current, a) {
				// File or part changed since publication: clear stale pending artifact
				// so a fresh generation can run cleanly.
				a.PublishedAt = 0
				a.PublishedJobID = ""
				a.PublishedPartKey = ""
				a.PublishedFilePath = ""
				a.PublishedIdentity = ""
				a.AnalyzeAttemptedAt = 0
				a.Error = ""
				p.Caps[cap] = a
				_ = w.db.SaveAnalysisProgress(w.rec.ID, item.Key, p)
			} else if a.AnalyzeAttemptedAt > 0 {
				// Already ran at most one targeted Plex Analyze; keep waiting for
				// scheduled Plex publication without starting a duplicate MPG job.
				due := now.Unix() + 900
				if earliest == 0 || due < earliest {
					earliest = due
					deferReason = "awaiting_publication: MPG published previews; awaiting scheduled Plex maintenance recheck"
				}
				continue
			} else {
				// Schedule at most one targeted Plex Analyze under the server-wide slot.
				selected = cap
				selectedPublishedAnalyze = true
				break
			}
		}
		if a.Requested > 0 {
			due := a.Requested + int64(min(cfg.RetryMaxSeconds, max(120, cfg.RetryInitialSeconds)*(1<<max(0, min(a.Attempts-1, 6)))))
			if due > now.Unix() {
				if earliest == 0 || due < earliest {
					earliest = due
				}
				continue
			}
		}
		if a.Attempts >= cfg.MaxAttempts && (a.Attempts > cfg.MaxAttempts || cfg.PreviewProvider.EnabledForCapability(current.Library, cap) || !localRecoveryDue(jobs, a.Requested, now.Unix())) {
			continue
		}
		selected = cap
		break
	}

	if selected == "" {
		if earliest > 0 {
			deferFor := max(1, min(300, earliest-now.Unix()))
			detail := deferReason
			if detail == "" {
				detail = "Awaiting Plex verification: " + strings.Join(current.Missing, ", ")
			}
			w.deferWithoutAttempt(item, current, detail, deferFor, added, started)
			return
		}
		if hasSeasonNoMatch {
			_ = w.db.MarkItemResult(w.rec.ID, item.Key, "exhausted", max(1, item.Attempts), 0, seasonNoMatchReason, current.Missing)
			w.db.AddScanHistory(db.HistoryRow{ServerID: w.rec.ID, ItemKey: item.Key, Title: item.Title, Library: item.Library, Kind: item.Kind, Status: "exhausted", Detail: seasonNoMatchReason, AddedCaps: added, MissingCaps: current.Missing, Bytes: current.Bytes, QueuedBy: item.QueuedBy, QueuedReason: item.QueuedReason, DurationMs: time.Since(started).Milliseconds(), FinishedAt: time.Now().Unix()})
			w.bumpVersion(true)
			return
		}
		// End this attempt cycle while preserving persisted capability progress
		// (attempts, published checkpoints, pending jobs) across restarts.
		// Explicit retry or a file version change starts a new cycle.
		_ = w.db.SaveAnalysisProgress(w.rec.ID, item.Key, p)
		copy := *item
		copy.Attempts = cfg.MaxAttempts - 1
		w.recordScanFailure(&copy, cfg, "missing:"+strings.Join(current.Missing, ","), added, current.Missing, started)
		return
	}

	// Fresh live activity check before every dispatch (fail closed on error).
	acts, actErr := w.checkFreshActivity(ctx)
	if actErr != nil {
		w.deferWithoutAttempt(item, current, "Waiting: Plex activity unavailable ("+actErr.Error()+")", 15, added, started)
		return
	}
	if heavy, busy := firstHeavyActivity(acts); busy {
		label := strings.TrimSpace(heavy.Title)
		if heavy.Subtitle != "" {
			label = strings.TrimSpace(label + " — " + heavy.Subtitle)
		}
		if label == "" {
			label = heavy.Type
		}
		w.deferWithoutAttempt(item, current, "Plex already processing media ("+label+"). Waiting to request "+selected, 15, added, started)
		return
	}
	if cfg.PreviewProvider.Enabled() && !w.demoMode {
		mpgCtx, mpgCancel := context.WithTimeout(ctx, 10*time.Second)
		mpgBusy, mpgErr := w.checkExternalPreviewBusy(mpgCtx, cfg)
		mpgCancel()
		if mpgErr != nil {
			if cfg.PreviewProvider.EnabledForCapability(current.Library, selected) {
				w.recordMPGError(item, current, selected, p, mpgErr.Error(), started, added)
				return
			}
			w.deferWithoutAttempt(item, current, "Waiting: "+mpgErr.Error(), 15, added, started)
			return
		}
		if mpgBusy != "" {
			w.deferWithoutAttempt(item, current, "Waiting for active preview generator job ("+mpgBusy+")", 15, added, started)
			return
		}
	}

	// Reserve the single server slot atomically before sending any request.
	opID := newOperationID(selected, item.RatingKey)
	subjectKind := "item"
	subjectKey := item.Key
	var seasonBaseline []db.SeasonMemberBaseline
	if selected == "intro" && current.SeasonKey != "" {
		subjectKind = "season"
		subjectKey = current.Library + ":" + current.SeasonKey
		if members, mErr := w.db.SeasonMembers(w.rec.ID, current.Library, current.SeasonKey); mErr == nil {
			identities, idErr := w.db.SeasonUploadIdentities(w.rec.ID, current.Library, current.SeasonKey)
			for _, m := range members {
				version := ""
				if idErr == nil && len(identities[m.Key]) <= 1 {
					var uploads []db.UploadJob
					for _, id := range identities[m.Key] {
						uploads = append(uploads, db.UploadJob{Identity: id})
					}
					version = analysisVersion(&m, uploads)
				}
				pks := make([]string, 0, len(m.FileParts))
				for _, fp := range m.FileParts {
					if fp.Key != "" {
						pks = append(pks, fp.Key)
					}
				}
				seasonBaseline = append(seasonBaseline, db.SeasonMemberBaseline{
					ItemKey: m.Key, Version: version,
					RatingKey:    m.RatingKey,
					MissingIntro: slices.Contains(m.Missing, "intro"),
					PartKeys:     pks,
					Parts:        append([]db.MediaFilePart(nil), m.FileParts...),
				})
			}
		}
	}
	partKey, filePath, fileIdentity := "", "", ""
	if len(jobs) == 1 {
		filePath = jobs[0].Path
		fileIdentity = jobs[0].Identity
		if part, ok := matchPart(current, cfg, jobs[0]); ok {
			partKey = part.Key
		}
	} else if len(current.FileParts) == 1 {
		partKey = current.FileParts[0].Key
		filePath = current.FileParts[0].Path
	} else if len(current.FileParts) > 1 {
		for _, fp := range current.FileParts {
			if miss, ok := current.VersionMissing[fp.Key]; ok && slices.Contains(miss, selected) {
				partKey = fp.Key
				filePath = fp.Path
				break
			}
		}
		if partKey == "" {
			partKey = current.FileParts[0].Key
			filePath = current.FileParts[0].Path
		}
	}
	a := p.Caps[selected]
	a.MarkerCheckedAt = 0
	a.MarkerSeason = ""
	nextAttempt := a.Attempts + 1
	provider := "plex"
	if selectedPublishedAnalyze {
		subjectKind = "mpg_publication_analyze"
		if a.PublishedPartKey != "" {
			partKey = a.PublishedPartKey
		}
		if a.PublishedFilePath != "" {
			filePath = a.PublishedFilePath
		}
		if a.PublishedIdentity != "" {
			fileIdentity = a.PublishedIdentity
		}
		nextAttempt = max(1, a.Attempts)
	} else if cfg.PreviewProvider.EnabledForCapability(current.Library, selected) {
		provider = config.PreviewProviderMPG
	}
	res := db.AnalysisReservation{
		ServerID:     w.rec.ID,
		OperationID:  opID,
		Provider:     provider,
		Capability:   selected,
		SubjectKind:  subjectKind,
		SubjectKey:   subjectKey,
		ItemKey:      item.Key,
		RatingKey:    item.RatingKey,
		Library:      item.Library,
		SeasonKey:    current.SeasonKey,
		FileVersion:  version,
		PartKey:      partKey,
		FilePath:     filePath,
		FileIdentity: fileIdentity,
		Baseline:     seasonBaseline,
		Attempt:      nextAttempt,
		Lifecycle:    "reserved",
		QueueReason:  item.QueuedReason,
		Detail:       "Reserving " + selected + " analysis",
		ReservedAt:   now.Unix(),
	}
	acquired, existing, rErr := w.db.ReserveAnalysisSlot(res)
	if rErr != nil {
		safeErr := config.SanitizeText(rErr.Error(), 200)
		if cfg.PreviewProvider != nil {
			safeErr = config.RedactSecret(safeErr, cfg.PreviewProvider.Token)
		}
		detail := "error: could not reserve analysis slot: " + safeErr
		w.db.AddEvent(w.rec.ID, "warning", "scan", item.Title+" — "+detail)
		w.deferWithoutAttempt(item, current, detail, 15, added, started)
		return
	}
	if !acquired {
		reason := "Waiting: analysis slot busy"
		if existing != nil {
			reason = fmt.Sprintf("Waiting for active %s %s (%s)", existing.Provider, existing.Capability, existing.Lifecycle)
		}
		w.deferWithoutAttempt(item, current, reason, 15, added, started)
		return
	}

	if provider == config.PreviewProviderMPG {
		w.dispatchMPGJob(ctx, item, current, cfg, jobs, res, p, seasonDecision, started, added)
		return
	}

	target := *current
	target.Missing = []string{selected}
	triggers := triggersForItem(&target, cfg)
	// An ordinary accepted intro request can be a no-op on an already
	// analyzed season. Force only the coordinated local recovery request.
	if selected == "intro" && seasonDecision.batch != nil && seasonDecision.batch.Exhausted {
		triggers = []string{"intros_force"}
	}
	if selectedPublishedAnalyze {
		triggers = []string{"metadata"}
	}
	if len(triggers) == 0 {
		_ = w.db.ReleaseAnalysisReservation(w.rec.ID, opID)
		a.Attempts = nextAttempt
		a.Requested = now.Unix()
		a.Error = "No applicable generation endpoint"
		p.Caps[selected] = a
		_ = w.db.SaveAnalysisProgress(w.rec.ID, item.Key, p)
		_ = w.db.MarkItemResult(w.rec.ID, item.Key, "retry", max(1, item.Attempts), now.Unix()+60, selected+": "+a.Error, current.Missing)
		w.bumpVersion(true)
		return
	}

	// Persist attempt checkpoints BEFORE making the network call.
	if selectedPublishedAnalyze {
		a.AnalyzeAttemptedAt = now.Unix()
		a.Error = "awaiting_publication: running targeted Plex analyze for published previews"
	} else {
		a.Attempts = nextAttempt
		a.Requested = now.Unix()
		a.Error = ""
	}
	p.Caps[selected] = a
	if err := w.db.SaveAnalysisProgress(w.rec.ID, item.Key, p); err != nil {
		_ = w.db.ReleaseAnalysisReservation(w.rec.ID, opID)
		w.recordScanFailure(item, cfg, "error:cannot save analysis checkpoint", added, current.Missing, started)
		return
	}
	if selected == "intro" && current.SeasonKey != "" && seasonDecision.batch != nil {
		b := *seasonDecision.batch
		b.ActiveOperationID = opID
		b.Attempts++
		b.LastRequestedAt = now.Unix()
		b.LastError = ""
		if err := w.db.UpsertSeasonBatch(b); err != nil {
			_ = w.db.ReleaseAnalysisReservation(w.rec.ID, opID)
			w.recordScanFailure(item, cfg, "error:cannot save season batch checkpoint", added, current.Missing, started)
			return
		}
	}

	req, cancel := context.WithTimeout(ctx, 90*time.Second)
	status, requestErr := w.adapter.TriggerAnalyze(req, item.RatingKey, triggers)
	cancel()
	if requestErr == nil {
		if !w.isItemLocalOnDisk(current, cfg) {
			_ = w.db.ReserveParts(w.rec.ID, current.Parts, current.Bytes, cfg.DriveWindowHours)
		}
	}
	if reason := w.consumeAbortReason(); reason != "" {
		// Keep reservation if request may have been accepted; reconcile before reusing slot.
		res.Lifecycle = "submitted"
		res.SubmittedAt = time.Now().Unix()
		res.StartDeadlineAt = res.SubmittedAt + int64(w.startDeadline/time.Second)
		res.CompleteDeadlineAt = res.SubmittedAt + int64(cfg.MaxItemScanMinutes*60)
		res.Detail = "Aborted while awaiting Plex response; reconciling"
		_ = w.db.UpdateAnalysisReservation(res)
		w.handleAbortedItem(item, reason)
		return
	}
	if w.ctx.Err() != nil {
		return
	}

	var detail string
	state := "pending"
	deferFor := int64(60)
	if requestErr == nil {
		sentAt := w.now().Unix()
		res.Lifecycle = "submitted"
		res.SubmittedAt = sentAt
		res.StartDeadlineAt = sentAt + int64(w.startDeadline/time.Second)
		res.CompleteDeadlineAt = sentAt + int64(cfg.MaxItemScanMinutes*60)
		res.Detail = fmt.Sprintf("Plex %s HTTP %d, awaiting verification", selected, status)
		_ = w.db.UpdateAnalysisReservation(res)
		w.sampleSubmittedReservation(ctx, &res, current)
		detail = fmt.Sprintf("Plex %s HTTP %d in %s, awaiting verification", selected, status, time.Since(now).Round(time.Millisecond))
		if selectedPublishedAnalyze && w.tryCompleteReservation(ctx, cfg, &res) {
			return
		}
	} else if errors.Is(requestErr, context.DeadlineExceeded) {
		// Timeout after send: Plex may have accepted the request. Keep the slot
		// held and reconcile before allowing any resubmission.
		sentAt := w.now().Unix()
		res.Lifecycle = "submitted"
		res.SubmittedAt = sentAt
		res.StartDeadlineAt = sentAt + int64(w.startDeadline/time.Second)
		res.CompleteDeadlineAt = sentAt + int64(cfg.MaxItemScanMinutes*60)
		res.Detail = selected + " timed out after submission; reconciling before retry"
		_ = w.db.UpdateAnalysisReservation(res)
		a.Error = requestErr.Error()
		detail = res.Detail
		state = "retry"
	} else {
		// Definite rejection before acceptance: release slot and clear season active op.
		_ = w.db.ReleaseAnalysisReservation(w.rec.ID, opID)
		if selected == "intro" && current.SeasonKey != "" && seasonDecision.batch != nil {
			b := *seasonDecision.batch
			b.ActiveOperationID = ""
			b.LastError = requestErr.Error()
			_ = w.db.UpsertSeasonBatch(b)
		}
		a.Error = requestErr.Error()
		detail = selected + ": " + a.Error
		state = "retry"
	}

	p.Caps[selected] = a
	w.db.AddEvent(w.rec.ID, "info", "scan", item.Title+" — "+detail)
	if err := w.db.SaveAnalysisProgress(w.rec.ID, item.Key, p); err != nil {
		detail = "Could not save Plex verification state"
	}
	if err := w.db.MarkItemResult(w.rec.ID, item.Key, state, max(1, item.Attempts), time.Now().Unix()+deferFor, detail, current.Missing); err != nil {
		w.db.AddEvent(w.rec.ID, "error", "scan", "Could not defer verification for "+item.Title)
	}
	w.db.AddScanHistory(db.HistoryRow{ServerID: w.rec.ID, ItemKey: item.Key, Title: item.Title, Library: item.Library, Kind: item.Kind, Status: map[string]string{"pending": "waiting", "retry": "retry"}[state], Detail: detail, AddedCaps: added, MissingCaps: current.Missing, Bytes: current.Bytes, QueuedBy: item.QueuedBy, QueuedReason: item.QueuedReason, DurationMs: time.Since(started).Milliseconds(), FinishedAt: time.Now().Unix()})
	w.bumpVersion(true)
}

func (w *ServerWorker) deferWithoutAttempt(item, current *db.MediaItem, detail string, deferFor int64, added []string, started time.Time) {
	if deferFor < 1 {
		deferFor = 15
	}
	_ = w.db.MarkItemResult(w.rec.ID, item.Key, "pending", item.Attempts, time.Now().Unix()+deferFor, detail, current.Missing)
	if len(added) > 0 {
		w.db.AddScanHistory(db.HistoryRow{ServerID: w.rec.ID, ItemKey: item.Key, Title: item.Title, Library: item.Library, Kind: item.Kind, Status: "waiting", Detail: detail, AddedCaps: added, MissingCaps: current.Missing, Bytes: current.Bytes, QueuedBy: item.QueuedBy, QueuedReason: item.QueuedReason, DurationMs: time.Since(started).Milliseconds(), FinishedAt: time.Now().Unix()})
	}
	w.bumpVersion(true)
}

// Plex exposes generation activity by display name. Never assume a different
// episode of the same show is this file.
func (w *ServerWorker) processingCapability(item *db.MediaItem, cap string) bool {
	if item == nil {
		return false
	}
	w.mu.RLock()
	defer w.mu.RUnlock()
	if !w.activitiesKnown {
		return false
	}
	subjectKind := "item"
	if item.Kind == "episode" && cap == "intro" && item.SeasonKey != "" {
		subjectKind = "season"
	}
	res := &db.AnalysisReservation{
		Capability:  cap,
		SubjectKind: subjectKind,
		SeasonKey:   item.SeasonKey,
	}
	for _, a := range w.activities {
		if activityMatchesCapability(a, cap) && activityMatchesSubject(a, res, item) {
			return true
		}
	}
	return false
}
