package mpg_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/fabsau/sweeparr/internal/preview/mpg"
)

func TestMPGClientContractAndSecretRedaction(t *testing.T) {
	const secret = "mpg-super-secret-token-123"
	var gotPayload map[string]any
	var cancelledID string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Auth-Token") != secret {
			http.Error(w, "unauthorized "+secret, http.StatusUnauthorized)
			return
		}
		if r.Header.Get("Auth-Token") != "" {
			t.Errorf("deprecated Auth-Token header must not be sent")
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/servers":
			_ = json.NewEncoder(w).Encode(map[string]any{"servers": []map[string]any{{"id": "saunaflix", "name": "FLIX", "type": "plex"}}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/jobs/manual":
			_ = json.NewDecoder(r.Body).Decode(&gotPayload)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":        "job-1",
				"server_id": "saunaflix",
				"kind":      "previews",
				"status":    "running",
				"progress":  map[string]any{"percent": 9, "cpu_fallback_files": 0},
				"config":    map[string]any{"webhook_paths": []string{"/0/movies/a.mkv"}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/jobs/job-1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":                "job-1",
				"server_id":         "saunaflix",
				"kind":              "previews",
				"status":            "failed",
				"next_retry_job_id": "job-2",
				"progress":          map[string]any{"percent": 50, "cpu_fallback_files": 0},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/jobs/job-2":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":        "job-2",
				"server_id": "saunaflix",
				"kind":      "previews",
				"status":    "completed",
				"progress":  map[string]any{"percent": 100, "cpu_fallback_files": 0},
			})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/cancel"):
			cancelledID = strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/jobs/"), "/cancel")
			w.WriteHeader(http.StatusOK)
		case r.URL.Path == "/api/jobs" && r.URL.Query().Get("status") == "active":
			// Non-empty active queue with object progress must decode cleanly.
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jobs": []map[string]any{{
					"id":        "job-1",
					"server_id": "saunaflix",
					"kind":      "previews",
					"status":    "running",
					"progress":  map[string]any{"percent": 9, "cpu_fallback_files": 0},
					"config":    map[string]any{"webhook_paths": []string{"/0/movies/a.mkv"}},
				}},
			})
		case r.URL.Path == "/api/jobs":
			http.Error(w, "bad token "+secret, http.StatusUnauthorized)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := mpg.NewClient(srv.URL, secret, false)
	servers, err := c.TestConnection(t.Context(), "saunaflix")
	if err != nil {
		t.Fatal(err)
	}
	if len(servers) != 1 || len(servers[0].SupportedCapabilities) != 1 || servers[0].SupportedCapabilities[0] != "previews" {
		t.Fatalf("expected previews-only default capability support, got %+v", servers)
	}
	if _, err := c.TestConnection(t.Context(), "missing"); err == nil {
		t.Fatal("expected error for missing server_id")
	}
	// Wrong token must fail TestConnection (no unauthenticated health shortcut).
	bad := mpg.NewClient(srv.URL, "wrong-token", false)
	if _, err := bad.TestConnection(t.Context(), "saunaflix"); err == nil {
		t.Fatal("expected 401 failure with wrong token")
	}

	job, err := c.SubmitManualJob(t.Context(), "/0/movies/a.mkv", "saunaflix")
	if err != nil || job.ID != "job-1" || job.Progress.Percent != 9 || job.Progress.CPUFallbackFiles != 0 {
		t.Fatalf("submit failed: job=%+v err=%v", job, err)
	}
	if !job.MatchesPath("/0/movies/a.mkv") {
		t.Fatalf("expected MatchesPath to match config.webhook_paths: %+v", job)
	}
	if gotPayload["force_regenerate"] != false || gotPayload["server_id"] != "saunaflix" {
		t.Fatalf("unexpected manual payload: %+v", gotPayload)
	}
	fps, _ := gotPayload["file_paths"].([]any)
	if len(fps) != 1 || fps[0] != "/0/movies/a.mkv" {
		t.Fatalf("must send exactly one file path, got %+v", gotPayload["file_paths"])
	}
	j1, err := c.GetJob(t.Context(), "job-1")
	if err != nil || j1.NextJobID() != "job-2" || j1.Progress.Percent != 50 {
		t.Fatalf("expected retry chain pointer and object progress, got %+v err=%v", j1, err)
	}
	if err := c.CancelJob(t.Context(), "job-1"); err != nil || cancelledID != "job-1" {
		t.Fatalf("cancel failed: id=%q err=%v", cancelledID, err)
	}
	if _, err := c.FindJobsByPath(t.Context(), "/0/movies/a.mkv", "saunaflix"); err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("expected redacted error, got %v", err)
	}
	// Redirect must never leak X-Auth-Token or Authorization.
	leaked := false
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Auth-Token") != "" || r.Header.Get("Authorization") != "" || r.Header.Get("Auth-Token") != "" {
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

func TestMPGClientLiveFixtureStatesAndDecodeError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Auth-Token") != "tok" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/jobs/manual":
			// Malformed 200 OK body to verify ErrResponseDecode is returned.
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"unexpected": true}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/jobs/active-1":
			_, _ = w.Write([]byte(`{"id":"active-1","server_id":"saunaflix","kind":"previews","status":"running","progress":{"percent":9,"cpu_fallback_files":0},"config":{"webhook_paths":["/0/movies/a.mkv"]}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/jobs/term-1":
			_, _ = w.Write([]byte(`{"id":"term-1","server_id":"saunaflix","kind":"previews","status":"completed","progress":{"percent":100,"cpu_fallback_files":0},"config":{"webhook_paths":["/0/movies/a.mkv"]}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/jobs/fail-1":
			_, _ = w.Write([]byte(`{"id":"fail-1","server_id":"saunaflix","kind":"previews","status":"failed","error":"ffmpeg failed","progress":{"percent":12,"cpu_fallback_files":1}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/jobs/pause-1":
			_, _ = w.Write([]byte(`{"id":"pause-1","server_id":"saunaflix","kind":"previews","status":"running","paused_by_schedule":true,"progress":{"percent":33,"cpu_fallback_files":0}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/jobs/retry-1":
			_, _ = w.Write([]byte(`{"id":"retry-1","server_id":"saunaflix","kind":"previews","status":"pending","retry_not_before":"2026-12-21T04:00:00Z","progress":25}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/jobs/term-1/files":
			_, _ = w.Write([]byte(`{"files":[{"file_path":"/0/movies/a.mkv","status":"completed","cpu_fallback":false}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := mpg.NewClient(srv.URL, "tok", false)
	if _, err := c.SubmitManualJob(t.Context(), "/0/movies/a.mkv", "saunaflix"); !errors.Is(err, mpg.ErrResponseDecode) {
		t.Fatalf("expected ErrResponseDecode on 200 OK body missing id, got %v", err)
	}
	for id, want := range map[string]string{
		"active-1": "running",
		"term-1":   "completed",
		"fail-1":   "failed",
		"pause-1":  "paused",
		"retry-1":  "waiting_retry",
	} {
		j, err := c.GetJob(t.Context(), id)
		if err != nil {
			t.Fatalf("GetJob(%s) failed: %v", id, err)
		}
		if j.NormalizedStatus() != want {
			t.Fatalf("GetJob(%s) status=%q want=%q", id, j.NormalizedStatus(), want)
		}
	}
	files, err := c.GetJobFiles(t.Context(), "term-1")
	if err != nil || len(files) != 1 || files[0].EffectivePath() != "/0/movies/a.mkv" || files[0].NormalizedStatus() != "completed" {
		t.Fatalf("unexpected GetJobFiles result: %+v err=%v", files, err)
	}
}

func TestMPGClientLiveFileFixtureAndEvaluation(t *testing.T) {
	liveFixture := `{"count":1,"files":[{"file":"/0/movies/a.mkv","outcome":"generated","reason":"Published to 1 server","servers":[{"id":"saunaflix","status":"published","type":"plex"}],"worker":"Intel Iris Xe · 2"}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Auth-Token") != "tok" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/jobs/live-1/files":
			_, _ = w.Write([]byte(liveFixture))
		case "/api/jobs":
			// Path recovery with only /api/jobs/{id}/files (config.webhook_paths absent).
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jobs": []map[string]any{{
					"id":        "live-1",
					"server_id": "saunaflix",
					"kind":      "previews",
					"status":    "completed",
				}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := mpg.NewClient(srv.URL, "tok", false)
	files, err := c.GetJobFiles(t.Context(), "live-1")
	if err != nil || len(files) != 1 {
		t.Fatalf("expected 1 file from live fixture, got %+v err=%v", files, err)
	}
	if files[0].EffectivePath() != "/0/movies/a.mkv" || files[0].NormalizedStatus() != "generated" || files[0].Reason != "Published to 1 server" {
		t.Fatalf("live fixture fields lost: %+v", files[0])
	}
	if st, _ := files[0].EvaluateForServer("saunaflix"); st != "published" {
		t.Fatalf("expected published for saunaflix, got %q", st)
	}
	if st, _ := files[0].EvaluateForServer("other-server"); st != "unknown" {
		t.Fatalf("expected unknown for different target server, got %q", st)
	}
	matches, err := c.FindMatchingJobs(t.Context(), mpg.JobMatchFilter{
		FilePath:   "/0/movies/a.mkv",
		ServerID:   "saunaflix",
		Capability: "previews",
	})
	if err != nil || len(matches) != 1 || matches[0].ID != "live-1" {
		t.Fatalf("expected recovery via /files endpoint using file field, got %+v err=%v", matches, err)
	}
}

func TestMPGFindMatchingJobsPaginationServerKindWindowAndFilesFallback(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	staleTime := now.Add(-2 * time.Hour).Format(time.RFC3339)
	freshTime := now.Add(-5 * time.Second).Format(time.RFC3339)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Auth-Token") != "tok" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/jobs" && r.URL.Query().Get("page") == "1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"page":        1,
				"total_pages": 2,
				"jobs": []map[string]any{
					// Stale completed job for same file/server (outside time window)
					{"id": "stale-1", "server_id": "saunaflix", "kind": "previews", "status": "completed", "created_at": staleTime, "config": map[string]any{"webhook_paths": []string{"/0/movies/a.mkv"}}},
					// Second server with same path
					{"id": "other-srv", "server_id": "other-plex", "kind": "previews", "status": "running", "created_at": freshTime, "config": map[string]any{"webhook_paths": []string{"/0/movies/a.mkv"}}},
					// Missing server_id must be rejected
					{"id": "missing-srv", "kind": "previews", "status": "running", "created_at": freshTime, "config": map[string]any{"webhook_paths": []string{"/0/movies/a.mkv"}}},
					// Wrong operation kind (markers instead of previews)
					{"id": "wrong-kind", "server_id": "saunaflix", "kind": "markers", "status": "running", "created_at": freshTime, "config": map[string]any{"webhook_paths": []string{"/0/movies/a.mkv"}}},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/jobs" && r.URL.Query().Get("page") == "2":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"page":        2,
				"total_pages": 2,
				"jobs": []map[string]any{
					// Right job on page 2 with webhook_paths
					{"id": "right-page-2", "server_id": "saunaflix", "kind": "previews", "status": "running", "created_at": freshTime, "progress": map[string]any{"percent": 9, "cpu_fallback_files": 0}, "config": map[string]any{"webhook_paths": []string{"/0/movies/a.mkv"}}},
					// Job with omitted inline paths resolved via /api/jobs/{id}/files
					{"id": "files-fallback", "server_id": "saunaflix", "kind": "previews", "status": "running", "created_at": freshTime},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/jobs/files-fallback/files":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"files": []map[string]any{{"path": "/0/movies/b.mkv", "status": "running"}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := mpg.NewClient(srv.URL, "tok", false)
	matches, err := c.FindMatchingJobs(t.Context(), mpg.JobMatchFilter{
		FilePath:   "/0/movies/a.mkv",
		ServerID:   "saunaflix",
		Capability: "previews",
		NotBefore:  now.Add(-1 * time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 1 || matches[0].ID != "right-page-2" {
		t.Fatalf("expected only right-page-2 on page 2, got %+v", matches)
	}

	// File-list endpoint fallback when inline paths are omitted.
	matchesB, err := c.FindMatchingJobs(t.Context(), mpg.JobMatchFilter{
		FilePath:   "/0/movies/b.mkv",
		ServerID:   "saunaflix",
		Capability: "previews",
		NotBefore:  now.Add(-1 * time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(matchesB) != 1 || matchesB[0].ID != "files-fallback" {
		t.Fatalf("expected files-fallback via /files endpoint, got %+v", matchesB)
	}
}

func TestMPGClientEdgeCasesNumericIDsDeclinedAttemptsAndLoudness(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Auth-Token") != "tok" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/markers/jobs":
			_ = json.NewEncoder(w).Encode(map[string]any{"job_id": nil, "reason": "markers disabled on server"})
		case r.Method == http.MethodPost && r.URL.Path == "/api/loudness/jobs":
			_ = json.NewEncoder(w).Encode(map[string]any{"job_id": 42, "status": "pending", "retry_not_before": "2026-12-21T03:00:00Z"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/jobs/42":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 42, "status": "running", "paused_by_schedule": true})
		case r.Method == http.MethodGet && r.URL.Path == "/api/jobs/42/attempts":
			_ = json.NewEncoder(w).Encode(map[string]any{"attempts": []map[string]any{{"id": 42, "status": "failed"}, {"id": 43, "status": "completed_with_warnings"}}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := mpg.NewClient(srv.URL, "tok", false)
	if _, err := c.SubmitMarkerJob(t.Context(), []string{"/media/a.mkv"}, "flix"); err == nil || !strings.Contains(err.Error(), "markers disabled") {
		t.Fatalf("expected declined reason error for null job_id, got %v", err)
	}
	j, err := c.SubmitLoudnessJob(t.Context(), []string{"/media/a.mkv"}, "flix")
	if err != nil || j.ID != "42" || j.NormalizedStatus() != "waiting_retry" {
		t.Fatalf("expected numeric job_id 42 + waiting_retry, got %+v err=%v", j, err)
	}
	j2, err := c.GetJob(t.Context(), "42")
	if err != nil || j2.ID != "42" || j2.NormalizedStatus() != "paused" {
		t.Fatalf("expected paused_by_schedule to normalize to paused, got %+v err=%v", j2, err)
	}
	attempts, err := c.GetJobAttempts(t.Context(), "42")
	if err != nil || len(attempts) != 2 || attempts[1].ID != "43" || attempts[1].NormalizedStatus() != "completed_with_warnings" {
		t.Fatalf("expected attempts retry chain, got %+v err=%v", attempts, err)
	}
}
