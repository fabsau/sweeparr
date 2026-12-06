package engine

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/media"
)

func TestGUITransfersEnableEncryptRestoreAndDisable(t *testing.T) {
	database, err := db.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	record := db.ServerRecord{ID: "media", Name: "Media", Kind: "plex", URL: "https://plex:32400", Enabled: true, Config: config.DefaultScannerConfig()}
	if err := database.UpsertServer(record); err != nil {
		t.Fatal(err)
	}
	env := config.EnvConfig{MasterKey: [32]byte{42}, DemoMode: true}
	factory := func(db.ServerRecord, string) media.Adapter { return &mockMediaAdapter{} }
	manager, err := NewManager(database, env, factory)
	if err != nil {
		t.Fatal(err)
	}
	manager.StartAll()
	enabled := true
	url, user, stage := "http://rclone:5572", "sweeparr", "/staging"
	policy := TransferTuning{Enabled: &enabled, RcloneURL: &url, RcloneUser: &user, StagingDir: &stage, Password: "a-secret-password", MinAgeSeconds: 60, MaxAttempts: 3, Mappings: []config.UploadMapping{{Source: "/media", Remote: "media", AnalysisMode: "required"}}}
	if err := manager.SetTransferTuning(record.ID, policy); err != nil {
		t.Fatal(err)
	}
	worker := manager.GetWorker(record.ID)
	if !worker.UploadEnabled() {
		t.Fatal("GUI could not enable transfers")
	}
	raw := database.GetAppSetting(worker.transferTuningKey())
	if strings.Contains(raw, "a-secret-password") || strings.Contains(raw, "rclone_url") {
		t.Fatal("stored plaintext settings")
	}
	if worker.TransferSettings().Password != "" || worker.TransferSettings().RcloneSecretFile != "" {
		t.Fatal("secret exposed in response")
	}
	policy.Password = ""
	if err := manager.SetTransferTuning(record.ID, policy); err != nil {
		t.Fatal(err)
	}
	manager.StopAll()
	restored, err := NewManager(database, env, factory)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.StopAll()
	worker = restored.GetWorker(record.ID)
	if worker.getCfgSnapshot().Uploads.Password != "a-secret-password" || !worker.UploadEnabled() {
		t.Fatal("encrypted settings did not survive restart")
	}
	enabled = false
	if err := restored.SetTransferTuning(record.ID, policy); err != nil {
		t.Fatal(err)
	}
	if worker.UploadEnabled() {
		t.Fatal("GUI could not disable transfers")
	}
	policy.Mappings = []config.UploadMapping{}
	if err := restored.SetTransferTuning(record.ID, policy); err != nil {
		t.Fatal(err)
	}
	stored := restored.newWorker(record, "", false)
	defer stored.Stop()
	if len(stored.getCfgSnapshot().Uploads.Mappings) != 0 {
		t.Fatal("empty mappings were lost on restart")
	}

}
