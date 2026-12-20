package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// AnalysisReservation holds the durable single-slot heavy-analysis reservation for one server.
// Only one heavy endpoint call or external provider job may occupy a server's slot at a time.
type AnalysisReservation struct {
	ServerID           string   `json:"server_id"`
	OperationID        string   `json:"operation_id"`
	Provider           string   `json:"provider"`
	Capability         string   `json:"capability"`
	SubjectKind        string   `json:"subject_kind"`
	SubjectKey         string   `json:"subject_key"`
	ItemKey            string   `json:"item_key"`
	RatingKey          string   `json:"rating_key"`
	Library            string   `json:"library"`
	SeasonKey          string   `json:"season_key,omitempty"`
	FileVersion        string   `json:"file_version,omitempty"`
	PartKey            string   `json:"part_key,omitempty"`
	FilePath           string   `json:"file_path,omitempty"`
	FileIdentity       string   `json:"file_identity,omitempty"`
	ExternalJobID      string   `json:"external_job_id,omitempty"`
	ExternalJobChain   []string `json:"external_job_chain,omitempty"`
	Attempt            int      `json:"attempt"`
	Lifecycle          string   `json:"lifecycle"`
	QueueReason        string   `json:"queue_reason,omitempty"`
	Detail             string   `json:"detail,omitempty"`
	ReservedAt         int64    `json:"reserved_at"`
	SubmittedAt        int64    `json:"submitted_at,omitempty"`
	StartedAt          int64    `json:"started_at,omitempty"`
	LastSeenAt         int64    `json:"last_seen_at,omitempty"`
	StartDeadlineAt    int64    `json:"start_deadline_at,omitempty"`
	CompleteDeadlineAt int64    `json:"complete_deadline_at,omitempty"`
	UpdatedAt          int64    `json:"updated_at"`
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
	reserved_at, submitted_at, started_at, last_seen_at, start_deadline_at, complete_deadline_at, updated_at`

func scanReservation(row scannerRow) (*AnalysisReservation, error) {
	var r AnalysisReservation
	var chainRaw string
	err := row.Scan(
		&r.ServerID, &r.OperationID, &r.Provider, &r.Capability, &r.SubjectKind, &r.SubjectKey,
		&r.ItemKey, &r.RatingKey, &r.Library, &r.SeasonKey, &r.FileVersion, &r.PartKey, &r.FilePath, &r.FileIdentity,
		&r.ExternalJobID, &chainRaw, &r.Attempt, &r.Lifecycle, &r.QueueReason, &r.Detail,
		&r.ReservedAt, &r.SubmittedAt, &r.StartedAt, &r.LastSeenAt, &r.StartDeadlineAt, &r.CompleteDeadlineAt, &r.UpdatedAt,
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
	return &r, nil
}

// ReserveAnalysisSlot atomically acquires the server's single heavy-analysis slot.
// If another reservation already holds the slot, acquired is false and existing is returned.
func (d *DB) ReserveAnalysisSlot(res AnalysisReservation) (bool, *AnalysisReservation, error) {
	tx, err := d.sql.Begin()
	if err != nil {
		return false, nil, err
	}
	defer func() { _ = tx.Rollback() }()

	existing, err := scanReservation(tx.QueryRow(`SELECT `+reservationCols+` FROM analysis_reservations WHERE server_id=?`, res.ServerID))
	if err != nil {
		return false, nil, err
	}
	if existing != nil {
		return false, existing, nil
	}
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
	_, err = tx.Exec(`
		INSERT INTO analysis_reservations (`+reservationCols+`)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		res.ServerID, res.OperationID, res.Provider, res.Capability, res.SubjectKind, res.SubjectKey,
		res.ItemKey, res.RatingKey, res.Library, res.SeasonKey, res.FileVersion, res.PartKey, res.FilePath, res.FileIdentity,
		res.ExternalJobID, string(chainJSON), res.Attempt, res.Lifecycle, res.QueueReason, res.Detail,
		res.ReservedAt, res.SubmittedAt, res.StartedAt, res.LastSeenAt, res.StartDeadlineAt, res.CompleteDeadlineAt, res.UpdatedAt,
	)
	if err != nil {
		return false, nil, err
	}
	if err := tx.Commit(); err != nil {
		return false, nil, err
	}
	return true, nil, nil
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
	_, err := d.sql.Exec(`
		UPDATE analysis_reservations SET
			provider=?, capability=?, subject_kind=?, subject_key=?, item_key=?, rating_key=?, library=?, season_key=?,
			file_version=?, part_key=?, file_path=?, file_identity=?, external_job_id=?, external_job_chain_json=?,
			attempt=?, lifecycle=?, queue_reason=?, detail=?, submitted_at=?, started_at=?, last_seen_at=?,
			start_deadline_at=?, complete_deadline_at=?, updated_at=?
		WHERE server_id=? AND operation_id=?`,
		res.Provider, res.Capability, res.SubjectKind, res.SubjectKey, res.ItemKey, res.RatingKey, res.Library, res.SeasonKey,
		res.FileVersion, res.PartKey, res.FilePath, res.FileIdentity, res.ExternalJobID, string(chainJSON),
		res.Attempt, res.Lifecycle, res.QueueReason, res.Detail, res.SubmittedAt, res.StartedAt, res.LastSeenAt,
		res.StartDeadlineAt, res.CompleteDeadlineAt, res.UpdatedAt,
		res.ServerID, res.OperationID,
	)
	return err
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

func (d *DB) ResetSeasonBatchForItems(serverID string, keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	clauses := []string{"server_id=?"}
	args := []any{serverID}
	appendInClause(&clauses, &args, "item_key", keys)
	_, _ = d.sql.Exec(`DELETE FROM analysis_progress WHERE `+strings.Join(clauses, " AND "), args...)
	now := time.Now().Unix()
	resetArgs := append([]any{now, serverID}, args...)
	_, err := d.sql.Exec(`
		UPDATE season_analysis_batches
		SET exhausted=0, exhausted_fingerprint='', attempts=0, next_retry_at=0, last_error='', updated_at=?
		WHERE server_id=? AND EXISTS (
			SELECT 1 FROM items
			WHERE items.server_id=season_analysis_batches.server_id
			  AND items.library=season_analysis_batches.library
			  AND items.season_key=season_analysis_batches.season_key
			  AND `+strings.Join(clauses, " AND ")+`
		)`, resetArgs...)
	return err
}
