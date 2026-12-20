package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestProxyAuthCSPKeepsExecutableResourcesLocal(t *testing.T) {
	for _, origins := range [][]string{nil, {"https://id.example.test", "https://outpost.example.test"}, {"https://id.example.test;script-src *"}} {
		response := httptest.NewRecorder()
		current := origins
		configuredSecurityHeaders(func() []string { return current })(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(response, httptest.NewRequest("GET", "http://example.test/", nil))
		policy := response.Header().Get("Content-Security-Policy")
		if !strings.Contains(policy, "script-src 'self';") || strings.Contains(policy, "script-src *") {
			t.Fatalf("unsafe executable policy: %s", policy)
		}
		if len(origins) == 2 && (!strings.Contains(policy, "manifest-src 'self' https://id.example.test https://outpost.example.test;") || !strings.Contains(policy, "connect-src 'self' https://id.example.test https://outpost.example.test;")) {
			t.Fatalf("missing scoped origins: %s", policy)
		}
	}

	// Verify live dynamic CSP resolution reflects updates immediately without restarting
	dynamic := []string{"https://before.example.test"}
	handler := configuredSecurityHeaders(func() []string { return dynamic })(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	r1 := httptest.NewRecorder()
	handler.ServeHTTP(r1, httptest.NewRequest("GET", "http://example.test/", nil))
	if !strings.Contains(r1.Header().Get("Content-Security-Policy"), "connect-src 'self' https://before.example.test;") {
		t.Fatalf("unexpected initial CSP: %s", r1.Header().Get("Content-Security-Policy"))
	}
	dynamic = []string{"https://after.example.test"}
	r2 := httptest.NewRecorder()
	handler.ServeHTTP(r2, httptest.NewRequest("GET", "http://example.test/", nil))
	p2 := r2.Header().Get("Content-Security-Policy")
	if strings.Contains(p2, "https://before.example.test") || !strings.Contains(p2, "connect-src 'self' https://after.example.test;") {
		t.Fatalf("CSP did not update dynamically: %s", p2)
	}
}
