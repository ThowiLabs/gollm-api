package llmapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// TokenHarbor allowance (docs: tokenharbor.ai/docs/api/allowance).
//
// The free plan is a standing $0 plan: a value-based allowance for
// ":free" models on a personal rolling 7x24h window that starts at
// the first free request, refills in full at reset_at and does not
// roll over. Exhausted, :free models stop until the reset and the
// wallet is never charged; paid model ids are unaffected. The
// lineup rotates, so the current :free ids come from the allowance
// response itself, not from a hardcoded list.
//
// GET /api/cli/free-tier with the thk_... key as Bearer returns the
// figures (percentages, not amounts). It is read-only, free, does
// not consume rate limit, and may be cached 15s upstream; we cache
// 60s per key in process, which the docs call plenty.

const DefaultTokenHarborAllowanceURL = "https://tokenharbor.ai/api/cli/free-tier"

// TokenHarborAllowance is the free-tier response, contract fields
// only (other fields may appear and are ignored, per the docs).
type TokenHarborAllowance struct {
	PlanName            *string  `json:"plan_name"`
	OnPlan              bool     `json:"on_plan"`
	PlanUsedPct         int      `json:"plan_used_pct"`
	PlanExhausted       bool     `json:"plan_exhausted"`
	UsedPct             int      `json:"used_pct"`
	Exhausted           bool     `json:"exhausted"`
	FreeUnavailable     bool     `json:"free_unavailable"`
	FreeUnavailableNote string   `json:"free_unavailable_note"`
	Models              []string `json:"models"`
	ModelsEnabled       *bool    `json:"models_enabled"`
	Activated           bool     `json:"activated"`
	PeriodStartedAt     *string  `json:"period_started_at"`
	PeriodEndsAt        *string  `json:"period_ends_at"`
	ResetAt             *string  `json:"reset_at"`
}

// ResetTime parses reset_at (period_ends_at carries the same value).
func (a *TokenHarborAllowance) ResetTime() (time.Time, bool) {
	if a == nil {
		return time.Time{}, false
	}
	for _, raw := range []*string{a.ResetAt, a.PeriodEndsAt} {
		if raw == nil || *raw == "" {
			continue
		}
		if t, err := time.Parse(time.RFC3339Nano, *raw); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// FreeBlocked reports whether :free calls with this key will be
// refused right now, and why, in words fit for an error message.
// The exhausted/unavailable flags decide, not the rounded percent.
func (a *TokenHarborAllowance) FreeBlocked() (bool, string) {
	if a == nil {
		return false, ""
	}
	if a.FreeUnavailable {
		note := strings.TrimSpace(a.FreeUnavailableNote)
		if note == "" {
			note = "la allowance free de TokenHarbor no está disponible para esta cuenta"
		}
		return true, note
	}
	if a.ModelsEnabled != nil && !*a.ModelsEnabled {
		return true, "los modelos free de TokenHarbor están desactivados para esta cuenta (actívalos en Data & privacy de su dashboard)"
	}
	if a.Exhausted {
		msg := "allowance free de TokenHarbor agotada en esta ventana de 7 días"
		if reset, ok := a.ResetTime(); ok {
			msg += "; se reinicia el " + reset.Format("2006-01-02 15:04 MST") +
				" (" + reset.Format(time.RFC3339) + ")"
		}
		return true, msg
	}
	return false, ""
}

// AllowanceStatus is one key's allowance as the dashboard shows it:
// the figures, when they were read, or why they could not be read.
// The clear key never appears here.
type AllowanceStatus struct {
	KeyID     int64
	Label     string
	Allowance *TokenHarborAllowance
	FetchedAt time.Time
	Err       string
	// Transient/AuthError/Failures: una lectura fallida por red no
	// es cupo agotado ni alerta roja hasta repetirse; 401/403 sí.
	Transient bool
	AuthError bool
	Failures  int
}

type allowanceCacheEntry struct {
	allowance *TokenHarborAllowance
	err       string
	at        time.Time
	transient bool
	authError bool
	failures  int
}

// allowanceCache is process-wide because a Service is built per
// request. The cache key mixes the endpoint, the api_keys id and a
// hash of the clear key, so rotating a key never serves the old
// account's figures and tests with mock endpoints stay isolated.
var allowanceCache = struct {
	sync.Mutex
	entries map[string]allowanceCacheEntry
}{entries: map[string]allowanceCacheEntry{}}

const allowanceCacheTTL = 60 * time.Second

func (s *Service) allowanceURL() string {
	if s.AllowanceURL != "" {
		return s.AllowanceURL
	}
	return DefaultTokenHarborAllowanceURL
}

// TokenHarborAllowanceFor reads one key's allowance, cached ~60s.
// Errors degrade to Err set and Allowance nil: callers (dashboard,
// router) treat that as "unknown" and carry on, never as blocked.
func (s *Service) TokenHarborAllowanceFor(ctx context.Context, key Key) AllowanceStatus {
	status := AllowanceStatus{KeyID: key.ID, Label: key.Label}
	plain, err := s.decrypt(key)
	if err != nil || plain == "" {
		status.Err = "la key guardada no descifra"
		return status
	}
	url := s.allowanceURL()
	sum := sha256.Sum256([]byte(plain))
	cacheKey := url + "|" + fmt.Sprint(key.ID) + "|" + hex.EncodeToString(sum[:8])

	now := s.now()
	allowanceCache.Lock()
	if entry, ok := allowanceCache.entries[cacheKey]; ok && now.Sub(entry.at) < allowanceCacheTTL {
		allowanceCache.Unlock()
		status.Allowance, status.Err, status.FetchedAt = entry.allowance, entry.err, entry.at
		status.Transient, status.AuthError, status.Failures = entry.transient, entry.authError, entry.failures
		return status
	}
	allowanceCache.Unlock()

	scope := quotaFailureScope("tokenharbor", key.ID, url)
	type fetchResult struct {
		allowance *TokenHarborAllowance
		err       error
	}
	fetched, _ := retryTransient(ctx, func() (fetchResult, bool) {
		allowance, fetchErr := s.fetchAllowance(ctx, url, plain)
		return fetchResult{allowance, fetchErr},
			fetchErr != nil && IsTransientErrorText(fetchErr.Error()) &&
				!IsAuthErrorText(fetchErr.Error()) && ctx.Err() == nil
	})
	allowance, fetchErr := fetched.allowance, fetched.err
	entry := allowanceCacheEntry{allowance: allowance, at: now}
	if fetchErr != nil {
		entry.err = fetchErr.Error()
		entry.allowance = nil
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
	allowanceCache.Lock()
	allowanceCache.entries[cacheKey] = entry
	allowanceCache.Unlock()

	status.Allowance, status.Err, status.FetchedAt = entry.allowance, entry.err, entry.at
	status.Transient, status.AuthError, status.Failures = entry.transient, entry.authError, entry.failures
	return status
}

func (s *Service) fetchAllowance(ctx context.Context, url, plain string) (*TokenHarborAllowance, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+plain)
	req.Header.Set("Accept", "application/json")
	resp, err := s.clientCtx(ctx).Do(req)
	if err != nil {
		return nil, fmt.Errorf("TokenHarbor no responde: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("TokenHarbor allowance: HTTP %d %s",
			resp.StatusCode, upstreamMessage(body, resp.StatusCode))
	}
	var allowance TokenHarborAllowance
	if err := json.Unmarshal(body, &allowance); err != nil {
		return nil, fmt.Errorf("TokenHarbor allowance: respuesta no es JSON: %w", err)
	}
	// The docs promise :free ids in models, but the live endpoint
	// answered bare ids (verified 2026-12-19 against the owner's
	// account: "deepseek-v4.1-flash", no suffix). Bare ids are the
	// PAID routes, so normalize to the :free route the allowance
	// actually covers; seeding or routing the bare id could charge
	// the wallet.
	for i, id := range allowance.Models {
		id = strings.TrimSpace(id)
		if id != "" && !strings.HasSuffix(id, ":free") {
			id += ":free"
		}
		allowance.Models[i] = id
	}
	return &allowance, nil
}

// FormatCountdown renders a reset time as a legible countdown
// ("en 3 d 4 h", "en 5 h 12 min", "en 40 min") plus the absolute
// moment, for the dashboard widget.
func FormatCountdown(now, reset time.Time) string {
	d := reset.Sub(now)
	if d <= 0 {
		return "reinicio inminente (" + reset.Format("2006-01-02 15:04 MST") + ")"
	}
	days := int(d.Hours()) / 24
	hours := int(d.Hours()) % 24
	mins := int(d.Minutes()) % 60
	var rel string
	switch {
	case days > 0:
		rel = fmt.Sprintf("en %d d %d h", days, hours)
	case hours > 0:
		rel = fmt.Sprintf("en %d h %d min", hours, mins)
	default:
		rel = fmt.Sprintf("en %d min", mins)
	}
	return rel + " (" + reset.Format("2006-01-02 15:04 MST") + ")"
}
