package llmapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"go.laravel.com/db"
)

// DBStore decision/specialist side (ronda D1). See decision.go
// and specialist.go.

func scanMediaRows(ctx context.Context, modalityClause string, args ...any) ([]MediaModel, []bool, error) {
	rows, err := db.From(ctx).QueryContext(ctx, `
		SELECT id, platform, model_id, display_name, modality, priority,
		       enabled, key_id, quota_label, COALESCE(meta_json, ''),
		       endpoint_scope, source, COALESCE(decision_format, '')
		FROM media_models
		WHERE `+modalityClause+`
		ORDER BY priority ASC, id ASC`, args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var out []MediaModel
	var enabled []bool
	for rows.Next() {
		var m MediaModel
		var en int64
		var rawKeyID any
		if err := rows.Scan(&m.DBID, &m.Platform, &m.ModelID, &m.DisplayName,
			&m.Modality, &m.Priority, &en, &rawKeyID, &m.QuotaLabel,
			&m.MetaJSON, &m.EndpointScope, &m.Source, &m.DecisionFormat); err != nil {
			return nil, nil, err
		}
		if rawKeyID != nil {
			var v int64
			switch t := rawKeyID.(type) {
			case int64:
				v = t
			case float64:
				v = int64(t)
			}
			if v != 0 {
				m.KeyID = &v
			}
		}
		out = append(out, m)
		enabled = append(enabled, en != 0)
	}
	return out, enabled, rows.Err()
}

// keyCountsFor fills KeyCount/HealthyKeyCount like
// listDecisionModels: custom rows count their bound key,
// platform rows count that platform's keys.
func keyCountsFor(ctx context.Context, platform string, keyID *int64) (total, healthy int64) {
	if platform == "custom" {
		if keyID == nil {
			return 0, 0
		}
		_ = db.From(ctx).QueryRowContext(ctx, `
			SELECT COUNT(*), COALESCE(SUM(CASE WHEN enabled = 1 AND status IN ('healthy','unknown') THEN 1 ELSE 0 END), 0)
			FROM api_keys WHERE id = ?`, *keyID).Scan(&total, &healthy)
		return total, healthy
	}
	_ = db.From(ctx).QueryRowContext(ctx, `
		SELECT COUNT(*), COALESCE(SUM(CASE WHEN enabled = 1 AND status IN ('healthy','unknown') THEN 1 ELSE 0 END), 0)
		FROM api_keys WHERE platform = ?`, platform).Scan(&total, &healthy)
	return total, healthy
}

// DecisionModels returns every modality='decision' row in
// priority order with key counts, decisions this month and the
// catalog context window from meta_json.
func (DBStore) DecisionModels(ctx context.Context) ([]DecisionModel, error) {
	media, enabled, err := scanMediaRows(ctx, "modality = 'decision'")
	if err != nil {
		return nil, err
	}
	monthCounts := map[string]int64{}
	monthRows, err := db.From(ctx).QueryContext(ctx, `
		SELECT platform, model_id, COUNT(*) FROM decision_requests
		WHERE status = 'ok' AND created_at >= datetime('now', 'start of month')
		GROUP BY platform, model_id`)
	if err == nil {
		defer monthRows.Close()
		for monthRows.Next() {
			var platform, modelID string
			var n int64
			if monthRows.Scan(&platform, &modelID, &n) == nil {
				monthCounts[platform+":"+modelID] = n
			}
		}
	}
	out := make([]DecisionModel, 0, len(media))
	for i, m := range media {
		row := DecisionModel{MediaModel: m, Enabled: enabled[i]}
		row.KeyCount, row.HealthyKeyCount = keyCountsFor(ctx, m.Platform, m.KeyID)
		row.DecisionsMonth = monthCounts[m.Platform+":"+m.ModelID]
		var meta struct {
			ContextWindow *int64 `json:"contextWindow"`
		}
		if json.Unmarshal([]byte(m.MetaJSON), &meta) == nil {
			row.ContextWindow = meta.ContextWindow
		}
		if m.Platform == "custom" && m.KeyID != nil {
			var healthErr *string
			_ = db.From(ctx).QueryRowContext(ctx, `
				SELECT last_health_error FROM api_keys
				WHERE id = ? AND enabled = 1 AND status NOT IN ('healthy','unknown')`,
				*m.KeyID).Scan(&healthErr)
			if healthErr != nil {
				row.KeyHealthError = *healthErr
			}
		}
		out = append(out, row)
	}
	return out, nil
}

// RecordDecision logs one attempt like the original's
// logDecision: a decision_requests row, and on success a direct
// key_monthly_usage settlement (NOT a requests row) plus the
// healthy stamp.
func (DBStore) RecordDecision(ctx context.Context, a DecisionAttempt) {
	q := db.From(ctx)
	var errText any
	if a.Error != "" {
		errText = a.Error
	}
	var clientAgent any
	if a.ClientAgent != "" {
		clientAgent = a.ClientAgent
	}
	_, _ = q.ExecContext(ctx, `
		INSERT INTO decision_requests
			(model_id, platform, key_id, status, latency_ms, question_count, input_tokens, client_agent, error)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.ModelID, a.Platform, a.KeyID, a.Status, a.LatencyMs,
		a.QuestionCount, a.InputTokens, clientAgent, errText)
	if a.Status == "ok" && a.KeyID != nil {
		tokens := a.InputTokens
		if tokens < 0 {
			tokens = 0
		}
		_, _ = q.ExecContext(ctx, `
			INSERT INTO key_monthly_usage (key_id, month, requests, tokens)
			VALUES (?, ?, 1, ?)
			ON CONFLICT(key_id, month) DO UPDATE SET
				requests = requests + 1,
				tokens = tokens + excluded.tokens`,
			*a.KeyID, time.Now().UTC().Format("2006-01"), tokens)
		DBStore{}.MarkKeyHealthy(ctx, *a.KeyID)
	}
}

// MarkKeyHealthy stamps a key healthy after a served request
// (markKeyHealthyFromRequest semantics).
func (DBStore) MarkKeyHealthy(ctx context.Context, keyID int64) {
	q := db.From(ctx)
	_, _ = q.ExecContext(ctx, `
		UPDATE api_keys
		SET last_healthy_at = datetime('now'),
		    verification_basis = 'inference_verified'
		WHERE id = ?`, keyID)
	_, _ = q.ExecContext(ctx, `
		UPDATE api_keys SET status = 'healthy', last_health_error = NULL
		WHERE id = ? AND status IN ('error', 'unknown')`, keyID)
}

// ReserveMonthlyCalls is the original's specialist allowance:
// settings-backed monthly counter per hashed account (nyckel
// 100, cloudinary 50), reserved before dispatch.
func (DBStore) ReserveMonthlyCalls(ctx context.Context, provider, account string, units int64) bool {
	limit := int64(50)
	if provider == "nyckel" {
		limit = 100
	}
	sum := sha256.Sum256([]byte(account))
	name := provider + "_usage_" + hex.EncodeToString(sum[:])
	month := time.Now().UTC().Format("2006-01")
	q := db.From(ctx)
	var raw string
	_ = q.QueryRowContext(ctx, "SELECT value FROM settings WHERE key = ?", name).Scan(&raw)
	used := int64(0)
	if parts := strings.SplitN(raw, ":", 2); len(parts) == 2 && parts[0] == month {
		n, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil || n < 0 {
			return false
		}
		used = n
	}
	if used+units > limit {
		return false
	}
	_, err := q.ExecContext(ctx, `
		INSERT INTO settings (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		name, month+":"+strconv.FormatInt(used+units, 10))
	return err == nil
}

// SpecialistModels returns translation/summarization rows in
// model_id order like listSpecialists (enabled filtered by the
// caller so the panel can show disabled rows too — here only
// enabled matter, but the row set is the same table).
func (DBStore) SpecialistModels(ctx context.Context) ([]SpecialistModel, error) {
	media, enabled, err := scanMediaRows(ctx, "modality IN ('translation','summarization')")
	if err != nil {
		return nil, err
	}
	out := make([]SpecialistModel, 0, len(media))
	for i, m := range media {
		out = append(out, SpecialistModel{MediaModel: m, Enabled: enabled[i], Task: m.Modality})
	}
	// Original orders by model_id.
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].ModelID < out[j-1].ModelID; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out, nil
}
