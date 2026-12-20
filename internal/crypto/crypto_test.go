package crypto_test

import (
	"testing"

	"github.com/fabsau/sweeparr/internal/crypto"
)

func TestEncryptDecryptAndTokens(t *testing.T) {
	var key [32]byte
	for i := range key {
		key[i] = byte(i + 1)
	}
	ct, err := crypto.Encrypt(key, "super-secret-plex-token")
	if err != nil || ct == "" || ct == "super-secret-plex-token" {
		t.Fatalf("encrypt failed: err=%v ct=%q", err, ct)
	}
	pt, err := crypto.Decrypt(key, ct)
	if err != nil || pt != "super-secret-plex-token" {
		t.Fatalf("decrypt failed: err=%v pt=%q", err, pt)
	}
	var wrongKey [32]byte
	if _, err := crypto.Decrypt(wrongKey, ct); err == nil {
		t.Fatalf("expected decrypt with wrong key to fail")
	}
	raw, hash, err := crypto.RandomToken(24)
	if err != nil || raw == "" || !crypto.EqualHash(hash, crypto.HashToken(raw)) {
		t.Fatalf("random token / hash mismatch")
	}
}

func TestHKDFDomainAndAADSeparation(t *testing.T) {
	var master [32]byte
	for i := range master {
		master[i] = byte(0xA0 + i)
	}
	ct, err := crypto.EncryptSecret(master, crypto.DomainPlex, "server:main:token", "plex-tok-xyz")
	if err != nil {
		t.Fatalf("EncryptSecret failed: %v", err)
	}
	pt, err := crypto.DecryptSecret(master, crypto.DomainPlex, "server:main:token", ct)
	if err != nil || pt != "plex-tok-xyz" {
		t.Fatalf("DecryptSecret failed: err=%v pt=%q", err, pt)
	}
	// Wrong domain must fail
	if _, err := crypto.DecryptSecret(master, crypto.DomainArr, "server:main:token", ct); err == nil {
		t.Fatal("expected decryption with wrong HKDF domain to fail")
	}
	// Wrong AAD (e.g., ciphertext transplanted to another server/record) must fail
	if _, err := crypto.DecryptSecret(master, crypto.DomainPlex, "server:other:token", ct); err == nil {
		t.Fatal("expected decryption with wrong AAD to fail")
	}
	// Legacy unkeyed Decrypt must also fail
	if _, err := crypto.Decrypt(master, ct); err == nil {
		t.Fatal("expected raw Decrypt with master key to fail for HKDF ciphertext")
	}
}
