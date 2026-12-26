package engine

import (
	"time"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
)

// reservationPollInterval uses a bounded short interval (500ms) for the first
// 6 seconds after submission, including running marker detection, so short-lived tasks
// (e.g. 2.5-3s intro scans) are observed without parallel pollers or idle traffic.
// Paused and unresolved reservations back off to 30 seconds.
func reservationPollInterval(res *db.AnalysisReservation, now time.Time) time.Duration {
	if res == nil {
		return 4 * time.Second
	}
	if res.Lifecycle == "unresolved" || res.Lifecycle == "paused" {
		return 30 * time.Second
	}
	if res.Provider == "plex" && (res.Lifecycle == "submitted" || res.Lifecycle == "running" && capabilitySupportsNoMatch(res.Capability)) && res.SubmittedAt > 0 {
		age := now.Unix() - res.SubmittedAt
		if age >= 0 && age < 6 {
			return 500 * time.Millisecond
		}
	}
	return 4 * time.Second
}

func (w *ServerWorker) recordReservationPollErr(opID string) {
	w.mu.Lock()
	if w.pollErrOpID != opID {
		w.pollErrOpID = opID
		w.pollErrCount = 0
	}
	if w.pollErrCount < 10 {
		w.pollErrCount++
	}
	w.mu.Unlock()
}

func (w *ServerWorker) clearReservationPollErr(opID string) {
	w.mu.Lock()
	if w.pollErrOpID == opID {
		w.pollErrOpID = ""
		w.pollErrCount = 0
	}
	w.mu.Unlock()
}

func (w *ServerWorker) reservationPollDelay(res *db.AnalysisReservation, now time.Time) time.Duration {
	base := reservationPollInterval(res, now)
	if res == nil || base >= 30*time.Second {
		return base
	}
	w.mu.RLock()
	errs := 0
	if w.pollErrOpID == res.OperationID {
		errs = w.pollErrCount
	}
	w.mu.RUnlock()
	if errs <= 0 {
		return base
	}
	d := 4 * time.Second
	for range errs - 1 {
		d *= 2
		if d >= 30*time.Second {
			return 30 * time.Second
		}
	}
	return min(30*time.Second, d)
}

// recordMPGCloudOnlyUnavailable exhausts only the local-only preview provider
// capability when the media file is absent from local disk (cloud-only), so
// remaining Plex capabilities on the item are never starved by an infinite 60s
// MPG retry loop.
func (w *ServerWorker) recordMPGCloudOnlyUnavailable(item, current *db.MediaItem, cfg config.ScannerConfig, capName, partKey string, p db.AnalysisProgress, msg string, started time.Time, added []string) {
	now := time.Now().Unix()
	if p.Caps == nil {
		p.Caps = map[string]db.CapabilityAttempt{}
	}
	a := p.Caps[capName]
	a.Attempts = max(cfg.MaxAttempts, a.Attempts+1)
	a.Error = msg
	p.Caps[capName] = a
	_ = w.db.SaveAnalysisProgress(w.rec.ID, item.Key, p)

	disabled := w.db.GetDisabledCapsMap(w.rec.ID)[current.Library]
	modes := w.db.GetCapModesMap(w.rec.ID)[current.Library]
	status := "exhausted"
	nextRetry := int64(0)
	if w.hasRemainingRunnableCaps(current, partKey, capName, p, cfg, disabled, modes) {
		status = "pending"
		nextRetry = now
	}
	detail := capName + ": " + msg
	_ = w.db.MarkItemResult(w.rec.ID, item.Key, status, max(item.Attempts, a.Attempts), nextRetry, detail, current.Missing)
	w.db.AddEvent(w.rec.ID, "warning", "scan", item.Title+" — "+detail)
	w.db.AddScanHistory(db.HistoryRow{
		ServerID: w.rec.ID, ItemKey: item.Key, Title: item.Title, Library: item.Library, Kind: item.Kind,
		Status: status, Detail: detail, AddedCaps: added, MissingCaps: current.Missing, Bytes: current.Bytes,
		QueuedBy: item.QueuedBy, QueuedReason: item.QueuedReason, DurationMs: time.Since(started).Milliseconds(), FinishedAt: now,
	})
	w.bumpVersion(true)
}
