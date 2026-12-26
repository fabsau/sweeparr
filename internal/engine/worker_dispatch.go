package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/media"
)

func (w *ServerWorker) scanLoop() {
	if n, err := w.db.ReconcileWaitingChapterItems(w.rec.ID); err == nil && n > 0 {
		w.db.AddEvent(w.rec.ID, "info", "scan", fmt.Sprintf("Queued %d waiting item(s) for bounded chapter state reconciliation", n))
	}
	if initCfg := w.getCfgSnapshot(); initCfg.Uploads != nil && initCfg.Uploads.Enabled {
		if n, err := w.db.ReconcileFutureUploadAges(w.rec.ID, initCfg.Uploads.MinAgeSeconds); err == nil && n > 0 {
			w.db.AddEvent(w.rec.ID, "info", "upload", fmt.Sprintf("Normalized future mtime schedule on %d upload job(s)", n))
			w.NotifyUploads()
		}
	}
	lastRefresh := time.Time{}
	lastFullSync := time.Now()
	lastCleanup := time.Time{}
	lastRecovery := time.Time{}
	for {
		select {
		case <-w.stopCh:
			return
		default:
		}

		w.mu.RLock()
		cfg := w.cfg
		needDelta := cfg.CatalogRefreshMinutes > 0 && time.Since(lastRefresh) >= time.Duration(cfg.CatalogRefreshMinutes)*time.Minute
		needFull := cfg.FullSyncIntervalHours > 0 && time.Since(lastFullSync) >= time.Duration(cfg.FullSyncIntervalHours)*time.Hour
		needRefresh := !w.indexing && (w.refreshReq || needDelta || needFull)
		full := w.fullRefresh || needFull
		step := w.stepReq
		w.mu.RUnlock()

		if time.Since(lastCleanup) >= 6*time.Hour {
			w.db.PruneRetention(w.rec.ID, cfg.LogRetentionDays, cfg.HistoryRetentionDays, cfg.MaxLogRows)
			lastCleanup = time.Now()
		}

		w.mu.RLock()
		offline := !w.connected && w.lastErr != "" || time.Now().Before(w.plexRetryAt)
		w.mu.RUnlock()
		if offline {
			w.waitNext(15 * time.Second)
			continue
		}

		// Always reconcile any durable analysis reservation first so restarts and
		// long-running jobs update cleanly before considering new dispatches.
		hadRes, _ := w.db.GetAnalysisReservation(w.rec.ID)
		w.reconcileReservation(w.ctx, cfg)
		if res, _ := w.db.GetAnalysisReservation(w.rec.ID); res != nil {
			w.setDaemon("scanning", fmt.Sprintf("Active %s analysis (%s): %s", res.Provider, res.Capability, res.Lifecycle))
			w.waitNext(w.reservationPollDelay(res, w.now()))
			continue
		}
		if hadRes != nil && cfg.InterItemDelaySeconds > 0 {
			w.waitNext(time.Duration(cfg.InterItemDelaySeconds) * time.Second)
			continue
		}

		if needRefresh {
			w.startCatalogSync(full)
			lastRefresh = time.Now()
			if full {
				lastFullSync = time.Now()
			}
		}

		if cfg.Paused && cfg.PausedUntil > 0 && float64(time.Now().Unix()) >= cfg.PausedUntil {
			w.Resume()
			cfg.Paused = false
		}

		if cfg.Paused && !step {
			w.setDaemon("paused", "Scanner paused by user")
			w.waitNext(15 * time.Second)
			continue
		}

		if (cfg.PauseOnActiveStreams || cfg.HoldPlayingItems) && !step {
			w.mu.RLock()
			sess := w.sessions
			sessionsKnown := w.sessionsKnown
			w.mu.RUnlock()
			if !sessionsKnown {
				sessCtx, cancel := context.WithTimeout(w.ctx, 8*time.Second)
				freshSess, sessErr := w.adapter.Sessions(sessCtx)
				cancel()
				w.mu.Lock()
				if sessErr == nil {
					w.sessions = freshSess
					w.sessionsKnown = true
					sess = freshSess
					sessionsKnown = true
				} else {
					w.sessions = nil
					w.sessionsKnown = false
				}
				w.mu.Unlock()
			}
			if !sessionsKnown {
				w.setDaemon("paused_streams", "Paused: playback status unavailable")
				w.waitNext(10 * time.Second)
				continue
			}
			if cfg.PauseOnActiveStreams {
				active := len(sess)
				if cfg.PauseOnTranscodesOnly {
					active = 0
					for _, s := range sess {
						if s.Transcoding {
							active++
						}
					}
				}
				if active >= cfg.MaxActiveStreams {
					w.setDaemon("paused_streams", fmt.Sprintf("Paused: %d active stream(s)", active))
					w.waitNext(10 * time.Second)
					continue
				}
			}
		}

		if cfg.QuietHoursEnabled && !step && inQuietHours(cfg.QuietHoursStart, cfg.QuietHoursEnd, time.Now().Hour()) {
			w.setDaemon("quiet_hours", fmt.Sprintf("Quiet hours active (%02d:00–%02d:00)", cfg.QuietHoursStart, cfg.QuietHoursEnd))
			w.waitNext(30 * time.Second)
			continue
		}

		w.mu.RLock()
		preferClass := w.nextPickClass
		w.mu.RUnlock()
		// Existing waiting uploads also need recovery in webhook-only mode.
		if !cfg.DryRun && !w.demoMode && cfg.Uploads != nil && cfg.Uploads.Enabled && time.Since(lastRecovery) >= 10*time.Minute {
			lastRecovery = time.Now()
			if err := w.db.RecheckParkedImports(w.rec.ID, lastRecovery.Unix()); err != nil {
				w.db.AddEvent(w.rec.ID, "warning", "upload", "Could not schedule parked files for verification")
			}
		}
		item, pickedClass, err := w.db.PickNextItemForClass(w.rec.ID, cfg, preferClass)
		if err != nil {
			w.setDaemon("error", "Could not read the scan queue")
			w.db.AddEvent(w.rec.ID, "error", "scan", "Could not read the scan queue: "+err.Error())
			w.waitNext(20 * time.Second)
			continue
		}
		if item == nil {
			detail := "No scans due"
			if len(cfg.EnabledLibraries) == 0 {
				detail = "No libraries enabled"
			} else if count := w.db.UploadSummary(w.rec.ID).Waiting; count > 0 {
				detail = fmt.Sprintf("No scans due. %d upload(s) still waiting for analysis", count)
			}
			w.setDaemon("idle", detail)
			w.waitNext(20 * time.Second)
			continue
		}
		w.mu.Lock()
		if pickedClass == "publication" {
			w.nextPickClass = "scan"
		} else {
			w.nextPickClass = "publication"
		}
		w.mu.Unlock()

		// Single-slot coordination gates every heavy dispatch inside requestMissing.
		// Allow read-only inspection so already-verified files can still complete.
		w.mu.Lock()
		w.stepReq = false
		w.mu.Unlock()

		if cfg.HoldPlayingItems && !step {
			if holdReason := w.checkItemInUse(item, cfg); holdReason != "" {
				holdSec := int64(60)
				if cfg.WebhookHoldSeconds > 60 {
					holdSec = int64(cfg.WebhookHoldSeconds)
				}
				_ = w.db.SetItemHoldUntil(w.rec.ID, item.Key, time.Now().Unix()+holdSec)
				w.db.AddEvent(w.rec.ID, "info", "scan", fmt.Sprintf("Held %s (%s)", item.Title, holdReason))
				w.bumpVersion(true)
				w.waitNext(5 * time.Second)
				continue
			}
		}

		// Verified local files on disk (e.g. NVMe upload staging) consume 0 bytes of
		// cloud Drive download quota and must never be blocked or deferred by Drive budget.
		if !w.isItemLocalOnDisk(item, cfg) {
			budgetBytes := int64(cfg.DriveBudgetGiB * gib)
			if item.Bytes > budgetBytes {
				// Allow pure metadata-only completion even when the item exceeds total Drive budget.
				if w.tryCompleteMetadataOnly(item, cfg) {
					continue
				}
				_ = w.db.MarkItemResult(w.rec.ID, item.Key, "blocked", item.Attempts, 0, "Item exceeds Drive budget", item.Missing)
				w.db.AddEvent(w.rec.ID, "error", "budget", fmt.Sprintf("Blocked %s: exceeds Drive budget", item.Title))
				w.bumpVersion(true)
				continue
			}
			used, _, nextRel := w.db.UsedBudgetBytes(w.rec.ID)
			incBytes := w.db.UnreservedBytes(w.rec.ID, item.Parts, item.Bytes)
			if used+incBytes > budgetBytes && !step {
				// 1. Allow pure metadata-only completion without charging payload budget.
				if w.tryCompleteMetadataOnly(item, cfg) {
					continue
				}
				// 2. Bounded fairness: if a smaller fitting item exists, run it instead of stalling,
				// re-applying item-level playback hold guards to the selected follower.
				if remaining := budgetBytes - used; remaining > 0 {
					if fitting, fErr := w.db.PickNextFittingItem(w.rec.ID, cfg, remaining); fErr == nil && fitting != nil && fitting.Key != item.Key {
						if cfg.HoldPlayingItems {
							if holdReason := w.checkItemInUse(fitting, cfg); holdReason != "" {
								holdSec := int64(60)
								if cfg.WebhookHoldSeconds > 60 {
									holdSec = int64(cfg.WebhookHoldSeconds)
								}
								_ = w.db.SetItemHoldUntil(w.rec.ID, fitting.Key, time.Now().Unix()+holdSec)
								w.db.AddEvent(w.rec.ID, "info", "scan", fmt.Sprintf("Held %s (%s)", fitting.Title, holdReason))
								w.bumpVersion(true)
								w.waitNext(5 * time.Second)
								continue
							}
						}
						item = fitting
					} else {
						w.setDaemon("budget_wait", fmt.Sprintf("Drive budget full — next slot in %ds", nextRel))
						w.waitNext(30 * time.Second)
						continue
					}
				} else {
					w.setDaemon("budget_wait", fmt.Sprintf("Drive budget full — next slot in %ds", nextRel))
					w.waitNext(30 * time.Second)
					continue
				}
			}
		}

		w.processItem(item, cfg)
		if res, _ := w.db.GetAnalysisReservation(w.rec.ID); res != nil {
			w.waitNext(w.reservationPollDelay(res, w.now()))
		} else {
			w.waitNext(time.Duration(cfg.InterItemDelaySeconds) * time.Second)
		}
	}
}

// isItemLocalOnDisk returns true when uploads are enabled and every file part of
// the item is confirmed to exist locally under a configured upload source mapping.
func (w *ServerWorker) isItemLocalOnDisk(item *db.MediaItem, cfg config.ScannerConfig) bool {
	if w.demoMode || item == nil || len(item.FileParts) == 0 || cfg.Uploads == nil || !cfg.Uploads.Enabled {
		return false
	}
	for _, part := range item.FileParts {
		if strings.TrimSpace(part.Path) == "" {
			return false
		}
		localPath := normalizeArrPath(part.Path, cfg.PathMappings)
		mapping, relative := uploadMapping(cfg.Uploads, localPath)
		if mapping == nil || relative == "" {
			return false
		}
		root, err := os.OpenRoot(mapping.Source)
		if err != nil {
			return false
		}
		info, err := root.Lstat(filepath.FromSlash(relative))
		_ = root.Close()
		if err != nil || !info.Mode().IsRegular() || part.Size <= 0 || info.Size() != part.Size {
			return false
		}
	}
	return true
}

// tryCompleteMetadataOnly performs a read-only metadata check when the Drive
// budget is full so items already complete in Plex can finish without any heavy
// payload read or TriggerAnalyze call.
func (w *ServerWorker) tryCompleteMetadataOnly(item *db.MediaItem, cfg config.ScannerConfig) bool {
	if item == nil || item.RatingKey == "" {
		return false
	}
	// Items with waiting uploads require full locked-file, ownership, and
	// pre-upload verification — never spin in metadata-only completion.
	if uploads, err := w.db.UploadsForScan(w.rec.ID, item.Key); err != nil || len(uploads) > 0 {
		return false
	}
	disabled := w.db.GetDisabledCapsMap(w.rec.ID)[item.Library]
	modes := w.db.GetCapModesMap(w.rec.ID)[item.Library]
	inspectCtx, cancel := context.WithTimeout(w.ctx, 15*time.Second)
	updated, err := w.inspectItem(inspectCtx, item.RatingKey, item.Library, media.InspectOptions{
		VerifyChapters: itemWantsChapters(item.Library, item.Kind, cfg, disabled, modes),
	})
	cancel()
	if err != nil || updated == nil || updated.RatingKey != item.RatingKey || updated.Key != item.Key {
		return false
	}
	updated.Status, updated.Missing = evaluateItemStatus(*updated, cfg, disabled, modes)
	if len(updated.Missing) != 0 {
		return false
	}
	_ = w.db.RefreshItem(w.rec.ID, *updated)
	_ = w.db.MarkItemResult(w.rec.ID, item.Key, "complete", item.Attempts, 0, "", []string{})
	w.db.AddEvent(w.rec.ID, "info", "scan", fmt.Sprintf("Completed %s (%s)", updated.Title, updated.Library))
	w.bumpVersion(true)
	return true
}
