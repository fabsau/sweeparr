package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/media"
)

func capabilitySupportsNoMatch(capName string) bool {
	switch capName {
	case "intro", "credits", "ads":
		return true
	default:
		return false
	}
}

func newOperationID(capability, ratingKey string) string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%s-%s-%s", capability, ratingKey, hex.EncodeToString(b[:]))
}

func isHeavyPlexActivity(a media.ActivityInfo) bool {
	t := strings.ToLower(strings.TrimSpace(a.Type))
	if strings.HasPrefix(t, "media.generate.") ||
		strings.Contains(t, "analy") ||
		strings.Contains(t, "loudness") ||
		strings.Contains(t, "marker") ||
		strings.Contains(t, "bif") ||
		strings.Contains(t, "index") {
		return true
	}
	return false
}

// checkFreshActivity queries live Plex activities before any heavy dispatch and
// records success or error instead of silently discarding failures.
func (w *ServerWorker) checkFreshActivity(ctx context.Context) ([]media.ActivityInfo, error) {
	actCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	acts, err := w.adapter.Activities(actCtx)
	cancel()
	w.mu.Lock()
	w.activitiesCheckedAt = time.Now().Unix()
	if err != nil {
		w.activitiesKnown = false
		w.activitiesErr = err.Error()
		w.activities = nil
	} else {
		w.activitiesKnown = true
		w.activitiesErr = ""
		w.activities = acts
	}
	w.mu.Unlock()
	return acts, err
}

func firstHeavyActivity(acts []media.ActivityInfo) (media.ActivityInfo, bool) {
	for _, a := range acts {
		if isHeavyPlexActivity(a) {
			return a, true
		}
	}
	return media.ActivityInfo{}, false
}

func activityMatchLabel(item *db.MediaItem) string {
	if item == nil {
		return ""
	}
	if item.Kind == "episode" && item.GrandparentTitle != "" {
		return fmt.Sprintf("%s S%02d E%02d", item.GrandparentTitle, item.ParentIndex, item.ItemIndex)
	}
	return item.Title
}

func activityMatchesReservation(a media.ActivityInfo, res *db.AnalysisReservation, item *db.MediaItem) bool {
	if !isHeavyPlexActivity(a) {
		return false
	}
	sub := strings.TrimSpace(a.Subtitle)
	if label := activityMatchLabel(item); label != "" && strings.EqualFold(sub, label) {
		return true
	}
	kind := strings.TrimPrefix(strings.ToLower(a.Type), "media.generate.")
	switch res.Capability {
	case "intro":
		return strings.Contains(kind, "intro") || strings.Contains(kind, "marker")
	case "credits":
		return strings.Contains(kind, "credit") || strings.Contains(kind, "marker")
	case "previews":
		return strings.Contains(kind, "bif") || strings.Contains(kind, "preview") || strings.Contains(kind, "index")
	case "deep_analysis":
		return strings.Contains(kind, "analy")
	case "loudness":
		return strings.Contains(kind, "loudness")
	case "voice":
		return strings.Contains(kind, "voice")
	case "chapters":
		return strings.Contains(kind, "chapter")
	case "ads":
		return strings.Contains(kind, "ad") || strings.Contains(kind, "commercial")
	default:
		return strings.HasPrefix(kind, res.Capability)
	}
}

// reconcileReservation advances or releases the server's durable single-slot
// analysis reservation. It never silently releases a slot while known work continues.
func (w *ServerWorker) reconcileReservation(ctx context.Context, cfg config.ScannerConfig) {
	w.coordMu.Lock()
	defer w.coordMu.Unlock()

	res, err := w.db.GetAnalysisReservation(w.rec.ID)
	if err != nil || res == nil {
		return
	}
	if res.Provider == "mpg" {
		w.reconcileMPGReservation(ctx, cfg, res)
		return
	}

	now := time.Now().Unix()
	acts, actErr := w.checkFreshActivity(ctx)
	if actErr != nil {
		res.Detail = "Waiting for Plex activity check: " + actErr.Error()
		_ = w.db.UpdateAnalysisReservation(*res)
		w.bumpVersion(false)
		return
	}

	item, _ := w.db.GetItem(w.rec.ID, res.ItemKey)
	matched := false
	matchedDetail := ""
	for _, a := range acts {
		if activityMatchesReservation(a, res, item) {
			matched = true
			matchedDetail = strings.TrimSpace(a.Title)
			if a.Subtitle != "" {
				matchedDetail = strings.TrimSpace(matchedDetail + " — " + a.Subtitle)
			}
			break
		}
	}

	if matched {
		res.Lifecycle = "running"
		if res.StartedAt == 0 {
			res.StartedAt = now
		}
		res.LastSeenAt = now
		if matchedDetail != "" {
			res.Detail = matchedDetail
		}
		w.mu.Lock()
		delete(w.lastVerifyMissing, res.OperationID)
		w.mu.Unlock()
		_ = w.db.UpdateAnalysisReservation(*res)
		w.bumpVersion(false)
		return
	}

	switch res.Lifecycle {
	case "reserved":
		// Process stopped after reserving and before recording HTTP submission.
		// Reconcile via fresh metadata rather than silently assuming success.
		w.finishPlexReservation(ctx, cfg, res, "uncertain: process restarted before submission acknowledgement")
	case "submitted":
		// Hold the slot until start_deadline_at so delayed Plex activities do not
		// trigger a duplicate heavy dispatch.
		if now < res.StartDeadlineAt {
			res.Detail = "Accepted by Plex; awaiting activity appearance"
			_ = w.db.UpdateAnalysisReservation(*res)
			return
		}
		if res.SubjectKind == "mpg_publication_analyze" {
			w.finishPublishedAnalyzeReservation(ctx, cfg, res)
			return
		}
		w.finishPlexReservation(ctx, cfg, res, "never_started: Plex accepted "+res.Capability+" request but no matching activity was observed before start deadline")
	case "running":
		res.Lifecycle = "verifying"
		res.Detail = "Activity ended; verifying Plex metadata"
		w.mu.Lock()
		if w.lastVerifyMissing == nil {
			w.lastVerifyMissing = map[string]int64{}
		}
		w.lastVerifyMissing[res.OperationID] = now
		w.mu.Unlock()
		_ = w.db.UpdateAnalysisReservation(*res)
		if w.tryCompleteReservation(ctx, cfg, res) {
			return
		}
		if w.verifyGrace <= 0 {
			// Wait one more reconcile tick when verifyGrace is 0 unless caller invokes again.
			return
		}
	case "verifying":
		if w.tryCompleteReservation(ctx, cfg, res) {
			return
		}
		w.mu.Lock()
		since := w.lastVerifyMissing[res.OperationID]
		w.mu.Unlock()
		if since == 0 {
			since = res.UpdatedAt
		}
		if now-since >= int64(w.verifyGrace/time.Second) {
			if res.SubjectKind == "mpg_publication_analyze" {
				w.finishPublishedAnalyzeReservation(ctx, cfg, res)
				return
			}
			w.finishPlexReservation(ctx, cfg, res, "")
		}
	default:
		if res.SubjectKind == "mpg_publication_analyze" {
			w.finishPublishedAnalyzeReservation(ctx, cfg, res)
			return
		}
		w.finishPlexReservation(ctx, cfg, res, "never_started: unexpected reservation lifecycle "+res.Lifecycle)
	}
}

// tryCompleteReservation performs a read-only metadata check and releases the slot
// immediately if the target capability is now verified in Plex.
func (w *ServerWorker) tryCompleteReservation(ctx context.Context, cfg config.ScannerConfig, res *db.AnalysisReservation) bool {
	if res.Capability == "intro" && res.SeasonKey != "" {
		// Wait for full finishPlexReservation to refresh all season members together.
		return false
	}
	inspectCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	updated, err := w.adapter.InspectItem(inspectCtx, res.RatingKey, res.Library)
	cancel()
	if err != nil || updated == nil || updated.RatingKey != res.RatingKey {
		return false
	}
	disabled := w.db.GetDisabledCapsMap(w.rec.ID)[res.Library]
	modes := w.db.GetCapModesMap(w.rec.ID)[res.Library]
	_, missing := evaluateItemStatus(*updated, cfg, disabled, modes)
	if !slices.Contains(missing, res.Capability) {
		w.finishPlexReservation(ctx, cfg, res, "")
		return true
	}
	return false
}

func (w *ServerWorker) finishPlexReservation(ctx context.Context, cfg config.ScannerConfig, res *db.AnalysisReservation, forceErr string) {
	now := time.Now().Unix()
	disabled := w.db.GetDisabledCapsMap(w.rec.ID)[res.Library]
	modes := w.db.GetCapModesMap(w.rec.ID)[res.Library]
	defer func() {
		w.mu.Lock()
		delete(w.lastVerifyMissing, res.OperationID)
		w.mu.Unlock()
		_ = w.db.ReleaseAnalysisReservation(w.rec.ID, res.OperationID)
		w.bumpVersion(true)
	}()

	if res.Capability == "intro" && res.SeasonKey != "" {
		w.finishSeasonIntroReservation(ctx, cfg, res, disabled, modes, forceErr, now)
		return
	}

	item, _ := w.db.GetItem(w.rec.ID, res.ItemKey)
	inspectCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	updated, err := w.adapter.InspectItem(inspectCtx, res.RatingKey, res.Library)
	cancel()
	if err != nil || updated == nil || updated.RatingKey != res.RatingKey {
		detail := "unknown: Plex metadata unavailable after " + res.Capability
		if err != nil {
			detail += ": " + err.Error()
		}
		if forceErr != "" {
			detail = forceErr
		}
		if item != nil {
			_ = w.db.MarkItemResult(w.rec.ID, item.Key, "retry", item.Attempts, now+120, detail, item.Missing)
		}
		w.db.AddEvent(w.rec.ID, "warning", "scan", fmt.Sprintf("%s — %s", res.ItemKey, detail))
		return
	}

	updated.Status, updated.Missing = evaluateItemStatus(*updated, cfg, disabled, modes)
	_ = w.db.UpsertItems(w.rec.ID, []db.MediaItem{*updated})

	p, _ := w.db.AnalysisProgress(w.rec.ID, updated.Key, res.FileVersion)
	a := p.Caps[res.Capability]
	if !slices.Contains(updated.Missing, res.Capability) {
		delete(p.Caps, res.Capability)
		_ = w.db.SaveAnalysisProgress(w.rec.ID, updated.Key, p)
		if len(updated.Missing) == 0 {
			_ = w.db.MarkItemResult(w.rec.ID, updated.Key, "complete", max(0, itemAttempts(item)), 0, "", updated.Missing)
			w.db.AddEvent(w.rec.ID, "info", "scan", fmt.Sprintf("Verified %s for %s", res.Capability, updated.Title))
		} else {
			_ = w.db.MarkItemResult(w.rec.ID, updated.Key, "pending", max(0, itemAttempts(item)), 0, "Verified "+res.Capability+"; awaiting remaining: "+strings.Join(updated.Missing, ", "), updated.Missing)
		}
		return
	}

	// Capability is still missing after Plex finished or deadline expired.
	// Only report confirmed no_match for marker capabilities where a matching
	// Plex activity was actually observed and completed cleanly.
	var detail string
	switch {
	case forceErr != "":
		detail = forceErr
	case res.StartedAt == 0:
		detail = "never_started: " + res.Capability + " had no observed Plex activity"
	case capabilitySupportsNoMatch(res.Capability):
		detail = "no_match: " + res.Capability + " not present after observed Plex run"
	default:
		detail = "failed: " + res.Capability + " not present after Plex activity completed"
	}
	a.Error = detail
	if p.Caps == nil {
		p.Caps = map[string]db.CapabilityAttempt{}
	}
	p.Caps[res.Capability] = a
	_ = w.db.SaveAnalysisProgress(w.rec.ID, updated.Key, p)

	status := "retry"
	attempts := itemAttempts(item)
	backoff := int64(min(cfg.RetryMaxSeconds, max(120, cfg.RetryInitialSeconds)*(1<<max(0, min(a.Attempts-1, 6)))))
	nextRetry := now + backoff
	if a.Attempts >= cfg.MaxAttempts {
		status = "exhausted"
		nextRetry = 0
	}
	_ = w.db.MarkItemResult(w.rec.ID, updated.Key, status, max(attempts, a.Attempts), nextRetry, detail, updated.Missing)
	w.db.AddEvent(w.rec.ID, "warning", "scan", fmt.Sprintf("%s — %s", updated.Title, detail))
}

func (w *ServerWorker) finishSeasonIntroReservation(ctx context.Context, cfg config.ScannerConfig, res *db.AnalysisReservation, disabled []string, modes map[string]string, forceErr string, now int64) {
	members, err := w.db.SeasonMembers(w.rec.ID, res.Library, res.SeasonKey)
	if err != nil {
		return
	}
	missingDetail := "no_match: intro not present after observed season analysis"
	if forceErr != "" {
		missingDetail = forceErr
	} else if res.StartedAt == 0 {
		missingDetail = "never_started: intro had no observed season activity"
	}
	anyMissingIntro := false
	for _, m := range members {
		inspectCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		updated, iErr := w.adapter.InspectItem(inspectCtx, m.RatingKey, m.Library)
		cancel()
		if iErr != nil || updated == nil || updated.RatingKey != m.RatingKey {
			anyMissingIntro = true
			continue
		}
		updated.Status, updated.Missing = evaluateItemStatus(*updated, cfg, disabled, modes)
		_ = w.db.UpsertItems(w.rec.ID, []db.MediaItem{*updated})
		if slices.Contains(updated.Missing, "intro") {
			anyMissingIntro = true
			_ = w.db.MarkItemResult(w.rec.ID, updated.Key, "pending", m.Attempts, now+60, missingDetail, updated.Missing)
		} else {
			status := "complete"
			detail := ""
			if len(updated.Missing) > 0 {
				status = "pending"
				detail = "Verified intro; awaiting remaining: " + strings.Join(updated.Missing, ", ")
			}
			_ = w.db.MarkItemResult(w.rec.ID, updated.Key, status, m.Attempts, 0, detail, updated.Missing)
		}
	}

	batch, err := w.db.GetSeasonBatch(w.rec.ID, res.Library, res.SeasonKey)
	if err != nil || batch == nil {
		return
	}
	batch.ActiveOperationID = ""
	if !anyMissingIntro {
		batch.Exhausted = false
		batch.ExhaustedFingerprint = ""
		batch.PendingFingerprint = ""
		batch.Attempts = 0
		batch.NextRetryAt = 0
		batch.LastError = ""
	} else if batch.PendingFingerprint != "" {
		// Membership changed during active work: allow one follow-up on next pass.
		batch.Exhausted = false
		batch.ExhaustedFingerprint = ""
		batch.NextRetryAt = 0
		batch.PendingFingerprint = ""
	} else if batch.Attempts >= cfg.MaxAttempts {
		batch.Exhausted = true
		batch.ExhaustedFingerprint = batch.Fingerprint
		batch.NextRetryAt = 0
		if forceErr != "" {
			batch.LastError = forceErr
		} else if res.StartedAt == 0 {
			batch.LastError = "never_started: intro had no observed activity for unchanged season"
		} else {
			batch.LastError = "no_match: intro detection produced no match for unchanged season"
		}
		for _, m := range members {
			cur, _ := w.db.GetItem(w.rec.ID, m.Key)
			if cur != nil && slices.Contains(cur.Missing, "intro") {
				_ = w.db.MarkItemResult(w.rec.ID, cur.Key, "exhausted", max(cur.Attempts, batch.Attempts), 0, batch.LastError, cur.Missing)
			}
		}
	} else {
		backoff := int64(min(cfg.RetryMaxSeconds, max(120, cfg.RetryInitialSeconds)*(1<<max(0, min(batch.Attempts-1, 6)))))
		batch.NextRetryAt = now + backoff
		batch.LastError = missingDetail
	}
	_ = w.db.UpsertSeasonBatch(*batch)
}

func itemAttempts(item *db.MediaItem) int {
	if item == nil {
		return 0
	}
	return item.Attempts
}
