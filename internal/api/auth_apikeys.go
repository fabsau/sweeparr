package api

import (
	"github.com/fabsau/sweeparr/internal/auth"
	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/go-chi/chi/v5"
	"net/http"
	"strings"
	"time"
)

func registerAuthAPIKeyRoutes(r chi.Router, database *db.DB, authSvc *auth.Service) {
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
}
