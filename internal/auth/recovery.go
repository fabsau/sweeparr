package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/fabsau/sweeparr/internal/db"
)

func recoveryHash(userID, code string) string {
	sum := sha256.Sum256([]byte("sweeparr:recovery:v1:" + userID + ":" + code))
	return hex.EncodeToString(sum[:])
}

// Each code has 128 random bits, allowing SHA-256 storage without password stretching.
func (s *Service) GenerateRecoveryCodes(u *db.User, r *http.Request) ([]string, error) {
	if err := s.RequireRecentVerification(r); err != nil {
		return nil, err
	}
	if !s.CanRecoverWithoutPasskeys(s.EffectiveUser(u)) {
		return nil, errors.New("Set an allowed password or link SSO before generating recovery codes")
	}
	codes, hashes := make([]string, 10), make([]string, 10)
	for i := range codes {
		var secret [16]byte
		if _, err := rand.Read(secret[:]); err != nil {
			return nil, err
		}
		raw := hex.EncodeToString(secret[:])
		codes[i] = raw[:8] + "-" + raw[8:16] + "-" + raw[16:24] + "-" + raw[24:]
		hashes[i] = recoveryHash(u.ID, raw)
	}
	if err := s.db.ReplaceRecoveryCodes(u.ID, hashes); err != nil {
		return nil, err
	}
	return codes, nil
}

func (s *Service) LoginRecovery(username, password, code string, r *http.Request) (string, error) {
	invalid := errors.New("Invalid username or recovery code")
	clean := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(code), "-", ""))
	if len(clean) != 32 {
		return "", invalid
	}
	if _, err := hex.DecodeString(clean); err != nil {
		return "", invalid
	}
	u, err := s.db.GetUserByUsername(strings.TrimSpace(username))
	if err != nil || u == nil {
		return "", invalid
	}
	// The code replaces a lost second factor. A fresh primary login can be
	// reused, so recovery during MFA does not repeat the password prompt.
	primary := false
	if logged, session, err := s.pendingLogin(r); err == nil && logged.ID == u.ID && session.CreatedAt >= time.Now().Add(-10*time.Minute).Unix() {
		primary = true
	}
	if !primary && s.RequireRecentVerification(r) == nil {
		logged, _, _, _, pending, cookie := s.Authenticate(r)
		primary = cookie && !pending && logged != nil && logged.ID == u.ID
	}
	if !primary && s.VerifyUserPassword(s.EffectiveUser(u), password) != nil {
		return "", invalid
	}
	if err := s.db.RecoverAuthentication(u.ID, recoveryHash(u.ID, clean)); err != nil {
		return "", invalid
	}
	s.mu.Lock()
	delete(s.pendingTOTP, u.ID)
	for id, challenge := range s.waSessions {
		if challenge.UserID == u.ID {
			delete(s.waSessions, id)
		}
	}
	s.mu.Unlock()
	raw, _, err := s.issueSession(u.ID, "recovery", "", RequestClientIP(r), r.UserAgent())
	if err == nil {
		s.db.AddEventUser("", "warning", "security", u.Username, "Account recovered with a single-use recovery code; sessions, API keys and lost authenticators revoked")
	}
	return raw, err
}
