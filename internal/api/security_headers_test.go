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
		configuredSecurityHeaders(origins)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(response, httptest.NewRequest("GET", "http://example.test/", nil))
		policy := response.Header().Get("Content-Security-Policy")
		if !strings.Contains(policy, "script-src 'self';") || strings.Contains(policy, "script-src *") {
			t.Fatalf("unsafe executable policy: %s", policy)
		}
		if len(origins) == 2 && (!strings.Contains(policy, "manifest-src 'self' https://id.example.test https://outpost.example.test;") || !strings.Contains(policy, "connect-src 'self' https://id.example.test https://outpost.example.test;")) {
			t.Fatalf("missing scoped origins: %s", policy)
		}
	}
}
