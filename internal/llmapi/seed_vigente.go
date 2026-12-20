package llmapi

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// Catálogo vigente verificado contra el /models real de cada
// provider configurado (2026-12-19, PROYECTO.md §54). El dueño
// recibió «The 'google/gemini-3.8-flash-lite-tts:free' model was
// not found» en Naga y «does not exist or you do not have access
// to it» en el modelo de visión de Groq: el catálogo usable no
// estaba actualizado. Auditoría con solo GET /models (sin gastar
// cuota de chat) en google, groq, naga, numes, tokenharbor y
// xkiro, con todas las keys guardadas:
//
//   - Groq hoy lista 11 modelos; compound, compound-mini,
//     llama-3.1-8b-instant, llama-3.3-70b-versatile,
//     llama-4-scout (visión) y qwen3-32b ya no aparecen en
//     ninguna key. El de visión vigente es qwen/qwen3.8-27b
//     (input text+image, 131072) y allam-2-7b es chat nuevo.
//     gpt-oss-safeguard-20b sigue listado pero es clasificador
//     de seguridad, no chat general.
//   - Naga importó todos sus :free, incluidos no-chat: TTS
//     (gemini-*-tts, fish-audio), embeddings, rerank y
//     particle-1 (kinds vacío, out_of_stock). TTS queda fuera
//     de chat/auto/picker por el momento.
//   - XKiro marca discontinued (access.available=false) tres
//     free que seguían habilitados arriba en auto.
//   - Google, Numes y TokenHarbor: todo lo habilitado aparece
//     en su /models (Google con prefijo models/).
//
// Como EnsureGoogleModels: semilla idempotente en cada arranque
// y tras el sync de catálogo. Deshabilita los muertos sin
// borrar filas (igualdad BD intacta) y siembra los vigentes
// que falten. El descarte automático por 404/403 en vivo vive
// en sin_acceso.go; «Revisar modelos» propone la misma limpieza
// para cualquier provider.

type deadModel struct {
	Platform, ModelID, Reason string
}

// DeadCatalogModels: filas que no deben enrutar en chat.
var DeadCatalogModels = []deadModel{
	// Groq: ausentes del /models real de ambas keys.
	{"groq", "groq/compound", "ya no aparece en /models de Groq"},
	{"groq", "groq/compound-mini", "ya no aparece en /models de Groq"},
	{"groq", "llama-3.1-8b-instant", "ya no aparece en /models de Groq"},
	{"groq", "llama-3.3-70b-versatile", "ya no aparece en /models de Groq"},
	{"groq", "meta-llama/llama-4-scout-17b-16e-instruct", "sin acceso: ya no aparece en /models de Groq"},
	{"groq", "qwen/qwen3-32b", "ya no aparece en /models de Groq"},
	{"groq", "openai/gpt-oss-safeguard-20b", "clasificador de seguridad, no chat"},
	// Naga: no-chat importados como free.
	{"naga", "google/gemini-3.8-flash-tts:free", "TTS, no chat"},
	{"naga", "google/gemini-3.8-flash-lite-tts:free", "TTS, no chat"},
	{"naga", "fish-audio/s3-pro:free", "speech, no chat"},
	{"naga", "fish-audio/s2.1-pro-free:free", "speech, no chat"},
	{"naga", "nvidia/nemotron-3.5-embed-1b:free", "embeddings, no chat"},
	{"naga", "nvidia/nemotron-3.5-embed-8b:free", "embeddings, no chat"},
	{"naga", "nvidia/nemotron-3.5-rerank-8b:free", "rerank, no chat"},
	{"naga", "particle-ai/particle-1:free", "out_of_stock en Naga, sin operación chat"},
	{"naga", "meta/muse-ember-1.1:free", "out_of_stock en Naga 2026-12-19 (en XKiro sigue disponible)"},
	{"naga", "nvidia/nemotron-3-ultra-550b-a55b:free", "out_of_stock en Naga 2026-12-19"},
	// XKiro: discontinued según su propio /models.
	{"xkiro", "deepseek/deepseek-v4.1-flash-free", "discontinued en XKiro"},
	{"xkiro", "z-ai/glm-5.3-flash-free", "discontinued en XKiro"},
	{"xkiro", "minimax/minimax-m3.1-flash-free", "discontinued en XKiro"},
}

// GroqCurrentModels: chat vigente en el /models real de Groq
// (11 modelos, 4 de chat; el resto whisper/orpheus/prompt-guard/
// safeguard no es chat). qwen3.8-27b es el de visión
// (input text+image en /models). Límites del plan Free de Groq
// verificados en su tabla de límites 2026-12-15: gpt-oss y
// qwen3.8-27b 10 rpm / 100 rpd / 8000 tpm / 200000 tpd por
// organización; allam-2-7b no figura en la tabla free, límites
// desconocidos (NULL, no se inventan). Etiqueta «free» en el
// nombre visible donde el plan free lo cubre.
var GroqCurrentModels = []providerSeedModel{
	{"groq", "openai/gpt-oss-120b", "GPT-OSS 120B (Groq free)", "Large", 45, 3, 10, 100, 8000, 200000, 131072, false, true},
	{"groq", "openai/gpt-oss-20b", "GPT-OSS 20B (Groq free)", "Medium", 80, 2, 10, 100, 8000, 200000, 131072, false, true},
	{"groq", "qwen/qwen3.8-27b", "Qwen3.8 27B (Groq free)", "Large", 39, 4, 10, 100, 8000, 200000, 131072, true, true},
	{"groq", "allam-2-7b", "ALLaM 2 7B (Groq)", "Small", 120, 3, 0, 0, 0, 0, 4096, false, false},
}

// XKiroFreeSinSufijo: modelos con acceso real en el /models de
// XKiro 2026-12-19 (access.available=true, precio 0) que no
// llevan sufijo :free y por eso no estaban importados. Sin
// etiqueta free en el id, el nombre visible la lleva y
// LikelyPaidRoute los trata como free por precio conocido
// (ver bestfree.go). Contexto del propio /models; visión por
// nombre en los vision/aya-vision.
var XKiroFreeSinSufijo = []providerSeedModel{
	{"xkiro", "sensenova/sensenova-6.8-flash-lite", "SenseNova 6.8 Flash Lite (XKiro free)", "Medium", 70, 6, 0, 0, 0, 0, 262144, false, true},
	{"xkiro", "cohere/command-a-plus", "Command A+ (XKiro free)", "Large", 45, 8, 0, 0, 0, 0, 436000, false, true},
	{"xkiro", "cohere/north-mini-code", "North Mini Code (XKiro free)", "Medium", 60, 6, 0, 0, 0, 0, 256000, false, true},
	{"xkiro", "cohere/command-a-reasoning", "Command A Reasoning (XKiro free)", "Large", 50, 10, 0, 0, 0, 0, 288768, false, true},
	{"xkiro", "cohere/command-a-vision", "Command A Vision (XKiro free)", "Large", 55, 8, 0, 0, 0, 0, 128000, true, true},
	{"xkiro", "cohere/command-a", "Command A (XKiro free)", "Large", 55, 8, 0, 0, 0, 0, 288000, false, true},
	{"xkiro", "cohere/command-a-translate", "Command A Translate (XKiro free)", "Small", 110, 6, 0, 0, 0, 0, 8992, false, false},
	{"xkiro", "cohere/north-small-translate", "North Small Translate (XKiro free)", "Small", 110, 6, 0, 0, 0, 0, 32768, false, false},
	{"xkiro", "cohere/command-r-plus-08-2024", "Command R+ 08-2024 (XKiro free)", "Large", 75, 10, 0, 0, 0, 0, 128000, false, true},
	{"xkiro", "cohere/command-r-08-2024", "Command R 08-2024 (XKiro free)", "Medium", 90, 8, 0, 0, 0, 0, 128000, false, true},
	{"xkiro", "cohere/command-r7b-12-2024", "Command R7B 12-2024 (XKiro free)", "Small", 105, 5, 0, 0, 0, 0, 132000, false, true},
	{"xkiro", "cohere/aya-expanse-32b", "Aya Expanse 32B (XKiro free)", "Medium", 85, 9, 0, 0, 0, 0, 128000, false, false},
	{"xkiro", "cohere/aya-vision-32b", "Aya Vision 32B (XKiro free)", "Medium", 85, 9, 0, 0, 0, 0, 16384, true, false},
	{"xkiro", "cohere/tiny-aya-global", "Tiny Aya Global (XKiro free)", "Small", 120, 5, 0, 0, 0, 0, 8192, false, false},
	{"xkiro", "cohere/tiny-aya-earth", "Tiny Aya Earth (XKiro free)", "Small", 120, 5, 0, 0, 0, 0, 8192, false, false},
	{"xkiro", "cohere/tiny-aya-fire", "Tiny Aya Fire (XKiro free)", "Small", 120, 5, 0, 0, 0, 0, 8192, false, false},
	{"xkiro", "cohere/tiny-aya-water", "Tiny Aya Water (XKiro free)", "Small", 120, 5, 0, 0, 0, 0, 8192, false, false},
}

// ModeloConVisionConocida: familias con visión verificada por
// metadatos de un provider (Naga input text+image para
// gemma-4/nemotron-omni/super-vl/muse-ember) o por el propio
// nombre (vl/omni/vision/glm-4.xv). El catálogo traía
// supports_vision=0 en casi todas y auto con imagen las
// saltaba o, peor, mandaba la imagen a un modelo sin visión.
func ModeloConVisionConocida(modelID string) bool {
	lower := strings.ToLower(modelID)
	for _, needle := range []string{
		"-vl", "/vl-", "omni", "vision", "gemma-4", "muse-ember",
		"glm-4.6v", "glm-4.1v", "qwen3.6-27b", "qwen3.6-35b",
		"llama-4-scout", "llama-4-maverick", "moondream",
		"pixtral", "gemini-", "qwen3.8-27b",
	} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

// ModeloNoChat clasifica por nombre un modelo que no es chat de
// texto (TTS/speech, embeddings, rerank, transcripción, imagen,
// clasificador). Se usa al importar desde «Revisar modelos» y
// como red de seguridad cuando el provider no da metadatos de
// tipo. Devuelve el motivo o "" si parece chat.
func ModeloNoChat(modelID string) string {
	lower := strings.ToLower(strings.TrimSpace(modelID))
	for _, rule := range []struct{ needle, reason string }{
		{"-tts", "TTS, no chat"},
		{"tts-", "TTS, no chat"},
		{"fish-audio", "speech, no chat"},
		{"orpheus", "speech, no chat"},
		{"whisper", "transcripción, no chat"},
		{"transcribe", "transcripción, no chat"},
		{"embed", "embeddings, no chat"},
		{"rerank", "rerank, no chat"},
		{"prompt-guard", "clasificador, no chat"},
		{"safeguard", "clasificador de seguridad, no chat"},
		{"-image", "imagen, no chat"},
		{"nano-banana", "imagen, no chat"},
		{"lyria", "audio, no chat"},
	} {
		if strings.Contains(lower, rule.needle) {
			return rule.reason
		}
	}
	return ""
}

// EnsureCatalogoVigente deshabilita DeadCatalogModels (fila y
// fallback, sin borrar) y siembra GroqCurrentModels. Devuelve
// filas insertadas.
func EnsureCatalogoVigente(ctx context.Context, q Querier) (int, error) {
	for _, dead := range DeadCatalogModels {
		if _, err := q.ExecContext(ctx,
			"UPDATE models SET enabled = 0 WHERE platform = ? AND model_id = ?",
			dead.Platform, dead.ModelID); err != nil {
			return 0, err
		}
		if _, err := q.ExecContext(ctx, `
			UPDATE fallback_config SET enabled = 0
			WHERE model_db_id IN (SELECT id FROM models WHERE platform = ? AND model_id = ?)`,
			dead.Platform, dead.ModelID); err != nil {
			return 0, err
		}
	}
	inserted := 0
	vigentes := append(append([]providerSeedModel{}, GroqCurrentModels...), XKiroFreeSinSufijo...)
	for _, m := range vigentes {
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
		// Metadatos verificados en /models/docs: nombre con
		// etiqueta free, límites, contexto y visión se
		// actualizan sin pisar enabled (decisión del dueño).
		// Límites 0 = desconocidos: no se borra lo que hubiera.
		if _, err := q.ExecContext(ctx, `
			UPDATE models SET display_name = ?,
				context_window = COALESCE(?, context_window),
				supports_vision = ?, supports_tools = ?,
				rpm_limit = COALESCE(?, rpm_limit),
				rpd_limit = COALESCE(?, rpd_limit),
				tpm_limit = COALESCE(?, tpm_limit),
				tpd_limit = COALESCE(?, tpd_limit)
			WHERE id = ?`,
			m.DisplayName, nullIfZero(m.ContextWindow),
			boolInt(m.Vision), boolInt(m.Tools),
			nullIfZero(m.RPM), nullIfZero(m.RPD),
			nullIfZero(m.TPM), nullIfZero(m.TPD), id); err != nil {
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
	// Visión conocida por familia (§55) en todo el catálogo:
	// gemma-4, nemotron omni/super-vl, qwen vl/omni, muse-ember,
	// glm-4.xv… traían supports_vision=0 y auto con imagen no
	// las elegía. Solo sube a 1; nunca baja una visión marcada.
	for _, pattern := range []string{
		"%-vl%", "%/vl-%", "%omni%", "%vision%", "%gemma-4%",
		"%muse-ember%", "%glm-4.6v%", "%glm-4.1v%",
		"%qwen3.6-27b%", "%qwen3.6-35b%", "%llama-4-scout%",
		"%llama-4-maverick%", "%moondream%", "%pixtral%",
		"%qwen3.8-27b%",
	} {
		if _, err := q.ExecContext(ctx,
			"UPDATE models SET supports_vision = 1 WHERE lower(model_id) LIKE ?",
			pattern); err != nil {
			return inserted, err
		}
	}
	// Ollama Cloud de pago (ollama.com/pricing, 2026-12-20):
	// las filas del catálogo traían monthly_token_budget de la
	// época free (~5-30M) y eso inventaba holgura gratuita en
	// el orden auto. Se limpia sin borrar modelos: sirven con
	// créditos/plan y LikelyPaidRoute los pone tras lo free.
	if _, err := q.ExecContext(ctx,
		"UPDATE models SET monthly_token_budget = '' WHERE platform = 'ollama' AND monthly_token_budget LIKE '~%'"); err != nil {
		return inserted, err
	}
	// TokenHarbor: contexto real de su /models 2026-12-19
	// (mimo-v2.5:free 1048576, deepseek-v4-flash:free 1000000).
	for _, fix := range []struct {
		modelID string
		ctxWin  int64
	}{
		{"mimo-v2.5:free", 1048576},
		{"deepseek-v4-flash:free", 1000000},
	} {
		if _, err := q.ExecContext(ctx,
			"UPDATE models SET context_window = ? WHERE platform = 'tokenharbor' AND model_id = ?",
			fix.ctxWin, fix.modelID); err != nil {
			return inserted, err
		}
	}
	return inserted, nil
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
