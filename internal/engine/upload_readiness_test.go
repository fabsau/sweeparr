package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/upload"
)

func TestUploadReadinessModesAndFileVerification(t *testing.T) {
	for _, mode := range []string{"required", "none"} {
		t.Run(mode, func(t *testing.T) {
			source := t.TempDir()
			filename := filepath.Join(source, "movie.mkv")
			if err := os.WriteFile(filename, []byte("original media"), 0600); err != nil {
				t.Fatal(err)
			}
			cfg := config.DefaultScannerConfig()
			cfg.Uploads = &config.UploadConfig{Enabled: true, StagingDir: filepath.Join(source, ".staging"), Mappings: []config.UploadMapping{{Source: source, Remote: "media", AnalysisMode: mode}}}
			cfg.EnabledLibraries = []string{"Movies"}
			worker, database := newTestWorker(t, &mockMediaAdapter{}, cfg)
			item := db.MediaItem{Key: "1", RatingKey: "1", Title: "Movie", Library: "Movies", Kind: "movie", FileParts: []db.MediaFilePart{{Path: filename, Key: "/library/parts/1/file.mkv", Size: int64(len("original media"))}}, Status: "pending", Missing: []string{"loudness"}}
			if err := database.UpsertItems(worker.rec.ID, []db.MediaItem{item}); err != nil {
				t.Fatal(err)
			}
			locks, _ := lockArrFiles(cfg, map[string]struct{}{filename: {}})
			if len(locks) != 1 {
				t.Fatal("source lock unavailable")
			}
			_, added, registerErr := worker.registerUploads(item, locks, cfg.Uploads)
			locks[filename].file.Close()
			if added != 1 || registerErr != nil {
				t.Fatal("import not registered")
			}
			if mode == "none" {
				if job, err := database.AcquireUpload(worker.rec.ID); err != nil || job.Status != "uploading" {
					t.Fatalf("import-only transfer blocked: %+v %v", job, err)
				}
				return
			}
			jobs, files, err := worker.lockUploadsForAnalysis(&item, cfg)
			if err != nil || len(files) != 1 {
				t.Fatal("analysis lock", err)
			}
			defer files[0].Close()
			worker.uploadsAfterAnalysis(&item, cfg, jobs, files)
			if _, err := database.AcquireUpload(worker.rec.ID); !errors.Is(err, sql.ErrNoRows) {
				t.Fatal("incomplete analysis released upload")
			}
			item.Status = "complete"
			item.Missing = nil
			if err := os.WriteFile(filename, []byte("different imported media"), 0600); err != nil {
				t.Fatal(err)
			}
			worker.uploadsAfterAnalysis(&item, cfg, jobs, files)
			if _, err := database.AcquireUpload(worker.rec.ID); !errors.Is(err, sql.ErrNoRows) {
				t.Fatal("changed source released upload")
			}
			if database.UploadSummary(worker.rec.ID).Failed != 1 {
				t.Fatal("changed identity was not reported")
			}
		})
	}
}

func TestRemoteStopFailureRetainsStagedFileForRetry(t *testing.T) {
	source := t.TempDir()
	stage := filepath.Join(source, ".staging")
	file := filepath.Join(source, "movie.mkv")
	secret := filepath.Join(t.TempDir(), "rclone-password")
	if err := os.WriteFile(file, []byte("imported media"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secret, []byte("test-password"), 0600); err != nil {
		t.Fatal(err)
	}
	var stops atomic.Int32
	var healthy atomic.Bool
	rc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/job/list":
			io.WriteString(w, `{"runningIds":[],"executeId":"test"}`)
		case "/operations/copyfile":
			io.WriteString(w, `{"jobid":1,"executeId":"test"}`)
		case "/job/status":
			if healthy.Load() {
				io.WriteString(w, `{"finished":true,"success":true,"executeId":"test"}`)
			} else {
				w.WriteHeader(500)
			}
		case "/job/stopgroup":
			stops.Add(1)
			w.WriteHeader(500)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer rc.Close()
	cfg := config.DefaultScannerConfig()
	cfg.Uploads = &config.UploadConfig{Enabled: true, RcloneURL: rc.URL, RcloneUser: "user", Password: "test-password", StagingDir: stage, MaxAttempts: 3, Mappings: []config.UploadMapping{{Source: source, Remote: "media", AnalysisMode: "none"}}}
	databasePath := filepath.Join(t.TempDir(), "state.db")
	database, err := db.Open(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	rec := db.ServerRecord{ID: "srv1", Name: "Plex", Kind: "plex", Config: cfg, Enabled: true}
	if err := database.UpsertServer(rec); err != nil {
		t.Fatal(err)
	}
	worker := newServerWorker(database, rec, &mockMediaAdapter{})
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.AddUpload(worker.rec.ID, db.UploadJob{Path: file, Identity: uploadIdentity(info), Status: "queued"}); err != nil {
		t.Fatal(err)
	}
	job, err := database.AcquireUpload(worker.rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	worker.runUpload(ctx, cfg.Uploads, job)
	staged, err := os.ReadDir(stage)
	if err != nil || len(staged) != 1 || stops.Load() != 1 {
		t.Fatalf("unconfirmed remote job lost its staged file: files=%d stops=%d error=%v", len(staged), stops.Load(), err)
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatal("source removed after failed transfer", err)
	}

	database.Close()
	database, err = db.Open(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	jobs, _, err := database.UploadJobs(rec.ID, 1, 10, db.UploadFilters{})
	if err != nil || len(jobs) != 1 || jobs[0].Status != "retry" || jobs[0].Attempts != 1 || jobs[0].NextAt <= time.Now().Unix() || !jobs[0].CanRetry {
		t.Fatalf("remote failure did not persist its retry: %+v %v", jobs, err)
	}
	if _, err := database.AcquireUpload(rec.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("restart ignored retry backoff", err)
	}
	if err := database.UpdateUpload(rec.ID, job.ID, "retry", jobs[0].Error, 0); err != nil {
		t.Fatal(err)
	}
	healthy.Store(true)
	worker = newServerWorker(database, rec, &mockMediaAdapter{})
	job, err = database.AcquireUpload(rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	worker.runUpload(t.Context(), cfg.Uploads, job)
	if database.UploadSummary(rec.ID).Completed != 1 {
		t.Fatal("remote recovery did not complete queued work")
	}
	staged, err = os.ReadDir(stage)
	if err != nil || len(staged) != 0 {
		t.Fatal("successful retry left staging behind", err)
	}
}

func TestUploadReadinessRejectsUnknownMode(t *testing.T) {
	cfg := &config.UploadConfig{Enabled: true, RcloneURL: "http://rclone:5572", RcloneUser: "user", Password: "test-password", StagingDir: "/staging", Mappings: []config.UploadMapping{{Source: "/media", Remote: "media", AnalysisMode: "maybe"}}}
	if err := cfg.Validate(); err == nil {
		t.Fatal("unknown readiness mode accepted")
	}
	cfg.Mappings[0].AnalysisMode = ""
	if err := cfg.Validate(); err != nil || cfg.Mappings[0].AnalysisMode != "required" {
		t.Fatalf("unsafe default: %+v %v", cfg.Mappings[0], err)
	}
}

func TestQueuedMaintenanceKeepsItsSavedDestination(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "rclone-password")
	if err := os.WriteFile(secret, []byte("test-password"), 0600); err != nil {
		t.Fatal(err)
	}
	var copied atomic.Bool
	rc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/job/list":
			io.WriteString(w, `{"runningIds":[],"executeId":"test"}`)
		case "/sync/copy":
			var request struct {
				Source      string `json:"srcFs"`
				Destination string `json:"dstFs"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Source != "original:Movies" || request.Destination != "backup:Movies" {
				t.Errorf("queued task was retargeted: %+v %v", request, err)
			}
			copied.Store(true)
			io.WriteString(w, `{"jobid":1,"executeId":"test"}`)
		case "/job/status":
			io.WriteString(w, `{"finished":true,"success":true,"executeId":"test"}`)
		default:
			t.Errorf("unexpected endpoint %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer rc.Close()
	cfg := config.DefaultScannerConfig()
	cfg.Uploads = &config.UploadConfig{Enabled: true, RcloneURL: rc.URL, RcloneUser: "user", Password: "test-password", Maintenance: []config.UploadMaintenance{{Name: "copy", Kind: "replication", Source: config.UploadRemote{Remote: "original", Prefix: "Movies"}, Targets: []config.UploadRemote{{Remote: "backup", Prefix: "Movies"}}}}}
	worker, database := newTestWorker(t, &mockMediaAdapter{}, cfg)
	if added, err := worker.QueueUploadMaintenance("copy"); err != nil || !added {
		t.Fatal(added, err)
	}
	job, err := database.AcquireUpload(worker.rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Uploads.Maintenance = nil
	if err := worker.performUploadMaintenance(t.Context(), cfg.Uploads, job); !errors.Is(err, errTransferIntervention) {
		t.Fatalf("retired maintenance task must be rejected before mutation, got err=%v", err)
	}
	if copied.Load() {
		t.Fatal("retired maintenance job must not execute remote copy")
	}
}

func TestUploadStallDetectionSurvivesStatsFailure(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "rclone-password")
	if err := os.WriteFile(secret, []byte("test-password"), 0600); err != nil {
		t.Fatal(err)
	}
	var stopped atomic.Bool
	rc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/job/list":
			io.WriteString(w, `{"runningIds":[],"executeId":"test"}`)
		case "/job/status":
			io.WriteString(w, `{"finished":false,"executeId":"test"}`)
		case "/core/stats":
			w.WriteHeader(http.StatusServiceUnavailable)
		case "/job/stopgroup":
			stopped.Store(true)
			io.WriteString(w, `{}`)
		default:
			t.Errorf("unexpected endpoint %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer rc.Close()
	cfg := config.DefaultScannerConfig()
	cfg.Uploads = &config.UploadConfig{RcloneURL: rc.URL, RcloneUser: "user", Password: "test-password", StallTimeoutSeconds: 1}
	worker, _ := newTestWorker(t, &mockMediaAdapter{}, cfg)
	client, err := upload.NewClient(cfg.Uploads)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	_, err = worker.waitUpload(ctx, client, upload.Job{ID: 1, ExecuteID: "test"}, "test-group", 1, 0, false)
	if err == nil || err.Error() != "rclone transfer stalled; retry scheduled" || !stopped.Load() {
		t.Fatalf("failed stats endpoint disabled stall recovery: stopped=%v error=%v", stopped.Load(), err)
	}
}
