package api

import (
	"github.com/fabsau/sweeparr/internal/auth"
	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/demo"
	"github.com/go-chi/chi/v5"
	"net/http"
)

func registerAuthAdminUsersRoutes(r chi.Router, database *db.DB, authSvc *auth.Service) {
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

}
