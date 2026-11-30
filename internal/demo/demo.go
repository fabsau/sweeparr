// Package demo provides a self-contained catalog for the public example instance.
package demo

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"strconv"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/fabsau/sweeparr/internal/auth"
	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/media"
)

const Username = "demo"
const Password = "demo"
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

func Seed(database *db.DB) (*Adapter, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(Password), 12)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	if err := database.CreateUser(db.User{
		ID: UserID, Username: Username, DisplayName: "Demo Administrator", PasswordHash: string(hash),
		Role: auth.RoleAdmin, CanCreateAPIKeys: true, CreatedAt: now.Unix(),
	}); err != nil {
		return nil, err
	}
	cfg := config.DefaultScannerConfig()
	cfg.Paused = true
	cfg.EnabledLibraries = []string{"Movies", "TV Shows", "Music"}
	if err := database.UpsertServer(db.ServerRecord{
		ID: ServerID, Name: ServerName, Kind: "plex", Config: cfg,
		EnvManaged: true, Enabled: true, CreatedAt: now.Unix(),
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
		adapter.items = append(adapter.items, item)
		if i%4 == 3 {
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
		database.AddScanHistory(db.HistoryRow{
			ServerID: ServerID, ItemKey: key, Title: title, Library: section.Title, Kind: kind,
			Status: status, Detail: detail, AddedCaps: caps[:1], MissingCaps: missing,
			Bytes: item.Bytes, QueuedBy: "sonarr", QueuedReason: "import", DurationMs: int64(i+3) * 8300,
			FinishedAt: now.Add(-time.Duration(i+1) * 11 * time.Minute).Unix(),
		})
	}
	if err := database.UpsertItems(ServerID, adapter.items); err != nil {
		return nil, err
	}
	for i, status := range []string{"uploaded", "failed", "waiting_scan", "queued"} {
		item := adapter.items[i]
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
	database.AddEvent(ServerID, "info", "scan", "Demo catalog loaded")
	database.AddEvent(ServerID, "warning", "scan", "Sample scan scheduled for retry")
	return adapter, nil
}

func (*Adapter) Kind() string { return "plex" }
func (*Adapter) Identity(context.Context) (media.ServerIdentity, error) {
	return media.ServerIdentity{FriendlyName: ServerName, Version: "Demo"}, nil
}
func (*Adapter) Sections(context.Context) ([]media.Section, error)                  { return sections, nil }
func (*Adapter) LibraryDisabledCaps(context.Context, string) ([]string, error)      { return nil, nil }
func (*Adapter) LibraryCapModes(context.Context, string) (map[string]string, error) { return nil, nil }
func (a *Adapter) ListSectionItems(_ context.Context, section media.Section, start, size int) ([]db.MediaItem, int, error) {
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
	return []media.SessionInfo{}, nil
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
