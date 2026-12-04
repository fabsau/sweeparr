package auth

import (
	"context"
	"testing"
)

func TestServerLibraryWildcardsStayWithinServer(t *testing.T) {
	ctx := context.WithValue(context.Background(), ctxKeyLibsKey, []string{"\x1fa\x1f*", "\x1fb\x1fMovies"})
	for _, test := range []struct {
		server, library string
		allowed         bool
	}{{"a", "Anything", true}, {"b", "Movies", true}, {"b", "Music", false}, {"c", "Movies", false}} {
		if got := CanAccessLibraryForRequest(ctx, test.library, test.server); got != test.allowed {
			t.Errorf("%s/%s: %v", test.server, test.library, got)
		}
	}
}
