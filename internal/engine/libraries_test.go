package engine

import (
	"errors"
	"testing"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/media"
)

func TestRemoveLastLibraryAndEnableAgain(t *testing.T) {
	cfg := config.DefaultScannerConfig()
	cfg.EnabledLibraries = []string{"Series"}
	item := makeEpisode("Series", "1", "Show", 1, 1, "10", "intro")
	ad := &mockMediaAdapter{sections: []media.Section{{Key: "1", Title: "Series", Type: "show"}}, items: []db.MediaItem{item}}
	w, d := newTestWorker(t, ad, cfg)
	defer w.cancel()
	w.syncCatalog(true)
	job := db.UploadJob{ItemKey: item.Key, Library: item.Library, Path: item.FileParts[0].Path, Identity: "original", Status: "waiting_scan"}
	if ok, err := d.AddUpload(w.rec.ID, job); err != nil || !ok {
		t.Fatal(ok, err)
	}
	d.AddScanHistory(db.HistoryRow{ServerID: w.rec.ID, ItemKey: item.Key, Library: item.Library, Status: "waiting", FinishedAt: time.Now().Unix()})
	off := cfg
	off.EnabledLibraries = []string{}
	if _, err := w.UpdateConfig(off, true); err != nil {
		t.Fatal(err)
	}
	if got, err := d.GetItem(w.rec.ID, item.Key); err != nil || got != nil {
		t.Fatal("disabled item survived", got, err)
	}
	if added, err := w.registerCatalogUpload(job); added || !errors.Is(err, ErrLibraryDenied) {
		t.Fatal("late upload resurrected", added, err)
	}
	if err := d.RefreshItem(w.rec.ID, item); err != nil {
		t.Fatal(err)
	}
	if _, queued, err := w.IngestItem(t.Context(), "1", "Series"); !errors.Is(err, ErrLibraryDenied) || queued {
		t.Fatal(queued, err)
	}
	if res, err := w.SubmitArrEvent(t.Context(), "Sonarr", "test", "Series", nil, nil); err != nil || res.Accepted {
		t.Fatal(res, err)
	}
	w.syncCatalog(true)
	status := w.GetStatus()
	if len(status["libraries"].([]db.LibrarySummary)) != 0 || len(status["available_libraries"].([]db.LibrarySummary)) != 1 || status["totals"].(db.Aggregates).Total != 0 {
		t.Fatal("disabled library must appear only in settings")
	}
	if history, err := d.QueryScanHistory(w.rec.ID, 10); err != nil || len(history) != 1 {
		t.Fatal(history, err)
	}
	if jobs, err := d.UploadsForScan(w.rec.ID, item.Key); err != nil || len(jobs) != 0 {
		t.Fatal(jobs, err)
	}
	if _, err := w.UpdateConfig(cfg, true); err != nil {
		t.Fatal(err)
	}
	w.syncCatalog(false)
	if got, err := d.GetItem(w.rec.ID, item.Key); err != nil || got == nil {
		t.Fatal("missing re-enabled item", err)
	}
	if ok, err := d.AddUpload(w.rec.ID, job); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if _, err := d.AcquireUpload(w.rec.ID); !errors.Is(err, db.ErrNotFound) {
		t.Fatal("restored upload bypassed analysis", err)
	}
}

func TestPlexLibraryRemovalAndEmptySection(t *testing.T) {
	cfg := config.DefaultScannerConfig()
	cfg.EnabledLibraries = []string{"Films", "Gone", "Empty"}
	cfg.LibraryPriority = []string{"Gone", "Films"}
	cfg.LibraryCapabilities = map[string][]string{"Gone": {"intro"}, "Films": {"credits"}}
	cfg.BestEffort = map[string][]string{"Gone": {"intro"}}
	cfg.LibraryTriggers = map[string][]string{"Gone": {"intros"}}
	ad := &mockMediaAdapter{items: []db.MediaItem{{Library: "Films", Key: "Films:1", Kind: "movie", RatingKey: "1"}}}
	w, d := newTestWorker(t, ad, cfg)
	defer w.cancel()
	if err := d.UpsertItems(w.rec.ID, []db.MediaItem{makeEpisode("Gone", "2", "Show", 1, 1, "s", "intro"), {Key: "Empty:1", Library: "Empty", Kind: "track"}}); err != nil {
		t.Fatal(err)
	}
	if err := d.SetLibraryDisabledCaps(w.rec.ID, "Gone", []string{"ads"}); err != nil {
		t.Fatal(err)
	}
	if err := d.UpsertSeasonBatch(db.SeasonAnalysisBatch{ServerID: w.rec.ID, Library: "Gone", SeasonKey: "s"}); err != nil {
		t.Fatal(err)
	}
	w.syncCatalog(false)
	if got, err := d.GetItem(w.rec.ID, "Gone:2"); err != nil || got == nil {
		t.Fatal("invalid snapshot purged catalog", err)
	}
	ad.sections = []media.Section{{Key: "1", Title: "Films", Type: "movie"}, {Key: "3", Title: "Empty", Type: "artist"}}
	w.syncCatalog(false)
	servers, err := d.ListServers()
	if err != nil || len(servers) != 1 {
		t.Fatal(err)
	}
	got := servers[0].Config
	if len(got.EnabledLibraries) != 2 || len(got.LibraryPriority) != 1 || len(got.LibraryCapabilities) != 1 || len(got.BestEffort) != 0 || len(got.LibraryTriggers) != 0 {
		t.Fatal("stale library settings")
	}
	if _, ok := d.GetDisabledCapsMap(w.rec.ID)["Gone"]; ok {
		t.Fatal("stale preferences")
	}
	if b, err := d.GetSeasonBatch(w.rec.ID, "Gone", "s"); err != nil || b != nil {
		t.Fatal("stale season", b, err)
	}
	if agg, _, err := d.GetAggregates(w.rec.ID); err != nil || agg.Total != 1 {
		t.Fatal(agg, err)
	}
	if libs := w.ListLibraries(); len(libs) != 2 || libs[0].Title != "Empty" || libs[0].Total != 0 || libs[1].Title != "Films" {
		t.Fatal(libs)
	}
}
