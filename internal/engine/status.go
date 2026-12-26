package engine

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/media"
)

func (w *ServerWorker) GetStatus() map[string]any {
	w.mu.RLock()
	cfg, prefer := w.cfg, w.nextPickClass
	catVer := w.catalogVersion
	cachedVer := w.cachedCatalogVer
	discovered := append([]db.LibrarySummary(nil), w.discoveredLibs...)
	w.mu.RUnlock()

	if cachedVer != catVer {
		agg, libs, _ := w.db.GetAggregates(w.rec.ID)
		libs = mergeDiscoveredLibraries(libs, discovered)
		prioCount := w.db.PriorityCount(w.rec.ID)
		nextUp, _, _ := w.db.PickNextItemForClass(w.rec.ID, cfg, prefer)
		w.mu.Lock()
		w.cachedAgg = agg
		w.cachedLibs = libs
		w.cachedNextUp = nextUp
		w.cachedPrioCount = prioCount
		w.cachedCatalogVer = catVer
		w.mu.Unlock()
	}

	usedBytes, activeParts, nextRel := w.db.UsedBudgetBytes(w.rec.ID)
	scanSummary := w.db.GetScanSummary(w.rec.ID)
	pendingTriggers := w.ListPendingArrTriggers()
	uploads := w.UploadState()
	arrState := w.ArrState()
	analysisSlot, _ := w.db.GetAnalysisReservation(w.rec.ID)

	w.mu.RLock()
	defer w.mu.RUnlock()
	agg := w.cachedAgg
	libs := w.cachedLibs
	nextUp := w.cachedNextUp
	prioCount := w.cachedPrioCount
	transcodes := 0
	for _, s := range w.sessions {
		if s.Transcoding {
			transcodes++
		}
	}
	budgetBytes := int64(w.cfg.DriveBudgetGiB * gib)
	budgetPct := 0.0
	if budgetBytes > 0 {
		budgetPct = float64(usedBytes) / float64(budgetBytes) * 100.0
	}
	activeItem := w.currentItem
	activeStartedAt := w.currentStartedAt
	externalActive := false
	if activeItem == nil && w.externalActiveItem != nil {
		activeItem = w.externalActiveItem
		activeStartedAt = w.externalStartedAt
		externalActive = true
	}
	daemonState, daemonDetail := w.daemonState, w.daemonDetail
	if !w.connected && w.lastErr != "" {
		daemonState, daemonDetail = "disconnected", "Media server is offline"
	}
	visibleConfig := w.cfg
	visibleConfig.Uploads = nil
	visibleConfig.Arr = nil
	visibleConfig.PreviewProvider = nil
	previewProvider := w.cfg.PreviewProvider.Enabled()
	previewProviderName := config.PreviewProviderPlex
	if previewProvider {
		previewProviderName = config.PreviewProviderMPG
	}
	return map[string]any{
		"server": ServerSummary{
			ID:         w.rec.ID,
			Name:       w.rec.Name,
			Kind:       w.rec.Kind,
			URL:        w.rec.URL,
			SSLVerify:  w.rec.SSLVerify,
			Enabled:    w.rec.Enabled,
			Connected:  w.connected,
			ServerName: w.serverName,
			Version:    w.serverVersion,
		},
		"version":         w.version,
		"catalog_version": w.catalogVersion,
		"uploads":         uploads,
		"arr":             arrState,
		"daemon": map[string]any{
			"state":                   daemonState,
			"detail":                  daemonDetail,
			"paused":                  w.cfg.Paused,
			"paused_until":            w.cfg.PausedUntil,
			"indexing":                w.indexing,
			"index_progress":          map[string]any{"done": w.indexDone, "total": w.indexTotal, "library": w.indexLib},
			"priority_queue_size":     prioCount,
			"next_up":                 nextUp,
			"current_item":            activeItem,
			"current_item_started_at": activeStartedAt,
			"external_active":         externalActive,
			"scan_summary":            scanSummary,
			"pending_triggers":        pendingTriggers,
			"analysis_slot":           analysisSlot,
			"preview_provider":        previewProviderName,
		},
		"plex": map[string]any{
			"connected":             w.connected,
			"server_name":           w.serverName,
			"version":               w.serverVersion,
			"error":                 w.lastErr,
			"active_streams":        len(w.sessions),
			"streams_available":     w.connected && w.sessionsKnown,
			"active_transcodes":     transcodes,
			"sessions":              w.sessions,
			"activities":            len(w.activities),
			"activities_known":      w.activitiesKnown,
			"activities_error":      w.activitiesErr,
			"activities_checked_at": w.activitiesCheckedAt,
			"activity_list":         w.activities,
			"metadata_latency_ms":   w.metadataLatency, "metadata_checked": w.metadataChecked, "metadata_ok": w.metadataOK,
		},
		"drive_budget": map[string]any{
			"used_bytes":           usedBytes,
			"budget_bytes":         budgetBytes,
			"used_gib":             math.Round(float64(usedBytes)/gib*100) / 100,
			"budget_gib":           w.cfg.DriveBudgetGiB,
			"percent":              math.Round(budgetPct*10) / 10,
			"window_hours":         w.cfg.DriveWindowHours,
			"active_parts":         activeParts,
			"next_release_seconds": nextRel,
		},
		"totals":              agg,
		"libraries":           activeLibraries(libs, w.cfg.EnabledLibraries),
		"available_libraries": libs,
		"config":              visibleConfig,
	}
}

func (w *ServerWorker) Pause(minutes int) {
	w.mu.Lock()
	w.cfg.Paused = true
	if minutes > 0 {
		w.cfg.PausedUntil = float64(time.Now().Add(time.Duration(minutes) * time.Minute).Unix())
	} else {
		w.cfg.PausedUntil = 0
	}
	w.daemonState = "paused"
	if w.currentItem != nil {
		w.daemonDetail = "Paused — finishing active Plex task"
	} else {
		w.daemonDetail = "Scanner paused by user"
	}
	_ = w.db.UpdateServerConfig(w.rec.ID, w.scannerSettings(w.cfg))
	w.mu.Unlock()
	w.db.AddEvent(w.rec.ID, "info", "control", "Scanner paused")
	w.wake()
	w.bumpVersion(false)
}

func (w *ServerWorker) Resume() {
	w.mu.Lock()
	w.cfg.Paused = false
	w.cfg.PausedUntil = 0
	_ = w.db.UpdateServerConfig(w.rec.ID, w.scannerSettings(w.cfg))
	w.mu.Unlock()
	w.db.AddEvent(w.rec.ID, "info", "control", "Scanner resumed")
	w.wake()
	w.bumpVersion(false)
}

func (w *ServerWorker) TriggerRefresh(full bool) {
	w.mu.Lock()
	w.refreshReq = true
	if full {
		w.fullRefresh = true
	}
	w.mu.Unlock()
	w.db.AddEvent(w.rec.ID, "info", "control", "Catalog sync queued")
	w.wake()
}

func (w *ServerWorker) TriggerStep() {
	w.mu.Lock()
	w.stepReq = true
	w.mu.Unlock()
	// Never cancel Plex activities started outside Sweeparr. Cancel only owned MPG work.
	ctx, cancel := context.WithTimeout(w.ctx, 5*time.Second)
	_ = w.cancelOwnedMPGJob(ctx)
	cancel()
	w.abortCurrent("skip")
	w.db.AddEvent(w.rec.ID, "info", "control", "Skip Current requested")
	w.wake()
}

func (w *ServerWorker) IgnoreCurrent() int64 {
	w.mu.RLock()
	cur := w.currentItem
	if cur == nil {
		cur = w.externalActiveItem
	}
	w.mu.RUnlock()
	if cur == nil {
		return 0
	}
	n, _ := w.db.SetSkip(w.rec.ID, []string{cur.Key}, true)
	w.abortCurrent("blocklist")
	w.db.AddEvent(w.rec.ID, "info", "control", "Blocklisted current item: "+cur.Title)
	w.bumpVersion(true)
	w.wake()
	return n
}

func (w *ServerWorker) UpdateConfig(cfg config.ScannerConfig, allowMediaMappings bool) (config.ScannerConfig, error) {
	clean := config.SanitizeScannerConfig(cfg)
	w.mu.Lock()
	clean.Uploads = w.cfg.Uploads
	clean.Arr = w.cfg.Arr
	clean.PreviewProvider = w.cfg.PreviewProvider
	clean.LibraryDiscoveryPending = w.cfg.LibraryDiscoveryPending
	clean.Paused = w.cfg.Paused
	clean.PausedUntil = w.cfg.PausedUntil
	if !allowMediaMappings {
		clean.PathMappings = w.cfg.PathMappings
	}
	changed := !slices.Equal(clean.EnabledLibraries, w.cfg.EnabledLibraries)
	var err error
	if changed {
		_, err = w.db.ReconcileLibraries(w.rec.ID, w.scannerSettings(clean), nil, nil)
	} else {
		err = w.db.UpdateServerConfig(w.rec.ID, w.scannerSettings(clean))
	}
	if err != nil {
		old := w.cfg
		w.mu.Unlock()
		w.db.AddEvent(w.rec.ID, "error", "config", "Could not save scanner settings")
		return old, err
	}
	w.cfg = clean
	if changed {
		w.refreshReq = true
	}
	w.mu.Unlock()
	if changed {
		w.pruneDisabledTriggers()
	}
	w.db.AddEvent(w.rec.ID, "info", "config", "Settings updated")
	w.wake()
	w.bumpVersion(true)
	return clean, nil
}

func (w *ServerWorker) TestConnection(ctx context.Context) (media.ServerIdentity, []media.Section, error) {
	id, err := w.adapter.Identity(ctx)
	if err != nil {
		return media.ServerIdentity{}, nil, err
	}
	secs, err := w.adapter.Sections(ctx)
	return id, secs, err
}

func (w *ServerWorker) CheckPlexSettings(ctx context.Context) ([]media.SettingsCheckRow, error) {
	return w.adapter.CheckServerSettings(ctx)
}

func (w *ServerWorker) FetchThumb(ctx context.Context, path string) ([]byte, string, error) {
	return w.adapter.FetchThumb(ctx, path)
}

func (w *ServerWorker) CancelActivity(ctx context.Context, uuid string) error {
	w.mu.Lock()
	for _, d := range w.resDiag {
		if d.markerUUID == uuid {
			d.ambiguous = true
		}
	}
	w.mu.Unlock()
	return w.adapter.CancelActivity(ctx, uuid)
}

func (w *ServerWorker) CancelAllActivities(ctx context.Context) (cancelled int, nonCancellable int, interrupted bool) {
	// Poll live activities from Plex for reporting only. Never cancel external Plex work.
	acts, err := w.adapter.Activities(ctx)
	if err != nil {
		w.mu.RLock()
		acts = w.activities
		w.mu.RUnlock()
	}
	nonCancellable = len(acts)
	if w.cancelOwnedMPGJob(ctx) {
		cancelled++
	}
	interrupted = w.abortCurrent("interrupt")
	// Pause the scanner so interrupting doesn't immediately launch the next item
	w.Pause(0)
	return cancelled, nonCancellable, interrupted
}

func (w *ServerWorker) ScanLibrary(library string) int {
	w.mu.RLock()
	enabled := w.cfg.EnabledLibraries
	w.mu.RUnlock()
	if len(enabled) == 0 || (library != "" && !slices.Contains(enabled, library)) {
		return 0
	}
	n, _ := w.db.EnqueueLibrary(w.rec.ID, library, enabled)
	w.Resume()
	w.bumpVersion(true)
	return n
}

func (w *ServerWorker) ListLibraries() []db.LibrarySummary {
	_, libs, _ := w.db.GetAggregates(w.rec.ID)
	w.mu.RLock()
	discovered := append([]db.LibrarySummary(nil), w.discoveredLibs...)
	w.mu.RUnlock()
	return activeLibraries(mergeDiscoveredLibraries(libs, discovered), w.getCfgSnapshot().EnabledLibraries)
}

// CheckPathAccess verifies whether the container can stat and read a remote media file path
// after applying configured path_mappings, reporting container UID/GID and accessibility.
func (w *ServerWorker) CheckPathAccess(remotePath string, overrideMappings []config.PathMapping) map[string]any {
	if w.demoMode {
		mappings := overrideMappings
		if len(mappings) == 0 {
			mappings = w.getCfgSnapshot().PathMappings
		}
		if remotePath == "" {
			remotePath = "/demo/media/sample.mkv"
		}
		return map[string]any{"ok": true, "exists": true, "readable": true, "remote_path": remotePath, "local_path": translatePath(remotePath, mappings), "uid": 1000, "gid": 1000, "simulated": true}
	}

	w.mu.RLock()
	savedMappings := w.cfg.PathMappings
	w.mu.RUnlock()
	mappings := savedMappings
	if len(overrideMappings) > 0 {
		mappings = overrideMappings
	}
	if remotePath == "" {
		page, err := w.db.QueryItems(db.ItemQuery{ServerID: w.rec.ID, Page: 1, PageSize: 20})
		if err == nil {
			for _, it := range page.Items {
				if len(it.FileParts) > 0 && it.FileParts[0].Path != "" {
					remotePath = it.FileParts[0].Path
					break
				}
			}
		}
	}
	uid := os.Getuid()
	gid := os.Getgid()
	if remotePath == "" {
		return map[string]any{
			"ok":    false,
			"uid":   uid,
			"gid":   gid,
			"error": "No media file paths indexed yet; enter a sample remote path to test",
		}
	}
	localPath := translatePath(remotePath, mappings)
	res := map[string]any{
		"ok": false, "exists": false, "readable": false,
		"remote_path": remotePath, "local_path": localPath, "uid": uid, "gid": gid,
	}
	rootPath, relativePath := mediaCheckRoot(localPath, savedMappings)
	if rootPath == "" {
		res["error"] = "The path must be inside a saved local media mapping"
		return res
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		res["error"] = err.Error()
		return res
	}
	defer root.Close()

	info, err := root.Stat(relativePath)
	if err != nil {
		res["error"] = err.Error()
		return res
	}
	res["exists"] = true
	if !info.Mode().IsRegular() {
		res["error"] = "The path must refer to a regular media file"
		return res
	}

	// Nonblocking open avoids hanging if the file is replaced with a FIFO.
	file, err := root.OpenFile(relativePath, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		res["error"] = err.Error()
		return res
	}
	defer file.Close()
	info, err = file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		res["error"] = "Unable to inspect a regular media file at this path"
		return res
	}
	res["ok"] = true
	res["readable"] = true
	res["size"] = info.Size()
	res["mod_time"] = info.ModTime().Unix()
	return res
}

func mediaCheckRoot(localPath string, mappings []config.PathMapping) (rootPath, relativePath string) {
	if !filepath.IsAbs(localPath) {
		return "", ""
	}
	for _, mapping := range mappings {
		if !filepath.IsAbs(mapping.Local) {
			continue
		}
		root := filepath.Clean(mapping.Local)
		if root == string(filepath.Separator) {
			continue
		}
		rel, err := filepath.Rel(root, localPath)
		if err == nil && rel != "." && filepath.IsLocal(rel) && len(root) > len(rootPath) {
			rootPath, relativePath = root, rel
		}
	}
	return rootPath, relativePath
}

// RunCleanup prunes expired logs and history according to configured retention settings.
func (w *ServerWorker) RunCleanup() (eventsDeleted, historyDeleted int64) {
	w.mu.RLock()
	cfg := w.cfg
	w.mu.RUnlock()
	if cfg.Uploads != nil && cfg.Uploads.Enabled && cfg.HistoryRetentionDays > 0 {
		w.db.PruneUploads(w.rec.ID, time.Now().AddDate(0, 0, -cfg.HistoryRetentionDays).Unix())
	}
	evDel, histDel := w.db.PruneRetention(w.rec.ID, cfg.LogRetentionDays, cfg.HistoryRetentionDays, cfg.MaxLogRows)
	if evDel > 0 || histDel > 0 {
		w.db.AddEvent(w.rec.ID, "info", "config", fmt.Sprintf("Retention cleanup removed %d log(s) and %d history row(s)", evDel, histDel))
		w.bumpVersion(true)
	}
	return evDel, histDel
}

// IngestItem inspects a single media item directly from the media server (e.g. from a Plex library.new webhook),
// upserts it into SQLite, and queues it for analysis if any enabled capabilities are missing.
var ErrLibraryDenied = errors.New("library access denied for this API key")

func (w *ServerWorker) IngestItem(ctx context.Context, ratingKey, library string, allow ...func(string) bool) (*db.MediaItem, bool, error) {
	w.mu.RLock()
	cfg := w.cfg
	w.mu.RUnlock()
	disabledMap := w.db.GetDisabledCapsMap(w.rec.ID)
	capModesMap := w.db.GetCapModesMap(w.rec.ID)
	it, err := w.inspectItem(ctx, ratingKey, library, media.InspectOptions{
		VerifyChapters: itemWantsChapters(library, "", cfg, disabledMap[library], capModesMap[library]),
	})
	if err != nil {
		return nil, false, err
	}
	if it == nil {
		return nil, false, nil
	}
	if len(allow) > 0 && allow[0] != nil && !allow[0](it.Library) {
		return nil, false, ErrLibraryDenied
	}
	st, miss := evaluateItemStatus(*it, cfg, disabledMap[it.Library], capModesMap[it.Library])
	it.Status = st
	it.Missing = miss
	if err := w.storeEnabledItems([]db.MediaItem{*it}); err != nil {
		return it, false, err
	}
	queued := false
	if st != "complete" {
		if n, _ := w.db.EnqueueKeysBy(w.rec.ID, []string{it.Key}, cfg.WebhookPrioritizeTop, "system", "webhook"); n > 0 {
			queued = true
			it.Queued = true
		}
		if cfg.WebhookHoldSeconds > 0 {
			holdUntil := time.Now().Unix() + int64(cfg.WebhookHoldSeconds)
			_ = w.db.SetItemHoldUntil(w.rec.ID, it.Key, holdUntil)
			w.db.AddEvent(w.rec.ID, "info", "webhook", fmt.Sprintf("Ingested & held for %ds: %s", cfg.WebhookHoldSeconds, it.Title))
		} else {
			w.db.AddEvent(w.rec.ID, "info", "webhook", "Ingested and queued item: "+it.Title)
		}
		w.wake()
	} else {
		w.db.AddEvent(w.rec.ID, "info", "webhook", "Ingested item (already complete): "+it.Title)
	}
	w.bumpVersion(true)
	return it, queued, nil
}

// CurrentItemKey supplies the activity projection without rebuilding status telemetry.
func (w *ServerWorker) CurrentItemKey() string {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.currentItem != nil {
		return w.currentItem.Key
	}
	return ""
}
