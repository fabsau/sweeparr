package api_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
)

func TestExistingAccountOIDCLinkRoundTripAndOwnership(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: key}, (&jose.SignerOptions{}).WithType("JWT"))
	if err != nil {
		t.Fatal(err)
	}
	var providerURL string
	var mu sync.Mutex
	nonces := map[string]string{}
	var denyNext bool
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"issuer": providerURL, "authorization_endpoint": providerURL + "/authorize", "token_endpoint": providerURL + "/token", "jwks_uri": providerURL + "/jwks", "response_types_supported": []string{"code"}, "subject_types_supported": []string{"public"}, "id_token_signing_alg_values_supported": []string{"ES256"}})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, Algorithm: "ES256", Use: "sig"}}})
	})
	mux.HandleFunc("/authorize", func(w http.ResponseWriter, r *http.Request) {
		state := r.URL.Query().Get("state")
		mu.Lock()
		deny := denyNext
		denyNext = false
		if !deny {
			nonces[state] = r.URL.Query().Get("nonce")
		}
		mu.Unlock()
		target, err := url.Parse(r.URL.Query().Get("redirect_uri"))
		if err != nil {
			t.Error(err)
			return
		}
		query := target.Query()
		if deny {
			query.Set("error", "access_denied")
		} else {
			query.Set("code", state)
		}
		query.Set("state", state)
		target.RawQuery = query.Encode()
		http.Redirect(w, r, target.String(), http.StatusFound)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Error(err)
			return
		}
		mu.Lock()
		nonce, ok := nonces[r.Form.Get("code")]
		delete(nonces, r.Form.Get("code"))
		mu.Unlock()
		if !ok {
			http.Error(w, "invalid code", 400)
			return
		}
		payload, _ := json.Marshal(map[string]any{"iss": providerURL, "aud": "client", "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(), "auth_time": time.Now().Unix(), "sub": "linked-subject", "nonce": nonce, "preferred_username": "provider-user", "name": "Provider Name", "email": "provider@example.test", "groups": []string{"admins"}})
		signed, err := signer.Sign(payload)
		if err != nil {
			t.Error(err)
			return
		}
		token, err := signed.CompactSerialize()
		if err != nil {
			t.Error(err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"access_token": "test", "token_type": "Bearer", "id_token": token})
	})
	provider := httptest.NewServer(mux)
	defer provider.Close()
	providerURL = provider.URL
	server, client, database := newTestServer(t)
	expectStatus(t, postJSON(t, client, server.URL+"/api/auth/setup", map[string]string{"username": "owner", "password": "correct horse battery staple", "display_name": "Local Owner"}, nil), 200)
	owner, err := database.GetUserByUsername("owner")
	if err != nil {
		t.Fatal(err)
	}
	expectStatus(t, putJSONRequest(t, client, "PUT", server.URL+"/api/admin/oidc", map[string]any{"enabled": true, "issuer": provider.URL, "client_id": "client", "client_secret": "test-secret", "auto_create": true, "admin_groups": []string{"admins"}}), 200)
	expectStatus(t, putJSONRequest(t, client, "PATCH", server.URL+"/api/auth/profile", map[string]string{"email": "owner@example.test"}), 200)
	linked, err := client.Get(server.URL + "/api/auth/oidc/link")
	if err != nil {
		t.Fatal(err)
	}
	if linked.Request.URL.Query().Get("oidc_linked") != "1" {
		t.Fatalf("link round trip did not finish in Account: %s", linked.Request.URL)
	}
	linked.Body.Close()
	stored, err := database.GetUserByID(owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.OIDCSubject != "linked-subject" || stored.Email != "owner@example.test" || stored.DisplayName != "Local Owner" {
		t.Fatalf("linked wrong identity or overwrote profile: %+v", stored)
	}
	count, _ := database.CountUsers()
	if count != 1 {
		t.Fatal("linking created a duplicate account")
	}
	expectStatus(t, postJSON(t, client, server.URL+"/api/auth/logout", map[string]any{}, nil), 200)
	signedIn, err := client.Get(server.URL + "/api/auth/oidc/login")
	if err != nil {
		t.Fatal(err)
	}
	signedIn.Body.Close()
	response, err := client.Get(server.URL + "/api/auth/me")
	if err != nil {
		t.Fatal(err)
	}
	var me struct {
		User struct {
			ID       string `json:"id"`
			Username string `json:"username"`
		} `json:"user"`
	}
	json.NewDecoder(response.Body).Decode(&me)
	response.Body.Close()
	if me.User.ID != owner.ID || me.User.Username != "owner" {
		t.Fatalf("SSO did not sign into the existing local account: %+v", me)
	}
	// The same provider identity cannot be attached to a second account.
	expectStatus(t, postJSON(t, client, server.URL+"/api/auth/reauth", map[string]string{"password": "correct horse battery staple"}, nil), 200)
	expectStatus(t, postJSON(t, client, server.URL+"/api/users", map[string]string{"username": "second", "password": "a different secure passphrase", "role": "viewer"}, nil), 201)
	jar, _ := cookiejar.New(nil)
	other := &http.Client{Jar: jar}
	expectStatus(t, postJSON(t, other, server.URL+"/api/auth/login", map[string]string{"username": "second", "password": "a different secure passphrase"}, nil), 200)
	expectStatus(t, postJSON(t, other, server.URL+"/api/auth/reauth", map[string]string{"password": "a different secure passphrase"}, nil), 200)
	conflict, err := other.Get(server.URL + "/api/auth/oidc/link")
	if err != nil {
		t.Fatal(err)
	}
	if conflict.Request.URL.Query().Get("oidc_error") == "" {
		t.Fatal("SSO identity ownership conflict was not reported")
	}
	conflict.Body.Close()
	second, _ := database.GetUserByUsername("second")
	if second.OIDCSubject != "" {
		t.Fatal("SSO identity was stolen by another account")
	}
	mu.Lock()
	denyNext = true
	mu.Unlock()
	cancelled, err := other.Get(server.URL + "/api/auth/oidc/link")
	if err != nil {
		t.Fatal(err)
	}
	if cancelled.Request.URL.Path != "/account" || cancelled.Request.URL.Query().Get("oidc_error") == "" {
		t.Fatalf("cancelled linking did not return an Account error: %s", cancelled.Request.URL)
	}
	cancelled.Body.Close()
	second, _ = database.GetUserByUsername("second")
	if second.OIDCSubject != "" {
		t.Fatal("cancelled flow linked an identity")
	}
	anon := &http.Client{Jar: mustCookieJar(t)}
	mu.Lock()
	denyNext = true
	mu.Unlock()
	rejected, err := anon.Get(server.URL + "/api/auth/oidc/login")
	if err != nil {
		t.Fatal(err)
	}
	if rejected.Request.URL.Query().Get("auth_error") == "" {
		t.Fatal("failed SSO login did not report an error")
	}
	rejected.Body.Close()

	// Unlinking retains the local account and password, but revokes its sessions.
	expectStatus(t, putJSONRequest(t, client, "DELETE", server.URL+"/api/auth/oidc/link", map[string]any{}), 200)
	stored, _ = database.GetUserByID(owner.ID)
	if stored.OIDCSubject != "" || stored.PasswordHash == "" {
		t.Fatal("unlink did not preserve local account")
	}
	response, err = client.Get(server.URL + "/api/auth/me")
	if err != nil {
		t.Fatal(err)
	}
	expectStatus(t, response, 401)
	expectStatus(t, postJSON(t, client, server.URL+"/api/auth/login", map[string]string{"username": "owner", "password": "correct horse battery staple"}, nil), 200)
}

func putJSONRequest(t *testing.T, client *http.Client, method, target string, body any) *http.Response {
	t.Helper()
	encoded, _ := json.Marshal(body)
	request, _ := http.NewRequest(method, target, strings.NewReader(string(encoded)))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Requested-With", "sweeparr")
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func TestProfileUpdatePreservesUsernameAndOtherAccounts(t *testing.T) {
	server, client, database := newTestServer(t)
	expectStatus(t, postJSON(t, client, server.URL+"/api/auth/setup", map[string]string{"username": "owner", "password": "correct horse battery staple"}, nil), 200)
	owner, _ := database.GetUserByUsername("owner")
	expectStatus(t, postJSON(t, client, server.URL+"/api/users", map[string]string{"username": "other", "password": "a different secure passphrase", "display_name": "Other User", "email": "other@example.test"}, nil), 201)
	other, _ := database.GetUserByUsername("other")
	expectStatus(t, putJSONRequest(t, client, "PATCH", server.URL+"/api/auth/profile", map[string]string{"id": other.ID, "email": "hijacked@example.test"}), 400)
	unchanged, _ := database.GetUserByID(other.ID)
	if unchanged.Email != "other@example.test" || unchanged.DisplayName != "Other User" {
		t.Fatal("profile update targeted another account")
	}

	expectStatus(t, putJSONRequest(t, client, "PATCH", server.URL+"/api/auth/profile", map[string]string{"display_name": "Updated Owner", "email": "owner+profile@example.test"}), 200)
	updated, _ := database.GetUserByID(owner.ID)
	if updated.Username != "owner" || updated.DisplayName != "Updated Owner" || updated.Email != "owner+profile@example.test" {
		t.Fatalf("profile not updated: %+v", updated)
	}
	expectStatus(t, putJSONRequest(t, client, "PATCH", server.URL+"/api/auth/profile", map[string]string{"username": "changed", "email": "attacker@example.test"}), 400)
	expectStatus(t, putJSONRequest(t, client, "PATCH", server.URL+"/api/auth/profile", map[string]string{"email": "invalid"}), 400)
	expectStatus(t, putJSONRequest(t, client, "PATCH", server.URL+"/api/auth/profile", map[string]string{"display_name": "changed", "email": "bad\r\naddress"}), 400)
	updated, _ = database.GetUserByID(owner.ID)
	if updated.Username != "owner" || updated.DisplayName != "Updated Owner" || updated.Email != "owner+profile@example.test" {
		t.Fatal("invalid profile update changed the account")
	}
	expectStatus(t, putJSONRequest(t, client, "PATCH", server.URL+"/api/auth/profile", map[string]string{"email": ""}), 200)
	updated, _ = database.GetUserByID(owner.ID)
	if updated.DisplayName != "Updated Owner" || updated.Email != "" {
		t.Fatal("partial profile update lost another field")
	}
}

func mustCookieJar(t *testing.T) http.CookieJar {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return jar
}
