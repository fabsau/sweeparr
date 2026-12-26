package engine

import (
	"bytes"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/media"
	"github.com/fabsau/sweeparr/internal/media/plex"
	"github.com/fabsau/sweeparr/internal/preview/mpg"
	"hash/crc32"
	"image"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestFLIX116VersionEvidence(t *testing.T) {
	for _, capName := range []string{"credits", "intro", "deep_analysis", "voice", "loudness", "chapters", "previews"} {
		t.Run(capName, func(t *testing.T) {
			item := db.MediaItem{FileParts: []db.MediaFilePart{{Key: "old", Size: 100}, {Key: "target", Size: 100}}, VersionMissing: map[string][]string{"old": {}, "target": {capName}}}
			if ok, _ := plexPartVerified(&item, capName, "target"); ok {
				t.Errorf("item-level result credited to missing target %s", capName)
			}
			delete(item.VersionMissing, "target")
			if ok, _ := plexPartVerified(&item, capName, "target"); ok {
				t.Error("absent per-version evidence was accepted")
			}
			item.Missing = []string{capName}
			item.VersionMissing["target"] = []string{}
			if ok, _ := plexPartVerified(&item, capName, "target"); !ok {
				t.Error("verified target blocked by sibling")
			}
		})
	}
}

func TestFLIX119ChapterImageGate(t *testing.T) {
	for _, tc := range []struct {
		name, chapters string
		imageCode      int
		shouldRelease  bool
	}{
		{"filterOnly404", `,"Chapter":[{"id":1178,"index":1,"filter":"thumb=1178"}]`, 404, false},
		{"sourceAlone", "", 404, false},
		{"mixed", `,"Chapter":[{"id":1178,"index":1,"thumb":"/library/media/22/chapterImages/1"},{"id":6676,"index":2,"filter":"thumb=6676"}]`, 404, false},
		{"filterOnly200", `,"Chapter":[{"id":1178,"index":1,"filter":"thumb=1178"}]`, 200, true},
		{"explicitThumb", `,"Chapter":[{"id":1178,"index":1,"thumb":"/library/media/22/chapterImages/1"}]`, 200, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "episode.mp4")
			if err := os.WriteFile(path, []byte("media"), 0600); err != nil {
				t.Fatal(err)
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/library/metadata/1":
					if r.Method != "GET" {
						w.WriteHeader(200)
						return
					}
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprintf(w, `{"MediaContainer":{"Metadata":[{"ratingKey":"1","type":"episode","title":"Test","chapterSource":"media","Media":[{"id":22,"Part":[{"key":"/library/parts/55/file.mp4","id":55,"size":5,"file":%q}]}]%s}]}}`, path, tc.chapters)
				case "/library/media/22/chapterImages/1", "/library/media/22/chapterImages/2":
					if tc.imageCode != 200 && !(tc.name == "mixed" && r.URL.Path == "/library/media/22/chapterImages/1") {
						http.NotFound(w, r)
						return
					}
					w.Header().Set("Content-Type", "image/jpeg")
					_ = jpeg.Encode(w, image.NewGray(image.Rect(0, 0, 2, 2)), nil)
				default:
					fmt.Fprint(w, `{"MediaContainer":{}}`)
				}
			}))
			defer srv.Close()
			adapter := plex.NewClient(srv.URL, "test", false)
			cfg := config.DefaultScannerConfig()
			cfg.EnabledLibraries = []string{"Series"}
			cfg.LibraryCapabilities = map[string][]string{"Series": {"chapters"}}
			cfg.Uploads = &config.UploadConfig{Enabled: true, StagingDir: filepath.Join(root, ".stage"), Mappings: []config.UploadMapping{{Source: root, AnalysisMode: "required", Remote: "test"}}}
			worker, d := newTestWorker(t, adapter, cfg)
			item, err := adapter.InspectItem(t.Context(), "1", "Series")
			if err != nil {
				t.Fatal(err)
			}
			item.Status = "pending"
			item.Missing = []string{"chapters"}
			if err := d.UpsertItems(worker.rec.ID, []db.MediaItem{*item}); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := d.StableImport(worker.rec.ID, path, uploadIdentity(info), time.Now().Unix()-35, 30); err != nil {
				t.Fatal(err)
			}
			if ok, _ := worker.observeBackfillItem(*item, cfg); !ok {
				t.Fatal("fixture not registered")
			}
			worker.processItem(item, cfg)
			job, err := d.AcquireUpload(worker.rec.ID)
			if tc.shouldRelease {
				if err != nil || !job.AnalysisVerified {
					t.Fatalf("positive control: %v", err)
				}
				return
			}
			if !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("required chapter image unverified, acquired=%t analysis_verified=%v part=%s err=%v", err == nil, job.AnalysisVerified, job.VerifiedPartKey, err)
			}
		})
	}
}

// Real rclone against two disposable local directories. The missing-image
// case must fail closed even when the file passed its initial inspection.
func TestFLIX119ChapterImageLostBeforeCopy(t *testing.T) {
	for _, lost := range []bool{false, true} {
		t.Run(fmt.Sprintf("lost=%v", lost), func(t *testing.T) {
			cfg, dest := realRclone(t)
			m := &cfg.Uploads.Mappings[0]
			m.AnalysisMode = "required"
			m.Accounts = nil
			m.VerifiedRemoteMount = dest
			cfg.LibraryCapabilities = map[string][]string{"Series": {"chapters"}}
			path := filepath.Join(m.Source, "example.mp4")
			if err := os.WriteFile(path, []byte("media"), 0600); err != nil {
				t.Fatal(err)
			}
			var gone atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/library/metadata/1":
					thumb := `,"thumb":"/library/media/22/chapterImages/1"`
					if gone.Load() {
						thumb = ""
					}
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprintf(w, `{"MediaContainer":{"Metadata":[{"ratingKey":"1","type":"episode","title":"Test","chapterSource":"media","Media":[{"id":22,"Part":[{"key":"/library/parts/55/file.mp4","id":55,"size":5,"file":%q}]}],"Chapter":[{"id":1178,"index":1,"filter":"thumb=1178"%s}]}]}}`, path, thumb)
				case "/library/media/22/chapterImages/1":
					if gone.Load() {
						http.NotFound(w, r)
						return
					}
					w.Header().Set("Content-Type", "image/jpeg")
					_ = jpeg.Encode(w, image.NewGray(image.Rect(0, 0, 2, 2)), nil)
				default:
					fmt.Fprint(w, `{"MediaContainer":{}}`)
				}
			}))
			defer srv.Close()
			adapter := plex.NewClient(srv.URL, "test", false)
			worker, d := newTestWorker(t, adapter, cfg)
			item, err := adapter.InspectItem(t.Context(), "1", "Series")
			if err != nil {
				t.Fatal(err)
			}
			if err := d.UpsertItems(worker.rec.ID, []db.MediaItem{*item}); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := d.StableImport(worker.rec.ID, path, uploadIdentity(info), time.Now().Unix()-35, 30); err != nil {
				t.Fatal(err)
			}
			if ok, _ := worker.observeBackfillItem(*item, cfg); !ok {
				t.Fatal("fixture not registered")
			}
			worker.processItem(item, cfg)
			j, err := d.AcquireUpload(worker.rec.ID)
			if err != nil || !j.AnalysisVerified {
				t.Fatalf("initial verification: %v", err)
			}
			gone.Store(lost)
			worker.runUpload(t.Context(), cfg.Uploads, j)
			_, srcErr := os.Stat(path)
			body, dstErr := os.ReadFile(filepath.Join(dest, "example.mp4"))
			if lost {
				if srcErr != nil || !os.IsNotExist(dstErr) || d.UploadSummary(worker.rec.ID).Waiting != 1 {
					t.Fatalf("chapter lost: source exists=%v copied=%v waiting=%d", srcErr == nil, dstErr == nil, d.UploadSummary(worker.rec.ID).Waiting)
				}
			} else if !os.IsNotExist(srcErr) || dstErr != nil || string(body) != "media" {
				t.Fatal("positive control failed")
			}
		})
	}
}

func TestFLIX119ChapterEndpointAndBoundedRequests(t *testing.T) {
	// 1. triggersForItem routes missing thumbnails on existing boundaries to
	// targeted non-forced chapter_thumbs, and missing boundaries to metadata analyze.
	withBounds := db.MediaItem{Kind: "episode", Missing: []string{"chapters"}, HasChapterBoundaries: true}
	if tr := triggersForItem(&withBounds, config.DefaultScannerConfig()); len(tr) != 1 || tr[0] != "chapter_thumbs" {
		t.Fatalf("expected targeted chapter_thumbs when boundaries exist, got %v", tr)
	}
	withoutBounds := db.MediaItem{Kind: "episode", Missing: []string{"chapters"}, HasChapterBoundaries: false}
	if tr := triggersForItem(&withoutBounds, config.DefaultScannerConfig()); len(tr) != 1 || tr[0] != "metadata" {
		t.Fatalf("expected metadata analyze when boundaries are absent, got %v", tr)
	}

	// 2. Stopping on first definitive 404 bounds image requests to 1 even with 5 chapters.
	var imgGets atomic.Int32
	var putPath atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPut:
			putPath.Store(r.URL.RequestURI())
			w.WriteHeader(200)
		case r.URL.Path == "/library/metadata/1":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"MediaContainer":{"Metadata":[{"ratingKey":"1","type":"episode","title":"Test","Media":[{"id":22,"Part":[{"key":"/library/parts/55/file.mp4","id":55,"size":5,"file":"/0/ep.mp4"}]}],"Chapter":[{"id":1,"index":1,"filter":"thumb=1"},{"id":2,"index":2,"filter":"thumb=2"},{"id":3,"index":3,"filter":"thumb=3"},{"id":4,"index":4,"filter":"thumb=4"},{"id":5,"index":5,"filter":"thumb=5"}]}]}}`)
		case r.URL.Path == "/library/media/22/chapterImages/1" || r.URL.Path == "/library/media/22/chapterImages/2":
			imgGets.Add(1)
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := plex.NewClient(srv.URL, "test", false)
	it, err := c.InspectItem(t.Context(), "1", "Series")
	if err != nil {
		t.Fatal(err)
	}
	if imgGets.Load() != 1 {
		t.Fatalf("expected InspectItem to stop after first 404 (1 image GET), got %d", imgGets.Load())
	}
	it.Missing = []string{"chapters"}
	if _, err := c.TriggerAnalyze(t.Context(), it.RatingKey, triggersForItem(it, config.DefaultScannerConfig())); err != nil {
		t.Fatal(err)
	}
	if got, _ := putPath.Load().(string); got != "/library/metadata/1/chapterThumbs?manual=1" {
		t.Fatalf("expected non-forced chapterThumbs?manual=1 PUT, got %q", got)
	}
}

func TestFLIX120ChapterEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, chapters string
	}{
		{"wrongIndex", `,"Chapter":[{"id":11,"index":2,"thumb":"/library/media/22/chapterImages/1"}]`},
		{"duplicateImage", `,"Chapter":[{"id":11,"index":1,"thumb":"/library/media/22/chapterImages/1"},{"id":12,"index":2,"thumb":"/library/media/22/chapterImages/1"}]`},
		{"brokenJPEG", `,"Chapter":[{"id":11,"index":1,"filter":"thumb=11"}]`},
		{"truncatedWebP", `,"Chapter":[{"id":11,"index":1,"filter":"thumb=11"}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "episode.mp4")
			if err := os.WriteFile(path, []byte("media"), 0600); err != nil {
				t.Fatal(err)
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/library/metadata/1":
					if r.Method != "GET" {
						w.WriteHeader(200)
						return
					}
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprintf(w, `{"MediaContainer":{"Metadata":[{"ratingKey":"1","type":"episode","title":"Test","chapterSource":"media","Media":[{"id":22,"Part":[{"key":"/library/parts/55/file.mp4","id":55,"size":5,"file":%q}]}]%s}]}}`, path, tc.chapters)
				case "/library/media/22/chapterImages/1", "/library/media/22/chapterImages/2":
					if r.URL.Path == "/library/media/22/chapterImages/2" {
						http.NotFound(w, r)
						return
					}
					if tc.name == "brokenJPEG" {
						w.Header().Set("Content-Type", "image/jpeg")
						w.Write([]byte{255, 216, 255, 0, 0, 0, 0, 0, 0, 0, 255, 217})
						return
					}
					if tc.name == "truncatedWebP" {
						w.Header().Set("Content-Type", "image/webp")
						w.Write([]byte("RIFF\x40\x00\x00\x00WEBPVP8 1234"))
						return
					}
					w.Header().Set("Content-Type", "image/jpeg")
					_ = jpeg.Encode(w, image.NewGray(image.Rect(0, 0, 2, 2)), nil)
				default:
					fmt.Fprint(w, `{"MediaContainer":{}}`)
				}
			}))
			defer srv.Close()
			adapter := plex.NewClient(srv.URL, "test", false)
			cfg := config.DefaultScannerConfig()
			cfg.EnabledLibraries = []string{"Series"}
			cfg.LibraryCapabilities = map[string][]string{"Series": {"chapters"}}
			cfg.Uploads = &config.UploadConfig{Enabled: true, StagingDir: filepath.Join(root, ".stage"), Mappings: []config.UploadMapping{{Source: root, AnalysisMode: "required", Remote: "test"}}}
			worker, d := newTestWorker(t, adapter, cfg)
			item, err := adapter.InspectItem(t.Context(), "1", "Series")
			if err != nil {
				t.Fatal(err)
			}
			item.Status = "pending"
			item.Missing = []string{"chapters"}
			if err := d.UpsertItems(worker.rec.ID, []db.MediaItem{*item}); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := d.StableImport(worker.rec.ID, path, uploadIdentity(info), time.Now().Unix()-35, 30); err != nil {
				t.Fatal(err)
			}
			if ok, _ := worker.observeBackfillItem(*item, cfg); !ok {
				t.Fatal("fixture not registered")
			}
			worker.processItem(item, cfg)
			job, err := d.AcquireUpload(worker.rec.ID)
			if !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("required chapter image unverified, acquired=%t analysis_verified=%v part=%s err=%v", err == nil, job.AnalysisVerified, job.VerifiedPartKey, err)
			}
		})
	}
}

func TestFLIX120ChapterCorruptBeforeCopy(t *testing.T) {
	for _, corrupt := range []bool{false, true} {
		t.Run(fmt.Sprintf("corrupt=%v", corrupt), func(t *testing.T) {
			cfg, dest := realRclone(t)
			m := &cfg.Uploads.Mappings[0]
			m.AnalysisMode = "required"
			m.Accounts = nil
			m.VerifiedRemoteMount = dest
			cfg.LibraryCapabilities = map[string][]string{"Series": {"chapters"}}
			path := filepath.Join(m.Source, "example.mp4")
			if err := os.WriteFile(path, []byte("media"), 0600); err != nil {
				t.Fatal(err)
			}
			var broken atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/library/metadata/1":
					thumb := `,"thumb":"/library/media/22/chapterImages/1"`
					if broken.Load() {
						thumb = ""
					}
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprintf(w, `{"MediaContainer":{"Metadata":[{"ratingKey":"1","type":"episode","title":"Test","chapterSource":"media","Media":[{"id":22,"Part":[{"key":"/library/parts/55/file.mp4","id":55,"size":5,"file":%q}]}],"Chapter":[{"id":1178,"index":1,"filter":"thumb=1178"%s}]}]}}`, path, thumb)
				case "/library/media/22/chapterImages/1":
					if broken.Load() {
						w.Header().Set("Content-Type", "image/jpeg")
						w.Write([]byte{255, 216, 255, 0, 0, 0, 0, 0, 0, 0, 255, 217})
						return
					}
					w.Header().Set("Content-Type", "image/jpeg")
					_ = jpeg.Encode(w, image.NewGray(image.Rect(0, 0, 2, 2)), nil)
				default:
					fmt.Fprint(w, `{"MediaContainer":{}}`)
				}
			}))
			defer srv.Close()
			adapter := plex.NewClient(srv.URL, "test", false)
			worker, d := newTestWorker(t, adapter, cfg)
			item, err := adapter.InspectItem(t.Context(), "1", "Series")
			if err != nil {
				t.Fatal(err)
			}
			if err := d.UpsertItems(worker.rec.ID, []db.MediaItem{*item}); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := d.StableImport(worker.rec.ID, path, uploadIdentity(info), time.Now().Unix()-35, 30); err != nil {
				t.Fatal(err)
			}
			if ok, _ := worker.observeBackfillItem(*item, cfg); !ok {
				t.Fatal("fixture not registered")
			}
			worker.processItem(item, cfg)
			j, err := d.AcquireUpload(worker.rec.ID)
			if err != nil || !j.AnalysisVerified {
				t.Fatalf("initial verification: %v", err)
			}
			broken.Store(corrupt)
			worker.runUpload(t.Context(), cfg.Uploads, j)
			_, srcErr := os.Stat(path)
			body, dstErr := os.ReadFile(filepath.Join(dest, "example.mp4"))
			if corrupt {
				if srcErr != nil || !os.IsNotExist(dstErr) || d.UploadSummary(worker.rec.ID).Waiting != 1 {
					t.Fatalf("chapter corrupt: source exists=%v copied=%v waiting=%d", srcErr == nil, dstErr == nil, d.UploadSummary(worker.rec.ID).Waiting)
				}
				// Verify stale verified receipt and release eligibility were cleared.
				jobs, _, _ := d.UploadJobs(worker.rec.ID, 1, 10, db.UploadFilters{})
				if len(jobs) != 1 || jobs[0].AnalysisVerified || jobs[0].VerifiedPartKey != "" {
					t.Fatalf("expected cleared release eligibility after contradictory check, got %+v", jobs)
				}
				for _, ev := range jobs[0].Evidence {
					if ev.Name == "chapters" && ev.State == "verified" {
						t.Fatalf("stale verified chapter receipt must not remain after contradictory inspection: %+v", jobs[0].Evidence)
					}
				}
			} else if !os.IsNotExist(srcErr) || dstErr != nil || string(body) != "media" {
				t.Fatal("positive control failed")
			}
		})
	}
}

func TestFLIX120ExcludedChapters(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/library/metadata/1":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"MediaContainer":{"Metadata":[{"ratingKey":"1","type":"episode","title":"Test","duration":1000,"Media":[{"id":22,"Part":[{"key":"p1","id":55,"size":5,"file":"/episode.mp4"}]}],"Marker":[{"type":"credits","startTimeOffset":800,"endTimeOffset":990}],"Chapter":[{"index":1,"filter":"thumb=11"}]}]}}`)
		case "/library/media/22/chapterImages/1":
			requests.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			fmt.Fprint(w, `{"MediaContainer":{}}`)
		}
	}))
	defer srv.Close()
	cfg := config.DefaultScannerConfig()
	cfg.LibraryCapabilities = map[string][]string{"Series": {"credits"}}
	w, d := newTestWorker(t, plex.NewClient(srv.URL, "test", false), cfg)
	defer w.cancel()
	item := db.MediaItem{Key: "Series:1", RatingKey: "1", Title: "Test", Library: "Series", Kind: "episode", Status: "pending", Missing: []string{"credits"}}
	if err := d.UpsertItems(w.rec.ID, []db.MediaItem{item}); err != nil {
		t.Fatal(err)
	}
	w.processItem(&item, cfg)
	got, e := d.GetItem(w.rec.ID, item.Key)
	if e != nil || got == nil {
		t.Fatal(e)
	}
	if requests.Load() != 0 || got.Status != "complete" {
		t.Fatalf("credits-only inspection made %d chapter requests, status=%s", requests.Load(), got.Status)
	}
}

func makeOversizedPNGHeader(width, height uint32) []byte {
	var buf bytes.Buffer
	buf.Write([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n'})
	var ihdr [13]byte
	binary.BigEndian.PutUint32(ihdr[0:4], width)
	binary.BigEndian.PutUint32(ihdr[4:8], height)
	ihdr[8] = 8 // bit depth
	ihdr[9] = 2 // RGB
	binary.Write(&buf, binary.BigEndian, uint32(len(ihdr)))
	buf.WriteString("IHDR")
	buf.Write(ihdr[:])
	crc := crc32.NewIEEE()
	crc.Write([]byte("IHDR"))
	crc.Write(ihdr[:])
	binary.Write(&buf, binary.BigEndian, crc.Sum32())
	binary.Write(&buf, binary.BigEndian, uint32(0))
	buf.WriteString("IEND")
	binary.Write(&buf, binary.BigEndian, uint32(0xAE426082))
	return buf.Bytes()
}

func TestFLIX120ChapterExtendedValidation(t *testing.T) {
	var validJPEG, validPNG bytes.Buffer
	if err := jpeg.Encode(&validJPEG, image.NewGray(image.Rect(0, 0, 4, 4)), nil); err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(&validPNG, image.NewGray(image.Rect(0, 0, 4, 4))); err != nil {
		t.Fatal(err)
	}
	truncatedJPEG := validJPEG.Bytes()[:len(validJPEG.Bytes())/2]
	malformedPNG := append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n', 0, 0, 0, 0, 'B', 'A', 'D', '!'}, []byte{'I', 'E', 'N', 'D', 0xAE, 0x42, 0x60, 0x82}...)
	oversizedPNG := makeOversizedPNGHeader(10000, 10000)

	var v1Gets, v2Gets, querySeen atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/library/metadata/101": // missing index
			fmt.Fprint(w, `{"MediaContainer":{"Metadata":[{"ratingKey":"101","type":"episode","Media":[{"id":22,"Part":[{"key":"p1","file":"/a.mp4","size":5}]}],"Chapter":[{"id":1,"filter":"thumb=1"}]}]}}`)
		case "/library/metadata/102": // unrelated artwork
			fmt.Fprint(w, `{"MediaContainer":{"Metadata":[{"ratingKey":"102","type":"episode","Media":[{"id":22,"Part":[{"key":"p1","file":"/a.mp4","size":5}]}],"Chapter":[{"id":1,"index":1,"thumb":"/library/metadata/102/thumb/999"}]}]}}`)
		case "/library/metadata/103": // malformed / off-origin thumb
			fmt.Fprint(w, `{"MediaContainer":{"Metadata":[{"ratingKey":"103","type":"episode","Media":[{"id":22,"Part":[{"key":"p1","file":"/a.mp4","size":5}]}],"Chapter":[{"id":1,"index":1,"thumb":"https://evil.example/library/media/22/chapterImages/1"}]}]}}`)
		case "/library/metadata/104": // excessive dimensions PNG
			fmt.Fprint(w, `{"MediaContainer":{"Metadata":[{"ratingKey":"104","type":"episode","Media":[{"id":40,"Part":[{"key":"p1","file":"/a.mp4","size":5}]}],"Chapter":[{"id":1,"index":1,"filter":"thumb=1"}]}]}}`)
		case "/library/metadata/105": // malformed PNG
			fmt.Fprint(w, `{"MediaContainer":{"Metadata":[{"ratingKey":"105","type":"episode","Media":[{"id":41,"Part":[{"key":"p1","file":"/a.mp4","size":5}]}],"Chapter":[{"id":1,"index":1,"filter":"thumb=1"}]}]}}`)
		case "/library/metadata/106": // truncated JPEG
			fmt.Fprint(w, `{"MediaContainer":{"Metadata":[{"ratingKey":"106","type":"episode","Media":[{"id":42,"Part":[{"key":"p1","file":"/a.mp4","size":5}]}],"Chapter":[{"id":1,"index":1,"filter":"thumb=1"}]}]}}`)
		case "/library/metadata/107": // valid PNG + legitimate query string
			fmt.Fprint(w, `{"MediaContainer":{"Metadata":[{"ratingKey":"107","type":"episode","Media":[{"id":43,"Part":[{"key":"p1","file":"/a.mp4","size":5}]}],"Chapter":[{"id":1,"index":1,"thumb":"/library/media/43/chapterImages/1?t=1700000000"}]}]}}`)
		case "/library/metadata/108": // multi-version: v1=51, v2=52
			fmt.Fprint(w, `{"MediaContainer":{"Metadata":[{"ratingKey":"108","type":"episode","Media":[{"id":51,"Part":[{"key":"p1","file":"/v1.mp4","size":5}]},{"id":52,"Part":[{"key":"p2","file":"/v2.mp4","size":6}]}],"Chapter":[{"id":1,"index":1,"thumb":"/library/media/51/chapterImages/1"}]}]}}`)
		case "/library/metadata/109": // transient 503
			fmt.Fprint(w, `{"MediaContainer":{"Metadata":[{"ratingKey":"109","type":"episode","Media":[{"id":60,"Part":[{"key":"p1","file":"/a.mp4","size":5}]}],"Chapter":[{"id":1,"index":1,"filter":"thumb=1"}]}]}}`)
		case "/library/media/22/chapterImages/1", "/library/metadata/102/thumb/999":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(validJPEG.Bytes())
		case "/library/media/40/chapterImages/1":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(oversizedPNG)
		case "/library/media/41/chapterImages/1":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(malformedPNG)
		case "/library/media/42/chapterImages/1":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(truncatedJPEG)
		case "/library/media/43/chapterImages/1":
			if r.URL.RawQuery == "t=1700000000" {
				querySeen.Add(1)
			}
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(validPNG.Bytes())
		case "/library/media/51/chapterImages/1":
			v1Gets.Add(1)
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(validJPEG.Bytes())
		case "/library/media/52/chapterImages/1":
			v2Gets.Add(1)
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(validPNG.Bytes())
		case "/library/media/60/chapterImages/1":
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := plex.NewClient(srv.URL, "test", false)
	for _, tc := range []struct {
		name, key string
		wantOK    bool
	}{
		{"missingIndex", "101", false},
		{"unrelatedArtwork", "102", false},
		{"offOriginPath", "103", false},
		{"excessiveDimensionsPNG", "104", false},
		{"malformedPNG", "105", false},
		{"truncatedJPEG", "106", false},
		{"validPNGWithQuery", "107", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			it, err := c.InspectItem(t.Context(), tc.key, "Series")
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			gotOK := !slices.Contains(it.Missing, "chapters")
			if gotOK != tc.wantOK {
				t.Fatalf("%s: chapters verified=%v, want %v (missing=%v)", tc.name, gotOK, tc.wantOK, it.Missing)
			}
		})
	}
	if querySeen.Load() != 1 {
		t.Fatalf("expected legitimate query string to be preserved, seen=%d", querySeen.Load())
	}

	// Transient failure must return an inspection error (unknown), not a definitive missing result.
	if _, err := c.InspectItem(t.Context(), "109", "Series"); err == nil {
		t.Fatal("expected HTTP 503 on chapter image to return an inspection error")
	}

	// Multi-version scoped inspection: targeting p2 must skip unrelated version p1 completely.
	itScoped, err := c.InspectItemWithOptions(t.Context(), "108", "Series", media.InspectOptions{
		VerifyChapters:    true,
		TargetPartMatcher: func(p db.MediaFilePart) bool { return p.Key == "p2" },
	})
	if err != nil {
		t.Fatalf("multi-version scoped inspect: %v", err)
	}
	if v1Gets.Load() != 0 || v2Gets.Load() != 1 {
		t.Fatalf("expected 0 requests for unrelated version v1 and 1 for target v2, got v1=%d v2=%d", v1Gets.Load(), v2Gets.Load())
	}
	if slices.Contains(itScoped.VersionMissing["p2"], "chapters") {
		t.Fatalf("expected target version p2 chapters verified via canonical endpoint, got %v", itScoped.VersionMissing["p2"])
	}
	if !slices.Contains(itScoped.VersionMissing["p1"], "chapters") {
		t.Fatalf("expected skipped unrelated version p1 to remain unverified for chapters, got %v", itScoped.VersionMissing["p1"])
	}
}

func TestFLIX120SeasonPollingZeroChapterRequests(t *testing.T) {
	var chapterGets atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/library/metadata/10", "/library/metadata/11":
			rk := r.URL.Path[len("/library/metadata/"):]
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"MediaContainer":{"Metadata":[{"ratingKey":%q,"parentRatingKey":"100","type":"episode","title":"Ep","Media":[{"id":22,"Part":[{"key":"p%s","id":55,"size":5,"file":"/ep%s.mp4"}]}],"Marker":[{"type":"intro"}],"Chapter":[{"id":1,"index":1,"filter":"thumb=1"}]}]}}`, rk, rk, rk)
		case "/library/media/22/chapterImages/1":
			chapterGets.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			fmt.Fprint(w, `{"MediaContainer":{}}`)
		}
	}))
	defer srv.Close()

	cfg := config.DefaultScannerConfig()
	cfg.LibraryCapabilities = map[string][]string{"Series": {"intro", "chapters"}}
	w, d := newTestWorker(t, plex.NewClient(srv.URL, "test", false), cfg)
	defer w.cancel()

	items := []db.MediaItem{
		{Key: "Series:10", RatingKey: "10", SeasonKey: "100", Title: "Ep 1", Library: "Series", Kind: "episode", Status: "pending", Missing: []string{"intro"}, FileParts: []db.MediaFilePart{{Key: "p10", Path: "/ep10.mp4", Size: 5}}},
		{Key: "Series:11", RatingKey: "11", SeasonKey: "100", Title: "Ep 2", Library: "Series", Kind: "episode", Status: "pending", Missing: []string{"intro"}, FileParts: []db.MediaFilePart{{Key: "p11", Path: "/ep11.mp4", Size: 5}}},
	}
	if err := d.UpsertItems(w.rec.ID, items); err != nil {
		t.Fatal(err)
	}
	res := &db.AnalysisReservation{
		OperationID: "op-season-100",
		ServerID:    w.rec.ID,
		ItemKey:     "Series:10",
		RatingKey:   "10",
		Library:     "Series",
		SeasonKey:   "100",
		Capability:  "intro",
		StartedAt:   time.Now().Unix() - 5,
		SubmittedAt: time.Now().Unix() - 10,
	}
	w.finishSeasonIntroReservation(t.Context(), cfg, res, nil, nil, "", time.Now().Unix(), reservationDiag{})
	if chapterGets.Load() != 0 {
		t.Fatalf("intro-only season polling made %d chapter image requests, want 0", chapterGets.Load())
	}
}

func TestFLIX121SeasonPreservesChapters(t *testing.T) {
	var chapterGets atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/library/metadata/10", "/library/metadata/11":
			rk := r.URL.Path[len("/library/metadata/"):]
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"MediaContainer":{"Metadata":[{"ratingKey":%q,"parentRatingKey":"100","type":"episode","title":"Ep","duration":1000,"Media":[{"id":22,"Part":[{"key":"p%s","id":55,"size":5,"file":"/ep%s.mp4"}]}],"Marker":[{"type":"intro","startTimeOffset":100,"endTimeOffset":300}],"Chapter":[{"id":1,"index":1,"filter":"thumb=1"}]}]}}`, rk, rk, rk)
		case "/library/media/22/chapterImages/1":
			chapterGets.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			fmt.Fprint(w, `{"MediaContainer":{}}`)
		}
	}))
	defer srv.Close()

	cfg := config.DefaultScannerConfig()
	cfg.LibraryCapabilities = map[string][]string{"Series": {"intro", "chapters"}}
	w, d := newTestWorker(t, plex.NewClient(srv.URL, "test", false), cfg)
	defer w.cancel()

	items := []db.MediaItem{
		{Key: "Series:10", RatingKey: "10", SeasonKey: "100", Title: "Ep 1", Library: "Series", Kind: "episode", Status: "pending", Missing: []string{"intro"}, FileParts: []db.MediaFilePart{{Key: "p10", Path: "/ep10.mp4", Size: 5}}},
		{Key: "Series:11", RatingKey: "11", SeasonKey: "100", Title: "Ep 2", Library: "Series", Kind: "episode", Status: "pending", Missing: []string{"intro"}, FileParts: []db.MediaFilePart{{Key: "p11", Path: "/ep11.mp4", Size: 5}}},
	}
	if err := d.UpsertItems(w.rec.ID, items); err != nil {
		t.Fatal(err)
	}
	res := &db.AnalysisReservation{
		OperationID: "op-season-100",
		ServerID:    w.rec.ID,
		ItemKey:     "Series:10",
		RatingKey:   "10",
		Library:     "Series",
		SeasonKey:   "100",
		Capability:  "intro",
		StartedAt:   time.Now().Unix() - 5,
		SubmittedAt: time.Now().Unix() - 10,
		Baseline: []db.SeasonMemberBaseline{
			{ItemKey: "Series:10", RatingKey: "10", MissingIntro: true, Parts: items[0].FileParts},
			{ItemKey: "Series:11", RatingKey: "11", MissingIntro: true, Parts: items[1].FileParts},
		},
	}
	w.finishSeasonIntroReservation(t.Context(), cfg, res, nil, nil, "", time.Now().Unix(), reservationDiag{})
	if chapterGets.Load() != 0 {
		t.Fatalf("intro-only season polling made %d chapter image requests, want 0", chapterGets.Load())
	}

	for _, item := range items {
		got, err := d.GetItem(w.rec.ID, item.Key)
		if err != nil || got == nil {
			t.Fatal(err)
		}
		if slices.Contains(got.Missing, "chapters") || slices.Contains(got.Missing, "intro") {
			t.Errorf("%s after intro-only reconciliation: status=%s missing=%v", got.Key, got.Status, got.Missing)
		}
	}
}

func TestFLIX121CatalogPreservesChapters(t *testing.T) {
	var count atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/library/sections/2/all", "/library/metadata/10":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"MediaContainer":{"size":1,"totalSize":1,"Metadata":[{"ratingKey":"10","parentRatingKey":"100","type":"episode","title":"Ep","Media":[{"id":22,"Part":[{"key":"p10","id":55,"size":5,"file":"/ep10.mp4"}]}],"Chapter":[{"id":1,"index":1,"filter":"thumb=1"}]}]}}`)
		case "/library/media/22/chapterImages/1":
			count.Add(1)
			w.Header().Set("Content-Type", "image/jpeg")
			_ = jpeg.Encode(w, image.NewGray(image.Rect(0, 0, 2, 2)), nil)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfg := config.DefaultScannerConfig()
	cfg.LibraryCapabilities = map[string][]string{"Series": {"chapters", "intro"}}
	c := plex.NewClient(srv.URL, "test", false)
	w, d := newTestWorker(t, c, cfg)
	defer w.cancel()
	it, e := c.InspectItem(t.Context(), "10", "Series")
	if e != nil {
		t.Fatal(e)
	}
	it.Status, it.Missing = evaluateItemStatus(*it, cfg, nil, nil)
	if count.Load() != 1 || !slices.Equal(it.Missing, []string{"intro"}) {
		t.Fatal("initial verification", it.Missing)
	}
	if e = d.UpsertItems(w.rec.ID, []db.MediaItem{*it}); e != nil {
		t.Fatal(e)
	}
	items, _, e := c.ListSectionItems(t.Context(), media.Section{Key: "2", Title: "Series", Type: "show"}, 0, 25)
	if e != nil || len(items) != 1 {
		t.Fatal(e)
	}
	d.ApplyChapterEvidence(w.rec.ID, items)
	for i := range items {
		items[i].Status, items[i].Missing = evaluateItemStatus(items[i], cfg, nil, nil)
	}
	if e = d.UpsertItems(w.rec.ID, items); e != nil {
		t.Fatal(e)
	}
	got, e := d.GetItem(w.rec.ID, it.Key)
	if e != nil || got == nil {
		t.Fatal(e)
	}
	if count.Load() != 1 || !slices.Equal(got.Missing, []string{"intro"}) {
		t.Errorf("unchanged filter-only catalog refresh, total chapter GETs=%d, missing=%v", count.Load(), got.Missing)
	}
}

func mp4Box(boxType string, payload []byte) []byte {
	out := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint32(out[0:4], uint32(len(out)))
	copy(out[4:8], boxType)
	copy(out[8:], payload)
	return out
}

func TestFLIX121ChapterlessMP4(t *testing.T) {
	ftyp := mp4Box("ftyp", []byte("isom\x00\x00\x02\x00isommp41"))
	mdat := mp4Box("mdat", []byte("media-payload"))
	mvhdPayload := make([]byte, 100)
	binary.BigEndian.PutUint32(mvhdPayload[12:16], 1000) // timescale
	mvhd := mp4Box("mvhd", mvhdPayload)
	tkhdPayload := make([]byte, 84)
	binary.BigEndian.PutUint32(tkhdPayload[12:16], 1) // track_ID
	tkhd := mp4Box("tkhd", tkhdPayload)
	mdhdPayload := make([]byte, 24)
	binary.BigEndian.PutUint32(mdhdPayload[12:16], 1000) // timescale
	hdlrPayload := make([]byte, 24)
	copy(hdlrPayload[8:12], "vide")
	stsdPayload := make([]byte, 24)
	binary.BigEndian.PutUint32(stsdPayload[4:8], 1)   // entry_count
	binary.BigEndian.PutUint32(stsdPayload[8:12], 16) // first sample entry size
	copy(stsdPayload[12:16], "avc1")
	sttsPayload := make([]byte, 16)
	binary.BigEndian.PutUint32(sttsPayload[4:8], 1)   // entry_count
	binary.BigEndian.PutUint32(sttsPayload[8:12], 1)  // sample_count
	binary.BigEndian.PutUint32(sttsPayload[12:16], 1) // sample_delta
	stscPayload := make([]byte, 20)
	binary.BigEndian.PutUint32(stscPayload[4:8], 1)   // entry_count
	binary.BigEndian.PutUint32(stscPayload[8:12], 1)  // first_chunk
	binary.BigEndian.PutUint32(stscPayload[12:16], 1) // samples_per_chunk
	binary.BigEndian.PutUint32(stscPayload[16:20], 1) // sample_description_index
	stszPayload := make([]byte, 16)
	binary.BigEndian.PutUint32(stszPayload[8:12], 1)  // sample_count
	binary.BigEndian.PutUint32(stszPayload[12:16], 4) // entry_size
	stcoPayload := make([]byte, 12)
	binary.BigEndian.PutUint32(stcoPayload[4:8], 1)                    // entry_count
	binary.BigEndian.PutUint32(stcoPayload[8:12], uint32(len(ftyp)+8)) // mdat payload offset
	stbl := mp4Box("stbl", bytes.Join([][]byte{
		mp4Box("stsd", stsdPayload),
		mp4Box("stts", sttsPayload),
		mp4Box("stsc", stscPayload),
		mp4Box("stsz", stszPayload),
		mp4Box("stco", stcoPayload),
	}, nil))
	mdia := mp4Box("mdia", bytes.Join([][]byte{
		mp4Box("mdhd", mdhdPayload),
		mp4Box("hdlr", hdlrPayload),
		mp4Box("minf", stbl),
	}, nil))

	cleanTrak := mp4Box("trak", append(bytes.Clone(tkhd), mdia...))
	cleanMoov := mp4Box("moov", append(bytes.Clone(mvhd), cleanTrak...))
	validChapterless := append(append(bytes.Clone(ftyp), mdat...), cleanMoov...)

	// 1. Valid chapterless MP4 passes.
	if !chapterlessMP4(t.Context(), bytes.NewReader(validChapterless), int64(len(validChapterless))) {
		t.Fatal("valid chapterless MP4 was rejected")
	}

	// 2. Nero chpl chapter box inside moov/udta is rejected.
	udtaWithChpl := mp4Box("udta", mp4Box("chpl", []byte{1, 0, 0, 0, 0}))
	neroMoov := mp4Box("moov", append(append(bytes.Clone(mvhd), cleanTrak...), udtaWithChpl...))
	neroMP4 := append(append(bytes.Clone(ftyp), mdat...), neroMoov...)
	if chapterlessMP4(t.Context(), bytes.NewReader(neroMP4), int64(len(neroMP4))) {
		t.Fatal("MP4 with Nero chpl chapters was falsely marked chapterless")
	}

	// 3. QuickTime chap track reference inside moov/trak/tref/chap is rejected.
	trefChap := mp4Box("tref", mp4Box("chap", []byte{0, 0, 0, 2}))
	qtTrak := mp4Box("trak", append(append(bytes.Clone(tkhd), mdia...), trefChap...))
	qtMoov := mp4Box("moov", append(bytes.Clone(mvhd), qtTrak...))
	qtMP4 := append(append(bytes.Clone(ftyp), mdat...), qtMoov...)
	if chapterlessMP4(t.Context(), bytes.NewReader(qtMP4), int64(len(qtMP4))) {
		t.Fatal("MP4 with QuickTime tref/chap chapter track was falsely marked chapterless")
	}

	// 4. Truncated prefixes, fragmented (moof), compressed (cmov), trailing garbage rejected.
	for i := range len(validChapterless) {
		if chapterlessMP4(t.Context(), bytes.NewReader(validChapterless[:i]), int64(i)) {
			t.Fatalf("truncated MP4 at length %d was accepted", i)
		}
	}
	fragMP4 := append(bytes.Clone(validChapterless), mp4Box("moof", make([]byte, 8))...)
	cmovMP4 := append(append(bytes.Clone(ftyp), mdat...), mp4Box("moov", append(bytes.Clone(mvhd), mp4Box("cmov", make([]byte, 8))...))...)
	for name, bad := range map[string][]byte{
		"fragmented":      fragMP4,
		"compressed_moov": cmovMP4,
		"trailing_byte":   append(bytes.Clone(validChapterless), 0),
		"zeros":           make([]byte, 64),
	} {
		if chapterlessMP4(t.Context(), bytes.NewReader(bad), int64(len(bad))) {
			t.Fatalf("ambiguous/invalid MP4 (%s) was accepted", name)
		}
	}

	// 5. excludeAbsentChapters on real locked MP4 file + replacement/inaccessible file rejection.
	dir := t.TempDir()
	p := filepath.Join(dir, "episode.mp4")
	if err := os.WriteFile(p, validChapterless, 0600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	// Size mismatch (replacement) rejected:
	mismatch := &db.MediaItem{
		Missing:   []string{"chapters"},
		FileParts: []db.MediaFilePart{{Path: p, Size: int64(len(validChapterless)) + 1}},
	}
	if excludeAbsentChapters(t.Context(), mismatch, f) {
		t.Fatal("replaced/size-mismatched MP4 must not qualify for chapterless exception")
	}
	// Exact locked file accepted:
	exact := &db.MediaItem{
		Missing:   []string{"chapters"},
		FileParts: []db.MediaFilePart{{Path: p, Size: int64(len(validChapterless))}},
	}
	if !excludeAbsentChapters(t.Context(), exact, f) || len(exact.Missing) != 0 || exact.Status != "complete" {
		t.Fatalf("expected exact chapterless MP4 to clear chapters, got status=%s missing=%v", exact.Status, exact.Missing)
	}
	// Nil/inaccessible file rejected:
	if excludeAbsentChapters(t.Context(), &db.MediaItem{Missing: []string{"chapters"}, FileParts: []db.MediaFilePart{{Path: p, Size: int64(len(validChapterless))}}}, nil) {
		t.Fatal("nil file must not qualify")
	}
}

func TestFLIX122MP4Gate(t *testing.T) {
	for _, mode := range []string{"clean", "plexBoundary404", "invalidHeaders", "futureTime"} {
		t.Run(mode, func(t *testing.T) {
			cfg, dest := realRclone(t)
			m := &cfg.Uploads.Mappings[0]
			m.AnalysisMode = "required"
			m.Accounts = nil
			m.VerifiedRemoteMount = dest
			cfg.LibraryCapabilities = map[string][]string{"Series": {"chapters"}}
			path := filepath.Join(m.Source, "example.mp4")
			if mode == "invalidHeaders" {
				b := func(name string) []byte { return mp4Box(name, []byte{0}) }
				trak := mp4Box("trak", append(b("tkhd"), b("mdia")...))
				data := bytes.Join([][]byte{mp4Box("ftyp", []byte("isom0000")), b("mdat"), mp4Box("moov", append(b("mvhd"), trak...))}, nil)
				if e := os.WriteFile(path, data, 0600); e != nil {
					t.Fatal(e)
				}
			} else {
				if out, e := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "color=size=64x64:duration=1", "-c:v", "mpeg4", path).CombinedOutput(); e != nil {
					t.Fatal(e, string(out))
				}
			}
			if mode == "futureTime" {
				cfg.Uploads.MinAgeSeconds = 3600
				future := time.Now().Add(6 * 24 * time.Hour)
				if e := os.Chtimes(path, future, future); e != nil {
					t.Fatal(e)
				}
			}
			info, e := os.Stat(path)
			if e != nil {
				t.Fatal(e)
			}
			chapters := ""
			if mode == "plexBoundary404" {
				chapters = `,"Chapter":[{"index":1,"id":2,"filter":"thumb=2"}]`
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/library/metadata/1":
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprintf(w, `{"MediaContainer":{"Metadata":[{"ratingKey":"1","type":"episode","title":"Test","Media":[{"id":22,"Part":[{"key":"/library/parts/55/file.mp4","id":55,"size":%d,"file":%q}]}]%s}]}}`, info.Size(), path, chapters)
				case "/library/media/22/chapterImages/1":
					http.NotFound(w, r)
				default:
					fmt.Fprint(w, `{"MediaContainer":{}}`)
				}
			}))
			defer srv.Close()
			a := plex.NewClient(srv.URL, "test", false)
			w, d := newTestWorker(t, a, cfg)
			defer w.cancel()
			it, e := a.InspectItem(t.Context(), "1", "Series")
			if e != nil {
				t.Fatal(e)
			}
			if e = d.UpsertItems(w.rec.ID, []db.MediaItem{*it}); e != nil {
				t.Fatal(e)
			}
			if _, e = d.StableImport(w.rec.ID, path, uploadIdentity(info), time.Now().Unix()-35, 30); e != nil {
				t.Fatal(e)
			}
			if ok, _ := w.observeBackfillItem(*it, cfg); !ok {
				t.Fatal("registration failed")
			}
			w.processItem(it, cfg)
			if mode == "futureTime" {
				jobs, _, e := d.UploadJobs(w.rec.ID, 1, 10, db.UploadFilters{})
				if e != nil || len(jobs) != 1 {
					t.Fatal(e)
				}
				if wait := jobs[0].NextAt - time.Now().Unix(); wait > 3601 || wait < 3500 {
					t.Fatalf("future mtime scheduled delay %ds for 3600s minimum age", wait)
				}
				return
			}
			job, e := d.AcquireUpload(w.rec.ID)
			if mode != "clean" && errors.Is(e, sql.ErrNoRows) {
				return
			}
			if e != nil || !job.AnalysisVerified {
				t.Fatal(e)
			}
			w.runUpload(t.Context(), cfg.Uploads, job)
			_, src := os.Stat(path)
			_, dst := os.Stat(filepath.Join(dest, "example.mp4"))
			if mode != "clean" {
				t.Fatalf("incorrectly acquired verified upload, copied=%t source_removed=%t", dst == nil, os.IsNotExist(src))
			}
			if !os.IsNotExist(src) || dst != nil {
				t.Fatal("clean control failed")
			}
		})
	}
}

func TestFLIX122RealChapteredMP4AndBoundaryAfterVerify(t *testing.T) {
	// 1. Real FFmpeg MP4 with embedded chapters must be rejected by chapterlessMP4.
	dir := t.TempDir()
	metaPath := filepath.Join(dir, "chapters.txt")
	if err := os.WriteFile(metaPath, []byte(";FFMETADATA1\n[CHAPTER]\nTIMEBASE=1/1000\nSTART=0\nEND=1000\ntitle=Intro\n"), 0600); err != nil {
		t.Fatal(err)
	}
	chapteredPath := filepath.Join(dir, "chaptered.mp4")
	if out, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "color=size=64x64:duration=1", "-i", metaPath, "-map_metadata", "1", "-c:v", "mpeg4", chapteredPath).CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	f, err := os.Open(chapteredPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if chapterlessMP4(t.Context(), f, info.Size()) {
		t.Fatal("real FFmpeg MP4 with embedded chapters must not qualify as chapterless")
	}

	// 2. Cached chapterless exemption must NOT apply if Plex now reports chapter boundaries.
	cfg, dest := realRclone(t)
	m := &cfg.Uploads.Mappings[0]
	m.AnalysisMode = "required"
	m.Accounts = nil
	m.VerifiedRemoteMount = dest
	cfg.LibraryCapabilities = map[string][]string{"Series": {"chapters"}}
	cleanPath := filepath.Join(m.Source, "clean.mp4")
	if out, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "color=size=64x64:duration=1", "-c:v", "mpeg4", cleanPath).CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	cinfo, err := os.Stat(cleanPath)
	if err != nil {
		t.Fatal(err)
	}
	var addBoundary atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/library/metadata/1":
			ch := ""
			if addBoundary.Load() {
				ch = `,"Chapter":[{"index":1,"id":2,"filter":"thumb=2"}]`
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"MediaContainer":{"Metadata":[{"ratingKey":"1","type":"episode","title":"Clean","Media":[{"id":22,"Part":[{"key":"/library/parts/55/file.mp4","id":55,"size":%d,"file":%q}]}]%s}]}}`, cinfo.Size(), cleanPath, ch)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	a := plex.NewClient(srv.URL, "test", false)
	w, d := newTestWorker(t, a, cfg)
	defer w.cancel()
	it, err := a.InspectItem(t.Context(), "1", "Series")
	if err != nil {
		t.Fatal(err)
	}
	_ = d.UpsertItems(w.rec.ID, []db.MediaItem{*it})
	_, _ = d.StableImport(w.rec.ID, cleanPath, uploadIdentity(cinfo), time.Now().Unix()-35, 30)
	if ok, _ := w.observeBackfillItem(*it, cfg); !ok {
		t.Fatal("registration failed")
	}
	w.processItem(it, cfg)
	j, err := d.AcquireUpload(w.rec.ID)
	if err != nil || !j.AnalysisVerified {
		t.Fatalf("expected initial chapterless verification, got err=%v", err)
	}
	// ApplyChapterEvidence must not clear chapters if HasChapterBoundaries is now true.
	probe := []db.MediaItem{{Key: it.Key, FileParts: it.FileParts, HasChapterBoundaries: true, Missing: []string{"chapters"}}}
	d.ApplyChapterEvidence(w.rec.ID, probe)
	if !slices.Contains(probe[0].Missing, "chapters") {
		t.Fatalf("cached chapterless exemption must be rejected when Plex reports boundaries")
	}
	// Now Plex reports a chapter boundary (with 404 image) before copy -> must hold, keep source, clear eligibility.
	addBoundary.Store(true)
	w.runUpload(t.Context(), cfg.Uploads, j)
	if _, srcErr := os.Stat(cleanPath); srcErr != nil {
		t.Fatalf("source must be retained when Plex reports new chapter boundary before copy: %v", srcErr)
	}
	if _, dstErr := os.Stat(filepath.Join(dest, "clean.mp4")); !os.IsNotExist(dstErr) {
		t.Fatal("destination must not exist when chapter boundary appeared before copy")
	}
	if d.UploadSummary(w.rec.ID).Waiting != 1 {
		t.Fatalf("expected job returned to waiting_scan, got %+v", d.UploadSummary(w.rec.ID))
	}
}

func TestFLIX123MP4Gate(t *testing.T) {
	for _, mode := range []string{"clean", "missingSampleTable"} {
		t.Run(mode, func(t *testing.T) {
			cfg, dest := realRclone(t)
			m := &cfg.Uploads.Mappings[0]
			m.AnalysisMode = "required"
			m.Accounts = nil
			m.VerifiedRemoteMount = dest
			cfg.LibraryCapabilities = map[string][]string{"Series": {"chapters"}}
			path := filepath.Join(m.Source, "example.mp4")
			if out, e := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "color=size=64x64:duration=1", "-c:v", "mpeg4", path).CombinedOutput(); e != nil {
				t.Fatal(e, string(out))
			}

			if mode == "missingSampleTable" {
				data, e := os.ReadFile(path)
				if e != nil {
					t.Fatal(e)
				}
				if bytes.Count(data, []byte("stbl")) != 1 {
					t.Fatal("expected one sample table")
				}
				data = bytes.Replace(data, []byte("stbl"), []byte("free"), 1)
				if e = os.WriteFile(path, data, 0600); e != nil {
					t.Fatal(e)
				}
				out, e := exec.Command("ffprobe", "-v", "error", "-select_streams", "v:0", "-show_entries", "stream=codec_name", "-of", "csv=p=0", path).CombinedOutput()
				t.Logf("ffprobe output %q, err=%v", out, e)
				if e == nil && bytes.Contains(out, []byte("mpeg4")) {
					t.Fatal("fixture unexpectedly retained video codec")
				}
			}
			info, e := os.Stat(path)
			if e != nil {
				t.Fatal(e)
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/library/metadata/1":
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprintf(w, `{"MediaContainer":{"Metadata":[{"ratingKey":"1","type":"episode","title":"Test","Media":[{"id":22,"Part":[{"key":"/library/parts/55/file.mp4","id":55,"size":%d,"file":%q}]} ]}]}}`, info.Size(), path)
				case "/library/media/22/chapterImages/1":
					http.NotFound(w, r)
				default:
					fmt.Fprint(w, `{"MediaContainer":{}}`)
				}
			}))
			defer srv.Close()
			a := plex.NewClient(srv.URL, "test", false)
			w, d := newTestWorker(t, a, cfg)
			defer w.cancel()
			it, e := a.InspectItem(t.Context(), "1", "Series")
			if e != nil {
				t.Fatal(e)
			}
			if e = d.UpsertItems(w.rec.ID, []db.MediaItem{*it}); e != nil {
				t.Fatal(e)
			}
			if _, e = d.StableImport(w.rec.ID, path, uploadIdentity(info), time.Now().Unix()-35, 30); e != nil {
				t.Fatal(e)
			}
			if ok, _ := w.observeBackfillItem(*it, cfg); !ok {
				t.Fatal("registration failed")
			}
			w.processItem(it, cfg)
			job, e := d.AcquireUpload(w.rec.ID)
			if mode != "clean" && errors.Is(e, sql.ErrNoRows) {
				return
			}
			if e != nil || !job.AnalysisVerified {
				t.Fatal(e)
			}
			w.runUpload(t.Context(), cfg.Uploads, job)
			_, src := os.Stat(path)
			_, dst := os.Stat(filepath.Join(dest, "example.mp4"))
			if mode != "clean" {
				t.Fatalf("incorrectly acquired verified upload, copied=%t source_removed=%t", dst == nil, os.IsNotExist(src))
			}
			if !os.IsNotExist(src) || dst != nil {
				t.Fatal("clean control failed")
			}
		})
	}
}

func TestFLIX124Metadata(t *testing.T) {
	for _, mode := range []string{"valid", "valid-rounding", "no-duration", "part-only", "media-short", "part-short", "audio-only", "reversed"} {
		t.Run(mode, func(t *testing.T) {

			cfg, dest := realRclone(t)
			m := &cfg.Uploads.Mappings[0]
			m.AnalysisMode = "required"
			m.Accounts = nil
			m.VerifiedRemoteMount = dest
			cfg.LibraryCapabilities = map[string][]string{"Series": {"intro"}}
			path := filepath.Join(m.Source, "example.mp4")
			if e := os.WriteFile(path, []byte("media"), 0600); e != nil {
				t.Fatal(e)
			}
			info, e := os.Stat(path)
			if e != nil {
				t.Fatal(e)
			}
			marker := `{"type":"intro","startTimeOffset":100,"endTimeOffset":500}`
			streams := `{"streamType":1},{"streamType":2}`
			dur, mdur, pdur := 1000, 1000, 1000
			switch mode {
			case "no-duration":
				dur = 0
				mdur = 0
				pdur = 0
			case "part-only":
				dur = 0
				mdur = 0
				pdur = 200
				marker = `{"type":"intro","startTimeOffset":300,"endTimeOffset":900}`
			case "part-short":
				pdur = 200
				marker = `{"type":"intro","startTimeOffset":300,"endTimeOffset":900}`
			case "media-short":
				mdur = 200
				pdur = 200
				marker = `{"type":"intro","startTimeOffset":300,"endTimeOffset":900}`
			case "audio-only":
				cfg.LibraryCapabilities = map[string][]string{"Series": {"previews", "deep_analysis"}}
				streams = `{"streamType":2}`

			case "valid-rounding", "credits-over":
				cfg.LibraryCapabilities = map[string][]string{"Series": {"credits"}}
				marker = `{"type":"credits","startTimeOffset":900,"endTimeOffset":1001}`
				if mode == "credits-over" {
					marker = `{"type":"credits","startTimeOffset":900,"endTimeOffset":2000}`
				}
			case "no-range":
				marker = `{"type":"intro"}`
			case "reversed":
				marker = `{"type":"intro","startTimeOffset":500,"endTimeOffset":100}`
			case "past-end":
				marker = `{"type":"intro","startTimeOffset":2000,"endTimeOffset":3000}`
			case "subtitle-only", "unknown-stream":
				cfg.LibraryCapabilities = map[string][]string{"Series": {"previews", "deep_analysis", "voice", "loudness"}}
				streams = `{"streamType":3}`
				if mode == "unknown-stream" {
					streams = `{}`
				}
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/library/metadata/1":
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprintf(w, `{"MediaContainer":{"Metadata":[{"ratingKey":"1","type":"episode","duration":%d,"Marker":[%s],"title":"Test","Media":[{"id":22,"duration":%d,"Part":[{"duration":%d,"key":"/library/parts/55/file.mp4","id":55,"Stream":[%s],"size":%d,"file":%q}]} ]}]}}`, dur, marker, mdur, pdur, streams, info.Size(), path)
				case "/library/media/22/chapterImages/1":
					http.NotFound(w, r)
				default:
					fmt.Fprint(w, `{"MediaContainer":{}}`)
				}
			}))
			defer srv.Close()
			a := plex.NewClient(srv.URL, "test", false)
			w, d := newTestWorker(t, a, cfg)
			defer w.cancel()
			it, e := a.InspectItem(t.Context(), "1", "Series")
			if e != nil {
				t.Fatal(e)
			}
			if e = d.UpsertItems(w.rec.ID, []db.MediaItem{*it}); e != nil {
				t.Fatal(e)
			}
			if _, e = d.StableImport(w.rec.ID, path, uploadIdentity(info), time.Now().Unix()-35, 30); e != nil {
				t.Fatal(e)
			}
			if ok, _ := w.observeBackfillItem(*it, cfg); !ok {
				t.Fatal("registration failed")
			}
			w.processItem(it, cfg)
			job, e := d.AcquireUpload(w.rec.ID)
			if !strings.HasPrefix(mode, "valid") && errors.Is(e, sql.ErrNoRows) {
				return
			}
			if e != nil || !job.AnalysisVerified {
				t.Fatal(e)
			}
			w.runUpload(t.Context(), cfg.Uploads, job)
			_, src := os.Stat(path)
			_, dst := os.Stat(filepath.Join(dest, "example.mp4"))
			if !strings.HasPrefix(mode, "valid") {
				t.Fatalf("incorrectly acquired verified upload, copied=%t source_removed=%t", dst == nil, os.IsNotExist(src))
			}
			if !os.IsNotExist(src) || dst != nil {
				t.Fatal("clean control failed")
			}
		})
	}
}

func TestFLIX124MP4(t *testing.T) {
	for _, mode := range []string{"clean", "stts", "stsc", "stsz", "stco", "stsd", "chunk"} {
		t.Run(mode, func(t *testing.T) {

			cfg, dest := realRclone(t)
			m := &cfg.Uploads.Mappings[0]
			m.AnalysisMode = "required"
			m.Accounts = nil
			m.VerifiedRemoteMount = dest
			cfg.LibraryCapabilities = map[string][]string{"Series": {"chapters"}}
			path := filepath.Join(m.Source, "example.mp4")
			if out, e := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "color=size=64x64:duration=1", "-c:v", "mpeg4", path).CombinedOutput(); e != nil {
				t.Fatal(e, string(out))
			}

			if mode != "clean" {
				data, e := os.ReadFile(path)
				if e != nil {
					t.Fatal(e)
				}
				table := mode
				off := 8
				if mode == "stsz" {
					off = 12
				}
				if mode == "chunk" {
					table = "stco"
					off = 12
				}
				if bytes.Count(data, []byte(table)) != 1 {
					t.Fatal("bad fixture")
				}
				i := bytes.Index(data, []byte(table))
				binary.BigEndian.PutUint32(data[i+off:], 65535)
				if e = os.WriteFile(path, data, 0600); e != nil {
					t.Fatal(e)
				}
				out, e := exec.Command("ffprobe", "-v", "error", "-count_packets", "-show_entries", "stream=nb_read_packets", "-of", "csv=p=0", path).CombinedOutput()
				t.Logf("probe %q err %v", out[:min(175, len(out))], e)

			}
			info, e := os.Stat(path)
			if e != nil {
				t.Fatal(e)
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/library/metadata/1":
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprintf(w, `{"MediaContainer":{"Metadata":[{"ratingKey":"1","type":"episode","title":"Test","Media":[{"id":22,"Part":[{"key":"/library/parts/55/file.mp4","id":55,"size":%d,"file":%q}]} ]}]}}`, info.Size(), path)
				case "/library/media/22/chapterImages/1":
					http.NotFound(w, r)
				default:
					fmt.Fprint(w, `{"MediaContainer":{}}`)
				}
			}))
			defer srv.Close()
			a := plex.NewClient(srv.URL, "test", false)
			w, d := newTestWorker(t, a, cfg)
			defer w.cancel()
			it, e := a.InspectItem(t.Context(), "1", "Series")
			if e != nil {
				t.Fatal(e)
			}
			if e = d.UpsertItems(w.rec.ID, []db.MediaItem{*it}); e != nil {
				t.Fatal(e)
			}
			if _, e = d.StableImport(w.rec.ID, path, uploadIdentity(info), time.Now().Unix()-35, 30); e != nil {
				t.Fatal(e)
			}
			if ok, _ := w.observeBackfillItem(*it, cfg); !ok {
				t.Fatal("registration failed")
			}
			w.processItem(it, cfg)
			job, e := d.AcquireUpload(w.rec.ID)
			if mode != "clean" && errors.Is(e, sql.ErrNoRows) {
				return
			}
			if e != nil || !job.AnalysisVerified {
				t.Fatal(e)
			}
			w.runUpload(t.Context(), cfg.Uploads, job)
			_, src := os.Stat(path)
			_, dst := os.Stat(filepath.Join(dest, "example.mp4"))
			if mode != "clean" {
				t.Fatalf("incorrectly acquired verified upload, copied=%t source_removed=%t", dst == nil, os.IsNotExist(src))
			}
			if !os.IsNotExist(src) || dst != nil {
				t.Fatal("clean control failed")
			}
		})
	}
}

func TestFLIX124ReceiptScope(t *testing.T) {
	it := makeEpisode("Series", "1", "Show", 1, 1, "100", "intro", "credits")
	cfg := config.DefaultScannerConfig()
	cfg.LibraryCapabilities = map[string][]string{"Series": {"intro", "credits"}}
	w, d := newTestWorker(t, newCoordAdapter(it), cfg)
	defer w.cancel()
	if err := d.UpsertItems(w.rec.ID, []db.MediaItem{it}); err != nil {
		t.Fatal(err)
	}
	if err := d.MarkItemResult(w.rec.ID, it.Key, "exhausted", 3, 0, "never_started: Plex accepted intro request but no matching activity was observed before start deadline", it.Missing); err != nil {
		t.Fatal(err)
	}
	if ok, e := d.AddUpload(w.rec.ID, db.UploadJob{ItemKey: it.Key, Path: "/ep.mp4", Identity: "1:2:10:1700000000000000000", Bytes: 10, Status: "waiting_scan"}); !ok || e != nil {
		t.Fatal(e)
	}
	read := func() db.UploadJob {
		jobs, _, e := d.UploadJobs(w.rec.ID, 1, 10, db.UploadFilters{})
		if e != nil || len(jobs) != 1 {
			t.Fatal(e)
		}
		return jobs[0]
	}
	w.recordEvidence(read(), it, cfg, nil, nil, it.Missing, nil, false, false, db.AnalysisProgress{}, time.Now().Unix())
	for _, ev := range read().Evidence {
		if ev.Name == "credits" {
			if ev.State == "never_started" || strings.Contains(ev.Error, "intro") {
				t.Fatalf("unrequested credits inherited intro failure: %+v", ev)
			}
			return
		}
	}
	t.Fatal("credits evidence missing")
}

func TestFLIXPreview(t *testing.T) {
	for _, scenario := range []string{"replacement", "reset", "fileFailure"} {
		t.Run(scenario, func(t *testing.T) {
			fake := newFakeMPG(t, "srv-1")
			cfg, video := mpgTestSetup(t, fake.server.URL)
			item := db.MediaItem{Key: "Movies:1", RatingKey: "1", Library: "Movies", Kind: "movie", Title: "Movie", Status: "pending", Missing: []string{"previews"}, FileParts: []db.MediaFilePart{{Path: video, Key: "p1", Size: 10}}}
			ad := newCoordAdapter(item)
			w, d := newTestWorker(t, ad, cfg)
			w.verifyGrace = 0
			if err := d.UpsertItems(w.rec.ID, []db.MediaItem{item}); err != nil {
				t.Fatal(err)
			}
			w.processItem(&item, cfg)
			if fake.submitCount.Load() != 1 {
				t.Fatal("missing initial job")
			}
			fake.mu.Lock()
			fake.jobs["mpg-job-1"]["status"] = "completed"
			if scenario == "fileFailure" {
				fake.jobs["mpg-job-1/files"] = map[string]any{"count": 1, "files": []any{map[string]any{"file": video, "outcome": "failed", "reason": "test failure"}}}
			}
			fake.mu.Unlock()
			if scenario == "replacement" {
				ad.items["1"].FileParts = []db.MediaFilePart{{Path: video, Key: "p2", Size: 10}}
				ad.setMissing("1", nil)
			}
			w.reconcileReservation(t.Context(), cfg)
			got, err := d.GetItem(w.rec.ID, item.Key)
			if err != nil || got == nil {
				t.Fatal("missing item", err)
			}
			switch scenario {
			case "replacement":
				if got.Status == "complete" {
					t.Fatal("accepted p2 for a p1 job")
				}
			case "fileFailure":
				if !strings.Contains(got.LastError, "test failure") {
					t.Fatalf("file failure missed: %s", got.LastError)
				}
			case "reset":
				if !strings.Contains(got.LastError, "awaiting_publication") {
					t.Fatal(got.LastError)
				}
				n, err := d.ResetRetries(w.rec.ID, nil)
				if err != nil {
					t.Fatal(err)
				}
				w2 := newServerWorker(d, w.rec, ad)
				w2.processItem(got, cfg)
				if fake.submitCount.Load() != 1 {
					t.Fatalf("reset=%d submissions=%d", n, fake.submitCount.Load())
				}
			}
		})
	}
}

func TestFLIXPublicationEvidence(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want string
	}{
		{`{"file":"/0/a.mkv","outcome":"generated","reason":"Published to 1 server"}`, "unknown"},
		{`{"file":"/0/a.mkv","outcome":"skipped","reason":"Excluded"}`, "excluded"},
		{`{"file":"/0/a.mkv","outcome":"generated","servers":[{"id":"srv-1","status":"skipped","reason":"Excluded"}]}`, "excluded"},
		{`{"file":"/0/a.mkv","outcome":"skipped_bif_exists","reason":"BIF already exists"}`, "existing_output"},
		{`{"file":"/0/a.mkv","outcome":"generated","servers":[{"id":"srv-1","status":"skipped_output_exists"}]}`, "existing_output"},
		{`{"file":"/0/a.mkv","outcome":"generated","servers":[{"id":"other","status":"published"}]}`, "unknown"},
		{`{"file":"/0/a.mkv","outcome":"generated","servers":[{"id":"srv-1","status":"published"}]}`, "published"},
	} {
		var f mpg.JobFile
		if err := json.Unmarshal([]byte(tc.raw), &f); err != nil {
			t.Fatal(err)
		}
		if st, _ := f.EvaluateForServer("srv-1"); st != tc.want {
			t.Errorf("EvaluateForServer(%s) = %q, want %q", tc.raw, st, tc.want)
		}
	}
}
