package api

import (
	"encoding/csv"
	"encoding/json"
	"github.com/fabsau/sweeparr/internal/auth"
	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/engine"
	"github.com/go-chi/chi/v5"
	"io"
	"net/http"
	"strconv"
	"time"
)

func registerServerReadTransfersRoutes(r chi.Router, database *db.DB, mgr *engine.Manager) {
	r.Get("/api/servers/{serverID}/uploads/settings", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		if !auth.HasScope(r.Context(), "admin") {
			writeErr(w, http.StatusForbidden, "transfer settings require administrator access")
			return
		}
		out := wk.TransferSettings()
		writeJSON(w, http.StatusOK, map[string]any{"settings": out})
	})
	r.Get("/api/servers/{serverID}/download-clients", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"clients": wk.DownloadClients()})
	})
	r.Get("/api/servers/{serverID}/uploads/accounts", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		if !auth.HasScope(r.Context(), "admin") || auth.LibraryRestricted(r.Context()) {
			writeErr(w, http.StatusForbidden, "account status requires unrestricted administrator access")
			return
		}
		pools, err := wk.TransferAccountPools()
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "could not read rclone account status")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"pools": pools})
	})
	r.Get("/api/servers/{serverID}/uploads/maintenance", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		if !auth.HasScope(r.Context(), "admin") || auth.LibraryRestricted(r.Context()) {
			writeErr(w, http.StatusForbidden, "viewing maintenance tasks requires administrator access")
			return
		}
		names := wk.UploadMaintenanceNames()

		writeJSON(w, http.StatusOK, map[string]any{"names": names})
	})

	uploadJobs := func(w http.ResponseWriter, r *http.Request, export bool) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		q := r.URL.Query()
		page, _ := strconv.Atoi(q.Get("page"))
		pageSize, _ := strconv.Atoi(q.Get("page_size"))
		filters := db.UploadFilters{
			ItemKey:       config.SanitizeText(q.Get("item_key"), 512),
			IncludeHidden: q.Get("include_hidden") == "true",
			Search:        config.SanitizeText(q.Get("search"), 256),
			Title:         config.SanitizeText(q.Get("column_title"), 128),
			Path:          config.SanitizeText(q.Get("column_path"), 128),
			Status:        config.SanitizeText(q.Get("status"), 80),
			Kind:          config.SanitizeText(q.Get("kind"), 80),
			Sort:          config.SanitizeText(q.Get("sort"), 48),
			Finished:      q.Get("finished") == "true",
			Since:         parseSince(q.Get("since")),
			Libraries:     auth.KeyAllowedLibrariesFromContext(r.Context()),
		}
		if !export {
			items, total, err := database.UploadJobs(wk.Summary().ID, page, pageSize, filters)
			if err != nil {
				writeErr(w, http.StatusInternalServerError, "could not read transfer history")
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": total})
			return
		}

		w.Header().Set("Trailer", "X-Export-Status")
		var visit func(db.UploadJob) error
		var finish func() error
		if q.Get("format") == "json" {
			setExportFilename(w, "sweeparr-transfers", "json")
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_, _ = io.WriteString(w, "[")
			first := true
			encoder := json.NewEncoder(w)
			visit = func(job db.UploadJob) error {
				if !first {
					if _, err := io.WriteString(w, ","); err != nil {
						return err
					}
				}
				first = false
				return encoder.Encode(job)
			}
			finish = func() error { _, err := io.WriteString(w, "]"); return err }
		} else {
			setExportFilename(w, "sweeparr-transfers", "csv")
			w.Header().Set("Content-Type", "text/csv; charset=utf-8")
			out := csv.NewWriter(w)
			_ = out.Write([]string{"Received", "Title", "Operation", "Library", "Status", "Bytes", "Error"})
			visit = func(job db.UploadJob) error {
				return out.Write([]string{time.Unix(job.CreatedAt, 0).UTC().Format(time.RFC3339), csvSafe(job.Title), csvSafe(job.Kind), csvSafe(job.Library), csvSafe(job.Status), strconv.FormatInt(job.Bytes, 10), csvSafe(job.Error)})
			}
			finish = func() error { out.Flush(); return out.Error() }
		}
		if err := database.WalkUploads(r.Context(), wk.Summary().ID, filters, visit); err != nil {
			w.Header().Set("X-Export-Status", "failed")
			return
		}
		if err := finish(); err != nil {
			w.Header().Set("X-Export-Status", "failed")
			return
		}
		w.Header().Set("X-Export-Status", "complete")
	}
	r.Get("/api/servers/{serverID}/uploads", func(w http.ResponseWriter, r *http.Request) { uploadJobs(w, r, false) })
	r.Get("/api/servers/{serverID}/uploads/export", func(w http.ResponseWriter, r *http.Request) { uploadJobs(w, r, true) })

}
