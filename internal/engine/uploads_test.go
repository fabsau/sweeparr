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
)

func TestVerifiedImportUploadsExactFile(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "local")
	stage := filepath.Join(source, ".staging")
	remote := filepath.Join(root, "remote")
	for _, parent := range []string{source, remote} {
		if err := os.MkdirAll(filepath.Join(parent, "Movies"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	secret := filepath.Join(root, "password")
	if err := os.WriteFile(secret, []byte("integration-test-password"), 0o600); err != nil {
		t.Fatal(err)
	}
	part := "Movies/title.mkv"
	filename := filepath.Join(source, part)
	body := []byte("test media bytes")
	if err := os.WriteFile(filename, body, 0o600); err != nil {
		t.Fatal(err)
	}

	var copies atomic.Int32
	rc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, password, ok := r.BasicAuth()
		if !ok || user != "integration-test" || password != "integration-test-password" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/job/list":
			io.WriteString(w, `{"runningIds":[],"executeId":"test"}`)
		case "/operations/copyfile":
			var payload struct {
				Local  map[string]string `json:"srcFs"`
				Stage  string            `json:"srcRemote"`
				Remote string            `json:"dstFs"`
				Path   string            `json:"dstRemote"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil ||
				payload.Local["_root"] != stage || payload.Local["no_check_updated"] != "false" || !filepath.IsLocal(payload.Stage) || payload.Remote != "media:" || payload.Path != part {
				t.Errorf("unexpected copy request: %+v (%v)", payload, err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			got, err := os.ReadFile(filepath.Join(stage, payload.Stage))
			if err != nil || string(got) != string(body) {
				t.Errorf("staged contents: %q, %v", got, err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			if err := os.WriteFile(filepath.Join(remote, part), got, 0o600); err != nil {
				t.Errorf("write remote: %v", err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			copies.Add(1)
			io.WriteString(w, `{"jobid":1,"executeId":"test"}`)
		case "/job/status":
			io.WriteString(w, `{"finished":true,"success":true,"executeId":"test"}`)
		default:
			t.Errorf("unexpected rclone method %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer rc.Close()

	cfg := config.DefaultScannerConfig()
	cfg.Uploads = &config.UploadConfig{
		Enabled: true, RcloneURL: rc.URL, RcloneUser: "integration-test", Password: "integration-test-password",
		StagingDir: stage,
		Mappings:   []config.UploadMapping{{Source: source, Remote: "media", VerifiedRemoteMount: remote}},
	}
	if err := cfg.Uploads.Validate(); err != nil {
		t.Fatal(err)
	}
	if mapping, _ := uploadMapping(cfg.Uploads, filepath.Join(stage, "staged.mkv")); mapping != nil {
		t.Fatal("staging directory is eligible for upload")
	}
	cfg.EnabledLibraries = []string{"Movies"}
	worker, database := newTestWorker(t, &mockMediaAdapter{}, cfg)
	defer database.Close()
	item := db.MediaItem{Key: "1", Title: "Title", Library: "Movies", FileParts: []db.MediaFilePart{{Path: filename, Key: "/library/parts/1/file.mkv", Size: int64(len(body))}}, Status: "pending"}
	if err := database.UpsertItems(worker.rec.ID, []db.MediaItem{item}); err != nil {
		t.Fatal(err)
	}
	locks, busy := lockArrFiles(cfg, map[string]struct{}{filename: {}, filepath.Join(remote, part): {}})
	if matched, added, registerErr := worker.registerUploads(item, locks, cfg.Uploads); busy || len(locks) != 1 || !matched || added != 1 || registerErr != nil {
		t.Fatalf("local import wasn't locked and registered")
	}
	if _, _, err := lockUploadFile(source, part); err == nil {
		t.Fatal("local file could be exclusively locked during import")
	}
	if _, err := database.AcquireUpload(worker.rec.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("unscanned file could be uploaded: %v", err)
	}
	locks[filename].file.Close()

	pending, openFiles, err := worker.lockUploadsForAnalysis(&item, cfg)
	if err != nil || len(pending) != 1 || len(openFiles) != 1 {
		t.Fatalf("analysis failed to lock the exact pending upload: %v", err)
	}
	item.Status = "complete"
	if err := database.MarkItemResult(worker.rec.ID, item.Key, "complete", 1, 0, "", nil); err != nil {
		t.Fatal(err)
	}
	worker.uploadsAfterAnalysis(&item, cfg, pending, openFiles)
	openFiles[0].Close()
	job, err := database.AcquireUpload(worker.rec.ID)
	if err != nil || job.Path != filename {
		t.Fatalf("verified import was not queued: %+v (%v)", job, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	worker.runUpload(ctx, cfg.Uploads, job)

	if copies.Load() != 1 || database.UploadSummary(worker.rec.ID).Completed != 1 {
		t.Fatalf("upload did not complete: %+v", database.UploadSummary(worker.rec.ID))
	}
	if _, err := os.Stat(filename); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("verified local file wasn't removed: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(remote, part)); err != nil || string(data) != string(body) {
		t.Fatalf("verified remote copy missing: %q (%v)", data, err)
	}
}

func TestUploadRateLeaseRestoresPreviousLimit(t *testing.T) {
	var rate atomic.Int64
	rate.Store(8192)
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sample-integration-key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/v2/transfer/downloadLimit":
			_ = json.NewEncoder(w).Encode(rate.Load())
		case "/api/v2/transfer/setDownloadLimit":
			switch r.FormValue("limit") {
			case "4096":
				rate.Store(4096)
			case "8192":
				rate.Store(8192)
			default:
				t.Errorf("unexpected new speed limit: %s", r.FormValue("limit"))
			}
		default:
			t.Errorf("unexpected client endpoint: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer control.Close()

	worker, database := newTestWorker(t, &mockMediaAdapter{}, config.DefaultScannerConfig())
	defer database.Close()
	client := config.DownloadClient{Kind: "qbittorrent", URL: control.URL, Password: "sample-integration-key"}
	if err := worker.reconcileClientLimit(t.Context(), client, "download", 4096); err != nil || rate.Load() != 4096 {
		t.Fatalf("stream rate not applied: limit=%d, error=%v", rate.Load(), err)
	}
	if err := worker.reconcileClientLimit(t.Context(), client, "download", 0); err != nil || rate.Load() != 8192 {
		t.Fatalf("previous limit not restored: limit=%d, error=%v", rate.Load(), err)
	}
}
