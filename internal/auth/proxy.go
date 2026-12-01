package auth

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

const clientIPKey ctxKey = "verified_client_ip"

// TrustedProxyMiddleware resolves a forwarding chain from the connection peer
// outward. The first untrusted hop is the client, irrespective of any prefix it
// supplied. Other handlers see forwarding headers only from a trusted peer.
func TrustedProxyMiddleware(proxies []netip.Prefix) func(http.Handler) http.Handler {
	trusted := func(ip netip.Addr) bool {
		for _, prefix := range proxies {
			if prefix.Contains(ip.Unmap()) {
				return true
			}
		}
		return false
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			peer := RequestClientIP(r)
			ip, _ := netip.ParseAddr(peer)
			if !trusted(ip) {
				for _, header := range []string{"Forwarded", "X-Forwarded-Proto", "X-Forwarded-For", "X-Real-IP", "X-Forwarded-Host", "X-Forwarded-Port"} {
					r.Header.Del(header)
				}
				next.ServeHTTP(w, r)
				return
			}
			client := ip.Unmap()
			chain := strings.Join(r.Header.Values("X-Forwarded-For"), ",")
			if chain == "" {
				chain = r.Header.Get("X-Real-IP")
			}
			if chain != "" {
				hops := strings.Split(chain, ",")
				for i := len(hops) - 1; i >= 0 && trusted(client); i-- {
					hop, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
					if err != nil || hop.Zone() != "" {
						client = ip.Unmap()
						break
					}
					client = hop.Unmap()
				}
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), clientIPKey, client.String())))
		})
	}
}

func RequestClientIP(r *http.Request) string {
	if r == nil {
		return ""
	}
	if ip, ok := r.Context().Value(clientIPKey).(string); ok {
		return ip
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.Unmap().String()
	}
	return host
}
