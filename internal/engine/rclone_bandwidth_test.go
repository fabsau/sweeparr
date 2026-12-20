package engine

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/upload"
)

func TestRcloneBandwidthPreservesBaselineAndDownloadDirection(t *testing.T) {
	var mu sync.Mutex
	current := upload.Bandwidth{Tx: 200 * 1024, Rx: 300 * 1024}
	rc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/core/bwlimit" {
			t.Errorf("unexpected endpoint %s", r.URL.Path)
			w.WriteHeader(404)
			return
		}
		var params struct {
			Rate string `json:"rate"`
		}
		json.NewDecoder(r.Body).Decode(&params)
		mu.Lock()
		defer mu.Unlock()
		if params.Rate != "" {
			parts := strings.Split(params.Rate, ":")
			if len(parts) != 2 {
				t.Error(params.Rate)
				w.WriteHeader(400)
				return
			}
			parse := func(s string) int64 {
				if s == "off" {
					return -1
				}
				v, err := strconv.ParseInt(strings.TrimSuffix(s, "B"), 10, 64)
				if err != nil {
					t.Error(err)
				}
				return v
			}
			current = upload.Bandwidth{Tx: parse(parts[0]), Rx: parse(parts[1])}
		}
		json.NewEncoder(w).Encode(current)
	}))
	defer rc.Close()
	secret := filepath.Join(t.TempDir(), "password")
	if err := os.WriteFile(secret, []byte("local-test"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultScannerConfig()
	cfg.Uploads = &config.UploadConfig{RcloneURL: rc.URL, Password: "local-test"}
	worker, database := newTestWorker(t, &mockMediaAdapter{}, cfg)
	client, err := upload.NewClient(cfg.Uploads)
	if err != nil {
		t.Fatal(err)
	}
	apply := func(requested int64, restore bool) {
		t.Helper()
		if err := worker.reconcileRcloneBandwidth(t.Context(), client, cfg.Uploads, requested, restore); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want upload.Bandwidth) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		if current != want {
			t.Fatalf("rate %+v want %+v", current, want)
		}
	}
	apply(100, false)
	check(upload.Bandwidth{Tx: 100 * 1024, Rx: 300 * 1024})
	peer := newServerWorker(database, worker.rec, &mockMediaAdapter{})
	peer.rec.ID = "peer"
	if err := peer.reconcileRcloneBandwidth(t.Context(), client, cfg.Uploads, 60, false); err != nil {
		t.Fatal(err)
	}
	apply(0, true)
	check(upload.Bandwidth{Tx: 60 * 1024, Rx: 300 * 1024})
	apply(100, false)
	if err := peer.restoreRcloneBandwidth(t.Context(), cfg.Uploads); err != nil {
		t.Fatal(err)
	}
	check(upload.Bandwidth{Tx: 100 * 1024, Rx: 300 * 1024})
	// A new worker can recover the persisted baseline after a crash.
	worker = newServerWorker(database, worker.rec, &mockMediaAdapter{})
	apply(500, false)
	check(upload.Bandwidth{Tx: 200 * 1024, Rx: 300 * 1024})
	apply(100, false)
	mu.Lock()
	current.Rx = 700 * 1024
	mu.Unlock()
	apply(0, true)
	check(upload.Bandwidth{Tx: 200 * 1024, Rx: 700 * 1024})
	if raw := database.GetAppSetting(worker.rcloneBandwidthKey(cfg.Uploads)); raw != "" {
		t.Fatal("restored lease was not cleared")
	}
	apply(100, false)
	mu.Lock()
	current.Tx = 50 * 1024
	mu.Unlock()
	apply(0, true)
	check(upload.Bandwidth{Tx: 50 * 1024, Rx: 700 * 1024})
}
