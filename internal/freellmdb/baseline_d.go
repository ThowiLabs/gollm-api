package freellmdb

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"time"
)

// This file ports the tail of the original legacy baseline
// (20260101_000000_legacy_baseline.ts lines 1695-2364): model-data
// migrations V20-V25, embeddings/media/quirks V1, the fallback
// backfill, the unified key and profiles init. SQL and seed data are
// exactly the original's; the original's per-function db.transaction
// wrappers collapse into the caller's migration transaction.

// V20 (June 2026): Kilo Gateway anonymous free models. Live-probed
// keyless (no API key, cost:0); Kilo documents anonymous access for
// `:free` routes, rate-limited 200 req/hr per IP shared across ALL
// free models. Per-model rate limits are left null on purpose — the
// 200/hr budget is per-IP, not per-model, so we rely on Kilo's own
// 429s + gateway failover rather than guessing a split.
// Prompts/outputs are logged for training (don't send sensitive
// data); the 120B Nemotron is additionally flagged trial-use by Kilo.
// Tiers follow V17 bands (V17 re-asserts nemotron-3-super → Large on
// every boot). Routing also needs a 'kilo' api_keys sentinel row,
// added via the keyless Keys-page flow. Idempotent (INSERT OR IGNORE
// + fallback backfill), safe to re-run.
func baselineMigrateModelsV20KiloFree(tx *sql.Tx) error {
	const baselineDInsert = `
    INSERT OR IGNORE INTO models (platform, model_id, display_name, intelligence_rank, speed_rank, size_label, rpm_limit, rpd_limit, tpm_limit, tpd_limit, monthly_token_budget, context_window)
    VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
  `
	baselineDAdditions := [][]any{
		{"kilo", "poolside/laguna-m.1:free", "Poolside Laguna M.1 (Kilo)", 13, 8, "Large", nil, nil, nil, nil, "free · 200/hr per IP", 262144},
		{"kilo", "poolside/laguna-xs.2:free", "Poolside Laguna XS.2 (Kilo)", 16, 4, "Medium", nil, nil, nil, nil, "free · 200/hr per IP", 262144},
		{"kilo", "nvidia/nemotron-3-super-120b-a12b:free", "Nemotron 3 Super 120B (Kilo)", 12, 5, "Large", nil, nil, nil, nil, "free · 200/hr per IP (trial)", 1000000},
		{"kilo", "stepfun/step-3.7-flash:free", "StepFun Step 3.7 Flash (Kilo)", 14, 3, "Medium", nil, nil, nil, nil, "free · 200/hr per IP", 262144},
	}
	for _, a := range baselineDAdditions {
		if err := exec(tx, baselineDInsert, a...); err != nil {
			return err
		}
	}
	return baselineBackfillFallback(tx)
}

// V21 (June 2026): Remove models confirmed DEAD by live probing
// (2026-06-03 with production keys), and re-enable Cerebras
// zai-glm-4.7 which serves free again.
//
// Deleted (fallback_config row removed first — foreign_keys=ON
// forbids deleting a referenced models row):
//   - llm7/gpt-oss-20b, llm7/meta-llama/Meta-Llama-3.1-8B-Instruct-Turbo,
//     llm7/ministral-8b-2512 — LLM7 silently serves `mistral-small-3.2`
//     for these (200 OK but wrong model — a routing footgun).
//   - llm7/GLM-4.6V-Flash — now pro-gated (402 "upgrade required").
//   - openrouter/arcee-ai/trinity-large-thinking:free,
//     openrouter/minimax/minimax-m2.5:free, openrouter/baidu/cobuddy:free —
//     404 "no endpoints found" (delisted / moved to paid).
//
// Re-enabled: cerebras/zai-glm-4.7 (V9 disabled it; live-probed 200
// free again). These ids are re-inserted by their original
// migrations on each boot, so this later DELETE is what keeps them
// out. Idempotent, safe to re-run.
func baselineMigrateModelsV21PruneDead(tx *sql.Tx) error {
	baselineDDead := [][2]string{
		{"llm7", "gpt-oss-20b"},
		{"llm7", "meta-llama/Meta-Llama-3.1-8B-Instruct-Turbo"},
		{"llm7", "ministral-8b-2512"},
		{"llm7", "GLM-4.6V-Flash"},
		{"openrouter", "arcee-ai/trinity-large-thinking:free"},
		{"openrouter", "minimax/minimax-m2.5:free"},
		{"openrouter", "baidu/cobuddy:free"},
	}
	for _, dead := range baselineDDead {
		platform, modelID := dead[0], dead[1]
		id, found, err := queryInt(tx, "SELECT id FROM models WHERE platform = ? AND model_id = ?", platform, modelID)
		if err != nil {
			return err
		}
		if !found {
			continue
		}
		// Remove the fallback chain entry first (FK).
		if err := exec(tx, "DELETE FROM fallback_config WHERE model_db_id = ?", id); err != nil {
			return err
		}
		if err := exec(tx, "DELETE FROM models WHERE id = ?", id); err != nil {
			return err
		}
	}
	// Re-enable Cerebras zai-glm-4.7 (model + its fallback chain entry).
	if err := exec(tx, "UPDATE models SET enabled = 1 WHERE platform = 'cerebras' AND model_id = 'zai-glm-4.7'"); err != nil {
		return err
	}
	return exec(tx, `
      UPDATE fallback_config SET enabled = 1
       WHERE model_db_id = (SELECT id FROM models WHERE platform = 'cerebras' AND model_id = 'zai-glm-4.7')
    `)
}

// V22: tools-aware routing (2026-06-04). Adds the supports_tools
// column and flags the models that reliably emit STRUCTURED
// tool_calls. Motivation: an OpenAI-compatible agent client
// (Paperclip/Codex via /v1/responses) sent tool-bearing requests
// that the chain cascaded down to models with no real
// function-calling support — nemotron-3-nano answered 72 requests
// averaging ~38 output tokens, and the tool call leaked into chat
// text as literal `</tool_call>` XML, so the agent harness never saw
// a status update and every issue dead-ended in manual recovery. The
// router now keeps tool-bearing requests on this flagged subset (see
// routeRequest's requireTools).
//
// Rule-based by model family rather than a hardcoded id list, same
// reasoning as V16Vision: the catalog churns through migrations and
// LIKE rules survive renames. A family is flagged only when (a) it
// has native, documented function calling AND (b) we've seen
// structured tool_calls from it through this gateway (the 2026-06-01
// live tool-calling benchmark, V4's probe pass, or production
// traffic). Conservative on purpose: a false negative just narrows
// the pool, while a false positive reproduces the silent-garbage
// failure above. Deliberately NOT flagged: gemma (weak at tools —
// V4), nemotron nano/9b (the incident model), poolside laguna
// (returns ~2 tokens), hermes-3 (emits tool calls as text — V4),
// groq compound (built-in tools only, rejects user functions),
// r1-distills, and the small/stealth/unknown tail (granite, lfm,
// stepfun, big-pickle, mimo, owl-alpha, cogito, pollinations).
// Idempotent — reset-then-set, safe on fresh seeds and upgrades
// alike.
func baselineMigrateModelsV22Tools(tx *sql.Tx) error {
	if err := addColumnIfMissing(tx, "models", "supports_tools", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	// Reset first so a de-flagged model doesn't keep a stale flag across re-runs.
	if err := exec(tx, "UPDATE models SET supports_tools = 0"); err != nil {
		return err
	}
	return exec(tx, `
      UPDATE models SET supports_tools = 1
      WHERE (
           LOWER(model_id) LIKE '%gpt-oss%'        -- groq/OR/cerebras/CF/sambanova/ollama; incl. safeguard (tool-tuned)
        OR ((LOWER(model_id) LIKE '%llama-3%' OR LOWER(model_id) LIKE '%llama-4%')
            AND LOWER(model_id) NOT LIKE '%hermes%'   -- hermes-3-llama emits text tool calls
            AND LOWER(model_id) NOT LIKE '%llama-3.2%') -- 3B route declares no tool support (V23)
        OR LOWER(model_id) LIKE '%gemini-%'        -- every Gemini; gemma intentionally NOT matched
        OR LOWER(model_id) LIKE '%glm-%'           -- GLM 4.5+/5.x are agentic-tuned (zai/zhipu/CF/ollama)
        OR LOWER(model_id) LIKE '%qwen3%'
        OR LOWER(model_id) LIKE '%qwen-3%'         -- Qwen3 incl. coder/next variants
        OR LOWER(model_id) LIKE '%deepseek-v%'     -- V3.x/V4 function calling; excludes r1-distill
        OR LOWER(model_id) LIKE '%kimi-k2%'        -- K2 family is tool-native
        OR LOWER(model_id) LIKE '%minimax-m2%'     -- M2.x is agent-focused
        OR LOWER(model_id) LIKE '%mistral-large%'  -- Mistral API function calling (whole family)
        OR LOWER(model_id) LIKE '%mistral-medium%'
        OR LOWER(model_id) LIKE '%mistral-small%'
        OR LOWER(model_id) LIKE '%magistral%'
        OR LOWER(model_id) LIKE '%codestral%'
        OR LOWER(model_id) LIKE '%devstral%'
        OR LOWER(model_id) LIKE '%ministral%'
        OR LOWER(model_id) LIKE '%command-a%'      -- Cohere native tool use (benchmarked top-20)
        OR LOWER(model_id) LIKE '%command-r%'
        OR LOWER(model_id) LIKE '%gpt-4o%'         -- GitHub's OpenAI models
        OR LOWER(model_id) LIKE '%gpt-4.1%'
        OR LOWER(model_id) LIKE '%gpt-5%'
        OR LOWER(model_id) LIKE '%nemotron-3-super%' -- benchmarked #8 with real tool calls; nano stays excluded
        OR LOWER(model_id) LIKE '%nemotron-nano-12b-v2-vl%' -- unlike the 30B nano: live-probed structured tool_calls (V23, 2026-06-07)
        OR LOWER(model_id) LIKE '%nemotron-3-ultra%' -- structured tool_calls live-verified via Zen's dedicated endpoint (V24, 2026-06-07); covers the disabled OR row too
        OR LOWER(model_id) LIKE '%minimax-m3%'       -- finish_reason:tool_calls live-verified on Zen (V24)
        OR LOWER(model_id) LIKE '%north-mini-code%'  -- structured tool_calls + reasoning_content live-verified on Zen (V26, 2026-06-10)
      )
    `)
}

// V23 (June 2026): recurring-free audit — drop SambaNova + Chutes,
// add live-verified free models (all probed 2026-06-07 with
// production keys).
//
// Removed platforms (models, fallback rows, AND key rows; earlier
// migrations re-insert the model rows on every boot, so this later
// DELETE is what keeps them out — same pattern as V21):
//   - sambanova: free tier is gone for good. The always-free tier
//     was retired in early 2025 ("We do not have any current plans
//     to maintain the free tier in any state" — staff,
//     community.sambanova.ai/t/847) in favor of a one-time $5 trial
//     credit that expires in 3 months. Once it lapses with no card
//     on file, every chat call 402s "payment method required" —
//     live probe confirmed on all 6 models, while /v1/models still
//     200s (billing gate, not a key problem). No recurring no-card
//     path remains.
//   - chutes: never a registered provider — rows were hand-added
//     during the V11 evaluation. The Early Access free plan (200
//     req/day) fully retired 2026-03-15
//     (chutes.ai/news/community-announcement-february); PAYG and
//     paid subs only now, so V11's drop verdict is permanent.
//
// Added:
//   - openrouter kimi-k2.6:free — chat probed 200; tools flagged via
//     the V22 %kimi-k2% family rule (the tool probe itself only hit
//     upstream 429s — it's a popular new route — but K2 is
//     tool-native everywhere we run it).
//   - openrouter nemotron-nano-12b-v2-vl:free — structured
//     tool_calls AND vision both live-verified; V16/V22 rules added.
//   - zhipu glm-4.6v-flash — listed "Free" on Z.AI pricing; 200 with
//     our existing bigmodel.cn key; structured tool_calls + vision
//     verified.
//   - openrouter nemotron-3-ultra-550b-a55b:free — 1M ctx, currently
//     the biggest free model anywhere, but generation takes 180s+
//     even on trivial prompts (heavily congested), so it's seeded
//     enabled=0. Flip it on when it serves sanely. (Tools were
//     unverifiable on the OR route while it hangs; V24 verified the
//     model family's structured tool_calls via Zen's dedicated
//     endpoint and added the V22 rule, so this seed is now 1.)
//   - openrouter llama-3.2-3b-instruct:free and
//     dolphin-mistral-24b-venice-edition:free — both heavily
//     contended (persistent upstream 429s at probe time) but real
//     routes; no tools.
//   - NOT added: nvidia/nemotron-3.5-content-safety:free — it's a
//     safety classifier, not a chat model: probe returned
//     content:null with a "User Safety: safe/unsafe" verdict in
//     reasoning, which would surface as empty responses whenever
//     the fallback chain landed on it.
//
// Idempotent: DELETEs re-run harmlessly; INSERT OR IGNORE means the
// ultra row's enabled=0 is seed-only, so a dashboard re-enable
// sticks across boots. vision/tools seeds match the V16/V22 rules
// (which re-assert next boot); tiers match V17's bands.
func baselineMigrateModelsV23FreeTierAudit(tx *sql.Tx) error {
	for _, platform := range []string{"sambanova", "chutes"} {
		if err := exec(tx, `
        DELETE FROM fallback_config WHERE model_db_id IN (
          SELECT id FROM models WHERE platform = ?
        )
      `, platform); err != nil {
			return err
		}
		if err := exec(tx, "DELETE FROM models WHERE platform = ?", platform); err != nil {
			return err
		}
		if err := exec(tx, "DELETE FROM api_keys WHERE platform = ?", platform); err != nil {
			return err
		}
	}

	const baselineDInsert = `
      INSERT OR IGNORE INTO models (platform, model_id, display_name, intelligence_rank, speed_rank, size_label, rpm_limit, rpd_limit, tpm_limit, tpd_limit, monthly_token_budget, context_window, enabled, supports_vision, supports_tools)
      VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
    `
	baselineDAdditions := [][]any{
		{"openrouter", "moonshotai/kimi-k2.6:free", "Kimi K2.6 (OR free)", 3, 9, "Frontier", 20, 200, nil, nil, "~6M", 262144, 1, 0, 1},
		{"openrouter", "nvidia/nemotron-3-ultra-550b-a55b:free", "Nemotron 3 Ultra 550B (free, slow)", 7, 11, "Frontier", 20, 200, nil, nil, "~6M", 1000000, 0, 0, 1},
		{"openrouter", "nvidia/nemotron-nano-12b-v2-vl:free", "Nemotron Nano 12B VL (free)", 26, 9, "Medium", 20, 200, nil, nil, "~6M", 128000, 1, 1, 1},
		{"openrouter", "meta-llama/llama-3.2-3b-instruct:free", "Llama 3.2 3B (free)", 30, 9, "Small", 20, 200, nil, nil, "~6M", 131072, 1, 0, 0},
		{"openrouter", "cognitivecomputations/dolphin-mistral-24b-venice-edition:free", "Dolphin Mistral 24B Venice (free)", 25, 9, "Medium", 20, 200, nil, nil, "~6M", 32768, 1, 0, 0},
		{"zhipu", "glm-4.6v-flash", "GLM-4.6V Flash", 21, 4, "Large", nil, nil, nil, nil, "~30M", 131072, 1, 1, 1},
	}
	for _, a := range baselineDAdditions {
		if err := exec(tx, baselineDInsert, a...); err != nil {
			return err
		}
	}
	return baselineBackfillFallback(tx)
}

// V24 (June 2026): OpenCode Zen roster refresh + NIM gemma pause.
// All claims live-probed 2026-06-07 with a real Zen account key
// through the gateway.
//
// Zen's promo roster rotated since V18:
//   - ADDED nemotron-3-ultra-free — newly docs-confirmed free, and
//     unlike the OpenRouter ultra route (which hangs: 0 tokens in
//     140s even streaming), Zen serves it from a dedicated vLLM
//     endpoint in ~2s WITH structured tool_calls. Currently the
//     biggest usable free model anywhere.
//   - ADDED minimax-m3-free — requested in #242 (thanks @Naster17).
//     Live probe: 2s chat, finish_reason:tool_calls. CAVEAT: not in
//     Zen's docs free table (same undocumented status
//     qwen3.6-plus-free had before its promo ended), so it may
//     transition without notice — watchlist.
//   - qwen3.6-plus-free now errors "Free promotion has ended" —
//     confirms the docs-confirmed-only bar; never added, nothing to
//     remove.
//   - nemotron-3-super-free DROPPED OUT of Zen's docs free table but
//     still serves (routes to the same congested NVIDIA :free
//     upstream as OpenRouter, ~15s). Kept enabled; prune if it
//     starts billing or 402s.
//   - big-pickle unmasked: responses report model
//     "deepseek-v4-flash".
//
// Also pauses nvidia/google/gemma-4-31b-it: still listed on NIM's
// /v1/models (only gemma-4 there) but every chat probe hangs 90s+
// even on tiny prompts — NIM free-tier serverless capacity
// starvation (forum 504 reports, May–Jun 2026) compounded by a known
// gemma-4-31b dense Flash-Attention prefill deadlock upstream.
// Disabled like the V13 disables (re-asserted each boot); re-enable
// via a future migration when NIM serves it again. Gemma-4 coverage
// remains via google/openrouter/cloudflare rows.
//
// Idempotent: INSERT OR IGNORE + always-run UPDATEs, safe to re-run.
func baselineMigrateModelsV24ZenRefresh(tx *sql.Tx) error {
	const baselineDInsert = `
      INSERT OR IGNORE INTO models (platform, model_id, display_name, intelligence_rank, speed_rank, size_label, rpm_limit, rpd_limit, tpm_limit, tpd_limit, monthly_token_budget, context_window, enabled, supports_vision, supports_tools)
      VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
    `
	baselineDAdditions := [][]any{
		{"opencode", "nemotron-3-ultra-free", "Nemotron 3 Ultra Free (OpenCode Zen)", 7, 4, "Frontier", 20, 200, nil, nil, "promo (trial)", 131072, 1, 0, 1},
		{"opencode", "minimax-m3-free", "MiniMax M3 Free (OpenCode Zen)", 4, 4, "Frontier", 20, 200, nil, nil, "promo (trial)", 131072, 1, 0, 1},
	}
	for _, a := range baselineDAdditions {
		if err := exec(tx, baselineDInsert, a...); err != nil {
			return err
		}
	}
	if err := baselineBackfillFallback(tx); err != nil {
		return err
	}
	return exec(tx, `
      UPDATE models SET enabled = 0
       WHERE platform = 'nvidia' AND model_id = 'google/gemma-4-31b-it'
    `)
}

// V25 (2026-06-09): retire two OpenCode Zen free models that went
// dead. Observed on the production proxy — together they accounted
// for ~55% of a day's error rows, each 401ing on every route attempt
// (a 401 is non-retryable, so when one was picked first it
// hard-failed the request, not just logged):
//   - nemotron-3-super-free → `401: Model nemotron-3-super-free is
//     not supported`. V24 kept it enabled with "prune if it starts
//     billing or 402s"; Zen has now removed it outright.
//   - minimax-m3-free → `401: Free promotion has ended for MiniMax
//     M3 Free`. Added in V24 while its promo was live; the promo
//     has since lapsed (same fate qwen3.6-plus-free hit). These are
//     server-side, account-independent verdicts — dead for everyone,
//     not a per-key issue.
//
// Disabled, not removed (row kept so fallback history survives and a
// future promo can re-enable). Idempotent: re-asserted each boot
// like the V13/V24 disables.
func baselineMigrateModelsV25ZenDeadPromos(tx *sql.Tx) error {
	baselineDDisables := [][2]string{
		{"opencode", "nemotron-3-super-free"},
		{"opencode", "minimax-m3-free"},
	}
	for _, d := range baselineDDisables {
		if err := exec(tx, "UPDATE models SET enabled = 0 WHERE platform = ? AND model_id = ?", d[0], d[1]); err != nil {
			return err
		}
	}
	return nil
}

// V26 NOTE (June 2026, recurring-free audit pass 2): the model-data
// changes from this audit (4 OVH rows, opencode/north-mini-code-free,
// Cerebras 5 RPM/30K TPM/1M TPD limits, NVIDIA "free · 40 RPM"
// labels, LLM7 60-100/hr label) were briefly shipped as a data
// migration and then MOVED to the published catalog — catalog data
// is distributed via catalog-sync, never via migrations, so the
// premium tier gate holds. What remains in code from that audit: the
// 'ovh' keyless provider, Pollinations keyless, the V22
// north-mini-code tools rule, and the corrected quirk seeds in
// baselineMigrateQuirksV1 (incl. the 'nvidia-credits-based' →
// 'nvidia-rate-limited' replacement; the stale slug is cleaned up
// below in baselineMigrateQuirksV1 itself).

// Embeddings V1 (2026-06): per-family embedding catalog. A "family"
// is one model identity + dimension — vectors from different
// families live in incompatible spaces, so /v1/embeddings only ever
// fails over WITHIN a family (same model served by another
// provider), never across families. Every entry was live-verified
// against the provider on 2026-06-04.
func baselineMigrateEmbeddingsV1(tx *sql.Tx) error {
	if err := exec(tx, `
    CREATE TABLE IF NOT EXISTS embedding_models (
      id INTEGER PRIMARY KEY AUTOINCREMENT,
      family TEXT NOT NULL,
      platform TEXT NOT NULL,
      model_id TEXT NOT NULL,
      display_name TEXT NOT NULL,
      dimensions INTEGER NOT NULL,
      max_input_tokens INTEGER,
      priority INTEGER NOT NULL DEFAULT 0,
      enabled INTEGER NOT NULL DEFAULT 1,
      quota_label TEXT NOT NULL DEFAULT '',
      UNIQUE(platform, model_id)
    );
  `); err != nil {
		return err
	}

	// Tag request rows so embeddings traffic doesn't pollute the chat
	// token budget / headroom math. Existing rows backfill to 'chat'
	// via the default.
	if err := addColumnIfMissing(tx, "requests", "request_type", "TEXT NOT NULL DEFAULT 'chat'"); err != nil {
		return err
	}

	const baselineDSeed = `
    INSERT OR IGNORE INTO embedding_models
      (family, platform, model_id, display_name, dimensions, max_input_tokens, priority, enabled, quota_label)
    VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
  `
	// family, platform, provider model id, display name, dims, max
	// input, priority, enabled, quota label
	baselineDRows := [][]any{
		{"gemini-embedding-001", "google", "gemini-embedding-001", "Gemini Embedding", 3072, 2048, 1, 1, "100 rpm · 1K req/day"},
		{"llama-nemotron-embed-vl-1b-v2", "nvidia", "nvidia/llama-nemotron-embed-vl-1b-v2", "Nemotron Embed VL 1B", 2048, 8192, 1, 1, "~40 rpm"},
		{"llama-nemotron-embed-vl-1b-v2", "openrouter", "nvidia/llama-nemotron-embed-vl-1b-v2", "Nemotron Embed VL 1B (OR)", 2048, 8192, 2, 1, "$0/M tok"},
		{"llama-nemotron-embed-1b-v2", "nvidia", "nvidia/llama-nemotron-embed-1b-v2", "Nemotron Embed 1B", 2048, 8192, 1, 1, "~40 rpm"},
		{"nv-embedqa-e5-v5", "nvidia", "nvidia/nv-embedqa-e5-v5", "NV-EmbedQA E5 v5", 1024, 512, 1, 1, "~40 rpm"},
		{"text-embedding-3-small", "github", "openai/text-embedding-3-small", "Text Embedding 3 Small", 1536, 8191, 1, 1, "rate-limited free"},
		{"text-embedding-3-large", "github", "openai/text-embedding-3-large", "Text Embedding 3 Large", 3072, 8191, 1, 1, "rate-limited free"},
		{"bge-m3", "cloudflare", "@cf/baai/bge-m3", "BGE-M3", 1024, 8192, 1, 1, "10K neurons/day (shared)"},
		{"bge-m3", "huggingface", "BAAI/bge-m3", "BGE-M3 (HF)", 1024, 8192, 2, 1, "$0.10/mo credits"},
		{"embeddinggemma-300m", "cloudflare", "@cf/google/embeddinggemma-300m", "EmbeddingGemma 300M", 768, 2048, 1, 1, "10K neurons/day (shared)"},
		{"qwen3-embedding-0.6b", "cloudflare", "@cf/qwen/qwen3-embedding-0.6b", "Qwen3 Embedding 0.6B", 1024, 4096, 1, 1, "10K neurons/day (shared)"},
		// Cohere trial keys allow 1,000 calls/month TOTAL shared with
		// chat — disabled by default so embedding traffic can't
		// silently eat chat quota.
		{"embed-v4.0", "cohere", "embed-v4.0", "Cohere Embed v4", 1536, 128000, 1, 0, "1K calls/mo (shared w/ chat)"},
	}
	for _, r := range baselineDRows {
		if err := exec(tx, baselineDSeed, r...); err != nil {
			return err
		}
	}

	_, found, err := queryString(tx, "SELECT value FROM settings WHERE key = 'embeddings_default_family'")
	if err != nil {
		return err
	}
	if !found {
		return exec(tx, "INSERT INTO settings (key, value) VALUES ('embeddings_default_family', 'gemini-embedding-001')")
	}
	return nil
}

// Media (image + audio/TTS) models V1 (June 2026): SCHEMA ONLY.
//
// Generative-media models live in their OWN table — exactly like
// embeddings — so they never enter the chat router's candidate pool
// (a chat request can't misroute to an image model) and never
// pollute the chat token budget. This is schema only: per the
// no-model-data-in-migrations rule (see migrateDbSchema), the rows
// are maintained in the published catalog and arrive via
// catalog-sync (premium on the live tier within ~12h, free once each
// model is 30 days old). `modality` is 'image' | 'audio';
// `quota_label` mirrors the catalog's display note. The request_type
// column (added by baselineMigrateEmbeddingsV1) tags media traffic
// 'image' / 'audio' so it stays out of the chat budget math.
func baselineMigrateMediaV1(tx *sql.Tx) error {
	return exec(tx, `
    CREATE TABLE IF NOT EXISTS media_models (
      id INTEGER PRIMARY KEY AUTOINCREMENT,
      platform TEXT NOT NULL,
      model_id TEXT NOT NULL,
      display_name TEXT NOT NULL,
      modality TEXT NOT NULL,
      priority INTEGER NOT NULL DEFAULT 0,
      enabled INTEGER NOT NULL DEFAULT 1,
      quota_label TEXT NOT NULL DEFAULT '',
      UNIQUE(platform, model_id)
    );
  `)
}

// Quirks V1 (June 2026): promote the catalog's free-form "quirks" out
// of code comments into structured, reusable data so the catalog
// server can ship them.
//
// A quirk is defined ONCE (slug, title, body, severity) and applied
// to models by SELECTOR PARAMETERS rather than hand-attached per
// model — because one quirk routinely covers many models (a whole
// platform's keyless access, an entire model family that hangs
// upstream, etc.). Each row in quirk_targets is one selector; a NULL
// field is a wildcard:
//
//	platform NULL, model_glob NULL  -> every model (global note)
//	platform set,  model_glob NULL  -> every model on that platform
//	platform set,  model_glob set   -> that platform's models whose id GLOBs
//	platform NULL, model_glob set   -> any model whose id GLOBs (cross-platform)
//
// Resolution (see services/quirks.ts) is therefore:
//
//	(platform IS NULL OR platform = m.platform)
//	AND (model_glob IS NULL OR m.model_id GLOB model_glob)
//
// GLOB (not LIKE) so the selectors read like the model-family rules
// elsewhere in this file ('*nemotron-3-ultra*'). Severity drives
// client display: 'info' (neutral note), 'warning' (works but
// caveated), 'blocker' (knowingly unusable / disabled). Idempotent:
// tables are IF NOT EXISTS and the seed is a reset-then-insert of
// the curated set, so editing a seeded quirk in code wins on next
// boot while operator-added quirks (new slugs) are left untouched.
func baselineMigrateQuirksV1(tx *sql.Tx) error {
	if err := exec(tx, `
    CREATE TABLE IF NOT EXISTS quirks (
      id INTEGER PRIMARY KEY AUTOINCREMENT,
      slug TEXT NOT NULL UNIQUE,
      title TEXT NOT NULL,
      body TEXT NOT NULL DEFAULT '',
      severity TEXT NOT NULL DEFAULT 'info',
      created_at_ms INTEGER NOT NULL,
      updated_at_ms INTEGER NOT NULL
    );
    CREATE TABLE IF NOT EXISTS quirk_targets (
      id INTEGER PRIMARY KEY AUTOINCREMENT,
      quirk_id INTEGER NOT NULL REFERENCES quirks(id) ON DELETE CASCADE,
      platform TEXT,
      model_glob TEXT
    );
    CREATE INDEX IF NOT EXISTS idx_quirk_targets_quirk ON quirk_targets(quirk_id);
  `); err != nil {
		return err
	}

	// Superseded curated slugs: removed from the seed below, so the
	// upsert no longer refreshes them — but the old rows would linger
	// as (apparently) operator-added quirks. Drop them explicitly;
	// targets cascade. 'nvidia-credits-based' → replaced by
	// 'nvidia-rate-limited' (June 2026: NVIDIA dropped the credit
	// system for per-account rate limits).
	if err := exec(tx, "DELETE FROM quirks WHERE slug = 'nvidia-credits-based'"); err != nil {
		return err
	}

	// Curated seed — each entry is one quirk plus the selector
	// parameters that apply it. Sourced from the catalog's existing
	// code comments (V20–V24).
	type baselineDTarget struct {
		platform  any
		modelGlob any
	}
	type baselineDSeed struct {
		slug     string
		title    string
		body     string
		severity string // 'info' | 'warning' | 'blocker'
		targets  []baselineDTarget
	}
	baselineDSeeds := []baselineDSeed{
		{
			slug:     "keyless-anonymous",
			title:    "No API key required",
			body:     "Routes anonymously — the catalog ships a keyless sentinel row and calls work with no account or key.",
			severity: "info",
			targets:  []baselineDTarget{{platform: "kilo"}, {platform: "llm7"}, {platform: "ovh"}},
		},
		{
			slug:     "ovh-anon-trickle",
			title:    "Anonymous tier is 2 req/min",
			body:     "OVH AI Endpoints anonymous mode is documented at 2 req/min per IP per model (observed even stricter across models). The 400 req/min authenticated tier requires a Public Cloud project with a payment method, so the catalog ships the keyless path. Treat as a breadth/fallback tier, not a throughput tier.",
			severity: "warning",
			targets:  []baselineDTarget{{platform: "ovh"}},
		},
		{
			slug:     "pollinations-degraded",
			title:    "Publishable key uses recurring shared capacity",
			body:     "Pollinations chat uses https://gen.pollinations.ai/v1 with a free publishable API key. Shared free capacity currently accrues at one pollen per IP per hour; the legacy text host is no longer used.",
			severity: "warning",
			targets:  []baselineDTarget{{platform: "pollinations"}},
		},
		{
			slug:     "or-free-cap-account-wide",
			title:    "Daily :free cap is account-wide",
			body:     "OpenRouter’s :free daily cap (50/day, or 1000/day once you have ever bought $10 of credits) is shared across ALL :free models on the account, not per model. Per-row rpd values here are therefore optimistic; the router’s cooldown handling absorbs the shared 429s.",
			severity: "info",
			targets:  []baselineDTarget{{platform: "openrouter", modelGlob: "*:free"}},
		},
		{
			slug:     "zen-promo-roster",
			title:    "Limited-time promo, roster rotates",
			body:     "OpenCode Zen free models are explicitly limited-time promotional access (\"available for a limited time\" per the docs), not a recurring quota. The roster rotates: qwen3.6-plus and minimax-m3 promos already ended. Expect any row here to die without notice; prompts/outputs may be used for model improvement.",
			severity: "warning",
			targets:  []baselineDTarget{{platform: "opencode"}},
		},
		{
			slug:     "cloudflare-key-format",
			title:    "Key is account_id:token",
			body:     "Cloudflare Workers AI authenticates with a combined credential in the form \"account_id:token\", not a bare token.",
			severity: "info",
			targets:  []baselineDTarget{{platform: "cloudflare"}},
		},
		{
			// Replaces 'nvidia-credits-based' (deleted in V26): NVIDIA
			// staff confirmed on the dev forums (~Sept 2025) that the
			// credit system was discontinued in favor of per-account
			// rate limits, so NIM IS recurring-free again. The ToS
			// caution survives the correction.
			slug:     "nvidia-rate-limited",
			title:    "Recurring free, 40 RPM, eval-only ToS",
			body:     "NVIDIA NIM replaced its depleting trial credits with a recurring per-account rate limit (40 RPM default, varies by model), verified June 2026. The trial ToS still scopes usage to evaluation/prototyping, not production.",
			severity: "info",
			targets:  []baselineDTarget{{platform: "nvidia"}},
		},
		{
			slug:     "nim-gemma-hung",
			title:    "NIM gemma route hangs",
			body:     "The NVIDIA NIM gemma endpoint is listed but hangs (capacity starvation plus an upstream FlashAttention bug). Paused; probe with a 120s timeout before re-enabling.",
			severity: "blocker",
			targets:  []baselineDTarget{{platform: "nvidia", modelGlob: "*gemma*"}},
		},
		{
			slug:     "or-ultra-hangs",
			title:    "OpenRouter ultra route hangs",
			body:     "nemotron-3-ultra (550B) on OpenRouter takes 180s+ even on trivial prompts (heavily congested), so its OR row is seeded disabled. Use the OpenCode Zen route instead.",
			severity: "warning",
			targets:  []baselineDTarget{{platform: "openrouter", modelGlob: "*nemotron-3-ultra*"}},
		},
		{
			slug:     "zen-serves-ultra-fast",
			title:    "Zen serves the 550B fast",
			body:     "OpenCode Zen serves nemotron-3-ultra in ~2s with working tool calls where the OpenRouter route hangs — the live-verified path for this model.",
			severity: "info",
			targets:  []baselineDTarget{{platform: "opencode", modelGlob: "*nemotron-3-ultra*"}},
		},
		{
			slug:     "zhipu-shared-key",
			title:    "Works with existing Zhipu key",
			body:     "glm-4.6v-flash is listed Free on Z.AI and answers 200 with the existing bigmodel.cn key; vision and structured tool calls both live-verified.",
			severity: "info",
			targets:  []baselineDTarget{{platform: "zhipu", modelGlob: "*glm-4.6v*"}},
		},
	}

	now := time.Now().UnixMilli()
	// The original binds @slug/@title/@body/@severity/@now by name;
	// positional placeholders carry the same values (now twice).
	const baselineDUpsertQuirk = `
    INSERT INTO quirks (slug, title, body, severity, created_at_ms, updated_at_ms)
    VALUES (?, ?, ?, ?, ?, ?)
    ON CONFLICT(slug) DO UPDATE SET
      title = excluded.title,
      body = excluded.body,
      severity = excluded.severity,
      updated_at_ms = excluded.updated_at_ms
  `
	for _, s := range baselineDSeeds {
		if err := exec(tx, baselineDUpsertQuirk, s.slug, s.title, s.body, s.severity, now, now); err != nil {
			return err
		}
		id, found, err := queryInt(tx, "SELECT id FROM quirks WHERE slug = ?", s.slug)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("quirk %q missing after upsert", s.slug)
		}
		// Reset the curated quirk's selectors so edits in code take
		// effect, but leave quirks/targets with unknown slugs
		// (operator-added) alone.
		if err := exec(tx, "DELETE FROM quirk_targets WHERE quirk_id = ?", id); err != nil {
			return err
		}
		for _, t := range s.targets {
			if err := exec(tx, "INSERT INTO quirk_targets (quirk_id, platform, model_glob) VALUES (?, ?, ?)", id, t.platform, t.modelGlob); err != nil {
				return err
			}
		}
	}
	return nil
}

// baselineBackfillFallback appends any models not yet in the
// fallback chain, lowest priority, ordered by intelligence_rank.
// Shared by the recent model migrations (V18–V20).
func baselineBackfillFallback(tx *sql.Tx) error {
	rows, err := tx.Query(`
    SELECT m.id FROM models m
    LEFT JOIN fallback_config f ON m.id = f.model_db_id
    WHERE f.id IS NULL ORDER BY m.intelligence_rank ASC
  `)
	if err != nil {
		return err
	}
	var baselineDMissing []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		baselineDMissing = append(baselineDMissing, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if len(baselineDMissing) > 0 {
		maxPriority, _, err := queryInt(tx, "SELECT COALESCE(MAX(priority), 0) AS mx FROM fallback_config")
		if err != nil {
			return err
		}
		for i, id := range baselineDMissing {
			if err := exec(tx, "INSERT INTO fallback_config (model_db_id, priority, enabled) VALUES (?, ?, 1)", id, maxPriority+int64(i)+1); err != nil {
				return err
			}
		}
	}
	return nil
}

func baselineEnsureUnifiedKey(tx *sql.Tx) error {
	_, found, err := queryString(tx, "SELECT value FROM settings WHERE key = 'unified_api_key'")
	if err != nil {
		return err
	}
	if found {
		return nil
	}
	baselineDRandom := make([]byte, 24)
	if _, err := rand.Read(baselineDRandom); err != nil {
		return err
	}
	key := "sk-" + hex.EncodeToString(baselineDRandom) // OpenAI-style prefix (owner decision 2026-12-18); same settings row and entropy as the original
	if err := exec(tx, "INSERT INTO settings (key, value) VALUES ('unified_api_key', ?)", key); err != nil {
		return err
	}
	// A direct stdout write bypasses the process-wide console
	// redaction, so it is only safe for a deliberate
	// local-development session with an attached terminal.
	// Production, CI, and container startup must never put this
	// credential in a log stream; the dashboard is the safe
	// retrieval path.
	if baselineIsInteractiveLocalDevelopment() {
		if _, err := fmt.Fprintf(os.Stdout, "\n  Your unified API key: %s\n\n", key); err != nil {
			return err
		}
	} else {
		log.Print("\n  A unified API key was generated. Open the dashboard and retrieve it from the Keys page.\n" +
			"  The key is intentionally not printed to logs.\n")
	}
	return nil
}

func baselineIsInteractiveLocalDevelopment() bool {
	nodeEnv := strings.ToLower(strings.TrimSpace(os.Getenv("NODE_ENV")))
	if nodeEnv == "" {
		nodeEnv = "development"
	}
	if nodeEnv != "development" {
		return false
	}
	info, err := os.Stdout.Stat()
	if err != nil || info.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	return os.Getenv("CI") == "" && os.Getenv("KUBERNETES_SERVICE_HOST") == ""
}

// baselineMigrateProfilesInit ensures the Default profile exists,
// legacy profiles are converted, and fallback_config is synced.
func baselineMigrateProfilesInit(tx *sql.Tx) error {
	// 1. Convert any legacy built-in profiles to custom profiles
	// (type = 'custom').
	if err := exec(tx, `
    UPDATE profiles
    SET type = 'custom'
    WHERE type = 'builtin'
  `); err != nil {
		return err
	}

	// 2. Ensure Default profile exists.
	hasDefault, _, err := queryInt(tx, "SELECT COUNT(*) as cnt FROM profiles WHERE type = 'default'")
	if err != nil {
		return err
	}
	if hasDefault == 0 {
		minOrder, _, err := queryInt(tx, "SELECT COALESCE(MIN(sort_order), 0) AS mn FROM profiles")
		if err != nil {
			return err
		}
		targetOrder := min(int64(-1), minOrder-1)

		result, err := tx.Exec("INSERT INTO profiles (name, emoji, color, type, sort_order) VALUES ('Default', '⚙️', '#6366f1', 'default', ?)", targetOrder)
		if err != nil {
			return err
		}
		profileID, err := result.LastInsertId()
		if err != nil {
			return err
		}

		// Seed profile models from fallback_config.
		if err := exec(tx, `
      INSERT INTO profile_models (profile_id, model_db_id, priority, enabled)
      SELECT ?, model_db_id, priority, enabled
      FROM fallback_config
      ORDER BY priority ASC
    `, profileID); err != nil {
			return err
		}

		// Make it the active profile if none is set.
		if err := exec(tx, `
      INSERT INTO settings (key, value) VALUES ('active_profile_id', ?)
      ON CONFLICT(key) DO NOTHING
    `, strconv.FormatInt(profileID, 10)); err != nil {
			return err
		}

		log.Print("Created Default profile")
	} else {
		// If it exists, ensure its emoji is '⚙️'.
		if err := exec(tx, `
      UPDATE profiles
      SET emoji = '⚙️'
      WHERE type = 'default' AND emoji != '⚙️'
    `); err != nil {
			return err
		}
	}
	return nil
}
