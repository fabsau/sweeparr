package engine

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
)

func (w *ServerWorker) QueueUploadBacklog() bool { return w.queueReconciliation(false) }
func (w *ServerWorker) startReconciliation()     { w.queueReconciliation(true) }
func (w *ServerWorker) queueReconciliation(automatic bool) bool {
	w.mu.Lock()
	cfg := w.cfg
	if w.ctx.Err() != nil || w.uploadBackfill || cfg.DryRun || cfg.Uploads == nil || !cfg.Uploads.Enabled {
		w.mu.Unlock()
		return false
	}
	if automatic && (w.demoMode || cfg.Uploads.WebhookOnly || w.uploadPaused || !slices.ContainsFunc(cfg.Uploads.Mappings, automaticMapping)) {
		w.mu.Unlock()
		return false
	}
	w.uploadBackfill = true
	w.work.Go(func() { w.reconcileCatalog(cfg, automatic) })
	w.mu.Unlock()
	w.bumpVersion(false)
	return true
}

// Record every eligible local version, including a single local upgrade
// alongside an older remote edition. The scanner still refuses to use
// item-wide evidence to release a multi-part upload.
func automaticCandidate(item db.MediaItem, cfg config.ScannerConfig) bool {
	if len(item.FileParts) == 0 || !slices.Contains(cfg.EnabledLibraries, item.Library) {
		return false
	}
	for _, part := range item.FileParts {
		m, _ := uploadMapping(cfg.Uploads, normalizeArrPath(part.Path, cfg.PathMappings))
		if m != nil && automaticMapping(*m) {
			return true
		}
	}
	return false
}
func automaticMapping(m config.UploadMapping) bool {
	return m.AnalysisMode == "required" && m.VerifiedRemoteMount == "" && m.AfterUploadTask == ""
}
func (w *ServerWorker) reconcileCatalog(cfg config.ScannerConfig, automatic bool) {
	defer func() {
		w.mu.Lock()
		w.uploadBackfill = false
		w.mu.Unlock()
		w.NotifyUploads()
		w.bumpVersion(true)
	}()
	if automatic {
		if err := w.db.RecheckParkedImports(w.rec.ID, time.Now().Unix()); err != nil {
			w.db.AddEvent(w.rec.ID, "warning", "upload", "Could not schedule parked files for verification")
		}
	}
	var pending []string
	var cursor string
	var added int
	for {
		select {
		case <-w.stopCh:
			return
		default:
		}
		current := w.getCfgSnapshot()
		if current.Uploads != cfg.Uploads || current.DryRun {
			return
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
			cursor = item.Key
			if automatic {
				if !automaticCandidate(item, cfg) {
					continue
				}
			}
			addedNow, observing := w.observeBackfillItemMode(item, cfg, automatic)
			if observing {
				pending = append(pending, item.Key)
			}
			if addedNow {
				added++
				if w.uploadNeedsAnalysis(item, cfg) {
					queue = append(queue, item.Key)
				}
			}
		}
		if len(queue) > 0 {
			_, _ = w.db.EnqueueKeysBy(w.rec.ID, queue, false, "system", "upload backlog")
		}
	}
	if len(pending) > 0 {
		select {
		case <-w.stopCh:
			return
		case <-time.After(time.Duration(cfg.Uploads.StabilityWindow()+1) * time.Second):
		}
		for _, key := range pending {
			if w.ctx.Err() != nil || w.getCfgSnapshot().Uploads != cfg.Uploads {
				return
			}
			item, err := w.db.GetItem(w.rec.ID, key)
			if err != nil || item == nil || item.Skipped {
				continue
			}
			if automatic {
				if !automaticCandidate(*item, cfg) {
					continue
				}
			}
			if ok, _ := w.observeBackfillItemMode(*item, cfg, automatic); ok {
				added++
				if w.uploadNeedsAnalysis(*item, cfg) {
					_, _ = w.db.EnqueueKeysBy(w.rec.ID, []string{key}, false, "system", "upload backlog")
				}
			}
		}
	}
	if !automatic || added > 0 {
		w.db.AddEvent(w.rec.ID, "info", "upload", fmt.Sprintf("Local backlog checked; found %d catalog items with new upload jobs", added))
	}
	w.wake()
}

func (w *ServerWorker) observeBackfillItem(item db.MediaItem, cfg config.ScannerConfig) (bool, bool) {
	return w.observeBackfillItemMode(item, cfg, false)
}

func (w *ServerWorker) observeBackfillItemMode(item db.MediaItem, cfg config.ScannerConfig, automatic bool) (bool, bool) {
	if w.demoMode {
		return w.registerDemoUpload(item), false
	}
	parts := make(map[string]struct{}, len(item.FileParts))
	for _, name := range item.FileParts {
		if automatic {
			m, _ := uploadMapping(cfg.Uploads, normalizeArrPath(name.Path, cfg.PathMappings))
			if m == nil || !automaticMapping(*m) {
				continue
			}
		}
		parts[filepath.ToSlash(filepath.Clean(name.Path))] = struct{}{}
	}
	locks, _ := lockArrFiles(cfg, parts)
	for _, entry := range locks {
		defer entry.file.Close()
	}
	if len(locks) == 0 {
		return false, false
	}
	added, observing := false, false
	for name, lock := range locks {
		stable, err := w.db.StableImport(w.rec.ID, lock.local, uploadIdentity(lock.info), time.Now().Unix(), int64(cfg.Uploads.StabilityWindow()))
		if err != nil {
			continue
		}
		if !stable {
			observing = true
			continue
		}
		_, count, err := w.registerUploads(item, map[string]arrFileLock{name: lock}, cfg.Uploads)
		if err == nil && count > 0 {
			added = true
		}
	}
	return added, observing
}

func (w *ServerWorker) uploadNeedsAnalysis(item db.MediaItem, cfg config.ScannerConfig) bool {
	if w.demoMode && cfg.Uploads != nil && len(cfg.Uploads.Mappings) != 0 {
		return cfg.Uploads.Mappings[0].AnalysisMode != "none"
	}
	matched := false
	for _, part := range item.FileParts {
		mapping, _ := uploadMapping(cfg.Uploads, normalizeArrPath(part.Path, cfg.PathMappings))
		if mapping != nil {
			matched = true
			if mapping.AnalysisMode != "none" {
				return true
			}
		}
	}
	return !matched
}

type BacklogPreview struct {
	Files     int   `json:"files"`
	Bytes     int64 `json:"bytes"`
	Ambiguous int   `json:"ambiguous"`
	Busy      int   `json:"busy"`
}

// Preview is read-only. Actual reconciliation repeats the locks, identity,
// policy and stability checks. No file handles survive a page.
func (w *ServerWorker) PreviewBacklog(ctx context.Context) (BacklogPreview, error) {
	var result BacklogPreview
	cfg := w.getCfgSnapshot()
	if cfg.Uploads == nil || !cfg.Uploads.Enabled || cfg.DryRun {
		return result, fmt.Errorf("uploads disabled")
	}
	w.mu.Lock()
	if w.previewing {
		w.mu.Unlock()
		return result, fmt.Errorf("preview active")
	}
	w.previewing = true
	w.mu.Unlock()
	defer func() { w.mu.Lock(); w.previewing = false; w.mu.Unlock() }()
	cursor := ""
	seen := map[string]bool{}
	for {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		items, err := w.db.UploadCandidates(w.rec.ID, cursor)
		if err != nil || len(items) == 0 {
			return result, err
		}
		for _, item := range items {
			cursor = item.Key
			if err := ctx.Err(); err != nil {
				return result, err
			}
			if w.demoMode {
				if len(cfg.Uploads.Mappings) == 0 {
					continue
				}
				path := demoUploadPath(cfg.Uploads.Mappings[0].Source, item.Key)
				found, err := w.db.HasUploadVersion(w.rec.ID, path, "simulated:"+item.Key)
				if err != nil {
					return result, err
				}
				if !found {
					result.Files++
					result.Bytes += item.Bytes
				}
				continue
			}
			for _, part := range item.FileParts {
				name := filepath.ToSlash(filepath.Clean(part.Path))
				locks, busy := lockArrFiles(cfg, map[string]struct{}{name: {}})
				if busy {
					result.Busy++
				}
				for _, l := range locks {
					_ = l.file.Close()
					if seen[l.local] || l.info.Size() != part.Size {
						continue
					}
					if len(seen) >= 10000 {
						return result, fmt.Errorf("preview limit reached")
					}
					seen[l.local] = true
					found, err := w.db.HasUploadVersion(w.rec.ID, l.local, uploadIdentity(l.info))
					if err != nil {
						return result, err
					}
					if !found {
						result.Files++
						result.Bytes += part.Size
						if len(item.FileParts) > 1 {
							result.Ambiguous++
						}
					}
				}
			}
		}
	}
}
