package engine

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
)

type accountRC struct {
	mu          sync.Mutex
	starts      []string
	lists       int
	outcomes    map[string]string
	jobs        map[int]string
	resumeGroup string
	resumePolls int
}

func rotationWorker(t *testing.T, rc *accountRC) (*ServerWorker, *db.DB, config.ScannerConfig) {
	t.Helper()
	source := t.TempDir()
	secret := filepath.Join(t.TempDir(), "password")
	if err := os.WriteFile(secret, []byte("local-contract"), 0600); err != nil {
		t.Fatal(err)
	}
	rc.jobs = map[int]string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rc.mu.Lock()
		defer rc.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/job/list":
			rc.lists++
			if rc.resumeGroup != "" {
				io.WriteString(w, `{"runningIds":[99],"executeId":"instance"}`)
			} else {
				io.WriteString(w, `{"runningIds":[],"executeId":"instance"}`)
			}
		case "/operations/copyfile":
			var request struct {
				Remote string `json:"dstFs"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Error(err)
			}
			rc.starts = append(rc.starts, request.Remote)
			id := len(rc.starts)
			rc.jobs[id] = request.Remote
			json.NewEncoder(w).Encode(map[string]any{"jobid": id, "executeId": "instance"})
		case "/job/status":
			var request struct {
				ID int `json:"jobid"`
			}
			json.NewDecoder(r.Body).Decode(&request)
			if request.ID == 99 {
				rc.resumePolls++
				json.NewEncoder(w).Encode(map[string]any{"finished": rc.resumePolls > 1, "success": false, "group": rc.resumeGroup, "executeId": "instance", "error": "quotaExceeded"})
				return
			}
			detail := rc.outcomes[rc.jobs[request.ID]]
			json.NewEncoder(w).Encode(map[string]any{"finished": true, "success": detail == "", "error": detail, "executeId": "instance"})
		case "/job/stopgroup":
			io.WriteString(w, `{}`)
		default:
			t.Errorf("unexpected endpoint %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(server.Close)
	cfg := config.DefaultScannerConfig()
	cfg.Uploads = &config.UploadConfig{Enabled: true, RcloneURL: server.URL, RcloneSecretFile: secret, StagingDir: filepath.Join(source, ".staging"), MaxAttempts: 2, QuotaCooldownMinutes: 120, AccountErrorCooldownMinutes: 30, RequestCooldownSeconds: 60, Mappings: []config.UploadMapping{{Source: source, Remote: "primary", Accounts: []string{"a", "b"}, AnalysisMode: "none"}}}
	worker, database := newTestWorker(t, &mockMediaAdapter{}, cfg)
	return worker, database, cfg
}

func rotationJob(t *testing.T, worker *ServerWorker, database *db.DB, cfg config.ScannerConfig, name string) db.UploadJob {
	t.Helper()
	file := filepath.Join(cfg.Uploads.Mappings[0].Source, name)
	if err := os.WriteFile(file, []byte("local media"), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if added, err := database.AddUpload(worker.rec.ID, db.UploadJob{Path: file, Identity: uploadIdentity(info), Status: "queued", ItemKey: name, Bytes: info.Size()}); err != nil || !added {
		t.Fatal(added, err)
	}
	job, err := database.AcquireUpload(worker.rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	return job
}

func TestAccountQuotaSwitchAndStickySelectionSurviveWorkerRestart(t *testing.T) {
	rc := &accountRC{outcomes: map[string]string{"a:": "googleapi: Error 403: User rate limit exceeded., userRateLimitExceeded"}}
	worker, database, cfg := rotationWorker(t, rc)
	job := rotationJob(t, worker, database, cfg, "one.mkv")
	worker.runUpload(t.Context(), cfg.Uploads, job)
	states, err := database.TransferAccountStates(worker.rec.ID, accountServiceKey(cfg.Uploads), []string{"a", "b"})
	if err != nil || states["a"].Reason != "upload_quota" || states["a"].BlockedUntil < time.Now().Add(119*time.Minute).Unix() || states["b"].BlockedUntil != 0 {
		t.Fatal(states, err)
	}
	worker = newServerWorker(database, worker.rec, &mockMediaAdapter{}, false)
	job = rotationJob(t, worker, database, cfg, "two.mkv")
	worker.runUpload(t.Context(), cfg.Uploads, job)
	rc.mu.Lock()
	defer rc.mu.Unlock()
	if got := rc.starts; len(got) != 3 || got[0] != "a:" || got[1] != "b:" || got[2] != "b:" {
		t.Fatal("wrong account rotation", got)
	}
	jobs, _, err := database.UploadJobs(worker.rec.ID, 1, 10, db.UploadFilters{})
	if err != nil || jobs[0].Account != "b" || database.UploadSummary(worker.rec.ID).Completed != 2 {
		t.Fatal(jobs, err)
	}
}

func TestAllBlockedWaitIsDurableDoesNotConsumeRetryBudgetAndCanBeReset(t *testing.T) {
	rc := &accountRC{outcomes: map[string]string{}}
	worker, database, cfg := rotationWorker(t, rc)
	pool := mappingAccountPool(cfg.Uploads.Mappings[0])
	until := time.Now().Add(time.Hour).Unix()
	for i, remote := range pool.Remotes {
		if err := database.BlockTransferAccount(worker.rec.ID, accountServiceKey(cfg.Uploads), remote, "upload_quota", until+int64(i*60)); err != nil {
			t.Fatal(err)
		}
	}
	job := rotationJob(t, worker, database, cfg, "waiting.mkv")
	worker.runUpload(t.Context(), cfg.Uploads, job)
	jobs, _, err := database.UploadJobs(worker.rec.ID, 1, 10, db.UploadFilters{})
	if err != nil || len(jobs) != 1 || jobs[0].NextAt != until || jobs[0].Attempts != 0 || jobs[0].Status != "retry" {
		t.Fatal(jobs, err)
	}
	worker = newServerWorker(database, worker.rec, &mockMediaAdapter{}, false)
	if _, err := database.AcquireUpload(worker.rec.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("restart ignored cooldown", err)
	}
	rc.mu.Lock()
	calls := rc.lists + len(rc.starts)
	rc.mu.Unlock()
	if calls != 0 {
		t.Fatal("blocked pool contacted rclone")
	}
	if err := worker.ResetTransferAccount(pool.ID, "a"); err != nil {
		t.Fatal(err)
	}
	job, err = database.AcquireUpload(worker.rec.ID)
	if err != nil {
		t.Fatal("reset did not wake the account wait", err)
	}
	worker.runUpload(t.Context(), cfg.Uploads, job)
	if database.UploadSummary(worker.rec.ID).Completed != 1 {
		t.Fatal("reset account did not complete queued upload")
	}
}

func TestSharedRequestLimitDoesNotBurnEveryAccount(t *testing.T) {
	rc := &accountRC{outcomes: map[string]string{"a:": "googleapi: Error 403: Rate Limit Exceeded, rateLimitExceeded"}}
	worker, database, cfg := rotationWorker(t, rc)
	job := rotationJob(t, worker, database, cfg, "request-limit.mkv")
	worker.runUpload(t.Context(), cfg.Uploads, job)
	pool, err := database.TransferPoolState(worker.rec.ID, accountServiceKey(cfg.Uploads), mappingAccountPool(cfg.Uploads.Mappings[0]).ID)
	if err != nil || pool.Reason != "request_limit" || pool.BlockedUntil > time.Now().Add(61*time.Second).Unix() {
		t.Fatal(pool, err)
	}
	rc.mu.Lock()
	defer rc.mu.Unlock()
	if len(rc.starts) != 1 {
		t.Fatal("shared limit rotated credentials", rc.starts)
	}
}

func TestResumedUploadAttributesQuotaToItsActualAccount(t *testing.T) {
	rc := &accountRC{outcomes: map[string]string{}}
	worker, database, cfg := rotationWorker(t, rc)
	job := rotationJob(t, worker, database, cfg, "resumed.mkv")
	rc.mu.Lock()
	rc.resumeGroup = worker.uploadJobGroup(job) + "-resumed"
	rc.mu.Unlock()
	execution := &db.UploadExecution{Account: "b", Group: rc.resumeGroup, Started: true, RemoteID: 99, ExecuteID: "instance", Mapping: &cfg.Uploads.Mappings[0]}
	if err := database.SaveUploadExecution(worker.rec.ID, job.ID, execution); err != nil {
		t.Fatal(err)
	}
	job.Execution = execution
	worker.runUpload(t.Context(), cfg.Uploads, job)
	states, err := database.TransferAccountStates(worker.rec.ID, accountServiceKey(cfg.Uploads), []string{"a", "b"})
	if err != nil || states["a"].BlockedUntil != 0 || states["b"].BlockedUntil <= time.Now().Unix() {
		t.Fatal("resumed quota assigned to the wrong account", states, err)
	}
	rc.mu.Lock()
	defer rc.mu.Unlock()
	if len(rc.starts) != 1 || rc.starts[0] != "primary:" {
		t.Fatal("resumed rotation did not advance", rc.starts)
	}
}

func TestReplicationTargetAccountRotationAndSourceLimits(t *testing.T) {
	for _, detail := range []string{"quotaExceeded", "downloadQuotaExceeded"} {
		t.Run(detail, func(t *testing.T) {
			var mu sync.Mutex
			destinations := []string{}
			currentID := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				switch r.URL.Path {
				case "/job/list":
					io.WriteString(w, `{"runningIds":[],"executeId":"instance"}`)
				case "/sync/copy":
					var request struct {
						Destination string `json:"dstFs"`
					}
					json.NewDecoder(r.Body).Decode(&request)
					destinations = append(destinations, request.Destination)
					currentID++
					json.NewEncoder(w).Encode(map[string]any{"jobid": currentID, "executeId": "instance"})
				case "/job/status":
					var request struct {
						ID int `json:"jobid"`
					}
					json.NewDecoder(r.Body).Decode(&request)
					message := ""
					if request.ID == 1 {
						message = detail
					}
					json.NewEncoder(w).Encode(map[string]any{"finished": true, "success": message == "", "error": message, "executeId": "instance"})
				default:
					t.Errorf("unexpected endpoint %s", r.URL.Path)
					w.WriteHeader(404)
				}
			}))
			defer server.Close()
			secret := filepath.Join(t.TempDir(), "password")
			if err := os.WriteFile(secret, []byte("local-contract"), 0600); err != nil {
				t.Fatal(err)
			}
			cfg := config.DefaultScannerConfig()
			cfg.Uploads = &config.UploadConfig{Enabled: true, RcloneURL: server.URL, RcloneSecretFile: secret, MaxAttempts: 3, QuotaCooldownMinutes: 60, Maintenance: []config.UploadMaintenance{{Name: "copy", Kind: "replication", Source: config.UploadRemote{Remote: "source", Prefix: "Movies"}, Targets: []config.UploadRemote{{Remote: "b", Prefix: "Movies", Accounts: []string{"a"}}}}}}
			worker, database := newTestWorker(t, &mockMediaAdapter{}, cfg)
			if _, err := worker.QueueUploadMaintenance("copy"); err != nil {
				t.Fatal(err)
			}
			job, err := database.AcquireUpload(worker.rec.ID)
			if err != nil {
				t.Fatal(err)
			}
			worker.runUpload(t.Context(), cfg.Uploads, job)
			mu.Lock()
			defer mu.Unlock()
			if detail == "quotaExceeded" {
				if len(destinations) != 2 || destinations[0] != "a:Movies" || destinations[1] != "b:Movies" || database.UploadSummary(worker.rec.ID).Completed != 1 {
					t.Fatal(destinations)
				}
			} else {
				if len(destinations) != 1 || database.UploadSummary(worker.rec.ID).Pending != 1 {
					t.Fatal("source quota incorrectly switched target credentials", destinations)
				}
			}
		})
	}
}
