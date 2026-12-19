package freellmdb

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
)

// 20260627_000001_custom_provider_modalities.ts
func up20260627_000001_custom_provider_modalities(tx *sql.Tx, dbPath string) error {
	if err := addColumnIfMissing(tx, "embedding_models", "key_id", "INTEGER"); err != nil {
		return err
	}
	if err := addColumnIfMissing(tx, "media_models", "key_id", "INTEGER"); err != nil {
		return err
	}
	if err := exec(tx, "CREATE INDEX IF NOT EXISTS idx_embedding_models_key_id ON embedding_models(key_id)"); err != nil {
		return err
	}
	return exec(tx, "CREATE INDEX IF NOT EXISTS idx_media_models_key_id ON media_models(key_id)")
}

// 20260627_000002_catalog_model_state.ts
func up20260627_000002_catalog_model_state(tx *sql.Tx, dbPath string) error {
	return exec(tx, `
    CREATE TABLE IF NOT EXISTS catalog_model_tombstones (
      kind TEXT NOT NULL DEFAULT 'chat',
      platform TEXT NOT NULL,
      model_id TEXT NOT NULL,
      created_at TEXT NOT NULL DEFAULT (datetime('now')),
      PRIMARY KEY (kind, platform, model_id)
    );

    CREATE TABLE IF NOT EXISTS model_overrides (
      platform TEXT NOT NULL,
      model_id TEXT NOT NULL,
      overrides_json TEXT NOT NULL DEFAULT '{}',
      updated_at TEXT NOT NULL DEFAULT (datetime('now')),
      PRIMARY KEY (platform, model_id)
    );

    CREATE INDEX IF NOT EXISTS idx_catalog_model_tombstones_platform_model
      ON catalog_model_tombstones(platform, model_id);
  `)
}

// 20260628_120000_request_aggregates.ts
//
// Roll up request analytics into two durable stores so UI totals stay accurate
// even after the raw `requests` table is pruned by REQUEST_ANALYTICS_MAX_ROWS:
// `request_hourly` (one row per hour, pruned at >30d) and `settings` lifetime
// totals. Backfills from surviving `requests` rows; lifetime counters are
// seeded from current raw totals (pruned history is unrecoverable).
func up20260628_120000_request_aggregates(tx *sql.Tx, dbPath string) error {
	// Hourly aggregate table. `hour` is the primary key so the same-hour upsert
	// is a single-row write.
	exists, err := hasTable(tx, "request_hourly")
	if err != nil {
		return err
	}
	if !exists {
		if err := exec(tx, `
      CREATE TABLE request_hourly (
        hour TEXT PRIMARY KEY,
        total_requests INTEGER NOT NULL DEFAULT 0,
        success_count INTEGER NOT NULL DEFAULT 0,
        error_count INTEGER NOT NULL DEFAULT 0,
        input_tokens INTEGER NOT NULL DEFAULT 0,
        output_tokens INTEGER NOT NULL DEFAULT 0
      )
    `); err != nil {
			return err
		}
		if err := exec(tx, `CREATE INDEX idx_request_hourly_hour ON request_hourly(hour)`); err != nil {
			return err
		}
	}

	// Backfill from any surviving raw rows (best-effort).
	exists, err = hasTable(tx, "requests")
	if err != nil {
		return err
	}
	if exists {
		type bucketRow struct {
			hour          string
			totalRequests int64
			successCount  int64
			errorCount    int64
			inputTokens   int64
			outputTokens  int64
		}
		rows, err := tx.Query(`
      SELECT
        substr(created_at, 1, 13) || ':00:00' AS hour,
        COUNT(*) AS total_requests,
        SUM(CASE WHEN status = 'success' THEN 1 ELSE 0 END) AS success_count,
        SUM(CASE WHEN status = 'error' THEN 1 ELSE 0 END) AS error_count,
        COALESCE(SUM(input_tokens), 0) AS input_tokens,
        COALESCE(SUM(output_tokens), 0) AS output_tokens
      FROM requests
      GROUP BY substr(created_at, 1, 13)
    `)
		if err != nil {
			return fmt.Errorf("request_aggregates backfill query: %w", err)
		}
		var bucket []bucketRow
		for rows.Next() {
			var row bucketRow
			if err := rows.Scan(&row.hour, &row.totalRequests, &row.successCount, &row.errorCount, &row.inputTokens, &row.outputTokens); err != nil {
				rows.Close()
				return err
			}
			bucket = append(bucket, row)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()

		// The original wraps the upserts in a nested transaction; the
		// migration already runs inside tx, so the loop is equivalent.
		for _, row := range bucket {
			if err := exec(tx, `
      INSERT INTO request_hourly (hour, total_requests, success_count, error_count, input_tokens, output_tokens)
      VALUES (?, ?, ?, ?, ?, ?)
      ON CONFLICT(hour) DO UPDATE SET
        total_requests = excluded.total_requests,
        success_count  = excluded.success_count,
        error_count    = excluded.error_count,
        input_tokens   = excluded.input_tokens,
        output_tokens  = excluded.output_tokens
    `, row.hour, row.totalRequests, row.successCount, row.errorCount, row.inputTokens, row.outputTokens); err != nil {
				return err
			}
		}

		// Seed lifetime counters from current raw totals.
		var totalRequests, totalInputTokens, totalOutputTokens int64
		var firstRequestAt sql.NullString
		if err := tx.QueryRow(`
      SELECT
        COUNT(*) AS total_requests,
        COALESCE(SUM(input_tokens), 0) AS total_input_tokens,
        COALESCE(SUM(output_tokens), 0) AS total_output_tokens,
        MIN(created_at) AS first_request_at
      FROM requests
    `).Scan(&totalRequests, &totalInputTokens, &totalOutputTokens, &firstRequestAt); err != nil {
			return fmt.Errorf("request_aggregates totals query: %w", err)
		}

		setSetting := func(key, value string) error {
			return exec(tx, `
      INSERT INTO settings (key, value) VALUES (?, ?)
      ON CONFLICT(key) DO UPDATE SET value = excluded.value
    `, key, value)
		}
		if err := setSetting("total_requests", strconv.FormatInt(totalRequests, 10)); err != nil {
			return err
		}
		if err := setSetting("total_input_tokens", strconv.FormatInt(totalInputTokens, 10)); err != nil {
			return err
		}
		if err := setSetting("total_output_tokens", strconv.FormatInt(totalOutputTokens, 10)); err != nil {
			return err
		}
		if firstRequestAt.Valid && firstRequestAt.String != "" {
			if err := setSetting("first_request_at", firstRequestAt.String); err != nil {
				return err
			}
		}
	}
	return nil
}

// 20260630_000001_github_gpt41_context.ts
//
// GitHub Models' free GPT-4.1 endpoint rejects requests above the low-tier
// per-call input cap; keep the local catalog aligned with the routable limit.
func up20260630_000001_github_gpt41_context(tx *sql.Tx, dbPath string) error {
	return exec(tx, `
    UPDATE models
       SET context_window = 8000
     WHERE platform = 'github'
       AND model_id = 'openai/gpt-4.1'
  `)
}

// 20260706_000001_request_client_info.ts
//
// Record WHO made each proxied call: client IP plus User-Agent is the only
// per-caller signal for the analytics "Recent calls" view. Guarded so ALTERs
// stay idempotent when catalog-sync re-runs migrations over a live schema.
func up20260706_000001_request_client_info(tx *sql.Tx, dbPath string) error {
	if err := addColumnIfMissing(tx, "requests", "client_ip", "TEXT"); err != nil {
		return err
	}
	return addColumnIfMissing(tx, "requests", "client_user_agent", "TEXT")
}

// 20260706_000002_custom_model_tool_support.ts
//
// Early custom-model registration seeded supports_tools = 0, hiding custom
// models from tool-bearing agentic clients (#470). Backfill existing custom
// rows to tool-capable; new registrations already default to tools = 1.
func up20260706_000002_custom_model_tool_support(tx *sql.Tx, dbPath string) error {
	return exec(tx, "UPDATE models SET supports_tools = 1 WHERE platform = 'custom'")
}

// 20260714_000001_profile_chain_backfill.ts
//
// The router prefers the active profile's `profile_models` chain, while the
// Models page historically edited `fallback_config`; backfill every profile
// with model rows it lacks, preserving the fallback_config enabled flag.
func up20260714_000001_profile_chain_backfill(tx *sql.Tx, dbPath string) error {
	const downgradeMarkerKey = "profile_chain_backfill_downgraded"
	if err := exec(tx, "DELETE FROM settings WHERE key = ?", downgradeMarkerKey); err != nil {
		return err
	}

	rows, err := tx.Query("SELECT id FROM profiles ORDER BY id ASC")
	if err != nil {
		return fmt.Errorf("profile_chain_backfill profiles query: %w", err)
	}
	var profileIDs []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		profileIDs = append(profileIDs, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if len(profileIDs) == 0 {
		return nil
	}

	for _, profileID := range profileIDs {
		missingRows, err := tx.Query(`
    SELECT m.id, f.enabled
      FROM fallback_config f
      JOIN models m ON m.id = f.model_db_id
      LEFT JOIN profile_models pm ON pm.profile_id = ? AND pm.model_db_id = m.id
     WHERE pm.id IS NULL
     ORDER BY f.priority, m.id
  `, profileID)
		if err != nil {
			return fmt.Errorf("profile_chain_backfill missing query: %w", err)
		}
		type missingRow struct {
			id      int64
			enabled int64
		}
		var missing []missingRow
		for missingRows.Next() {
			var row missingRow
			if err := missingRows.Scan(&row.id, &row.enabled); err != nil {
				missingRows.Close()
				return err
			}
			missing = append(missing, row)
		}
		if err := missingRows.Err(); err != nil {
			missingRows.Close()
			return err
		}
		missingRows.Close()
		if len(missing) == 0 {
			continue
		}

		maxPriority, _, err := queryInt(tx, "SELECT COALESCE(MAX(priority), 0) AS max_priority FROM profile_models WHERE profile_id = ?", profileID)
		if err != nil {
			return fmt.Errorf("profile_chain_backfill max priority query: %w", err)
		}
		for index, row := range missing {
			if err := exec(tx, "INSERT INTO profile_models (profile_id, model_db_id, priority, enabled) VALUES (?, ?, ?, ?)",
				profileID, row.id, maxPriority+int64(index)+1, row.enabled); err != nil {
				return err
			}
		}
	}
	return nil
}

// 20260720_000001_key_health_error.ts
//
// Persist the most recent failed health-probe reason for local diagnostics.
func up20260720_000001_key_health_error(tx *sql.Tx, dbPath string) error {
	return addColumnIfMissing(tx, "api_keys", "last_health_error", "TEXT")
}

// 20260726_000001_cooldown_probe_provenance.ts
//
// Cooldown provenance for probe-based early recovery: `source` records
// whether a cooldown is our own guess (probe-eligible) or an authoritative
// retry time; `set_at_ms` records when the bench started.
func up20260726_000001_cooldown_probe_provenance(tx *sql.Tx, dbPath string) error {
	// Pre-existing rows default to 'heuristic' (probe-eligible).
	if err := addColumnIfMissing(tx, "rate_limit_cooldowns", "source", "TEXT NOT NULL DEFAULT 'heuristic'"); err != nil {
		return err
	}
	// Nullable: rows written before this migration have an unknown start time,
	// which the prober treats as "old enough to probe".
	return addColumnIfMissing(tx, "rate_limit_cooldowns", "set_at_ms", "INTEGER")
}

// 20260726_000002_request_attempts.ts
//
// Per-attempt routing traces: one row per dispatched failover attempt, keyed
// to the terminal `requests` row. ON DELETE CASCADE ties child rows to the
// requests retention prune.
func up20260726_000002_request_attempts(tx *sql.Tx, dbPath string) error {
	return exec(tx, `
    CREATE TABLE IF NOT EXISTS request_attempts (
      id INTEGER PRIMARY KEY AUTOINCREMENT,
      request_id INTEGER NOT NULL REFERENCES requests(id) ON DELETE CASCADE,
      ordinal INTEGER NOT NULL,
      platform TEXT NOT NULL,
      model_id TEXT NOT NULL,
      key_ordinal INTEGER NOT NULL,
      outcome TEXT NOT NULL,
      start_offset_ms INTEGER NOT NULL DEFAULT 0,
      duration_ms INTEGER NOT NULL DEFAULT 0
    );

    CREATE INDEX IF NOT EXISTS idx_request_attempts_request_id
      ON request_attempts(request_id, ordinal);
  `)
}

// 20260726_000003_model_source_provenance.ts
//
// models.source provenance ('catalog' vs 'user') for the catalog-sync delete
// guard. The column DEFAULT is 'catalog' on purpose: baseline INSERT OR
// IGNORE re-seeds must stay catalog-owned; user-facing writes set 'user'.
func up20260726_000003_model_source_provenance(tx *sql.Tx, dbPath string) error {
	if err := addColumnIfMissing(tx, "models", "source", "TEXT NOT NULL DEFAULT 'catalog'"); err != nil {
		return err
	}

	// Backfill pre-existing rows, strongest signal first: everything the old
	// prune guard already treated as user-owned is user-owned.
	if err := exec(tx, `
    UPDATE models
       SET source = 'user'
     WHERE platform = 'custom'
        OR key_id IS NOT NULL
        OR size_label IN ('User', 'Custom')
  `); err != nil {
		return err
	}

	// Then consult the currently-applied catalog (settings.catalog_applied_json).
	// A surviving row the applied catalog does not list — and the heuristics
	// above did not claim — can only have been added locally. With no applied
	// catalog the 'catalog' default stands. A corrupt cached catalog must not
	// block the migration, so every error in this section is swallowed,
	// exactly like the original try/catch.
	_ = func() error {
		value, found, err := queryString(tx, "SELECT value FROM settings WHERE key = 'catalog_applied_json'")
		if err != nil {
			return err
		}
		if !found {
			return nil
		}
		var parsed any
		if err := json.Unmarshal([]byte(value), &parsed); err != nil {
			return err
		}
		parsedObj, ok := parsed.(map[string]any)
		if !ok {
			return nil
		}
		modelsRaw, ok := parsedObj["models"].([]any)
		if !ok {
			return nil
		}
		inCatalog := make(map[string]bool)
		for _, m := range modelsRaw {
			entry, ok := m.(map[string]any)
			if !ok {
				continue
			}
			platform, platformOK := entry["platform"].(string)
			modelID, modelIDOK := entry["modelId"].(string)
			if platformOK && modelIDOK {
				inCatalog[platform+":"+modelID] = true
			}
		}
		rows, err := tx.Query("SELECT id, platform, model_id FROM models WHERE source = 'catalog'")
		if err != nil {
			return err
		}
		type catalogRow struct {
			id       int64
			platform string
			modelID  string
		}
		var catalogRows []catalogRow
		for rows.Next() {
			var row catalogRow
			if err := rows.Scan(&row.id, &row.platform, &row.modelID); err != nil {
				rows.Close()
				return err
			}
			catalogRows = append(catalogRows, row)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		for _, row := range catalogRows {
			if !inCatalog[row.platform+":"+row.modelID] {
				if err := exec(tx, "UPDATE models SET source = 'user' WHERE id = ?", row.id); err != nil {
					return err
				}
			}
		}
		return nil
	}()
	return nil
}

// 20260726_000004_media_model_meta.ts
//
// media_models.meta_json: per-model adapter metadata from the catalog
// (subtitleFormats, maxBytes, requestStyle for transcription rows) in one
// nullable JSON column; NULL means "no special capability".
func up20260726_000004_media_model_meta(tx *sql.Tx, dbPath string) error {
	return addColumnIfMissing(tx, "media_models", "meta_json", "TEXT")
}

// 20260726_000005_request_served_model.ts
//
// requests.served_model: upstream-reported model when it drifts from the
// routed id (#534). NULL means matched (or nothing usable reported).
func up20260726_000005_request_served_model(tx *sql.Tx, dbPath string) error {
	return addColumnIfMissing(tx, "requests", "served_model", "TEXT")
}

// 20260726_000006_attempt_error_summary.ts
//
// request_attempts.error_summary: short redacted per-hop error text for the
// failover-ladder drill-down (#335). NULL for successful/pre-existing rows.
func up20260726_000006_attempt_error_summary(tx *sql.Tx, dbPath string) error {
	return addColumnIfMissing(tx, "request_attempts", "error_summary", "TEXT")
}

// 20260727_000001_agent_compatibility.ts
func up20260727_000001_agent_compatibility(tx *sql.Tx, dbPath string) error {
	if err := addColumnIfMissing(tx, "requests", "client_agent", "TEXT"); err != nil {
		return err
	}
	if err := exec(tx, "CREATE INDEX IF NOT EXISTS idx_requests_client_agent_created ON requests(client_agent, created_at)"); err != nil {
		return err
	}

	if err := exec(tx, `
    CREATE TABLE IF NOT EXISTS url_tokens (
      id INTEGER PRIMARY KEY AUTOINCREMENT,
      token_hash TEXT NOT NULL UNIQUE,
      label TEXT NOT NULL DEFAULT '',
      token_prefix TEXT NOT NULL,
      created_at TEXT NOT NULL DEFAULT (datetime('now')),
      last_used_at TEXT,
      revoked_at TEXT
    );
    CREATE INDEX IF NOT EXISTS idx_url_tokens_active
      ON url_tokens(token_hash, revoked_at);
  `); err != nil {
		return err
	}

	if err := exec(tx, "INSERT INTO settings (key, value) VALUES ('ollama_emulation', 'off') ON CONFLICT(key) DO NOTHING"); err != nil {
		return err
	}
	return exec(tx, "INSERT INTO settings (key, value) VALUES ('expose_cc_discovery_aliases', '0') ON CONFLICT(key) DO NOTHING")
}

// 20260728_000001_tombstone_provenance.ts
//
// Record WHY a catalog model was tombstoned: `source` separates user
// deletions ('user', the backfill default) from machine-made upstream
// retirements (#634); `reason` is the redacted provider text.
func up20260728_000001_tombstone_provenance(tx *sql.Tx, dbPath string) error {
	if err := addColumnIfMissing(tx, "catalog_model_tombstones", "source", "TEXT NOT NULL DEFAULT 'user'"); err != nil {
		return err
	}
	return addColumnIfMissing(tx, "catalog_model_tombstones", "reason", "TEXT")
}
