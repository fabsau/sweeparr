package api

import (
	"net/http"
	"strings"

	"github.com/fabsau/sweeparr/internal/demo"
)

func demoRestrictions(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if strings.HasPrefix(path, "/api/auth/") {
			switch path {
			case "/api/auth/login", "/api/auth/logout", "/api/auth/status", "/api/auth/me", "/api/auth/mfa", "/api/auth/passkeys", "/api/auth/profile":
			default:
				writeErr(w, http.StatusForbidden, "This sign-in feature is disabled in demo mode")
				return
			}
		}
		if (path == "/api/admin/authentication-policy" && r.Method != http.MethodGet) || strings.HasPrefix(path, "/api/admin/oidc/") ||
			(path == "/api/admin/oidc" && r.Method != http.MethodGet) ||
			(strings.HasPrefix(path, "/api/users/"+demo.UserID) && !(r.Method == http.MethodGet && path == "/api/users/"+demo.UserID+"/sessions")) {
			writeErr(w, http.StatusForbidden, "This action is disabled in demo mode")
			return
		}
		if (path == "/api/servers" && r.Method == http.MethodPost) ||
			(strings.HasPrefix(path, "/api/servers/") && strings.Count(path, "/") == 3 && r.Method == http.MethodDelete) {
			writeErr(w, http.StatusForbidden, "Server management is disabled in demo mode")
			return
		}
		if strings.HasPrefix(path, "/api/servers/") && strings.HasSuffix(path, "/maintenance/check-path") {
			writeErr(w, http.StatusForbidden, "Host path checks are disabled in demo mode")
			return
		}
		next.ServeHTTP(w, r)
	})
}
