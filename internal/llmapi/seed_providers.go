package llmapi

import (
	"context"
	"database/sql"
	"errors"
)

// Providers free del original añadidos en §43: para que Claves
// API los ofrezca con modelos desde el primer arranque, se
// siembran los 3 mejores modelos free de texto por plataforma
// del catálogo firmado 2026.12.19 (mismos límites/contexto del feed). El resto
// del catálogo de estas plataformas llega con el sync manual de
// Datos, que ahora las incluye en routablePlatforms. Semilla
// idempotente source='gollm' como TokenHarbor/Google: inserta
// solo lo que falta y mete la fila en fallback y perfiles.

type providerSeedModel struct {
	Platform, ModelID, DisplayName, SizeLabel string
	IntelligenceRank, SpeedRank               int64
	RPM, RPD, TPM, TPD                        int64
	ContextWindow                             int64
	Vision, Tools                             bool
}

var ProviderSeedModels = []providerSeedModel{
	{"aclide", "qwen/qwen3.8-max:free", "Qwen3.8 Max (ACLIDE)", "Frontier", 17, 9, 0, 0, 0, 0, 0, false, true},
	{"aclide", "qwen/qwen3.7-max:free", "Qwen3.7 Max (ACLIDE)", "Large", 49, 9, 0, 0, 0, 0, 0, false, true},
	{"aclide", "qwen/qwen3.6-max-preview:free", "Qwen3.6 Max Preview (ACLIDE)", "Large", 50, 9, 0, 0, 0, 0, 0, false, true},
	{"aihorde", "koboldcpp/gemma-4-31B-it-heretic", "Gemma 4 31B Heretic (AI Horde)", "Large", 73, 206, 0, 0, 0, 0, 4096, false, false},
	{"aihorde", "koboldcpp/Gemma-4-E4B-Uncensored-HauhauCS-Aggressive", "Gemma 4 E4B Uncensored Aggressive (AI Horde)", "Small", 93, 206, 0, 0, 0, 0, 4096, false, false},
	{"aihorde", "koboldcpp/Gemma-4-E4B-Uncensored-HauhauCS-Aggressive-Q4_K_M", "Gemma-4-E4B-Uncensored-HauhauCS-Aggressive-Q4 K M (AI Horde)", "Small", 93, 10, 0, 0, 0, 0, 0, false, false},
	{"blaze", "free/glm-5.3", "GLM 5.3 (BlazeAPI)", "Frontier", 17, 10, 0, 0, 0, 450000, 128000, false, false},
	{"blaze", "free/glm-5.3-flash", "GLM 5.3 Flash (BlazeAPI)", "Frontier", 23, 10, 0, 0, 0, 0, 128000, false, false},
	{"blaze", "free/qwen3.8-27b", "Qwen3.8 27B (BlazeAPI)", "Frontier", 39, 10, 0, 0, 0, 0, 128000, true, true},
	{"blockrun", "poolside/laguna-xs-2.1", "Poolside Laguna XS 2.1 (BlockRun)", "Large", 77, 10, 0, 0, 0, 0, 131072, false, false},
	{"blockrun", "nvidia/nemotron-3-nano-omni-30b-a3b-reasoning", "Nemotron 3 Nano Omni Reasoning (BlockRun)", "Medium", 89, 10, 0, 0, 0, 0, 256000, false, false},
	{"electronhub", "qwen3.8-flash", "Qwen3.8 Flash (ElectronHub)", "Frontier", 27, 10, 0, 0, 0, 0, 1000000, true, true},
	{"electronhub", "gpt-5.6-luna", "GPT-5.6 Luna (ElectronHub)", "Frontier", 33, 10, 0, 0, 0, 0, 1000000, true, true},
	{"electronhub", "qwen3.8-27b", "Qwen3.8 27B (ElectronHub)", "Frontier", 39, 10, 0, 0, 0, 0, 262000, true, true},
	{"freeinference", "deepseek-v4-flash", "DeepSeek V4 Flash (FreeInference)", "Gateway", 50, 10, 0, 0, 0, 0, 1000000, false, false},
	{"freemodel", "glm-5.3-flash", "GLM-5.3 Flash (FreeModel)", "Gateway", 50, 10, 0, 0, 0, 0, 1000000, false, false},
	{"gizmo", "nvidia/nemotron-3-ultra-550b-a55b:free", "Nemotron 3 Ultra 550B (Gizmo)", "Large", 61, 10, 0, 0, 0, 0, 1000000, false, false},
	{"gizmo", "nvidia/nemotron-3.5-lightning:free", "Nemotron 3.5 Lightning (Gizmo)", "Medium", 81, 10, 0, 0, 0, 0, 1048576, false, false},
	{"inferbase", "deepseek-v4-flash:fp8", "DeepSeek V4 Flash (fp8) (Inferbase)", "Gateway", 50, 10, 0, 0, 0, 0, 8192, false, false},
	{"inferbase", "qwen3-8-flash", "Qwen3.8 Flash (Inferbase)", "Gateway", 50, 10, 0, 0, 0, 0, 8192, false, false},
	{"inferbase", "minimax-m3", "MiniMax M3 (Inferbase)", "Gateway", 50, 10, 0, 0, 0, 0, 8192, false, false},
	{"jamai", "ellm/Qwen/Qwen3.6-35B-A3B", "ELLM Qwen 3.6 (35B-A3B) (JamAI)", "—", 50, 10, 0, 0, 0, 0, 256000, true, true},
	{"jamai", "ellm/google/gemma-4-26B-A4B-it", "Gemma 4 (26B-A4B) (JamAI)", "—", 50, 10, 0, 0, 0, 0, 256000, true, true},
	{"jamai", "ellm/Qwen/Qwen-2-Audio-7B", "ELLM Qwen2 Audio (7B) (JamAI)", "—", 50, 10, 0, 0, 0, 0, 128000, false, false},
	{"kenari", "laguna-xs-2-1:free", "Laguna XS 2.1 (Kenari Free)", "Gateway", 50, 10, 0, 0, 0, 0, 262144, false, false},
	{"kenari", "nemotron-3-5-super-vl:free", "Nemotron 3.5 Super VL (Kenari Free)", "Gateway", 50, 10, 0, 0, 0, 0, 1000000, true, false},
	{"kenari", "nemotron-3-nano-omni-30b-a3b-reasoning:free", "Nemotron 3 Nano Omni 30B A3B Reasoning (Kenari Free)", "Gateway", 50, 10, 0, 0, 0, 0, 256000, true, false},
	{"kiosapi", "zai/glm-4.7-flash", "GLM 4.7 Flash (KiosAPI)", "Gateway", 50, 10, 0, 0, 0, 0, 0, false, false},
	{"kiosapi", "google/gemma-4-26b", "Gemma 4 26B A4B (KiosAPI)", "Gateway", 50, 10, 0, 0, 0, 0, 0, false, false},
	{"kiosapi", "aisingapore/sea-lion-27b", "Gemma SEA-LION v4 27B (KiosAPI)", "Gateway", 50, 10, 0, 0, 0, 0, 0, false, false},
	{"llmtr", "qwen/qwen3.8-27b-free", "Qwen3.8 27B (LLMTR)", "Frontier", 39, 10, 0, 0, 0, 0, 131042, false, false},
	{"llmtr", "nvidia/nemotron-3.5-super-vl-free", "Nemotron 3.5 Super VL (Free)", "120B MoE", 50, 10, 0, 0, 0, 0, 1000000, true, false},
	{"llmtr", "nvidia/nemotron-3-ultra-550b-a55b", "Nemotron 3 Ultra 550B (LLMTR)", "Large", 61, 10, 0, 0, 0, 0, 1000000, false, false},
	{"meldport", "gpt-6-luna:free", "GPT-6 Luna (Meldport)", "Gateway", 220, 20, 0, 0, 0, 0, 0, false, false},
	{"modelscope", "ZhipuAI/GLM-5.2", "GLM-5.2 (ModelScope)", "Frontier", 39, 8, 0, 100, 0, 0, 200000, false, false},
	{"modelscope", "deepseek-ai/DeepSeek-V4-Pro", "DeepSeek V4 Pro (ModelScope)", "Frontier", 46, 9, 0, 100, 0, 0, 131072, false, false},
	{"modelscope", "MiniMax/MiniMax-M3", "MiniMax M3 (ModelScope)", "Large", 48, 9, 0, 100, 0, 0, 196608, false, false},
	{"moondream", "moondream3.1-9B-A2B", "Moondream 3.1 9B A2B", "9B", 50, 10, 0, 0, 0, 0, 0, true, false},
	{"moondream", "moondream3-preview", "Moondream 3 Preview", "9B", 50, 10, 0, 0, 0, 0, 0, true, false},
	{"nabh", "gpt-oss-20b", "GPT OSS 20B (nabh.cloud)", "20B", 50, 10, 0, 0, 0, 0, 0, false, false},
	{"novai", "glm-4.7-flash", "GLM 4.7 Flash (NovAI)", "Large", 77, 11, 0, 0, 0, 0, 202000, false, false},
	{"novai", "glm-4.6v-flash", "GLM 4.6V Flash (NovAI)", "Small", 97, 4, 5, 10, 0, 0, 0, true, false},
	{"novai", "glm-4.1v-thinking-flash", "GLM 4.1V Thinking Flash (NovAI)", "Small", 110, 4, 5, 10, 0, 0, 0, true, false},
	{"plugsky", "plugsky-micro", "Plugsky Micro", "Gateway", 50, 10, 0, 0, 0, 0, 262144, false, false},
	{"plugsky", "plugsky-lite", "Plugsky Lite", "Gateway", 50, 10, 0, 0, 0, 0, 131072, false, false},
	{"router9", "z-ai/glm-5.3", "GLM 5.3 (Router9)", "—", 35, 10, 0, 0, 0, 0, 1048576, false, false},
	{"router9", "qwen/qwen3.8-flash", "Qwen3.8 Flash (Router9)", "—", 35, 10, 0, 0, 0, 0, 1000000, false, false},
	{"router9", "deepseek/deepseek-v4-flash", "DeepSeek V4 Flash 0731 (Router9)", "Frontier", 38, 9, 0, 0, 0, 0, 1048576, false, false},
	{"simplellm", "free-gemma-4-E4B", "Gemma E4B Free (SimpleLLM)", "Gateway", 50, 10, 0, 0, 0, 0, 131072, false, false},
	{"simplellm", "free-Llama-3.1-8B-Instruct", "Llama 3.1 8B Free (SimpleLLM)", "Gateway", 50, 10, 0, 0, 0, 0, 131072, false, false},
	{"typhoon", "typhoon-v2.5-30b-a3b-instruct", "Typhoon 2.5 30B A3B Instruct", "Medium", 50, 20, 0, 0, 0, 0, 131072, false, true},
	{"zro", "deepseek-v4.1-flash", "DeepSeek V4.1 Flash (Zro)", "Gateway", 50, 10, 0, 0, 0, 0, 1000000, false, true},
	// Providers oficiales del dueño (§48): modelos free que ya
	// tenía importados como custom, con su contexto real. Naga
	// comparte 10/min y 100/día entre todos sus :free (cuenta).
	{"numes", "deepseek/deepseek-v4.1-flash:free", "DeepSeek V4.1 Flash (Numes free)", "Frontier", 18, 4, 0, 0, 0, 0, 1048576, false, true},
	{"xkiro", "qwen/qwen3.8-max:free", "Qwen3.8 Max (XKiro free)", "Frontier", 17, 9, 0, 0, 0, 0, 1000000, false, true},
	{"xkiro", "qwen/qwen3.7-max:free", "Qwen3.7 Max (XKiro free)", "Large", 49, 9, 0, 0, 0, 0, 1000000, false, true},
	{"xkiro", "qwen/qwen3.8-max-preview:free", "Qwen3.8 Max Preview (XKiro free)", "Frontier", 18, 9, 0, 0, 0, 0, 1000000, false, true},
	{"naga", "z-ai/glm-5.3:free", "GLM 5.3 (Naga free)", "Frontier", 35, 10, 10, 100, 0, 0, 1048576, false, true},
	{"naga", "google/gemma-4-31b-it:free", "Gemma 4 31B IT (Naga free)", "Large", 60, 10, 10, 100, 0, 0, 262144, false, true},
	{"naga", "nvidia/nemotron-3-ultra-550b-a55b:free", "Nemotron 3 Ultra 550B (Naga free)", "Large", 61, 10, 10, 100, 0, 0, 1000000, false, true},
	// CommandCode (§57): los 4 Go free del catálogo alpha y los
	// principales con acceso por créditos del plan. El resto
	// (70 modelos) entra con Revisar modelos vía /provider/v1/models.
	{"commandcode", "reflection/beam-contributor:free", "Beam 1.0 Contributor (CommandCode Go free)", "Large", 50, 10, 0, 0, 0, 0, 1048576, false, true},
	{"commandcode", "recursive/flint-v1.1:free", "Flint 1.1 (CommandCode Go free)", "Medium", 60, 10, 0, 0, 0, 0, 262144, false, true},
	{"commandcode", "stealth/glyph-cluster:free", "Glyph Cluster (CommandCode Go free)", "Medium", 60, 10, 0, 0, 0, 0, 256000, false, true},
	{"commandcode", "stealth/crux-alpha:free", "Crux Alpha (CommandCode Go free)", "Large", 55, 10, 0, 0, 0, 0, 1048576, true, true},
	{"commandcode", "deepseek/deepseek-v4.1-flash", "DeepSeek V4.1 Flash (CommandCode)", "Frontier", 18, 4, 0, 0, 0, 0, 1000000, true, true},
	{"commandcode", "deepseek/deepseek-v4-pro", "DeepSeek V4 Pro (CommandCode)", "Frontier", 20, 8, 0, 0, 0, 0, 1000000, false, true},
	{"commandcode", "zai-org/GLM-5.3", "GLM 5.3 (CommandCode)", "Frontier", 35, 10, 0, 0, 0, 0, 1000000, false, true},
	{"commandcode", "Qwen/Qwen3.8-Max", "Qwen 3.8 Max (CommandCode)", "Frontier", 17, 9, 0, 0, 0, 0, 1000000, false, true},
	{"commandcode", "moonshotai/Kimi-K3", "Kimi K3 (CommandCode)", "Frontier", 15, 10, 0, 0, 0, 0, 1000000, true, true},
	{"commandcode", "MiniMaxAI/MiniMax-M3", "MiniMax M3 (CommandCode)", "Frontier", 30, 10, 0, 0, 0, 0, 1000000, true, true},
	{"commandcode", "xiaomi/mimo-v2.6-flash", "MiMo V2.6 Flash (CommandCode)", "Large", 45, 6, 0, 0, 0, 0, 1048576, true, true},
	{"commandcode", "Qwen/Qwen3.8-27B", "Qwen 3.8 27B (CommandCode)", "Large", 39, 10, 0, 0, 0, 0, 262144, true, true},
}

// EnsureProviderModels seeds ProviderSeedModels. Returns rows
// inserted.
func EnsureProviderModels(ctx context.Context, q Querier) (int, error) {
	inserted := 0
	for _, m := range ProviderSeedModels {
		var id int64
		err := q.QueryRowContext(ctx,
			"SELECT id FROM models WHERE platform = ? AND model_id = ? AND endpoint_scope = ''",
			m.Platform, m.ModelID).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			vision, tools := 0, 0
			if m.Vision {
				vision = 1
			}
			if m.Tools {
				tools = 1
			}
			res, err := q.ExecContext(ctx, `
				INSERT INTO models
					(platform, model_id, display_name, intelligence_rank, speed_rank,
					 size_label, rpm_limit, rpd_limit, tpm_limit, tpd_limit,
					 context_window, enabled, supports_vision, supports_tools, source, endpoint_scope)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?, 'gollm', '')`,
				m.Platform, m.ModelID, m.DisplayName, m.IntelligenceRank, m.SpeedRank,
				m.SizeLabel, nullIfZero(m.RPM), nullIfZero(m.RPD), nullIfZero(m.TPM), nullIfZero(m.TPD),
				nullIfZero(m.ContextWindow), vision, tools)
			if err != nil {
				return inserted, err
			}
			id, err = res.LastInsertId()
			if err != nil {
				return inserted, err
			}
			inserted++
		} else if err != nil {
			return inserted, err
		}
		var fallbackID int64
		err = q.QueryRowContext(ctx,
			"SELECT id FROM fallback_config WHERE model_db_id = ?", id).Scan(&fallbackID)
		if errors.Is(err, sql.ErrNoRows) {
			if _, err := q.ExecContext(ctx, `
				INSERT INTO fallback_config (model_db_id, priority, enabled)
				VALUES (?, (SELECT COALESCE(MAX(priority), 0) + 1 FROM fallback_config), 1)`,
				id); err != nil {
				return inserted, err
			}
		} else if err != nil {
			return inserted, err
		}
		if err := EnsureModelInProfiles(ctx, q, id); err != nil {
			return inserted, err
		}
	}
	return inserted, nil
}
