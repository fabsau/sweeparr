package engine

import (
	"context"
	"github.com/fabsau/sweeparr/internal/db"
	"log/slog"
	"strings"
	"time"
)

func (w *ServerWorker) pollTelemetry() {
	ctx, cancel := context.WithTimeout(w.ctx, 8*time.Second)
	defer cancel()
	id, err := w.adapter.Identity(ctx)
	if err != nil {
		w.mu.Lock()
		wasConn := w.connected
		firstFailure := w.lastErr == ""
		w.connected = false
		w.sessionsKnown = false
		w.sessions = nil
		w.activities = nil
		w.activitiesKnown = false
		w.activitiesErr = err.Error()
		w.activitiesCheckedAt = time.Now().Unix()
		w.externalActiveItem = nil
		w.externalStartedAt = 0
		w.lastErr = err.Error()
		w.mu.Unlock()
		if wasConn || firstFailure {
			slog.Warn("media server disconnected", "server_id", w.rec.ID, "error", err)
			w.bumpVersion(false)
		}
		return
	}
	sess, sessionsErr := w.adapter.Sessions(ctx)
	acts, actErr := w.adapter.Activities(ctx)
	w.mu.Lock()
	firstConn := !w.connected
	actKnown := actErr == nil
	changed := firstConn || w.sessionsKnown != (sessionsErr == nil) || w.activitiesKnown != actKnown || len(w.sessions) != len(sess) || len(w.activities) != len(acts)
	w.connected = true
	w.serverName = id.FriendlyName
	w.serverVersion = id.Version
	w.lastErr = ""
	w.sessions = sess
	w.sessionsKnown = sessionsErr == nil
	w.activitiesCheckedAt = time.Now().Unix()
	w.activitiesKnown = actKnown
	if actKnown {
		w.activities = acts
		w.activitiesErr = ""
	} else {
		w.activities = nil
		w.activitiesErr = actErr.Error()
	}
	hasCurrent := w.currentItem != nil
	w.mu.Unlock()
	if actErr != nil {
		slog.Warn("media server activity poll failed", "server_id", w.rec.ID, "error", actErr)
	}
	if firstConn {
		w.wake()
		slog.Info("connected to media server", "server_id", w.rec.ID, "name", id.FriendlyName, "version", id.Version, "url", w.rec.URL)
	}
	tableChanged := false
	if !hasCurrent && actKnown {
		var subs []string
		var picked *db.MediaItem
		for _, a := range acts {
			// Only heavy media analysis activities may populate externalActiveItem
			// or mark catalog rows active; downloads and library refreshes stay
			// visible in Plex activity telemetry without posing as analysis.
			if !isHeavyPlexActivity(a) || strings.TrimSpace(a.Subtitle) == "" {
				continue
			}
			subs = append(subs, a.Subtitle)
			if picked == nil {
				picked = w.db.FindItemByActivitySubtitle(w.rec.ID, a.Subtitle)
			}
		}
		w.mu.Lock()
		prevExtKey := ""
		if w.externalActiveItem != nil {
			prevExtKey = w.externalActiveItem.Key
		}
		if picked != nil {
			w.externalActiveItem = picked
			if prevExtKey != picked.Key {
				w.externalStartedAt = time.Now().Unix()
				changed = true
			}
		} else if w.externalActiveItem != nil {
			w.externalActiveItem = nil
			w.externalStartedAt = 0
			changed = true
		}
		w.mu.Unlock()
		tableChanged = w.db.SyncExternalActiveTitles(w.rec.ID, subs)
	} else {
		w.mu.Lock()
		w.externalActiveItem = nil
		w.externalStartedAt = 0
		w.mu.Unlock()
	}
	if tableChanged {
		w.bumpVersion(true)
	} else if changed || len(sess) > 0 || len(acts) > 0 {
		w.bumpVersion(false)
	}
}

func (w *ServerWorker) hasActiveAnalysis() bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if !w.activitiesKnown {
		return true
	}
	for _, a := range w.activities {
		if isHeavyPlexActivity(a) {
			return true
		}
	}
	return false
}

func (w *ServerWorker) abortCurrent(reason string) bool {
	w.mu.Lock()
	active := w.currentItem != nil
	if active {
		w.abortReason = reason
		if w.itemCancel != nil {
			w.itemCancel()
		}
	}
	w.mu.Unlock()
	if active {
		select {
		case w.abortCh <- struct{}{}:
		default:
		}
	}
	return active
}

func (w *ServerWorker) consumeAbortReason() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	r := w.abortReason
	w.abortReason = ""
	return r
}

func (w *ServerWorker) setDaemon(state, detail string) {
	w.mu.Lock()
	changed := w.daemonState != state || w.daemonDetail != detail
	w.daemonState = state
	w.daemonDetail = detail
	w.mu.Unlock()
	if changed {
		w.bumpVersion(false)
	}
}

func (w *ServerWorker) waitNext(d time.Duration) {
	if d <= 0 {
		return
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-w.stopCh:
	case <-w.wakeCh:
	case <-t.C:
	}
}

func inQuietHours(start, end, hour int) bool {
	if start == end {
		return false
	}
	if start < end {
		return hour >= start && hour < end
	}
	return hour >= start || hour < end
}
