package engine

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
)

type fakeMPG struct {
	mu           sync.Mutex
	server       *httptest.Server
	jobs         map[string]map[string]any
	submitCount  atomic.Int32
	markerCount  atomic.Int32
	loudCount    atomic.Int32
	lastMarkerFP []string
	listCalls    atomic.Int32
	activeJobs   []map[string]any
	cancelled    []string
	onSubmit     func(w http.ResponseWriter, r *http.Request, body map[string]any) bool
	offline      atomic.Bool
}

func newFakeMPG(t *testing.T, serverID string) *fakeMPG {
	t.Helper()
	f := &fakeMPG{jobs: map[string]map[string]any{}}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if f.offline.Load() {
			http.Error(w, "offline", http.StatusServiceUnavailable)
			return
		}
		if r.Header.Get("X-Auth-Token") != "secret-mpg-tok" {
			http.Error(w, "unauthorized secret-mpg-tok", http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/servers":
			_ = json.NewEncoder(w).Encode(map[string]any{"servers": []map[string]any{{"id": serverID, "name": "FLIX", "type": "plex"}}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/jobs" && r.URL.Query().Get("status") == "active":
			f.mu.Lock()
			list := f.activeJobs
			f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"jobs": list})
		case r.Method == http.MethodGet && r.URL.Path == "/api/jobs":
			f.listCalls.Add(1)
			f.mu.Lock()
			var list []map[string]any
			for _, j := range f.jobs {
				list = append(list, j)
			}
			f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"jobs": list})
		case r.Method == http.MethodPost && r.URL.Path == "/api/loudness/jobs":
			f.loudCount.Add(1)
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			id := "mpg-loud-1"
			fps, _ := body["file_paths"].([]any)
			j := map[string]any{"id": id, "kind": "loudness", "status": "waiting_retry", "server_id": body["server_id"], "file_paths": fps, "progress": map[string]any{"percent": 0, "cpu_fallback_files": 0}}
			f.mu.Lock()
			f.jobs[id] = j
			f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(j)
		case r.Method == http.MethodPost && r.URL.Path == "/api/markers/jobs":
			f.markerCount.Add(1)
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			id := "mpg-marker-1"
			fps, _ := body["file_paths"].([]any)
			var paths []string
			for _, p := range fps {
				if s, ok := p.(string); ok {
					paths = append(paths, s)
				}
			}
			f.mu.Lock()
			f.lastMarkerFP = paths
			j := map[string]any{"id": id, "kind": "markers", "status": "pending", "server_id": body["server_id"], "file_paths": fps, "progress": map[string]any{"percent": 0, "cpu_fallback_files": 0}}
			f.jobs[id] = j
			f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(j)
		case r.Method == http.MethodPost && r.URL.Path == "/api/jobs/manual":
			f.submitCount.Add(1)
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if f.onSubmit != nil && f.onSubmit(w, r, body) {
				return
			}
			id := "mpg-job-1"
			fps, _ := body["file_paths"].([]any)
			j := map[string]any{"id": id, "kind": "previews", "status": "pending", "server_id": body["server_id"], "config": map[string]any{"webhook_paths": fps}, "progress": map[string]any{"percent": 9, "cpu_fallback_files": 0}}
			var fileRows []any
			for _, fp := range fps {
				fileRows = append(fileRows, map[string]any{
					"file":    fp,
					"outcome": "generated",
					"reason":  "Published to 1 server",
					"servers": []any{map[string]any{"id": body["server_id"], "status": "published", "type": "plex"}},
					"worker":  "Intel Iris Xe · 2",
				})
			}
			f.mu.Lock()
			f.jobs[id] = j
			f.jobs[id+"/files"] = map[string]any{"count": len(fileRows), "files": fileRows}
			f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(j)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/jobs/"):
			id := strings.TrimPrefix(r.URL.Path, "/api/jobs/")
			f.mu.Lock()
			j, ok := f.jobs[id]
			f.mu.Unlock()
			if !ok {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(j)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/cancel"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/jobs/"), "/cancel")
			f.mu.Lock()
			f.cancelled = append(f.cancelled, id)
			if j, ok := f.jobs[id]; ok {
				j["status"] = "cancelled"
			}
			f.mu.Unlock()
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.server.Close)
	return f
}

func mpgTestSetup(t *testing.T, url string) (config.ScannerConfig, string) {
	t.Helper()
	root := t.TempDir()
	video := filepath.Join(root, "movie.mkv")
	if err := os.WriteFile(video, []byte("video-data"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultScannerConfig()
	cfg.PathMappings = []config.PathMapping{{Remote: root, Local: root}}
	cfg.LibraryCapabilities = map[string][]string{"Movies": {"previews"}}
	cfg.PreviewProvider = &config.PreviewProviderConfig{
		Provider:          config.PreviewProviderMPG,
		URL:               url,
		Token:             "secret-mpg-tok",
		SSLVerify:         true,
		ServerID:          "srv-1",
		MediaRoot:         root,
		PathMappings:      []config.PathMapping{},
		ExcludedLibraries: []string{"HomeVideos"},
	}
	return cfg, video
}

func TestMPGSuccessAndNativeDisabledSeparation(t *testing.T) {
	fake := newFakeMPG(t, "srv-1")
	cfg, video := mpgTestSetup(t, fake.server.URL)
	item := db.MediaItem{
		Key: "Movies:1", RatingKey: "1", Library: "Movies", Kind: "movie", Title: "Movie",
		Status: "pending", Missing: []string{"previews"},
		FileParts: []db.MediaFilePart{{Path: video, Key: "p1", Size: 10}},
	}
	ad := newCoordAdapter(item)
	w, d := newTestWorker(t, ad, cfg)
	w.verifyGrace = 0
	// Native Plex previews disabled must NOT drop externally required previews.
	_ = d.SetLibraryDisabledCaps(w.rec.ID, "Movies", []string{"previews"})
	_ = d.SetLibraryCapModes(w.rec.ID, "Movies", map[string]string{"previews": "disabled"})
	if err := d.UpsertItems(w.rec.ID, []db.MediaItem{item}); err != nil {
		t.Fatal(err)
	}
	st, miss := evaluateItemStatus(item, cfg, []string{"previews"}, map[string]string{"previews": "disabled"})
	if st != "pending" || !slices.Contains(miss, "previews") {
		t.Fatalf("native disabled must not drop MPG-required previews: st=%s miss=%v", st, miss)
	}
	// Excluded library must honor disabled native previews.
	exclItem := item
	exclItem.Library = "HomeVideos"
	cfg.LibraryCapabilities["HomeVideos"] = []string{"previews"}
	stEx, missEx := evaluateItemStatus(exclItem, cfg, []string{"previews"}, map[string]string{"previews": "disabled"})
	if stEx != "complete" || len(missEx) != 0 {
		t.Fatalf("excluded library must honor disabled native previews: st=%s miss=%v", stEx, missEx)
	}

	w.processItem(&item, cfg)
	if fake.submitCount.Load() != 1 || ad.callCount() != 0 {
		t.Fatalf("expected 1 MPG submit and 0 native Plex calls, mpg=%d plex=%d", fake.submitCount.Load(), ad.callCount())
	}
	// Job completes, Plex recognizes preview index.
	fake.mu.Lock()
	fake.jobs["mpg-job-1"]["status"] = "completed"
	fake.mu.Unlock()
	ad.setMissing("1", nil)
	w.reconcileReservation(t.Context(), cfg)
	got, _ := d.GetItem(w.rec.ID, item.Key)
	if got.Status != "complete" {
		t.Fatalf("expected item complete after Plex verifies preview index, got %+v", got)
	}
}

func TestMPGRejectedOfflinePausedRetryChainAndCancel(t *testing.T) {
	fake := newFakeMPG(t, "srv-1")
	cfg, video := mpgTestSetup(t, fake.server.URL)
	item := db.MediaItem{
		Key: "Movies:1", RatingKey: "1", Library: "Movies", Kind: "movie", Title: "Movie",
		Status: "pending", Missing: []string{"previews"},
		FileParts: []db.MediaFilePart{{Path: video, Key: "p1", Size: 10}},
	}
	ad := newCoordAdapter(item)
	w, d := newTestWorker(t, ad, cfg)
	if err := d.UpsertItems(w.rec.ID, []db.MediaItem{item}); err != nil {
		t.Fatal(err)
	}
	// Offline provider fails closed with zero native Plex fallback.
	fake.offline.Store(true)
	w.processItem(&item, cfg)
	if ad.callCount() != 0 {
		t.Fatalf("must not fall back to native Plex when MPG is offline")
	}
	fake.offline.Store(false)

	// Rejected 400 fails cleanly with zero native fallback.
	fake.onSubmit = func(rw http.ResponseWriter, _ *http.Request, _ map[string]any) bool {
		http.Error(rw, "bad request secret-mpg-tok", http.StatusBadRequest)
		return true
	}
	w.processItem(&item, cfg)
	if ad.callCount() != 0 {
		t.Fatalf("must not fall back to native Plex on MPG rejection")
	}
	got, _ := d.GetItem(w.rec.ID, item.Key)
	if strings.Contains(got.LastError, "secret-mpg-tok") {
		t.Fatalf("secret leaked in LastError: %q", got.LastError)
	}

	// Retry chain + paused state + owned cancel (explicit retry clears backoff).
	fake.onSubmit = nil
	_, _ = d.ResetRetries(w.rec.ID, []string{item.Key})
	w.processItem(&item, cfg)
	fake.mu.Lock()
	if fake.jobs["mpg-job-1"] == nil {
		fake.mu.Unlock()
		t.Fatal("expected mpg-job-1 to be submitted after explicit retry")
	}
	fake.jobs["mpg-job-1"]["status"] = "failed"
	fake.jobs["mpg-job-1"]["next_retry_job_id"] = "mpg-job-2"
	fake.jobs["mpg-job-2"] = map[string]any{"id": "mpg-job-2", "status": "paused", "paused": true}
	fake.mu.Unlock()
	w.reconcileReservation(t.Context(), cfg)
	res, _ := d.GetAnalysisReservation(w.rec.ID)
	if res == nil || res.ExternalJobID != "mpg-job-2" || res.Lifecycle != "paused" {
		t.Fatalf("expected retry chain followed to paused mpg-job-2, got %+v", res)
	}
	if !w.cancelOwnedMPGJob(t.Context()) {
		t.Fatal("expected owned MPG job cancellation to succeed")
	}
	fake.mu.Lock()
	cancelled := slices.Clone(fake.cancelled)
	fake.mu.Unlock()
	if len(cancelled) != 1 || cancelled[0] != "mpg-job-2" {
		t.Fatalf("expected cancel only on owned mpg-job-2, got %v", cancelled)
	}
}

func TestMPGSwappedFileMultipartAndPathEscape(t *testing.T) {
	fake := newFakeMPG(t, "srv-1")
	cfg, video := mpgTestSetup(t, fake.server.URL)
	root := cfg.PreviewProvider.MediaRoot
	outside := filepath.Join(t.TempDir(), "escape.mkv")
	_ = os.WriteFile(outside, []byte("secret"), 0600)
	symlink := filepath.Join(root, "link.mkv")
	_ = os.Symlink(outside, symlink)

	// Path escape via symlink must be rejected before any HTTP call.
	if _, _, _, err := resolvePreviewPaths(symlink, cfg, cfg.PreviewProvider); err == nil {
		t.Fatal("symlink escaping media root must be rejected")
	}
	// Cloud-only missing file must be rejected.
	if _, _, _, err := resolvePreviewPaths(filepath.Join(root, "cloud-only.mkv"), cfg, cfg.PreviewProvider); err == nil {
		t.Fatal("missing cloud-only file must be rejected")
	}

	// Swapped file at identical path during job must fail verification.
	item := db.MediaItem{
		Key: "Movies:1", RatingKey: "1", Library: "Movies", Kind: "movie", Title: "Movie",
		Status: "pending", Missing: []string{"previews"},
		FileParts: []db.MediaFilePart{{Path: video, Key: "p1", Size: 10}},
	}
	ad := newCoordAdapter(item)
	w, d := newTestWorker(t, ad, cfg)
	_ = d.UpsertItems(w.rec.ID, []db.MediaItem{item})
	w.processItem(&item, cfg)
	// Replace file with different size/identity at same path.
	_ = os.WriteFile(video, []byte("different-replacement-bytes"), 0600)
	fake.mu.Lock()
	fake.jobs["mpg-job-1"]["status"] = "completed"
	fake.mu.Unlock()
	ad.setMissing("1", nil)
	w.reconcileReservation(t.Context(), cfg)
	got, _ := d.GetItem(w.rec.ID, item.Key)
	if got.Status == "complete" || !strings.Contains(got.LastError, "identity changed") {
		t.Fatalf("swapped file must not be marked complete: %+v", got)
	}

	// Multipart item: p1 has preview, p2 lacks preview -> must stay missing until p2 verified.
	part2 := filepath.Join(root, "movie-cd2.mkv")
	_ = os.WriteFile(part2, []byte("cd2-data!!"), 0600)
	mp := db.MediaItem{
		Key: "Movies:2", RatingKey: "2", Library: "Movies", Kind: "movie", Title: "MP Movie",
		Status: "pending", Missing: []string{"previews"},
		FileParts:      []db.MediaFilePart{{Path: video, Key: "p1", Size: 27}, {Path: part2, Key: "p2", Size: 10}},
		VersionMissing: map[string][]string{"p1": {}, "p2": {"previews"}},
	}
	ad.mu.Lock()
	ad.items["2"] = &mp
	ad.mu.Unlock()
	_ = d.UpsertItems(w.rec.ID, []db.MediaItem{mp})
	w.verifyGrace = 0
	// Reset retry backoff so the new item runs cleanly in the same test.
	fake.mu.Lock()
	fake.jobs = map[string]map[string]any{}
	fake.mu.Unlock()
	w.processItem(&mp, cfg)
	res, _ := d.GetAnalysisReservation(w.rec.ID)
	if res == nil || res.PartKey != "p2" {
		t.Fatalf("expected MPG to target missing part p2, got %+v", res)
	}
	fake.mu.Lock()
	fake.jobs["mpg-job-1"]["status"] = "completed"
	fake.mu.Unlock()
	// Plex still reports p2 missing previews -> must NOT mark complete.
	w.reconcileReservation(t.Context(), cfg)
	got2, _ := d.GetItem(w.rec.ID, mp.Key)
	if got2.Status == "complete" {
		t.Fatalf("multipart item must not complete while p2 lacks previews: %+v", got2)
	}
}

func TestMPGDisabledAndDemoMakeZeroCalls(t *testing.T) {
	fake := newFakeMPG(t, "srv-1")
	cfg, video := mpgTestSetup(t, fake.server.URL)
	cfg.PreviewProvider.Provider = config.PreviewProviderPlex
	item := db.MediaItem{
		Key: "Movies:1", RatingKey: "1", Library: "Movies", Kind: "movie", Title: "Movie",
		Status: "pending", Missing: []string{"previews"},
		FileParts: []db.MediaFilePart{{Path: video, Key: "p1", Size: 10}},
	}
	ad := newCoordAdapter(item)
	w, d := newTestWorker(t, ad, cfg)
	_ = d.UpsertItems(w.rec.ID, []db.MediaItem{item})
	w.processItem(&item, cfg)
	if fake.submitCount.Load() != 0 {
		t.Fatal("disabled MPG must make zero calls")
	}
	// Demo mode must make zero calls even if configured as mpg.
	cfg.PreviewProvider.Provider = config.PreviewProviderMPG
	w2, d2 := newTestWorker(t, ad, cfg)
	w2.demoMode = true
	_ = d2.UpsertItems(w2.rec.ID, []db.MediaItem{item})
	w2.processItem(&item, cfg)
	if fake.submitCount.Load() != 0 {
		t.Fatal("demo mode must make zero MPG calls")
	}
}

func TestMPGLostResponseReconcilesByPath(t *testing.T) {
	fake := newFakeMPG(t, "srv-1")
	cfg, video := mpgTestSetup(t, fake.server.URL)
	item := db.MediaItem{
		Key: "Movies:1", RatingKey: "1", Library: "Movies", Kind: "movie", Title: "Movie",
		Status: "pending", Missing: []string{"previews"},
		FileParts: []db.MediaFilePart{{Path: video, Key: "p1", Size: 10}},
	}
	ad := newCoordAdapter(item)
	w, d := newTestWorker(t, ad, cfg)
	w.startDeadline = 30 * time.Second
	_ = d.UpsertItems(w.rec.ID, []db.MediaItem{item})
	// Simulate restart with submitted reservation whose ExternalJobID was lost on timeout.
	fake.mu.Lock()
	fake.jobs["recovered-99"] = map[string]any{
		"id":         "recovered-99",
		"kind":       "previews",
		"status":     "running",
		"server_id":  "srv-1",
		"created_at": time.Now().UTC().Format(time.RFC3339),
		"progress":   map[string]any{"percent": 9, "cpu_fallback_files": 0},
		"config":     map[string]any{"webhook_paths": []string{video}},
	}
	fake.mu.Unlock()
	_, _, _ = d.ReserveAnalysisSlot(db.AnalysisReservation{
		ServerID: w.rec.ID, OperationID: "op-lost", Provider: config.PreviewProviderMPG, Capability: "previews",
		SubjectKind: "item", SubjectKey: item.Key, ItemKey: item.Key, RatingKey: item.RatingKey, Library: item.Library,
		FilePath: video, Lifecycle: "submitted", SubmittedAt: time.Now().Unix(), StartDeadlineAt: time.Now().Unix() + 30,
	})
	w.reconcileReservation(t.Context(), cfg)
	res, _ := d.GetAnalysisReservation(w.rec.ID)
	if res == nil || res.ExternalJobID != "recovered-99" || res.Lifecycle != "running" {
		t.Fatalf("expected lost submission reconciled to recovered-99, got %+v", res)
	}
	if fake.submitCount.Load() != 0 || fake.listCalls.Load() == 0 {
		t.Fatalf("must reconcile instead of double-submitting: submits=%d lists=%d", fake.submitCount.Load(), fake.listCalls.Load())
	}
}

func TestMPGChaptersIntroSeasonAndCreditsOffload(t *testing.T) {
	fake := newFakeMPG(t, "srv-1")
	cfg, _ := mpgTestSetup(t, fake.server.URL)
	root := cfg.PreviewProvider.MediaRoot
	cfg.LibraryCapabilities = map[string][]string{"Series": {"intro", "credits", "chapters", "previews"}}
	cfg.PreviewProvider.Capabilities = []string{"previews", "chapters", "intro", "credits"}

	ep1Path := filepath.Join(root, "S01E01.mkv")
	ep2Path := filepath.Join(root, "S01E02.mkv")
	_ = os.WriteFile(ep1Path, []byte("episode-1"), 0600)
	_ = os.WriteFile(ep2Path, []byte("episode-2"), 0600)

	ep1 := db.MediaItem{
		Key: "Series:1", RatingKey: "1", Library: "Series", Kind: "episode", Title: "Ep 1",
		SeasonKey: "s1", ParentIndex: 1, ItemIndex: 1, Status: "pending",
		Missing:   []string{"intro", "credits", "chapters"},
		FileParts: []db.MediaFilePart{{Path: ep1Path, Key: "p1", Size: 9}},
	}
	ep2 := db.MediaItem{
		Key: "Series:2", RatingKey: "2", Library: "Series", Kind: "episode", Title: "Ep 2",
		SeasonKey: "s1", ParentIndex: 1, ItemIndex: 2, Status: "pending",
		Missing:   []string{"intro", "credits"},
		FileParts: []db.MediaFilePart{{Path: ep2Path, Key: "p2", Size: 9}},
	}
	ad := newCoordAdapter(ep1, ep2)
	w, d := newTestWorker(t, ad, cfg)
	w.seasonQuietWindow = 0
	w.verifyGrace = 0
	// Native Plex disabled for intro/credits must NOT drop MPG-offloaded capabilities.
	// Chapters remain enabled in native Plex (never offloaded to MPG).
	_ = d.SetLibraryDisabledCaps(w.rec.ID, "Series", []string{"intro", "credits"})
	_ = d.UpsertItems(w.rec.ID, []db.MediaItem{ep1, ep2})

	// 1. Season intro dispatched to POST /api/markers/jobs with BOTH season episode file_paths.
	w.processItem(&ep1, cfg)
	if fake.markerCount.Load() != 1 || ad.callCount() != 0 {
		t.Fatalf("expected 1 MPG marker job for season intro, markers=%d plex=%d", fake.markerCount.Load(), ad.callCount())
	}
	fake.mu.Lock()
	gotPaths := slices.Clone(fake.lastMarkerFP)
	fake.jobs["mpg-marker-1"]["status"] = "completed"
	fake.mu.Unlock()
	if len(gotPaths) != 2 {
		t.Fatalf("expected both season episode paths sent to /api/markers/jobs, got %v", gotPaths)
	}
	ad.setMissing("1", []string{"credits", "chapters"})
	ad.setMissing("2", []string{"credits"})
	w.reconcileReservation(t.Context(), cfg)

	// 2. Next capability is individual credits via POST /api/markers/jobs (1 file path).
	w.processItem(&ep1, cfg)
	if fake.markerCount.Load() != 2 || ad.callCount() != 0 {
		t.Fatalf("expected 2nd MPG marker job for credits, markers=%d plex=%d", fake.markerCount.Load(), ad.callCount())
	}
	fake.mu.Lock()
	creditPaths := slices.Clone(fake.lastMarkerFP)
	fake.jobs["mpg-marker-1"]["status"] = "completed"
	fake.mu.Unlock()
	if len(creditPaths) != 1 || creditPaths[0] != ep1Path {
		t.Fatalf("expected single ep1 path for credits marker job, got %v", creditPaths)
	}
	ad.setMissing("1", []string{"chapters"})
	w.reconcileReservation(t.Context(), cfg)

	// 3. Chapters must NOT fall through to MPG manual preview job; stays in Plex.
	cfg.PreviewProvider.Capabilities = []string{"previews", "intro", "credits"}
	w.processItem(&ep1, cfg)
	if fake.submitCount.Load() != 0 || ad.callCount() != 1 {
		t.Fatalf("chapters must stay in Plex and never fall through to MPG manual previews: manual=%d plex=%d", fake.submitCount.Load(), ad.callCount())
	}
	ad.setMissing("1", nil)
	resCh, _ := d.GetAnalysisReservation(w.rec.ID)
	if resCh != nil {
		resCh.StartDeadlineAt = time.Now().Unix() - 1
		_ = d.UpdateAnalysisReservation(*resCh)
		w.reconcileReservation(t.Context(), cfg)
	}
	got1, _ := d.GetItem(w.rec.ID, ep1.Key)
	if got1.Status != "complete" {
		t.Fatalf("expected ep1 complete after MPG intro+credits and native chapters verified in Plex, got %+v", got1)
	}

	// 4. Loudness offload via POST /api/loudness/jobs handling waiting_retry -> completed_with_warnings -> verified.
	cfg.LibraryCapabilities["Series"] = append(cfg.LibraryCapabilities["Series"], "loudness")
	cfg.PreviewProvider.Capabilities = append(cfg.PreviewProvider.Capabilities, "loudness")
	ep1.Missing = []string{"loudness"}
	ep1.Status = "pending"
	ad.setMissing("1", []string{"loudness"})
	_ = d.UpsertItems(w.rec.ID, []db.MediaItem{ep1})
	w.processItem(&ep1, cfg)
	if fake.loudCount.Load() != 1 || ad.callCount() != 1 {
		t.Fatalf("expected 1 MPG loudness job and no extra plex calls, loud=%d plex=%d", fake.loudCount.Load(), ad.callCount())
	}
	w.reconcileReservation(t.Context(), cfg)
	res, _ := d.GetAnalysisReservation(w.rec.ID)
	if res == nil || res.Lifecycle != "retrying" {
		t.Fatalf("expected waiting_retry to hold slot in retrying lifecycle, got %+v", res)
	}
	fake.mu.Lock()
	fake.jobs["mpg-loud-1"]["status"] = "completed_with_warnings"
	fake.mu.Unlock()
	ad.setMissing("1", nil)
	w.reconcileReservation(t.Context(), cfg)
	got1, _ = d.GetItem(w.rec.ID, ep1.Key)
	if got1.Status != "complete" {
		t.Fatalf("expected ep1 complete after completed_with_warnings verified in Plex, got %+v", got1)
	}
}

func TestMPGDecodeErrorDoesNotDoubleSubmitAndAmbiguousStaysUnresolved(t *testing.T) {
	fake := newFakeMPG(t, "srv-1")
	cfg, video := mpgTestSetup(t, fake.server.URL)
	item := db.MediaItem{
		Key: "Movies:1", RatingKey: "1", Library: "Movies", Kind: "movie", Title: "Movie",
		Status: "pending", Missing: []string{"previews"},
		FileParts: []db.MediaFilePart{{Path: video, Key: "p1", Size: 10}},
	}
	ad := newCoordAdapter(item)
	w, d := newTestWorker(t, ad, cfg)
	w.startDeadline = 30 * time.Second
	_ = d.UpsertItems(w.rec.ID, []db.MediaItem{item})

	// Simulate MPG accepting POST /api/jobs/manual (creating a running job) but
	// returning an unreadable 200 OK body. Sweeparr must hold the slot and never
	// submit a second job.
	fake.onSubmit = func(rw http.ResponseWriter, _ *http.Request, body map[string]any) bool {
		fake.mu.Lock()
		fake.jobs["running-after-decode-err"] = map[string]any{
			"id":         "running-after-decode-err",
			"kind":       "previews",
			"status":     "running",
			"server_id":  body["server_id"],
			"created_at": time.Now().UTC().Format(time.RFC3339),
			"config":     map[string]any{"webhook_paths": body["file_paths"]},
		}
		fake.mu.Unlock()
		rw.WriteHeader(http.StatusOK)
		_, _ = rw.Write([]byte(`{"unexpected": true}`))
		return true
	}
	w.processItem(&item, cfg)
	if fake.submitCount.Load() != 1 {
		t.Fatalf("expected 1 POST attempt, got %d", fake.submitCount.Load())
	}
	res, _ := d.GetAnalysisReservation(w.rec.ID)
	if res == nil || res.Lifecycle != "submitted" || res.ExternalJobID != "" {
		t.Fatalf("expected held submitted reservation after decode error, got %+v", res)
	}
	// Attempting to process again must NOT submit a second job.
	w.processItem(&item, cfg)
	if fake.submitCount.Load() != 1 {
		t.Fatalf("must never double-submit after decode error, got %d submits", fake.submitCount.Load())
	}
	// Reconcile attaches to running-after-decode-err by path.
	w.reconcileReservation(t.Context(), cfg)
	res, _ = d.GetAnalysisReservation(w.rec.ID)
	if res == nil || res.ExternalJobID != "running-after-decode-err" || res.Lifecycle != "running" {
		t.Fatalf("expected reconcile to attach to running-after-decode-err, got %+v", res)
	}
	_ = d.ReleaseAnalysisReservation(w.rec.ID, res.OperationID)

	// Ambiguous match (two distinct fresh jobs for same file/server/kind) must remain unresolved.
	fake.mu.Lock()
	fake.jobs["dup-a"] = map[string]any{"id": "dup-a", "kind": "previews", "status": "running", "server_id": "srv-1", "created_at": time.Now().UTC().Format(time.RFC3339), "config": map[string]any{"webhook_paths": []string{video}}}
	fake.jobs["dup-b"] = map[string]any{"id": "dup-b", "kind": "previews", "status": "running", "server_id": "srv-1", "created_at": time.Now().UTC().Format(time.RFC3339), "config": map[string]any{"webhook_paths": []string{video}}}
	delete(fake.jobs, "running-after-decode-err")
	fake.mu.Unlock()
	_, _, _ = d.ReserveAnalysisSlot(db.AnalysisReservation{
		ServerID: w.rec.ID, OperationID: "op-ambig", Provider: config.PreviewProviderMPG, Capability: "previews",
		SubjectKind: "item", SubjectKey: item.Key, ItemKey: item.Key, RatingKey: item.RatingKey, Library: item.Library,
		FilePath: video, Lifecycle: "submitted", SubmittedAt: time.Now().Unix(), StartDeadlineAt: time.Now().Unix() + 30,
	})
	w.reconcileReservation(t.Context(), cfg)
	res, _ = d.GetAnalysisReservation(w.rec.ID)
	if res == nil || res.ExternalJobID != "" || !strings.Contains(res.Detail, "Ambiguous") {
		t.Fatalf("ambiguous match must remain unresolved, got %+v", res)
	}
}

func TestMPGPublishedBIFDelayedVerificationAcrossHoursAndRestart(t *testing.T) {
	fake := newFakeMPG(t, "srv-1")
	cfg, video := mpgTestSetup(t, fake.server.URL)
	item := db.MediaItem{
		Key: "Movies:1", RatingKey: "1", Library: "Movies", Kind: "movie", Title: "Movie",
		Status: "pending", Missing: []string{"previews"},
		FileParts: []db.MediaFilePart{{Path: video, Key: "p1", Size: 10}},
	}
	ad := newCoordAdapter(item)
	w, d := newTestWorker(t, ad, cfg)
	w.verifyGrace = 0
	w.startDeadline = 0
	_ = d.UpsertItems(w.rec.ID, []db.MediaItem{item})

	// 1. Submit previews to MPG and complete job while Plex still lacks indexes=sd.
	w.processItem(&item, cfg)
	if fake.submitCount.Load() != 1 {
		t.Fatalf("expected 1 MPG submit, got %d", fake.submitCount.Load())
	}
	fake.mu.Lock()
	fake.jobs["mpg-job-1"]["status"] = "completed"
	fake.mu.Unlock()
	w.reconcileReservation(t.Context(), cfg)

	// Heavy slot must be released, item must NOT be complete (upload gate preserved),
	// and published-but-unverified state must be persisted.
	if res, _ := d.GetAnalysisReservation(w.rec.ID); res != nil {
		t.Fatalf("expected heavy slot released while waiting for Plex publication, got %+v", res)
	}
	got, _ := d.GetItem(w.rec.ID, item.Key)
	if got.Status == "complete" || !strings.Contains(got.LastError, "awaiting_publication:") {
		t.Fatalf("expected pending awaiting_publication state, got %+v", got)
	}

	// 2. Simulate restart (new ServerWorker on same DB) and hours elapsed.
	w2 := newServerWorker(d, w.rec, ad)
	w2.verifyGrace = 0
	w2.startDeadline = 0
	// Next pass schedules at most ONE targeted Plex Analyze ("metadata") and ZERO extra MPG jobs.
	w2.processItem(got, cfg)
	if fake.submitCount.Load() != 1 {
		t.Fatalf("must not start a second MPG job for published artifact, submits=%d", fake.submitCount.Load())
	}
	if trig := ad.triggerNames(); len(trig) != 1 || trig[0] != "1:metadata" {
		t.Fatalf("expected single targeted Plex analyze (metadata), got %v", trig)
	}
	// Plex still hasn't recognized BIF after Analyze -> slot released, stays awaiting_publication.
	if res, _ := d.GetAnalysisReservation(w.rec.ID); res != nil {
		res.StartDeadlineAt = time.Now().Unix() - 1
		_ = d.UpdateAnalysisReservation(*res)
		w2.reconcileReservation(t.Context(), cfg)
	}
	if res, _ := d.GetAnalysisReservation(w.rec.ID); res != nil {
		t.Fatalf("expected slot released after targeted analyze, got %+v", res)
	}

	// 3. Simulate hours passing and another restart: still must NOT run Analyze again
	// and must NOT submit a second MPG job.
	w3 := newServerWorker(d, w.rec, ad)
	got, _ = d.GetItem(w.rec.ID, item.Key)
	w3.processItem(got, cfg)
	if fake.submitCount.Load() != 1 || ad.callCount() != 1 {
		t.Fatalf("subsequent rechecks must not repeat MPG or Analyze: mpg=%d plex=%d", fake.submitCount.Load(), ad.callCount())
	}

	// 4. Maintenance window completes and Plex now exposes indexes=sd.
	ad.setMissing("1", nil)
	got, _ = d.GetItem(w.rec.ID, item.Key)
	w3.processItem(got, cfg)
	got, _ = d.GetItem(w.rec.ID, item.Key)
	if got.Status != "complete" || len(got.Missing) != 0 {
		t.Fatalf("expected item complete once Plex publishes indexes=sd, got %+v", got)
	}
	if fake.submitCount.Load() != 1 {
		t.Fatalf("expected total MPG submits=1 across entire lifecycle, got %d", fake.submitCount.Load())
	}
}

func TestMPGCapabilityValidationPerServer(t *testing.T) {
	fake := newFakeMPG(t, "saunaflix")
	cfg, _ := mpgTestSetup(t, fake.server.URL)
	cfg.PreviewProvider.ServerID = "saunaflix"
	cfg.PreviewProvider.Capabilities = []string{"previews"}
	ad := newCoordAdapter()
	w, _ := newTestWorker(t, ad, cfg)

	// Previews-only worker accepts previews.
	if _, err := w.TestPreviewProvider(t.Context(), *cfg.PreviewProvider); err != nil {
		t.Fatalf("expected previews-only config to pass validation, got %v", err)
	}
	// Previews-only worker rejects markers/loudness.
	bad := *cfg.PreviewProvider
	bad.Capabilities = []string{"previews", "intro", "credits", "loudness"}
	if _, err := w.TestPreviewProvider(t.Context(), bad); err == nil || !strings.Contains(err.Error(), "does not support") {
		t.Fatalf("expected unsupported capabilities error on previews-only worker, got %v", err)
	}
}

func TestMPGFileOutcomeEdgeCasesAndReplacementPartRejection(t *testing.T) {
	// 1. Sibling success, different target server, unavailable file list, and redacted failure reason
	// must NEVER enter awaiting_publication without independent exact-part Plex evidence.
	for _, tc := range []struct {
		name      string
		filesResp map[string]any
		wantErr   string
	}{
		{
			name: "failed_with_redacted_reason",
			filesResp: map[string]any{
				"count": 1,
				"files": []any{map[string]any{"file": "__VIDEO__", "outcome": "failed", "reason": "vaapi error secret-mpg-tok"}},
			},
			wantErr: "vaapi error",
		},
		{
			name: "sibling_success_only",
			filesResp: map[string]any{
				"count": 1,
				"files": []any{map[string]any{"file": "/other/sibling.mkv", "outcome": "generated", "servers": []any{map[string]any{"id": "srv-1", "status": "published"}}}},
			},
			wantErr: "uncertain:",
		},
		{
			name: "different_target_server",
			filesResp: map[string]any{
				"count": 1,
				"files": []any{map[string]any{"file": "__VIDEO__", "outcome": "generated", "servers": []any{map[string]any{"id": "other-server", "status": "published"}}}},
			},
			wantErr: "uncertain:",
		},
		{
			name:      "unavailable_file_list",
			filesResp: nil,
			wantErr:   "uncertain:",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFakeMPG(t, "srv-1")
			cfg, video := mpgTestSetup(t, fake.server.URL)
			item := db.MediaItem{
				Key: "Movies:1", RatingKey: "1", Library: "Movies", Kind: "movie", Title: "Movie",
				Status: "pending", Missing: []string{"previews"},
				FileParts: []db.MediaFilePart{{Path: video, Key: "p1", Size: 10}},
			}
			ad := newCoordAdapter(item)
			w, d := newTestWorker(t, ad, cfg)
			w.verifyGrace = 0
			_ = d.UpsertItems(w.rec.ID, []db.MediaItem{item})
			w.processItem(&item, cfg)

			fake.mu.Lock()
			fake.jobs["mpg-job-1"]["status"] = "completed"
			if tc.filesResp == nil {
				delete(fake.jobs, "mpg-job-1/files")
			} else {
				raw, _ := json.Marshal(tc.filesResp)
				fixed := strings.ReplaceAll(string(raw), "__VIDEO__", video)
				var m map[string]any
				_ = json.Unmarshal([]byte(fixed), &m)
				fake.jobs["mpg-job-1/files"] = m
			}
			fake.mu.Unlock()

			w.reconcileReservation(t.Context(), cfg)
			got, _ := d.GetItem(w.rec.ID, item.Key)
			if strings.Contains(got.LastError, "awaiting_publication") {
				t.Fatalf("case %s must never enter awaiting_publication: %+v", tc.name, got)
			}
			if !strings.Contains(got.LastError, tc.wantErr) {
				t.Fatalf("case %s expected %q in LastError, got %q", tc.name, tc.wantErr, got.LastError)
			}
			if strings.Contains(got.LastError, "secret-mpg-tok") {
				t.Fatalf("secret leaked in LastError: %q", got.LastError)
			}
		})
	}

	// 2. Replacement Plex part (p2 replacing p1) must be rejected after deferred Analyze as well.
	t.Run("replacement_part_after_deferred_analyze", func(t *testing.T) {
		fake := newFakeMPG(t, "srv-1")
		cfg, video := mpgTestSetup(t, fake.server.URL)
		item := db.MediaItem{
			Key: "Movies:1", RatingKey: "1", Library: "Movies", Kind: "movie", Title: "Movie",
			Status: "pending", Missing: []string{"previews"},
			FileParts: []db.MediaFilePart{{Path: video, Key: "p1", Size: 10}},
		}
		ad := newCoordAdapter(item)
		w, d := newTestWorker(t, ad, cfg)
		w.verifyGrace = 0
		w.startDeadline = 0
		_ = d.UpsertItems(w.rec.ID, []db.MediaItem{item})

		w.processItem(&item, cfg)
		fake.mu.Lock()
		fake.jobs["mpg-job-1"]["status"] = "completed"
		fake.mu.Unlock()
		w.reconcileReservation(t.Context(), cfg)

		// Now Plex replaces p1 with p2 (same path, size, ratingKey) and reports no missing caps.
		ad.mu.Lock()
		ad.items["1"].FileParts = []db.MediaFilePart{{Path: video, Key: "p2", Size: 10}}
		ad.items["1"].Missing = nil
		ad.items["1"].Status = "complete"
		ad.mu.Unlock()

		// Directly test finishPublishedAnalyzeReservation with p1 reservation against p2 item.
		res := db.AnalysisReservation{
			ServerID: w.rec.ID, OperationID: "op-analyze-p1", Provider: "plex", Capability: "previews",
			SubjectKind: "mpg_publication_analyze", SubjectKey: item.Key, ItemKey: item.Key, RatingKey: "1",
			Library: "Movies", PartKey: "p1", FilePath: video, Lifecycle: "submitted",
		}
		_, _, _ = d.ReserveAnalysisSlot(res)
		if w.tryCompleteReservation(t.Context(), cfg, &res) {
			t.Fatal("tryCompleteReservation must not accept replacement part p2 for p1 reservation")
		}
		w.finishPublishedAnalyzeReservation(t.Context(), cfg, &res)
		got, _ := d.GetItem(w.rec.ID, item.Key)
		if got.Status == "complete" {
			t.Fatalf("finishPublishedAnalyzeReservation must not complete item when p1 was replaced by p2: %+v", got)
		}
	})
}
