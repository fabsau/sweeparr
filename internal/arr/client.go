package arr

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
)

const maxResponseBytes = 32 << 20 // 32 MiB bounded read for large libraries

// Client speaks the Sonarr/Radarr v3 HTTP API.
type Client struct {
	baseURL string
	apiKey  string
	kind    string
	http    *http.Client
}

// NewClient creates an API client for a Sonarr or Radarr instance.
func NewClient(kind, rawURL, apiKey string, sslVerify bool) *Client {
	tr := &http.Transport{
		TLSClientConfig:     &tls.Config{InsecureSkipVerify: !sslVerify, MinVersion: tls.VersionTLS12},
		MaxIdleConns:        8,
		IdleConnTimeout:     30 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
	}
	return &Client{
		baseURL: strings.TrimRight(strings.TrimSpace(rawURL), "/"),
		apiKey:  strings.TrimSpace(apiKey),
		kind:    strings.ToLower(strings.TrimSpace(kind)),
		http: &http.Client{
			Transport: tr,
			Timeout:   45 * time.Second,
		},
	}
}

func (c *Client) doJSON(ctx context.Context, method, endpoint string, body any, out any) error {
	var bodyReader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		bodyReader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+endpoint, bodyReader)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("X-Api-Key", c.apiKey)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%s request failed: %s", c.kind, config.RedactSecret(err.Error(), c.apiKey))
	}
	defer resp.Body.Close()

	limited := io.LimitReader(resp.Body, maxResponseBytes)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(limited, 512))
		msg := strings.TrimSpace(config.RedactSecret(string(snippet), c.apiKey))
		if msg != "" {
			return fmt.Errorf("%s returned HTTP %d: %s", c.kind, resp.StatusCode, config.SanitizeText(msg, 200))
		}
		return fmt.Errorf("%s returned HTTP %d", c.kind, resp.StatusCode)
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, limited)
		return nil
	}
	if err := json.NewDecoder(limited).Decode(out); err != nil {
		return fmt.Errorf("decode %s response: %w", c.kind, err)
	}
	return nil
}

// SystemStatus verifies connectivity and API key validity.
func (c *Client) SystemStatus(ctx context.Context) (SystemStatus, error) {
	var st SystemStatus
	err := c.doJSON(ctx, http.MethodGet, "/api/v3/system/status", nil, &st)
	return st, err
}

// QualityProfiles returns all quality profiles including custom format score cutoffs.
func (c *Client) QualityProfiles(ctx context.Context) ([]QualityProfile, error) {
	var profiles []QualityProfile
	err := c.doJSON(ctx, http.MethodGet, "/api/v3/qualityprofile", nil, &profiles)
	return profiles, err
}

// Movies returns all movies from Radarr.
func (c *Client) Movies(ctx context.Context) ([]Movie, error) {
	var movies []Movie
	err := c.doJSON(ctx, http.MethodGet, "/api/v3/movie", nil, &movies)
	return movies, err
}

// MovieFilesByIDs fetches movie file metadata (including accurate customFormatScore)
// in batches of 100 IDs to avoid HTTP 414 URI Too Long on large Radarr libraries.
func (c *Client) MovieFilesByIDs(ctx context.Context, ids []int64) (map[int64]MovieFile, error) {
	out := make(map[int64]MovieFile, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	const batchSize = 100
	for start := 0; start < len(ids); start += batchSize {
		end := min(start+batchSize, len(ids))
		q := make(url.Values)
		for _, id := range ids[start:end] {
			if id > 0 {
				q.Add("movieFileIds", strconv.FormatInt(id, 10))
			}
		}
		if len(q) == 0 {
			continue
		}
		var files []MovieFile
		if err := c.doJSON(ctx, http.MethodGet, "/api/v3/moviefile?"+q.Encode(), nil, &files); err != nil {
			return out, err
		}
		for _, f := range files {
			if f.ID > 0 {
				out[f.ID] = f
			}
		}
	}
	return out, nil
}

// Series returns all series from Sonarr.
func (c *Client) Series(ctx context.Context) ([]Series, error) {
	var list []Series
	err := c.doJSON(ctx, http.MethodGet, "/api/v3/series", nil, &list)
	return list, err
}

// Episodes returns all episodes for a Sonarr series.
func (c *Client) Episodes(ctx context.Context, seriesID int64) ([]Episode, error) {
	var list []Episode
	err := c.doJSON(ctx, http.MethodGet, fmt.Sprintf("/api/v3/episode?seriesId=%d", seriesID), nil, &list)
	return list, err
}

// EpisodeFiles returns all episode files (including customFormatScore and qualityCutoffNotMet) for a Sonarr series.
func (c *Client) EpisodeFiles(ctx context.Context, seriesID int64) ([]EpisodeFile, error) {
	var list []EpisodeFile
	err := c.doJSON(ctx, http.MethodGet, fmt.Sprintf("/api/v3/episodefile?seriesId=%d", seriesID), nil, &list)
	return list, err
}

// Queue fetches the current download queue from Sonarr or Radarr (paginated, bounded at 2000 items).
func (c *Client) Queue(ctx context.Context) ([]QueueRecord, error) {
	const pageSize = 250
	// A partial queue would make the cleaner prune live strikes and the
	// search scheduler treat downloads as missing. Stay below SQLite's
	// bind limit for pruning and fail closed instead of returning a prefix.
	const maxItems = 30000
	var all []QueueRecord
	seen := make(map[int64]bool)
	total := -1
	for page := 1; ; page++ {
		q := url.Values{
			"page":     {strconv.Itoa(page)},
			"pageSize": {strconv.Itoa(pageSize)},
		}
		if c.kind == "sonarr" {
			q.Set("includeUnknownSeriesItems", "true")
			q.Set("includeSeries", "true")
			q.Set("includeEpisode", "true")
		} else {
			q.Set("includeUnknownMovieItems", "true")
			q.Set("includeMovie", "true")
		}
		var res QueuePage
		if err := c.doJSON(ctx, http.MethodGet, "/api/v3/queue?"+q.Encode(), nil, &res); err != nil {
			return nil, err
		}
		if page == 1 {
			total = res.TotalRecords
			if total > maxItems {
				return nil, fmt.Errorf("Arr queue has %d records (limit %d), refusing partial queue", total, maxItems)
			}
		}
		if res.Page != page || res.TotalRecords != total || len(res.Records) != min(pageSize, total-len(all)) {
			return nil, fmt.Errorf("incomplete or changing Arr queue on page %d, retry next pass", page)
		}
		for _, record := range res.Records {
			if seen[record.ID] {
				return nil, fmt.Errorf("repeated Arr queue row on page %d, retry next pass", page)
			}
			seen[record.ID] = true
		}
		all = append(all, res.Records...)
		if len(all) == total {
			return all, nil
		}
	}
}

// SearchMovies triggers a Radarr MoviesSearch command for the given movie IDs.
func (c *Client) SearchMovies(ctx context.Context, movieIDs []int64) error {
	if len(movieIDs) == 0 {
		return nil
	}
	return c.doJSON(ctx, http.MethodPost, "/api/v3/command", map[string]any{
		"name":     "MoviesSearch",
		"movieIds": movieIDs,
	}, nil)
}

// SearchEpisodes triggers a Sonarr EpisodeSearch command for the given episode IDs.
func (c *Client) SearchEpisodes(ctx context.Context, episodeIDs []int64) error {
	if len(episodeIDs) == 0 {
		return nil
	}
	return c.doJSON(ctx, http.MethodPost, "/api/v3/command", map[string]any{
		"name":       "EpisodeSearch",
		"episodeIds": episodeIDs,
	}, nil)
}

// SearchSeason triggers a Sonarr SeasonSearch command for an entire season.
func (c *Client) SearchSeason(ctx context.Context, seriesID int64, seasonNumber int) error {
	if seriesID <= 0 || seasonNumber <= 0 {
		return nil
	}
	return c.doJSON(ctx, http.MethodPost, "/api/v3/command", map[string]any{
		"name":         "SeasonSearch",
		"seriesId":     seriesID,
		"seasonNumber": seasonNumber,
	}, nil)
}

// GrabHistorySince fetches releases grabbed by Sonarr/Radarr since the given UTC timestamp.
func (c *Client) GrabHistorySince(ctx context.Context, since time.Time) ([]HistoryRecord, error) {
	q := url.Values{
		"date":      {since.UTC().Format(time.RFC3339)},
		"eventType": {"1"}, // Grabbed
	}
	if c.kind == "sonarr" {
		q.Set("includeEpisode", "true")
	}
	var records []HistoryRecord
	err := c.doJSON(ctx, http.MethodGet, "/api/v3/history/since?"+q.Encode(), nil, &records)
	return records, err
}

// Commands lists active and recent background commands on Sonarr/Radarr.
func (c *Client) Commands(ctx context.Context) ([]CommandStatus, error) {
	var cmds []CommandStatus
	err := c.doJSON(ctx, http.MethodGet, "/api/v3/command", nil, &cmds)
	return cmds, err
}

// ManualImportCandidates queries Sonarr/Radarr for importable files belonging to a downloadId.
func (c *Client) ManualImportCandidates(ctx context.Context, downloadID string) ([]ManualImportCandidate, error) {
	q := url.Values{
		"downloadId":          {downloadID},
		"filterExistingFiles": {"true"},
	}
	var candidates []ManualImportCandidate
	err := c.doJSON(ctx, http.MethodGet, "/api/v3/manualimport?"+q.Encode(), nil, &candidates)
	return candidates, err
}

// TriggerManualImport asks Sonarr/Radarr to import the verified candidate files.
func (c *Client) TriggerManualImport(ctx context.Context, files []ManualImportFile) error {
	if len(files) == 0 {
		return nil
	}
	return c.doJSON(ctx, http.MethodPost, "/api/v3/command", map[string]any{
		"name":       "ManualImport",
		"files":      files,
		"importMode": "auto",
	}, nil)
}

// DeleteQueueItem removes a download from Sonarr/Radarr's queue, optionally removing it from
// the download client (or changing its category for torrent seeding), blocklisting the release,
// and triggering an automatic redownload.
func (c *Client) DeleteQueueItem(ctx context.Context, queueID int64, removeFromClient, blocklist, skipRedownload, changeCategory bool) error {
	if changeCategory {
		// Changing category keeps the download seeding in the client rather than deleting it.
		removeFromClient = false
	}
	q := url.Values{
		"removeFromClient": {strconv.FormatBool(removeFromClient)},
		"blocklist":        {strconv.FormatBool(blocklist)},
		"skipRedownload":   {strconv.FormatBool(skipRedownload)},
		"changeCategory":   {strconv.FormatBool(changeCategory)},
	}
	return c.doJSON(ctx, http.MethodDelete, fmt.Sprintf("/api/v3/queue/%d?%s", queueID, q.Encode()), nil, nil)
}

// ManagedFile resolves the current file through the owning media record.
// A file listed on disk can outlive its association with the episode or movie.
func (c *Client) ManagedFile(ctx context.Context, id int64) (string, int64, error) {
	if id <= 0 {
		return "", 0, fmt.Errorf("invalid media ID")
	}
	if c.kind == "sonarr" {
		var ep Episode
		if err := c.doJSON(ctx, http.MethodGet, fmt.Sprintf("/api/v3/episode/%d", id), nil, &ep); err != nil {
			return "", 0, err
		}
		if ep.ID != id || !ep.HasFile || ep.EpisodeFileID <= 0 {
			return "", 0, nil
		}
		var file EpisodeFile
		if err := c.doJSON(ctx, http.MethodGet, fmt.Sprintf("/api/v3/episodefile/%d", ep.EpisodeFileID), nil, &file); err != nil {
			return "", 0, err
		}
		if file.ID != ep.EpisodeFileID || file.SeriesID != ep.SeriesID {
			return "", 0, fmt.Errorf("episode file changed during lookup")
		}
		return file.Path, file.Size, nil
	}
	if c.kind != "radarr" {
		return "", 0, fmt.Errorf("unsupported media manager")
	}
	var movie Movie
	if err := c.doJSON(ctx, http.MethodGet, fmt.Sprintf("/api/v3/movie/%d", id), nil, &movie); err != nil {
		return "", 0, err
	}
	if movie.ID != id || !movie.HasFile || movie.MovieFile == nil || movie.MovieFile.ID <= 0 {
		return "", 0, nil
	}
	file := movie.MovieFile
	if file.Path == "" && file.RelativePath != "" && movie.Path != "" {
		file.Path = strings.TrimRight(movie.Path, "/\\") + "/" + file.RelativePath
	}
	return file.Path, file.Size, nil
}

// FileUpgrade records an exact old path removed by Arr during an upgrade.
type FileUpgrade struct {
	Path      string
	ContentID int64
	DeletedAt int64
}

func (c *Client) FileUpgrades(ctx context.Context, since time.Time) ([]FileUpgrade, error) {
	q := url.Values{"date": {since.UTC().Format(time.RFC3339)}, "eventType": {"5"}}
	var history []struct {
		EventType, SourceTitle, Date string
		EpisodeID, MovieID           int64
		Data                         struct{ Reason string }
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/v3/history/since?"+q.Encode(), nil, &history); err != nil {
		return nil, err
	}
	var out []FileUpgrade
	for _, h := range history {
		id, event := h.EpisodeID, "episodeFileDeleted"
		if c.kind == "radarr" {
			id, event = h.MovieID, "movieFileDeleted"
		}
		at, err := time.Parse(time.RFC3339, h.Date)
		if err == nil && id > 0 && h.EventType == event && h.Data.Reason == "Upgrade" && h.SourceTitle != "" {
			out = append(out, FileUpgrade{h.SourceTitle, id, at.Unix()})
		}
	}
	return out, nil
}
