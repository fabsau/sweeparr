package db

import (
	"context"
	"encoding/json"
	"strings"
)

// ActivityRow is one schedulable operation, not a second media catalog. Analysis
// and transfer records retain their own identities and their own safe actions.
type ActivityRow struct {
	ID               string   `json:"id"`
	Operation        string   `json:"operation"`
	RecordID         int64    `json:"record_id"`
	ItemKey          string   `json:"item_key"`
	Title            string   `json:"title"`
	Library          string   `json:"library"`
	Kind             string   `json:"kind"`
	GrandparentTitle string   `json:"grandparent_title"`
	ParentTitle      string   `json:"parent_title"`
	ParentIndex      int      `json:"parent_index"`
	ItemIndex        int      `json:"item_index"`
	Status           string   `json:"status"`
	Detail           string   `json:"detail"`
	Bytes            int64    `json:"bytes"`
	Time             int64    `json:"time"`
	NextAt           int64    `json:"next_at"`
	Priority         int      `json:"priority"`
	DurationMs       int64    `json:"duration_ms"`
	Actor            string   `json:"actor"`
	Added            []string `json:"added_caps"`
	Missing          []string `json:"missing_caps"`
	CanRetry         bool     `json:"can_retry"`
}

type ActivityQuery struct {
	ItemKey                                                            string
	ActiveItem                                                         string
	History                                                            bool
	Search, Title, Actor, Status, Operation, Library, Capability, Sort string
	Since                                                              int64
	Page, PageSize                                                     int
	Libraries                                                          []string
}

type ActivityPage struct {
	Items      []ActivityRow `json:"items"`
	Total      int           `json:"total"`
	TotalPages int           `json:"total_pages"`
}

func isUnfilteredQueue(q ActivityQuery) bool {
	return !q.History && q.ItemKey == "" && q.Search == "" && q.Title == "" && q.Actor == "" &&
		q.Status == "" && q.Operation == "" && q.Library == "" && q.Capability == "" && q.Since == 0 && len(q.Libraries) == 0
}

func unfilteredQueueSQL(serverID, activeItem, analysis, transfer string, need int) (string, []any, string) {
	// Pre-limit each branch to page*pageSize before UNION ALL so large catalogs
	// never materialize and sort tens of thousands of rows just to serve 50.
	limitedAnalysis := `SELECT * FROM (SELECT * FROM (` + analysis + `) ORDER BY CASE WHEN status='active' THEN 0 WHEN priority>0 THEN 1 ELSE 2 END, CASE WHEN priority>0 THEN priority END, time DESC, id ASC LIMIT ?)`
	limitedTransfer := `SELECT * FROM (` + transfer + ` ORDER BY CASE WHEN status='uploading' THEN 0 WHEN kind='upload' THEN 1 ELSE 2 END, CASE WHEN finished_at>0 THEN finished_at ELSE created_at END DESC, id ASC LIMIT ?)`
	base := "WITH operations AS (" + limitedAnalysis + " UNION ALL " + limitedTransfer + ") "
	order := "CASE WHEN status='active' THEN 0 WHEN operation='upload' THEN 1 WHEN priority>0 THEN 2 ELSE 3 END,CASE WHEN priority>0 THEN priority END,time DESC,id ASC"
	return base + "SELECT * FROM operations", []any{activeItem, serverID, need, serverID, need}, order
}

// UNION before filtering, sorting and pagination keeps both operation types in
// one dataset. No preview limits or client-side merging can hide matching rows.
func activitySQL(serverID string, q ActivityQuery) (string, []any, string) {
	analysis := `SELECT 'analysis:'||item_key AS id,'analysis' AS operation,0 AS record_id,item_key,title,library,kind,grandparent_title,parent_title,parent_index,item_index,
 CASE WHEN item_key=? OR status IN ('scanning','active') THEN 'active' WHEN status='retry' THEN 'retry' ELSE 'queued' END AS status,
 last_error AS detail,bytes,added_at AS time,next_retry_at AS next_at,priority_pos AS priority,0 AS duration_ms,queued_by AS actor,'[]' AS added_caps,missing_json AS missing_caps,
 0 AS can_retry FROM items WHERE server_id=? AND skipped=0 AND (status IN ('pending','retry','scanning','active') OR priority_pos>0)`
	transferWhere := "status IN ('waiting_scan','queued','uploading','retry')"
	if q.History {
		analysis = `SELECT 'history:'||h.id AS id,'analysis' AS operation,h.id AS record_id,h.item_key,h.title,h.library,h.kind,'' AS grandparent_title,'' AS parent_title,0 AS parent_index,0 AS item_index,
 CASE WHEN h.status='exhausted' THEN 'failed' WHEN h.status='incomplete' THEN 'retry' ELSE h.status END AS status,
 h.detail,h.bytes,h.finished_at AS time,0 AS next_at,0 AS priority,h.duration_ms,h.queued_by AS actor,h.added_caps_json AS added_caps,h.missing_caps_json AS missing_caps,
 (h.status IN ('retry','exhausted','incomplete') AND EXISTS(SELECT 1 FROM items i WHERE i.server_id=h.server_id AND i.item_key=h.item_key AND i.skipped=0)) AS can_retry
 FROM scan_history h WHERE h.server_id=?`
		transferWhere = "status IN ('uploaded','failed','no_transfer') AND history_hidden=0"
	}
	transfer := `SELECT 'transfer:'||id,kind,id,item_key,title,library,'' AS kind,'' AS grandparent_title,'' AS parent_title,0 AS parent_index,0 AS item_index,
 CASE status WHEN 'waiting_scan' THEN 'waiting' WHEN 'uploading' THEN 'active' WHEN 'uploaded' THEN 'complete' WHEN 'failed' THEN 'failed' ELSE status END,
 CASE WHEN status='waiting_scan' THEN COALESCE((SELECT NULLIF(last_error,'') FROM items i WHERE i.server_id=upload_jobs.server_id AND i.item_key=upload_jobs.item_key),error) ELSE error END,
 bytes,CASE WHEN finished_at>0 THEN finished_at ELSE created_at END,next_at,0,0,'system','[]',
 CASE WHEN status='waiting_scan' THEN COALESCE((SELECT missing_json FROM items i WHERE i.server_id=upload_jobs.server_id AND i.item_key=upload_jobs.item_key),'[]') ELSE '[]' END,(scan_verified=1 AND status IN ('retry','failed'))
 FROM upload_jobs WHERE server_id=? AND ` + transferWhere
	if isUnfilteredQueue(q) && q.Sort == "" && q.Page > 0 && q.PageSize > 0 {
		return unfilteredQueueSQL(serverID, q.ActiveItem, analysis, transfer, q.Page*q.PageSize)
	}
	base := "WITH operations AS (" + analysis + " UNION ALL " + transfer + ") "
	clauses := []string{"1=1"}
	args := []any{serverID, serverID}
	if !q.History {
		args = append([]any{q.ActiveItem}, args...)
	}
	appendUploadLibraries(&clauses, &args, q.Libraries)
	if q.ItemKey != "" {
		clauses = append(clauses, "item_key=?")
		args = append(args, q.ItemKey)
	}
	for _, token := range strings.Fields(q.Search) {
		clauses = append(clauses, "instr(LOWER(title||' '||grandparent_title||' '||library||' '||operation||' '||detail),LOWER(?))>0")
		args = append(args, token)
	}
	appendColumnText(&clauses, &args, "grandparent_title||' '||title", q.Title)
	appendColumnText(&clauses, &args, actorColumn("actor"), q.Actor)
	for _, entry := range []struct{ column, value string }{{"status", q.Status}, {"operation", q.Operation}, {"library", q.Library}} {
		if entry.value != "" {
			appendInClause(&clauses, &args, entry.column, strings.Split(entry.value, ","))
		}
	}
	if q.Capability != "" {
		terms := []string{}
		for _, cap := range strings.Split(q.Capability, ",") {
			parts := strings.SplitN(cap, ":", 2)
			column := "missing_caps"
			value := parts[0]
			if len(parts) == 2 {
				value = parts[1]
				if parts[0] == "added" {
					column = "added_caps"
				}
			}
			terms = append(terms, "EXISTS(SELECT 1 FROM json_each("+column+") WHERE value=?)")
			args = append(args, value)
		}
		clauses = append(clauses, "("+strings.Join(terms, " OR ")+")")
	}
	if q.Since > 0 {
		clauses = append(clauses, "time>=?")
		args = append(args, q.Since)
	}
	order := "CASE WHEN status='active' THEN 0 WHEN operation='upload' THEN 1 WHEN priority>0 THEN 2 ELSE 3 END,CASE WHEN priority>0 THEN priority END,time DESC,id ASC"
	if q.History {
		order = "time DESC,id DESC"
	}
	fields := map[string]string{"time": "time", "title": "LOWER(grandparent_title||title)", "library": "LOWER(library)", "operation": "operation", "status": "status", "size": "bytes", "actor": actorColumn("actor"), "duration": "duration_ms", "capability": "json_array_length(missing_caps)", "position": "CASE WHEN priority>0 THEN priority ELSE 2147483647 END"}
	for field, column := range fields {
		if q.Sort == field+"_asc" {
			order = column + " ASC,id ASC"
		} else if q.Sort == field+"_desc" {
			order = column + " DESC,id DESC"
		}
	}
	return base + "SELECT * FROM operations WHERE " + strings.Join(clauses, " AND "), args, order
}

func activityRow(row interface{ Scan(...any) error }) (ActivityRow, error) {
	var a ActivityRow
	var added, missing string
	err := row.Scan(&a.ID, &a.Operation, &a.RecordID, &a.ItemKey, &a.Title, &a.Library, &a.Kind, &a.GrandparentTitle, &a.ParentTitle, &a.ParentIndex, &a.ItemIndex, &a.Status, &a.Detail, &a.Bytes, &a.Time, &a.NextAt, &a.Priority, &a.DurationMs, &a.Actor, &added, &missing, &a.CanRetry)
	a.Added = []string{}
	a.Missing = []string{}
	_ = json.Unmarshal([]byte(added), &a.Added)
	_ = json.Unmarshal([]byte(missing), &a.Missing)
	if a.Added == nil {
		a.Added = []string{}
	}
	if a.Missing == nil {
		a.Missing = []string{}
	}
	return a, err
}

func (d *DB) ActivityPage(ctx context.Context, serverID string, q ActivityQuery) (ActivityPage, error) {
	q.Page, q.PageSize = clampPagination(q.Page, q.PageSize)
	query, args, order := activitySQL(serverID, q)
	var count int
	if isUnfilteredQueue(q) {
		// Fast indexed count avoids materializing tens of thousands of CTE rows just to count.
		var itemCount, transferCount int
		if err := d.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM items WHERE server_id=? AND skipped=0 AND (status IN ('pending','retry','scanning','active') OR priority_pos>0)`, serverID).Scan(&itemCount); err != nil {
			return ActivityPage{}, err
		}
		if err := d.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM upload_jobs WHERE server_id=? AND status IN ('waiting_scan','queued','uploading','retry')`, serverID).Scan(&transferCount); err != nil {
			return ActivityPage{}, err
		}
		count = itemCount + transferCount
	} else {
		// The CTE belongs outside the count subquery for consistent SQLite planning.
		if err := d.sql.QueryRowContext(ctx, "SELECT COUNT(*) FROM ("+query+")", args...).Scan(&count); err != nil {
			return ActivityPage{}, err
		}
	}
	rows, err := d.sql.QueryContext(ctx, query+" ORDER BY "+order+" LIMIT ? OFFSET ?", append(args, q.PageSize, (q.Page-1)*q.PageSize)...)
	if err != nil {
		return ActivityPage{}, err
	}
	defer rows.Close()
	result := ActivityPage{Items: []ActivityRow{}, Total: count, TotalPages: calcTotalPages(count, q.PageSize)}
	for rows.Next() {
		a, err := activityRow(rows)
		if err != nil {
			return ActivityPage{}, err
		}
		result.Items = append(result.Items, a)
	}
	return result, rows.Err()
}

func (d *DB) WalkActivity(ctx context.Context, serverID string, q ActivityQuery, visit func(ActivityRow) error) error {
	query, args, order := activitySQL(serverID, q)
	rows, err := d.sql.QueryContext(ctx, query+" ORDER BY "+order, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		a, err := activityRow(rows)
		if err != nil {
			return err
		}
		if err = visit(a); err != nil {
			return err
		}
	}
	return rows.Err()
}

func (d *DB) ClearActivityHistory(serverID string) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec("DELETE FROM scan_history WHERE server_id=?", serverID); err != nil {
		return err
	}
	if _, err = tx.Exec("UPDATE upload_jobs SET history_hidden=1 WHERE server_id=? AND history_hidden=0 AND status IN ('uploaded','failed','no_transfer')", serverID); err != nil {
		return err
	}
	return tx.Commit()
}
