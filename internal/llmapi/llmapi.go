// Package llmapi is gollm-api's OpenAI-compatible gateway: one
// unified sk- key in front of the provider keys stored (encrypted)
// in the original api_keys table, routing over the original models
// catalog and fallback_config order. Most providers ride the generic
// OpenAI-compatible adapter below; google and cloudflare ride their
// official OpenAI-compatible endpoints with the per-platform
// handling in native.go.
package llmapi

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"app/internal/freellmdb"
)

// Platform is one OpenAI-compatible provider endpoint.
type Platform struct {
	Name    string
	BaseURL string
	Headers map[string]string
}

// Platforms is the registry of OpenAI-compatible platforms, base
// URLs taken from the original's provider registrations
// (server/src/providers/index.ts and the per-provider files, pinned
// commit c40b958). Cohere and Zhipu ride their OpenAI-compatibility
// endpoints, as in the original. google rides Gemini's official
// OpenAI-compatible endpoint and cloudflare its account-scoped one
// (key = "account_id:token"); see native.go.
var Platforms = map[string]Platform{
	"groq":         {Name: "Groq", BaseURL: "https://api.groq.com/openai/v1"},
	"cerebras":     {Name: "Cerebras", BaseURL: "https://api.cerebras.ai/v1"},
	"nvidia":       {Name: "NVIDIA NIM", BaseURL: "https://integrate.api.nvidia.com/v1"},
	"mistral":      {Name: "Mistral", BaseURL: "https://api.mistral.ai/v1"},
	"openrouter":   {Name: "OpenRouter", BaseURL: "https://openrouter.ai/api/v1", Headers: map[string]string{"HTTP-Referer": "http://localhost:8099", "X-Title": "gollm-api"}},
	"huggingface":  {Name: "HuggingFace Router", BaseURL: "https://router.huggingface.co/v1"},
	"ollama":       {Name: "Ollama Cloud", BaseURL: "https://ollama.com/v1"},
	"kilo":         {Name: "Kilo Gateway", BaseURL: "https://api.kilo.ai/api/gateway/v1"},
	"llm7":         {Name: "LLM7", BaseURL: "https://api.llm7.io/v1"},
	"opencode":     {Name: "OpenCode Zen", BaseURL: "https://opencode.ai/zen/v1"},
	"cohere":       {Name: "Cohere", BaseURL: "https://api.cohere.ai/compatibility/v1"},
	"zhipu":        {Name: "Zhipu", BaseURL: "https://open.bigmodel.cn/api/paas/v4"},
	"pollinations": {Name: "Pollinations", BaseURL: "https://gen.pollinations.ai/v1"},
	"google":       {Name: "Google Gemini", BaseURL: "https://generativelanguage.googleapis.com/v1beta/openai"},
	// BaseURL is a template: {account} comes from the stored key.
	"cloudflare": {Name: "Cloudflare Workers AI", BaseURL: "https://api.cloudflare.com/client/v4/accounts/{account}/ai/v1"},
	// TokenHarbor is not in the original; its free models are
	// seeded by EnsureTokenHarborModels (seed.go).
	"tokenharbor": {Name: "TokenHarbor", BaseURL: "https://tokenharbor.ai/v1"},
	"custom":      {Name: "Custom (OpenAI-compatible)", BaseURL: ""},
}

// PlatformNames lists the registry for the panel's select, custom
// last.
func PlatformNames() []string {
	return []string{
		"groq", "cerebras", "mistral", "openrouter", "nvidia",
		"huggingface", "cohere", "cloudflare", "google", "ollama",
		"kilo", "llm7", "opencode", "zhipu", "pollinations", "tokenharbor", "custom",
	}
}

// Model is a catalog row as routing needs it.
type Model struct {
	DBID        int64
	Platform    string
	ModelID     string
	DisplayName string
	KeyID       *int64
	// Vision is the catalog's supports_vision: auto routing with
	// image parts only tries vision-capable models.
	Vision bool
	// Catalog rate limits; nil = unlimited (see quota.go).
	RPMLimit *int64
	RPDLimit *int64
	TPMLimit *int64
	TPDLimit *int64
	// Scoring inputs (routing.go): catalog intelligence tier/rank
	// and the monthly free-tier budget label.
	IntelligenceRank   int64
	SizeLabel          string
	MonthlyTokenBudget string
}

// Key is an api_keys row as routing needs it. The clear key is
// decrypted per attempt and never stored on this struct.
type Key struct {
	ID           int64
	Platform     string
	Label        string
	EncryptedKey string
	IV           string
	AuthTag      string
	BaseURL      *string
	// Status is api_keys.status (healthy|unknown|error|invalid).
	// Search routing only tries healthy/unknown, like the original;
	// empty (test fakes) counts as unknown.
	Status string
	// Monthly caps; 0 = unlimited (see quota.go).
	MonthlyRequestCap int64
	MonthlyTokenCap   int64
}

// Attempt is one upstream try, recorded in the original requests
// table with its status vocabulary (success/error).
type Attempt struct {
	Platform       string
	ModelID        string
	ModelDBID      int64
	KeyID          *int64
	Status         string
	InputTokens    int64
	OutputTokens   int64
	LatencyMs      int64
	Error          string
	RequestedModel string
	ServedModel    string
	// RequestType is the original requests.request_type tag:
	// 'chat' (default when empty), 'embedding', or a media
	// modality ('image'|'audio'|'transcription').
	RequestType string
	// MediaModelDBID is requests.media_model_db_id (media only).
	MediaModelDBID int64
}

// Store is what the gateway reads and writes. The production store
// runs SQL on the request context's connection; tests use a fake.
type Store interface {
	UnifiedKey(ctx context.Context) (string, error)
	EnabledModels(ctx context.Context) ([]Model, error)
	// ModelByModelID returns the enabled catalog row for an exact
	// model_id, or nil.
	ModelByModelID(ctx context.Context, modelID string) (*Model, error)
	// AutoModels returns enabled models in fallback_config priority
	// order.
	AutoModels(ctx context.Context) ([]Model, error)
	// FavoriteIDs returns the owner's favorite models.id values.
	// In auto routing favorites go first (see Chat); /v1/models
	// flags them.
	FavoriteIDs(ctx context.Context) ([]int64, error)
	// KeysFor returns enabled keys for the model (its pinned key_id,
	// else its platform's keys), skipping keys in cooldown for this
	// model.
	KeysFor(ctx context.Context, model Model) ([]Key, error)
	RecordAttempt(ctx context.Context, attempt Attempt)
	Cooldown(ctx context.Context, platform, modelID string, keyID int64, untilMs int64)
}

// Service is the gateway. Decrypt defaults to freellmdb.DecryptSecret.
type Service struct {
	Store   Store
	HTTP    *http.Client
	Decrypt func(encrypted, iv, authTag string) (string, error)
	Now     func() time.Time
	// AllowanceURL overrides the TokenHarbor free-tier endpoint
	// (tests point it at a mock). Empty means the real one.
	AllowanceURL string
	// SampleBeta draws profile-strategy reliability; nil means
	// Thompson sampling (tests inject a deterministic draw).
	SampleBeta func(alpha, beta float64) float64
	// webSearchInner marks an inner turn of the agent web-search
	// loop (websearch.go): the surface runs plain, without
	// re-entering the loop.
	webSearchInner bool
	// ChatTimeout bounds one non-streaming attempt end to end;
	// StreamHeaderTimeout bounds time to response headers on a
	// streaming attempt; StreamStallTimeout bounds silence between
	// stream bytes. Zero means the defaults below (tests shrink
	// them). Without these a hung provider ate the whole 10-minute
	// route timeout and failover never happened.
	ChatTimeout         time.Duration
	StreamHeaderTimeout time.Duration
	StreamStallTimeout  time.Duration
}

const (
	defaultChatTimeout         = 300 * time.Second
	defaultStreamHeaderTimeout = 180 * time.Second
	defaultStreamStallTimeout  = 90 * time.Second
)

func (s *Service) chatTimeout() time.Duration {
	if s.ChatTimeout > 0 {
		return s.ChatTimeout
	}
	return defaultChatTimeout
}

func (s *Service) streamHeaderTimeout() time.Duration {
	if s.StreamHeaderTimeout > 0 {
		return s.StreamHeaderTimeout
	}
	return defaultStreamHeaderTimeout
}

func (s *Service) streamStallTimeout() time.Duration {
	if s.StreamStallTimeout > 0 {
		return s.StreamStallTimeout
	}
	return defaultStreamStallTimeout
}

// benchKey cools one key down for this model after an
// account-scoped or rate-limit failure, with the same durations
// decision/search already used: 401/403 (dead key) 1h, 402 (out
// of credits) 12h, 429 the provider's Retry-After (capped at a
// day) or 60s. Before this, chat only benched 429 for a fixed
// minute: a dead or empty key was retried on every request and a
// 402 was not even retryable, so auto died on the first
// out-of-credits provider instead of failing over.
func (s *Service) benchKey(ctx context.Context, model Model, keyID int64, status int, retryAfterSec int64) {
	var dur time.Duration
	source := "heuristic"
	switch status {
	case 401, 403:
		dur = time.Hour
	case 402:
		dur = 12 * time.Hour
		source = "credit"
	case 429:
		dur = time.Minute
		if retryAfterSec > 0 {
			if retryAfterSec > 86400 {
				retryAfterSec = 86400
			}
			dur = time.Duration(retryAfterSec) * time.Second
		}
	default:
		return
	}
	until := s.now().Add(dur).UnixMilli()
	if cs, ok := s.Store.(interface {
		CooldownSource(ctx context.Context, platform, modelID string, keyID int64, untilMs int64, source string)
	}); ok {
		cs.CooldownSource(ctx, model.Platform, model.ModelID, keyID, until, source)
		return
	}
	s.Store.Cooldown(ctx, model.Platform, model.ModelID, keyID, until)
}

func (s *Service) decrypt(k Key) (string, error) {
	if s.Decrypt != nil {
		return s.Decrypt(k.EncryptedKey, k.IV, k.AuthTag)
	}
	return freellmdb.DecryptSecret(k.EncryptedKey, k.IV, k.AuthTag)
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) client() *http.Client {
	if s.HTTP != nil {
		return s.HTTP
	}
	return http.DefaultClient
}

// Authorized reports whether the bearer token is the unified key.
// The stored value is accepted as-is, so an imported freellmapi-...
// key keeps working; only generation emits sk-.
func (s *Service) Authorized(ctx context.Context, bearer string) (bool, error) {
	stored, err := s.Store.UnifiedKey(ctx)
	if err != nil {
		return false, err
	}
	if stored == "" || bearer == "" {
		return false, nil
	}
	return subtle.ConstantTimeCompare([]byte(bearer), []byte(stored)) == 1, nil
}

// ErrorBody is the OpenAI error envelope.
func ErrorBody(message, typ, code string) []byte {
	body, _ := json.Marshal(map[string]any{
		"error": map[string]any{"message": message, "type": typ, "code": code, "param": nil},
	})
	return body
}

// ModelsBody renders GET /v1/models: auto first, then the enabled
// catalog. Each model carries a favorite flag (an extra field
// OpenAI clients ignore) so clients can surface the owner's ★
// models; a model_id served by several platforms is favorite if
// any of its rows is.
func (s *Service) ModelsBody(ctx context.Context) ([]byte, error) {
	models, err := s.Store.EnabledModels(ctx)
	if err != nil {
		return nil, err
	}
	favoriteIDs, err := s.Store.FavoriteIDs(ctx)
	if err != nil {
		return nil, err
	}
	favorites := make(map[int64]bool, len(favoriteIDs))
	for _, id := range favoriteIDs {
		favorites[id] = true
	}
	favoriteByModelID := map[string]bool{}
	for _, m := range models {
		if favorites[m.DBID] {
			favoriteByModelID[m.ModelID] = true
		}
	}
	data := []map[string]any{
		{"id": "auto", "object": "model", "created": 0, "owned_by": "gollm-api", "favorite": false},
	}
	if ps, ok := s.Store.(ProfileStore); ok {
		if names, err := ps.ProfileNames(ctx); err == nil {
			for _, name := range names {
				data = append(data, map[string]any{
					"id": "auto:" + name, "object": "model", "created": 0,
					"owned_by": "gollm-api", "favorite": false,
				})
			}
		}
	}
	seen := map[string]bool{}
	for _, d := range data {
		seen[d["id"].(string)] = true
	}
	for _, m := range models {
		if seen[m.ModelID] {
			continue
		}
		seen[m.ModelID] = true
		data = append(data, map[string]any{
			"id": m.ModelID, "object": "model", "created": 0, "owned_by": m.Platform,
			"favorite": favoriteByModelID[m.ModelID],
		})
	}
	return json.Marshal(map[string]any{"object": "list", "data": data})
}

// favoritesFirst stably moves favorite models ahead of the rest,
// keeping fallback priority order inside each group. The owner's ★
// models are tried first in auto; failover then walks the whole
// chain as before.
func favoritesFirst(models []Model, favoriteIDs []int64) []Model {
	if len(favoriteIDs) == 0 {
		return models
	}
	favorites := make(map[int64]bool, len(favoriteIDs))
	for _, id := range favoriteIDs {
		favorites[id] = true
	}
	out := make([]Model, 0, len(models))
	for _, m := range models {
		if favorites[m.DBID] {
			out = append(out, m)
		}
	}
	for _, m := range models {
		if !favorites[m.DBID] {
			out = append(out, m)
		}
	}
	return out
}

type chatRequest struct {
	Model  string `json:"model"`
	Stream bool   `json:"stream"`
}

// Result is a finished chat, or the error to return. For streaming
// success Stream holds the upstream SSE body (not yet read, so the
// caller sets status and headers first) and Finish records the
// attempt once the caller has copied it out with CopyStream.
type Result struct {
	Status int
	Body   []byte
	Stream io.ReadCloser
	Finish func(inputTokens, outputTokens int64, err error)
	// Served identifies the catalog row that answered (success
	// only): the playground shows it as routing meta, like the
	// original's meta.platform / meta.model.
	Platform    string
	ServedModel string
	ModelDBID   int64
	// KeyLabel/KeyID identify the api_keys row that served, for
	// the playground meta (label only, never the key itself).
	KeyLabel string
	KeyID    int64
	// Tokens from a non-streaming answer's usage block; streaming
	// callers harvest them with CopyStream instead.
	InputTokens  int64
	OutputTokens int64
	// RetryAfterSec rides quota/allowance 429s (Retry-After header).
	RetryAfterSec int64
}

// usableKeys filters to keys that decrypt to something: a stored
// key that no longer decrypts (encryption-key mismatch) is not a
// usable key and must never make a model look routable.
func (s *Service) usableKeys(keys []Key) []Key {
	out := keys[:0:0]
	for _, k := range keys {
		if plain, err := s.decrypt(k); err == nil && plain != "" {
			out = append(out, k)
		}
	}
	return out
}

// chatOnce runs one chat completion. Failover happens only before
// the upstream accepts: once a streaming response is handed back,
// its bytes are the answer, good or truncated. Chat (websearch.go)
// wraps it with the agent web-search loop.
func (s *Service) chatOnce(ctx context.Context, raw []byte) Result {
	var req chatRequest
	if err := json.Unmarshal(raw, &req); err != nil || req.Model == "" {
		return Result{Status: 400, Body: ErrorBody("falta el campo model o el cuerpo no es JSON válido", "invalid_request_error", "invalid_model")}
	}

	var candidates []Model
	// prefetched usable keys per model DBID (auto/profile only):
	// auto only ever walks models whose provider has a usable key,
	// like the original. Favorites without a key are skipped
	// silently; a key that does not decrypt is not usable.
	var prefetched map[int64][]Key
	isAuto := req.Model == "auto" || strings.HasPrefix(req.Model, "auto:")
	if req.Model == "auto" || strings.HasPrefix(req.Model, "auto:") {
		profileName := strings.TrimSpace(strings.TrimPrefix(req.Model, "auto:"))
		if req.Model == "auto" {
			profileName = ""
		}
		if profileName != "" {
			// auto:<profile> walks that profile's chain; favorites
			// do not reorder a profile. The profile's keyword rule
			// filters candidates and its routing_strategy orders
			// them (routing.go): priority = manual order demoted
			// by the live failure penalty, presets = the original's
			// bandit scoring over measured stats.
			ps, ok := s.Store.(ProfileStore)
			if !ok {
				return Result{Status: 501, Body: ErrorBody("profiles are not available in this store", "server_error", "profiles_unavailable")}
			}
			if pcs, ok := s.Store.(ProfileChainStore); ok {
				chain, found, err := pcs.ProfileChain(ctx, profileName)
				if err != nil {
					return Result{Status: 500, Body: ErrorBody(err.Error(), "server_error", "store_error")}
				}
				if !found {
					return Result{Status: 404, Body: ErrorBody(fmt.Sprintf("el perfil %q no existe; créalo en el panel (Perfiles)", profileName), "invalid_request_error", "profile_not_found")}
				}
				candidates = FilterByKeywords(chain.Models, chain.IncludeKeywords, chain.ExcludeKeywords)
				if len(chain.Models) > 0 && len(candidates) == 0 {
					return Result{Status: 503, Body: ErrorBody(
						"ningún modelo del perfil "+profileName+" pasa su regla de keywords (include/exclude); revísala en Perfiles",
						"server_error", "profile_keywords_empty")}
				}
				var stats map[int64]ModelStats
				if _, scored := routingPresets[strings.ToLower(strings.TrimSpace(chain.Strategy))]; scored {
					// A stats failure degrades to unmeasured priors,
					// never to a failed request.
					stats, _ = pcs.RoutingStats(ctx, candidates)
				}
				now := s.now()
				candidates = OrderProfileChain(candidates, chain.Strategy, stats,
					func(id int64) float64 { return ModelPenalty(id, now) }, s.SampleBeta)
			} else {
				chain, found, err := ps.ProfileModels(ctx, profileName)
				if err != nil {
					return Result{Status: 500, Body: ErrorBody(err.Error(), "server_error", "store_error")}
				}
				if !found {
					return Result{Status: 404, Body: ErrorBody(fmt.Sprintf("el perfil %q no existe; créalo en el panel (Perfiles)", profileName), "invalid_request_error", "profile_not_found")}
				}
				candidates = chain
			}
		} else {
			auto, err := s.Store.AutoModels(ctx)
			if err != nil {
				return Result{Status: 500, Body: ErrorBody(err.Error(), "server_error", "store_error")}
			}
			favoriteIDs, err := s.Store.FavoriteIDs(ctx)
			if err != nil {
				return Result{Status: 500, Body: ErrorBody(err.Error(), "server_error", "store_error")}
			}
			candidates = favoritesFirst(auto, favoriteIDs)
		}
		prefetched = map[int64][]Key{}
		routable := candidates[:0:0]
		for _, m := range candidates {
			if _, ok := Platforms[m.Platform]; !ok {
				continue
			}
			keys, err := s.Store.KeysFor(ctx, m)
			if err != nil {
				return Result{Status: 500, Body: ErrorBody(err.Error(), "server_error", "store_error")}
			}
			if usable := s.usableKeys(keys); len(usable) > 0 {
				prefetched[m.DBID] = usable
				routable = append(routable, m)
			}
		}
		candidates = routable
		if len(candidates) == 0 {
			scope := "auto"
			if profileName != "" {
				scope = "el perfil " + profileName
			}
			return Result{Status: 503, Body: ErrorBody(
				"ningún modelo de "+scope+" tiene una API key utilizable; añade una key de algún proveedor en API Keys",
				"server_error", "no_key_available")}
		}
		if requestHasImages(raw) {
			// Vision is a preference among key-holding models, not
			// a hard filter into keyless ones: when no vision model
			// has a key, auto still answers with the providers it
			// does have (the catalog flag is not always right —
			// TokenHarbor's :free models accept images in practice).
			vision := candidates[:0:0]
			for _, m := range candidates {
				if m.Vision {
					vision = append(vision, m)
				}
			}
			if len(vision) > 0 {
				candidates = vision
			}
		}
	} else {
		model, err := s.Store.ModelByModelID(ctx, req.Model)
		if err != nil {
			return Result{Status: 500, Body: ErrorBody(err.Error(), "server_error", "store_error")}
		}
		if model == nil {
			return Result{Status: 404, Body: ErrorBody(fmt.Sprintf("el modelo %q no existe en el catálogo o está deshabilitado; revisa Modelos en el panel", req.Model), "invalid_request_error", "model_not_found")}
		}
		candidates = []Model{*model}
	}
	if len(candidates) == 0 {
		return Result{Status: 503, Body: ErrorBody("ningún modelo habilitado puede servir esta petición", "server_error", "no_model_available")}
	}

	var lastErr string
	var allowanceNote string
	var quotaNote string
	var quotaRetryAfter int64
	estimatedTokens := EstimateTokens(raw)
	tried := 0
	for _, model := range candidates {
		platform, ok := Platforms[model.Platform]
		if !ok {
			lastErr = fmt.Sprintf("platform %q has no generic adapter yet", model.Platform)
			continue
		}
		keys, ok := prefetched[model.DBID]
		if !ok {
			fetched, err := s.Store.KeysFor(ctx, model)
			if err != nil {
				return Result{Status: 500, Body: ErrorBody(err.Error(), "server_error", "store_error")}
			}
			keys = s.usableKeys(fetched)
			if len(fetched) > 0 && len(keys) == 0 && !isAuto {
				return Result{Status: 503, Body: ErrorBody(
					"la API key guardada para este modelo no descifra (¿clave de cifrado distinta?); vuelve a pegarla en API Keys",
					"server_error", "key_undecryptable")}
			}
		}
		for _, key := range keys {
			// TokenHarbor :free models ride a rolling 7-day
			// allowance: when the (cached) allowance says this
			// key is exhausted, skip it and fail over instead of
			// eating the refusal. Paid tokenharbor ids (no :free)
			// are never blocked by the free allowance, and an
			// allowance read that fails means "unknown", not
			// blocked. See tokenharbor.go.
			if model.Platform == "tokenharbor" && strings.HasSuffix(model.ModelID, ":free") {
				status := s.TokenHarborAllowanceFor(ctx, key)
				if status.Allowance != nil {
					if syncer, ok := s.Store.(interface {
						SyncTokenHarbor(ctx context.Context, current []string)
					}); ok {
						syncer.SyncTokenHarbor(ctx, status.Allowance.Models)
					}
					if blocked, why := status.Allowance.FreeBlocked(); blocked {
						allowanceNote = why
						continue
					}
				}
			}
			if qs, ok := s.Store.(QuotaStore); ok {
				verdict, err := qs.CheckQuota(ctx, model, key, estimatedTokens, s.now())
				if err != nil {
					return Result{Status: 500, Body: ErrorBody(err.Error(), "server_error", "store_error")}
				}
				if !verdict.Allowed {
					quotaNote = verdict.Message
					if quotaRetryAfter == 0 || verdict.RetryAfterSec < quotaRetryAfter {
						quotaRetryAfter = verdict.RetryAfterSec
					}
					continue
				}
			}
			tried++
			res, retryable, done := s.attempt(ctx, raw, req, model, platform, key)
			if done {
				return Result{Status: res.status, Body: res.body, Stream: res.stream, Finish: res.finish,
					Platform: model.Platform, ServedModel: model.ModelID, ModelDBID: model.DBID,
					KeyLabel: key.Label, KeyID: key.ID,
					InputTokens: res.inputTokens, OutputTokens: res.outputTokens}
			}
			lastErr = res.message
			if !retryable {
				return Result{Status: res.status, Body: res.body}
			}
		}
	}
	if tried == 0 {
		if quotaNote != "" {
			return Result{Status: 429, Body: ErrorBody(quotaNote, "rate_limit_error", "quota_exceeded"), RetryAfterSec: quotaRetryAfter}
		}
		if allowanceNote != "" {
			return Result{Status: 429, Body: ErrorBody(allowanceNote, "rate_limit_error", "tokenharbor_allowance_exhausted")}
		}
		if lastErr != "" {
			return Result{Status: 501, Body: ErrorBody(lastErr, "server_error", "platform_not_supported")}
		}
		return Result{Status: 503, Body: ErrorBody("No hay API key habilitada para este modelo. Añade una en API Keys o elige otro modelo.", "server_error", "no_key_available")}
	}
	if allowanceNote != "" {
		lastErr += "; además se saltó TokenHarbor: " + allowanceNote
	}
	if quotaNote != "" {
		lastErr += "; además se saltó por cuota: " + quotaNote
	}
	return Result{Status: 502, Body: ErrorBody("todos los proveedores fallaron: "+lastErr, "server_error", "upstream_error")}
}

type attemptResult struct {
	status       int
	body         []byte
	stream       io.ReadCloser
	finish       func(inputTokens, outputTokens int64, err error)
	message      string
	inputTokens  int64
	outputTokens int64
}

// attempt tries one key. done=true means the result is final
// (success, or a stream already started). Retryable failures fall
// through to the next key/model: 429, 401/403 (dead key), 5xx,
// timeout and network errors. A provider 400 returns as-is.
func (s *Service) attempt(ctx context.Context, raw []byte, req chatRequest, model Model, platform Platform, key Key) (attemptResult, bool, bool) {
	start := s.now()
	record := func(status string, in, out int64, errText string) {
		if status == "success" {
			if qs, ok := s.Store.(QuotaStore); ok {
				qs.RecordUsage(ctx, model, key, in+out, s.now())
			}
		}
		keyID := key.ID
		s.Store.RecordAttempt(ctx, Attempt{
			Platform: model.Platform, ModelID: model.ModelID, ModelDBID: model.DBID,
			KeyID: &keyID, Status: status, InputTokens: in, OutputTokens: out,
			LatencyMs: s.now().Sub(start).Milliseconds(), Error: errText,
			RequestedModel: req.Model, ServedModel: model.ModelID,
		})
	}

	base := platform.BaseURL
	if key.BaseURL != nil && *key.BaseURL != "" {
		base = *key.BaseURL
	}
	if base == "" {
		msg := fmt.Sprintf("custom key %d has no base_url", key.ID)
		record("error", 0, 0, msg)
		return attemptResult{status: 502, body: ErrorBody(msg, "server_error", "missing_base_url"), message: msg}, true, false
	}
	plain, err := s.decrypt(key)
	if err != nil {
		msg := "stored key cannot be decrypted (encryption key mismatch?)"
		record("error", 0, 0, msg)
		return attemptResult{status: 502, body: ErrorBody(msg, "server_error", "key_decrypt_failed"), message: msg}, true, false
	}

	// Per-platform key handling (native.go): google keys must be
	// printable ASCII; a cloudflare key is "account_id:api_token"
	// and only the token is the Bearer credential, the account
	// scopes the URL (unless a base_url override replaces it).
	bearer := plain
	switch model.Platform {
	case "google":
		if err := googleKeyError(plain); err != nil {
			record("error", 0, 0, err.Error())
			return attemptResult{status: 502, body: ErrorBody(err.Error(), "server_error", "invalid_provider_key"), message: err.Error()}, true, false
		}
	case "cloudflare":
		account, token, err := parseCloudflareKey(plain)
		if err != nil {
			record("error", 0, 0, err.Error())
			return attemptResult{status: 502, body: ErrorBody(err.Error(), "server_error", "invalid_provider_key"), message: err.Error()}, true, false
		}
		bearer = token
		base = strings.Replace(base, "{account}", account, 1)
	}

	var body []byte
	if model.Platform == "cloudflare" {
		body, err = normalizeCloudflareBody(raw, model.ModelID, req.Stream)
	} else {
		body, err = rewriteModel(raw, model.ModelID, req.Stream)
	}
	if err != nil {
		return attemptResult{status: 400, body: ErrorBody("invalid JSON body", "invalid_request_error", "invalid_json"), message: "invalid JSON"}, false, false
	}
	url := strings.TrimRight(base, "/") + "/chat/completions"
	// Per-attempt timeouts: a hung provider must fail over, not eat
	// the whole route budget. Non-streaming bounds the whole
	// attempt; streaming bounds time to headers here and silence
	// between bytes in stallReader below (a long generation that
	// keeps sending is never cut).
	reqCtx, cancel := context.WithCancel(ctx)
	var headerTimer *time.Timer
	if req.Stream {
		headerTimer = time.AfterFunc(s.streamHeaderTimeout(), cancel)
	} else {
		var timeoutCancel context.CancelFunc
		reqCtx, timeoutCancel = context.WithTimeout(ctx, s.chatTimeout())
		defer timeoutCancel()
		defer cancel()
	}
	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		record("error", 0, 0, err.Error())
		return attemptResult{status: 502, body: ErrorBody(err.Error(), "server_error", "upstream_error"), message: err.Error()}, true, false
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		httpReq.Header.Set("Authorization", "Bearer "+bearer)
	}
	for name, value := range platform.Headers {
		httpReq.Header.Set(name, value)
	}

	resp, err := s.client().Do(httpReq)
	if headerTimer != nil {
		headerTimer.Stop()
	}
	if err != nil {
		if req.Stream {
			cancel()
		}
		RecordModelFailure(model.DBID, penaltyPerFail, s.now())
		record("error", 0, 0, err.Error())
		return attemptResult{status: 502, body: ErrorBody("proveedor inalcanzable: "+err.Error(), "server_error", "upstream_error"), message: err.Error()}, true, false
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		RecordModelFailure(model.DBID, penaltyPer429, s.now())
	} else if resp.StatusCode >= 500 {
		RecordModelFailure(model.DBID, penaltyPerFail, s.now())
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		msg := upstreamMessage(errBody, resp.StatusCode)
		resp.Body.Close()
		if req.Stream {
			cancel()
		}
		record("error", 0, 0, msg)
		s.benchKey(ctx, model, key.ID, resp.StatusCode,
			parseRetryAfterSec(resp.Header.Get("Retry-After"), errBody, s.now()))
		retryable := resp.StatusCode == 429 || resp.StatusCode == 401 || resp.StatusCode == 403 ||
			resp.StatusCode == 402 || resp.StatusCode == 408 || resp.StatusCode >= 500
		if !retryable {
			if len(errBody) == 0 || !json.Valid(errBody) {
				errBody = ErrorBody(msg, "invalid_request_error", "upstream_rejected")
			}
			return attemptResult{status: resp.StatusCode, body: errBody, message: msg}, false, false
		}
		return attemptResult{status: 502, body: ErrorBody(msg, "server_error", "upstream_error"), message: msg}, true, false
	}

	if req.Stream {
		var streamBody io.ReadCloser = &stallReader{src: resp.Body, timeout: s.streamStallTimeout(), cancel: cancel}
		if model.Platform == "cloudflare" {
			streamBody = newTextifyStream(streamBody)
		}
		finish := func(in, out int64, copyErr error) {
			cancel()
			if errors.Is(copyErr, ErrClientDisconnected) {
				// The client left, not the provider: no model
				// penalty, and the row reads canceled (the
				// original's vocabulary; routing stats already
				// exclude canceled rows).
				record("canceled", in, out, "cliente desconectado")
				return
			}
			if copyErr != nil {
				RecordModelFailure(model.DBID, penaltyPerFail, s.now())
				record("error", in, out, copyErr.Error())
				return
			}
			RecordModelSuccess(model.DBID, s.now())
			record("success", in, out, "")
		}
		return attemptResult{status: 200, stream: streamBody, finish: finish}, false, true
	}

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	resp.Body.Close()
	if err != nil {
		record("error", 0, 0, err.Error())
		return attemptResult{status: 502, body: ErrorBody(err.Error(), "server_error", "upstream_error"), message: err.Error()}, true, false
	}
	if model.Platform == "cloudflare" {
		respBody = textifyScalarContent(respBody)
	}
	in, out := usageOf(respBody)
	RecordModelSuccess(model.DBID, s.now())
	record("success", in, out, "")
	return attemptResult{status: 200, body: respBody, inputTokens: in, outputTokens: out}, false, true
}

// rewriteModel swaps the requested model for the provider's
// model_id, keeping every other field (messages, tools,
// temperature, ...) untouched.
func rewriteModel(raw []byte, modelID string, stream bool) ([]byte, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	encoded, _ := json.Marshal(modelID)
	fields["model"] = encoded
	if stream {
		if _, ok := fields["stream_options"]; !ok {
			fields["stream_options"] = json.RawMessage(`{"include_usage":true}`)
		}
	}
	return json.Marshal(fields)
}

func usageOf(body []byte) (in, out int64) {
	var parsed struct {
		Usage struct {
			PromptTokens     int64 `json:"prompt_tokens"`
			CompletionTokens int64 `json:"completion_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(body, &parsed) == nil {
		return parsed.Usage.PromptTokens, parsed.Usage.CompletionTokens
	}
	return 0, 0
}

func upstreamMessage(body []byte, status int) string {
	var parsed struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &parsed) == nil && parsed.Error.Message != "" {
		return parsed.Error.Message
	}
	text := strings.TrimSpace(string(body))
	if text == "" {
		return fmt.Sprintf("upstream returned HTTP %d", status)
	}
	if len(text) > 300 {
		text = text[:300]
	}
	return text
}

// ErrClientDisconnected marks a stream copy that failed writing
// to the client (it went away), as opposed to reading from the
// provider. Finish handlers record it as canceled, never as a
// provider failure.
var ErrClientDisconnected = errors.New("cliente desconectado")

// stallReader fails a stream that goes silent: if no byte arrives
// within timeout, the attempt context is canceled (which unblocks
// the underlying read) and Read reports the stall. A stream that
// keeps sending, however long, is never cut.
type stallReader struct {
	src     io.ReadCloser
	timeout time.Duration
	cancel  context.CancelFunc
}

type stallResult struct {
	n   int
	err error
}

func (r *stallReader) Read(p []byte) (int, error) {
	if r.timeout <= 0 {
		return r.src.Read(p)
	}
	ch := make(chan stallResult, 1)
	go func() {
		n, err := r.src.Read(p)
		ch <- stallResult{n, err}
	}()
	timer := time.NewTimer(r.timeout)
	defer timer.Stop()
	select {
	case res := <-ch:
		return res.n, res.err
	case <-timer.C:
		if r.cancel != nil {
			r.cancel()
		}
		return 0, fmt.Errorf("el proveedor dejó de enviar datos durante %s", r.timeout)
	}
}

func (r *stallReader) Close() error { return r.src.Close() }

// CopyStream forwards SSE chunks as they arrive, harvesting usage
// from the final chunk when the provider sends it.
func CopyStream(src io.Reader, w io.Writer) (in, out int64, err error) {
	buf := make([]byte, 8192)
	var tail []byte
	for {
		n, readErr := src.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			if _, writeErr := w.Write(chunk); writeErr != nil {
				return in, out, fmt.Errorf("%w: %v", ErrClientDisconnected, writeErr)
			}
			if flusher, ok := w.(interface{ Flush() }); ok {
				flusher.Flush()
			}
			tail = append(tail, chunk...)
			if len(tail) > 65536 {
				tail = tail[len(tail)-65536:]
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return in, out, readErr
		}
	}
	for _, line := range strings.Split(string(tail), "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "data:"))
		if line == "" || line == "[DONE]" {
			continue
		}
		if i, o := usageOf([]byte(line)); i > 0 || o > 0 {
			in, out = i, o
		}
	}
	return in, out, nil
}

// requestHasImages reports whether any message carries an
// image_url content part (the playground's attachments, or an
// OpenAI client's vision request).
func requestHasImages(raw []byte) bool {
	var parsed struct {
		Messages []struct {
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if json.Unmarshal(raw, &parsed) != nil {
		return false
	}
	for _, m := range parsed.Messages {
		var parts []struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(m.Content, &parts) != nil {
			continue
		}
		for _, p := range parts {
			if p.Type == "image_url" || p.Type == "input_image" || p.Type == "image" {
				return true
			}
		}
	}
	return false
}
