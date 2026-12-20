package auth

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
)

func TestTrustedProxyClientIP(t *testing.T) {
	proxy := netip.MustParsePrefix("10.2.0.0/28")
	for _, tc := range []struct {
		name, peer, chain, client, scheme string
	}{
		{"untrusted private peer", "10.3.0.4:1234", "203.0.113.1", "10.3.0.4", ""},
		{"trusted chain", "10.2.0.3:1234", "203.0.113.1, 2001:db8::44, 10.2.0.2", "2001:db8::44", "https"},
		{"bad hop", "10.2.0.3:1234", "203.0.113.1, garbage", "10.2.0.3", "https"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.RemoteAddr = tc.peer
			req.Header.Set("X-Forwarded-For", tc.chain)
			req.Header.Set("X-Forwarded-Proto", "https")
			TrustedProxyMiddleware([]netip.Prefix{proxy})(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				if client := RequestClientIP(r); client != tc.client || r.Header.Get("X-Forwarded-Proto") != tc.scheme {
					t.Fatalf("client IP %s, scheme %s", client, r.Header.Get("X-Forwarded-Proto"))
				}
			})).ServeHTTP(httptest.NewRecorder(), req)
		})
	}
}
