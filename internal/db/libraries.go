package db

import (
	"encoding/json"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
)

const removedLibrary = "Library removed from the scan catalog"

// Save the selection and retire its obsolete catalog state together. History,
// transfer receipts, active handles and the server's heavy slot survive removal.
// A nil list of sections means a local settings change, not an empty Plex server.
func (d *DB) ReconcileLibraries(server string, cfg config.ScannerConfig, sections []string, empty map[string]bool) (int64, error) {
	keep := make([]string, 0, len(cfg.EnabledLibraries))
	for _, title := range cfg.EnabledLibraries {
		if !empty[title] {
			keep = append(keep, title)
		}
	}
	names, _ := json.Marshal(keep)
	data, err := json.Marshal(cfg)
	if err != nil {
		return 0, err
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err = tx.Exec("UPDATE servers SET config_json=? WHERE id=?", string(data), server); err != nil {
		return 0, err
	}
	const retired = `server_id=? AND library NOT IN (SELECT value FROM json_each(?))`
	if sections != nil {
		live, _ := json.Marshal(sections)
		if _, err = tx.Exec("DELETE FROM library_prefs WHERE "+retired, server, string(live)); err != nil {
			return 0, err
		}
	}
	// Never abandon a transfer with a durable remote execution. Unstarted
	// jobs can be observed again only through the usual exact import checks.
	if _, err = tx.Exec(`UPDATE upload_jobs SET status='failed',error=?,finished_at=?,
        scan_verified=0,analysis_verified=0,verified_part_key='',account_wait=''
        WHERE kind='upload' AND status IN ('waiting_scan','queued','retry') AND execution_json='null'
        AND library<>'' AND `+retired, removedLibrary, time.Now().Unix(), server, string(names)); err != nil {
		return 0, err
	}
	if _, err = tx.Exec(`UPDATE arr_items SET plex_item_key='' WHERE server_id=? AND plex_item_key IN
        (SELECT item_key FROM items WHERE `+retired+")", server, server, string(names)); err != nil {
		return 0, err
	}
	if _, err = tx.Exec("DELETE FROM season_analysis_batches WHERE "+retired, server, string(names)); err != nil {
		return 0, err
	}
	// analysis_progress and chapterless_parts cascade with their parent.
	res, err := tx.Exec("DELETE FROM items WHERE "+retired, server, string(names))
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

func (d *DB) restoreLibraryUpload(serverID string, j UploadJob) (bool, error) {
	if j.Kind == "upload" && (j.Status == "waiting_scan" || j.Status == "queued") {
		res, err := d.sql.Exec(`UPDATE upload_jobs SET status=?,scan_verified=?,finished_at=0,error='',next_at=?,item_key=?,library=?,title=?,evidence_json='[]'
        WHERE server_id=? AND source_path=? AND identity=? AND kind='upload' AND status='failed' AND execution_json='null' AND error=?`,
			j.Status, j.Status == "queued", j.NextAt, j.ItemKey, j.Library, j.Title, serverID, j.Path, j.Identity, removedLibrary)
		if err != nil {
			return false, err
		}
		if count, e := res.RowsAffected(); e != nil || count > 0 {
			return count > 0, e
		}
	}
	return false, nil
}
