// Package demo provides a self-contained catalog for the public example instance.
package demo

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/fabsau/sweeparr/internal/auth"
	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/crypto"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/media"
)

const UserID = "demo-admin"
const ServerID = "demo"
const ServerName = "Demo Media Server"

func Config() (config.EnvConfig, error) {
	port := os.Getenv("SWEEPARR_PORT")
	if port == "" {
		port = "8080"
	}
	port, err := config.ValidatePort(port)
	if err != nil {
		return config.EnvConfig{}, err
	}
	env := config.EnvConfig{
		DemoMode: true, DataDir: "/data", MasterKeySource: "ephemeral",
		Port: port, LogLevel: "INFO", LogFormat: "json",
		RPID: "localhost", RPDisplayName: "Sweeparr Demo", RPOrigins: []string{"http://localhost:" + port},
		DirectHTTP: true,
		SessionTTL: 168 * time.Hour,
	}
	if public := strings.TrimSpace(os.Getenv("SWEEPARR_PUBLIC_URL")); public != "" {
		origin, err := config.ValidateOrigin(public)
		if err != nil {
			return config.EnvConfig{}, err
		}
		parsed, _ := url.Parse(origin)
		env.PublicURL = origin
		env.RPID = parsed.Hostname()
		env.RPOrigins = []string{origin}
		env.DirectHTTP = parsed.Scheme == "http"
	}
	_, err = rand.Read(env.MasterKey[:])
	return env, err
}

var sections = []media.Section{
	{Key: "1", Title: "Movies", Type: "movie"},
	{Key: "2", Title: "TV Shows", Type: "show"},
	{Key: "3", Title: "Music", Type: "artist"},
}

// Adapter implements the normal media interface with in-process fixture data.
type Adapter struct {
	mu    sync.RWMutex
	items []db.MediaItem
}

var _ media.Adapter = (*Adapter)(nil)

const ResetInterval = 15 * time.Minute

func Seed(database *db.DB, env config.EnvConfig) (*Adapter, error) {
	now := time.Now()
	for _, role := range []string{auth.RoleAdmin, auth.RoleOperator, auth.RoleViewer} {
		random := make([]byte, 20)
		if _, err := rand.Read(random); err != nil {
			return nil, err
		}
		password := "Demo!9-" + base64.RawURLEncoding.EncodeToString(random)
		hash, err := bcrypt.GenerateFromPassword([]byte(password), 12)
		if err != nil {
			return nil, err
		}
		id := "demo-" + role
		if err := database.CreateUser(db.User{ID: id, Username: id, DisplayName: "Demo " + role, PasswordHash: string(hash), Role: role, CanCreateAPIKeys: role != auth.RoleViewer, CreatedAt: now.Unix()}); err != nil {
			return nil, err
		}
		if err := database.SetAppSetting("demo_password:"+id, password); err != nil {
			return nil, err
		}
	}
	token, err := crypto.EncryptSecret(env.MasterKey, crypto.DomainPlex, "server:"+ServerID+":token", "sample-plex-token")
	if err != nil {
		return nil, err
	}
	cfg := config.DefaultScannerConfig()
	cfg.Paused = true
	cfg.Uploads = TransferSettings()
	cfg.Arr = ArrSettings()
	cfg.EnabledLibraries = []string{"Movies", "TV Shows", "Music"}
	if err := database.UpsertServer(db.ServerRecord{
		ID: ServerID, Name: ServerName, Kind: "plex", Config: cfg,
		URL: "https://plex.example.invalid", TokenEnc: token, SSLVerify: true, Enabled: true, CreatedAt: now.Unix(),
	}); err != nil {
		return nil, err
	}
	titles := []string{"The Glass Lighthouse", "A Map of Quiet Roads", "Beyond the Last Station", "The Paper Moon", "The Midnight Orchard", "Notes from an Empty Cinema", "Orbit Station — The Long Way Home", "Orbit Station — Signal Lost", "Orbit Station — The Observatory", "After the Rain", "Northbound", "Small Hours"}
	adapter := &Adapter{}
	for i, title := range titles {
		section := sections[0]
		kind := "movie"
		caps := []string{"loudness", "chapters", "credits"}
		if i >= 9 {
			section, kind, caps = sections[2], "track", []string{"loudness", "sonic"}
		} else if i >= 6 {
			section, kind, caps = sections[1], "episode", []string{"intro", "credits", "voice"}
		}
		key := strconv.Itoa(101 + i)
		item := db.MediaItem{
			ServerID: ServerID, Key: key, RatingKey: key, Library: section.Title, Kind: kind,
			Title: title, Bytes: int64(i+2) * 320 * 1024 * 1024, Status: "pending", Missing: caps,
			AddedAt: now.Add(-time.Duration(i+1) * time.Hour).Unix(),
		}
		if i%4 == 0 {
			item.Status, item.Missing = "complete", nil
		}
		if i%4 == 3 {
			adapter.items = append(adapter.items, item)
			continue
		}
		status, detail := "complete", ""
		var missing []string
		switch i % 4 {
		case 1:
			status, detail, missing = "retry", "error: Media server did not respond before the analysis timeout.", caps[1:]
		case 2:
			status, detail, missing = "exhausted", "error: Analysis finished without the expected markers. | error: No further retries are scheduled.", caps
		}
		finished := now.Add(-time.Duration(i+1) * 11 * time.Minute).Unix()
		var added []string
		if status == "retry" {
			item.Status, item.Missing, item.LastError, item.Attempts = status, missing, strings.TrimPrefix(detail, "error: "), 1
			item.NextRetryAt = now.Add(30 * time.Minute).Unix()
			added = caps[:1]
		} else if status == "exhausted" {
			item.Status, item.Missing, item.LastError, item.Attempts = status, missing, strings.TrimPrefix(detail, "error: "), cfg.MaxAttempts
		} else {
			added = caps
		}
		item.UpdatedAt = finished
		adapter.items = append(adapter.items, item)
		database.AddScanHistory(db.HistoryRow{
			ServerID: ServerID, ItemKey: key, Title: title, Library: section.Title, Kind: kind,
			Status: status, Detail: detail, AddedCaps: added, MissingCaps: missing,
			Bytes: item.Bytes, QueuedBy: "sonarr", QueuedReason: "import", DurationMs: int64(i+3) * 8300,
			FinishedAt: finished,
		})
	}
	if err := database.UpsertItems(ServerID, adapter.items); err != nil {
		return nil, err
	}
	if _, err := database.EnqueueKeysBy(ServerID, []string{adapter.items[3].Key}, false, "sonarr", "import"); err != nil {
		return nil, err
	}
	if _, err := database.SetSkipBy(ServerID, []string{adapter.items[6].Key}, true, "demo"); err != nil {
		return nil, err
	}
	for i, status := range []string{"uploaded", "failed", "waiting_scan", "queued"} {
		item := adapter.items[[]int{0, 4, 2, 8}[i]]
		job := db.UploadJob{
			ItemKey: item.Key, Title: item.Title, Library: item.Library, Status: status,
			Path: "/local/media/" + item.Title + ".mkv", Identity: item.Key, Bytes: item.Bytes,
		}
		if status == "uploaded" || status == "failed" {
			job.FinishedAt = now.Add(-time.Duration(i+1) * time.Hour).Unix()
		}
		if status == "failed" {
			job.Error = "The demo remote reached its daily upload limit."
		}
		if _, err := database.AddUpload(ServerID, job); err != nil {
			return nil, err
		}
	}
	if _, err := database.AddUpload(ServerID, db.UploadJob{
		ItemKey: "archive-replica", Title: "archive-replica", Kind: "replication", Status: "uploaded",
		Identity: "demo-replication", FinishedAt: now.Add(-30 * time.Minute).Unix(),
	}); err != nil {
		return nil, err
	}
	database.AddEvent(ServerID, "info", "scan", "Demo catalog loaded")
	database.AddEvent(ServerID, "warning", "scan", "Sample scan scheduled for retry")
	if err := seedDemoArr(database, now); err != nil {
		return nil, err
	}
	if transferPayload, err := json.Marshal(struct {
		*config.UploadConfig
		Password string `json:"rclone_password,omitempty"`
	}{UploadConfig: cfg.Uploads, Password: cfg.Uploads.Password}); err == nil {
		if enc, err := crypto.EncryptSecret(env.MasterKey, crypto.DomainTransfers, "server:"+ServerID+":transfer_tuning", string(transferPayload)); err == nil {
			_ = database.SetAppSetting("transfer_tuning:"+ServerID, enc)
		}
	}
	if arrPayload, err := json.Marshal(cfg.Arr); err == nil {
		if enc, err := crypto.EncryptSecret(env.MasterKey, crypto.DomainArr, "server:"+ServerID+":arr_settings", string(arrPayload)); err == nil {
			_ = database.SetAppSetting("arr_settings:"+ServerID, enc)
		}
	}
	if err := database.SetAppSetting("update_check_enabled", "true"); err != nil {
		return nil, err
	}
	return adapter, nil
}

func (*Adapter) Kind() string { return "plex" }
func (*Adapter) Identity(context.Context) (media.ServerIdentity, error) {
	return media.ServerIdentity{FriendlyName: ServerName, Version: "Demo"}, nil
}
func (*Adapter) Sections(context.Context) ([]media.Section, error)                  { return sections, nil }
func (*Adapter) LibraryDisabledCaps(context.Context, string) ([]string, error)      { return nil, nil }
func (*Adapter) LibraryCapModes(context.Context, string) (map[string]string, error) { return nil, nil }
func (a *Adapter) ListSectionItems(ctx context.Context, section media.Section, start, size int) ([]db.MediaItem, int, error) {
	if start == 0 {
		timer := time.NewTimer(250 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return nil, 0, ctx.Err()
		}
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	var items []db.MediaItem
	for _, item := range a.items {
		if item.Library == section.Title {
			items = append(items, item)
		}
	}
	total := len(items)
	start = min(max(start, 0), total)
	return items[start:min(start+max(size, 0), total)], total, nil
}
func (a *Adapter) InspectItem(_ context.Context, key, _ string) (*db.MediaItem, error) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	for _, item := range a.items {
		if item.RatingKey == key {
			return &item, nil
		}
	}
	return nil, errors.New("sample item not found")
}
func (a *Adapter) TriggerAnalyze(_ context.Context, key string, triggers []string) (int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for i := range a.items {
		if a.items[i].RatingKey == key {
			a.items[i].Missing = nil
			a.items[i].Status = "complete"
			return len(triggers), nil
		}
	}
	return 0, errors.New("sample item not found")
}
func (*Adapter) RefreshSectionPath(context.Context, string, string) error { return nil }
func (*Adapter) Sessions(context.Context) ([]media.SessionInfo, error) {
	return []media.SessionInfo{{RatingKey: "101", User: "Demo Viewer", Title: "The Glass Lighthouse", Player: "Living room", Product: "Plex", State: "playing", Local: true}}, nil
}
func (*Adapter) Activities(context.Context) ([]media.ActivityInfo, error) {
	return []media.ActivityInfo{}, nil
}
func (*Adapter) CancelActivity(context.Context, string) error { return nil }
func (*Adapter) CheckServerSettings(context.Context) ([]media.SettingsCheckRow, error) {
	return []media.SettingsCheckRow{{ID: "demo", Label: "Demo media server", Status: "ok", Value: "Simulated"}}, nil
}
func (*Adapter) FetchThumb(context.Context, string) ([]byte, string, error) {
	return nil, "", errors.New("no thumbnails in the sample catalog")
}

// TransferSettings is editable sample policy. Demo workers simulate all operations.
func TransferSettings() *config.UploadConfig {
	return &config.UploadConfig{
		Enabled: true, RcloneUser: "demo", Password: "demo-rclone-password", RcloneURL: "https://rclone.example.invalid", StagingDir: "/local/staging",
		MinAgeSeconds: 900, MaxAttempts: 6, QuotaCooldownMinutes: 1440, AccountErrorCooldownMinutes: 60, RequestCooldownSeconds: 60,
		Mappings:        []config.UploadMapping{{AnalysisMode: "required", Source: "/local/media", Remote: "archive", Destination: "Movies", Accounts: []string{"archive-account-2"}, Exclude: []string{"*.tmp"}}},
		StreamLimits:    []config.UploadRate{{Streams: 0, UploadKiBps: 10240}, {Streams: 1, UploadKiBps: 2048, DownloadKiBps: 4096}},
		DownloadClients: []config.DownloadClient{{Name: "torrent", Kind: "qbittorrent", Username: "demo", Password: "demo-torrent-password", URL: "https://torrent.example.invalid", SSLVerify: true}},
		Maintenance: []config.UploadMaintenance{
			{Name: "archive-replica", Kind: "replication", Source: config.UploadRemote{Remote: "archive", Prefix: "Movies"}, Targets: []config.UploadRemote{{Remote: "backup", Prefix: "Movies"}}, EveryMinutes: 1440},
			{Name: "hidden-files", Kind: "whiteout", MarkerDir: "/local/whiteouts", Targets: []config.UploadRemote{{Remote: "archive", Prefix: "Movies"}}, EveryMinutes: 60, MaxDeletes: 25, DryRun: true},
		},
	}
}

// ArrSettings is editable sample Sonarr/Radarr automation config. Demo workers simulate all operations.
func ArrSettings() *config.ArrConfig {
	cfg := config.DefaultArrConfig()
	cfg.Enabled = true
	cfg.SyncIntervalMinutes = 15
	cfg.Hunter.Enabled = true
	cfg.Hunter.MissingIntervalMinutes = 60
	cfg.Hunter.MissingBurstCount = 5
	cfg.Hunter.CutoffIntervalMinutes = 120
	cfg.Hunter.CutoffBurstCount = 5
	cfg.Hunter.CooldownHours = 72
	cfg.Cleaner.Enabled = true
	cfg.Cleaner.IntervalMinutes = 5
	cfg.Cleaner.StalledMaxStrikes = 3
	cfg.Cleaner.SlowMaxStrikes = 3
	cfg.Cleaner.ImportFailedMaxStrikes = 3
	cfg.Cleaner.IgnorePatterns = []string{"waiting for unpack"}
	cfg.Instances = []config.ArrInstance{
		{Name: "Radarr", Kind: "radarr", URL: "https://radarr.example.invalid", APIKey: "demo-radarr-key", SSLVerify: true, Enabled: true, Library: "Movies"},
		{Name: "Sonarr", Kind: "sonarr", URL: "https://sonarr.example.invalid", APIKey: "demo-sonarr-key", SSLVerify: true, Enabled: true, Library: "TV Shows"},
	}
	return &cfg
}

func seedDemoArr(database *db.DB, now time.Time) error {
	radarrItems := []db.ArrItem{
		{
			ServerID: ServerID, InstanceName: "Radarr", InstanceKind: "radarr", ExternalID: 1, Kind: "movie", Library: "Movies",
			Title: "The Glass Lighthouse", Year: 2024, Monitored: true, HasFile: true, Released: true, ReleaseAt: now.Add(-120 * 24 * time.Hour).Unix(),
			PlexItemKey: "101", QualityProfile: "UHD Bluray + WEB", QualityName: "Remux-2160p", UpgradeAllowed: true,
			CustomFormatScore: 1850, CutoffFormatScore: 1500, QualityCutoffMet: true, ScoreCutoffMet: true, CutoffMet: true,
			CustomFormats: []string{"DV HDR10", "TrueHD Atmos", "HQ Remux Tier 01"}, SizeBytes: 24 * 1024 * 1024 * 1024,
		},
		{
			ServerID: ServerID, InstanceName: "Radarr", InstanceKind: "radarr", ExternalID: 2, Kind: "movie", Library: "Movies",
			Title: "A Map of Quiet Roads", Year: 2023, Monitored: true, HasFile: true, Released: true, ReleaseAt: now.Add(-240 * 24 * time.Hour).Unix(),
			PlexItemKey: "102", QualityProfile: "UHD Bluray + WEB", QualityName: "WEBDL-1080p", UpgradeAllowed: true,
			CustomFormatScore: 720, CutoffFormatScore: 1500, QualityCutoffMet: false, ScoreCutoffMet: false, CutoffMet: false,
			CustomFormats: []string{"WEB Tier 02", "DD+"}, SizeBytes: 6 * 1024 * 1024 * 1024,
			LastSearchedAt: now.Add(-48 * time.Hour).Unix(), SearchCount: 2, LastSearchReason: "hunt_cutoff",
		},
		{
			ServerID: ServerID, InstanceName: "Radarr", InstanceKind: "radarr", ExternalID: 3, Kind: "movie", Library: "Movies",
			Title: "Beyond the Last Station", Year: 2022, Monitored: true, HasFile: true, Released: true, ReleaseAt: now.Add(-360 * 24 * time.Hour).Unix(),
			PlexItemKey: "103", QualityProfile: "HD-1080p", QualityName: "Bluray-1080p", UpgradeAllowed: true,
			CustomFormatScore: 1620, CutoffFormatScore: 1200, QualityCutoffMet: true, ScoreCutoffMet: true, CutoffMet: true,
			CustomFormats: []string{"HD Bluray Tier 01", "DTS-HD MA"}, SizeBytes: 14 * 1024 * 1024 * 1024,
		},
		{
			ServerID: ServerID, InstanceName: "Radarr", InstanceKind: "radarr", ExternalID: 4, Kind: "movie", Library: "Movies",
			Title: "The Paper Moon", Year: 2021, Monitored: true, HasFile: true, Released: true, ReleaseAt: now.Add(-420 * 24 * time.Hour).Unix(),
			PlexItemKey: "104", QualityProfile: "UHD Bluray + WEB", QualityName: "WEBRip-1080p", UpgradeAllowed: true,
			CustomFormatScore: 350, CutoffFormatScore: 1500, QualityCutoffMet: false, ScoreCutoffMet: false, CutoffMet: false,
			CustomFormats: []string{"x265 (no HDR)"}, SizeBytes: 4 * 1024 * 1024 * 1024,
		},
		{
			ServerID: ServerID, InstanceName: "Radarr", InstanceKind: "radarr", ExternalID: 5, Kind: "movie", Library: "Movies",
			Title: "The Midnight Orchard", Year: 2024, Monitored: true, HasFile: true, Released: true, ReleaseAt: now.Add(-60 * 24 * time.Hour).Unix(),
			PlexItemKey: "105", QualityProfile: "HD-1080p", QualityName: "Bluray-1080p", UpgradeAllowed: true,
			CustomFormatScore: 1250, CutoffFormatScore: 1200, QualityCutoffMet: true, ScoreCutoffMet: true, CutoffMet: true,
			CustomFormats: []string{"HD Bluray Tier 02", "Repack"}, SizeBytes: 12 * 1024 * 1024 * 1024,
		},
		{
			ServerID: ServerID, InstanceName: "Radarr", InstanceKind: "radarr", ExternalID: 6, Kind: "movie", Library: "Movies",
			Title: "Notes from an Empty Cinema", Year: 2020, Monitored: true, HasFile: true, Released: true, ReleaseAt: now.Add(-500 * 24 * time.Hour).Unix(),
			PlexItemKey: "106", QualityProfile: "HD-1080p", QualityName: "HDTV-720p", UpgradeAllowed: true,
			CustomFormatScore: -100, CutoffFormatScore: 1200, QualityCutoffMet: false, ScoreCutoffMet: false, CutoffMet: false,
			CustomFormats: []string{"LQ"}, SizeBytes: 2 * 1024 * 1024 * 1024,
		},
		{
			ServerID: ServerID, InstanceName: "Radarr", InstanceKind: "radarr", ExternalID: 7, Kind: "movie", Library: "Movies",
			Title: "Harbor of Echoes", Year: 2025, Monitored: true, HasFile: false, Released: true, ReleaseAt: now.Add(-14 * 24 * time.Hour).Unix(),
			QualityProfile: "UHD Bluray + WEB", UpgradeAllowed: true, CutoffFormatScore: 1500, CutoffMet: false,
			LastSearchedAt: now.Add(-26 * time.Hour).Unix(), SearchCount: 1, LastSearchReason: "hunt_missing",
		},
		{
			ServerID: ServerID, InstanceName: "Radarr", InstanceKind: "radarr", ExternalID: 8, Kind: "movie", Library: "Movies",
			Title: "Winter Transit", Year: 2024, Monitored: true, HasFile: false, Released: true, ReleaseAt: now.Add(-90 * 24 * time.Hour).Unix(),
			QualityProfile: "HD-1080p", UpgradeAllowed: true, CutoffFormatScore: 1200, CutoffMet: false, InQueue: true,
		},
	}
	if err := database.ReplaceArrInstanceItems(ServerID, "Radarr", radarrItems); err != nil {
		return err
	}

	sonarrItems := []db.ArrItem{
		{
			ServerID: ServerID, InstanceName: "Sonarr", InstanceKind: "sonarr", ExternalID: 201, SeriesID: 10, Kind: "episode", Library: "TV Shows",
			Title: "The Long Way Home", GrandparentTitle: "Orbit Station", ParentTitle: "Season 1", ParentIndex: 1, ItemIndex: 1, Year: 2024,
			Monitored: true, HasFile: true, Released: true, ReleaseAt: now.Add(-30 * 24 * time.Hour).Unix(),
			PlexItemKey: "107", QualityProfile: "WEB-1080p", QualityName: "WEBDL-1080p", UpgradeAllowed: true,
			CustomFormatScore: 1100, CutoffFormatScore: 1000, QualityCutoffMet: true, ScoreCutoffMet: true, CutoffMet: true,
			CustomFormats: []string{"WEB Tier 01", "DD+ Atmos"}, SizeBytes: 3 * 1024 * 1024 * 1024,
		},
		{
			ServerID: ServerID, InstanceName: "Sonarr", InstanceKind: "sonarr", ExternalID: 202, SeriesID: 10, Kind: "episode", Library: "TV Shows",
			Title: "Signal Lost", GrandparentTitle: "Orbit Station", ParentTitle: "Season 1", ParentIndex: 1, ItemIndex: 2, Year: 2024,
			Monitored: true, HasFile: true, Released: true, ReleaseAt: now.Add(-23 * 24 * time.Hour).Unix(),
			PlexItemKey: "108", QualityProfile: "WEB-1080p", QualityName: "HDTV-1080p", UpgradeAllowed: true,
			CustomFormatScore: 250, CutoffFormatScore: 1000, QualityCutoffMet: false, ScoreCutoffMet: false, CutoffMet: false,
			CustomFormats: []string{"HDTV"}, SizeBytes: 2 * 1024 * 1024 * 1024,
		},
		{
			ServerID: ServerID, InstanceName: "Sonarr", InstanceKind: "sonarr", ExternalID: 203, SeriesID: 10, Kind: "episode", Library: "TV Shows",
			Title: "The Observatory", GrandparentTitle: "Orbit Station", ParentTitle: "Season 1", ParentIndex: 1, ItemIndex: 3, Year: 2024,
			Monitored: true, HasFile: true, Released: true, ReleaseAt: now.Add(-16 * 24 * time.Hour).Unix(),
			PlexItemKey: "109", QualityProfile: "WEB-1080p", QualityName: "WEBDL-1080p", UpgradeAllowed: true,
			CustomFormatScore: 1050, CutoffFormatScore: 1000, QualityCutoffMet: true, ScoreCutoffMet: true, CutoffMet: true,
			CustomFormats: []string{"WEB Tier 01"}, SizeBytes: 3 * 1024 * 1024 * 1024,
		},
		{
			ServerID: ServerID, InstanceName: "Sonarr", InstanceKind: "sonarr", ExternalID: 204, SeriesID: 10, Kind: "episode", Library: "TV Shows",
			Title: "Dark Perigee", GrandparentTitle: "Orbit Station", ParentTitle: "Season 1", ParentIndex: 1, ItemIndex: 4, Year: 2024,
			Monitored: true, HasFile: false, Released: true, ReleaseAt: now.Add(-9 * 24 * time.Hour).Unix(),
			QualityProfile: "WEB-1080p", UpgradeAllowed: true, CutoffFormatScore: 1000, CutoffMet: false,
		},
		{
			ServerID: ServerID, InstanceName: "Sonarr", InstanceKind: "sonarr", ExternalID: 205, SeriesID: 10, Kind: "episode", Library: "TV Shows",
			Title: "Return Burn", GrandparentTitle: "Orbit Station", ParentTitle: "Season 1", ParentIndex: 1, ItemIndex: 5, Year: 2024,
			Monitored: true, HasFile: false, Released: false, ReleaseAt: now.Add(5 * 24 * time.Hour).Unix(),
			QualityProfile: "WEB-1080p", UpgradeAllowed: true, CutoffFormatScore: 1000, CutoffMet: false,
		},
	}
	if err := database.ReplaceArrInstanceItems(ServerID, "Sonarr", sonarrItems); err != nil {
		return err
	}

	// Seed 3 realistic queue cleaner strike entries
	strikes := []db.ArrQueueStrike{
		{
			ServerID: ServerID, InstanceName: "Radarr", InstanceKind: "radarr", QueueID: 901, DownloadID: "demo-stalled-1",
			Title: "Winter.Transit.2024.1080p.BluRay.x264-GROUP", Protocol: "torrent", DownloadClient: "qBittorrent",
			TrackedStatus: "warning", TrackedState: "downloading", StatusMessage: "The download is stalled with no connections",
			SizeBytes: 11_400_000_000, SizeLeftBytes: 8_920_000_000, LastSizeLeftBytes: 8_920_000_000, SpeedBps: 0, ETASeconds: 0,
			StalledStrikes: 2, LastStrikeKind: "stalled", LastStrikeReason: "No download progress since last check",
			FirstSeenAt: now.Add(-35 * time.Minute).Unix(), LastCheckedAt: now.Add(-2 * time.Minute).Unix(), LastProgressAt: now.Add(-30 * time.Minute).Unix(),
		},
		{
			ServerID: ServerID, InstanceName: "Sonarr", InstanceKind: "sonarr", QueueID: 902, DownloadID: "demo-import-2",
			Title: "Orbit.Station.S01E04.1080p.WEB-DL.DDP5.1-SAMPLE", Protocol: "usenet", DownloadClient: "SABnzbd",
			TrackedStatus: "warning", TrackedState: "importBlocked", StatusMessage: "Found matching episode via grab history, but release was matched to series by ID. Manual import required: No video files found in folder.",
			SizeBytes: 3_150_000_000, SizeLeftBytes: 0, LastSizeLeftBytes: 0, SpeedBps: 0, ETASeconds: 0,
			ImportStrikes: 2, LastStrikeKind: "import_failed", LastStrikeReason: "No video files found in folder",
			FirstSeenAt: now.Add(-20 * time.Minute).Unix(), LastCheckedAt: now.Add(-2 * time.Minute).Unix(), LastProgressAt: now.Add(-20 * time.Minute).Unix(),
		},
		{
			ServerID: ServerID, InstanceName: "Radarr", InstanceKind: "radarr", QueueID: 903, DownloadID: "demo-slow-3",
			Title: "The.Paper.Moon.2021.2160p.UHD.BluRay.REMUX-DEMO", Protocol: "torrent", DownloadClient: "qBittorrent",
			TrackedStatus: "ok", TrackedState: "downloading", StatusMessage: "",
			SizeBytes: 42_000_000_000, SizeLeftBytes: 39_800_000_000, LastSizeLeftBytes: 39_805_000_000, SpeedBps: 42 * 1024, ETASeconds: 950000,
			SlowStrikes: 1, LastStrikeKind: "slow", LastStrikeReason: "Download speed 42 KiB/s below minimum 100 KiB/s",
			FirstSeenAt: now.Add(-15 * time.Minute).Unix(), LastCheckedAt: now.Add(-2 * time.Minute).Unix(), LastProgressAt: now.Add(-2 * time.Minute).Unix(),
		},
	}
	for _, s := range strikes {
		if err := database.UpsertArrQueueStrike(s); err != nil {
			return err
		}
	}

	database.AddArrAction(db.ArrAction{
		ServerID: ServerID, InstanceName: "Radarr", InstanceKind: "radarr", ActionType: "hunt_missing",
		Title: "Harbor of Echoes (2025)", Library: "Movies", Status: "complete",
		Detail: "Triggered missing search via Radarr", Actor: "system", CreatedAt: now.Add(-26 * time.Hour).Unix(),
	})
	database.AddArrAction(db.ArrAction{
		ServerID: ServerID, InstanceName: "Radarr", InstanceKind: "radarr", ActionType: "hunt_cutoff",
		Title: "A Map of Quiet Roads (2023)", Library: "Movies", Status: "complete",
		Detail: "Triggered cutoff upgrade search via Radarr (score 720 / 1500)", Actor: "system", CreatedAt: now.Add(-48 * time.Hour).Unix(),
	})
	database.AddArrAction(db.ArrAction{
		ServerID: ServerID, InstanceName: "Sonarr", InstanceKind: "sonarr", ActionType: "strike",
		Title: "Orbit.Station.S01E04.1080p.WEB-DL.DDP5.1-SAMPLE", Library: "TV Shows", Status: "warning",
		Detail: "Import strike 2/3: No video files found in folder", Actor: "system", CreatedAt: now.Add(-2 * time.Minute).Unix(),
	})
	return nil
}

// Credentials exist only in the isolated demo database, and rotate on each reset.
type Credential struct {
	Role     string `json:"role"`
	Username string `json:"username"`
	Password string `json:"password"`
}

func Credentials(database *db.DB) []Credential {
	result := []Credential{}
	for _, id := range []string{"demo-admin", "demo-operator", "demo-viewer"} {
		user, err := database.GetUserByID(id)
		if err != nil || user == nil {
			continue
		}
		password := database.GetAppSetting("demo_password:" + id)
		result = append(result, Credential{Role: user.Role, Username: user.Username, Password: password})
	}
	return result
}

// Keep real revocable session IDs while masking public visitors' network metadata.
func MaskSessions(sessions []db.SessionDetails) []db.SessionDetails {
	for i := range sessions {
		sessions[i].IPAddress = "198.51.100.15"
		if i%2 != 0 {
			sessions[i].IPAddress = "2001:db8:1234:5678:abcd:ef01:2345:6789"
		}
		sessions[i].UserAgent = "Demo browser (masked)"
	}
	return sessions
}
