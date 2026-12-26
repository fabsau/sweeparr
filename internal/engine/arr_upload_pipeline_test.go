package engine

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/media"
)

func TestDelayedPlexPickupRetainsImportAndWaitsForAnalysis(t *testing.T) {
	source := t.TempDir()
	file := filepath.Join(source, "movie.mkv")
	if err := os.WriteFile(file, []byte("imported media"), 0600); err != nil {
		t.Fatal(err)
	}
	adapter := &mockMediaAdapter{sections: []media.Section{{Key: "1", Title: "Movies", Type: "movie", Locations: []string{source}}}}
	cfg := config.DefaultScannerConfig()
	cfg.EnabledLibraries = []string{"Movies"}
	cfg.WebhookPickupWaitSeconds = 2
	cfg.Paused = true
	cfg.Uploads = &config.UploadConfig{Enabled: true, StagingDir: filepath.Join(source, ".staging"), Mappings: []config.UploadMapping{{Source: source, Remote: "media"}}}
	worker, database := newTestWorker(t, adapter, cfg)
	result, err := worker.SubmitArrEvent(t.Context(), "Radarr", "radarr", "Movies", []string{file}, []string{"Movie"})
	if err != nil || !result.Accepted {
		t.Fatal(result, err)
	}
	trigger := worker.arrTriggers[result.Triggers[0].ID]
	info, _ := os.Stat(file)
	_, _ = database.StableImport(worker.rec.ID, file, uploadIdentity(info), time.Now().Unix()-31, 30)
	worker.executeArrTrigger(trigger)
	pending := worker.ListPendingArrTriggers()
	if len(pending) != 1 || pending[0].State != "debouncing" || trigger.attempts != 1 {
		t.Fatalf("late Plex pickup was dropped: %+v", pending)
	}
	if _, err := database.AcquireUpload(worker.rec.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("unimported media became transferable")
	}
	adapter.mu.Lock()
	adapter.items = []db.MediaItem{{Key: "1", RatingKey: "1", Title: "Movie", Library: "Movies", Kind: "movie", FileParts: []db.MediaFilePart{{Path: file, Key: "/library/parts/1/file.mkv", Size: int64(len("imported media"))}}, Missing: []string{"loudness"}, Status: "pending"}}
	adapter.mu.Unlock()
	worker.executeArrTrigger(trigger)
	if len(worker.ListPendingArrTriggers()) != 0 || database.UploadSummary(worker.rec.ID).Waiting != 1 {
		t.Fatal("import not registered for analysis")
	}
	if _, err := database.AcquireUpload(worker.rec.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("incomplete analysis became transferable")
	}
	if !worker.getCfgSnapshot().Paused {
		t.Fatal("Arr import cleared an explicit scanner pause")
	}
	item, err := database.GetItem(worker.rec.ID, "1")
	if err != nil || item == nil || item.PriorityPos == 0 {
		t.Fatal("import analysis was not queued")
	}
	jobs, files, err := worker.lockUploadsForAnalysis(item, cfg)
	if err != nil || len(files) != 1 {
		t.Fatal("could not lock imported file for analysis", err)
	}
	item.Status = "complete"
	item.Missing = nil
	if err := database.UpsertItems(worker.rec.ID, []db.MediaItem{*item}); err != nil {
		t.Fatal(err)
	}
	worker.uploadsAfterAnalysis(item, cfg, jobs, files)
	files[0].Close()
	job, err := database.AcquireUpload(worker.rec.ID)
	if err != nil || job.ItemKey != "1" {
		t.Fatalf("verified analysis did not release import: %+v %v", job, err)
	}
	// Tightening the policy after a job was queued must re-check readiness.
	item.Status = "pending"
	item.Missing = []string{"loudness"}
	if err := database.UpsertItems(worker.rec.ID, []db.MediaItem{*item}); err != nil {
		t.Fatal(err)
	}
	worker.Resume()
	worker.runUpload(context.Background(), cfg.Uploads, job)
	if database.UploadSummary(worker.rec.ID).Waiting != 1 {
		t.Fatal("queued job bypassed current analysis requirements")
	}
}

type timedOutPlexAnalysis struct{ *mockMediaAdapter }

func (*timedOutPlexAnalysis) TriggerAnalyze(context.Context, string, []string) (int, error) {
	return 0, context.DeadlineExceeded
}

func TestTimedOutPlexAnalysisKeepsExactImportWaiting(t *testing.T) {
	t.Parallel()
	source := t.TempDir()
	filename := filepath.Join(source, "movie.mkv")
	body := []byte("imported media")
	if err := os.WriteFile(filename, body, 0600); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultScannerConfig()
	cfg.EnabledLibraries = []string{"Movies"}
	cfg.Uploads = &config.UploadConfig{
		Enabled: true, StagingDir: filepath.Join(source, ".staging"),
		Mappings: []config.UploadMapping{{Source: source, Remote: "media", AnalysisMode: "required"}},
	}
	expected := db.MediaItem{Key: "1", RatingKey: "1", Library: "Movies", Kind: "movie", Title: "Movie",
		FileParts: []db.MediaFilePart{{Path: filename, Key: "/library/parts/1/file.mkv", Size: int64(len(body))}},
		Status:    "complete"}
	item := expected
	item.Status, item.Missing = "pending", []string{"loudness"}
	worker, database := newTestWorker(t, &timedOutPlexAnalysis{&mockMediaAdapter{items: []db.MediaItem{item}}}, cfg)
	if err := database.UpsertItems(worker.rec.ID, []db.MediaItem{item}); err != nil {
		t.Fatal(err)
	}
	locks, _ := lockArrFiles(cfg, map[string]struct{}{filename: {}})
	lock, found := locks[filename]
	if !found {
		t.Fatal("local import was not locked")
	}
	_, registered, err := worker.registerUploads(item, locks, cfg.Uploads)
	lock.file.Close()
	if err != nil || registered != 1 {
		t.Fatalf("local import was not registered: %v", err)
	}

	worker.processItem(&item, cfg)
	history, err := database.QueryScanHistory(worker.rec.ID, 10)
	if err != nil || len(history) != 1 || history[0].Status != "retry" {
		t.Fatalf("timeout was not recorded as a retry: %+v, %v", history, err)
	}
	if _, err := database.AcquireUpload(worker.rec.ID); !errors.Is(err, sql.ErrNoRows) || database.UploadSummary(worker.rec.ID).Waiting != 1 {
		t.Fatalf("Plex timeout made a file transferable: %v", err)
	}
}

func TestCoalescedImportsRetryOnlyUnfinishedFiles(t *testing.T) {
	source := t.TempDir()
	cfg := config.DefaultScannerConfig()
	cfg.EnabledLibraries = []string{"Series"}
	cfg.WebhookPickupWaitSeconds = 2
	cfg.Uploads = &config.UploadConfig{Enabled: true, StagingDir: filepath.Join(source, ".stage"), Mappings: []config.UploadMapping{{Source: source, Remote: "media", AnalysisMode: "required"}}}
	adapter := &mockMediaAdapter{sections: []media.Section{{Key: "1", Title: "Series", Type: "show", Locations: []string{source}}}}
	w, d := newTestWorker(t, adapter, cfg)
	var paths []string
	for _, name := range []string{"stale", "ready", "writing", "late"} {
		p := filepath.Join(source, name+".mkv")
		paths = append(paths, p)
		if err := os.WriteFile(p, []byte("media"), 0600); err != nil {
			t.Fatal(err)
		}
		info, _ := os.Stat(p)
		if name != "writing" {
			if _, err := d.StableImport(w.rec.ID, p, uploadIdentity(info), time.Now().Unix()-60, 30); err != nil {
				t.Fatal(err)
			}
		}
		if name == "late" {
			continue
		}
		size := info.Size()
		if name == "stale" {
			size--
		}
		adapter.items = append(adapter.items, db.MediaItem{Key: name, RatingKey: name, Title: name, Library: "Series", Kind: "episode", Status: "pending", Missing: []string{"credits"}, FileParts: []db.MediaFilePart{{Path: p, Key: "part" + name, Size: size}}})
	}
	res, err := w.SubmitArrEvent(t.Context(), "Sonarr", "sonarr", "Series", paths, nil)
	if err != nil || len(res.Triggers) != 1 {
		t.Fatal(res, err)
	}
	tr := w.arrTriggers[res.Triggers[0].ID]
	w.executeArrTrigger(tr)
	if d.UploadSummary(w.rec.ID).Waiting != 1 {
		t.Fatal(d.UploadSummary(w.rec.ID))
	}
	if jobs, err := d.UploadsForScan(w.rec.ID, "ready"); err != nil || len(jobs) != 1 {
		t.Fatal(jobs, err)
	}
	next := newServerWorker(d, w.rec, adapter).arrTriggers[tr.ID]
	if next == nil || next.FileCount != 3 || len(next.files) != 3 || next.RefreshRequested {
		t.Fatalf("bad remaining batch: %+v", next)
	}
	if _, ok := next.files[paths[1]]; ok {
		t.Fatal("ready sibling retained for replay")
	}
	tr.attempts = 14
	w.retryArrTrigger(tr, "Waiting for local file stability")
	if tr.FiresAt > time.Now().Add(5*time.Minute).Unix() {
		t.Fatal("growing file parked for too long")
	}
	w.retryArrTrigger(tr, "Waiting for Plex to import the exact local media file")
	if tr.attempts != 1 || tr.FiresAt > time.Now().Add(6*time.Second).Unix() {
		t.Fatal("long transfer consumed the Plex pickup retries")
	}
}
