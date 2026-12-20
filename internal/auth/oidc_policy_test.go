package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"github.com/pquerna/otp/totp"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	jose "github.com/go-jose/go-jose/v4"
	"golang.org/x/oauth2"
)

func TestOIDCRequiredFactorsAndFreshProviderVerification(t *testing.T) {
	svc, database := policyService(t)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: key}, (&jose.SignerOptions{}).WithType("JWT"))
	if err != nil {
		t.Fatal(err)
	}
	// The test provider uses signed ID tokens and normal OAuth token exchange.
	claimsForCode := make(chan map[string]any, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, Algorithm: "ES256", Use: "sig"}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		claims := <-claimsForCode
		payload, _ := json.Marshal(claims)
		signed, err := signer.Sign(payload)
		if err != nil {
			t.Error(err)
			http.Error(w, "sign", 500)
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
	svc.oidcVer = oidc.NewVerifier(provider.URL, oidc.NewRemoteKeySet(context.Background(), provider.URL+"/jwks"), &oidc.Config{ClientID: "client", SupportedSigningAlgs: []string{"ES256"}})
	svc.oauthCfg = &oauth2.Config{ClientID: "client", ClientSecret: "secret", RedirectURL: "http://localhost/api/auth/oidc/callback", Endpoint: oauth2.Endpoint{AuthURL: provider.URL + "/authorize", TokenURL: provider.URL + "/token"}}
	svc.oidcSettings = config.EnvConfig{OIDCIssuer: provider.URL, OIDCClientID: "client"}
	user := &db.User{ID: "sso", Username: "sso", Role: "viewer", OIDCIssuer: provider.URL, OIDCSubject: "subject"}
	if err := database.CreateUser(*user); err != nil {
		t.Fatal(err)
	}
	callback := func(target string, subject string, authTime int64) (*db.User, string, bool, error) {
		parsed, _ := url.Parse(target)
		claimsForCode <- map[string]any{"iss": provider.URL, "aud": "client", "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(), "sub": subject, "nonce": parsed.Query().Get("nonce"), "auth_time": authTime}
		user, token, linked, _, err := svc.HandleOIDCCallback(context.Background(), parsed.Query().Get("state"), "code")
		return user, token, linked, err
	}
	target, err := svc.BeginOIDCLogin(false)
	if err != nil {
		t.Fatal(err)
	}
	_, sessionToken, _, err := callback(target, "subject", time.Now().Unix())
	if err != nil {
		t.Fatal(err)
	}
	request := loginRequest(sessionToken, nil)
	if svc.RequireRecentVerification(request) == nil {
		t.Fatal("ordinary SSO login authorized credential changes")
	}
	target, err = svc.BeginOIDCReauthentication(user, request)
	if err != nil {
		t.Fatal(err)
	}
	parsed, _ := url.Parse(target)
	if parsed.Query().Get("prompt") != "login" || parsed.Query().Get("max_age") != "0" {
		t.Fatal("SSO reauthentication was not requested")
	}
	// The Strict session cookie is absent on cross-site callbacks. The route's
	// matching Lax state cookie supplies browser binding; the stored session lives.
	if reauth, err := svc.ValidateOIDCBrowser(parsed.Query().Get("state"), loginRequest("", nil)); err != nil || reauth != "reauth" {
		t.Fatalf("cross-site callback failed: %v", err)
	}
	if _, _, _, err := callback(target, "different-subject", time.Now().Unix()); err == nil {
		t.Fatal("verified another SSO account")
	}
	target, err = svc.BeginOIDCReauthentication(user, request)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := callback(target, "subject", 0); err == nil {
		t.Fatal("accepted missing provider auth_time")
	}
	target, err = svc.BeginOIDCReauthentication(user, request)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := callback(target, "subject", time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	if err := svc.RequireRecentVerification(request); err != nil {
		t.Fatal("SSO proof did not authorize enrollment", err)
	}
	sign := testPasskey(t, database, user)
	svc.policy.OIDCRequirePasskey = true
	svc.policy.OIDCRequireMFA = true
	// Missing TOTP goes to restricted enrollment after the existing passkey is
	// verified. OIDC must never turn required local factors into a full session.
	target, err = svc.BeginOIDCLogin(false)
	if err != nil {
		t.Fatal(err)
	}
	returned, token, _, err := callback(target, "subject", time.Now().Unix())
	if err != nil {
		t.Fatal(err)
	}
	if !returned.EnrollmentRequired {
		t.Fatal("missing required TOTP enrollment not reported")
	}
	if !svc.CanVerifyLoginPasskey(loginRequest(token, nil)) {
		t.Fatal("SSO did not require the enrolled passkey")
	}
	if svc.CanVerifyLoginTOTP(loginRequest(token, nil)) {
		t.Fatal("offered unenrolled TOTP")
	}
	options, id, err := svc.BeginLoginPasskeyMFA(loginRequest(token, nil))
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.FinishLoginPasskeyMFA(loginRequest(token, nil), id, sign(options, true)); err != nil {
		t.Fatal(err)
	}
	found, _, _, _, pending, _ := svc.Authenticate(loginRequest(token, nil))
	if pending || found == nil || !found.EnrollmentRequired {
		t.Fatal("SSO factor verification bypassed enrollment")
	}
	secret, _, err := svc.BeginTOTPEnroll(user)
	if err != nil {
		t.Fatal(err)
	}
	code, _ := totp.GenerateCode(secret, time.Now())
	if _, err := svc.ConfirmTOTPEnroll(user, "Phone", code); err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []struct{ passkey, totp bool }{{false, false}, {false, true}, {true, false}, {true, true}} {
		svc.policy.OIDCRequirePasskey = scenario.passkey
		svc.policy.OIDCRequireMFA = scenario.totp
		target, err = svc.BeginOIDCLogin(false)
		if err != nil {
			t.Fatal(err)
		}
		_, token, _, err = callback(target, "subject", time.Now().Unix())
		if err != nil {
			t.Fatal(err)
		}
		request := loginRequest(token, nil)
		_, _, _, _, pending, _ := svc.Authenticate(request)
		if pending != (scenario.passkey || scenario.totp) {
			t.Fatalf("SSO options %+v pending %v", scenario, pending)
		}
		if svc.CanVerifyLoginPasskey(request) != scenario.passkey {
			t.Fatalf("SSO passkey option ignored: %+v", scenario)
		}
		if svc.CanVerifyLoginTOTP(request) != (scenario.totp && !scenario.passkey) {
			t.Fatalf("SSO TOTP option ignored or passkey bypassed: %+v", scenario)
		}
		if scenario.passkey {
			options, id, err := svc.BeginLoginPasskeyMFA(request)
			if err != nil {
				t.Fatal(err)
			}
			if err := svc.FinishLoginPasskeyMFA(request, id, sign(options, true)); err != nil {
				t.Fatal(err)
			}
			if svc.CanVerifyLoginTOTP(request) != scenario.totp {
				t.Fatalf("wrong factor after SSO passkey: %+v", scenario)
			}
		}
		if scenario.passkey && scenario.totp {
			if _, err := svc.VerifyLoginTOTP(request, code); err != nil {
				t.Fatal(err)
			}
			found, _, _, _, pending, _ := svc.Authenticate(request)
			if found == nil || pending || found.EnrollmentRequired {
				t.Fatal("SSO with both verifications did not complete")
			}
		}
	}

}
