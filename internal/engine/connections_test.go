package engine

import (
	"context"
	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/crypto"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/media"
	"testing"
)

func TestConnectionReplacementWaitsAndPreservesSettingsAndToken(t *testing.T) {
	cfg := config.DefaultScannerConfig()
	cfg.DriveBudgetGiB = 123
	old, database := newTestWorker(t, &mockMediaAdapter{}, cfg)
	env := config.EnvConfig{}
	encrypted, err := crypto.EncryptSecret(env.MasterKey, crypto.DomainPlex, "server:srv1:token", "stored-token")
	if err != nil {
		t.Fatal(err)
	}
	old.rec.TokenEnc = encrypted
	manager := &Manager{db: database, env: env, workers: map[string]*ServerWorker{"srv1": old}, order: []string{"srv1"}, factory: func(rec db.ServerRecord, token string) media.Adapter {
		if token != "stored-token" || rec.URL != "https://plex.local:32400" || rec.SSLVerify {
			t.Errorf("wrong connection or token: %s %v", rec.URL, rec.SSLVerify)
		}
		return &mockMediaAdapter{}
	}}
	defer manager.StopAll()
	if _, err := manager.TestConnection(context.Background(), "srv1", "Updated", "https://plex.local:32400", "", false); err != nil {
		t.Fatal(err)
	}
	summary, err := manager.UpdateConnection("srv1", "Updated", "https://plex.local:32400", "", false)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-old.Done():
	default:
		t.Fatal("old worker was not cancelled")
	}
	if summary.Name != "Updated" || summary.SSLVerify || manager.GetWorker("srv1").getCfgSnapshot().DriveBudgetGiB != 123 {
		t.Fatal("replacement lost settings")
	}
	if _, _, err := manager.connectionRecord("srv1", "Updated", "https://127.0.0.1:32400", "", true); err == nil {
		t.Fatal("loopback target accepted")
	}
	// Changing host/port/scheme with empty token must be rejected by the URL-change secret guard
	if _, _, err := manager.connectionRecord("srv1", "Updated", "https://plex-other.local:32400", "", true); err == nil {
		t.Fatal("URL change with empty token should require re-entering Plex token")
	}
}
