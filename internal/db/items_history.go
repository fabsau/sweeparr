package db

import (
	"database/sql"
	"encoding/json"
	"strings"
	"time"
)

type HistoryRow struct {
	ID           int64    `json:"id"`
	ServerID     string   `json:"server_id"`
	ItemKey      string   `json:"item_key"`
	Title        string   `json:"title"`
	Library      string   `json:"library"`
	Kind         string   `json:"kind"`
	Status       string   `json:"status"`
	Detail       string   `json:"detail"`
	AddedCaps    []string `json:"added_caps"`
	MissingCaps  []string `json:"missing_caps"`
	Bytes        int64    `json:"bytes"`
	QueuedBy     string   `json:"queued_by"`
	QueuedReason string   `json:"queued_reason"`
	DurationMs   int64    `json:"duration_ms"`
	FinishedAt   int64    `json:"finished_at"`
	Blocklisted  bool     `json:"blocklisted"`
}

func (d *DB) AddScanHistory(h HistoryRow) {
	if h.AddedCaps == nil {
		h.AddedCaps = []string{}
	}
	if h.MissingCaps == nil {
		h.MissingCaps = []string{}
	}
	addJSON, _ := json.Marshal(h.AddedCaps)
	missJSON, _ := json.Marshal(h.MissingCaps)
	_, _ = d.sql.Exec(
		`INSERT INTO scan_history(server_id, item_key, title, library, kind, status, detail, added_caps_json, missing_caps_json, bytes, queued_by, queued_reason, duration_ms, finished_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		h.ServerID, h.ItemKey, h.Title, h.Library, h.Kind, h.Status, h.Detail, string(addJSON), string(missJSON), h.Bytes, h.QueuedBy, h.QueuedReason, h.DurationMs, h.FinishedAt,
	)
}

func scanHistoryRow(rows *sql.Rows) (HistoryRow, error) {
	var h HistoryRow
	var addRaw, missRaw string
	if err := rows.Scan(&h.ID, &h.ServerID, &h.ItemKey, &h.Title, &h.Library, &h.Kind, &h.Status, &h.Detail, &addRaw, &missRaw, &h.Bytes, &h.QueuedBy, &h.QueuedReason, &h.DurationMs, &h.FinishedAt, &h.Blocklisted); err != nil {
		return h, err
	}
	_ = json.Unmarshal([]byte(addRaw), &h.AddedCaps)
	_ = json.Unmarshal([]byte(missRaw), &h.MissingCaps)
	if h.AddedCaps == nil {
		h.AddedCaps = []string{}
	}
	if h.MissingCaps == nil {
		h.MissingCaps = []string{}
	}
	return h, nil
}

func (d *DB) SetItemHoldUntil(serverID, itemKey string, holdUntil int64) error {
	_, err := d.sql.Exec(`UPDATE items SET next_retry_at=?, updated_at=? WHERE server_id=? AND item_key=?`,
		holdUntil, time.Now().Unix(), serverID, itemKey)
	return err
}

type HistoryPage struct {
	Items      []HistoryRow `json:"items"`
	Total      int          `json:"total"`
	Page       int          `json:"page"`
	PageSize   int          `json:"page_size"`
	TotalPages int          `json:"total_pages"`
}

func historyFilters(serverID, search, library, status, infoFilter string, since int64, columns []HistoryColumnFilters) (string, []any) {
	clauses := []string{"server_id=?"}
	args := []any{serverID}
	if s := strings.TrimSpace(search); s != "" {
		appendTokenSearch(&clauses, &args, s, "title || ' ' || library || ' ' || detail || ' ' || queued_by")
	}
	if library != "" {
		appendInClause(&clauses, &args, "library", strings.Split(library, ","))
	}
	if status != "" {
		appendInClause(&clauses, &args, "status", strings.Split(status, ","))
	}
	if since > 0 {
		clauses = append(clauses, "finished_at >= ?")
		args = append(args, since)
	}
	if infoFilter != "" {
		var infoClauses []string
		for _, tok := range strings.Split(infoFilter, ",") {
			switch strings.TrimSpace(strings.ToLower(tok)) {
			case "added":
				infoClauses = append(infoClauses, "(added_caps_json != '[]' OR detail LIKE '%added:%' OR (status='complete' AND detail=''))")
			case "missing":
				infoClauses = append(infoClauses, "(missing_caps_json != '[]' OR detail LIKE '%missing:%' OR detail LIKE '%still missing%')")
			case "error":
				infoClauses = append(infoClauses, "(detail LIKE '%error:%' OR (detail != '' AND detail NOT LIKE '%added:%' AND detail NOT LIKE '%missing:%' AND detail NOT LIKE '%still missing%' AND detail != 'Dry-run'))")
			}
		}
		if len(infoClauses) > 0 {
			clauses = append(clauses, "("+strings.Join(infoClauses, " OR ")+")")
		}
	}
	if len(columns) != 0 {
		selected := columns[0]
		appendColumnText(&clauses, &args, "title", selected.Text.Title)
		appendColumnText(&clauses, &args, actorColumn("queued_by"), selected.Text.Actor)

		for _, field := range []struct{ jsonColumn, prefix, selected string }{
			{"added_caps_json", "added:", selected.Added}, {"missing_caps_json", "missing:", selected.Missing},
		} {
			if field.selected == "" {
				continue
			}
			var conditions []string
			for _, capability := range strings.Split(field.selected, ",") {
				if capability == "" {
					continue
				}
				// The SQL identifiers and prefixes come from the fixed definitions above.
				rest := "substr(detail,instr(detail,'" + field.prefix + "')+length('" + field.prefix + "'))"
				legacy := "substr(" + rest + ",1,instr(" + rest + " || '|','|')-1)"
				explicit := "EXISTS (SELECT 1 FROM json_each(" + field.jsonColumn + ") WHERE value=?)"
				old := field.jsonColumn + "='[]' AND instr(detail,'" + field.prefix + "')>0 AND instr(',' || replace(" + legacy + ",' ','') || ',', ',' || ? || ',')>0"
				conditions = append(conditions, "("+explicit+" OR ("+old+"))")
				args = append(args, capability, capability)
			}
			if len(conditions) != 0 {
				clauses = append(clauses, "("+strings.Join(conditions, " OR ")+")")
			}
		}

	}

	return strings.Join(clauses, " AND "), args
}

type ScanFailure struct {
	Detail     string `json:"detail"`
	FinishedAt int64  `json:"finished_at"`
}

func (d *DB) RecentScanFailures(serverID, itemKey string) ([]ScanFailure, error) {
	rows, err := d.sql.Query(`SELECT detail, finished_at FROM scan_history
  WHERE server_id=? AND item_key=? AND status IN ('retry','exhausted') AND detail<>''
  ORDER BY id DESC LIMIT 20`, serverID, itemKey)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	failures := []ScanFailure{}
	for rows.Next() {
		var failure ScanFailure
		if err := rows.Scan(&failure.Detail, &failure.FinishedAt); err != nil {
			return nil, err
		}
		failures = append(failures, failure)
	}
	return failures, rows.Err()
}

type HistorySelectionRow struct {
	ID          int64  `json:"id"`
	ItemKey     string `json:"item_key"`
	Status      string `json:"status"`
	Blocklisted bool   `json:"blocklisted"`
}

const activitySelectionLimit = 25000

func (d *DB) QueryHistorySelection(serverID, search, library, status, infoFilter string, since int64, columns HistoryColumnFilters) ([]HistorySelectionRow, error) {
	where, args := historyFilters(serverID, search, library, status, infoFilter, since, []HistoryColumnFilters{columns})
	rows, err := d.sql.Query(`SELECT id, item_key, status, EXISTS (SELECT 1 FROM items WHERE items.server_id=scan_history.server_id AND items.item_key=scan_history.item_key AND items.skipped=1) FROM scan_history WHERE `+where+` ORDER BY id DESC LIMIT ?`, append(args, activitySelectionLimit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []HistorySelectionRow{}
	for rows.Next() {
		var row HistorySelectionRow
		if err := rows.Scan(&row.ID, &row.ItemKey, &row.Status, &row.Blocklisted); err != nil {
			return nil, err
		}
		result = append(result, row)
	}
	return result, rows.Err()
}

func (d *DB) QueryScanHistoryPage(serverID, search, library, status, infoFilter string, since int64, sort string, page, pageSize int, columns ...HistoryColumnFilters) (HistoryPage, error) {
	page, pageSize = clampPagination(page, pageSize)
	where, args := historyFilters(serverID, search, library, status, infoFilter, since, columns)
	var total int
	if err := d.sql.QueryRow(`SELECT COUNT(*) FROM scan_history WHERE `+where, args...).Scan(&total); err != nil {
		return HistoryPage{}, err
	}
	order := "finished_at DESC, id DESC"
	switch sort {
	case "title_asc":
		order = "LOWER(title) ASC, id DESC"
	case "title_desc":
		order = "LOWER(title) DESC, id DESC"
	case "library_asc":
		order = "LOWER(library) ASC, id DESC"
	case "library_desc":
		order = "LOWER(library) DESC, id DESC"
	case "status_asc":
		order = "status ASC, id DESC"
	case "status_desc":
		order = "status DESC, id DESC"
	case "duration_asc":
		order = "duration_ms ASC, id DESC"
	case "duration_desc":
		order = "duration_ms DESC, id DESC"
	case "added_asc":
		order = "json_array_length(added_caps_json) ASC, id DESC"
	case "added_desc":
		order = "json_array_length(added_caps_json) DESC, id DESC"
	case "missing_asc":
		order = "json_array_length(missing_caps_json) ASC, id DESC"
	case "missing_desc":
		order = "json_array_length(missing_caps_json) DESC, id DESC"
	case "source_asc":
		order = "LOWER(" + actorColumn("queued_by") + ") ASC, id DESC"
	case "source_desc":
		order = "LOWER(" + actorColumn("queued_by") + ") DESC, id DESC"
	case "size_asc":
		order = "bytes ASC, id DESC"
	case "size_desc":
		order = "bytes DESC, id DESC"
	case "finished_asc":
		order = "finished_at ASC, id ASC"
	case "finished_desc":
		order = "finished_at DESC, id DESC"
	}
	offset := (page - 1) * pageSize
	rows, err := d.sql.Query(`SELECT id, server_id, item_key, title, library, kind, status, detail, added_caps_json, missing_caps_json, bytes, queued_by, queued_reason, duration_ms, finished_at,
		EXISTS (SELECT 1 FROM items WHERE items.server_id=scan_history.server_id AND items.item_key=scan_history.item_key AND items.skipped=1)
		FROM scan_history WHERE `+where+` ORDER BY `+order+` LIMIT ? OFFSET ?`, append(args, pageSize, offset)...)
	if err != nil {
		return HistoryPage{}, err
	}
	defer rows.Close()
	out := []HistoryRow{}
	for rows.Next() {
		h, err := scanHistoryRow(rows)
		if err != nil {
			return HistoryPage{}, err
		}
		out = append(out, h)
	}
	totalPages := (total + pageSize - 1) / pageSize
	if totalPages < 1 {
		totalPages = 1
	}
	return HistoryPage{Items: out, Total: total, Page: page, PageSize: pageSize, TotalPages: totalPages}, rows.Err()
}

func (d *DB) ClearScanHistory(serverID string) error {
	_, err := d.sql.Exec(`DELETE FROM scan_history WHERE server_id=?`, serverID)
	return err
}

func (d *DB) QueryScanHistory(serverID string, limit int) ([]HistoryRow, error) {
	if limit < 1 || limit > 200 {
		limit = 50
	}
	rows, err := d.sql.Query(`SELECT id, server_id, item_key, title, library, kind, status, detail, added_caps_json, missing_caps_json, bytes, queued_by, queued_reason, duration_ms, finished_at,
		EXISTS (SELECT 1 FROM items WHERE items.server_id=scan_history.server_id AND items.item_key=scan_history.item_key AND items.skipped=1)
		FROM scan_history WHERE server_id=? ORDER BY id DESC LIMIT ?`, serverID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []HistoryRow{}
	for rows.Next() {
		h, err := scanHistoryRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

func blocklistFilters(serverID, search, library string, since int64, columns []BlocklistColumnFilters) (string, []any) {
	clauses := []string{"server_id=?", "skipped=1"}
	args := []any{serverID}
	if s := strings.TrimSpace(search); s != "" {
		appendTokenSearch(&clauses, &args, s, "grandparent_title || ' ' || parent_title || ' ' || title || ' ' || library || ' ' || blocklisted_by || ' ' || last_error")
	}
	if library != "" {
		appendInClause(&clauses, &args, "library", strings.Split(library, ","))
	}
	if since > 0 {
		clauses = append(clauses, "COALESCE(NULLIF(blocklisted_at,0), updated_at) >= ?")
		args = append(args, since)
	}
	if len(columns) > 0 {
		appendColumnText(&clauses, &args, "grandparent_title || ' ' || title", columns[0].Text.Title)
		appendColumnText(&clauses, &args, actorColumn("blocklisted_by"), columns[0].Text.Actor)
		var selected []string
		for _, id := range strings.Split(columns[0].Capability, ",") {
			if id != "" {
				selected = append(selected, id)
			}
		}
		if len(selected) != 0 {
			var filter []string
			appendInClause(&filter, &args, "value", selected)
			clauses = append(clauses, "EXISTS (SELECT 1 FROM json_each(missing_json) WHERE "+filter[0]+")")
		}
	}

	return strings.Join(clauses, " AND "), args
}

func (d *DB) QueryBlocklistSelection(serverID, search, library string, since int64, columns BlocklistColumnFilters) ([]string, error) {
	where, args := blocklistFilters(serverID, search, library, since, []BlocklistColumnFilters{columns})
	rows, err := d.sql.Query(`SELECT item_key FROM items WHERE `+where+` ORDER BY blocklisted_at DESC, item_key LIMIT ?`, append(args, activitySelectionLimit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	keys := []string{}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, rows.Err()
}

func (d *DB) QueryBlocklistPage(serverID, search, library string, since int64, sort string, page, pageSize int, columns ...BlocklistColumnFilters) (ItemPage, error) {
	page, pageSize = clampPagination(page, pageSize)
	where, args := blocklistFilters(serverID, search, library, since, columns)
	var total int
	if err := d.sql.QueryRow(`SELECT COUNT(*) FROM items WHERE `+where, args...).Scan(&total); err != nil {
		return ItemPage{}, err
	}
	order := "COALESCE(NULLIF(blocklisted_at,0), updated_at) DESC, LOWER(title) ASC"
	switch sort {
	case "title_asc":
		order = "LOWER(title) ASC"
	case "title_desc":
		order = "LOWER(title) DESC"
	case "library_asc":
		order = "LOWER(library) ASC, LOWER(title) ASC"
	case "library_desc":
		order = "LOWER(library) DESC, LOWER(title) ASC"
	case "added_asc":
		order = "COALESCE(NULLIF(blocklisted_at,0), updated_at) ASC, LOWER(title) ASC"
	case "added_desc":
		order = "COALESCE(NULLIF(blocklisted_at,0), updated_at) DESC, LOWER(title) ASC"
	}
	offset := (page - 1) * pageSize
	items, err := d.queryMediaItems(`SELECT `+itemSelectCols+` FROM items WHERE `+where+` ORDER BY `+order+` LIMIT ? OFFSET ?`, append(args, pageSize, offset)...)
	if err != nil {
		return ItemPage{}, err
	}
	totalPages := (total + pageSize - 1) / pageSize
	if totalPages < 1 {
		totalPages = 1
	}
	return ItemPage{Items: items, Total: total, Page: page, PageSize: pageSize, TotalPages: totalPages}, nil
}

func (d *DB) ClearBlocklist(serverID string) (int64, error) {
	res, err := d.sql.Exec(`UPDATE items SET skipped=0, status='pending' WHERE server_id=? AND skipped=1`, serverID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// GetItem fetches a single MediaItem by serverID and key.
