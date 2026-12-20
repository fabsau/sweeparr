package api

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/fabsau/sweeparr/internal/auth"
	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/engine"
)

func parseArrItemQuery(r *http.Request, serverID string) db.ArrItemQuery {
	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("page"))
	ps, _ := strconv.Atoi(q.Get("page_size"))
	mode := strings.ToLower(strings.TrimSpace(q.Get("mode")))
	if mode != "missing" && mode != "cutoff" && mode != "all" {
		mode = "all"
	}
	return db.ArrItemQuery{
		ServerID:   serverID,
		Mode:       mode,
		Search:     config.SanitizeText(q.Get("search"), 256),
		Instance:   config.SanitizeText(q.Get("instance"), 256),
		Kind:       config.SanitizeText(q.Get("kind"), 64),
		Library:    config.SanitizeText(q.Get("library"), 256),
		Monitored:  config.SanitizeText(q.Get("monitored"), 16),
		Released:   config.SanitizeText(q.Get("released"), 16),
		Cutoff:     config.SanitizeText(q.Get("cutoff"), 16),
		HasFile:    config.SanitizeText(q.Get("has_file"), 16),
		Sort:       config.SanitizeText(q.Get("sort"), 48),
		Page:       page,
		PageSize:   ps,
		ColumnText: parseTableText(q),
		Libraries:  auth.KeyAllowedLibrariesForServer(r.Context(), serverID),
	}
}

func requestActor(r *http.Request) string {
	if u := auth.UserFromContext(r.Context()); u != nil && u.Username != "" {
		return u.Username
	}
	return "api"
}

func registerArrRoutes(r chi.Router, database *db.DB, authSvc *auth.Service, mgr *engine.Manager) {
	// Read routes
	r.Group(func(r chi.Router) {
		r.Use(authSvc.RequireSessionOrAPIKey("read"))

		r.Get("/api/servers/{serverID}/arr/counts", func(w http.ResponseWriter, r *http.Request) {
			wk, ok := requireWorker(w, r, mgr)
			if !ok {
				return
			}
			writeJSON(w, http.StatusOK, database.GetArrCounts(wk.Summary().ID))
		})

		r.Get("/api/servers/{serverID}/arr/items", func(w http.ResponseWriter, r *http.Request) {
			wk, ok := requireWorker(w, r, mgr)
			if !ok {
				return
			}
			q := parseArrItemQuery(r, wk.Summary().ID)
			if r.URL.Query().Get("selection") == "true" {
				ids, err := database.QueryArrItemIDs(q, 5000)
				if err != nil {
					writeErr(w, http.StatusInternalServerError, "Could not load matching items")
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{"items": ids, "total": len(ids)})
				return
			}
			res, err := database.QueryArrItems(q)
			if err != nil {
				writeErr(w, http.StatusInternalServerError, "Could not query Arr items")
				return
			}
			writeJSON(w, http.StatusOK, res)
		})

		r.Get("/api/servers/{serverID}/arr/items/export", func(w http.ResponseWriter, r *http.Request) {
			wk, ok := requireWorker(w, r, mgr)
			if !ok {
				return
			}
			q := parseArrItemQuery(r, wk.Summary().ID)
			q.Page = 1
			q.PageSize = 250
			var all []db.ArrItem
			for {
				page, err := database.QueryArrItems(q)
				if err != nil {
					writeErr(w, http.StatusInternalServerError, "Export failed")
					return
				}
				all = append(all, page.Items...)
				if q.Page >= page.TotalPages || len(all) >= 25000 {
					break
				}
				q.Page++
			}
			if strings.EqualFold(r.URL.Query().Get("format"), "json") {
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				setExportFilename(w, "sweeparr-arr-items", "json")
				_ = json.NewEncoder(w).Encode(map[string]any{"items": all, "exported_count": len(all)})
				return
			}
			w.Header().Set("Content-Type", "text/csv; charset=utf-8")
			setExportFilename(w, "sweeparr-arr-items", "csv")
			_, _ = w.Write([]byte("\ufeff"))
			cw := csv.NewWriter(w)
			_ = cw.Write([]string{"instance", "kind", "library", "title", "series", "season", "episode", "monitored", "has_file", "released", "quality_profile", "quality", "cf_score", "cf_cutoff", "cutoff_met", "in_queue", "last_searched_at", "search_count"})
			for _, it := range all {
				_ = cw.Write([]string{
					csvSafe(it.InstanceName), csvSafe(it.Kind), csvSafe(it.Library), csvSafe(it.Title), csvSafe(it.GrandparentTitle),
					strconv.Itoa(it.ParentIndex), strconv.Itoa(it.ItemIndex),
					strconv.FormatBool(it.Monitored), strconv.FormatBool(it.HasFile), strconv.FormatBool(it.Released),
					csvSafe(it.QualityProfile), csvSafe(it.QualityName),
					strconv.Itoa(it.CustomFormatScore), strconv.Itoa(it.CutoffFormatScore), strconv.FormatBool(it.CutoffMet),
					strconv.FormatBool(it.InQueue), strconv.FormatInt(it.LastSearchedAt, 10), strconv.Itoa(it.SearchCount),
				})
			}
			cw.Flush()
		})

		r.Get("/api/servers/{serverID}/arr/cleaner/queue", func(w http.ResponseWriter, r *http.Request) {
			wk, ok := requireWorker(w, r, mgr)
			if !ok {
				return
			}
			inst := config.SanitizeText(r.URL.Query().Get("instance"), 64)
			strikes, err := database.ListArrQueueStrikes(wk.Summary().ID, inst)
			if err != nil {
				writeErr(w, http.StatusInternalServerError, "Could not load tracked download queue")
				return
			}
			cfg := wk.ArrSettings()
			writeJSON(w, http.StatusOK, map[string]any{
				"items": strikes,
				"limits": map[string]any{
					"stalled_max_strikes":       cfg.Cleaner.StalledMaxStrikes,
					"slow_max_strikes":          cfg.Cleaner.SlowMaxStrikes,
					"import_failed_max_strikes": cfg.Cleaner.ImportFailedMaxStrikes,
					"remove_from_client":        cfg.Cleaner.RemoveFromClient,
					"change_category":           cfg.Cleaner.ChangeCategory,
					"blocklist_release":         cfg.Cleaner.BlocklistRelease,
					"trigger_redownload":        cfg.Cleaner.TriggerRedownload,
					"dry_run":                   cfg.Cleaner.DryRun,
				},
			})
		})

		r.Get("/api/servers/{serverID}/arr/actions", func(w http.ResponseWriter, r *http.Request) {
			wk, ok := requireWorker(w, r, mgr)
			if !ok {
				return
			}
			params := r.URL.Query()
			page, _ := strconv.Atoi(params.Get("page"))
			ps, _ := strconv.Atoi(params.Get("page_size"))
			res, err := database.QueryArrActions(db.ArrActionQuery{
				ServerID:   wk.Summary().ID,
				Search:     config.SanitizeText(params.Get("search"), 256),
				Instance:   config.SanitizeText(params.Get("instance"), 256),
				ActionType: config.SanitizeText(params.Get("action_type"), 128),
				Status:     config.SanitizeText(params.Get("status"), 64),
				Since:      parseTimeRange(params.Get("since")),
				Sort:       config.SanitizeText(params.Get("sort"), 48),
				Page:       page,
				PageSize:   ps,
			})
			if err != nil {
				writeErr(w, http.StatusInternalServerError, "Could not query Arr history")
				return
			}
			writeJSON(w, http.StatusOK, res)
		})

		r.Get("/api/servers/{serverID}/arr/actions/export", func(w http.ResponseWriter, r *http.Request) {
			wk, ok := requireWorker(w, r, mgr)
			if !ok {
				return
			}
			params := r.URL.Query()
			q := db.ArrActionQuery{
				ServerID:   wk.Summary().ID,
				Search:     config.SanitizeText(params.Get("search"), 256),
				Instance:   config.SanitizeText(params.Get("instance"), 256),
				ActionType: config.SanitizeText(params.Get("action_type"), 128),
				Status:     config.SanitizeText(params.Get("status"), 64),
				Since:      parseTimeRange(params.Get("since")),
				Sort:       config.SanitizeText(params.Get("sort"), 48),
				Page:       1,
				PageSize:   250,
			}
			var all []db.ArrAction
			for {
				page, err := database.QueryArrActions(q)
				if err != nil {
					writeErr(w, http.StatusInternalServerError, "Export failed")
					return
				}
				all = append(all, page.Items...)
				if q.Page >= page.TotalPages || len(all) >= 25000 {
					break
				}
				q.Page++
			}
			if strings.EqualFold(params.Get("format"), "json") {
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				setExportFilename(w, "sweeparr-arr-history", "json")
				_ = json.NewEncoder(w).Encode(map[string]any{"items": all, "exported_count": len(all)})
				return
			}
			w.Header().Set("Content-Type", "text/csv; charset=utf-8")
			setExportFilename(w, "sweeparr-arr-history", "csv")
			_, _ = w.Write([]byte("\ufeff"))
			cw := csv.NewWriter(w)
			_ = cw.Write([]string{"time", "instance", "kind", "action_type", "title", "library", "status", "actor", "detail"})
			for _, a := range all {
				_ = cw.Write([]string{
					time.Unix(a.CreatedAt, 0).UTC().Format(time.RFC3339),
					csvSafe(a.InstanceName), csvSafe(a.InstanceKind), csvSafe(a.ActionType),
					csvSafe(a.Title), csvSafe(a.Library), csvSafe(a.Status), csvSafe(a.Actor), csvSafe(a.Detail),
				})
			}
			cw.Flush()
		})

		r.Get("/api/servers/{serverID}/arr/settings", func(w http.ResponseWriter, r *http.Request) {
			wk, ok := requireWorker(w, r, mgr)
			if !ok {
				return
			}
			if !auth.HasScope(r.Context(), "admin") {
				writeErr(w, http.StatusForbidden, "Arr settings require administrator access")
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"settings": wk.ArrSettings(),
			})
		})
	})

	// Scan / Operator action routes
	r.Group(func(r chi.Router) {
		r.Use(authSvc.RequireSessionOrAPIKey("scan"))

		r.Post("/api/servers/{serverID}/arr/sync", func(w http.ResponseWriter, r *http.Request) {
			wk, ok := requireWorker(w, r, mgr)
			if !ok {
				return
			}
			if auth.LibraryRestricted(r.Context()) {
				writeErr(w, http.StatusForbidden, "Arr sync requires access to the whole server")
				return
			}
			synced, err := wk.SyncArrCatalogNow(r.Context(), requestActor(r))
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"synced": synced, "counts": database.GetArrCounts(wk.Summary().ID)})
		})

		r.Post("/api/servers/{serverID}/arr/hunt", func(w http.ResponseWriter, r *http.Request) {
			wk, ok := requireWorker(w, r, mgr)
			if !ok {
				return
			}
			if auth.LibraryRestricted(r.Context()) {
				writeErr(w, http.StatusForbidden, "Arr hunt requires access to the whole server")
				return
			}
			var req struct {
				Mode string `json:"mode"`
			}
			if !decodeJSON(w, r, &req) {
				return
			}
			searched, err := wk.RunArrHuntNow(r.Context(), strings.ToLower(strings.TrimSpace(req.Mode)), requestActor(r))
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"searched": searched, "mode": req.Mode})
		})

		r.Post("/api/servers/{serverID}/arr/items/search", func(w http.ResponseWriter, r *http.Request) {
			wk, ok := requireWorker(w, r, mgr)
			if !ok {
				return
			}
			var req struct {
				Items []db.ArrItemID `json:"items"`
			}
			if !decodeJSON(w, r, &req) {
				return
			}
			if len(req.Items) == 0 || len(req.Items) > 500 {
				writeErr(w, http.StatusBadRequest, "Provide between 1 and 500 items to search")
				return
			}
			searched, err := wk.SearchArrItems(r.Context(), req.Items, requestActor(r))
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"searched": searched})
		})

		r.Post("/api/servers/{serverID}/arr/cleaner/run", func(w http.ResponseWriter, r *http.Request) {
			wk, ok := requireWorker(w, r, mgr)
			if !ok {
				return
			}
			if auth.LibraryRestricted(r.Context()) {
				writeErr(w, http.StatusForbidden, "Queue cleaner requires access to the whole server")
				return
			}
			checked, struck, removed, err := wk.RunArrCleanerNow(r.Context(), requestActor(r))
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"checked": checked, "struck": struck, "removed": removed})
		})

		r.Post("/api/servers/{serverID}/arr/cleaner/reset", func(w http.ResponseWriter, r *http.Request) {
			wk, ok := requireWorker(w, r, mgr)
			if !ok {
				return
			}
			var req struct {
				InstanceName string `json:"instance_name"`
				DownloadID   string `json:"download_id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if err := database.ResetArrQueueStrikes(wk.Summary().ID, config.SanitizeText(req.InstanceName, 64), config.SanitizeText(req.DownloadID, 256)); err != nil {
				writeErr(w, http.StatusInternalServerError, "Could not reset strikes")
				return
			}
			wk.NotifyCatalogChanged()
			writeJSON(w, http.StatusOK, map[string]any{"reset": true})
		})

		r.Post("/api/servers/{serverID}/arr/cleaner/remove", func(w http.ResponseWriter, r *http.Request) {
			wk, ok := requireWorker(w, r, mgr)
			if !ok {
				return
			}
			if auth.LibraryRestricted(r.Context()) {
				writeErr(w, http.StatusForbidden, "Removing queue downloads requires access to the whole server")
				return
			}
			var req struct {
				InstanceName      string `json:"instance_name"`
				DownloadID        string `json:"download_id"`
				RemoveFromClient  *bool  `json:"remove_from_client"`
				ChangeCategory    *bool  `json:"change_category"`
				BlocklistRelease  *bool  `json:"blocklist_release"`
				TriggerRedownload *bool  `json:"trigger_redownload"`
			}
			if !decodeJSON(w, r, &req) {
				return
			}
			if strings.TrimSpace(req.InstanceName) == "" || strings.TrimSpace(req.DownloadID) == "" {
				writeErr(w, http.StatusBadRequest, "instance_name and download_id are required")
				return
			}
			if err := wk.RemoveArrQueueItem(r.Context(), req.InstanceName, req.DownloadID, req.RemoveFromClient, req.BlocklistRelease, req.TriggerRedownload, req.ChangeCategory, requestActor(r)); err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"removed": true})
		})

		r.Post("/api/servers/{serverID}/arr/pause", func(w http.ResponseWriter, r *http.Request) {
			wk, ok := requireWorker(w, r, mgr)
			if !ok {
				return
			}
			if auth.LibraryRestricted(r.Context()) {
				writeErr(w, http.StatusForbidden, "Pausing Arr automation requires access to the whole server")
				return
			}
			var req struct {
				Paused *bool `json:"paused"`
			}
			if !decodeJSON(w, r, &req) {
				return
			}
			if req.Paused == nil {
				writeErr(w, http.StatusBadRequest, "paused is required")
				return
			}
			if err := wk.PauseArr(*req.Paused); err != nil {
				writeErr(w, http.StatusInternalServerError, "Could not update Arr pause state")
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"paused": *req.Paused})
		})

		r.Post("/api/servers/{serverID}/arr/actions/clear", func(w http.ResponseWriter, r *http.Request) {
			wk, ok := requireWorker(w, r, mgr)
			if !ok {
				return
			}
			if auth.LibraryRestricted(r.Context()) {
				writeErr(w, http.StatusForbidden, "Clearing Arr history requires access to the whole server")
				return
			}
			if err := database.ClearArrActions(wk.Summary().ID); err != nil {
				writeErr(w, http.StatusInternalServerError, "Could not clear Arr history")
				return
			}
			wk.NotifyCatalogChanged()
			writeJSON(w, http.StatusOK, map[string]any{"cleared": true})
		})
	})

	// Admin settings & test routes
	r.Group(func(r chi.Router) {
		r.Use(authSvc.RequireSessionOrAPIKey("admin"))

		r.With(authSvc.RequireSecurityVerification).Put("/api/servers/{serverID}/arr/settings", func(w http.ResponseWriter, r *http.Request) {
			wk, ok := requireWorker(w, r, mgr)
			if !ok {
				return
			}
			if !auth.HasScope(r.Context(), "admin") {
				writeErr(w, http.StatusForbidden, "Updating Arr settings requires administrator access")
				return
			}
			var next config.ArrConfig
			if !decodeJSON(w, r, &next) {
				return
			}
			if err := wk.SetArrSettings(next); err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			database.AddEventUser(wk.Summary().ID, "info", "config", requestActor(r), fmt.Sprintf("Updated Arr settings (%d instance(s))", len(next.Instances)))
			writeJSON(w, http.StatusOK, map[string]any{
				"settings": wk.ArrSettings(),
			})
		})

		r.Post("/api/servers/{serverID}/arr/test", func(w http.ResponseWriter, r *http.Request) {
			wk, ok := requireWorker(w, r, mgr)
			if !ok {
				return
			}
			if !auth.HasScope(r.Context(), "admin") {
				writeErr(w, http.StatusForbidden, "Testing Arr connections requires administrator access")
				return
			}
			var inst config.ArrInstance
			if !decodeJSON(w, r, &inst) {
				return
			}
			st, err := wk.TestArrInstance(r.Context(), inst)
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":            true,
				"app_name":      st.AppName,
				"instance_name": st.InstanceName,
				"version":       st.Version,
			})
		})
	})
}
