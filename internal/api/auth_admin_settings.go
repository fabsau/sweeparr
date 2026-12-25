package api

import (
	"encoding/json"
	"github.com/fabsau/sweeparr/internal/auth"
	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/engine"
	"github.com/go-chi/chi/v5"
	"net/http"
	"strconv"
	"strings"
)

func registerAuthAdminSettingsRoutes(r chi.Router, database *db.DB, authSvc *auth.Service, mgr *engine.Manager) {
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
		if err := authSvc.UpdateOIDCSettings(enabled, req.Issuer, req.ClientID, req.ClientSecret, redirectURL, req.AutoCreate, req.EmailMatching, req.GroupsClaim, req.AdminGroups, req.OperatorGroups, req.ViewerGroups); err != nil { //nolint:contextcheck // OIDC discovery uses its own bounded timeout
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
}
