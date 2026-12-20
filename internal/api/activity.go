package api

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/fabsau/sweeparr/internal/auth"
	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/engine"
	"github.com/go-chi/chi/v5"
)

func registerActivityRoutes(r chi.Router, database *db.DB, authSvc *auth.Service, mgr *engine.Manager) {
	r.Group(func(r chi.Router) {
		r.Use(authSvc.RequireSessionOrAPIKey("read"))
		handler := func(w http.ResponseWriter, r *http.Request) {
			wk, ok := requireWorker(w, r, mgr)
			if !ok {
				return
			}
			sid := wk.Summary().ID
			params := r.URL.Query()
			page, _ := strconv.Atoi(params.Get("page"))
			size, _ := strconv.Atoi(params.Get("page_size"))
			q := db.ActivityQuery{ActiveItem: wk.CurrentItemKey(), History: params.Get("view") == "history", Page: page, PageSize: size, Since: parseTimeRange(params.Get("since")), Libraries: auth.KeyAllowedLibrariesForServer(r.Context(), sid)}
			text := parseTableText(params)
			q.ItemKey = config.SanitizeText(params.Get("item_key"), 512)
			q.Title = text.Title
			q.Actor = text.Actor
			q.Search = config.SanitizeText(params.Get("search"), 256)
			q.Status = config.SanitizeText(params.Get("status"), 128)
			q.Operation = config.SanitizeText(params.Get("operation"), 128)
			q.Library = config.SanitizeText(params.Get("library"), 256)
			q.Capability = config.SanitizeText(params.Get("capability"), 256)
			q.Sort = config.SanitizeText(params.Get("sort"), 48)
			if auth.LibraryRestricted(r.Context()) && len(q.Libraries) == 0 {
				writeErr(w, 403, "No library access on this server")
				return
			}
			if params.Get("selection") == "true" && !strings.HasSuffix(r.URL.Path, "/export") {
				items := []db.ActivityRow{}
				err := database.WalkActivity(r.Context(), sid, q, func(a db.ActivityRow) error {
					if len(items) >= 10000 {
						return fmt.Errorf("select at most 10000 operations; narrow the filters")
					}
					items = append(items, a)
					return nil
				})
				if err != nil {
					writeErr(w, 400, "Select at most 10000 operations; narrow the filters")
					return
				}
				writeJSON(w, 200, map[string]any{"items": items})
				return
			}
			if !strings.HasSuffix(r.URL.Path, "/export") {
				result, err := database.ActivityPage(r.Context(), sid, q)
				if err != nil {
					writeErr(w, 500, "Could not read activity")
					return
				}
				writeJSON(w, 200, result)
				return
			}
			w.Header().Set("Trailer", "X-Export-Status")
			if params.Get("format") == "json" {
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				setExportFilename(w, "sweeparr-activity", "json")
				_, _ = w.Write([]byte("["))
				first := true
				enc := json.NewEncoder(w)
				err := database.WalkActivity(r.Context(), sid, q, func(a db.ActivityRow) error {
					if !first {
						if _, err := w.Write([]byte(",")); err != nil {
							return err
						}
					}
					first = false
					return enc.Encode(a)
				})
				if err == nil {
					_, _ = w.Write([]byte("]"))
					w.Header().Set("X-Export-Status", "complete")
				} else {
					w.Header().Set("X-Export-Status", "failed")
				}
				return
			}
			w.Header().Set("Content-Type", "text/csv; charset=utf-8")
			setExportFilename(w, "sweeparr-activity", "csv")
			cw := csv.NewWriter(w)
			_ = cw.Write([]string{"Time", "Operation", "Title", "Library", "Status", "Bytes", "Actor", "Detail"})
			err := database.WalkActivity(r.Context(), sid, q, func(a db.ActivityRow) error {
				return cw.Write([]string{time.Unix(a.Time, 0).UTC().Format(time.RFC3339), csvSafe(a.Operation), csvSafe(a.Title), csvSafe(a.Library), csvSafe(a.Status), strconv.FormatInt(a.Bytes, 10), csvSafe(a.Actor), csvSafe(a.Detail)})
			})
			cw.Flush()
			if err == nil && cw.Error() == nil {
				w.Header().Set("X-Export-Status", "complete")
			} else {
				w.Header().Set("X-Export-Status", "failed")
			}
		}
		r.Get("/api/servers/{serverID}/activity/operations", handler)
		r.Get("/api/servers/{serverID}/activity/operations/export", handler)
	})
	r.Group(func(r chi.Router) {
		r.Use(authSvc.RequireSessionOrAPIKey("scan"))
		r.Post("/api/servers/{serverID}/activity/history/clear", func(w http.ResponseWriter, r *http.Request) {
			wk, ok := requireWorker(w, r, mgr)
			if !ok {
				return
			}
			if auth.LibraryRestricted(r.Context()) {
				writeErr(w, 403, "Clearing history requires access to the whole server")
				return
			}
			if err := database.ClearActivityHistory(wk.Summary().ID); err != nil {
				writeErr(w, 500, "Could not clear activity history")
				return
			}
			wk.NotifyCatalogChanged()
			writeJSON(w, 200, map[string]any{"cleared": true})
		})

		r.Post("/api/servers/{serverID}/control/pause-all", func(w http.ResponseWriter, r *http.Request) {
			wk, ok := requireWorker(w, r, mgr)
			if !ok {
				return
			}
			if auth.LibraryRestricted(r.Context()) {
				writeErr(w, 403, "Pause all requires access to the whole server")
				return
			}
			var req struct {
				Paused *bool `json:"paused"`
			}
			if !decodeJSON(w, r, &req) {
				return
			}
			if req.Paused == nil {
				writeErr(w, 400, "paused is required")
				return
			}
			if err := wk.PauseUploads(*req.Paused); err != nil {
				writeErr(w, 500, "Could not change transfer pause state")
				return
			}
			_ = wk.PauseArr(*req.Paused)
			if *req.Paused {
				wk.Pause(0)
			} else {
				wk.Resume()
			}
			writeJSON(w, 200, statusForRequest(r, wk))
		})
	})
}
