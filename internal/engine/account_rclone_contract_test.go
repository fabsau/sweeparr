package engine

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/upload"
)

func TestRealRcloneAccountRuleRotatesToWorkingAlias(t *testing.T) {
	binary, err := exec.LookPath("rclone")
	if err != nil {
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
	defer func() { command.Process.Kill(); command.Wait() }()
	cfg := config.DefaultScannerConfig()
	cfg.Uploads = &config.UploadConfig{Enabled: true, RcloneURL: "http://" + address, RcloneUser: "contract", RcloneSecretFile: secret, StagingDir: filepath.Join(source, ".staging"), MaxAttempts: 3, QuotaCooldownMinutes: 1440, Mappings: []config.UploadMapping{{Source: source, Remote: "working", Accounts: []string{"blocked"}, AnalysisMode: "none", ErrorRules: []config.UploadErrorRule{{Pattern: "config file", Count: 1, WindowSeconds: 60, CooldownMinutes: 30}}}}}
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
	worker, database := newTestWorker(t, &mockMediaAdapter{}, cfg)
	job := rotationJob(t, worker, database, cfg, "movie.mkv")
	worker.runUpload(t.Context(), cfg.Uploads, job)
	if database.UploadSummary(worker.rec.ID).Completed != 1 {
		t.Fatal("real rclone rotation did not complete the upload")
	}
	if body, err := os.ReadFile(filepath.Join(destination, "movie.mkv")); err != nil || string(body) != "local media" {
		t.Fatal(fmt.Sprintf("working destination: %q %v", body, err))
	}
	states, err := database.TransferAccountStates(worker.rec.ID, accountServiceKey(cfg.Uploads), []string{"blocked", "working"})
	if err != nil || states["blocked"].Reason != "custom_rule" || states["blocked"].BlockedUntil <= time.Now().Unix() || states["working"].BlockedUntil != 0 {
		t.Fatal(states, err)
	}
}
