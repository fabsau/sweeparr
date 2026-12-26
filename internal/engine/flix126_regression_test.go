package engine

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fabsau/sweeparr/internal/arr"
	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/media"
	"github.com/fabsau/sweeparr/internal/upload"
)

// TestFLIX126MaintenanceNilUploadsFailsClosed (126-A, P1):
// Removing Uploads from server config mid-flight must fail closed instead of
// falling back to the stale cfg parameter in validateMaintenanceTask.
func TestFLIX126MaintenanceNilUploadsFailsClosed(t *testing.T) {
	task := config.UploadMaintenance{
		Name:   "mirror-test",
		Kind:   "mirror",
		Source: config.UploadRemote{Remote: "local", Prefix: "src"},
		Targets: []config.UploadRemote{
			{Remote: "remote", Prefix: "dst"},
		},
	}
	cfg := config.ScannerConfig{
		Uploads: &config.UploadConfig{
			Enabled:     true,
			Maintenance: []config.UploadMaintenance{task},
		},
	}
	w, _ := newTestWorker(t, newCoordAdapter(), cfg)
	defer w.cancel()

	// Remove Uploads integration from live config while passing stale cfg.
	w.mu.Lock()
	w.cfg.Uploads = nil
	w.mu.Unlock()

	if err := w.validateMaintenanceTask(cfg.Uploads, &task); err == nil {
		t.Fatal("validateMaintenanceTask succeeded with nil live Uploads config by falling back to stale cfg")
	}
}

// TestFLIX126WaitUploadNilUploadsNoPanic (126-B, P1):
// Removing Uploads from server config while waitUpload is polling an in-flight
// rclone job must never panic with a nil-pointer dereference.
func TestFLIX126WaitUploadNilUploadsNoPanic(t *testing.T) {
	var statusCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/job/status":
			n := statusCalls.Add(1)
			if n >= 2 {
				_ = json.NewEncoder(rw).Encode(map[string]any{"finished": true, "success": true})
				return
			}
			_ = json.NewEncoder(rw).Encode(map[string]any{"finished": false, "success": false})
		case "/core/stats":
			_ = json.NewEncoder(rw).Encode(map[string]any{"bytes": 100})
		default:
			_ = json.NewEncoder(rw).Encode(map[string]any{})
		}
	}))
	defer srv.Close()

	cfg := config.ScannerConfig{
		Uploads: &config.UploadConfig{
			Enabled:             true,
			RcloneURL:           srv.URL,
			RcloneUser:          "u",
			Password:            "p",
			StallTimeoutSeconds: 60,
			StreamLimits:        []config.UploadRate{{Streams: 0, UploadKiBps: 1000}},
		},
	}
	w, _ := newTestWorker(t, newCoordAdapter(), cfg)
	defer w.cancel()

	client, err := upload.NewClient(cfg.Uploads)
	if err != nil {
		t.Fatal(err)
	}

	// Simulate Uploads being removed from server config while waitUpload polls.
	w.mu.Lock()
	w.cfg.Uploads = nil
	w.mu.Unlock()

	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("waitUpload panicked when live Uploads config became nil: %v", r)
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, _ = w.waitUpload(ctx, client, upload.Job{ID: 1}, "g1", 1, 500, true)
}

// TestFLIX126CleanerForceImportMidDryRunAndDisabledInstance (126-C, P1):
// Switching dry-run on or disabling the target Arr instance during
// trySafeForceImport's read-only preflight (Commands / ManualImportCandidates)
// must prevent TriggerManualImport from firing.
func TestFLIX126CleanerForceImportMidDryRunAndDisabledInstance(t *testing.T) {
	for _, mode := range []string{"mid-server-dryrun", "mid-cleaner-dryrun", "mid-instance-disabled"} {
		t.Run(mode, func(t *testing.T) {
			var manualImports atomic.Int32
			var preflightHits atomic.Int32
			var w *ServerWorker
			var cfg config.ScannerConfig

			srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/api/v3/queue":
					_ = json.NewEncoder(rw).Encode(map[string]any{
						"page":         1,
						"pageSize":     100,
						"totalRecords": 1,
						"records": []map[string]any{{
							"id":                    42,
							"seriesId":              10,
							"episodeId":             101,
							"downloadId":            "dl-force-1",
							"title":                 "Show S01E01",
							"status":                "completed",
							"trackedDownloadStatus": "warning",
							"trackedDownloadState":  "importBlocked",
							"statusMessages": []map[string]any{{
								"title":    "Show.S01E01.mkv",
								"messages": []string{"Matched to series by ID"},
							}},
						}},
					})
				case r.Method == http.MethodGet && r.URL.Path == "/api/v3/command":
					_ = json.NewEncoder(rw).Encode([]any{})
				case r.Method == http.MethodGet && r.URL.Path == "/api/v3/manualimport":
					preflightHits.Add(1)
					// Flip config during the second read-only HTTP preflight call!
					switch mode {
					case "mid-server-dryrun":
						next := cfg
						next.DryRun = true
						if _, err := w.UpdateConfig(next, true); err != nil {
							t.Errorf("update dry run: %v", err)
						}
					case "mid-cleaner-dryrun":
						arrCopy := *cfg.Arr
						arrCopy.Cleaner.DryRun = true
						w.mu.Lock()
						w.cfg.Arr = &arrCopy
						w.mu.Unlock()
					case "mid-instance-disabled":
						arrCopy := *cfg.Arr
						arrCopy.Instances = append([]config.ArrInstance(nil), cfg.Arr.Instances...)
						arrCopy.Instances[0].Enabled = false
						w.mu.Lock()
						w.cfg.Arr = &arrCopy
						w.mu.Unlock()
					}
					_ = json.NewEncoder(rw).Encode([]map[string]any{{
						"path":       "/downloads/Show.S01E01.mkv",
						"folderName": "Show.S01E01",
						"downloadId": "dl-force-1",
						"series":     map[string]any{"id": 10},
						"episodes":   []map[string]any{{"id": 101}},
						"rejections": []map[string]any{{"reason": "Matched to series by ID"}},
					}})
				case r.Method == http.MethodPost && r.URL.Path == "/api/v3/command":
					manualImports.Add(1)
					_ = json.NewEncoder(rw).Encode(map[string]any{"id": 99})
				default:
					http.NotFound(rw, r)
				}
			}))
			defer srv.Close()

			cfg = config.ScannerConfig{
				Arr: &config.ArrConfig{
					Enabled: true,
					Instances: []config.ArrInstance{{
						Name:    "sonarr-main",
						Kind:    "sonarr",
						URL:     srv.URL,
						APIKey:  "test-key",
						Enabled: true,
						Library: "Series",
					}},
					Cleaner: config.ArrCleanerConfig{
						Enabled:         true,
						AutoForceImport: true,
						MaxRemovals:     5,
					},
				},
			}
			w, _ = newTestWorker(t, newCoordAdapter(), cfg)
			defer w.cancel()

			_, _, _, _ = w.RunArrCleanerNow(context.Background(), "audit")
			if preflightHits.Load() == 0 {
				t.Fatalf("mode %s: test setup never reached manualimport preflight", mode)
			}
			if manualImports.Load() != 0 {
				t.Fatalf("mode %s: TriggerManualImport fired %d time(s) after config switched during preflight", mode, manualImports.Load())
			}
		})
	}
}

// TestFLIX126CleanerDeleteMidInstanceDisabled (126-C, P1):
// Disabling the target Arr instance during a cleaner pass must prevent
// DeleteQueueItem from firing.
func TestFLIX126CleanerDeleteMidInstanceDisabled(t *testing.T) {
	var deleted atomic.Int32
	var worker atomic.Pointer[ServerWorker]
	var switched atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			deleted.Add(1)
			rw.WriteHeader(http.StatusOK)
			return
		}
		if worker.Load() != nil && !switched.Swap(true) {
			w := worker.Load()
			snap := w.getCfgSnapshot()
			arrCopy := *snap.Arr
			arrCopy.Instances = append([]config.ArrInstance(nil), snap.Arr.Instances...)
			arrCopy.Instances[0].Enabled = false
			w.mu.Lock()
			w.cfg.Arr = &arrCopy
			w.mu.Unlock()
		}
		rec := arr.QueueRecord{
			ID:                    99,
			EpisodeID:             1,
			DownloadID:            "dl-disable-1",
			Title:                 "Test",
			Status:                "completed",
			TrackedDownloadStatus: "warning",
			TrackedDownloadState:  "importBlocked",
			ErrorMessage:          "Manual import required",
			Size:                  1000,
		}
		_ = json.NewEncoder(rw).Encode(arr.QueuePage{Page: 1, PageSize: 250, TotalRecords: 1, Records: []arr.QueueRecord{rec}})
	}))
	defer srv.Close()

	cfg := config.DefaultScannerConfig()
	a := config.DefaultArrConfig()
	a.Enabled = true
	a.Cleaner.Enabled = true
	a.Cleaner.DryRun = false
	a.Cleaner.AutoForceImport = false
	a.Cleaner.ImportFailedMaxStrikes = 2
	a.Cleaner.ImportFailedEnabled = true
	a.Instances = []config.ArrInstance{{Name: "Sonarr", Kind: "sonarr", URL: srv.URL, APIKey: "test", Enabled: true, Library: "Series"}}
	cfg.Arr = &a
	cfg.DryRun = false

	w, _ := newTestWorker(t, &mockMediaAdapter{}, cfg)
	defer w.cancel()

	if n, _, _, err := w.RunArrCleanerNow(t.Context(), "test"); err != nil || n != 1 {
		t.Fatalf("first pass: err=%v checked=%d", err, n)
	}
	if deleted.Load() != 0 {
		t.Fatal("deleted on first pass")
	}

	worker.Store(w)
	if n, _, _, err := w.RunArrCleanerNow(t.Context(), "test"); err != nil || n != 1 {
		t.Fatalf("second pass: err=%v checked=%d", err, n)
	}
	if !switched.Load() {
		t.Fatal("instance disable switch never fired")
	}
	if deleted.Load() != 0 {
		t.Fatalf("DeleteQueueItem fired %d time(s) after target instance was disabled mid-pass", deleted.Load())
	}
}

// TestFLIX126ProcessingCapabilityMatcher (126-D, P1):
// processingCapability must use the same movie-year and season-subtitle matcher
// as activityMatchesReservation so capability receipts accurately report
// "processing" instead of missing/awaiting during active Plex work.
func TestFLIX126ProcessingCapabilityMatcher(t *testing.T) {
	w, _ := newTestWorker(t, newCoordAdapter(), config.ScannerConfig{})
	defer w.cancel()

	w.mu.Lock()
	w.activitiesKnown = true
	w.activities = []media.ActivityInfo{
		{Type: "media.generate.credits", Subtitle: "The Jungle Book (1967)"},
		{Type: "media.generate.intros", Subtitle: "American Dad! Season 3"},
	}
	w.mu.Unlock()

	movie1967 := &db.MediaItem{Kind: "movie", Title: "The Jungle Book", Year: 1967}
	movie2016 := &db.MediaItem{Kind: "movie", Title: "The Jungle Book", Year: 2016}
	epS03 := &db.MediaItem{Kind: "episode", GrandparentTitle: "American Dad!", ParentTitle: "Season 3", ParentIndex: 3, ItemIndex: 8, SeasonKey: "417037"}

	if !w.processingCapability(movie1967, "credits") {
		t.Error("processingCapability failed to match movie activity with release year")
	}
	if w.processingCapability(movie2016, "credits") {
		t.Error("processingCapability falsely matched wrong-year remake")
	}
	if !w.processingCapability(epS03, "intro") {
		t.Error("processingCapability failed to match season-scoped intro activity")
	}
}

// TestFLIX126MP4MalformedTables (126-E, P2):
// Malformed stz2 boxes and zero-count sample tables must not pass chapterlessMP4.
func TestFLIX126MP4MalformedTables(t *testing.T) {
	box := func(typ string, body []byte) []byte {
		out := make([]byte, 8+len(body))
		binary.BigEndian.PutUint32(out[0:4], uint32(len(out)))
		copy(out[4:8], typ)
		copy(out[8:], body)
		return out
	}
	full := func(ver byte, rest []byte) []byte {
		b := make([]byte, 4+len(rest))
		b[0] = ver
		copy(b[4:], rest)
		return b
	}
	makeMP4 := func(stblChildren ...[]byte) []byte {
		ftyp := box("ftyp", []byte("isom\x00\x00\x02\x00isom"))
		mdat := box("mdat", []byte("0123456789abcdef"))
		mvhdBody := make([]byte, 100)
		binary.BigEndian.PutUint32(mvhdBody[12:16], 1000)
		mvhd := box("mvhd", mvhdBody)
		tkhdBody := make([]byte, 84)
		binary.BigEndian.PutUint32(tkhdBody[12:16], 1)
		tkhd := box("tkhd", tkhdBody)
		mdhdBody := make([]byte, 24)
		binary.BigEndian.PutUint32(mdhdBody[12:16], 1000)
		mdhd := box("mdhd", mdhdBody)
		hdlrBody := make([]byte, 24)
		copy(hdlrBody[8:12], "vide")
		hdlr := box("hdlr", hdlrBody)

		var stblPayload []byte
		for _, c := range stblChildren {
			stblPayload = append(stblPayload, c...)
		}
		stbl := box("stbl", stblPayload)
		minf := box("minf", stbl)
		mdia := box("mdia", append(append(mdhd, hdlr...), minf...))
		trak := box("trak", append(tkhd, mdia...))
		moov := box("moov", append(mvhd, trak...))
		return append(append(ftyp, mdat...), moov...)
	}

	stsd := box("stsd", full(0, append([]byte{0, 0, 0, 1}, box("avc1", make([]byte, 16))...)))
	sttsZero := box("stts", full(0, []byte{0, 0, 0, 0}))
	stscZero := box("stsc", full(0, []byte{0, 0, 0, 0}))
	stcoZero := box("stco", full(0, []byte{0, 0, 0, 0}))
	stszZero := box("stsz", full(0, []byte{0, 0, 0, 0, 0, 0, 0, 0}))

	// 1. Corrupted stz2: bogus field_size=99 and sample_count=1000 with empty payload.
	stz2Bad := box("stz2", full(0, []byte{0, 0, 0, 99, 0, 0, 0x03, 0xe8}))
	dataBadStz2 := makeMP4(stsd, sttsZero, stscZero, stz2Bad, stcoZero)
	if chapterlessMP4(context.Background(), bytes.NewReader(dataBadStz2), int64(len(dataBadStz2))) {
		t.Error("chapterlessMP4 accepted corrupted stz2 box with invalid field_size and truncated entries")
	}

	// 2. Zero-count sample tables (empty video track with 0 samples and 0 chunks).
	dataZero := makeMP4(stsd, sttsZero, stscZero, stszZero, stcoZero)
	if chapterlessMP4(context.Background(), bytes.NewReader(dataZero), int64(len(dataZero))) {
		t.Error("chapterlessMP4 accepted empty zero-sample/zero-chunk sample tables")
	}
}

// TestFLIX126PausedReservationPollBackoff (126-F, P2):
// A schedule-paused MPG reservation must back off instead of polling every 4s.
func TestFLIX126PausedReservationPollBackoff(t *testing.T) {
	now := time.Now()
	res := &db.AnalysisReservation{
		Provider:    "mpg",
		Capability:  "previews",
		Lifecycle:   "paused",
		SubmittedAt: now.Add(-10 * time.Minute).Unix(),
	}
	got := reservationPollInterval(res, now)
	if got <= 4*time.Second {
		t.Fatalf("paused MPG reservation polls too aggressively: got %v, want > 4s backoff", got)
	}
	// Ensure temp dir helper import usage stays clean.
	_ = filepath.Clean(os.TempDir())
	_ = strings.TrimSpace("")
}

// TestFLIX126PreDeadlinePollErrorBackoff (126-F, P2):
// Repeated pre-deadline poll errors must back off with a 30s ceiling and reset
// to normal cadence upon recovery.
func TestFLIX126PreDeadlinePollErrorBackoff(t *testing.T) {
	w, _ := newTestWorker(t, newCoordAdapter(), config.ScannerConfig{})
	defer w.cancel()

	now := time.Now()
	res := &db.AnalysisReservation{
		OperationID: "op-backoff-1",
		Provider:    "plex",
		Capability:  "loudness",
		Lifecycle:   "running",
		SubmittedAt: now.Add(-2 * time.Minute).Unix(),
	}
	if got := w.reservationPollDelay(res, now); got != 4*time.Second {
		t.Fatalf("initial delay = %v, want 4s", got)
	}
	w.recordReservationPollErr(res.OperationID)
	w.recordReservationPollErr(res.OperationID)
	if got := w.reservationPollDelay(res, now); got != 8*time.Second {
		t.Fatalf("second error delay = %v, want 8s", got)
	}
	for range 5 {
		w.recordReservationPollErr(res.OperationID)
	}
	if got := w.reservationPollDelay(res, now); got != 30*time.Second {
		t.Fatalf("capped error delay = %v, want 30s", got)
	}
	w.clearReservationPollErr(res.OperationID)
	if got := w.reservationPollDelay(res, now); got != 4*time.Second {
		t.Fatalf("recovered delay = %v, want 4s", got)
	}
}
