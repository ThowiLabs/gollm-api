package llmapi

import (
	"context"
	"encoding/json"
	"sort"
	"time"

	"go.laravel.com/db"
)

// DBStore search side (ronda C): engine rows with the dashboard's
// local order, attempt logging in the original formats, cooldowns
// with provenance, and the panel reorder. See search.go.

// SearchEngines returns every modality='search' row in effective
// order: settings.search_engine_priority (JSON map
// "platform:engineId" -> priority, the original's key) wins over
// media_models.priority, so a catalog apply cannot undo the local
// reorder. Key counts mirror listSearchEngines: custom rows count
// their bound key, platform rows count that platform's keys;
// healthy = enabled + status healthy/unknown.
func (DBStore) SearchEngines(ctx context.Context) ([]SearchEngine, error) {
	q := db.From(ctx)
	rows, err := q.QueryContext(ctx, `
		SELECT id, platform, model_id, display_name, modality, priority,
		       enabled, key_id, quota_label, COALESCE(meta_json, ''),
		       endpoint_scope, source
		FROM media_models
		WHERE modality = 'search'
		ORDER BY priority ASC, id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var engines []SearchEngine
	for rows.Next() {
		var e SearchEngine
		var enabled int64
		var keyID *int64
		var keyIDVal int64
		var keyIDValid bool
		// Scan key_id through a nullable holder.
		var rawKeyID any
		if err := rows.Scan(&e.DBID, &e.Platform, &e.ModelID, &e.DisplayName,
			&e.Modality, &e.Priority, &enabled, &rawKeyID, &e.QuotaLabel,
			&e.MetaJSON, &e.EndpointScope, &e.Source); err != nil {
			return nil, err
		}
		if rawKeyID != nil {
			switch v := rawKeyID.(type) {
			case int64:
				keyIDVal, keyIDValid = v, true
			case float64:
				keyIDVal, keyIDValid = int64(v), true
			}
		}
		if keyIDValid {
			keyID = &keyIDVal
		}
		e.KeyID = keyID
		e.Enabled = enabled != 0
		e.EffectivePriority = e.Priority
		engines = append(engines, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	overrides := map[string]int64{}
	var raw string
	if err := q.QueryRowContext(ctx,
		"SELECT value FROM settings WHERE key = 'search_engine_priority'").Scan(&raw); err == nil {
		var parsed map[string]float64
		if json.Unmarshal([]byte(raw), &parsed) == nil {
			for k, v := range parsed {
				overrides[k] = int64(v)
			}
		}
	}
	for i := range engines {
		if v, ok := overrides[engines[i].Platform+":"+engines[i].ModelID]; ok {
			engines[i].EffectivePriority = v
		}
	}
	sort.SliceStable(engines, func(i, j int) bool {
		if engines[i].EffectivePriority != engines[j].EffectivePriority {
			return engines[i].EffectivePriority < engines[j].EffectivePriority
		}
		return engines[i].DBID < engines[j].DBID
	})

	// Key counts + searches this month, like listSearchEngines.
	keyRows, err := q.QueryContext(ctx, `
		SELECT id, platform, enabled, status FROM api_keys`)
	if err != nil {
		return engines, nil
	}
	defer keyRows.Close()
	type keyInfo struct {
		id       int64
		platform string
		enabled  bool
		status   string
	}
	var keys []keyInfo
	for keyRows.Next() {
		var k keyInfo
		var enabled int64
		if err := keyRows.Scan(&k.id, &k.platform, &enabled, &k.status); err != nil {
			return engines, nil
		}
		k.enabled = enabled != 0
		keys = append(keys, k)
	}
	monthCounts := map[string]int64{}
	monthRows, err := q.QueryContext(ctx, `
		SELECT platform, engine_id, COUNT(*) FROM search_requests
		WHERE status = 'ok' AND created_at >= datetime('now', 'start of month')
		GROUP BY platform, engine_id`)
	if err == nil {
		defer monthRows.Close()
		for monthRows.Next() {
			var platform, engineID string
			var n int64
			if monthRows.Scan(&platform, &engineID, &n) == nil {
				monthCounts[platform+":"+engineID] = n
			}
		}
	}
	for i := range engines {
		e := &engines[i]
		for _, k := range keys {
			own := false
			if e.Platform == "custom" {
				own = e.KeyID != nil && k.id == *e.KeyID
			} else {
				own = k.platform == e.Platform
			}
			if !own {
				continue
			}
			e.KeyCount++
			if k.enabled && (k.status == "healthy" || k.status == "unknown") {
				e.HealthyKeyCount++
			}
		}
		e.SearchesThisMonth = monthCounts[e.Platform+":"+e.ModelID]
	}
	return engines, nil
}

// RecordSearch logs one attempt exactly like the original's
// logSearch: a search_requests row (ok|error vocabulary) plus a
// requests row with request_type='search', estimated input tokens
// and success|error status, so the key_monthly_usage trigger and
// Uso see search spend. A served search also stamps the key
// healthy (markKeyHealthyFromRequest semantics).
func (DBStore) RecordSearch(ctx context.Context, a SearchAttempt) {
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
		INSERT INTO search_requests
			(engine_id, platform, key_id, status, latency_ms, result_count, client_agent, error)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		a.EngineID, a.Platform, a.KeyID, a.Status, a.LatencyMs,
		a.ResultCount, clientAgent, errText)
	requestStatus := "error"
	if a.Status == "ok" {
		requestStatus = "success"
	}
	_, _ = q.ExecContext(ctx, `
		INSERT INTO requests
			(platform, model_id, key_id, status, input_tokens, output_tokens,
			 latency_ms, error, request_type, client_agent)
		VALUES (?, ?, ?, ?, ?, 0, ?, ?, 'search', ?)`,
		a.Platform, a.EngineID, a.KeyID, requestStatus, a.EstimatedTokens,
		a.LatencyMs, errText, clientAgent)
	if a.Status == "ok" && a.KeyID != nil {
		_, _ = q.ExecContext(ctx, `
			UPDATE api_keys
			SET last_healthy_at = datetime('now'),
			    verification_basis = 'inference_verified'
			WHERE id = ?`, *a.KeyID)
		_, _ = q.ExecContext(ctx, `
			UPDATE api_keys SET status = 'healthy', last_health_error = NULL
			WHERE id = ? AND status IN ('error', 'unknown')`, *a.KeyID)
	}
}

// CooldownSource is Cooldown with provenance ('heuristic' |
// 'credit'), like the original's setCooldown source argument.
func (DBStore) CooldownSource(ctx context.Context, platform, modelID string, keyID int64, untilMs int64, source string) {
	if source == "" {
		source = "heuristic"
	}
	_, _ = db.From(ctx).ExecContext(ctx, `
		INSERT INTO rate_limit_cooldowns (platform, model_id, key_id, expires_at_ms, source, set_at_ms)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(platform, model_id, key_id)
		DO UPDATE SET expires_at_ms = excluded.expires_at_ms,
		              source = excluded.source,
		              set_at_ms = excluded.set_at_ms`,
		platform, modelID, keyID, untilMs, source, time.Now().UnixMilli())
}

// MoveSearchEngine reorders one engine like the original's
// updateSearchEngine priority patch: renumber every engine 0..n-1
// in the new effective order into settings.search_engine_priority.
// dir<0 moves up, dir>0 down. False when already at the edge or
// the row is not a search engine.
func MoveSearchEngine(ctx context.Context, id int64, dir int) (bool, error) {
	engines, err := DBStore{}.SearchEngines(ctx)
	if err != nil {
		return false, err
	}
	idx := -1
	for i, e := range engines {
		if e.DBID == id {
			idx = i
		}
	}
	if idx < 0 {
		return false, nil
	}
	target := idx + dir
	if target < 0 || target >= len(engines) {
		return false, nil
	}
	engines[idx], engines[target] = engines[target], engines[idx]
	overrides := map[string]int64{}
	for i, e := range engines {
		overrides[e.Platform+":"+e.ModelID] = int64(i)
	}
	encoded, _ := json.Marshal(overrides)
	_, err = db.From(ctx).ExecContext(ctx, `
		INSERT INTO settings (key, value) VALUES ('search_engine_priority', ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, string(encoded))
	return err == nil, err
}

// SearchPlatformKeyCounts reports, per search platform, how many
// enabled keys exist — for the no-search guidance clause about
// keys whose engine is not installed yet.
func (DBStore) SearchPlatformKeyCounts(ctx context.Context) map[string]int64 {
	out := map[string]int64{}
	rows, err := db.From(ctx).QueryContext(ctx, `
		SELECT platform, COUNT(*) FROM api_keys WHERE enabled = 1 GROUP BY platform`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var platform string
		var n int64
		if rows.Scan(&platform, &n) == nil {
			out[platform] = n
		}
	}
	return out
}
