package api

import (
	"net/http"
	"strings"
)

// Demo forms use real local state. Only external authentication navigation is blocked.
func demoRestrictions(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if strings.HasPrefix(path, "/api/auth/oidc/") && r.Method == http.MethodGet {
			writeErr(w, http.StatusForbidden, "External OIDC sign-in is simulated in the demo; edit and test its configuration in Access.")
			return
		}
		next.ServeHTTP(w, r)
	})
}
