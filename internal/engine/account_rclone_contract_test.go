package engine

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/upload"
)

func realRclone(t *testing.T) (config.ScannerConfig, string) {
	t.Helper()
	binary, err := exec.LookPath("rclone")
	if err != nil {
		if os.Getenv("STRICT_TESTS") == "1" {
			t.Fatalf("rclone is required when STRICT_TESTS=1: %v", err)
		}
		t.Skip("rclone is not installed")
	}
	root := t.TempDir()
	destination := filepath.Join(root, "destination")
	source := filepath.Join(root, "source")
	for _, dir := range []string{source, destination} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	conf := filepath.Join(root, "rclone.conf")
	if err := os.WriteFile(conf, []byte("[blocked]\ntype=alias\nremote=not-configured:folder\n[working]\ntype=alias\nremote="+destination+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(root, "password")
	if err := os.WriteFile(secret, []byte("local-contract"), 0600); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	listener.Close()
	command := exec.Command(binary, "rcd", "--config", conf, "--rc-addr", address, "--rc-user", "contract", "--rc-pass", "local-contract", "--log-level", "ERROR")
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { command.Process.Kill(); command.Wait() })
	cfg := config.DefaultScannerConfig()
	cfg.EnabledLibraries = []string{"Movies", "Series"}
	cfg.Uploads = &config.UploadConfig{Enabled: true, RcloneURL: "http://" + address, RcloneUser: "contract", Password: "local-contract", StagingDir: filepath.Join(source, ".staging"), MaxAttempts: 3, QuotaCooldownMinutes: 1440, Mappings: []config.UploadMapping{{Source: source, Remote: "working", Accounts: []string{"blocked"}, AnalysisMode: "none", ErrorRules: []config.UploadErrorRule{{Pattern: "config file", Count: 1, WindowSeconds: 60, CooldownMinutes: 30}}}}}
	client, err := upload.NewClient(cfg.Uploads)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for {
		if _, err := client.Bandwidth(ctx); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("rclone RC did not start")
		case <-time.After(20 * time.Millisecond):
		}
	}
	return cfg, destination
}

func TestRealRcloneAccountRuleRotatesToWorkingAlias(t *testing.T) {
	cfg, destination := realRclone(t)
	worker, database := newTestWorker(t, &mockMediaAdapter{}, cfg)
	job := rotationJob(t, worker, database, cfg, "movie.mkv")
	worker.runUpload(t.Context(), cfg.Uploads, job)
	if database.UploadSummary(worker.rec.ID).Completed != 1 {
		t.Fatal("real rclone rotation did not complete the upload")
	}
	if body, err := os.ReadFile(filepath.Join(destination, "movie.mkv")); err != nil || string(body) != "local media" {
		t.Fatalf("working destination: %q %v", body, err)
	}
	states, err := database.TransferAccountStates(worker.rec.ID, accountServiceKey(cfg.Uploads), []string{"blocked", "working"})
	if err != nil || states["blocked"].Reason != "custom_rule" || states["blocked"].BlockedUntil <= time.Now().Unix() || states["working"].BlockedUntil != 0 {
		t.Fatal(states, err)
	}
}

func TestRealRcloneRequiresFreshAnalysisBeforeVerifiedCopy(t *testing.T) {
	cfg, destination := realRclone(t)
	m := &cfg.Uploads.Mappings[0]
	m.Accounts = nil
	m.AnalysisMode = "required"
	m.Destination = "shows"
	filename := filepath.Join(m.Source, "episode.mkv")
	if err := os.WriteFile(filename, []byte("media"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg.LibraryCapabilities = map[string][]string{"Series": {"credits", "intro"}}
	item := db.MediaItem{Key: "Series:4", RatingKey: "4", Library: "Series", Kind: "episode", Status: "pending", Missing: []string{"credits"}, FileParts: []db.MediaFilePart{{Path: filename, Key: "part", Size: 5}}}
	adapter := &mockMediaAdapter{items: []db.MediaItem{item}}
	worker, d := newTestWorker(t, adapter, cfg)
	if err := d.UpsertItems(worker.rec.ID, []db.MediaItem{item}); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(filename)
	if _, err := d.StableImport(worker.rec.ID, filename, uploadIdentity(info), time.Now().Unix()-31, 30); err != nil {
		t.Fatal(err)
	}
	if ok, _ := worker.observeBackfillItem(item, cfg); !ok {
		t.Fatal("not registered")
	}
	worker.processItem(&item, cfg)
	if d.UploadSummary(worker.rec.ID).Waiting != 1 {
		t.Fatal("missing credits allowed transfer")
	}
	pending, err := d.UploadsForScan(worker.rec.ID, item.Key)
	if err != nil || len(pending) != 1 || len(pending[0].Evidence) != 2 || pending[0].Evidence[0].State != "awaiting" || pending[0].Evidence[1].State != "verified" {
		t.Fatal(pending, err)
	}
	adapter.items[0].Missing = nil
	worker.processItem(&item, cfg)
	job, err := d.AcquireUpload(worker.rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	adapter.items[0].Missing = []string{"intro"}
	worker.runUpload(t.Context(), cfg.Uploads, job)
	if d.UploadSummary(worker.rec.ID).Waiting != 1 {
		t.Fatal("stale evidence permitted transfer")
	}
	adapter.items[0].Missing = nil
	worker.processItem(&item, cfg)
	job, err = d.AcquireUpload(worker.rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	worker.runUpload(t.Context(), cfg.Uploads, job)
	if d.UploadSummary(worker.rec.ID).Completed != 1 {
		t.Fatal("real upload was not verified")
	}
	for _, p := range []string{filename, filepath.Join(destination, "shows", "episode.mkv")} {
		if data, err := os.ReadFile(p); err != nil || string(data) != "media" {
			t.Fatal(p, err)
		}
	}
	client, _ := upload.NewClient(cfg.Uploads)
	if client.VerifyCopy(t.Context(), "working", "shows/episode.mkv", 6) == nil {
		t.Fatal("wrong size accepted")
	}
}

func TestRealRcloneCleanupRequiresIndependentContent(t *testing.T) {
	for _, valid := range []bool{false, true} {
		cfg, destination := realRclone(t)
		m := &cfg.Uploads.Mappings[0]
		m.Accounts = nil
		m.VerifiedRemoteMount = destination
		if !valid {
			m.VerifiedRemoteMount = t.TempDir()
			if err := os.WriteFile(filepath.Join(m.VerifiedRemoteMount, "test.mkv"), []byte("other media"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		w, d := newTestWorker(t, &mockMediaAdapter{}, cfg)
		j := rotationJob(t, w, d, cfg, "test.mkv")
		w.runUpload(t.Context(), cfg.Uploads, j)
		_, err := os.Stat(j.Path)
		if valid && !os.IsNotExist(err) || !valid && err != nil {
			t.Fatal("unexpected cleanup", valid, err)
		}
		body, err := os.ReadFile(filepath.Join(destination, "test.mkv"))
		if err != nil || string(body) != "local media" {
			t.Fatal(err, string(body))
		}
	}
}
