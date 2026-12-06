package db

import (
	"database/sql"
	"encoding/json"
	"strings"
)

type MediaTransferState struct {
	Status         string `json:"status"`
	Total          int    `json:"total"`
	Completed      int    `json:"completed"`
	Waiting        int    `json:"waiting"`
	Queued         int    `json:"queued"`
	Running        int    `json:"running"`
	Retrying       int    `json:"retrying"`
	Failed         int    `json:"failed"`
	Bytes          int64  `json:"bytes"`
	CompletedBytes int64  `json:"completed_bytes"`
	RetryAt        int64  `json:"retry_at"`
}

// A replacement import is a new file identity. Its current job supersedes older
// identities for the same catalog part; historical failures remain in Activity.
const currentTransferJob = `u.kind='upload' AND u.id=(SELECT MAX(n.id) FROM upload_jobs n WHERE n.server_id=u.server_id AND n.item_key=u.item_key AND n.source_path=u.source_path AND n.kind='upload')`
const transferStateSQL = `CASE WHEN SUM(u.status='uploading')>0 THEN 'uploading' WHEN SUM(u.status='failed')>0 THEN 'failed' WHEN SUM(u.status='retry')>0 THEN 'retry' WHEN SUM(u.status='waiting_scan')>0 THEN 'waiting_scan' WHEN SUM(u.status='queued')>0 THEN 'queued' ELSE 'uploaded' END`
const transferJSON = `CASE WHEN COUNT(*)=0 THEN NULL ELSE json_object('status',` + transferStateSQL + `,'total',COUNT(*),'completed',SUM(u.status='uploaded'),'waiting',SUM(u.status='waiting_scan'),'queued',SUM(u.status='queued'),'running',SUM(u.status='uploading'),'retrying',SUM(u.status='retry'),'failed',SUM(u.status='failed'),'bytes',COALESCE(SUM(u.bytes),0),'completed_bytes',COALESCE(SUM(CASE WHEN u.status='uploaded' THEN u.bytes ELSE 0 END),0),'retry_at',COALESCE(MIN(CASE WHEN u.status='retry' AND u.next_at>0 THEN u.next_at END),0)) END`
const itemTransferJSON = `(SELECT ` + transferJSON + ` FROM upload_jobs u WHERE u.server_id=items.server_id AND u.item_key=items.item_key AND ` + currentTransferJob + `)`

func scanMediaTransfer(row scannerRow) (MediaItem, error) {
	var raw sql.NullString
	item, err := scanMediaItem(row, &raw)
	if err == nil && raw.Valid {
		err = json.Unmarshal([]byte(raw.String), &item.Transfer)
	}
	return item, err
}

func (d *DB) groupTransfers(where string, args []any, groups []GroupRow) error {
	if len(groups) == 0 {
		return nil
	}
	matches := make([]string, 0, len(groups))
	byKey := map[[3]string]int{}
	for i, g := range groups {
		matches = append(matches, "(m.library=? AND m.gtitle=? AND m.stitle=?)")
		args = append(args, g.Library, g.GroupTitle, g.SubTitle)
		byKey[[3]string{g.Library, g.GroupTitle, g.SubTitle}] = i
	}
	query := `WITH members AS (SELECT server_id,item_key,library,` + catalogGroupTitle + ` AS gtitle,` + catalogGroupSubtitle + ` AS stitle FROM items WHERE ` + where + `) SELECT m.library,m.gtitle,m.stitle,` + transferJSON + ` FROM members m JOIN upload_jobs u ON u.server_id=m.server_id AND u.item_key=m.item_key WHERE (` + strings.Join(matches, " OR ") + `) AND ` + currentTransferJob + ` GROUP BY m.library,m.gtitle,m.stitle`
	rows, err := d.sql.Query(query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var library, title, subtitle, raw string
		if err := rows.Scan(&library, &title, &subtitle, &raw); err != nil {
			return err
		}
		var state MediaTransferState
		if err := json.Unmarshal([]byte(raw), &state); err != nil {
			return err
		}
		groups[byKey[[3]string{library, title, subtitle}]].Transfer = &state
	}
	return rows.Err()
}
