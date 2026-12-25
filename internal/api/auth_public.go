package api

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"github.com/fabsau/sweeparr/internal/auth"
	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/demo"
	"github.com/fabsau/sweeparr/internal/engine"
	"github.com/go-chi/chi/v5"
	"log/slog"
	"net/http"
	"net/url"
)

func registerAuthPublicRoutes(r chi.Router, database *db.DB, authSvc *auth.Service, mgr *engine.Manager, authLimiter *ipRateLimiter) {
	r.Get("/api/auth/status", func(w http.ResponseWriter, r *http.Request) {
		needsSetup, _ := authSvc.NeedsSetup()
		u, _, _, _, mfaPending, _ := authSvc.Authenticate(r)
		var credentials map[string]any
		if env := authSvc.Env(); env.DemoMode {
			credentials = map[string]any{"accounts": demo.Credentials(database)}
			if !env.DemoResetAt.IsZero() {
				credentials["reset_at"] = env.DemoResetAt.Unix()
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"demo_credentials":      credentials,
			"needs_setup":           needsSetup,
			"authenticated":         u != nil && !mfaPending,
			"mfa_pending":           mfaPending,
			"mfa_passkey":           mfaPending && authSvc.CanVerifyLoginPasskey(r),
			"mfa_totp":              mfaPending && authSvc.CanVerifyLoginTOTP(r),
			"oidc_enabled":          authSvc.OIDCConfigured(),
			"authentication_policy": authSvc.AuthenticationPolicy(),
			"user":                  u,
		})
	})

	r.With(authLimiter.Middleware).Post("/api/auth/setup", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Username        string `json:"username"`
			Password        string `json:"password"`
			DisplayName     string `json:"display_name"`
			NumberLocale    string `json:"number_locale"`
			DateTimeLocale  string `json:"datetime_locale"`
			TimeFormat      string `json:"time_format"`
			DefaultPageSize int    `json:"default_page_size"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		req.Username = config.SanitizeText(req.Username, 64)
		req.DisplayName = config.SanitizeText(req.DisplayName, 128)
		if err := config.ValidateUsername(req.Username); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if len(req.Password) > 256 {
			writeErr(w, http.StatusBadRequest, "Password exceeds maximum length")
			return
		}
		u, tok, err := authSvc.SetupAdmin(req.Username, req.Password, req.DisplayName, clientIP(r), r.UserAgent())
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if req.NumberLocale != "" || req.DateTimeLocale != "" || req.TimeFormat != "" || req.DefaultPageSize > 0 {
			prefs := getDisplayPreferences(database)
			if req.NumberLocale != "" {
				prefs.NumberLocale = req.NumberLocale
			}
			if req.DateTimeLocale != "" {
				prefs.DateTimeLocale = req.DateTimeLocale
			}
			if req.TimeFormat != "" {
				prefs.TimeFormat = req.TimeFormat
			}
			if req.DefaultPageSize > 0 {
				prefs.DefaultPageSize = req.DefaultPageSize
			}
			_, _ = saveDisplayPreferences(database, prefs)
		}
		authSvc.SetSessionCookie(w, r, tok, false)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "user": u})
	})

	r.With(authLimiter.Middleware).Post("/api/auth/recover", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Username string `json:"username"`
			Password string `json:"password"`
			Code     string `json:"code"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		token, err := authSvc.LoginRecovery(req.Username, req.Password, req.Code, r)
		if err != nil {
			writeErr(w, http.StatusUnauthorized, err.Error())
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		authSvc.SetSessionCookie(w, r, token, false)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	r.With(authLimiter.Middleware).Post("/api/auth/login", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Username   string `json:"username"`
			Password   string `json:"password"`
			RememberMe bool   `json:"remember_me"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		req.Username = config.SanitizeText(req.Username, 64)
		if len(req.Password) > 256 {
			writeErr(w, http.StatusUnauthorized, "Authentication failed")
			return
		}
		u, tok, mfaPending, err := authSvc.LoginPassword(req.Username, req.Password, clientIP(r), r.UserAgent())
		if err != nil {
			writeErr(w, http.StatusUnauthorized, "Authentication failed")
			return
		}
		authSvc.SetSessionCookie(w, r, tok, req.RememberMe)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "mfa_pending": mfaPending, "user": u})
	})

	r.With(authLimiter.Middleware).Post("/api/auth/mfa/verify", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Code string `json:"code"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		u, err := authSvc.VerifyLoginTOTP(r, req.Code)
		if err != nil {
			writeErr(w, http.StatusUnauthorized, "Authentication failed")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "user": u})
	})

	r.With(authLimiter.Middleware).Post("/api/auth/passkey/mfa/begin", func(w http.ResponseWriter, r *http.Request) {
		options, id, err := authSvc.BeginLoginPasskeyMFA(r)
		if err != nil {
			writeErr(w, http.StatusUnauthorized, "Authentication failed")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"options": options, "challenge_id": id})
	})

	r.With(authLimiter.Middleware).Post("/api/auth/passkey/mfa/finish", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ChallengeID string          `json:"challenge_id"`
			Assertion   json.RawMessage `json:"assertion"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		if err := authSvc.FinishLoginPasskeyMFA(r, req.ChallengeID, req.Assertion); err != nil {
			writeErr(w, http.StatusUnauthorized, "Authentication failed")
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})

	r.With(authLimiter.Middleware).Post("/api/auth/passkey/login/begin", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Username string `json:"username"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		options, cid, err := authSvc.BeginPasskeyLogin(req.Username)
		if err != nil {
			writeErr(w, http.StatusUnauthorized, "Authentication failed")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"options": options, "challenge_id": cid})
	})

	r.With(authLimiter.Middleware).Post("/api/auth/passkey/login/finish", func(w http.ResponseWriter, r *http.Request) {
		cid := r.URL.Query().Get("challenge_id")
		u, tok, err := authSvc.FinishPasskeyLogin(cid, r)
		if err != nil {
			writeErr(w, http.StatusUnauthorized, "Authentication failed")
			return
		}
		authSvc.SetSessionCookie(w, r, tok, r.URL.Query().Get("remember_me") == "true")
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "user": u})
	})

	r.With(authLimiter.Middleware).Get("/api/auth/oidc/login", func(w http.ResponseWriter, r *http.Request) {
		u, err := authSvc.BeginOIDCLogin(r.URL.Query().Get("remember_me") == "true")
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		setOIDCStateCookie(w, r, u)
		http.Redirect(w, r, u, http.StatusFound) //nolint:gosec // redirect URL generated by configured OIDC provider
	})

	r.With(authLimiter.Middleware).Get("/api/auth/oidc/callback", func(w http.ResponseWriter, r *http.Request) {
		state := r.URL.Query().Get("state")
		cookie, cookieErr := r.Cookie("sweeparr_oidc_state")
		if cookieErr != nil || state == "" || subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(state)) != 1 {
			writeErr(w, http.StatusUnauthorized, "SSO flow does not belong to this browser")
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "sweeparr_oidc_state", Value: "", Path: "/api/auth/oidc", MaxAge: -1, HttpOnly: true, Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https", SameSite: http.SameSiteLaxMode})
		purpose, validationErr := authSvc.ValidateOIDCBrowser(state, r)
		if validationErr != nil {
			writeErr(w, http.StatusUnauthorized, validationErr.Error())
			return
		}
		if r.URL.Query().Get("error") != "" {
			authSvc.CancelOIDCFlow(state)
			if purpose != "login" {
				http.Redirect(w, r, "/account?oidc_error="+url.QueryEscape("SSO was cancelled or rejected by the provider"), http.StatusFound)
			} else {
				http.Redirect(w, r, "/?auth_error=1", http.StatusFound)
			}
			return
		}

		_, tok, linked, remember, err := authSvc.HandleOIDCCallback(r.Context(), r.URL.Query().Get("state"), r.URL.Query().Get("code"), clientIP(r), r.UserAgent())
		if err != nil {
			slog.Warn("oidc callback authentication failed", "error", err, "remote_ip", clientIP(r))
			if errors.Is(err, auth.ErrOIDCEmailMatch) {
				http.Redirect(w, r, "/account?oidc_account_match=1", http.StatusFound)
				return
			}
			if purpose != "login" {
				http.Redirect(w, r, "/account?oidc_error="+url.QueryEscape(err.Error()), http.StatusFound)
				return
			}
			http.Redirect(w, r, "/?auth_error=SSO+authentication+failed", http.StatusFound)
			return
		}
		if purpose == "reauth" {
			http.Redirect(w, r, "/account?security_verified=1", http.StatusFound)
			return
		}
		if linked {
			http.Redirect(w, r, "/account?oidc_linked=1", http.StatusFound)
			return
		}
		authSvc.SetSessionCookie(w, r, tok, remember)
		http.Redirect(w, r, "/", http.StatusFound)
	})

	r.Post("/api/auth/logout", func(w http.ResponseWriter, r *http.Request) {
		authSvc.ClearSessionCookie(w, r)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

}
