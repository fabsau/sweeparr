package db

import (
	"database/sql"
	"fmt"
	"os"
	"strings"
	"sync"

	_ "modernc.org/sqlite"
)

// ErrNotFound is returned when a requested row does not exist.
var ErrNotFound = sql.ErrNoRows

type DB struct {
	sql           *sql.DB
	settingsMu    sync.RWMutex
	settingsCache map[string]string
	reserveMu     sync.Mutex
}

func Open(path string) (*DB, error) {
	dsn := fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(15000)&_pragma=cache_size(-8192)&_pragma=temp_store(MEMORY)&_pragma=mmap_size(33554432)&_pragma=journal_size_limit(4194304)&_pragma=foreign_keys(ON)&_pragma=secure_delete(ON)", path)
	conn, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	if path == ":memory:" {
		// Each connection would otherwise get its own empty in-memory database.
		conn.SetMaxOpenConns(1)
		conn.SetMaxIdleConns(1)
	} else {
		conn.SetMaxOpenConns(16) // Allow concurrent reads during catalog sync writes in WAL mode.
		conn.SetMaxIdleConns(8)
	}
	d := &DB{sql: conn, settingsCache: map[string]string{}}
	if err := d.migrate(); err != nil {
		_ = conn.Close()
		return nil, err
	}
	if path != "" && path != ":memory:" && !strings.HasPrefix(path, "file::memory:") {
		_ = os.Chmod(path, 0o600)
	}
	return d, nil
}

func (d *DB) Close() error {
	return d.sql.Close()
}

func (d *DB) migrate() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS users (
			id TEXT PRIMARY KEY,
			username TEXT NOT NULL COLLATE NOCASE UNIQUE,
			display_name TEXT NOT NULL DEFAULT '',
			email TEXT NOT NULL DEFAULT '',
			password_hash TEXT NOT NULL DEFAULT '',
			role TEXT NOT NULL DEFAULT 'viewer',
			oidc_subject TEXT NOT NULL DEFAULT '',
			oidc_issuer TEXT NOT NULL DEFAULT '',
			allowed_servers_json TEXT NOT NULL DEFAULT '[]',
			can_create_api_keys INTEGER NOT NULL DEFAULT 0,
			require_mfa INTEGER NOT NULL DEFAULT 0,
			require_passkey INTEGER NOT NULL DEFAULT 0,
			must_change_password INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL
		);`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_users_oidc ON users(oidc_issuer, oidc_subject) WHERE oidc_subject<>'';`,
		`CREATE TABLE IF NOT EXISTS sessions (
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			token_hash TEXT NOT NULL UNIQUE,
			ip_address TEXT NOT NULL DEFAULT '',
			user_agent TEXT NOT NULL DEFAULT '',
			login_method TEXT NOT NULL,
			reauth_at INTEGER NOT NULL DEFAULT 0,
			mfa_stage TEXT NOT NULL DEFAULT '',
			mfa_pending INTEGER NOT NULL DEFAULT 0,
			expires_at INTEGER NOT NULL,
			created_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS recovery_codes (
 user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 code_hash TEXT NOT NULL,
 PRIMARY KEY(user_id,code_hash)
 );`,
		`CREATE TABLE IF NOT EXISTS webauthn_credentials (
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			label TEXT NOT NULL DEFAULT 'Passkey',
			credential_json TEXT NOT NULL,
			created_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS api_keys (
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			name TEXT NOT NULL,
			prefix TEXT NOT NULL,
			key_hash TEXT NOT NULL UNIQUE,
			scopes_json TEXT NOT NULL DEFAULT '["read"]',
			allowed_servers_json TEXT NOT NULL DEFAULT '[]',
			allowed_libraries_json TEXT NOT NULL DEFAULT '[]',
			last_used_at INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS servers (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			kind TEXT NOT NULL DEFAULT 'plex',
			url TEXT NOT NULL,
			token_enc TEXT NOT NULL DEFAULT '',
			ssl_verify INTEGER NOT NULL DEFAULT 1,
			enabled INTEGER NOT NULL DEFAULT 1,
			config_json TEXT NOT NULL,
			created_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS items (
			server_id TEXT NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
			item_key TEXT NOT NULL,
			rating_key TEXT NOT NULL,
			library TEXT NOT NULL,
			kind TEXT NOT NULL,
			title TEXT NOT NULL,
			grandparent_title TEXT NOT NULL DEFAULT '',
			parent_title TEXT NOT NULL DEFAULT '',
			year INTEGER NOT NULL DEFAULT 0,
			parent_index INTEGER NOT NULL DEFAULT 0,
			item_index INTEGER NOT NULL DEFAULT 0,
			bytes INTEGER NOT NULL DEFAULT 0,
			parts_json TEXT NOT NULL DEFAULT '[]',
			file_parts_json TEXT NOT NULL DEFAULT '[]',
			missing_json TEXT NOT NULL DEFAULT '[]',
			miss_loudness INTEGER NOT NULL DEFAULT 0,
			miss_voice INTEGER NOT NULL DEFAULT 0,
			miss_chapters INTEGER NOT NULL DEFAULT 0,
			miss_intro INTEGER NOT NULL DEFAULT 0,
			miss_credits INTEGER NOT NULL DEFAULT 0,
			miss_ads INTEGER NOT NULL DEFAULT 0,
			miss_previews INTEGER NOT NULL DEFAULT 0,
			miss_deep_analysis INTEGER NOT NULL DEFAULT 0,
			miss_sonic INTEGER NOT NULL DEFAULT 0,
			status TEXT NOT NULL DEFAULT 'pending',
			attempts INTEGER NOT NULL DEFAULT 0,
			priority_pos INTEGER NOT NULL DEFAULT 0,
			skipped INTEGER NOT NULL DEFAULT 0,
			next_retry_at INTEGER NOT NULL DEFAULT 0,
			last_error TEXT NOT NULL DEFAULT '',
			added_at INTEGER NOT NULL DEFAULT 0,
			updated_at INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (server_id, item_key)
		);`,
		`CREATE INDEX IF NOT EXISTS idx_items_server_status ON items(server_id, status, library);`,
		`CREATE INDEX IF NOT EXISTS idx_items_server_prio ON items(server_id, priority_pos);`,
		`CREATE INDEX IF NOT EXISTS idx_items_server_next ON items(server_id, skipped, status, next_retry_at, priority_pos);`,
		`CREATE INDEX IF NOT EXISTS idx_items_server_group ON items(server_id, library, grandparent_title, parent_title);`,
		`CREATE TABLE IF NOT EXISTS analysis_progress (
 server_id TEXT NOT NULL,item_key TEXT NOT NULL, state TEXT NOT NULL,
 PRIMARY KEY(server_id,item_key), FOREIGN KEY(server_id,item_key) REFERENCES items(server_id,item_key) ON DELETE CASCADE
 );`,
		`CREATE TABLE IF NOT EXISTS chapterless_parts (
 server_id TEXT NOT NULL,item_key TEXT NOT NULL,parts_json TEXT NOT NULL,
 PRIMARY KEY(server_id,item_key), FOREIGN KEY(server_id,item_key) REFERENCES items(server_id,item_key) ON DELETE CASCADE
 );`,
		`CREATE TABLE IF NOT EXISTS import_observations (
 server_id TEXT NOT NULL REFERENCES servers(id) ON DELETE CASCADE, path TEXT NOT NULL, identity TEXT NOT NULL, observed_at INTEGER NOT NULL,
 PRIMARY KEY(server_id,path)
 );`,
		`CREATE TABLE IF NOT EXISTS upload_jobs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			server_id TEXT NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
			item_key TEXT NOT NULL,
			kind TEXT NOT NULL,
			title TEXT NOT NULL,
			library TEXT NOT NULL,
			source_path TEXT NOT NULL,
			identity TEXT NOT NULL,
			status TEXT NOT NULL,
			scan_verified INTEGER NOT NULL DEFAULT 0,
			analysis_verified INTEGER NOT NULL DEFAULT 0,
			verified_part_key TEXT NOT NULL DEFAULT '',
			bytes INTEGER NOT NULL,
			attempts INTEGER NOT NULL DEFAULT 0,
			next_at INTEGER NOT NULL DEFAULT 0,
			finished_at INTEGER NOT NULL DEFAULT 0,
			error TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL,
			history_hidden INTEGER NOT NULL DEFAULT 0,
			task_json TEXT NOT NULL DEFAULT 'null',
			execution_json TEXT NOT NULL DEFAULT 'null',
			account_wait TEXT NOT NULL DEFAULT '',
			UNIQUE(server_id, source_path, identity)
		);`,
		`CREATE INDEX IF NOT EXISTS idx_upload_jobs_queue ON upload_jobs(server_id, status, next_at, id);`,
		`CREATE INDEX IF NOT EXISTS idx_upload_jobs_scan ON upload_jobs(server_id, item_key, status);`,
		`CREATE TABLE IF NOT EXISTS transfer_accounts (
		 server_id TEXT NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
		 service_key TEXT NOT NULL, remote TEXT NOT NULL,
		 blocked_until INTEGER NOT NULL DEFAULT 0, reason TEXT NOT NULL DEFAULT '',
		 failures INTEGER NOT NULL DEFAULT 0, updated_at INTEGER NOT NULL DEFAULT 0,
		 PRIMARY KEY(server_id,service_key,remote)
		);`,
		`CREATE TABLE IF NOT EXISTS transfer_account_pools (
		 server_id TEXT NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
		 service_key TEXT NOT NULL, pool_key TEXT NOT NULL, active_remote TEXT NOT NULL DEFAULT '',
		 blocked_until INTEGER NOT NULL DEFAULT 0, reason TEXT NOT NULL DEFAULT '', updated_at INTEGER NOT NULL DEFAULT 0,
		 PRIMARY KEY(server_id,service_key,pool_key)
		);`,
		`CREATE TABLE IF NOT EXISTS upload_rate_leases (
			server_id TEXT NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
			client_key TEXT NOT NULL,
			baseline INTEGER NOT NULL,
			applied INTEGER NOT NULL,
			pending INTEGER NOT NULL,
			PRIMARY KEY(server_id,client_key)
		);`,
		`CREATE TABLE IF NOT EXISTS reservations (
			server_id TEXT NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
			part_key TEXT NOT NULL,
			bytes INTEGER NOT NULL,
			expires_at INTEGER NOT NULL,
			PRIMARY KEY (server_id, part_key)
		);`,
		`CREATE TABLE IF NOT EXISTS events (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			server_id TEXT NOT NULL DEFAULT '',
			ts INTEGER NOT NULL,
			level TEXT NOT NULL,
			category TEXT NOT NULL,
			message TEXT NOT NULL
		);`,
		`CREATE INDEX IF NOT EXISTS idx_events_server_id ON events(server_id, id DESC);`,
		`CREATE TABLE IF NOT EXISTS library_prefs (
			server_id TEXT NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
			library TEXT NOT NULL,
			disabled_caps_json TEXT NOT NULL DEFAULT '[]',
			PRIMARY KEY (server_id, library)
		);`,
		`CREATE TABLE IF NOT EXISTS user_mfa (
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			name TEXT NOT NULL DEFAULT 'Authenticator',
			secret_enc TEXT NOT NULL,
			last_used_step INTEGER NOT NULL DEFAULT -1,
			created_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS scan_history (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			server_id TEXT NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
			item_key TEXT NOT NULL,
			title TEXT NOT NULL,
			library TEXT NOT NULL,
			kind TEXT NOT NULL,
			status TEXT NOT NULL,
			detail TEXT NOT NULL DEFAULT '',
			duration_ms INTEGER NOT NULL DEFAULT 0,
			finished_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS app_settings (
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL DEFAULT ''
		);`,
		`CREATE INDEX IF NOT EXISTS idx_scan_history_server ON scan_history(server_id, id DESC);`,
		`CREATE TABLE IF NOT EXISTS arr_items (
			server_id TEXT NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
			instance_name TEXT NOT NULL,
			instance_kind TEXT NOT NULL,
			external_id INTEGER NOT NULL,
			series_id INTEGER NOT NULL DEFAULT 0,
			kind TEXT NOT NULL,
			library TEXT NOT NULL DEFAULT '',
			title TEXT NOT NULL,
			grandparent_title TEXT NOT NULL DEFAULT '',
			parent_title TEXT NOT NULL DEFAULT '',
			parent_index INTEGER NOT NULL DEFAULT 0,
			item_index INTEGER NOT NULL DEFAULT 0,
			year INTEGER NOT NULL DEFAULT 0,
			monitored INTEGER NOT NULL DEFAULT 1,
			has_file INTEGER NOT NULL DEFAULT 0,
			released INTEGER NOT NULL DEFAULT 1,
			release_at INTEGER NOT NULL DEFAULT 0,
			file_path TEXT NOT NULL DEFAULT '',
			mapped_path TEXT NOT NULL DEFAULT '',
			plex_item_key TEXT NOT NULL DEFAULT '',
			quality_profile TEXT NOT NULL DEFAULT '',
			quality_name TEXT NOT NULL DEFAULT '',
			upgrade_allowed INTEGER NOT NULL DEFAULT 1,
			custom_format_score INTEGER NOT NULL DEFAULT 0,
			cutoff_format_score INTEGER NOT NULL DEFAULT 0,
			min_format_score INTEGER NOT NULL DEFAULT 0,
			quality_cutoff_met INTEGER NOT NULL DEFAULT 0,
			score_cutoff_met INTEGER NOT NULL DEFAULT 0,
			cutoff_met INTEGER NOT NULL DEFAULT 0,
			custom_formats_json TEXT NOT NULL DEFAULT '[]',
			size_bytes INTEGER NOT NULL DEFAULT 0,
			in_queue INTEGER NOT NULL DEFAULT 0,
			last_searched_at INTEGER NOT NULL DEFAULT 0,
			search_count INTEGER NOT NULL DEFAULT 0,
			last_search_reason TEXT NOT NULL DEFAULT '',
			updated_at INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (server_id, instance_name, kind, external_id)
		);`,
		`CREATE INDEX IF NOT EXISTS idx_arr_items_plex ON arr_items(server_id, plex_item_key) WHERE plex_item_key<>'';`,
		`CREATE INDEX IF NOT EXISTS idx_arr_items_server_plex_rank ON arr_items(server_id, plex_item_key, has_file DESC, custom_format_score DESC);`,
		`CREATE INDEX IF NOT EXISTS idx_arr_items_hunt ON arr_items(server_id, has_file, cutoff_met, monitored, last_searched_at);`,
		`CREATE INDEX IF NOT EXISTS idx_arr_items_inst ON arr_items(server_id, instance_name, updated_at);`,
		`CREATE TABLE IF NOT EXISTS arr_queue_strikes (
			server_id TEXT NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
			instance_name TEXT NOT NULL,
			instance_kind TEXT NOT NULL,
			queue_id INTEGER NOT NULL,
			download_id TEXT NOT NULL,
			title TEXT NOT NULL,
			protocol TEXT NOT NULL DEFAULT '',
			download_client TEXT NOT NULL DEFAULT '',
			tracked_status TEXT NOT NULL DEFAULT '',
			tracked_state TEXT NOT NULL DEFAULT '',
			status_message TEXT NOT NULL DEFAULT '',
			size_bytes INTEGER NOT NULL DEFAULT 0,
			size_left_bytes INTEGER NOT NULL DEFAULT 0,
			last_size_left_bytes INTEGER NOT NULL DEFAULT 0,
			speed_bps INTEGER NOT NULL DEFAULT 0,
			eta_seconds INTEGER NOT NULL DEFAULT 0,
			stalled_strikes INTEGER NOT NULL DEFAULT 0,
			slow_strikes INTEGER NOT NULL DEFAULT 0,
			import_strikes INTEGER NOT NULL DEFAULT 0,
			last_strike_reason TEXT NOT NULL DEFAULT '',
			last_strike_kind TEXT NOT NULL DEFAULT '',
			ignored INTEGER NOT NULL DEFAULT 0,
			first_seen_at INTEGER NOT NULL DEFAULT 0,
			last_checked_at INTEGER NOT NULL DEFAULT 0,
			last_progress_at INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (server_id, instance_name, download_id)
		);`,
		`CREATE INDEX IF NOT EXISTS idx_arr_strikes_server ON arr_queue_strikes(server_id, instance_name, last_checked_at DESC);`,
		`CREATE TABLE IF NOT EXISTS arr_actions (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			server_id TEXT NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
			instance_name TEXT NOT NULL,
			instance_kind TEXT NOT NULL,
			action_type TEXT NOT NULL,
			title TEXT NOT NULL,
			library TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL,
			detail TEXT NOT NULL DEFAULT '',
			actor TEXT NOT NULL DEFAULT 'system',
			created_at INTEGER NOT NULL
		);`,
		`CREATE INDEX IF NOT EXISTS idx_arr_actions_server ON arr_actions(server_id, id DESC);`,
		`CREATE TABLE IF NOT EXISTS analysis_reservations (
			server_id TEXT PRIMARY KEY REFERENCES servers(id) ON DELETE CASCADE,
			operation_id TEXT NOT NULL,
			provider TEXT NOT NULL,
			capability TEXT NOT NULL,
			subject_kind TEXT NOT NULL,
			subject_key TEXT NOT NULL,
			item_key TEXT NOT NULL,
			rating_key TEXT NOT NULL,
			library TEXT NOT NULL,
			season_key TEXT NOT NULL DEFAULT '',
			file_version TEXT NOT NULL DEFAULT '',
			part_key TEXT NOT NULL DEFAULT '',
			file_path TEXT NOT NULL DEFAULT '',
			file_identity TEXT NOT NULL DEFAULT '',
			external_job_id TEXT NOT NULL DEFAULT '',
			external_job_chain_json TEXT NOT NULL DEFAULT '[]',
			attempt INTEGER NOT NULL DEFAULT 1,
			lifecycle TEXT NOT NULL,
			queue_reason TEXT NOT NULL DEFAULT '',
			detail TEXT NOT NULL DEFAULT '',
			reserved_at INTEGER NOT NULL DEFAULT 0,
			submitted_at INTEGER NOT NULL DEFAULT 0,
			started_at INTEGER NOT NULL DEFAULT 0,
			last_seen_at INTEGER NOT NULL DEFAULT 0,
			start_deadline_at INTEGER NOT NULL DEFAULT 0,
			complete_deadline_at INTEGER NOT NULL DEFAULT 0,
			updated_at INTEGER NOT NULL DEFAULT 0,
			baseline_json TEXT NOT NULL DEFAULT ''
		);`,
		`CREATE TABLE IF NOT EXISTS season_analysis_batches (
			server_id TEXT NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
			library TEXT NOT NULL,
			season_key TEXT NOT NULL,
			fingerprint TEXT NOT NULL DEFAULT '',
			pending_fingerprint TEXT NOT NULL DEFAULT '',
			first_seen_at INTEGER NOT NULL DEFAULT 0,
			last_change_at INTEGER NOT NULL DEFAULT 0,
			quiet_until INTEGER NOT NULL DEFAULT 0,
			max_wait_until INTEGER NOT NULL DEFAULT 0,
			attempts INTEGER NOT NULL DEFAULT 0,
			last_requested_at INTEGER NOT NULL DEFAULT 0,
			next_retry_at INTEGER NOT NULL DEFAULT 0,
			exhausted INTEGER NOT NULL DEFAULT 0,
			exhausted_fingerprint TEXT NOT NULL DEFAULT '',
			active_operation_id TEXT NOT NULL DEFAULT '',
			last_error TEXT NOT NULL DEFAULT '',
			updated_at INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (server_id, library, season_key)
		);`,
	}
	for _, s := range stmts {
		if _, err := d.sql.Exec(s); err != nil {
			return fmt.Errorf("migrate: %w", err)
		}
	}
	for _, query := range []string{`SELECT task_json,history_hidden,execution_json,account_wait FROM upload_jobs LIMIT 0`, `SELECT login_method,reauth_at,mfa_stage FROM sessions LIMIT 0`, `SELECT last_used_step FROM user_mfa LIMIT 0`} {
		if err := d.checkSchemaQuery(query); err != nil {
			return err
		}
	}

	for _, query := range []string{
		`CREATE INDEX IF NOT EXISTS idx_upload_jobs_visible ON upload_jobs(server_id,status) WHERE history_hidden=0`,
		`CREATE INDEX IF NOT EXISTS idx_upload_jobs_current_part ON upload_jobs(server_id,item_key,source_path,id DESC)`,
	} {
		if _, err := d.sql.Exec(query); err != nil {
			return err
		}
	}

	// Idempotent column additions for existing installations
	_, _ = d.sql.Exec(`ALTER TABLE upload_jobs ADD COLUMN analysis_verified INTEGER NOT NULL DEFAULT 0`)
	_, _ = d.sql.Exec(`ALTER TABLE upload_jobs ADD COLUMN verified_part_key TEXT NOT NULL DEFAULT ''`)
	_, _ = d.sql.Exec(`ALTER TABLE items ADD COLUMN file_parts_json TEXT NOT NULL DEFAULT '[]'`)
	_, _ = d.sql.Exec(`ALTER TABLE api_keys ADD COLUMN allowed_servers_json TEXT NOT NULL DEFAULT '[]'`)
	_, _ = d.sql.Exec(`ALTER TABLE api_keys ADD COLUMN allowed_libraries_json TEXT NOT NULL DEFAULT '[]'`)
	_, _ = d.sql.Exec(`ALTER TABLE api_keys ADD COLUMN expires_at INTEGER NOT NULL DEFAULT 0`)
	_, _ = d.sql.Exec(`ALTER TABLE items ADD COLUMN collection TEXT NOT NULL DEFAULT ''`)
	_, _ = d.sql.Exec(`ALTER TABLE items ADD COLUMN is_dvr INTEGER NOT NULL DEFAULT 0`)
	_, _ = d.sql.Exec(`ALTER TABLE items ADD COLUMN queued_by TEXT NOT NULL DEFAULT ''`)
	_, _ = d.sql.Exec(`ALTER TABLE items ADD COLUMN queued_reason TEXT NOT NULL DEFAULT ''`)
	_, _ = d.sql.Exec(`ALTER TABLE items ADD COLUMN blocklisted_by TEXT NOT NULL DEFAULT ''`)
	_, _ = d.sql.Exec(`ALTER TABLE items ADD COLUMN blocklisted_at INTEGER NOT NULL DEFAULT 0`)
	_, _ = d.sql.Exec(`ALTER TABLE scan_history ADD COLUMN added_caps_json TEXT NOT NULL DEFAULT '[]'`)
	_, _ = d.sql.Exec(`ALTER TABLE scan_history ADD COLUMN missing_caps_json TEXT NOT NULL DEFAULT '[]'`)
	_, _ = d.sql.Exec(`ALTER TABLE scan_history ADD COLUMN bytes INTEGER NOT NULL DEFAULT 0`)
	_, _ = d.sql.Exec(`ALTER TABLE scan_history ADD COLUMN queued_by TEXT NOT NULL DEFAULT ''`)
	_, _ = d.sql.Exec(`ALTER TABLE scan_history ADD COLUMN queued_reason TEXT NOT NULL DEFAULT ''`)
	_, _ = d.sql.Exec(`ALTER TABLE upload_jobs ADD COLUMN evidence_json TEXT NOT NULL DEFAULT '[]'`)
	_, _ = d.sql.Exec(`ALTER TABLE events ADD COLUMN occurrences INTEGER NOT NULL DEFAULT 1`)
	_, _ = d.sql.Exec(`ALTER TABLE events ADD COLUMN username TEXT NOT NULL DEFAULT ''`)
	_, _ = d.sql.Exec(`ALTER TABLE library_prefs ADD COLUMN cap_modes_json TEXT NOT NULL DEFAULT '{}'`)
	_, _ = d.sql.Exec(`ALTER TABLE items ADD COLUMN season_key TEXT NOT NULL DEFAULT ''`)
	_, _ = d.sql.Exec(`ALTER TABLE items ADD COLUMN year INTEGER NOT NULL DEFAULT 0`)
	_, _ = d.sql.Exec(`CREATE INDEX IF NOT EXISTS idx_items_server_season ON items(server_id, library, season_key) WHERE season_key<>''`)
	_, _ = d.sql.Exec(`CREATE INDEX IF NOT EXISTS idx_sessions_user ON sessions(user_id)`)
	_, _ = d.sql.Exec(`CREATE INDEX IF NOT EXISTS idx_passkeys_user ON webauthn_credentials(user_id)`)
	_, _ = d.sql.Exec(`CREATE INDEX IF NOT EXISTS idx_api_keys_user ON api_keys(user_id)`)
	_, _ = d.sql.Exec(`CREATE INDEX IF NOT EXISTS idx_items_server_skipped ON items(server_id, skipped, updated_at DESC)`)
	_, _ = d.sql.Exec(`CREATE INDEX IF NOT EXISTS idx_items_activity_queue ON items(server_id, skipped, status, priority_pos, added_at, item_key)`)
	_, _ = d.sql.Exec(`CREATE INDEX IF NOT EXISTS idx_upload_jobs_waiting_scan ON upload_jobs(server_id, item_key, kind, status)`)
	_, _ = d.sql.Exec(`ALTER TABLE analysis_reservations ADD COLUMN baseline_json TEXT NOT NULL DEFAULT ''`)
	return nil
}

type scannerRow interface {
	Scan(dest ...any) error
}

func appendInClause(clauses *[]string, args *[]any, col string, values []string) {
	if len(values) == 0 {
		return
	}
	phs := make([]string, len(values))
	for i, v := range values {
		phs[i] = "?"
		*args = append(*args, strings.TrimSpace(v))
	}
	*clauses = append(*clauses, col+" IN ("+strings.Join(phs, ",")+")")
}

func clampPagination(page, pageSize int) (int, int) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 250 {
		pageSize = 50
	}
	return page, pageSize
}

func calcTotalPages(total, pageSize int) int {
	if total <= 0 || pageSize <= 0 {
		return 1
	}
	return (total + pageSize - 1) / pageSize
}

func (d *DB) checkSchemaQuery(query string) error {
	rows, err := d.sql.Query(query)
	if err != nil {
		return fmt.Errorf("development database schema changed; use a fresh development database: %w", err)
	}
	defer rows.Close()
	return nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
