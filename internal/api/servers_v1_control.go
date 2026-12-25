package api

import (
	"encoding/json"
	"errors"
	"github.com/fabsau/sweeparr/internal/auth"
	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/engine"
	"github.com/go-chi/chi/v5"
	"net/http"
	"net/url"
	"strings"
)

func registerServerV1ControlRoutes(r chi.Router, database *db.DB, authSvc *auth.Service, mgr *engine.Manager) {
	r.With(authSvc.RequireSessionOrAPIKey("read")).Get("/servers", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"servers": filterServersForUser(r, mgr.ListServers())})
	})

	r.With(authSvc.RequireSessionOrAPIKey("read")).Get("/servers/{serverID}/status", func(w http.ResponseWriter, r *http.Request) {
		if wk, ok := requireWorker(w, r, mgr); ok {
			writeJSON(w, http.StatusOK, statusForRequest(r, wk))
		}
	})

	r.With(authSvc.RequireSessionOrAPIKey("read")).Get("/servers/{serverID}/libraries", func(w http.ResponseWriter, r *http.Request) {
		if wk, ok := requireWorker(w, r, mgr); ok {
			libs := wk.ListLibraries()
			if auth.LibraryRestricted(r.Context()) {
				filtered := libs[:0:0]
				for _, l := range libs {
					if auth.CanAccessLibraryForRequest(r.Context(), l.Title, wk.Summary().ID) {
						filtered = append(filtered, l)
					}
				}
				libs = filtered
			}
			writeJSON(w, http.StatusOK, map[string]any{"libraries": libs})
		}
	})

	r.With(authSvc.RequireSessionOrAPIKey("scan")).Post("/servers/{serverID}/sync", func(w http.ResponseWriter, r *http.Request) {
		if auth.LibraryRestricted(r.Context()) {
			writeErr(w, http.StatusForbidden, "Library-scoped API keys cannot trigger a full server sync")
			return
		}
		if wk, ok := requireWorker(w, r, mgr); ok {
			var req struct {
				Mode string `json:"mode"`
				Full bool   `json:"full"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			qMode := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("mode")))
			bMode := strings.ToLower(strings.TrimSpace(req.Mode))
			full := r.URL.Query().Get("full") == "true" || req.Full || qMode == "full" || bMode == "full"
			wk.TriggerRefresh(full)
			mode := "delta"
			if full {
				mode = "full"
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "mode": mode})
		}
	})

	r.With(authSvc.RequireSessionOrAPIKey("scan")).Post("/servers/{serverID}/libraries/scan", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		var req struct {
			Library   string   `json:"library"`
			Libraries []string `json:"libraries"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		queued := 0
		var targets []string
		if len(req.Libraries) > 0 {
			targets = config.SanitizeStringSlice(req.Libraries, 64, 256)
		} else if lib := config.SanitizeText(req.Library, 256); lib != "" {
			targets = []string{lib}
		}
		for _, lib := range targets {
			if !auth.CanAccessLibraryForRequest(r.Context(), lib, wk.Summary().ID) {
				writeErr(w, http.StatusForbidden, "Library access denied for this API key: "+lib)
				return
			}
		}
		if len(targets) == 0 {
			if auth.LibraryRestricted(r.Context()) {
				targets = auth.KeyAllowedLibrariesForServer(r.Context(), wk.Summary().ID)
			} else {
				targets = []string{""}
			}
		}
		for _, lib := range targets {
			if lib == "*" {
				lib = ""
			}
			queued += wk.ScanLibrary(lib)
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "queued": queued})
	})

	r.With(authSvc.RequireSessionOrAPIKey("scan")).Post("/servers/{serverID}/libraries/{library}/scan", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		rawLib := chi.URLParam(r, "library")
		if decoded, err := url.PathUnescape(rawLib); err == nil {
			rawLib = decoded
		}
		lib := config.SanitizeText(rawLib, 256)
		if lib == "" {
			writeErr(w, http.StatusBadRequest, "Library name is required")
			return
		}
		if !auth.CanAccessLibraryForRequest(r.Context(), lib, wk.Summary().ID) {
			writeErr(w, http.StatusForbidden, "Library access denied for this API key")
			return
		}
		queued := wk.ScanLibrary(lib)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "library": lib, "queued": queued})
	})

	r.With(authSvc.RequireSessionOrAPIKey("scan")).Post("/servers/{serverID}/items/{ratingKey}/scan", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		rk := config.SanitizeText(chi.URLParam(r, "ratingKey"), 64)
		if rk == "" {
			writeErr(w, http.StatusBadRequest, "ratingKey is required")
			return
		}
		lib := config.SanitizeText(r.URL.Query().Get("library"), 256)
		it, queued, err := wk.IngestItem(r.Context(), rk, lib, func(l string) bool { return auth.CanAccessLibraryForRequest(r.Context(), l, wk.Summary().ID) }) //nolint:contextcheck // passes request context into callback
		if errors.Is(err, engine.ErrLibraryDenied) {
			writeErr(w, http.StatusForbidden, "Library access denied for this API key")
			return
		}
		if err != nil {
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "queued": queued, "item": it})
	})
}
