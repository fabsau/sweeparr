// Package demo provides a self-contained catalog for the public example instance.
package demo

import (
	"context"
	"crypto/rand"
	"encoding/base64"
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
		DemoMode: true, Port: port, LogLevel: "INFO", LogFormat: "json",
		RPID: "localhost", RPDisplayName: "Sweeparr Demo", RPOrigins: []string{"http://localhost:" + port},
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
	token, err := crypto.Encrypt(env.MasterKey, "sample-plex-token")
	if err != nil {
		return nil, err
	}
	cfg := config.DefaultScannerConfig()
	cfg.Paused = true
	cfg.Uploads = TransferSettings()
	cfg.EnabledLibraries = []string{"Movies", "TV Shows", "Music"}
	if err := database.UpsertServer(db.ServerRecord{
		ID: ServerID, Name: ServerName, Kind: "plex", Config: cfg,
		URL: "https://plex.example.invalid", TokenEnc: token, SSLVerify: true, EnvManaged: false, Enabled: true, CreatedAt: now.Unix(),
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
		Enabled: true, RcloneUser: "demo", RcloneSecretFile: "/demo/secrets/rclone", RcloneURL: "https://rclone.example.invalid", StagingDir: "/local/staging",
		MinAgeSeconds: 900, MaxAttempts: 6, QuotaCooldownMinutes: 1440, AccountErrorCooldownMinutes: 60, RequestCooldownSeconds: 60,
		Mappings:        []config.UploadMapping{{AnalysisMode: "required", Source: "/local/media", Remote: "archive", Destination: "Movies", Accounts: []string{"archive-account-2"}, Exclude: []string{"*.tmp"}}},
		StreamLimits:    []config.UploadRate{{Streams: 0, UploadKiBps: 10240}, {Streams: 1, UploadKiBps: 2048, DownloadKiBps: 4096}},
		DownloadClients: []config.DownloadClient{{Name: "torrent", Kind: "qbittorrent", SecretFile: "/demo/secrets/torrent", URL: "https://torrent.example.invalid"}},
		Maintenance: []config.UploadMaintenance{
			{Name: "archive-replica", Kind: "replication", Source: config.UploadRemote{Remote: "archive", Prefix: "Movies"}, Targets: []config.UploadRemote{{Remote: "backup", Prefix: "Movies"}}, EveryMinutes: 1440},
			{Name: "hidden-files", Kind: "whiteout", MarkerDir: "/local/whiteouts", Targets: []config.UploadRemote{{Remote: "archive", Prefix: "Movies"}}, EveryMinutes: 60, MaxDeletes: 25, DryRun: true},
		},
	}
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
