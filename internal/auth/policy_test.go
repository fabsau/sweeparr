package auth

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/crypto"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fxamacker/cbor/v2"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/pquerna/otp/totp"
)

func policyService(t *testing.T) (*Service, *db.DB) {
	t.Helper()
	database, err := db.Open(filepath.Join(t.TempDir(), "auth.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	svc, err := NewService(database, config.EnvConfig{RPID: "localhost", RPDisplayName: "Test", RPOrigins: []string{"http://localhost"}, SessionTTL: 24 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	return svc, database
}

func testPasskey(t *testing.T, database *db.DB, u *db.User) func(any, bool) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	public, err := cbor.Marshal(map[int]any{1: 2, 3: -7, -1: 1, -2: key.X.FillBytes(make([]byte, 32)), -3: key.Y.FillBytes(make([]byte, 32))})
	if err != nil {
		t.Fatal(err)
	}
	id := []byte("credential-" + u.ID)
	credential, _ := json.Marshal(webauthn.Credential{ID: id, PublicKey: public, AttestationType: "none"})
	if err := database.AddPasskey(db.StoredPasskey{ID: string(id), UserID: u.ID, CredentialJSON: string(credential)}); err != nil {
		t.Fatal(err)
	}
	var count uint32
	return func(options any, verified bool) []byte {
		raw, _ := json.Marshal(options)
		var request struct {
			PublicKey struct {
				Challenge string `json:"challenge"`
			} `json:"publicKey"`
		}
		if err := json.Unmarshal(raw, &request); err != nil {
			t.Fatal(err)
		}
		client, _ := json.Marshal(map[string]any{"type": "webauthn.get", "challenge": request.PublicKey.Challenge, "origin": "http://localhost"})
		rp := sha256.Sum256([]byte("localhost"))
		data := append([]byte{}, rp[:]...)
		flags := byte(1)
		if verified {
			flags |= 4
		}
		data = append(data, flags)
		count++
		counter := make([]byte, 4)
		binary.BigEndian.PutUint32(counter, count)
		data = append(data, counter...)
		clientHash := sha256.Sum256(client)
		message := append(append([]byte{}, data...), clientHash[:]...)
		digest := sha256.Sum256(message)
		signature, err := ecdsa.SignASN1(rand.Reader, key, digest[:])
		if err != nil {
			t.Fatal(err)
		}
		enc := base64.RawURLEncoding.EncodeToString
		response, _ := json.Marshal(map[string]any{"id": enc(id), "rawId": enc(id), "type": "public-key", "response": map[string]any{"clientDataJSON": enc(client), "authenticatorData": enc(data), "signature": enc(signature), "userHandle": enc([]byte(u.ID))}})
		return response
	}
}

func loginRequest(token string, body []byte) *http.Request {
	request := httptest.NewRequest("POST", "http://localhost/api/auth/passkey/login/finish", bytes.NewReader(body))
	if token != "" {
		request.AddCookie(&http.Cookie{Name: SessionCookieName, Value: token})
	}
	return request
}

func TestDirectPasskeyAndRequiredFactors(t *testing.T) {
	svc, database := policyService(t)
	user, _, err := svc.SetupAdmin("owner", "correct horse battery staple", "")
	if err != nil {
		t.Fatal(err)
	}
	sign := testPasskey(t, database, user)
	// Username-less and named sign-in both default to direct passkey access even
	// when the account retains a password. Touch alone is never sufficient.
	for _, username := range []string{"", "owner"} {
		options, id, err := svc.BeginPasskeyLogin(username)
		if err != nil {
			t.Fatal(err)
		}
		body := sign(options, false)
		if _, _, err := svc.FinishPasskeyLogin(id, loginRequest("", body)); err == nil {
			t.Fatal("accepted passkey without user verification")
		}
		options, id, err = svc.BeginPasskeyLogin(username)
		if err != nil {
			t.Fatal(err)
		}
		body = sign(options, true)
		logged, token, err := svc.FinishPasskeyLogin(id, loginRequest("", body))
		if err != nil {
			t.Fatal(err)
		}
		if logged.ID != user.ID {
			t.Fatal("wrong user")
		}
		_, _, _, _, pending, _ := svc.Authenticate(loginRequest(token, nil))
		if pending {
			t.Fatal("unexpected second factor")
		}
		if _, _, err := svc.FinishPasskeyLogin(id, loginRequest("", body)); err == nil {
			t.Fatal("reused challenge")
		}
	}
	secret, _, err := svc.BeginTOTPEnroll(user)
	if err != nil {
		t.Fatal(err)
	}
	code, _ := totp.GenerateCode(secret, time.Now())
	if _, err := svc.ConfirmTOTPEnroll(user, "Phone", code); err != nil {
		t.Fatal(err)
	}
	svc.policy.RequireMFA = true
	svc.policy.RequirePasskey = true
	_, passwordToken, pending, err := svc.LoginPassword("owner", "correct horse battery staple")
	if err != nil || !pending {
		t.Fatalf("password MFA: %v %v", pending, err)
	}
	if svc.CanVerifyLoginTOTP(loginRequest(passwordToken, nil)) {
		t.Fatal("TOTP bypasses required passkey")
	}
	if _, err := svc.VerifyLoginTOTP(loginRequest(passwordToken, nil), code); err == nil {
		t.Fatal("TOTP completed required-passkey flow")
	}
	options, id, err := svc.BeginLoginPasskeyMFA(loginRequest(passwordToken, nil))
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.FinishLoginPasskeyMFA(loginRequest(passwordToken, nil), id, sign(options, true)); err != nil {
		t.Fatal(err)
	}
	if svc.CanVerifyLoginPasskey(loginRequest(passwordToken, nil)) || !svc.CanVerifyLoginTOTP(loginRequest(passwordToken, nil)) {
		t.Fatal("wrong remaining factors")
	}
	if _, err := svc.VerifyLoginTOTP(loginRequest(passwordToken, nil), code); err != nil {
		t.Fatal(err)
	}
	// A replay of this time step cannot complete a different passkey session.
	options, id, err = svc.BeginPasskeyLogin("")
	if err != nil {
		t.Fatal(err)
	}
	_, token, err := svc.FinishPasskeyLogin(id, loginRequest("", sign(options, true)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.VerifyLoginTOTP(loginRequest(token, nil), code); err == nil {
		t.Fatal("TOTP code replayed")
	}
	svc.policy.AllowDirectPasskey = false
	if _, _, err := svc.BeginPasskeyLogin(""); err == nil {
		t.Fatal("discoverable flow ignored policy")
	}
	if _, _, err := svc.BeginPasskeyLogin("owner"); err == nil {
		t.Fatal("named flow ignored policy")
	}
}

func TestFactorPolicyMatrix(t *testing.T) {
	svc, _ := policyService(t)
	// Cover all global combinations, enrollment states and sign-in entry points.
	for mask := 0; mask < 512; mask++ {
		svc.policy = AuthenticationPolicy{PasswordLoginEnabled: mask&1 != 0, AllowDirectPasskey: mask&2 != 0, PasskeyRequireMFA: mask&4 != 0, RequireMFA: mask&8 != 0, RequirePasskey: mask&16 != 0, OIDCRequireMFA: mask&128 != 0, OIDCRequirePasskey: mask&256 != 0}
		enrolledPK, enrolledTOTP := mask&32 != 0, mask&64 != 0
		user := &db.User{PasswordHash: "hash", TOTPEnabled: enrolledTOTP}
		if enrolledPK {
			user.PasskeyCount = 1
		}
		effective := svc.EffectiveUser(user)
		requiredTOTP := svc.policy.RequireMFA || (svc.policy.PasskeyRequireMFA && enrolledPK)
		missing := (requiredTOTP && !enrolledTOTP) || (svc.policy.RequirePasskey && !enrolledPK)
		if effective.EnrollmentRequired != missing {
			t.Fatalf("mask %d enrollment=%v want %v", mask, effective.EnrollmentRequired, missing)
		}
		for _, method := range []string{"password", "passkey", "oidc"} {
			methodUser := svc.effectiveUser(user, method)
			stage := svc.loginStage(methodUser, method)
			wantPending := false
			switch method {
			case "password":
				wantPending = enrolledPK || enrolledTOTP
			case "passkey":
				wantPending = requiredTOTP && enrolledTOTP
			case "oidc":
				wantPending = ((svc.policy.RequirePasskey || svc.policy.OIDCRequirePasskey) && enrolledPK) || ((requiredTOTP || svc.policy.OIDCRequireMFA) && enrolledTOTP)
			}
			if (stage != "") != wantPending {
				t.Fatalf("mask %d %s stage %s", mask, method, stage)
			}
		}
		// Per-user constraints always strengthen global defaults.
		user.RequireMFA = true
		user.RequirePasskey = true
		effective = svc.EffectiveUser(user)
		if !effective.RequireMFA || !effective.RequirePasskey {
			t.Fatal("global policy relaxed user requirements")
		}
	}
}

func TestPolicyLockoutAndSessionRevocation(t *testing.T) {
	svc, database := policyService(t)
	user, token, err := svc.SetupAdmin("owner", "correct horse battery staple", "")
	if err != nil {
		t.Fatal(err)
	}
	_, otherToken, _, err := svc.LoginPassword("owner", "correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	request := loginRequest(token, nil)
	next := svc.AuthenticationPolicy()
	next.PasswordLoginEnabled = false
	if err := svc.UpdateAuthenticationPolicy(next, request); err == nil {
		t.Fatal("disabled only sign-in method")
	}
	stored, _ := database.GetUserByID(user.ID)
	hash := stored.PasswordHash
	sign := testPasskey(t, database, user)
	if err := svc.UpdateAuthenticationPolicy(next, request); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := svc.LoginPassword("owner", "correct horse battery staple"); err == nil {
		t.Fatal("password policy bypassed")
	}
	if found, _, _, _, _, _ := svc.Authenticate(loginRequest(otherToken, nil)); found != nil {
		t.Fatal("other session survived policy save")
	}
	if found, _, _, _, _, _ := svc.Authenticate(request); found != nil {
		t.Fatal("initiating session survived a policy change")
	}
	if err := database.DeletePasskey(user.ID, "credential-"+user.ID); err == nil {
		t.Fatal("deleted last allowed credential")
	}
	stored, _ = database.GetUserByID(user.ID)
	if stored.PasswordHash != hash {
		t.Fatal("global policy destroyed password")
	}

	options, id, err := svc.BeginPasskeyLogin("owner")
	if err != nil {
		t.Fatal(err)
	}
	current, token, err := svc.FinishPasskeyLogin(id, loginRequest("", sign(options, true)))
	if err != nil {
		t.Fatal(err)
	}
	request = loginRequest(token, nil)
	options, id, err = svc.BeginPasskeyStepUp(current)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Reauthenticate(current, "", "", id, sign(options, true), request); err != nil {
		t.Fatal(err)
	}
	next.PasswordLoginEnabled = true
	if err := svc.UpdateAuthenticationPolicy(next, request); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := svc.LoginPassword("owner", "correct horse battery staple"); err != nil {
		t.Fatal("restoring policy did not restore password")
	}
}

func TestExpiredEnrollmentAndReauthentication(t *testing.T) {
	svc, database := policyService(t)
	user, token, err := svc.SetupAdmin("owner", "correct horse battery staple", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.RequireRecentVerification(loginRequest(token, nil)); err != nil {
		t.Fatal(err)
	}
	if err := svc.RequireRecentVerification(loginRequest("not-a-session", nil)); err == nil {
		t.Fatal("reauthentication was not session-bound")
	}
	secret, _, err := svc.BeginTOTPEnroll(user)
	if err != nil {
		t.Fatal(err)
	}
	svc.pendingTOTP[user.ID] = TOTPEnrollment{Secret: secret, ExpiresAt: time.Now().Add(-time.Minute)}
	code, _ := totp.GenerateCode(secret, time.Now())
	if _, err := svc.ConfirmTOTPEnroll(user, "Phone", code); err == nil {
		t.Fatal("expired TOTP enrollment accepted")
	}
	_, hash, _ := crypto.RandomToken(32)
	if err := database.CreateSession(db.Session{ID: "expired-proof", UserID: user.ID, TokenHash: hash, ExpiresAt: time.Now().Add(time.Hour).Unix()}); err != nil {
		t.Fatal(err)
	}
	if svc.RequireRecentVerification(httptest.NewRequest("POST", "http://localhost", nil)) == nil {
		t.Fatal("missing proof accepted")
	}
}

func TestPasswordChangeNeedsFreshProofAndEndsSessions(t *testing.T) {
	svc, database := policyService(t)
	user, firstToken, err := svc.SetupAdmin("owner", "correct horse battery staple", "")
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, err = svc.LoginPassword("owner", "correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	token := staleSession(t, database, user.ID)
	request := loginRequest(token, nil)
	if err := svc.ChangePassword(user.ID, "a different secure passphrase", request); err == nil {
		t.Fatal("password changed without fresh verification")
	}
	if err := svc.Reauthenticate(user, "correct horse battery staple", "", "", nil, request); err != nil {
		t.Fatal(err)
	}
	if err := svc.ChangePassword(user.ID, "a different secure passphrase", request); err != nil {
		t.Fatal(err)
	}
	for _, old := range []string{firstToken, token} {
		if found, _, _, _, _, _ := svc.Authenticate(loginRequest(old, nil)); found != nil {
			t.Fatal("session survived password change")
		}
	}
	if _, _, _, err := svc.LoginPassword("owner", "correct horse battery staple"); err == nil {
		t.Fatal("old password accepted")
	}
	if _, _, _, err := svc.LoginPassword("owner", "a different secure passphrase"); err != nil {
		t.Fatal(err)
	}
}

func TestAdministrativeVerificationUsesAuthenticatedCredentialType(t *testing.T) {
	svc, database := policyService(t)
	if _, _, err := svc.SetupAdmin("owner", "correct horse battery staple", ""); err != nil {
		t.Fatal(err)
	}
	_, _, _, err := svc.LoginPassword("owner", "correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	stored, _ := database.GetUserByUsername("owner")
	token := staleSession(t, database, stored.ID)
	request := loginRequest(token, nil)
	request.URL.Path = "/api/users/example/password"
	request.Header.Set("Authorization", "Bearer ")
	called := false
	handler := svc.RequireSecurityVerification(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true }))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if called || response.Code != http.StatusForbidden {
		t.Fatal("an unused Authorization header bypassed browser identity verification")
	}
}

func TestProfileChangeRequiresPasswordTOTPAndPasskeyProof(t *testing.T) {
	svc, database := policyService(t)
	password := "correct horse battery staple"
	user, _, err := svc.SetupAdmin("owner", password, "")
	if err != nil {
		t.Fatal(err)
	}
	sign := testPasskey(t, database, user)
	secret, _, err := svc.BeginTOTPEnroll(user)
	if err != nil {
		t.Fatal(err)
	}
	code, _ := totp.GenerateCode(secret, time.Now())
	if _, err := svc.ConfirmTOTPEnroll(user, "Phone", code); err != nil {
		t.Fatal(err)
	}
	stored, err := database.GetUserByID(user.ID)
	if err != nil {
		t.Fatal(err)
	}
	current := svc.EffectiveUser(stored)
	_, _, err = svc.issueSession(user.ID, "passkey", "")
	if err != nil {
		t.Fatal(err)
	}
	token := staleSession(t, database, user.ID)
	request := loginRequest(token, nil)
	username, email := "renamed", "renamed@example.test"
	for _, proof := range []struct{ password, code string }{{"", code}, {password, ""}, {password, code}} {
		if err := svc.Reauthenticate(current, proof.password, proof.code, "", nil, request); err == nil {
			t.Fatal("incomplete credential proof accepted")
		}
		if _, err := svc.UpdateProfile(user.ID, &username, nil, &email, request); !errors.Is(err, ErrIdentityVerificationRequired) {
			t.Fatalf("profile changed without all factors: %v", err)
		}
	}
	options, id, err := svc.BeginPasskeyStepUp(current)
	if err != nil {
		t.Fatal(err)
	}
	freshCode, _ := totp.GenerateCode(secret, time.Now().Add(30*time.Second))
	if err := svc.Reauthenticate(current, password, freshCode, id, sign(options, true), request); err != nil {
		t.Fatal(err)
	}
	updated, err := svc.UpdateProfile(user.ID, &username, nil, &email, request)
	if err != nil {
		t.Fatal(err)
	}
	if updated.ID != user.ID || updated.Username != username || updated.Email != email {
		t.Fatal("verified profile update lost account identity")
	}
}

func staleSession(t *testing.T, database *db.DB, userID string) string {
	t.Helper()
	raw, hash, err := crypto.RandomToken(32)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.CreateSession(db.Session{ID: hash, UserID: userID, TokenHash: hash, LoginMethod: "password", CreatedAt: time.Now().Add(-10 * time.Minute).Unix(), ReauthAt: time.Now().Add(-6 * time.Minute).Unix(), ExpiresAt: time.Now().Add(time.Hour).Unix()}); err != nil {
		t.Fatal(err)
	}
	return raw
}
