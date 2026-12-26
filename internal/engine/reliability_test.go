package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/media"
)

func TestVerifiedImportSkipsGenerationAndReleasesExactVersion(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "episode.mkv")
	if err := os.WriteFile(path, []byte("media"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultScannerConfig()
	cfg.EnabledLibraries = []string{"Series"}
	cfg.Uploads = &config.UploadConfig{Enabled: true, StagingDir: filepath.Join(root, ".stage"), Mappings: []config.UploadMapping{{Source: root, AnalysisMode: "required", Remote: "test"}}}
	item := db.MediaItem{Key: "Series:1", RatingKey: "1", Library: "Series", Kind: "episode", Status: "complete", FileParts: []db.MediaFilePart{{Path: path, Key: "part1", Size: 5}}}
	adapter := &mockMediaAdapter{items: []db.MediaItem{item}}
	worker, d := newTestWorker(t, adapter, cfg)
	if err := d.UpsertItems(worker.rec.ID, []db.MediaItem{item}); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(path)
	since := time.Now().Unix() - 35
	if ok, err := d.StableImport(worker.rec.ID, path, uploadIdentity(info), since, 30); err != nil || ok {
		t.Fatal(ok, err)
	}
	if ok, _ := worker.observeBackfillItem(item, cfg); !ok {
		t.Fatal("stable item not registered")
	}
	item.Missing = []string{"credits"}
	worker.processItem(&item, cfg)
	if adapter.analyzeCalls != 0 {
		t.Fatal("already verified item retriggered")
	}
	j, err := d.AcquireUpload(worker.rec.ID)
	if err != nil || !j.AnalysisVerified || j.VerifiedPartKey != "part1" || j.Identity != uploadIdentity(info) {
		t.Fatal(j, err)
	}
}

func TestGrowingFileAndDelayedAnalysisSurviveRestart(t *testing.T) {
	cfg := config.DefaultScannerConfig()
	cfg.LibraryCapabilities = map[string][]string{"Movies": {"credits"}}
	item := db.MediaItem{Key: "Movies:2", RatingKey: "2", Library: "Movies", Kind: "movie", Status: "pending", Missing: []string{"credits"}}
	adapter := &mockMediaAdapter{items: []db.MediaItem{item}}
	worker, d := newTestWorker(t, adapter, cfg)
	for _, tc := range []struct {
		id     string
		at     int64
		stable bool
	}{{"v1", 1, false}, {"v1", 29, false}, {"v2", 32, false}, {"v2", 61, false}, {"v2", 62, true}} {
		if ok, err := d.StableImport(worker.rec.ID, "/movie", tc.id, tc.at, 30); ok != tc.stable || err != nil {
			t.Fatal(tc, ok, err)
		}
	}
	if err := d.UpsertItems(worker.rec.ID, []db.MediaItem{item}); err != nil {
		t.Fatal(err)
	}
	worker.processItem(&item, cfg)
	next := newServerWorker(d, worker.rec, adapter)
	next.processItem(&item, cfg)
	if adapter.analyzeCalls != 1 {
		t.Fatalf("replayed pending analysis %d times", adapter.analyzeCalls)
	}
	adapter.items[0].Missing = nil
	next.processItem(&item, cfg)
	got, _ := d.GetItem(worker.rec.ID, item.Key)
	if got.Status != "complete" || adapter.analyzeCalls != 1 {
		t.Fatal(got)
	}
}

func TestRetainImportAfterRetryLimit(t *testing.T) {
	cfg := config.DefaultScannerConfig()
	cfg.EnabledLibraries = []string{"Movies"}
	adapter := &mockMediaAdapter{sections: []media.Section{{Key: "1", Title: "Movies", Locations: []string{"/movies"}}}}
	worker, d := newTestWorker(t, adapter, cfg)
	result, err := worker.SubmitArrEvent(t.Context(), "Radarr", "test", "Movies", []string{"/movies/title/movie.mkv"}, nil)
	if err != nil || !result.Accepted {
		t.Fatal(err)
	}
	trigger := worker.arrTriggers[result.Triggers[0].ID]
	for range 9 {
		worker.retryArrTrigger(trigger, "temporary failure")
	}
	recovered := newServerWorker(d, worker.rec, adapter).arrTriggers[trigger.ID]
	if recovered == nil || recovered.attempts != 9 || recovered.FiresAt <= time.Now().Unix() || len(recovered.files) != 1 {
		t.Fatal(recovered)
	}
}
func TestCleanerHonorsCancelledPass(t *testing.T) {
	cfg := config.DefaultScannerConfig()
	a := config.DefaultArrConfig()
	a.Enabled = true
	a.Instances = []config.ArrInstance{{Name: "Sonarr", Kind: "sonarr", Enabled: true}}
	cfg.Arr = &a
	worker, _ := newTestWorker(t, &mockMediaAdapter{}, cfg)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	checked, struck, removed, err := worker.RunArrCleanerNow(ctx, "test")
	if !errors.Is(err, context.Canceled) || checked+struck+removed != 0 {
		t.Fatal(checked, struck, removed, err)
	}
}

func TestBestEffortRequiresAnAttemptOnSameVersion(t *testing.T) {
	cfg := config.DefaultScannerConfig()
	cfg.LibraryCapabilities = map[string][]string{"Movies": {"chapters", "credits"}}
	cfg.BestEffort = map[string][]string{"Movies": {"chapters"}}
	item := db.MediaItem{Key: "Movies:2", RatingKey: "2", Library: "Movies", Kind: "movie", Status: "pending", Missing: []string{"chapters", "credits"}, FileParts: []db.MediaFilePart{{Path: "/films/a.mkv", Key: "file1", Size: 42}}}
	worker, d := newTestWorker(t, &mockMediaAdapter{}, cfg)
	if err := d.UpsertItems(worker.rec.ID, []db.MediaItem{item}); err != nil {
		t.Fatal(err)
	}
	if len(worker.optionalResults(&item, cfg, nil)) != 0 {
		t.Fatal("never requested")
	}
	a := db.CapabilityAttempt{Attempts: 1, Requested: time.Now().Unix() - 120}
	if err := d.SaveAnalysisProgress(worker.rec.ID, item.Key, db.AnalysisProgress{Version: analysisVersion(&item, nil), Caps: map[string]db.CapabilityAttempt{"chapters": a, "credits": a}}); err != nil {
		t.Fatal(err)
	}
	if got := worker.optionalResults(&item, cfg, nil); len(got) != 1 || got[0] != "chapters" {
		t.Fatal(got)
	}
	item.FileParts[0].Key = "file2"
	if len(worker.optionalResults(&item, cfg, nil)) != 0 {
		t.Fatal("reused old analysis")
	}
}

func TestSeasonRequestCoalescesWithoutSharingResults(t *testing.T) {
	cfg := config.DefaultScannerConfig()
	cfg.LibraryCapabilities = map[string][]string{"Series": {"intro"}}
	one := db.MediaItem{Key: "Series:1", RatingKey: "1", Library: "Series", Kind: "episode", SeasonKey: "44", Status: "pending", Missing: []string{"intro"}}
	two := one
	two.Key, two.RatingKey = "Series:2", "2"
	adapter := &mockMediaAdapter{items: []db.MediaItem{one, two}}
	w, d := newTestWorker(t, adapter, cfg)
	w.seasonQuietWindow = 0
	if err := d.UpsertItems(w.rec.ID, adapter.items); err != nil {
		t.Fatal(err)
	}
	w.processItem(&one, cfg)
	w.processItem(&two, cfg)
	got, _ := d.GetItem(w.rec.ID, two.Key)
	if adapter.analyzeCalls != 1 || got.Status == "complete" || got.NextRetryAt <= time.Now().Unix() {
		t.Fatal(adapter.analyzeCalls, got)
	}
}

func TestCleanerRotatesFromSavedDownload(t *testing.T) {
	a := []queueRecordGroup{{DownloadKey: "A"}, {DownloadKey: "B"}, {DownloadKey: "C"}}
	got := resumeCleaner(a, "b")
	if got[0].DownloadKey != "B" || got[2].DownloadKey != "A" || resumeCleaner(a, "gone")[0].DownloadKey != "A" {
		t.Fatal(got)
	}
}

func TestAmbiguousUpgradeTrackedWithoutRelease(t *testing.T) {
	cfg := config.DefaultScannerConfig()
	root := t.TempDir()
	cfg.EnabledLibraries = []string{"Series"}
	cfg.Uploads = &config.UploadConfig{Enabled: true, StagingDir: filepath.Join(root, "stage"), Mappings: []config.UploadMapping{{Source: root, AnalysisMode: "required", Remote: "test"}}}
	name := filepath.Join(root, "new.mkv")
	if err := os.WriteFile(name, []byte("video"), 0600); err != nil {
		t.Fatal(err)
	}
	item := db.MediaItem{Key: "Series:2", Library: "Series", RatingKey: "2", Kind: "episode", Status: "pending", FileParts: []db.MediaFilePart{{Path: filepath.Join(root, "old.mkv"), Key: "old", Size: 9}, {Path: name, Key: "new", Size: 5}}}
	adapter := &mockMediaAdapter{items: []db.MediaItem{item}}
	w, d := newTestWorker(t, adapter, cfg)
	w.seasonQuietWindow = 0
	if err := d.UpsertItems(w.rec.ID, adapter.items); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(name)
	_, _ = d.StableImport(w.rec.ID, name, uploadIdentity(info), time.Now().Unix()-40, 30)
	if !automaticCandidate(item, cfg) {
		t.Fatal("upgrade not tracked")
	}
	if ok, _ := w.observeBackfillItem(item, cfg); !ok {
		t.Fatal("missing registration")
	}
	w.processItem(&item, cfg)
	if d.UploadSummary(w.rec.ID).Waiting != 1 || adapter.analyzeCalls != 0 {
		t.Fatal("ambiguous analysis released")
	}
	adapter.items[0].FileParts = item.FileParts[1:]
	w.processItem(&item, cfg)
	j, err := d.AcquireUpload(w.rec.ID)
	if err != nil || j.VerifiedPartKey != "new" || !j.AnalysisVerified {
		t.Fatal(j, err)
	}
}

func TestBacklogPreviewDoesNotRegisterOrAdvanceObservation(t *testing.T) {
	cfg := config.DefaultScannerConfig()
	root := t.TempDir()
	cfg.Uploads = &config.UploadConfig{Enabled: true, StagingDir: filepath.Join(root, ".stage"), StabilitySeconds: 90, Mappings: []config.UploadMapping{{Source: root, Remote: "test", AnalysisMode: "required"}}}
	name := filepath.Join(root, "movie.mkv")
	if err := os.WriteFile(name, []byte("video"), 0600); err != nil {
		t.Fatal(err)
	}
	item := db.MediaItem{Key: "Movies:2", Library: "Movies", RatingKey: "2", Kind: "movie", Status: "pending", FileParts: []db.MediaFilePart{{Path: name, Key: "new", Size: 5}}}
	w, d := newTestWorker(t, &mockMediaAdapter{}, cfg)
	if err := d.UpsertItems(w.rec.ID, []db.MediaItem{item}); err != nil {
		t.Fatal(err)
	}
	report, err := w.PreviewBacklog(t.Context())
	if err != nil || report.Files != 1 || report.Bytes != 5 || d.UploadSummary(w.rec.ID).Waiting != 0 {
		t.Fatal(report, err)
	}
	info, _ := os.Stat(name)
	now := time.Now().Unix()
	for _, tc := range []struct {
		offset int64
		want   bool
	}{{0, false}, {31, false}, {90, true}} {
		ok, err := d.StableImport(w.rec.ID, name, uploadIdentity(info), now+tc.offset, 90)
		if err != nil || ok != tc.want {
			t.Fatal(tc, ok, err)
		}
	}
}
