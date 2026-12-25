package db

import (
	"fmt"
	"strings"
)

type ItemQuery struct {
	AddedSince int64
	ColumnText TableTextFilters
	ServerID   string
	Search     string
	Library    string
	Status     string
	ArrStatus  string
	Cap        string
	Sort       string
	Page       int
	PageSize   int
	Enabled    []string
	Priority   []string
}

type ItemPage struct {
	Items      []MediaItem `json:"items"`
	Total      int         `json:"total"`
	Page       int         `json:"page"`
	PageSize   int         `json:"page_size"`
	TotalPages int         `json:"total_pages"`
}

func (d *DB) QueryItems(q ItemQuery) (ItemPage, error) {
	q.Page, q.PageSize = clampPagination(q.Page, q.PageSize)
	where, args := buildItemWhere(q)
	var total int
	if err := d.sql.QueryRow("SELECT COUNT(*) FROM items WHERE "+where, args...).Scan(&total); err != nil {
		return ItemPage{}, err
	}
	orderBy := buildItemOrder(q.Sort)
	offset := (q.Page - 1) * q.PageSize
	query := fmt.Sprintf(`SELECT %s, %s, %s FROM items WHERE %s ORDER BY %s LIMIT ? OFFSET ?`, itemSelectCols, itemTransferJSON, itemArrJSON, where, orderBy)
	rows, err := d.sql.Query(query, append(args, q.PageSize, offset)...)
	if err != nil {
		return ItemPage{}, err
	}
	defer rows.Close()
	items := []MediaItem{}
	for rows.Next() {
		item, err := scanMediaWithEnrichments(rows)
		if err != nil {
			return ItemPage{}, err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return ItemPage{}, err
	}
	return ItemPage{
		Items:      items,
		Total:      total,
		Page:       q.Page,
		PageSize:   q.PageSize,
		TotalPages: calcTotalPages(total, q.PageSize),
	}, nil
}

func appendTokenSearch(clauses *[]string, args *[]any, rawSearch, concatExpr string) {
	tokens := strings.Fields(strings.ToLower(strings.TrimSpace(rawSearch)))
	if len(tokens) > 10 {
		tokens = tokens[:10]
	}
	for _, tok := range tokens {
		*clauses = append(*clauses, "LOWER("+concatExpr+") LIKE ?")
		*args = append(*args, "%"+tok+"%")
	}
}

func buildItemWhere(q ItemQuery) (string, []any) {
	clauses := []string{"server_id=?"}
	args := []any{q.ServerID}
	if q.AddedSince > 0 {
		clauses = append(clauses, "added_at>=?")
		args = append(args, q.AddedSince)
	}
	if q.Search != "" {
		appendTokenSearch(&clauses, &args, q.Search, "grandparent_title || ' ' || parent_title || ' ' || title || ' ' || collection || ' ' || library")
	}
	appendColumnText(&clauses, &args, "grandparent_title || ' ' || title", q.ColumnText.Title)
	appendColumnText(&clauses, &args, "parent_title", q.ColumnText.Subtitle)
	if q.Library != "" {
		appendInClause(&clauses, &args, "library", strings.Split(q.Library, ","))
	}
	if q.Status != "" {
		analysis := []string{}
		transfer := []string{}
		for _, value := range strings.Split(q.Status, ",") {
			if strings.HasPrefix(value, "transfer:") {
				transfer = append(transfer, strings.TrimPrefix(value, "transfer:"))
			} else {
				analysis = append(analysis, value)
			}
		}
		terms := []string{}
		if len(analysis) > 0 {
			parts := []string{}
			appendInClause(&parts, &args, "status", analysis)
			terms = append(terms, strings.Join(parts, " AND "))
		}
		if len(transfer) > 0 {
			marks := make([]string, len(transfer))
			for i, value := range transfer {
				marks[i] = "?"
				args = append(args, value)
			}
			terms = append(terms, "(SELECT "+transferStateSQL+" FROM upload_jobs u WHERE u.server_id=items.server_id AND u.item_key=items.item_key AND "+currentTransferJob+" HAVING COUNT(*)>0) IN ("+strings.Join(marks, ",")+")")
		}

		clauses = append(clauses, "("+strings.Join(terms, " OR ")+")")
	}
	if q.ArrStatus != "" {
		arrTerms := []string{}
		for _, value := range strings.Split(q.ArrStatus, ",") {
			switch strings.TrimSpace(value) {
			case "present":
				arrTerms = append(arrTerms, "EXISTS(SELECT 1 FROM arr_items a WHERE a.server_id=items.server_id AND a.plex_item_key=items.item_key AND a.has_file=1)")
			case "missing":
				arrTerms = append(arrTerms, "EXISTS(SELECT 1 FROM arr_items a WHERE a.server_id=items.server_id AND a.plex_item_key=items.item_key AND a.has_file=0)")
			case "downloading":
				arrTerms = append(arrTerms, "EXISTS(SELECT 1 FROM arr_items a WHERE a.server_id=items.server_id AND a.plex_item_key=items.item_key AND a.in_queue=1)")
			case "cutoff_met":
				arrTerms = append(arrTerms, "EXISTS(SELECT 1 FROM arr_items a WHERE a.server_id=items.server_id AND a.plex_item_key=items.item_key AND a.has_file=1 AND a.cutoff_met=1)")
			case "cutoff_unmet":
				arrTerms = append(arrTerms, "EXISTS(SELECT 1 FROM arr_items a WHERE a.server_id=items.server_id AND a.plex_item_key=items.item_key AND a.has_file=1 AND a.cutoff_met=0)")
			case "unlinked":
				arrTerms = append(arrTerms, "NOT EXISTS(SELECT 1 FROM arr_items a WHERE a.server_id=items.server_id AND a.plex_item_key=items.item_key)")
			}
		}
		if len(arrTerms) > 0 {
			clauses = append(clauses, "("+strings.Join(arrTerms, " OR ")+")")
		}
	}
	if q.Cap != "" {
		capCol := map[string]string{
			"loudness": "miss_loudness", "voice": "miss_voice", "chapters": "miss_chapters",
			"intro": "miss_intro", "credits": "miss_credits", "ads": "miss_ads",
			"previews": "miss_previews", "deep_analysis": "miss_deep_analysis", "sonic": "miss_sonic",
		}
		var capClauses []string
		for _, c := range strings.Split(q.Cap, ",") {
			if col, ok := capCol[strings.TrimSpace(c)]; ok {
				capClauses = append(capClauses, col+"=1")
			}
		}
		if len(capClauses) > 0 {
			clauses = append(clauses, "("+strings.Join(capClauses, " OR ")+")")
		}
	}
	return strings.Join(clauses, " AND "), args
}

func buildItemOrder(sort string) string {
	switch sort {
	case "alphabetical":
		return "LOWER(title) ASC"
	case "alphabetical_desc":
		return "LOWER(title) DESC"
	case "library_asc":
		return "LOWER(library) ASC, LOWER(title) ASC"
	case "library_desc":
		return "LOWER(library) DESC, LOWER(title) ASC"
	case "status_asc":
		return "status ASC, LOWER(title) ASC"
	case "status_desc":
		return "status DESC, LOWER(title) ASC"
	case "capability_asc":
		return "json_array_length(missing_json) ASC, LOWER(title) ASC"
	case "capability_desc":
		return "json_array_length(missing_json) DESC, LOWER(title) ASC"
	case "newest_first":
		return "added_at DESC, LOWER(title) ASC"
	case "oldest_first":
		return "added_at ASC, LOWER(title) ASC"
	case "largest_first":
		return "bytes DESC, LOWER(title) ASC"
	case "smallest_first":
		return "bytes ASC, LOWER(title) ASC"
	case "fewest_attempts_first":
		return "attempts ASC, added_at DESC"
	case "score_asc":
		return "COALESCE((SELECT a.custom_format_score FROM arr_items a WHERE a.server_id=items.server_id AND a.plex_item_key=items.item_key ORDER BY a.has_file DESC, a.custom_format_score DESC LIMIT 1), -2147483648) ASC, LOWER(title) ASC"
	case "score_desc":
		return "COALESCE((SELECT a.custom_format_score FROM arr_items a WHERE a.server_id=items.server_id AND a.plex_item_key=items.item_key ORDER BY a.has_file DESC, a.custom_format_score DESC LIMIT 1), -2147483648) DESC, LOWER(title) ASC"
	case "cutoff_asc":
		return "COALESCE((SELECT CASE WHEN a.has_file=0 THEN 0 WHEN a.cutoff_met=0 THEN 1 ELSE 2 END FROM arr_items a WHERE a.server_id=items.server_id AND a.plex_item_key=items.item_key ORDER BY a.has_file DESC LIMIT 1), 3) ASC, LOWER(title) ASC"
	case "cutoff_desc":
		return "COALESCE((SELECT CASE WHEN a.has_file=0 THEN 0 WHEN a.cutoff_met=0 THEN 1 ELSE 2 END FROM arr_items a WHERE a.server_id=items.server_id AND a.plex_item_key=items.item_key ORDER BY a.has_file DESC LIMIT 1), -1) DESC, LOWER(title) ASC"
	default:
		return "CASE WHEN priority_pos > 0 THEN 0 ELSE 1 END ASC, priority_pos ASC, LOWER(grandparent_title) ASC, parent_index ASC, item_index ASC, LOWER(title) ASC"
	}
}

type GroupRow struct {
	Transfer   *MediaTransferState `json:"transfer,omitempty"`
	Arr        *GroupArrState      `json:"arr,omitempty"`
	Library    string              `json:"library"`
	Kind       string              `json:"kind"`
	GroupTitle string              `json:"group_title"`
	SubTitle   string              `json:"sub_title"`
	Total      int                 `json:"total"`
	Complete   int                 `json:"complete"`
	Remaining  int                 `json:"remaining"`
	Issues     int                 `json:"issues"`
	Bytes      int64               `json:"bytes"`
}

type GroupPage struct {
	Groups     []GroupRow `json:"groups"`
	Total      int        `json:"total"`
	Page       int        `json:"page"`
	PageSize   int        `json:"page_size"`
	TotalPages int        `json:"total_pages"`
}

func (d *DB) QueryGroups(q ItemQuery) (GroupPage, error) {
	q.Page, q.PageSize = clampPagination(q.Page, q.PageSize)
	textFilters := q.ColumnText
	q.ColumnText = TableTextFilters{}
	where, args := buildItemWhere(q)
	groupExpr := catalogGroupTitle
	subExpr := catalogGroupSubtitle
	clauses := []string{where}
	appendColumnText(&clauses, &args, groupExpr, textFilters.Title)
	appendColumnText(&clauses, &args, subExpr, textFilters.Subtitle)
	where = strings.Join(clauses, " AND ")
	countSQL := fmt.Sprintf(`SELECT COUNT(*) FROM (SELECT 1 FROM items WHERE %s GROUP BY library, %s, %s)`, where, groupExpr, subExpr)
	var total int
	if err := d.sql.QueryRow(countSQL, args...).Scan(&total); err != nil {
		return GroupPage{}, err
	}
	offset := (q.Page - 1) * q.PageSize
	var groupOrder string
	switch q.Sort {
	case "alphabetical":
		groupOrder = "LOWER(gtitle) ASC, MIN(parent_index) ASC"
	case "alphabetical_desc":
		groupOrder = "LOWER(gtitle) DESC, MIN(parent_index) ASC"
	case "library_asc":
		groupOrder = "LOWER(library) ASC, LOWER(gtitle) ASC, MIN(parent_index) ASC"
	case "library_desc":
		groupOrder = "LOWER(library) DESC, LOWER(gtitle) ASC, MIN(parent_index) ASC"
	case "sub_asc":
		groupOrder = "LOWER(stitle) ASC, LOWER(gtitle) ASC"
	case "sub_desc":
		groupOrder = "LOWER(stitle) DESC, LOWER(gtitle) ASC"
	case "largest_first":
		groupOrder = "COALESCE(SUM(bytes), 0) DESC, LOWER(gtitle) ASC"
	case "smallest_first":
		groupOrder = "COALESCE(SUM(bytes), 0) ASC, LOWER(gtitle) ASC"
	case "newest_first":
		groupOrder = "MAX(added_at) DESC, LOWER(gtitle) ASC"
	case "oldest_first":
		groupOrder = "MIN(added_at) ASC, LOWER(gtitle) ASC"
	case "progress_asc":
		groupOrder = "AVG(CASE WHEN status='complete' THEN 1.0 ELSE 0.0 END) ASC, LOWER(gtitle) ASC"
	case "progress_desc":
		groupOrder = "AVG(CASE WHEN status='complete' THEN 1.0 ELSE 0.0 END) DESC, LOWER(gtitle) ASC"
	default:
		groupOrder = "SUM(CASE WHEN status != 'complete' AND skipped=0 THEN 1 ELSE 0 END) DESC, LOWER(gtitle) ASC, MIN(parent_index) ASC"
	}
	query := fmt.Sprintf(`
		SELECT library, MAX(kind), %s AS gtitle, %s AS stitle,
		       COUNT(*),
		       SUM(CASE WHEN status='complete' THEN 1 ELSE 0 END),
		       SUM(CASE WHEN status != 'complete' AND skipped=0 THEN 1 ELSE 0 END),
		       SUM(CASE WHEN status IN ('exhausted','retry','blocked') THEN 1 ELSE 0 END),
		       COALESCE(SUM(bytes), 0)
		FROM items WHERE %s
		GROUP BY library, gtitle, stitle
		ORDER BY %s
		LIMIT ? OFFSET ?`, groupExpr, subExpr, where, groupOrder)
	rows, err := d.sql.Query(query, append(args, q.PageSize, offset)...)
	if err != nil {
		return GroupPage{}, err
	}
	defer rows.Close()
	groups := []GroupRow{}
	for rows.Next() {
		var g GroupRow
		if err := rows.Scan(&g.Library, &g.Kind, &g.GroupTitle, &g.SubTitle, &g.Total, &g.Complete, &g.Remaining, &g.Issues, &g.Bytes); err != nil {
			return GroupPage{}, err
		}
		groups = append(groups, g)
	}
	if err := rows.Err(); err != nil {
		return GroupPage{}, err
	}
	_ = rows.Close()
	if err := d.groupTransfers(where, append([]any{}, args...), groups); err != nil {
		return GroupPage{}, err
	}
	if err := d.groupArrStates(where, append([]any{}, args...), groups); err != nil {
		return GroupPage{}, err
	}
	return GroupPage{
		Groups:     groups,
		Total:      total,
		Page:       q.Page,
		PageSize:   q.PageSize,
		TotalPages: calcTotalPages(total, q.PageSize),
	}, rows.Err()
}

func (d *DB) WalkItems(q ItemQuery, visit func(MediaItem) error) error {
	where, args := buildItemWhere(q)
	rows, err := d.sql.Query("SELECT "+itemSelectCols+","+itemTransferJSON+","+itemArrJSON+" FROM items WHERE "+where+" ORDER BY "+buildItemOrder(q.Sort), args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		item, err := scanMediaWithEnrichments(rows)
		if err != nil {
			return err
		}
		if err = visit(item); err != nil {
			return err
		}
	}
	return rows.Err()
}
