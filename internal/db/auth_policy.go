package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

func (d *DB) InitializeAuthenticationPolicy() (string, error) {
	tx, err := d.sql.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var raw string
	err = tx.QueryRow(`SELECT COALESCE((SELECT value FROM app_settings WHERE key='authentication_policy'),'')`).Scan(&raw)
	if err != nil {
		return "", err
	}
	if raw == "" {
		raw = `{"password_login_enabled":true,"allow_direct_passkey":true,"passkey_require_mfa":false,"require_mfa":false,"require_passkey":false,"oidc_require_mfa":false,"oidc_require_passkey":false}`
		if _, err := tx.Exec(`INSERT INTO app_settings(key,value) VALUES('authentication_policy',?)`, raw); err != nil {
			return "", err
		}
	}
	return raw, tx.Commit()
}

func (d *DB) SaveAuthenticationPolicy(raw, issuer string) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var blocked string
	err = tx.QueryRow(`SELECT username FROM users WHERE NOT (
      (json_extract(?,'$.password_login_enabled')=1 AND password_hash<>'')
      OR (json_extract(?,'$.allow_direct_passkey')=1 AND EXISTS(SELECT 1 FROM webauthn_credentials WHERE user_id=users.id))
      OR (?<>'' AND oidc_issuer=? AND oidc_subject<>'')) LIMIT 1`, raw, raw, issuer, issuer).Scan(&blocked)
	if err == nil {
		return fmt.Errorf("%s would have no usable sign-in method", blocked)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if _, err := tx.Exec(`UPDATE app_settings SET value=? WHERE key='authentication_policy'`, raw); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM sessions`); err != nil {
		return err
	}
	return tx.Commit()
}

func (d *DB) MarkSessionReauthenticated(tokenHash, userID string) error {
	_, err := d.sql.Exec(`UPDATE sessions SET reauth_at=CAST(strftime('%s','now') AS INTEGER) WHERE token_hash=? AND user_id=? AND mfa_pending=0`, tokenHash, userID)
	return err
}

// Administrative recovery retains requirements, so the next sign-in must enroll
// replacement credentials before any application access. Both resets are atomic.
func (d *DB) ResetUserAuthentication(userID string, mfa, passkeys bool) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if passkeys {
		var recoverable bool
		if err := tx.QueryRow(`SELECT (password_hash<>'' AND COALESCE((SELECT json_extract(value,'$.password_login_enabled') FROM app_settings WHERE key='authentication_policy'),1)=1) OR oidc_subject<>'' OR NOT EXISTS(SELECT 1 FROM webauthn_credentials WHERE user_id=users.id) FROM users WHERE id=?`, userID).Scan(&recoverable); err != nil {
			return err
		}
		if !recoverable {
			return ErrLastSignInMethod
		}
		if _, err := tx.Exec(`DELETE FROM webauthn_credentials WHERE user_id=?`, userID); err != nil {
			return err
		}
	}
	if mfa {
		if _, err := tx.Exec(`DELETE FROM user_mfa WHERE user_id=?`, userID); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`DELETE FROM sessions WHERE user_id=?`, userID); err != nil {
		return err
	}
	return tx.Commit()
}

func (d *DB) ConsumeTOTP(id string, step int64) bool {
	result, err := d.sql.Exec(`UPDATE user_mfa SET last_used_step=? WHERE id=? AND last_used_step<?`, step, id, step)
	if err != nil {
		return false
	}
	count, err := result.RowsAffected()
	return err == nil && count == 1
}

func (d *DB) UpdateUserAccess(id, role string, servers []string, canKeys, requireMFA, requirePasskey bool) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	encoded, _ := json.Marshal(servers)
	if _, err := tx.Exec(`UPDATE users SET role=?,allowed_servers_json=?,can_create_api_keys=?,require_mfa=?,require_passkey=? WHERE id=?`, role, string(encoded), boolInt(canKeys), boolInt(requireMFA), boolInt(requirePasskey), id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM sessions WHERE user_id=?`, id); err != nil {
		return err
	}
	return tx.Commit()
}
