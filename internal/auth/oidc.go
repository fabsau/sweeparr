package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/google/uuid"
	"golang.org/x/oauth2"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/crypto"
	"github.com/fabsau/sweeparr/internal/db"
)

type OIDCSettings struct {
	Enabled        bool     `json:"enabled"`
	Issuer         string   `json:"issuer"`
	ClientID       string   `json:"client_id"`
	HasSecret      bool     `json:"has_client_secret"`
	RedirectURL    string   `json:"redirect_url"`
	AutoCreate     bool     `json:"auto_create"`
	GroupsClaim    string   `json:"groups_claim"`
	AdminGroups    []string `json:"admin_groups"`
	OperatorGroups []string `json:"operator_groups"`
	ViewerGroups   []string `json:"viewer_groups"`
	Configured     bool     `json:"configured"`
	EnvManaged     bool     `json:"env_managed"`
}

type storedOIDC struct {
	Enabled         *bool    `json:"enabled,omitempty"`
	Issuer          string   `json:"issuer"`
	ClientID        string   `json:"client_id"`
	ClientSecretEnc string   `json:"client_secret_enc"`
	RedirectURL     string   `json:"redirect_url"`
	AutoCreate      bool     `json:"auto_create"`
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
	secret, _ := crypto.Decrypt(s.cfg.MasterKey, stored.ClientSecretEnc)
	cfg := stored.config(secret)
	enabled := cfg.OIDCEnabled()
	if stored.Enabled != nil {
		enabled = *stored.Enabled
	}
	s.oidcSettings, s.oidcEnabled = cfg, enabled
	if err := s.applyOIDCConfig(cfg, enabled, nil); err != nil {
		slog.Warn("failed to initialize stored OIDC provider", "error", err)
	}
}

func (stored storedOIDC) config(secret string) config.EnvConfig {
	claim := strings.TrimSpace(stored.GroupsClaim)
	if claim == "" {
		claim = "groups"
	}
	return config.EnvConfig{
		OIDCIssuer:         strings.TrimSpace(stored.Issuer),
		OIDCClientID:       strings.TrimSpace(stored.ClientID),
		OIDCClientSecret:   secret,
		OIDCRedirectURL:    strings.TrimSpace(stored.RedirectURL),
		OIDCAutoCreate:     stored.AutoCreate,
		OIDCGroupsClaim:    claim,
		OIDCAdminGroups:    stored.AdminGroups,
		OIDCOperatorGroups: stored.OperatorGroups,
		OIDCViewerGroups:   stored.ViewerGroups,
	}
}

func (s *Service) applyOIDCConfig(cfg config.EnvConfig, enabled bool, persist func() error) error {
	var verifier *oidc.IDTokenVerifier
	var oauth *oauth2.Config
	if enabled {
		if !cfg.OIDCEnabled() {
			return errors.New("OIDC sign-in requires an issuer, client ID, client secret, and callback URL")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		provider, err := discoverOIDCProvider(ctx, cfg.OIDCIssuer)
		if err != nil {
			return err
		}
		verifier = provider.Verifier(&oidc.Config{ClientID: cfg.OIDCClientID})
		oauth = &oauth2.Config{
			ClientID:     cfg.OIDCClientID,
			ClientSecret: cfg.OIDCClientSecret,
			RedirectURL:  cfg.OIDCRedirectURL,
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

func (s *Service) GetOIDCSettings() OIDCSettings {
	s.mu.Lock()
	defer s.mu.Unlock()
	return OIDCSettings{
		Enabled:        s.oidcEnabled,
		Issuer:         s.oidcSettings.OIDCIssuer,
		ClientID:       s.oidcSettings.OIDCClientID,
		HasSecret:      s.oidcSettings.OIDCClientSecret != "",
		RedirectURL:    s.oidcSettings.OIDCRedirectURL,
		AutoCreate:     s.oidcSettings.OIDCAutoCreate,
		GroupsClaim:    s.oidcSettings.OIDCGroupsClaim,
		AdminGroups:    s.oidcSettings.OIDCAdminGroups,
		OperatorGroups: s.oidcSettings.OIDCOperatorGroups,
		ViewerGroups:   s.oidcSettings.OIDCViewerGroups,
		Configured:     s.oauthCfg != nil && s.oidcVer != nil,
		EnvManaged:     s.oidcManaged,
	}
}

func (s *Service) UpdateOIDCSettings(enabled bool, issuer, clientID, clientSecret, redirectURL string, autoCreate bool, groupsClaim string, adminGroups, operatorGroups, viewerGroups []string) error {
	if s.oidcManaged || s.cfg.DemoMode {
		return errors.New("OIDC settings are managed outside this page")
	}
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
	existingSecret := s.oidcSettings.OIDCClientSecret
	existingIssuer := s.oidcSettings.OIDCIssuer
	s.mu.Unlock()
	// Keep the stored identity namespace when the only edit is a terminal slash.
	if existingIssuer != "" && strings.TrimSuffix(issuer, "/") == strings.TrimSuffix(existingIssuer, "/") {
		issuer = existingIssuer
	}
	secToSave := strings.TrimSpace(clientSecret)
	if secToSave == "" {
		secToSave = existingSecret
	}
	encSec := ""
	if secToSave != "" {
		var err error
		encSec, err = crypto.Encrypt(s.cfg.MasterKey, secToSave)
		if err != nil {
			return err
		}
	}
	st := storedOIDC{
		Enabled:         &enabled,
		Issuer:          issuer,
		ClientID:        config.SanitizeText(clientID, 256),
		ClientSecretEnc: encSec,
		RedirectURL:     redirectURL,
		AutoCreate:      autoCreate,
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
	if strings.TrimSpace(userID) == "" {
		return "", errors.New("user ID is required")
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
		Sub               string `json:"sub"`
		Email             string `json:"email"`
		PreferredUsername string `json:"preferred_username"`
		Name              string `json:"name"`
	}
	if err := idToken.Claims(&claims); err != nil {
		return nil, "", false, false, err
	}

	// Account-linking flow for an already signed-in Sweeparr user
	if st.LinkUserID != "" {
		existing, err := s.db.GetUserByOIDC(cfg.OIDCIssuer, claims.Sub)
		if err != nil {
			return nil, "", true, false, err
		}
		if existing != nil && existing.ID != st.LinkUserID {
			return nil, "", true, false, errors.New("this OIDC identity is already linked to another user")
		}
		if err := s.db.LinkUserOIDC(st.LinkUserID, cfg.OIDCIssuer, claims.Sub); err != nil {
			return nil, "", true, false, err
		}
		u, err := s.db.GetUserByID(st.LinkUserID)
		return u, "", true, false, err
	}

	var rawClaims map[string]any
	_ = idToken.Claims(&rawClaims)
	groups := ExtractClaimsGroups(rawClaims, cfg.OIDCGroupsClaim)
	mappedRole, allowed := cfg.EvaluateOIDCRole(groups)
	if !allowed {
		slog.Warn("oidc login denied by group policy", "username", claims.PreferredUsername, "groups", groups)
		return nil, "", false, false, errors.New("user is not a member of any authorized OIDC group")
	}

	u, err := s.db.GetUserByOIDC(cfg.OIDCIssuer, claims.Sub)
	if err != nil {
		return nil, "", false, false, err
	}
	if u == nil {
		if !cfg.OIDCAutoCreate {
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
			OIDCIssuer:       cfg.OIDCIssuer,
			CreatedAt:        time.Now().Unix(),
		}
		if err := s.db.CreateUser(newUser); err != nil {
			return nil, "", false, false, err
		}
		u = &newUser
	} else if u.Role != mappedRole {
		_ = s.db.UpdateUserRole(u.ID, mappedRole)
		u.Role = mappedRole
	}
	rawTok, _, err := s.issueSession(u.ID, "", ip...)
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
