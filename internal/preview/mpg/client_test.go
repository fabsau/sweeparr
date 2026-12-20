package mpg_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fabsau/sweeparr/internal/preview/mpg"
)

func TestMPGClientContractAndSecretRedaction(t *testing.T) {
	const secret = "mpg-super-secret-token-123"
	var gotAuth string
	var gotPayload map[string]any
	var cancelledID string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Auth-Token")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/servers":
			_ = json.NewEncoder(w).Encode(map[string]any{"servers": []map[string]any{{"id": "flix", "name": "FLIX", "type": "plex"}}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/jobs/manual":
			_ = json.NewDecoder(r.Body).Decode(&gotPayload)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "job-1", "status": "pending", "server_id": "flix", "file_paths": []string{"/media/a.mkv"}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/jobs/job-1":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "job-1", "status": "failed", "next_retry_job_id": "job-2"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/jobs/job-2":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "job-2", "status": "completed"})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/cancel"):
			cancelledID = strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/jobs/"), "/cancel")
			w.WriteHeader(http.StatusOK)
		case r.URL.Path == "/api/jobs" && r.URL.Query().Get("status") == "active":
			_ = json.NewEncoder(w).Encode(map[string]any{"jobs": []map[string]any{{"id": "job-1", "status": "running", "server_id": "flix"}}})
		case r.URL.Path == "/api/jobs":
			http.Error(w, "bad token "+secret, http.StatusUnauthorized)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := mpg.NewClient(srv.URL, secret, false)
	if _, err := c.TestConnection(t.Context(), "flix"); err != nil {
		t.Fatal(err)
	}
	if gotAuth != secret {
		t.Fatalf("expected Auth-Token header, got %q", gotAuth)
	}
	if _, err := c.TestConnection(t.Context(), "missing"); err == nil {
		t.Fatal("expected error for missing server_id")
	}
	job, err := c.SubmitManualJob(t.Context(), "/media/a.mkv", "flix")
	if err != nil || job.ID != "job-1" {
		t.Fatalf("submit failed: job=%+v err=%v", job, err)
	}
	if gotPayload["force_regenerate"] != false || gotPayload["server_id"] != "flix" {
		t.Fatalf("unexpected manual payload: %+v", gotPayload)
	}
	fps, _ := gotPayload["file_paths"].([]any)
	if len(fps) != 1 || fps[0] != "/media/a.mkv" {
		t.Fatalf("must send exactly one file path, got %+v", gotPayload["file_paths"])
	}
	j1, err := c.GetJob(t.Context(), "job-1")
	if err != nil || j1.NextJobID() != "job-2" {
		t.Fatalf("expected retry chain pointer, got %+v err=%v", j1, err)
	}
	if err := c.CancelJob(t.Context(), "job-1"); err != nil || cancelledID != "job-1" {
		t.Fatalf("cancel failed: id=%q err=%v", cancelledID, err)
	}
	if _, err := c.FindJobsByPath(t.Context(), "/media/a.mkv", "flix"); err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("expected redacted error, got %v", err)
	}
	// Redirect must never leak Auth-Token.
	leaked := false
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Auth-Token") != "" {
			leaked = true
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer evil.Close()
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, evil.URL, http.StatusFound)
	}))
	defer redir.Close()
	rc := mpg.NewClient(redir.URL, secret, false)
	if _, err := rc.ActiveJobs(t.Context()); err == nil || leaked {
		t.Fatalf("redirect leaked token=%v err=%v", leaked, err)
	}
}
