package engine

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/media"
)

func TestUploadGlobstarAndCooldownWindows(t *testing.T) {
	for _, test := range []struct {
		pattern, name string
		want          bool
	}{{"**/*.tmp", "a/b/c.tmp", true}, {"**/*.tmp", "c.tmp", true}, {"a/**/x", "a/x", true}, {"a/*/x", "a/b/c/x", false}, {".unionfs/**", ".unionfs/a/b", true}} {
		if got := matchUploadPattern(test.pattern, test.name); got != test.want {
			t.Errorf("%s %s: %v", test.pattern, test.name, got)
		}
	}
	worker, _ := newTestWorker(t, &mockMediaAdapter{}, config.DefaultScannerConfig())
	now := time.Now()
	rules := []config.UploadErrorRule{{Pattern: "rate limit", Count: 2, WindowSeconds: 60, CooldownMinutes: 30}}
	if !worker.ruleCooldown("one", "RATE LIMIT hit", rules, now).IsZero() {
		t.Fatal("first match triggered cooldown")
	}
	if !worker.ruleCooldown("two", "rate limit", rules, now).IsZero() {
		t.Fatal("accounts shared counters")
	}
	if got := worker.ruleCooldown("one", "rate limit", rules, now.Add(time.Second)); !got.Equal(now.Add(30*time.Minute + time.Second)) {
		t.Fatalf("cooldown: %v", got)
	}
	if !worker.ruleCooldown("two", "rate limit", rules, now.Add(61*time.Second)).IsZero() {
		t.Fatal("expired window retained matches")
	}
}

func TestSourceThresholdDrainsAndDoesNotBlockMaintenance(t *testing.T) {
	worker, database := newTestWorker(t, &mockMediaAdapter{}, config.DefaultScannerConfig())
	now := time.Now()
	cfg := &config.UploadConfig{Mappings: []config.UploadMapping{{Source: "/local/media", StartSizeGiB: 1, CheckIntervalMinutes: 1}}}
	next := map[string]time.Time{}
	draining := map[string]bool{}
	added, err := database.AddUpload("srv1", db.UploadJob{Path: "/local/media/one", Identity: "one", Kind: "upload", Status: "queued", Bytes: 1 << 29})
	if err != nil || !added {
		t.Fatal(err)
	}
	if len(worker.eligibleUploadSources(cfg, now, next, draining)) != 0 {
		t.Fatal("started below threshold")
	}
	if _, err := database.QueueUploadMaintenance("srv1", config.UploadMaintenance{Name: "copy", Kind: "replication"}, "slot"); err != nil {
		t.Fatal(err)
	}
	job, err := database.AcquireUploadForSources("srv1", []string{})
	if err != nil || job.Kind != "replication" {
		t.Fatal("threshold blocked independent sync", err)
	}
	_, err = database.AddUpload("srv1", db.UploadJob{Path: "/local/media/two", Identity: "two", Kind: "upload", Status: "queued", Bytes: 1 << 29})
	if err != nil {
		t.Fatal(err)
	}
	sources := worker.eligibleUploadSources(cfg, now.Add(time.Minute), next, draining)
	if len(sources) != 1 {
		t.Fatal("threshold did not start batch")
	}
	job, err = database.AcquireUploadForSources("srv1", sources)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.UpdateUpload("srv1", job.ID, "uploaded", "", 0); err != nil {
		t.Fatal(err)
	}
	if len(worker.eligibleUploadSources(cfg, now.Add(2*time.Minute), next, draining)) != 1 {
		t.Fatal("batch stopped when size fell below threshold")
	}
}

func TestStreamTiersIgnorePausedAndConfiguredLocalStreams(t *testing.T) {
	worker, _ := newTestWorker(t, &mockMediaAdapter{}, config.DefaultScannerConfig())
	worker.connected = true
	worker.sessionsKnown = true
	worker.sessions = []media.SessionInfo{{State: "playing", Local: true}, {State: "paused"}, {State: "playing"}}
	cfg := &config.UploadConfig{IgnoreLocalStreams: true, StreamLimits: []config.UploadRate{{Streams: 0, UploadKiBps: 100}, {Streams: 1, UploadKiBps: 50}, {Streams: 2, UploadKiBps: 10}}}
	if worker.activeStreamLimits(cfg).UploadKiBps != 50 {
		t.Fatal("paused/local streams counted")
	}
	cfg.IgnoreLocalStreams = false
	if worker.activeStreamLimits(cfg).UploadKiBps != 10 {
		t.Fatal("local stream not counted when enabled")
	}
}

func TestEmptyDirectoryCleanupRetainsRootAndMinimumDepth(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "Movies", "Film"), 0700); err != nil {
		t.Fatal(err)
	}
	cleanEmptyUploadDirectories(root, "Movies/Film/video.mkv", 2)
	if _, err := os.Stat(filepath.Join(root, "Movies", "Film")); !os.IsNotExist(err) {
		t.Fatal("empty leaf remains")
	}
	if _, err := os.Stat(filepath.Join(root, "Movies")); err != nil {
		t.Fatal("removed directory above minimum depth")
	}
	if _, err := os.Stat(root); err != nil {
		t.Fatal("removed root")
	}
}

func TestPlaybackHoldUsesMediaIdentityRatherThanDuplicateTitles(t *testing.T) {
	cfg := config.DefaultScannerConfig()
	cfg.HoldPlayingItems = true
	worker, _ := newTestWorker(t, &mockMediaAdapter{}, cfg)
	worker.sessions = []media.SessionInfo{{RatingKey: "2", Title: "Pilot", RawTitle: "Pilot"}}
	if worker.checkItemInUse(&db.MediaItem{RatingKey: "1", Title: "Pilot"}, cfg) != "" {
		t.Fatal("unrelated episode with same title was held")
	}
	if worker.checkItemInUse(&db.MediaItem{RatingKey: "2", Title: "Renamed episode"}, cfg) == "" {
		t.Fatal("playing item was not held")
	}
}
