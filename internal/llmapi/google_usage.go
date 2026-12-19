package llmapi

import (
	"context"
	"database/sql"
	"time"
)

// Uso de Google AI Studio (PROYECTO.md §42): Google NO expone un
// endpoint público con API key para consultar cuota/uso restante
// free como el free-tier de TokenHarbor (foro oficial de Google
// AI, 2026-12-01: sin API pública, sin scope OAuth y sin headers
// de rate-limit para eso; el uso vive en las páginas Rate Limit /
// Usage de AI Studio y en Cloud Monitoring, por proyecto). Así
// que aquí no se inventa un dato del provider: se estima en
// local con los límites free del catálogo menos lo registrado
// por GoLLM-API en rate_limit_usage desde la medianoche del
// Pacífico (cuando reinicia el rpd de Google). Si la misma key
// se usa fuera de GoLLM-API, la estimación se queda corta: es
// «uso vía GoLLM-API», y la card lo dice.

// GoogleModelUsage is one enabled google model's local estimate
// for the current Pacific day.
type GoogleModelUsage struct {
	ModelID        string
	DisplayName    string
	UsedRequests   int64
	RPDLimit       *int64
	UsedTokens     int64
	TPMLimit       *int64
	RPMLimit       *int64
	MinuteRequests int64
}

// RemainingRequests is rpd - used today, floored at 0; nil when
// the catalog has no rpd limit for the model.
func (u GoogleModelUsage) RemainingRequests() *int64 {
	if u.RPDLimit == nil {
		return nil
	}
	left := *u.RPDLimit - u.UsedRequests
	if left < 0 {
		left = 0
	}
	return &left
}

// GoogleUsageEstimate aggregates the local estimate across the
// enabled google models.
type GoogleUsageEstimate struct {
	Models        []GoogleModelUsage
	Keys          int64 // enabled google keys
	UsedRequests  int64
	LimitRequests int64 // sum of known rpd limits
	ResetAt       time.Time
}

// GoogleUsage reads the local estimate. Keys=0 means the owner
// has no google key: callers hide the card then.
func GoogleUsage(ctx context.Context, q Querier, now time.Time) (GoogleUsageEstimate, error) {
	var est GoogleUsageEstimate
	if err := q.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM api_keys WHERE platform = 'google' AND enabled = 1").
		Scan(&est.Keys); err != nil {
		return est, err
	}
	dayStart := pacificMidnight(now)
	est.ResetAt = dayStart.Add(24 * time.Hour)
	if est.Keys == 0 {
		return est, nil
	}
	rows, err := q.QueryContext(ctx, `
		SELECT m.model_id, m.display_name, m.rpd_limit, m.tpm_limit, m.rpm_limit,
		  COALESCE((SELECT COUNT(*) FROM rate_limit_usage u
		    WHERE u.platform = 'google' AND u.model_id = m.model_id
		      AND u.kind = 'request' AND u.created_at_ms > ?), 0),
		  COALESCE((SELECT SUM(u.tokens) FROM rate_limit_usage u
		    WHERE u.platform = 'google' AND u.model_id = m.model_id
		      AND u.kind = 'tokens' AND u.created_at_ms > ?), 0),
		  COALESCE((SELECT COUNT(*) FROM rate_limit_usage u
		    WHERE u.platform = 'google' AND u.model_id = m.model_id
		      AND u.kind = 'request' AND u.created_at_ms > ?), 0)
		FROM models m
		WHERE m.platform = 'google' AND m.enabled = 1
		ORDER BY m.intelligence_rank ASC, m.model_id ASC`,
		dayStart.UnixMilli(), dayStart.UnixMilli(), now.Add(-time.Minute).UnixMilli())
	if err != nil {
		return est, err
	}
	defer rows.Close()
	for rows.Next() {
		var u GoogleModelUsage
		var rpd, tpm, rpm sql.NullInt64
		if err := rows.Scan(&u.ModelID, &u.DisplayName, &rpd, &tpm, &rpm,
			&u.UsedRequests, &u.UsedTokens, &u.MinuteRequests); err != nil {
			return est, err
		}
		if rpd.Valid {
			u.RPDLimit = &rpd.Int64
			est.LimitRequests += rpd.Int64
		}
		if tpm.Valid {
			u.TPMLimit = &tpm.Int64
		}
		if rpm.Valid {
			u.RPMLimit = &rpm.Int64
		}
		est.UsedRequests += u.UsedRequests
		est.Models = append(est.Models, u)
	}
	return est, rows.Err()
}
