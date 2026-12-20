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
	// XKiro: discontinued según su propio /models.
	{"xkiro", "deepseek/deepseek-v4.1-flash-free", "discontinued en XKiro"},
	{"xkiro", "z-ai/glm-5.3-flash-free", "discontinued en XKiro"},
	{"xkiro", "minimax/minimax-m3.1-flash-free", "discontinued en XKiro"},
}

// GroqCurrentModels: chat vigente en el /models real de Groq
// que el catálogo no traía. qwen3.8-27b es el de visión.
var GroqCurrentModels = []providerSeedModel{
	{"groq", "qwen/qwen3.8-27b", "Qwen3.8 27B (Groq)", "Large", 39, 4, 0, 0, 0, 0, 131072, true, true},
	{"groq", "allam-2-7b", "ALLaM 2 7B (Groq)", "Small", 120, 3, 0, 0, 0, 0, 4096, false, false},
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
	for _, m := range GroqCurrentModels {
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
		// Visión/contexto verificados en /models: rellenar sin
		// pisar la decisión de deshabilitar del dueño.
		if _, err := q.ExecContext(ctx, `
			UPDATE models SET context_window = ?, supports_vision = ?
			WHERE id = ? AND (context_window IS NULL OR context_window <= 0)`,
			nullIfZero(m.ContextWindow), boolInt(m.Vision), id); err != nil {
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

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
