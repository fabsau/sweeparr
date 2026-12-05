package api_test

import (
	"bytes"
	"encoding/json"
	"github.com/fabsau/sweeparr/internal/crypto"
	"github.com/fabsau/sweeparr/internal/db"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"testing"
	"time"

	"github.com/pquerna/otp/totp"
)

func policyRequest(t *testing.T, client *http.Client, target string, policy map[string]bool) *http.Response {
	t.Helper()
	body, _ := json.Marshal(policy)
	request, _ := http.NewRequest("PATCH", target, bytes.NewReader(body))
	request.Header.Set("X-Requested-With", "sweeparr")
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func expectStatus(t *testing.T, response *http.Response, status int) {
	t.Helper()
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	if response.StatusCode != status {
		t.Fatalf("status %d, want %d: %s", response.StatusCode, status, body)
	}
}

func TestGlobalPolicyEnrollmentGateAndCredentialProtection(t *testing.T) {
	server, client, _ := newTestServer(t)
	expectStatus(t, postJSON(t, client, server.URL+"/api/auth/setup", map[string]string{"username": "owner", "password": "correct horse battery staple"}, nil), 200)
	policy := map[string]bool{"password_login_enabled": true, "allow_direct_passkey": true, "require_mfa": true}
	expectStatus(t, policyRequest(t, client, server.URL+"/api/admin/authentication-policy", policy), 200)
	expectStatus(t, postJSON(t, client, server.URL+"/api/auth/login", map[string]string{"username": "owner", "password": "correct horse battery staple"}, nil), 200)
	expectStatus(t, postJSON(t, client, server.URL+"/api/auth/reauth", map[string]string{"password": "correct horse battery staple"}, nil), 200)
	status, err := client.Get(server.URL + "/api/auth/status")
	if err != nil {
		t.Fatal(err)
	}
	var state struct {
		Authenticated bool `json:"authenticated"`
		User          struct {
			Enrollment bool `json:"enrollment_required"`
		} `json:"user"`
	}
	json.NewDecoder(status.Body).Decode(&state)
	status.Body.Close()
	if !state.Authenticated || !state.User.Enrollment {
		t.Fatal("missing required enrollment was not reported")
	}
	for _, path := range []string{"/api/servers", "/api/users", "/api/api-keys"} {
		response, err := client.Get(server.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		expectStatus(t, response, 403)
	}
	expectStatus(t, postJSON(t, client, server.URL+"/api/api-keys", map[string]any{"name": "bypass", "scopes": []string{"admin"}}, nil), 403)
	enrollment := postJSON(t, client, server.URL+"/api/auth/mfa/enroll", map[string]any{}, nil)
	var factors struct {
		Secret string `json:"secret"`
	}
	json.NewDecoder(enrollment.Body).Decode(&factors)
	enrollment.Body.Close()
	if factors.Secret == "" {
		t.Fatal("required factor cannot be enrolled")
	}
	code, _ := totp.GenerateCode(factors.Secret, time.Now())
	expectStatus(t, postJSON(t, client, server.URL+"/api/auth/mfa/confirm", map[string]string{"code": code}, nil), 200)
	response, err := client.Get(server.URL + "/api/servers")
	if err != nil {
		t.Fatal(err)
	}
	expectStatus(t, response, 200)
	expectStatus(t, postJSON(t, client, server.URL+"/api/auth/logout", map[string]any{}, nil), 200)
	expectStatus(t, postJSON(t, client, server.URL+"/api/auth/login", map[string]string{"username": "owner", "password": "correct horse battery staple"}, nil), 200)
	expectStatus(t, postJSON(t, client, server.URL+"/api/auth/reauth", map[string]string{"password": "correct horse battery staple"}, nil), 401)
	expectStatus(t, postJSON(t, client, server.URL+"/api/auth/mfa/verify", map[string]string{"code": code}, nil), 200)
	expectStatus(t, policyRequest(t, client, server.URL+"/api/admin/authentication-policy", policy), 200)
}

func TestCredentialEnrollmentNeedsFreshProofAndPolicyNeedsAdminSession(t *testing.T) {
	server, client, database := newTestServer(t)
	expectStatus(t, postJSON(t, client, server.URL+"/api/auth/setup", map[string]string{"username": "owner", "password": "correct horse battery staple"}, nil), 200)
	expectStatus(t, postJSON(t, client, server.URL+"/api/users", map[string]string{"username": "viewer", "password": "a different secure passphrase", "role": "viewer"}, nil), 201)
	expectStatus(t, postJSON(t, client, server.URL+"/api/auth/logout", map[string]any{}, nil), 200)
	expectStatus(t, postJSON(t, client, server.URL+"/api/auth/login", map[string]string{"username": "owner", "password": "correct horse battery staple"}, nil), 200)
	for _, path := range []string{"/api/auth/mfa/enroll", "/api/auth/passkey/register/begin"} {
		expectStatus(t, postJSON(t, client, server.URL+path, map[string]any{}, nil), 200)
	}
	ageVerification(t, client, server.URL, database, "owner")
	expectStatus(t, postJSON(t, client, server.URL+"/api/auth/mfa/enroll", map[string]any{}, nil), 403)
	expectStatus(t, postJSON(t, client, server.URL+"/api/auth/reauth", map[string]string{"password": "incorrect"}, nil), 403)
	expectStatus(t, postJSON(t, client, server.URL+"/api/auth/reauth", map[string]string{"password": "correct horse battery staple"}, nil), 200)
	expectStatus(t, postJSON(t, client, server.URL+"/api/auth/passkey/register/begin", map[string]string{"label": "Key"}, nil), 200)
	// Every account must retain an allowed primary method; a pending registration
	// is not a usable passkey and must not let an administrator disable passwords.
	policy := map[string]bool{"password_login_enabled": false, "allow_direct_passkey": true}
	expectStatus(t, policyRequest(t, client, server.URL+"/api/admin/authentication-policy", policy), 400)
	jar, _ := cookiejar.New(nil)
	viewer := &http.Client{Jar: jar}
	expectStatus(t, postJSON(t, viewer, server.URL+"/api/auth/login", map[string]string{"username": "viewer", "password": "a different secure passphrase"}, nil), 200)
	response, err := viewer.Get(server.URL + "/api/admin/authentication-policy")
	if err != nil {
		t.Fatal(err)
	}
	expectStatus(t, response, 403)
	expectStatus(t, policyRequest(t, viewer, server.URL+"/api/admin/authentication-policy", policy), 403)
	// An SSO callback cannot be supplied from a different browser.
	response, err = client.Get(server.URL + "/api/auth/oidc/callback?state=attacker&code=attacker")
	if err != nil {
		t.Fatal(err)
	}
	expectStatus(t, response, 401)
	request, _ := http.NewRequest("POST", server.URL+"/api/auth/logout", bytes.NewReader([]byte("{}")))
	response, err = client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	expectStatus(t, response, 403)
}

func TestPolicySectionsPatchOnlyTheirOwnSettings(t *testing.T) {
	server, client, _ := newTestServer(t)
	password := "correct horse battery staple"
	expectStatus(t, postJSON(t, client, server.URL+"/api/auth/setup", map[string]string{"username": "owner", "password": password}, nil), 200)
	expectStatus(t, policyRequest(t, client, server.URL+"/api/admin/authentication-policy", map[string]bool{"typo": true}), 400)
	expectStatus(t, policyRequest(t, client, server.URL+"/api/admin/authentication-policy", map[string]bool{}), 400)
	expectStatus(t, policyRequest(t, client, server.URL+"/api/admin/authentication-policy", map[string]bool{"passkey_require_mfa": true}), 200)
	expectStatus(t, postJSON(t, client, server.URL+"/api/auth/login", map[string]string{"username": "owner", "password": password}, nil), 200)
	expectStatus(t, postJSON(t, client, server.URL+"/api/auth/reauth", map[string]string{"password": password}, nil), 200)
	expectStatus(t, policyRequest(t, client, server.URL+"/api/admin/authentication-policy", map[string]bool{"oidc_require_mfa": true}), 200)
	expectStatus(t, postJSON(t, client, server.URL+"/api/auth/login", map[string]string{"username": "owner", "password": password}, nil), 200)
	response, err := client.Get(server.URL + "/api/admin/authentication-policy")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var policy map[string]bool
	if err := json.NewDecoder(response.Body).Decode(&policy); err != nil {
		t.Fatal(err)
	}
	if !policy["passkey_require_mfa"] || !policy["oidc_require_mfa"] || !policy["allow_direct_passkey"] || !policy["password_login_enabled"] {
		t.Fatalf("scoped save lost other settings: %+v", policy)
	}
}

func ageVerification(t *testing.T, client *http.Client, base string, database *db.DB, username string) {
	t.Helper()
	u, err := database.GetUserByUsername(username)
	if err != nil || u == nil {
		t.Fatal(err)
	}
	raw, hash, err := crypto.RandomToken(32)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.CreateSession(db.Session{ID: hash, UserID: u.ID, TokenHash: hash, LoginMethod: "password", CreatedAt: time.Now().Add(-10 * time.Minute).Unix(), ReauthAt: time.Now().Add(-6 * time.Minute).Unix(), ExpiresAt: time.Now().Add(time.Hour).Unix()}); err != nil {
		t.Fatal(err)
	}
	target, _ := url.Parse(base)
	client.Jar.SetCookies(target, []*http.Cookie{{Name: "sweeparr_session", Value: raw, Path: "/"}})
}
