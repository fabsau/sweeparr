package api_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"fmt"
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
	var tokenClaims map[string]any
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
		claims := map[string]any{"iss": providerURL, "aud": "client", "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(), "auth_time": time.Now().Unix(), "sub": "linked-subject", "nonce": nonce, "preferred_username": "provider-user", "name": "Provider Name", "email": "provider@example.test", "groups": []string{"admins"}}
		mu.Lock()
		for k, v := range tokenClaims {
			claims[k] = v
		}
		mu.Unlock()
		payload, _ := json.Marshal(claims)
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
	// Names and emails never identify a local account for authentication.
	// Use a real signed provider round trip for every attempted collision.
	providerSettings := map[string]any{"enabled": true, "issuer": provider.URL, "client_id": "client", "auto_create": true, "admin_groups": []string{"admins"}, "viewer_groups": []string{"viewers"}}
	expectStatus(t, putJSONRequest(t, client, "PUT", server.URL+"/api/admin/oidc", providerSettings), 200)
	for index, scenario := range []struct {
		name, username, email                string
		matching, verified, matched, created bool
	}{
		{"username collision", "OWNER", "other@example.test", false, true, false, false},
		{"email without matching", "separate-user", "owner@example.test", false, true, false, true},
		{"verified email match", "email-match", "OWNER@EXAMPLE.TEST", true, true, true, false},
		{"unverified email", "unverified", "owner@example.test", true, false, false, false},
		{"missing email", "no-email", "", true, true, false, false},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			providerSettings["email_matching"] = scenario.matching
			expectStatus(t, putJSONRequest(t, client, "PUT", server.URL+"/api/admin/oidc", providerSettings), 200)
			mu.Lock()
			tokenClaims = map[string]any{"sub": "subject-" + scenario.username, "preferred_username": scenario.username, "email": scenario.email, "email_verified": scenario.verified, "groups": []string{"viewers"}}
			mu.Unlock()
			anonymous := &http.Client{Jar: mustCookieJar(t), Transport: testIPTransport(fmt.Sprintf("192.0.2.%d", index+1))}
			result, err := anonymous.Get(server.URL + "/api/auth/oidc/login")
			if err != nil {
				t.Fatal(err)
			}
			defer result.Body.Close()
			if scenario.matched {
				if result.Request.URL.Path != "/account" || result.Request.URL.Query().Get("oidc_account_match") != "1" {
					t.Fatalf("missing matching-account guidance: %s", result.Request.URL)
				}
			} else if !scenario.created && result.Request.URL.Query().Get("auth_error") == "" {
				t.Fatalf("unsafe OIDC identity accepted: %s", result.Request.URL)
			}
			me, err := anonymous.Get(server.URL + "/api/auth/me")
			if err != nil {
				t.Fatal(err)
			}
			if scenario.created {
				expectStatus(t, me, 200)
				separate, _ := database.GetUserByUsername(scenario.username)
				if separate == nil || separate.ID == owner.ID || separate.Role != "viewer" {
					t.Fatal("email collision inherited existing identity or role")
				}
			} else {
				expectStatus(t, me, 401)
			}
			existing, _ := database.GetUserByID(owner.ID)
			if existing.OIDCSubject != "" || existing.Role != "admin" || existing.Email != "owner@example.test" || existing.PasswordHash != owner.PasswordHash {
				t.Fatal("provider claims changed the administrator")
			}
		})
	}
	mu.Lock()
	tokenClaims = nil
	mu.Unlock()
	providerSettings["email_matching"] = false
	expectStatus(t, putJSONRequest(t, client, "PUT", server.URL+"/api/admin/oidc", providerSettings), 200)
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
	if count != 2 {
		t.Fatal("linking created a duplicate account")
	}
	expectStatus(t, putJSONRequest(t, client, "PATCH", server.URL+"/api/auth/profile", map[string]string{"username": "renamed-owner", "email": "renamed@example.test"}), 200)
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
	if me.User.ID != owner.ID || me.User.Username != "renamed-owner" {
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
	expectStatus(t, postJSON(t, client, server.URL+"/api/auth/login", map[string]string{"username": "renamed-owner", "password": "correct horse battery staple"}, nil), 200)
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

func TestProfileUpdateRequiresProofAndPreservesAccountOwnership(t *testing.T) {
	server, client, database := newTestServer(t)
	password := "correct horse battery staple"
	expectStatus(t, postJSON(t, client, server.URL+"/api/auth/setup", map[string]string{"username": "owner", "password": password}, nil), 200)
	owner, _ := database.GetUserByUsername("owner")
	expectStatus(t, postJSON(t, client, server.URL+"/api/users", map[string]string{"username": "other", "password": "a different secure passphrase", "display_name": "Other User", "email": "other@example.test"}, nil), 201)
	other, _ := database.GetUserByUsername("other")
	expectStatus(t, postJSON(t, client, server.URL+"/api/auth/logout", map[string]any{}, nil), 200)
	expectStatus(t, postJSON(t, client, server.URL+"/api/auth/login", map[string]string{"username": "owner", "password": password}, nil), 200)
	ageVerification(t, client, server.URL, database, "owner")
	// Display name is harmless metadata. Sign-in identifiers require fresh proof.
	expectStatus(t, putJSONRequest(t, client, "PATCH", server.URL+"/api/auth/profile", map[string]string{"display_name": "Updated Owner"}), 200)
	for _, changes := range []map[string]string{{"username": "renamed"}, {"email": "owner+profile@example.test"}, {"display_name": "Bad Partial Update", "email": "owner+profile@example.test"}} {
		expectStatus(t, putJSONRequest(t, client, "PATCH", server.URL+"/api/auth/profile", changes), 403)
	}
	expectStatus(t, postJSON(t, client, server.URL+"/api/auth/reauth", map[string]string{"password": "wrong"}, nil), 403)
	expectStatus(t, postJSON(t, client, server.URL+"/api/auth/reauth", map[string]string{"password": password}, nil), 200)
	for _, changes := range []map[string]string{{"id": other.ID, "email": "hijacked@example.test"}, {"username": "OTHER", "email": "badpartial@example.test"}, {"username": "bad name"}, {"email": "invalid"}, {"display_name": "changed", "email": "bad\r\naddress"}} {
		expectStatus(t, putJSONRequest(t, client, "PATCH", server.URL+"/api/auth/profile", changes), 400)
	}
	updated, _ := database.GetUserByID(owner.ID)
	if updated.Username != "owner" || updated.DisplayName != "Updated Owner" || updated.Email != "" {
		t.Fatal("rejected profile update changed the account")
	}
	expectStatus(t, putJSONRequest(t, client, "PATCH", server.URL+"/api/auth/profile", map[string]string{"username": "renamed", "email": "owner+profile@example.test"}), 200)
	updated, _ = database.GetUserByID(owner.ID)
	if updated.Username != "renamed" || updated.DisplayName != "Updated Owner" || updated.Email != "owner+profile@example.test" || updated.Role != owner.Role || updated.PasswordHash != owner.PasswordHash {
		t.Fatal("profile changes lost account identity")
	}
	unchanged, _ := database.GetUserByID(other.ID)
	if unchanged.Email != "other@example.test" || unchanged.Username != "other" {
		t.Fatal("profile changes targeted another account")
	}
	expectStatus(t, postJSON(t, client, server.URL+"/api/auth/logout", map[string]any{}, nil), 200)
	expectStatus(t, postJSON(t, client, server.URL+"/api/auth/login", map[string]string{"username": "owner", "password": password}, nil), 401)
	expectStatus(t, postJSON(t, client, server.URL+"/api/auth/login", map[string]string{"username": "renamed", "password": password}, nil), 200)
}

func mustCookieJar(t *testing.T) http.CookieJar {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return jar
}

// Each security scenario has an independent client address so the production
// authentication rate limit remains active during these end-to-end flows.
type testIPTransport string

func (ip testIPTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	cloned := r.Clone(r.Context())
	cloned.Header = r.Header.Clone()
	cloned.Header.Set("X-Forwarded-For", string(ip))
	return http.DefaultTransport.RoundTrip(cloned)
}
