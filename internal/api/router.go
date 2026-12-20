package api

import (
	"io/fs"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/fabsau/sweeparr/internal/auth"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/engine"
)

var (
	rePlexThumbPath    = regexp.MustCompile(`^/library/metadata/[0-9]+/(thumb|art|banner|poster|clearLogo)(/[0-9]+)?$`)
	rePlexActivityUUID = regexp.MustCompile(`^[-a-zA-Z0-9_]+$`)
)

func NewRouter(database *db.DB, authSvc *auth.Service, mgr *engine.Manager, webFS fs.FS) http.Handler {
	r := chi.NewRouter()
	env := authSvc.Env()
	if env.DirectHTTP {
		env.TrustedProxies = nil
	}
	r.Use(auth.TrustedProxyMiddleware(env.TrustedProxies))
	r.Use(bodyLimitMiddleware(1<<20, 15*time.Second))
	r.Use(middleware.Recoverer)
	r.Use(middleware.Compress(5))
	r.Use(requestLoggerMiddleware)
	r.Use(configuredSecurityHeaders(func() []string {
		out := readExternalProxyAuthOrigins(database)
		if oidcOrigin := authSvc.OIDCIssuerOrigin(); oidcOrigin != "" {
			out = append(out, oidcOrigin)
		}
		return out
	}))
	r.Use(authenticationCSRFMiddleware)
	if authSvc.Env().DemoMode {
		r.Use(demoRestrictions)
	}
	authLimiter := newRateLimiter(12, time.Minute)
	if env.DemoMode {
		resetLimiter := newRateLimiter(3, time.Minute)
		r.With(resetLimiter.Middleware).Post("/api/demo/reset", func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Requested-With") != "sweeparr" || strings.EqualFold(r.Header.Get("Sec-Fetch-Site"), "cross-site") {
				writeErr(w, 403, "CSRF check failed")
				return
			}
			if env.DemoReset == nil {
				writeErr(w, 503, "Demo reset is unavailable")
				return
			}
			writeJSON(w, 200, map[string]any{"reset": true, "reset_at": env.DemoResetAt.Unix()})
			env.DemoReset()
		})
	}

	r.Get("/healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	registerVersionRoutes(r, database, authSvc)

	r.Get("/robots.txt", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=86400")
		_, _ = w.Write([]byte("User-agent: *\nDisallow: /\n"))
	})

	// Protected OpenAPI & Standalone API Docs (authenticated users / read API keys only)
	r.Group(func(r chi.Router) {
		r.Use(authSvc.RequireSessionOrAPIKey("read"))
		r.Get("/api/openapi.json", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, http.StatusOK, OpenAPISpec(resolvePublicBaseURL(r, authSvc.Env())))
		})
		r.Get("/api/docs", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(renderStandaloneDocsHTML(resolvePublicBaseURL(r, authSvc.Env()))))
		})
	})

	registerAuthRoutes(r, database, authSvc, mgr, authLimiter)
	registerServerRoutes(r, database, authSvc, mgr)
	registerSPAHandler(r, webFS)

	return r
}

func registerSPAHandler(r chi.Router, webFS fs.FS) {
	if webFS == nil {
		return
	}
	fileServer := http.FileServer(http.FS(webFS))
	r.NotFound(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			writeErr(w, http.StatusNotFound, "Not found")
			return
		}
		clean := strings.TrimPrefix(r.URL.Path, "/")
		if clean != "" {
			if f, err := webFS.Open(clean); err == nil {
				_ = f.Close()
				if strings.HasPrefix(clean, "assets/") {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				} else {
					w.Header().Set("Cache-Control", "public, max-age=3600")
				}
				switch clean {
				case "manifest.webmanifest":
					w.Header().Set("Cache-Control", "no-cache")
					w.Header().Set("Content-Type", "application/manifest+json")
				case "sw.js":
					w.Header().Set("Service-Worker-Allowed", "/")
					w.Header().Set("Cache-Control", "no-cache")
				case "index.html", "offline.html", "offline.js":
					w.Header().Set("Cache-Control", "no-cache")
				}
				fileServer.ServeHTTP(w, r)
				return
			}
		}
		// Missing build assets must not become a 200 HTML response. This also
		// prevents a proxy/deployment mistake from being mistaken for a worker.
		if strings.HasPrefix(clean, "assets/") || clean == "sw.js" || clean == "manifest.webmanifest" || clean == "offline.html" || clean == "offline.js" {
			w.Header().Set("Cache-Control", "no-store")
			http.NotFound(w, r)
			return
		}
		idx, err := fs.ReadFile(webFS, "index.html")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(idx)
	})
}
