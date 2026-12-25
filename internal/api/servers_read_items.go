package api

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/engine"
	"github.com/go-chi/chi/v5"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

func registerServerReadItemsRoutes(r chi.Router, database *db.DB, mgr *engine.Manager) {
	r.Get("/api/servers", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"servers": filterServersForUser(r, mgr.ListServers())})
	})

	r.Get("/api/servers/{serverID}/status", func(w http.ResponseWriter, r *http.Request) {
		if wk, ok := requireWorker(w, r, mgr); ok {
			writeJSON(w, http.StatusOK, statusForRequest(r, wk))
		}
	})

	r.Get("/api/servers/{serverID}/stream", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		flusher, ok := w.(http.Flusher)
		if !ok {
			writeErr(w, http.StatusInternalServerError, "Streaming unsupported")
			return
		}
		ch, unsub := wk.Subscribe()
		defer unsub()

		send := func() {
			b, _ := json.Marshal(statusForRequest(r, wk))
			_, _ = fmt.Fprintf(w, "event: status\ndata: %s\n\n", b)
			flusher.Flush()
		}
		send()
		tk := time.NewTicker(15 * time.Second)
		defer tk.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case <-wk.Done():
				return
			case <-ch:
				send()
			case <-tk.C:
				_, _ = fmt.Fprintf(w, ": ping\n\n")
				flusher.Flush()
			}
		}
	})

	r.Get("/api/servers/{serverID}/items", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireWorker(w, r, mgr); !ok {
			return
		}
		res, err := database.QueryItems(parseItemQuery(r))
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})

	r.Get("/api/servers/{serverID}/groups", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireWorker(w, r, mgr); !ok {
			return
		}
		res, err := database.QueryGroups(parseItemQuery(r))
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})

	r.Get("/api/servers/{serverID}/export", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireWorker(w, r, mgr); !ok {
			return
		}
		w.Header().Set("Trailer", "X-Export-Status")
		query := parseItemQuery(r)
		if strings.EqualFold(r.URL.Query().Get("format"), "json") {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			setExportFilename(w, "sweeparr-export", "json")
			_, _ = io.WriteString(w, `{"items":[`)
			count := 0
			enc := json.NewEncoder(w)
			err := database.WalkItems(query, func(item db.MediaItem) error {
				if count > 0 {
					if _, err := io.WriteString(w, ","); err != nil {
						return err
					}
				}
				count++
				return enc.Encode(item)
			})
			if err != nil {
				w.Header().Set("X-Export-Status", "failed")
				return
			}
			_, _ = fmt.Fprintf(w, `],"exported_count":%d}`, count)
			w.Header().Set("X-Export-Status", "complete")
			return
		}
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		setExportFilename(w, "sweeparr-export", "csv")
		_, _ = io.WriteString(w, "\ufeff")
		cw := csv.NewWriter(w)
		_ = cw.Write([]string{"key", "library", "kind", "title", "show_or_artist", "season_or_album", "status", "bytes", "missing", "attempts", "last_error", "added_at", "updated_at", "transfer_status", "transfer_details", "arr_has_file", "arr_cf_score", "arr_cf_cutoff", "arr_cutoff_met"})
		err := database.WalkItems(query, func(it db.MediaItem) error {
			status, detail := "", ""
			if it.Transfer != nil {
				status = it.Transfer.Status
				data, _ := json.Marshal(it.Transfer)
				detail = string(data)
			}
			arrHasFile, arrScore, arrCutoff, arrCutoffMet := "", "", "", ""
			if it.Arr != nil {
				arrHasFile = strconv.FormatBool(it.Arr.HasFile)
				arrScore = strconv.Itoa(it.Arr.CustomFormatScore)
				arrCutoff = strconv.Itoa(it.Arr.CutoffFormatScore)
				arrCutoffMet = strconv.FormatBool(it.Arr.CutoffMet)
			}
			return cw.Write([]string{csvSafe(it.Key), csvSafe(it.Library), csvSafe(it.Kind), csvSafe(it.Title), csvSafe(it.GrandparentTitle), csvSafe(it.ParentTitle), csvSafe(it.Status), strconv.FormatInt(it.Bytes, 10), csvSafe(strings.Join(it.Missing, "; ")), strconv.Itoa(it.Attempts), csvSafe(it.LastError), strconv.FormatInt(it.AddedAt, 10), strconv.FormatInt(it.UpdatedAt, 10), csvSafe(status), csvSafe(detail), arrHasFile, arrScore, arrCutoff, arrCutoffMet})
		})
		cw.Flush()
		if err != nil || cw.Error() != nil {
			w.Header().Set("X-Export-Status", "failed")
		} else {
			w.Header().Set("X-Export-Status", "complete")
		}

	})

	r.Get("/api/servers/{serverID}/items/keys", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireWorker(w, r, mgr); !ok {
			return
		}
		keys, err := database.QueryMatchingKeys(parseItemQuery(r), 25000)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"keys": keys, "total": len(keys)})
	})

	r.Get("/api/servers/{serverID}/queue", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		sid := wk.Summary().ID
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if limit < 0 {
			limit = 0
		} else if limit > 500 {
			limit = 500
		}
		prio, auto, prioCount, err := database.GetQueuePreview(sid, limit)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		history, _ := database.QueryScanHistory(sid, 100)
		blocklist, _ := database.QueryBlocklist(sid, 250)
		st := wk.GetStatus()
		daemonMap, _ := st["daemon"].(map[string]any)
		writeJSON(w, http.StatusOK, map[string]any{
			"prioritized":       prio,
			"automatic":         auto,
			"prioritized_count": prioCount,
			"current_item":      daemonMap["current_item"],
			"history":           history,
			"blocklist":         blocklist,
		})
	})

	r.Get("/api/servers/{serverID}/activity/counts", func(w http.ResponseWriter, r *http.Request) {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return
		}
		counts, err := database.ActivityCounts(wk.Summary().ID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "Could not read activity totals")
			return
		}
		writeJSON(w, http.StatusOK, counts)
	})

}
