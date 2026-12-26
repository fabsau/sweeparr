package db

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type MediaFilePart struct {
	Path string `json:"path"`
	Key  string `json:"key"`
	Size int64  `json:"size"`
}

type MediaItem struct {
	InvalidMarkers       []string            `json:"-"`
	VersionMissing       map[string][]string `json:"-"` // Per-version evidence from fresh Plex inspection only.
	SeasonKey            string              `json:"-"` // from fresh inspection only
	HasChapterBoundaries bool                `json:"-"` // true when Plex reports Chapter entries on fresh inspection
	FileParts            []MediaFilePart     `json:"-"`
	Transfer             *MediaTransferState `json:"transfer,omitempty"`
	Arr                  *MediaArrState      `json:"arr,omitempty"`
	ServerID             string              `json:"server_id"`
	Key                  string              `json:"key"`
	RatingKey            string              `json:"rating_key"`
	Library              string              `json:"library"`
	Kind                 string              `json:"kind"`
	Title                string              `json:"title"`
	Year                 int                 `json:"year,omitempty"`
	GrandparentTitle     string              `json:"grandparent_title"`
	ParentTitle          string              `json:"parent_title"`
	Collection           string              `json:"collection"`
	IsDVR                bool                `json:"is_dvr"`
	ParentIndex          int                 `json:"parent_index"`
	ItemIndex            int                 `json:"item_index"`
	Bytes                int64               `json:"bytes"`
	Parts                []string            `json:"parts"`
	Missing              []string            `json:"missing"`
	Status               string              `json:"status"`
	Attempts             int                 `json:"attempts"`
	PriorityPos          int                 `json:"priority_pos"`
	Queued               bool                `json:"queued"`
	Skipped              bool                `json:"skipped"`
	NextRetryAt          int64               `json:"next_retry_at"`
	LastError            string              `json:"last_error"`
	QueuedBy             string              `json:"queued_by"`
	QueuedReason         string              `json:"queued_reason"`
	BlocklistedBy        string              `json:"blocklisted_by"`
	BlocklistedAt        int64               `json:"blocklisted_at"`
	AddedAt              int64               `json:"added_at"`
	UpdatedAt            int64               `json:"updated_at"`
}

const itemSelectCols = `server_id, item_key, rating_key, library, kind, title, year, grandparent_title, parent_title, season_key, collection, is_dvr,
	parent_index, item_index, bytes, parts_json, file_parts_json, missing_json, status, attempts, priority_pos, skipped, next_retry_at, last_error, queued_by, queued_reason, blocklisted_by, blocklisted_at, added_at, updated_at`

func scanMediaItem(row scannerRow, extra ...any) (MediaItem, error) {
	var it MediaItem
	var partsRaw, filePartsRaw, missRaw string
	var skippedInt, isDVRInt int
	if err := row.Scan(append([]any{
		&it.ServerID, &it.Key, &it.RatingKey, &it.Library, &it.Kind, &it.Title, &it.Year, &it.GrandparentTitle, &it.ParentTitle, &it.SeasonKey, &it.Collection, &isDVRInt,
		&it.ParentIndex, &it.ItemIndex, &it.Bytes, &partsRaw, &filePartsRaw, &missRaw, &it.Status, &it.Attempts, &it.PriorityPos, &skippedInt, &it.NextRetryAt, &it.LastError, &it.QueuedBy, &it.QueuedReason, &it.BlocklistedBy, &it.BlocklistedAt, &it.AddedAt, &it.UpdatedAt,
	}, extra...)...); err != nil {
		return it, err
	}
	_ = json.Unmarshal([]byte(partsRaw), &it.Parts)
	_ = json.Unmarshal([]byte(filePartsRaw), &it.FileParts)
	_ = json.Unmarshal([]byte(missRaw), &it.Missing)
	it.IsDVR = isDVRInt != 0
	it.Queued = it.PriorityPos > 0
	it.Skipped = skippedInt != 0
	return it, nil
}

func (d *DB) queryMediaItems(query string, args ...any) ([]MediaItem, error) {
	rows, err := d.sql.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []MediaItem{}
	for rows.Next() {
		it, err := scanMediaItem(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

func (d *DB) queryItemKeys(query string, args ...any) ([]string, error) {
	rows, err := d.sql.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err == nil {
			keys = append(keys, k)
		}
	}
	return keys, rows.Err()
}

func missingCapFlags(missing []string) (string, [9]int) {
	missB, _ := json.Marshal(missing)
	mset := make(map[string]int, len(missing))
	for _, m := range missing {
		mset[m] = 1
	}
	return string(missB), [9]int{
		mset["loudness"], mset["voice"], mset["chapters"],
		mset["intro"], mset["credits"], mset["ads"],
		mset["previews"], mset["deep_analysis"], mset["sonic"],
	}
}

func (d *DB) UpsertItems(serverID string, items []MediaItem) error {
	return d.writeItems(serverID, items, false)
}

// A late analysis result must not resurrect a removed catalog entry.
func (d *DB) RefreshItem(serverID string, item MediaItem) error {
	return d.writeItems(serverID, []MediaItem{item}, true)
}

func (d *DB) writeItems(serverID string, items []MediaItem, existingOnly bool) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	guard := ""
	if existingOnly {
		guard = " WHERE EXISTS (SELECT 1 FROM items WHERE server_id=?1 AND item_key=?2 AND library=?4)"
	}
	stmt, err := tx.Prepare(`
		INSERT INTO items(
			server_id, item_key, rating_key, library, kind, title, year, grandparent_title, parent_title, season_key, collection, is_dvr,
			parent_index, item_index, bytes, parts_json, file_parts_json, missing_json,
			miss_loudness, miss_voice, miss_chapters, miss_intro, miss_credits, miss_ads, miss_previews, miss_deep_analysis, miss_sonic,
			status, added_at, updated_at
		) SELECT ?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,? ` + guard + `
		ON CONFLICT(server_id, item_key) DO UPDATE SET
			rating_key=excluded.rating_key, library=excluded.library, kind=excluded.kind, title=excluded.title,
			year=CASE WHEN excluded.year>0 THEN excluded.year ELSE items.year END,
			grandparent_title=excluded.grandparent_title, parent_title=excluded.parent_title,
			season_key=CASE WHEN excluded.season_key<>'' THEN excluded.season_key ELSE items.season_key END,
			collection=excluded.collection, is_dvr=excluded.is_dvr,
			parent_index=excluded.parent_index, item_index=excluded.item_index,
			bytes=excluded.bytes, parts_json=excluded.parts_json, file_parts_json=excluded.file_parts_json, missing_json=excluded.missing_json,
			miss_loudness=excluded.miss_loudness, miss_voice=excluded.miss_voice, miss_chapters=excluded.miss_chapters,
			miss_intro=excluded.miss_intro, miss_credits=excluded.miss_credits, miss_ads=excluded.miss_ads,
			miss_previews=excluded.miss_previews, miss_deep_analysis=excluded.miss_deep_analysis, miss_sonic=excluded.miss_sonic,
			status=CASE WHEN items.skipped=1 THEN 'skipped'
			            WHEN items.status='active' THEN 'active'
                        WHEN items.status='retry' AND json_array_length(items.file_parts_json)>1 AND json_array_length(excluded.file_parts_json)=1 THEN 'pending'
			            WHEN excluded.status='complete' AND EXISTS(
			                SELECT 1 FROM upload_jobs WHERE server_id=items.server_id AND item_key=items.item_key
			                    AND kind='upload' AND status='waiting_scan'
			            ) THEN 'pending'
			            WHEN excluded.status='complete' THEN 'complete'
			            WHEN items.status IN ('exhausted','blocked','retry') THEN items.status
			            ELSE 'pending' END,
			attempts=CASE WHEN excluded.status='complete' THEN 0 ELSE items.attempts END,
			next_retry_at=CASE WHEN excluded.status='complete' OR (json_array_length(items.file_parts_json)>1 AND json_array_length(excluded.file_parts_json)=1) THEN 0 ELSE items.next_retry_at END,
			last_error=CASE WHEN excluded.status='complete' THEN '' ELSE items.last_error END,
			updated_at=excluded.updated_at
	`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	now := time.Now().Unix()
	for _, it := range items {
		partsB, _ := json.Marshal(it.Parts)
		fileParts, _ := json.Marshal(it.FileParts)
		missJSON, f := missingCapFlags(it.Missing)
		if _, err := stmt.Exec(
			serverID, it.Key, it.RatingKey, it.Library, it.Kind, it.Title, it.Year, it.GrandparentTitle, it.ParentTitle, it.SeasonKey, it.Collection, boolInt(it.IsDVR),
			it.ParentIndex, it.ItemIndex, it.Bytes, string(partsB), string(fileParts), missJSON,
			f[0], f[1], f[2], f[3], f[4], f[5], f[6], f[7], f[8],
			it.Status, it.AddedAt, now,
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (d *DB) GetItem(serverID, key string) (*MediaItem, error) {
	rows, err := d.queryMediaItems(`SELECT `+itemSelectCols+` FROM items WHERE server_id=? AND item_key=? LIMIT 1`, serverID, key)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rows[0], nil
}

var (
	rePlexEpisodeSub = regexp.MustCompile(`^(.+?)\s+S(\d+)\s+E(\d+)$`)
	rePlexSeasonSub  = regexp.MustCompile(`^(.+?)\s+S(\d+)$`)
)

// FindItemByActivitySubtitle matches Plex /activities subtitle strings such as
// "2 Broke Girls S01 E01", "2 Broke Girls S01", or "Inception" to a catalog MediaItem.
func (d *DB) FindItemByActivitySubtitle(serverID, subtitle string) *MediaItem {
	s := strings.TrimSpace(subtitle)
	if s == "" {
		return nil
	}
	if m := rePlexEpisodeSub.FindStringSubmatch(s); len(m) == 4 {
		show := strings.TrimSpace(m[1])
		season, _ := strconv.Atoi(m[2])
		ep, _ := strconv.Atoi(m[3])
		rows, err := d.queryMediaItems(`SELECT `+itemSelectCols+` FROM items WHERE server_id=? AND LOWER(grandparent_title)=LOWER(?) AND parent_index=? AND item_index=? LIMIT 1`, serverID, show, season, ep)
		if err == nil && len(rows) > 0 {
			return &rows[0]
		}
	}
	if m := rePlexSeasonSub.FindStringSubmatch(s); len(m) == 3 {
		show := strings.TrimSpace(m[1])
		season, _ := strconv.Atoi(m[2])
		rows, err := d.queryMediaItems(`SELECT `+itemSelectCols+` FROM items WHERE server_id=? AND LOWER(grandparent_title)=LOWER(?) AND parent_index=? ORDER BY CASE WHEN status='complete' THEN 1 ELSE 0 END, item_index ASC LIMIT 1`, serverID, show, season)
		if err == nil && len(rows) > 0 {
			return &rows[0]
		}
	}
	rows, err := d.queryMediaItems(`SELECT `+itemSelectCols+` FROM items WHERE server_id=? AND (LOWER(title)=LOWER(?) OR LOWER(grandparent_title || ' - ' || title)=LOWER(?)) LIMIT 1`, serverID, s, s)
	if err == nil && len(rows) > 0 {
		return &rows[0]
	}
	return nil
}

func (d *DB) SyncExternalActiveTitles(serverID string, subtitles []string) bool {
	resClear, errClear := d.sql.Exec(`UPDATE items SET status='pending' WHERE server_id=? AND status='active'`, serverID)
	var cleared int64
	if errClear == nil && resClear != nil {
		cleared, _ = resClear.RowsAffected()
	}
	marked := int64(0)
	for _, sub := range subtitles {
		it := d.FindItemByActivitySubtitle(serverID, sub)
		if it == nil || it.Status == "complete" {
			continue
		}
		res, err := d.sql.Exec(`UPDATE items SET status='active' WHERE server_id=? AND item_key=? AND status IN ('pending','retry')`, serverID, it.Key)
		if err == nil && res != nil {
			n, _ := res.RowsAffected()
			marked += n
		}
	}
	return cleared > 0 || marked > 0
}

func (d *DB) QueryBlocklist(serverID string, limit int) ([]MediaItem, error) {
	if limit < 1 || limit > 500 {
		limit = 200
	}
	return d.queryMediaItems(`SELECT `+itemSelectCols+` FROM items WHERE server_id=? AND skipped=1 ORDER BY updated_at DESC, LOWER(title) ASC LIMIT ?`, serverID, limit)
}

func (d *DB) PriorityCount(serverID string) int {
	var count int
	_ = d.sql.QueryRow(`SELECT COUNT(*) FROM items WHERE server_id=? AND priority_pos>0 AND skipped=0`, serverID).Scan(&count)
	return count
}

func (d *DB) GetQueuePreview(serverID string, limit int) ([]MediaItem, []MediaItem, int, error) {
	if limit < 1 || limit > 100 {
		limit = 25
	}
	prioCount := d.PriorityCount(serverID)
	prio, err := d.queryMediaItems(`SELECT `+itemSelectCols+`
		FROM items WHERE server_id=? AND priority_pos > 0 AND skipped=0 ORDER BY priority_pos ASC LIMIT ?`, serverID, limit)
	if err != nil {
		return nil, nil, 0, err
	}
	auto, err := d.queryMediaItems(`SELECT `+itemSelectCols+`
        FROM items WHERE server_id=? AND priority_pos = 0 AND skipped=0 AND status IN ('pending','retry') AND next_retry_at<=?
        ORDER BY CASE WHEN `+sqlWaitingUpload+` THEN COALESCE(json_array_length(missing_json),0) ELSE 999 END,
            added_at DESC LIMIT ?`, serverID, time.Now().Unix(), serverID, limit)
	if err != nil {
		return nil, nil, 0, err
	}
	return prio, auto, prioCount, nil
}
