package freellmdb

import (
	"bytes"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"math"
	"strings"
)

// batch_c.go ports the up() functions of the FreeLLMAPI migrations
// 20260903_000002 through 20261104_000001 listed below. The original
// down() functions are not ported (up-only, like the rest of this
// package). SQL text is kept as close to the original template
// literals as possible so sqlite_master entries match.

// --- 20260903_000002_response_cache.ts ---

func up20260903_000002_response_cache(tx *sql.Tx, dbPath string) error {
	return exec(tx, `
    CREATE TABLE IF NOT EXISTS response_cache (
      cache_key TEXT PRIMARY KEY,
      body_json TEXT NOT NULL,
      platform TEXT NOT NULL,
      model_id TEXT NOT NULL,
      key_id INTEGER,
      prompt_tokens INTEGER NOT NULL,
      completion_tokens INTEGER NOT NULL,
      hit_count INTEGER NOT NULL DEFAULT 0,
      created_at_ms INTEGER NOT NULL,
      last_hit_at_ms INTEGER,
      expires_at_ms INTEGER NOT NULL
    );

    -- Startup purge and expiry sweeps scan by TTL.
    CREATE INDEX IF NOT EXISTS idx_response_cache_expires
      ON response_cache(expires_at_ms);
  `)
}

// --- 20260904_000001_key_monthly_budget.ts ---

func up20260904_000001_key_monthly_budget(tx *sql.Tx, dbPath string) error {
	if err := addColumnIfMissing(tx, "api_keys", "monthly_request_cap", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	return addColumnIfMissing(tx, "api_keys", "monthly_token_cap", "INTEGER NOT NULL DEFAULT 0")
}

// --- 20260913_000001_request_model_attribution.ts ---

func up20260913_000001_request_model_attribution(tx *sql.Tx, dbPath string) error {
	ok, err := hasColumn(tx, "requests", "model_db_id")
	if err != nil {
		return err
	}
	if ok {
		return nil
	}

	// Add the column (nullable — unattributed requests keep NULL).
	if err := exec(tx, "ALTER TABLE requests ADD COLUMN model_db_id INTEGER"); err != nil {
		return err
	}

	// Non-unique index for backfill scans and future analytics queries.
	if err := exec(tx, "CREATE INDEX IF NOT EXISTS idx_requests_model_db_id ON requests(model_db_id)"); err != nil {
		return err
	}

	// Backfill catalog requests: (platform, model_id) → models.id
	if err := exec(tx, `
    UPDATE requests
    SET model_db_id = (
      SELECT m.id FROM models m
      WHERE m.platform = requests.platform AND m.model_id = requests.model_id
      LIMIT 1
    )
    WHERE requests.platform != 'custom'
  `); err != nil {
		return err
	}

	// Backfill custom requests: key_id → api_keys.base_url → models.endpoint_scope
	// Only while the saved key still resolves to a matching row. Orphaned
	// custom history stays NULL.
	return exec(tx, `
    UPDATE requests
    SET model_db_id = (
      SELECT m.id FROM models m
      JOIN api_keys k ON k.id = requests.key_id AND k.platform = 'custom'
      WHERE m.platform = 'custom'
        AND m.model_id = requests.model_id
        AND m.endpoint_scope = rtrim(trim(k.base_url), '/')
      LIMIT 1
    )
    WHERE requests.platform = 'custom' AND requests.key_id IS NOT NULL
  `)
}

// --- 20260914_000001_key_monthly_usage.ts ---

func up20260914_000001_key_monthly_usage(tx *sql.Tx, dbPath string) error {
	return exec(tx, `
    CREATE TABLE IF NOT EXISTS key_monthly_usage (
      key_id INTEGER NOT NULL,
      month TEXT NOT NULL,
      requests INTEGER NOT NULL DEFAULT 0,
      tokens INTEGER NOT NULL DEFAULT 0,
      PRIMARY KEY (key_id, month)
    );
    INSERT INTO key_monthly_usage (key_id, month, requests, tokens)
    SELECT key_id, strftime('%Y-%m', created_at), COUNT(*),
           SUM(MAX(0, input_tokens) + MAX(0, output_tokens))
      FROM requests
     WHERE key_id IS NOT NULL AND status = 'success'
       AND strftime('%Y-%m', created_at) IS NOT NULL
     GROUP BY key_id, strftime('%Y-%m', created_at)
    ON CONFLICT(key_id, month) DO NOTHING;

    CREATE TRIGGER IF NOT EXISTS requests_key_monthly_usage
    AFTER INSERT ON requests
    WHEN NEW.key_id IS NOT NULL AND NEW.status = 'success'
      AND strftime('%Y-%m', NEW.created_at) IS NOT NULL
    BEGIN
      INSERT INTO key_monthly_usage (key_id, month, requests, tokens)
      VALUES (NEW.key_id, strftime('%Y-%m', NEW.created_at), 1,
              MAX(0, NEW.input_tokens) + MAX(0, NEW.output_tokens))
      ON CONFLICT(key_id, month) DO UPDATE SET
        requests = requests + 1,
        tokens = tokens + excluded.tokens;
    END;
  `)
}

// --- 20260915_000001_quota_snapshot_freshness.ts ---

func up20260915_000001_quota_snapshot_freshness(tx *sql.Tx, dbPath string) error {
	if err := exec(tx, `CREATE INDEX IF NOT EXISTS idx_quota_balance_observations
    ON provider_quota_observations(platform,key_id,quota_pool_key,metric,observed_at DESC,created_at DESC)
    WHERE remaining_value IS NOT NULL`); err != nil {
		return err
	}
	confidenceCap := map[string]float64{"header": 1, "quota_api": 1, "error_body": 0.55, "probe": 0.1, "local_usage": 0.45, "documentation": 0.35}
	// The original reads all state rows up front (.all()); collect them
	// before issuing updates on the same transaction.
	type stateRow struct {
		platform     string
		keyID        sql.NullInt64
		quotaPoolKey string
		metric       string
	}
	rows, err := tx.Query("SELECT platform,key_id,quota_pool_key,metric FROM provider_quota_state")
	if err != nil {
		return err
	}
	var stateRows []stateRow
	for rows.Next() {
		var r stateRow
		if err := rows.Scan(&r.platform, &r.keyID, &r.quotaPoolKey, &r.metric); err != nil {
			rows.Close()
			return err
		}
		stateRows = append(stateRows, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, row := range stateRows {
		// One indexed seek per state row, not a scan of the full
		// observation history. SELECT * like the original; fields are
		// picked by name and passed back with their stored types.
		measured, err := batchCSelectOrderedRows(tx, `SELECT * FROM provider_quota_observations
    WHERE platform=? AND key_id=? AND quota_pool_key=? AND metric=? AND remaining_value IS NOT NULL
    ORDER BY observed_at DESC,created_at DESC LIMIT 1`,
			row.platform, row.keyID, row.quotaPoolKey, row.metric)
		if err != nil {
			return err
		}
		if len(measured) == 0 {
			// Retention may have removed the actual observation.
			if err := exec(tx, `UPDATE provider_quota_state SET confidence=0
    WHERE platform=? AND key_id=? AND quota_pool_key=? AND metric=?`,
				row.platform, row.keyID, row.quotaPoolKey, row.metric); err != nil {
				return err
			}
			continue
		}
		field := func(name string) any {
			for i, col := range measured[0].cols {
				if col == name {
					return measured[0].vals[i]
				}
			}
			return nil
		}
		var source string
		switch v := field("source").(type) {
		case string:
			source = v
		case []byte:
			source = string(v)
		}
		var confidence float64
		switch v := field("confidence").(type) {
		case float64:
			confidence = v
		case int64:
			confidence = float64(v)
		}
		cap, ok := confidenceCap[source]
		if !ok {
			cap = 0
		}
		if err := exec(tx, `UPDATE provider_quota_state SET limit_value=?,remaining_value=?,reset_at=?,
    reset_strategy=?,source=?,confidence=?,notes=?,observed_at=?
    WHERE platform=? AND key_id=? AND quota_pool_key=? AND metric=?`,
			field("limit_value"), field("remaining_value"), field("reset_at"),
			field("reset_strategy"), field("source"), math.Min(confidence, cap),
			field("notes"), field("observed_at"),
			row.platform, row.keyID, row.quotaPoolKey, row.metric); err != nil {
			return err
		}
	}
	return nil
}

// --- 20260930_000001_custom_endpoint_group_label.ts ---

func up20260930_000001_custom_endpoint_group_label(tx *sql.Tx, dbPath string) error {
	return addColumnIfMissing(tx, "api_keys", "group_label", "TEXT")
}

// --- 20261007_000001_model_probe_status.ts ---

func up20261007_000001_model_probe_status(tx *sql.Tx, dbPath string) error {
	if err := exec(tx, `CREATE TABLE IF NOT EXISTS model_probe_status (
    platform TEXT NOT NULL,
    model_id TEXT NOT NULL,
    endpoint_scope TEXT,
    key_id INTEGER NOT NULL,
    status TEXT NOT NULL DEFAULT 'unknown',
    last_probed_at TEXT,
    last_error TEXT,
    latency_ms INTEGER,
    PRIMARY KEY (platform, model_id, endpoint_scope, key_id)
  )`); err != nil {
		return err
	}
	return exec(tx, `CREATE INDEX IF NOT EXISTS idx_model_probe_status_probed_at
    ON model_probe_status(last_probed_at)`)
}

// --- 20261013_000001_search_engines.ts ---

func up20261013_000001_search_engines(tx *sql.Tx, dbPath string) error {
	return exec(tx, `
    CREATE TABLE IF NOT EXISTS search_requests (
      id INTEGER PRIMARY KEY AUTOINCREMENT,
      created_at TEXT NOT NULL DEFAULT (datetime('now')),
      engine_id TEXT NOT NULL,
      platform TEXT NOT NULL,
      key_id INTEGER,
      status TEXT NOT NULL CHECK (status IN ('ok', 'error')),
      latency_ms INTEGER NOT NULL DEFAULT 0,
      result_count INTEGER NOT NULL DEFAULT 0,
      client_agent TEXT,
      error TEXT
    );
    CREATE INDEX IF NOT EXISTS idx_search_requests_created_at ON search_requests(created_at);
    CREATE INDEX IF NOT EXISTS idx_search_requests_engine_created ON search_requests(engine_id, created_at);
  `)
}

// --- 20261016_000001_decision_requests.ts ---

func up20261016_000001_decision_requests(tx *sql.Tx, dbPath string) error {
	return exec(tx, `
    CREATE TABLE IF NOT EXISTS decision_requests (
      id INTEGER PRIMARY KEY AUTOINCREMENT,
      created_at TEXT NOT NULL DEFAULT (datetime('now')),
      model_id TEXT NOT NULL,
      platform TEXT NOT NULL,
      key_id INTEGER,
      status TEXT NOT NULL CHECK (status IN ('ok', 'error')),
      latency_ms INTEGER NOT NULL DEFAULT 0,
      question_count INTEGER NOT NULL DEFAULT 0,
      input_tokens INTEGER NOT NULL DEFAULT 0,
      client_agent TEXT,
      error TEXT
    );
    CREATE INDEX IF NOT EXISTS idx_decision_requests_created_at ON decision_requests(created_at);
    CREATE INDEX IF NOT EXISTS idx_decision_requests_model_created ON decision_requests(model_id, created_at);
  `)
}

// --- 20261017_000001_llmtr_reenable_keys.ts ---

func up20261017_000001_llmtr_reenable_keys(tx *sql.Tx, dbPath string) error {
	const settingKey = "migration_llmtr_reenabled_key_ids"
	rows, err := tx.Query(`
    SELECT id FROM api_keys WHERE platform = 'llmtr' AND enabled = 0 AND status = 'invalid'
  `)
	if err != nil {
		return err
	}
	ids := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, id := range ids {
		if err := exec(tx, `
    UPDATE api_keys SET enabled = 1, status = 'unknown', last_health_error = NULL WHERE id = ?
  `, id); err != nil {
			return err
		}
	}
	encoded, err := batchCMarshalJSON(ids)
	if err != nil {
		return err
	}
	return exec(tx, `
    INSERT INTO settings (key, value) VALUES (?, ?)
    ON CONFLICT(key) DO UPDATE SET value = excluded.value
  `, settingKey, encoded)
}

// Shared helpers for the two provider-removal migrations below
// (20261017_000002 and 20261019_000001): rows are kept in settings as
// JSON for the original down(), with BLOB values tagged as
// {"$buffer": "<base64>"} and object keys in column order, matching
// JSON.stringify of the better-sqlite3 row objects.

type batchCOrderedRow struct {
	cols []string
	vals []any
}

func batchCSelectOrderedRows(tx *sql.Tx, query string, args ...any) ([]batchCOrderedRow, error) {
	rows, err := tx.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	out := []batchCOrderedRow{}
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		out = append(out, batchCOrderedRow{cols: cols, vals: vals})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, rows.Close()
}

// batchCMarshalJSON is JSON.stringify: compact, no HTML escaping.
func batchCMarshalJSON(v any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

func batchCEncodeRemovedRows(tables []string, removed map[string][]batchCOrderedRow) (string, error) {
	var b strings.Builder
	b.WriteString("{")
	for ti, table := range tables {
		if ti > 0 {
			b.WriteString(",")
		}
		key, err := batchCMarshalJSON(table)
		if err != nil {
			return "", err
		}
		b.WriteString(key)
		b.WriteString(":[")
		for ri, row := range removed[table] {
			if ri > 0 {
				b.WriteString(",")
			}
			b.WriteString("{")
			for ci, col := range row.cols {
				if ci > 0 {
					b.WriteString(",")
				}
				name, err := batchCMarshalJSON(col)
				if err != nil {
					return "", err
				}
				b.WriteString(name)
				b.WriteString(":")
				if blob, ok := row.vals[ci].([]byte); ok {
					// Encrypted key columns may be BLOBs; JSON keeps
					// them as tagged base64.
					b.WriteString(`{"$buffer":`)
					encoded, err := batchCMarshalJSON(base64.StdEncoding.EncodeToString(blob))
					if err != nil {
						return "", err
					}
					b.WriteString(encoded)
					b.WriteString("}")
				} else {
					value, err := batchCMarshalJSON(row.vals[ci])
					if err != nil {
						return "", err
					}
					b.WriteString(value)
				}
			}
			b.WriteString("}")
		}
		b.WriteString("]")
	}
	b.WriteString("}")
	return b.String(), nil
}

// --- 20261017_000002_remove_github_provider.ts ---

func selectRows20261017_000002(tx *sql.Tx, table string) ([]batchCOrderedRow, error) {
	exists, err := hasTable(tx, table)
	if err != nil {
		return nil, err
	}
	if !exists {
		return []batchCOrderedRow{}, nil
	}
	if table == "fallback_config" || table == "profile_models" {
		return batchCSelectOrderedRows(tx, `
      SELECT * FROM `+table+` WHERE model_db_id IN (SELECT id FROM models WHERE platform = 'github')
    `)
	}
	return batchCSelectOrderedRows(tx, "SELECT * FROM "+table+" WHERE platform = 'github'")
}

func up20261017_000002_remove_github_provider(tx *sql.Tx, dbPath string) error {
	const settingKey = "migration_github_removed_rows"
	// Insert order for the original DOWN: parents before the rows that
	// reference them.
	tables := []string{"api_keys", "models", "embedding_models", "media_models", "model_overrides", "fallback_config", "profile_models"}
	removed := map[string][]batchCOrderedRow{}
	for _, table := range tables {
		rows, err := selectRows20261017_000002(tx, table)
		if err != nil {
			return err
		}
		removed[table] = rows
	}

	// Children first: chain and profile rows reference models(id).
	for _, table := range []string{"fallback_config", "profile_models"} {
		exists, err := hasTable(tx, table)
		if err != nil {
			return err
		}
		if !exists {
			continue
		}
		if err := exec(tx, `
      DELETE FROM `+table+` WHERE model_db_id IN (SELECT id FROM models WHERE platform = 'github')
    `); err != nil {
			return err
		}
	}
	for _, table := range []string{"models", "embedding_models", "media_models", "model_overrides", "api_keys"} {
		exists, err := hasTable(tx, table)
		if err != nil {
			return err
		}
		if !exists {
			continue
		}
		if err := exec(tx, "DELETE FROM "+table+" WHERE platform = 'github'"); err != nil {
			return err
		}
	}

	encoded, err := batchCEncodeRemovedRows(tables, removed)
	if err != nil {
		return err
	}
	return exec(tx, `
    INSERT INTO settings (key, value) VALUES (?, ?)
    ON CONFLICT(key) DO UPDATE SET value = excluded.value
  `, settingKey, encoded)
}

// --- 20261017_233153_request_failure_attribution.ts ---

func up20261017_233153_request_failure_attribution(tx *sql.Tx, dbPath string) error {
	return addColumnIfMissing(tx, "requests", "failure_attribution", "TEXT")
}

// --- 20261019_000001_remove_auray_provider.ts ---

func selectRows20261019_000001(tx *sql.Tx, table string) ([]batchCOrderedRow, error) {
	const platform = "auray"
	exists, err := hasTable(tx, table)
	if err != nil {
		return nil, err
	}
	if !exists {
		return []batchCOrderedRow{}, nil
	}
	if table == "fallback_config" || table == "profile_models" {
		return batchCSelectOrderedRows(tx, `
      SELECT * FROM `+table+` WHERE model_db_id IN (SELECT id FROM models WHERE platform = ?)
    `, platform)
	}
	return batchCSelectOrderedRows(tx, "SELECT * FROM "+table+" WHERE platform = ?", platform)
}

func up20261019_000001_remove_auray_provider(tx *sql.Tx, dbPath string) error {
	const platform = "auray"
	const settingKey = "migration_auray_removed_rows"
	// Insert order for the original DOWN: parents before the rows that
	// reference them.
	tables := []string{"api_keys", "models", "embedding_models", "media_models", "model_overrides", "fallback_config", "profile_models"}
	removed := map[string][]batchCOrderedRow{}
	for _, table := range tables {
		rows, err := selectRows20261019_000001(tx, table)
		if err != nil {
			return err
		}
		removed[table] = rows
	}

	// Children first: chain and profile rows reference models(id).
	for _, table := range []string{"fallback_config", "profile_models"} {
		exists, err := hasTable(tx, table)
		if err != nil {
			return err
		}
		if !exists {
			continue
		}
		if err := exec(tx, `
      DELETE FROM `+table+` WHERE model_db_id IN (SELECT id FROM models WHERE platform = ?)
    `, platform); err != nil {
			return err
		}
	}
	for _, table := range []string{"models", "embedding_models", "media_models", "model_overrides", "api_keys"} {
		exists, err := hasTable(tx, table)
		if err != nil {
			return err
		}
		if !exists {
			continue
		}
		if err := exec(tx, "DELETE FROM "+table+" WHERE platform = ?", platform); err != nil {
			return err
		}
	}

	encoded, err := batchCEncodeRemovedRows(tables, removed)
	if err != nil {
		return err
	}
	return exec(tx, `
    INSERT INTO settings (key, value) VALUES (?, ?)
    ON CONFLICT(key) DO UPDATE SET value = excluded.value
  `, settingKey, encoded)
}

// --- 20261020_000001_key_last_healthy_at.ts ---

func up20261020_000001_key_last_healthy_at(tx *sql.Tx, dbPath string) error {
	return addColumnIfMissing(tx, "api_keys", "last_healthy_at", "TEXT")
}

// --- 20261028_000001_custom_media_endpoint_identity.ts ---

func rebuild20261028_000001(tx *sql.Tx, scoped bool) error {
	const columns = "id, platform, model_id, display_name, modality, priority, enabled, quota_label, key_id, meta_json"
	seq, found, err := queryInt(tx, "SELECT seq FROM sqlite_sequence WHERE name = 'media_models'")
	if err != nil {
		return err
	}
	scopedColumn := ""
	uniqueScope := ""
	insertScope := ""
	selectScope := ""
	if scoped {
		scopedColumn = ", endpoint_scope TEXT NOT NULL DEFAULT ''"
		uniqueScope = ", endpoint_scope"
		insertScope = ", endpoint_scope"
		selectScope = ", CASE WHEN platform = 'custom' THEN COALESCE((SELECT RTRIM(TRIM(base_url), '/') FROM api_keys WHERE id = media_models.key_id AND platform = 'custom'), '') ELSE '' END"
	}
	if err := exec(tx, `
    CREATE TABLE media_models_rebuilt (
      id INTEGER PRIMARY KEY AUTOINCREMENT,
      platform TEXT NOT NULL, model_id TEXT NOT NULL, display_name TEXT NOT NULL,
      modality TEXT NOT NULL, priority INTEGER NOT NULL DEFAULT 0,
      enabled INTEGER NOT NULL DEFAULT 1, quota_label TEXT NOT NULL DEFAULT '',
      key_id INTEGER, meta_json TEXT
      `+scopedColumn+`,
      UNIQUE(platform, model_id`+uniqueScope+`)
    );
    INSERT INTO media_models_rebuilt (`+columns+insertScope+`)
      SELECT `+columns+selectScope+`
      FROM media_models;
    DROP TABLE media_models;
    ALTER TABLE media_models_rebuilt RENAME TO media_models;
    CREATE INDEX idx_media_models_key_id ON media_models(key_id);
  `); err != nil {
		return err
	}
	if found {
		res, err := tx.Exec("UPDATE sqlite_sequence SET seq = ? WHERE name = 'media_models' AND seq < ?", seq, seq)
		if err != nil {
			return err
		}
		changes, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if changes == 0 {
			_, exists, err := queryInt(tx, "SELECT 1 FROM sqlite_sequence WHERE name = 'media_models'")
			if err != nil {
				return err
			}
			if !exists {
				if err := exec(tx, "INSERT INTO sqlite_sequence (name, seq) VALUES ('media_models', ?)", seq); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func up20261028_000001_custom_media_endpoint_identity(tx *sql.Tx, dbPath string) error {
	if err := rebuild20261028_000001(tx, true); err != nil {
		return err
	}
	// Keep media identity separate from requests.model_db_id, which
	// names chat models. Idempotent: the baseline re-run test replays
	// every migration.
	ok, err := hasColumn(tx, "requests", "media_model_db_id")
	if err != nil {
		return err
	}
	if !ok {
		if err := exec(tx, "ALTER TABLE requests ADD COLUMN media_model_db_id INTEGER"); err != nil {
			return err
		}
	}
	return exec(tx, `
    CREATE INDEX IF NOT EXISTS idx_requests_media_model_db_id ON requests(media_model_db_id);
    UPDATE requests SET media_model_db_id = (
      SELECT mm.id FROM media_models mm
      WHERE mm.platform = requests.platform AND mm.model_id = requests.model_id
        AND mm.modality = requests.request_type
        AND (mm.platform <> 'custom' OR mm.endpoint_scope = COALESCE((
          SELECT RTRIM(TRIM(k.base_url), '/') FROM api_keys k
          WHERE k.id = requests.key_id AND k.platform = 'custom'
        ), ''))
    ) WHERE request_type IN ('image', 'video', 'audio', 'transcription');
  `)
}

// --- 20261104_000001_cloudflare_neuron_usage.ts ---

func up20261104_000001_cloudflare_neuron_usage(tx *sql.Tx, dbPath string) error {
	return exec(tx, `
    CREATE TABLE IF NOT EXISTS cloudflare_neuron_usage (
      day TEXT NOT NULL,
      account_id TEXT NOT NULL,
      model_id TEXT NOT NULL,
      calls INTEGER NOT NULL DEFAULT 0,
      settled_calls INTEGER NOT NULL DEFAULT 0,
      input_tokens INTEGER NOT NULL DEFAULT 0,
      output_tokens INTEGER NOT NULL DEFAULT 0,
      neurons REAL NOT NULL DEFAULT 0,
      remote_neurons REAL,
      remote_checked_at_ms INTEGER,
      PRIMARY KEY (day, account_id, model_id)
    );
  `)
}
