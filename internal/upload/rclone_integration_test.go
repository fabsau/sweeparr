package upload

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
)

// Runs against an installed rclone using only loopback and temporary local
// files. CI can run the same contract with rclone on PATH; no cloud credentials.
func localRclone(t *testing.T) (*Client, string, string) {
	t.Helper()
	binary, err := exec.LookPath("rclone")
	if err != nil {
		if os.Getenv("STRICT_TESTS") == "1" {
			t.Fatalf("rclone is required when STRICT_TESTS=1: %v", err)
		}
		t.Skip("rclone is not installed")
	}
	root := t.TempDir()
	source, dest := filepath.Join(root, "source"), filepath.Join(root, "destination")
	for _, dir := range []string{source, dest} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	conf := filepath.Join(root, "rclone.conf")
	if err := os.WriteFile(conf, []byte("[destination]\ntype = alias\nremote = "+dest+"\n[source]\ntype = alias\nremote = "+source+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	listener.Close()
	command := exec.Command(binary, "rcd", "--config", conf, "--rc-addr", address, "--rc-user", "contract-test", "--rc-pass", "local-contract-password", "--rc-job-expire-duration", "10m", "--log-level", "ERROR",
		"--ignore-existing", "--size-only", "--ignore-checksum", "--update", "--local-no-check-updated")
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { command.Process.Kill(); command.Wait() })
	client := &Client{url: "http://" + address, user: "contract-test", password: "local-contract-password"}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for {
		var version map[string]any
		if err := client.call(ctx, "core/version", nil, &version); err == nil {
			t.Logf("rclone contract: %v", version["version"])
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("rclone RC did not start")
		case <-time.After(20 * time.Millisecond):
		}
	}
	return client, source, dest
}

func awaitLocalJob(t *testing.T, client *Client, job Job) JobStatus {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for {
		status, err := client.Status(ctx, job)
		if err != nil {
			t.Fatal(err)
		}
		if status.Finished {
			return status
		}
		select {
		case <-ctx.Done():
			t.Fatal("local job did not finish")
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func TestRcloneLocalCopyAndReplicationContract(t *testing.T) {
	client, source, dest := localRclone(t)
	if err := os.WriteFile(filepath.Join(source, "movie.mkv"), []byte("original media"), 0600); err != nil {
		t.Fatal(err)
	}
	job, err := client.Start(t.Context(), source, "movie.mkv", "destination", "movie.mkv", "copy-contract", nil)
	if err != nil {
		t.Fatal(err)
	}
	if status := awaitLocalJob(t, client, job); !status.Success {
		t.Fatal(status.Error)
	}
	got, err := os.ReadFile(filepath.Join(dest, "movie.mkv"))
	if err != nil || string(got) != "original media" {
		t.Fatal(string(got), err)
	}
	job, err = client.Start(t.Context(), source, "movie.mkv", "destination", "movie.mkv", "repeat-contract", nil)
	if err != nil {
		t.Fatal(err)
	}
	if status := awaitLocalJob(t, client, job); !status.Success {
		t.Fatal(status.Error)
	}
	if err := os.WriteFile(filepath.Join(dest, "movie.mkv"), []byte("conflicting!"), 0600); err != nil {
		t.Fatal(err)
	}
	job, err = client.Start(t.Context(), source, "movie.mkv", "destination", "movie.mkv", "conflict-contract", nil)
	if err != nil {
		t.Fatal(err)
	}
	if status := awaitLocalJob(t, client, job); status.Success || !status.ImmutableConflict() {
		t.Fatal("conflicting destination was not reported safely", status)
	}
	task := config.UploadMaintenance{Source: config.UploadRemote{Remote: "source"}, Targets: []config.UploadRemote{{Remote: "destination"}}}
	job, err = client.Replicate(t.Context(), task, task.Targets[0], "replication-contract")
	if err != nil {
		t.Fatal(err)
	}
	if status := awaitLocalJob(t, client, job); !status.Success {
		t.Fatal(status.Error)
	}
	got, err = os.ReadFile(filepath.Join(dest, "movie.mkv"))
	if err != nil || string(got) != "original media" {
		t.Fatalf("replication: %q %v", got, err)
	}
}

func TestRcloneLocalMoveMirrorAndOptionContract(t *testing.T) {
	client, source, dest := localRclone(t)
	var local struct {
		Config map[string]any `json:"config"`
	}
	if err := client.call(t.Context(), "options/local", map[string]any{"_config": map[string]any{"UseListR": true, "Transfers": 2, "BufferSize": "16M"}}, &local); err != nil || local.Config["UseListR"] != true || local.Config["Transfers"] != float64(2) {
		t.Fatalf("RC options were ignored: %+v %v", local, err)
	}
	if err := os.WriteFile(filepath.Join(source, "move.mkv"), []byte("move"), 0600); err != nil {
		t.Fatal(err)
	}
	task := config.UploadMaintenance{Source: config.UploadRemote{Remote: "source"}, Targets: []config.UploadRemote{{Remote: "destination"}}, MaxDeletes: 1}
	files, err := client.MoveCandidates(t.Context(), task)
	if err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
	if unchanged, err := client.MoveSourceUnchanged(t.Context(), task.Source, files[0]); err != nil || !unchanged {
		t.Fatal("source snapshot did not match", err)
	}
	job, err := client.MoveFile(t.Context(), task, task.Targets[0], files[0].Path, "move-contract")
	if err != nil {
		t.Fatal(err)
	}
	if status := awaitLocalJob(t, client, job); !status.Success {
		t.Fatal(status.Error)
	}
	if _, err := os.Stat(filepath.Join(source, "move.mkv")); !os.IsNotExist(err) {
		t.Fatal("successful move retained source", err)
	}
	for i := 0; i < 3; i++ {
		if err := os.WriteFile(filepath.Join(dest, fmt.Sprintf("extra-%d", i)), []byte("extra"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	task.Mirror = true
	job, err = client.Replicate(t.Context(), task, task.Targets[0], "mirror-limit-contract")
	if err != nil {
		t.Fatal(err)
	}
	if status := awaitLocalJob(t, client, job); status.Success {
		t.Fatal("mirror exceeded its deletion budget")
	}
	remaining, err := os.ReadDir(dest)
	if err != nil || len(remaining) < 3 {
		t.Fatalf("mirror exceeded max deletes: %d %v", len(remaining), err)
	}
	if err := client.SetBandwidth(t.Context(), Bandwidth{Tx: 1024, Rx: 2048}); err != nil {
		t.Fatal(err)
	}
	if rate, err := client.Bandwidth(t.Context()); err != nil || rate.Tx != 1024 || rate.Rx != 2048 {
		t.Fatal("directional bandwidth mismatch", rate, err)
	}
}
