package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/google/uuid"
	"golang.org/x/oauth2"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/crypto"
	"github.com/fabsau/sweeparr/internal/db"
)

// OIDCConfig holds GUI-managed OIDC/SSO settings persisted encrypted in SQLite.
type OIDCConfig struct {
	Issuer         string
	ClientID       string
	ClientSecret   string
	RedirectURL    string
	AutoCreate     bool
	EmailMatching  bool
	GroupsClaim    string
	AdminGroups    []string
	OperatorGroups []string
	ViewerGroups   []string
}

func (c OIDCConfig) OIDCEnabled() bool {
	return c.Issuer != "" && c.ClientID != "" && c.ClientSecret != "" && c.RedirectURL != ""
}

// EvaluateOIDCRole maps a user's OIDC groups to a Sweeparr role ("admin", "operator", or "viewer").
func (c OIDCConfig) EvaluateOIDCRole(userGroups []string) (role string, allowed bool) {
	for _, ug := range userGroups {
		ug = strings.TrimSpace(ug)
		if ug == "" {
			continue
		}
		for _, ag := range c.AdminGroups {
			if strings.EqualFold(ug, strings.TrimSpace(ag)) {
				return "admin", true
			}
		}
	}
	for _, ug := range userGroups {
		ug = strings.TrimSpace(ug)
		if ug == "" {
			continue
		}
		for _, og := range c.OperatorGroups {
			if strings.EqualFold(ug, strings.TrimSpace(og)) {
				return "operator", true
			}
		}
	}
	if len(c.ViewerGroups) == 0 {
		return "viewer", true
	}
	for _, ug := range userGroups {
		ug = strings.TrimSpace(ug)
		if ug == "" {
			continue
		}
		for _, vg := range c.ViewerGroups {
			if strings.EqualFold(ug, strings.TrimSpace(vg)) {
				return "viewer", true
			}
		}
	}
	return "", false
}

type OIDCSettings struct {
	Enabled        bool     `json:"enabled"`
	Issuer         string   `json:"issuer"`
	ClientID       string   `json:"client_id"`
	HasSecret      bool     `json:"has_client_secret"`
	RedirectURL    string   `json:"redirect_url"`
	AutoCreate     bool     `json:"auto_create"`
	EmailMatching  bool     `json:"email_matching"`
	GroupsClaim    string   `json:"groups_claim"`
	AdminGroups    []string `json:"admin_groups"`
	OperatorGroups []string `json:"operator_groups"`
	ViewerGroups   []string `json:"viewer_groups"`
	Configured     bool     `json:"configured"`
}

type storedOIDC struct {
	Enabled         bool     `json:"enabled"`
	Issuer          string   `json:"issuer"`
	ClientID        string   `json:"client_id"`
	ClientSecretEnc string   `json:"client_secret_enc"`
	RedirectURL     string   `json:"redirect_url"`
	AutoCreate      bool     `json:"auto_create"`
	EmailMatching   bool     `json:"email_matching"`
	GroupsClaim     string   `json:"groups_claim"`
	AdminGroups     []string `json:"admin_groups"`
	OperatorGroups  []string `json:"operator_groups"`
	ViewerGroups    []string `json:"viewer_groups"`
}

func (s *Service) loadStoredOIDC() {
	raw := s.db.GetAppSetting("oidc_config")
	if raw == "" {
		return
	}
	var stored storedOIDC
	if json.Unmarshal([]byte(raw), &stored) != nil {
		return
	}
	secret, _ := crypto.DecryptSecret(s.cfg.MasterKey, crypto.DomainOIDC, "app:oidc:client_secret", stored.ClientSecretEnc)
	cfg := stored.config(secret)
	enabled := stored.Enabled
	s.oidcSettings, s.oidcEnabled = cfg, enabled
	if err := s.applyOIDCConfig(cfg, enabled, nil); err != nil {
		slog.Warn("failed to initialize stored OIDC provider", "error", err)
	}
}

func (stored storedOIDC) config(secret string) OIDCConfig {
	claim := strings.TrimSpace(stored.GroupsClaim)
	if claim == "" {
		claim = "groups"
	}
	return OIDCConfig{
		Issuer:         strings.TrimSpace(stored.Issuer),
		ClientID:       strings.TrimSpace(stored.ClientID),
		ClientSecret:   secret,
		RedirectURL:    strings.TrimSpace(stored.RedirectURL),
		AutoCreate:     stored.AutoCreate,
		EmailMatching:  stored.EmailMatching,
		GroupsClaim:    claim,
		AdminGroups:    stored.AdminGroups,
		OperatorGroups: stored.OperatorGroups,
		ViewerGroups:   stored.ViewerGroups,
	}
}

func (s *Service) applyOIDCConfig(cfg OIDCConfig, enabled bool, persist func() error) error {
	users, err := s.db.ListUsers()
	if err != nil {
		return err
	}
	issuer := ""
	if enabled {
		issuer = cfg.Issuer
	}
	if err := validateSignInAvailability(s.AuthenticationPolicy(), users, issuer); err != nil {
		return err
	}
	var verifier *oidc.IDTokenVerifier
	var oauth *oauth2.Config
	if enabled && !s.cfg.DemoMode {
		if !cfg.OIDCEnabled() {
			return errors.New("OIDC sign-in requires an issuer, client ID, client secret, and callback URL")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		provider, err := discoverOIDCProvider(ctx, cfg.Issuer)
		if err != nil {
			return err
		}
		verifier = provider.Verifier(&oidc.Config{ClientID: cfg.ClientID})
		oauth = &oauth2.Config{
			ClientID:     cfg.ClientID,
			ClientSecret: cfg.ClientSecret,
			RedirectURL:  cfg.RedirectURL,
			Endpoint:     provider.Endpoint(),
			Scopes:       []string{oidc.ScopeOpenID, "profile", "email", "groups"},
		}
	}
	if persist != nil {
		if err := persist(); err != nil {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.oidcStates)
	s.oidcSettings, s.oidcEnabled = cfg, enabled
	s.oidcVer, s.oauthCfg = verifier, oauth
	return nil
}

// OIDCIssuerOrigin returns the exact scheme://host[:port] origin of the active OIDC issuer
// so CSP connect-src/manifest-src automatically permit it without manual proxy_auth_origins.
func (s *Service) OIDCIssuerOrigin() string {
	s.mu.Lock()
	enabled := s.oidcEnabled
	issuer := s.oidcSettings.Issuer
	s.mu.Unlock()
	if !enabled || issuer == "" {
		return ""
	}
	u, err := url.Parse(issuer)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	origin, err := config.ValidateOrigin(u.Scheme + "://" + u.Host)
	if err != nil {
		return ""
	}
	return origin
}

func (s *Service) GetOIDCSettings() OIDCSettings {
	s.mu.Lock()
	defer s.mu.Unlock()
	return OIDCSettings{
		Enabled:        s.oidcEnabled,
		Issuer:         s.oidcSettings.Issuer,
		ClientID:       s.oidcSettings.ClientID,
		HasSecret:      s.oidcSettings.ClientSecret != "",
		RedirectURL:    s.oidcSettings.RedirectURL,
		AutoCreate:     s.oidcSettings.AutoCreate,
		EmailMatching:  s.oidcSettings.EmailMatching,
		GroupsClaim:    s.oidcSettings.GroupsClaim,
		AdminGroups:    s.oidcSettings.AdminGroups,
		OperatorGroups: s.oidcSettings.OperatorGroups,
		ViewerGroups:   s.oidcSettings.ViewerGroups,
		Configured:     (s.oauthCfg != nil && s.oidcVer != nil) || (s.cfg.DemoMode && s.oidcEnabled && s.oidcSettings.OIDCEnabled()),
	}
}

func (s *Service) UpdateOIDCSettings(enabled bool, issuer, clientID, clientSecret, redirectURL string, autoCreate, emailMatching bool, groupsClaim string, adminGroups, operatorGroups, viewerGroups []string) error {
	s.oidcUpdateMu.Lock()
	defer s.oidcUpdateMu.Unlock()
	if issuer != "" {
		cleanIss, err := config.ValidateHTTPURL(issuer, false)
		if err != nil {
			return fmt.Errorf("invalid issuer URL: %w", err)
		}
		issuer = cleanIss
	}
	if redirectURL != "" {
		cleanRedir, err := config.ValidateHTTPURL(redirectURL, false)
		if err != nil {
			return fmt.Errorf("invalid redirect URL: %w", err)
		}
		redirectURL = cleanRedir
	}
	s.mu.Lock()
	existingSecret := s.oidcSettings.ClientSecret
	existingIssuer := s.oidcSettings.Issuer
	s.mu.Unlock()
	// Keep the stored identity namespace when the only edit is a terminal slash.
	if existingIssuer != "" && strings.TrimSuffix(issuer, "/") == strings.TrimSuffix(existingIssuer, "/") {
		issuer = existingIssuer
	}
	secToSave := strings.TrimSpace(clientSecret)
	if secToSave == "" {
		if existingIssuer != "" && existingSecret != "" && !config.SameEndpointOrigin(existingIssuer, issuer) {
			return errors.New("OIDC client secret must be re-entered when changing issuer URL")
		}
		secToSave = existingSecret
	}
	encSec := ""
	if secToSave != "" {
		var err error
		encSec, err = crypto.EncryptSecret(s.cfg.MasterKey, crypto.DomainOIDC, "app:oidc:client_secret", secToSave)
		if err != nil {
			return err
		}
	}
	st := storedOIDC{
		Enabled:         enabled,
		Issuer:          issuer,
		ClientID:        config.SanitizeText(clientID, 256),
		ClientSecretEnc: encSec,
		RedirectURL:     redirectURL,
		AutoCreate:      autoCreate,
		EmailMatching:   emailMatching,
		GroupsClaim:     config.SanitizeText(groupsClaim, 64),
		AdminGroups:     config.SanitizeStringSlice(adminGroups, 64, 128),
		OperatorGroups:  config.SanitizeStringSlice(operatorGroups, 64, 128),
		ViewerGroups:    config.SanitizeStringSlice(viewerGroups, 64, 128),
	}
	b, _ := json.Marshal(st)
	return s.applyOIDCConfig(st.config(secToSave), enabled, func() error {
		return s.db.SetAppSetting("oidc_config", string(b))
	})
}

// A provider may advertise the issuer with a terminal slash even when the
// operator omits it. Each attempt still requires an exact OIDC issuer match.
func discoverOIDCProvider(ctx context.Context, issuer string) (*oidc.Provider, error) {
	provider, err := oidc.NewProvider(ctx, issuer)
	if err == nil || !strings.Contains(err.Error(), "did not match the issuer URL returned by provider") {
		return provider, err
	}
	if strings.HasSuffix(issuer, "/") {
		return oidc.NewProvider(ctx, strings.TrimSuffix(issuer, "/"))
	}
	return oidc.NewProvider(ctx, issuer+"/")
}

func (s *Service) TestOIDCDiscovery(ctx context.Context, issuer string) (map[string]any, error) {
	cleanIss, err := config.ValidateHTTPURL(issuer, false)
	if err != nil {
		return nil, err
	}
	if s.cfg.DemoMode {
		return map[string]any{"ok": true, "issuer": cleanIss, "auth_url": cleanIss + "/authorize", "token_url": cleanIss + "/token", "simulated": true}, nil
	}
	tctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	prov, err := discoverOIDCProvider(tctx, cleanIss)
	if err != nil {
		return nil, err
	}
	ep := prov.Endpoint()
	return map[string]any{
		"ok":        true,
		"issuer":    cleanIss,
		"auth_url":  ep.AuthURL,
		"token_url": ep.TokenURL,
	}, nil
}

func (s *Service) BeginOIDCLogin(remember bool) (string, error) {
	return s.beginOIDCFlow("", remember)
}

func (s *Service) BeginOIDCLink(userID string) (string, error) {
	user, err := s.db.GetUserByID(userID)
	if err != nil || user == nil {
		return "", errors.New("Account not found")
	}
	if user.OIDCSubject != "" {
		return "", errors.New("Unlink the existing SSO identity before linking another")
	}
	return s.beginOIDCFlow(userID, false)
}

func (s *Service) beginOIDCFlow(linkUserID string, remember bool) (string, error) {
	if !s.OIDCConfigured() {
		return "", errors.New("OIDC is not configured")
	}
	state, _, err := crypto.RandomToken(24)
	if err != nil {
		return "", err
	}
	nonce, _, err := crypto.RandomToken(24)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	if s.oauthCfg == nil {
		s.mu.Unlock()
		return "", errors.New("OIDC is not configured")
	}
	s.pruneChallengesLocked()
	s.oidcStates[state] = OIDCState{RememberMe: remember, Nonce: nonce, LinkUserID: linkUserID, ExpiresAt: time.Now().Add(10 * time.Minute)}
	oauthCfg := s.oauthCfg
	s.mu.Unlock()
	return oauthCfg.AuthCodeURL(state, oidc.Nonce(nonce)), nil
}

var ErrOIDCEmailMatch = errors.New("Sign in to your existing account and link SSO from Account")

func (s *Service) HandleOIDCCallback(ctx context.Context, state, code string, ip ...string) (user *db.User, token string, linked bool, remember bool, err error) {
	if !s.OIDCConfigured() {
		return nil, "", false, false, errors.New("OIDC is not configured")
	}
	s.mu.Lock()
	st, ok := s.oidcStates[state]
	delete(s.oidcStates, state)
	oauthCfg := s.oauthCfg
	ver := s.oidcVer
	cfg := s.oidcSettings
	s.mu.Unlock()
	if oauthCfg == nil || ver == nil || !ok || time.Now().After(st.ExpiresAt) {
		return nil, "", false, false, errors.New("invalid or expired OIDC state")
	}
	tok, err := oauthCfg.Exchange(ctx, code)
	if err != nil {
		return nil, "", false, false, fmt.Errorf("oidc exchange: %w", err)
	}
	rawID, ok := tok.Extra("id_token").(string)
	if !ok {
		return nil, "", false, false, errors.New("missing id_token")
	}
	idToken, err := ver.Verify(ctx, rawID)
	if err != nil {
		return nil, "", false, false, fmt.Errorf("verify id_token: %w", err)
	}
	if idToken.Nonce != st.Nonce {
		return nil, "", false, false, errors.New("invalid OIDC nonce")
	}
	var claims struct {
		AuthTime          int64  `json:"auth_time"`
		Sub               string `json:"sub"`
		Email             string `json:"email"`
		EmailVerified     bool   `json:"email_verified"`
		PreferredUsername string `json:"preferred_username"`
		Name              string `json:"name"`
	}
	if err := idToken.Claims(&claims); err != nil {
		return nil, "", false, false, err
	}

	if claims.Sub == "" {
		return nil, "", false, false, errors.New("Missing OIDC subject")
	}

	var rawClaims map[string]any
	_ = idToken.Claims(&rawClaims)
	groups := ExtractClaimsGroups(rawClaims, cfg.GroupsClaim)
	mappedRole, allowed := cfg.EvaluateOIDCRole(groups)
	if !allowed {
		slog.Warn("oidc login denied by group policy", "username", claims.PreferredUsername, "groups", groups)
		return nil, "", false, false, errors.New("user is not a member of any authorized OIDC group")
	}

	if st.Reauthenticate {
		if claims.AuthTime < time.Now().Add(-5*time.Minute).Unix() || claims.AuthTime > time.Now().Add(30*time.Second).Unix() {
			return nil, "", true, false, errors.New("SSO provider did not confirm a fresh sign-in")
		}
		u, err := s.db.GetUserByOIDC(cfg.Issuer, claims.Sub)
		if err != nil || u == nil || u.ID != st.LinkUserID {
			return nil, "", true, false, errors.New("Sign in with the SSO identity linked to this account")
		}
		if err := s.db.MarkSessionReauthenticated(st.SessionHash, u.ID); err != nil {
			return nil, "", true, false, err
		}
		return u, "", true, false, nil
	}

	// Account-linking flow for an already signed-in Sweeparr user
	if st.LinkUserID != "" {
		existing, err := s.db.GetUserByOIDC(cfg.Issuer, claims.Sub)
		if err != nil {
			return nil, "", true, false, err
		}
		if existing != nil && existing.ID != st.LinkUserID {
			return nil, "", true, false, errors.New("this OIDC identity is already linked to another user")
		}
		if err := s.db.LinkUserOIDC(st.LinkUserID, cfg.Issuer, claims.Sub); err != nil {
			return nil, "", true, false, err
		}
		u, err := s.db.GetUserByID(st.LinkUserID)
		return u, "", true, false, err
	}

	u, err := s.db.GetUserByOIDC(cfg.Issuer, claims.Sub)
	if err != nil {
		return nil, "", false, false, err
	}
	if u == nil {
		// A matching profile claim never authenticates an existing account.
		// The user must sign in and explicitly link from the Account page.
		if cfg.EmailMatching {
			email := strings.TrimSpace(claims.Email)
			if !claims.EmailVerified || email == "" || validateProfileEmail(email) != nil {
				return nil, "", false, false, errors.New("Email matching requires a verified email address from the SSO provider")
			}
			matched, err := s.db.HasUserWithEmail(email)
			if err != nil {
				return nil, "", false, false, err
			}
			if matched {
				return nil, "", false, false, ErrOIDCEmailMatch
			}
		}
		if !cfg.AutoCreate {
			return nil, "", false, false, errors.New("OIDC user not provisioned")
		}
		uname := claims.PreferredUsername
		if uname == "" {
			uname = claims.Email
		}
		if uname == "" {
			uname = "oidc-" + claims.Sub[:min(8, len(claims.Sub))]
		}
		newUser := db.User{
			ID:               uuid.NewString(),
			Username:         uname,
			DisplayName:      claims.Name,
			Email:            claims.Email,
			Role:             mappedRole,
			CanCreateAPIKeys: mappedRole != RoleViewer,
			OIDCSubject:      claims.Sub,
			OIDCIssuer:       cfg.Issuer,
			CreatedAt:        time.Now().Unix(),
		}
		if err := s.db.CreateUser(newUser); err != nil {
			return nil, "", false, false, err
		}
		u = &newUser
	} else if u.Role != mappedRole {
		if err := s.db.UpdateUserRole(u.ID, mappedRole); err != nil {
			return nil, "", false, false, err
		}
		u.Role = mappedRole
	}
	u = s.effectiveUser(u, "oidc")
	rawTok, _, err := s.issueSession(u.ID, "oidc", s.loginStage(u, "oidc"), ip...)
	return u, rawTok, false, st.RememberMe, err
}

// ExtractClaimsGroups extracts a string slice of group names from an arbitrary OIDC claims map.
func ExtractClaimsGroups(raw map[string]any, claimName string) []string {
	if raw == nil {
		return nil
	}
	if claimName == "" {
		claimName = "groups"
	}
	val, ok := raw[claimName]
	if !ok || val == nil {
		return nil
	}
	switch v := val.(type) {
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s := strings.TrimSpace(fmt.Sprint(item)); s != "" {
				out = append(out, s)
			}
		}
		return out
	case string:
		var out []string
		for _, p := range strings.Split(v, ",") {
			if s := strings.TrimSpace(p); s != "" {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

// BindOIDCFlow binds linking and reauthentication to the initiating browser
// session. The public callback also requires a matching HttpOnly state cookie.
func (s *Service) BindOIDCFlow(target string, r *http.Request, reauthenticate bool) error {
	parsed, err := url.Parse(target)
	if err != nil {
		return err
	}
	cookie, err := r.Cookie(SessionCookieName)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	state := parsed.Query().Get("state")
	flow, ok := s.oidcStates[state]
	if !ok {
		return errors.New("Invalid SSO flow")
	}
	flow.SessionHash = crypto.HashToken(cookie.Value)
	flow.Reauthenticate = reauthenticate
	s.oidcStates[state] = flow
	return nil
}

func (s *Service) ValidateOIDCBrowser(state string, r *http.Request) (string, error) {
	s.mu.Lock()
	flow, ok := s.oidcStates[state]
	s.mu.Unlock()
	if !ok {
		return "", errors.New("Invalid or expired SSO flow")
	}
	if flow.SessionHash != "" {
		// SameSite=Strict session cookies are intentionally absent on an
		// external provider's callback. The matching Lax state cookie binds this
		// browser to the stored initiating session, which must still be active.

		session, err := s.db.GetSessionByTokenHash(flow.SessionHash)
		if err != nil || session == nil || session.UserID != flow.LinkUserID || session.MFAPending || session.ExpiresAt <= time.Now().Unix() || s.sessionIPMismatch(r, session) {
			return "", errors.New("SSO session expired")
		}
	}
	if flow.Reauthenticate {
		return "reauth", nil
	}
	if flow.LinkUserID != "" {
		return "link", nil
	}
	return "login", nil
}

func (s *Service) BeginOIDCReauthentication(u *db.User, r *http.Request) (string, error) {
	target, err := s.beginOIDCFlow(u.ID, false)
	if err != nil {
		return "", err
	}
	if err := s.BindOIDCFlow(target, r, true); err != nil {
		return "", err
	}
	parsed, _ := url.Parse(target)
	query := parsed.Query()
	query.Set("prompt", "login")
	query.Set("max_age", "0")
	parsed.RawQuery = query.Encode()
	return parsed.String(), nil
}

func (s *Service) CancelOIDCFlow(state string) {
	s.mu.Lock()
	delete(s.oidcStates, state)
	s.mu.Unlock()
}
