package engine

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/media"
)

func markerFixture(t *testing.T, cap string) (*ServerWorker, *coordAdapter, config.ScannerConfig, db.MediaItem, db.UploadJob) {
	t.Helper()
	root := t.TempDir()
	item := makeEpisode("Series", "1", "Show", 1, 1, "10", cap)
	item.IsDVR = cap == "ads"
	path := filepath.Join(root, "episode.mkv")
	item.FileParts[0].Path = path
	if err := os.WriteFile(path, make([]byte, 1024), 0600); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultScannerConfig()
	cfg.MaxAttempts = 1
	cfg.EnabledLibraries = []string{"Series"}
	cfg.LibraryCapabilities = map[string][]string{"Series": {cap}}
	cfg.Uploads = &config.UploadConfig{Enabled: true, StagingDir: filepath.Join(root, ".stage"), Mappings: []config.UploadMapping{{Source: root, AnalysisMode: "required", Remote: "test"}}}
	ad := newCoordAdapter(item)
	w, d := newTestWorker(t, ad, cfg)
	w.verifyGrace = 0
	w.seasonQuietWindow = 0
	t.Cleanup(w.cancel)
	if err := d.UpsertItems(w.rec.ID, []db.MediaItem{item}); err != nil {
		t.Fatal(err)
	}
	job := db.UploadJob{ItemKey: item.Key, Library: item.Library, Path: path, Identity: uploadIdentity(fi), Bytes: 1024, Status: "waiting_scan"}
	if ok, err := d.AddUpload(w.rec.ID, job); err != nil || !ok {
		t.Fatal(ok, err)
	}
	return w, ad, cfg, item, job
}

func observeDetector(t *testing.T, w *ServerWorker, ad *coordAdapter, cfg config.ScannerConfig, activity media.ActivityInfo) {
	t.Helper()
	ad.setActivities(activity)
	w.reconcileReservation(t.Context(), cfg)
	ad.setActivities()
	w.reconcileReservation(t.Context(), cfg)
	w.reconcileReservation(t.Context(), cfg)
}

func TestObservedMarkerCheckSurvivesRestartAndUploadRecheck(t *testing.T) {
	for _, cap := range []string{"intro", "credits", "ads"} {
		t.Run(cap, func(t *testing.T) {
			w, ad, cfg, item, job := markerFixture(t, cap)
			w.processItem(&item, cfg)
			act := media.ActivityInfo{Type: "media.generate." + cap, UUID: "detector", Subtitle: "Show S01 E01", Progress: 72}
			if cap == "intro" {
				act.Type = "media.generate.intros"
				act.Subtitle = "Show S01"
			}
			observeDetector(t, w, ad, cfg, act)
			if _, err := w.db.AcquireUpload(w.rec.ID); !errors.Is(err, db.ErrNotFound) {
				t.Fatal("released before inspection", err)
			}
			again := newServerWorker(w.db, w.rec, ad)
			defer again.cancel()
			again.processItem(&item, cfg)
			ready, err := w.db.AcquireUpload(w.rec.ID)
			if err != nil || !ready.AnalysisVerified || len(ad.triggerNames()) != 1 {
				t.Fatal("expected one observed run", err, ready, ad.triggerNames())
			}
			f, err := os.Open(job.Path)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			info, err := f.Stat()
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := again.authorizeFreshUpload(t.Context(), cfg.Uploads, ready, f, info); err != nil {
				t.Fatal(err)
			}
			page := []db.MediaItem{item}
			page[0].Missing = slices.Clone(item.Missing)
			if err := again.applyCatalogMarkerChecks(page); err != nil || len(page[0].Missing) > 0 {
				t.Fatal("catalog repeated check", page, err)
			}
			job.Identity = "replacement"
			if len(again.optionalResults(&item, cfg, []db.UploadJob{job})) != 0 {
				t.Fatal("replacement inherited result")
			}
			ad.items["1"].InvalidMarkers = []string{cap}
			if _, _, err := again.authorizeFreshUpload(t.Context(), cfg.Uploads, ready, f, info); !errors.Is(err, errAnalysisRequired) {
				t.Fatal("malformed marker passed", err)
			}
		})
	}
}

func TestMarkerChecksRequireUnambiguousRunEvenWhenBestEffort(t *testing.T) {
	for _, scenario := range []string{"failed", "unobserved", "ambiguous", "cancelled", "telemetry", "changed", "malformed", "interrupted", "generic", "no progress"} {
		t.Run(scenario, func(t *testing.T) {
			w, ad, cfg, item, j := markerFixture(t, "credits")
			cfg.BestEffort = cfg.LibraryCapabilities
			now := time.Now()
			w.nowFn = func() time.Time { return now }
			w.startDeadline = 0
			if scenario == "failed" {
				ad.onTrigger = func(string, []string) (int, error) { return 500, errors.New("rejected") }
			}
			w.processItem(&item, cfg)
			act := media.ActivityInfo{UUID: "detector", Type: "media.generate.credits", Subtitle: "Show S01 E01", Progress: 65}
			switch scenario {
			case "unobserved":
				act.Subtitle = "Other show S01 E01"
			case "ambiguous":
				act.UUID = ""
			case "no progress":
				act.Progress = 0
			case "generic":
				act.Type = "media.generate.markers"
			case "telemetry":
				ad.setActivitiesErr(errors.New("offline"))
				w.reconcileReservation(t.Context(), cfg)
				ad.setActivitiesErr(nil)
			case "cancelled":
				ad.setActivities(act)
				w.reconcileReservation(t.Context(), cfg)
				if err := w.CancelActivity(t.Context(), act.UUID); err != nil {
					t.Fatal(err)
				}
			case "malformed":
				ad.items["1"].InvalidMarkers = []string{"credits"}
			case "changed":
				ad.items["1"].FileParts[0].Key = "replaced"
			case "interrupted":
				w = newServerWorker(w.db, w.rec, ad)
				defer w.cancel()
				w.verifyGrace = 0
			}
			observeDetector(t, w, ad, cfg, act)
			p, err := w.db.AnalysisProgress(w.rec.ID, item.Key, analysisVersion(&item, []db.UploadJob{j}))
			if err != nil || p.Caps["credits"].MarkerCheckedAt != 0 {
				t.Fatal(p, err)
			}
			a := p.Caps["credits"]
			a.Requested = time.Now().Unix() - 3600
			p.Caps["credits"] = a
			if err := w.db.SaveAnalysisProgress(w.rec.ID, item.Key, p); err != nil {
				t.Fatal(err)
			}
			if len(w.optionalResults(&item, cfg, []db.UploadJob{j})) != 0 {
				t.Fatal("time alone allowed upload")
			}
		})
	}
}

func TestSeasonMarkerCheckBoundToMembershipAndParts(t *testing.T) {
	w, ad, cfg, item, j := markerFixture(t, "intro")
	second := makeEpisode("Series", "2", "Show", 1, 2, "10", "intro")
	third := makeEpisode("Series", "3", "Show", 1, 3, "10", "intro")
	if err := w.db.UpsertItems(w.rec.ID, []db.MediaItem{second, third}); err != nil {
		t.Fatal(err)
	}
	ad.items["2"] = &second
	ad.items["3"] = &third
	w.processItem(&item, cfg)
	third.FileParts[0].Key = "new"
	observeDetector(t, w, ad, cfg, media.ActivityInfo{UUID: "intro", Type: "media.generate.intros", Subtitle: "Show S01", Progress: 90})
	if len(w.optionalResults(&item, cfg, []db.UploadJob{j})) != 1 || len(w.optionalResults(&second, cfg, nil)) != 1 || len(w.optionalResults(&third, cfg, nil)) != 0 {
		t.Fatal("season result not scoped to unchanged members")
	}
	if err := w.db.UpsertItems(w.rec.ID, []db.MediaItem{third}); err != nil {
		t.Fatal(err)
	}
	if len(w.optionalResults(&item, cfg, []db.UploadJob{j})) != 0 {
		t.Fatal("changed season inherited result")
	}
}

func TestShortMarkerCheckPollsForProgress(t *testing.T) {
	now := time.Now()
	res := &db.AnalysisReservation{Provider: "plex", Capability: "intro", Lifecycle: "running", SubmittedAt: now.Unix()}
	if reservationPollInterval(res, now.Add(time.Second)) != 500*time.Millisecond || reservationPollInterval(res, now.Add(7*time.Second)) != 4*time.Second {
		t.Fatal("short detector polling window")
	}
}
