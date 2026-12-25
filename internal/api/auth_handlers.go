package api

import (
	"encoding/json"
	"github.com/fabsau/sweeparr/internal/auth"
	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/engine"
	"github.com/go-chi/chi/v5"
	"net/http"
	"net/url"
	"strings"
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
	registerAuthPublicRoutes(r, database, authSvc, mgr, authLimiter)

	r.Group(func(r chi.Router) {
		r.Use(authSvc.RequireSession)
		registerAuthAccountRoutes(r, database, authSvc, authLimiter)
		registerAuthAPIKeyRoutes(r, database, authSvc)
	})

	r.With(authSvc.RequireSessionOrAPIKey("read")).Get("/api/preferences", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"preferences": getDisplayPreferences(database)})
	})

	r.Group(func(r chi.Router) {
		r.Use(authSvc.RequireSessionOrAPIKey("admin"))
		r.Use(authSvc.RequireSecurityVerification)
		registerAuthAdminUsersRoutes(r, database, authSvc)
		registerAuthAdminSettingsRoutes(r, database, authSvc, mgr)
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
