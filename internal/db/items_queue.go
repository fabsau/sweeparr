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
	sqlWaitingUpload = `EXISTS (SELECT 1 FROM upload_jobs WHERE upload_jobs.server_id=items.server_id
		AND upload_jobs.item_key=items.item_key AND upload_jobs.kind='upload' AND upload_jobs.status IN ('waiting_scan','retry'))`
	sqlInArrQueue = `EXISTS (SELECT 1 FROM arr_items a WHERE a.server_id=items.server_id
		AND a.plex_item_key=items.item_key AND a.in_queue=1)`
	sqlLocalPriority = "(" + sqlWaitingUpload + " OR " + sqlInArrQueue + ")"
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

// PickNextItem selects the next due item preferring durable publication/recovery
// checks first. Use PickNextItemForClass for bounded fair alternation between
// publication checks and normal/retrying scans.
func (d *DB) PickNextItem(serverID string, cfg config.ScannerConfig) (*MediaItem, error) {
	it, _, err := d.PickNextItemForClass(serverID, cfg, "publication")
	return it, err
}

// PickNextFittingItem returns the highest-priority runnable item whose size fits
// within maxBytes (for bounded fairness when the head item exceeds remaining Drive budget).
func (d *DB) PickNextFittingItem(serverID string, cfg config.ScannerConfig, maxBytes int64) (*MediaItem, error) {
	if maxBytes <= 0 {
		return nil, nil
	}
	now := time.Now().Unix()
	clauses := []string{"server_id=?", "skipped=0", "status IN ('pending','retry')", "next_retry_at <= ?", "bytes <= ?"}
	args := []any{serverID, now, maxBytes}
	appendInClause(&clauses, &args, "library", cfg.EnabledLibraries)
	libOrder := buildLibraryOrderClause(cfg.LibraryPriority, &args)
	stratOrder := buildItemOrder(cfg.OrderStrategy)
	q := fmt.Sprintf(`SELECT %s FROM items WHERE %s ORDER BY
		CASE WHEN %s THEN 0 WHEN priority_pos > 0 THEN 1 ELSE 2 END ASC,
		CASE WHEN priority_pos > 0 THEN 0 ELSE 1 END ASC,
		priority_pos ASC,
		CASE WHEN %s THEN json_array_length(missing_json) ELSE 999 END ASC,
		%s%s, next_retry_at ASC, updated_at ASC LIMIT 1`,
		itemSelectCols, strings.Join(clauses, " AND "), sqlLocalPriority, sqlLocalPriority, libOrder, stratOrder)
	it, err := scanMediaItem(d.sql.QueryRow(q, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &it, nil
}

// PickNextItemForClass selects the next due item from durable SQLite state
// (never display text), prioritizing local upload/download-queue items ahead of
// manual cloud priority and cloud backlog while preserving bounded fair
// alternation between "publication" (durable MPG checkpoints) and "scan" work.
func (d *DB) PickNextItemForClass(serverID string, cfg config.ScannerConfig, preferClass string) (*MediaItem, string, error) {
	now := time.Now().Unix()
	clauses := []string{"server_id=?", "skipped=0", "next_retry_at <= ?",
		"(status IN ('pending','retry') OR (status='complete' AND " + sqlWaitingUpload + "))"}
	args := []any{serverID, now}
	appendInClause(&clauses, &args, "library", cfg.EnabledLibraries)
	libOrder := buildLibraryOrderClause(cfg.LibraryPriority, &args)
	stratOrder := buildItemOrder(cfg.OrderStrategy)
	var tierExpr string
	if preferClass == "scan" {
		tierExpr = fmt.Sprintf(`CASE
			WHEN %s AND json_array_length(missing_json)=0 THEN 0
			WHEN NOT (%s) AND %s THEN 1
			WHEN NOT (%s) AND priority_pos>0 THEN 2
			WHEN NOT (%s) THEN 3
			ELSE 4 END`, sqlWaitingUpload, sqlHasDurablePub, sqlLocalPriority, sqlHasDurablePub, sqlHasDurablePub)
	} else {
		tierExpr = fmt.Sprintf(`CASE
			WHEN %s AND json_array_length(missing_json)=0 THEN 0
			WHEN %s THEN 1
			WHEN %s THEN 2
			WHEN priority_pos>0 THEN 3
			ELSE 4 END`, sqlWaitingUpload, sqlHasDurablePub, sqlLocalPriority)
	}
	query := fmt.Sprintf(`
		SELECT %s, CASE WHEN %s THEN 'publication' ELSE 'scan' END AS pick_class FROM items
		WHERE %s
		ORDER BY %s,
			CASE WHEN priority_pos>0 THEN 0 ELSE 1 END,
			priority_pos ASC,
			CASE WHEN %s THEN json_array_length(missing_json) ELSE 999 END ASC,
			CASE WHEN %s OR status='retry' THEN next_retry_at ELSE 0 END ASC,
			CASE WHEN %s OR status='retry' THEN updated_at ELSE 0 END ASC,
			%s%s,
			next_retry_at ASC, updated_at ASC
		LIMIT 1`, itemSelectCols, sqlHasDurablePub, strings.Join(clauses, " AND "), tierExpr, sqlLocalPriority, sqlHasDurablePub, sqlHasDurablePub, libOrder, stratOrder)
	var pickedClass string
	it, err := scanMediaItem(d.sql.QueryRow(query, args...), &pickedClass)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	return &it, pickedClass, nil
}
