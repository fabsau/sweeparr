package db

import "strings"

type MediaTransferState struct {
	Status string `json:"status"`
	Total  int    `json:"total"`
}

// One bounded query enriches the current page; pending or failed file operations
// take precedence over completed ones so a multi-part item never looks uploaded early.
func (d *DB) mediaTransfers(serverID string, items []MediaItem) error {
	if len(items) == 0 {
		return nil
	}
	marks := make([]string, len(items))
	args := []any{serverID}
	byKey := map[string]int{}
	for i, item := range items {
		marks[i] = "?"
		args = append(args, item.Key)
		byKey[item.Key] = i
	}
	rows, err := d.sql.Query(`SELECT item_key,CASE
 WHEN SUM(status='uploading')>0 THEN 'active'
 WHEN SUM(status='failed')>0 THEN 'failed'
 WHEN SUM(status='retry')>0 THEN 'retry'
 WHEN SUM(status='waiting_scan')>0 THEN 'waiting'
 WHEN SUM(status='queued')>0 THEN 'queued'
 ELSE 'complete' END,COUNT(*) FROM upload_jobs WHERE server_id=? AND kind='upload' AND item_key IN (`+strings.Join(marks, ",")+`) GROUP BY item_key`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		state := &MediaTransferState{}
		if err := rows.Scan(&key, &state.Status, &state.Total); err != nil {
			return err
		}
		items[byKey[key]].Transfer = state
	}
	return rows.Err()
}
