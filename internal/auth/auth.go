package auth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/mail"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/google/uuid"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
	"golang.org/x/crypto/bcrypt"
	"golang.org/x/oauth2"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/crypto"
	"github.com/fabsau/sweeparr/internal/db"
)

const (
	SessionCookieName = "sweeparr_session"
	RoleAdmin         = "admin"
	RoleOperator      = "operator"
	RoleViewer        = "viewer"
)

type ctxKey string

const (
	ctxUserKey       ctxKey = "user"
	ctxScopesKey     ctxKey = "scopes"
	ctxKeyServersKey ctxKey = "key_servers"
	ctxKeyLibsKey    ctxKey = "key_libraries"
)

type WebAuthnChallenge struct {
	SessionData webauthn.SessionData
	UserID      string
	Label       string
	Purpose     string
	ExpiresAt   time.Time
}

type OIDCState struct {
	RememberMe     bool
	Nonce          string
	Reauthenticate bool
	SessionHash    string
	LinkUserID     string
	ExpiresAt      time.Time
}

type TOTPEnrollment struct {
	Secret    string
	ExpiresAt time.Time
}

type Service struct {
	policy       AuthenticationPolicy
	db           *db.DB
	cfg          config.EnvConfig
	wa           *webauthn.WebAuthn
	oidcSettings config.EnvConfig
	oidcEnabled  bool
	oidcManaged  bool
	oidcVer      *oidc.IDTokenVerifier
	oauthCfg     *oauth2.Config

	mu           sync.Mutex
	oidcUpdateMu sync.Mutex
	waSessions   map[string]WebAuthnChallenge
	oidcStates   map[string]OIDCState
	pendingTOTP  map[string]TOTPEnrollment
}

func (s *Service) Env() config.EnvConfig {
	return s.cfg
}

func NewService(database *db.DB, cfg config.EnvConfig) (*Service, error) {
	wCfg := &webauthn.Config{
		RPDisplayName: cfg.RPDisplayName,
		RPID:          cfg.RPID,
		RPOrigins:     cfg.RPOrigins,
	}
	wa, err := webauthn.New(wCfg)
	if err != nil {
		return nil, fmt.Errorf("init webauthn: %w", err)
	}
	s := &Service{
		db:          database,
		cfg:         cfg,
		wa:          wa,
		waSessions:  map[string]WebAuthnChallenge{},
		oidcStates:  map[string]OIDCState{},
		pendingTOTP: map[string]TOTPEnrollment{},
	}
	if err := s.initAuthenticationPolicy(); err != nil {
		return nil, fmt.Errorf("authentication policy: %w", err)
	}
	s.oidcManaged = cfg.ConfigManaged || cfg.OIDCEnabled()
	if cfg.OIDCEnabled() && !cfg.DemoMode {
		s.oidcSettings, s.oidcEnabled = cfg, true
		if err := s.applyOIDCConfig(cfg, true, nil); err != nil {
			slog.Warn("failed to initialize OIDC provider", "error", err)
		}
	} else if !cfg.DemoMode && !cfg.ConfigManaged {
		s.loadStoredOIDC()
	}

	return s, nil
}

func (s *Service) OIDCConfigured() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.oauthCfg != nil && s.oidcVer != nil
}

// --- Password & Initial Setup ---

func (s *Service) NeedsSetup() (bool, error) {
	n, err := s.db.CountUsers()
	return n == 0, err
}

func (s *Service) SetupAdmin(username, password, displayName string, ip ...string) (*db.User, string, error) {
	needs, err := s.NeedsSetup()
	if err != nil {
		return nil, "", err
	}
	if !needs {
		return nil, "", errors.New("initial setup already completed")
	}
	username = strings.TrimSpace(username)
	if len(username) < 2 {
		return nil, "", errors.New("username (>=2 chars) is required")
	}
	if err := ValidatePasswordStrength(password, username); err != nil {
		return nil, "", err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), 12)
	if err != nil {
		return nil, "", err
	}
	u := db.User{
		ID:               uuid.NewString(),
		Username:         username,
		DisplayName:      strings.TrimSpace(displayName),
		PasswordHash:     string(hash),
		Role:             RoleAdmin,
		CanCreateAPIKeys: true,
		CreatedAt:        time.Now().Unix(),
	}
	if err := s.db.CreateInitialAdmin(u); err != nil {
		return nil, "", err
	}
	rawTok, _, err := s.issueSession(u.ID, "password", "", ip...)
	if err == nil {
		err = s.db.MarkSessionReauthenticated(crypto.HashToken(rawTok), u.ID)
	}
	return s.EffectiveUser(&u), rawTok, err
}

// CanAccessServer enforces per-server RBAC.
// Admins always have access to all servers. Operators and Viewers with an empty AllowedServers list
// (or containing "*") have access to all servers; otherwise access is strictly restricted to listed server IDs.
func CanAccessServer(u *db.User, serverID string) bool {
	if u == nil || strings.TrimSpace(serverID) == "" {
		return false
	}
	if u.Role == RoleAdmin {
		return true
	}
	if len(u.AllowedServers) == 0 {
		return true
	}
	for _, id := range u.AllowedServers {
		if id == "*" || id == serverID {
			return true
		}
	}
	return false
}

type UserOptions struct {
	AllowedServers   []string
	CanCreateAPIKeys *bool
	RequireMFA       bool
	RequirePasskey   bool
}

func (s *Service) CreateUser(username, password, displayName, email, role string, options UserOptions) (*db.User, error) {
	if !s.AuthenticationPolicy().PasswordLoginEnabled {
		return nil, errors.New("Enable password sign-in in Access to provision a local account, or provision through SSO")
	}
	username = strings.TrimSpace(username)
	if len(username) < 2 {
		return nil, errors.New("username (>=2 chars) is required")
	}
	if err := ValidatePasswordStrength(password, username); err != nil {
		return nil, err
	}
	if role != RoleAdmin && role != RoleOperator && role != RoleViewer {
		role = RoleViewer
	}
	var allowed []string
	if role != RoleAdmin {
		allowed = config.SanitizeStringSlice(options.AllowedServers, 128, 64)
	}
	if allowed == nil {
		allowed = []string{}
	}
	email = strings.TrimSpace(email)
	if err := validateProfileEmail(email); err != nil {
		return nil, err
	}
	canKeys := role != RoleViewer
	if options.CanCreateAPIKeys != nil {
		canKeys = *options.CanCreateAPIKeys
	}
	canKeys = canKeys || role == RoleAdmin

	hash, err := bcrypt.GenerateFromPassword([]byte(password), 12)
	if err != nil {
		return nil, err
	}
	u := db.User{
		ID:               uuid.NewString(),
		Username:         username,
		DisplayName:      strings.TrimSpace(displayName),
		Email:            strings.TrimSpace(email),
		PasswordHash:     string(hash),
		Role:             role,
		AllowedServers:   allowed,
		CanCreateAPIKeys: canKeys,
		RequireMFA:       options.RequireMFA,
		RequirePasskey:   options.RequirePasskey,
		CreatedAt:        time.Now().Unix(),
	}
	if err := s.db.CreateUser(u); err != nil {
		return nil, err
	}
	return &u, nil
}

func (s *Service) LoginPassword(username, password string, ip ...string) (*db.User, string, bool, error) {
	u, err := s.db.GetUserByUsername(strings.TrimSpace(username))
	u = s.EffectiveUser(u)
	if err != nil || u == nil || !u.HasPassword {
		return nil, "", false, errors.New("invalid credentials")
	}
	if err := bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(password)); err != nil {
		return nil, "", false, errors.New("invalid credentials")
	}
	stage := s.loginStage(u, "password")
	rawTok, _, err := s.issueSession(u.ID, "password", stage, ip...)
	return u, rawTok, stage != "", err
}

func (s *Service) VerifyUserPassword(u *db.User, password string) error {
	if u == nil || !u.HasPassword || u.PasswordHash == "" {
		return errors.New("No password is enabled")
	}
	if err := bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(password)); err != nil {
		return errors.New("invalid credentials")
	}
	return nil
}

// VerifyCredentialRemoval checks every sign-in factor the account has enrolled.
func (s *Service) VerifyCredentialRemoval(u *db.User, password, code, challengeID string, assertion []byte, r *http.Request) error {
	if !u.HasPassword && u.PasskeyCount == 0 && (u.OIDCSubject == "" || s.RequireRecentVerification(r) != nil) {
		return errors.New("Verify with your SSO provider before changing security settings")
	}
	if u.HasPassword {
		if err := s.VerifyUserPassword(u, password); err != nil {
			return errors.New("Password confirmation required")
		}
	}
	if u.TOTPEnabled && !s.VerifyTOTPCode(u, code) {
		return errors.New("Authenticator code required")
	}
	if u.PasskeyCount > 0 {
		if err := s.FinishPasskeyStepUp(u, challengeID, assertion, r); err != nil {
			return errors.New("Passkey verification required")
		}
	}
	return nil
}

func (s *Service) ChangePassword(userID, newPassword string, r *http.Request) error {
	u, err := s.db.GetUserByID(userID)
	if err != nil || u == nil {
		return errors.New("User not found")
	}
	if !s.AuthenticationPolicy().PasswordLoginEnabled {
		return errors.New("Password sign-in is disabled in Access")
	}
	if err := ValidatePasswordStrength(newPassword, u.Username); err != nil {
		return err
	}
	if err := s.RequireRecentVerification(r); err != nil {
		return err
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(newPassword), 12)
	if err != nil {
		return err
	}
	if err := s.db.UpdateUserPassword(userID, u.PasswordHash, string(hash)); err != nil {
		return err
	}
	return s.markDemoPasswordChanged(userID)
}

func (s *Service) pruneChallengesLocked() {
	now := time.Now()
	for k, v := range s.waSessions {
		if now.After(v.ExpiresAt) || len(s.waSessions) > 512 {
			delete(s.waSessions, k)
		}
	}
	for k, v := range s.oidcStates {
		if now.After(v.ExpiresAt) || len(s.oidcStates) > 512 {
			delete(s.oidcStates, k)
		}
	}
}

func (s *Service) issueSession(userID, method, mfaStage string, ip ...string) (string, *db.Session, error) {
	s.db.PruneExpiredSessions()
	raw, hash, err := crypto.RandomToken(32)
	if err != nil {
		return "", nil, err
	}
	clientIP, userAgent := "", ""
	if len(ip) > 0 {
		clientIP = ip[0]
	}
	if len(ip) > 1 {
		userAgent = config.SanitizeText(ip[1], 512)
	}
	sess := db.Session{
		ID:          uuid.NewString(),
		UserID:      userID,
		TokenHash:   hash,
		IPAddress:   clientIP,
		UserAgent:   userAgent,
		LoginMethod: method,
		MFAStage:    mfaStage,
		MFAPending:  mfaStage != "",
		ExpiresAt:   time.Now().Add(s.SessionTTL()).Unix(),
		CreatedAt:   time.Now().Unix(),
	}
	if mfaStage == "" && method != "oidc" {
		sess.ReauthAt = time.Now().Unix()
	}
	if mfaStage != "" {
		sess.ExpiresAt = min(sess.ExpiresAt, time.Now().Add(10*time.Minute).Unix())
	}
	if err := s.db.CreateSession(sess); err != nil {
		return "", nil, err
	}
	return raw, &sess, nil
}

func (s *Service) SessionTTL() time.Duration {
	if hours, err := strconv.Atoi(s.db.GetAppSetting("session_ttl_hours")); err == nil && hours >= 1 && hours <= 8760 {
		return time.Duration(hours) * time.Hour
	}
	if s.cfg.SessionTTL > 0 {
		return s.cfg.SessionTTL
	}
	return 168 * time.Hour
}

func (s *Service) IsSessionIPBindingEnabled() bool {
	v := strings.TrimSpace(s.db.GetAppSetting("session_ip_binding"))
	if v == "false" || v == "0" {
		return false
	}
	return true
}

func secureSessionCookie(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func (s *Service) SetSessionCookie(w http.ResponseWriter, r *http.Request, rawToken string, remember bool) {
	maxAge := 0
	if remember {
		if session, err := s.db.GetSessionByTokenHash(crypto.HashToken(rawToken)); err == nil && session != nil {
			maxAge = max(1, int(s.SessionTTL().Seconds()))
		}
	}
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    rawToken,
		Path:     "/",
		HttpOnly: true,
		Secure:   secureSessionCookie(r),
		SameSite: http.SameSiteStrictMode,
		MaxAge:   maxAge,
	})
}

func (s *Service) ClearSessionCookie(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(SessionCookieName); err == nil && c.Value != "" {
		_ = s.db.DeleteSessionByTokenHash(crypto.HashToken(c.Value))
	}
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   secureSessionCookie(r),
		SameSite: http.SameSiteStrictMode,
		MaxAge:   -1,
	})
}

// --- TOTP MFA ---

func (s *Service) BeginTOTPEnroll(u *db.User) (secret string, otpauthURL string, err error) {
	key, err := totp.Generate(totp.GenerateOpts{
		Issuer:      "Sweeparr",
		AccountName: u.Username,
	})
	if err != nil {
		return "", "", err
	}
	s.mu.Lock()
	for id, enrollment := range s.pendingTOTP {
		if time.Now().After(enrollment.ExpiresAt) || len(s.pendingTOTP) > 512 {
			delete(s.pendingTOTP, id)
		}
	}
	s.pendingTOTP[u.ID] = TOTPEnrollment{Secret: key.Secret(), ExpiresAt: time.Now().Add(5 * time.Minute)}
	s.mu.Unlock()
	return key.Secret(), key.URL(), nil
}

func (s *Service) ConfirmTOTPEnroll(u *db.User, name, code string) (*db.UserMFA, error) {
	s.mu.Lock()
	enrollment := s.pendingTOTP[u.ID]
	secret := enrollment.Secret
	if secret == "" || time.Now().After(enrollment.ExpiresAt) {
		delete(s.pendingTOTP, u.ID)
		s.mu.Unlock()
		return nil, errors.New("no pending MFA enrollment")
	}
	if !totp.Validate(strings.TrimSpace(code), secret) {
		s.mu.Unlock()
		return nil, errors.New("invalid 6-digit authenticator code")
	}
	delete(s.pendingTOTP, u.ID)
	s.mu.Unlock()
	enc, err := crypto.Encrypt(s.cfg.MasterKey, secret)
	if err != nil {
		return nil, err
	}
	label := strings.TrimSpace(name)
	if label == "" {
		label = "Authenticator"
	}
	rec := db.UserMFA{
		ID:        uuid.NewString(),
		UserID:    u.ID,
		Name:      label,
		SecretEnc: enc,
		CreatedAt: time.Now().Unix(),
	}
	if err := s.db.AddUserMFA(rec); err != nil {
		return nil, err
	}
	return &rec, nil
}

func (s *Service) VerifyTOTPCode(u *db.User, code string) bool {
	if u == nil {
		return false
	}
	clean := strings.TrimSpace(code)
	if clean == "" {
		return false
	}
	mfas, err := s.db.ListUserMFA(u.ID)
	if err == nil {
		for _, m := range mfas {
			secret, err := crypto.Decrypt(s.cfg.MasterKey, m.SecretEnc)
			if err != nil {
				continue
			}
			// Atomically consume the matching time step, across sessions and restarts.
			now := time.Now()
			for _, offset := range []int{0, -1, 1} {
				at := now.Add(time.Duration(offset) * 30 * time.Second)
				valid, _ := totp.ValidateCustom(clean, secret, at, totp.ValidateOpts{Period: 30, Skew: 0, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1})
				if valid && s.db.ConsumeTOTP(m.ID, at.Unix()/30) {
					return true
				}
			}
		}
	}
	return false
}

func (s *Service) pendingLogin(r *http.Request) (*db.User, *db.Session, error) {
	c, err := r.Cookie(SessionCookieName)
	if err != nil || c.Value == "" {
		return nil, nil, errors.New("authentication failed")
	}
	tokenHash := crypto.HashToken(c.Value)
	sess, err := s.db.GetSessionByTokenHash(tokenHash)
	if err != nil || sess == nil || sess.ExpiresAt <= time.Now().Unix() || !sess.MFAPending {
		return nil, nil, errors.New("authentication failed")
	}
	if s.sessionIPMismatch(r, sess) {
		_ = s.db.DeleteSessionByTokenHash(tokenHash)
		return nil, nil, errors.New("authentication failed")
	}
	u, err := s.db.GetUserByID(sess.UserID)
	if err != nil || u == nil {
		return nil, nil, errors.New("authentication failed")
	}
	return s.effectiveUser(u, sess.LoginMethod), sess, nil
}

func (s *Service) sessionIPMismatch(r *http.Request, sess *db.Session) bool {
	if !s.IsSessionIPBindingEnabled() || sess.IPAddress == "" {
		return false
	}
	ip := RequestClientIP(r)
	return ip != "" && ip != sess.IPAddress
}

func (s *Service) CanVerifyLoginPasskey(r *http.Request) bool {
	u, sess, err := s.pendingLogin(r)
	return err == nil && (sess.MFAStage == "password" || sess.MFAStage == "oidc") && u.PasskeyCount > 0
}

func (s *Service) CanVerifyLoginTOTP(r *http.Request) bool {
	u, sess, err := s.pendingLogin(r)
	return err == nil && allowsLoginTOTP(u, sess)
}

func allowsLoginTOTP(u *db.User, sess *db.Session) bool {
	return u.TOTPEnabled && !((sess.MFAStage == "password" || sess.MFAStage == "oidc") && u.RequirePasskey && u.PasskeyCount > 0)
}

func (s *Service) VerifyLoginTOTP(r *http.Request, code string) (*db.User, error) {
	u, sess, err := s.pendingLogin(r)
	if err != nil || !allowsLoginTOTP(u, sess) {
		return nil, errors.New("authentication failed")
	}
	if !s.VerifyTOTPCode(u, code) {
		return nil, errors.New("invalid authenticator code")
	}
	if err := s.db.CompleteSessionMFA(sess.ID, time.Now().Add(s.SessionTTL()).Unix()); err != nil {
		return nil, err
	}
	return u, nil
}

// --- API Keys & Middleware ---

func (s *Service) CreateAPIKey(userID, name string, scopes []string, allowedServers []string, allowedLibraries []string, expiresAt ...int64) (rawKey string, rec db.APIKey, err error) {
	expires := int64(0)
	if len(expiresAt) > 0 {
		expires = expiresAt[0]
	}
	return s.CreateScopedAPIKey(userID, name, scopes, allowedServers, allowedLibraries, nil, expires)
}

// LibraryGrant identifies a library within a specific media server.
type LibraryGrant struct {
	ServerID string `json:"server_id"`
	Library  string `json:"library"`
}

const libraryGrantSeparator = "\x1f"

func (s *Service) CreateScopedAPIKey(userID, name string, scopes, allowedServers, allowedLibraries []string, grants []LibraryGrant, expiresAt int64) (rawKey string, rec db.APIKey, err error) {
	if strings.TrimSpace(name) == "" {
		return "", db.APIKey{}, errors.New("API key name is required")
	}
	validScopes := map[string]bool{"read": true, "scan": true, "webhook": true, "admin": true}
	var cleanScopes []string
	seen := map[string]bool{}
	for _, sc := range scopes {
		sc = strings.ToLower(strings.TrimSpace(sc))
		if validScopes[sc] && !seen[sc] {
			seen[sc] = true
			cleanScopes = append(cleanScopes, sc)
		}
	}
	if len(cleanScopes) == 0 {
		return "", db.APIKey{}, errors.New("at least one API key scope is required")
	}
	scopes = cleanScopes
	servers := config.SanitizeStringSlice(allowedServers, 128, 64)
	if servers == nil {
		servers = []string{}
	}
	libs := config.SanitizeStringSlice(allowedLibraries, 256, 128)
	if libs == nil {
		libs = []string{}
	}
	for _, grant := range grants {
		libs = append(libs, libraryGrantSeparator+grant.ServerID+libraryGrantSeparator+grant.Library)
	}
	randPart, _, err := crypto.RandomToken(24)
	if err != nil {
		return "", db.APIKey{}, err
	}
	rawKey = "swp_" + randPart
	rec = db.APIKey{
		ID:               uuid.NewString(),
		UserID:           userID,
		Name:             strings.TrimSpace(name),
		Prefix:           rawKey[:min(7, len(rawKey))],
		KeyHash:          crypto.HashToken(rawKey),
		Scopes:           scopes,
		AllowedServers:   servers,
		AllowedLibraries: libs,
		ExpiresAt:        expiresAt,
		CreatedAt:        time.Now().Unix(),
	}
	if err := s.db.CreateAPIKey(rec); err != nil {
		return "", db.APIKey{}, err
	}
	return rawKey, rec, nil
}

func (s *Service) Authenticate(r *http.Request) (*db.User, []string, []string, []string, bool, bool) {
	apiKey := strings.TrimSpace(r.Header.Get("X-Api-Key"))
	if apiKey == "" {
		if authz := r.Header.Get("Authorization"); strings.HasPrefix(authz, "Bearer ") {
			apiKey = strings.TrimSpace(strings.TrimPrefix(authz, "Bearer "))
		}
	}
	if apiKey == "" && strings.HasPrefix(r.URL.Path, "/api/v1/") && strings.Contains(r.URL.Path, "/webhooks/") {
		apiKey = strings.TrimSpace(r.URL.Query().Get("api_key"))
	}
	if apiKey != "" {
		k, err := s.db.GetAPIKeyByHash(crypto.HashToken(apiKey))
		if err == nil && k != nil {
			if k.ExpiresAt > 0 && k.ExpiresAt < time.Now().Unix() {
				return nil, nil, nil, nil, false, false
			}
			u, err := s.db.GetUserByID(k.UserID)
			if err == nil && u != nil {
				granted := scopesForRole(u.Role)
				scopes := make([]string, 0, len(k.Scopes))
				for _, scope := range k.Scopes {
					if hasScope(granted, scope) {
						scopes = append(scopes, scope)
					}
				}
				s.db.TouchAPIKey(k.ID)
				return u, scopes, k.AllowedServers, k.AllowedLibraries, false, false
			}
		}
		return nil, nil, nil, nil, false, false
	}

	c, err := r.Cookie(SessionCookieName)
	if err != nil || c.Value == "" {
		return nil, nil, nil, nil, false, false
	}
	tokHash := crypto.HashToken(c.Value)
	sess, err := s.db.GetSessionByTokenHash(tokHash)
	if err != nil || sess == nil || sess.ExpiresAt < time.Now().Unix() {
		return nil, nil, nil, nil, false, false
	}
	if s.IsSessionIPBindingEnabled() && sess.IPAddress != "" {
		reqIP := RequestClientIP(r)
		if reqIP != "" && reqIP != sess.IPAddress {
			slog.Warn("session IP mismatch; revoking session", "user_id", sess.UserID, "expected_ip", sess.IPAddress, "actual_ip", reqIP)
			_ = s.db.DeleteSessionByTokenHash(tokHash)
			return nil, nil, nil, nil, false, false
		}
	}
	u, err := s.db.GetUserByID(sess.UserID)
	if err != nil || u == nil {
		return nil, nil, nil, nil, false, false
	}
	u = s.effectiveUser(u, sess.LoginMethod)
	if sess.MFAPending {
		return u, nil, nil, nil, true, true
	}
	return u, scopesForRole(u.Role), nil, nil, false, true
}

func scopesForRole(role string) []string {
	switch role {
	case RoleAdmin:
		return []string{"read", "scan", "webhook", "admin"}
	case RoleOperator:
		return []string{"read", "scan", "webhook"}
	default:
		return []string{"read"}
	}
}

func (s *Service) RequireSession(next http.Handler) http.Handler {
	return s.requireAuth("", true)(next)
}

func (s *Service) RequireSessionOrAPIKey(requiredScope string) func(http.Handler) http.Handler {
	return s.requireAuth(requiredScope, false)
}

func (s *Service) requireAuth(requiredScope string, sessionOnly bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			u, scopes, keyServers, keyLibs, mfaPending, isCookie := s.Authenticate(r)
			if u == nil || (sessionOnly && !isCookie) {
				http.Error(w, `{"detail":"Authentication required"}`, http.StatusUnauthorized)
				return
			}
			if mfaPending {
				http.Error(w, `{"detail":"MFA verification required"}`, http.StatusUnauthorized)
				return
			}
			if len(keyLibs) > 0 && !strings.HasPrefix(r.URL.Path, "/api/v1/") {
				http.Error(w, `{"detail":"Library-scoped API keys may only use /api/v1"}`, http.StatusForbidden)
				return
			}
			if isCookie && (u.EnrollmentRequired || u.MustChangePassword) && !enrollmentRoute(r) {
				http.Error(w, `{"detail":"Complete account security setup first"}`, http.StatusForbidden)
				return
			}
			if isCookie && u.MustChangePassword && !strings.HasPrefix(r.URL.Path, "/api/auth/") {
				http.Error(w, `{"detail":"Password change required"}`, http.StatusForbidden)
				return
			}
			if isCookie && (r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch || r.Method == http.MethodDelete) {
				if strings.EqualFold(r.Header.Get("Sec-Fetch-Site"), "cross-site") || r.Header.Get("X-Requested-With") == "" {
					http.Error(w, `{"detail":"CSRF check failed"}`, http.StatusForbidden)
					return
				}
			}
			if requiredScope != "" && !hasScope(scopes, requiredScope) {
				http.Error(w, `{"detail":"Insufficient permissions"}`, http.StatusForbidden)
				return
			}
			ctx := context.WithValue(r.Context(), ctxUserKey, u)
			ctx = context.WithValue(ctx, ctxScopesKey, scopes)
			if len(keyServers) > 0 {
				ctx = context.WithValue(ctx, ctxKeyServersKey, keyServers)
			}
			if len(keyLibs) > 0 {
				ctx = context.WithValue(ctx, ctxKeyLibsKey, keyLibs)
			}
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func UserFromContext(ctx context.Context) *db.User {
	u, _ := ctx.Value(ctxUserKey).(*db.User)
	return u
}

func KeyAllowedServersFromContext(ctx context.Context) []string {
	s, _ := ctx.Value(ctxKeyServersKey).([]string)
	return s
}

// CanAccessServerForRequest enforces both the authenticated user's per-server RBAC
// and (when authenticated via API key) the API key's allowed_servers restriction.
func CanAccessServerForRequest(ctx context.Context, serverID string) bool {
	u := UserFromContext(ctx)
	if !CanAccessServer(u, serverID) {
		return false
	}
	keyServers := KeyAllowedServersFromContext(ctx)
	if len(keyServers) == 0 {
		return true
	}
	for _, id := range keyServers {
		if id == "*" || id == serverID {
			return true
		}
	}
	return false
}

func HasScope(ctx context.Context, wanted string) bool {
	scopes, _ := ctx.Value(ctxScopesKey).([]string)
	return hasScope(scopes, wanted)
}

func hasScope(scopes []string, wanted string) bool {
	for _, s := range scopes {
		if s == wanted || s == "admin" {
			return true
		}
	}
	return false
}

func KeyAllowedLibrariesFromContext(ctx context.Context) []string {
	l, _ := ctx.Value(ctxKeyLibsKey).([]string)
	return l
}

// LibraryRestricted reports whether the request is authenticated by an API key limited to specific libraries.
func LibraryRestricted(ctx context.Context) bool {
	return len(KeyAllowedLibrariesFromContext(ctx)) > 0
}

func KeyAllowedLibrariesForServer(ctx context.Context, serverID string) []string {
	var libraries []string
	for _, entry := range KeyAllowedLibrariesFromContext(ctx) {
		if scoped, ok := strings.CutPrefix(entry, libraryGrantSeparator); ok {
			id, library, valid := strings.Cut(scoped, libraryGrantSeparator)
			if valid && id == serverID {
				libraries = append(libraries, library)
			}
		} else {
			libraries = append(libraries, entry)
		}
	}
	return libraries
}

// CanAccessLibraryForRequest checks both legacy grants and explicit server/library pairs.
func CanAccessLibraryForRequest(ctx context.Context, library string, serverID ...string) bool {
	if !LibraryRestricted(ctx) {
		return true
	}
	id := ""
	if len(serverID) != 0 {
		id = serverID[0]
	}
	for _, entry := range KeyAllowedLibrariesForServer(ctx, id) {
		if entry == "*" || strings.EqualFold(entry, library) {
			return true
		}
	}
	return false
}

// AdminSetPassword sets a user's password (admin action), terminates their sessions, and optionally forces a change at next sign-in.
func (s *Service) AdminSetPassword(userID, newPassword string, mustChange bool) error {
	u, err := s.db.GetUserByID(userID)
	if err != nil || u == nil {
		return errors.New("user not found")
	}
	if err := ValidatePasswordStrength(newPassword, u.Username); err != nil {
		return err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(newPassword), 12)
	if err != nil {
		return err
	}
	if err := s.db.AdminSetUserPassword(userID, string(hash), mustChange); err != nil {
		return err
	}
	return s.markDemoPasswordChanged(userID)
}

func validateProfileEmail(email string) error {
	if email == "" {
		return nil
	}
	address, err := mail.ParseAddress(email)
	if err != nil || address.Address != email || len(email) > 254 {
		return errors.New("Enter a valid email address")
	}
	return nil
}

func (s *Service) UpdateProfile(userID string, username, displayName, email *string, r *http.Request) (*db.User, error) {
	current, err := s.db.GetUserByID(userID)
	if err != nil || current == nil {
		return nil, errors.New("Account not found")
	}
	if username != nil {
		clean := strings.TrimSpace(*username)
		if err := config.ValidateUsername(clean); err != nil {
			return nil, err
		}
		username = &clean
	}
	if displayName != nil {
		clean := strings.TrimSpace(*displayName)
		if len([]rune(clean)) > 128 || config.HasControlChars(clean) {
			return nil, errors.New("Display name must be at most 128 characters and contain no control characters")
		}
		displayName = &clean
	}
	if email != nil {
		clean := strings.TrimSpace(*email)
		if err := validateProfileEmail(clean); err != nil {
			return nil, err
		}
		email = &clean
	}
	if (username != nil && *username != current.Username) || (email != nil && *email != current.Email) {
		if err := s.RequireRecentVerification(r); err != nil {
			return nil, err
		}
	}
	if err := s.db.UpdateUserProfile(userID, username, displayName, email); err != nil {
		return nil, err
	}
	return s.db.GetUserByID(userID)
}

func (s *Service) markDemoPasswordChanged(userID string) error {
	if s.cfg.DemoMode && s.db.GetAppSetting("demo_password:"+userID) != "" {
		return s.db.SetAppSetting("demo_password:"+userID, "")
	}
	return nil
}
