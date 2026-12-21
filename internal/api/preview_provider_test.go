package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fabsau/sweeparr/internal/auth"
	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/demo"
	"github.com/fabsau/sweeparr/internal/engine"
	"github.com/fabsau/sweeparr/internal/media"
)

func TestPreviewProviderRoutesAuthRedactionAndDemo(t *testing.T) {
	database, err := db.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	env, err := demo.Config()
	if err != nil {
		t.Fatal(err)
	}
	adapter, err := demo.Seed(database, env)
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := engine.NewManager(database, env, func(db.ServerRecord, string) media.Adapter {
		return adapter
	})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.StopAll()

	authSvc, err := auth.NewService(database, env)
	if err != nil {
		t.Fatal(err)
	}
	router := NewRouter(database, authSvc, mgr, nil)
	rawKey, _, err := authSvc.CreateAPIKey(demo.UserID, "preview-test", []string{"read", "scan", "admin"}, nil, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	sid := mgr.ListServers()[0].ID

	// Unauthenticated request rejected.
	req := httptest.NewRequest(http.MethodGet, "/api/servers/"+sid+"/preview-provider", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 unauthenticated, got %d", rec.Code)
	}

	// Default GET returns plex provider with no token leaked.
	req = httptest.NewRequest(http.MethodGet, "/api/servers/"+sid+"/preview-provider", nil)
	req.Header.Set("Authorization", "Bearer "+rawKey)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 GET preview-provider, got %d (%s)", rec.Code, rec.Body.String())
	}
	var got struct {
		Settings config.PreviewProviderConfig `json:"settings"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Settings.Provider != config.PreviewProviderPlex || got.Settings.Token != "" {
		t.Fatalf("unexpected default settings: %+v", got.Settings)
	}

	// Demo mode blocks external provider connection test.
	body, _ := json.Marshal(map[string]any{
		"provider":   "mpg",
		"url":        "http://127.0.0.1:9",
		"token":      "super-secret-mpg-key",
		"ssl_verify": true,
		"server_id":  "flix",
		"media_root": t.TempDir(),
	})
	req = httptest.NewRequest(http.MethodPost, "/api/servers/"+sid+"/preview-provider/test", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Requested-With", "sweeparr")
	req.Header.Set("Authorization", "Bearer "+rawKey)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":false`) || strings.Contains(rec.Body.String(), "super-secret-mpg-key") {
		t.Fatalf("expected demo block with no token leak, got %d (%s)", rec.Code, rec.Body.String())
	}

	// Non-demo manager accepts fake MPG test and redacts token on persistence.
	nonDemoEnv := env
	nonDemoEnv.DemoMode = false
	mgr2, err := engine.NewManager(database, nonDemoEnv, func(db.ServerRecord, string) media.Adapter {
		return adapter
	})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr2.StopAll()
	mpgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/servers":
			_ = json.NewEncoder(w).Encode(map[string]any{"servers": []map[string]any{{"id": "flix", "name": "FLIX", "type": "plex"}}})
			return
		case "/api/jobs":
			_ = json.NewEncoder(w).Encode(map[string]any{"jobs": []any{}})
			return
		}
		http.NotFound(w, r)
	}))
	defer mpgSrv.Close()
	wk := mgr2.GetWorker(sid)
	cand := config.PreviewProviderConfig{
		Provider:          config.PreviewProviderMPG,
		URL:               mpgSrv.URL,
		Token:             "super-secret-mpg-key",
		SSLVerify:         true,
		ServerID:          "flix",
		MediaRoot:         t.TempDir(),
		ExcludedLibraries: []string{"HomeVideos"},
	}
	if _, err := wk.TestPreviewProvider(t.Context(), cand); err != nil {
		t.Fatalf("expected fake MPG test ok, got %v", err)
	}
	if err := wk.SetPreviewProviderSettings(cand); err != nil {
		t.Fatalf("expected SetPreviewProviderSettings ok, got %v", err)
	}
	redacted := wk.PreviewProviderSettings()
	if redacted.Token != "" || !redacted.HasToken || redacted.Provider != config.PreviewProviderMPG {
		t.Fatalf("expected redacted token with has_token=true, got %+v", redacted)
	}
	// Changing URL without re-entering token must be rejected.
	moved := cand
	moved.URL = "http://other-mpg.local:8080"
	moved.Token = ""
	if err := wk.SetPreviewProviderSettings(moved); err == nil {
		t.Fatal("expected URL-change secret guard to reject empty token")
	}
}
