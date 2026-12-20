package api

import (
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/go-chi/chi/v5"
)

func TestPWAResourcesAndMissingBuildAssets(t *testing.T) {
	files := fstest.MapFS{
		"index.html":           &fstest.MapFile{Data: []byte("<html>application shell</html>")},
		"manifest.webmanifest": &fstest.MapFile{Data: []byte(`{"display":"standalone"}`)},
		"sw.js":                &fstest.MapFile{Data: []byte("// worker")},
		"offline.html":         &fstest.MapFile{Data: []byte("<html data-sweeparr-offline>")},
		"offline.js":           &fstest.MapFile{Data: []byte("// reconnect")},
		"assets/hash.js":       &fstest.MapFile{Data: []byte("// bundle")},
	}
	router := chi.NewRouter()
	registerSPAHandler(router, files)
	for _, path := range []string{"/manifest.webmanifest", "/sw.js", "/offline.html", "/offline.js"} {
		for _, method := range []string{"GET", "HEAD"} {
			res := httptest.NewRecorder()
			router.ServeHTTP(res, httptest.NewRequest(method, path, nil))
			if res.Code != 200 || res.Header().Get("Cache-Control") != "no-cache" {
				t.Fatalf("%s %s: %d %v", method, path, res.Code, res.Header())
			}
			if path == "/manifest.webmanifest" && !strings.Contains(res.Header().Get("Content-Type"), "manifest+json") {
				t.Fatal("incorrect manifest MIME")
			}
			if path == "/sw.js" && res.Header().Get("Service-Worker-Allowed") != "/" {
				t.Fatal("missing worker scope")
			}
		}
	}
	res := httptest.NewRecorder()
	router.ServeHTTP(res, httptest.NewRequest("GET", "/assets/hash.js", nil))
	if res.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" {
		t.Fatal("hashed assets must stay immutable")
	}
	for _, path := range []string{"/assets/missing.js", "/api/missing"} {
		res := httptest.NewRecorder()
		router.ServeHTTP(res, httptest.NewRequest("GET", path, nil))
		if res.Code != 404 || strings.Contains(res.Body.String(), "application shell") {
			t.Fatalf("missing resource %s became SPA HTML", path)
		}
	}
	res = httptest.NewRecorder()
	router.ServeHTTP(res, httptest.NewRequest("GET", "/account", nil))
	if res.Code != 200 || !strings.Contains(res.Body.String(), "application shell") {
		t.Fatal("client routes must retain SPA fallback")
	}
}
