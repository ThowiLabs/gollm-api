package llmapi

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Live routing semantics ported from the original (pinned
// c40b958): services/router.ts selectKeyForModel (key selection),
// routes/proxy.ts sticky sessions, lib/fallback-loop.ts wall-clock
// retry budget + hedge abort + per-attempt silent window, and
// lib/provider-timeout.ts per-provider timeouts. Behavior, not code.
//
// What the original does NOT do: parallel hedged attempts. Its
// "hedging" is a time-budget abort — a stalled attempt is cancelled
// when the retry budget expires instead of holding the request
// hostage — plus a 60s silent-window cap that fails a dead stream
// over to the next route. Firing duplicate attempts in parallel
// would burn free-tier quota twice for one answer, which is the
// opposite of this gateway's purpose.

const (
	// FALLBACK_MAX_RETRIES in the original.
	maxFallbackAttempts = 20
	// DEFAULT_FALLBACK_TIME_BUDGET_MS / DEFAULT_ATTEMPT_SILENT_MS.
	defaultFallbackBudgetMs = 45_000
	defaultAttemptSilentMs  = 60_000
	// STANDARD_FIRST_BYTE_PATIENCE_MS: a platform declaring more
	// first-byte patience than this is exempt from the silent cap.
	standardFirstBytePatience = 60 * time.Second
	// HEDGE_BENCH_MIN_SILENT_FRACTION.
	hedgeBenchMinSilentFraction = 0.75
	stickyTTL                   = 30 * time.Minute
)

// platformChatTimeouts are the original's per-platform chat
// timeouts (providers/index.ts registrations); everything else
// rides the OpenAI-compat default of 60s. TokenHarbor is not in
// the original and takes the standard 60s.
var platformChatTimeouts = map[string]time.Duration{
	"nvidia":   180 * time.Second,
	"cheapllm": 180 * time.Second,
	"radeon":   600 * time.Second,
	"ollama":   120 * time.Second,
}

// durationSetting resolves a millisecond knob with the original's
// precedence: settings table, then env, then default. 0 disables;
// an unparseable value falls through to the next source.
func (s *Service) durationSetting(ctx context.Context, settingKey, envKey string, defaultMs int64) time.Duration {
	for _, raw := range []string{s.setting(ctx, settingKey), os.Getenv(envKey)} {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n >= 0 {
			return time.Duration(n) * time.Millisecond
		}
	}
	return time.Duration(defaultMs) * time.Millisecond
}

// rateLimitRetries: ante un 429 transitorio («Demasiadas
// solicitudes») se reintenta la MISMA key hasta N veces con
// espera (Retry-After del provider o backoff 1s,2s,4s… con tope
// 30s por espera) antes de pasar a la otra key/modelo. Solo 429:
// no quema cuota de generación (el provider rechazó sin generar)
// y la espera nunca cruza el presupuesto total de routing.
// Configurable en Ajustes (gollm_429_retries, 0 = sin reintentos);
// por defecto 10, con tope duro 10.
func (s *Service) rateLimitRetries(ctx context.Context) int {
	raw := strings.TrimSpace(s.setting(ctx, "gollm_429_retries"))
	if raw == "" {
		raw = strings.TrimSpace(os.Getenv("GOLLM_429_RETRIES"))
	}
	if raw == "" {
		return 10
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return 10
	}
	if n > 10 {
		return 10
	}
	return n
}

// rateLimitWait: espera antes del reintento n (0-based) de un 429.
// Retry-After manda; sin él, backoff exponencial desde 1s. Tope
// 30s por espera para no secuestrar el presupuesto.
// rateLimitWaitFn es sustituible en tests para no dormir de verdad.
var rateLimitWaitFn = rateLimitWait

func rateLimitWait(retryAfterSec int64, retry int) time.Duration {
	if retryAfterSec > 0 {
		wait := time.Duration(retryAfterSec) * time.Second
		if wait > 30*time.Second {
			return 30 * time.Second
		}
		return wait
	}
	wait := time.Second << uint(retry)
	if wait > 30*time.Second {
		return 30 * time.Second
	}
	return wait
}

// fallbackBudget is the wall-clock retry budget: attempts 0 and 1
// always run (a slow first failure must not make failover
// structurally impossible); from attempt 2 on, no new attempt
// starts once the budget is spent and a silent in-flight attempt
// is aborted at the deadline (the hedge abort).
func (s *Service) fallbackBudget(ctx context.Context) time.Duration {
	if s.FallbackBudget != 0 {
		if s.FallbackBudget < 0 {
			return 0
		}
		return s.FallbackBudget
	}
	return s.durationSetting(ctx, "fallback_time_budget_ms", "FALLBACK_TIME_BUDGET_MS", defaultFallbackBudgetMs)
}

// attemptSilentCap bounds how long a streaming attempt may sit
// with an open upstream stream and zero bytes before it is
// aborted as stalled and the loop fails over. Every attempt,
// including the first two.
func (s *Service) attemptSilentCap(ctx context.Context) time.Duration {
	if s.AttemptSilent != 0 {
		if s.AttemptSilent < 0 {
			return 0
		}
		return s.AttemptSilent
	}
	return s.durationSetting(ctx, "fallback_attempt_silent_ms", "FALLBACK_ATTEMPT_SILENT_MS", defaultAttemptSilentMs)
}

// endpointBudget widens the base budget for a historically slow
// endpoint, like the original's ttfb-budget.ts: with at least 5
// successful TTFB samples in 7 days whose p95 is at least half
// the base budget, the budget becomes p95 + 10s, capped at 3x
// the base so the allowance cannot ratchet up forever.
func (s *Service) endpointBudget(ctx context.Context, base time.Duration, platform string) time.Duration {
	if base <= 0 {
		return base
	}
	ts, ok := s.Store.(interface {
		EndpointTTFBP95(ctx context.Context, platform string) (p95Ms float64, samples int, err error)
	})
	if !ok {
		return base
	}
	p95, samples, err := ts.EndpointTTFBP95(ctx, platform)
	if err != nil || samples < 5 || p95 < float64(base.Milliseconds())*0.5 {
		return base
	}
	widened := time.Duration(p95)*time.Millisecond + 10*time.Second
	if widened > 3*base {
		widened = 3 * base
	}
	if widened < base {
		return base
	}
	return widened
}

// --- key selection (services/router.ts selectKeyForModel) ---

// KeyStats is one key's measured record on one model, the input
// to the per-key bandit. Headroom is the remaining fraction
// (0..1) of the binding rate window, nil when unobserved.
type KeyStats struct {
	Successes float64
	Failures  float64
	TokPerSec float64
	AvgTTFBMs *float64
	Headroom  *float64
}

// KeyStatsStore is the optional Store extension for per-key
// stats. Stores without it keep round-robin rotation.
type KeyStatsStore interface {
	KeyStats(ctx context.Context, model Model, keys []Key) (map[int64]KeyStats, error)
}

var keyRouting = struct {
	sync.Mutex
	cursor map[string]int
	// inFlight holds lease deadlines per key; a lease whose
	// stream was never finished or closed expires instead of
	// marking the key busy forever (the original prunes leases
	// by age the same way).
	inFlight map[int64][]time.Time
}{cursor: map[string]int{}, inFlight: map[int64][]time.Time{}}

// resetKeyRouting is a test hook: production state is process
// wide, like the original's roundRobinIndex map.
func resetKeyRouting() {
	keyRouting.Lock()
	defer keyRouting.Unlock()
	keyRouting.cursor = map[string]int{}
	keyRouting.inFlight = map[int64][]time.Time{}
}

func keyInFlight(keyID int64) int {
	keyRouting.Lock()
	defer keyRouting.Unlock()
	now := time.Now()
	leases := keyRouting.inFlight[keyID][:0]
	for _, deadline := range keyRouting.inFlight[keyID] {
		if deadline.After(now) {
			leases = append(leases, deadline)
		}
	}
	if len(leases) == 0 {
		delete(keyRouting.inFlight, keyID)
	} else {
		keyRouting.inFlight[keyID] = leases
	}
	return len(leases)
}

// acquireKeyLease marks a key busy for the attempt's duration
// (the original's in-flight lease). The returned release is
// idempotent; for a streaming success it runs when the stream
// finishes, not when headers arrive.
func acquireKeyLease(keyID int64) func() {
	keyRouting.Lock()
	keyRouting.inFlight[keyID] = append(keyRouting.inFlight[keyID], time.Now().Add(15*time.Minute))
	keyRouting.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			keyRouting.Lock()
			if leases := keyRouting.inFlight[keyID]; len(leases) <= 1 {
				delete(keyRouting.inFlight, keyID)
			} else {
				keyRouting.inFlight[keyID] = leases[1:]
			}
			keyRouting.Unlock()
		})
	}
}

// orderKeys ranks one model's usable keys for this request, the
// original's order: key_selection_strategy 'round-robin' walks
// the cyclic cursor; 'auto' (default) Thompson-samples a per-key
// score (0.75 reliability + 0.25 speed) when any key has data
// and rotates round-robin otherwise; 'least-remaining' layers a
// remaining-quota sort (roomiest first, unknown = 0.5) over that
// order. A key already serving another request sorts behind
// idle keys (load spreading; the original only caps concurrency
// when MAX_CONCURRENT_REQUESTS_PER_KEY is set, which left a
// burst free to pile onto one credential).
//
// Before this, keys were always tried in stored order (healthy,
// then id) and the walk stopped at the first success: with three
// healthy TokenHarbor keys, every measured request rode key 2
// and keys 3 and 4 never served one.
func (s *Service) orderKeys(ctx context.Context, model Model, keys []Key) []Key {
	if len(keys) < 2 {
		return keys
	}
	// Cursor scope: platform+model+endpoint, so two relays
	// offering the same model id do not share one rotation.
	scope := ""
	if model.Platform == "custom" && keys[0].BaseURL != nil {
		scope = *keys[0].BaseURL
	}
	rrKey := model.Platform + "|" + model.ModelID + "|" + scope
	keyRouting.Lock()
	idx := keyRouting.cursor[rrKey]
	keyRouting.cursor[rrKey] = idx + 1
	keyRouting.Unlock()

	rotated := make([]Key, len(keys))
	for i := range keys {
		rotated[i] = keys[(idx+i)%len(keys)]
	}

	strategy := strings.ToLower(strings.TrimSpace(s.setting(ctx, "key_selection_strategy")))
	ordered := rotated
	if strategy != "round-robin" {
		if ks, ok := s.Store.(KeyStatsStore); ok {
			if stats, err := ks.KeyStats(ctx, model, keys); err == nil {
				if ranked := orderKeysByScore(keys, stats, s.SampleBeta); ranked != nil {
					ordered = ranked
				}
				if strategy == "least-remaining" {
					ordered = orderKeysByHeadroom(ordered, stats)
				}
			}
		}
	}

	// Idle keys first, stable within each group.
	sort.SliceStable(ordered, func(a, b int) bool {
		return keyInFlight(ordered[a].ID) < keyInFlight(ordered[b].ID)
	})
	return ordered
}

// orderKeysByScore is the per-key bandit; nil when no key has
// recorded data, telling the caller to keep the rotation (a key
// with no data samples from the uniform prior and still gets
// traffic once any sibling has data — exploration is automatic).
func orderKeysByScore(keys []Key, stats map[int64]KeyStats, sample func(alpha, beta float64) float64) []Key {
	anyData := false
	for _, k := range keys {
		if st, ok := stats[k.ID]; ok && st.Successes+st.Failures > 0 {
			anyData = true
			break
		}
	}
	if !anyData {
		return nil
	}
	if sample == nil {
		sample = SampleBeta
	}
	type scored struct {
		key   Key
		score float64
	}
	entries := make([]scored, len(keys))
	for i, k := range keys {
		st := stats[k.ID]
		reliability := sample(st.Successes+1, st.Failures+1)
		speed := speedScore(st.TokPerSec, st.AvgTTFBMs)
		entries[i] = scored{k, 0.75*reliability + 0.25*speed}
	}
	sort.SliceStable(entries, func(a, b int) bool {
		if entries[a].score != entries[b].score {
			return entries[a].score > entries[b].score
		}
		return entries[a].key.ID < entries[b].key.ID
	})
	out := make([]Key, len(keys))
	for i, e := range entries {
		out[i] = e.key
	}
	return out
}

func orderKeysByHeadroom(ordered []Key, stats map[int64]KeyStats) []Key {
	room := make(map[int64]float64, len(ordered))
	anyObserved := false
	for _, k := range ordered {
		room[k.ID] = 0.5 // unknown quota: neutral, keeps position
		if st, ok := stats[k.ID]; ok && st.Headroom != nil {
			room[k.ID] = *st.Headroom
			anyObserved = true
		}
	}
	if !anyObserved {
		return ordered
	}
	out := append([]Key(nil), ordered...)
	sort.SliceStable(out, func(a, b int) bool {
		return room[out[a].ID] > room[out[b].ID]
	})
	return out
}

// --- sticky sessions (routes/proxy.ts) ---

type stickyEntry struct {
	modelDBID int64
	lastUsed  time.Time
}

var stickySessions = struct {
	sync.Mutex
	byKey map[string]stickyEntry
}{byKey: map[string]stickyEntry{}}

func resetStickySessions() {
	stickySessions.Lock()
	defer stickySessions.Unlock()
	stickySessions.byKey = map[string]stickyEntry{}
}

type chatMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

func chatMessages(raw []byte) []chatMessage {
	var req struct {
		Messages []chatMessage `json:"messages"`
	}
	if json.Unmarshal(raw, &req) != nil {
		return nil
	}
	return req.Messages
}

func messageText(content json.RawMessage) string {
	var text string
	if json.Unmarshal(content, &text) == nil {
		return text
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(content, &parts) == nil {
		var sb strings.Builder
		for _, p := range parts {
			sb.WriteString(p.Text)
		}
		return sb.String()
	}
	return ""
}

// sessionKey identifies a conversation the original's way: the
// session header when present, else a hash of the first user
// message. scope separates plain auto from auto:<profile> and
// model groups, as the original's strategyKey does.
func sessionKey(raw []byte, sessionID, scope string) string {
	if sessionID != "" {
		if scope != "" {
			return "hdr:" + sessionID + "::" + scope
		}
		return "hdr:" + sessionID
	}
	for _, m := range chatMessages(raw) {
		if m.Role != "user" {
			continue
		}
		text := messageText(m.Content)
		if text == "" {
			return ""
		}
		payload := text
		if scope != "" {
			payload = text + "::" + scope
		}
		sum := sha1.Sum([]byte(payload))
		return hex.EncodeToString(sum[:])
	}
	return ""
}

// stickyModel returns the model that served this conversation
// last, only once the conversation has an assistant turn (the
// first turn routes freely) and the entry is inside the TTL.
func stickyModel(raw []byte, sessionID, scope string, now time.Time) (int64, bool) {
	hasAssistant := false
	for _, m := range chatMessages(raw) {
		if m.Role == "assistant" {
			hasAssistant = true
			break
		}
	}
	if !hasAssistant {
		return 0, false
	}
	key := sessionKey(raw, sessionID, scope)
	if key == "" {
		return 0, false
	}
	stickySessions.Lock()
	defer stickySessions.Unlock()
	entry, ok := stickySessions.byKey[key]
	if !ok {
		return 0, false
	}
	if now.Sub(entry.lastUsed) > stickyTTL {
		delete(stickySessions.byKey, key)
		return 0, false
	}
	return entry.modelDBID, true
}

func setStickyModel(raw []byte, sessionID, scope string, modelDBID int64, now time.Time) {
	key := sessionKey(raw, sessionID, scope)
	if key == "" || modelDBID == 0 {
		return
	}
	stickySessions.Lock()
	defer stickySessions.Unlock()
	stickySessions.byKey[key] = stickyEntry{modelDBID: modelDBID, lastUsed: now}
	if len(stickySessions.byKey) > 500 {
		for k, e := range stickySessions.byKey {
			if now.Sub(e.lastUsed) > stickyTTL {
				delete(stickySessions.byKey, k)
			}
		}
		if len(stickySessions.byKey) > 1000 {
			keys := make([]string, 0, len(stickySessions.byKey))
			for k := range stickySessions.byKey {
				keys = append(keys, k)
			}
			sort.Slice(keys, func(a, b int) bool {
				return stickySessions.byKey[keys[a]].lastUsed.Before(stickySessions.byKey[keys[b]].lastUsed)
			})
			for _, k := range keys[:len(keys)-1000] {
				delete(stickySessions.byKey, k)
			}
		}
	}
}

// stickyFirst moves the sticky model to the front of the chain
// when it is still a candidate; failover then walks the rest in
// the routed order, so a dead sticky model costs one hop, not
// the request.
func stickyFirst(candidates []Model, modelDBID int64) []Model {
	for i, m := range candidates {
		if m.DBID == modelDBID {
			if i == 0 {
				return candidates
			}
			out := make([]Model, 0, len(candidates))
			out = append(out, m)
			out = append(out, candidates[:i]...)
			out = append(out, candidates[i+1:]...)
			return out
		}
	}
	return candidates
}
