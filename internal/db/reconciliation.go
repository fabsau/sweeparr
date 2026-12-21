package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"
)

// An advisory lock alone cannot detect another process writing through a
// different mount. Observe the same version twice before accepting it.
func (d *DB) StableImport(server, path, identity string, now, interval int64) (bool, error) {
	var since int64
	err := d.sql.QueryRow(`SELECT observed_at FROM import_observations WHERE server_id=? AND path=? AND identity=?`, server, path, identity).Scan(&since)
	if err == nil {
		return interval >= 5 && now-since >= interval, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	_, err = d.sql.Exec(`INSERT INTO import_observations VALUES (?,?,?,?) ON CONFLICT(server_id,path) DO UPDATE SET identity=excluded.identity,observed_at=excluded.observed_at WHERE identity<>excluded.identity`, server, path, identity, now)
	return false, err
}

func (d *DB) ReconcileVersion(server string, j UploadJob) error {
	// Do not touch active rclone handles or retry a destination conflict.
	_, err := d.sql.Exec(`UPDATE upload_jobs SET status='failed',error='Superseded by a newer local file',finished_at=?
 WHERE server_id=? AND source_path=? AND identity<>? AND kind='upload' AND status='waiting_scan' AND execution_json='null'`, time.Now().Unix(), server, j.Path, j.Identity)
	if err != nil {
		return err
	}
	_, err = d.sql.Exec(`UPDATE items SET status='pending',attempts=0,next_retry_at=0,last_error='' WHERE server_id=? AND item_key=? AND skipped=0 AND status IN ('exhausted','retry','complete')`, server, j.ItemKey)
	return err
}

type CapabilityAttempt struct {
	Attempts           int    `json:"attempts"`
	Requested          int64  `json:"requested"`
	Error              string `json:"error,omitempty"`
	PublishedAt        int64  `json:"published_at,omitempty"`
	PublishedJobID     string `json:"published_job_id,omitempty"`
	PublishedPartKey   string `json:"published_part_key,omitempty"`
	PublishedFilePath  string `json:"published_file_path,omitempty"`
	PublishedIdentity  string `json:"published_identity,omitempty"`
	AnalyzeAttemptedAt int64  `json:"analyze_attempted_at,omitempty"`
}
type AnalysisProgress struct {
	Version string                       `json:"version"`
	Caps    map[string]CapabilityAttempt `json:"caps"`
}

func (d *DB) AnalysisProgress(server, key, version string) (AnalysisProgress, error) {
	var raw string
	var p AnalysisProgress
	err := d.sql.QueryRow("SELECT state FROM analysis_progress WHERE server_id=? AND item_key=?", server, key).Scan(&raw)
	if err == nil {
		err = json.Unmarshal([]byte(raw), &p)
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return p, err
	}
	if p.Version != version || p.Caps == nil {
		p = AnalysisProgress{Version: version, Caps: map[string]CapabilityAttempt{}}
	}
	return p, nil
}
func (d *DB) SaveAnalysisProgress(server, key string, p AnalysisProgress) error {
	if len(p.Caps) == 0 {
		_, err := d.sql.Exec("DELETE FROM analysis_progress WHERE server_id=? AND item_key=?", server, key)
		return err
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	_, err = d.sql.Exec("INSERT INTO analysis_progress VALUES (?,?,?) ON CONFLICT(server_id,item_key) DO UPDATE SET state=excluded.state", server, key, string(raw))
	return err
}

func (d *DB) ImportRatingKeys(server, library string, paths map[string]bool) ([]string, error) {
	raw, err := json.Marshal(paths)
	if err != nil {
		return nil, err
	}
	return d.queryItemKeys(`SELECT DISTINCT i.rating_key FROM items i,json_each(i.file_parts_json) p
 WHERE i.server_id=? AND i.library=? AND i.skipped=0 AND json_extract(p.value,'$.path') IN (SELECT key FROM json_each(?)) LIMIT 500`, server, library, string(raw))
}

// Revisit parked imports when Plex might have produced new results. Preserve
// the normal scan limit, with at most one recovery cycle per six hours.
func (d *DB) RecheckParkedImports(server string, now int64) error {
	_, err := d.sql.Exec(`UPDATE items SET status='pending',attempts=0,next_retry_at=0,last_error=''
 WHERE server_id=? AND status='exhausted' AND skipped=0
 AND EXISTS(SELECT 1 FROM upload_jobs u WHERE u.server_id=items.server_id AND u.item_key=items.item_key AND u.status='waiting_scan')
 AND NOT EXISTS(SELECT 1 FROM scan_history h WHERE h.server_id=items.server_id AND h.item_key=items.item_key AND h.status='exhausted' AND h.finished_at>?)`, server, now-6*3600)
	return err
}
func (d *DB) RememberChapterless(server string, item MediaItem) error {
	b, err := json.Marshal(item.FileParts)
	if err != nil {
		return err
	}
	_, err = d.sql.Exec("INSERT INTO chapterless_parts VALUES(?,?,?) ON CONFLICT(server_id,item_key) DO UPDATE SET parts_json=excluded.parts_json", server, item.Key, string(b))
	return err
}
func (d *DB) ApplyChapterEvidence(server string, items []MediaItem) {
	keys := make([]string, 0, len(items))
	for _, i := range items {
		if len(i.FileParts) == 1 && slices.Contains(i.Missing, "chapters") {
			keys = append(keys, i.Key)
		}
	}
	if len(keys) == 0 {
		return
	}
	raw, _ := json.Marshal(keys)
	rows, err := d.sql.Query("SELECT item_key,parts_json FROM chapterless_parts WHERE server_id=? AND item_key IN (SELECT value FROM json_each(?))", server, string(raw))
	if err != nil {
		return
	}
	defer rows.Close()
	seen := map[string]string{}
	for rows.Next() {
		var key, parts string
		if rows.Scan(&key, &parts) == nil {
			seen[key] = parts
		}
	}
	for i := range items {
		if saved, ok := seen[items[i].Key]; ok {
			b, _ := json.Marshal(items[i].FileParts)
			if string(b) == saved {
				items[i].Missing = slices.DeleteFunc(items[i].Missing, func(s string) bool { return s == "chapters" })
			}
		}
	}
}

type CapabilityReport struct {
	Name      string `json:"name"`
	State     string `json:"state"`
	Checked   int64  `json:"checked"`
	Verified  int64  `json:"verified"`
	Requested int64  `json:"requested"`
	Attempts  int    `json:"attempts"`
	Error     string `json:"error"`
	Next      int64  `json:"next"`
}

func (d *DB) SaveCapabilityReports(server string, j UploadJob, reports []CapabilityReport) error {
	data, err := json.Marshal(reports)
	if err != nil {
		return err
	}
	_, err = d.sql.Exec("UPDATE upload_jobs SET evidence_json=? WHERE server_id=? AND id=? AND identity=? AND item_key=?", string(data), server, j.ID, j.Identity, j.ItemKey)
	return err
}
