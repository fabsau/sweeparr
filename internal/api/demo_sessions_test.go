package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/demo"
)

func TestDemoAllowsLocalMutationsAndMasksSessionMetadata(t *testing.T) {
	handler := demoRestrictions(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	for _, path := range []string{"/api/auth/password", "/api/auth/mfa/enroll", "/api/admin/oidc/test", "/api/servers", "/api/users/demo-admin/kill-sessions"} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest("POST", path, nil))
		if response.Code != 200 {
			t.Fatal(path, response.Code)
		}
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest("GET", "/api/auth/oidc/login", nil))
	if response.Code != 403 {
		t.Fatal("external authentication navigation was allowed")
	}
	sessions := demo.MaskSessions([]db.SessionDetails{{ID: "real-session", IPAddress: "10.22.33.44", UserAgent: "Private browser"}, {ID: "second", IPAddress: "::1"}})
	if sessions[0].ID != "real-session" || sessions[0].IPAddress != "198.51.100.15" || sessions[1].IPAddress != "2001:db8:1234:5678:abcd:ef01:2345:6789" || sessions[0].UserAgent == "Private browser" {
		t.Fatal("session masking lost revocation identity or exposed visitor metadata")
	}
}
