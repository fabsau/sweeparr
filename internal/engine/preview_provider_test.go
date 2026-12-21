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
		if r.Header.Get("Auth-Token") != "secret-mpg-tok" {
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
			j := map[string]any{"id": id, "status": "waiting_retry", "server_id": body["server_id"], "file_paths": fps}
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
			j := map[string]any{"id": id, "status": "pending", "server_id": body["server_id"], "file_paths": fps}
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
			j := map[string]any{"id": id, "status": "pending", "server_id": body["server_id"], "file_paths": fps}
			f.mu.Lock()
			f.jobs[id] = j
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
		ServerID:          "flix-1",
		MediaRoot:         root,
		PathMappings:      []config.PathMapping{},
		ExcludedLibraries: []string{"HomeVideos"},
	}
	return cfg, video
}

func TestMPGSuccessAndNativeDisabledSeparation(t *testing.T) {
	fake := newFakeMPG(t, "flix-1")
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
	fake := newFakeMPG(t, "flix-1")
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
	fake := newFakeMPG(t, "flix-1")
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
	fake := newFakeMPG(t, "flix-1")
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
	fake := newFakeMPG(t, "flix-1")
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
	fake.jobs["recovered-99"] = map[string]any{"id": "recovered-99", "status": "running", "server_id": "flix-1", "file_paths": []string{video}}
	fake.mu.Unlock()
	_, _, _ = d.ReserveAnalysisSlot(db.AnalysisReservation{
		ServerID: w.rec.ID, OperationID: "op-lost", Provider: config.PreviewProviderMPG, Capability: "previews",
		SubjectKind: "item", SubjectKey: item.Key, ItemKey: item.Key, RatingKey: item.RatingKey, Library: item.Library,
		FilePath: video, Lifecycle: "submitted", StartDeadlineAt: time.Now().Unix() + 30,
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
	fake := newFakeMPG(t, "flix-1")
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
	// Native Plex disabled for chapters/intro/credits must NOT drop MPG-offloaded capabilities.
	_ = d.SetLibraryDisabledCaps(w.rec.ID, "Series", []string{"chapters", "intro", "credits"})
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

	// 3. Next capability is chapters via POST /api/jobs/manual.
	w.processItem(&ep1, cfg)
	if fake.submitCount.Load() != 1 || ad.callCount() != 0 {
		t.Fatalf("expected 1 MPG manual job for chapters, manual=%d plex=%d", fake.submitCount.Load(), ad.callCount())
	}
	fake.mu.Lock()
	fake.jobs["mpg-job-1"]["status"] = "completed"
	fake.mu.Unlock()
	ad.setMissing("1", nil)
	w.reconcileReservation(t.Context(), cfg)
	got1, _ := d.GetItem(w.rec.ID, ep1.Key)
	if got1.Status != "complete" {
		t.Fatalf("expected ep1 complete after MPG intro+credits+chapters verified in Plex, got %+v", got1)
	}

	// 4. Loudness offload via POST /api/loudness/jobs handling waiting_retry -> completed_with_warnings -> verified.
	cfg.LibraryCapabilities["Series"] = append(cfg.LibraryCapabilities["Series"], "loudness")
	cfg.PreviewProvider.Capabilities = append(cfg.PreviewProvider.Capabilities, "loudness")
	ep1.Missing = []string{"loudness"}
	ep1.Status = "pending"
	ad.setMissing("1", []string{"loudness"})
	_ = d.UpsertItems(w.rec.ID, []db.MediaItem{ep1})
	w.processItem(&ep1, cfg)
	if fake.loudCount.Load() != 1 || ad.callCount() != 0 {
		t.Fatalf("expected 1 MPG loudness job, loud=%d plex=%d", fake.loudCount.Load(), ad.callCount())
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
