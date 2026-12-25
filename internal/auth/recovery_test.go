package auth

import (
	"errors"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pquerna/otp/totp"
)

func TestRecoveryCodesSingleUseRotationAndRevocation(t *testing.T) {
	svc, database := policyService(t)
	user, token, err := svc.SetupAdmin("owner", "correct horse battery staple", "")
	if err != nil {
		t.Fatal(err)
	}
	request := loginRequest(token, nil)
	if _, err := svc.GenerateRecoveryCodes(user, request); err == nil {
		t.Fatal("generated codes without enrollment")
	}
	secret, _, err := svc.BeginTOTPEnroll(user)
	if err != nil {
		t.Fatal(err)
	}
	code, _ := totp.GenerateCode(secret, time.Now())
	if _, err := svc.ConfirmTOTPEnroll(user, "Phone", code); err != nil {
		t.Fatal(err)
	}
	codes, err := svc.GenerateRecoveryCodes(user, request)
	if err != nil || len(codes) != 10 {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, code := range codes {
		if len(code) != 35 || seen[code] {
			t.Fatal("invalid or duplicate code")
		}
		seen[code] = true
	}
	if _, err := svc.GenerateRecoveryCodes(user, loginRequest(staleSession(t, database, user.ID), nil)); !errors.Is(err, ErrIdentityVerificationRequired) {
		t.Fatal("stale proof generated codes", err)
	}
	replacement, err := svc.GenerateRecoveryCodes(user, request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.LoginRecovery(user.Username, "correct horse battery staple", codes[0], httptest.NewRequest("POST", "http://localhost", nil)); err == nil {
		t.Fatal("rotated code accepted")
	}
	_, _, err = svc.CreateAPIKey(user.ID, "test", []string{"read"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.LoginRecovery(user.Username, "", replacement[0], httptest.NewRequest("POST", "http://localhost", nil)); err == nil {
		t.Fatal("recovery code alone replaced primary authentication")
	}
	if _, err := svc.LoginRecovery(user.Username, "wrong", replacement[0], httptest.NewRequest("POST", "http://localhost", nil)); err == nil {
		t.Fatal("wrong primary password accepted")
	}
	var successes atomic.Int32
	var work sync.WaitGroup
	for range 8 {
		work.Go(func() {
			if _, err := svc.LoginRecovery(user.Username, "correct horse battery staple", strings.ToUpper(replacement[0]), httptest.NewRequest("POST", "http://localhost", nil)); err == nil {
				successes.Add(1)
			}
		})
	}
	work.Wait()
	if successes.Load() != 1 {
		t.Fatalf("recovery code consumed %d times", successes.Load())
	}
	if current, _, _, _, _, _ := svc.Authenticate(request); current != nil {
		t.Fatal("old session survived recovery")
	}
	keys, err := database.ListAPIKeys(user.ID)
	if err != nil || len(keys) != 0 {
		t.Fatal("API keys survived recovery", err)
	}
	remaining, _ := database.RecoveryCodeCount(user.ID)
	if remaining != 9 {
		t.Fatalf("remaining codes: %d", remaining)
	}
	stored, err := database.GetUserByID(user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.TOTPEnabled || !stored.RequireMFA || stored.MustChangePassword {
		t.Fatal("lost factor reset did not preserve password and require replacement")
	}
	_, newToken, pending, err := svc.LoginPassword(user.Username, "correct horse battery staple")
	if err != nil || pending {
		t.Fatal(err)
	}
	logged, _, _, _, _, _ := svc.Authenticate(loginRequest(newToken, nil))
	if logged == nil || !logged.EnrollmentRequired {
		t.Fatal("new password session bypassed recovery enrollment")
	}
}

func TestRecentLoginCoversEnrollmentAndPendingMFADoesNot(t *testing.T) {
	svc, _ := policyService(t)
	user, _, err := svc.SetupAdmin("owner", "correct horse battery staple", "")
	if err != nil {
		t.Fatal(err)
	}
	_, token, pending, err := svc.LoginPassword(user.Username, "correct horse battery staple")
	if err != nil || pending {
		t.Fatal(err)
	}
	if err := svc.RequireRecentVerification(loginRequest(token, nil)); err != nil {
		t.Fatal("fresh password login prompted again", err)
	}
	secret, _, _ := svc.BeginTOTPEnroll(user)
	code, _ := totp.GenerateCode(secret, time.Now())
	if _, err := svc.ConfirmTOTPEnroll(user, "Phone", code); err != nil {
		t.Fatal(err)
	}
	_, token, pending, err = svc.LoginPassword(user.Username, "correct horse battery staple")
	if err != nil || !pending {
		t.Fatal(err)
	}
	request := loginRequest(token, nil)
	if svc.RequireRecentVerification(request) == nil {
		t.Fatal("pending MFA authorized changes")
	}
	if _, err := svc.VerifyLoginTOTP(request, code); err != nil {
		t.Fatal(err)
	}
	if err := svc.RequireRecentVerification(request); err != nil {
		t.Fatal("completed MFA prompted again", err)
	}
}

func TestRecoveryReusesPendingPrimaryLogin(t *testing.T) {
	svc, _ := policyService(t)
	user, token, err := svc.SetupAdmin("owner", "correct horse battery staple", "")
	if err != nil {
		t.Fatal(err)
	}
	secret, _, err := svc.BeginTOTPEnroll(user)
	if err != nil {
		t.Fatal(err)
	}
	code, _ := totp.GenerateCode(secret, time.Now())
	if _, err := svc.ConfirmTOTPEnroll(user, "Phone", code); err != nil {
		t.Fatal(err)
	}
	codes, err := svc.GenerateRecoveryCodes(user, loginRequest(token, nil))
	if err != nil {
		t.Fatal(err)
	}
	_, token, pending, err := svc.LoginPassword(user.Username, "correct horse battery staple")
	if err != nil || !pending {
		t.Fatal("expected completed primary login awaiting MFA", err)
	}
	if _, err := svc.LoginRecovery(user.Username, "", codes[0], loginRequest(token, nil)); err != nil {
		t.Fatal("recovery repeated the primary password prompt", err)
	}
}
