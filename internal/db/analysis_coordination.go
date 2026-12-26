package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// SeasonMemberBaseline captures a member's pre-dispatch intro status and exact
// part keys so post-run reconciliation can distinguish newly verified members
// from pre-existing verified siblings or replaced parts across restarts.
type SeasonMemberBaseline struct {
	Version      string          `json:"version,omitempty"`
	ItemKey      string          `json:"item_key"`
	RatingKey    string          `json:"rating_key"`
	MissingIntro bool            `json:"missing_intro"`
	PartKeys     []string        `json:"part_keys,omitempty"`
	Parts        []MediaFilePart `json:"parts,omitempty"`
}

// AnalysisReservation holds the durable single-slot heavy-analysis reservation for one server.
// Only one heavy endpoint call or external provider job may occupy a server's slot at a time.
type AnalysisReservation struct {
	ServerID           string                 `json:"server_id"`
	OperationID        string                 `json:"operation_id"`
	Provider           string                 `json:"provider"`
	Capability         string                 `json:"capability"`
	SubjectKind        string                 `json:"subject_kind"`
	SubjectKey         string                 `json:"subject_key"`
	ItemKey            string                 `json:"item_key"`
	RatingKey          string                 `json:"rating_key"`
	Library            string                 `json:"library"`
	SeasonKey          string                 `json:"season_key,omitempty"`
	FileVersion        string                 `json:"file_version,omitempty"`
	PartKey            string                 `json:"part_key,omitempty"`
	FilePath           string                 `json:"file_path,omitempty"`
	FileIdentity       string                 `json:"file_identity,omitempty"`
	ExternalJobID      string                 `json:"external_job_id,omitempty"`
	ExternalJobChain   []string               `json:"external_job_chain,omitempty"`
	Baseline           []SeasonMemberBaseline `json:"baseline,omitempty"`
	Attempt            int                    `json:"attempt"`
	Lifecycle          string                 `json:"lifecycle"`
	QueueReason        string                 `json:"queue_reason,omitempty"`
	Detail             string                 `json:"detail,omitempty"`
	ReservedAt         int64                  `json:"reserved_at"`
	SubmittedAt        int64                  `json:"submitted_at,omitempty"`
	StartedAt          int64                  `json:"started_at,omitempty"`
	LastSeenAt         int64                  `json:"last_seen_at,omitempty"`
	StartDeadlineAt    int64                  `json:"start_deadline_at,omitempty"`
	CompleteDeadlineAt int64                  `json:"complete_deadline_at,omitempty"`
	UpdatedAt          int64                  `json:"updated_at"`
}

// SeasonAnalysisBatch persists coordinated intro detection state per (server, library, season_key).
type SeasonAnalysisBatch struct {
	ServerID             string `json:"server_id"`
	Library              string `json:"library"`
	SeasonKey            string `json:"season_key"`
	Fingerprint          string `json:"fingerprint"`
	PendingFingerprint   string `json:"pending_fingerprint,omitempty"`
	FirstSeenAt          int64  `json:"first_seen_at"`
	LastChangeAt         int64  `json:"last_change_at"`
	QuietUntil           int64  `json:"quiet_until"`
	MaxWaitUntil         int64  `json:"max_wait_until"`
	Attempts             int    `json:"attempts"`
	LastRequestedAt      int64  `json:"last_requested_at,omitempty"`
	NextRetryAt          int64  `json:"next_retry_at,omitempty"`
	Exhausted            bool   `json:"exhausted"`
	ExhaustedFingerprint string `json:"exhausted_fingerprint,omitempty"`
	ActiveOperationID    string `json:"active_operation_id,omitempty"`
	LastError            string `json:"last_error,omitempty"`
	UpdatedAt            int64  `json:"updated_at"`
}

const reservationCols = `server_id, operation_id, provider, capability, subject_kind, subject_key,
	item_key, rating_key, library, season_key, file_version, part_key, file_path, file_identity,
	external_job_id, external_job_chain_json, attempt, lifecycle, queue_reason, detail,
	reserved_at, submitted_at, started_at, last_seen_at, start_deadline_at, complete_deadline_at, updated_at, baseline_json`

func scanReservation(row scannerRow) (*AnalysisReservation, error) {
	var r AnalysisReservation
	var chainRaw, baselineRaw string
	err := row.Scan(
		&r.ServerID, &r.OperationID, &r.Provider, &r.Capability, &r.SubjectKind, &r.SubjectKey,
		&r.ItemKey, &r.RatingKey, &r.Library, &r.SeasonKey, &r.FileVersion, &r.PartKey, &r.FilePath, &r.FileIdentity,
		&r.ExternalJobID, &chainRaw, &r.Attempt, &r.Lifecycle, &r.QueueReason, &r.Detail,
		&r.ReservedAt, &r.SubmittedAt, &r.StartedAt, &r.LastSeenAt, &r.StartDeadlineAt, &r.CompleteDeadlineAt, &r.UpdatedAt, &baselineRaw,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if chainRaw != "" {
		_ = json.Unmarshal([]byte(chainRaw), &r.ExternalJobChain)
	}
	if baselineRaw != "" {
		_ = json.Unmarshal([]byte(baselineRaw), &r.Baseline)
	}
	return &r, nil
}

// ReserveAnalysisSlot atomically acquires the server's single heavy-analysis slot
// using a single-statement INSERT OR IGNORE (avoiding SQLite deferred-tx write
// upgrades) with bounded SQLITE_BUSY retries for external/catalog writers.
// If another reservation already holds the slot, acquired is false and existing is returned.
func (d *DB) ReserveAnalysisSlot(res AnalysisReservation) (bool, *AnalysisReservation, error) {
	d.reserveMu.Lock()
	defer d.reserveMu.Unlock()

	now := time.Now().Unix()
	if res.ReservedAt == 0 {
		res.ReservedAt = now
	}
	res.UpdatedAt = now
	if res.Attempt < 1 {
		res.Attempt = 1
	}
	if res.ExternalJobChain == nil {
		res.ExternalJobChain = []string{}
	}
	chainJSON, _ := json.Marshal(res.ExternalJobChain)
	baselineJSON := ""
	if len(res.Baseline) > 0 {
		if b, mErr := json.Marshal(res.Baseline); mErr == nil {
			baselineJSON = string(b)
		}
	}

	const maxRetries = 20
	var lastErr error
	for attempt := 0; attempt < maxRetries; attempt++ {
		sqlRes, err := d.sql.Exec(`
			INSERT OR IGNORE INTO analysis_reservations (`+reservationCols+`)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			res.ServerID, res.OperationID, res.Provider, res.Capability, res.SubjectKind, res.SubjectKey,
			res.ItemKey, res.RatingKey, res.Library, res.SeasonKey, res.FileVersion, res.PartKey, res.FilePath, res.FileIdentity,
			res.ExternalJobID, string(chainJSON), res.Attempt, res.Lifecycle, res.QueueReason, res.Detail,
			res.ReservedAt, res.SubmittedAt, res.StartedAt, res.LastSeenAt, res.StartDeadlineAt, res.CompleteDeadlineAt, res.UpdatedAt, baselineJSON,
		)
		if err != nil {
			if strings.Contains(strings.ToLower(err.Error()), "locked") || strings.Contains(strings.ToLower(err.Error()), "busy") {
				lastErr = err
				time.Sleep(time.Duration(5+attempt*2) * time.Millisecond)
				continue
			}
			return false, nil, err
		}
		if n, _ := sqlRes.RowsAffected(); n == 1 {
			return true, nil, nil
		}
		existing, gErr := d.GetAnalysisReservation(res.ServerID)
		if gErr != nil {
			if strings.Contains(strings.ToLower(gErr.Error()), "locked") || strings.Contains(strings.ToLower(gErr.Error()), "busy") {
				lastErr = gErr
				time.Sleep(time.Duration(5+attempt*2) * time.Millisecond)
				continue
			}
			return false, nil, gErr
		}
		if existing != nil {
			return false, existing, nil
		}
		// Owner released between INSERT OR IGNORE and SELECT; retry once.
	}
	if lastErr != nil {
		return false, nil, lastErr
	}
	existing, err := d.GetAnalysisReservation(res.ServerID)
	return false, existing, err
}

func (d *DB) GetAnalysisReservation(serverID string) (*AnalysisReservation, error) {
	return scanReservation(d.sql.QueryRow(`SELECT `+reservationCols+` FROM analysis_reservations WHERE server_id=?`, serverID))
}

func (d *DB) UpdateAnalysisReservation(res AnalysisReservation) error {
	res.UpdatedAt = time.Now().Unix()
	if res.ExternalJobChain == nil {
		res.ExternalJobChain = []string{}
	}
	chainJSON, _ := json.Marshal(res.ExternalJobChain)
	baselineJSON := ""
	if len(res.Baseline) > 0 {
		if b, mErr := json.Marshal(res.Baseline); mErr == nil {
			baselineJSON = string(b)
		}
	}
	_, err := d.sql.Exec(`
		UPDATE analysis_reservations SET
			provider=?, capability=?, subject_kind=?, subject_key=?, item_key=?, rating_key=?, library=?, season_key=?,
			file_version=?, part_key=?, file_path=?, file_identity=?, external_job_id=?, external_job_chain_json=?,
			attempt=?, lifecycle=?, queue_reason=?, detail=?, submitted_at=?, started_at=?, last_seen_at=?,
			start_deadline_at=?, complete_deadline_at=?, updated_at=?, baseline_json=?
		WHERE server_id=? AND operation_id=?`,
		res.Provider, res.Capability, res.SubjectKind, res.SubjectKey, res.ItemKey, res.RatingKey, res.Library, res.SeasonKey,
		res.FileVersion, res.PartKey, res.FilePath, res.FileIdentity, res.ExternalJobID, string(chainJSON),
		res.Attempt, res.Lifecycle, res.QueueReason, res.Detail, res.SubmittedAt, res.StartedAt, res.LastSeenAt,
		res.StartDeadlineAt, res.CompleteDeadlineAt, res.UpdatedAt, baselineJSON,
		res.ServerID, res.OperationID,
	)
	return err
}

// ClearOrphanSeasonBatches clears active_operation_id on season batches whose
// reservation no longer exists (e.g. after a restart), preserving attempts,
// fingerprints, and pending changes so the season can resume safely.
func (d *DB) ClearOrphanSeasonBatches(serverID string) (int, error) {
	res, err := d.sql.Exec(`UPDATE season_analysis_batches SET active_operation_id=''
 WHERE server_id=? AND active_operation_id<>''
 AND NOT EXISTS (
   SELECT 1 FROM analysis_reservations r
   WHERE r.server_id=season_analysis_batches.server_id AND r.operation_id=season_analysis_batches.active_operation_id
 )`, serverID)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

func (d *DB) ReleaseAnalysisReservation(serverID, operationID string) error {
	if operationID == "" {
		_, err := d.sql.Exec(`DELETE FROM analysis_reservations WHERE server_id=?`, serverID)
		return err
	}
	_, err := d.sql.Exec(`DELETE FROM analysis_reservations WHERE server_id=? AND operation_id=?`, serverID, operationID)
	return err
}

func (d *DB) SeasonMembers(serverID, library, seasonKey string) ([]MediaItem, error) {
	if strings.TrimSpace(seasonKey) == "" {
		return nil, nil
	}
	return d.queryMediaItems(`SELECT `+itemSelectCols+` FROM items WHERE server_id=? AND library=? AND season_key=? ORDER BY item_index ASC, rating_key ASC`, serverID, library, seasonKey)
}

// SeasonUploadIdentities returns all active/waiting local upload identities for
// every member in (serverID, library, seasonKey) in a single consistent read so
// season fingerprints are independent of which episode or part was selected.
func (d *DB) SeasonUploadIdentities(serverID, library, seasonKey string) (map[string][]string, error) {
	if strings.TrimSpace(seasonKey) == "" {
		return nil, nil
	}
	rows, err := d.sql.Query(`
		SELECT DISTINCT u.item_key, u.identity
		FROM upload_jobs u
		JOIN items i ON i.server_id = u.server_id AND i.item_key = u.item_key
		WHERE u.server_id = ? AND i.library = ? AND i.season_key = ?
		  AND u.kind = 'upload'
		  AND u.status IN ('waiting_scan', 'queued', 'uploading', 'retry')
		  AND u.identity <> ''
		ORDER BY u.item_key ASC, u.identity ASC`, serverID, library, seasonKey)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var key, id string
		if err := rows.Scan(&key, &id); err == nil {
			out[key] = append(out[key], id)
		}
	}
	return out, rows.Err()
}

func (d *DB) GetSeasonBatch(serverID, library, seasonKey string) (*SeasonAnalysisBatch, error) {
	if strings.TrimSpace(seasonKey) == "" {
		return nil, nil
	}
	var b SeasonAnalysisBatch
	var exInt int
	err := d.sql.QueryRow(`
		SELECT server_id, library, season_key, fingerprint, pending_fingerprint,
			first_seen_at, last_change_at, quiet_until, max_wait_until,
			attempts, last_requested_at, next_retry_at, exhausted, exhausted_fingerprint,
			active_operation_id, last_error, updated_at
		FROM season_analysis_batches
		WHERE server_id=? AND library=? AND season_key=?`, serverID, library, seasonKey).Scan(
		&b.ServerID, &b.Library, &b.SeasonKey, &b.Fingerprint, &b.PendingFingerprint,
		&b.FirstSeenAt, &b.LastChangeAt, &b.QuietUntil, &b.MaxWaitUntil,
		&b.Attempts, &b.LastRequestedAt, &b.NextRetryAt, &exInt, &b.ExhaustedFingerprint,
		&b.ActiveOperationID, &b.LastError, &b.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	b.Exhausted = exInt != 0
	return &b, nil
}

func (d *DB) UpsertSeasonBatch(b SeasonAnalysisBatch) error {
	if strings.TrimSpace(b.SeasonKey) == "" {
		return nil
	}
	b.UpdatedAt = time.Now().Unix()
	_, err := d.sql.Exec(`
		INSERT INTO season_analysis_batches (
			server_id, library, season_key, fingerprint, pending_fingerprint,
			first_seen_at, last_change_at, quiet_until, max_wait_until,
			attempts, last_requested_at, next_retry_at, exhausted, exhausted_fingerprint,
			active_operation_id, last_error, updated_at
		) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(server_id, library, season_key) DO UPDATE SET
			fingerprint=excluded.fingerprint,
			pending_fingerprint=excluded.pending_fingerprint,
			first_seen_at=excluded.first_seen_at,
			last_change_at=excluded.last_change_at,
			quiet_until=excluded.quiet_until,
			max_wait_until=excluded.max_wait_until,
			attempts=excluded.attempts,
			last_requested_at=excluded.last_requested_at,
			next_retry_at=excluded.next_retry_at,
			exhausted=excluded.exhausted,
			exhausted_fingerprint=excluded.exhausted_fingerprint,
			active_operation_id=excluded.active_operation_id,
			last_error=excluded.last_error,
			updated_at=excluded.updated_at`,
		b.ServerID, b.Library, b.SeasonKey, b.Fingerprint, b.PendingFingerprint,
		b.FirstSeenAt, b.LastChangeAt, b.QuietUntil, b.MaxWaitUntil,
		b.Attempts, b.LastRequestedAt, b.NextRetryAt, boolInt(b.Exhausted), b.ExhaustedFingerprint,
		b.ActiveOperationID, b.LastError, b.UpdatedAt,
	)
	return err
}

// resetProgressPreservingPublishedTx resets failed/exhausted capability attempts
// for the given keys while preserving published preview checkpoints (job, file
// identity, part key, and Analyze timestamp) so retries never trigger duplicate
// generation or a second targeted Analyze for an unchanged file.
func resetProgressPreservingPublishedTx(tx *sql.Tx, serverID string, keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	clauses := []string{"server_id=?"}
	args := []any{serverID}
	appendInClause(&clauses, &args, "item_key", keys)
	rows, err := tx.Query(`SELECT item_key, state FROM analysis_progress WHERE `+strings.Join(clauses, " AND "), args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	type progressRow struct {
		key   string
		state string
	}
	var existing []progressRow
	for rows.Next() {
		var r progressRow
		if err := rows.Scan(&r.key, &r.state); err == nil {
			existing = append(existing, r)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_ = rows.Close()
	for _, row := range existing {
		var p AnalysisProgress
		if err := json.Unmarshal([]byte(row.state), &p); err != nil || len(p.Caps) == 0 {
			if _, err := tx.Exec(`DELETE FROM analysis_progress WHERE server_id=? AND item_key=?`, serverID, row.key); err != nil {
				return err
			}
			continue
		}
		kept := map[string]CapabilityAttempt{}
		for capName, att := range p.Caps {
			if att.PublishedAt > 0 || att.PendingJobID != "" {
				kept[capName] = att
			}
		}
		if len(kept) == 0 {
			if _, err := tx.Exec(`DELETE FROM analysis_progress WHERE server_id=? AND item_key=?`, serverID, row.key); err != nil {
				return err
			}
			continue
		}
		p.Caps = kept
		raw, err := json.Marshal(p)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE analysis_progress SET state=? WHERE server_id=? AND item_key=?`, string(raw), serverID, row.key); err != nil {
			return err
		}
	}
	return nil
}

func resetSeasonBatchForItemsTx(tx *sql.Tx, serverID string, keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	clauses := []string{"server_id=?"}
	args := []any{serverID}
	appendInClause(&clauses, &args, "item_key", keys)
	now := time.Now().Unix()
	resetArgs := append([]any{now, serverID}, args...)
	_, err := tx.Exec(`
		UPDATE season_analysis_batches
		SET exhausted=0, exhausted_fingerprint='', attempts=0, next_retry_at=0, last_error='', updated_at=?
		WHERE server_id=? AND active_operation_id='' AND EXISTS (
			SELECT 1 FROM items
			WHERE items.server_id=season_analysis_batches.server_id
			  AND items.library=season_analysis_batches.library
			  AND items.season_key=season_analysis_batches.season_key
			  AND `+strings.Join(clauses, " AND ")+`
		)`, resetArgs...)
	return err
}

func (d *DB) ResetSeasonBatchForItems(serverID string, keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := resetProgressPreservingPublishedTx(tx, serverID, keys); err != nil {
		return err
	}
	if err := resetSeasonBatchForItemsTx(tx, serverID, keys); err != nil {
		return err
	}
	return tx.Commit()
}
