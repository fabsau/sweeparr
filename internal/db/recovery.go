package db

import "errors"

// ReplaceRecoveryCodes replaces the entire set atomically. Plaintext never reaches storage.
func (d *DB) ReplaceRecoveryCodes(userID string, hashes []string) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var enrolled bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM user_mfa WHERE user_id=?) OR EXISTS(SELECT 1 FROM webauthn_credentials WHERE user_id=?)`, userID, userID).Scan(&enrolled); err != nil {
		return err
	}
	if !enrolled {
		return errors.New("Enroll an authenticator or passkey before generating recovery codes")
	}
	if _, err = tx.Exec(`DELETE FROM recovery_codes WHERE user_id=?`, userID); err != nil {
		return err
	}
	for _, hash := range hashes {
		if _, err = tx.Exec(`INSERT INTO recovery_codes(user_id,code_hash) VALUES(?,?)`, userID, hash); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (d *DB) RecoveryCodeCount(userID string) (int, error) {
	var count int
	err := d.sql.QueryRow(`SELECT COUNT(*) FROM recovery_codes WHERE user_id=?`, userID).Scan(&count)
	return count, err
}

// RecoverAuthentication consumes a code and resets lost credentials in one write transaction.
// A replay or a concurrent use of the same code cannot reset the account twice.
func (d *DB) RecoverAuthentication(userID, hash string) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.Exec(`DELETE FROM recovery_codes WHERE user_id=? AND code_hash=?`, userID, hash)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("invalid recovery code")
	}
	for _, query := range []string{`UPDATE users SET require_mfa=(require_mfa OR EXISTS(SELECT 1 FROM user_mfa WHERE user_id=users.id) OR NOT EXISTS(SELECT 1 FROM webauthn_credentials WHERE user_id=users.id)),require_passkey=(require_passkey OR EXISTS(SELECT 1 FROM webauthn_credentials WHERE user_id=users.id)) WHERE id=?`, `DELETE FROM sessions WHERE user_id=?`, `DELETE FROM api_keys WHERE user_id=?`, `DELETE FROM user_mfa WHERE user_id=?`, `DELETE FROM webauthn_credentials WHERE user_id=?`} {
		if _, err := tx.Exec(query, userID); err != nil {
			return err
		}
	}
	return tx.Commit()
}
