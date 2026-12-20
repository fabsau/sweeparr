package engine

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/upload"
)

func TestMoveRetryKeepsOriginalPlanAndCompletedFiles(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "password")
	if err := os.WriteFile(secret, []byte("local-test"), 0600); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	listings := 0
	secondHealthy := false
	moves := map[string]int{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/operations/list":
			listings++
			io.WriteString(w, `{"list":[{"Path":"one.txt","Size":1,"ModTime":"original"},{"Path":"two.txt","Size":2,"ModTime":"original"}]}`)
		case "/operations/stat":
			var params struct {
				Remote string `json:"remote"`
			}
			json.NewDecoder(r.Body).Decode(&params)
			size := 1
			if params.Remote == "two.txt" {
				size = 2
			}
			json.NewEncoder(w).Encode(map[string]any{"item": map[string]any{"Path": params.Remote, "Size": size, "ModTime": "original"}})
		case "/job/list":
			io.WriteString(w, `{"runningIds":[],"executeId":"instance"}`)
		case "/operations/movefile":
			var params struct {
				Name string `json:"srcRemote"`
			}
			json.NewDecoder(r.Body).Decode(&params)
			moves[params.Name]++
			id := 1
			if params.Name == "two.txt" {
				id = 2
			}
			json.NewEncoder(w).Encode(map[string]any{"jobid": id, "executeId": "instance"})
		case "/job/status":
			var params struct {
				ID int `json:"jobid"`
			}
			json.NewDecoder(r.Body).Decode(&params)
			json.NewEncoder(w).Encode(map[string]any{"finished": true, "success": params.ID == 1 || secondHealthy, "executeId": "instance"})
		default:
			t.Errorf("unexpected endpoint %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	cfg := config.DefaultScannerConfig()
	cfg.Uploads = &config.UploadConfig{Enabled: true, RcloneURL: server.URL, Password: "local-test", MaxAttempts: 3, Maintenance: []config.UploadMaintenance{{Name: "move", Kind: "move", Source: config.UploadRemote{Remote: "source", Prefix: "Movies"}, Targets: []config.UploadRemote{{Remote: "destination", Prefix: "Movies"}}, MaxDeletes: 2}}}
	worker, database := newTestWorker(t, &mockMediaAdapter{}, cfg)
	if added, err := worker.QueueUploadMaintenance("move"); err != nil || !added {
		t.Fatal(added, err)
	}
	job, err := database.AcquireUpload(worker.rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	worker.runUpload(t.Context(), cfg.Uploads, job)
	if err := database.UpdateUpload(worker.rec.ID, job.ID, "retry", "", 0); err != nil {
		t.Fatal(err)
	}
	job, err = database.AcquireUpload(worker.rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if job.Execution == nil || job.Execution.Next != 1 || len(job.Execution.Files) != 2 {
		t.Fatalf("missing move checkpoint: %+v", job.Execution)
	}
	mu.Lock()
	secondHealthy = true
	mu.Unlock()
	worker = newServerWorker(database, worker.rec, &mockMediaAdapter{})
	worker.runUpload(t.Context(), cfg.Uploads, job)
	mu.Lock()
	defer mu.Unlock()
	if listings != 1 || moves["one.txt"] != 1 || moves["two.txt"] != 2 || database.UploadSummary(worker.rec.ID).Completed != 1 {
		t.Fatalf("replayed or expanded move: listings=%d moves=%v", listings, moves)
	}
}

func TestFailedMirrorIsNotAutomaticallyRetried(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "password")
	os.WriteFile(secret, []byte("local-test"), 0600)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/job/list":
			io.WriteString(w, `{"runningIds":[],"executeId":"instance"}`)
		case "/operations/stat":
			io.WriteString(w, `{"item":{"IsDir":true}}`)
		case "/sync/sync":
			io.WriteString(w, `{"jobid":1,"executeId":"instance"}`)
		case "/job/status":
			io.WriteString(w, `{"finished":true,"success":false,"executeId":"instance","error":"deletion limit exceeded"}`)
		default:
			t.Errorf("unexpected endpoint %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	cfg := config.DefaultScannerConfig()
	cfg.Uploads = &config.UploadConfig{Enabled: true, RcloneURL: server.URL, Password: "local-test", MaxAttempts: 6, Maintenance: []config.UploadMaintenance{{Name: "mirror", Kind: "replication", Mirror: true, MaxDeletes: 1, Source: config.UploadRemote{Remote: "source", Prefix: "Movies"}, Targets: []config.UploadRemote{{Remote: "destination", Prefix: "Movies"}}}}}
	worker, database := newTestWorker(t, &mockMediaAdapter{}, cfg)
	worker.QueueUploadMaintenance("mirror")
	job, err := database.AcquireUpload(worker.rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	worker.runUpload(t.Context(), cfg.Uploads, job)
	jobs, _, err := database.UploadJobs(worker.rec.ID, 1, 10, db.UploadFilters{})
	if err != nil || len(jobs) != 1 || jobs[0].Status != "failed" || jobs[0].CanRetry {
		t.Fatal(jobs, err)
	}
}

func TestExpiredRemoteHandleDoesNotReplayMirror(t *testing.T) {
	for _, mirror := range []bool{false, true} {
		t.Run(strconv.FormatBool(mirror), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/job/status" {
					t.Errorf("unexpected endpoint %s", r.URL.Path)
				}
				w.WriteHeader(http.StatusInternalServerError)
				io.WriteString(w, `{"error":"job not found"}`)
			}))
			defer server.Close()
			secret := filepath.Join(t.TempDir(), "password")
			if err := os.WriteFile(secret, []byte("local-test"), 0600); err != nil {
				t.Fatal(err)
			}
			cfg := config.DefaultScannerConfig()
			cfg.Uploads = &config.UploadConfig{Enabled: true, RcloneURL: server.URL, Password: "local-test", Maintenance: []config.UploadMaintenance{{Name: "copy", Kind: "replication", Source: config.UploadRemote{Remote: "source", Prefix: "Movies"}, Targets: []config.UploadRemote{{Remote: "destination", Prefix: "Movies"}}}}}
			worker, database := newTestWorker(t, &mockMediaAdapter{}, cfg)
			worker.QueueUploadMaintenance("copy")
			job, err := database.AcquireUpload(worker.rec.ID)
			if err != nil {
				t.Fatal(err)
			}
			execution := &db.UploadExecution{Group: "expired", Started: true, RemoteID: 42, ExecuteID: "instance"}
			if err := database.SaveUploadExecution(worker.rec.ID, job.ID, execution); err != nil {
				t.Fatal(err)
			}
			client, err := upload.NewClient(cfg.Uploads)
			if err != nil {
				t.Fatal(err)
			}
			err = worker.runMaintenanceRemote(t.Context(), client, job, execution, "expired", 0, mirror, func() (upload.Job, error) {
				t.Fatal("expired remote handle was replayed immediately")
				return upload.Job{}, nil
			})
			if mirror && !errors.Is(err, errTransferIntervention) {
				t.Fatalf("mirror must require intervention: %v", err)
			}
			if !mirror && (!errors.Is(err, upload.ErrJobMissing) || execution.RemoteID != 0) {
				t.Fatalf("copy did not clear its stale handle for a later idempotent retry: %+v %v", execution, err)
			}
		})
	}
}

func TestScheduledMoveLeavesMediaForAnalysis(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/operations/list":
			io.WriteString(w, `{"list":[{"Path":"new-film.mkv","Size":10}]}`)
		default:
			t.Errorf("unverified media started a transfer: %s", r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	cfg := config.DefaultScannerConfig()
	cfg.Uploads = &config.UploadConfig{Enabled: true, RcloneURL: server.URL, Password: "local-test",
		Maintenance: []config.UploadMaintenance{{Name: "move", Kind: "move", MaxDeletes: 10,
			Source:  config.UploadRemote{Remote: "source", Prefix: "Movies"},
			Targets: []config.UploadRemote{{Remote: "destination", Prefix: "Movies"}}}}}
	worker, database := newTestWorker(t, &mockMediaAdapter{}, cfg)
	if _, err := worker.QueueUploadMaintenance("move"); err != nil {
		t.Fatal(err)
	}
	job, err := database.AcquireUpload(worker.rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	worker.runUpload(t.Context(), cfg.Uploads, job)
	jobs, _, err := database.UploadJobs(worker.rec.ID, 1, 10, db.UploadFilters{})
	if err != nil || len(jobs) != 1 || jobs[0].Status != "no_transfer" || database.UploadSummary(worker.rec.ID).Completed != 0 {
		t.Fatalf("empty move appeared as a transfer: %+v, %v", jobs, err)
	}
}
