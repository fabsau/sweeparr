package engine

import (
	"crypto/sha256"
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

func (w *ServerWorker) registerDemoUpload(item db.MediaItem) bool {
	cfg := w.getCfgSnapshot().Uploads
	if cfg == nil || !cfg.Enabled || len(cfg.Mappings) == 0 {
		return false
	}
	status := "queued"
	if item.Status != "complete" && cfg.Mappings[0].AnalysisMode != "none" {
		status = "waiting_scan"
	}
	hash := sha256.Sum256([]byte(item.Key))
	path := filepath.Join(cfg.Mappings[0].Source, fmt.Sprintf("%x.mkv", hash[:8]))
	added, err := w.db.AddUpload(w.rec.ID, db.UploadJob{ItemKey: item.Key, Title: item.Title, Library: item.Library, Path: path, Identity: "simulated:" + item.Key, Status: status, Bytes: item.Bytes})
	return err == nil && added
}

// Demo transfers operate only on database fixtures, even after editing arbitrary
// remote names, paths and policies. No rclone, downloader or filesystem is used.
func (w *ServerWorker) simulateTransfers() {
	w.releaseImportOnlyUploads(w.getCfgSnapshot().Uploads)
	w.NotifyUploads()
	for {
		select {
		case <-w.ctx.Done():
			return
		case <-w.uploadWake:
		}
		for w.ctx.Err() == nil {
			w.mu.RLock()
			paused := w.uploadPaused
			w.mu.RUnlock()
			if paused {
				break
			}
			job, err := w.db.AcquireUpload(w.rec.ID)
			if err != nil {
				break
			}
			total := max(job.Bytes, int64(100*1024*1024))
			for step := 0; step <= 10; step++ {
				w.mu.Lock()
				w.uploadActive = &activeUpload{ID: job.ID, Title: job.Title, Kind: job.Kind, TotalBytes: total, Progress: upload.Progress{Bytes: total * int64(step) / 10, Speed: float64(total) / 5}}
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
