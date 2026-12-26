package db

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
)

const (
	// Transfer retries already passed the scan gate. An Arr queue entry may
	// describe a future replacement while Plex still points at a cloud file.
	sqlWaitingUpload = `item_key IN (SELECT item_key FROM upload_jobs WHERE server_id=?
        AND kind='upload' AND status='waiting_scan')`
	sqlHasDurablePub = `EXISTS (SELECT 1 FROM analysis_progress ap WHERE ap.server_id=items.server_id
		AND ap.item_key=items.item_key AND (COALESCE(json_extract(ap.state, '$.caps.previews.published_at'), 0) > 0
		OR COALESCE(json_extract(ap.state, '$.caps.previews.pending_job_id'), '') <> ''))`
)

func buildLibraryOrderClause(priority []string, args *[]any) string {
	if len(priority) == 0 {
		return ""
	}
	cases := make([]string, 0, len(priority))
	for i, l := range priority {
		cases = append(cases, fmt.Sprintf("WHEN ? THEN %d", i))
		*args = append(*args, l)
	}
	return "CASE library " + strings.Join(cases, " ") + " ELSE 999 END ASC, "
}

func (d *DB) PickNextItem(serverID string, cfg config.ScannerConfig) (*MediaItem, error) {
	it, _, err := d.PickNextItemForClass(serverID, cfg, "publication")
	return it, err
}

func (d *DB) PickNextFittingItem(serverID string, cfg config.ScannerConfig, maxBytes int64) (*MediaItem, error) {
	if maxBytes <= 0 {
		return nil, nil
	}
	it, _, err := d.pickDueItem(serverID, cfg, "scan", maxBytes)
	return it, err
}

// Prefer imports that can free space. Alternate publication and scan work
// within that backlog before spending a slot on the rest of the catalog.
func (d *DB) PickNextItemForClass(serverID string, cfg config.ScannerConfig, preferClass string) (*MediaItem, string, error) {
	return d.pickDueItem(serverID, cfg, preferClass, 0)
}

func (d *DB) pickDueItem(serverID string, cfg config.ScannerConfig, preferClass string, maxBytes int64) (*MediaItem, string, error) {
	if preferClass != "scan" {
		preferClass = "publication"
	}
	if len(cfg.EnabledLibraries) == 0 {
		return nil, "", nil
	}
	clauses := []string{"server_id=?", "skipped=0", "next_retry_at<=?"}
	args := []any{serverID, time.Now().Unix()}
	appendInClause(&clauses, &args, "library", cfg.EnabledLibraries)
	if maxBytes > 0 {
		clauses = append(clauses, "bytes<=?")
		args = append(args, maxBytes)
	}
	// A completed item only needs another inspection if this worker can
	// actually lock and release a waiting upload.
	states := "status IN ('pending','retry')"
	if !cfg.DryRun && cfg.Uploads != nil && cfg.Uploads.Enabled {
		states = "status IN ('pending','retry','complete')"
	}
	for _, local := range []bool{true, false} {
		where := strings.Join(clauses, " AND ")
		bind := append([]any{}, args...)
		order := ""
		if local {
			where += " AND " + states + " AND " + sqlWaitingUpload
			bind = append(bind, serverID)
			order = "CASE WHEN COALESCE(json_array_length(missing_json),0)=0 THEN 0 ELSE 1 END, "
		} else {
			where += " AND status IN ('pending','retry')"
		}
		order += "CASE WHEN pick_class=? THEN 0 ELSE 1 END, "
		bind = append(bind, preferClass)
		if local {
			order += "json_array_length(missing_json), "
		}
		order += `CASE WHEN priority_pos>0 THEN 0 ELSE 1 END, priority_pos,
            CASE WHEN pick_class='publication' OR status='retry' THEN next_retry_at ELSE 0 END,
            CASE WHEN pick_class='publication' OR status='retry' THEN updated_at ELSE 0 END, `
		order += buildLibraryOrderClause(cfg.LibraryPriority, &bind) + buildItemOrder(cfg.OrderStrategy)
		query := fmt.Sprintf(`SELECT %s, CASE WHEN %s THEN 'publication' ELSE 'scan' END AS pick_class
            FROM items WHERE %s ORDER BY %s, next_retry_at, updated_at, item_key LIMIT 1`,
			itemSelectCols, sqlHasDurablePub, where, order)
		var pickedClass string
		it, err := scanMediaItem(d.sql.QueryRow(query, bind...), &pickedClass)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, "", err
		}
		return &it, pickedClass, nil
	}
	return nil, "", nil
}
