package api

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/fabsau/sweeparr/internal/auth"
	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/engine"
)

func registerPreviewProviderRoutes(r chi.Router, authSvc *auth.Service, mgr *engine.Manager) {
	r.Group(func(r chi.Router) {
		r.Use(authSvc.RequireSessionOrAPIKey("admin"))

		r.Get("/api/servers/{serverID}/preview-provider", func(w http.ResponseWriter, r *http.Request) {
			wk, ok := requireWorker(w, r, mgr)
			if !ok {
				return
			}
			if !auth.HasScope(r.Context(), "admin") {
				writeErr(w, http.StatusForbidden, "Preview provider settings require administrator access")
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"settings": wk.PreviewProviderSettings(),
			})
		})

		r.With(authSvc.RequireSecurityVerification).Put("/api/servers/{serverID}/preview-provider", func(w http.ResponseWriter, r *http.Request) {
			wk, ok := requireWorker(w, r, mgr)
			if !ok {
				return
			}
			if !auth.HasScope(r.Context(), "admin") {
				writeErr(w, http.StatusForbidden, "Updating preview provider settings requires administrator access")
				return
			}
			var next config.PreviewProviderConfig
			if !decodeJSON(w, r, &next) {
				return
			}
			if err := wk.SetPreviewProviderSettings(next); err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"settings": wk.PreviewProviderSettings(),
			})
		})

		r.Post("/api/servers/{serverID}/preview-provider/test", func(w http.ResponseWriter, r *http.Request) {
			wk, ok := requireWorker(w, r, mgr)
			if !ok {
				return
			}
			if !auth.HasScope(r.Context(), "admin") {
				writeErr(w, http.StatusForbidden, "Testing preview provider requires administrator access")
				return
			}
			var candidate config.PreviewProviderConfig
			if !decodeJSON(w, r, &candidate) {
				return
			}
			servers, err := wk.TestPreviewProvider(r.Context(), candidate)
			if err != nil {
				writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error(), "servers": servers})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "servers": servers})
		})
	})
}
