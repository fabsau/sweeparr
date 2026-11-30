package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fabsau/sweeparr/internal/auth"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/version"
	"github.com/go-chi/chi/v5"
)

type githubRelease struct {
	Tag         string    `json:"tag_name"`
	Body        string    `json:"body"`
	PublishedAt time.Time `json:"published_at"`
}

type versionStatus struct {
	CurrentVersion  string     `json:"current_version"`
	Commit          string     `json:"commit"`
	LatestVersion   string     `json:"latest_version"`
	UpdateAvailable bool       `json:"update_available"`
	Enabled         bool       `json:"update_check_enabled"`
	Verified        bool       `json:"update_check_verified"`
	ReleaseURL      string     `json:"release_url,omitempty"`
	Changelog       string     `json:"changelog,omitempty"`
	PublishedAt     *time.Time `json:"published_at,omitempty"`
	CheckedAt       *time.Time `json:"checked_at,omitempty"`
}

var versionCache struct {
	sync.Mutex
	checkedAt time.Time
	failed    bool
	release   githubRelease
}

var githubRepoName = regexp.MustCompile(`^[a-zA-Z0-9_.-]+/[a-zA-Z0-9_.-]+$`)
var githubReleaseTag = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)
var releaseClient = &http.Client{Timeout: 4 * time.Second}

func isUpdateCheckEnabled(database *db.DB) bool {
	v := strings.TrimSpace(database.GetAppSetting("update_check_enabled"))
	return strings.EqualFold(v, "true") || v == "1"
}

func clearUpdateCache() {
	versionCache.Lock()
	versionCache.checkedAt = time.Time{}
	versionCache.Unlock()
}

func versionInfo(ctx context.Context, database *db.DB, canCheck, force bool) versionStatus {
	out := versionStatus{CurrentVersion: version.Clean(version.Version), Commit: version.Commit}
	if !canCheck {
		return out
	}
	repo := strings.TrimSpace(os.Getenv("SWEEPARR_GITHUB_REPO"))
	if !githubRepoName.MatchString(repo) {
		repo = version.DefaultRepo
	}
	out.ReleaseURL = "https://github.com/" + repo + "/releases/tag/v" + out.CurrentVersion
	out.LatestVersion = out.CurrentVersion
	if !isUpdateCheckEnabled(database) {
		return out
	}
	out.Enabled = true

	versionCache.Lock()
	defer versionCache.Unlock()
	// Recheck after acquiring the lock because a request may already have disabled checks.
	if !isUpdateCheckEnabled(database) {
		out.Enabled = false
		return out
	}
	interval := 6 * time.Hour
	if versionCache.failed {
		interval = 5 * time.Minute
	}
	if force {
		interval = 15 * time.Second
	}
	if time.Since(versionCache.checkedAt) > interval {
		versionCache.release, versionCache.failed = readGitHubRelease(ctx, repo, out.CurrentVersion)
		versionCache.checkedAt = time.Now().UTC()
	}
	checked := versionCache.checkedAt
	out.CheckedAt = &checked
	if versionCache.failed {
		return out
	}
	rel := versionCache.release
	out.Verified = true
	out.LatestVersion = version.Clean(rel.Tag)
	out.UpdateAvailable = version.IsNewer(out.LatestVersion, out.CurrentVersion)
	out.ReleaseURL = "https://github.com/" + repo + "/releases/tag/" + rel.Tag
	out.Changelog = rel.Body
	if !rel.PublishedAt.IsZero() {
		out.PublishedAt = &rel.PublishedAt
	}
	return out
}

func readGitHubRelease(ctx context.Context, repo, current string) (rel githubRelease, failed bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/repos/"+repo+"/releases/latest", nil)
	if err != nil {
		return rel, true
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "Sweeparr/"+current)
	resp, err := releaseClient.Do(req)
	if err != nil {
		return rel, true
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 512<<10)).Decode(&rel) != nil || !githubReleaseTag.MatchString(rel.Tag) {
		return githubRelease{}, true
	}
	body := []rune(rel.Body)
	rel.Body = string(body[:min(len(body), 32<<10)])
	return rel, false
}

func registerVersionRoutes(r chi.Router, database *db.DB, svc *auth.Service) {
	r.With(svc.RequireSessionOrAPIKey("read")).Get("/api/version", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, versionInfo(r.Context(), database, auth.HasScope(r.Context(), "admin") && !svc.Env().DemoMode, false))
	})
	r.Group(func(r chi.Router) {
		r.Use(svc.RequireSessionOrAPIKey("admin"))
		r.Put("/api/admin/update-check", func(w http.ResponseWriter, r *http.Request) {
			if svc.Env().DemoMode {
				writeErr(w, http.StatusForbidden, "Update checks are disabled in demo mode")
				return
			}
			var input struct {
				Enabled *bool `json:"enabled"`
			}
			if !decodeJSON(w, r, &input) {
				return
			}
			if input.Enabled == nil {
				writeErr(w, http.StatusBadRequest, "Update check preference is required")
				return
			}
			if err := database.SetAppSetting("update_check_enabled", strconv.FormatBool(*input.Enabled)); err != nil {
				writeErr(w, http.StatusInternalServerError, "Could not save update check preference")
				return
			}
			clearUpdateCache()
			database.AddEventUser("", "info", "config", auth.UserFromContext(r.Context()).Username, "Changed update check preference")
			writeJSON(w, http.StatusOK, versionInfo(r.Context(), database, true, false))
		})
		r.Post("/api/admin/update-check/refresh", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, http.StatusOK, versionInfo(r.Context(), database, !svc.Env().DemoMode, true))
		})
	})
}
