package api

import (
	"encoding/csv"
	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/engine"
	"github.com/go-chi/chi/v5"
	"net/http"
	"strconv"
	"strings"
	"time"
)

func registerServerReadHistoryRoutes(r chi.Router, database *db.DB, mgr *engine.Manager) {
	r.Get("/api/servers/{serverID}/scan-failures", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		itemKey := config.SanitizeText(r.URL.Query().Get("item_key"), 512)
		if itemKey == "" {
			writeErr(w, http.StatusBadRequest, "An item key is required")
			return
		}
		failures, err := database.RecentScanFailures(wk.Summary().ID, itemKey)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "Could not read scan failures")
			return
		}
		writeJSON(w, http.StatusOK, failures)
	})

	r.Get("/api/servers/{serverID}/history", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		sid := wk.Summary().ID
		q := r.URL.Query()
		page, _ := strconv.Atoi(q.Get("page"))
		ps, _ := strconv.Atoi(q.Get("page_size"))
		if ps > 500 {
			ps = 500
		}
		search := config.SanitizeText(q.Get("search"), 256)
		library := config.SanitizeText(q.Get("library"), 256)
		status := config.SanitizeText(q.Get("status"), 64)
		info := config.SanitizeText(q.Get("info"), 64)
		since := parseSince(q.Get("since"))
		columns := db.HistoryColumnFilters{Text: parseTableText(q), Added: config.SanitizeText(q.Get("added_cap"), 128), Missing: config.SanitizeText(q.Get("missing_cap"), 128)}
		if q.Get("selection") == "true" {
			items, err := database.QueryHistorySelection(sid, search, library, status, info, since, columns)
			if err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"items": items})
			return
		}
		res, err := database.QueryScanHistoryPage(sid, search, library, status, info, since, config.SanitizeText(q.Get("sort"), 64), page, ps, columns)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})

	r.Get("/api/servers/{serverID}/history/export", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		q := r.URL.Query()
		res, err := database.QueryScanHistoryPage(
			wk.Summary().ID,
			config.SanitizeText(q.Get("search"), 256),
			config.SanitizeText(q.Get("library"), 256),
			config.SanitizeText(q.Get("status"), 64),
			config.SanitizeText(q.Get("info"), 64),
			parseSince(q.Get("since")),
			config.SanitizeText(q.Get("sort"), 64),
			1, 250,
			db.HistoryColumnFilters{Text: parseTableText(q), Added: config.SanitizeText(q.Get("added_cap"), 128), Missing: config.SanitizeText(q.Get("missing_cap"), 128)},
		)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		if q.Get("format") == "json" {
			setExportFilename(w, "sweeparr-history", "json")
			writeJSON(w, http.StatusOK, res.Items)
			return
		}
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		setExportFilename(w, "sweeparr-history", "csv")
		cw := csv.NewWriter(w)
		_ = cw.Write([]string{"Time", "Title", "Library", "Status", "Added", "Missing", "DurationMs", "Bytes", "Actor", "Detail"})
		for _, h := range res.Items {
			_ = cw.Write([]string{
				time.Unix(h.FinishedAt, 0).UTC().Format(time.RFC3339),
				csvSafe(h.Title), csvSafe(h.Library), csvSafe(h.Status),
				csvSafe(strings.Join(h.AddedCaps, ", ")),
				csvSafe(strings.Join(h.MissingCaps, ", ")),
				strconv.FormatInt(h.DurationMs, 10),
				strconv.FormatInt(h.Bytes, 10),
				csvSafe(h.QueuedBy),
				csvSafe(h.Detail),
			})
		}
		cw.Flush()
	})

	r.Get("/api/servers/{serverID}/blocklist", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		sid := wk.Summary().ID
		q := r.URL.Query()
		page, _ := strconv.Atoi(q.Get("page"))
		ps, _ := strconv.Atoi(q.Get("page_size"))
		if ps > 500 {
			ps = 500
		}
		search := config.SanitizeText(q.Get("search"), 256)
		library := config.SanitizeText(q.Get("library"), 256)
		since := parseSince(q.Get("since"))
		columns := db.BlocklistColumnFilters{Text: parseTableText(q), Capability: config.SanitizeText(q.Get("capability"), 128)}
		if q.Get("selection") == "true" {
			keys, err := database.QueryBlocklistSelection(sid, search, library, since, columns)
			if err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"keys": keys})
			return
		}
		res, err := database.QueryBlocklistPage(sid, search, library, since, config.SanitizeText(q.Get("sort"), 64), page, ps, columns)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})

	r.Get("/api/servers/{serverID}/blocklist/export", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		q := r.URL.Query()
		res, err := database.QueryBlocklistPage(
			wk.Summary().ID,
			config.SanitizeText(q.Get("search"), 256),
			config.SanitizeText(q.Get("library"), 256),
			parseSince(q.Get("since")),
			config.SanitizeText(q.Get("sort"), 64),
			1, 250,
			db.BlocklistColumnFilters{Text: parseTableText(q), Capability: config.SanitizeText(q.Get("capability"), 128)},
		)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		if q.Get("format") == "json" {
			setExportFilename(w, "sweeparr-blocklist", "json")
			writeJSON(w, http.StatusOK, res.Items)
			return
		}
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		setExportFilename(w, "sweeparr-blocklist", "csv")
		cw := csv.NewWriter(w)
		_ = cw.Write([]string{"Time", "Title", "Library", "MissingCapabilities", "BlocklistedBy"})
		for _, it := range res.Items {
			ts := it.BlocklistedAt
			if ts == 0 {
				ts = it.UpdatedAt
			}
			_ = cw.Write([]string{
				time.Unix(ts, 0).UTC().Format(time.RFC3339),
				csvSafe(it.Title), csvSafe(it.Library),
				csvSafe(strings.Join(it.Missing, ", ")),
				csvSafe(it.BlocklistedBy),
			})
		}
		cw.Flush()
	})

	r.Get("/api/servers/{serverID}/events", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		sid := wk.Summary().ID
		q := r.URL.Query()
		page, _ := strconv.Atoi(q.Get("page"))
		ps, _ := strconv.Atoi(q.Get("page_size"))
		if ps <= 0 {
			ps, _ = strconv.Atoi(q.Get("limit"))
		}
		if ps > 500 {
			ps = 500
		}
		res, err := database.QueryEvents(
			sid,
			config.SanitizeText(q.Get("level"), 128),
			config.SanitizeText(q.Get("category"), 128),
			config.SanitizeText(q.Get("search"), 256),
			parseSince(q.Get("since")),
			config.SanitizeText(q.Get("sort"), 32),
			page, ps,
			parseTableText(q),
		)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})

	r.Get("/api/servers/{serverID}/events/export", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		q := r.URL.Query()
		res, err := database.QueryEvents(
			wk.Summary().ID,
			config.SanitizeText(q.Get("level"), 128),
			config.SanitizeText(q.Get("category"), 128),
			config.SanitizeText(q.Get("search"), 256),
			parseSince(q.Get("since")),
			config.SanitizeText(q.Get("sort"), 32),
			1, 250,
			parseTableText(q),
		)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		if q.Get("format") == "json" {
			setExportFilename(w, "sweeparr-logs", "json")
			writeJSON(w, http.StatusOK, res.Events)
			return
		}
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		setExportFilename(w, "sweeparr-logs", "csv")
		cw := csv.NewWriter(w)
		_ = cw.Write([]string{"Time", "Level", "Category", "Actor", "Message"})
		for _, ev := range res.Events {
			_ = cw.Write([]string{
				time.Unix(ev.TS, 0).UTC().Format(time.RFC3339),
				csvSafe(ev.Level), csvSafe(ev.Category), csvSafe(ev.Username), csvSafe(ev.Message),
			})
		}
		cw.Flush()
	})

	r.Get("/api/servers/{serverID}/plex/settings-check", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		rows, err := wk.CheckPlexSettings(r.Context())
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "checks": rows})
	})

	r.Get("/api/servers/{serverID}/plex/thumb", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		p := r.URL.Query().Get("path")
		if !rePlexThumbPath.MatchString(p) {
			writeErr(w, http.StatusBadRequest, "Invalid thumbnail path")
			return
		}
		body, ctype, err := wk.FetchThumb(r.Context(), p)
		if err != nil {
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
		w.Header().Set("Content-Type", ctype)
		w.Header().Set("Cache-Control", "private, max-age=300")
		_, _ = w.Write(body) //nolint:gosec // JSON/CSV API export with explicit Content-Type header
	})
}
