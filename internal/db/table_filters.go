package db

import "strings"

// TableTextFilters keeps text matches on the same query as pagination and export.
type TableTextFilters struct {
	Title    string
	Subtitle string
	Actor    string
	Message  string
}

type HistoryColumnFilters struct {
	Text    TableTextFilters
	Added   string
	Missing string
}

type BlocklistColumnFilters struct {
	Text       TableTextFilters
	Capability string
}

func appendColumnText(clauses *[]string, args *[]any, column, value string) {
	if value = strings.TrimSpace(value); value != "" {
		*clauses = append(*clauses, "INSTR(LOWER("+column+"), LOWER(?)) > 0")
		*args = append(*args, value)
	}
}

func actorColumn(column string) string {
	return "CASE WHEN LOWER(TRIM(" + column + ")) IN ('','system','system auto','system (auto)','system:auto','system-auto') THEN 'system' ELSE TRIM(" + column + ") END"
}
