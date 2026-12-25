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

func registerServerWebhookArrRoutes(r chi.Router, authSvc *auth.Service, mgr *engine.Manager) {
	handleArrWebhook := func(w http.ResponseWriter, r *http.Request) {
		targets, ok := resolveWebhookTargets(w, r, mgr, "")
		if !ok {
			return
		}

		var payload struct {
			EventType string   `json:"eventType"`
			Source    string   `json:"source"`
			Library   string   `json:"library"`
			Path      string   `json:"path"`
			Dir       string   `json:"dir"`
			Paths     []string `json:"paths"`
			Instance  string   `json:"instanceName"`
			Series    *struct {
				Title string `json:"title"`
				Path  string `json:"path"`
			} `json:"series"`
			EpisodeFile *struct {
				Path         string `json:"path"`
				RelativePath string `json:"relativePath"`
			} `json:"episodeFile"`
			EpisodeFiles []struct {
				Path         string `json:"path"`
				RelativePath string `json:"relativePath"`
			} `json:"episodeFiles"`
			RenamedEpisodeFiles []struct {
				Path string `json:"path"`
			} `json:"renamedEpisodeFiles"`
			Movie *struct {
				Title      string `json:"title"`
				FolderPath string `json:"folderPath"`
			} `json:"movie"`
			MovieFile *struct {
				Path         string `json:"path"`
				RelativePath string `json:"relativePath"`
			} `json:"movieFile"`
			Artist *struct {
				Name string `json:"name"`
				Path string `json:"path"`
			} `json:"artist"`
			Album *struct {
				Title string `json:"title"`
			} `json:"album"`
			TrackFiles []struct {
				Path string `json:"path"`
			} `json:"trackFiles"`
		}
		_ = json.NewDecoder(r.Body).Decode(&payload)

		source := config.SanitizeText(payload.Source, 32)
		if source == "" {
			switch {
			case payload.Series != nil || payload.EpisodeFile != nil || len(payload.EpisodeFiles) > 0:
				source = "Sonarr"
			case payload.Movie != nil || payload.MovieFile != nil:
				source = "Radarr"
			case payload.Artist != nil || payload.Album != nil || len(payload.TrackFiles) > 0:
				source = "Lidarr"
			case payload.Instance != "":
				source = config.SanitizeText(payload.Instance, 32)
			default:
				source = "Webhook"
			}
		}

		evType := strings.TrimSpace(payload.EventType)
		if strings.EqualFold(evType, "Test") {
			writeJSON(w, http.StatusOK, map[string]any{
				"accepted": true,
				"test":     true,
				"source":   source,
			})
			return
		}

		// Sonarr and Radarr's Download webhook is sent after import. A grab
		// or a failed download/import must never request a Plex refresh.
		switch strings.ToLower(evType) {
		case "grab", "failed", "downloadfailed", "downloadfailure", "importfailed", "importfailure", "episodefiledelete", "moviefiledelete":
			writeJSON(w, http.StatusOK, map[string]any{"accepted": true, "ignored": true, "source": source, "event": evType})
			return
		}

		var paths []string
		var titles []string
		addPath := func(p string) {
			p = strings.TrimSpace(p)
			if p != "" {
				paths = append(paths, p)
			}
		}
		addTitle := func(tt string) {
			tt = strings.TrimSpace(tt)
			if tt != "" {
				titles = append(titles, tt)
			}
		}

		if qDir := strings.TrimSpace(r.URL.Query().Get("dir")); qDir != "" {
			addPath(qDir)
		}
		if qPath := strings.TrimSpace(r.URL.Query().Get("path")); qPath != "" {
			addPath(qPath)
		}
		addPath(payload.Path)
		addPath(payload.Dir)
		for _, p := range payload.Paths {
			addPath(p)
		}
		if payload.EpisodeFile != nil {
			if payload.EpisodeFile.Path != "" {
				addPath(payload.EpisodeFile.Path)
			} else if payload.Series != nil && payload.Series.Path != "" && payload.EpisodeFile.RelativePath != "" {
				addPath(strings.TrimRight(payload.Series.Path, "/") + "/" + strings.TrimLeft(payload.EpisodeFile.RelativePath, "/"))
			}
		}
		for _, ef := range payload.EpisodeFiles {
			if ef.Path != "" {
				addPath(ef.Path)
			} else if payload.Series != nil && payload.Series.Path != "" && ef.RelativePath != "" {
				addPath(strings.TrimRight(payload.Series.Path, "/") + "/" + strings.TrimLeft(ef.RelativePath, "/"))
			}
		}
		for _, rf := range payload.RenamedEpisodeFiles {
			addPath(rf.Path)
		}
		if payload.Series != nil {
			addTitle(payload.Series.Title)
			if len(paths) == 0 {
				addPath(payload.Series.Path)
			}
		}
		if payload.MovieFile != nil {
			if payload.MovieFile.Path != "" {
				addPath(payload.MovieFile.Path)
			} else if payload.Movie != nil && payload.Movie.FolderPath != "" && payload.MovieFile.RelativePath != "" {
				addPath(strings.TrimRight(payload.Movie.FolderPath, "/") + "/" + strings.TrimLeft(payload.MovieFile.RelativePath, "/"))
			}
		}
		if payload.Movie != nil {
			addTitle(payload.Movie.Title)
			if len(paths) == 0 {
				addPath(payload.Movie.FolderPath)
			}
		}
		for _, tf := range payload.TrackFiles {
			addPath(tf.Path)
		}
		if payload.Artist != nil {
			addTitle(payload.Artist.Name)
			if len(paths) == 0 {
				addPath(payload.Artist.Path)
			}
		}
		if payload.Album != nil {
			addTitle(payload.Album.Title)
		}

		libHint := config.SanitizeText(payload.Library, 128)
		if libHint == "" {
			libHint = config.SanitizeText(r.URL.Query().Get("library"), 128)
		}

		actor := source
		if u := auth.UserFromContext(r.Context()); u != nil && u.Username != "" {
			actor = u.Username
		}

		var triggeredServers []string
		var allTriggers []engine.PendingArrTrigger
		coalesced := false
		for _, wk := range targets {
			res, err := wk.SubmitArrInstanceEvent(r.Context(), source, config.SanitizeText(payload.Instance, 64), actor, libHint, paths, titles, func(library string) bool { //nolint:contextcheck // passes request context into callback
				return auth.CanAccessLibraryForRequest(r.Context(), library, wk.Summary().ID)
			})
			if err != nil || !res.Accepted {
				continue
			}
			triggeredServers = append(triggeredServers, wk.Summary().ID)
			allTriggers = append(allTriggers, res.Triggers...)
			if res.Coalesced {
				coalesced = true
			}
		}

		writeJSON(w, http.StatusOK, map[string]any{
			"accepted":  true,
			"source":    source,
			"event":     evType,
			"coalesced": coalesced,
			"servers":   triggeredServers,
			"triggers":  allTriggers,
		})
	}

	r.With(authSvc.RequireSessionOrAPIKey("webhook")).Post("/webhooks/arr", handleArrWebhook)
	r.With(authSvc.RequireSessionOrAPIKey("webhook")).Post("/servers/{serverID}/webhooks/arr", handleArrWebhook)

}
