package freellmdb

import (
	"database/sql"
	"fmt"
	"net/url"
	"strings"
)

// Ported from FreeLLMAPI server/src/db/migrations (up() only).

// 20260729_000001_custom_model_endpoint_identity.ts
const modelsColumns20260729 = `
      id INTEGER PRIMARY KEY AUTOINCREMENT,
      platform TEXT NOT NULL,
      model_id TEXT NOT NULL,
      display_name TEXT NOT NULL,
      intelligence_rank INTEGER NOT NULL,
      speed_rank INTEGER NOT NULL,
      size_label TEXT NOT NULL DEFAULT '',
      rpm_limit INTEGER,
      rpd_limit INTEGER,
      tpm_limit INTEGER,
      tpd_limit INTEGER,
      monthly_token_budget TEXT NOT NULL DEFAULT '',
      context_window INTEGER,
      enabled INTEGER NOT NULL DEFAULT 1,
      supports_vision INTEGER NOT NULL DEFAULT 0,
      key_id INTEGER,
      supports_tools INTEGER NOT NULL DEFAULT 0,
      paid_input_per_m REAL,
      paid_output_per_m REAL,
      source TEXT NOT NULL DEFAULT 'catalog'`

const carriedColumns20260729 = "id, platform, model_id, display_name, intelligence_rank, speed_rank, " +
	"size_label, rpm_limit, rpd_limit, tpm_limit, tpd_limit, " +
	"monthly_token_budget, context_window, enabled, supports_vision, key_id, " +
	"supports_tools, paid_input_per_m, paid_output_per_m, source"

// childTablesOfModels20260729 discovers tables referencing models from the
// schema rather than hard-coding them.
func childTablesOfModels20260729(tx *sql.Tx) ([]string, error) {
	rows, err := tx.Query(`
    SELECT name FROM sqlite_master
     WHERE type = 'table' AND name NOT LIKE 'sqlite_%' AND name <> 'models'
     ORDER BY name
  `)
	if err != nil {
		return nil, err
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return nil, err
		}
		tables = append(tables, name)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}

	var children []string
	for _, table := range tables {
		fkRows, err := tx.Query(fmt.Sprintf(`PRAGMA foreign_key_list("%s")`, table))
		if err != nil {
			return nil, err
		}
		cols, err := fkRows.Columns()
		if err != nil {
			fkRows.Close()
			return nil, err
		}
		tableIdx := -1
		for i, c := range cols {
			if c == "table" {
				tableIdx = i
				break
			}
		}
		isChild := false
		for fkRows.Next() {
			holders := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range holders {
				ptrs[i] = &holders[i]
			}
			if err := fkRows.Scan(ptrs...); err != nil {
				fkRows.Close()
				return nil, err
			}
			if tableIdx >= 0 {
				if ref, ok := holders[tableIdx].(string); ok && ref == "models" {
					isChild = true
				}
			}
		}
		if err := fkRows.Err(); err != nil {
			fkRows.Close()
			return nil, err
		}
		if err := fkRows.Close(); err != nil {
			return nil, err
		}
		if isChild {
			children = append(children, table)
		}
	}
	return children, nil
}

func rebuildModels20260729(tx *sql.Tx, extraColumns, copiedColumns, unique string) error {
	children, err := childTablesOfModels20260729(tx)
	if err != nil {
		return err
	}
	// AUTOINCREMENT's high-water mark (see original for rationale).
	seq, hasSeq, err := queryInt(tx, "SELECT seq FROM sqlite_sequence WHERE name = 'models'")
	if err != nil {
		return err
	}
	for _, child := range children {
		if err := exec(tx, fmt.Sprintf(`CREATE TEMP TABLE "_endpoint_identity_%s" AS SELECT * FROM "%s"`, child, child)); err != nil {
			return err
		}
		if err := exec(tx, fmt.Sprintf(`DELETE FROM "%s"`, child)); err != nil {
			return err
		}
	}

	// Original ran these four statements in one db.exec template; split into
	// separate Exec calls (same statement text) since database/sql drivers
	// are not guaranteed to run multi-statement strings.
	if err := exec(tx, `
    CREATE TABLE models_endpoint_identity (`+modelsColumns20260729+extraColumns+`,
      `+unique+`
    );`); err != nil {
		return err
	}
	if err := exec(tx, `
    INSERT INTO models_endpoint_identity (`+copiedColumns+`)
      SELECT `+copiedColumns+` FROM models;`); err != nil {
		return err
	}
	if err := exec(tx, `
    DROP TABLE models;`); err != nil {
		return err
	}
	if err := exec(tx, `
    ALTER TABLE models_endpoint_identity RENAME TO models;
  `); err != nil {
		return err
	}

	if hasSeq {
		res, err := tx.Exec("UPDATE sqlite_sequence SET seq = ? WHERE name = 'models' AND seq < ?", seq, seq)
		if err != nil {
			return err
		}
		changes, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if changes == 0 {
			_, exists, err := queryInt(tx, "SELECT 1 FROM sqlite_sequence WHERE name = 'models'")
			if err != nil {
				return err
			}
			if !exists {
				if err := exec(tx, "INSERT INTO sqlite_sequence (name, seq) VALUES ('models', ?)", seq); err != nil {
					return err
				}
			}
		}
	}

	for _, child := range children {
		if err := exec(tx, fmt.Sprintf(`INSERT INTO "%s" SELECT * FROM "_endpoint_identity_%s"`, child, child)); err != nil {
			return err
		}
		if err := exec(tx, fmt.Sprintf(`DROP TABLE "_endpoint_identity_%s"`, child)); err != nil {
			return err
		}
	}
	return nil
}

func up20260729_000001_custom_model_endpoint_identity(tx *sql.Tx, dbPath string) error {
	if err := rebuildModels20260729(
		tx,
		",\n      endpoint_scope TEXT NOT NULL DEFAULT ''",
		carriedColumns20260729,
		"UNIQUE(platform, model_id, endpoint_scope)",
	); err != nil {
		return err
	}

	// Backfill: a custom row's scope is the base_url of the key it is bound to.
	rows, err := tx.Query(`
    SELECT m.id AS id, k.base_url AS base_url
      FROM models m
      JOIN api_keys k ON k.id = m.key_id AND k.platform = 'custom'
     WHERE m.platform = 'custom' AND k.base_url IS NOT NULL AND k.base_url <> ''
  `)
	if err != nil {
		return err
	}
	type boundRow struct {
		id      int64
		baseURL string
	}
	var bound []boundRow
	for rows.Next() {
		var r boundRow
		if err := rows.Scan(&r.id, &r.baseURL); err != nil {
			rows.Close()
			return err
		}
		bound = append(bound, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, row := range bound {
		scope := strings.TrimRight(strings.TrimSpace(row.baseURL), "/")
		if err := exec(tx, "UPDATE models SET endpoint_scope = ? WHERE id = ?", scope, row.id); err != nil {
			return err
		}
	}

	return exec(tx, `
    CREATE INDEX IF NOT EXISTS idx_models_endpoint_scope
      ON models(endpoint_scope) WHERE endpoint_scope <> '';
  `)
}

// 20260802_000001_custom_endpoint_host_labels.ts

// hostOf20260802 mirrors JS `new URL(baseUrl).host || null`: requires a
// scheme, lowercases the hostname and drops a scheme-default port.
func hostOf20260802(baseURL sql.NullString) string {
	if !baseURL.Valid || baseURL.String == "" {
		return ""
	}
	u, err := url.Parse(baseURL.String)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	hostname := strings.ToLower(u.Hostname())
	if hostname == "" {
		return ""
	}
	host := hostname
	if strings.Contains(hostname, ":") {
		// IPv6 literal: JS URL.host keeps the brackets.
		host = "[" + hostname + "]"
	}
	port := u.Port()
	if port != "" {
		isDefault := (u.Scheme == "http" && port == "80") ||
			(u.Scheme == "https" && port == "443") ||
			(u.Scheme == "ws" && port == "80") ||
			(u.Scheme == "wss" && port == "443") ||
			(u.Scheme == "ftp" && port == "21")
		if !isDefault {
			host += ":" + port
		}
	}
	return host
}

func up20260802_000001_custom_endpoint_host_labels(tx *sql.Tx, dbPath string) error {
	rows, err := tx.Query(
		"SELECT id, base_url FROM api_keys WHERE platform = 'custom' AND label = 'Custom'",
	)
	if err != nil {
		return err
	}
	type keyRow struct {
		id      int64
		baseURL sql.NullString
	}
	var keyRows []keyRow
	for rows.Next() {
		var r keyRow
		if err := rows.Scan(&r.id, &r.baseURL); err != nil {
			rows.Close()
			return err
		}
		keyRows = append(keyRows, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, row := range keyRows {
		if host := hostOf20260802(row.baseURL); host != "" {
			if err := exec(tx, "UPDATE api_keys SET label = ? WHERE id = ?", host, row.id); err != nil {
				return err
			}
		}
	}
	return nil
}

// 20260805_000001_key_model_scope.ts
func up20260805_000001_key_model_scope(tx *sql.Tx, dbPath string) error {
	has, err := hasColumn(tx, "api_keys", "model_scope_json")
	if err != nil {
		return err
	}
	if !has {
		return exec(tx, "ALTER TABLE api_keys ADD COLUMN model_scope_json TEXT")
	}
	return nil
}

// 20260805_000002_client_profiles.ts
func up20260805_000002_client_profiles(tx *sql.Tx, dbPath string) error {
	return exec(tx, `
    CREATE TABLE IF NOT EXISTS client_profiles (
      id INTEGER PRIMARY KEY AUTOINCREMENT,
      name TEXT NOT NULL,
      token_hash TEXT NOT NULL UNIQUE,
      encrypted_key TEXT NOT NULL,
      iv TEXT NOT NULL,
      auth_tag TEXT NOT NULL,
      system_prompt TEXT,
      enabled INTEGER NOT NULL DEFAULT 1,
      created_at TEXT NOT NULL DEFAULT (datetime('now')),
      updated_at TEXT NOT NULL DEFAULT (datetime('now'))
    );
  `)
}

// 20260810_000001_api_key_proxy.ts
func up20260810_000001_api_key_proxy(tx *sql.Tx, dbPath string) error {
	for _, column := range []string{"proxy_encrypted", "proxy_iv", "proxy_auth_tag"} {
		has, err := hasColumn(tx, "api_keys", column)
		if err != nil {
			return err
		}
		if !has {
			if err := exec(tx, fmt.Sprintf("ALTER TABLE api_keys ADD COLUMN %s TEXT", column)); err != nil {
				return err
			}
		}
	}
	return nil
}

// 20260819_000001_custom_model_tombstones.ts
func up20260819_000001_custom_model_tombstones(tx *sql.Tx, dbPath string) error {
	return exec(tx, `
    CREATE TABLE IF NOT EXISTS custom_model_tombstones (
      endpoint_scope TEXT NOT NULL,
      model_id TEXT NOT NULL,
      created_at TEXT NOT NULL DEFAULT (datetime('now')),
      PRIMARY KEY (endpoint_scope, model_id)
    );
  `)
}

// 20260820_000001_playground_conversations.ts
func up20260820_000001_playground_conversations(tx *sql.Tx, dbPath string) error {
	if err := exec(tx, `
    CREATE TABLE IF NOT EXISTS playground_conversations (
      id INTEGER PRIMARY KEY AUTOINCREMENT,
      title TEXT NOT NULL DEFAULT '',
      messages_json TEXT NOT NULL DEFAULT '[]',
      model TEXT,
      system_prompt TEXT,
      created_at_ms INTEGER NOT NULL,
      updated_at_ms INTEGER NOT NULL
    );`); err != nil {
		return err
	}
	return exec(tx, `
    -- The sidebar's only query: most recently touched first.
    CREATE INDEX IF NOT EXISTS idx_playground_conversations_updated
      ON playground_conversations(updated_at_ms DESC);
  `)
}

// 20260823_000001_server_logs.ts
func up20260823_000001_server_logs(tx *sql.Tx, dbPath string) error {
	if err := exec(tx, `
    CREATE TABLE IF NOT EXISTS server_logs (
      id INTEGER PRIMARY KEY,
      level TEXT CHECK(level IN ('warn','error')),
      source TEXT,
      provider TEXT,
      model TEXT,
      event TEXT,
      request_id TEXT,
      message TEXT NOT NULL,
      created_at_ms INTEGER NOT NULL
    );`); err != nil {
		return err
	}
	return exec(tx, `
    CREATE INDEX IF NOT EXISTS idx_server_logs_created
      ON server_logs(created_at_ms, id);
  `)
}

// 20260823_000002_backups_table.ts
func up20260823_000002_backups_table(tx *sql.Tx, dbPath string) error {
	return exec(tx, `
    CREATE TABLE IF NOT EXISTS backups (
      id INTEGER PRIMARY KEY AUTOINCREMENT,
      filename TEXT NOT NULL,
      filepath TEXT,
      filesize INTEGER NOT NULL,
      is_full INTEGER NOT NULL DEFAULT 1,
      source TEXT NOT NULL DEFAULT 'manual',
      created_at TEXT NOT NULL,
      tables_json TEXT NOT NULL DEFAULT '[]'
    )
  `)
}

// 20260823_000003_attempt_key_label.ts
func up20260823_000003_attempt_key_label(tx *sql.Tx, dbPath string) error {
	has, err := hasColumn(tx, "request_attempts", "key_label")
	if err != nil {
		return err
	}
	if !has {
		return exec(tx, "ALTER TABLE request_attempts ADD COLUMN key_label TEXT")
	}
	return nil
}

// 20260823_000004_profile_auto_include.ts
func up20260823_000004_profile_auto_include(tx *sql.Tx, dbPath string) error {
	has, err := hasColumn(tx, "profiles", "auto_include_new_models")
	if err != nil {
		return err
	}
	if !has {
		return exec(tx, "ALTER TABLE profiles ADD COLUMN auto_include_new_models INTEGER NOT NULL DEFAULT 1")
	}
	return nil
}

// 20260901_000001_idempotency_claims.ts
func up20260901_000001_idempotency_claims(tx *sql.Tx, dbPath string) error {
	if err := exec(tx, `
    CREATE TABLE IF NOT EXISTS idempotency_claims (
      id INTEGER PRIMARY KEY AUTOINCREMENT,
      key_hash TEXT NOT NULL UNIQUE,
      request_fingerprint TEXT NOT NULL,
      response_status INTEGER NOT NULL,
      response_body TEXT NOT NULL,
      execution_id TEXT,
      created_at_ms INTEGER NOT NULL,
      expires_at_ms INTEGER NOT NULL
    );`); err != nil {
		return err
	}
	return exec(tx, `
    -- The only lookup is by key hash; expiry sweeps scan expires_at.
    CREATE INDEX IF NOT EXISTS idx_idempotency_claims_expires
      ON idempotency_claims(expires_at_ms);
  `)
}

// 20260901_000002_quota_observation_lookup.ts
func up20260901_000002_quota_observation_lookup(tx *sql.Tx, dbPath string) error {
	if err := exec(tx, `
    CREATE INDEX IF NOT EXISTS idx_provider_quota_observations_latest
      ON provider_quota_observations(platform, key_id, quota_pool_key, metric, observed_at DESC, created_at DESC);`); err != nil {
		return err
	}
	return exec(tx, `
    CREATE INDEX IF NOT EXISTS idx_provider_quota_observations_created_at
      ON provider_quota_observations(created_at);
  `)
}

// 20260901_000003_request_caller.ts
func up20260901_000003_request_caller(tx *sql.Tx, dbPath string) error {
	has, err := hasColumn(tx, "requests", "caller")
	if err != nil {
		return err
	}
	if !has {
		return exec(tx, "ALTER TABLE requests ADD COLUMN caller TEXT")
	}
	return nil
}

// 20260902_000001_analytics_latency_percentile_index.ts
func up20260902_000001_analytics_latency_percentile_index(tx *sql.Tx, dbPath string) error {
	return exec(tx, `
    CREATE INDEX IF NOT EXISTS idx_requests_created_latency
      ON requests(created_at, latency_ms);
  `)
}

// 20260903_000001_mcp_enabled_default.ts
func up20260903_000001_mcp_enabled_default(tx *sql.Tx, dbPath string) error {
	const settingKey = "enable_mcp"
	var existing sql.NullString
	err := tx.QueryRow("SELECT value FROM settings WHERE key = ?", settingKey).Scan(&existing)
	if err == nil {
		return nil
	}
	if err != sql.ErrNoRows {
		return err
	}

	count, _, err := queryInt(tx, "SELECT COUNT(*) AS count FROM api_keys")
	if err != nil {
		return err
	}
	isExistingInstall := count > 0

	value := "0"
	if isExistingInstall {
		value = "1"
	}
	return exec(tx, "INSERT INTO settings (key, value) VALUES (?, ?)", settingKey, value)
}
