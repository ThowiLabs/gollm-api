package llmapi

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"go.laravel.com/db"
)

// Persistencia de observaciones de cuota (§58) en las tablas del
// original provider_quota_state / provider_quota_observations,
// que existían vacías: Nivel B intacto, sin tablas ni columnas
// nuevas. Todo es best-effort: un fallo de escritura nunca rompe
// el routing ni la respuesta al cliente.

func quotaObservationID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("obs-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

func quotaTimeText(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UTC().Format("2006-01-02 15:04:05")
}

// RecordQuotaObservation guarda los headers rate-limit vistos en
// una respuesta de chat: estado actual por ventana y fila de
// observación.
func (DBStore) RecordQuotaObservation(ctx context.Context, obs RateLimitObservation, status int) {
	q := db.From(ctx)
	for _, w := range obs.Windows {
		metric := w.Kind
		if w.Scope != "" {
			metric += "_" + w.Scope
		}
		var limit, remaining any
		if w.HasLimit {
			limit = w.Limit
		}
		if w.HasRemaining {
			remaining = w.Remaining
		}
		_, _ = q.ExecContext(ctx, `
			INSERT INTO provider_quota_state
			  (platform, key_id, quota_pool_key, metric, limit_value,
			   remaining_value, reset_at, reset_strategy, source,
			   confidence, notes, observed_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, 'provider_headers', 'headers', 1, ?, ?, ?)
			ON CONFLICT(platform, key_id, quota_pool_key, metric) DO UPDATE SET
			  limit_value = excluded.limit_value,
			  remaining_value = excluded.remaining_value,
			  reset_at = excluded.reset_at,
			  source = excluded.source,
			  confidence = excluded.confidence,
			  notes = excluded.notes,
			  observed_at = excluded.observed_at,
			  updated_at = excluded.updated_at`,
			obs.Platform, obs.KeyID, obs.ModelID, metric, limit, remaining,
			quotaTimeText(w.ResetAt), "headers rate-limit de la respuesta de chat",
			quotaTimeText(obs.At), quotaTimeText(obs.At))
		_, _ = q.ExecContext(ctx, `
			INSERT INTO provider_quota_observations
			  (id, platform, key_id, model_id, quota_pool_key, metric,
			   status_code, limit_value, remaining_value, reset_at,
			   reset_strategy, source, confidence, notes, observed_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'provider_headers',
			        'headers', 1, ?, ?)`,
			quotaObservationID(), obs.Platform, obs.KeyID, obs.ModelID,
			obs.ModelID, metric, status, limit, remaining,
			quotaTimeText(w.ResetAt), "headers rate-limit de la respuesta de chat",
			quotaTimeText(obs.At))
	}
}

// RecordGoogleQuotaLearned guarda lo aprendido de un 429 real de
// Google (quotaId/retryDelay) para que el skip sobreviva a un
// reinicio y la card lo pueda enseñar.
func (DBStore) RecordGoogleQuotaLearned(ctx context.Context, learned GoogleQuotaLearned) {
	q := db.From(ctx)
	notes := learned.QuotaID
	_, _ = q.ExecContext(ctx, `
		INSERT INTO provider_quota_state
		  (platform, key_id, quota_pool_key, metric, limit_value,
		   remaining_value, reset_at, reset_strategy, source,
		   confidence, notes, observed_at, updated_at)
		VALUES ('google', ?, ?, 'google_429', NULL, 0, ?, ?, 'google_429', 1, ?, ?, ?)
		ON CONFLICT(platform, key_id, quota_pool_key, metric) DO UPDATE SET
		  remaining_value = 0,
		  reset_at = excluded.reset_at,
		  reset_strategy = excluded.reset_strategy,
		  source = excluded.source,
		  notes = excluded.notes,
		  observed_at = excluded.observed_at,
		  updated_at = excluded.updated_at`,
		learned.KeyID, learned.ModelID, quotaTimeText(learned.Until),
		map[bool]string{true: "pacific_midnight", false: "retry_delay"}[learned.PerDay],
		notes, quotaTimeText(learned.At), quotaTimeText(learned.At))
	_, _ = q.ExecContext(ctx, `
		INSERT INTO provider_quota_observations
		  (id, platform, key_id, model_id, quota_pool_key, metric,
		   status_code, remaining_value, reset_at, retry_after_ms,
		   reset_strategy, source, confidence, notes, observed_at)
		VALUES (?, 'google', ?, ?, ?, 'google_429', 429, 0, ?, ?,
		        ?, 'google_429', 1, ?, ?)`,
		quotaObservationID(), learned.KeyID, learned.ModelID, learned.ModelID,
		quotaTimeText(learned.Until),
		learned.Until.Sub(learned.At).Milliseconds(),
		map[bool]string{true: "pacific_midnight", false: "retry_delay"}[learned.PerDay],
		notes, quotaTimeText(learned.At))
}

// GoogleQuotaLearnedFor lee el aprendizaje persistido de una
// key/modelo; found=false si no hay o ya venció.
func (DBStore) GoogleQuotaLearnedFor(ctx context.Context, keyID int64, modelID string) (GoogleQuotaLearned, bool) {
	var resetAt, notes, observedAt sql.NullString
	err := db.From(ctx).QueryRowContext(ctx, `
		SELECT reset_at, notes, observed_at FROM provider_quota_state
		WHERE platform = 'google' AND key_id = ? AND quota_pool_key = ?
		  AND metric = 'google_429'`, keyID, modelID).
		Scan(&resetAt, &notes, &observedAt)
	if errors.Is(err, sql.ErrNoRows) || err != nil {
		return GoogleQuotaLearned{}, false
	}
	learned := GoogleQuotaLearned{KeyID: keyID, ModelID: modelID, QuotaID: notes.String}
	if resetAt.Valid {
		learned.Until = parseQuotaTime(resetAt.String)
	}
	if observedAt.Valid {
		learned.At = parseQuotaTime(observedAt.String)
	}
	learned.PerDay = learned.Until.Sub(learned.At) > 2*time.Hour
	if learned.Until.IsZero() {
		return GoogleQuotaLearned{}, false
	}
	return learned, true
}

// LearnedQuotaState es una fila vigente de provider_quota_state
// para la card del Panel.
type LearnedQuotaState struct {
	Platform   string
	KeyID      int64
	PoolKey    string // model_id en headers/google
	Metric     string
	Limit      *int64
	Remaining  *int64
	ResetAt    time.Time
	Source     string
	Notes      string
	ObservedAt time.Time
}

// LearnedQuotaStates devuelve el estado persistido vigente de
// una plataforma (reset futuro o sin reset pero reciente).
func LearnedQuotaStates(ctx context.Context, q Querier, platform string, now time.Time) []LearnedQuotaState {
	rows, err := q.QueryContext(ctx, `
		SELECT key_id, quota_pool_key, metric, limit_value,
		       remaining_value, reset_at, source, COALESCE(notes, ''),
		       observed_at
		FROM provider_quota_state
		WHERE platform = ?
		ORDER BY key_id, quota_pool_key, metric`, platform)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []LearnedQuotaState
	for rows.Next() {
		var st LearnedQuotaState
		var limit, remaining sql.NullInt64
		var resetAt, observedAt sql.NullString
		st.Platform = platform
		if err := rows.Scan(&st.KeyID, &st.PoolKey, &st.Metric, &limit,
			&remaining, &resetAt, &st.Source, &st.Notes, &observedAt); err != nil {
			continue
		}
		if limit.Valid {
			st.Limit = &limit.Int64
		}
		if remaining.Valid {
			st.Remaining = &remaining.Int64
		}
		if resetAt.Valid {
			st.ResetAt = parseQuotaTime(resetAt.String)
		}
		if observedAt.Valid {
			st.ObservedAt = parseQuotaTime(observedAt.String)
		}
		if !st.ResetAt.IsZero() && !st.ResetAt.After(now) {
			continue
		}
		if st.ResetAt.IsZero() && now.Sub(st.ObservedAt) > 24*time.Hour {
			continue
		}
		out = append(out, st)
	}
	return out
}

func parseQuotaTime(raw string) time.Time {
	for _, layout := range []string{"2006-01-02 15:04:05", time.RFC3339} {
		if t, err := time.ParseInLocation(layout, raw, time.UTC); err == nil {
			return t
		}
	}
	return time.Time{}
}
