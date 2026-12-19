package freellmdb

import "database/sql"

// baseline_b.go ports migrateModelsV4 through migrateModelsV10 from the
// FreeLLMAPI legacy baseline migration (lines 624-1049 of
// 20260101_000000_legacy_baseline.ts). The original's inner
// db.transaction(...) blocks become plain sequential statements: the
// whole baseline already runs inside the caller's transaction.

// baselineBModel is one catalog row for the shared INSERT OR IGNORE
// shape used by V4-V10. Nullable numeric limits are any so nil maps to
// SQL NULL exactly as the original's null.
type baselineBModel struct {
	platform         string
	modelID          string
	displayName      string
	intelligenceRank int
	speedRank        int
	sizeLabel        string
	rpmLimit         any
	rpdLimit         any
	tpmLimit         any
	tpdLimit         any
	monthlyBudget    string
	contextWindow    any
}

const baselineBInsertModelSQL = `
    INSERT OR IGNORE INTO models (platform, model_id, display_name, intelligence_rank, speed_rank, size_label, rpm_limit, rpd_limit, tpm_limit, tpd_limit, monthly_token_budget, context_window)
    VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
  `

// baselineBInsertModels inserts the additions, then backfills
// fallback_config rows (appended after the current max priority, in
// intelligence_rank order) for every model that lacks one — the apply()
// block repeated verbatim in V4-V8 and V10.
func baselineBInsertModels(tx *sql.Tx, additions []baselineBModel) error {
	for _, a := range additions {
		if err := exec(tx, baselineBInsertModelSQL,
			a.platform, a.modelID, a.displayName, a.intelligenceRank,
			a.speedRank, a.sizeLabel, a.rpmLimit, a.rpdLimit, a.tpmLimit,
			a.tpdLimit, a.monthlyBudget, a.contextWindow); err != nil {
			return err
		}
	}
	rows, err := tx.Query(`
      SELECT m.id FROM models m
      LEFT JOIN fallback_config f ON m.id = f.model_db_id
      WHERE f.id IS NULL ORDER BY m.intelligence_rank ASC
    `)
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

// baselineBRemoveModels deletes fallback_config rows before the model
// rows, in list order — the applyRemovals block repeated in V4, V6, V7.
func baselineBRemoveModels(tx *sql.Tx, removals [][2]string) error {
	for _, r := range removals {
		if err := exec(tx, `
    DELETE FROM fallback_config WHERE model_db_id IN (
      SELECT id FROM models WHERE platform = ? AND model_id = ?
    )
  `, r[0], r[1]); err != nil {
			return err
		}
		if err := exec(tx, "DELETE FROM models WHERE platform = ? AND model_id = ?", r[0], r[1]); err != nil {
			return err
		}
	}
	return nil
}

// baselineMigrateModelsV4 removes unavailable / tool-weak entries,
// renames CF llama-3.1 to 3.3 fp8-fast, corrects stale limits, adds
// live-probed tool-capable models, and re-ranks the catalog by agentic
// tool-use capability.
func baselineMigrateModelsV4(tx *sql.Tx) error {
	// 1) Remove entries that are unavailable or fail agentic tool use
	removals := [][2]string{
		{"moonshot", "kimi-latest"},                                          // paid-only now ($1 min deposit)
		{"minimax", "MiniMax-M1"},                                            // superseded; use OR minimax-m2.5:free
		{"openrouter", "google/gemma-4-31b-it:free"},                         // weak at tool use
		{"huggingface", "accounts/fireworks/models/llama-v3p3-70b-instruct"}, // emits tool call as text content, not structured
	}
	if err := baselineBRemoveModels(tx, removals); err != nil {
		return err
	}

	// 2) Cloudflare: replace Llama 3.1 70B with the current-gen 3.3 70B fp8-fast
	if err := baselineRenameModel(tx, "cloudflare", "@cf/meta/llama-3.1-70b-instruct", "@cf/meta/llama-3.3-70b-instruct-fp8-fast", func(tx *sql.Tx) error {
		return exec(tx, `
    UPDATE models
       SET model_id = '@cf/meta/llama-3.3-70b-instruct-fp8-fast',
           display_name = 'Llama 3.3 70B fp8-fast (CF)',
           context_window = 131072
     WHERE platform = 'cloudflare' AND model_id = '@cf/meta/llama-3.1-70b-instruct'
  `)
	}); err != nil {
		return err
	}

	// 3) Field corrections verified via primary sources + live probe
	corrections := []string{
		"UPDATE models SET tpm_limit = 12000 WHERE platform = 'groq' AND model_id = 'llama-3.3-70b-versatile'",
		"UPDATE models SET rpd_limit = 20 WHERE platform = 'sambanova' AND model_id = 'Meta-Llama-3.3-70B-Instruct'",
		"UPDATE models SET rpd_limit = 14400 WHERE platform = 'cerebras' AND model_id = 'qwen-3-235b-a22b-instruct-2507'",
		"UPDATE models SET rpd_limit = 250, monthly_token_budget = '~25M' WHERE platform = 'google' AND model_id = 'gemini-2.5-flash'",
		// gemini-2.5-pro is at-risk: April 2026 Google moved Pro-class off free
		// tier in practice; the live probe hit "quota exceeded" immediately.
		// Cut rpd in half to reduce 429 blast radius.
		"UPDATE models SET rpd_limit = 50, monthly_token_budget = '~6M' WHERE platform = 'google' AND model_id = 'gemini-2.5-pro'",
	}
	for _, q := range corrections {
		if err := exec(tx, q); err != nil {
			return err
		}
	}

	// 4) Add live-probed, tool-capable models
	additions := []baselineBModel{
		// OpenRouter :free — shared 20 RPM / 200 RPD / ~6M tokens across :free pool
		{"openrouter", "inclusionai/ling-2.6-flash:free", "Ling 2.6 Flash (free)", 7, 9, "Large", 20, 200, nil, nil, "~6M", 262144},
		{"openrouter", "arcee-ai/trinity-large-preview:free", "Trinity Large Preview (free)", 13, 9, "Frontier", 20, 200, nil, nil, "~6M", 131072},
		{"openrouter", "nvidia/nemotron-3-nano-30b-a3b:free", "Nemotron 3 Nano 30B (free)", 22, 9, "Medium", 20, 200, nil, nil, "~6M", 262144},
		{"openrouter", "openai/gpt-oss-120b:free", "GPT-OSS 120B (free)", 6, 9, "Large", 20, 200, nil, nil, "~6M", 131072},
		{"openrouter", "openai/gpt-oss-20b:free", "GPT-OSS 20B (free)", 18, 9, "Medium", 20, 200, nil, nil, "~6M", 131072},
		{"openrouter", "meta-llama/llama-3.3-70b-instruct:free", "Llama 3.3 70B (free)", 17, 9, "Medium", 20, 200, nil, nil, "~6M", 131072},

		// SambaNova — 20 RPM / 20 RPD / 200K TPD shared free Developer tier
		{"sambanova", "DeepSeek-V3.1", "DeepSeek V3.1", 5, 9, "Frontier", 20, 20, nil, 200000, "~3M", 131072},
		{"sambanova", "DeepSeek-V3.2", "DeepSeek V3.2", 4, 9, "Frontier", 20, 20, nil, 200000, "~3M", 131072},
		{"sambanova", "Llama-4-Maverick-17B-128E-Instruct", "Llama 4 Maverick", 11, 9, "Large", 20, 20, nil, 200000, "~3M", 8192},
		{"sambanova", "gpt-oss-120b", "GPT-OSS 120B (SambaNova)", 6, 9, "Large", 20, 20, nil, 200000, "~3M", 131072},

		// Groq — very fast; 30 RPM per model, 1000 RPD on most, 14.4k on the 8B
		{"groq", "openai/gpt-oss-120b", "GPT-OSS 120B (Groq)", 6, 2, "Large", 30, 1000, 8000, 200000, "~6M", 131072},
		{"groq", "openai/gpt-oss-20b", "GPT-OSS 20B (Groq)", 18, 2, "Medium", 30, 1000, 8000, 200000, "~6M", 131072},
		{"groq", "qwen/qwen3-32b", "Qwen3 32B (Groq)", 19, 2, "Medium", 60, 1000, 6000, 500000, "~15M", 131072},
		{"groq", "llama-3.1-8b-instant", "Llama 3.1 8B Instant", 28, 2, "Small", 30, 14400, 6000, 500000, "~15M", 131072},

		// Mistral Experiment tier — shared 2 RPM / 500k TPM / 1B tokens/mo across all models
		{"mistral", "devstral-latest", "Devstral", 16, 8, "Medium", 2, nil, 500000, nil, "~50-100M", 131072},
		{"mistral", "mistral-medium-latest", "Mistral Medium 3.5", 14, 8, "Large", 2, nil, 500000, nil, "~50-100M", 131072},

		// GitHub Models — Low-tier category (15 RPM / 150 RPD, 8K in / 4K out per call)
		{"github", "openai/gpt-4.1", "GPT-4.1 (GitHub)", 20, 7, "Large", 10, 50, nil, nil, "~9M", 8000},

		// Cohere — shared 1000 calls/mo trial pool, 20 RPM Chat
		{"cohere", "command-a-03-2025", "Command-A (03-2025)", 27, 11, "Large", 20, 33, nil, nil, "~1-2M", 131072},

		// Cloudflare Workers AI — shared 10K Neurons/day free pool across all @cf/* models
		{"cloudflare", "@cf/openai/gpt-oss-120b", "GPT-OSS 120B (CF)", 6, 11, "Large", nil, nil, nil, nil, "~18-45M", 131072},
		{"cloudflare", "@cf/zai-org/glm-4.7-flash", "GLM-4.7 Flash (CF)", 10, 11, "Large", nil, nil, nil, nil, "~18-45M", 131072},
		{"cloudflare", "@cf/meta/llama-4-scout-17b-16e-instruct", "Llama 4 Scout (CF)", 12, 11, "Large", nil, nil, nil, nil, "~18-45M", 131072},
	}
	if err := baselineBInsertModels(tx, additions); err != nil {
		return err
	}

	// 5) Re-rank the live catalog by agentic tool-use capability (lower = smarter).
	//    Grounded in April 2026 SWE-Bench Verified + BFCL v3 + Tau-Bench numbers.
	type baselineBRank struct {
		rank     int
		platform string
		modelID  string
	}
	ranks := []baselineBRank{
		{1, "openrouter", "minimax/minimax-m2.5:free"},
		{2, "openrouter", "qwen/qwen3-coder:free"},
		{3, "openrouter", "qwen/qwen3-next-80b-a3b-instruct:free"},
		{4, "sambanova", "DeepSeek-V3.2"},
		{5, "sambanova", "DeepSeek-V3.1"},
		{6, "cerebras", "qwen-3-235b-a22b-instruct-2507"},
		{6, "openrouter", "openai/gpt-oss-120b:free"},
		{6, "groq", "openai/gpt-oss-120b"},
		{6, "sambanova", "gpt-oss-120b"},
		{6, "cloudflare", "@cf/openai/gpt-oss-120b"},
		{7, "openrouter", "inclusionai/ling-2.6-flash:free"},
		{8, "openrouter", "z-ai/glm-4.5-air:free"},
		{10, "cloudflare", "@cf/zai-org/glm-4.7-flash"},
		{11, "sambanova", "Llama-4-Maverick-17B-128E-Instruct"},
		{12, "groq", "meta-llama/llama-4-scout-17b-16e-instruct"},
		{12, "cloudflare", "@cf/meta/llama-4-scout-17b-16e-instruct"},
		{13, "openrouter", "arcee-ai/trinity-large-preview:free"},
		{14, "google", "gemini-2.5-pro"},
		{14, "mistral", "mistral-large-latest"},
		{14, "mistral", "mistral-medium-latest"},
		{16, "mistral", "devstral-latest"},
		{16, "mistral", "codestral-latest"},
		{17, "groq", "llama-3.3-70b-versatile"},
		{17, "sambanova", "Meta-Llama-3.3-70B-Instruct"},
		{17, "cloudflare", "@cf/meta/llama-3.3-70b-instruct-fp8-fast"},
		{17, "openrouter", "meta-llama/llama-3.3-70b-instruct:free"},
		{17, "nvidia", "meta/llama-3.1-70b-instruct"},
		{18, "openrouter", "openai/gpt-oss-20b:free"},
		{18, "groq", "openai/gpt-oss-20b"},
		{19, "groq", "qwen/qwen3-32b"},
		{20, "google", "gemini-2.5-flash"},
		{20, "github", "openai/gpt-4.1"},
		{21, "mistral", "magistral-medium-latest"},
		{22, "openrouter", "nvidia/nemotron-3-super-120b-a12b:free"},
		{23, "openrouter", "nvidia/nemotron-3-nano-30b-a3b:free"},
		{24, "zhipu", "glm-4.5-flash"},
		{25, "github", "gpt-4o"},
		{26, "google", "gemini-2.5-flash-lite"},
		{27, "cohere", "command-a-03-2025"},
		{27, "cohere", "command-r-plus-08-2024"},
		{28, "groq", "llama-3.1-8b-instant"},
	}
	for _, r := range ranks {
		if err := exec(tx, "UPDATE models SET intelligence_rank = ? WHERE platform = ? AND model_id = ?", r.rank, r.platform, r.modelID); err != nil {
			return err
		}
	}
	return nil
}

// baselineMigrateModelsV5: Google moved all Pro-tier Gemini off the free
// tier on 2026-04-01 — disable gemini-2.5-pro. Add Cerebras
// zai-glm-4.7 (355B z.ai GLM preview, newly on free tier but throttled
// to 10 RPM / 100 RPD due to high demand; context capped at 8192 on
// free tier).
func baselineMigrateModelsV5(tx *sql.Tx) error {
	if err := exec(tx, "UPDATE models SET enabled = 0 WHERE platform = 'google' AND model_id = 'gemini-2.5-pro'"); err != nil {
		return err
	}
	return baselineBInsertModels(tx, []baselineBModel{
		{"cerebras", "zai-glm-4.7", "GLM-4.7 (Cerebras)", 7, 1, "Frontier", 10, 100, nil, nil, "~3M", 8192},
	})
}

// baselineMigrateModelsV6: live-probed against real free-tier keys on
// 2026-04-25. Corrects stale Google free-tier RPD numbers (both flash
// models share a 20 RPD per-model-per-project free pool now), removes
// the confirmed-dead arcee-ai/trinity-large-preview:free route, and
// adds probe-verified Cloudflare, Google preview and OpenRouter :free
// models.
func baselineMigrateModelsV6(tx *sql.Tx) error {
	// 1) Remove confirmed-dead OR route
	if err := baselineBRemoveModels(tx, [][2]string{
		{"openrouter", "arcee-ai/trinity-large-preview:free"},
	}); err != nil {
		return err
	}

	// 2) Correct stale Google free-tier RPD numbers
	if err := exec(tx, `
    UPDATE models SET rpd_limit = 20, monthly_token_budget = '~3M'
     WHERE platform = 'google' AND model_id = 'gemini-2.5-flash'
  `); err != nil {
		return err
	}
	if err := exec(tx, `
    UPDATE models SET rpd_limit = 20, monthly_token_budget = '~3M'
     WHERE platform = 'google' AND model_id = 'gemini-2.5-flash-lite'
  `); err != nil {
		return err
	}

	// 3) Add live-probed models
	additions := []baselineBModel{
		// Cloudflare Workers AI — 10K Neurons/day shared free pool. Reasoning
		// traces burn output tokens fast, so per-call effective budget is small.
		{"cloudflare", "@cf/moonshotai/kimi-k2.5", "Kimi K2.5 (CF)", 3, 11, "Frontier", nil, nil, nil, nil, "~10-20M", 262144},
		{"cloudflare", "@cf/qwen/qwen3-30b-a3b-fp8", "Qwen3 30B-A3B fp8 (CF)", 7, 11, "Large", nil, nil, nil, nil, "~18-45M", 131072},
		{"cloudflare", "@cf/deepseek-ai/deepseek-r1-distill-qwen-32b", "DeepSeek R1 Distill Qwen 32B (CF)", 9, 11, "Large", nil, nil, nil, nil, "~3-5M", 131072},

		// Google preview tier — shares the 20 RPD per-model free pool. Pro
		// confirmed free-tier-eligible by the free_tier_requests quota metric
		// in 429 errors.
		{"google", "gemini-3.1-flash-lite-preview", "Gemini 3.1 Flash-Lite Preview", 18, 3, "Medium", 15, 20, 250000, nil, "~3M", 1048576},
		{"google", "gemini-3-flash-preview", "Gemini 3 Flash Preview", 11, 5, "Large", 10, 20, 250000, nil, "~3M", 1048576},
		{"google", "gemini-3.1-pro-preview", "Gemini 3.1 Pro Preview", 1, 8, "Frontier", 5, 20, 250000, nil, "~3M", 1048576},

		// OpenRouter :free pool — 20 RPM / 50 RPD (1000 once $10 credits bought).
		{"openrouter", "google/gemma-4-31b-it:free", "Gemma 4 31B (free)", 19, 9, "Medium", 20, 200, nil, nil, "~6M", 262144},
		{"openrouter", "liquid/lfm-2.5-1.2b-instruct:free", "Liquid LFM 2.5 1.2B (free)", 30, 10, "Small", 20, 200, nil, nil, "~6M", 32768},
	}
	return baselineBInsertModels(tx, additions)
}

// baselineMigrateModelsV7 (April 2026): live-probed delta against
// OpenRouter's free pool + Z.ai. Removes inclusionai/ling-2.6-flash:free
// (transitioned to paid, 404 on chat), adds 8 new :free routes and
// zhipu/glm-4.7-flash. HF and NVIDIA left as-is.
func baselineMigrateModelsV7(tx *sql.Tx) error {
	if err := baselineBRemoveModels(tx, [][2]string{
		{"openrouter", "inclusionai/ling-2.6-flash:free"},
	}); err != nil {
		return err
	}

	// OpenRouter :free quotas: 20 RPM / 50 RPD without credits, 1000 RPD
	// with $10 lifetime topup. Catalog convention is rpd=200 (matches
	// existing rows).
	additions := []baselineBModel{
		{"openrouter", "inclusionai/ling-2.6-1t:free", "Ling 2.6 1T (free)", 4, 9, "Frontier", 20, 200, nil, nil, "~6M", 262144},
		{"openrouter", "tencent/hy3-preview:free", "Tencent HY3 Preview (free)", 7, 9, "Frontier", 20, 200, nil, nil, "~6M", 262144},
		{"openrouter", "poolside/laguna-m.1:free", "Poolside Laguna M.1 (free)", 13, 9, "Large", 20, 200, nil, nil, "~6M", 131072},
		{"openrouter", "google/gemma-4-26b-a4b-it:free", "Gemma 4 26B-A4B (free)", 22, 9, "Medium", 20, 200, nil, nil, "~6M", 262144},
		{"openrouter", "nvidia/nemotron-3-nano-omni-30b-a3b-reasoning:free", "Nemotron 3 Nano 30B Reasoning (free)", 23, 9, "Medium", 20, 200, nil, nil, "~6M", 262144},
		{"openrouter", "poolside/laguna-xs.2:free", "Poolside Laguna XS.2 (free)", 26, 10, "Medium", 20, 200, nil, nil, "~6M", 131072},
		{"openrouter", "nvidia/nemotron-nano-9b-v2:free", "Nemotron Nano 9B v2 (free)", 28, 10, "Medium", 20, 200, nil, nil, "~6M", 128000},
		{"openrouter", "liquid/lfm-2.5-1.2b-thinking:free", "Liquid LFM 2.5 1.2B Thinking (free)", 30, 10, "Small", 20, 200, nil, nil, "~6M", 32768},
		// Zhipu (Z.ai) — free pool. glm-4.7-flash quotas unpublished; mirror
		// glm-4.5-flash row shape.
		{"zhipu", "glm-4.7-flash", "GLM-4.7 Flash", 18, 4, "Large", nil, nil, nil, 1000000, "~30M", 131072},
	}
	return baselineBInsertModels(tx, additions)
}

// baselineMigrateModelsV8 (May 2026): 3-day delta. SambaNova's
// /v1/models added two free-tier models; Cloudflare's @cf catalog added
// two new text models. All four probe-verified 200 with the user's keys.
func baselineMigrateModelsV8(tx *sql.Tx) error {
	additions := []baselineBModel{
		// SambaNova free pool: 20 RPM / 20 RPD / 200K TPD shared across all free models.
		{"sambanova", "DeepSeek-V3.1-cb", "DeepSeek V3.1 (CB)", 5, 9, "Frontier", 20, 20, nil, 200000, "~3M", 131072},
		{"sambanova", "gemma-3-12b-it", "Gemma 3 12B (SambaNova)", 22, 9, "Medium", 20, 20, nil, 200000, "~3M", 131072},
		// Cloudflare @cf — 10K Neurons/day shared pool.
		{"cloudflare", "@cf/moonshotai/kimi-k2.6", "Kimi K2.6 (CF)", 2, 11, "Frontier", nil, nil, nil, nil, "~10-20M", 262144},
		{"cloudflare", "@cf/ibm-granite/granite-4.0-h-micro", "Granite 4.0 H Micro (CF)", 29, 11, "Small", nil, nil, nil, nil, "~5-10M", 131072},
	}
	return baselineBInsertModels(tx, additions)
}

// baselineMigrateModelsV9 (May 2026): disable cerebras/zai-glm-4.7. The
// model still appears in Cerebras's /v1/models listing but the
// chat-completions endpoint returns 404 for free-tier keys. Row kept
// (not deleted) so it can be re-enabled later without losing
// fallback_config history.
func baselineMigrateModelsV9(tx *sql.Tx) error {
	return exec(tx, "UPDATE models SET enabled = 0 WHERE platform = 'cerebras' AND model_id = 'zai-glm-4.7'")
}

// baselineMigrateModelsV10 (May 2026): Ollama Cloud — first new
// platform since Z.ai/Zhipu in V7. Free plan: GPU-time-based quota (not
// per-token), 1 concurrent model, 5h session caps, no card required.
// Curated to ~10 representative free models; probe-verified May 2 2026.
// monthly_token_budget reflects rough Free-tier "session" capacity
// rather than a hard token cap.
func baselineMigrateModelsV10(tx *sql.Tx) error {
	// Budget strings are estimates: Ollama publishes no token cap (quota is
	// GPU-time + 7-day rolling). Frontier ~5-10M, Large ~10-20M, Medium
	// ~20-30M reflect that heavier models burn quota faster. Numeric limits
	// stay null — real provider throttling is the source of truth, not these
	// display strings.
	additions := []baselineBModel{
		{"ollama", "qwen3-coder:480b", "Qwen3-Coder 480B (Ollama)", 2, 9, "Frontier", nil, nil, nil, nil, "~5-10M", 262144},
		{"ollama", "mistral-large-3:675b", "Mistral Large 3 675B (Ollama)", 3, 9, "Frontier", nil, nil, nil, nil, "~5-10M", 131072},
		{"ollama", "deepseek-v3.2", "DeepSeek V3.2 (Ollama)", 4, 9, "Frontier", nil, nil, nil, nil, "~5-10M", 131072},
		{"ollama", "cogito-2.1:671b", "Cogito 2.1 671B (Ollama)", 4, 9, "Frontier", nil, nil, nil, nil, "~5-10M", 131072},
		{"ollama", "kimi-k2-thinking", "Kimi K2 Thinking (Ollama)", 5, 9, "Frontier", nil, nil, nil, nil, "~5-10M", 131072},
		{"ollama", "glm-4.7", "GLM-4.7 (Ollama)", 6, 9, "Frontier", nil, nil, nil, nil, "~5-10M", 131072},
		{"ollama", "gpt-oss:120b", "GPT-OSS 120B (Ollama)", 6, 9, "Large", nil, nil, nil, nil, "~10-20M", 131072},
		{"ollama", "devstral-2:123b", "Devstral 2 123B (Ollama)", 8, 10, "Large", nil, nil, nil, nil, "~10-20M", 131072},
		{"ollama", "gpt-oss:20b", "GPT-OSS 20B (Ollama)", 18, 10, "Medium", nil, nil, nil, nil, "~20-30M", 131072},
		{"ollama", "gemma4:31b", "Gemma 4 31B (Ollama)", 22, 10, "Medium", nil, nil, nil, nil, "~20-30M", 131072},
	}
	return baselineBInsertModels(tx, additions)
}

// baselineMigrateModelsV11 (May 2026):
//  1. Fix long-standing bug: Cerebras `qwen3-235b` was inserted with the
//     wrong model_id in the original seed (real id is
//     `qwen-3-235b-a22b-instruct-2507`). Subsequent rank/limit updates that
//     target the correct id have been silent no-ops since V0 on fresh deploys.
//  2. Re-enable NVIDIA NIM — `meta/llama-3.1-70b-instruct` was disabled in V2
//     when NIM moved to credits. Per May 2026 audit it's free again (~1,000
//     starter credits never expire, 40 RPM/model).
//  3. Add three new aggregator/anon-friendly platforms confirmed live May 2026:
//     Kilo Gateway, Pollinations, LLM7.io — all three accept anonymous
//     requests on at least one model.
//     - The user still needs a placeholder key entry (any non-empty string
//     works) because the router filters on `keys.length === 0` to decide
//     whether a platform is routable.
//     Chutes was evaluated and dropped: probe with a free-tier key returned
//     402 on every model — "Quota exceeded and account balance is $0.0,
//     please pay with fiat or send tao". The "free" tier requires a paid
//     balance, which conflicts with the no-card criterion.
func baselineMigrateModelsV11(tx *sql.Tx) error {
	// 1) Rename cerebras qwen3-235b → qwen-3-235b-a22b-instruct-2507 if the
	//    old id still exists on this DB. Safe to re-run because of the WHERE.
	if err := baselineRenameModel(tx, "cerebras", "qwen3-235b", "qwen-3-235b-a22b-instruct-2507", func(tx *sql.Tx) error {
		return exec(tx, `
    UPDATE models SET model_id = 'qwen-3-235b-a22b-instruct-2507'
     WHERE platform = 'cerebras' AND model_id = 'qwen3-235b'
  `)
	}); err != nil {
		return err
	}

	// 2) Re-enable NVIDIA NIM (still has 1,000+ starter credits free-tier).
	if err := exec(tx, `
    UPDATE models SET enabled = 1, monthly_token_budget = '~3M (1k credits)'
     WHERE platform = 'nvidia' AND model_id = 'meta/llama-3.1-70b-instruct'
  `); err != nil {
		return err
	}

	// 3) Add catalog rows for the four new platforms. Numeric limits are
	//    conservative — provider docs publish best-effort bounds that fluctuate.
	additions := []baselineBModel{
		// NVIDIA NIM — live-probed May 2026 with a free-tier key. All 8 returned
		// 200 + content. Limits are per-model: 40 RPM, shared 1k starter credits
		// (never-expire) used for the rough budget estimate. The existing
		// meta/llama-3.1-70b-instruct row stays (re-enabled above).
		{"nvidia", "meta/llama-3.3-70b-instruct", "Llama 3.3 70B (NV)", 17, 6, "Large", 40, nil, nil, nil, "~3M (credits)", 131072},
		{"nvidia", "meta/llama-4-maverick-17b-128e-instruct", "Llama 4 Maverick (NV)", 11, 6, "Large", 40, nil, nil, nil, "~3M (credits)", 131072},
		{"nvidia", "deepseek-ai/deepseek-v4-pro", "DeepSeek V4 Pro (NV)", 3, 9, "Frontier", 40, nil, nil, nil, "~2M (credits)", 131072},
		{"nvidia", "mistralai/mistral-large-3-675b-instruct-2512", "Mistral Large 3 675B (NV)", 3, 9, "Frontier", 40, nil, nil, nil, "~2M (credits)", 131072},
		{"nvidia", "minimaxai/minimax-m2.7", "MiniMax M2.7 (NV)", 3, 9, "Frontier", 40, nil, nil, nil, "~2M (credits)", 196608},
		{"nvidia", "nvidia/nemotron-3-super-120b-a12b", "Nemotron 3 Super 120B (NV)", 22, 9, "Frontier", 40, nil, nil, nil, "~2M (credits)", 262144},
		{"nvidia", "nvidia/nemotron-3-nano-30b-a3b", "Nemotron 3 Nano 30B (NV)", 22, 9, "Medium", 40, nil, nil, nil, "~3M (credits)", 262144},
		{"nvidia", "google/gemma-4-31b-it", "Gemma 4 31B (NV)", 19, 9, "Medium", 40, nil, nil, nil, "~3M (credits)", 262144},
		{"nvidia", "moonshotai/kimi-k2.6", "Kimi K2.6 (NV)", 3, 9, "Frontier", 40, nil, nil, nil, "~2M (credits)", 131072},

		// Cerebras — live-probed May 2026 with a free-tier key. Both 200 + content.
		// gpt-oss-120b was removed in V2 ("requires special access, 404 on our
		// key") but is reachable on the current free tier — re-add. llama3.1-8b
		// is the fast small-model alternative (no hyphen, distinct from Groq's
		// llama-3.1-8b-instant id). Free-pool limits match qwen-3-235b row.
		{"cerebras", "gpt-oss-120b", "GPT-OSS 120B (Cerebras)", 6, 1, "Large", 30, 1000, 60000, 1000000, "~30M", 131072},
		{"cerebras", "llama3.1-8b", "Llama 3.1 8B (Cerebras)", 28, 1, "Small", 30, 1000, 60000, 1000000, "~30M", 131072},

		// Groq compound — agent system that internally routes through gpt-oss
		// models and exposes the trace in usage metadata. Standard chat-completions
		// shape works (200 + content). Same free-tier limits as other Groq rows.
		{"groq", "groq/compound", "Compound (Groq)", 6, 2, "Large", 30, 1000, 8000, 200000, "~6M", 131072},
		{"groq", "groq/compound-mini", "Compound Mini (Groq)", 18, 2, "Medium", 30, 1000, 8000, 200000, "~6M", 131072},

		// Kilo Gateway — 200 req/hr per IP anon. Most named :free routes have
		// transitioned to paid ("free period ended"); probe-confirmed live:
		{"kilo", "nvidia/nemotron-3-super-120b-a12b:free", "Nemotron 3 Super 120B (Kilo)", 22, 9, "Frontier", nil, nil, nil, nil, "~2-3M (200/hr)", 262144},

		// Pollinations — anonymous /openai endpoint. Public model list returns
		// just one anonymous-tier entry. Tool calls supported per their metadata.
		{"pollinations", "openai-fast", "GPT-OSS 20B (Pollinations)", 18, 10, "Medium", nil, nil, nil, nil, "~? (anon)", 131072},

		// LLM7.io — 100 req/hr free (anonymous works). Probe-confirmed list:
		{"llm7", "gpt-oss-20b", "GPT-OSS 20B (LLM7)", 18, 10, "Medium", 100, nil, nil, nil, "~2-3M (100/hr)", 131072},
		{"llm7", "meta-llama/Meta-Llama-3.1-8B-Instruct-Turbo", "Llama 3.1 8B Turbo (LLM7)", 28, 10, "Small", 100, nil, nil, nil, "~2-3M (100/hr)", 131072},
		{"llm7", "codestral-latest", "Codestral (LLM7)", 16, 8, "Medium", 100, nil, nil, nil, "~2-3M (100/hr)", 32000},
		{"llm7", "ministral-8b-2512", "Ministral 8B (LLM7)", 28, 10, "Small", 100, nil, nil, nil, "~2-3M (100/hr)", 131072},
		{"llm7", "GLM-4.6V-Flash", "GLM-4.6V Flash (LLM7)", 15, 9, "Large", 100, nil, nil, nil, "~2-3M (100/hr)", 131072},
	}
	return baselineBInsertModels(tx, additions)
}
