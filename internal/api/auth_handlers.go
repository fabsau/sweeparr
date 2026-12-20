package api

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/fabsau/sweeparr/internal/auth"
	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/demo"
	"github.com/fabsau/sweeparr/internal/engine"
)

func readExternalProxyAuthOrigins(database *db.DB) []string {
	if database == nil {
		return nil
	}
	raw := database.GetAppSetting("external_proxy_auth_origins")
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var parsed []string
	if json.Unmarshal([]byte(raw), &parsed) != nil {
		return nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(parsed))
	for _, entry := range parsed {
		origin, err := config.ValidateOrigin(entry)
		if err != nil || seen[origin] {
			continue
		}
		seen[origin] = true
		out = append(out, origin)
	}
	return out
}

func getDisplayPreferences(database *db.DB) config.DisplayPreferences {
	prefs := config.DefaultDisplayPreferences()
	if database == nil {
		return prefs
	}
	if raw := strings.TrimSpace(database.GetAppSetting("display_preferences")); raw != "" {
		_ = json.Unmarshal([]byte(raw), &prefs)
	}
	return config.SanitizeDisplayPreferences(prefs)
}

func saveDisplayPreferences(database *db.DB, prefs config.DisplayPreferences) (config.DisplayPreferences, error) {
	clean := config.SanitizeDisplayPreferences(prefs)
	b, err := json.Marshal(clean)
	if err != nil {
		return clean, err
	}
	if err := database.SetAppSetting("display_preferences", string(b)); err != nil {
		return clean, err
	}
	return clean, nil
}

func registerAuthRoutes(r chi.Router, database *db.DB, authSvc *auth.Service, mgr *engine.Manager, authLimiter *ipRateLimiter) {
	// --- Public Auth Endpoints ---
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
		http.Redirect(w, r, u, http.StatusFound)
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

	// --- Authenticated Account & Security Routes ---
	r.Group(func(r chi.Router) {
		r.Use(authSvc.RequireSession)

		r.Get("/api/auth/me", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, http.StatusOK, map[string]any{"user": auth.UserFromContext(r.Context())})
		})

		r.Patch("/api/auth/profile", func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				Username    *string `json:"username"`
				DisplayName *string `json:"display_name"`
				Email       *string `json:"email"`
			}
			decoder := json.NewDecoder(r.Body)
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&req); err != nil {
				writeErr(w, http.StatusBadRequest, "Only username, display name and email can be updated")
				return
			}
			updated, err := authSvc.UpdateProfile(auth.UserFromContext(r.Context()).ID, req.Username, req.DisplayName, req.Email, r)
			if err != nil {
				status := http.StatusBadRequest
				if errors.Is(err, auth.ErrIdentityVerificationRequired) {
					status = http.StatusForbidden
				}
				writeErr(w, status, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"user": updated})
		})

		r.Get("/api/auth/oidc/link", func(w http.ResponseWriter, r *http.Request) {
			u := auth.UserFromContext(r.Context())
			if err := authSvc.RequireRecentVerification(r); err != nil {
				writeErr(w, http.StatusForbidden, err.Error())
				return
			}
			redir, err := authSvc.BeginOIDCLink(u.ID)
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}

			if err := authSvc.BindOIDCFlow(redir, r, false); err != nil {
				writeErr(w, http.StatusForbidden, err.Error())
				return
			}
			setOIDCStateCookie(w, r, redir)
			http.Redirect(w, r, redir, http.StatusFound)
		})

		r.Delete("/api/auth/oidc/link", func(w http.ResponseWriter, r *http.Request) {
			user := auth.UserFromContext(r.Context())
			if err := authSvc.RequireRecentVerification(r); err != nil {
				writeErr(w, http.StatusForbidden, err.Error())
				return
			}
			if !user.PasswordSignInAllowed && !user.PasskeySignInAllowed {
				writeErr(w, http.StatusBadRequest, "Add an allowed password or passkey before unlinking SSO")
				return
			}
			if err := database.RevokeUserOIDC(user.ID); err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			authSvc.ClearSessionCookie(w, r)
			writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		})

		r.Get("/api/auth/oidc/reauth", func(w http.ResponseWriter, r *http.Request) {
			target, err := authSvc.BeginOIDCReauthentication(auth.UserFromContext(r.Context()), r)
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			setOIDCStateCookie(w, r, target)
			http.Redirect(w, r, target, http.StatusFound)
		})
		r.Get("/api/auth/recovery-codes", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			count, err := database.RecoveryCodeCount(auth.UserFromContext(r.Context()).ID)
			if err != nil {
				writeErr(w, http.StatusInternalServerError, "Could not read recovery status")
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"remaining": count})
		})
		r.With(authLimiter.Middleware).Post("/api/auth/recovery-codes", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			codes, err := authSvc.GenerateRecoveryCodes(auth.UserFromContext(r.Context()), r)
			if err != nil {
				writeErr(w, http.StatusForbidden, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"codes": codes})
		})

		r.Get("/api/auth/verification", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, http.StatusOK, map[string]any{"verified": authSvc.RequireRecentVerification(r) == nil})
		})

		r.With(authLimiter.Middleware).Post("/api/auth/reauth", func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				Password  string          `json:"password"`
				Code      string          `json:"mfa_code"`
				ID        string          `json:"passkey_challenge_id"`
				Assertion json.RawMessage `json:"passkey_assertion"`
			}
			if !decodeJSON(w, r, &req) {
				return
			}
			if len(req.Password) > 256 {
				writeErr(w, http.StatusBadRequest, "Password exceeds maximum length")
				return
			}
			if err := authSvc.Reauthenticate(auth.UserFromContext(r.Context()), req.Password, req.Code, req.ID, req.Assertion, r); err != nil {
				writeErr(w, http.StatusForbidden, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		})

		r.With(authLimiter.Middleware).Post("/api/auth/password", func(w http.ResponseWriter, r *http.Request) {
			u := auth.UserFromContext(r.Context())
			var req struct {
				NewPassword string `json:"new_password"`
			}
			if !decodeJSON(w, r, &req) {
				return
			}
			if err := authSvc.ChangePassword(u.ID, req.NewPassword, r); err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}

			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		})

		r.Get("/api/auth/mfa", func(w http.ResponseWriter, r *http.Request) {
			u := auth.UserFromContext(r.Context())
			list, err := database.ListUserMFA(u.ID)
			if err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"mfa_keys": list})
		})

		r.Post("/api/auth/mfa/enroll", func(w http.ResponseWriter, r *http.Request) {
			u := auth.UserFromContext(r.Context())
			if err := authSvc.RequireRecentVerification(r); err != nil {
				writeErr(w, http.StatusForbidden, err.Error())
				return
			}
			secret, uri, err := authSvc.BeginTOTPEnroll(u)
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"secret": secret, "otpauth_url": uri})
		})

		r.With(authLimiter.Middleware).Post("/api/auth/mfa/confirm", func(w http.ResponseWriter, r *http.Request) {
			u := auth.UserFromContext(r.Context())
			var req struct {
				Name string `json:"name"`
				Code string `json:"code"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if err := authSvc.RequireRecentVerification(r); err != nil {
				writeErr(w, http.StatusForbidden, err.Error())
				return
			}
			rec, err := authSvc.ConfirmTOTPEnroll(u, config.SanitizeText(req.Name, 64), config.SanitizeText(req.Code, 16))
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "mfa": rec})
		})

		r.Patch("/api/auth/mfa/{id}", func(w http.ResponseWriter, r *http.Request) {
			u := auth.UserFromContext(r.Context())
			var req struct {
				Name string `json:"name"`
			}
			if !decodeJSON(w, r, &req) {
				return
			}
			if err := database.RenameUserMFA(u.ID, chi.URLParam(r, "id"), config.SanitizeText(req.Name, 64)); err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		})

		r.With(authLimiter.Middleware).Delete("/api/auth/mfa/{id}", func(w http.ResponseWriter, r *http.Request) {
			u := auth.UserFromContext(r.Context())
			mfas, _ := database.ListUserMFA(u.ID)
			if !u.CanRemoveLastTOTP && len(mfas) <= 1 {
				writeErr(w, http.StatusBadRequest, "MFA is required by your administrator and cannot be removed")
				return
			}
			if err := authSvc.RequireRecentVerification(r); err != nil {
				writeErr(w, http.StatusForbidden, err.Error())
				return
			}

			if err := database.DeleteUserMFA(u.ID, chi.URLParam(r, "id")); err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		})

		r.Post("/api/auth/passkey/stepup/begin", func(w http.ResponseWriter, r *http.Request) {
			u := auth.UserFromContext(r.Context())
			opts, cid, err := authSvc.BeginPasskeyStepUp(u)
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"options": opts, "challenge_id": cid})
		})

		r.Get("/api/auth/passkeys", func(w http.ResponseWriter, r *http.Request) {
			u := auth.UserFromContext(r.Context())
			list, err := database.ListPasskeysByUser(u.ID)
			if err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"passkeys": list})
		})

		r.Post("/api/auth/passkey/register/begin", func(w http.ResponseWriter, r *http.Request) {
			u := auth.UserFromContext(r.Context())
			var req struct {
				Label string `json:"label"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if err := authSvc.RequireRecentVerification(r); err != nil {
				writeErr(w, http.StatusForbidden, err.Error())
				return
			}
			opts, cid, err := authSvc.BeginPasskeyRegister(u, config.SanitizeText(req.Label, 64))
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"options": opts, "challenge_id": cid})
		})

		r.Post("/api/auth/passkey/register/finish", func(w http.ResponseWriter, r *http.Request) {
			u := auth.UserFromContext(r.Context())
			cid := r.URL.Query().Get("challenge_id")
			if err := authSvc.RequireRecentVerification(r); err != nil {
				writeErr(w, http.StatusForbidden, err.Error())
				return
			}
			if err := authSvc.FinishPasskeyRegister(u, cid, r); err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		})

		r.Patch("/api/auth/passkeys/{id}", func(w http.ResponseWriter, r *http.Request) {
			u := auth.UserFromContext(r.Context())
			var req struct {
				Label string `json:"label"`
			}
			if !decodeJSON(w, r, &req) {
				return
			}
			if err := database.RenamePasskey(u.ID, chi.URLParam(r, "id"), config.SanitizeText(req.Label, 64)); err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		})

		r.With(authLimiter.Middleware).Delete("/api/auth/passkeys/{id}", func(w http.ResponseWriter, r *http.Request) {
			u := auth.UserFromContext(r.Context())
			pks, _ := database.ListPasskeysByUser(u.ID)
			if !u.CanRemoveLastPasskey && len(pks) <= 1 {
				writeErr(w, http.StatusBadRequest, "Cannot remove your only Passkey while password login is disabled")
				return
			}
			if u.RequirePasskey && len(pks) <= 1 {
				writeErr(w, http.StatusBadRequest, "Passkey is required by your administrator and cannot be removed")
				return
			}
			if err := authSvc.RequireRecentVerification(r); err != nil {
				writeErr(w, http.StatusForbidden, err.Error())
				return
			}

			if err := database.DeletePasskey(u.ID, chi.URLParam(r, "id")); err != nil {
				writeErr(w, http.StatusConflict, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		})

		// API Keys
		r.Get("/api/api-keys", func(w http.ResponseWriter, r *http.Request) {
			u := auth.UserFromContext(r.Context())
			var keys []db.APIKey
			var err error
			if u.Role == auth.RoleAdmin {
				keys, err = database.ListAllAPIKeys()
			} else {
				keys, err = database.ListAPIKeys(u.ID)
			}
			if err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"api_keys": keys})
		})

		r.Post("/api/api-keys", func(w http.ResponseWriter, r *http.Request) {
			u := auth.UserFromContext(r.Context())
			if u.Role != auth.RoleAdmin && !u.CanCreateAPIKeys {
				writeErr(w, http.StatusForbidden, "API key creation is disabled for your account")
				return
			}
			var req struct {
				Name             string              `json:"name"`
				Scopes           []string            `json:"scopes"`
				AllowedServers   []string            `json:"allowed_servers"`
				AllowedLibraries []string            `json:"allowed_libraries"`
				LibraryGrants    []auth.LibraryGrant `json:"library_grants"`
				ExpiresInDays    int                 `json:"expires_in_days"`
			}
			if !decodeJSON(w, r, &req) {
				return
			}
			for i, scope := range req.Scopes {
				scope = strings.ToLower(strings.TrimSpace(scope))
				if !auth.HasScope(r.Context(), scope) {
					writeErr(w, http.StatusForbidden, "Cannot grant API key access beyond your permissions")
					return
				}
				req.Scopes[i] = scope
			}
			cleanServers := make([]string, 0, len(req.AllowedServers))
			seen := map[string]bool{}
			for _, raw := range req.AllowedServers {
				s := config.SanitizeText(raw, 64)
				if s == "" || s == "*" || seen[s] {
					continue
				}
				if err := config.ValidateServerID(s); err != nil {
					writeErr(w, http.StatusBadRequest, err.Error())
					return
				}
				if !auth.CanAccessServer(u, s) {
					writeErr(w, http.StatusForbidden, "Cannot grant API key access to a server you do not have access to")
					return
				}
				seen[s] = true
				cleanServers = append(cleanServers, s)
			}
			if len(req.LibraryGrants) > 256 || (len(req.LibraryGrants) > 0 && len(req.AllowedLibraries) > 0) {
				writeErr(w, http.StatusBadRequest, "Use either library grants or legacy library scopes")
				return
			}
			for i := range req.LibraryGrants {
				grant := &req.LibraryGrants[i]
				grant.Library = config.SanitizeText(grant.Library, 128)
				if grant.Library == "" || config.ValidateServerID(grant.ServerID) != nil ||
					!auth.CanAccessServer(u, grant.ServerID) || (len(cleanServers) > 0 && !seen[grant.ServerID]) {
					writeErr(w, http.StatusBadRequest, "A library grant must refer to an allowed server and a library name")
					return
				}
			}
			var expiresAt int64
			if req.ExpiresInDays > 0 {
				if req.ExpiresInDays > 3650 {
					req.ExpiresInDays = 3650
				}
				expiresAt = time.Now().Add(time.Duration(req.ExpiresInDays) * 24 * time.Hour).Unix()
			}
			raw, rec, err := authSvc.CreateScopedAPIKey(u.ID, config.SanitizeText(req.Name, 64), req.Scopes, cleanServers, req.AllowedLibraries, req.LibraryGrants, expiresAt)
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			database.AddEventUser("", "info", "config", u.Username, "Created API key: "+rec.Name)
			writeJSON(w, http.StatusCreated, map[string]any{"api_key": raw, "record": rec})
		})

		r.Patch("/api/api-keys/{id}", func(w http.ResponseWriter, r *http.Request) {
			u := auth.UserFromContext(r.Context())
			var req struct {
				Name string `json:"name"`
			}
			if !decodeJSON(w, r, &req) {
				return
			}
			name := config.SanitizeText(req.Name, 64)
			if name == "" {
				writeErr(w, http.StatusBadRequest, "API key name is required")
				return
			}
			if err := database.RenameAPIKey(chi.URLParam(r, "id"), u.ID, u.Role == auth.RoleAdmin, name); err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		})

		r.Delete("/api/api-keys/{id}", func(w http.ResponseWriter, r *http.Request) {
			u := auth.UserFromContext(r.Context())
			if u.Role == auth.RoleAdmin {
				_ = database.DeleteAPIKeyByID(chi.URLParam(r, "id"))
			} else {
				_ = database.DeleteAPIKey(u.ID, chi.URLParam(r, "id"))
			}
			database.AddEventUser("", "info", "config", u.Username, "Revoked API key")
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		})
	})

	r.With(authSvc.RequireSessionOrAPIKey("read")).Get("/api/preferences", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"preferences": getDisplayPreferences(database)})
	})

	// --- Admin User & Server Management ---
	r.Group(func(r chi.Router) {
		r.Use(authSvc.RequireSessionOrAPIKey("admin"))
		r.Use(authSvc.RequireSecurityVerification)

		r.Put("/api/preferences", func(w http.ResponseWriter, r *http.Request) {
			me := auth.UserFromContext(r.Context())
			var req config.DisplayPreferences
			if !decodeJSON(w, r, &req) {
				return
			}
			saved, err := saveDisplayPreferences(database, req)
			if err != nil {
				writeErr(w, http.StatusInternalServerError, "Could not save preferences")
				return
			}
			database.AddEventUser("", "info", "config", me.Username, "Updated display preferences")
			writeJSON(w, http.StatusOK, map[string]any{"preferences": saved})
		})

		r.Get("/api/admin/authentication-policy", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, http.StatusOK, authSvc.AuthenticationPolicy())
		})
		r.With(authSvc.RequireSession).Patch("/api/admin/authentication-policy", func(w http.ResponseWriter, r *http.Request) {
			var patch map[string]bool
			if !decodeJSON(w, r, &patch) {
				return
			}
			if err := authSvc.PatchAuthenticationPolicy(patch, r); err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			database.AddEventUser("", "info", "config", auth.UserFromContext(r.Context()).Username, "Updated authentication policy")
			writeJSON(w, http.StatusOK, authSvc.AuthenticationPolicy())
		})

		r.Get("/api/users", func(w http.ResponseWriter, r *http.Request) {
			users, err := database.ListUsers()
			if err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			for i := range users {
				effective := authSvc.EffectiveUser(&users[i])
				users[i].OIDCSignInAvailable = effective.OIDCSignInAvailable
				users[i].PasswordSignInAllowed = effective.PasswordSignInAllowed
				users[i].PasskeySignInAllowed = effective.PasskeySignInAllowed
			}
			writeJSON(w, http.StatusOK, map[string]any{"users": users})
		})

		r.Post("/api/users", func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				Username         string   `json:"username"`
				Password         string   `json:"password"`
				DisplayName      string   `json:"display_name"`
				Email            string   `json:"email"`
				Role             string   `json:"role"`
				AllowedServers   []string `json:"allowed_servers"`
				CanCreateAPIKeys *bool    `json:"can_create_api_keys"`
				RequireMFA       bool     `json:"require_mfa"`
				RequirePasskey   bool     `json:"require_passkey"`
			}
			if !decodeJSON(w, r, &req) {
				return
			}
			req.Username = config.SanitizeText(req.Username, 64)
			req.DisplayName = config.SanitizeText(req.DisplayName, 128)
			req.Email = config.SanitizeText(req.Email, 254)
			if err := config.ValidateUsername(req.Username); err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			if len(req.Password) > 256 {
				writeErr(w, http.StatusBadRequest, "Password exceeds maximum length")
				return
			}
			u, err := authSvc.CreateUser(req.Username, req.Password, req.DisplayName, req.Email, req.Role, auth.UserOptions{AllowedServers: req.AllowedServers, CanCreateAPIKeys: req.CanCreateAPIKeys, RequireMFA: req.RequireMFA, RequirePasskey: req.RequirePasskey})
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusCreated, map[string]any{"user": u})
		})

		r.Post("/api/users/{id}/password", func(w http.ResponseWriter, r *http.Request) {
			target := chi.URLParam(r, "id")
			var req struct {
				Password   string `json:"password"`
				MustChange bool   `json:"must_change"`
			}
			if !decodeJSON(w, r, &req) {
				return
			}
			if len(req.Password) > 256 {
				writeErr(w, http.StatusBadRequest, "Password exceeds maximum length")
				return
			}
			if err := authSvc.AdminSetPassword(target, req.Password, req.MustChange); err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "must_change": req.MustChange})
		})

		r.Post("/api/users/{id}/reset-auth", func(w http.ResponseWriter, r *http.Request) {
			target := chi.URLParam(r, "id")
			var req struct {
				MFA      bool `json:"mfa"`
				Passkeys bool `json:"passkeys"`
			}
			if !decodeJSON(w, r, &req) {
				return
			}
			if u, err := database.GetUserByID(target); err != nil || u == nil {
				writeErr(w, http.StatusNotFound, "User not found")
				return
			}
			targetUser, _ := database.GetUserByID(target)
			targetUser = authSvc.EffectiveUser(targetUser)
			if req.Passkeys && targetUser.PasskeyCount > 0 && !authSvc.CanRecoverWithoutPasskeys(targetUser) {
				writeErr(w, http.StatusBadRequest, "Set an allowed recovery method before resetting passkeys")
				return
			}

			if err := database.ResetUserAuthentication(target, req.MFA, req.Passkeys); err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}

			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		})

		r.Get("/api/users/{id}/sessions", func(w http.ResponseWriter, r *http.Request) {
			sessions, err := database.ListActiveUserSessions(chi.URLParam(r, "id"))
			if err != nil {
				writeErr(w, http.StatusInternalServerError, "Could not read active sessions")
				return
			}
			if authSvc.Env().DemoMode {
				sessions = demo.MaskSessions(sessions)
			}
			writeJSON(w, http.StatusOK, map[string]any{"sessions": sessions})
		})

		r.Delete("/api/users/{id}/sessions/{sessionID}", func(w http.ResponseWriter, r *http.Request) {
			deleted, err := database.DeleteUserSession(chi.URLParam(r, "id"), chi.URLParam(r, "sessionID"))
			if err != nil {
				writeErr(w, http.StatusInternalServerError, "Could not revoke session")
				return
			}
			if !deleted {
				writeErr(w, http.StatusNotFound, "Session not found")
				return
			}
			database.AddEventUser("", "info", "config", auth.UserFromContext(r.Context()).Username, "Revoked a user session")
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		})

		r.Post("/api/users/{id}/kill-sessions", func(w http.ResponseWriter, r *http.Request) {
			me := auth.UserFromContext(r.Context())
			target := chi.URLParam(r, "id")
			if err := database.DeleteUserSessions(target); err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			database.AddEventUser("", "info", "config", me.Username, "Terminated active sessions for user "+target)
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		})

		r.Delete("/api/users/{id}/api-keys", func(w http.ResponseWriter, r *http.Request) {
			me := auth.UserFromContext(r.Context())
			target := chi.URLParam(r, "id")
			if err := database.DeleteUserAPIKeys(target); err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			database.AddEventUser("", "info", "config", me.Username, "Revoked all API keys for user "+target)
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		})

		r.Post("/api/users/{id}/revoke-oidc", func(w http.ResponseWriter, r *http.Request) {
			me := auth.UserFromContext(r.Context())
			target := chi.URLParam(r, "id")
			targetUser, err := database.GetUserByID(target)
			if err != nil || targetUser == nil {
				writeErr(w, http.StatusNotFound, "User not found")
				return
			}
			effective := authSvc.EffectiveUser(targetUser)
			if !effective.HasPassword && !effective.PasskeySignInAllowed {
				writeErr(w, http.StatusBadRequest, "This would remove the last usable sign-in method")
				return
			}

			if err := database.RevokeUserOIDC(target); err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			database.AddEventUser("", "info", "config", me.Username, "Revoked OIDC association for user "+target)
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		})

		// Account access updates are validated and saved atomically.
		r.Patch("/api/users/{id}", func(w http.ResponseWriter, r *http.Request) {
			me := auth.UserFromContext(r.Context())
			target := chi.URLParam(r, "id")
			var req struct {
				Role             *string   `json:"role"`
				AllowedServers   *[]string `json:"allowed_servers"`
				CanCreateAPIKeys *bool     `json:"can_create_api_keys"`
				RequireMFA       *bool     `json:"require_mfa"`
				RequirePasskey   *bool     `json:"require_passkey"`
			}
			if !decodeJSON(w, r, &req) {
				return
			}
			u, err := database.GetUserByID(target)
			if err != nil || u == nil {
				writeErr(w, http.StatusNotFound, "User not found")
				return
			}
			if req.Role != nil {
				if me.ID == target && *req.Role != auth.RoleAdmin {
					writeErr(w, http.StatusBadRequest, "Cannot demote yourself")
					return
				}
				if *req.Role != auth.RoleAdmin && *req.Role != auth.RoleOperator && *req.Role != auth.RoleViewer {
					writeErr(w, http.StatusBadRequest, "Invalid role")
					return
				}
				u.Role = *req.Role
			}
			allowed := u.AllowedServers
			if req.AllowedServers != nil {
				allowed = *req.AllowedServers
			}
			clean := make([]string, 0, len(allowed))
			seen := map[string]bool{}
			for _, raw := range allowed {
				s := config.SanitizeText(raw, 64)
				if s == "" || seen[s] {
					continue
				}
				if s != "*" {
					if err := config.ValidateServerID(s); err != nil {
						writeErr(w, http.StatusBadRequest, err.Error())
						return
					}
				}
				seen[s] = true
				clean = append(clean, s)
			}
			if u.Role == auth.RoleAdmin {
				clean = []string{}
			}
			canKeys := u.CanCreateAPIKeys
			if req.CanCreateAPIKeys != nil {
				canKeys = *req.CanCreateAPIKeys
			}
			canKeys = canKeys || u.Role == auth.RoleAdmin
			requireMFA, requirePasskey := u.RequireMFA, u.RequirePasskey
			if req.RequireMFA != nil {
				requireMFA = *req.RequireMFA
			}
			if req.RequirePasskey != nil {
				requirePasskey = *req.RequirePasskey
			}
			if err := database.UpdateUserAccess(target, u.Role, clean, canKeys, requireMFA, requirePasskey); err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}

			database.AddEventUser("", "info", "config", me.Username, "Updated user "+u.Username)
			updated, _ := database.GetUserByID(target)
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "user": updated})
		})

		r.Get("/api/admin/oidc", func(w http.ResponseWriter, r *http.Request) {
			settings := authSvc.GetOIDCSettings()
			if base := resolvePublicBaseURL(r, authSvc.Env()); settings.RedirectURL == "" && base != "" {
				settings.RedirectURL = base + "/api/auth/oidc/callback"
			}
			writeJSON(w, http.StatusOK, settings)
		})

		r.Put("/api/admin/oidc", func(w http.ResponseWriter, r *http.Request) {
			me := auth.UserFromContext(r.Context())
			var req struct {
				Enabled        *bool    `json:"enabled"`
				Issuer         string   `json:"issuer"`
				ClientID       string   `json:"client_id"`
				ClientSecret   string   `json:"client_secret"`
				AutoCreate     bool     `json:"auto_create"`
				EmailMatching  bool     `json:"email_matching"`
				GroupsClaim    string   `json:"groups_claim"`
				AdminGroups    []string `json:"admin_groups"`
				OperatorGroups []string `json:"operator_groups"`
				ViewerGroups   []string `json:"viewer_groups"`
			}
			if !decodeJSON(w, r, &req) {
				return
			}
			enabled := req.Issuer != "" && req.ClientID != ""
			if req.Enabled != nil {
				enabled = *req.Enabled
			}
			redirectURL := authSvc.GetOIDCSettings().RedirectURL
			if redirectURL == "" {
				redirectURL = resolvePublicBaseURL(r, authSvc.Env()) + "/api/auth/oidc/callback"
			}
			if err := authSvc.UpdateOIDCSettings(enabled, req.Issuer, req.ClientID, req.ClientSecret, redirectURL, req.AutoCreate, req.EmailMatching, req.GroupsClaim, req.AdminGroups, req.OperatorGroups, req.ViewerGroups); err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			database.AddEventUser("", "info", "config", me.Username, "Updated OIDC settings")
			writeJSON(w, http.StatusOK, authSvc.GetOIDCSettings())
		})

		r.Post("/api/admin/oidc/test", func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				Issuer string `json:"issuer"`
			}
			if !decodeJSON(w, r, &req) {
				return
			}
			res, err := authSvc.TestOIDCDiscovery(r.Context(), req.Issuer)
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, res)
		})

		r.Get("/api/admin/security-settings", func(w http.ResponseWriter, r *http.Request) {
			env := authSvc.Env()
			oidcRedirect := resolvePublicBaseURL(r, env) + "/api/auth/oidc/callback"
			if oidcCfg := authSvc.GetOIDCSettings(); oidcCfg.RedirectURL != "" {
				oidcRedirect = oidcCfg.RedirectURL
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"data_dir":                    env.DataDir,
				"master_key_source":           env.MasterKeySource,
				"public_url":                  env.PublicURL,
				"rp_id":                       env.RPID,
				"rp_origins":                  env.RPOrigins,
				"direct_http":                 env.DirectHTTP,
				"trusted_proxies":             env.TrustedProxies,
				"external_proxy_auth_origins": readExternalProxyAuthOrigins(database),
				"derived_oidc_origin":         authSvc.OIDCIssuerOrigin(),
				"derived_oidc_redirect_url":   oidcRedirect,
				"session_ip_binding":          authSvc.IsSessionIPBindingEnabled(),
				"session_ttl_hours":           int(authSvc.SessionTTL().Hours()),
				"update_check_enabled":        isUpdateCheckEnabled(database),
				"debug_logging":               config.DebugLoggingEnabled(),
			})
		})

		r.Put("/api/admin/security-settings", func(w http.ResponseWriter, r *http.Request) {
			me := auth.UserFromContext(r.Context())
			var req struct {
				ExternalProxyAuthOrigins *[]string `json:"external_proxy_auth_origins"`
				SessionIPBinding         bool      `json:"session_ip_binding"`
				SessionTTLHours          *int      `json:"session_ttl_hours"`
				UpdateCheckEnabled       bool      `json:"update_check_enabled"`
				DebugLogging             *bool     `json:"debug_logging"`
			}
			if !decodeJSON(w, r, &req) {
				return
			}
			settings := map[string]string{
				"session_ip_binding":   strconv.FormatBool(req.SessionIPBinding),
				"update_check_enabled": strconv.FormatBool(req.UpdateCheckEnabled),
			}
			if req.ExternalProxyAuthOrigins != nil {
				seen := map[string]bool{}
				cleaned := make([]string, 0, len(*req.ExternalProxyAuthOrigins))
				for _, raw := range *req.ExternalProxyAuthOrigins {
					trimmed := strings.TrimSpace(raw)
					if trimmed == "" {
						continue
					}
					origin, err := config.ValidateOrigin(trimmed)
					if err != nil {
						writeErr(w, http.StatusBadRequest, "Invalid external proxy auth origin: "+err.Error())
						return
					}
					if !seen[origin] {
						seen[origin] = true
						cleaned = append(cleaned, origin)
					}
				}
				rawOrigins, _ := json.Marshal(cleaned)
				settings["external_proxy_auth_origins"] = string(rawOrigins)
			}
			if req.SessionTTLHours != nil {
				if *req.SessionTTLHours < 1 || *req.SessionTTLHours > 8760 {
					writeErr(w, http.StatusBadRequest, "Session duration must be between 1 and 8760 hours")
					return
				}
				settings["session_ttl_hours"] = strconv.Itoa(*req.SessionTTLHours)
			}
			if req.DebugLogging != nil {
				settings["debug_logging"] = strconv.FormatBool(*req.DebugLogging)
			}
			if err := database.SetAppSettings(settings); err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			if req.DebugLogging != nil {
				config.SetDebugLogging(authSvc.Env().LogLevel, *req.DebugLogging)
			}
			clearUpdateCache()
			database.AddEventUser("", "info", "config", me.Username, "Updated security settings")
			env := authSvc.Env()
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":                          true,
				"data_dir":                    env.DataDir,
				"master_key_source":           env.MasterKeySource,
				"public_url":                  env.PublicURL,
				"rp_id":                       env.RPID,
				"rp_origins":                  env.RPOrigins,
				"direct_http":                 env.DirectHTTP,
				"trusted_proxies":             env.TrustedProxies,
				"external_proxy_auth_origins": readExternalProxyAuthOrigins(database),
				"derived_oidc_origin":         authSvc.OIDCIssuerOrigin(),
				"session_ip_binding":          req.SessionIPBinding,
				"session_ttl_hours":           int(authSvc.SessionTTL().Hours()),
				"update_check_enabled":        isUpdateCheckEnabled(database),
				"debug_logging":               config.DebugLoggingEnabled(),
			})
		})

		r.Delete("/api/users/{id}", func(w http.ResponseWriter, r *http.Request) {
			me := auth.UserFromContext(r.Context())
			target := chi.URLParam(r, "id")
			if me.ID == target {
				writeErr(w, http.StatusBadRequest, "Cannot delete yourself")
				return
			}
			_ = database.DeleteUser(target)
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		})

		connection := func(w http.ResponseWriter, r *http.Request, test bool) {
			var req struct {
				ID        string `json:"id"`
				Name      string `json:"name"`
				URL       string `json:"url"`
				Token     string `json:"token"`
				SSLVerify *bool  `json:"ssl_verify"`
			}
			if !decodeJSON(w, r, &req) {
				return
			}
			verify := req.SSLVerify == nil || *req.SSLVerify
			if test {
				identity, err := mgr.TestConnection(r.Context(), req.ID, req.Name, req.URL, req.Token, verify)
				if err != nil {
					writeErr(w, http.StatusBadRequest, err.Error())
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{"ok": true, "identity": identity})
				return
			}
			summary, err := mgr.UpdateConnection(chi.URLParam(r, "serverID"), req.Name, req.URL, req.Token, verify)
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"server": summary})
		}
		r.Post("/api/servers/connection/test", func(w http.ResponseWriter, r *http.Request) { connection(w, r, true) })
		r.Put("/api/servers/{serverID}/connection", func(w http.ResponseWriter, r *http.Request) { connection(w, r, false) })

		r.Post("/api/servers", func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				Name      string `json:"name"`
				Kind      string `json:"kind"`
				URL       string `json:"url"`
				Token     string `json:"token"`
				SSLVerify *bool  `json:"ssl_verify"`
			}
			if !decodeJSON(w, r, &req) {
				return
			}
			if req.Kind == "" {
				req.Kind = "plex"
			}
			cleanTok, err := config.ValidateSecretValue(req.Token, "token")
			if err != nil || cleanTok == "" {
				writeErr(w, http.StatusBadRequest, "Plex token is required")
				return
			}
			srv, err := mgr.AddServer(r.Context(), req.Name, config.SanitizeText(req.Kind, 32), req.URL, cleanTok, req.SSLVerify == nil || *req.SSLVerify)
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusCreated, map[string]any{"server": srv})
		})

		r.Delete("/api/servers/{serverID}", func(w http.ResponseWriter, r *http.Request) {
			if err := mgr.DeleteServer(chi.URLParam(r, "serverID")); err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		})
	})
}

func setOIDCStateCookie(w http.ResponseWriter, r *http.Request, target string) {
	parsed, err := url.Parse(target)
	if err != nil {
		return
	}
	http.SetCookie(w, &http.Cookie{Name: "sweeparr_oidc_state", Value: parsed.Query().Get("state"), Path: "/api/auth/oidc", MaxAge: 600, HttpOnly: true, Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https", SameSite: http.SameSiteLaxMode})
}

func authenticationCSRFMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/auth/") && (strings.EqualFold(r.Header.Get("Sec-Fetch-Site"), "cross-site") || r.Header.Get("X-Requested-With") == "") {
			writeErr(w, http.StatusForbidden, "CSRF check failed")
			return
		}
		next.ServeHTTP(w, r)
	})
}
