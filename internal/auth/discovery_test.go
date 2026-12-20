package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func TestOIDCDiscoveryMatchesTrailingSlash(t *testing.T) {
	for _, path := range []string{"/realm", "/realm/"} {
		t.Run(path, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/realm/.well-known/openid-configuration" {
					http.NotFound(w, r)
					return
				}
				origin := "http://" + r.Host
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]string{
					"issuer":                 origin + path,
					"authorization_endpoint": origin + "/authorize",
					"token_endpoint":         origin + "/token",
					"jwks_uri":               origin + "/keys",
				})
			}))
			defer server.Close()
			for _, supplied := range []string{"/realm", "/realm/"} {
				if _, err := discoverOIDCProvider(t.Context(), server.URL+supplied); err != nil {
					t.Errorf("advertised %q and requested %q: %v", path, supplied, err)
				}
			}
		})
	}
}

func TestLibraryGrantUsesServerAndLibrary(t *testing.T) {
	ctx := context.WithValue(t.Context(), ctxKeyLibsKey, []string{
		libraryGrantSeparator + "first" + libraryGrantSeparator + "Movies",
		"Series",
	})
	if libraries := KeyAllowedLibrariesForServer(ctx, "first"); !slices.Equal(libraries, []string{"Movies", "Series"}) {
		t.Fatalf("unexpected libraries on first server: %v", libraries)
	}
	if libraries := KeyAllowedLibrariesForServer(ctx, "second"); !slices.Equal(libraries, []string{"Series"}) {
		t.Fatalf("unexpected libraries on second server: %v", libraries)
	}
}
