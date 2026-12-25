package db

import (
	"fmt"
	"strings"
	"time"
)

func (d *DB) EnqueueKeys(serverID string, keys []string, front bool) (int, error) {
	return d.EnqueueKeysBy(serverID, keys, front, "system", "auto")
}

func (d *DB) EnqueueKeysBy(serverID string, keys []string, front bool, actor, reason string) (int, error) {
	if len(keys) == 0 {
		return 0, nil
	}
	if strings.TrimSpace(actor) == "" {
		actor = "system"
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	var maxPos int
	_ = tx.QueryRow(`SELECT COALESCE(MAX(priority_pos), 0) FROM items WHERE server_id=?`, serverID).Scan(&maxPos)
	pos := maxPos
	if front {
		pos = 0
		if _, err := tx.Exec(`UPDATE items SET priority_pos = priority_pos + ? WHERE server_id=? AND priority_pos > 0`, len(keys), serverID); err != nil {
			return 0, err
		}
	}
	updated := 0
	for _, k := range keys {
		pos++
		res, err := tx.Exec(`UPDATE items SET priority_pos=?, skipped=0, queued_by=?, queued_reason=?, status=CASE WHEN status IN ('complete','skipped') THEN 'pending' ELSE status END WHERE server_id=? AND item_key=?`, pos, actor, reason, serverID, k)
		if err != nil {
			return 0, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			updated++
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return updated, nil
}

func (d *DB) EnqueueGroup(serverID, library, grandparentTitle, parentTitle string) (int, error) {
	clauses := []string{"server_id=?", "library=?", "skipped=0", "status != 'complete'"}
	args := []any{serverID, library}
	if parentTitle == "Collection" && grandparentTitle != "" {
		clauses = append(clauses, "kind='movie'", "collection=?")
		args = append(args, grandparentTitle)
	} else {
		if grandparentTitle != "" {
			clauses = append(clauses, "(grandparent_title=? OR (grandparent_title='' AND title=?))")
			args = append(args, grandparentTitle, grandparentTitle)
		}
		if parentTitle != "" {
			clauses = append(clauses, "parent_title=?")
			args = append(args, parentTitle)
		}
	}
	keys, err := d.queryItemKeys(`SELECT item_key FROM items WHERE `+strings.Join(clauses, " AND ")+` ORDER BY parent_index ASC, item_index ASC, LOWER(title) ASC`, args...)
	if err != nil {
		return 0, err
	}
	return d.EnqueueKeys(serverID, keys, true)
}

func (d *DB) EnqueueLibrary(serverID, library string, enabledLibs []string) (int, error) {
	clauses := []string{"server_id=?", "skipped=0", "status IN ('pending','retry')"}
	args := []any{serverID}
	if library != "" {
		clauses = append(clauses, "library=?")
		args = append(args, library)
	} else {
		appendInClause(&clauses, &args, "library", enabledLibs)
	}
	keys, err := d.queryItemKeys(`SELECT item_key FROM items WHERE `+strings.Join(clauses, " AND ")+` ORDER BY LOWER(grandparent_title) ASC, parent_index ASC, item_index ASC, LOWER(title) ASC LIMIT 5000`, args...)
	if err != nil {
		return 0, err
	}
	return d.EnqueueKeys(serverID, keys, true)
}

const catalogGroupTitle = `CASE WHEN grandparent_title != '' THEN grandparent_title WHEN kind='movie' AND collection != '' THEN collection ELSE title END`
const catalogGroupSubtitle = `CASE WHEN kind='movie' AND collection != '' THEN 'Collection' ELSE parent_title END`

func (d *DB) ReorderPriority(serverID string, keys []string, libraries []string) (int, error) {
	if len(keys) == 0 {
		return 0, nil
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	clauses := []string{"server_id=?", "skipped=0", "status IN ('pending','retry')"}
	args := []any{serverID}
	if libraries != nil {
		appendInClause(&clauses, &args, "library", libraries)
	}
	rows, err := tx.Query("SELECT item_key,priority_pos FROM items WHERE "+strings.Join(clauses, " AND ")+" ORDER BY CASE WHEN priority_pos>0 THEN 0 ELSE 1 END,priority_pos,item_key", args...)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	eligible := map[string]bool{}
	var previous []string
	for rows.Next() {
		var key string
		var priority int
		if err := rows.Scan(&key, &priority); err != nil {
			return 0, err
		}
		eligible[key] = true
		if priority > 0 {
			previous = append(previous, key)
		}
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return 0, err
	}
	seen := map[string]bool{}
	var ordered []string
	for _, key := range keys {
		if eligible[key] && !seen[key] {
			ordered = append(ordered, key)
			seen[key] = true
		}
	}
	updated := len(ordered)
	if updated == 0 {
		return 0, nil
	}
	for _, key := range previous {
		if !seen[key] {
			ordered = append(ordered, key)
		}
	}
	for i, key := range ordered {
		if _, err := tx.Exec("UPDATE items SET priority_pos=? WHERE server_id=? AND item_key=?", i+1, serverID, key); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return updated, nil
}

func (d *DB) RemoveFromPriority(serverID, key string) (int64, error) {
	res, err := d.sql.Exec(`UPDATE items SET priority_pos=0 WHERE server_id=? AND item_key=? AND priority_pos > 0`, serverID, key)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (d *DB) ClearPriority(serverID string) (int64, error) {
	res, err := d.sql.Exec(`UPDATE items SET priority_pos=0 WHERE server_id=? AND priority_pos > 0`, serverID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (d *DB) SetSkip(serverID string, keys []string, skip bool) (int64, error) {
	return d.SetSkipBy(serverID, keys, skip, "system")
}

func (d *DB) SetSkipBy(serverID string, keys []string, skip bool, actor string) (int64, error) {
	if len(keys) == 0 {
		return 0, nil
	}
	if strings.TrimSpace(actor) == "" {
		actor = "system"
	}
	status := "pending"
	blBy := ""
	blAt := int64(0)
	if skip {
		status = "skipped"
		blBy = actor
		blAt = time.Now().Unix()
	}
	clauses := []string{"server_id=?"}
	args := []any{boolInt(skip), status, boolInt(skip), blBy, blAt, time.Now().Unix(), serverID}
	appendInClause(&clauses, &args, "item_key", keys)
	res, err := d.sql.Exec(`UPDATE items SET skipped=?, status=?, priority_pos=CASE WHEN ?=1 THEN 0 ELSE priority_pos END, blocklisted_by=?, blocklisted_at=?, updated_at=? WHERE `+strings.Join(clauses, " AND "), args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (d *DB) ResetRetries(serverID string, keys []string) (int64, error) {
	tx, err := d.sql.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	eligible := keys
	if len(eligible) == 0 {
		rows, qErr := tx.Query(`SELECT item_key FROM items WHERE server_id=? AND status IN ('exhausted','retry','blocked')`, serverID)
		if qErr != nil {
			return 0, qErr
		}
		defer rows.Close()
		for rows.Next() {
			var k string
			if err := rows.Scan(&k); err == nil {
				eligible = append(eligible, k)
			}
		}
		if err := rows.Err(); err != nil {
			return 0, err
		}
		_ = rows.Close()
		if len(eligible) == 0 {
			return 0, tx.Commit()
		}
	}

	clauses := []string{"server_id=?"}
	args := []any{serverID}
	appendInClause(&clauses, &args, "item_key", eligible)
	res, err := tx.Exec(`UPDATE items SET status='pending', attempts=0, next_retry_at=0, last_error='' WHERE `+strings.Join(clauses, " AND "), args...)
	if err != nil {
		return 0, err
	}
	if err := resetProgressPreservingPublishedTx(tx, serverID, eligible); err != nil {
		return 0, err
	}
	if err := resetSeasonBatchForItemsTx(tx, serverID, eligible); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (d *DB) MarkItemResult(serverID, itemKey, status string, attempts int, nextRetryAt int64, lastError string, missing []string) error {
	missJSON, f := missingCapFlags(missing)
	_, err := d.sql.Exec(`
		UPDATE items SET status=?, attempts=?,
			priority_pos=CASE WHEN ? IN ('complete','exhausted','blocked','skipped') THEN 0 ELSE priority_pos END,
			next_retry_at=?, last_error=?, missing_json=?,
			miss_loudness=?, miss_voice=?, miss_chapters=?, miss_intro=?, miss_credits=?, miss_ads=?, miss_previews=?, miss_deep_analysis=?, miss_sonic=?,
			updated_at=?
		WHERE server_id=? AND item_key=?`,
		status, attempts, status, nextRetryAt, lastError, missJSON,
		f[0], f[1], f[2], f[3], f[4], f[5], f[6], f[7], f[8],
		time.Now().Unix(), serverID, itemKey,
	)
	return err
}

func (d *DB) MarkItemActive(serverID, itemKey string) error {
	_, err := d.sql.Exec(`UPDATE items SET status='active', updated_at=? WHERE server_id=? AND item_key=?`, time.Now().Unix(), serverID, itemKey)
	return err
}

func (d *DB) ResetStaleActiveItems(serverID string) {
	_, _ = d.sql.Exec(`UPDATE items SET status='pending' WHERE server_id=? AND status='active'`, serverID)
}

func (d *DB) QueryMatchingKeys(q ItemQuery, limit int) ([]string, error) {
	if limit < 1 || limit > 25000 {
		limit = 25000
	}
	where, args := buildItemWhere(q)
	return d.queryItemKeys(fmt.Sprintf(`SELECT item_key FROM items WHERE %s LIMIT ?`, where), append(args, limit)...)
}
