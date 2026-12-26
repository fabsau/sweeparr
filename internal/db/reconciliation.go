package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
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
	now := time.Now().Unix()
	// Do not touch active rclone handles or retry a destination conflict.
	res, err := d.sql.Exec(`UPDATE upload_jobs SET status='failed',error='Superseded by a newer local file',finished_at=?
 WHERE server_id=? AND source_path=? AND identity<>? AND kind='upload' AND status='waiting_scan' AND execution_json='null'`, now, server, j.Path, j.Identity)
	if err != nil {
		return err
	}
	_, err = d.sql.Exec(`UPDATE items SET status='pending',attempts=0,next_retry_at=0,last_error='' WHERE server_id=? AND item_key=? AND skipped=0 AND status IN ('exhausted','retry','complete')`, server, j.ItemKey)
	if err != nil {
		return err
	}
	// A genuine local replacement (including an equal-size swap at the same path)
	// invalidates any stale season intro batch or schedules one coalesced follow-up
	// if an operation is currently active for that season.
	superseded, _ := res.RowsAffected()
	if superseded > 0 || j.Identity != "" {
		var lib, seasonKey string
		if qErr := d.sql.QueryRow(`SELECT library, season_key FROM items WHERE server_id=? AND item_key=?`, server, j.ItemKey).Scan(&lib, &seasonKey); qErr == nil && seasonKey != "" {
			_, _ = d.sql.Exec(`
				UPDATE season_analysis_batches
				SET pending_fingerprint=?, last_change_at=?, updated_at=?
				WHERE server_id=? AND library=? AND season_key=? AND active_operation_id<>''`,
				"replaced:"+j.Identity, now, now, server, lib, seasonKey)
			_, _ = d.sql.Exec(`
				UPDATE season_analysis_batches
				SET fingerprint='', pending_fingerprint='', exhausted=0, exhausted_fingerprint='', attempts=0, next_retry_at=0, last_error='', last_change_at=?, updated_at=?
				WHERE server_id=? AND library=? AND season_key=? AND active_operation_id=''`,
				now, now, server, lib, seasonKey)
		}
	}
	return nil
}

type CapabilityAttempt struct {
	MarkerCheckedAt    int64  `json:"marker_checked_at,omitempty"`
	MarkerSeason       string `json:"marker_season,omitempty"`
	Attempts           int    `json:"attempts"`
	Requested          int64  `json:"requested"`
	Error              string `json:"error,omitempty"`
	PublishedAt        int64  `json:"published_at,omitempty"`
	PublishedJobID     string `json:"published_job_id,omitempty"`
	PublishedPartKey   string `json:"published_part_key,omitempty"`
	PublishedFilePath  string `json:"published_file_path,omitempty"`
	PublishedIdentity  string `json:"published_identity,omitempty"`
	AnalyzeAttemptedAt int64  `json:"analyze_attempted_at,omitempty"`
	PendingJobID       string `json:"pending_job_id,omitempty"`
	PendingServerID    string `json:"pending_server_id,omitempty"`
	PendingPartKey     string `json:"pending_part_key,omitempty"`
	PendingFilePath    string `json:"pending_file_path,omitempty"`
	PendingIdentity    string `json:"pending_identity,omitempty"`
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

// parseIdentityMtimeSec extracts the Unix-seconds mtime from a sweeparr upload
// identity ("dev:ino:size:mtime_ns"). Returns (0, false) for malformed values.
func parseIdentityMtimeSec(identity string) (int64, bool) {
	parts := strings.Split(identity, ":")
	if len(parts) != 4 {
		return 0, false
	}
	ns, err := strconv.ParseInt(parts[3], 10, 64)
	if err != nil || ns <= 0 {
		return 0, false
	}
	return ns / 1_000_000_000, true
}

// ReconcileFutureUploadAges caps NextAt ONLY on existing untouched upload jobs
// whose file identity confirms a future mtime (mtime > created_at) and whose
// next_at reflects that future mtime-derived deadline. Preserves deliberate
// schedules on past-mtime files, retries, account quota holds, and malformed identities.
func (d *DB) ReconcileFutureUploadAges(server string, minAgeSeconds int) (int, error) {
	if minAgeSeconds < 0 {
		minAgeSeconds = 0
	}
	rows, err := d.sql.Query(`SELECT id, identity, created_at, next_at FROM upload_jobs
 WHERE server_id=? AND kind='upload' AND status IN ('queued','waiting_scan')
 AND attempts=0 AND account_wait='' AND created_at>0 AND next_at > created_at + ?`,
		server, minAgeSeconds)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	type fixRow struct {
		id         int64
		origNextAt int64
		nextAt     int64
	}
	var fixes []fixRow
	for rows.Next() {
		var id, createdAt, nextAt int64
		var identity string
		if rows.Scan(&id, &identity, &createdAt, &nextAt) != nil {
			continue
		}
		mtimeSec, ok := parseIdentityMtimeSec(identity)
		if !ok || mtimeSec <= createdAt {
			continue
		}
		// Require exact mtime-derived deadline so deliberate holds (even +30s) are never shortened.
		expected := mtimeSec + int64(minAgeSeconds)
		if nextAt != expected {
			continue
		}
		fixes = append(fixes, fixRow{id: id, origNextAt: nextAt, nextAt: createdAt + int64(minAgeSeconds)})
	}
	_ = rows.Close()
	updated := 0
	for _, f := range fixes {
		res, err := d.sql.Exec(`UPDATE upload_jobs SET next_at=? WHERE server_id=? AND id=? AND next_at=? AND attempts=0 AND account_wait='' AND status IN ('queued','waiting_scan')`, f.nextAt, server, f.id, f.origNextAt)
		if err != nil {
			return updated, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			updated++
		}
	}
	return updated, nil
}

// ReconcileWaitingChapterItems queues exhausted waiting-upload items for a
// single bounded exact re-inspection (without resetting retry budgets,
// analysis_progress, season batches, or upload verification flags) when either:
//  1. Their persisted upload receipt says chapters=verified while items.miss_chapters=1
//     (contradictory state left by earlier unchecked writes), or
//  2. They are single-part MP4/M4V/MOV files missing only chapters that have not
//     yet been evaluated by the bounded MP4 container inspector.
func (d *DB) ReconcileWaitingChapterItems(server string) (int, error) {
	res, err := d.sql.Exec(`UPDATE items SET status='pending', next_retry_at=0
 WHERE server_id=? AND status='exhausted' AND skipped=0 AND miss_chapters=1
 AND EXISTS(
   SELECT 1 FROM upload_jobs u
   WHERE u.server_id=items.server_id AND u.item_key=items.item_key AND u.status='waiting_scan'
   AND (
     u.evidence_json LIKE '%"name":"chapters","state":"verified"%'
     OR (
       items.missing_json='["chapters"]'
       AND (
         lower(u.source_path) LIKE '%.mp4'
         OR lower(u.source_path) LIKE '%.m4v'
         OR lower(u.source_path) LIKE '%.mov'
       )
       AND NOT EXISTS(
         SELECT 1 FROM chapterless_parts c
         WHERE c.server_id=items.server_id AND c.item_key=items.item_key
       )
     )
   )
 )`, server)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// RecheckParkedImports revisits exhausted waiting-upload imports at most once per
// 24 hours without resetting their attempt count, so Plex-resolved items complete
// in a single pass and unresolved items re-park cleanly without burning 3 retries.
func (d *DB) RecheckParkedImports(server string, now int64) error {
	_, err := d.sql.Exec(`UPDATE items SET status='pending',next_retry_at=0
 WHERE server_id=? AND status='exhausted' AND skipped=0
 AND item_key IN (SELECT item_key FROM upload_jobs WHERE server_id=? AND kind='upload' AND status='waiting_scan')
 AND NOT EXISTS(SELECT 1 FROM scan_history h WHERE h.server_id=items.server_id AND h.item_key=items.item_key AND h.status='exhausted' AND h.finished_at>?)`, server, server, now-24*3600)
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
		if len(i.FileParts) > 0 && slices.Contains(i.Missing, "chapters") {
			keys = append(keys, i.Key)
		}
	}
	if len(keys) == 0 {
		return
	}
	raw, _ := json.Marshal(keys)
	chapterless := map[string]string{}
	if rows, err := d.sql.Query("SELECT item_key,parts_json FROM chapterless_parts WHERE server_id=? AND item_key IN (SELECT value FROM json_each(?))", server, string(raw)); err == nil {
		defer rows.Close()
		for rows.Next() {
			var key, parts string
			if rows.Scan(&key, &parts) == nil {
				chapterless[key] = parts
			}
		}
	}
	// Preserve previously verified chapter state for unchanged exact parts when a
	// bulk catalog refresh could not decode filter-only chapter images. Never
	// transfer evidence across changed parts or when chapter boundaries vanished.
	verifiedParts := map[string]string{}
	if rows, err := d.sql.Query("SELECT item_key,file_parts_json FROM items WHERE server_id=? AND miss_chapters=0 AND item_key IN (SELECT value FROM json_each(?)) AND NOT EXISTS(SELECT 1 FROM chapterless_parts c WHERE c.server_id=items.server_id AND c.item_key=items.item_key)", server, string(raw)); err == nil {
		defer rows.Close()
		for rows.Next() {
			var key, parts string
			if rows.Scan(&key, &parts) == nil {
				verifiedParts[key] = parts
			}
		}
	}
	for i := range items {
		b, _ := json.Marshal(items[i].FileParts)
		partsJSON := string(b)
		if !items[i].HasChapterBoundaries && len(items[i].FileParts) == 1 {
			if saved, ok := chapterless[items[i].Key]; ok && partsJSON == saved {
				items[i].Missing = slices.DeleteFunc(items[i].Missing, func(s string) bool { return s == "chapters" })
				continue
			}
		}
		if items[i].HasChapterBoundaries {
			if saved, ok := verifiedParts[items[i].Key]; ok && partsJSON == saved {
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

// CatalogProgress reads one page at a time. Never project a prior local result
// onto an incoming file awaiting its own exact scan.
func (d *DB) CatalogProgress(server string, keys []string) (map[string]AnalysisProgress, error) {
	raw, err := json.Marshal(keys)
	if err != nil {
		return nil, err
	}
	rows, err := d.sql.Query(`SELECT item_key,state FROM analysis_progress WHERE server_id=? AND item_key IN (SELECT value FROM json_each(?))
 AND NOT EXISTS (SELECT 1 FROM upload_jobs u WHERE u.server_id=analysis_progress.server_id AND u.item_key=analysis_progress.item_key AND u.kind='upload' AND u.status='waiting_scan')`, server, string(raw))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := map[string]AnalysisProgress{}
	for rows.Next() {
		var key, state string
		if err := rows.Scan(&key, &state); err != nil {
			return nil, err
		}
		var progress AnalysisProgress
		if err := json.Unmarshal([]byte(state), &progress); err != nil {
			return nil, err
		}
		result[key] = progress
	}
	return result, rows.Err()
}
