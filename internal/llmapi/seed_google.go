package llmapi

import (
	"context"
	"database/sql"
	"errors"
)

// Modelos Google vigentes para usuarios nuevos (2026-12-19,
// PROYECTO.md §42). El catálogo sembrado por las migraciones del
// original traía la familia 2.5 habilitada, pero Google limita
// los 2.5 a usuarios que ya los usaban: una key/proyecto nuevo
// recibe 404 «This model models/gemini-2.5-flash-lite is no
// longer available to new users. Please update your code to use
// models/gemini-3.5-flash-lite» (error real del dueño). Desde el
// 2026-12-01 gemini-2.5-flash enruta a 3.5 Flash-Lite y
// 2.5-pro a 3.8 Flash en la Gemini API, pero 2.5-flash-lite no
// enruta: sigue solo para usuarios previos. Conclusión: ningún
// 2.5 debe intentarse en auto.
//
// Lista vigente de texto free según el catálogo firmado
// 2026.12.19 de FreeLLMAPI (api.freellmapi.co/v1/latest) y la
// documentación de Google: 3.8/3.7/3.6/3.5 Flash, 3.5 y 3.1
// Flash-Lite, 3 Flash Preview, alias latest y Gemma 4. Límites
// free del catálogo firmado (10-15 rpm, 20 rpd, 250k tpm;
// Gemma 1000 rpd); 3.8 viene sin límites en el feed y se le
// ponen los de sus hermanos Flash, no «sin límite». Contexto
// 1.048.576 en la familia Flash (docs de Google), 32.768 Gemma.
// Los intelligence_rank se mapean a la escala local de la BD
// (el feed usa otra escala: 3.5 Flash es 41 allí y 3 aquí).
//
// Semilla idempotente como TokenHarbor (source='gollm' en filas
// nuevas; igualdad BD intacta: mismas tablas, sin columnas
// nuevas). En cada arranque: inserta los vigentes que falten
// habilitados con fallback y perfiles, y deshabilita los
// muertos para nuevos aunque el sync de catálogo los reactive
// (el feed 2026.12.19 aún los trae enabled). No se borra nada:
// las filas muertas quedan en el catálogo deshabilitadas.

type googleSeedModel struct {
	ModelID, DisplayName, SizeLabel string
	IntelligenceRank, SpeedRank     int64
	RPM, RPD, TPM                   int64
	Budget                          string
	ContextWindow                   int64
	Vision, Tools                   bool
}

var GoogleCurrentModels = []googleSeedModel{
	{"gemini-3.8-flash", "Gemini 3.8 Flash", "Frontier", 2, 4, 10, 20, 250000, "~3M", 1048576, true, true},
	{"gemini-flash-latest", "Gemini Flash (latest alias)", "Frontier", 2, 5, 10, 20, 250000, "~3M", 1048576, true, true},
	{"gemini-3.7-flash", "Gemini 3.7 Flash", "Frontier", 3, 4, 10, 20, 250000, "~3M", 1048576, true, true},
	{"gemini-3.6-flash", "Gemini 3.6 Flash", "Frontier", 3, 5, 10, 20, 250000, "~3M", 1048576, true, true},
	{"gemini-3.5-flash", "Gemini 3.5 Flash", "Frontier", 3, 5, 10, 20, 250000, "~3M", 1048576, true, true},
	{"gemini-3-flash-preview", "Gemini 3 Flash Preview", "Frontier", 11, 5, 10, 20, 250000, "~3M", 1048576, true, true},
	{"gemini-3.5-flash-lite", "Gemini 3.5 Flash Lite", "Large", 12, 3, 15, 20, 250000, "~3M", 1048576, true, true},
	{"gemini-flash-lite-latest", "Gemini Flash Lite (latest alias)", "Large", 12, 5, 10, 20, 250000, "~3M", 1048576, true, true},
	{"gemini-3.1-flash-lite", "Gemini 3.1 Flash-Lite", "Large", 18, 3, 15, 20, 250000, "~3M", 1048576, true, true},
	{"gemma-4-31b-it", "Gemma 4 31B IT", "Large", 19, 4, 15, 1000, 250000, "~30M", 32768, true, false},
	{"gemma-4-26b-a4b-it", "Gemma 4 26B IT", "Large", 20, 4, 15, 1000, 250000, "~30M", 32768, true, false},
}

// GoogleDeadForNewUsers: ids que una key nueva no puede usar
// (404 de Google) o sustituidos por su versión estable.
var GoogleDeadForNewUsers = []string{
	"gemini-2.5-flash",
	"gemini-2.5-flash-lite",
	"gemini-2.5-pro",
	"gemini-3.1-flash-lite-preview",
	"gemini-3.1-pro-preview",
}

// EnsureGoogleModels seeds current google text models and
// disables the dead-for-new-users ones. Returns rows inserted.
func EnsureGoogleModels(ctx context.Context, q Querier) (int, error) {
	inserted := 0
	for _, m := range GoogleCurrentModels {
		var id int64
		err := q.QueryRowContext(ctx,
			"SELECT id FROM models WHERE platform = 'google' AND model_id = ? AND endpoint_scope = ''",
			m.ModelID).Scan(&id)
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
					 size_label, rpm_limit, rpd_limit, tpm_limit, monthly_token_budget,
					 context_window, enabled, supports_vision, supports_tools, source, endpoint_scope)
				VALUES ('google', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?, 'gollm', '')`,
				m.ModelID, m.DisplayName, m.IntelligenceRank, m.SpeedRank,
				m.SizeLabel, m.RPM, m.RPD, m.TPM, m.Budget, m.ContextWindow, vision, tools)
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
		// Contexto desconocido en filas viejas: rellenar sin
		// pisar un valor editado por el dueño.
		if _, err := q.ExecContext(ctx, `
			UPDATE models SET context_window = ?
			WHERE id = ? AND (context_window IS NULL OR context_window <= 0)`,
			m.ContextWindow, id); err != nil {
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
	for _, dead := range GoogleDeadForNewUsers {
		if _, err := q.ExecContext(ctx,
			"UPDATE models SET enabled = 0 WHERE platform = 'google' AND model_id = ?",
			dead); err != nil {
			return inserted, err
		}
	}
	return inserted, nil
}
