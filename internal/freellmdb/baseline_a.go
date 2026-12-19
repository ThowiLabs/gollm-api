package freellmdb

import (
	"database/sql"
	"log"
)

// Port of lines 1-623 of
// server/src/db/migrations/20260101_000000_legacy_baseline.ts
// (renameModel through migrateModelsV3Ranks). SQL text and seed data
// match the original as closely as possible.

// baselineRenameModel renames a model id, collision-safely (#1603).
//
// Every rename in this file is an in-place UPDATE of `model_id`, and the
// baseline can legitimately run against a DB whose `models` rows were written
// by an older code path (a pre-migrator install that gets adopted, a restore
// whose `migrations` table predates a rename, a catalog-sync that already
// carried the new id). When the target (platform, model_id) row ALREADY
// exists, a bare UPDATE used to die with `UNIQUE constraint failed:
// models.platform, models.models_id` and boot crashed (#1603).
//
// The merge rule is: the existing target row wins (it is the fresher identity,
// often catalog-sync-owned and already in the fallback chain); the stale old
// row loses its chain entry and is deleted. This makes every rename idempotent:
// a second pass finds no old row and no-ops.
func baselineRenameModel(tx *sql.Tx, platform, fromModelId, toModelId string, apply func(*sql.Tx) error) error {
	src, found, err := queryInt(tx, "SELECT id FROM models WHERE platform = ? AND model_id = ?", platform, fromModelId)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	_, dstFound, err := queryInt(tx, "SELECT id FROM models WHERE platform = ? AND model_id = ?", platform, toModelId)
	if err != nil {
		return err
	}
	if dstFound {
		// The rename already happened once (or the catalog shipped the new id
		// first). Drop the stale row rather than crash on the UNIQUE index.
		if err := exec(tx, "DELETE FROM fallback_config WHERE model_db_id = ?", src); err != nil {
			return err
		}
		if err := exec(tx, "DELETE FROM profile_models WHERE model_db_id = ?", src); err != nil {
			return err
		}
		return exec(tx, "DELETE FROM models WHERE id = ?", src)
	}
	return apply(tx)
}

func baselineCreateTables(tx *sql.Tx) error {
	if err := exec(tx, `
    CREATE TABLE IF NOT EXISTS models (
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
      UNIQUE(platform, model_id)
    );

    CREATE TABLE IF NOT EXISTS api_keys (
      id INTEGER PRIMARY KEY AUTOINCREMENT,
      platform TEXT NOT NULL,
      label TEXT NOT NULL DEFAULT '',
      encrypted_key TEXT NOT NULL,
      iv TEXT NOT NULL,
      auth_tag TEXT NOT NULL,
      status TEXT NOT NULL DEFAULT 'unknown',
      enabled INTEGER NOT NULL DEFAULT 1,
      created_at TEXT NOT NULL DEFAULT (datetime('now')),
      last_checked_at TEXT
    );

    CREATE TABLE IF NOT EXISTS requests (
      id INTEGER PRIMARY KEY AUTOINCREMENT,
      platform TEXT NOT NULL,
      model_id TEXT NOT NULL,
      key_id INTEGER,
      status TEXT NOT NULL,
      input_tokens INTEGER NOT NULL DEFAULT 0,
      output_tokens INTEGER NOT NULL DEFAULT 0,
      latency_ms INTEGER NOT NULL DEFAULT 0,
      error TEXT,
      created_at TEXT NOT NULL DEFAULT (datetime('now'))
    );

    CREATE TABLE IF NOT EXISTS rate_limit_usage (
      id INTEGER PRIMARY KEY AUTOINCREMENT,
      platform TEXT NOT NULL,
      model_id TEXT NOT NULL,
      key_id INTEGER NOT NULL,
      kind TEXT NOT NULL CHECK (kind IN ('request', 'tokens')),
      tokens INTEGER NOT NULL DEFAULT 0,
      created_at_ms INTEGER NOT NULL,
      created_at TEXT NOT NULL DEFAULT (datetime('now'))
    );

    CREATE TABLE IF NOT EXISTS rate_limit_cooldowns (
      platform TEXT NOT NULL,
      model_id TEXT NOT NULL,
      key_id INTEGER NOT NULL,
      expires_at_ms INTEGER NOT NULL,
      created_at TEXT NOT NULL DEFAULT (datetime('now')),
      PRIMARY KEY (platform, model_id, key_id)
    );

    CREATE TABLE IF NOT EXISTS fallback_config (
      id INTEGER PRIMARY KEY AUTOINCREMENT,
      model_db_id INTEGER NOT NULL REFERENCES models(id),
      priority INTEGER NOT NULL,
      enabled INTEGER NOT NULL DEFAULT 1,
      UNIQUE(model_db_id)
    );

    CREATE TABLE IF NOT EXISTS profiles (
      id INTEGER PRIMARY KEY AUTOINCREMENT,
      name TEXT NOT NULL,
      emoji TEXT NOT NULL DEFAULT '',
      color TEXT NOT NULL DEFAULT '#6366f1',
      type TEXT NOT NULL DEFAULT 'custom',
      is_favorite INTEGER NOT NULL DEFAULT 0,
      sort_order INTEGER NOT NULL DEFAULT 0,
      auto_sort TEXT,
      layout_config TEXT,
      created_at TEXT NOT NULL DEFAULT (datetime('now'))
    );

    CREATE TABLE IF NOT EXISTS profile_models (
      id INTEGER PRIMARY KEY AUTOINCREMENT,
      profile_id INTEGER NOT NULL REFERENCES profiles(id) ON DELETE CASCADE,
      model_db_id INTEGER NOT NULL REFERENCES models(id) ON DELETE CASCADE,
      priority INTEGER NOT NULL,
      enabled INTEGER NOT NULL DEFAULT 1,
      UNIQUE(profile_id, model_db_id)
    );

    CREATE TABLE IF NOT EXISTS settings (
      key TEXT PRIMARY KEY,
      value TEXT NOT NULL
    );

    -- Dashboard accounts (email + password) gating the /api/* admin surface (#35).
    CREATE TABLE IF NOT EXISTS users (
      id INTEGER PRIMARY KEY AUTOINCREMENT,
      email TEXT NOT NULL UNIQUE,
      password_hash TEXT NOT NULL,
      created_at TEXT NOT NULL DEFAULT (datetime('now'))
    );

    CREATE TABLE IF NOT EXISTS sessions (
      token_hash TEXT PRIMARY KEY,
      user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
      expires_at_ms INTEGER NOT NULL,
      created_at TEXT NOT NULL DEFAULT (datetime('now'))
    );
    CREATE INDEX IF NOT EXISTS idx_sessions_user ON sessions(user_id);

    CREATE INDEX IF NOT EXISTS idx_requests_created_at ON requests(created_at);
    CREATE INDEX IF NOT EXISTS idx_requests_platform ON requests(platform);
    CREATE INDEX IF NOT EXISTS idx_rate_limit_usage_lookup ON rate_limit_usage(platform, model_id, key_id, kind, created_at_ms);
    CREATE INDEX IF NOT EXISTS idx_rate_limit_cooldowns_expires ON rate_limit_cooldowns(expires_at_ms);
    CREATE INDEX IF NOT EXISTS idx_api_keys_platform ON api_keys(platform);

    CREATE TABLE IF NOT EXISTS provider_quota_state (
      platform TEXT NOT NULL,
      key_id INTEGER NOT NULL,
      quota_pool_key TEXT NOT NULL,
      metric TEXT NOT NULL,
      limit_value INTEGER,
      remaining_value INTEGER,
      reset_at TEXT,
      reset_strategy TEXT NOT NULL DEFAULT 'unknown',
      source TEXT NOT NULL DEFAULT 'probe',
      confidence REAL NOT NULL DEFAULT 0,
      notes TEXT,
      observed_at TEXT NOT NULL DEFAULT (datetime('now')),
      updated_at TEXT NOT NULL DEFAULT (datetime('now')),
      PRIMARY KEY (platform, key_id, quota_pool_key, metric)
    );
    CREATE INDEX IF NOT EXISTS idx_provider_quota_state_platform ON provider_quota_state(platform, key_id, updated_at);
    CREATE INDEX IF NOT EXISTS idx_provider_quota_state_reset_at ON provider_quota_state(reset_at);

    CREATE TABLE IF NOT EXISTS provider_quota_observations (
      id TEXT PRIMARY KEY,
      platform TEXT NOT NULL,
      key_id INTEGER NOT NULL,
      provider_account_id TEXT,
      model_id TEXT,
      quota_pool_key TEXT NOT NULL,
      metric TEXT NOT NULL,
      status_code INTEGER,
      limit_value INTEGER,
      remaining_value INTEGER,
      reset_at TEXT,
      retry_after_ms INTEGER,
      reset_strategy TEXT NOT NULL DEFAULT 'unknown',
      source TEXT NOT NULL DEFAULT 'probe',
      confidence REAL NOT NULL DEFAULT 0,
      notes TEXT,
      raw_json TEXT,
      endpoint TEXT,
      observed_at TEXT NOT NULL DEFAULT (datetime('now')),
      created_at TEXT NOT NULL DEFAULT (datetime('now'))
    );
    CREATE INDEX IF NOT EXISTS idx_provider_quota_observations_platform ON provider_quota_observations(platform, key_id, observed_at);
    CREATE INDEX IF NOT EXISTS idx_provider_quota_observations_reset_at ON provider_quota_observations(reset_at);
  `); err != nil {
		return err
	}

	if err := baselineEnsureRequestKeyIdColumn(tx); err != nil {
		return err
	}
	if err := baselineEnsureApiKeysBaseUrlColumn(tx); err != nil {
		return err
	}
	if err := baselineEnsureModelsKeyIdColumn(tx); err != nil {
		return err
	}
	if err := baselineEnsureRequestTtfbColumn(tx); err != nil {
		return err
	}
	return baselineEnsureRequestRequestedModelColumn(tx)
}

// `requested_model` is the model id the CLIENT pinned in the request body.
// NULL when the request was auto-routed ('auto' or omitted model field).
// requested_model = model_id means the pin was honored; a different model_id
// means rate limits or failures forced a failover to another model.
func baselineEnsureRequestRequestedModelColumn(tx *sql.Tx) error {
	return addColumnIfMissing(tx, "requests", "requested_model", "TEXT")
}

// `ttfb_ms` is the time-to-first-byte for streaming responses (ms from dispatch
// to the first chunk). NULL for non-streaming or pre-existing rows. Feeds the
// bandit router's latency axis (server/src/services/scoring.ts).
func baselineEnsureRequestTtfbColumn(tx *sql.Tx) error {
	return addColumnIfMissing(tx, "requests", "ttfb_ms", "INTEGER")
}

func baselineEnsureRequestKeyIdColumn(tx *sql.Tx) error {
	if err := addColumnIfMissing(tx, "requests", "key_id", "INTEGER"); err != nil {
		return err
	}
	return exec(tx, "CREATE INDEX IF NOT EXISTS idx_requests_key_id ON requests(key_id)")
}

// `base_url` is the upstream endpoint for the user-configured 'custom' provider
// (#117). NULL for every built-in platform — they use their hardcoded base URL.
func baselineEnsureApiKeysBaseUrlColumn(tx *sql.Tx) error {
	return addColumnIfMissing(tx, "api_keys", "base_url", "TEXT")
}

// `key_id` binds a custom model to the api_keys row that carries ITS endpoint,
// so several custom providers can coexist (#212). NULL for built-in platforms
// (any key of the platform serves any of its models).
func baselineEnsureModelsKeyIdColumn(tx *sql.Tx) error {
	ok, err := hasColumn(tx, "models", "key_id")
	if err != nil || ok {
		return err
	}
	if err := exec(tx, "ALTER TABLE models ADD COLUMN key_id INTEGER"); err != nil {
		return err
	}
	// Backfill: bind pre-existing custom models to the (single) legacy custom
	// endpoint key so they keep routing to the URL they were created for.
	return exec(tx, `
      UPDATE models
         SET key_id = (SELECT id FROM api_keys WHERE platform = 'custom' ORDER BY id LIMIT 1)
       WHERE platform = 'custom' AND key_id IS NULL
    `)
}

// baselineAModelRow is one models seed/insert row in column order:
// platform, model_id, display_name, intelligence_rank, speed_rank,
// size_label, rpm_limit, rpd_limit, tpm_limit, tpd_limit,
// monthly_token_budget, context_window. Nullable limits are any so
// nil maps to SQL NULL, as in the original.
type baselineAModelRow struct {
	platform           string
	modelId            string
	displayName        string
	intelligenceRank   int
	speedRank          int
	sizeLabel          string
	rpmLimit           any
	rpdLimit           any
	tpmLimit           any
	tpdLimit           any
	monthlyTokenBudget string
	contextWindow      any
}

func baselineAInsertModels(tx *sql.Tx, query string, models []baselineAModelRow) error {
	for _, m := range models {
		if err := exec(tx, query, m.platform, m.modelId, m.displayName, m.intelligenceRank, m.speedRank, m.sizeLabel, m.rpmLimit, m.rpdLimit, m.tpmLimit, m.tpdLimit, m.monthlyTokenBudget, m.contextWindow); err != nil {
			return err
		}
	}
	return nil
}

// baselineAAddMissingFallbacks gives every model without a
// fallback_config row one, continuing after the current max priority.
// missingQuery is the caller's exact SELECT of missing model ids.
func baselineAAddMissingFallbacks(tx *sql.Tx, missingQuery string) error {
	rows, err := tx.Query(missingQuery)
	if err != nil {
		return err
	}
	var missing []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		missing = append(missing, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if len(missing) > 0 {
		maxPriority, _, err := queryInt(tx, "SELECT COALESCE(MAX(priority), 0) AS mx FROM fallback_config")
		if err != nil {
			return err
		}
		for i, id := range missing {
			if err := exec(tx, "INSERT INTO fallback_config (model_db_id, priority, enabled) VALUES (?, ?, 1)", id, maxPriority+int64(i)+1); err != nil {
				return err
			}
		}
	}
	return nil
}

func baselineSeedModels(tx *sql.Tx) error {
	count, _, err := queryInt(tx, "SELECT COUNT(*) as cnt FROM models")
	if err != nil {
		return err
	}
	if count > 0 {
		return nil
	}

	// NOTE: Limits current as of April 2026. See migrateModels() for in-place updates.
	baselineASeedModels := []baselineAModelRow{
		// Google — gemini-2.5-flash free quotas were cut Dec 2025 (now ~20 RPD, budget much lower than before)
		{"google", "gemini-2.5-pro", "Gemini 2.5 Pro", 1, 8, "Frontier", 5, 100, 250000, nil, "~12M", 1048576},
		{"google", "gemini-2.5-flash", "Gemini 2.5 Flash", 4, 5, "Large", 10, 20, 250000, nil, "~3M", 1048576},
		{"google", "gemini-2.5-flash-lite", "Gemini 2.5 Flash-Lite", 8, 3, "Medium", 15, 1000, 250000, nil, "~120M", 1048576},
		// OpenRouter — upgraded DeepSeek R1 -> V3.1 (stronger reasoning); default RPD ~200
		{"openrouter", "deepseek/deepseek-v3.1:free", "DeepSeek V3.1 (free)", 2, 10, "Frontier", 20, 200, nil, nil, "~6M", 131072},
		{"openrouter", "moonshotai/kimi-k2:free", "Kimi K2 (free)", 2, 9, "Frontier", 20, 200, nil, nil, "~6M", 131072},
		{"openrouter", "qwen/qwen3-coder:free", "Qwen3 Coder (free)", 3, 9, "Frontier", 20, 200, nil, nil, "~6M", 262144},
		{"openrouter", "z-ai/glm-4.5-air:free", "GLM-4.5 Air (free)", 4, 9, "Large", 20, 200, nil, nil, "~6M", 131072},
		// Cerebras — same 30 RPM / 1M TPD free pool; adding frontier coder, Llama 4 Maverick, GPT-OSS
		{"cerebras", "qwen-3-coder-480b", "Qwen3-Coder 480B", 2, 1, "Frontier", 30, nil, 60000, 1000000, "~30M", 131072},
		{"cerebras", "llama-4-maverick-17b-128e-instruct", "Llama 4 Maverick", 3, 1, "Frontier", 30, nil, 60000, 1000000, "~30M", 131072},
		{"cerebras", "qwen3-235b", "Qwen3 235B", 3, 1, "Large", 30, nil, 60000, 1000000, "~30M", 8192},
		{"cerebras", "gpt-oss-120b", "GPT-OSS 120B", 3, 1, "Large", 30, nil, 60000, 1000000, "~30M", 131072},
		// GitHub Models — GPT-4o replaced with GPT-5 (same free tier key)
		{"github", "openai/gpt-5", "GPT-5 (GitHub)", 1, 7, "Frontier", 10, 50, nil, nil, "~18M", 128000},
		// SambaNova — 70B RPM bumped to 20
		{"sambanova", "Meta-Llama-3.3-70B-Instruct", "Llama 3.3 70B", 6, 9, "Large", 20, nil, nil, 200000, "~6M", 8192},
		// Mistral — Experiment pool ~1B tokens/mo shared across all models
		{"mistral", "mistral-large-latest", "Mistral Large 3", 7, 8, "Large", 2, nil, 500000, nil, "~50-100M", 131072},
		{"mistral", "magistral-medium-latest", "Magistral Medium", 4, 8, "Large", 2, nil, 500000, nil, "~50-100M", 40000},
		{"mistral", "codestral-latest", "Codestral", 6, 6, "Medium", 2, nil, 500000, nil, "~50-100M", 32000},
		// Groq — scout TPM corrected to 6k (not 30k)
		{"groq", "llama-3.3-70b-versatile", "Llama 3.3 70B", 9, 2, "Medium", 30, 1000, 6000, 500000, "~15M", 131072},
		{"groq", "llama-4-scout-17b-16e-instruct", "Llama 4 Scout", 10, 2, "Medium", 30, 1000, 6000, 1000000, "~30M", 131072},
		// NVIDIA NIM — moved to credit-based model in 2025; no longer truly recurring monthly. Disabled by default.
		{"nvidia", "meta/llama-3.1-70b-instruct", "Llama 3.1 70B (NV)", 11, 6, "Large", 40, nil, nil, nil, "credits-based", 131072},
		// Cohere — trial tier is 1000 calls/mo total → realistic budget 1-2M
		{"cohere", "command-r-plus-08-2024", "Command R+ (08-2024)", 12, 11, "Large", 20, 33, nil, nil, "~1-2M", 131072},
		{"cloudflare", "@cf/meta/llama-3.1-70b-instruct", "Llama 3.1 70B (CF)", 13, 11, "Medium", nil, nil, nil, nil, "~18-45M", 131072},
		// Hugging Face — free Inference credits are ~$0.10/mo → budget closer to 1-3M on a 70B model
		{"huggingface", "accounts/fireworks/models/llama-v3p3-70b-instruct", "Llama 3.3 70B (HF)", 14, 11, "Medium", nil, nil, nil, nil, "~1-3M", 131072},
		// New providers — recurring monthly free tiers, no card required
		{"zhipu", "glm-4.5-flash", "GLM-4.5 Flash", 5, 4, "Large", nil, nil, nil, 1000000, "~30M", 131072},
		{"moonshot", "kimi-latest", "Kimi Latest", 4, 8, "Large", 60, nil, nil, 500000, "~15M", 200000},
		{"minimax", "MiniMax-M1", "MiniMax M1", 5, 8, "Large", 20, nil, 1000000, nil, "~30M", 200000},
	}

	if err := baselineAInsertModels(tx, `
    INSERT INTO models (platform, model_id, display_name, intelligence_rank, speed_rank, size_label, rpm_limit, rpd_limit, tpm_limit, tpd_limit, monthly_token_budget, context_window)
    VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
  `, baselineASeedModels); err != nil {
		return err
	}

	// Seed default fallback config from models
	rows, err := tx.Query("SELECT id, intelligence_rank FROM models ORDER BY intelligence_rank ASC")
	if err != nil {
		return err
	}
	var allModelIds []int64
	for rows.Next() {
		var id, intelligenceRank int64
		if err := rows.Scan(&id, &intelligenceRank); err != nil {
			rows.Close()
			return err
		}
		allModelIds = append(allModelIds, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for i, id := range allModelIds {
		if err := exec(tx, "INSERT INTO fallback_config (model_db_id, priority, enabled) VALUES (?, ?, 1)", id, i+1); err != nil {
			return err
		}
	}

	log.Printf("Seeded %d models and fallback config", len(baselineASeedModels))
	return nil
}

// Idempotent migration to bring existing DBs up to the April 2026 pool.
// Covers: replaces outdated models (DeepSeek R1 → V3.1, GPT-4o → GPT-5),
// corrects stale rate-limits / monthly budgets, adds new smarter models
// and three new providers (Zhipu, Moonshot, MiniMax).
func baselineMigrateModels(tx *sql.Tx) error {
	// 1) Replace outdated models in-place (preserves fallback_config & any references)
	rename := func(platform, from, to string, apply func(*sql.Tx) error) error {
		return baselineRenameModel(tx, platform, from, to, apply)
	}
	// DeepSeek R1 (free) -> DeepSeek V3.1 (free)
	if err := rename("openrouter", "deepseek/deepseek-r1:free", "deepseek/deepseek-v3.1:free", func(d *sql.Tx) error {
		return exec(d, `
      UPDATE models
         SET model_id = 'deepseek/deepseek-v3.1:free', display_name = 'DeepSeek V3.1 (free)', intelligence_rank = 2,
             monthly_token_budget = '~6M', rpd_limit = COALESCE(200, rpd_limit),
             context_window = COALESCE(131072, context_window),
             size_label = COALESCE('Frontier', size_label)
       WHERE platform = 'openrouter' AND model_id = 'deepseek/deepseek-r1:free'
    `)
	}); err != nil {
		return err
	}
	// GitHub GPT-4o -> GPT-5
	if err := rename("github", "gpt-4o", "openai/gpt-5", func(d *sql.Tx) error {
		return exec(d, `
      UPDATE models
         SET model_id = 'openai/gpt-5', display_name = 'GPT-5 (GitHub)', intelligence_rank = 1,
             monthly_token_budget = '~18M',
             context_window = COALESCE(128000, context_window),
             size_label = COALESCE('Frontier', size_label)
       WHERE platform = 'github' AND model_id = 'gpt-4o'
    `)
	}); err != nil {
		return err
	}

	// 2) Correct stale limits / budgets on existing rows
	for _, query := range []string{
		"UPDATE models SET rpd_limit = 20, monthly_token_budget = '~3M' WHERE platform = 'google' AND model_id = 'gemini-2.5-flash'",
		"UPDATE models SET rpm_limit = 20 WHERE platform = 'sambanova' AND model_id = 'Meta-Llama-3.3-70B-Instruct'",
		"UPDATE models SET tpm_limit = 6000 WHERE platform = 'groq' AND model_id = 'llama-4-scout-17b-16e-instruct'",
		"UPDATE models SET monthly_token_budget = '~1-2M' WHERE platform = 'cohere' AND model_id = 'command-r-plus-08-2024'",
		"UPDATE models SET monthly_token_budget = '~1-3M' WHERE platform = 'huggingface' AND model_id = 'accounts/fireworks/models/llama-v3p3-70b-instruct'",
		// NVIDIA moved to credit model — disable and label accordingly
		"UPDATE models SET monthly_token_budget = 'credits-based', enabled = 0 WHERE platform = 'nvidia' AND model_id = 'meta/llama-3.1-70b-instruct'",
	} {
		if err := exec(tx, query); err != nil {
			return err
		}
	}

	// 3) Insert new models (UNIQUE(platform, model_id) makes this idempotent)
	baselineANewModels := []baselineAModelRow{
		// Cerebras — same free pool as qwen3-235b
		{"cerebras", "qwen-3-coder-480b", "Qwen3-Coder 480B", 2, 1, "Frontier", 30, nil, 60000, 1000000, "~30M", 131072},
		{"cerebras", "llama-4-maverick-17b-128e-instruct", "Llama 4 Maverick", 3, 1, "Frontier", 30, nil, 60000, 1000000, "~30M", 131072},
		{"cerebras", "gpt-oss-120b", "GPT-OSS 120B", 3, 1, "Large", 30, nil, 60000, 1000000, "~30M", 131072},
		// OpenRouter free tier
		{"openrouter", "deepseek/deepseek-v3.1:free", "DeepSeek V3.1 (free)", 2, 10, "Frontier", 20, 200, nil, nil, "~6M", 131072},
		{"openrouter", "moonshotai/kimi-k2:free", "Kimi K2 (free)", 2, 9, "Frontier", 20, 200, nil, nil, "~6M", 131072},
		{"openrouter", "qwen/qwen3-coder:free", "Qwen3 Coder (free)", 3, 9, "Frontier", 20, 200, nil, nil, "~6M", 262144},
		{"openrouter", "z-ai/glm-4.5-air:free", "GLM-4.5 Air (free)", 4, 9, "Large", 20, 200, nil, nil, "~6M", 131072},
		// Mistral Experiment pool — shared ~1B/mo across models
		{"mistral", "magistral-medium-latest", "Magistral Medium", 4, 8, "Large", 2, nil, 500000, nil, "~50-100M", 40000},
		{"mistral", "codestral-latest", "Codestral", 6, 6, "Medium", 2, nil, 500000, nil, "~50-100M", 32000},
		// New providers
		{"zhipu", "glm-4.5-flash", "GLM-4.5 Flash", 5, 4, "Large", nil, nil, nil, 1000000, "~30M", 131072},
		{"moonshot", "kimi-latest", "Kimi Latest", 4, 8, "Large", 60, nil, nil, 500000, "~15M", 200000},
		{"minimax", "MiniMax-M1", "MiniMax M1", 5, 8, "Large", 20, nil, 1000000, nil, "~30M", 200000},
	}

	if err := baselineAInsertModels(tx, `
    INSERT OR IGNORE INTO models (platform, model_id, display_name, intelligence_rank, speed_rank, size_label, rpm_limit, rpd_limit, tpm_limit, tpd_limit, monthly_token_budget, context_window)
    VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
  `, baselineANewModels); err != nil {
		return err
	}

	// Ensure every model has a fallback_config row (new inserts + any orphans)
	return baselineAAddMissingFallbacks(tx, `
      SELECT m.id FROM models m
      LEFT JOIN fallback_config f ON m.id = f.model_db_id
      WHERE f.id IS NULL
      ORDER BY m.intelligence_rank ASC
    `)
}

// Second-pass migration after live-testing every model against its provider.
// Corrects model IDs verified wrong, removes models not actually available on
// the current free tier, and adds real :free OpenRouter models found in the
// live catalog (April 2026).
func baselineMigrateModelsV2(tx *sql.Tx) error {
	// Helper: delete a model and its fallback_config entry (FK is RESTRICT-by-default)
	baselineARemovals := [][2]string{
		// GitHub free tier does NOT include GPT-5 (only catalog-listed). Revert handled below.
		// Cerebras: qwen-3-coder-480b and llama-4-maverick not on free tier; gpt-oss-120b is listed
		// but requires special access — our key gets 404. Remove all three.
		{"cerebras", "qwen-3-coder-480b"},
		{"cerebras", "llama-4-maverick-17b-128e-instruct"},
		{"cerebras", "gpt-oss-120b"},
		// These OpenRouter :free variants do not exist in the live catalog (April 2026)
		{"openrouter", "deepseek/deepseek-v3.1:free"},
		{"openrouter", "moonshotai/kimi-k2:free"},
	}
	for _, removal := range baselineARemovals {
		if err := exec(tx, `
    DELETE FROM fallback_config WHERE model_db_id IN (
      SELECT id FROM models WHERE platform = ? AND model_id = ?
    )
  `, removal[0], removal[1]); err != nil {
			return err
		}
		if err := exec(tx, "DELETE FROM models WHERE platform = ? AND model_id = ?", removal[0], removal[1]); err != nil {
			return err
		}
	}

	// GitHub: gpt-5 is in the model catalog but returns "unavailable_model" on free tier
	// inference. Revert to gpt-4o which works. This only runs if the gpt-5 row exists.
	if err := baselineRenameModel(tx, "github", "openai/gpt-5", "gpt-4o", func(d *sql.Tx) error {
		return exec(d, `
    UPDATE models
       SET model_id = 'gpt-4o', display_name = 'GPT-4o', intelligence_rank = 5,
           size_label = 'Large', context_window = 8000, monthly_token_budget = '~18M'
     WHERE platform = 'github' AND model_id = 'openai/gpt-5'
  `)
	}); err != nil {
		return err
	}

	// Groq: scout requires the meta-llama/ publisher prefix
	if err := baselineRenameModel(tx, "groq", "llama-4-scout-17b-16e-instruct", "meta-llama/llama-4-scout-17b-16e-instruct", func(d *sql.Tx) error {
		return exec(d, `
    UPDATE models SET model_id = 'meta-llama/llama-4-scout-17b-16e-instruct'
     WHERE platform = 'groq' AND model_id = 'llama-4-scout-17b-16e-instruct'
  `)
	}); err != nil {
		return err
	}

	// Add real OpenRouter :free models that exist in the live catalog
	baselineAAdditions := []baselineAModelRow{
		// Frontier-tier free models verified in OR catalog 2026-04
		{"openrouter", "nvidia/nemotron-3-super-120b-a12b:free", "Nemotron 3 Super 120B (free)", 2, 9, "Frontier", 20, 200, nil, nil, "~6M", 262144},
		{"openrouter", "qwen/qwen3-next-80b-a3b-instruct:free", "Qwen3-Next 80B (free)", 3, 9, "Large", 20, 200, nil, nil, "~6M", 262144},
		{"openrouter", "minimax/minimax-m2.5:free", "MiniMax M2.5 (free)", 3, 9, "Large", 20, 200, nil, nil, "~6M", 196608},
		{"openrouter", "google/gemma-4-31b-it:free", "Gemma 4 31B (free)", 5, 9, "Medium", 20, 200, nil, nil, "~6M", 262144},
	}
	if err := baselineAInsertModels(tx, `
    INSERT OR IGNORE INTO models (platform, model_id, display_name, intelligence_rank, speed_rank, size_label, rpm_limit, rpd_limit, tpm_limit, tpd_limit, monthly_token_budget, context_window)
    VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
  `, baselineAAdditions); err != nil {
		return err
	}
	// Fallback entries for new models
	return baselineAAddMissingFallbacks(tx, `
      SELECT m.id FROM models m
      LEFT JOIN fallback_config f ON m.id = f.model_db_id
      WHERE f.id IS NULL ORDER BY m.intelligence_rank ASC
    `)
}

// Re-rank intelligence based on April 2026 coding + agentic tool-use benchmarks:
// SWE-bench Verified, Terminal-Bench 2, TAU-Bench, Aider Polyglot.
// Higher rank = weaker. Ties are allowed (same weights across providers).
func baselineMigrateModelsV3Ranks(tx *sql.Tx) error {
	type baselineARank struct {
		rank     int
		platform string
		modelId  string
	}
	baselineARanks := []baselineARank{
		// #1-10 frontier coders / agents
		{1, "openrouter", "minimax/minimax-m2.5:free"},              // SWE-V ~80%, TB2 ~57%
		{2, "openrouter", "qwen/qwen3-coder:free"},                  // SWE-V ~70%
		{3, "openrouter", "qwen/qwen3-next-80b-a3b-instruct:free"},  // SWE-V ~70.6%
		{4, "moonshot", "kimi-latest"},                              // K2: SWE-V ~71%
		{5, "cerebras", "qwen-3-235b-a22b-instruct-2507"},           // SWE-V ~65-72%
		{6, "google", "gemini-2.5-pro"},                             // SWE-V 63.8%, Aider 83%
		{7, "openrouter", "z-ai/glm-4.5-air:free"},                  // ~58% SWE-V (distill of 4.5)
		{8, "openrouter", "openai/gpt-oss-120b:free"},               // SWE-V 62.4%
		{9, "openrouter", "nvidia/nemotron-3-super-120b-a12b:free"}, // SWE-V 53.7%
		{10, "minimax", "MiniMax-M1"},                               // M1 predecessor, ~45-55%
		// #11-15 mid-tier specialists
		{11, "mistral", "codestral-latest"}, // HumanEval 86.6%
		{12, "mistral", "mistral-large-latest"},
		{13, "mistral", "magistral-medium-latest"}, // reasoning, not code-tuned
		{14, "google", "gemini-2.5-flash"},
		{15, "zhipu", "glm-4.5-flash"},
		// #16 Llama 3.3 70B — identical weights across providers (tie)
		{16, "groq", "llama-3.3-70b-versatile"},
		{16, "sambanova", "Meta-Llama-3.3-70B-Instruct"},
		{16, "openrouter", "meta-llama/llama-3.3-70b-instruct:free"},
		{16, "huggingface", "accounts/fireworks/models/llama-v3p3-70b-instruct"},
		// #17-23 weaker
		{17, "openrouter", "nousresearch/hermes-3-llama-3.1-405b:free"}, // L3.1 base with tool-use tune
		{18, "groq", "meta-llama/llama-4-scout-17b-16e-instruct"},       // multimodal focus
		{19, "openrouter", "google/gemma-4-31b-it:free"},
		{20, "google", "gemini-2.5-flash-lite"},
		{21, "github", "gpt-4o"},                              // Aug 2024, SWE-V ~33%
		{22, "nvidia", "meta/llama-3.1-70b-instruct"},         // older Llama 3.1 tune
		{22, "cloudflare", "@cf/meta/llama-3.1-70b-instruct"}, // same base weights
		{23, "cohere", "command-r-plus-08-2024"},              // RAG-focused, weakest on code
	}
	for _, r := range baselineARanks {
		if err := exec(tx, "UPDATE models SET intelligence_rank = ? WHERE platform = ? AND model_id = ?", r.rank, r.platform, r.modelId); err != nil {
			return err
		}
	}
	return nil
}
