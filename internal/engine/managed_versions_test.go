package engine

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/media"
)

func TestManagedVersionsAcrossInstances(t *testing.T) {
	for _, kind := range []string{"episode", "movie"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			cfg := config.DefaultScannerConfig()
			cfg.EnabledLibraries = []string{"Video"}
			cfg.LibraryCapabilities = map[string][]string{"Video": {"previews"}}
			cfg.Arr = &config.ArrConfig{Enabled: true}
			cfg.Uploads = &config.UploadConfig{Enabled: true, StagingDir: filepath.Join(root, "staging"), Mappings: []config.UploadMapping{{Source: root, Remote: "drive", AnalysisMode: "required"}}}
			item := db.MediaItem{Key: "Video:1", RatingKey: "1", Library: "Video", Kind: kind, Status: "pending", VersionMissing: map[string][]string{"hd": {"previews"}, "uhd": {}}}
			for _, name := range []string{"hd", "uhd", "orphan"} {
				dir := filepath.Join(root, name)
				if err := os.Mkdir(dir, 0700); err != nil {
					t.Fatal(err)
				}
				file := filepath.Join(dir, "video.mkv")
				if err := os.WriteFile(file, []byte("video"), 0600); err != nil {
					t.Fatal(err)
				}
				item.FileParts = append(item.FileParts, db.MediaFilePart{Key: name, Path: file, Size: 5})
				if name == "orphan" {
					continue
				}
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/api/v3/episode/7":
						fmt.Fprint(w, `{"id":7,"seriesId":2,"hasFile":true,"episodeFileId":9}`)
					case "/api/v3/episodefile/9":
						fmt.Fprint(w, `{"id":9,"seriesId":2,"path":"/data/video.mkv","size":5}`)
					case "/api/v3/movie/7":
						fmt.Fprint(w, `{"id":7,"hasFile":true,"movieFile":{"id":9,"path":"/data/video.mkv","size":5}}`)
					default:
						http.NotFound(w, r)
					}
				}))
				t.Cleanup(server.Close)
				manager := "sonarr"
				if kind == "movie" {
					manager = "radarr"
				}
				cfg.Arr.Instances = append(cfg.Arr.Instances, config.ArrInstance{Name: name, Kind: manager, URL: server.URL, APIKey: "test", Enabled: true, Library: "Video", PathMappings: []config.PathMapping{{Remote: "/data", Local: dir}}})
			}
			adapter := &mockMediaAdapter{items: []db.MediaItem{item}, sections: []media.Section{{Key: "1", Title: "Video", Locations: []string{root}}}}
			worker, d := newTestWorker(t, adapter, cfg)
			if err := d.UpsertItems(worker.rec.ID, adapter.items); err != nil {
				t.Fatal(err)
			}
			for i, inst := range cfg.Arr.Instances {
				if err := d.ReplaceArrInstanceItems(worker.rec.ID, inst.Name, []db.ArrItem{{ExternalID: 7, InstanceKind: inst.Kind, Kind: kind, PlexItemKey: item.Key, MappedPath: item.FileParts[i].Path, HasFile: true}}); err != nil {
					t.Fatal(err)
				}
			}
			for _, part := range item.FileParts {
				info, _ := os.Stat(part.Path)
				_, _ = d.StableImport(worker.rec.ID, part.Path, uploadIdentity(info), time.Now().Unix()-60, 30)
			}
			if ok, _ := worker.observeBackfillItem(item, cfg); !ok {
				t.Fatal("registration failed")
			}
			worker.processItem(&item, cfg)
			j, err := d.AcquireUpload(worker.rec.ID)
			if err != nil || j.VerifiedPartKey != "uhd" || j.Path != item.FileParts[1].Path {
				t.Fatal(j, err)
			}
			if d.UploadSummary(worker.rec.ID).Waiting != 2 {
				t.Fatal("unmanaged or unverified version released")
			}
			if err := worker.checkOwner(t.Context(), cfg, &item, item.FileParts[2]); err == nil {
				t.Fatal("unmanaged file accepted")
			}
			if res, err := worker.SubmitArrInstanceEvent(t.Context(), cfg.Arr.Instances[1].Kind, "uhd", "system", "Video", []string{"/data/video.mkv"}, nil); err != nil || len(res.Triggers) != 1 || res.Triggers[0].Dir != filepath.Join(root, "uhd") {
				t.Fatal(res, err)
			}
			if _, err := worker.SubmitArrEvent(t.Context(), cfg.Arr.Instances[1].Kind, "system", "Video", []string{"/data/video.mkv"}, nil); err == nil {
				t.Fatal("ambiguous instance mapping accepted")
			}
		})
	}
}

func TestRetireMissingImportOnlyAfterArrUpgradeAndVerifiedUpload(t *testing.T) {
	root := t.TempDir()
	old := filepath.Join(root, "old.mkv")
	next := filepath.Join(root, "new.mkv")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/history/since":
			if r.URL.Query().Get("eventType") != "5" {
				t.Error("wrong history filter")
			}
			fmt.Fprintf(w, `[{"episodeId":7,"eventType":"episodeFileDeleted","date":%q,"sourceTitle":%q,"data":{"reason":"Upgrade"}}]`, time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), old)
		case "/api/v3/episode/7":
			fmt.Fprint(w, `{"id":7,"seriesId":2,"hasFile":true,"episodeFileId":9}`)
		case "/api/v3/episodefile/9":
			fmt.Fprintf(w, `{"id":9,"seriesId":2,"path":%q,"size":5}`, next)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	cfg := config.DefaultScannerConfig()
	inst := config.ArrInstance{Name: "Sonarr", Kind: "sonarr", Enabled: true, URL: server.URL, APIKey: "test"}
	cfg.Arr = &config.ArrConfig{Enabled: true, Instances: []config.ArrInstance{inst}}
	worker, d := newTestWorker(t, &mockMediaAdapter{}, cfg)
	tr := &PendingArrTrigger{attempts: 9, Source: "Sonarr", files: map[string]struct{}{old: {}}}
	check := func(want bool) {
		t.Helper()
		if worker.replacedImportBatch(t.Context(), cfg, tr, tr.files) != want {
			t.Fatalf("expected superseded=%t", want)
		}
	}
	check(false)
	id := worker.rec.ID
	if _, err := d.AddUpload(id, db.UploadJob{Path: next, Bytes: 5, ItemKey: "episode", Identity: "v2", Status: "waiting_scan"}); err != nil {
		t.Fatal(err)
	}
	jobs, err := d.UploadsForScan(id, "episode")
	if err != nil || len(jobs) != 1 {
		t.Fatal(err)
	}
	j := jobs[0]
	if err = d.SetUploadScanReady(id, j.ID, "part"); err != nil {
		t.Fatal(err)
	}
	if err = d.UpdateUpload(id, j.ID, "uploaded", "", 0); err != nil {
		t.Fatal(err)
	}
	check(false)
	if err = d.SaveCapabilityReports(id, j, []db.CapabilityReport{{Name: "credits", State: "verified"}}); err != nil {
		t.Fatal(err)
	}
	check(true)
	tr.files[filepath.Join(root, "unknown.mkv")] = struct{}{}
	check(false)
	delete(tr.files, filepath.Join(root, "unknown.mkv"))
	if err = os.WriteFile(old, []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	check(false)
}
