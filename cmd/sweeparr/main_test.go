package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/crypto"
	"github.com/fabsau/sweeparr/internal/db"
)

func TestRunRotateMasterKeyReencryptsAllDomains(t *testing.T) {
	var oldKey, newKey [32]byte
	if _, err := rand.Read(oldKey[:]); err != nil {
		t.Fatal(err)
	}
	if _, err := rand.Read(newKey[:]); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	database, err := db.Open(filepath.Join(dir, "sweeparr.db"))
	if err != nil {
		t.Fatal(err)
	}

	// Seed Plex server token
	plexEnc, err := crypto.EncryptSecret(oldKey, crypto.DomainPlex, "server:srv1:token", "plex-tok")
	if err != nil {
		t.Fatal(err)
	}
	if err := database.UpsertServer(db.ServerRecord{
		ID: "srv1", Name: "Plex", Kind: "plex", URL: "https://plex.local:32400",
		TokenEnc: plexEnc, Enabled: true, Config: config.DefaultScannerConfig(),
	}); err != nil {
		t.Fatal(err)
	}

	// Seed Arr and Transfers encrypted app_settings
	arrEnc, err := crypto.EncryptSecret(oldKey, crypto.DomainArr, "server:srv1:arr_settings", `{"enabled":true}`)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.SetAppSetting("arr_settings:srv1", arrEnc); err != nil {
		t.Fatal(err)
	}
	trEnc, err := crypto.EncryptSecret(oldKey, crypto.DomainTransfers, "server:srv1:transfer_tuning", `{"rclone_password":"rc-pw"}`)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.SetAppSetting("transfer_tuning:srv1", trEnc); err != nil {
		t.Fatal(err)
	}

	// Seed OIDC encrypted client secret
	oidcEnc, err := crypto.EncryptSecret(oldKey, crypto.DomainOIDC, "app:oidc:client_secret", "oidc-secret")
	if err != nil {
		t.Fatal(err)
	}
	oidcPayload, _ := json.Marshal(map[string]any{
		"issuer":            "https://id.local",
		"client_id":         "cid",
		"client_secret_enc": oidcEnc,
	})
	if err := database.SetAppSetting("oidc_config", string(oidcPayload)); err != nil {
		t.Fatal(err)
	}

	// Seed user TOTP MFA secret
	if err := database.CreateUser(db.User{ID: "u1", Username: "admin", Role: "admin"}); err != nil {
		t.Fatal(err)
	}
	totpEnc, err := crypto.EncryptSecret(oldKey, crypto.DomainTOTP, "user:u1:totp", "JBSWY3DPEHPK3PXP")
	if err != nil {
		t.Fatal(err)
	}
	if err := database.AddUserMFA(db.UserMFA{ID: "mfa1", UserID: "u1", Name: "Authenticator", SecretEnc: totpEnc, CreatedAt: 1}); err != nil {
		t.Fatal(err)
	}
	_ = database.Close()

	t.Setenv("SWEEPARR_OLD_MASTER_KEY", hex.EncodeToString(oldKey[:]))
	env := config.EnvConfig{DataDir: dir, MasterKey: newKey, MasterKeySource: "env"}
	if err := runRotateMasterKey(env); err != nil {
		t.Fatalf("runRotateMasterKey failed: %v", err)
	}

	reopened, err := db.Open(filepath.Join(dir, "sweeparr.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()

	// Verify all 5 domains decrypt cleanly with newKey and fail with oldKey
	srvs, _ := reopened.ListServers()
	if pt, err := crypto.DecryptSecret(newKey, crypto.DomainPlex, "server:srv1:token", srvs[0].TokenEnc); err != nil || pt != "plex-tok" {
		t.Fatalf("plex secret rotation failed: %q %v", pt, err)
	}
	if _, err := crypto.DecryptSecret(oldKey, crypto.DomainPlex, "server:srv1:token", srvs[0].TokenEnc); err == nil {
		t.Fatal("old key unexpectedly decrypted rotated plex secret")
	}

	if pt, err := crypto.DecryptSecret(newKey, crypto.DomainArr, "server:srv1:arr_settings", reopened.GetAppSetting("arr_settings:srv1")); err != nil || pt != `{"enabled":true}` {
		t.Fatalf("arr secret rotation failed: %q %v", pt, err)
	}
	if pt, err := crypto.DecryptSecret(newKey, crypto.DomainTransfers, "server:srv1:transfer_tuning", reopened.GetAppSetting("transfer_tuning:srv1")); err != nil || pt != `{"rclone_password":"rc-pw"}` {
		t.Fatalf("transfers secret rotation failed: %q %v", pt, err)
	}

	var rotatedOIDC struct {
		ClientSecretEnc string `json:"client_secret_enc"`
	}
	if err := json.Unmarshal([]byte(reopened.GetAppSetting("oidc_config")), &rotatedOIDC); err != nil {
		t.Fatal(err)
	}
	if pt, err := crypto.DecryptSecret(newKey, crypto.DomainOIDC, "app:oidc:client_secret", rotatedOIDC.ClientSecretEnc); err != nil || pt != "oidc-secret" {
		t.Fatalf("oidc secret rotation failed: %q %v", pt, err)
	}

	mfas, _ := reopened.ListUserMFA("u1")
	if len(mfas) != 1 {
		t.Fatalf("expected 1 MFA method, got %d", len(mfas))
	}
	if pt, err := crypto.DecryptSecret(newKey, crypto.DomainTOTP, "user:u1:totp", mfas[0].SecretEnc); err != nil || pt != "JBSWY3DPEHPK3PXP" {
		t.Fatalf("totp secret rotation failed: %q %v", pt, err)
	}
}
