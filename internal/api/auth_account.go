package api

import (
	"encoding/json"
	"errors"
	"github.com/fabsau/sweeparr/internal/auth"
	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/go-chi/chi/v5"
	"net/http"
)

func registerAuthAccountRoutes(r chi.Router, database *db.DB, authSvc *auth.Service, authLimiter *ipRateLimiter) {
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
		http.Redirect(w, r, target, http.StatusFound) //nolint:gosec // relative application redirect validated server-side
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
}
