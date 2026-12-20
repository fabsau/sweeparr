package api_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fabsau/sweeparr/internal/api"
	"github.com/fabsau/sweeparr/internal/auth"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/demo"
	"github.com/fabsau/sweeparr/internal/engine"
	"github.com/fabsau/sweeparr/internal/media"
)

func TestDemoRolesEditableSettingsAndSimulatedIntegrations(t *testing.T) {
	env, err := demo.Config()
	if err != nil {
		t.Fatal(err)
	}
	var resets atomic.Int32
	env.DemoReset = func() { resets.Add(1) }
	env.DemoResetAt = time.Now().Add(demo.ResetInterval)
	database, err := db.Open(filepath.Join(t.TempDir(), "demo.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	adapter, err := demo.Seed(database, env)
	if err != nil {
		t.Fatal(err)
	}
	authSvc, err := auth.NewService(database, env)
	if err != nil {
		t.Fatal(err)
	}
	manager, err := engine.NewManager(database, env, func(db.ServerRecord, string) media.Adapter { return adapter })
	if err != nil {
		t.Fatal(err)
	}
	manager.StartAll()
	defer manager.StopAll()
	server := httptest.NewServer(api.NewRouter(database, authSvc, manager, nil))
	defer server.Close()
	request := func(client *http.Client, method, path string, body any, want int) []byte {
		t.Helper()
		data, _ := json.Marshal(body)
		req, _ := http.NewRequest(method, server.URL+path, bytes.NewReader(data))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Requested-With", "sweeparr")
		response, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		content, _ := io.ReadAll(response.Body)
		if response.StatusCode != want {
			t.Fatalf("%s %s: %d %s", method, path, response.StatusCode, content)
		}
		return content
	}
	public := &http.Client{}
	var status struct {
		Credentials struct {
			Accounts []demo.Credential `json:"accounts"`
		} `json:"demo_credentials"`
	}
	if err = json.Unmarshal(request(public, "GET", "/api/auth/status", nil, 200), &status); err != nil {
		t.Fatal(err)
	}
	if len(status.Credentials.Accounts) != 3 {
		t.Fatal("missing demo roles")
	}
	passwords := map[string]bool{}
	clients := map[string]*http.Client{}
	accounts := map[string]demo.Credential{}
	for _, account := range status.Credentials.Accounts {
		if len(account.Password) < 30 || passwords[account.Password] || auth.ValidatePasswordStrength(account.Password, account.Username) != nil {
			t.Fatal("demo password lacks strength or uniqueness")
		}
		passwords[account.Password] = true
		jar, _ := cookiejar.New(nil)
		client := &http.Client{Jar: jar}
		clients[account.Role] = client
		accounts[account.Role] = account
		var login struct {
			User db.User `json:"user"`
		}
		json.Unmarshal(request(client, "POST", "/api/auth/login", map[string]any{"username": account.Username, "password": account.Password}, 200), &login)
		if login.User.Role != account.Role {
			t.Fatal("demo role elevation", login.User.Role, account.Role)
		}
	}
	request(clients["viewer"], "GET", "/api/users", nil, 403)
	request(clients["operator"], "GET", "/api/users", nil, 403)
	request(clients["viewer"], "POST", "/api/servers/demo/control/pause", map[string]any{}, 403)
	request(clients["operator"], "POST", "/api/servers/demo/control/pause", map[string]any{}, 200)
	admin := clients["admin"]
	request(clients["viewer"], "GET", "/api/servers/demo/uploads/accounts", nil, 403)
	request(clients["operator"], "GET", "/api/servers/demo/uploads/accounts", nil, 403)
	request(clients["operator"], "POST", "/api/servers/demo/uploads/accounts/reset", map[string]any{"pool": "invalid", "remote": "archive"}, 403)
	var pools struct {
		Pools []engine.AccountPoolStatus `json:"pools"`
	}
	if err := json.Unmarshal(request(admin, "GET", "/api/servers/demo/uploads/accounts", nil, 200), &pools); err != nil || len(pools.Pools) == 0 {
		t.Fatal(pools, err)
	}
	request(admin, "POST", "/api/servers/demo/uploads/accounts/reset", map[string]any{"pool": pools.Pools[0].ID, "remote": "not-configured"}, 400)
	request(admin, "POST", "/api/servers/demo/uploads/accounts/reset", map[string]any{"pool": pools.Pools[0].ID, "remote": "archive-account-2"}, 200)
	if err := json.Unmarshal(request(admin, "GET", "/api/servers/demo/uploads/accounts", nil, 200), &pools); err != nil {
		t.Fatal(err)
	}
	for _, account := range pools.Pools[0].Accounts {
		if account.Remote == "archive-account-2" && account.BlockedUntil != 0 {
			t.Fatal("demo cooldown reset did not persist")
		}
	}
	request(admin, "POST", "/api/auth/reauth", map[string]any{"password": accounts["admin"].Password}, 200)
	var calls atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); w.WriteHeader(500) }))
	defer remote.Close()
	request(admin, "POST", "/api/admin/oidc/test", map[string]any{"issuer": remote.URL}, 200)
	request(admin, "PUT", "/api/admin/oidc", map[string]any{"enabled": true, "issuer": remote.URL, "client_id": "simulated", "client_secret": "demo-only-secret", "redirect_url": "https://demo.example.test/api/auth/oidc/callback", "auto_create": true}, 200)
	request(admin, "POST", "/api/servers/connection/test", map[string]any{"name": "Simulated Plex", "url": "https://plex.example.invalid", "token": "demo-only-token", "ssl_verify": true}, 200)
	request(admin, "POST", "/api/servers", map[string]any{"name": "Added demo", "kind": "plex", "url": "https://plex.example.invalid", "token": "demo-only-token", "ssl_verify": true}, 201)
	pathResult := request(admin, "POST", "/api/servers/demo/maintenance/check-path", map[string]any{"path": "/etc/shadow"}, 200)
	var path map[string]any
	json.Unmarshal(pathResult, &path)
	if path["simulated"] != true {
		t.Fatal("path check was not simulated")
	}
	settings := demo.TransferSettings()
	settings.Mappings[0].Source = "/arbitrary/demo/path"
	policy := engine.TransferTuning{Mappings: settings.Mappings, Maintenance: settings.Maintenance, MinAgeSeconds: 0, MaxAttempts: 4, QuotaCooldownMinutes: 10}
	request(admin, "PUT", "/api/servers/demo/uploads/settings", policy, 200)
	request(admin, "POST", "/api/servers/demo/uploads/maintenance/archive-replica", map[string]any{}, 202)
	request(admin, "POST", "/api/servers/demo/uploads/backlog", map[string]any{}, 202)
	if calls.Load() != 0 {
		t.Fatal("demo contacted an external integration", calls.Load())
	}

	var sessions struct {
		Sessions []db.SessionDetails `json:"sessions"`
	}
	json.Unmarshal(request(admin, "GET", "/api/users/demo-operator/sessions", nil, 200), &sessions)
	if len(sessions.Sessions) != 1 || sessions.Sessions[0].IPAddress != "198.51.100.15" {
		t.Fatal("demo sessions not masked")
	}
	request(admin, "DELETE", "/api/users/demo-operator/sessions/"+sessions.Sessions[0].ID, nil, 200)
	request(clients["operator"], "GET", "/api/auth/me", nil, 401)
	request(admin, "PATCH", "/api/auth/profile", map[string]any{"username": "renamed-owner", "display_name": "Updated demo", "email": "owner@example.test"}, 200)
	changed := "Changed-Credential!2345678"
	request(admin, "POST", "/api/auth/password", map[string]any{"new_password": changed}, 200)
	current := demo.Credentials(database)
	if current[0].Username != "renamed-owner" || current[0].Password != "" {
		t.Fatal("demo credential cards exposed an entered password or lost the renamed account")
	}

	jar, _ := cookiejar.New(nil)
	changedClient := &http.Client{Jar: jar}
	request(changedClient, "POST", "/api/auth/login", map[string]any{"username": "renamed-owner", "password": changed}, 200)
	request(changedClient, "POST", "/api/auth/reauth", map[string]any{"password": changed}, 200)
	request(changedClient, "PATCH", "/api/admin/authentication-policy", map[string]any{"allow_direct_passkey": false}, 200)
	if authSvc.AuthenticationPolicy().AllowDirectPasskey {
		t.Fatal("demo authentication policy changes were blocked")
	}
	request(public, "POST", "/api/demo/reset", map[string]any{}, 200)
	if resets.Load() != 1 {
		t.Fatal("manual reset not requested")
	}
	response, err := http.Post(server.URL+"/api/demo/reset", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 403 || resets.Load() != 1 {
		t.Fatal("reset accepted cross-site compatible request")
	}
}

func TestProductionHasNoDemoResetOrCredentialPublication(t *testing.T) {
	server, client, _ := newTestServer(t)
	response, err := client.Get(server.URL + "/api/auth/status")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var status map[string]any
	json.NewDecoder(response.Body).Decode(&status)
	if status["demo_credentials"] != nil {
		t.Fatal("production exposed demo credentials")
	}
	reset := postJSON(t, client, server.URL+"/api/demo/reset", map[string]any{}, nil)
	reset.Body.Close()
	if reset.StatusCode != 404 {
		t.Fatal("production registered demo reset")
	}
}
