package engine

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/media"
)

type ServerWorker struct {
	metadataLatency   int64
	metadataChecked   int64
	metadataOK        bool
	previewing        bool
	transferKey       [32]byte
	uploadRuleWindows map[string]uploadRuleWindow
	accountVersion    uint64
	db                *db.DB
	rec               db.ServerRecord
	adapter           media.Adapter

	mu                    sync.RWMutex
	cfg                   config.ScannerConfig
	daemonState           string
	daemonDetail          string
	connected             bool
	serverName            string
	serverVersion         string
	lastErr               string
	sessions              []media.SessionInfo
	sessionsKnown         bool
	uploadWake            chan struct{}
	uploadStarted         bool
	downloadLimitsStarted bool
	uploadActive          *activeUpload
	uploadPaused          bool
	uploadBackfill        bool
	arrOrchWake           chan struct{}
	arrOrchStarted        bool
	arrPaused             bool
	arrSyncing            bool
	arrHunting            bool
	arrCleaning           bool
	arrLastSyncAt         int64
	arrLastHuntMissingAt  int64
	arrLastHuntCutoffAt   int64
	arrLastCleanerAt      int64
	arrLastError          string
	arrInstStatus         map[string]ArrInstanceStatus
	arrRemovedDownloads   map[string]int64 // normalized "instance|downloadId" -> unix timestamp (recurring-loop guard)
	arrForceImportTries   map[string]int   // normalized "instance|downloadId" -> attempt count (bounded to 3)
	activities            []media.ActivityInfo
	activitiesKnown       bool
	activitiesErr         string
	activitiesCheckedAt   int64
	indexing              bool
	indexDone             int
	indexTotal            int
	indexLib              string
	version               int64
	catalogVersion        int64
	cachedCatalogVer      int64
	cachedAgg             db.Aggregates
	cachedLibs            []db.LibrarySummary
	discoveredLibs        []db.LibrarySummary
	cachedNextUp          *db.MediaItem
	cachedPrioCount       int
	refreshReq            bool
	fullRefresh           bool
	stepReq               bool
	consecFailures        int
	plexRetryAt           time.Time
	bulkRetryAt           time.Time
	seasonQuietWindow     time.Duration
	seasonMaxWait         time.Duration
	startDeadline         time.Duration
	verifyGrace           time.Duration
	lastVerifyMissing     map[string]int64
	coordMu               sync.Mutex
	currentItem           *db.MediaItem
	currentStartedAt      int64
	externalActiveItem    *db.MediaItem
	externalStartedAt     int64
	abortReason           string
	itemCancel            context.CancelFunc
	demoMode              bool

	wakeCh      chan struct{}
	abortCh     chan struct{}
	arrWakeCh   chan struct{}
	stopCh      <-chan struct{}
	ctx         context.Context
	cancel      context.CancelFunc
	work        sync.WaitGroup
	started     bool
	arrMu       sync.Mutex
	arrTriggers map[string]*PendingArrTrigger
	subMu       sync.Mutex
	subscribers map[chan struct{}]struct{}
}

func newServerWorker(database *db.DB, rec db.ServerRecord, adapter media.Adapter) *ServerWorker {
	database.ResetStaleActiveItems(rec.ID)
	ctx, cancel := context.WithCancel(context.Background())
	worker := &ServerWorker{
		db:                  database,
		rec:                 rec,
		adapter:             adapter,
		cfg:                 config.SanitizeScannerConfig(rec.Config),
		daemonState:         "starting",
		daemonDetail:        "Initializing scanner engine…",
		cachedCatalogVer:    -1,
		refreshReq:          true,
		wakeCh:              make(chan struct{}, 1),
		uploadWake:          make(chan struct{}, 1),
		arrOrchWake:         make(chan struct{}, 1),
		abortCh:             make(chan struct{}, 1),
		arrWakeCh:           make(chan struct{}, 1),
		stopCh:              ctx.Done(),
		ctx:                 ctx,
		cancel:              cancel,
		arrTriggers:         map[string]*PendingArrTrigger{},
		arrInstStatus:       map[string]ArrInstanceStatus{},
		arrRemovedDownloads: map[string]int64{},
		arrForceImportTries: map[string]int{},
		subscribers:         map[chan struct{}]struct{}{},
		seasonQuietWindow:   20 * time.Second,
		seasonMaxWait:       90 * time.Second,
		startDeadline:       45 * time.Second,
		verifyGrace:         15 * time.Second,
		lastVerifyMissing:   map[string]int64{},
	}
	if worker.cfg.Uploads != nil && worker.cfg.Uploads.Enabled {
		worker.uploadPaused = database.GetAppSetting(uploadPauseKey(rec.ID)) == "true"
	}
	if worker.cfg.Arr != nil && worker.cfg.Arr.Enabled {
		worker.arrPaused = database.GetAppSetting(arrPauseKey(rec.ID)) == "true"
	}
	worker.restoreArrTriggers()
	return worker
}

func (w *ServerWorker) Start() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.started || w.ctx.Err() != nil {
		return
	}
	w.started = true
	w.work.Go(w.telemetryLoop)
	w.work.Go(w.scanLoop)
	w.work.Go(w.arrLoop)
	if cfg := w.cfg.Uploads; cfg != nil && cfg.Enabled {
		w.uploadStarted = true
		if w.demoMode {
			w.work.Go(w.simulateTransfers)
		} else {
			w.work.Go(w.uploadLoop)
		}
		if !w.demoMode && len(cfg.DownloadClients) != 0 {
			w.downloadLimitsStarted = true
			w.work.Go(w.reconcileDownloadLimits)
		}
	}
	if arrCfg := w.cfg.Arr; arrCfg != nil && arrCfg.Enabled {
		w.arrOrchStarted = true
		w.work.Go(w.arrOrchestratorLoop)
	}
}

func (w *ServerWorker) stop() {
	w.mu.Lock()
	w.cancel()
	w.mu.Unlock()
}

func (w *ServerWorker) Stop() {
	w.stop()
	w.work.Wait()
}

func (w *ServerWorker) wake() {
	select {
	case w.wakeCh <- struct{}{}:
	default:
	}
}

func (w *ServerWorker) NotifyCatalogChanged() {
	w.bumpVersion(true)
}

func (w *ServerWorker) bumpVersion(catalog bool) {
	w.mu.Lock()
	w.version++
	if catalog {
		w.catalogVersion++
	}
	w.mu.Unlock()
	w.subMu.Lock()
	for ch := range w.subscribers {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	w.subMu.Unlock()
}

func (w *ServerWorker) Subscribe() (chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	w.subMu.Lock()
	w.subscribers[ch] = struct{}{}
	w.subMu.Unlock()
	return ch, func() {
		w.subMu.Lock()
		delete(w.subscribers, ch)
		w.subMu.Unlock()
	}
}

func (w *ServerWorker) Summary() ServerSummary {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return ServerSummary{
		ID:         w.rec.ID,
		Name:       w.rec.Name,
		Kind:       w.rec.Kind,
		URL:        w.rec.URL,
		SSLVerify:  w.rec.SSLVerify,
		Enabled:    w.rec.Enabled,
		Connected:  w.connected,
		ServerName: w.serverName,
		Version:    w.serverVersion,
	}
}

func (w *ServerWorker) telemetryLoop() {
	w.pollTelemetry()
	tk := time.NewTicker(4 * time.Second)
	defer tk.Stop()
	for {
		select {
		case <-w.stopCh:
			return
		case <-tk.C:
			w.pollTelemetry()
		}
	}
}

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
			if a.Subtitle != "" {
				subs = append(subs, a.Subtitle)
				if picked == nil && strings.HasPrefix(a.Type, "media.generate.") {
					picked = w.db.FindItemByActivitySubtitle(w.rec.ID, a.Subtitle)
				}
			}
		}
		if picked == nil && len(subs) > 0 {
			for _, sub := range subs {
				if p := w.db.FindItemByActivitySubtitle(w.rec.ID, sub); p != nil {
					picked = p
					break
				}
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

func (w *ServerWorker) scanLoop() {
	lastRefresh := time.Time{}
	lastFullSync := time.Now()
	lastCleanup := time.Time{}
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
		w.reconcileReservation(w.ctx, cfg)
		if res, _ := w.db.GetAnalysisReservation(w.rec.ID); res != nil {
			w.setDaemon("scanning", fmt.Sprintf("Active %s analysis (%s): %s", res.Provider, res.Capability, res.Lifecycle))
			w.waitNext(4 * time.Second)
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

		if cfg.PauseOnActiveStreams && !step {
			w.mu.RLock()
			sess := w.sessions
			w.mu.RUnlock()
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

		if cfg.QuietHoursEnabled && !step && inQuietHours(cfg.QuietHoursStart, cfg.QuietHoursEnd, time.Now().Hour()) {
			w.setDaemon("quiet_hours", fmt.Sprintf("Quiet hours active (%02d:00–%02d:00)", cfg.QuietHoursStart, cfg.QuietHoursEnd))
			w.waitNext(30 * time.Second)
			continue
		}

		item, err := w.db.PickNextItem(w.rec.ID, cfg)
		if err != nil || item == nil {
			w.setDaemon("idle", "All caught up — waiting for new or incomplete media")
			w.waitNext(20 * time.Second)
			continue
		}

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

		budgetBytes := int64(cfg.DriveBudgetGiB * gib)
		if item.Bytes > budgetBytes {
			_ = w.db.MarkItemResult(w.rec.ID, item.Key, "blocked", item.Attempts, 0, "Item exceeds Drive budget", item.Missing)
			w.db.AddEvent(w.rec.ID, "error", "budget", fmt.Sprintf("Blocked %s: exceeds Drive budget", item.Title))
			w.bumpVersion(true)
			continue
		}
		used, _, nextRel := w.db.UsedBudgetBytes(w.rec.ID)
		if used+item.Bytes > budgetBytes && !step {
			w.setDaemon("budget_wait", fmt.Sprintf("Drive budget full — next slot in %ds", nextRel))
			w.waitNext(30 * time.Second)
			continue
		}

		w.processItem(item, cfg)
		w.waitNext(time.Duration(cfg.InterItemDelaySeconds) * time.Second)
	}
}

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
	inspect, cancel := context.WithTimeout(itemCtx, 30*time.Second)
	inspectedAt := time.Now()
	updated, err := w.adapter.InspectItem(inspect, item.RatingKey, item.Library)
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
	chapterless := len(lockedFiles) == 1 && excludeAbsentChapters(itemCtx, updated, lockedFiles[0])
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
		_ = w.db.ReserveParts(w.rec.ID, updated.Parts, updated.Bytes, cfg.DriveWindowHours)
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
		detail = strings.TrimPrefix(detail+"|best effort unavailable: "+strings.Join(omitted, ","), "|")
	}
	if chapterless {
		detail = strings.TrimPrefix(detail+"|chapters not applicable: verified Matroska file without chapter data", "|")
	}
	w.db.AddEvent(w.rec.ID, "info", "scan", fmt.Sprintf("Completed %s (%s)", item.Title, item.Library))
	if err := w.db.UpsertItems(w.rec.ID, []db.MediaItem{*updated}); err != nil {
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
func triggersForItem(item *db.MediaItem, cfg config.ScannerConfig) []string {
	if item == nil || len(item.Missing) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	add := func(t string) {
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	for _, c := range item.Missing {
		switch c {
		case "deep_analysis", "sonic":
			add("analyze")
		case "previews":
			add("previews")
		case "credits":
			add(c)
		case "voice":
			add("voice")
		case "loudness":
			add("loudness")
		case "chapters":
			// chapterThumbs cannot create missing chapter boundaries.
			add("metadata")
		case "intro":
			if item.Kind == "episode" {
				add("intros")
			}
		case "ads":
			if item.IsDVR {
				add("ads")
			}
		}
	}
	return out
}

func evaluateItemStatus(it db.MediaItem, cfg config.ScannerConfig, disabledCaps []string, capModes map[string]string) (string, []string) {
	wanted := map[string]bool{}
	if caps, ok := cfg.LibraryCapabilities[it.Library]; ok {
		for _, c := range caps {
			wanted[c] = true
		}
	} else {
		trigList := cfg.Triggers
		if custom, ok := cfg.LibraryTriggers[it.Library]; ok && len(custom) > 0 {
			trigList = custom
		}
		for _, t := range trigList {
			switch t {
			case "analyze":
				if it.Kind == "movie" || it.Kind == "episode" {
					wanted["voice"] = true
					wanted["deep_analysis"] = true
				} else if it.Kind == "track" {
					wanted["sonic"] = true
				}
				wanted["loudness"] = true
			case "loudness":
				wanted["loudness"] = true
			case "chapters":
				if it.Kind == "movie" || it.Kind == "episode" {
					wanted["chapters"] = true
				}
			case "intros":
				if it.Kind == "episode" {
					wanted["intro"] = true
				}
				if it.Kind == "movie" || it.Kind == "episode" {
					wanted["credits"] = true
				}
			case "ads":
				if it.Kind == "movie" || it.Kind == "episode" {
					wanted["ads"] = true
				}
			}
		}
	}
	disabledSet := map[string]bool{}
	externalPreviews := cfg.PreviewProvider.EnabledForLibrary(it.Library)
	if cfg.RespectPlexLibrarySettings {
		for _, dc := range disabledCaps {
			if dc == "previews" && externalPreviews {
				continue
			}
			disabledSet[dc] = true
			delete(wanted, dc)
		}
		for capName, mode := range capModes {
			if capName == "previews" && externalPreviews {
				continue
			}
			if mode == "disabled" {
				disabledSet[capName] = true
				delete(wanted, capName)
			} else if mode == "recorded_only" && !it.IsDVR {
				disabledSet[capName] = true
				delete(wanted, capName)
			}
		}
	}
	filteredMissing := make([]string, 0, len(it.Missing))
	status := "complete"
	for _, m := range it.Missing {
		if m == "ads" && !it.IsDVR || m == "intro" && it.Kind != "episode" {
			continue
		}
		if disabledSet[m] {
			continue
		}
		if !wanted[m] {
			continue
		}
		filteredMissing = append(filteredMissing, m)
		status = "pending"
	}
	return status, filteredMissing
}

func (w *ServerWorker) startCatalogSync(full bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.indexing || w.ctx.Err() != nil {
		return
	}
	full = full || w.fullRefresh
	w.refreshReq = false
	w.fullRefresh = false
	w.indexing = true
	w.indexDone = 0
	w.indexTotal = 0
	w.work.Go(func() { w.syncCatalog(full) })
}

func (w *ServerWorker) syncCatalog(full bool) {
	w.bumpVersion(false)

	defer func() {
		w.mu.Lock()
		w.indexing = false
		w.mu.Unlock()
		w.bumpVersion(true)
		w.wake()
	}()

	ctx, cancel := context.WithTimeout(w.ctx, 30*time.Minute)
	defer cancel()
	secs, err := w.adapter.Sections(ctx)
	if err != nil {
		w.db.AddEvent(w.rec.ID, "warning", "sync", fmt.Sprintf("Catalog sync failed: %v", err))
		return
	}
	if w.getCfgSnapshot().LibraryDiscoveryPending {
		selections := map[string][]string{}
		titles := []string{}
		ready := true
		for _, sec := range secs {
			modes, err := w.adapter.LibraryCapModes(ctx, sec.Key)
			if err != nil {
				ready = false
				break
			}
			caps := []string{}
			for _, cap := range config.AllCapabilities {
				if modes[cap] != "disabled" && capabilityForSection(cap, sec.Type) {
					caps = append(caps, cap)
				}
			}
			selections[sec.Title] = caps
			titles = append(titles, sec.Title)
		}
		if ready {
			w.mu.Lock()
			if w.cfg.LibraryDiscoveryPending {
				w.cfg.EnabledLibraries = titles
				w.cfg.LibraryCapabilities = selections
				w.cfg.LibraryDiscoveryPending = false
				_ = w.db.UpdateServerConfig(w.rec.ID, w.cfg)
			}
			w.mu.Unlock()
		}
	}
	w.mu.RLock()
	cfg := w.cfg
	pageSize := cfg.BulkPageSize
	w.mu.RUnlock()
	totalCount := 0
	partial := false
	discovered := []db.LibrarySummary{}
	for _, sec := range secs {
		capModes, err := w.adapter.LibraryCapModes(ctx, sec.Key)
		var disabled []string
		if err == nil {
			_ = w.db.SetLibraryCapModes(w.rec.ID, sec.Title, capModes)
			for capName, mode := range capModes {
				if mode == "disabled" {
					disabled = append(disabled, capName)
				}
			}
			_ = w.db.SetLibraryDisabledCaps(w.rec.ID, sec.Title, disabled)
		}
		discovered = append(discovered, discoveredLibrary(sec, capModes, disabled))
		if !full && len(cfg.EnabledLibraries) > 0 && !slices.Contains(cfg.EnabledLibraries, sec.Title) {
			continue
		}
		start := 0
		batchSize := min(pageSize, 100)
		for {
			select {
			case <-w.stopCh:
				return
			default:
			}
			// Leave metadata capacity available for playback and exact file checks
			// during congestion. Resume at the same offset after the quiet period.
			for {
				w.mu.RLock()
				wait := time.Until(w.bulkRetryAt)
				w.mu.RUnlock()
				if wait <= 0 {
					break
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(wait):
				}
			}
			pageCtx, pageCancel := context.WithTimeout(ctx, 60*time.Second)
			items, tot, err := w.adapter.ListSectionItems(pageCtx, sec, start, batchSize)
			pageCancel()
			if err != nil && batchSize > 25 && ctx.Err() == nil {
				batchSize = max(25, batchSize/2)
				select {
				case <-ctx.Done():
					return
				case <-time.After(5 * time.Second):
				}
				continue
			}
			if err != nil {
				partial = true
				w.db.AddEvent(w.rec.ID, "warning", "sync", fmt.Sprintf("Failed syncing %s: %v", sec.Title, err))
				break
			}
			if len(items) == 0 {
				break
			}
			if !w.demoMode {
				w.db.ApplyChapterEvidence(w.rec.ID, items)
			}
			for i := range items {
				st, miss := evaluateItemStatus(items[i], cfg, disabled, capModes)
				items[i].Status = st
				items[i].Missing = miss
			}
			if err := w.db.UpsertItems(w.rec.ID, items); err != nil {
				partial = true
				w.db.AddEvent(w.rec.ID, "error", "sync", "Could not save catalog page for "+sec.Title)
				break
			}
			totalCount += len(items)
			start += len(items)
			w.mu.Lock()
			w.indexLib = sec.Title
			w.indexDone = start
			w.indexTotal = tot
			w.mu.Unlock()
			w.bumpVersion(false)
			if start >= tot {
				break
			}
		}
	}
	w.mu.Lock()
	w.discoveredLibs = discovered
	w.mu.Unlock()
	mode := "delta"
	if full {
		mode = "full"
	}
	w.RelinkArrCatalogToPlex()
	if partial {
		w.db.AddEvent(w.rec.ID, "warning", "sync", fmt.Sprintf("Catalog %s sync incomplete (%d items retained from successful pages)", mode, totalCount))
		return
	}
	w.db.AddEvent(w.rec.ID, "info", "sync", fmt.Sprintf("Catalog %s sync complete (%d items)", mode, totalCount))
	w.startReconciliation()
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
