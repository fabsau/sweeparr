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
	cfg.WebhookPickupWaitSeconds = 2
	cfg.Paused = true
	cfg.Uploads = &config.UploadConfig{Enabled: true, StagingDir: filepath.Join(source, ".staging"), Mappings: []config.UploadMapping{{Source: source, Remote: "media"}}}
	worker, database := newTestWorker(t, adapter, cfg)
	result, err := worker.SubmitArrEvent(t.Context(), "Radarr", "radarr", "Movies", []string{file}, []string{"Movie"})
	if err != nil || !result.Accepted {
		t.Fatal(result, err)
	}
	trigger := worker.arrTriggers[result.Triggers[0].ID]
	worker.executeArrTrigger(trigger)
	pending := worker.ListPendingArrTriggers()
	if len(pending) != 1 || pending[0].State != "debouncing" || trigger.attempts != 1 {
		t.Fatalf("late Plex pickup was dropped: %+v", pending)
	}
	if _, err := database.AcquireUpload(worker.rec.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("unimported media became transferable")
	}
	adapter.mu.Lock()
	adapter.items = []db.MediaItem{{Key: "1", RatingKey: "1", Title: "Movie", Library: "Movies", Kind: "movie", Parts: []string{file}, Missing: []string{"loudness"}, Status: "pending"}}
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
	worker.runUpload(context.Background(), cfg.Uploads, job, map[string]time.Time{})
	if database.UploadSummary(worker.rec.ID).Waiting != 1 {
		t.Fatal("queued job bypassed current analysis requirements")
	}
}
