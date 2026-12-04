package engine

import (
	"fmt"
	"path/filepath"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
)

func (w *ServerWorker) QueueUploadBacklog() bool {
	w.mu.Lock()
	cfg := w.cfg
	if w.ctx.Err() != nil || w.uploadBackfill || cfg.DryRun || cfg.Uploads == nil || !cfg.Uploads.Enabled {
		w.mu.Unlock()
		return false
	}
	w.uploadBackfill = true
	w.work.Go(func() { w.queueUploadBacklog(cfg) })
	w.mu.Unlock()
	w.bumpVersion(false)
	return true
}

func (w *ServerWorker) queueUploadBacklog(cfg config.ScannerConfig) {
	defer func() {
		w.mu.Lock()
		w.uploadBackfill = false
		w.mu.Unlock()
		w.NotifyUploads()
		w.bumpVersion(true)
	}()
	var cursor string
	var added int
	for {
		select {
		case <-w.stopCh:
			return
		default:
		}
		candidates, err := w.db.UploadCandidates(w.rec.ID, cursor)
		if err != nil {
			w.db.AddEvent(w.rec.ID, "error", "upload", "Could not read the catalog for upload backlog")
			return
		}
		if len(candidates) == 0 {
			break
		}
		var queue []string
		for _, item := range candidates {
			if w.checkBackfillItem(item, cfg) {
				added++
				if item.Status != "complete" {
					queue = append(queue, item.Key)
				}
			}
			cursor = item.Key
		}
		if len(queue) > 0 {
			_, _ = w.db.EnqueueKeysBy(w.rec.ID, queue, false, "system", "upload backlog")
		}
	}
	w.db.AddEvent(w.rec.ID, "info", "upload", fmt.Sprintf("Local backlog checked; found %d catalog items with new upload jobs", added))
	w.wake()
}

func (w *ServerWorker) checkBackfillItem(item db.MediaItem, cfg config.ScannerConfig) bool {
	if w.demoMode {
		return w.registerDemoUpload(item)
	}
	parts := make(map[string]struct{}, len(item.Parts))
	for _, name := range item.Parts {
		parts[filepath.ToSlash(filepath.Clean(name))] = struct{}{}
	}
	locks, _ := lockArrFiles(cfg, parts)
	for _, entry := range locks {
		defer entry.file.Close()
	}
	_, added := w.registerUploads(item, locks, cfg.Uploads)
	return added > 0
}
