package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ArrItem represents a movie or episode imported from Sonarr or Radarr.
type ArrItem struct {
	ServerID          string   `json:"server_id"`
	InstanceName      string   `json:"instance_name"`
	InstanceKind      string   `json:"instance_kind"` // "sonarr" | "radarr"
	ExternalID        int64    `json:"external_id"`
	SeriesID          int64    `json:"series_id"`
	Kind              string   `json:"kind"` // "movie" | "episode"
	Library           string   `json:"library"`
	Title             string   `json:"title"`
	GrandparentTitle  string   `json:"grandparent_title"`
	ParentTitle       string   `json:"parent_title"`
	ParentIndex       int      `json:"parent_index"`
	ItemIndex         int      `json:"item_index"`
	Year              int      `json:"year"`
	Monitored         bool     `json:"monitored"`
	HasFile           bool     `json:"has_file"`
	Released          bool     `json:"released"`
	ReleaseAt         int64    `json:"release_at"`
	FilePath          string   `json:"file_path"`
	MappedPath        string   `json:"mapped_path"`
	PlexItemKey       string   `json:"plex_item_key"`
	QualityProfile    string   `json:"quality_profile"`
	QualityName       string   `json:"quality_name"`
	UpgradeAllowed    bool     `json:"upgrade_allowed"`
	CustomFormatScore int      `json:"custom_format_score"`
	CutoffFormatScore int      `json:"cutoff_format_score"`
	MinFormatScore    int      `json:"min_format_score"`
	QualityCutoffMet  bool     `json:"quality_cutoff_met"`
	ScoreCutoffMet    bool     `json:"score_cutoff_met"`
	CutoffMet         bool     `json:"cutoff_met"`
	CustomFormats     []string `json:"custom_formats"`
	SizeBytes         int64    `json:"size_bytes"`
	InQueue           bool     `json:"in_queue"`
	LastSearchedAt    int64    `json:"last_searched_at"`
	SearchCount       int      `json:"search_count"`
	LastSearchReason  string   `json:"last_search_reason"`
	UpdatedAt         int64    `json:"updated_at"`
}

// ArrItemID uniquely identifies an ArrItem for bulk actions.
type ArrItemID struct {
	InstanceName string `json:"instance_name"`
	Kind         string `json:"kind"`
	ExternalID   int64  `json:"external_id"`
}

// ArrQueueStrike tracks strikes for a single download in Sonarr/Radarr's queue.
type ArrQueueStrike struct {
	ServerID          string `json:"server_id"`
	InstanceName      string `json:"instance_name"`
	InstanceKind      string `json:"instance_kind"`
	QueueID           int64  `json:"queue_id"`
	DownloadID        string `json:"download_id"`
	Title             string `json:"title"`
	Protocol          string `json:"protocol"`
	DownloadClient    string `json:"download_client"`
	TrackedStatus     string `json:"tracked_status"`
	TrackedState      string `json:"tracked_state"`
	StatusMessage     string `json:"status_message"`
	SizeBytes         int64  `json:"size_bytes"`
	SizeLeftBytes     int64  `json:"size_left_bytes"`
	LastSizeLeftBytes int64  `json:"last_size_left_bytes"`
	SpeedBps          int64  `json:"speed_bps"`
	ETASeconds        int64  `json:"eta_seconds"`
	StalledStrikes    int    `json:"stalled_strikes"`
	SlowStrikes       int    `json:"slow_strikes"`
	ImportStrikes     int    `json:"import_strikes"`
	LastStrikeReason  string `json:"last_strike_reason"`
	LastStrikeKind    string `json:"last_strike_kind"`
	Ignored           bool   `json:"ignored"`
	FirstSeenAt       int64  `json:"first_seen_at"`
	LastCheckedAt     int64  `json:"last_checked_at"`
	LastProgressAt    int64  `json:"last_progress_at"`
}

// ArrAction records a smart search burst or queue cleaner strike/removal event.
type ArrAction struct {
	ID           int64  `json:"id"`
	ServerID     string `json:"server_id"`
	InstanceName string `json:"instance_name"`
	InstanceKind string `json:"instance_kind"`
	ActionType   string `json:"action_type"` // hunt_missing | hunt_cutoff | manual_search | strike | cleanup_remove | manual_remove
	Title        string `json:"title"`
	Library      string `json:"library"`
	Status       string `json:"status"` // complete | failed | dry_run | warning
	Detail       string `json:"detail"`
	Actor        string `json:"actor"`
	CreatedAt    int64  `json:"created_at"`
}

// ArrCounts summarizes Arr catalog & cleaner metrics for status panels and tab badges.
type ArrCounts struct {
	Total       int `json:"total"`
	Present     int `json:"present"`
	Missing     int `json:"missing"`
	CutoffMet   int `json:"cutoff_met"`
	CutoffUnmet int `json:"cutoff_unmet"`
	InQueue     int `json:"in_queue"`
	Strikes     int `json:"strikes"`
	QueueTotal  int `json:"queue_total"`
	Actions     int `json:"actions"`
}

const arrItemSelectCols = `server_id, instance_name, instance_kind, external_id, series_id, kind, library,
	title, grandparent_title, parent_title, parent_index, item_index, year,
	monitored, has_file, released, release_at, file_path, mapped_path, plex_item_key,
	quality_profile, quality_name, upgrade_allowed, custom_format_score, cutoff_format_score, min_format_score,
	quality_cutoff_met, score_cutoff_met, cutoff_met, custom_formats_json, size_bytes, in_queue,
	last_searched_at, search_count, last_search_reason, updated_at`

func scanArrItem(row scannerRow) (ArrItem, error) {
	var it ArrItem
	var mon, hasFile, rel, upg, qMet, sMet, cMet, inQ int
	var cfsRaw string
	err := row.Scan(
		&it.ServerID, &it.InstanceName, &it.InstanceKind, &it.ExternalID, &it.SeriesID, &it.Kind, &it.Library,
		&it.Title, &it.GrandparentTitle, &it.ParentTitle, &it.ParentIndex, &it.ItemIndex, &it.Year,
		&mon, &hasFile, &rel, &it.ReleaseAt, &it.FilePath, &it.MappedPath, &it.PlexItemKey,
		&it.QualityProfile, &it.QualityName, &upg, &it.CustomFormatScore, &it.CutoffFormatScore, &it.MinFormatScore,
		&qMet, &sMet, &cMet, &cfsRaw, &it.SizeBytes, &inQ,
		&it.LastSearchedAt, &it.SearchCount, &it.LastSearchReason, &it.UpdatedAt,
	)
	if err != nil {
		return it, err
	}
	it.Monitored = mon != 0
	it.HasFile = hasFile != 0
	it.Released = rel != 0
	it.UpgradeAllowed = upg != 0
	it.QualityCutoffMet = qMet != 0
	it.ScoreCutoffMet = sMet != 0
	it.CutoffMet = cMet != 0
	it.InQueue = inQ != 0
	_ = json.Unmarshal([]byte(cfsRaw), &it.CustomFormats)
	if it.CustomFormats == nil {
		it.CustomFormats = []string{}
	}
	return it, nil
}

// ReplaceArrInstanceItems upserts all synced items for one Sonarr/Radarr instance
// while preserving search history (last_searched_at, search_count, last_search_reason),
// and prunes items that no longer exist in that instance.
func (d *DB) ReplaceArrInstanceItems(serverID, instanceName string, items []ArrItem) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	stmt, err := tx.Prepare(`
		INSERT INTO arr_items(
			server_id, instance_name, instance_kind, external_id, series_id, kind, library,
			title, grandparent_title, parent_title, parent_index, item_index, year,
			monitored, has_file, released, release_at, file_path, mapped_path, plex_item_key,
			quality_profile, quality_name, upgrade_allowed, custom_format_score, cutoff_format_score, min_format_score,
			quality_cutoff_met, score_cutoff_met, cutoff_met, custom_formats_json, size_bytes, in_queue, updated_at
		) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(server_id, instance_name, kind, external_id) DO UPDATE SET
			instance_kind=excluded.instance_kind, series_id=excluded.series_id, library=excluded.library,
			title=excluded.title, grandparent_title=excluded.grandparent_title, parent_title=excluded.parent_title,
			parent_index=excluded.parent_index, item_index=excluded.item_index, year=excluded.year,
			monitored=excluded.monitored, has_file=excluded.has_file, released=excluded.released, release_at=excluded.release_at,
			file_path=excluded.file_path, mapped_path=excluded.mapped_path, plex_item_key=excluded.plex_item_key,
			quality_profile=excluded.quality_profile, quality_name=excluded.quality_name, upgrade_allowed=excluded.upgrade_allowed,
			custom_format_score=excluded.custom_format_score, cutoff_format_score=excluded.cutoff_format_score, min_format_score=excluded.min_format_score,
			quality_cutoff_met=excluded.quality_cutoff_met, score_cutoff_met=excluded.score_cutoff_met, cutoff_met=excluded.cutoff_met,
			custom_formats_json=excluded.custom_formats_json, size_bytes=excluded.size_bytes, in_queue=excluded.in_queue,
			updated_at=excluded.updated_at
	`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	now := time.Now().Unix()
	if now <= 0 {
		now = 1
	}
	for _, it := range items {
		cfs := it.CustomFormats
		if cfs == nil {
			cfs = []string{}
		}
		cfsJSON, _ := json.Marshal(cfs)
		if _, err := stmt.Exec(
			serverID, instanceName, it.InstanceKind, it.ExternalID, it.SeriesID, it.Kind, it.Library,
			it.Title, it.GrandparentTitle, it.ParentTitle, it.ParentIndex, it.ItemIndex, it.Year,
			boolInt(it.Monitored), boolInt(it.HasFile), boolInt(it.Released), it.ReleaseAt,
			it.FilePath, it.MappedPath, it.PlexItemKey,
			it.QualityProfile, it.QualityName, boolInt(it.UpgradeAllowed),
			it.CustomFormatScore, it.CutoffFormatScore, it.MinFormatScore,
			boolInt(it.QualityCutoffMet), boolInt(it.ScoreCutoffMet), boolInt(it.CutoffMet),
			string(cfsJSON), it.SizeBytes, boolInt(it.InQueue), now,
		); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`DELETE FROM arr_items WHERE server_id=? AND instance_name=? AND updated_at < ?`, serverID, instanceName, now); err != nil {
		return err
	}
	return tx.Commit()
}

// PruneRemovedArrInstances deletes catalog items and strikes for instances removed from configuration.
func (d *DB) PruneRemovedArrInstances(serverID string, activeNames []string) error {
	if len(activeNames) == 0 {
		if _, err := d.sql.Exec(`DELETE FROM arr_items WHERE server_id=?`, serverID); err != nil {
			return err
		}
		_, err := d.sql.Exec(`DELETE FROM arr_queue_strikes WHERE server_id=?`, serverID)
		return err
	}
	phs := make([]string, len(activeNames))
	args := make([]any, 0, len(activeNames)+1)
	args = append(args, serverID)
	for i, name := range activeNames {
		phs[i] = "?"
		args = append(args, name)
	}
	notIn := "instance_name NOT IN (" + strings.Join(phs, ",") + ")"
	if _, err := d.sql.Exec(`DELETE FROM arr_items WHERE server_id=? AND `+notIn, args...); err != nil {
		return err
	}
	_, err := d.sql.Exec(`DELETE FROM arr_queue_strikes WHERE server_id=? AND `+notIn, args...)
	return err
}

// ListPlexCatalogForArrMatch returns minimal Plex item metadata for matching Arr items.
type PlexMatchItem struct {
	Key              string
	Library          string
	Kind             string
	Title            string
	GrandparentTitle string
	ParentIndex      int
	ItemIndex        int
	FileParts        []MediaFilePart
}

func (d *DB) ListPlexCatalogForArrMatch(serverID string) ([]PlexMatchItem, error) {
	rows, err := d.sql.Query(`SELECT item_key, library, kind, title, grandparent_title, parent_index, item_index, file_parts_json FROM items WHERE server_id=?`, serverID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PlexMatchItem{}
	for rows.Next() {
		var it PlexMatchItem
		var partsRaw string
		if err := rows.Scan(&it.Key, &it.Library, &it.Kind, &it.Title, &it.GrandparentTitle, &it.ParentIndex, &it.ItemIndex, &partsRaw); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(partsRaw), &it.FileParts)
		out = append(out, it)
	}
	return out, rows.Err()
}

// UpdateArrPlexLinks updates plex_item_key links for existing arr_items (called after Plex sync).
func (d *DB) UpdateArrPlexLinks(serverID string, links map[ArrItemID]string) error {
	if len(links) == 0 {
		return nil
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.Prepare(`UPDATE arr_items SET plex_item_key=? WHERE server_id=? AND instance_name=? AND kind=? AND external_id=?`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for id, key := range links {
		if _, err := stmt.Exec(key, serverID, id.InstanceName, id.Kind, id.ExternalID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ListAllArrItemsForMatch returns all arr_items for a server to recompute Plex matches.
func (d *DB) ListAllArrItemsForMatch(serverID string) ([]ArrItem, error) {
	rows, err := d.sql.Query(`SELECT `+arrItemSelectCols+` FROM arr_items WHERE server_id=?`, serverID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ArrItem{}
	for rows.Next() {
		it, err := scanArrItem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// ArrItemQuery filters and paginates the Arr Missing / Cutoff Unmet views.
type ArrItemQuery struct {
	ServerID   string
	Mode       string // "missing" | "cutoff" | "all"
	Search     string
	Instance   string
	Kind       string
	Library    string
	Monitored  string // "true" | "false" | ""
	Released   string // "true" | "false" | ""
	Cutoff     string // "met" | "unmet" | ""
	HasFile    string // "true" | "false" | ""
	Sort       string
	Page       int
	PageSize   int
	ColumnText TableTextFilters
	Libraries  []string
}

type ArrItemPage struct {
	Items      []ArrItem `json:"items"`
	Total      int       `json:"total"`
	Page       int       `json:"page"`
	PageSize   int       `json:"page_size"`
	TotalPages int       `json:"total_pages"`
}

func buildArrItemWhere(q ArrItemQuery) (string, []any) {
	clauses := []string{"server_id=?"}
	args := []any{q.ServerID}
	switch q.Mode {
	case "missing":
		clauses = append(clauses, "has_file=0")
	case "cutoff":
		clauses = append(clauses, "has_file=1", "cutoff_met=0")
	}
	if len(q.Libraries) > 0 {
		appendInClause(&clauses, &args, "library", q.Libraries)
	}
	if q.Search != "" {
		appendTokenSearch(&clauses, &args, q.Search, "grandparent_title || ' ' || parent_title || ' ' || title || ' ' || instance_name || ' ' || library || ' ' || quality_profile || ' ' || quality_name")
	}
	appendColumnText(&clauses, &args, "grandparent_title || ' ' || title", q.ColumnText.Title)
	if q.Instance != "" {
		appendInClause(&clauses, &args, "instance_name", strings.Split(q.Instance, ","))
	}
	if q.Kind != "" {
		appendInClause(&clauses, &args, "kind", strings.Split(q.Kind, ","))
	}
	if q.Library != "" {
		appendInClause(&clauses, &args, "library", strings.Split(q.Library, ","))
	}
	if q.Monitored == "true" {
		clauses = append(clauses, "monitored=1")
	} else if q.Monitored == "false" {
		clauses = append(clauses, "monitored=0")
	}
	if q.Released == "true" {
		clauses = append(clauses, "released=1")
	} else if q.Released == "false" {
		clauses = append(clauses, "released=0")
	}
	if q.HasFile == "true" {
		clauses = append(clauses, "has_file=1")
	} else if q.HasFile == "false" {
		clauses = append(clauses, "has_file=0")
	}
	if q.Cutoff == "met" {
		clauses = append(clauses, "cutoff_met=1")
	} else if q.Cutoff == "unmet" {
		clauses = append(clauses, "cutoff_met=0")
	}
	return strings.Join(clauses, " AND "), args
}

func buildArrItemOrder(sort string) string {
	switch sort {
	case "title_asc":
		return "LOWER(CASE WHEN grandparent_title!='' THEN grandparent_title ELSE title END) ASC, parent_index ASC, item_index ASC, LOWER(title) ASC"
	case "title_desc":
		return "LOWER(CASE WHEN grandparent_title!='' THEN grandparent_title ELSE title END) DESC, parent_index DESC, item_index DESC, LOWER(title) DESC"
	case "instance_asc":
		return "LOWER(instance_name) ASC, LOWER(title) ASC"
	case "instance_desc":
		return "LOWER(instance_name) DESC, LOWER(title) ASC"
	case "library_asc":
		return "LOWER(library) ASC, LOWER(title) ASC"
	case "library_desc":
		return "LOWER(library) DESC, LOWER(title) ASC"
	case "score_asc":
		return "custom_format_score ASC, cutoff_format_score DESC, LOWER(title) ASC"
	case "score_desc":
		return "custom_format_score DESC, cutoff_format_score ASC, LOWER(title) ASC"
	case "searched_asc":
		return "last_searched_at ASC, release_at DESC, LOWER(title) ASC"
	case "searched_desc":
		return "last_searched_at DESC, release_at DESC, LOWER(title) ASC"
	case "release_asc":
		return "release_at ASC, LOWER(title) ASC"
	case "release_desc":
		return "release_at DESC, LOWER(title) ASC"
	default:
		return "monitored DESC, released DESC, last_searched_at ASC, release_at DESC, LOWER(grandparent_title) ASC, parent_index ASC, item_index ASC, LOWER(title) ASC"
	}
}

func (d *DB) QueryArrItems(q ArrItemQuery) (ArrItemPage, error) {
	q.Page, q.PageSize = clampPagination(q.Page, q.PageSize)
	where, args := buildArrItemWhere(q)
	var total int
	if err := d.sql.QueryRow("SELECT COUNT(*) FROM arr_items WHERE "+where, args...).Scan(&total); err != nil {
		return ArrItemPage{}, err
	}
	offset := (q.Page - 1) * q.PageSize
	query := fmt.Sprintf("SELECT %s FROM arr_items WHERE %s ORDER BY %s LIMIT ? OFFSET ?", arrItemSelectCols, where, buildArrItemOrder(q.Sort))
	rows, err := d.sql.Query(query, append(args, q.PageSize, offset)...)
	if err != nil {
		return ArrItemPage{}, err
	}
	defer rows.Close()
	items := []ArrItem{}
	for rows.Next() {
		it, err := scanArrItem(rows)
		if err != nil {
			return ArrItemPage{}, err
		}
		items = append(items, it)
	}
	return ArrItemPage{
		Items:      items,
		Total:      total,
		Page:       q.Page,
		PageSize:   q.PageSize,
		TotalPages: calcTotalPages(total, q.PageSize),
	}, rows.Err()
}

// QueryArrItemIDs returns up to limit matching ArrItemIDs for select-all-matching bulk search.
func (d *DB) QueryArrItemIDs(q ArrItemQuery, limit int) ([]ArrItemID, error) {
	if limit < 1 || limit > 5000 {
		limit = 5000
	}
	where, args := buildArrItemWhere(q)
	rows, err := d.sql.Query("SELECT instance_name, kind, external_id FROM arr_items WHERE "+where+" ORDER BY "+buildArrItemOrder(q.Sort)+" LIMIT ?", append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ArrItemID{}
	for rows.Next() {
		var id ArrItemID
		if err := rows.Scan(&id.InstanceName, &id.Kind, &id.ExternalID); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// GetArrItemsByIDs fetches specific ArrItems by composite ID.
func (d *DB) GetArrItemsByIDs(serverID string, ids []ArrItemID) ([]ArrItem, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	out := make([]ArrItem, 0, len(ids))
	for _, id := range ids {
		row := d.sql.QueryRow(`SELECT `+arrItemSelectCols+` FROM arr_items WHERE server_id=? AND instance_name=? AND kind=? AND external_id=?`,
			serverID, id.InstanceName, id.Kind, id.ExternalID)
		it, err := scanArrItem(row)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, nil
}

// PickHuntCandidates selects the next round-robin burst of missing or cutoff-unmet items
// respecting per-item cooldown, monitored/released filters, post-release grace period,
// and active download queue exclusion.
func (d *DB) PickHuntCandidates(serverID, instanceName, mode string, monitoredOnly, skipUnreleased bool, cooldownBefore, releaseBefore int64, limit int) ([]ArrItem, error) {
	if limit < 1 {
		return nil, nil
	}
	clauses := []string{"server_id=?", "instance_name=?", "in_queue=0", "(last_searched_at=0 OR last_searched_at<=?)"}
	args := []any{serverID, instanceName, cooldownBefore}
	if mode == "missing" {
		clauses = append(clauses, "has_file=0")
	} else {
		clauses = append(clauses, "has_file=1", "cutoff_met=0", "upgrade_allowed=1")
	}
	if monitoredOnly {
		clauses = append(clauses, "monitored=1")
	}
	if skipUnreleased {
		clauses = append(clauses, "released=1")
		if releaseBefore > 0 {
			clauses = append(clauses, "(release_at=0 OR release_at<=?)")
			args = append(args, releaseBefore)
		}
	}
	query := fmt.Sprintf(
		`SELECT %s FROM arr_items WHERE %s ORDER BY last_searched_at ASC, release_at DESC, external_id ASC LIMIT ?`,
		arrItemSelectCols, strings.Join(clauses, " AND "),
	)
	rows, err := d.sql.Query(query, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ArrItem{}
	for rows.Next() {
		it, err := scanArrItem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// MarkArrSeasonSearched updates round-robin search tracking for eligible episodes of a Sonarr season
// after a consolidated SeasonSearch command.
func (d *DB) MarkArrSeasonSearched(serverID, instanceName string, seriesID int64, seasonNumber int, mode, reason string, searchedAt int64) error {
	modeClause := "has_file=0"
	if mode == "cutoff" {
		modeClause = "has_file=1 AND cutoff_met=0 AND upgrade_allowed=1"
	}
	_, err := d.sql.Exec(
		`UPDATE arr_items SET last_searched_at=?, search_count=search_count+1, last_search_reason=? WHERE server_id=? AND instance_name=? AND kind='episode' AND series_id=? AND parent_index=? AND `+modeClause,
		searchedAt, reason, serverID, instanceName, seriesID, seasonNumber,
	)
	return err
}

// MarkArrItemSearched updates round-robin search tracking for an item.
func (d *DB) MarkArrItemSearched(serverID, instanceName, kind string, externalID int64, reason string, searchedAt int64) error {
	_, err := d.sql.Exec(
		`UPDATE arr_items SET last_searched_at=?, search_count=search_count+1, last_search_reason=? WHERE server_id=? AND instance_name=? AND kind=? AND external_id=?`,
		searchedAt, reason, serverID, instanceName, kind, externalID,
	)
	return err
}

// SetArrQueueMembership marks which external IDs are currently downloading in an instance's queue.
func (d *DB) SetArrQueueMembership(serverID, instanceName string, externalIDs []int64) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`UPDATE arr_items SET in_queue=0 WHERE server_id=? AND instance_name=?`, serverID, instanceName); err != nil {
		return err
	}
	if len(externalIDs) > 0 {
		stmt, err := tx.Prepare(`UPDATE arr_items SET in_queue=1 WHERE server_id=? AND instance_name=? AND external_id=?`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, id := range externalIDs {
			if _, err := stmt.Exec(serverID, instanceName, id); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// --- Queue Strikes ---

const strikeSelectCols = `server_id, instance_name, instance_kind, queue_id, download_id, title, protocol, download_client,
	tracked_status, tracked_state, status_message, size_bytes, size_left_bytes, last_size_left_bytes, speed_bps, eta_seconds,
	stalled_strikes, slow_strikes, import_strikes, last_strike_reason, last_strike_kind, ignored,
	first_seen_at, last_checked_at, last_progress_at`

func scanStrike(row scannerRow) (ArrQueueStrike, error) {
	var s ArrQueueStrike
	var ign int
	err := row.Scan(
		&s.ServerID, &s.InstanceName, &s.InstanceKind, &s.QueueID, &s.DownloadID, &s.Title, &s.Protocol, &s.DownloadClient,
		&s.TrackedStatus, &s.TrackedState, &s.StatusMessage, &s.SizeBytes, &s.SizeLeftBytes, &s.LastSizeLeftBytes, &s.SpeedBps, &s.ETASeconds,
		&s.StalledStrikes, &s.SlowStrikes, &s.ImportStrikes, &s.LastStrikeReason, &s.LastStrikeKind, &ign,
		&s.FirstSeenAt, &s.LastCheckedAt, &s.LastProgressAt,
	)
	s.Ignored = ign != 0
	return s, err
}

func (d *DB) ListArrQueueStrikes(serverID, instanceName string) ([]ArrQueueStrike, error) {
	clauses := []string{"server_id=?"}
	args := []any{serverID}
	if instanceName != "" {
		clauses = append(clauses, "instance_name=?")
		args = append(args, instanceName)
	}
	rows, err := d.sql.Query(`SELECT `+strikeSelectCols+` FROM arr_queue_strikes WHERE `+strings.Join(clauses, " AND ")+` ORDER BY (stalled_strikes+slow_strikes+import_strikes) DESC, last_checked_at DESC, LOWER(title) ASC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ArrQueueStrike{}
	for rows.Next() {
		s, err := scanStrike(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (d *DB) GetArrQueueStrike(serverID, instanceName, downloadID string) (*ArrQueueStrike, error) {
	row := d.sql.QueryRow(`SELECT `+strikeSelectCols+` FROM arr_queue_strikes WHERE server_id=? AND instance_name=? AND download_id=?`, serverID, instanceName, downloadID)
	s, err := scanStrike(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &s, nil
}

func (d *DB) UpsertArrQueueStrike(s ArrQueueStrike) error {
	_, err := d.sql.Exec(`
		INSERT INTO arr_queue_strikes(
			server_id, instance_name, instance_kind, queue_id, download_id, title, protocol, download_client,
			tracked_status, tracked_state, status_message, size_bytes, size_left_bytes, last_size_left_bytes, speed_bps, eta_seconds,
			stalled_strikes, slow_strikes, import_strikes, last_strike_reason, last_strike_kind, ignored,
			first_seen_at, last_checked_at, last_progress_at
		) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(server_id, instance_name, download_id) DO UPDATE SET
			instance_kind=excluded.instance_kind, queue_id=excluded.queue_id, title=excluded.title,
			protocol=excluded.protocol, download_client=excluded.download_client,
			tracked_status=excluded.tracked_status, tracked_state=excluded.tracked_state, status_message=excluded.status_message,
			size_bytes=excluded.size_bytes, size_left_bytes=excluded.size_left_bytes, last_size_left_bytes=excluded.last_size_left_bytes,
			speed_bps=excluded.speed_bps, eta_seconds=excluded.eta_seconds,
			stalled_strikes=excluded.stalled_strikes, slow_strikes=excluded.slow_strikes, import_strikes=excluded.import_strikes,
			last_strike_reason=excluded.last_strike_reason, last_strike_kind=excluded.last_strike_kind, ignored=excluded.ignored,
			last_checked_at=excluded.last_checked_at, last_progress_at=excluded.last_progress_at
	`,
		s.ServerID, s.InstanceName, s.InstanceKind, s.QueueID, s.DownloadID, s.Title, s.Protocol, s.DownloadClient,
		s.TrackedStatus, s.TrackedState, s.StatusMessage, s.SizeBytes, s.SizeLeftBytes, s.LastSizeLeftBytes, s.SpeedBps, s.ETASeconds,
		s.StalledStrikes, s.SlowStrikes, s.ImportStrikes, s.LastStrikeReason, s.LastStrikeKind, boolInt(s.Ignored),
		s.FirstSeenAt, s.LastCheckedAt, s.LastProgressAt,
	)
	return err
}

func (d *DB) DeleteArrQueueStrike(serverID, instanceName, downloadID string) error {
	_, err := d.sql.Exec(`DELETE FROM arr_queue_strikes WHERE server_id=? AND instance_name=? AND download_id=?`, serverID, instanceName, downloadID)
	return err
}

func (d *DB) ResetArrQueueStrikes(serverID, instanceName, downloadID string) error {
	if downloadID != "" {
		_, err := d.sql.Exec(`UPDATE arr_queue_strikes SET stalled_strikes=0, slow_strikes=0, import_strikes=0, last_strike_reason='', last_strike_kind='' WHERE server_id=? AND instance_name=? AND download_id=?`, serverID, instanceName, downloadID)
		return err
	}
	_, err := d.sql.Exec(`UPDATE arr_queue_strikes SET stalled_strikes=0, slow_strikes=0, import_strikes=0, last_strike_reason='', last_strike_kind='' WHERE server_id=?`, serverID)
	return err
}

func (d *DB) PruneArrQueueStrikes(serverID, instanceName string, activeDownloadIDs []string) error {
	if len(activeDownloadIDs) == 0 {
		_, err := d.sql.Exec(`DELETE FROM arr_queue_strikes WHERE server_id=? AND instance_name=?`, serverID, instanceName)
		return err
	}
	phs := make([]string, len(activeDownloadIDs))
	args := make([]any, 0, len(activeDownloadIDs)+2)
	args = append(args, serverID, instanceName)
	for i, id := range activeDownloadIDs {
		phs[i] = "?"
		args = append(args, id)
	}
	_, err := d.sql.Exec(`DELETE FROM arr_queue_strikes WHERE server_id=? AND instance_name=? AND download_id NOT IN (`+strings.Join(phs, ",")+`)`, args...)
	return err
}

// --- Arr Actions History ---

func (d *DB) AddArrAction(a ArrAction) {
	if a.CreatedAt == 0 {
		a.CreatedAt = time.Now().Unix()
	}
	if strings.TrimSpace(a.Actor) == "" {
		a.Actor = "system"
	}
	_, _ = d.sql.Exec(
		`INSERT INTO arr_actions(server_id, instance_name, instance_kind, action_type, title, library, status, detail, actor, created_at) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		a.ServerID, a.InstanceName, a.InstanceKind, a.ActionType, a.Title, a.Library, a.Status, a.Detail, a.Actor, a.CreatedAt,
	)
}

type ArrActionQuery struct {
	ServerID   string
	Search     string
	Instance   string
	ActionType string
	Status     string
	Since      int64
	Sort       string
	Page       int
	PageSize   int
}

type ArrActionPage struct {
	Items      []ArrAction `json:"items"`
	Total      int         `json:"total"`
	Page       int         `json:"page"`
	PageSize   int         `json:"page_size"`
	TotalPages int         `json:"total_pages"`
}

func (d *DB) QueryArrActions(q ArrActionQuery) (ArrActionPage, error) {
	q.Page, q.PageSize = clampPagination(q.Page, q.PageSize)
	clauses := []string{"server_id=?"}
	args := []any{q.ServerID}
	if q.Search != "" {
		appendTokenSearch(&clauses, &args, q.Search, "title || ' ' || instance_name || ' ' || library || ' ' || action_type || ' ' || detail || ' ' || actor")
	}
	if q.Instance != "" {
		appendInClause(&clauses, &args, "instance_name", strings.Split(q.Instance, ","))
	}
	if q.ActionType != "" {
		appendInClause(&clauses, &args, "action_type", strings.Split(q.ActionType, ","))
	}
	if q.Status != "" {
		appendInClause(&clauses, &args, "status", strings.Split(q.Status, ","))
	}
	if q.Since > 0 {
		clauses = append(clauses, "created_at>=?")
		args = append(args, q.Since)
	}
	where := strings.Join(clauses, " AND ")
	var total int
	if err := d.sql.QueryRow("SELECT COUNT(*) FROM arr_actions WHERE "+where, args...).Scan(&total); err != nil {
		return ArrActionPage{}, err
	}
	order := "created_at DESC, id DESC"
	switch q.Sort {
	case "time_asc":
		order = "created_at ASC, id ASC"
	case "title_asc":
		order = "LOWER(title) ASC, id DESC"
	case "title_desc":
		order = "LOWER(title) DESC, id DESC"
	case "instance_asc":
		order = "LOWER(instance_name) ASC, id DESC"
	case "instance_desc":
		order = "LOWER(instance_name) DESC, id DESC"
	case "type_asc":
		order = "action_type ASC, id DESC"
	case "type_desc":
		order = "action_type DESC, id DESC"
	case "status_asc":
		order = "status ASC, id DESC"
	case "status_desc":
		order = "status DESC, id DESC"
	}
	offset := (q.Page - 1) * q.PageSize
	rows, err := d.sql.Query(
		`SELECT id, server_id, instance_name, instance_kind, action_type, title, library, status, detail, actor, created_at FROM arr_actions WHERE `+where+` ORDER BY `+order+` LIMIT ? OFFSET ?`,
		append(args, q.PageSize, offset)...,
	)
	if err != nil {
		return ArrActionPage{}, err
	}
	defer rows.Close()
	out := []ArrAction{}
	for rows.Next() {
		var a ArrAction
		if err := rows.Scan(&a.ID, &a.ServerID, &a.InstanceName, &a.InstanceKind, &a.ActionType, &a.Title, &a.Library, &a.Status, &a.Detail, &a.Actor, &a.CreatedAt); err != nil {
			return ArrActionPage{}, err
		}
		out = append(out, a)
	}
	return ArrActionPage{
		Items:      out,
		Total:      total,
		Page:       q.Page,
		PageSize:   q.PageSize,
		TotalPages: calcTotalPages(total, q.PageSize),
	}, rows.Err()
}

func (d *DB) ClearArrActions(serverID string) error {
	_, err := d.sql.Exec(`DELETE FROM arr_actions WHERE server_id=?`, serverID)
	return err
}

func (d *DB) GetArrCounts(serverID string) ArrCounts {
	var c ArrCounts
	_ = d.sql.QueryRow(`
		SELECT
			COUNT(*),
			COALESCE(SUM(CASE WHEN has_file=1 THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN has_file=0 THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN has_file=1 AND cutoff_met=1 THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN has_file=1 AND cutoff_met=0 THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN in_queue=1 THEN 1 ELSE 0 END), 0)
		FROM arr_items WHERE server_id=?`, serverID).Scan(&c.Total, &c.Present, &c.Missing, &c.CutoffMet, &c.CutoffUnmet, &c.InQueue)
	_ = d.sql.QueryRow(`
		SELECT
			COUNT(*),
			COALESCE(SUM(CASE WHEN (stalled_strikes+slow_strikes+import_strikes)>0 THEN 1 ELSE 0 END), 0)
		FROM arr_queue_strikes WHERE server_id=?`, serverID).Scan(&c.QueueTotal, &c.Strikes)
	_ = d.sql.QueryRow(`SELECT COUNT(*) FROM arr_actions WHERE server_id=?`, serverID).Scan(&c.Actions)
	return c
}

// ArrFileCandidates returns lookup IDs only. Ownership must be confirmed live.
func (d *DB) ArrFileCandidates(server, key, kind, path string) ([]ArrItemID, error) {
	rows, err := d.sql.Query(`SELECT instance_name,kind,external_id FROM arr_items
	WHERE server_id=? AND kind=? AND (plex_item_key=? OR mapped_path=?)
	ORDER BY (mapped_path=?) DESC,instance_name,external_id LIMIT 64`, server, kind, key, path, path)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ArrItemID
	for rows.Next() {
		var id ArrItemID
		if err := rows.Scan(&id.InstanceName, &id.Kind, &id.ExternalID); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
