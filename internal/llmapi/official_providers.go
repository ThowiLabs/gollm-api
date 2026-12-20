package llmapi

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Providers oficiales del dueño (PROYECTO.md §48): Numes.ai, XKiro
// y NagaAI entraron primero como endpoints custom y ahora son
// plataformas del catálogo, como TokenHarbor/Google. XKiro ya
// estaba en el registro del original; Numes y Naga se añaden.
// Al arrancar, EnsureOfficialProviders transiciona las keys y
// modelos custom de esos endpoints a la plataforma oficial sin
// perder keys cifradas, modelos importados, favoritos ni orden.
//
// Cuota por API, verificada en docs oficiales 2026-12-19:
//   - XKiro: GET https://api.xkiro.com/v1/usage con la misma key,
//     gratis y sin consumir rate limit. free_tokens trae
//     used_today/limit_per_day/remaining (reset 00:00 UTC).
//   - Numes: GET https://api.numes.ai/api/v1/key con key de
//     inferencia: limit, limit_remaining, limit_reset y usage
//     diario/semanal/mensual en la moneda de la key. El saldo de
//     cuenta (GET /credits) exige key de gestión, no se usa.
//   - NagaAI: saldo y actividad (GET /v1/account/balance y
//     /v1/account/activity) exigen provisioning key, distinta de
//     la key de inferencia guardada; con la key normal no hay
//     cuota consultable. Los modelos :free comparten límite de
//     cuenta 10/min y 100/día (docs de límites), así que la card
//     estima en local desde rate_limit_usage, como Google.

type officialProvider struct {
	Platform string
	BaseURL  string
}

var officialProviders = []officialProvider{
	{"numes", "https://api.numes.ai/api/v1"},
	{"xkiro", "https://api.xkiro.com/v1"},
	{"naga", "https://api.naga.ac/v1"},
	{CommandCodePlatform, CommandCodeProviderBase},
}

func normalizeBaseURL(raw string) string {
	return strings.ToLower(strings.TrimRight(strings.TrimSpace(raw), "/"))
}

func tableExists(ctx context.Context, q Querier, table string) bool {
	var name string
	err := q.QueryRowContext(ctx,
		"SELECT name FROM sqlite_master WHERE type = 'table' AND name = ?", table).Scan(&name)
	return err == nil
}

// EnsureOfficialProviders moves custom keys/models bound to a
// known official endpoint onto that platform. Idempotent: with
// nothing custom left it is a few indexed lookups. Returns how
// many keys transitioned. No new tables or columns: platform is
// a plain string in the original schema, so Level B equality is
// untouched.
func EnsureOfficialProviders(ctx context.Context, q Querier) (int, error) {
	transitioned := 0
	for _, p := range officialProviders {
		n, err := transitionOfficialProvider(ctx, q, p)
		if err != nil {
			return transitioned, err
		}
		transitioned += n
	}
	return transitioned, nil
}

func transitionOfficialProvider(ctx context.Context, q Querier, p officialProvider) (int, error) {
	rows, err := q.QueryContext(ctx,
		"SELECT id, COALESCE(base_url, '') FROM api_keys WHERE platform = 'custom'")
	if err != nil {
		return 0, err
	}
	var keyIDs []int64
	for rows.Next() {
		var id int64
		var base string
		if err := rows.Scan(&id, &base); err != nil {
			rows.Close()
			return 0, err
		}
		if normalizeBaseURL(base) == normalizeBaseURL(p.BaseURL) {
			keyIDs = append(keyIDs, id)
		}
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	if len(keyIDs) == 0 {
		return 0, nil
	}
	in := make([]string, len(keyIDs))
	args := make([]any, len(keyIDs))
	for i, id := range keyIDs {
		in[i] = "?"
		args[i] = id
	}
	inList := "(" + strings.Join(in, ",") + ")"

	// Modelos importados del endpoint: pasan a la plataforma
	// oficial sin key_id (pool de keys de la plataforma) y sin
	// endpoint_scope. Si ya existe la fila oficial sembrada del
	// mismo modelo, se fusiona conservando orden y favoritos.
	modelRows, err := q.QueryContext(ctx,
		"SELECT id, model_id, enabled FROM models WHERE platform = 'custom' AND (key_id IN "+inList+" OR endpoint_scope = ?)",
		append(append([]any{}, args...), p.BaseURL)...)
	if err != nil {
		return 0, err
	}
	type modelRow struct {
		id      int64
		modelID string
		enabled int64
	}
	var models []modelRow
	for modelRows.Next() {
		var m modelRow
		if err := modelRows.Scan(&m.id, &m.modelID, &m.enabled); err != nil {
			modelRows.Close()
			return 0, err
		}
		models = append(models, m)
	}
	if err := modelRows.Close(); err != nil {
		return 0, err
	}
	for _, m := range models {
		var existing int64
		err := q.QueryRowContext(ctx,
			"SELECT id FROM models WHERE platform = ? AND model_id = ? AND endpoint_scope = ''",
			p.Platform, m.modelID).Scan(&existing)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			if _, err := q.ExecContext(ctx,
				"UPDATE models SET platform = ?, endpoint_scope = '', key_id = NULL WHERE id = ?",
				p.Platform, m.id); err != nil {
				return 0, err
			}
		case err != nil:
			return 0, err
		default:
			if err := mergeModelRow(ctx, q, m.id, existing, m.enabled); err != nil {
				return 0, err
			}
		}
	}

	// Historial y contadores de esas keys: misma plataforma
	// oficial, para que Uso y las estimaciones locales cuadren.
	// Los cooldowns son transitorios y su PK chocaría: fuera.
	for _, table := range []string{
		"requests", "rate_limit_usage",
		"provider_quota_state", "provider_quota_observations",
		"model_probe_status", "search_requests", "decision_requests",
		"response_cache",
	} {
		if !tableExists(ctx, q, table) {
			continue
		}
		if _, err := q.ExecContext(ctx,
			"UPDATE "+table+" SET platform = ? WHERE platform = 'custom' AND key_id IN "+inList,
			append([]any{p.Platform}, args...)...); err != nil {
			return 0, err
		}
	}
	// request_attempts no guarda key_id, solo el ordinal del
	// intento: sus filas custom de estos modelos son del endpoint.
	if tableExists(ctx, q, "request_attempts") && len(models) > 0 {
		ph := make([]string, len(models))
		margs := []any{p.Platform}
		for i, m := range models {
			ph[i] = "?"
			margs = append(margs, m.modelID)
		}
		if _, err := q.ExecContext(ctx,
			"UPDATE request_attempts SET platform = ? WHERE platform = 'custom' AND model_id IN ("+
				strings.Join(ph, ",")+")", margs...); err != nil {
			return 0, err
		}
	}
	if tableExists(ctx, q, "rate_limit_cooldowns") {
		if _, err := q.ExecContext(ctx,
			"DELETE FROM rate_limit_cooldowns WHERE platform = 'custom' AND key_id IN "+inList,
			args...); err != nil {
			return 0, err
		}
	}
	// Media/embeddings atados a esas keys, si los hubiera.
	for _, table := range []string{"media_models", "embedding_models"} {
		if !tableExists(ctx, q, table) {
			continue
		}
		if _, err := q.ExecContext(ctx,
			"UPDATE "+table+" SET platform = ?, key_id = NULL WHERE platform = 'custom' AND key_id IN "+inList,
			append([]any{p.Platform}, args...)...); err != nil {
			// Duplicado oficial ya presente: la fila custom sobra.
			if _, derr := q.ExecContext(ctx,
				"DELETE FROM "+table+" WHERE platform = 'custom' AND key_id IN "+inList,
				args...); derr != nil {
				return 0, derr
			}
		}
		if table == "media_models" {
			_, _ = q.ExecContext(ctx,
				"UPDATE media_models SET endpoint_scope = '' WHERE platform = ?", p.Platform)
		}
	}

	if _, err := q.ExecContext(ctx,
		"UPDATE api_keys SET platform = ?, base_url = NULL, group_label = NULL WHERE id IN "+inList,
		append([]any{p.Platform}, args...)...); err != nil {
		return 0, err
	}
	return len(keyIDs), nil
}

// mergeModelRow folds a custom model row into the official row
// of the same model: fallback/profile order and favorites keep
// pointing at a live row, history follows, custom row goes.
func mergeModelRow(ctx context.Context, q Querier, from, into, enabled int64) error {
	if enabled != 0 {
		if _, err := q.ExecContext(ctx,
			"UPDATE models SET enabled = 1 WHERE id = ?", into); err != nil {
			return err
		}
	}
	for _, table := range []string{"fallback_config", "profile_models"} {
		if !tableExists(ctx, q, table) {
			continue
		}
		// Si la fila oficial ya está en la cadena, la custom sobra;
		// si no, hereda su posición.
		var n int64
		if err := q.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM "+table+" WHERE model_db_id = ?", into).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			if _, err := q.ExecContext(ctx,
				"DELETE FROM "+table+" WHERE model_db_id = ?", from); err != nil {
				return err
			}
		} else if _, err := q.ExecContext(ctx,
			"UPDATE "+table+" SET model_db_id = ? WHERE model_db_id = ?", into, from); err != nil {
			return err
		}
	}
	if tableExists(ctx, q, "requests") {
		if _, err := q.ExecContext(ctx,
			"UPDATE requests SET model_db_id = ? WHERE model_db_id = ?", into, from); err != nil {
			return err
		}
	}
	if ids, err := FavoriteIDs(ctx, q); err == nil {
		changed := false
		seen := map[int64]bool{}
		var out []int64
		for _, id := range ids {
			if id == from {
				id = into
				changed = true
			}
			if !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
		if changed {
			if err := saveFavoriteIDs(ctx, q, out); err != nil {
				return err
			}
		}
	}
	_, err := q.ExecContext(ctx, "DELETE FROM models WHERE id = ?", from)
	return err
}

// --- Cuota XKiro / Numes con la key guardada ---

const (
	DefaultXKiroUsageURL = "https://api.xkiro.com/v1/usage"
	DefaultNumesKeyURL   = "https://api.numes.ai/api/v1/key"
)

// XKiroUsage is GET /v1/usage, contract fields only.
type XKiroUsage struct {
	FreeTokens *struct {
		UsedToday          *int64 `json:"used_today"`
		LimitPerDay        *int64 `json:"limit_per_day"`
		Remaining          *int64 `json:"remaining"`
		BonusRemaining     *int64 `json:"bonus_remaining"`
		UsedThisMonth      *int64 `json:"used_this_month"`
		LimitPerMonth      *int64 `json:"limit_per_month"`
		RemainingThisMonth *int64 `json:"remaining_this_month"`
	} `json:"free_tokens"`
	Windows []struct {
		Kind     string  `json:"kind"`
		UsedPct  float64 `json:"used_pct"`
		ResetsAt string  `json:"resets_at"`
	} `json:"windows"`
	// Wallet verificado en vivo 2026-12-20: saldos USD como
	// string decimal junto a free_tokens.
	Wallet *struct {
		BalanceUSD          string `json:"balance_usd"`
		HeldUSD             string `json:"held_usd"`
		AvailableUSD        string `json:"available_usd"`
		AvailablePremiumUSD string `json:"available_premium_usd"`
	} `json:"wallet"`
}

// FreeExhausted reports the daily free-token allowance spent.
func (u *XKiroUsage) FreeExhausted() bool {
	return u != nil && u.FreeTokens != nil &&
		u.FreeTokens.Remaining != nil && *u.FreeTokens.Remaining <= 0
}

// NumesKeyInfo is GET /api/v1/key, contract fields only.
type NumesKeyInfo struct {
	Data struct {
		Disabled        bool     `json:"disabled"`
		Limit           *float64 `json:"limit"`
		LimitRemaining  *float64 `json:"limit_remaining"`
		LimitReset      *string  `json:"limit_reset"`
		Usage           float64  `json:"usage"`
		UsageDaily      float64  `json:"usage_daily"`
		UsageWeekly     float64  `json:"usage_weekly"`
		UsageMonthly    float64  `json:"usage_monthly"`
		BillingCurrency string   `json:"billing_currency"`
	} `json:"data"`
}

// Blocked reports whether this key cannot serve modelID now:
// disabled keys serve nothing; a spent spend-limit blocks paid
// routes, :free routes cost zero and keep working.
func (k *NumesKeyInfo) Blocked(modelID string) (bool, string) {
	if k == nil {
		return false, ""
	}
	if k.Data.Disabled {
		return true, "la key de Numes está deshabilitada en su dashboard"
	}
	if k.Data.LimitRemaining != nil && *k.Data.LimitRemaining <= 0 &&
		!strings.HasSuffix(strings.ToLower(modelID), ":free") {
		return true, "límite de gasto de la key de Numes agotado para rutas de pago"
	}
	return false, ""
}

type quotaCacheEntry struct {
	body      []byte
	err       string
	at        time.Time
	transient bool
	authError bool
	failures  int
}

var quotaCache = struct {
	sync.Mutex
	entries map[string]quotaCacheEntry
}{entries: map[string]quotaCacheEntry{}}

const quotaCacheTTL = 60 * time.Second

// fetchQuotaJSON GETs a quota endpoint with the stored key,
// cached 60s per key like the TokenHarbor allowance. Errors
// degrade to "unknown", never to blocked.
func (s *Service) fetchQuotaJSON(ctx context.Context, platform, url string, key Key, out any) string {
	return s.fetchQuotaJSONOpts(ctx, platform, url, key, quotaCacheTTL, "", out)
}

// fetchQuotaJSONTTL es fetchQuotaJSON con TTL propio (sonda
// genérica new-api, §58: su endpoint limita por IP).
func (s *Service) fetchQuotaJSONTTL(ctx context.Context, platform, url string, key Key, ttl time.Duration, out any) string {
	return s.fetchQuotaJSONOpts(ctx, platform, url, key, ttl, "", out)
}

// fetchQuotaJSONAuth manda la key en el header nombrado en vez de
// Authorization: Bearer (AI Horde usa apikey).
func (s *Service) fetchQuotaJSONAuth(ctx context.Context, platform, url string, key Key, header string, out any) string {
	return s.fetchQuotaJSONOpts(ctx, platform, url, key, quotaCacheTTL, header, out)
}

func (s *Service) fetchQuotaJSONOpts(ctx context.Context, platform, url string, key Key, ttl time.Duration, authHeader string, out any) string {
	plain, err := s.decrypt(key)
	if err != nil || plain == "" {
		return "la key guardada no descifra"
	}
	sum := sha256.Sum256([]byte(plain))
	cacheKey := platform + "|" + url + "|" + fmt.Sprint(key.ID) + "|" + hex.EncodeToString(sum[:8])
	now := s.now()
	quotaCache.Lock()
	if entry, ok := quotaCache.entries[cacheKey]; ok && now.Sub(entry.at) < ttl {
		quotaCache.Unlock()
		if entry.err != "" {
			return entry.err
		}
		if err := json.Unmarshal(entry.body, out); err != nil {
			return platform + " cuota: respuesta no es JSON"
		}
		return ""
	}
	quotaCache.Unlock()

	scope := quotaFailureScope(platform, key.ID, url)
	fetchOnce := func() quotaCacheEntry {
		entry := quotaCacheEntry{at: now}
		attemptCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(attemptCtx, http.MethodGet, url, nil)
		if err != nil {
			entry.err = err.Error()
			return entry
		}
		if authHeader != "" {
			req.Header.Set(authHeader, plain)
		} else {
			req.Header.Set("Authorization", "Bearer "+plain)
		}
		req.Header.Set("Accept", "application/json")
		if platform == CommandCodePlatform {
			// El CLI lee billing con User-Agent cli; sin él,
			// Cloudflare responde 403/1010 a lecturas solo-key.
			req.Header.Set("User-Agent", "cli")
		}
		resp, err := s.clientCtx(attemptCtx).Do(req)
		if err != nil {
			entry.err = platform + " no responde: " + err.Error()
			return entry
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			entry.err = fmt.Sprintf("%s cuota: HTTP %d %s",
				platform, resp.StatusCode, upstreamMessage(body, resp.StatusCode))
		} else {
			entry.body = body
		}
		return entry
	}
	entry, _ := retryTransient(ctx, func() (quotaCacheEntry, bool) {
		e := fetchOnce()
		return e, e.err != "" && IsTransientErrorText(e.err) &&
			!IsAuthErrorText(e.err) && ctx.Err() == nil
	})
	if entry.err != "" {
		entry.authError = IsAuthErrorText(entry.err)
		entry.transient = IsTransientErrorText(entry.err) && !entry.authError
		if entry.transient {
			entry.err = transientMessage(entry.err)
			entry.failures = RecordQuotaTransientFailure(scope)
		} else {
			ResetQuotaTransientFailure(scope)
		}
	} else {
		ResetQuotaTransientFailure(scope)
	}
	quotaCache.Lock()
	quotaCache.entries[cacheKey] = entry
	quotaCache.Unlock()
	if entry.err != "" {
		return entry.err
	}
	if err := json.Unmarshal(entry.body, out); err != nil {
		return platform + " cuota: respuesta no es JSON"
	}
	return ""
}

// XKiroUsageFor reads one key's usage; Err set means unknown.
func (s *Service) XKiroUsageFor(ctx context.Context, key Key) (*XKiroUsage, string) {
	url := s.XKiroUsageURL
	if url == "" {
		url = DefaultXKiroUsageURL
	}
	var usage XKiroUsage
	if errText := s.fetchQuotaJSON(ctx, "xkiro", url, key, &usage); errText != "" {
		return nil, errText
	}
	return &usage, ""
}

// NumesKeyFor reads one key's limit/spend; Err set means unknown.
func (s *Service) NumesKeyFor(ctx context.Context, key Key) (*NumesKeyInfo, string) {
	url := s.NumesKeyURL
	if url == "" {
		url = DefaultNumesKeyURL
	}
	var info NumesKeyInfo
	if errText := s.fetchQuotaJSON(ctx, "numes", url, key, &info); errText != "" {
		return nil, errText
	}
	return &info, ""
}

// NagaUsageEstimate is the local free-limit estimate: NagaAI
// only exposes balance/activity to a provisioning key, so with
// the inference key stored here the card counts what GoLLM-API
// itself sent today (UTC) against the documented shared free
// limit, 10/min and 100/day per account.
type NagaUsageEstimate struct {
	Keys           int64
	UsedToday      int64
	LimitPerDay    int64
	UsedMinute     int64
	LimitPerMinute int64
	ResetAt        time.Time
}

func NagaUsage(ctx context.Context, q Querier, now time.Time) (NagaUsageEstimate, error) {
	est := NagaUsageEstimate{LimitPerDay: 100, LimitPerMinute: 10}
	if err := q.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM api_keys WHERE platform = 'naga' AND enabled = 1").
		Scan(&est.Keys); err != nil {
		return est, err
	}
	dayStart := time.Date(now.UTC().Year(), now.UTC().Month(), now.UTC().Day(),
		0, 0, 0, 0, time.UTC)
	est.ResetAt = dayStart.Add(24 * time.Hour)
	if est.Keys == 0 {
		return est, nil
	}
	err := q.QueryRowContext(ctx, `
		SELECT
		  COALESCE((SELECT COUNT(*) FROM rate_limit_usage
		    WHERE platform = 'naga' AND kind = 'request' AND created_at_ms > ?), 0),
		  COALESCE((SELECT COUNT(*) FROM rate_limit_usage
		    WHERE platform = 'naga' AND kind = 'request' AND created_at_ms > ?), 0)`,
		dayStart.UnixMilli(), now.Add(-time.Minute).UnixMilli()).
		Scan(&est.UsedToday, &est.UsedMinute)
	return est, err
}
