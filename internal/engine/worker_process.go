package engine

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/media"
)

func (w *ServerWorker) processItem(item *db.MediaItem, cfg config.ScannerConfig) {
	uploadJobs, lockedFiles, err := w.lockUploadsForAnalysis(item, cfg)
	if err != nil {
		_ = w.db.SetItemHoldUntil(w.rec.ID, item.Key, time.Now().Add(time.Minute).Unix())
		w.db.AddEvent(w.rec.ID, "warning", "upload", "Waiting for an exclusive scan lock for "+item.Title)
		return
	}
	if len(lockedFiles) != 0 {
		defer w.NotifyUploads()
	}
	for _, file := range lockedFiles {
		defer file.Close()
	}
	startedAt := time.Now()
	itemCtx, itemCancel := context.WithTimeout(w.ctx, time.Duration(cfg.MaxItemScanMinutes)*time.Minute)
	// Drain any stale abort signal before starting
	select {
	case <-w.abortCh:
	default:
	}
	w.mu.Lock()
	w.currentItem = item
	w.currentStartedAt = startedAt.Unix()
	w.abortReason = ""
	w.itemCancel = itemCancel
	w.mu.Unlock()
	_ = w.db.MarkItemActive(w.rec.ID, item.Key)
	w.bumpVersion(true)
	defer func() {
		itemCancel()
		w.mu.Lock()
		w.currentItem = nil
		w.currentStartedAt = 0
		w.itemCancel = nil
		w.mu.Unlock()
	}()

	qBy := item.QueuedBy
	if qBy == "" {
		qBy = "system"
	}
	qReason := item.QueuedReason
	if qReason == "" {
		qReason = "auto"
	}

	w.setDaemon("scanning", fmt.Sprintf("Analyzing %s (%s)", item.Title, item.Library))
	if cfg.DryRun {
		w.db.AddEvent(w.rec.ID, "info", "scan", fmt.Sprintf("[dry-run] Would analyze %s (%s)", item.Title, item.Library))
		_ = w.db.MarkItemResult(w.rec.ID, item.Key, "complete", item.Attempts+1, 0, "", []string{})
		w.db.AddScanHistory(db.HistoryRow{
			ServerID: w.rec.ID, ItemKey: item.Key, Title: item.Title, Library: item.Library, Kind: item.Kind,
			Status: "complete", Detail: "Dry-run", AddedCaps: item.Missing, Bytes: item.Bytes, QueuedBy: qBy, QueuedReason: qReason,
			DurationMs: time.Since(startedAt).Milliseconds(), FinishedAt: time.Now().Unix(),
		})
		w.bumpVersion(true)
		return
	}

	disabled := w.db.GetDisabledCapsMap(w.rec.ID)[item.Library]
	modes := w.db.GetCapModesMap(w.rec.ID)[item.Library]
	inspectOpts := media.InspectOptions{
		VerifyChapters: itemWantsChapters(item.Library, item.Kind, cfg, disabled, modes),
	}
	if inspectOpts.VerifyChapters && len(uploadJobs) > 0 {
		jobPaths := make(map[string]bool, len(uploadJobs))
		for _, job := range uploadJobs {
			jobPaths[job.Path] = true
		}
		inspectOpts.TargetPartMatcher = func(p db.MediaFilePart) bool {
			return jobPaths[normalizeArrPath(p.Path, cfg.PathMappings)]
		}
	}
	inspect, cancel := context.WithTimeout(itemCtx, 30*time.Second)
	inspectedAt := time.Now()
	updated, err := w.inspectItem(inspect, item.RatingKey, item.Library, inspectOpts)
	cancel()
	w.mu.Lock()
	w.metadataLatency = time.Since(inspectedAt).Milliseconds()
	w.metadataChecked = time.Now().Unix()
	w.metadataOK = err == nil && updated != nil && updated.Key == item.Key && updated.RatingKey == item.RatingKey
	w.mu.Unlock()
	if reason := w.consumeAbortReason(); reason != "" {
		w.handleAbortedItem(item, reason)
		return
	}
	if w.ctx.Err() != nil {
		return
	}
	if err != nil || updated == nil || updated.RatingKey != item.RatingKey || updated.Key != item.Key {
		if len(uploadJobs) == 1 {
			defer w.recordEvidence(uploadJobs[0], *item, cfg, disabled, modes, nil, nil, false, true, db.AnalysisProgress{}, time.Now().Unix())
		}
		detail := "Plex metadata unavailable"
		if err != nil {
			detail += ": " + err.Error()
		}
		w.mu.Lock()
		w.consecFailures++
		w.bulkRetryAt = time.Now().Add(time.Minute)
		cool := w.consecFailures >= cfg.CircuitBreakerThreshold
		if cool {
			w.plexRetryAt = time.Now().Add(time.Minute)
			w.consecFailures = 0
		}
		w.mu.Unlock()
		if cool {
			w.db.AddEvent(w.rec.ID, "warning", "circuit-breaker", "Plex metadata unavailable. Retrying in one minute.")
		}
		// No capability was attempted. Preserve its retry budget.
		_ = w.db.MarkItemResult(w.rec.ID, item.Key, "retry", item.Attempts, time.Now().Unix()+120, detail, item.Missing)
		w.db.AddEvent(w.rec.ID, "warning", "scan", item.Title+" — "+detail)
		w.bumpVersion(true)
		return
	}
	w.mu.Lock()
	w.consecFailures = 0
	w.plexRetryAt = time.Time{}
	w.mu.Unlock()
	updated.Status, updated.Missing = evaluateItemStatus(*updated, cfg, disabled, modes)
	if len(updated.FileParts) > 1 && len(uploadJobs) > 0 {
		w.scanVersions(itemCtx, item, updated, cfg, uploadJobs, lockedFiles, disabled, modes, startedAt)
		return
	}
	for index, job := range uploadJobs {
		if part, ok := matchPart(updated, cfg, job); ok {
			if err := w.checkOwner(itemCtx, cfg, updated, part); err != nil {
				_ = w.db.MarkItemResult(w.rec.ID, item.Key, "retry", item.Attempts, time.Now().Unix()+300, err.Error(), updated.Missing)
				w.bumpVersion(true)
				return
			}
		}
		info, statErr := lockedFiles[index].Stat()
		if statErr != nil || uploadIdentity(info) != job.Identity || !verifiedCurrentPart(updated, cfg, job.Path, info) {
			retryIn := int64(300)
			detail := "Waiting for Plex to match the exact local file and size"
			_ = w.db.MarkItemResult(w.rec.ID, item.Key, "retry", item.Attempts, time.Now().Unix()+retryIn, detail, updated.Missing)
			w.bumpVersion(true)
			return
		}
	}
	observedMissing := slices.Clone(updated.Missing)
	chapterless := false
	if len(lockedFiles) == 1 {
		chapterless = excludeAbsentChapters(itemCtx, updated, lockedFiles[0])
	} else if len(lockedFiles) == 0 && len(updated.FileParts) == 1 && !updated.HasChapterBoundaries && slices.Contains(updated.Missing, "chapters") && cfg.Uploads != nil && cfg.Uploads.Enabled {
		localPath := normalizeArrPath(updated.FileParts[0].Path, cfg.PathMappings)
		if mapping, relative := uploadMapping(cfg.Uploads, localPath); mapping != nil && relative != "" {
			if f, openErr := os.Open(filepath.Join(mapping.Source, filepath.FromSlash(relative))); openErr == nil {
				chapterless = excludeAbsentChapters(itemCtx, updated, f)
				_ = f.Close()
			}
		}
	}
	if chapterless {
		_ = w.db.RememberChapterless(w.rec.ID, *updated)
	}
	omitted := w.optionalResults(updated, cfg, uploadJobs)
	if len(uploadJobs) == 1 {
		prior, _ := w.db.AnalysisProgress(w.rec.ID, item.Key, analysisVersion(updated, uploadJobs))
		defer w.recordEvidence(uploadJobs[0], *updated, cfg, disabled, modes, observedMissing, omitted, chapterless, false, prior, time.Now().Unix())
	}
	if len(omitted) > 0 {
		updated.Missing = slices.DeleteFunc(updated.Missing, func(c string) bool { return slices.Contains(omitted, c) })
		if len(updated.Missing) == 0 {
			updated.Status = "complete"
		}
	}
	if updated.Status != "complete" {
		w.requestMissing(itemCtx, item, updated, cfg, uploadJobs, startedAt)
		return
	}
	if len(omitted) == 0 {
		_ = w.db.SaveAnalysisProgress(w.rec.ID, item.Key, db.AnalysisProgress{})
	}
	addedCaps := diffCapabilities(item.Missing, observedMissing)
	detail := ""
	if len(addedCaps) > 0 {
		detail = "added:" + strings.Join(addedCaps, ",")
	}
	if len(omitted) > 0 {
		for _, cap := range omitted {
			label := "best effort unavailable: "
			if capabilitySupportsNoMatch(cap) {
				label = "checked without marker: "
			}
			detail = strings.TrimPrefix(detail+"|"+label+cap, "|")
		}
	}
	if chapterless {
		detail = strings.TrimPrefix(detail+"|chapters not applicable: verified media container without chapter data", "|")
	}
	w.db.AddEvent(w.rec.ID, "info", "scan", fmt.Sprintf("Completed %s (%s)", item.Title, item.Library))
	if err := w.db.RefreshItem(w.rec.ID, *updated); err != nil {
		w.recordScanFailure(item, cfg, "error:could not save verified Plex metadata", nil, item.Missing, startedAt)
		return
	}
	_ = w.db.MarkItemResult(w.rec.ID, item.Key, "complete", item.Attempts+1, 0, "", updated.Missing)
	w.db.AddScanHistory(db.HistoryRow{
		ServerID: w.rec.ID, ItemKey: item.Key, Title: item.Title, Library: item.Library, Kind: item.Kind,
		Status: "complete", Detail: detail, AddedCaps: addedCaps, MissingCaps: omitted, Bytes: item.Bytes, QueuedBy: qBy, QueuedReason: qReason,
		DurationMs: time.Since(startedAt).Milliseconds(), FinishedAt: time.Now().Unix(),
	})
	w.uploadsAfterAnalysis(updated, cfg, uploadJobs, lockedFiles)
	w.bumpVersion(true)
}

func translatePath(remote string, mappings []config.PathMapping) string {
	for _, m := range mappings {
		if m.Remote != "" && m.Local != "" && strings.HasPrefix(remote, m.Remote) {
			return m.Local + strings.TrimPrefix(remote, m.Remote)
		}
	}
	return remote
}

func diffCapabilities(beforeMissing, afterMissing []string) []string {
	still := make(map[string]bool, len(afterMissing))
	for _, c := range afterMissing {
		still[c] = true
	}
	var added []string
	for _, c := range beforeMissing {
		if !still[c] {
			added = append(added, c)
		}
	}
	return added
}

// checkItemInUse checks active Plex playback without requiring local media access.
func (w *ServerWorker) checkItemInUse(item *db.MediaItem, cfg config.ScannerConfig) string {
	if cfg.HoldPlayingItems {
		w.mu.RLock()
		sess := w.sessions
		w.mu.RUnlock()
		for _, session := range sess {
			if item.RatingKey != "" && session.RatingKey == item.RatingKey {
				return "active playback session"
			}
		}
	}

	return ""
}

func (w *ServerWorker) recordScanFailure(item *db.MediaItem, cfg config.ScannerConfig, reason string, addedCaps, missing []string, startedAt time.Time) {
	attempts := item.Attempts + 1
	status := "retry"
	backoff := int64(math.Min(float64(cfg.RetryMaxSeconds), float64(cfg.RetryInitialSeconds)*math.Pow(2, float64(attempts-1))))
	nextRetry := time.Now().Unix() + backoff
	if attempts >= cfg.MaxAttempts {
		status = "exhausted"
		nextRetry = 0
	}
	qBy := item.QueuedBy
	if qBy == "" {
		qBy = "system"
	}
	qReason := item.QueuedReason
	if qReason == "" {
		qReason = "auto"
	}
	_ = w.db.MarkItemResult(w.rec.ID, item.Key, status, attempts, nextRetry, reason, missing)
	w.db.AddScanHistory(db.HistoryRow{
		ServerID: w.rec.ID, ItemKey: item.Key, Title: item.Title, Library: item.Library, Kind: item.Kind,
		Status: status, Detail: reason, AddedCaps: addedCaps, MissingCaps: missing, Bytes: item.Bytes, QueuedBy: qBy, QueuedReason: qReason,
		DurationMs: time.Since(startedAt).Milliseconds(), FinishedAt: time.Now().Unix(),
	})
	if status == "exhausted" {
		w.db.AddEvent(w.rec.ID, "warning", "scan", fmt.Sprintf("Parked %s after %d attempts: %s", item.Title, attempts, reason))
	} else {
		w.db.AddEvent(w.rec.ID, "warning", "scan", fmt.Sprintf("Retry %s in %ds (%d/%d): %s", item.Title, backoff, attempts, cfg.MaxAttempts, reason))
	}
	w.bumpVersion(true)
}

func (w *ServerWorker) handleAbortedItem(item *db.MediaItem, reason string) {
	switch reason {
	case "blocklist":
		// Keep item skipped; do NOT overwrite with retry/exhausted
		w.bumpVersion(true)
	case "skip":
		_ = w.db.MarkItemResult(w.rec.ID, item.Key, "pending", item.Attempts, 0, "", item.Missing)
		w.db.AddEvent(w.rec.ID, "info", "control", fmt.Sprintf("Skipped %s (%s) — returned to pending", item.Title, item.Library))
		w.bumpVersion(true)
	default:
		_ = w.db.MarkItemResult(w.rec.ID, item.Key, "pending", item.Attempts, 0, "", item.Missing)
		w.db.AddEvent(w.rec.ID, "info", "control", fmt.Sprintf("Interrupted %s (%s) — restored to queue", item.Title, item.Library))
		w.bumpVersion(true)
	}
}

// triggersForItem maps ONLY the capabilities actually missing on this specific item
// to the minimal set of Plex analysis endpoints, keeping Sweeparr strictly in the driver's seat.
