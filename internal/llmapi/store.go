package llmapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"time"

	"go.laravel.com/db"
)

// DBStore is the production Store: plain SQL over the original
// tables on the request context's connection.
type DBStore struct{}

const modelColumns = "id, platform, model_id, display_name, key_id, supports_vision, rpm_limit, rpd_limit, tpm_limit, tpd_limit, intelligence_rank, speed_rank, size_label, monthly_token_budget, context_window, supports_tools"

func scanModels(rows *sql.Rows) ([]Model, error) {
	defer rows.Close()
	var out []Model
	for rows.Next() {
		var m Model
		var keyID sql.NullInt64
		var vision sql.NullInt64
		var rpm, rpd, tpm, tpd sql.NullInt64
		var intelRank, speedRank sql.NullInt64
		var sizeLabel, budget sql.NullString
		var contextWindow, supportsTools sql.NullInt64
		if err := rows.Scan(&m.DBID, &m.Platform, &m.ModelID, &m.DisplayName, &keyID, &vision, &rpm, &rpd, &tpm, &tpd, &intelRank, &speedRank, &sizeLabel, &budget, &contextWindow, &supportsTools); err != nil {
			return nil, err
		}
		if keyID.Valid {
			m.KeyID = &keyID.Int64
		}
		m.Vision = vision.Valid && vision.Int64 != 0
		for _, pair := range []struct {
			src sql.NullInt64
			dst **int64
		}{{rpm, &m.RPMLimit}, {rpd, &m.RPDLimit}, {tpm, &m.TPMLimit}, {tpd, &m.TPDLimit}} {
			if pair.src.Valid && pair.src.Int64 > 0 {
				v := pair.src.Int64
				*pair.dst = &v
			}
		}
		m.ContextWindow = contextWindow.Int64
		m.SupportsTools = supportsTools.Valid && supportsTools.Int64 != 0
		m.IntelligenceRank = intelRank.Int64
		m.SpeedRank = speedRank.Int64
		m.SizeLabel = sizeLabel.String
		m.MonthlyTokenBudget = budget.String
		out = append(out, m)
	}
	return out, rows.Err()
}

func (DBStore) UnifiedKey(ctx context.Context) (string, error) {
	var value string
	err := db.From(ctx).QueryRowContext(ctx,
		"SELECT value FROM settings WHERE key = 'unified_api_key'").Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return value, err
}

func (DBStore) EnabledModels(ctx context.Context) ([]Model, error) {
	rows, err := db.From(ctx).QueryContext(ctx,
		"SELECT "+modelColumns+" FROM models WHERE enabled = 1 ORDER BY platform, display_name")
	if err != nil {
		return nil, err
	}
	return scanModels(rows)
}

func (DBStore) ModelByModelID(ctx context.Context, modelID string) (*Model, error) {
	rows, err := db.From(ctx).QueryContext(ctx,
		"SELECT "+modelColumns+" FROM models WHERE enabled = 1 AND model_id = ? ORDER BY id LIMIT 1", modelID)
	if err != nil {
		return nil, err
	}
	models, err := scanModels(rows)
	if err != nil || len(models) == 0 {
		return nil, err
	}
	return &models[0], nil
}

// AutoModels walks fallback_config in priority order, like the
// original's auto routing chain.
func (DBStore) AutoModels(ctx context.Context) ([]Model, error) {
	rows, err := db.From(ctx).QueryContext(ctx, `
		SELECT m.id, m.platform, m.model_id, m.display_name, m.key_id, m.supports_vision, m.rpm_limit, m.rpd_limit, m.tpm_limit, m.tpd_limit, m.intelligence_rank, m.speed_rank, m.size_label, m.monthly_token_budget, m.context_window, m.supports_tools
		FROM fallback_config f
		JOIN models m ON m.id = f.model_db_id
		WHERE f.enabled = 1 AND m.enabled = 1
		ORDER BY f.priority ASC`)
	if err != nil {
		return nil, err
	}
	return scanModels(rows)
}

// FavoriteIDs reads the owner's ★ models from settings.
func (DBStore) FavoriteIDs(ctx context.Context) ([]int64, error) {
	return FavoriteIDs(ctx, db.From(ctx))
}

// KeysFor returns the model's pinned key, or its platform's enabled
// keys, oldest first, skipping keys in cooldown for this model.
func (DBStore) KeysFor(ctx context.Context, model Model) ([]Key, error) {
	nowMs := time.Now().UnixMilli()
	cols := "k.id, k.platform, k.label, COALESCE(k.group_label,''), k.encrypted_key, k.iv, k.auth_tag, k.base_url, k.monthly_request_cap, k.monthly_token_cap, k.status, k.model_scope_json, COALESCE(k.proxy_encrypted,''), COALESCE(k.proxy_iv,''), COALESCE(k.proxy_auth_tag,'')"
	cooldown := `
		  AND NOT EXISTS (
			SELECT 1 FROM rate_limit_cooldowns c
			WHERE c.platform = k.platform AND c.model_id = ? AND c.key_id = k.id
			  AND c.expires_at_ms > ?)
		ORDER BY CASE k.status WHEN 'healthy' THEN 0 WHEN 'unknown' THEN 1 ELSE 2 END, k.id ASC`
	query := "SELECT " + cols + " FROM api_keys k WHERE k.enabled = 1 AND k.platform = ?" + cooldown
	args := []any{model.Platform, model.ModelID, nowMs}
	if model.KeyID != nil && model.Platform == "custom" {
		// Custom pool, like the original's reserveProviderCredential:
		// the bound key plus every custom key sharing its base_url
		// (several keys for one relay endpoint fail over together).
		query = "SELECT " + cols + ` FROM api_keys k
			WHERE k.enabled = 1 AND (k.id = ? OR (k.platform = 'custom'
			  AND k.base_url IS NOT NULL AND k.base_url <> ''
			  AND k.base_url = (SELECT base_url FROM api_keys WHERE id = ? AND platform = 'custom')))` + cooldown
		args = []any{*model.KeyID, *model.KeyID, model.ModelID, nowMs}
	} else if model.KeyID != nil {
		query = "SELECT " + cols + " FROM api_keys k WHERE k.enabled = 1 AND k.id = ?" + cooldown
		args = []any{*model.KeyID, model.ModelID, nowMs}
	}
	rows, err := db.From(ctx).QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Key
	for rows.Next() {
		var k Key
		var baseURL, scope sql.NullString
		if err := rows.Scan(&k.ID, &k.Platform, &k.Label, &k.GroupLabel, &k.EncryptedKey, &k.IV, &k.AuthTag, &baseURL, &k.MonthlyRequestCap, &k.MonthlyTokenCap, &k.Status, &scope, &k.ProxyEncrypted, &k.ProxyIV, &k.ProxyAuthTag); err != nil {
			return nil, err
		}
		if baseURL.Valid {
			k.BaseURL = &baseURL.String
		}
		k.ModelScope = scope.String
		if k.Status == "invalid" {
			continue
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

func (DBStore) RecordAttempt(ctx context.Context, a Attempt) {
	var errText any
	if a.Error != "" {
		errText = a.Error
	}
	// Embeddings attempts keep model_db_id/requested/served NULL,
	// as in the original (model_db_id is the chat catalog's id).
	var requested, served, modelDBID any
	if a.RequestedModel != "" {
		requested = a.RequestedModel
	}
	if a.ServedModel != "" {
		served = a.ServedModel
	}
	if a.ModelDBID != 0 {
		modelDBID = a.ModelDBID
	}
	requestType := a.RequestType
	if requestType == "" {
		requestType = "chat"
	}
	var mediaModelDBID any
	if a.MediaModelDBID != 0 {
		mediaModelDBID = a.MediaModelDBID
		// Media attempts keep model_db_id NULL, as in the
		// original's logMedia (it is the chat catalog's id).
		modelDBID = nil
	}
	var ttfb any
	if a.TTFBMs != nil {
		ttfb = *a.TTFBMs
	}
	res, _ := db.From(ctx).ExecContext(ctx, `
		INSERT INTO requests
			(platform, model_id, key_id, status, input_tokens, output_tokens,
			 latency_ms, error, requested_model, served_model, model_db_id, request_type,
			 media_model_db_id, client_ip, client_user_agent, client_agent, ttfb_ms)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.Platform, a.ModelID, a.KeyID, a.Status, a.InputTokens, a.OutputTokens,
		a.LatencyMs, errText, requested, served, modelDBID, requestType, mediaModelDBID,
		nullIfEmpty(a.ClientIP), nullIfEmpty(a.ClientUA), nullIfEmpty(a.ClientAgent), ttfb)
	if a.Status != "success" && a.Error != "" {
		LogEvent(ctx, "error", "gateway", a.Platform, a.ModelID,
			"attempt_error", a.Error)
	}
	// Per-hop trace (request_attempts), the original's
	// drill-down: one row per dispatched chat attempt, keyed to
	// the requests row just written. Before this round the
	// table stayed empty and ttfb_ms was never recorded, so the
	// speed axis of routing had no TTFB signal at all.
	if res != nil && a.Ordinal != nil {
		if requestID, err := res.LastInsertId(); err == nil {
			outcome := a.Status
			if outcome == "success" {
				outcome = "ok"
			}
			var keyOrdinal any
			if a.KeyID != nil {
				keyOrdinal = *a.KeyID
			}
			_, _ = db.From(ctx).ExecContext(ctx, `
				INSERT INTO request_attempts
					(request_id, ordinal, platform, model_id, key_ordinal,
					 outcome, start_offset_ms, duration_ms, error_summary, key_label)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				requestID, *a.Ordinal, a.Platform, a.ModelID, keyOrdinal,
				outcome, a.StartOffsetMs, a.LatencyMs, errText, nullIfEmpty(a.KeyLabel))
		}
	}
}

// KeyStats measures each key's record on one model from the
// requests log (7 days, 2-day half-life decay, canceled rows
// excluded), plus remaining rate-window headroom from
// rate_limit_usage against the model's catalog limits. It feeds
// the per-key bandit and least-remaining selection.
func (DBStore) KeyStats(ctx context.Context, model Model, keys []Key) (map[int64]KeyStats, error) {
	q := db.From(ctx)
	type acc struct{ wSucc, wFail, wOut, wLat, wTtfbSum, wTtfbCnt float64 }
	byKey := map[int64]*acc{}
	rows, err := q.QueryContext(ctx, `
		SELECT key_id,
		  CAST((julianday('now') - julianday(created_at)) AS INTEGER) AS age_days,
		  COUNT(*) AS total,
		  SUM(CASE WHEN status = 'success' THEN 1 ELSE 0 END) AS successes,
		  SUM(CASE WHEN status = 'success' THEN output_tokens ELSE 0 END) AS succ_out,
		  SUM(CASE WHEN status = 'success' THEN latency_ms ELSE 0 END) AS succ_lat,
		  SUM(CASE WHEN status = 'success' AND ttfb_ms IS NOT NULL THEN ttfb_ms ELSE 0 END) AS ttfb_sum,
		  SUM(CASE WHEN status = 'success' AND ttfb_ms IS NOT NULL THEN 1 ELSE 0 END) AS ttfb_cnt
		FROM requests
		WHERE platform = ? AND model_id = ? AND key_id IS NOT NULL
		  AND created_at >= datetime('now', '-7 days') AND status <> 'canceled'
		GROUP BY key_id, age_days`, model.Platform, model.ModelID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var keyID, ageDays, total, successes, succOut, succLat, ttfbSum, ttfbCnt int64
		if err := rows.Scan(&keyID, &ageDays, &total, &successes, &succOut, &succLat, &ttfbSum, &ttfbCnt); err != nil {
			rows.Close()
			return nil, err
		}
		w := math.Pow(0.5, math.Max(0, float64(ageDays))/2)
		a := byKey[keyID]
		if a == nil {
			a = &acc{}
			byKey[keyID] = a
		}
		a.wSucc += w * float64(successes)
		a.wFail += w * float64(total-successes)
		a.wOut += w * float64(succOut)
		a.wLat += w * float64(succLat)
		a.wTtfbSum += w * float64(ttfbSum)
		a.wTtfbCnt += w * float64(ttfbCnt)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Remaining headroom per key: 1 - binding window utilization.
	headroom := map[int64]*float64{}
	if model.RPMLimit != nil || model.RPDLimit != nil || model.TPMLimit != nil || model.TPDLimit != nil {
		nowMs := time.Now().UnixMilli()
		winRows, err := q.QueryContext(ctx, `
			SELECT key_id, kind,
			  SUM(CASE WHEN created_at_ms > ? THEN 1 ELSE 0 END) AS minute_rows,
			  COUNT(*) AS day_rows,
			  SUM(CASE WHEN created_at_ms > ? THEN tokens ELSE 0 END) AS minute_tokens,
			  COALESCE(SUM(tokens), 0) AS day_tokens
			FROM rate_limit_usage
			WHERE platform = ? AND model_id = ? AND created_at_ms > ?
			GROUP BY key_id, kind`,
			nowMs-60_000, nowMs-60_000, model.Platform, model.ModelID, nowMs-24*60*60*1000)
		if err == nil {
			pressure := map[int64]float64{}
			for winRows.Next() {
				var keyID, minuteRows, dayRows, minuteTokens, dayTokens int64
				var kind string
				if err := winRows.Scan(&keyID, &kind, &minuteRows, &dayRows, &minuteTokens, &dayTokens); err != nil {
					break
				}
				pairs := []struct {
					used  float64
					limit *int64
				}{{float64(dayRows), model.RPDLimit}, {float64(dayTokens), model.TPDLimit}}
				if kind == "tokens" {
					pairs = []struct {
						used  float64
						limit *int64
					}{{float64(minuteTokens), model.TPMLimit}, {float64(dayTokens), model.TPDLimit}}
				} else {
					pairs = []struct {
						used  float64
						limit *int64
					}{{float64(minuteRows), model.RPMLimit}, {float64(dayRows), model.RPDLimit}}
				}
				for _, pair := range pairs {
					if pair.limit != nil && *pair.limit > 0 {
						pressure[keyID] = math.Max(pressure[keyID], pair.used/float64(*pair.limit))
					}
				}
			}
			winRows.Close()
			for _, k := range keys {
				remaining := math.Max(0, 1-math.Min(1, pressure[k.ID]))
				headroom[k.ID] = &remaining
			}
		}
	}

	out := make(map[int64]KeyStats, len(keys))
	for _, k := range keys {
		var st KeyStats
		if a := byKey[k.ID]; a != nil {
			st.Successes, st.Failures = a.wSucc, a.wFail
			if a.wLat > 0 {
				st.TokPerSec = a.wOut * 1000 / a.wLat
			}
			if a.wTtfbCnt > 0 {
				ttfb := a.wTtfbSum / a.wTtfbCnt
				st.AvgTTFBMs = &ttfb
			}
		}
		st.Headroom = headroom[k.ID]
		out[k.ID] = st
	}
	return out, nil
}

// EndpointTTFBP95 is the decay-weighted p95 of successful TTFB
// for one platform over 7 days (the original's ttfb-budget
// stats, simplified to one platform bucket). samples is the raw
// count; the caller requires at least 5 before widening.
func (DBStore) EndpointTTFBP95(ctx context.Context, platform string) (float64, int, error) {
	rows, err := db.From(ctx).QueryContext(ctx, `
		SELECT ttfb_ms,
		  CAST((julianday('now') - julianday(created_at)) AS INTEGER) AS age_days
		FROM requests
		WHERE platform = ? AND status = 'success' AND ttfb_ms IS NOT NULL
		  AND created_at >= datetime('now', '-7 days')
		ORDER BY ttfb_ms ASC`, platform)
	if err != nil {
		return 0, 0, err
	}
	defer rows.Close()
	type sample struct {
		ms     float64
		weight float64
	}
	var samples []sample
	var totalWeight float64
	for rows.Next() {
		var ms, ageDays int64
		if err := rows.Scan(&ms, &ageDays); err != nil {
			return 0, 0, err
		}
		w := math.Pow(0.5, math.Max(0, float64(ageDays))/2)
		samples = append(samples, sample{float64(ms), w})
		totalWeight += w
	}
	if err := rows.Err(); err != nil || len(samples) == 0 {
		return 0, len(samples), err
	}
	target := totalWeight * 0.95
	var cumulative float64
	for _, sm := range samples {
		cumulative += sm.weight
		if cumulative >= target {
			return sm.ms, len(samples), nil
		}
	}
	return samples[len(samples)-1].ms, len(samples), nil
}

// MediaModels returns enabled media_models rows of one modality
// in failover order (priority, id), like listMediaModels.
func (DBStore) MediaModels(ctx context.Context, modality string) ([]MediaModel, error) {
	rows, err := db.From(ctx).QueryContext(ctx, `
		SELECT id, platform, model_id, display_name, modality, priority,
		       key_id, quota_label, COALESCE(meta_json, ''), endpoint_scope, source
		FROM media_models
		WHERE modality = ? AND enabled = 1
		ORDER BY priority ASC, id ASC`, modality)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MediaModel
	for rows.Next() {
		var m MediaModel
		var keyID sql.NullInt64
		if err := rows.Scan(&m.DBID, &m.Platform, &m.ModelID, &m.DisplayName, &m.Modality,
			&m.Priority, &keyID, &m.QuotaLabel, &m.MetaJSON, &m.EndpointScope, &m.Source); err != nil {
			return nil, err
		}
		if keyID.Valid {
			m.KeyID = &keyID.Int64
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// EmbeddingCatalog returns every embedding_models row, enabled or
// not, ordered by family and priority (family resolution in
// embeddings.go).
func (DBStore) EmbeddingCatalog(ctx context.Context) ([]EmbeddingModel, error) {
	rows, err := db.From(ctx).QueryContext(ctx, `
		SELECT id, family, platform, model_id, display_name, dimensions,
		       priority, enabled, key_id, input_type,
		       rpm_limit, rpd_limit, tpm_limit, tpd_limit
		FROM embedding_models
		ORDER BY family ASC, priority ASC, id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []EmbeddingModel
	for rows.Next() {
		var m EmbeddingModel
		var enabled int64
		var keyID, rpm, rpd, tpm, tpd sql.NullInt64
		var inputType sql.NullString
		if err := rows.Scan(&m.DBID, &m.Family, &m.Platform, &m.ModelID, &m.DisplayName,
			&m.Dimensions, &m.Priority, &enabled, &keyID, &inputType,
			&rpm, &rpd, &tpm, &tpd); err != nil {
			return nil, err
		}
		m.Enabled = enabled != 0
		if keyID.Valid {
			m.KeyID = &keyID.Int64
		}
		if inputType.Valid {
			m.InputType = inputType.String
		}
		for _, pair := range []struct {
			src sql.NullInt64
			dst **int64
		}{{rpm, &m.RPMLimit}, {rpd, &m.RPDLimit}, {tpm, &m.TPMLimit}, {tpd, &m.TPDLimit}} {
			if pair.src.Valid && pair.src.Int64 > 0 {
				v := pair.src.Int64
				*pair.dst = &v
			}
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// DefaultEmbeddingFamily reads settings.embeddings_default_family
// (the family model:"auto" embeddings route to).
func (DBStore) DefaultEmbeddingFamily(ctx context.Context) (string, error) {
	var value string
	err := db.From(ctx).QueryRowContext(ctx,
		"SELECT value FROM settings WHERE key = 'embeddings_default_family'").Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return value, err
}

// Cooldown parks a key for this model after a 429, in the
// original's rate_limit_cooldowns table.
func (DBStore) Cooldown(ctx context.Context, platform, modelID string, keyID int64, untilMs int64) {
	_, _ = db.From(ctx).ExecContext(ctx, `
		INSERT INTO rate_limit_cooldowns (platform, model_id, key_id, expires_at_ms, source, set_at_ms)
		VALUES (?, ?, ?, ?, 'heuristic', ?)
		ON CONFLICT(platform, model_id, key_id)
		DO UPDATE SET expires_at_ms = excluded.expires_at_ms, set_at_ms = excluded.set_at_ms`,
		platform, modelID, keyID, untilMs, time.Now().UnixMilli())
}

// MarkModelSinAcceso descarta un modelo que el provider ya no
// sirve a esta cuenta (404/403 de modelo, §54): enabled=0 en la
// fila y en fallback para que salga de auto y del picker sin
// borrar nada, y marca en settings con motivo y fecha para que
// «Revisar modelos» pueda proponer reactivarlo si vuelve.
func (DBStore) MarkModelSinAcceso(ctx context.Context, model Model, reason string) {
	q := db.From(ctx)
	if model.DBID > 0 {
		_, _ = q.ExecContext(ctx, "UPDATE models SET enabled = 0 WHERE id = ?", model.DBID)
		_, _ = q.ExecContext(ctx, "UPDATE fallback_config SET enabled = 0, disabled_by_retirement = 1 WHERE model_db_id = ? AND enabled = 1", model.DBID)
		_, _ = q.ExecContext(ctx, "UPDATE profile_models SET enabled = 0, disabled_by_retirement = 1 WHERE model_db_id = ? AND enabled = 1", model.DBID)
	} else {
		_, _ = q.ExecContext(ctx,
			"UPDATE models SET enabled = 0 WHERE platform = ? AND model_id = ?",
			model.Platform, model.ModelID)
		_, _ = q.ExecContext(ctx, `
			UPDATE fallback_config SET enabled = 0
			WHERE model_db_id IN (SELECT id FROM models WHERE platform = ? AND model_id = ?)`,
			model.Platform, model.ModelID)
	}
	// Tombstone del catálogo (§60): el retiro queda en la tabla del
	// original, no solo en settings, para que un sync de catálogo
	// no resucite el modelo sin evidencia nueva.
	_, _ = q.ExecContext(ctx, `
		INSERT INTO catalog_model_tombstones (kind, platform, model_id, source, reason)
		VALUES ('chat', ?, ?, 'gollm', ?)
		ON CONFLICT(kind, platform, model_id) DO UPDATE SET reason = excluded.reason`,
		model.Platform, model.ModelID, sinAccesoReason(reason))
	var raw string
	_ = q.QueryRowContext(ctx,
		"SELECT value FROM settings WHERE key = ?", SinAccesoSetting).Scan(&raw)
	marks := ParseSinAcceso(raw)
	marks[SinAccesoKey(model.Platform, model.ModelID)] = SinAccesoMark{
		Reason: sinAccesoReason(reason),
		At:     time.Now().UTC().Format(time.RFC3339),
	}
	encoded, err := json.Marshal(marks)
	if err != nil {
		return
	}
	_, _ = q.ExecContext(ctx, `
		INSERT INTO settings (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		SinAccesoSetting, string(encoded))
}

// TokenHarborKeys returns the enabled tokenharbor keys, oldest
// first, for the dashboard allowance widget.
func (DBStore) TokenHarborKeys(ctx context.Context) ([]Key, error) {
	return DBStore{}.PlatformKeys(ctx, "tokenharbor")
}

// PlatformKeys returns the enabled keys of one platform, oldest
// first, for the dashboard quota cards (§48).
func (DBStore) PlatformKeys(ctx context.Context, platform string) ([]Key, error) {
	rows, err := db.From(ctx).QueryContext(ctx, `
		SELECT id, platform, label, encrypted_key, iv, auth_tag, base_url,
		       COALESCE(group_label, ''), COALESCE(proxy_encrypted, ''),
		       COALESCE(proxy_iv, ''), COALESCE(proxy_auth_tag, '')
		FROM api_keys
		WHERE enabled = 1 AND platform = ?
		ORDER BY id ASC`, platform)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Key
	for rows.Next() {
		var k Key
		var baseURL, scope sql.NullString
		if err := rows.Scan(&k.ID, &k.Platform, &k.Label, &k.EncryptedKey, &k.IV, &k.AuthTag, &baseURL, &k.GroupLabel, &k.ProxyEncrypted, &k.ProxyIV, &k.ProxyAuthTag); err != nil {
			return nil, err
		}
		if baseURL.Valid {
			k.BaseURL = &baseURL.String
		}
		k.ModelScope = scope.String
		if k.Status == "invalid" {
			continue
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// SyncTokenHarbor records the live :free lineup an allowance read
// reported and seeds any new current model. Best effort: a sync
// failure must never break routing, so the error is dropped (the
// dashboard widget surfaces allowance state on its own).
func (DBStore) SyncTokenHarbor(ctx context.Context, current []string) {
	_, _ = SyncTokenHarborFreeModels(ctx, db.From(ctx), current)
}

// ProfileModels returns a profile's enabled chain in priority
// order (profile_models joined to enabled catalog rows).
func (DBStore) ProfileModels(ctx context.Context, name string) ([]Model, bool, error) {
	var profileID int64
	err := db.From(ctx).QueryRowContext(ctx,
		"SELECT id FROM profiles WHERE LOWER(name) = LOWER(?)", name).Scan(&profileID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	rows, err := db.From(ctx).QueryContext(ctx, `
		SELECT m.id, m.platform, m.model_id, m.display_name, m.key_id, m.supports_vision,
		       m.rpm_limit, m.rpd_limit, m.tpm_limit, m.tpd_limit, m.intelligence_rank, m.speed_rank, m.size_label, m.monthly_token_budget, m.context_window, m.supports_tools
		FROM profile_models pm
		JOIN models m ON m.id = pm.model_db_id
		WHERE pm.profile_id = ? AND pm.enabled = 1 AND m.enabled = 1
		ORDER BY pm.priority ASC`, profileID)
	if err != nil {
		return nil, true, err
	}
	models, err := scanModels(rows)
	return models, true, err
}

// ProfileNames lists profile names for /v1/models auto:<name>.
func (DBStore) ProfileNames(ctx context.Context) ([]string, error) {
	rows, err := db.From(ctx).QueryContext(ctx,
		"SELECT name FROM profiles ORDER BY sort_order ASC, id ASC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

// CheckQuota applies quota.go semantics over rate_limit_usage and
// key_monthly_usage. Retry-After estimates: rpm/tpm until the
// oldest row in the minute leaves it; rpd/tpd until the daily
// window rolls; monthly until next UTC month.
func (DBStore) CheckQuota(ctx context.Context, model Model, key Key, estimatedTokens int64, now time.Time) (QuotaVerdict, error) {
	q := db.From(ctx)
	nowMs := now.UnixMilli()
	minuteAgo := now.Add(-time.Minute).UnixMilli()
	dayStart := DailyWindowStart(model.Platform, now).UnixMilli()

	count := func(kind string, sinceMs int64) (int64, int64, error) {
		var used int64
		var oldest sql.NullInt64
		expr := "COUNT(*)"
		if kind == "tokens" {
			expr = "COALESCE(SUM(tokens),0)"
		}
		err := q.QueryRowContext(ctx, `
			SELECT `+expr+`, MIN(created_at_ms) FROM rate_limit_usage
			WHERE platform = ? AND model_id = ? AND key_id = ? AND kind = ?
			  AND created_at_ms > ?`,
			model.Platform, model.ModelID, key.ID, kind, sinceMs).Scan(&used, &oldest)
		return used, oldest.Int64, err
	}
	blocked := func(reason string, retryAfter int64) QuotaVerdict {
		if retryAfter < 1 {
			retryAfter = 1
		}
		return QuotaVerdict{Allowed: false, Reason: reason,
			Message: quotaMessage(model, reason, retryAfter), RetryAfterSec: retryAfter}
	}
	minuteRetry := func(oldestMs int64) int64 {
		return (oldestMs + 60000 - nowMs + 999) / 1000
	}
	dayRetry := func() int64 {
		if model.Platform == "google" {
			// Next Pacific midnight ≈ window start + 24h (23/25h on DST days).
			return int64(time.UnixMilli(dayStart).Add(24 * time.Hour).Sub(now).Seconds())
		}
		return 3600 // sliding day: estimate, oldest row unknown here
	}

	if model.RPMLimit != nil {
		used, oldest, err := count("request", minuteAgo)
		if err != nil {
			return QuotaVerdict{}, err
		}
		if used >= *model.RPMLimit {
			return blocked("rpm_limit", minuteRetry(oldest)), nil
		}
	}
	if model.RPDLimit != nil {
		used, _, err := count("request", dayStart)
		if err != nil {
			return QuotaVerdict{}, err
		}
		if used >= *model.RPDLimit {
			return blocked("rpd_limit", dayRetry()), nil
		}
	}
	if model.TPMLimit != nil {
		used, oldest, err := count("tokens", minuteAgo)
		if err != nil {
			return QuotaVerdict{}, err
		}
		if used+estimatedTokens > *model.TPMLimit {
			return blocked("tpm_limit", minuteRetry(oldest)), nil
		}
	}
	if model.TPDLimit != nil {
		used, _, err := count("tokens", dayStart)
		if err != nil {
			return QuotaVerdict{}, err
		}
		if used+estimatedTokens > *model.TPDLimit {
			return blocked("tpd_limit", dayRetry()), nil
		}
	}
	if key.MonthlyRequestCap > 0 || key.MonthlyTokenCap > 0 {
		month := now.UTC().Format("2006-01")
		var reqs, toks int64
		err := q.QueryRowContext(ctx,
			"SELECT requests, tokens FROM key_monthly_usage WHERE key_id = ? AND month = ?",
			key.ID, month).Scan(&reqs, &toks)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return QuotaVerdict{}, err
		}
		if key.MonthlyRequestCap > 0 && reqs >= key.MonthlyRequestCap {
			return blocked("monthly_request_cap", SecondsUntilNextMonth(now)), nil
		}
		if key.MonthlyTokenCap > 0 && (toks >= key.MonthlyTokenCap || toks+estimatedTokens > key.MonthlyTokenCap) {
			return blocked("monthly_token_cap", SecondsUntilNextMonth(now)), nil
		}
	}
	return QuotaVerdict{Allowed: true}, nil
}

// RecordUsage writes the original's two ledger rows for one
// successful attempt and prunes rows older than a day (the
// original prunes on a throttle; the table is small here).
func (DBStore) RecordUsage(ctx context.Context, model Model, key Key, tokens int64, now time.Time) {
	q := db.From(ctx)
	nowMs := now.UnixMilli()
	_, _ = q.ExecContext(ctx, `
		INSERT INTO rate_limit_usage (platform, model_id, key_id, kind, tokens, created_at_ms)
		VALUES (?, ?, ?, 'request', 0, ?), (?, ?, ?, 'tokens', ?, ?)`,
		model.Platform, model.ModelID, key.ID, nowMs,
		model.Platform, model.ModelID, key.ID, tokens, nowMs)
	// 48h, not 24h: google's daily window starts at Pacific
	// midnight, which on the autumn DST day is 25 hours before
	// the next one; pruning at 24h undercounted rpd/tpd then.
	_, _ = q.ExecContext(ctx,
		"DELETE FROM rate_limit_usage WHERE created_at_ms <= ?", nowMs-48*60*60*1000)
}

// ProfileChain returns a profile's chain with its routing rule
// (strategy + keyword filters), models in manual priority order.
func (DBStore) ProfileChain(ctx context.Context, name string) (ProfileChain, bool, error) {
	var chain ProfileChain
	var strategy, include, exclude sql.NullString
	err := db.From(ctx).QueryRowContext(ctx, `
		SELECT routing_strategy, include_keywords, exclude_keywords
		FROM profiles WHERE LOWER(name) = LOWER(?)`, name).
		Scan(&strategy, &include, &exclude)
	if errors.Is(err, sql.ErrNoRows) {
		return chain, false, nil
	}
	if err != nil {
		return chain, false, err
	}
	chain.Strategy = strategy.String
	chain.IncludeKeywords = include.String
	chain.ExcludeKeywords = exclude.String
	models, found, err := DBStore{}.ProfileModels(ctx, name)
	chain.Models = models
	return chain, found, err
}

// RoutingStats measures the scoring inputs for a chain from the
// original requests table, like the original's refreshStatsCache:
// last 7 days grouped by (platform, model_id, age in days),
// decay-weighted with a 2-day half-life; canceled rows excluded,
// key_scoped failures excluded from the model aggregate; speed
// from successful output tokens over latency plus mean TTFB;
// monthly tokens from the current calendar month (chat only).
// UsableKeys counts enabled keys per platform for budget pooling,
// and WindowUsedFraction is the binding rpm/rpd/tpm/tpd
// utilization over rate_limit_usage for the eligible key with the
// most headroom (nil when the model declares no window limits or
// has no enabled key).
func (DBStore) RoutingStats(ctx context.Context, models []Model) (map[int64]ModelStats, error) {
	q := db.From(ctx)
	type acc struct {
		wSucc, wFail, wOut, wLat, wTtfbSum, wTtfbCnt float64
		monthly                                      float64
	}
	byModel := map[string]*acc{}
	key := func(platform, modelID string) string { return platform + "\x00" + modelID }
	get := func(platform, modelID string) *acc {
		k := key(platform, modelID)
		if byModel[k] == nil {
			byModel[k] = &acc{}
		}
		return byModel[k]
	}
	rows, err := q.QueryContext(ctx, `
		SELECT platform, model_id,
		  CAST((julianday('now') - julianday(created_at)) AS INTEGER) AS age_days,
		  COUNT(*) AS total,
		  SUM(CASE WHEN status = 'success' THEN 1 ELSE 0 END) AS successes,
		  SUM(CASE WHEN status <> 'success' AND failure_attribution = 'key_scoped' THEN 1 ELSE 0 END) AS key_scoped,
		  SUM(CASE WHEN status = 'success' THEN output_tokens ELSE 0 END) AS succ_out,
		  SUM(CASE WHEN status = 'success' THEN latency_ms ELSE 0 END) AS succ_lat,
		  SUM(CASE WHEN status = 'success' AND ttfb_ms IS NOT NULL THEN ttfb_ms ELSE 0 END) AS succ_ttfb_sum,
		  SUM(CASE WHEN status = 'success' AND ttfb_ms IS NOT NULL THEN 1 ELSE 0 END) AS succ_ttfb_cnt
		FROM requests
		WHERE created_at >= datetime('now', '-7 days') AND status <> 'canceled'
		GROUP BY platform, model_id, age_days`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var platform, modelID string
		var ageDays, total, successes, keyScoped, succOut, succLat, ttfbSum, ttfbCnt int64
		if err := rows.Scan(&platform, &modelID, &ageDays, &total, &successes, &keyScoped,
			&succOut, &succLat, &ttfbSum, &ttfbCnt); err != nil {
			rows.Close()
			return nil, err
		}
		w := math.Pow(0.5, math.Max(0, float64(ageDays))/2)
		a := get(platform, modelID)
		a.wSucc += w * float64(successes)
		a.wFail += w * float64(total-successes-keyScoped)
		a.wOut += w * float64(succOut)
		a.wLat += w * float64(succLat)
		a.wTtfbSum += w * float64(ttfbSum)
		a.wTtfbCnt += w * float64(ttfbCnt)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	usageRows, err := q.QueryContext(ctx, `
		SELECT platform, model_id, COALESCE(SUM(input_tokens + output_tokens), 0)
		FROM requests
		WHERE created_at >= datetime('now', 'start of month') AND request_type = 'chat'
		GROUP BY platform, model_id`)
	if err != nil {
		return nil, err
	}
	for usageRows.Next() {
		var platform, modelID string
		var used float64
		if err := usageRows.Scan(&platform, &modelID, &used); err != nil {
			usageRows.Close()
			return nil, err
		}
		get(platform, modelID).monthly += used
	}
	usageRows.Close()
	if err := usageRows.Err(); err != nil {
		return nil, err
	}
	// Enabled keys per platform (budget pooling + window keys).
	keysByPlatform := map[string][]int64{}
	keyRows, err := q.QueryContext(ctx,
		"SELECT id, platform FROM api_keys WHERE enabled = 1 ORDER BY id")
	if err != nil {
		return nil, err
	}
	for keyRows.Next() {
		var id int64
		var platform string
		if err := keyRows.Scan(&id, &platform); err != nil {
			keyRows.Close()
			return nil, err
		}
		keysByPlatform[platform] = append(keysByPlatform[platform], id)
	}
	keyRows.Close()
	if err := keyRows.Err(); err != nil {
		return nil, err
	}
	// Rate-window usage: one pass over the last day's ledger.
	nowMs := time.Now().UnixMilli()
	type windowUsage struct{ rpm, rpd, tpm, tpd float64 }
	usage := map[string]*windowUsage{}
	winRows, err := q.QueryContext(ctx, `
		SELECT platform, model_id, key_id, kind,
		  SUM(CASE WHEN created_at_ms > ? THEN 1 ELSE 0 END) AS minute_rows,
		  COUNT(*) AS day_rows,
		  SUM(CASE WHEN created_at_ms > ? THEN tokens ELSE 0 END) AS minute_tokens,
		  COALESCE(SUM(tokens), 0) AS day_tokens
		FROM rate_limit_usage
		WHERE created_at_ms > ?
		GROUP BY platform, model_id, key_id, kind`,
		nowMs-60_000, nowMs-60_000, nowMs-24*60*60*1000)
	if err != nil {
		return nil, err
	}
	for winRows.Next() {
		var platform, modelID, kind string
		var keyID, minuteRows, dayRows, minuteTokens, dayTokens int64
		if err := winRows.Scan(&platform, &modelID, &keyID, &kind,
			&minuteRows, &dayRows, &minuteTokens, &dayTokens); err != nil {
			winRows.Close()
			return nil, err
		}
		k := platform + "\x00" + modelID + "\x00" + itoa(keyID)
		u := usage[k]
		if u == nil {
			u = &windowUsage{}
			usage[k] = u
		}
		if kind == "tokens" {
			u.tpm, u.tpd = float64(minuteTokens), float64(dayTokens)
		} else {
			u.rpm, u.rpd = float64(minuteRows), float64(dayRows)
		}
	}
	winRows.Close()
	if err := winRows.Err(); err != nil {
		return nil, err
	}

	out := make(map[int64]ModelStats, len(models))
	for _, m := range models {
		var st ModelStats
		if a := byModel[key(m.Platform, m.ModelID)]; a != nil {
			st.Successes, st.Failures = a.wSucc, a.wFail
			if a.wLat > 0 {
				st.TokPerSec = a.wOut * 1000 / a.wLat
			}
			if a.wTtfbCnt > 0 {
				ttfb := a.wTtfbSum / a.wTtfbCnt
				st.AvgTTFBMs = &ttfb
			}
			st.MonthlyUsedTokens = a.monthly
		}
		st.UsableKeys = len(keysByPlatform[m.Platform])
		if m.RPMLimit != nil || m.RPDLimit != nil || m.TPMLimit != nil || m.TPDLimit != nil {
			pool := keysByPlatform[m.Platform]
			if m.KeyID != nil {
				pool = []int64{*m.KeyID}
			}
			var best *float64
			for _, keyID := range pool {
				u := usage[m.Platform+"\x00"+m.ModelID+"\x00"+itoa(keyID)]
				pressure := 0.0
				if u != nil {
					for _, pair := range []struct {
						used  float64
						limit *int64
					}{{u.rpm, m.RPMLimit}, {u.rpd, m.RPDLimit}, {u.tpm, m.TPMLimit}, {u.tpd, m.TPDLimit}} {
						if pair.limit != nil && *pair.limit > 0 {
							pressure = math.Max(pressure, pair.used/float64(*pair.limit))
						}
					}
				}
				if best == nil || pressure < *best {
					v := math.Min(1, pressure)
					best = &v
				}
			}
			st.WindowUsedFraction = best
		}
		out[m.DBID] = st
	}
	return out, nil
}

func itoa(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// ModelEgress lee la fila model_egress del original (§64).
func (DBStore) ModelEgress(ctx context.Context, modelDBID int64) (ModelEgressRow, error) {
	var row ModelEgressRow
	err := db.From(ctx).QueryRowContext(ctx, `
		SELECT mode, COALESCE(proxy_encrypted,''), COALESCE(proxy_iv,''),
		       COALESCE(proxy_auth_tag,'')
		FROM model_egress WHERE model_db_id = ?`, modelDBID).
		Scan(&row.Mode, &row.Encrypted, &row.IV, &row.AuthTag)
	if errors.Is(err, sql.ErrNoRows) {
		return row, nil
	}
	if err != nil {
		return row, err
	}
	row.Found = true
	return row, nil
}
