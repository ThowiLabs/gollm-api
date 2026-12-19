package freellmdb

import "database/sql"

// baseline_c.go ports lines 1183-1743 of the original
// 20260101_000000_legacy_baseline.ts: migrateModelsV12 through
// migrateModelsV20KiloFree. (The assignment's function list was shifted
// by one version against its line range: line 1183 is V12, V20KiloFree
// starts at 1707, and V21PruneDead starts at 1744. The names here match
// the originals and baseline.go's step list.)

const baselineCInsertModelSQL = `
    INSERT OR IGNORE INTO models (platform, model_id, display_name, intelligence_rank, speed_rank, size_label, rpm_limit, rpd_limit, tpm_limit, tpd_limit, monthly_token_budget, context_window)
    VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
  `

const baselineCDeleteModelSQL = `DELETE FROM models WHERE platform = ? AND model_id = ?`

const baselineCDeleteFallbackSQL = `
    DELETE FROM fallback_config WHERE model_db_id IN (
      SELECT id FROM models WHERE platform = ? AND model_id = ?
    )
  `

// baselineCRemoveModels deletes the fallback_config rows first, then the
// models rows, for each (platform, model_id) pair.
func baselineCRemoveModels(tx *sql.Tx, removals [][2]string) error {
	for _, r := range removals {
		if err := exec(tx, baselineCDeleteFallbackSQL, r[0], r[1]); err != nil {
			return err
		}
		if err := exec(tx, baselineCDeleteModelSQL, r[0], r[1]); err != nil {
			return err
		}
	}
	return nil
}

// baselineCInsertModels inserts each addition row (12 columns, nil for
// SQL NULL) with INSERT OR IGNORE, exactly as the originals do.
func baselineCInsertModels(tx *sql.Tx, additions [][]any) error {
	for _, a := range additions {
		if err := exec(tx, baselineCInsertModelSQL, a...); err != nil {
			return err
		}
	}
	return nil
}

// baselineCBackfillFallback appends any models not yet in the fallback
// chain, lowest priority, ordered by intelligence_rank. It replicates
// both the inline blocks in V12/V13/V18 and the original's shared
// backfillFallback helper (line 2276, used by V19/V20), which are
// identical.
func baselineCBackfillFallback(tx *sql.Tx) error {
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

// V12 (May 2026): live-probed delta against OpenRouter's free pool.
//
// Removals (both confirmed 404 "no longer available as a free model" — moved
// to paid SKUs at the same id without the :free suffix):
//   - inclusionai/ling-2.6-1t:free
//   - tencent/hy3-preview:free
//
// Additions (probe-verified 200 + tool_calls with tool_choice=auto on the
// user's OR key; tool_choice=required is rejected by all three providers,
// but the router's tool requests use the OpenAI default of auto):
//   - arcee-ai/trinity-large-thinking:free  — Arcee's Trinity *Thinking*
//     successor to the trinity-large-preview:free row pulled in V6 (404 then).
//   - baidu/cobuddy:free                    — Baidu Qianfan coding/agent
//     model with native tool use + reasoning.
//   - openrouter/owl-alpha                  — OR-house agentic foundation
//     model. Zero-priced but no :free suffix, so it sits on a different rate
//     pool than the shared :free 20 RPM / 200 RPD bucket. 1M ctx.
//   - nousresearch/hermes-3-llama-3.1-405b:free — 405B route ranked in V3
//     but never inserted. Currently 429 on probe (upstream throttle), not
//     gone. No tools support listed; router falls past it on tool requests.
//
// Dropped from the add list:
//   - deepseek/deepseek-v4-flash:free — listed at $0 in /v1/models but the
//     Crucible provider returns 402 "Out of credits" — not actually free.
//
// Context-window corrections — OR raised these to match upstream provider
// caps; our seeded values were stale:
//   - nvidia/nemotron-3-super-120b-a12b:free  262144 → 1000000
//   - qwen/qwen3-coder:free                   262144 → 1048576
func baselineMigrateModelsV12(tx *sql.Tx) error {
	removals := [][2]string{
		{"openrouter", "inclusionai/ling-2.6-1t:free"},
		{"openrouter", "tencent/hy3-preview:free"},
	}
	if err := baselineCRemoveModels(tx, removals); err != nil {
		return err
	}

	// Context-window upgrades for existing rows.
	if err := exec(tx, `
    UPDATE models SET context_window = 1000000
     WHERE platform = 'openrouter' AND model_id = 'nvidia/nemotron-3-super-120b-a12b:free'
  `); err != nil {
		return err
	}
	if err := exec(tx, `
    UPDATE models SET context_window = 1048576
     WHERE platform = 'openrouter' AND model_id = 'qwen/qwen3-coder:free'
  `); err != nil {
		return err
	}

	// :free pool quotas as elsewhere in catalog: 20 RPM / 200 RPD / ~6M tokens.
	// openrouter/owl-alpha sits on the non-:free zero-priced pool — quotas
	// unpublished; mirror :free numbers conservatively so it cools down on 429.
	additions := [][]any{
		{"openrouter", "arcee-ai/trinity-large-thinking:free", "Trinity Large Thinking (free)", 5, 9, "Frontier", 20, 200, nil, nil, "~6M", 262144},
		{"openrouter", "baidu/cobuddy:free", "CoBuddy (free)", 6, 9, "Large", 20, 200, nil, nil, "~6M", 131072},
		{"openrouter", "openrouter/owl-alpha", "Owl Alpha (OR-house)", 5, 9, "Frontier", 20, 200, nil, nil, "~6M", 1048576},
		{"openrouter", "nousresearch/hermes-3-llama-3.1-405b:free", "Hermes 3 405B (free)", 17, 9, "Large", 20, 200, nil, nil, "~6M", 131072},
	}
	if err := baselineCInsertModels(tx, additions); err != nil {
		return err
	}
	return baselineCBackfillFallback(tx)
}

// V13 (May 2026): cross-provider catalog refresh — live-probed against the
// user's keys for Cerebras, Groq, SambaNova, Cloudflare, Google, NVIDIA,
// Mistral, Cohere, Ollama, HuggingFace, Z.ai, Chutes. Z.ai/Chutes confirmed
// no-change (non-flash Z.ai SKUs require recharge; Chutes still gated on
// $0 balance).
//
// DISABLES (row kept for re-enable history; pattern follows V5/V9):
//   - google/gemini-3.1-pro-preview — 429 with quotaMetric `free_tier_requests`
//     limit=0; moved off free tier. (V6 inferred Pro was free; lapsed since.)
//   - ollama/kimi-k2-thinking, ollama/mistral-large-3:675b, ollama/deepseek-v3.2
//     — all return 403 "this model requires a subscription" on the Free plan
//     now. (V10 catalogued them as Free; Ollama paywalled them since.)
//
// HARD REMOVALS (model is gone, not paywalled):
//   - sambanova/DeepSeek-V3.1-cb — absent from live /v1/models; V8 was over-eager.
//   - cloudflare/@cf/moonshotai/kimi-k2.5 — CF changelog: aliases to k2.6 on
//     2026-05-30. Two rows for one backend wastes a fallback slot.
//
// UPDATES (numbers verified from live response headers or /v1/models):
//   - cerebras: all 3 enabled rows → 5 RPM / 30K TPM / 2400 RPD / 1M TPD
//     (V4's 30/14400/60K/1M was stale; current free pool is 5 RPM shared).
//   - groq/llama-3.3-70b-versatile: TPD 500K → 100K (docs).
//   - groq/llama-4-scout: TPM 6K → 30K (live header).
//   - groq/compound + groq/compound-mini: RPD 1000→250, TPM 8K→70K, TPD→null
//     (compound systems run on a separate budget per docs + live header).
//   - sambanova/DeepSeek-V3.2: ctx 131K → 32K (/v1/models reports 32768).
//   - cloudflare/@cf/meta/llama-3.3-70b-instruct-fp8-fast: ctx 131K → 24K
//     (CF model page: fp8-fast variant capped at 24K).
//   - mistral context windows (all stale vs /v1/models):
//     codestral-latest        32K → 256K
//     devstral-latest        131K → 262K
//     magistral-medium       40K → 131K
//     mistral-large-latest  131K → 262K
//
// ADDITIONS (all chat-probed; tools verified with tool_choice=auto):
//   - groq: openai/gpt-oss-safeguard-20b (tool-tuned 20B; same pool as gpt-oss-20b)
//   - cloudflare: @cf/nvidia/nemotron-3-120b-a12b, @cf/google/gemma-4-26b-a4b-it
//     (both 256K ctx, function_calling=true; 429'd on probe due to daily
//     neuron exhaustion, not model-level — same Free pool as other CF rows)
//   - google: gemini-3.5-flash (2026-05 release; 1M ctx; tool calls verified)
//   - nvidia: deepseek-ai/deepseek-v4-flash, z-ai/glm-5.1 (~2min cold start),
//     qwen/qwen3-coder-480b-a35b-instruct (full id — discovered via /v1/models)
//   - mistral: mistral-small-latest (Small 4), ministral-8b-latest (edge 8B)
//   - cohere: command-a-reasoning-08-2025, command-r-08-2024. README ToS
//     table marks Cohere "❌ Avoid for personal use" — these rows expand
//     fallback coverage but inherit the same caveat.
//   - ollama: qwen3-coder-next (~80B-A3B coder)
//
// NEW PLATFORM (huggingface):
//   - V4 removed HF for "tool-call format issues" on the legacy serverless
//     endpoint that emitted tool calls as text. The new router.huggingface.co
//     meta-router uses each backend's native protocol and normalizes the
//     response — chat-probed clean tool_calls on DeepSeek-V4-Flash, Kimi-K2.6,
//     Qwen3-Coder-Next, GLM-4.7, Qwen3-235B. Recurring $0.10/mo router credit
//     on the free tier (no card, no expiry). Budget ~1-3M tokens/mo depending
//     on backend. Seeded with 3 frontier rows.
//   - Provider registration lives in server/src/providers/index.ts.
//
// NO-CHANGE PROVIDERS (probed, nothing to update):
//   - openrouter (V12 just shipped)
//   - z.ai/zhipu — non-flash SKUs all 1113 "insufficient balance"; flash-only
//     pool is correctly catalogued.
//   - chutes — every probe 402 on $0 balance; V11 drop decision stands.
//
// DEFERRED:
//   - cerebras/qwen-3-235b-a22b-instruct-2507 + llama3.1-8b: docs flag
//     hard-deprecation 2026-05-27 (4d from migration), but both still 200
//     today. Disable in V14 on/after that date.
//   - sambanova: every chat probe returned 402 PAYMENT_METHOD_REQUIRED on the
//     user's account. /v1/models still lists rows so REMOVE/UPDATE above is
//     valid, but the SambaNova free tier may have lapsed account-wide.
//     Investigate before adding new SambaNova rows.
//   - github: gpt-5 family + xai/grok-3 both 400 "unavailable_model" on free
//     tier — keep gpt-4o (V2 verdict still holds).
func baselineMigrateModelsV13(tx *sql.Tx) error {
	// 1) Disables (row kept; can be re-enabled without losing fallback history).
	disables := [][2]string{
		{"google", "gemini-3.1-pro-preview"},
		{"ollama", "kimi-k2-thinking"},
		{"ollama", "mistral-large-3:675b"},
		{"ollama", "deepseek-v3.2"},
	}
	for _, d := range disables {
		if err := exec(tx, `UPDATE models SET enabled = 0 WHERE platform = ? AND model_id = ?`, d[0], d[1]); err != nil {
			return err
		}
	}

	// 2) Hard removals.
	removals := [][2]string{
		{"sambanova", "DeepSeek-V3.1-cb"},
		{"cloudflare", "@cf/moonshotai/kimi-k2.5"},
	}
	if err := baselineCRemoveModels(tx, removals); err != nil {
		return err
	}

	// 3) Cerebras free-pool limit correction (3 enabled rows; zai-glm-4.7 stays
	//    on its V5-set per-model 10/100 cap since it's gated separately).
	if err := exec(tx, `
    UPDATE models
       SET rpm_limit = 5, rpd_limit = 2400, tpm_limit = 30000, tpd_limit = 1000000
     WHERE platform = 'cerebras'
       AND model_id IN ('qwen-3-235b-a22b-instruct-2507', 'gpt-oss-120b', 'llama3.1-8b')
  `); err != nil {
		return err
	}

	// 4) Groq limit corrections.
	if err := exec(tx, `UPDATE models SET tpd_limit = 100000 WHERE platform = 'groq' AND model_id = 'llama-3.3-70b-versatile'`); err != nil {
		return err
	}
	if err := exec(tx, `UPDATE models SET tpm_limit = 30000 WHERE platform = 'groq' AND model_id = 'meta-llama/llama-4-scout-17b-16e-instruct'`); err != nil {
		return err
	}
	if err := exec(tx, `
    UPDATE models SET rpd_limit = 250, tpm_limit = 70000, tpd_limit = NULL
     WHERE platform = 'groq' AND model_id IN ('groq/compound', 'groq/compound-mini')
  `); err != nil {
		return err
	}

	// 5) Single-row context-window corrections.
	if err := exec(tx, `UPDATE models SET context_window = 32768 WHERE platform = 'sambanova' AND model_id = 'DeepSeek-V3.2'`); err != nil {
		return err
	}
	if err := exec(tx, `UPDATE models SET context_window = 24000 WHERE platform = 'cloudflare' AND model_id = '@cf/meta/llama-3.3-70b-instruct-fp8-fast'`); err != nil {
		return err
	}

	// 6) Mistral context-window corrections.
	if err := exec(tx, `UPDATE models SET context_window = 256000 WHERE platform = 'mistral' AND model_id = 'codestral-latest'`); err != nil {
		return err
	}
	if err := exec(tx, `UPDATE models SET context_window = 262144 WHERE platform = 'mistral' AND model_id = 'devstral-latest'`); err != nil {
		return err
	}
	if err := exec(tx, `UPDATE models SET context_window = 131072 WHERE platform = 'mistral' AND model_id = 'magistral-medium-latest'`); err != nil {
		return err
	}
	if err := exec(tx, `UPDATE models SET context_window = 262144 WHERE platform = 'mistral' AND model_id = 'mistral-large-latest'`); err != nil {
		return err
	}

	// 7) Additions across providers (chat-probed; tools verified where claimed).
	additions := [][]any{
		// Groq — shared 30 RPM / 1K RPD / 8K TPM / 200K TPD per-model pool.
		{"groq", "openai/gpt-oss-safeguard-20b", "GPT-OSS Safeguard 20B (Groq)", 18, 2, "Medium", 30, 1000, 8000, 200000, "~6M", 131072},

		// Cloudflare — 10K Neurons/day shared free pool.
		{"cloudflare", "@cf/nvidia/nemotron-3-120b-a12b", "Nemotron 3 120B (CF)", 9, 11, "Frontier", nil, nil, nil, nil, "~5-10M", 262144},
		{"cloudflare", "@cf/google/gemma-4-26b-a4b-it", "Gemma 4 26B-A4B it (CF)", 22, 11, "Medium", nil, nil, nil, nil, "~10-20M", 262144},

		// Google — same 20 RPD per-model free pool. 3.5 Flash is the current Flash flagship.
		{"google", "gemini-3.5-flash", "Gemini 3.5 Flash", 3, 5, "Large", 10, 20, 250000, nil, "~3M", 1048576},

		// NVIDIA NIM — credits-based; per-model 40 RPM.
		{"nvidia", "deepseek-ai/deepseek-v4-flash", "DeepSeek V4 Flash (NV)", 4, 9, "Frontier", 40, nil, nil, nil, "~3M (credits)", 131072},
		{"nvidia", "z-ai/glm-5.1", "GLM-5.1 (NV, slow cold-start)", 5, 9, "Frontier", 40, nil, nil, nil, "~3M (credits)", 200000},
		{"nvidia", "qwen/qwen3-coder-480b-a35b-instruct", "Qwen3-Coder 480B (NV)", 2, 9, "Frontier", 40, nil, nil, nil, "~3M (credits)", 262144},

		// Mistral — Experiment plan 2 RPM / 500K TPM / shared ~1B/mo.
		{"mistral", "mistral-small-latest", "Mistral Small 4", 14, 8, "Medium", 2, nil, 500000, nil, "~50-100M", 262144},
		{"mistral", "ministral-8b-latest", "Ministral 3 8B", 28, 8, "Small", 2, nil, 500000, nil, "~50-100M", 262144},

		// Cohere — trial 20 RPM / 1000 RPM total. ToS table marks ❌ Avoid for personal use.
		{"cohere", "command-a-reasoning-08-2025", "Command A Reasoning (08-2025)", 13, 11, "Large", 20, 33, nil, nil, "~1-2M", 256000},
		{"cohere", "command-r-08-2024", "Command R (08-2024)", 25, 11, "Medium", 20, 33, nil, nil, "~1-2M", 131072},

		// Ollama Cloud — GPU-time quota.
		{"ollama", "qwen3-coder-next", "Qwen3-Coder Next (Ollama)", 3, 9, "Large", nil, nil, nil, nil, "~10-20M", 262144},

		// HuggingFace router (new platform) — recurring $0.10/mo credit, no card.
		{"huggingface", "deepseek-ai/DeepSeek-V4-Flash", "DeepSeek V4 Flash (HF)", 4, 9, "Frontier", nil, nil, nil, nil, "~1-3M", 131072},
		{"huggingface", "moonshotai/Kimi-K2.6", "Kimi K2.6 (HF)", 3, 9, "Frontier", nil, nil, nil, nil, "~1-3M", 262144},
		{"huggingface", "Qwen/Qwen3-Coder-Next", "Qwen3-Coder Next (HF)", 3, 9, "Large", nil, nil, nil, nil, "~1-3M", 262144},
	}
	if err := baselineCInsertModels(tx, additions); err != nil {
		return err
	}
	return baselineCBackfillFallback(tx)
}

// V14 (May 2026): Cerebras hard-deprecation 2026-05-27.
//
// Per inference-docs.cerebras.ai/models/overview, both
// `qwen-3-235b-a22b-instruct-2507` and `llama3.1-8b` hit a hard deprecation
// on 2026-05-27 with no announced free-tier replacement at the same
// parameter class. Disable both ahead of the cutover so the router stops
// sending traffic to them. Row kept (not deleted) so it can be re-enabled
// if Cerebras restores or renames either model — same pattern as V9's
// disable of `zai-glm-4.7`.
//
// Cerebras `gpt-oss-120b` is NOT in the deprecation list and stays enabled
// as the sole free-tier Cerebras route.
func baselineMigrateModelsV14(tx *sql.Tx) error {
	return exec(tx, `
    UPDATE models SET enabled = 0
     WHERE platform = 'cerebras'
       AND model_id IN ('qwen-3-235b-a22b-instruct-2507', 'llama3.1-8b')
  `)
}

// V15 (May 2026): purge SiliconFlow.
//
// SiliconFlow was briefly added (#131) on the belief Qwen/Qwen3-8B was a $0
// "free model". Re-verification showed it is PAID ($0.06/M in+out): the
// account balance dropped 0.9999 -> 0.9998 across ~2.7K tokens, and the
// official pricing page lists it at $0.06/M. The earlier "zero-cost" read was
// a 4-decimal rounding artifact on a tiny call. SiliconFlow's .com endpoint is
// a one-time $1 trial credit, not a recurring free tier — same disqualifier
// as Chutes — so the provider was reverted. This removes any orphaned row from
// a DB that already ran the original V15. No-op on DBs that never had it.
func baselineMigrateModelsV15(tx *sql.Tx) error {
	if err := exec(tx, `
    DELETE FROM fallback_config WHERE model_db_id IN (
      SELECT id FROM models WHERE platform = 'siliconflow'
    )
  `); err != nil {
		return err
	}
	return exec(tx, `DELETE FROM models WHERE platform = 'siliconflow'`)
}

// Adds the supports_vision column to existing DBs and (re)applies the vision
// flags by rule. Rule-based rather than a hardcoded id list because the catalog
// churns through migrations (model ids get renamed/replaced) — rules survive
// that. Two constraints decide a model can accept images:
//  1. The model is genuinely multimodal (every Gemini is; Llama 4 Scout/
//     Maverick are; GitHub's GPT-4o/4.1/5 are).
//  2. Its provider adapter forwards image content. OpenAICompat and Google do;
//     Cohere and Cloudflare flatten content to text, so models on those
//     platforms are excluded even when the underlying model can see.
//
// Conservative on purpose: with hard-fail routing a false negative is just a
// clear "no vision model" error, while a false positive routes an image to a
// model that chokes. Idempotent — safe on fresh seeds and upgrades alike.
func baselineMigrateModelsV16Vision(tx *sql.Tx) error {
	if err := addColumnIfMissing(tx, "models", "supports_vision", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	// Reset first so de-flagged models (e.g. an id that moved to Cloudflare)
	// don't keep a stale flag across re-runs.
	if err := exec(tx, "UPDATE models SET supports_vision = 0"); err != nil {
		return err
	}
	// Every Gemini is multimodal (the 'google' platform is all Gemini).
	if err := exec(tx, "UPDATE models SET supports_vision = 1 WHERE platform = 'google'"); err != nil {
		return err
	}
	// Llama 4 (Scout/Maverick) is natively multimodal — but only where the
	// adapter forwards images (exclude the text-flattening providers).
	if err := exec(tx, `
      UPDATE models SET supports_vision = 1
      WHERE LOWER(model_id) LIKE '%llama-4%'
        AND platform NOT IN ('cloudflare', 'cohere')
    `); err != nil {
		return err
	}
	// GitHub's OpenAI vision models.
	if err := exec(tx, `
      UPDATE models SET supports_vision = 1
      WHERE platform = 'github'
        AND (model_id LIKE '%gpt-4o%' OR model_id LIKE '%gpt-4.1%' OR model_id LIKE '%gpt-5%')
    `); err != nil {
		return err
	}
	// V23 vision additions, both live-probed 2026-06-07 (answered a color
	// question about an inline data-URL PNG): Zhipu's free GLM-4.6V Flash and
	// NVIDIA's Nemotron Nano 12B v2 VL (via OpenRouter).
	return exec(tx, `
      UPDATE models SET supports_vision = 1
      WHERE LOWER(model_id) LIKE '%glm-4.6v%'
         OR LOWER(model_id) LIKE '%nemotron-nano-12b-v2-vl%'
    `)
}

// ── V17: intelligence tier audit (2026-06) ──
// `size_label` is the cross-provider capability tier that DOMINATES the router's
// intelligence axis (intelligenceComposite = tier*1000 - intelligence_rank in
// services/router.ts), so it must track real benchmarks rather than the
// release-day guesses several rows were seeded with. This normalizes every model
// family that has a published Artificial Analysis Intelligence Index v4.0 score
// (served/default mode, June 2026) to the correct tier — and as a side effect
// fixes cross-provider inconsistencies where the same model family had landed in
// different tiers per provider (e.g. Llama 4 Scout, Llama 3.3 70B).
//
// Tier bands by AA Index v4.0:  Frontier ≥45 · Large 26–44 · Medium 13–25 · Small ≤12.
//
// Rules are keyed by model_id LIKE patterns so one rule covers a family across
// all providers. Models with NO published AA Index are intentionally left at
// their seeded tier (Cogito 2.1, Owl Alpha, Poolside Laguna, Hermes 3 405B,
// Baidu CoBuddy, Groq Compound, GLM-4.6V Flash, GLM-4.5 Flash, Mistral Small 4,
// Devstral). intelligence_rank (the within-tier tiebreak, low impact) is left
// untouched. Idempotent — every statement is an absolute SET, safe to re-run.
func baselineMigrateModelsV17IntelligenceTiers(tx *sql.Tx) error {
	// Frontier (AA ≥ 45): genuine frontier-class. Promotes Gemini 3.5 Flash (55)
	// and Gemini 3 Flash Preview (46) up from Large.
	if err := exec(tx, `
      UPDATE models SET size_label = 'Frontier' WHERE
           LOWER(model_id) LIKE '%gemini-3.1-pro%'
        OR LOWER(model_id) LIKE '%gemini-3.5-flash%'
        OR LOWER(model_id) LIKE '%gemini-3-flash%'
        OR LOWER(model_id) LIKE '%kimi-k2.6%'
        OR LOWER(model_id) LIKE '%kimi-k2-thinking%'
        OR LOWER(model_id) LIKE '%deepseek-v4-pro%'
        OR LOWER(model_id) LIKE '%deepseek-v4-flash%'
        OR LOWER(model_id) LIKE '%glm-5.1%'
        OR LOWER(model_id) LIKE '%minimax-m2.7%'
    `); err != nil {
		return err
	}

	// Large (AA 26–44). Demotes Gemini 2.5 Pro (35), Nemotron 3 Super/120B (36),
	// GLM-4.7 (42), DeepSeek V3.1/V3.2 (28/32), Trinity (32) down from Frontier;
	// promotes Gemma 4 31B (39) / 26B (31) and Gemini 3.1 Flash-Lite (34) up.
	if err := exec(tx, `
      UPDATE models SET size_label = 'Large' WHERE
           LOWER(model_id) LIKE '%minimax-m2.5%'
        OR LOWER(model_id) LIKE '%qwen3-next%'
        OR LOWER(model_id) LIKE '%qwen3-coder-next%'
        OR LOWER(model_id) LIKE '%gpt-oss-120b%' OR LOWER(model_id) LIKE '%gpt-oss:120b%'
        OR LOWER(model_id) LIKE '%glm-4.7%'
        OR LOWER(model_id) LIKE '%nemotron-3-super%' OR LOWER(model_id) LIKE '%nemotron-3-120b%'
        OR LOWER(model_id) LIKE '%gemini-2.5-pro%'
        OR LOWER(model_id) LIKE '%deepseek-v3.2%'
        OR LOWER(model_id) LIKE '%deepseek-v3.1%'
        OR LOWER(model_id) LIKE '%trinity-large%'
        OR LOWER(model_id) LIKE '%mistral-medium%'
        OR LOWER(model_id) LIKE '%magistral-medium%'
        OR LOWER(model_id) LIKE '%gpt-4.1%'
        OR LOWER(model_id) LIKE '%gemma-4-31b%' OR LOWER(model_id) LIKE '%gemma4:31b%'
        OR LOWER(model_id) LIKE '%gemma-4-26b%'
        OR LOWER(model_id) LIKE '%gemini-3.1-flash-lite%'
    `); err != nil {
		return err
	}

	// Medium (AA 13–25). Demotes Qwen3-Coder 480B (25) and Mistral Large 3 (23)
	// down from Frontier; Llama 4 Maverick (18), GPT-4o (17), Gemini 2.5 Flash
	// (21), GLM-4.5 Air (23), DeepSeek R1 Distill (17), Command A/R+ down from
	// Large; unifies Llama 4 Scout (14) and Llama 3.3 70B (14) across providers.
	if err := exec(tx, `
      UPDATE models SET size_label = 'Medium' WHERE
           (LOWER(model_id) LIKE '%qwen3-coder%' AND LOWER(model_id) NOT LIKE '%qwen3-coder-next%')
        OR LOWER(model_id) LIKE '%qwen-3-235b%' OR LOWER(model_id) LIKE '%qwen3-235b%'
        OR LOWER(model_id) LIKE '%mistral-large%'
        OR LOWER(model_id) LIKE '%gpt-oss-20b%' OR LOWER(model_id) LIKE '%gpt-oss:20b%'
        OR LOWER(model_id) LIKE '%gpt-oss-safeguard-20b%' OR model_id = 'openai-fast'
        OR LOWER(model_id) LIKE '%glm-4.5-air%'
        OR LOWER(model_id) LIKE '%devstral-2%'
        OR LOWER(model_id) LIKE '%deepseek-r1-distill%'
        OR LOWER(model_id) LIKE '%qwen3-30b%'
        OR LOWER(model_id) LIKE '%qwen3-32b%'
        OR LOWER(model_id) LIKE '%llama-4-maverick%'
        OR LOWER(model_id) LIKE '%llama-4-scout%'
        OR LOWER(model_id) LIKE '%llama-3.3-70b%'
        OR LOWER(model_id) LIKE '%llama-3.1-70b%'
        OR (LOWER(model_id) LIKE '%gemini-2.5-flash%' AND LOWER(model_id) NOT LIKE '%flash-lite%')
        OR LOWER(model_id) LIKE '%gemini-2.5-flash-lite%'
        OR LOWER(model_id) LIKE '%gpt-4o%'
        OR LOWER(model_id) LIKE '%command-a-03-2025%'
        OR LOWER(model_id) LIKE '%command-r-plus%'
        OR LOWER(model_id) LIKE '%nemotron-3-nano%'
        OR LOWER(model_id) LIKE '%nemotron-nano-9b%'
    `); err != nil {
		return err
	}

	// Small (AA ≤ 12). Demotes Gemma 3 12B (9), Command R 08-2024 (legacy ~7),
	// and Codestral (8) down from Medium.
	return exec(tx, `
      UPDATE models SET size_label = 'Small' WHERE
           LOWER(model_id) LIKE '%gemma-3-12b%'
        OR LOWER(model_id) LIKE '%command-r-08-2024%'
        OR LOWER(model_id) LIKE '%codestral%'
        OR LOWER(model_id) LIKE '%llama-3.1-8b%' OR LOWER(model_id) LIKE '%llama3.1-8b%'
        OR LOWER(model_id) LIKE '%meta-llama-3.1-8b%'
        OR LOWER(model_id) LIKE '%ministral-8b%'
        OR LOWER(model_id) LIKE '%granite-4.0-h-micro%'
        OR LOWER(model_id) LIKE '%lfm-2.5-1.2b%'
    `)
}

// ── V18: OpenCode Zen provider (2026-06) ──
// Adds the OpenCode Zen gateway (#128, originally contributed by @Aldo-f). Zen is
// an OpenAI-compatible service whose paid models bill pay-as-you-go but which
// also exposes a rotating set of *promotional* free models. Access is via a FREE
// account key from https://opencode.ai/auth — no credit card; billing only
// applies if you call paid models. We require that key like any other provider
// (we do NOT use Zen's unauthenticated path).
//
// We seed only the four models the Zen docs explicitly label free — big-pickle,
// deepseek-v4-flash-free, mimo-v2.5-free, nemotron-3-super-free. The live
// /v1/models list also surfaces qwen3.6-plus-free and minimax-m3-free, but those
// are NOT documented as free, so they're intentionally omitted (same "verified
// only" bar as V12-V14). Tiers follow V17's bands (deepseek-v4-flash → Frontier,
// nemotron-3-super → Large). Caveats per docs: promotional/limited-time, "trial
// use only — not for production", and prompts/outputs may be used to improve the
// models (NVIDIA logs Nemotron traffic). Conservative shared 20 RPM / 200 RPD,
// matching the OpenRouter :free pool pattern. Idempotent (INSERT OR IGNORE +
// fallback_config backfill), safe to re-run.
func baselineMigrateModelsV18OpenCodeZen(tx *sql.Tx) error {
	additions := [][]any{
		{"opencode", "big-pickle", "Big Pickle (OpenCode Zen, stealth)", 10, 4, "Large", 20, 200, nil, nil, "promo (trial)", 131072},
		{"opencode", "deepseek-v4-flash-free", "DeepSeek V4 Flash Free (OpenCode Zen)", 4, 4, "Frontier", 20, 200, nil, nil, "promo (trial)", 131072},
		{"opencode", "mimo-v2.5-free", "MiMo-V2.5 Free (OpenCode Zen)", 14, 4, "Medium", 20, 200, nil, nil, "promo (trial)", 131072},
		{"opencode", "nemotron-3-super-free", "Nemotron 3 Super Free (OpenCode Zen)", 12, 4, "Large", 20, 200, nil, nil, "promo (trial)", 131072},
	}
	if err := baselineCInsertModels(tx, additions); err != nil {
		return err
	}
	return baselineCBackfillFallback(tx)
}

// V19 (June 2026): Google Gemma 4 (released Mar 2026) on the AI Studio free tier.
// Both IDs are reachable with the same key as Gemini (live-probed 200). The 26B
// is an MoE model (~3.8B active) — Google's real id is `gemma-4-26b-a4b-it`, not
// a plain "26B". Tiers match V17's bands (both Large; V17 re-asserts on every
// boot). Free limits are now AI-Studio-dashboard-driven and were cut 50-80% in
// Dec 2025, so rpd/tpm are conservative. Idempotent (INSERT OR IGNORE + fallback
// backfill), safe to re-run.
func baselineMigrateModelsV19Gemma4(tx *sql.Tx) error {
	additions := [][]any{
		{"google", "gemma-4-31b-it", "Gemma 4 31B IT", 19, 4, "Large", 15, 1000, 250000, nil, "~30M", 32768},
		{"google", "gemma-4-26b-a4b-it", "Gemma 4 26B IT", 20, 4, "Large", 15, 1000, 250000, nil, "~30M", 32768},
	}
	if err := baselineCInsertModels(tx, additions); err != nil {
		return err
	}
	return baselineCBackfillFallback(tx)
}
