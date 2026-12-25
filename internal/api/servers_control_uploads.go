package api

import (
	"context"
	"encoding/json"
	"github.com/fabsau/sweeparr/internal/auth"
	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/engine"
	"github.com/go-chi/chi/v5"
	"net/http"
	"strconv"
	"time"
)

func registerServerControlUploadsRoutes(r chi.Router, database *db.DB, authSvc *auth.Service, mgr *engine.Manager) {
	r.Post("/api/servers/{serverID}/control/pause", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		var req struct {
			DurationMinutes int `json:"duration_minutes"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.DurationMinutes < 0 {
			req.DurationMinutes = 0
		} else if req.DurationMinutes > 43200 {
			req.DurationMinutes = 43200 // max 30 days
		}
		wk.Pause(req.DurationMinutes)
		writeJSON(w, http.StatusOK, statusForRequest(r, wk))
	})

	r.Post("/api/servers/{serverID}/control/resume", func(w http.ResponseWriter, r *http.Request) {
		if wk, ok := requireWorker(w, r, mgr); ok {
			wk.Resume()
			writeJSON(w, http.StatusOK, statusForRequest(r, wk))
		}
	})

	r.Post("/api/servers/{serverID}/control/step", func(w http.ResponseWriter, r *http.Request) {
		if wk, ok := requireWorker(w, r, mgr); ok {
			wk.TriggerStep() //nolint:contextcheck // non-blocking wake signal to background worker loop
			writeJSON(w, http.StatusOK, statusForRequest(r, wk))
		}
	})

	r.Post("/api/servers/{serverID}/control/ignore-current", func(w http.ResponseWriter, r *http.Request) {
		if wk, ok := requireWorker(w, r, mgr); ok {
			n := wk.IgnoreCurrent()
			writeJSON(w, http.StatusOK, map[string]any{"ignored": n, "status": statusForRequest(r, wk)})
		}
	})

	r.Post("/api/servers/{serverID}/control/refresh", func(w http.ResponseWriter, r *http.Request) {
		if wk, ok := requireWorker(w, r, mgr); ok {
			wk.TriggerRefresh(r.URL.Query().Get("full") == "true")
			writeJSON(w, http.StatusOK, statusForRequest(r, wk))
		}
	})

	r.Post("/api/servers/{serverID}/control/clear-queue", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		sid := wk.Summary().ID
		n, _ := database.ClearPriority(sid)
		notifyCatalog(mgr, sid, false)
		writeJSON(w, http.StatusOK, map[string]any{"cleared": n})
	})

	r.With(authSvc.RequireSecurityVerification).Put("/api/servers/{serverID}/uploads/settings", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		if !auth.HasScope(r.Context(), "admin") {
			writeErr(w, http.StatusForbidden, "changing transfer settings requires administrator access")
			return
		}
		var policy engine.TransferTuning
		if !decodeJSON(w, r, &policy) {
			return
		}
		if err := mgr.SetTransferTuning(wk.Summary().ID, policy); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		database.AddEventUser(wk.Summary().ID, "info", "config", auth.UserFromContext(r.Context()).Username, "Updated transfer settings")
		writeJSON(w, http.StatusOK, map[string]any{"settings": wk.TransferSettings()})
	})
	r.Post("/api/servers/{serverID}/uploads/test", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		if !auth.HasScope(r.Context(), "admin") {
			writeErr(w, http.StatusForbidden, "testing transfer connections requires administrator access")
			return
		}
		var req struct {
			RcloneURL  string `json:"rclone_url"`
			RcloneUser string `json:"rclone_user"`
			Password   string `json:"rclone_password"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		ver, err := wk.TestRclone(r.Context(), req.RcloneURL, req.RcloneUser, req.Password)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "version": ver})
	})
	r.With(authSvc.RequireSecurityVerification).Put("/api/servers/{serverID}/download-clients", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		if !auth.HasScope(r.Context(), "admin") {
			writeErr(w, http.StatusForbidden, "changing download clients requires administrator access")
			return
		}
		var req struct {
			Clients []config.DownloadClient `json:"clients"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		if err := mgr.SetDownloadClients(wk.Summary().ID, req.Clients); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		database.AddEventUser(wk.Summary().ID, "info", "config", auth.UserFromContext(r.Context()).Username, "Updated download clients")
		writeJSON(w, http.StatusOK, map[string]any{"clients": wk.DownloadClients()})
	})
	r.Post("/api/servers/{serverID}/download-clients/test", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		if !auth.HasScope(r.Context(), "admin") {
			writeErr(w, http.StatusForbidden, "testing download clients requires administrator access")
			return
		}
		var req config.DownloadClient
		if !decodeJSON(w, r, &req) {
			return
		}
		limit, err := wk.TestDownloadClient(r.Context(), req)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "download_limit_bps": limit})
	})
	r.Post("/api/servers/{serverID}/uploads/accounts/reset", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		if !auth.HasScope(r.Context(), "admin") || auth.LibraryRestricted(r.Context()) {
			writeErr(w, http.StatusForbidden, "resetting an account cooldown requires unrestricted administrator access")
			return
		}
		var request struct {
			Pool   string `json:"pool"`
			Remote string `json:"remote"`
		}
		if !decodeJSON(w, r, &request) {
			return
		}
		if len(request.Pool) != 64 || len(request.Remote) > 64 {
			writeErr(w, http.StatusBadRequest, "invalid rclone account pool")
			return
		}
		if err := wk.ResetTransferAccount(request.Pool, request.Remote); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		database.AddEventUser(wk.Summary().ID, "info", "upload", auth.UserFromContext(r.Context()).Username, "Reset a configured rclone account cooldown")
		writeJSON(w, http.StatusOK, map[string]bool{"reset": true})
	})
	r.Post("/api/servers/{serverID}/uploads/maintenance/{name}", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		if !auth.HasScope(r.Context(), "admin") || auth.LibraryRestricted(r.Context()) {
			writeErr(w, http.StatusForbidden, "queuing maintenance tasks requires administrator access")
			return
		}
		queued, err := wk.QueueUploadMaintenance(chi.URLParam(r, "name"))
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "could not queue maintenance task")
			return
		}
		if !queued {
			writeErr(w, http.StatusConflict, "maintenance task is unavailable or already queued")
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]bool{"queued": true})
	})

	r.Post("/api/servers/{serverID}/uploads/backlog", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		if !auth.HasScope(r.Context(), "admin") || auth.LibraryRestricted(r.Context()) {
			writeErr(w, http.StatusForbidden, "queuing the local backlog requires administrator access")
			return
		}
		if r.URL.Query().Has("preview") {
			if r.URL.Query().Get("preview") != "true" {
				writeErr(w, 400, "expected preview=true")
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
			defer cancel()
			result, err := wk.PreviewBacklog(ctx)
			if err != nil {
				writeErr(w, 409, "Could not preview local files. Check transfer settings and retry.")
				return
			}
			writeJSON(w, 200, result)
			return
		}
		if !wk.QueueUploadBacklog() {
			writeErr(w, http.StatusConflict, "uploads are disabled or the backlog is already being checked")
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]bool{"started": true})
	})

	r.Post("/api/servers/{serverID}/uploads/pause", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		if auth.LibraryRestricted(r.Context()) {
			writeErr(w, http.StatusForbidden, "pausing uploads requires access to all libraries")
			return
		}
		if !wk.UploadEnabled() && !authSvc.Env().DemoMode {
			writeErr(w, http.StatusConflict, "uploads are disabled")
			return
		}
		var req struct {
			Paused *bool `json:"paused"`
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || req.Paused == nil {
			writeErr(w, http.StatusBadRequest, "paused must be a boolean")
			return
		}
		if wk.PauseUploads(*req.Paused) != nil {
			writeErr(w, http.StatusInternalServerError, "could not update upload pause state")
			return
		}
		writeJSON(w, http.StatusOK, wk.UploadState())
	})

	r.Post("/api/servers/{serverID}/uploads/{jobID}/retry", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		id, err := strconv.ParseInt(chi.URLParam(r, "jobID"), 10, 64)
		if err != nil || id < 1 {
			writeErr(w, http.StatusBadRequest, "invalid upload job")
			return
		}
		if !wk.UploadEnabled() && !authSvc.Env().DemoMode {
			writeErr(w, http.StatusConflict, "uploads are disabled")
			return
		}
		retried, err := database.RetryUpload(wk.Summary().ID, id, auth.KeyAllowedLibrariesFromContext(r.Context()), auth.HasScope(r.Context(), "admin"))
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "could not retry upload")
			return
		}
		if !retried {
			writeErr(w, http.StatusConflict, "upload is no longer eligible for retry")
			return
		}
		wk.NotifyUploads()
		wk.NotifyCatalogChanged()
		writeJSON(w, http.StatusOK, map[string]bool{"queued": true})
	})

}
