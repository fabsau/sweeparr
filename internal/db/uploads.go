package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/fabsau/sweeparr/internal/config"
	"strings"
	"time"
)

type UploadJob struct {
	Evidence         []CapabilityReport        `json:"evidence,omitempty"`
	Account          string                    `json:"account,omitempty"`
	Execution        *UploadExecution          `json:"-"`
	Task             *config.UploadMaintenance `json:"task,omitempty"`
	ID               int64                     `json:"id"`
	ItemKey          string                    `json:"item_key,omitempty"`
	Kind             string                    `json:"kind"`
	Title            string                    `json:"title"`
	Library          string                    `json:"library"`
	Path             string                    `json:"path"`
	Identity         string                    `json:"-"`
	Status           string                    `json:"status"`
	Bytes            int64                     `json:"bytes"`
	Attempts         int                       `json:"attempts"`
	NextAt           int64                     `json:"next_at,omitempty"`
	FinishedAt       int64                     `json:"finished_at,omitempty"`
	Error            string                    `json:"error,omitempty"`
	CreatedAt        int64                     `json:"created_at"`
	VerifiedPartKey  string                    `json:"-"`
	AnalysisVerified bool                      `json:"-"`
	CanRetry         bool                      `json:"can_retry"`
}

type UploadMoveFile struct {
	Path    string `json:"Path"`
	Size    int64  `json:"Size"`
	ModTime string `json:"ModTime"`
	ID      string `json:"ID"`
}

// Persist the bounded work set and remote handle before performing mutations.
// A restart cannot expand a move into new arrivals or replay completed targets.
type UploadExecution struct {
	Mapping   *config.UploadMapping `json:"mapping,omitempty"`
	Account   string                `json:"account,omitempty"`
	Planned   bool                  `json:"planned"`
	Files     []UploadMoveFile      `json:"files"`
	Next      int                   `json:"next"`
	Target    int                   `json:"target"`
	Group     string                `json:"group"`
	Started   bool                  `json:"started"`
	RemoteID  int64                 `json:"remote_id"`
	ExecuteID string                `json:"execute_id"`
}

func (d *DB) SaveUploadExecution(serverID string, id int64, execution *UploadExecution) error {
	payload, err := json.Marshal(execution)
	if err != nil {
		return err
	}
	result, err := d.sql.Exec(`UPDATE upload_jobs SET execution_json=? WHERE server_id=? AND id=?`, string(payload), serverID, id)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count != 1 {
		return errors.New("transfer execution record is unavailable")
	}
	return err
}

func (d *DB) GetUploadExecution(serverID string, id int64) (*UploadExecution, error) {
	var raw string
	if err := d.sql.QueryRow("SELECT execution_json FROM upload_jobs WHERE server_id=? AND id=?", serverID, id).Scan(&raw); err != nil {
		return nil, err
	}
	var execution *UploadExecution
	err := json.Unmarshal([]byte(raw), &execution)
	return execution, err
}

type UploadSummary struct {
	Aging        int `json:"aging"`
	Ready        int `json:"ready"`
	Intervention int `json:"intervention"`

	Waiting   int   `json:"waiting"`
	Pending   int   `json:"pending"`
	Active    int   `json:"active"`
	Failed    int   `json:"failed"`
	Completed int   `json:"completed"`
	Bytes     int64 `json:"pending_bytes"`
}

const uploadColumns = "id,item_key,kind,title,library,source_path,identity,status,bytes,attempts,next_at,finished_at,error,created_at,scan_verified,analysis_verified,verified_part_key,task_json,execution_json,evidence_json"

func uploadRow(row interface{ Scan(...any) error }) (UploadJob, error) {
	var j UploadJob
	var verified bool
	var task string
	var execution, evidence string
	err := row.Scan(&j.ID, &j.ItemKey, &j.Kind, &j.Title, &j.Library, &j.Path, &j.Identity, &j.Status, &j.Bytes, &j.Attempts, &j.NextAt, &j.FinishedAt, &j.Error, &j.CreatedAt, &verified, &j.AnalysisVerified, &j.VerifiedPartKey, &task, &execution, &evidence)
	if err == nil && evidence != "[]" {
		_ = json.Unmarshal([]byte(evidence), &j.Evidence)
	}
	j.CanRetry = verified && (j.Status == "retry" || j.Status == "failed")
	if err == nil && task != "null" {
		err = json.Unmarshal([]byte(task), &j.Task)
	}
	if err == nil && execution != "null" {
		err = json.Unmarshal([]byte(execution), &j.Execution)
	}
	if j.Execution != nil {
		j.Account = j.Execution.Account
	}
	return j, err
}

func (d *DB) UploadCandidates(serverID, after string) ([]MediaItem, error) {
	return d.queryMediaItems(`SELECT `+itemSelectCols+` FROM items WHERE server_id=? AND item_key>? AND skipped=0 ORDER BY item_key LIMIT 100`, serverID, after)
}

func (d *DB) AddUpload(serverID string, j UploadJob) (bool, error) {
	if j.Kind == "" {
		j.Kind = "upload"
	}
	result, err := d.sql.Exec(`INSERT INTO upload_jobs(server_id,item_key,kind,title,library,source_path,identity,status,scan_verified,bytes,next_at,created_at,finished_at,error)
		SELECT ?,?,?,?,?,?,?,?,?,?,?,?,?,? WHERE (SELECT COUNT(*) FROM upload_jobs WHERE server_id=? AND status IN ('waiting_scan','queued','uploading','retry')) < 10000
		ON CONFLICT(server_id,source_path,identity) DO NOTHING`,
		serverID, j.ItemKey, j.Kind, j.Title, j.Library, j.Path, j.Identity, j.Status, j.Status != "waiting_scan", j.Bytes, j.NextAt, time.Now().Unix(), j.FinishedAt, j.Error, serverID)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	if err != nil || n > 0 {
		return n > 0, err
	}
	var exists bool
	if err := d.sql.QueryRow(`SELECT EXISTS(SELECT 1 FROM upload_jobs WHERE server_id=? AND source_path=? AND identity=?)`, serverID, j.Path, j.Identity).Scan(&exists); err != nil {
		return false, err
	}
	if !exists {
		return false, errors.New("transfer queue is full; imported file must be retried")
	}
	if restored, err := d.restoreLibraryUpload(serverID, j); err != nil || restored {
		return restored, err
	}
	if j.Kind == "upload" && j.Status == "waiting_scan" {
		// A previously ambiguous part can become an exact match later. Never
		// revive a cancelled transfer or a failed copy with a remote handle.
		res, err := d.sql.Exec(`UPDATE upload_jobs SET status='waiting_scan',finished_at=0,error='',next_at=?,item_key=? WHERE server_id=? AND source_path=? AND identity=? AND status='failed' AND attempts=0 AND analysis_verified=0 AND execution_json='null' AND error='Plex did not identify this exact local media version'`, j.NextAt, j.ItemKey, serverID, j.Path, j.Identity)
		if err != nil {
			return false, err
		}
		n, err := res.RowsAffected()
		return n > 0, err
	}
	return false, nil
}

func (d *DB) QueueUploadMaintenance(serverID string, task config.UploadMaintenance, slot string) (bool, error) {
	payload, err := json.Marshal(task)
	if err != nil {
		return false, err
	}
	res, err := d.sql.Exec(`INSERT INTO upload_jobs(server_id,item_key,kind,title,library,source_path,identity,status,scan_verified,bytes,created_at,task_json)
		SELECT ?,?,?,?,?,?,?,'queued',1,0,?,? WHERE NOT EXISTS (
			SELECT 1 FROM upload_jobs WHERE server_id=? AND kind=? AND item_key=? AND status IN ('queued','uploading','retry')
		) ON CONFLICT(server_id,source_path,identity) DO NOTHING`,
		serverID, task.Name, task.Kind, task.Name, "", "maintenance:"+task.Name, slot, time.Now().Unix(), string(payload), serverID, task.Kind, task.Name)
	if err != nil {
		return false, err
	}
	count, err := res.RowsAffected()
	return count > 0, err
}

func (d *DB) UploadsForScan(serverID, itemKey string) ([]UploadJob, error) {
	rows, err := d.sql.Query("SELECT "+uploadColumns+" FROM upload_jobs WHERE server_id=? AND item_key=? AND kind='upload' AND status='waiting_scan' ORDER BY id", serverID, itemKey)
	return readUploadRows(rows, err)
}

func (d *DB) SetUploadScanReady(serverID string, id int64, partKey string) error {
	_, err := d.sql.Exec(`UPDATE upload_jobs SET status='queued',scan_verified=1,analysis_verified=1,verified_part_key=? WHERE server_id=? AND id=? AND status='waiting_scan'`, partKey, serverID, id)
	return err
}

func (d *DB) ReleaseImportOnlyUploads(serverID, source string) error {
	prefix := strings.TrimRight(source, "/") + "/"
	_, err := d.sql.Exec(`UPDATE upload_jobs SET status='queued',scan_verified=1,error='' WHERE server_id=? AND kind='upload' AND status='waiting_scan' AND substr(source_path,1,length(?))=?`, serverID, prefix, prefix)
	return err
}

func (d *DB) AcquireUpload(serverID string) (UploadJob, error) {
	return d.AcquireUploadForSources(serverID, nil)
}

func (d *DB) AcquireUploadForSources(serverID string, sources []string) (UploadJob, error) {
	filter := ""
	args := []any{serverID, time.Now().Unix()}
	if sources != nil {
		terms := []string{"kind!='upload'"}
		for _, source := range sources {
			terms = append(terms, "substr(source_path,1,length(?))=?")
			prefix := strings.TrimRight(source, "/") + "/"
			args = append(args, prefix, prefix)
		}
		filter = " AND (" + strings.Join(terms, " OR ") + ")"
	}
	// Polling an idle queue must not compete with catalog and cleaner writes.
	// Re-evaluate the predicate atomically when claiming a ready job.
	candidate := `SELECT id FROM upload_jobs WHERE server_id=? AND status IN ('queued','retry') AND next_at<=?` + filter + ` ORDER BY id LIMIT 1`
	var id int64
	if err := d.sql.QueryRow(candidate, args...).Scan(&id); err != nil {
		return UploadJob{}, err
	}
	return uploadRow(d.sql.QueryRow(`UPDATE upload_jobs SET status='uploading',attempts=attempts+1 WHERE id=(`+candidate+`) RETURNING `+uploadColumns, args...))
}

func (d *DB) PendingUploadBytes(serverID, source string) (int64, error) {
	var size int64
	prefix := strings.TrimRight(source, "/") + "/"
	err := d.sql.QueryRow(`SELECT COALESCE(SUM(bytes),0) FROM upload_jobs WHERE server_id=? AND status IN ('waiting_scan','queued','uploading','retry') AND substr(source_path,1,length(?))=?`, serverID, prefix, prefix).Scan(&size)
	return size, err
}

func (d *DB) UpdateUpload(serverID string, id int64, status, message string, nextAt int64) error {
	finishedAt := int64(0)
	if status == "uploaded" || status == "failed" || status == "no_transfer" {
		finishedAt = time.Now().Unix()
	}
	_, err := d.sql.Exec(`UPDATE upload_jobs SET status=?,error=?,next_at=?,finished_at=?,account_wait='',analysis_verified=CASE WHEN ?='waiting_scan' THEN 0 ELSE analysis_verified END,scan_verified=CASE WHEN ?='waiting_scan' THEN 0 ELSE scan_verified END,verified_part_key=CASE WHEN ?='waiting_scan' THEN '' ELSE verified_part_key END WHERE server_id=? AND id=?`, status, message, nextAt, finishedAt, status, status, status, serverID, id)
	return err
}

func (d *DB) RetryUpload(serverID string, id int64, libraries []string, allowMaintenance bool) (bool, error) {
	clauses := []string{"server_id=?", "id=?", "status IN ('failed','retry')", "scan_verified=1"}
	if !allowMaintenance {
		clauses = append(clauses, "kind='upload'")
	}

	args := []any{serverID, id}
	appendUploadLibraries(&clauses, &args, libraries)
	res, err := d.sql.Exec("UPDATE upload_jobs SET status='queued',next_at=0,finished_at=0,attempts=0,error='',history_hidden=0 WHERE "+strings.Join(clauses, " AND "), args...)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (d *DB) RecoverUploads(serverID string) error {
	_, err := d.sql.Exec(`UPDATE upload_jobs SET status='retry' WHERE server_id=? AND status='uploading'`, serverID)
	return err
}

func (d *DB) DeferUploadAccount(serverID string, id int64, pool string, message string, nextAt int64) error {
	_, err := d.sql.Exec(`UPDATE upload_jobs SET status='retry',error=?,next_at=?,account_wait=?,finished_at=0,attempts=MAX(0,attempts-1) WHERE server_id=? AND id=?`, message, nextAt, pool, serverID, id)
	return err
}

func (d *DB) InvalidateUpload(serverID string, id int64, message string) error {
	_, err := d.sql.Exec(`UPDATE upload_jobs SET status='failed',scan_verified=0,analysis_verified=0,verified_part_key='',error=?,finished_at=? WHERE server_id=? AND id=?`, message, time.Now().Unix(), serverID, id)
	return err
}

func readUploadRows(rows *sql.Rows, err error) ([]UploadJob, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []UploadJob{}
	for rows.Next() {
		job, err := uploadRow(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, job)
	}
	return result, rows.Err()
}

func appendUploadLibraries(clauses *[]string, args *[]any, libraries []string) {
	allowed := make([]string, 0, len(libraries))
	for _, library := range libraries {
		if library == "*" {
			return
		}
		allowed = append(allowed, strings.ToLower(library))
	}
	appendInClause(clauses, args, "LOWER(library)", allowed)
}

type UploadFilters struct {
	Search, Title, Path, Status, Kind, Sort, ItemKey string
	IncludeHidden                                    bool
	Finished                                         bool
	Since                                            int64
	Libraries                                        []string
}

func uploadQuery(serverID string, filters UploadFilters) (string, []any, string) {
	clauses := []string{"server_id=?"}
	args := []any{serverID}
	if !filters.IncludeHidden {
		clauses = append(clauses, "history_hidden=0")
	}
	if filters.ItemKey != "" {
		clauses = append(clauses, "item_key=?")
		args = append(args, filters.ItemKey)
	}
	appendUploadLibraries(&clauses, &args, filters.Libraries)
	if filters.Search != "" {
		clauses = append(clauses, "(instr(LOWER(title),LOWER(?))>0 OR instr(LOWER(source_path),LOWER(?))>0 OR instr(LOWER(library),LOWER(?))>0)")
		args = append(args, filters.Search, filters.Search, filters.Search)
	}
	appendColumnText(&clauses, &args, "title", filters.Title)
	appendColumnText(&clauses, &args, "source_path", filters.Path)
	if filters.Since > 0 {
		clauses = append(clauses, "created_at>=?")
		args = append(args, filters.Since)
	}
	if filters.Finished {
		clauses = append(clauses, "finished_at>0")
	}
	if filters.Status != "" {
		appendInClause(&clauses, &args, "status", strings.Split(filters.Status, ","))
	}
	if filters.Kind != "" {
		appendInClause(&clauses, &args, "kind", strings.Split(filters.Kind, ","))
	}
	where := strings.Join(clauses, " AND ")
	order := "id DESC"
	switch filters.Sort {
	case "kind_asc":
		order = "kind ASC,id DESC"
	case "kind_desc":
		order = "kind DESC,id DESC"
	case "title_asc":
		order = "LOWER(title) ASC,id DESC"
	case "title_desc":
		order = "LOWER(title) DESC,id DESC"
	case "path_asc":
		order = "LOWER(source_path) ASC,id DESC"
	case "path_desc":
		order = "LOWER(source_path) DESC,id DESC"
	case "status_asc":
		order = "status ASC,id DESC"
	case "status_desc":
		order = "status DESC,id DESC"
	case "size_asc":
		order = "bytes ASC,id DESC"
	case "size_desc":
		order = "bytes DESC,id DESC"
	case "created_asc":
		order = "created_at ASC,id ASC"
	case "created_desc":
		order = "created_at DESC,id DESC"
	case "finished_asc":
		order = "finished_at ASC,id ASC"
	case "finished_desc":
		order = "finished_at DESC,id DESC"
	}
	return where, args, order
}

func (d *DB) UploadJobs(serverID string, page, pageSize int, filters UploadFilters) ([]UploadJob, int, error) {
	page, pageSize = clampPagination(page, pageSize)
	where, args, order := uploadQuery(serverID, filters)
	var total int
	if err := d.sql.QueryRow("SELECT COUNT(*) FROM upload_jobs WHERE "+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := d.sql.Query("SELECT "+uploadColumns+" FROM upload_jobs WHERE "+where+" ORDER BY "+order+" LIMIT ? OFFSET ?", append(args, pageSize, (page-1)*pageSize)...)
	result, err := readUploadRows(rows, err)
	return result, total, err
}

// Export streams the entire filtered result without pagination or a large slice.
func (d *DB) WalkUploads(ctx context.Context, serverID string, filters UploadFilters, visit func(UploadJob) error) error {
	where, args, order := uploadQuery(serverID, filters)
	rows, err := d.sql.QueryContext(ctx, "SELECT "+uploadColumns+" FROM upload_jobs WHERE "+where+" ORDER BY "+order, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		job, err := uploadRow(rows)
		if err != nil {
			return err
		}
		if err := visit(job); err != nil {
			return err
		}
	}
	return rows.Err()
}

func (d *DB) UploadSummary(serverID string) UploadSummary {
	var s UploadSummary
	_ = d.sql.QueryRow(`SELECT COUNT(*) FILTER(WHERE status='queued' AND next_at>unixepoch()),
 COUNT(*) FILTER(WHERE status='queued' AND next_at<=unixepoch()),
 COUNT(*) FILTER(WHERE status='failed' AND NOT EXISTS(SELECT 1 FROM upload_jobs n WHERE n.server_id=upload_jobs.server_id AND n.item_key=upload_jobs.item_key AND n.source_path=upload_jobs.source_path AND n.id>upload_jobs.id)),
 COUNT(*) FILTER(WHERE status='waiting_scan'), COUNT(*) FILTER(WHERE status IN ('queued','retry')),
		COUNT(*) FILTER(WHERE status='uploading'), COUNT(*) FILTER(WHERE status='failed' AND history_hidden=0), COUNT(*) FILTER(WHERE status='uploaded' AND history_hidden=0),
		COALESCE(SUM(bytes) FILTER(WHERE status IN ('waiting_scan','queued','retry','uploading')),0)
		FROM upload_jobs WHERE server_id=? AND history_hidden=0`, serverID).Scan(&s.Aging, &s.Ready, &s.Intervention, &s.Waiting, &s.Pending, &s.Active, &s.Failed, &s.Completed, &s.Bytes)
	return s
}

func (d *DB) PruneUploads(serverID string, before int64) {
	_, _ = d.sql.Exec(`UPDATE upload_jobs SET history_hidden=1 WHERE server_id=? AND history_hidden=0 AND finished_at>0 AND finished_at<?`, serverID, before)
}

type RateLease struct {
	Baseline int64
	Applied  int64
	Pending  int64
}

func (d *DB) GetRateLease(serverID, key string) (*RateLease, error) {
	var lease RateLease
	err := d.sql.QueryRow("SELECT baseline,applied,pending FROM upload_rate_leases WHERE server_id=? AND client_key=?", serverID, key).Scan(&lease.Baseline, &lease.Applied, &lease.Pending)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return &lease, err
}

func (d *DB) SaveRateLease(serverID, key string, baseline, applied, pending int64) error {
	_, err := d.sql.Exec(`INSERT INTO upload_rate_leases(server_id,client_key,baseline,applied,pending) VALUES(?,?,?,?,?)
		ON CONFLICT(server_id,client_key) DO UPDATE SET baseline=excluded.baseline,applied=excluded.applied,pending=excluded.pending`, serverID, key, baseline, applied, pending)
	return err
}

func (d *DB) ClearRateLease(serverID, key string) error {
	_, err := d.sql.Exec("DELETE FROM upload_rate_leases WHERE server_id=? AND client_key=?", serverID, key)
	return err
}

func (d *DB) HasUploadVersion(server, path, identity string) (bool, error) {
	var found bool
	err := d.sql.QueryRow("SELECT EXISTS(SELECT 1 FROM upload_jobs WHERE server_id=? AND source_path=? AND identity=?)", server, path, identity).Scan(&found)
	return found, err
}

// VerifiedReplacement checks only the most recent job for this exact path.
func (d *DB) VerifiedReplacement(serverID, path string, size, after int64) bool {
	var ok bool
	err := d.sql.QueryRow(`SELECT status='uploaded' AND bytes=? AND finished_at>=? AND scan_verified=1
 AND analysis_verified=1 AND verified_part_key<>'' AND json_array_length(evidence_json)>0
 FROM upload_jobs WHERE server_id=? AND kind='upload' AND source_path=? ORDER BY id DESC LIMIT 1`, size, after, serverID, path).Scan(&ok)
	return err == nil && ok
}
