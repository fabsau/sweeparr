package auth

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/fabsau/sweeparr/internal/crypto"
	"github.com/fabsau/sweeparr/internal/db"
)

// AuthenticationPolicy is the instance-wide minimum. Per-user requirements can
// strengthen it, never relax it. Disabling passwords retains hashes for recovery.
type AuthenticationPolicy struct {
	PasswordLoginEnabled bool `json:"password_login_enabled"`
	AllowDirectPasskey   bool `json:"allow_direct_passkey"`
	PasskeyRequireMFA    bool `json:"passkey_require_mfa"`
	RequireMFA           bool `json:"require_mfa"`
	RequirePasskey       bool `json:"require_passkey"`
	OIDCRequireMFA       bool `json:"oidc_require_mfa"`
	OIDCRequirePasskey   bool `json:"oidc_require_passkey"`
}

var ErrIdentityVerificationRequired = errors.New("Verify your identity before changing security settings")

// Partial updates let the global and SSO forms save independently without
// replacing each other's settings from a stale browser snapshot.
func (s *Service) PatchAuthenticationPolicy(patch map[string]bool, r *http.Request) error {
	if len(patch) == 0 {
		return errors.New("Select an authentication setting to update")
	}
	s.oidcUpdateMu.Lock()
	defer s.oidcUpdateMu.Unlock()
	raw, _ := json.Marshal(s.AuthenticationPolicy())
	var values map[string]bool
	if err := json.Unmarshal(raw, &values); err != nil {
		return err
	}
	for key, value := range patch {
		if _, ok := values[key]; !ok {
			return fmt.Errorf("Unknown authentication setting: %s", key)
		}
		values[key] = value
	}
	raw, _ = json.Marshal(values)
	var policy AuthenticationPolicy
	if err := json.Unmarshal(raw, &policy); err != nil {
		return err
	}
	return s.updateAuthenticationPolicy(policy, r)
}

func (s *Service) initAuthenticationPolicy() error {
	raw, err := s.db.InitializeAuthenticationPolicy()
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(raw), &s.policy)
}

func (s *Service) AuthenticationPolicy() AuthenticationPolicy {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.policy
}

func (s *Service) EffectiveUser(u *db.User) *db.User { return s.effectiveUser(u, "") }

func (s *Service) effectiveUser(u *db.User, method string) *db.User {
	if u == nil {
		return nil
	}
	p := s.AuthenticationPolicy()
	effective := *u
	effective.PasswordConfigured = u.PasswordHash != ""
	effective.HasPassword = effective.PasswordConfigured && p.PasswordLoginEnabled
	effective.MustChangePassword = u.MustChangePassword && p.PasswordLoginEnabled && effective.PasswordConfigured
	effective.RequirePasskey = u.RequirePasskey || p.RequirePasskey || (method == "oidc" && p.OIDCRequirePasskey)
	effective.RequireMFA = u.RequireMFA || p.RequireMFA || (p.PasskeyRequireMFA && u.PasskeyCount > 0) || (method == "oidc" && p.OIDCRequireMFA)
	effective.OIDCLinked = u.OIDCSubject != ""
	oidc := s.GetOIDCSettings()
	effective.OIDCSignInAvailable = oidc.Configured && u.OIDCIssuer == oidc.Issuer && effective.OIDCLinked
	effective.PasswordSignInAllowed = effective.HasPassword
	effective.PasskeySignInAllowed = p.AllowDirectPasskey && u.PasskeyCount > 0
	effective.CanRemoveLastTOTP = !u.RequireMFA && !p.RequireMFA && !(p.PasskeyRequireMFA && u.PasskeyCount > 0) && !(effective.OIDCLinked && p.OIDCRequireMFA)
	effective.CanRemoveLastPasskey = !u.RequirePasskey && !p.RequirePasskey && !(effective.OIDCLinked && p.OIDCRequirePasskey) && (effective.HasPassword || effective.OIDCSignInAvailable)
	effective.EnrollmentRequired = (effective.RequireMFA && !u.TOTPEnabled) || (effective.RequirePasskey && u.PasskeyCount == 0)
	return &effective
}

func validateSignInAvailability(p AuthenticationPolicy, users []db.User, issuer string) error {
	for _, u := range users {
		password := p.PasswordLoginEnabled && u.PasswordHash != ""
		passkey := p.AllowDirectPasskey && u.PasskeyCount > 0
		oidc := issuer != "" && u.OIDCIssuer == issuer && u.OIDCSubject != ""
		if !password && !passkey && !oidc {
			return fmt.Errorf("%s would have no usable sign-in method; enroll a passkey or link the configured SSO provider first", u.Username)
		}
	}
	return nil
}

func (s *Service) UpdateAuthenticationPolicy(p AuthenticationPolicy, r *http.Request) error {
	s.oidcUpdateMu.Lock()
	defer s.oidcUpdateMu.Unlock()
	return s.updateAuthenticationPolicy(p, r)
}

func (s *Service) updateAuthenticationPolicy(p AuthenticationPolicy, r *http.Request) error {
	if err := s.RequireRecentVerification(r); err != nil {
		return err
	}
	if !p.PasswordLoginEnabled && !p.AllowDirectPasskey && !s.OIDCConfigured() {
		return errors.New("Enable direct passkey sign-in or configure SSO before disabling passwords")
	}
	users, err := s.db.ListUsers()
	if err != nil {
		return err
	}
	issuer := ""
	if oidc := s.GetOIDCSettings(); oidc.Configured {
		issuer = oidc.Issuer
	}
	if err := validateSignInAvailability(p, users, issuer); err != nil {
		return err
	}
	raw, _ := json.Marshal(p)
	if err := s.db.SaveAuthenticationPolicy(string(raw), issuer); err != nil {
		return err
	}
	s.mu.Lock()
	s.policy = p
	s.mu.Unlock()
	return nil
}

// RequireRecentVerification is intentionally session-bound; API keys cannot
// authorize credential enrollment or an instance-wide authentication change.
func (s *Service) RequireRecentVerification(r *http.Request) error {
	cookie, err := r.Cookie(SessionCookieName)
	if err != nil {
		return ErrIdentityVerificationRequired
	}
	session, err := s.db.GetSessionByTokenHash(crypto.HashToken(cookie.Value))
	if err != nil || session == nil || session.MFAPending || session.ExpiresAt <= time.Now().Unix() || s.sessionIPMismatch(r, session) || session.ReauthAt < time.Now().Add(-5*time.Minute).Unix() {
		return ErrIdentityVerificationRequired
	}
	return nil
}

func (s *Service) Reauthenticate(u *db.User, password, code, challengeID string, assertion []byte, r *http.Request) error {
	if err := s.VerifyCredentialRemoval(u, password, code, challengeID, assertion, r); err != nil {
		return err
	}
	// A provider-only account cannot extend its SSO proof by calling this
	// endpoint repeatedly. Only a fresh provider round trip renews that proof.
	if !u.HasPassword && u.PasskeyCount == 0 {
		return nil
	}
	cookie, err := r.Cookie(SessionCookieName)
	if err != nil {
		return err
	}
	return s.db.MarkSessionReauthenticated(crypto.HashToken(cookie.Value), u.ID)
}

func (s *Service) loginStage(u *db.User, method string) string {
	switch method {
	case "password":
		if u.TOTPEnabled || u.PasskeyCount > 0 {
			return "password"
		}
	case "passkey":
		if u.TOTPEnabled && u.RequireMFA {
			return "passkey"
		}
	case "oidc":
		if u.RequirePasskey && u.PasskeyCount > 0 {
			return "oidc"
		}
		if u.RequireMFA && u.TOTPEnabled {
			return "passkey"
		}
	}
	return ""
}

func enrollmentRoute(r *http.Request) bool {
	if r.Method == http.MethodPatch && r.URL.Path == "/api/auth/profile" {
		return true
	}
	if r.Method == http.MethodGet {
		return r.URL.Path == "/api/auth/recovery-codes" || r.URL.Path == "/api/auth/verification" || r.URL.Path == "/api/auth/me" || r.URL.Path == "/api/auth/mfa" || r.URL.Path == "/api/auth/passkeys" || r.URL.Path == "/api/auth/oidc/reauth"
	}
	if r.Method != http.MethodPost {
		return false
	}
	switch strings.TrimSuffix(r.URL.Path, "/") {
	case "/api/auth/recovery-codes", "/api/auth/reauth", "/api/auth/mfa/enroll", "/api/auth/mfa/confirm", "/api/auth/passkey/register/begin", "/api/auth/passkey/register/finish", "/api/auth/passkey/stepup/begin", "/api/auth/password":
		return true
	}
	return false
}

func (s *Service) CanRecoverWithoutPasskeys(u *db.User) bool {
	oidc := s.GetOIDCSettings()
	return u.HasPassword || (oidc.Configured && u.OIDCIssuer == oidc.Issuer && u.OIDCSubject != "")
}

func (s *Service) RequireSecurityVerification(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Scoped admin API keys retain their explicit administrative permissions.
		securityMutation := strings.HasSuffix(r.URL.Path, "/uploads/settings") || strings.HasSuffix(r.URL.Path, "/arr/settings") || r.URL.Path == "/api/servers" || strings.HasSuffix(r.URL.Path, "/connection") || r.URL.Path == "/api/servers/connection/test" || strings.HasPrefix(r.URL.Path, "/api/users") || strings.HasPrefix(r.URL.Path, "/api/admin/oidc") || r.URL.Path == "/api/admin/authentication-policy"
		if securityMutation && r.Method != http.MethodGet && r.Method != http.MethodHead {
			_, _, _, _, _, isCookie := s.Authenticate(r)
			if isCookie {
				if err := s.RequireRecentVerification(r); err != nil {
					http.Error(w, `{"detail":"Verify your identity before changing security settings"}`, http.StatusForbidden)
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}
