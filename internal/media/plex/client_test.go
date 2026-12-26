package plex_test

import (
	"bytes"
	"context"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/fabsau/sweeparr/internal/media"
	"github.com/fabsau/sweeparr/internal/media/plex"
)

func TestPlexClientNumericAndStringJSON(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Plex-Token") != "tok123" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"MediaContainer":{"friendlyName":"SaunaPlex","version":"1.43.6"}}`))
	})
	mux.HandleFunc("/library/sections/1/all", func(w http.ResponseWriter, r *http.Request) {
		// Simulate real Plex bulk listing where Marker, Chapter, and Part.Stream are omitted
		_, _ = w.Write([]byte(`{
			"MediaContainer": {
				"totalSize": 1,
				"Metadata": [{
					"ratingKey": 101,
					"type": "episode",
					"title": "Pilot",
					"grandparentTitle": "Severance",
					"parentTitle": "Season 1",
					"duration": 1000,
					"chapterSource": "media",
					"Media": [{
						"hasVoiceActivity": true,
						"Part": [{
							"id": 55,
							"key": "/library/parts/55/file.mkv",
							"file": "/films/episode.mkv",
							"size": 1073741824,
							"indexes": "sd"
						}]
					}]
				}]
			}
		}`))
	})
	mux.HandleFunc("/library/metadata/101", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{
			"MediaContainer": {
				"Metadata": [{
					"ratingKey": 101,
					"type": "episode",
					"title": "Pilot",
					"grandparentTitle": "Severance",
					"parentTitle": "Season 1",
					"duration": 1000,
					"chapterSource": "media",
					"loudnessAnalysisVersion": "0.02",
					"Media": [{
						"hasVoiceActivity": true,
						"Part": [{
							"id": 55,
							"key": "/library/parts/55/file.mkv",
							"file": "/films/episode.mkv",
							"size": 1073741824,
							"indexes": "sd",
							"deepAnalysisVersion": "6",
							"Stream": [
								{"streamType": 1, "requiredBandwidths": "15000"},
								{"streamType": 2, "loudness": -18.4}
							]
						}]
					}],
					"Marker": [{"type": "intro", "startTimeOffset": 100, "endTimeOffset": 300}, {"type": "credits", "startTimeOffset": 800, "endTimeOffset": 990}, {"type": "commercial", "startTimeOffset": 400, "endTimeOffset": 500}],
					"Chapter": [{"id": 1, "index": 1, "thumb": "/library/media/1/chapterImages/1", "filter": "thumb=1"}]
				}]
			}
		}`))
	})
	mux.HandleFunc("/library/sections/1/prefs", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{
			"MediaContainer": {
				"Setting": [
					{"id": "enableIntroMarkerGeneration", "value": "true"},
					{"id": "enableAdMarkerGeneration", "value": "0"},
					{"id": "musicAnalysis", "value": "false"}
				]
			}
		}`))
	})
	mux.HandleFunc("/:/prefs", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{
			"MediaContainer": {
				"Setting": [
					{"id": "GenerateChapterThumbBehavior", "value": "never"},
					{"id": "ButlerTaskDeepMediaAnalysis", "value": true}
				]
			}
		}`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	c := plex.NewClient(ts.URL, "tok123", false)
	id, err := c.Identity(context.Background())
	if err != nil || id.FriendlyName != "SaunaPlex" {
		t.Fatalf("identity failed: %v %+v", err, id)
	}
	items, tot, err := c.ListSectionItems(context.Background(), media.Section{Key: "1", Title: "TV Shows", Type: "show"}, 0, 50)
	if err != nil || tot != 1 || len(items) != 1 {
		t.Fatalf("list section items failed: err=%v tot=%d len=%d", err, tot, len(items))
	}
	if item := items[0]; len(item.FileParts) != 1 || item.FileParts[0].Path != "/films/episode.mkv" ||
		len(item.Parts) != 1 || item.Parts[0] != "/library/parts/55/file.mkv" {
		t.Fatalf("Plex file identity and playback key must remain separate: %+v", item)
	}
	if items[0].Status != "complete" || len(items[0].Missing) != 0 {
		t.Fatalf("expected hydrated item with Media.hasVoiceActivity=true and batch markers/streams to be complete, got status=%s missing=%v", items[0].Status, items[0].Missing)
	}
	dis, err := c.LibraryDisabledCaps(context.Background(), "1")
	if err != nil || len(dis) != 3 {
		t.Fatalf("expected 3 disabled caps from section + server prefs (ads, sonic, chapters), got err=%v dis=%v", err, dis)
	}

	// Redirects must never be followed (prevents X-Plex-Token leak to external redirect target)
	leakedToken := false
	evilSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Plex-Token") != "" {
			leakedToken = true
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer evilSrv.Close()

	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, evilSrv.URL, http.StatusFound)
	}))
	defer redirSrv.Close()

	rc := plex.NewClient(redirSrv.URL, "super-secret-plex-tok", false)
	if _, err := rc.Identity(context.Background()); err == nil {
		t.Fatalf("expected redirect response to be rejected")
	}
	if leakedToken {
		t.Fatalf("X-Plex-Token was leaked across HTTP redirect!")
	}
}

func TestRestrictedPlexClientRejectsLoopbackResolution(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("restricted client reached a loopback service")
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer server.Close()
	endpoint := strings.Replace(server.URL, "127.0.0.1", "localhost", 1)
	client := plex.NewRestrictedClient(endpoint, "example-token", true)
	if _, err := client.Identity(t.Context()); err == nil || !strings.Contains(err.Error(), "blocked address") {
		t.Fatalf("expected a blocked address, got %v", err)
	}
}

func TestPartialHydrationCannotReplaceVerifiedCatalog(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/all") {
			w.Write([]byte(`{"MediaContainer":{"totalSize":2,"Metadata":[{"ratingKey":1},{"ratingKey":2}]}}`))
			return
		}
		w.Write([]byte(`{"MediaContainer":{"Metadata":[{"ratingKey":2}]}}`))
	}))
	defer srv.Close()
	c := plex.NewClient(srv.URL, "", false)
	if rows, _, err := c.ListSectionItems(t.Context(), media.Section{Key: "1", Type: "movie"}, 0, 500); err == nil || len(rows) != 0 {
		t.Fatal("partial page accepted", rows, err)
	}
	if _, err := c.InspectItem(t.Context(), "1", "Movies"); err == nil {
		t.Fatal("wrong rating key accepted")
	}
}

func TestVersionEvidenceIsScopedToOneMediaEntry(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"MediaContainer":{"Metadata":[{"ratingKey":"1","type":"episode","Marker":[{"type":"credits"}],"Media":[{"Part":[{"key":"a","file":"one","size":5,"indexes":"sd"}]},{"Part":[{"key":"b","file":"two","size":8}]},{"Part":[{"key":"c","file":"three","size":6,"indexes":"sd"},{"key":"d","file":"four","size":7}]}]}]}}`))
	}))
	defer server.Close()
	item, err := plex.NewClient(server.URL, "test", true).InspectItem(t.Context(), "1", "Video")
	if err != nil {
		t.Fatal(err)
	}
	if len(item.VersionMissing) != 4 ||
		slices.Contains(item.VersionMissing["a"], "previews") ||
		!slices.Contains(item.VersionMissing["b"], "previews") ||
		slices.Contains(item.VersionMissing["c"], "previews") ||
		!slices.Contains(item.VersionMissing["d"], "previews") ||
		!slices.Contains(item.VersionMissing["a"], "credits") {
		t.Fatalf("expected per-part preview evidence and stripped top-level markers, got %+v", item.VersionMissing)
	}
	if !slices.Contains(item.Missing, "previews") {
		t.Fatalf("item-wide previews must remain missing when any part lacks indexes=sd, got %v", item.Missing)
	}
}

func TestMultiPartDeepAnalysisRequiresAllVideoParts(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"MediaContainer":{"Metadata":[{"ratingKey":"2","type":"movie","Media":[{"Part":[{"key":"p1","file":"cd1.mkv","size":10,"indexes":"sd","deepAnalysisVersion":"6","Stream":[{"streamType":1,"requiredBandwidths":"5000"}]},{"key":"p2","file":"cd2.mkv","size":10,"indexes":"sd","Stream":[{"streamType":1}]}]}]}]}}`))
	}))
	defer server.Close()
	item, err := plex.NewClient(server.URL, "test", true).InspectItem(t.Context(), "2", "Movies")
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(item.Missing, "previews") {
		t.Fatalf("both parts have indexes=sd; previews should be satisfied, got %v", item.Missing)
	}
	if !slices.Contains(item.Missing, "deep_analysis") {
		t.Fatalf("part 2 lacks deep_analysis; item-wide deep_analysis must remain missing, got %v", item.Missing)
	}
	if slices.Contains(item.VersionMissing["p1"], "deep_analysis") || !slices.Contains(item.VersionMissing["p2"], "deep_analysis") {
		t.Fatalf("expected scoped deep_analysis evidence, got %+v", item.VersionMissing)
	}
}

func TestChapterBoundariesVsThumbnails(t *testing.T) {
	var validJPEGBuf bytes.Buffer
	if err := jpeg.Encode(&validJPEGBuf, image.NewGray(image.Rect(0, 0, 2, 2)), nil); err != nil {
		t.Fatal(err)
	}
	validJPEG := validJPEGBuf.Bytes()
	truncatedJPEG := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0x01}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/metadata/10"):
			// Chapter boundaries without thumb or filter must still report chapters missing.
			_, _ = w.Write([]byte(`{"MediaContainer":{"Metadata":[{"ratingKey":"10","type":"movie","Chapter":[{"id":1,"index":1},{"id":2,"index":2}],"Media":[{"id":10,"Part":[{"key":"p1","file":"a.mkv","size":10}]}]}]}}`))
		case strings.Contains(r.URL.Path, "/metadata/11"):
			// Chapters with valid explicit thumb images satisfy chapters.
			_, _ = w.Write([]byte(`{"MediaContainer":{"Metadata":[{"ratingKey":"11","type":"movie","Chapter":[{"id":1,"index":1,"thumb":"/library/media/11/chapterImages/1"},{"id":2,"index":2,"thumb":"/library/media/11/chapterImages/2"}],"Media":[{"id":11,"Part":[{"key":"p1","file":"b.mkv","size":10}]}]}]}}`))
		case strings.Contains(r.URL.Path, "/metadata/12"):
			// Truncated JPEG image must fail verification.
			_, _ = w.Write([]byte(`{"MediaContainer":{"Metadata":[{"ratingKey":"12","type":"movie","Chapter":[{"id":1,"index":1,"filter":"thumb=1"}],"Media":[{"id":12,"Part":[{"key":"p1","file":"c.mkv","size":10}]}]}]}}`))
		case strings.Contains(r.URL.Path, "/metadata/13"):
			// Thumb pointing to another media ID must be rejected.
			_, _ = w.Write([]byte(`{"MediaContainer":{"Metadata":[{"ratingKey":"13","type":"movie","Chapter":[{"id":1,"index":1,"thumb":"/library/media/999/chapterImages/1"}],"Media":[{"id":13,"Part":[{"key":"p1","file":"d.mkv","size":10}]}]}]}}`))
		case strings.Contains(r.URL.Path, "/metadata/14"):
			// Transient 500 error on image check must propagate as an inspection error (unknown).
			_, _ = w.Write([]byte(`{"MediaContainer":{"Metadata":[{"ratingKey":"14","type":"movie","Chapter":[{"id":1,"index":1,"filter":"thumb=1"}],"Media":[{"id":14,"Part":[{"key":"p1","file":"e.mkv","size":10}]}]}]}}`))
		case r.URL.Path == "/library/media/11/chapterImages/1" || r.URL.Path == "/library/media/11/chapterImages/2" || r.URL.Path == "/library/media/999/chapterImages/1":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(validJPEG)
		case r.URL.Path == "/library/media/12/chapterImages/1":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(truncatedJPEG)
		case r.URL.Path == "/library/media/14/chapterImages/1":
			http.Error(w, "plex outage", http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	c := plex.NewClient(server.URL, "test", true)
	boundariesOnly, err := c.InspectItem(t.Context(), "10", "Movies")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(boundariesOnly.Missing, "chapters") || !boundariesOnly.HasChapterBoundaries {
		t.Fatalf("chapter boundaries without thumbnails must require chapter thumbnails and record boundaries, got missing=%v hasBoundaries=%v", boundariesOnly.Missing, boundariesOnly.HasChapterBoundaries)
	}
	withThumbs, err := c.InspectItem(t.Context(), "11", "Movies")
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(withThumbs.Missing, "chapters") {
		t.Fatalf("chapters with valid JPEG thumb paths should be satisfied, got missing=%v", withThumbs.Missing)
	}
	trunc, err := c.InspectItem(t.Context(), "12", "Movies")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(trunc.Missing, "chapters") {
		t.Fatalf("truncated JPEG must not satisfy chapters, got missing=%v", trunc.Missing)
	}
	wrongMedia, err := c.InspectItem(t.Context(), "13", "Movies")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(wrongMedia.Missing, "chapters") {
		t.Fatalf("chapter thumb belonging to another media ID must be rejected, got missing=%v", wrongMedia.Missing)
	}
	if _, err := c.InspectItem(t.Context(), "14", "Movies"); err == nil {
		t.Fatal("expected transient 500 on chapter image to surface as inspection error (unknown)")
	}
}

func TestAuthoritativeSectionsAndEmptyPages(t *testing.T) {
	for _, tc := range []struct {
		body  string
		valid bool
	}{
		{`{}`, false},
		{`{"MediaContainer":{"size":2,"Directory":[{"key":"1","title":"Films","type":"movie"}]}}`, false},
		{`{"MediaContainer":{"size":0}}`, true},
		{`{"MediaContainer":{"size":1,"totalSize":2,"Directory":[{"key":"1","title":"Films","type":"movie"}]}}`, false},
	} {
		t.Run(tc.body, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(tc.body)) }))
			defer srv.Close()
			c := plex.NewClient(srv.URL, "token", false)
			secs, err := c.Sections(t.Context())
			if (err == nil) != tc.valid || (tc.valid && secs == nil) {
				t.Fatal(secs, err)
			}
			_, _, err = c.ListSectionItems(t.Context(), media.Section{Key: "1", Type: "movie"}, 0, 25)
			if (err == nil) != tc.valid {
				t.Fatal(err)
			}
		})
	}
}
