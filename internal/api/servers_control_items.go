package api

import (
	"encoding/json"
	"errors"
	"github.com/fabsau/sweeparr/internal/auth"
	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/engine"
	"github.com/go-chi/chi/v5"
	"io"
	"net/http"
	"strings"
)

func registerServerControlItemsRoutes(r chi.Router, database *db.DB, authSvc *auth.Service, mgr *engine.Manager) {
	r.Post("/api/servers/{serverID}/control/reset-retries", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		sid := wk.Summary().ID
		var req struct {
			Keys []string `json:"keys"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeErr(w, http.StatusBadRequest, "invalid retry request")
			return
		}
		keys := config.SanitizeStringSlice(req.Keys, 10000, 512)
		if req.Keys != nil && len(keys) == 0 {
			writeJSON(w, http.StatusOK, map[string]any{"reset": 0})
			return
		}
		n, err := database.ResetRetries(sid, keys)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "could not reset retries")
			return
		}
		notifyCatalog(mgr, sid, false)
		writeJSON(w, http.StatusOK, map[string]any{"reset": n})
	})

	r.Post("/api/servers/{serverID}/queue/reorder", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		sid := wk.Summary().ID
		var req struct {
			Keys []string `json:"keys"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		n, err := database.ReorderPriority(sid, config.SanitizeStringSlice(req.Keys, 10000, 512), auth.KeyAllowedLibrariesFromContext(r.Context()))
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "Could not reorder the analysis queue")
			return
		}
		notifyCatalog(mgr, sid, false)
		writeJSON(w, http.StatusOK, map[string]any{"reordered": n})
	})

	r.Post("/api/servers/{serverID}/queue/move-top", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		sid := wk.Summary().ID
		u := auth.UserFromContext(r.Context())
		var req struct {
			Key string `json:"key"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		key := config.SanitizeText(req.Key, 512)
		actor := "system"
		if u != nil && u.Username != "" {
			actor = u.Username
		}
		n, _ := database.EnqueueKeysBy(sid, []string{key}, true, actor, "manual")
		notifyCatalog(mgr, sid, false)
		writeJSON(w, http.StatusOK, map[string]any{"moved": n})
	})

	r.Post("/api/servers/{serverID}/queue/remove", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		sid := wk.Summary().ID
		var req struct {
			Key string `json:"key"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		n, _ := database.RemoveFromPriority(sid, config.SanitizeText(req.Key, 512))
		notifyCatalog(mgr, sid, false)
		writeJSON(w, http.StatusOK, map[string]any{"removed": n})
	})

	r.Post("/api/servers/{serverID}/items/enqueue", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireWorker(w, r, mgr); !ok {
			return
		}
		sid := config.SanitizeText(chi.URLParam(r, "serverID"), 64)
		u := auth.UserFromContext(r.Context())
		actor := "system"
		if u != nil && u.Username != "" {
			actor = u.Username
		}
		var req struct {
			Keys  []string `json:"keys"`
			Front bool     `json:"front"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid item selection")
			return
		}
		n, err := database.EnqueueKeysBy(sid, config.SanitizeStringSlice(req.Keys, 10000, 512), req.Front, actor, "manual")
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "could not queue selected items")
			return
		}
		notifyCatalog(mgr, sid, true)
		writeJSON(w, http.StatusOK, map[string]any{"queued": n})
	})

	r.Post("/api/servers/{serverID}/items/enqueue-group", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireWorker(w, r, mgr); !ok {
			return
		}
		sid := config.SanitizeText(chi.URLParam(r, "serverID"), 64)
		var req struct {
			Library          string `json:"library"`
			GrandparentTitle string `json:"grandparent_title"`
			ParentTitle      string `json:"parent_title"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		n, _ := database.EnqueueGroup(
			sid,
			config.SanitizeText(req.Library, 256),
			config.SanitizeText(req.GrandparentTitle, 256),
			config.SanitizeText(req.ParentTitle, 256),
		)
		notifyCatalog(mgr, sid, true)
		writeJSON(w, http.StatusOK, map[string]any{"queued": n})
	})

	r.Post("/api/servers/{serverID}/items/skip", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		sid := wk.Summary().ID
		u := auth.UserFromContext(r.Context())
		actor := "system"
		if u != nil && u.Username != "" {
			actor = u.Username
		}
		var req struct {
			Key  string `json:"key"`
			Skip bool   `json:"skip"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		n, _ := database.SetSkipBy(sid, []string{config.SanitizeText(req.Key, 512)}, req.Skip, actor)
		notifyCatalog(mgr, sid, false)
		writeJSON(w, http.StatusOK, map[string]any{"updated": n})
	})

	r.Post("/api/servers/{serverID}/items/bulk-skip", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		sid := wk.Summary().ID
		u := auth.UserFromContext(r.Context())
		actor := "system"
		if u != nil && u.Username != "" {
			actor = u.Username
		}
		var req struct {
			Keys []string `json:"keys"`
			Skip bool     `json:"skip"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid item selection")
			return
		}
		n, err := database.SetSkipBy(sid, config.SanitizeStringSlice(req.Keys, 10000, 512), req.Skip, actor)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "could not update the blocklist")
			return
		}
		notifyCatalog(mgr, sid, false)
		writeJSON(w, http.StatusOK, map[string]any{"updated": n})
	})

	r.Post("/api/servers/{serverID}/libraries/scan", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		var req struct {
			Library string `json:"library"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		writeJSON(w, http.StatusOK, map[string]any{"queued": wk.ScanLibrary(config.SanitizeText(req.Library, 256))})
	})

	r.Put("/api/servers/{serverID}/config", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		var cfg config.ScannerConfig
		if !decodeJSON(w, r, &cfg) {
			return
		}
		if cfg.EnabledLibraries == nil {
			writeErr(w, http.StatusBadRequest, "Specify enabled_libraries, using an empty list to disable all libraries")
			return
		}
		saved, err := wk.UpdateConfig(cfg, auth.HasScope(r.Context(), "admin"))
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "Could not save scanner settings")
			return
		}
		saved.Uploads = nil
		saved.Arr = nil
		saved.PreviewProvider = nil
		writeJSON(w, http.StatusOK, map[string]any{"config": saved})
	})

	r.Post("/api/servers/{serverID}/connection/test", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		id, secs, err := wk.TestConnection(r.Context())
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":            true,
			"friendly_name": id.FriendlyName,
			"version":       id.Version,
			"libraries":     secs,
		})
	})

	r.Post("/api/servers/{serverID}/libraries/discover", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		id, secs, err := wk.TestConnection(r.Context())
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		wk.TriggerRefresh(false)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":          true,
			"server_name": id.FriendlyName,
			"libraries":   secs,
		})
	})

	r.Delete("/api/servers/{serverID}/plex/activities/{uuid}", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		uuid := chi.URLParam(r, "uuid")
		if !rePlexActivityUUID.MatchString(uuid) {
			writeErr(w, http.StatusBadRequest, "Invalid activity UUID")
			return
		}
		if err := wk.CancelActivity(r.Context(), uuid); err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	r.Post("/api/servers/{serverID}/plex/activities/cancel-all", func(w http.ResponseWriter, r *http.Request) {
		if wk, ok := requireWorker(w, r, mgr); ok {
			cancelled, nonCancellable, interrupted := wk.CancelAllActivities(r.Context())
			writeJSON(w, http.StatusOK, map[string]any{
				"cancelled":       cancelled,
				"non_cancellable": nonCancellable,
				"interrupted":     interrupted,
			})
		}
	})

	r.Post("/api/servers/{serverID}/history/clear", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		if err := database.ClearScanHistory(wk.Summary().ID); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	r.Post("/api/servers/{serverID}/blocklist/clear", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		n, err := database.ClearBlocklist(wk.Summary().ID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		notifyCatalog(mgr, wk.Summary().ID, false)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "unblocked": n})
	})

	r.Post("/api/servers/{serverID}/events/clear", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		if err := database.ClearEvents(wk.Summary().ID); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		notifyCatalog(mgr, wk.Summary().ID, false)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	r.Post("/api/servers/{serverID}/maintenance/check-path", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		var req struct {
			Path         string               `json:"path"`
			RemotePath   string               `json:"remote_path"`
			PathMappings []config.PathMapping `json:"path_mappings"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		p := strings.TrimSpace(req.RemotePath)
		if p == "" {
			p = strings.TrimSpace(req.Path)
		}
		writeJSON(w, http.StatusOK, wk.CheckPathAccess(config.SanitizeText(p, 512), req.PathMappings))
	})

	r.Post("/api/servers/{serverID}/arr-triggers/flush", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		flushed := wk.FlushArrTriggers()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "flushed": flushed})
	})

	r.Post("/api/servers/{serverID}/maintenance/cleanup", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		evDel, histDel := wk.RunCleanup()
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":              true,
			"events_deleted":  evDel,
			"history_deleted": histDel,
		})
	})
}
