package engine

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/upload"
)

func (w *ServerWorker) demoFileConfig(cfg config.ScannerConfig) config.ScannerConfig {
	if w.demoMode {
		cfg.Uploads = nil
	}
	return cfg
}

func demoUploadPath(root, key string) string {
	hash := sha256.Sum256([]byte(key))
	return filepath.Join(root, fmt.Sprintf("%x.mkv", hash[:8]))
}
func (w *ServerWorker) registerDemoUpload(item db.MediaItem) bool {
	cfg := w.getCfgSnapshot().Uploads
	if cfg == nil || !cfg.Enabled || len(cfg.Mappings) == 0 {
		return false
	}
	status := "queued"
	if item.Status != "complete" && cfg.Mappings[0].AnalysisMode != "none" {
		status = "waiting_scan"
	}
	path := demoUploadPath(cfg.Mappings[0].Source, item.Key)
	added, err := w.db.AddUpload(w.rec.ID, db.UploadJob{ItemKey: item.Key, Title: item.Title, Library: item.Library, Path: path, Identity: "simulated:" + item.Key, Status: status, Bytes: item.Bytes})
	return err == nil && added
}

// Demo transfers operate only on database fixtures, even after editing arbitrary
// remote names, paths and policies. No rclone, downloader or filesystem is used.
func (w *ServerWorker) simulateTransfers() {
	w.seedDemoAccountPools()
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	w.releaseImportOnlyUploads(w.getCfgSnapshot().Uploads)
	w.NotifyUploads()
	for {
		select {
		case <-w.ctx.Done():
			return
		case <-w.uploadWake:
		case <-ticker.C:
		}
		for w.ctx.Err() == nil {
			w.mu.RLock()
			paused := w.uploadPaused
			w.mu.RUnlock()
			if cfg := w.getCfgSnapshot().Uploads; paused || cfg == nil || !cfg.Enabled {
				break
			}
			job, err := w.db.AcquireUpload(w.rec.ID)
			if err != nil {
				break
			}
			cfg := w.getCfgSnapshot().Uploads
			account := ""
			if cfg != nil && len(cfg.Mappings) > 0 {
				pool := mappingAccountPool(cfg.Mappings[0])
				if job.Task != nil && len(job.Task.Targets) > 0 {
					pool = taskAccountPool(*job.Task, 0)
				}
				chosen, err := w.selectTransferAccount(cfg, pool, time.Now())
				if err != nil {
					var wait rateQuotaWait
					if errors.As(err, &wait) {
						_ = w.db.DeferUploadAccount(w.rec.ID, job.ID, wait.pool, err.Error(), wait.until.Unix())
					} else {
						_ = w.db.UpdateUpload(w.rec.ID, job.ID, "failed", "Simulated account state unavailable", 0)
					}
					continue
				}
				account = chosen
				execution := job.Execution
				if execution == nil {
					execution = &db.UploadExecution{}
				}
				if err := w.rememberTransferAccount(cfg, pool, account, job, execution); err != nil {
					_ = w.db.UpdateUpload(w.rec.ID, job.ID, "failed", err.Error(), 0)
					continue
				}
			}
			total := max(job.Bytes, int64(100*1024*1024))
			for step := 0; step <= 10; step++ {
				w.mu.Lock()
				w.uploadActive = &activeUpload{Account: account, ID: job.ID, Title: job.Title, Kind: job.Kind, TotalBytes: total, Progress: upload.Progress{Bytes: total * int64(step) / 10, Speed: float64(total) / 5}}
				w.mu.Unlock()
				w.bumpVersion(step == 0)
				timer := time.NewTimer(500 * time.Millisecond)
				select {
				case <-w.ctx.Done():
					timer.Stop()
					_ = w.db.UpdateUpload(w.rec.ID, job.ID, "retry", "Simulated operation interrupted", 0)
					return
				case <-timer.C:
				}
			}
			_ = w.db.UpdateUpload(w.rec.ID, job.ID, "uploaded", "Simulated operation completed; no external files were accessed", 0)
			w.mu.Lock()
			w.uploadActive = nil
			w.mu.Unlock()
			w.bumpVersion(true)
		}
	}
}
