package engine

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/media/plex"
)

// No webhook is delivered. The catalog contains a movie and a season pack.
// Exercise the HTTP Plex adapter, worker recovery, SQLite and a real isolated
// rclone daemon. No production service or credentials are involved.
func TestSeasonPackAndMovieRecoverAfterPlexOutage(t *testing.T) {
	cfg, remote := realRclone(t)
	m := &cfg.Uploads.Mappings[0]
	m.Accounts = nil
	m.AnalysisMode = "required"
	cfg.EnabledLibraries = []string{"Series", "Movies"}
	cfg.LibraryCapabilities = map[string][]string{"Series": {"intro", "credits"}, "Movies": {"credits"}}
	parts := map[string]db.MediaItem{}
	var online atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !online.Load() {
			http.Error(w, "restarting", http.StatusServiceUnavailable)
			return
		}
		item, ok := parts[strings.TrimPrefix(r.URL.Path, "/library/metadata/")]
		if !ok || r.Method != "GET" || r.URL.Query().Get("includeMarkers") != "1" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(400)
			return
		}
		part := item.FileParts[0]
		markers := []map[string]any{{"type": "credits", "startTimeOffset": 800, "endTimeOffset": 990}}
		if item.Kind == "episode" {
			markers = append(markers, map[string]any{"type": "intro", "startTimeOffset": 100, "endTimeOffset": 300})
		}
		meta := map[string]any{"ratingKey": item.RatingKey, "type": item.Kind, "title": item.Title, "parentRatingKey": "55", "duration": 1000, "Marker": markers, "Media": []any{map[string]any{"Part": []any{map[string]any{"key": part.Key, "file": part.Path, "size": part.Size}}}}}
		_ = json.NewEncoder(w).Encode(map[string]any{"MediaContainer": map[string]any{"Metadata": []any{meta}}})
	}))
	defer srv.Close()
	adapter := plex.NewClient(srv.URL, "demo", true)
	w, d := newTestWorker(t, adapter, cfg)
	var catalog []db.MediaItem
	for i := 0; i < 4; i++ {
		key := fmt.Sprint(i + 1)
		library, kind, name := "Series", "episode", "S01E0"+key+".mkv"
		if i == 0 {
			library, kind, name = "Movies", "movie", "Film.mkv"
		}
		path := filepath.Join(m.Source, name)
		if err := os.WriteFile(path, []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
		info, _ := os.Stat(path)
		_, _ = d.StableImport(w.rec.ID, path, uploadIdentity(info), time.Now().Unix()-40, 30)
		item := db.MediaItem{Key: library + ":" + key, RatingKey: key, Library: library, Kind: kind, Title: name, Status: "pending", Missing: []string{"credits"}, FileParts: []db.MediaFilePart{{Path: path, Key: "part" + key, Size: info.Size()}}}
		catalog = append(catalog, item)
		parts[key] = item
	}
	if err := d.UpsertItems(w.rec.ID, catalog); err != nil {
		t.Fatal(err)
	}
	w.reconcileCatalog(w.getCfgSnapshot(), true)
	if d.UploadSummary(w.rec.ID).Waiting != 4 {
		t.Fatal(d.UploadSummary(w.rec.ID))
	}
	w.processItem(&catalog[1], cfg)
	jobs, err := d.UploadsForScan(w.rec.ID, catalog[1].Key)
	if err != nil || len(jobs) != 1 || len(jobs[0].Evidence) == 0 || jobs[0].Evidence[0].State != "unknown" {
		t.Fatal(jobs, err)
	}
	online.Store(true)
	w = newServerWorker(d, w.rec, adapter)
	for i := range catalog {
		w.processItem(&catalog[i], cfg)
	}
	for range catalog {
		j, err := d.AcquireUpload(w.rec.ID)
		if err != nil || !j.AnalysisVerified {
			t.Fatal(j, err)
		}
		w.runUpload(t.Context(), cfg.Uploads, j)
	}
	w.reconcileCatalog(w.getCfgSnapshot(), true)
	summary := d.UploadSummary(w.rec.ID)
	if summary.Completed != 4 || summary.Pending+summary.Waiting+summary.Failed != 0 {
		t.Fatal(summary)
	}
	for _, item := range catalog {
		for _, root := range []string{remote, m.Source} {
			data, err := os.ReadFile(filepath.Join(root, item.Title))
			if err != nil || string(data) != item.Title {
				t.Fatal(item.Title, err)
			}
		}
	}
}
