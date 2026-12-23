package llmapi

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"go.laravel.com/db"

	"app/internal/freellmdb"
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

	var rawDisabled, rawProviders string
	_ = q.QueryRowContext(ctx,
		"SELECT value FROM settings WHERE key = ?", SearchEngineDisabledSetting).Scan(&rawDisabled)
	_ = q.QueryRowContext(ctx,
		"SELECT value FROM settings WHERE key = ?", DisabledProvidersSetting).Scan(&rawProviders)
	engines = mergeIncludedEngines(engines, ParseDisabledProviders(rawDisabled), ParseDisabledProviders(rawProviders))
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

// mergeIncludedEngines anade el motor por defecto de cada
// plataforma del original sin fila media_models y marca los
// providers apagados en Claves API. En el original los motores
// llegan por el catálogo (searchEngines) y sin sync no hay
// ninguno, asi que agregar una clave no servia de nada; aqui el
// motor incluido no escribe filas en la BD compartida: si el
// catálogo o el dueño ya registraron una fila para la plataforma,
// manda la fila; el apagado de un motor incluido y el orden viven
// en settings, como el orden del original.
// IncludedSearchEngines devuelve los 10 motores por defecto sin
// filas ni apagados (para vistas y tests).
func IncludedSearchEngines() []SearchEngine {
	return mergeIncludedEngines(nil, nil, nil)
}

func mergeIncludedEngines(engines []SearchEngine, disabledEngines, disabledProviders map[string]bool) []SearchEngine {
	withRow := map[string]bool{}
	for _, e := range engines {
		withRow[e.Platform] = true
	}
	for i, p := range SearchPlatforms {
		if withRow[p.Platform] {
			continue
		}
		engines = append(engines, SearchEngine{
			MediaModel: MediaModel{
				Platform: p.Platform, ModelID: p.EngineID, DisplayName: p.Name,
				Modality: "search", Priority: int64(i), QuotaLabel: p.QuotaLabel,
				Source: "incluido",
			},
			Enabled:           !disabledEngines[p.Platform+":"+p.EngineID],
			EffectivePriority: int64(i),
			Included:          true,
		})
	}
	for i := range engines {
		if disabledProviders[engines[i].Platform] {
			engines[i].ProviderDisabled = true
		}
	}
	return engines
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

// SearchEngineDisabledSetting guarda en settings la lista JSON de
// motores incluidos apagados ("platform:engineId"), sin filas en
// la BD compartida. Los motores con fila usan media_models.enabled
// como el original.
const SearchEngineDisabledSetting = "gollm_search_engine_disabled"

func saveSettingList(ctx context.Context, key string, set map[string]bool) error {
	list := make([]string, 0, len(set))
	for id := range set {
		list = append(list, id)
	}
	sort.Strings(list)
	encoded, _ := json.Marshal(list)
	_, err := db.From(ctx).ExecContext(ctx,
		"INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value",
		key, string(encoded))
	return err
}

// SetSearchEngineEnabled enciende/apaga un motor: fila media_models
// si existe (como el PATCH del original), settings si es incluido.
func SetSearchEngineEnabled(ctx context.Context, platform, engineID string, enabled bool) (bool, error) {
	q := db.From(ctx)
	res, err := q.ExecContext(ctx,
		"UPDATE media_models SET enabled = ? WHERE platform = ? AND model_id = ? AND modality = 'search'",
		boolToInt(enabled), platform, engineID)
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return true, nil
	}
	info, ok := SearchPlatform(platform)
	if !ok || info.EngineID != engineID {
		return false, nil
	}
	var raw string
	_ = q.QueryRowContext(ctx, "SELECT value FROM settings WHERE key = ?",
		SearchEngineDisabledSetting).Scan(&raw)
	disabled := ParseDisabledProviders(raw)
	if enabled {
		delete(disabled, platform+":"+engineID)
	} else {
		disabled[platform+":"+engineID] = true
	}
	return true, saveSettingList(ctx, SearchEngineDisabledSetting, disabled)
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// MoveSearchEngineByKey reordena un motor (incluido, de catálogo o
// relay) escribiendo el orden efectivo completo en
// settings.search_engine_priority, como updateSearchEngine.
func MoveSearchEngineByKey(ctx context.Context, platform, engineID string, dir int) (bool, error) {
	engines, err := DBStore{}.SearchEngines(ctx)
	if err != nil {
		return false, err
	}
	idx := -1
	for i, e := range engines {
		if e.Platform == platform && e.ModelID == engineID {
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
	_, err = db.From(ctx).ExecContext(ctx,
		`INSERT INTO settings (key, value) VALUES ('search_engine_priority', ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value`, string(encoded))
	return err == nil, err
}

// CreateSearchRelay registra un relay custom de búsqueda como el
// original (POST /api/media/custom, modality 'search'): clave
// custom atada por key_id + fila media_models source='user' que
// habla la forma Tavily en POST {base_url}/search. Sin clave se
// guarda el centinela 'no-key'. Devuelve el engine id creado.
func CreateSearchRelay(ctx context.Context, name, baseURL, plainKey string) (string, error) {
	name = strings.TrimSpace(name)
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if name == "" || baseURL == "" {
		return "", fmt.Errorf("el relay necesita nombre y URL base")
	}
	if !strings.HasPrefix(baseURL, "http://") && !strings.HasPrefix(baseURL, "https://") {
		return "", fmt.Errorf("la URL base del relay debe empezar por http:// o https://")
	}
	plain := strings.TrimSpace(plainKey)
	if plain == "" {
		plain = "no-key"
	}
	engineID := searchRelaySlug(name)
	q := db.From(ctx)
	var exists int
	_ = q.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM media_models WHERE platform = 'custom' AND model_id = ? AND modality = 'search'",
		engineID).Scan(&exists)
	if exists > 0 {
		return "", fmt.Errorf("ya hay un relay con el id %s; usa otro nombre", engineID)
	}
	encrypted, iv, tag, err := freellmdb.EncryptSecret(plain)
	if err != nil {
		return "", err
	}
	res, err := q.ExecContext(ctx, `
		INSERT INTO api_keys (platform, label, group_label, encrypted_key, iv, auth_tag, status, enabled, base_url)
		VALUES ('custom', ?, ?, ?, ?, ?, 'unknown', 1, ?)`,
		name, name, encrypted, iv, tag, baseURL)
	if err != nil {
		return "", err
	}
	keyID, _ := res.LastInsertId()
	if _, err := q.ExecContext(ctx, `
		INSERT INTO media_models
			(platform, model_id, display_name, modality, priority, enabled, quota_label, key_id, source)
		VALUES ('custom', ?, ?, 'search', 0, 1, 'relay propio (forma Tavily)', ?, 'user')`,
		engineID, name, keyID); err != nil {
		return "", err
	}
	return engineID, nil
}

// DeleteSearchRelay borra la fila del relay; la clave custom se
// conserva en Claves API (puede servir a otros modelos).
func DeleteSearchRelay(ctx context.Context, engineID string) (bool, error) {
	res, err := db.From(ctx).ExecContext(ctx,
		"DELETE FROM media_models WHERE platform = 'custom' AND model_id = ? AND modality = 'search' AND source = 'user'",
		engineID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func searchRelaySlug(name string) string {
	var b strings.Builder
	lastDash := false
	for _, c := range strings.ToLower(name) {
		switch {
		case c >= 'a' && c <= 'z' || c >= '0' && c <= '9':
			b.WriteRune(c)
			lastDash = false
		default:
			if !lastDash && b.Len() > 0 {
				b.WriteByte('-')
				lastDash = true
			}
		}
	}
	slug := strings.Trim(b.String(), "-")
	if slug == "" {
		slug = "relay"
	}
	return slug + "-search"
}
