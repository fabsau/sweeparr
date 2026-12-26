package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/fabsau/sweeparr/internal/arr"
	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/media"
	"github.com/fabsau/sweeparr/internal/media/plex"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestSweepAuditProvider(t *testing.T) {
	for _, mode := range []string{"server-error", "dropped-response", "truncated-response", "expired-running", "expired-missing", "expired-offline", "expired-metadata", "pending-chapters", "published-chapters", "unknown-active", "normal"} {
		t.Run(mode, func(t *testing.T) {
			f := newFakeMPG(t, "srv-1")
			cfg, video := mpgTestSetup(t, f.server.URL)
			cfg.LibraryCapabilities = map[string][]string{"Movies": {"previews", "chapters"}}
			it := db.MediaItem{Key: "Movies:1", RatingKey: "1", Library: "Movies", Kind: "movie", Title: "Movie", Status: "pending", Missing: []string{"previews"}, FileParts: []db.MediaFilePart{{Path: video, Key: "p1", Size: 10}}}
			ad := newCoordAdapter(it)
			w, d := newTestWorker(t, ad, cfg)
			defer w.cancel()
			w.verifyGrace = 0
			if err := d.UpsertItems(w.rec.ID, []db.MediaItem{it}); err != nil {
				t.Fatal(err)
			}
			if mode == "unknown-active" {
				f.activeJobs = []map[string]any{{"id": "another", "status": "initializing", "kind": "previews", "server_id": "srv-1"}}
			}
			if strings.HasSuffix(mode, "response") || mode == "server-error" {
				f.onSubmit = func(rw http.ResponseWriter, r *http.Request, body map[string]any) bool {
					f.mu.Lock()
					f.jobs["prior"] = map[string]any{"id": "prior", "kind": "previews", "status": "running", "server_id": "srv-1", "config": map[string]any{"webhook_paths": []string{video}}}
					f.mu.Unlock()
					switch mode {
					case "dropped-response":
						conn, _, e := rw.(http.Hijacker).Hijack()
						if e == nil {
							conn.Close()
						}
					case "truncated-response":
						rw.Header().Set("Content-Length", "120")
						rw.WriteHeader(200)
						fmt.Fprint(rw, `{"id":`)
					case "server-error":
						http.Error(rw, "upstream disconnected", http.StatusBadGateway)
					}
					return true
				}
			}
			w.processItem(&it, cfg)
			if mode == "unknown-active" {
				if f.submitCount.Load() != 0 {
					t.Fatal("dispatched while active job state ambiguous")
				}
				return
			}
			if f.submitCount.Load() != 1 {
				t.Fatal("setup", f.submitCount.Load())
			}
			res, e := d.GetAnalysisReservation(w.rec.ID)
			if e != nil {
				t.Fatal(e)
			}
			if strings.HasSuffix(mode, "response") || mode == "server-error" {
				if res == nil {
					w.processItem(&it, cfg)
					t.Fatalf("accepted POST lost slot, submission count after another pass=%d", f.submitCount.Load())
				}
				return
			}
			if res == nil {
				t.Fatal("no reservation")
			}
			f.mu.Lock()
			f.jobs["mpg-job-1"]["status"] = "completed"
			switch mode {
			case "expired-running":
				f.jobs["mpg-job-1"]["status"] = "running"
			case "expired-missing":
				delete(f.jobs, "mpg-job-1")
			case "expired-offline":
				f.offline.Store(true)
			case "expired-metadata":
				delete(ad.items, "1")
			case "pending-chapters":
				delete(f.jobs, "mpg-job-1/files")
				fallthrough
			case "published-chapters":
				ad.setMissing("1", []string{"previews", "chapters"})
			case "normal":
				ad.setMissing("1", nil)
			}
			f.mu.Unlock()
			if strings.HasPrefix(mode, "expired-") {
				res.SubmittedAt = time.Now().Unix() - 7200
				res.StartDeadlineAt = res.SubmittedAt + 30
				res.CompleteDeadlineAt = res.SubmittedAt + 2700
				if e = d.UpdateAnalysisReservation(*res); e != nil {
					t.Fatal(e)
				}
			}
			for i := 0; i < 3; i++ {
				w.reconcileReservation(t.Context(), cfg)
			}
			got, e := d.GetItem(w.rec.ID, it.Key)
			if e != nil || got == nil {
				t.Fatal(e)
			}
			cur, e := d.GetAnalysisReservation(w.rec.ID)
			if e != nil {
				t.Fatal(e)
			}
			if strings.HasPrefix(mode, "expired-") {
				if cur != nil && !strings.Contains(strings.ToLower(cur.Detail), "deadline") && !strings.Contains(strings.ToLower(cur.Detail), "overdue") && cur.Lifecycle != "unresolved" {
					t.Fatalf("expired slot still %s: %s", cur.Lifecycle, cur.Detail)
				}
				if mode == "expired-running" && cur == nil {
					t.Fatal("released known active job")
				}
				return
			}
			if mode == "normal" {
				if got.Status != "complete" || cur != nil {
					t.Fatal("normal control")
				}
				return
			}
			for _, cap := range got.Missing {
				if cap == "chapters" {
					t.Fatalf("unchecked chapters became missing on %s", got.LastError)
				}
			}
		})
	}
}

func TestSweepAuditRetiredTask(t *testing.T) {
	for _, kind := range []string{"whiteout", "mirror"} {
		for _, change := range []string{"deleted", "dry-run", "unchanged"} {
			t.Run(kind+"/"+change, func(t *testing.T) {
				var calls atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/job/list":
						fmt.Fprint(rw, `{"runningIds":[],"executeId":"instance"}`)
					case "/operations/stat":
						fmt.Fprintf(rw, `{"item":{"IsDir":%t}}`, kind == "mirror")
					case "/operations/deletefile":
						calls.Add(1)
						fmt.Fprint(rw, `{}`)
					case "/sync/sync":
						calls.Add(1)
						fmt.Fprint(rw, `{"jobid":1,"executeId":"instance"}`)
					case "/job/status":
						fmt.Fprint(rw, `{"finished":true,"success":true,"executeId":"instance"}`)
					default:
						t.Errorf("unexpected %s", r.URL.Path)
						rw.WriteHeader(404)
					}
				}))
				defer server.Close()
				task := config.UploadMaintenance{Name: "old", Kind: "replication", Mirror: true, Source: config.UploadRemote{Remote: "source", Prefix: "Movies"}, Targets: []config.UploadRemote{{Remote: "target", Prefix: "Movies"}}, MaxDeletes: 1}
				if kind == "whiteout" {
					task.Kind = kind
					task.Mirror = false
					task.Source = config.UploadRemote{}
					task.MarkerDir = t.TempDir()
					f := filepath.Join(task.MarkerDir, "film.mkv_HIDDEN~")
					if e := os.WriteFile(f, nil, 0600); e != nil {
						t.Fatal(e)
					}
					past := time.Now().Add(-time.Hour)
					if e := os.Chtimes(f, past, past); e != nil {
						t.Fatal(e)
					}
				}
				cfg := config.DefaultScannerConfig()
				cfg.Uploads = &config.UploadConfig{Enabled: true, RcloneURL: server.URL, Password: "local-test", MaxAttempts: 3, Maintenance: []config.UploadMaintenance{task}}
				w, d := newTestWorker(t, &mockMediaAdapter{}, cfg)
				defer w.cancel()
				if _, e := w.QueueUploadMaintenance("old"); e != nil {
					t.Fatal(e)
				}
				if change == "deleted" {
					cfg.Uploads.Maintenance = nil
				} else if change == "dry-run" {
					cfg.Uploads.Maintenance[0].DryRun = true
				}
				j, e := d.AcquireUpload(w.rec.ID)
				if e != nil {
					t.Fatal(e)
				}
				w.runUpload(t.Context(), cfg.Uploads, j)
				if (calls.Load() != 0) != (change == "unchanged") {
					t.Fatalf("stale live mutation requests=%d", calls.Load())
				}
			})
		}
	}
}

func TestSweepAuditCleaner(t *testing.T) {
	for _, mode := range []string{"simulated-to-live", "normal", "server-dry-run", "healthy-between"} {
		t.Run(mode, func(t *testing.T) {
			var deleted atomic.Int32
			var healthy atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
				if r.Method == "DELETE" {
					deleted.Add(1)
					rw.WriteHeader(200)
					return
				}
				rec := arr.QueueRecord{ID: 99, EpisodeID: 1, DownloadID: "demo", Title: "Test", Status: "completed", TrackedDownloadStatus: "warning", TrackedDownloadState: "importBlocked", ErrorMessage: "Manual import required", Size: 1000}
				if healthy.Load() {
					rec.TrackedDownloadStatus = "ok"
					rec.TrackedDownloadState = "importPending"
					rec.ErrorMessage = ""
				}
				_ = json.NewEncoder(rw).Encode(arr.QueuePage{Page: 1, PageSize: 250, TotalRecords: 1, Records: []arr.QueueRecord{rec}})
			}))
			defer srv.Close()
			cfg := config.DefaultScannerConfig()
			a := config.DefaultArrConfig()
			a.Enabled = true
			a.Cleaner.Enabled = true
			a.Cleaner.DryRun = mode == "simulated-to-live"
			a.Cleaner.AutoForceImport = false
			a.Cleaner.ImportFailedMaxStrikes = 2
			a.Cleaner.ImportFailedEnabled = true
			a.Instances = []config.ArrInstance{{Name: "Sonarr", Kind: "sonarr", URL: srv.URL, APIKey: "test", Enabled: true, Library: "Series"}}
			cfg.Arr = &a
			cfg.DryRun = mode == "server-dry-run"
			w, _ := newTestWorker(t, &mockMediaAdapter{}, cfg)
			defer w.cancel()
			pass := func() {
				n, _, _, e := w.RunArrCleanerNow(t.Context(), "test")
				if e != nil || n != 1 {
					t.Fatal(e, n)
				}
			}
			pass()
			if deleted.Load() != 0 {
				t.Fatal("deleted on first pass")
			}
			if mode == "healthy-between" {
				healthy.Store(true)
				pass()
				healthy.Store(false)
			}
			w.cfg.DryRun = false
			w.cfg.Arr.Cleaner.DryRun = false
			pass()
			if (deleted.Load() == 1) != (mode == "normal") {
				t.Fatalf("DELETE requests after mode switch or recovery=%d", deleted.Load())
			}
		})
	}
}

type sessionAudit struct {
	*coordAdapter
	bad bool
}

func (a *sessionAudit) Sessions(context.Context) ([]media.SessionInfo, error) {
	if a.bad {
		return nil, fmt.Errorf("offline")
	}
	return []media.SessionInfo{{RatingKey: "1"}}, nil
}

func TestSweepAuditScheduling(t *testing.T) {
	for _, mode := range []string{"same-reserved-part", "oversize-head", "playback-unknown", "playback-known", "quiet", "small", "external", "read-only"} {
		t.Run(mode, func(t *testing.T) {
			cfg := config.DefaultScannerConfig()
			cfg.LibraryCapabilities = map[string][]string{"Movies": {"credits"}}
			cfg.CatalogRefreshMinutes = 0
			cfg.Paused = false
			cfg.EnabledLibraries = []string{"Movies"}
			cfg.DriveBudgetGiB = 1
			cfg.PauseOnActiveStreams = true
			cfg.MaxActiveStreams = 1
			cfg.HoldPlayingItems = true
			item := db.MediaItem{Key: "Movies:1", RatingKey: "1", Library: "Movies", Kind: "movie", Title: "Movie", Status: "pending", Missing: []string{"credits"}, Bytes: 768 << 20, Parts: []string{"p1"}, FileParts: []db.MediaFilePart{{Path: "/movie.mp4", Key: "p1", Size: 768 << 20}}}
			other := item
			other.Key = "Movies:2"
			other.RatingKey = "2"
			other.Title = "Other"
			other.Bytes = 16 << 20
			other.Parts = []string{"p2"}
			other.FileParts = []db.MediaFilePart{{Path: "/small.mp4", Key: "p2", Size: 16 << 20}}
			ad := &sessionAudit{newCoordAdapter(item, other), mode == "playback-unknown"}
			if mode == "external" {
				ad.setActivities(media.ActivityInfo{Type: "media.generate.loudness", Subtitle: "External"})
			}
			if mode == "quiet" {
				cfg.QuietHoursEnabled = true
				cfg.QuietHoursStart = (time.Now().Hour() + 23) % 24
				cfg.QuietHoursEnd = (time.Now().Hour() + 1) % 24
			}
			w, d := newTestWorker(t, ad, cfg)
			w.refreshReq = false
			w.connected = true
			w.sessionsKnown = true
			if strings.HasPrefix(mode, "playback") {
				w.pollTelemetry()
			}
			if e := d.UpsertItems(w.rec.ID, []db.MediaItem{item}); e != nil {
				t.Fatal(e)
			}
			if mode == "oversize-head" {
				if e := d.UpsertItems(w.rec.ID, []db.MediaItem{other}); e != nil {
					t.Fatal(e)
				}
				_, _ = d.EnqueueKeysBy(w.rec.ID, []string{item.Key}, true, "test", "first")
			}
			if mode == "read-only" {
				ad.setMissing("1", nil)
			}
			if mode == "same-reserved-part" || mode == "oversize-head" || mode == "read-only" {
				part := "existing"
				if mode == "same-reserved-part" {
					part = "p1"
				}
				if e := d.ReserveParts(w.rec.ID, []string{part}, 768<<20, 24); e != nil {
					t.Fatal(e)
				}
			}
			done := make(chan struct{})
			go func() { w.scanLoop(); close(done) }()
			for range 50 {
				time.Sleep(10 * time.Millisecond)
				if ad.callCount() > 0 {
					break
				}
			}
			w.cancel()
			<-done
			got, _ := d.GetItem(w.rec.ID, item.Key)
			if mode == "read-only" {
				if got.Status != "complete" || ad.callCount() != 0 {
					t.Fatalf("verified metadata could not complete, state=%s", w.daemonState)
				}
				return
			}
			expect := mode == "small" || mode == "oversize-head" || mode == "same-reserved-part"
			if (ad.callCount() > 0) != expect {
				t.Fatalf("state=%s dispatches=%d", w.daemonState, ad.callCount())
			}
			if mode == "oversize-head" && ad.calls[0].ratingKey != "2" {
				t.Fatal("budget exceeded")
			}
		})
	}
}

func TestSweepAuditOrphanSeason(t *testing.T) {
	for _, orphan := range []bool{false, true} {
		t.Run(fmt.Sprint(orphan), func(t *testing.T) {
			it := makeEpisode("Series", "1", "Show", 1, 1, "100", "intro")
			cfg := config.DefaultScannerConfig()
			ad := newCoordAdapter(it)
			w, d := newTestWorker(t, ad, cfg)
			defer w.cancel()
			if err := d.UpsertItems(w.rec.ID, []db.MediaItem{it}); err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			first, e := w.evaluateSeasonIntro(&it, cfg, nil, now)
			if e != nil || first.batch == nil {
				t.Fatal(e)
			}
			b := *first.batch
			if orphan {
				b.ActiveOperationID = "dead"
				if e := d.UpsertSeasonBatch(b); e != nil {
					t.Fatal(e)
				}
			}
			w2 := newServerWorker(d, w.rec, ad)
			defer w2.cancel()
			w2.reconcileReservation(t.Context(), cfg)
			next, e := w2.evaluateSeasonIntro(&it, cfg, nil, now.Add(24*time.Hour))
			if e != nil || !next.ready {
				t.Fatalf("ready=%v reason=%s err=%v", next.ready, next.reason, e)
			}
		})
	}
}

func TestSweepAuditMetadata(t *testing.T) {
	for _, mode := range []string{"valid", "valid-rounding", "credits-over", "no-range", "reversed", "past-end", "subtitle-only", "unknown-stream"} {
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
			switch mode {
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
					fmt.Fprintf(w, `{"MediaContainer":{"Metadata":[{"ratingKey":"1","type":"episode","duration":1000,"Marker":[%s],"title":"Test","Media":[{"id":22,"Part":[{"key":"/library/parts/55/file.mp4","id":55,"Stream":[%s],"size":%d,"file":%q}]} ]}]}}`, marker, streams, info.Size(), path)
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

func TestFLIX124Provider(t *testing.T) {
	for _, mode := range []string{"reset-response", "timeout-response", "server-error", "expired-unknown", "expired-offline", "expired-running", "expired-unattached", "expired-paused", "expired-backoff", "normal"} {
		t.Run(mode, func(t *testing.T) {

			f := newFakeMPG(t, "srv-1")
			cfg, video := mpgTestSetup(t, f.server.URL)
			cfg.LibraryCapabilities = map[string][]string{"Movies": {"previews", "chapters"}}
			it := db.MediaItem{Key: "Movies:1", RatingKey: "1", Library: "Movies", Kind: "movie", Title: "Movie", Status: "pending", Missing: []string{"previews"}, FileParts: []db.MediaFilePart{{Path: video, Key: "p1", Size: 10}}}
			ad := newCoordAdapter(it)
			w, d := newTestWorker(t, ad, cfg)
			defer w.cancel()
			w.verifyGrace = 0
			if err := d.UpsertItems(w.rec.ID, []db.MediaItem{it}); err != nil {
				t.Fatal(err)
			}
			if strings.HasSuffix(mode, "response") || mode == "server-error" {
				f.onSubmit = func(rw http.ResponseWriter, r *http.Request, body map[string]any) bool {
					f.mu.Lock()
					f.jobs["prior"] = map[string]any{"id": "prior", "kind": "previews", "status": "running", "server_id": "srv-1", "config": map[string]any{"webhook_paths": []string{video}}}
					f.mu.Unlock()
					switch mode {
					case "timeout-response":
						http.Error(rw, "gateway timeout after commit", http.StatusRequestTimeout)
					case "reset-response":
						conn, _, e := rw.(http.Hijacker).Hijack()
						if e == nil {
							conn.(*net.TCPConn).SetLinger(0)
							conn.Close()
						}
					case "server-error":
						http.Error(rw, "upstream disconnected", http.StatusBadGateway)
					}
					return true
				}
			}
			w.processItem(&it, cfg)
			if f.submitCount.Load() != 1 {
				t.Fatal("setup", f.submitCount.Load())
			}
			res, e := d.GetAnalysisReservation(w.rec.ID)
			if e != nil {
				t.Fatal(e)
			}
			if strings.HasSuffix(mode, "response") || mode == "server-error" {
				if res == nil {
					w.processItem(&it, cfg)
					t.Fatalf("accepted POST lost slot, submission count after another pass=%d", f.submitCount.Load())
				}
				return
			}
			if res == nil {
				t.Fatal("no reservation")
			}
			f.mu.Lock()
			f.jobs["mpg-job-1"]["status"] = "completed"
			switch mode {
			case "expired-unknown":
				f.jobs["mpg-job-1"]["status"] = "initializing"
			case "expired-paused":
				f.jobs["mpg-job-1"]["status"] = "paused"
			case "expired-unattached":
				res.ExternalJobID = ""
				f.offline.Store(true)
			case "expired-backoff":
				f.offline.Store(true)
			case "expired-running":
				f.jobs["mpg-job-1"]["status"] = "running"
			case "expired-offline":
				f.offline.Store(true)
			case "normal":
				ad.setMissing("1", nil)
			}
			f.mu.Unlock()
			if strings.HasPrefix(mode, "expired-") {
				res.SubmittedAt = time.Now().Unix() - 7200
				res.StartDeadlineAt = res.SubmittedAt + 30
				res.CompleteDeadlineAt = res.SubmittedAt + 2700
				if e = d.UpdateAnalysisReservation(*res); e != nil {
					t.Fatal(e)
				}
			}
			for i := 0; i < 3; i++ {
				w.reconcileReservation(t.Context(), cfg)
			}
			got, e := d.GetItem(w.rec.ID, it.Key)
			if e != nil || got == nil {
				t.Fatal(e)
			}
			cur, e := d.GetAnalysisReservation(w.rec.ID)
			if e != nil {
				t.Fatal(e)
			}
			if strings.HasPrefix(mode, "expired-") {
				if cur == nil {
					t.Fatal("released unresolved slot")
				}
				if mode == "expired-backoff" && reservationPollInterval(cur, time.Now()) <= 4*time.Second {
					t.Fatalf("outage poll interval still %v", reservationPollInterval(cur, time.Now()))
				}
				if cur != nil && !strings.Contains(strings.ToLower(cur.Detail), "deadline") && !strings.Contains(strings.ToLower(cur.Detail), "overdue") && cur.Lifecycle != "unresolved" {
					t.Fatalf("expired slot still %s: %s", cur.Lifecycle, cur.Detail)
				}

				return
			}
			if mode == "normal" {
				if got.Status != "complete" || cur != nil {
					t.Fatal("normal control")
				}
				return
			}

		})
	}
}

func TestFLIX124RetiredTask(t *testing.T) {
	for _, kind := range []string{"whiteout", "mirror"} {
		for _, change := range []string{"deleted", "unchanged", "mid-dry", "original-dry"} {
			t.Run(kind+"/"+change, func(t *testing.T) {

				var calls atomic.Int32
				var worker atomic.Pointer[ServerWorker]
				var switched atomic.Bool
				server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
					if change == "mid-dry" && (r.URL.Path == "/operations/stat" || r.URL.Path == "/job/list") && !switched.Swap(true) {
						target := worker.Load()
						snap := target.getCfgSnapshot()
						snap.DryRun = true
						if _, err := target.UpdateConfig(snap, true); err != nil {
							t.Errorf("update dry run: %v", err)
						}
					}
					switch r.URL.Path {
					case "/job/list":
						fmt.Fprint(rw, `{"runningIds":[],"executeId":"instance"}`)
					case "/operations/stat":
						fmt.Fprintf(rw, `{"item":{"IsDir":%t}}`, kind == "mirror")
					case "/operations/deletefile":
						calls.Add(1)
						fmt.Fprint(rw, `{}`)
					case "/sync/sync":

						var payload map[string]any
						_ = json.NewDecoder(r.Body).Decode(&payload)
						if opts, ok := payload["_config"].(map[string]any); ok && opts["DryRun"] == true {
							fmt.Fprint(rw, `{"jobid":1,"executeId":"instance"}`)
							return
						}
						calls.Add(1)
						fmt.Fprint(rw, `{"jobid":1,"executeId":"instance"}`)
					case "/job/status":
						fmt.Fprint(rw, `{"finished":true,"success":true,"executeId":"instance"}`)
					default:
						t.Errorf("unexpected %s", r.URL.Path)
						rw.WriteHeader(404)
					}
				}))
				defer server.Close()
				task := config.UploadMaintenance{Name: "old", Kind: "replication", Mirror: true, Source: config.UploadRemote{Remote: "source", Prefix: "Movies"}, Targets: []config.UploadRemote{{Remote: "target", Prefix: "Movies"}}, MaxDeletes: 1}
				if kind == "whiteout" {
					task.Kind = kind
					task.Mirror = false
					task.Source = config.UploadRemote{}
					task.MarkerDir = t.TempDir()
					f := filepath.Join(task.MarkerDir, "film.mkv_HIDDEN~")
					if e := os.WriteFile(f, nil, 0600); e != nil {
						t.Fatal(e)
					}
					past := time.Now().Add(-time.Hour)
					if e := os.Chtimes(f, past, past); e != nil {
						t.Fatal(e)
					}
				}
				if change == "original-dry" {
					task.DryRun = true
				}
				cfg := config.DefaultScannerConfig()
				cfg.Uploads = &config.UploadConfig{Enabled: true, RcloneURL: server.URL, Password: "local-test", MaxAttempts: 3, Maintenance: []config.UploadMaintenance{task}}
				w, d := newTestWorker(t, &mockMediaAdapter{}, cfg)
				defer w.cancel()
				worker.Store(w)
				if _, e := w.QueueUploadMaintenance("old"); e != nil {
					t.Fatal(e)
				}
				if change == "deleted" {
					cfg.Uploads.Maintenance = nil

				}
				j, e := d.AcquireUpload(w.rec.ID)
				if e != nil {
					t.Fatal(e)
				}
				if change == "original-dry" {
					if err := w.performUploadMaintenance(t.Context(), cfg.Uploads, j); err != nil {
						t.Fatalf("simulation rejected: %v", err)
					}
				} else {
					w.runUpload(t.Context(), cfg.Uploads, j)
				}
				if change == "mid-dry" && !switched.Load() {
					t.Fatal("hook missed")
				}
				if (calls.Load() != 0) != (change == "unchanged") {
					t.Fatalf("stale live mutation requests=%d", calls.Load())
				}
			})
		}
	}
}

func TestFLIX124Cleaner(t *testing.T) {
	for _, mode := range []string{"mid-dry", "normal"} {
		t.Run(mode, func(t *testing.T) {
			var deleted atomic.Int32
			var worker atomic.Pointer[ServerWorker]
			var switched atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
				if r.Method == "DELETE" {
					deleted.Add(1)
					rw.WriteHeader(200)
					return
				}
				rec := arr.QueueRecord{ID: 99, EpisodeID: 1, DownloadID: "demo", Title: "Test", Status: "completed", TrackedDownloadStatus: "warning", TrackedDownloadState: "importBlocked", ErrorMessage: "Manual import required", Size: 1000}
				if mode == "mid-dry" && worker.Load() != nil && !switched.Swap(true) {
					w := worker.Load()
					snap := w.getCfgSnapshot()
					snap.DryRun = true
					if _, err := w.UpdateConfig(snap, true); err != nil {
						t.Errorf("update dry run: %v", err)
					}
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
			pass := func() {
				n, _, _, e := w.RunArrCleanerNow(t.Context(), "test")
				if e != nil || n != 1 {
					t.Fatal(e, n)
				}
			}
			pass()
			if deleted.Load() != 0 {
				t.Fatal("deleted on first pass")
			}
			worker.Store(w)
			pass()
			if mode == "mid-dry" && (!switched.Load() || !w.getCfgSnapshot().DryRun) {
				t.Fatal("switch failed")
			}
			if (deleted.Load() == 1) != (mode == "normal") {
				t.Fatalf("DELETE requests after mode switch or recovery=%d", deleted.Load())
			}
		})
	}
}
