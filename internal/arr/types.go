package arr

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

type SystemStatus struct {
	AppName      string `json:"appName"`
	InstanceName string `json:"instanceName"`
	Version      string `json:"version"`
}

type QualityProfile struct {
	ID                    int    `json:"id"`
	Name                  string `json:"name"`
	UpgradeAllowed        bool   `json:"upgradeAllowed"`
	Cutoff                int    `json:"cutoff"`
	MinFormatScore        int    `json:"minFormatScore"`
	CutoffFormatScore     int    `json:"cutoffFormatScore"`
	MinUpgradeFormatScore int    `json:"minUpgradeFormatScore"`
}

type CustomFormatRef struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

type QualityRevision struct {
	Quality struct {
		ID   int    `json:"id"`
		Name string `json:"name"`
	} `json:"quality"`
}

type MovieFile struct {
	ID                  int64             `json:"id"`
	RelativePath        string            `json:"relativePath"`
	Path                string            `json:"path"`
	Size                int64             `json:"size"`
	Quality             QualityRevision   `json:"quality"`
	CustomFormats       []CustomFormatRef `json:"customFormats"`
	CustomFormatScore   int               `json:"customFormatScore"`
	QualityCutoffNotMet bool              `json:"qualityCutoffNotMet"`
}

type Movie struct {
	ID               int64      `json:"id"`
	Title            string     `json:"title"`
	Year             int        `json:"year"`
	TmdbID           int64      `json:"tmdbId"`
	ImdbID           string     `json:"imdbId"`
	Monitored        bool       `json:"monitored"`
	HasFile          bool       `json:"hasFile"`
	IsAvailable      bool       `json:"isAvailable"`
	Status           string     `json:"status"` // "tba", "announced", "inCinemas", "released"
	QualityProfileID int        `json:"qualityProfileId"`
	Path             string     `json:"path"`
	SizeOnDisk       int64      `json:"sizeOnDisk"`
	InCinemas        string     `json:"inCinemas"`
	PhysicalRelease  string     `json:"physicalRelease"`
	DigitalRelease   string     `json:"digitalRelease"`
	MovieFile        *MovieFile `json:"movieFile"`
}

type SeriesSeason struct {
	SeasonNumber int  `json:"seasonNumber"`
	Monitored    bool `json:"monitored"`
}

type Series struct {
	ID               int64          `json:"id"`
	Title            string         `json:"title"`
	Year             int            `json:"year"`
	TvdbID           int64          `json:"tvdbId"`
	ImdbID           string         `json:"imdbId"`
	SeriesType       string         `json:"seriesType"` // "standard", "daily", "anime"
	Status           string         `json:"status"`     // "continuing", "ended", "upcoming"
	Monitored        bool           `json:"monitored"`
	QualityProfileID int            `json:"qualityProfileId"`
	Path             string         `json:"path"`
	Seasons          []SeriesSeason `json:"seasons"`
}

type EpisodeFile struct {
	ID                  int64             `json:"id"`
	SeriesID            int64             `json:"seriesId"`
	SeasonNumber        int               `json:"seasonNumber"`
	RelativePath        string            `json:"relativePath"`
	Path                string            `json:"path"`
	Size                int64             `json:"size"`
	Quality             QualityRevision   `json:"quality"`
	CustomFormats       []CustomFormatRef `json:"customFormats"`
	CustomFormatScore   int               `json:"customFormatScore"`
	QualityCutoffNotMet bool              `json:"qualityCutoffNotMet"`
}

type Episode struct {
	ID            int64  `json:"id"`
	SeriesID      int64  `json:"seriesId"`
	EpisodeFileID int64  `json:"episodeFileId"`
	SeasonNumber  int    `json:"seasonNumber"`
	EpisodeNumber int    `json:"episodeNumber"`
	Title         string `json:"title"`
	AirDateUtc    string `json:"airDateUtc"`
	HasFile       bool   `json:"hasFile"`
	Monitored     bool   `json:"monitored"`
}

type QueueStatusMessage struct {
	Title    string   `json:"title"`
	Messages []string `json:"messages"`
}

type QueueMovieRef struct {
	ID          int64 `json:"id"`
	MovieFileID int64 `json:"movieFileId"`
}

type QueueEpisodeRef struct {
	ID           int64 `json:"id"`
	SeasonNumber int   `json:"seasonNumber"`
	HasFile      bool  `json:"hasFile"`
}

type QueueRecord struct {
	ID                      int64                `json:"id"`
	MovieID                 int64                `json:"movieId"`
	SeriesID                int64                `json:"seriesId"`
	EpisodeID               int64                `json:"episodeId"`
	SeasonNumber            int                  `json:"seasonNumber"`
	Movie                   *QueueMovieRef       `json:"movie"`
	Episode                 *QueueEpisodeRef     `json:"episode"`
	Title                   string               `json:"title"`
	Protocol                string               `json:"protocol"`
	DownloadClient          string               `json:"downloadClient"`
	DownloadID              string               `json:"downloadId"`
	Status                  string               `json:"status"`
	TrackedDownloadStatus   string               `json:"trackedDownloadStatus"`
	TrackedDownloadState    string               `json:"trackedDownloadState"`
	StatusMessages          []QueueStatusMessage `json:"statusMessages"`
	ErrorMessage            string               `json:"errorMessage"`
	Size                    float64              `json:"size"`
	SizeLeft                float64              `json:"sizeleft"`
	TimeLeft                string               `json:"timeleft"`
	EstimatedCompletionTime string               `json:"estimatedCompletionTime"`
	Added                   string               `json:"added"`
}

// EffectiveSeasonNumber returns the record's season number from SeasonNumber or nested Episode.
func (q QueueRecord) EffectiveSeasonNumber() int {
	if q.SeasonNumber > 0 {
		return q.SeasonNumber
	}
	if q.Episode != nil && q.Episode.SeasonNumber > 0 {
		return q.Episode.SeasonNumber
	}
	return 0
}

// HasContentID reports whether the queue item is linked to a known movie/series/episode.
func (q QueueRecord) HasContentID(kind string) bool {
	if strings.EqualFold(kind, "radarr") {
		return q.MovieID > 0 || (q.Movie != nil && q.Movie.ID > 0)
	}
	return q.EpisodeID > 0 || q.SeriesID > 0 || (q.Episode != nil && q.Episode.ID > 0)
}

// AllStatusTexts returns every individual status title, status message, and error message.
func (q QueueRecord) AllStatusTexts() []string {
	var out []string
	seen := map[string]bool{}
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	add(q.ErrorMessage)
	for _, sm := range q.StatusMessages {
		add(sm.Title)
		for _, m := range sm.Messages {
			add(m)
		}
	}
	return out
}

type HistoryRecord struct {
	ID        int64            `json:"id"`
	MovieID   int64            `json:"movieId"`
	SeriesID  int64            `json:"seriesId"`
	EpisodeID int64            `json:"episodeId"`
	EventType string           `json:"eventType"`
	Date      string           `json:"date"`
	Episode   *QueueEpisodeRef `json:"episode"`
}

type CommandStatus struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"` // "queued", "started", "completed", "failed"
}

type ManualImportRef struct {
	ID int64 `json:"id"`
}

type ManualImportRejection struct {
	Reason string `json:"reason"`
	Type   string `json:"type"`
}

type ManualImportCandidate struct {
	Path         string                  `json:"path"`
	RelativePath string                  `json:"relativePath"`
	FolderName   string                  `json:"folderName"`
	DownloadID   string                  `json:"downloadId"`
	ReleaseGroup string                  `json:"releaseGroup"`
	IndexerFlags int                     `json:"indexerFlags"`
	ReleaseType  string                  `json:"releaseType"`
	Quality      json.RawMessage         `json:"quality"`
	Languages    json.RawMessage         `json:"languages"`
	Rejections   []ManualImportRejection `json:"rejections"`
	Series       *ManualImportRef        `json:"series"`
	Episodes     []ManualImportRef       `json:"episodes"`
	Movie        *ManualImportRef        `json:"movie"`
	MovieID      int64                   `json:"movieId"` // Radarr v6 sends movieId flat; v5 nests under movie.id
}

// ResolvedMovieID returns the mapped movie ID regardless of Radarr v5/v6 payload shape.
func (c ManualImportCandidate) ResolvedMovieID() int64 {
	if c.Movie != nil && c.Movie.ID > 0 {
		return c.Movie.ID
	}
	return c.MovieID
}

type ManualImportFile struct {
	Path         string          `json:"path,omitempty"`
	FolderName   string          `json:"folderName,omitempty"`
	DownloadID   string          `json:"downloadId,omitempty"`
	ReleaseGroup string          `json:"releaseGroup,omitempty"`
	IndexerFlags int             `json:"indexerFlags"`
	Quality      json.RawMessage `json:"quality,omitempty"`
	Languages    json.RawMessage `json:"languages,omitempty"`
	SeriesID     int64           `json:"seriesId,omitempty"`
	EpisodeIDs   []int64         `json:"episodeIds,omitempty"`
	ReleaseType  string          `json:"releaseType,omitempty"`
	MovieID      int64           `json:"movieId,omitempty"`
}

type QueuePage struct {
	Page         int           `json:"page"`
	PageSize     int           `json:"pageSize"`
	TotalRecords int           `json:"totalRecords"`
	Records      []QueueRecord `json:"records"`
}

// CombinedStatusMessage joins ErrorMessage and all StatusMessages into a single human-readable summary.
func (q QueueRecord) CombinedStatusMessage() string {
	parts := make([]string, 0, 4)
	seen := map[string]bool{}
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s != "" && !seen[s] {
			seen[s] = true
			parts = append(parts, s)
		}
	}
	add(q.ErrorMessage)
	for _, sm := range q.StatusMessages {
		if len(sm.Messages) > 0 {
			for _, m := range sm.Messages {
				add(m)
			}
		} else {
			add(sm.Title)
		}
	}
	return strings.Join(parts, " | ")
}

// ParseTimeLeft converts a Sonarr/Radarr .NET TimeSpan string (e.g. "01:23:45", "2.04:30:00", "00:05:12.123")
// into total seconds. Returns 0 if empty or unparseable.
func ParseTimeLeft(raw string) int64 {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0
	}
	// Strip fractional seconds if present after last colon
	if idx := strings.LastIndex(s, ":"); idx >= 0 {
		if dot := strings.Index(s[idx:], "."); dot >= 0 {
			s = s[:idx+dot]
		}
	}
	var days int64
	if dot := strings.Index(s, "."); dot >= 0 {
		if d, err := strconv.ParseInt(s[:dot], 10, 64); err == nil && d >= 0 {
			days = d
		}
		s = s[dot+1:]
	}
	parts := strings.Split(s, ":")
	if len(parts) != 3 {
		return 0
	}
	h, err1 := strconv.ParseInt(parts[0], 10, 64)
	m, err2 := strconv.ParseInt(parts[1], 10, 64)
	sec, err3 := strconv.ParseInt(parts[2], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil || h < 0 || m < 0 || sec < 0 {
		return 0
	}
	return days*86400 + h*3600 + m*60 + sec
}

// MovieReleaseInfo returns whether the movie is considered released and its best-known release timestamp.
func MovieReleaseInfo(m Movie, now time.Time) (bool, int64) {
	var best int64
	for _, raw := range []string{m.DigitalRelease, m.PhysicalRelease, m.InCinemas} {
		if raw == "" {
			continue
		}
		if ts, err := time.Parse(time.RFC3339, raw); err == nil {
			if best == 0 || ts.Unix() < best {
				best = ts.Unix()
			}
		}
	}
	if m.IsAvailable || strings.EqualFold(m.Status, "released") {
		return true, best
	}
	if best > 0 && best <= now.Unix() {
		return true, best
	}
	if best == 0 && m.Year > 0 && m.Year < now.Year() {
		return true, 0
	}
	return false, best
}

// EpisodeAirInfo returns whether the episode has aired and its air timestamp.
func EpisodeAirInfo(ep Episode, now time.Time) (bool, int64) {
	if strings.TrimSpace(ep.AirDateUtc) == "" {
		return false, 0
	}
	ts, err := time.Parse(time.RFC3339, ep.AirDateUtc)
	if err != nil {
		return false, 0
	}
	return !ts.After(now), ts.Unix()
}
