package db

import (
	"database/sql"
	"encoding/json"
	"strings"
)

// MediaArrState summarizes Sonarr/Radarr availability and Custom Format score/cutoff status for a Plex item.
type MediaArrState struct {
	InstanceName      string   `json:"instance_name"`
	InstanceKind      string   `json:"instance_kind"`
	ExternalID        int64    `json:"external_id"`
	Monitored         bool     `json:"monitored"`
	HasFile           bool     `json:"has_file"`
	InQueue           bool     `json:"in_queue"`
	QualityProfile    string   `json:"quality_profile"`
	QualityName       string   `json:"quality_name"`
	UpgradeAllowed    bool     `json:"upgrade_allowed"`
	CustomFormatScore int      `json:"custom_format_score"`
	CutoffFormatScore int      `json:"cutoff_format_score"`
	ScoreCutoffMet    bool     `json:"score_cutoff_met"`
	QualityCutoffMet  bool     `json:"quality_cutoff_met"`
	CutoffMet         bool     `json:"cutoff_met"`
	CustomFormats     []string `json:"custom_formats,omitempty"`
	LastSearchedAt    int64    `json:"last_searched_at"`
}

// GroupArrState summarizes Sonarr/Radarr availability and cutoff counts across a grouped series/season/collection row.
type GroupArrState struct {
	Tracked   int `json:"tracked"`
	Present   int `json:"present"`
	Missing   int `json:"missing"`
	CutoffMet int `json:"cutoff_met"`
	Unmet     int `json:"unmet"`
}

const itemArrJSON = `(SELECT json_object(
	'instance_name', a.instance_name,
	'instance_kind', a.instance_kind,
	'external_id', a.external_id,
	'monitored', CASE WHEN a.monitored!=0 THEN json('true') ELSE json('false') END,
	'has_file', CASE WHEN a.has_file!=0 THEN json('true') ELSE json('false') END,
	'in_queue', CASE WHEN a.in_queue!=0 THEN json('true') ELSE json('false') END,
	'quality_profile', a.quality_profile,
	'quality_name', a.quality_name,
	'upgrade_allowed', CASE WHEN a.upgrade_allowed!=0 THEN json('true') ELSE json('false') END,
	'custom_format_score', a.custom_format_score,
	'cutoff_format_score', a.cutoff_format_score,
	'score_cutoff_met', CASE WHEN a.score_cutoff_met!=0 THEN json('true') ELSE json('false') END,
	'quality_cutoff_met', CASE WHEN a.quality_cutoff_met!=0 THEN json('true') ELSE json('false') END,
	'cutoff_met', CASE WHEN a.cutoff_met!=0 THEN json('true') ELSE json('false') END,
	'custom_formats', json(a.custom_formats_json),
	'last_searched_at', a.last_searched_at
) FROM arr_items a WHERE a.server_id=items.server_id AND a.plex_item_key=items.item_key AND a.plex_item_key<>'' ORDER BY a.has_file DESC, a.custom_format_score DESC LIMIT 1)`

func scanMediaWithEnrichments(row scannerRow) (MediaItem, error) {
	var transferRaw, arrRaw sql.NullString
	item, err := scanMediaItem(row, &transferRaw, &arrRaw)
	if err != nil {
		return item, err
	}
	if transferRaw.Valid {
		if err := json.Unmarshal([]byte(transferRaw.String), &item.Transfer); err != nil {
			return item, err
		}
	}
	if arrRaw.Valid {
		if err := json.Unmarshal([]byte(arrRaw.String), &item.Arr); err != nil {
			return item, err
		}
	}
	return item, nil
}

func (d *DB) groupArrStates(where string, args []any, groups []GroupRow) error {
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
	query := `WITH members AS (SELECT server_id,item_key,library,` + catalogGroupTitle + ` AS gtitle,` + catalogGroupSubtitle + ` AS stitle FROM items WHERE ` + where + `)
		SELECT m.library, m.gtitle, m.stitle,
			COUNT(*),
			COALESCE(SUM(CASE WHEN a.has_file=1 THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN a.has_file=0 THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN a.has_file=1 AND a.cutoff_met=1 THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN a.has_file=1 AND a.cutoff_met=0 THEN 1 ELSE 0 END), 0)
		FROM members m
		JOIN arr_items a ON a.server_id=m.server_id AND a.plex_item_key=m.item_key
		WHERE (` + strings.Join(matches, " OR ") + `)
		GROUP BY m.library, m.gtitle, m.stitle`
	rows, err := d.sql.Query(query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var library, title, subtitle string
		var state GroupArrState
		if err := rows.Scan(&library, &title, &subtitle, &state.Tracked, &state.Present, &state.Missing, &state.CutoffMet, &state.Unmet); err != nil {
			return err
		}
		groups[byKey[[3]string{library, title, subtitle}]].Arr = &state
	}
	return rows.Err()
}
