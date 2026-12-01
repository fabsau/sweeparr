package db

import (
	"database/sql"
	"strings"
	"time"
)

type UploadJob struct {
	ID         int64  `json:"id"`
	ItemKey    string `json:"item_key,omitempty"`
	Kind       string `json:"kind"`
	Title      string `json:"title"`
	Library    string `json:"library"`
	Path       string `json:"path"`
	Identity   string `json:"-"`
	Status     string `json:"status"`
	Bytes      int64  `json:"bytes"`
	Attempts   int    `json:"attempts"`
	NextAt     int64  `json:"next_at,omitempty"`
	FinishedAt int64  `json:"finished_at,omitempty"`
	Error      string `json:"error,omitempty"`
	CreatedAt  int64  `json:"created_at"`
	CanRetry   bool   `json:"can_retry"`
}

type UploadSummary struct {
	Waiting   int   `json:"waiting"`
	Pending   int   `json:"pending"`
	Active    int   `json:"active"`
	Failed    int   `json:"failed"`
	Completed int   `json:"completed"`
	Bytes     int64 `json:"pending_bytes"`
}

const uploadColumns = "id,item_key,kind,title,library,source_path,identity,status,bytes,attempts,next_at,finished_at,error,created_at,scan_verified"

func uploadRow(row interface{ Scan(...any) error }) (UploadJob, error) {
	var j UploadJob
	err := row.Scan(&j.ID, &j.ItemKey, &j.Kind, &j.Title, &j.Library, &j.Path, &j.Identity, &j.Status, &j.Bytes, &j.Attempts, &j.NextAt, &j.FinishedAt, &j.Error, &j.CreatedAt, &j.CanRetry)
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
	return n > 0, err
}

func (d *DB) QueueUploadMaintenance(serverID, name, kind, slot string) (bool, error) {
	res, err := d.sql.Exec(`INSERT INTO upload_jobs(server_id,item_key,kind,title,library,source_path,identity,status,scan_verified,bytes,created_at)
		SELECT ?,?,?,?,?,?,?,'queued',1,0,? WHERE NOT EXISTS (
			SELECT 1 FROM upload_jobs WHERE server_id=? AND kind=? AND item_key=? AND status IN ('queued','uploading','retry')
		) ON CONFLICT(server_id,source_path,identity) DO NOTHING`,
		serverID, name, kind, name, "", "maintenance:"+name, slot, time.Now().Unix(), serverID, kind, name)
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

func (d *DB) SetUploadScanReady(serverID string, id int64) error {
	_, err := d.sql.Exec(`UPDATE upload_jobs SET status='queued',scan_verified=1 WHERE server_id=? AND id=? AND status='waiting_scan'`, serverID, id)
	return err
}

func (d *DB) AcquireUpload(serverID string) (UploadJob, error) {
	return uploadRow(d.sql.QueryRow(`UPDATE upload_jobs SET status='uploading', attempts=attempts+1
		WHERE id=(SELECT id FROM upload_jobs WHERE server_id=? AND status IN ('queued','retry') AND next_at<=? ORDER BY id LIMIT 1)
		RETURNING `+uploadColumns, serverID, time.Now().Unix()))
}

func (d *DB) UpdateUpload(serverID string, id int64, status, message string, nextAt int64) error {
	finishedAt := int64(0)
	if status == "uploaded" || status == "failed" {
		finishedAt = time.Now().Unix()
	}
	_, err := d.sql.Exec(`UPDATE upload_jobs SET status=?,error=?,next_at=?,finished_at=? WHERE server_id=? AND id=?`, status, message, nextAt, finishedAt, serverID, id)
	return err
}

func (d *DB) RetryUpload(serverID string, id int64, libraries []string, allowMaintenance bool) (bool, error) {
	clauses := []string{"server_id=?", "id=?", "status IN ('failed','retry')", "scan_verified=1"}
	if !allowMaintenance {
		clauses = append(clauses, "kind='upload'")
	}

	args := []any{serverID, id}
	appendUploadLibraries(&clauses, &args, libraries)
	res, err := d.sql.Exec("UPDATE upload_jobs SET status='queued',next_at=0,finished_at=0,attempts=0,error='' WHERE "+strings.Join(clauses, " AND "), args...)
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
	Title, Path, Status, Kind, Sort string
	Finished                        bool
	Since                           int64
	Libraries                       []string
}

func (d *DB) UploadJobs(serverID string, page, pageSize int, filters UploadFilters) ([]UploadJob, int, error) {
	page, pageSize = clampPagination(page, pageSize)
	clauses := []string{"server_id=?"}
	args := []any{serverID}
	appendUploadLibraries(&clauses, &args, filters.Libraries)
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
	var total int
	if err := d.sql.QueryRow("SELECT COUNT(*) FROM upload_jobs WHERE "+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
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
	rows, err := d.sql.Query("SELECT "+uploadColumns+" FROM upload_jobs WHERE "+where+" ORDER BY "+order+" LIMIT ? OFFSET ?", append(args, pageSize, (page-1)*pageSize)...)
	result, err := readUploadRows(rows, err)
	return result, total, err
}

func (d *DB) UploadSummary(serverID string) UploadSummary {
	var s UploadSummary
	_ = d.sql.QueryRow(`SELECT COUNT(*) FILTER(WHERE status='waiting_scan'), COUNT(*) FILTER(WHERE status IN ('queued','retry')),
		COUNT(*) FILTER(WHERE status='uploading'), COUNT(*) FILTER(WHERE status='failed'), COUNT(*) FILTER(WHERE status='uploaded'),
		COALESCE(SUM(bytes) FILTER(WHERE status IN ('waiting_scan','queued','retry','uploading')),0)
		FROM upload_jobs WHERE server_id=?`, serverID).Scan(&s.Waiting, &s.Pending, &s.Active, &s.Failed, &s.Completed, &s.Bytes)
	return s
}

func (d *DB) PruneUploads(serverID string, before int64) {
	_, _ = d.sql.Exec(`DELETE FROM upload_jobs WHERE server_id=? AND finished_at>0 AND finished_at<?`, serverID, before)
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
