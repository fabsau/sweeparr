package api

import (
	"context"
	"encoding/json"
	"fmt"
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
	Draft       bool      `json:"draft"`
	Body        string    `json:"body"`
	PublishedAt time.Time `json:"published_at"`
}

type releaseNotes struct {
	Version     string    `json:"version"`
	Changelog   string    `json:"changelog"`
	ReleaseURL  string    `json:"release_url,omitempty"`
	PublishedAt time.Time `json:"published_at,omitempty"`
}

type versionStatus struct {
	CurrentVersion  string     `json:"current_version"`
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

type cachedReleaseHistory struct {
	checkedAt time.Time
	entries   []releaseNotes
}

var releaseHistoryCache struct {
	sync.Mutex
	repo     string
	channels map[string]cachedReleaseHistory
}

func clearReleaseHistory() {
	releaseHistoryCache.Lock()
	releaseHistoryCache.channels = nil
	releaseHistoryCache.Unlock()
}

var githubRepoName = regexp.MustCompile(`^[a-zA-Z0-9_.-]+/[a-zA-Z0-9_.-]+$`)
var githubReleaseTag = regexp.MustCompile(`^v?[0-9]+\.[0-9]+\.[0-9]+$`)
var releaseClient = &http.Client{Timeout: 4 * time.Second}

func isUpdateCheckEnabled(database *db.DB) bool {
	v := strings.TrimSpace(database.GetAppSetting("update_check_enabled"))
	return strings.EqualFold(v, "true") || v == "1"
}

func clearUpdateCache() {
	versionCache.Lock()
	versionCache.checkedAt = time.Time{}
	versionCache.Unlock()
	clearReleaseHistory()
}

func updateRepo() string {
	repo := strings.TrimSpace(os.Getenv("SWEEPARR_GITHUB_REPO"))
	if !githubRepoName.MatchString(repo) {
		repo = version.DefaultRepo
	}
	return repo
}

func versionInfo(ctx context.Context, database *db.DB, canCheck, force bool) versionStatus {
	out := versionStatus{CurrentVersion: version.Clean(version.Version)}
	if !canCheck {
		return out
	}
	repo := updateRepo()
	out.ReleaseURL = "https://github.com/" + repo + "/releases"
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

var prereleaseTag = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+-(dev|nightly)\.[0-9]+$`)

func releaseChannel(tag string) string {
	if githubReleaseTag.MatchString(tag) {
		return "stable"
	}
	if match := prereleaseTag.FindStringSubmatch(tag); match != nil {
		return match[1]
	}
	return ""
}

func releaseHistory(ctx context.Context, database *db.DB, channel string) ([]releaseNotes, error) {
	repo := updateRepo()
	releaseHistoryCache.Lock()
	defer releaseHistoryCache.Unlock()
	if !isUpdateCheckEnabled(database) {
		return []releaseNotes{}, nil
	}
	if releaseHistoryCache.repo != repo {
		releaseHistoryCache.repo = repo
		releaseHistoryCache.channels = map[string]cachedReleaseHistory{}
	}
	if cached, ok := releaseHistoryCache.channels[channel]; ok && time.Since(cached.checkedAt) < 6*time.Hour {
		return cached.entries, nil
	}
	entries := make([]releaseNotes, 0, 10)
	for page := 1; page <= 5 && len(entries) < 10; page++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("https://api.github.com/repos/%s/releases?per_page=30&page=%d", repo, page), nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("User-Agent", "Sweeparr")
		resp, err := releaseClient.Do(req)
		if err != nil {
			return nil, err
		}
		var releases []githubRelease
		decodeErr := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&releases)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("GitHub release history returned HTTP %d", resp.StatusCode)
		}
		if decodeErr != nil {
			return nil, decodeErr
		}
		for _, release := range releases {
			if release.Draft || releaseChannel(release.Tag) != channel {
				continue
			}
			body := []rune(release.Body)
			entries = append(entries, releaseNotes{Version: version.Clean(release.Tag), Changelog: string(body[:min(len(body), 32<<10)]), ReleaseURL: "https://github.com/" + repo + "/releases/tag/" + release.Tag, PublishedAt: release.PublishedAt})
			if len(entries) == 10 {
				break
			}
		}
		if len(releases) < 30 {
			break
		}
	}
	if releaseHistoryCache.channels == nil {
		releaseHistoryCache.channels = map[string]cachedReleaseHistory{}
	}
	releaseHistoryCache.channels[channel] = cachedReleaseHistory{checkedAt: time.Now(), entries: entries}
	return entries, nil
}

func demoVersionInfo(database *db.DB) versionStatus {
	current := version.Clean(version.Version)
	out := versionStatus{CurrentVersion: current, LatestVersion: "0.9.3", Enabled: isUpdateCheckEnabled(database)}
	if out.Enabled {
		checked := time.Now().UTC()
		out.CheckedAt, out.Verified = &checked, true
		out.Changelog = "## Sample release notes\n\n- Responsive Activity tables\n- Remember me at sign-in\n- Isolated demo data"
	}
	return out
}

func registerVersionRoutes(r chi.Router, database *db.DB, svc *auth.Service) {
	r.With(svc.RequireSessionOrAPIKey("read")).Get("/api/version", func(w http.ResponseWriter, r *http.Request) {
		if svc.Env().DemoMode {
			writeJSON(w, http.StatusOK, demoVersionInfo(database))
			return
		}
		writeJSON(w, http.StatusOK, versionInfo(r.Context(), database, auth.HasScope(r.Context(), "admin"), false))
	})
	r.Group(func(r chi.Router) {
		r.Use(svc.RequireSessionOrAPIKey("admin"))
		r.Get("/api/admin/update-check/history", func(w http.ResponseWriter, r *http.Request) {
			channel := r.URL.Query().Get("channel")
			if channel == "" {
				channel = "stable"
			}
			if channel != "stable" && channel != "dev" && channel != "nightly" {
				writeErr(w, http.StatusBadRequest, "Unknown release channel")
				return
			}
			if !isUpdateCheckEnabled(database) {
				writeJSON(w, http.StatusOK, []releaseNotes{})
				return
			}
			if svc.Env().DemoMode {
				info := demoVersionInfo(database)
				if channel != "stable" {
					writeJSON(w, http.StatusOK, []releaseNotes{{Version: "0.9.4-" + channel + ".1", Changelog: "## Sample prerelease notes\n\n- Demo transfer and scanner improvements"}})
					return
				}
				writeJSON(w, http.StatusOK, []releaseNotes{
					{Version: info.LatestVersion, Changelog: info.Changelog},
					{Version: "0.9.2", Changelog: "## Sample release notes\n\n- Scanner status and library controls"},
				})
				return
			}
			releases, err := releaseHistory(r.Context(), database, channel)
			if err != nil {
				writeErr(w, http.StatusBadGateway, "Could not load release history")
				return
			}
			writeJSON(w, http.StatusOK, releases)
		})
		r.Put("/api/admin/update-check", func(w http.ResponseWriter, r *http.Request) {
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
			if svc.Env().DemoMode {
				writeJSON(w, http.StatusOK, demoVersionInfo(database))
				return
			}
			clearUpdateCache()
			database.AddEventUser("", "info", "config", auth.UserFromContext(r.Context()).Username, "Changed update check preference")
			writeJSON(w, http.StatusOK, versionInfo(r.Context(), database, true, false))
		})
		r.Post("/api/admin/update-check/refresh", func(w http.ResponseWriter, r *http.Request) {
			clearReleaseHistory()
			if svc.Env().DemoMode {
				writeJSON(w, http.StatusOK, demoVersionInfo(database))
				return
			}
			writeJSON(w, http.StatusOK, versionInfo(r.Context(), database, true, true))
		})
	})
}
