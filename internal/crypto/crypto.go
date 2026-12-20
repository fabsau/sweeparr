package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
)

// Domain constants for HKDF key separation across stored secret classes.
const (
	DomainPlex            = "plex"
	DomainArr             = "arr"
	DomainTransfers       = "transfers"
	DomainOIDC            = "oidc"
	DomainTOTP            = "totp"
	DomainPreviewProvider = "preview_provider"
)

// DeriveKey derives a 32-byte domain-separated subkey from master using HKDF-SHA256.
func DeriveKey(master [32]byte, domain string) ([32]byte, error) {
	var out [32]byte
	derived, err := hkdf.Key(sha256.New, master[:], nil, "sweeparr:"+domain, 32)
	if err != nil {
		return out, err
	}
	copy(out[:], derived)
	return out, nil
}

// EncryptSecret encrypts plaintext with an HKDF domain-derived key and binds aad
// (for example, record class and identifier) as AES-256-GCM Additional Authenticated Data.
func EncryptSecret(master [32]byte, domain, aad, plaintext string) (string, error) {
	if plaintext == "" {
		return "", nil
	}
	subkey, err := DeriveKey(master, domain)
	if err != nil {
		return "", err
	}
	return encryptWithKey(subkey, []byte(aad), plaintext)
}

// DecryptSecret decrypts ciphertext produced by EncryptSecret, verifying both
// domain subkey derivation and the exact AAD binding.
func DecryptSecret(master [32]byte, domain, aad, encoded string) (string, error) {
	if encoded == "" {
		return "", nil
	}
	subkey, err := DeriveKey(master, domain)
	if err != nil {
		return "", err
	}
	return decryptWithKey(subkey, []byte(aad), encoded)
}

// Encrypt encrypts plaintext using AES-256-GCM with a random 12-byte nonce.
func Encrypt(key [32]byte, plaintext string) (string, error) {
	return encryptWithKey(key, nil, plaintext)
}

// Decrypt decrypts base64-encoded AES-256-GCM ciphertext.
func Decrypt(key [32]byte, encoded string) (string, error) {
	return decryptWithKey(key, nil, encoded)
}

func encryptWithKey(key [32]byte, aad []byte, plaintext string) (string, error) {
	if plaintext == "" {
		return "", nil
	}
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	ct := gcm.Seal(nonce, nonce, []byte(plaintext), aad)
	return base64.StdEncoding.EncodeToString(ct), nil
}

func decryptWithKey(key [32]byte, aad []byte, encoded string) (string, error) {
	if encoded == "" {
		return "", nil
	}
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(raw) < gcm.NonceSize() {
		return "", errors.New("ciphertext too short")
	}
	nonce, ct := raw[:gcm.NonceSize()], raw[gcm.NonceSize():]
	pt, err := gcm.Open(nil, nonce, ct, aad)
	if err != nil {
		return "", err
	}
	return string(pt), nil
}

// RandomToken returns a URL-safe random token and its SHA-256 hex digest.
func RandomToken(numBytes int) (raw string, hash string, err error) {
	b := make([]byte, numBytes)
	if _, err = rand.Read(b); err != nil {
		return "", "", err
	}
	raw = base64.RawURLEncoding.EncodeToString(b)
	return raw, HashToken(raw), nil
}

// HashToken returns the hex SHA-256 digest of a cryptographically random
// session token or API key. Passwords use bcrypt in the auth package.
func HashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// EqualHash compares two hex digests in constant time.
func EqualHash(a, b string) bool {
	if len(a) != len(b) || len(a) == 0 {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}
