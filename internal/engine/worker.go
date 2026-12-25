package engine

import (
	"context"
	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/media"
	"sync"
	"time"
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
	resDiag               map[string]*reservationDiag
	pollErrOpID           string
	pollErrCount          int
	nextPickClass         string
	nowFn                 func() time.Time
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
