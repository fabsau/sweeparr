package api

import (
	"github.com/fabsau/sweeparr/internal/demo"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDemoSessionDetailsAreFixturesAndMutationsStayBlocked(t *testing.T) {
	allowed := 0
	handler := demoRestrictions(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { allowed++; w.WriteHeader(200) }))
	path := "/api/users/" + demo.UserID + "/sessions"
	for _, test := range []struct {
		method, path string
		want         int
	}{{"GET", path, 200}, {"DELETE", path + "/sample-ipv4", 403}, {"POST", "/api/users/" + demo.UserID + "/kill-sessions", 403}} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(test.method, test.path, nil))
		if response.Code != test.want {
			t.Fatal(test, response.Code)
		}
	}
	if allowed != 1 {
		t.Fatal("demo mutations reached handlers")
	}
	samples := demo.SessionDetails()
	if len(samples) != 2 || samples[0].IPAddress != "198.51.100.15" || samples[1].IPAddress != "2001:db8:1234:5678:abcd:ef01:2345:6789" {
		t.Fatal("demo returned live session metadata")
	}
}
