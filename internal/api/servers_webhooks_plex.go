package api

import (
	"encoding/json"
	"github.com/fabsau/sweeparr/internal/auth"
	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/engine"
	"github.com/go-chi/chi/v5"
	"net/http"
	"strings"
)

func registerServerWebhookPlexRoutes(r chi.Router, authSvc *auth.Service, mgr *engine.Manager) {
	handlePlexWebhook := func(w http.ResponseWriter, r *http.Request) {
		if pathSrv := config.SanitizeText(chi.URLParam(r, "serverID"), 64); pathSrv != "" {
			if _, ok := requireWorker(w, r, mgr); !ok {
				return
			}
		} else if srvID := config.SanitizeText(r.URL.Query().Get("server_id"), 64); srvID != "" {
			if !auth.CanAccessServerForRequest(r.Context(), srvID) {
				writeErr(w, http.StatusForbidden, "Access to this server is denied")
				return
			}
		}
		var rawPayload []byte
		ct := strings.ToLower(r.Header.Get("Content-Type"))
		if strings.HasPrefix(ct, "multipart/form-data") {
			r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
			if err := r.ParseMultipartForm(2 << 20); err == nil { //nolint:gosec // body capped immediately above via http.MaxBytesReader
				if p := strings.TrimSpace(r.FormValue("payload")); p != "" {
					rawPayload = []byte(p)
				}
			}
		}
		var hook struct {
			Event  string `json:"event"`
			Server struct {
				Title string `json:"title"`
				UUID  string `json:"uuid"`
			} `json:"Server"`
			Metadata struct {
				RatingKey           string `json:"ratingKey"`
				Type                string `json:"type"`
				Title               string `json:"title"`
				LibrarySectionTitle string `json:"librarySectionTitle"`
			} `json:"Metadata"`
		}
		if len(rawPayload) > 0 {
			_ = json.Unmarshal(rawPayload, &hook)
		} else {
			_ = json.NewDecoder(r.Body).Decode(&hook)
		}

		ev := config.SanitizeText(hook.Event, 64)
		if ev == "" {
			writeErr(w, http.StatusBadRequest, "Missing Plex webhook payload")
			return
		}
		// Ignore non-addition events (e.g. media.play, media.scrobble) with 200 OK so Plex keeps the webhook healthy.
		if ev != "library.new" {
			writeJSON(w, http.StatusOK, map[string]any{
				"accepted": true,
				"ignored":  true,
				"event":    ev,
			})
			return
		}

		targets, ok := resolveWebhookTargets(w, r, mgr, hook.Server.Title)
		if !ok {
			return
		}
		if len(targets) == 0 && strings.TrimSpace(hook.Server.Title) != "" {
			targets, ok = resolveWebhookTargets(w, r, mgr, "")
			if !ok {
				return
			}
		}

		rk := config.SanitizeText(hook.Metadata.RatingKey, 64)
		libTitle := config.SanitizeText(hook.Metadata.LibrarySectionTitle, 256)
		kind := strings.ToLower(config.SanitizeText(hook.Metadata.Type, 32))
		directItem := rk != "" && (kind == "movie" || kind == "episode" || kind == "track")

		triggered := make([]string, 0, len(targets))
		queuedCount := 0
		if libTitle == "" && auth.LibraryRestricted(r.Context()) {
			writeJSON(w, http.StatusOK, map[string]any{"accepted": true, "ignored": true, "reason": "library_not_permitted"})
			return
		}
		for _, wk := range targets {
			sid := wk.Summary().ID
			if !auth.CanAccessLibraryForRequest(r.Context(), libTitle, sid) {
				continue
			}
			if directItem {
				if _, queued, err := wk.IngestItem(r.Context(), rk, libTitle, func(l string) bool { return auth.CanAccessLibraryForRequest(r.Context(), l, sid) }); err == nil { //nolint:contextcheck // passes request context into callback
					triggered = append(triggered, sid)
					if queued {
						queuedCount++
					}
					continue
				}
			}
			// Container-level addition (show/season/album) or fallback: trigger fast delta sync.
			if auth.LibraryRestricted(r.Context()) {
				continue
			}
			wk.TriggerRefresh(false)
			triggered = append(triggered, sid)
		}
		mode := "delta_sync"
		if directItem {
			mode = "item_ingest"
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"accepted":   true,
			"source":     "plex",
			"event":      ev,
			"mode":       mode,
			"rating_key": rk,
			"library":    libTitle,
			"queued":     queuedCount,
			"servers":    triggered,
		})
	}

	r.With(authSvc.RequireSessionOrAPIKey("webhook")).Post("/webhooks/plex", handlePlexWebhook)
	r.With(authSvc.RequireSessionOrAPIKey("webhook")).Post("/servers/{serverID}/webhooks/plex", handlePlexWebhook)

	// Native Arr webhook handler (Sonarr, Radarr, Lidarr, scripts) — full Autopulse/Autoscan replacement.
	// Coalesces season/album bursts per directory, triggers targeted Plex library refresh, waits for pickup,
	// and automatically queues all newly imported/incomplete items for capability analysis.
}
