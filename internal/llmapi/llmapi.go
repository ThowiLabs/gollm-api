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
	"os"
	"strconv"
	"strings"
	"sync/atomic"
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
	"google":       {Name: "Google AI Studio (Gemini)", BaseURL: "https://generativelanguage.googleapis.com/v1beta/openai"},
	// BaseURL is a template: {account} comes from the stored key.
	"cloudflare": {Name: "Cloudflare Workers AI", BaseURL: "https://api.cloudflare.com/client/v4/accounts/{account}/ai/v1"},
	// TokenHarbor is not in the original; its free models are
	// seeded by EnsureTokenHarborModels (seed.go).
	"tokenharbor": {Name: "TokenHarbor", BaseURL: "https://tokenharbor.ai/v1"},
	// CommandCode (§57): la base registrada es la Provider API
	// (sirve /models para Revisar modelos); el chat va por el
	// adaptador alpha de commandcode.go, no por /chat/completions.
	"commandcode": {Name: "CommandCode", BaseURL: CommandCodeProviderBase},
	// Providers del dueño promovidos a oficiales (§48): entraron
	// como custom y al arrancar se transicionan (official_providers.go).
	"numes": {Name: "Numes.ai", BaseURL: "https://api.numes.ai/api/v1"},
	"naga":  {Name: "NagaAI", BaseURL: "https://api.naga.ac/v1"},
	// OpenAI-compatible gateways registered by the original
	// (providers/index.ts and per-provider files): catalog sync can
	// seed models for them, and without an adapter auto skipped
	// those rows entirely. Base URLs are the original's.
	"openai":         {Name: "OpenAI", BaseURL: "https://api.openai.com/v1"},
	"agnes":          {Name: "Agnes", BaseURL: "https://apihub.agnes-ai.com/v1"},
	"ainative":       {Name: "AI Native", BaseURL: "https://api.ainative.studio/api/v1"},
	"aion":           {Name: "Aion", BaseURL: "https://api.aionlabs.ai/v1"},
	"airforce":       {Name: "Airforce", BaseURL: "https://api.airforce/v1"},
	"anyapi":         {Name: "AnyAPI", BaseURL: "https://api.anyapi.ai/v1"},
	"bai":            {Name: "B.AI", BaseURL: "https://api.b.ai/v1"},
	"bazaarlink":     {Name: "BazaarLink", BaseURL: "https://bazaarlink.ai/api/v1"},
	"cheapllm":       {Name: "CheapLLM", BaseURL: "https://cheapllm.shop/v1"},
	"clod":           {Name: "Clod", BaseURL: "https://api.clod.io/v1"},
	"dreamprompting": {Name: "DreamPrompting", BaseURL: "https://dreamprompting.com/api/v1"},
	"experiential":   {Name: "Experiential", BaseURL: "https://api.experientiallabs.ai/v1"},
	"logfare":        {Name: "LogFare", BaseURL: "https://logfare.ai/v1"},
	"longcat":        {Name: "LongCat", BaseURL: "https://api.longcat.chat/openai/v1"},
	"lucidity":       {Name: "Lucidity", BaseURL: "https://composite.lucidity.sh/v1"},
	"nara":           {Name: "Nara", BaseURL: "https://router.bynara.id/v1"},
	"navy":           {Name: "Navy", BaseURL: "https://api.navy/v1"},
	"orcarouter":     {Name: "OrcaRouter", BaseURL: "https://api.orcarouter.ai/v1"},
	"ovh":            {Name: "OVHcloud", BaseURL: "https://oai.endpoints.kepler.ai.cloud.ovh.net/v1"},
	"powertokens":    {Name: "PowerTokens", BaseURL: "https://api.powertokens.ai/v1"},
	"qianfan":        {Name: "Qianfan", BaseURL: "https://qianfan.baidubce.com/v2"},
	"radeon":         {Name: "Radeon", BaseURL: "https://developer.amd.com.cn/radeon/api/v1"},
	"reka":           {Name: "Reka", BaseURL: "https://api.reka.ai/v1"},
	"requesty":       {Name: "Requesty", BaseURL: "https://router.requesty.ai/v1"},
	"routeway":       {Name: "Routeway", BaseURL: "https://api.routeway.ai/v1"},
	"sealion":        {Name: "Sea Lion", BaseURL: "https://api.sea-lion.ai/v1"},
	"septor":         {Name: "Septor", BaseURL: "https://api.septorlabs.com/v1"},
	"siliconflow":    {Name: "SiliconFlow", BaseURL: "https://api.siliconflow.com/v1"},
	"tokenreply":     {Name: "TokenReply", BaseURL: "https://api.tokenreply.com/v1"},
	"unorouter":      {Name: "UnoRouter", BaseURL: "https://api.unorouter.com/v1"},
	"volcengine":     {Name: "Volcengine", BaseURL: "https://ark.cn-beijing.volces.com/api/v3"},
	"waterfall":      {Name: "Waterfall", BaseURL: "https://api.getwaterfall.org/v1"},
	"xfyun":          {Name: "XFYun", BaseURL: "https://spark-api-open.xf-yun.com/v1"},
	"xkiro":          {Name: "XKiro", BaseURL: "https://api.xkiro.com/v1"},
	// Providers free del original que faltaban (PROYECTO.md §43):
	// base URLs de server/src/providers/*.ts de la referencia.
	"aclide":        {Name: "ACLIDE", BaseURL: "https://aclide.com/v1"},
	"aihorde":       {Name: "AI Horde", BaseURL: "https://oai.aihorde.net/v1"},
	"apinex":        {Name: "Apinex", BaseURL: "https://api.apinex.bond/v1"},
	"beatapi":       {Name: "BeatAPI", BaseURL: "https://api.beatapi.io/v1"},
	"blaze":         {Name: "BlazeAPI", BaseURL: "https://api.blazeapi.org/paid/v1"},
	"blockrun":      {Name: "BlockRun", BaseURL: "https://api.blockrun.ai/v1"},
	"electronhub":   {Name: "ElectronHub", BaseURL: "https://api.electronhub.ai/v1"},
	"freeinference": {Name: "FreeInference", BaseURL: "https://freeinference.org/v1"},
	"freemodel":     {Name: "FreeModel", BaseURL: "https://freemodel.in/v1"},
	"gizmo":         {Name: "Gizmo", BaseURL: "https://api.gizmoplatforms.com/api/v1"},
	"inferbase":     {Name: "Inferbase", BaseURL: "https://api.inferbase.ai/v1"},
	"iteracompute":  {Name: "IteraCompute", BaseURL: "https://api.iteracompute.com/v1"},
	"jamai":         {Name: "JamAI", BaseURL: "https://api.jamaibase.com/api/v1"},
	"kenari":        {Name: "Kenari", BaseURL: "https://kenari.id/v1"},
	"kiosapi":       {Name: "KiosAPI", BaseURL: "https://api.kiosapi.id/v1"},
	"llmkiwi":       {Name: "LLMKiwi", BaseURL: "https://api.llm.kiwi/v1"},
	"llmtr":         {Name: "LLMTR", BaseURL: "https://llmtr.com/v1"},
	"meldport":      {Name: "Meldport", BaseURL: "https://api.meldport.com/v1"},
	"modelscope":    {Name: "ModelScope", BaseURL: "https://api-inference.modelscope.cn/v1"},
	"moondream":     {Name: "Moondream", BaseURL: "https://api.moondream.ai/v1"},
	"nabh":          {Name: "Nabh", BaseURL: "https://api.nabh.cloud/v1"},
	"novai":         {Name: "Novai", BaseURL: "https://aiapi-pro.com/v1"},
	"onomeo":        {Name: "Onomeo", BaseURL: "https://onomeo.com/v1"},
	"plugsky":       {Name: "Plugsky", BaseURL: "https://plugsky.com/v1"},
	"router9":       {Name: "Router9", BaseURL: "https://api.router9.com/v1"},
	"simplellm":     {Name: "SimpleLLM", BaseURL: "https://api.simplellm.eu/v1"},
	"speka":         {Name: "Speka", BaseURL: "https://speka.me/v1"},
	"typhoon":       {Name: "Typhoon", BaseURL: "https://api.opentyphoon.ai/v1"},
	"zro":           {Name: "Zro", BaseURL: "https://zro.moonmath.ai/v1"},
	"meganova":      {Name: "Meganova", BaseURL: "https://api.meganova.ai/v1"},
	"voidai":        {Name: "VoidAI", BaseURL: "https://api.voidai.app/v1"},
	"munito":        {Name: "Munito", BaseURL: "https://api.munito.ai/inference/v1"},
	"kado":          {Name: "Kado", BaseURL: "https://api.kado.so/v1"},
	// Adaptadores nativos y compat que faltaban (§63): sail y puter
	// no tienen /chat/completions (native_adapters.go); nutrient y
	// silvr son OpenAI-compat del original sin registrar.
	"sail":     {Name: "Sail Research", BaseURL: "https://api.sailresearch.com/v1"},
	"puter":    {Name: "Puter", BaseURL: "https://api.puter.com"},
	"nutrient": {Name: "Nutrient", BaseURL: "https://api.nutrient.io/ai/v1"},
	"silvr":    {Name: "SilvR AI", BaseURL: "https://api.silvrai.net/v1"},
	"custom":   {Name: "Custom (OpenAI-compatible)", BaseURL: ""},
}

// PlatformNames lists the registry for the panel's select, custom
// last.
func PlatformNames() []string {
	return []string{
		"groq", "cerebras", "mistral", "openrouter", "nvidia",
		"huggingface", "cohere", "cloudflare", "google", "ollama", "numes", "naga",
		"kilo", "llm7", "opencode", "zhipu", "pollinations", "tokenharbor", "commandcode",
		"openai", "agnes", "ainative", "aion", "airforce", "anyapi", "bai",
		"bazaarlink", "cheapllm", "clod", "dreamprompting", "experiential",
		"logfare", "longcat", "lucidity", "nara", "navy", "orcarouter", "ovh",
		"powertokens", "qianfan", "radeon", "reka", "requesty", "routeway",
		"sealion", "septor", "siliconflow", "tokenreply", "unorouter",
		"volcengine", "waterfall", "xfyun", "xkiro", "sail", "puter", "nutrient", "silvr",
		"aclide", "aihorde", "apinex", "beatapi", "blaze", "blockrun", "electronhub", "freeinference", "freemodel", "gizmo", "inferbase", "iteracompute", "jamai", "kenari", "kiosapi", "llmkiwi", "llmtr", "meldport", "modelscope", "moondream", "nabh", "novai", "onomeo", "plugsky", "router9", "simplellm", "speka", "typhoon", "zro", "meganova", "voidai", "munito", "kado", "custom",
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
	SpeedRank          int64
	SizeLabel          string
	MonthlyTokenBudget string
	// ContextWindow is models.context_window (0 = unknown);
	// routing skips models the request cannot fit in.
	ContextWindow int64
	// SupportsTools is models.supports_tools; tool requests
	// prefer (and, when any exist, only try) tool-capable rows.
	SupportsTools bool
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
	// ModelScope is api_keys.model_scope_json: when non-empty,
	// the key only serves the listed model ids.
	ModelScope string
	// GroupLabel es api_keys.group_label: nombre visible del
	// provider custom distinto.
	GroupLabel string
	// Proxy cifrado por key (§64): columnas proxy_* del original.
	// Vacío = hereda global/modelo según precedencia.
	ProxyEncrypted string
	ProxyIV        string
	ProxyAuthTag   string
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
	ClientIP       string
	ClientUA       string
	ClientAgent    string
	// TTFBMs is requests.ttfb_ms: dispatch to first upstream
	// byte/token. Nil when no byte ever arrived.
	TTFBMs *int64
	// Ordinal/StartOffsetMs/KeyLabel feed the request_attempts
	// trace (the original's per-hop drill-down). Ordinal nil =
	// not a traced chat attempt.
	Ordinal       *int
	StartOffsetMs int64
	KeyLabel      string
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
	// XKiroUsageURL / NumesKeyURL override the quota endpoints
	// (tests point them at mocks). Empty means the real ones.
	XKiroUsageURL string
	NumesKeyURL   string
	// CommandCodeBaseURL overrides the CommandCode alpha API
	// root (tests point it at a mock). Empty means the real one.
	CommandCodeBaseURL string
	// QuotaURLs overrides quota endpoints by platform (tests
	// point them at mocks; for the generic probe it overrides
	// the base URL). Empty means the real ones. See
	// quota_providers.go (§58).
	QuotaURLs map[string]string
	// SampleBeta draws profile-strategy reliability; nil means
	// Thompson sampling (tests inject a deterministic draw).
	SampleBeta func(alpha, beta float64) float64
	// ExploreRand draws the exploration slot (strategies.go);
	// nil means math/rand/v2. Tests inject a deterministic draw.
	ExploreRand func() float64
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
	// FallbackBudget / AttemptSilent override the settings/env
	// knobs (fallback_time_budget_ms / fallback_attempt_silent_ms);
	// negative disables, zero means resolve. See routing_live.go.
	FallbackBudget time.Duration
	AttemptSilent  time.Duration
}

const (
	// The original's OpenAI-compat default chat timeout. Before
	// this round a hung provider held an attempt for 300s
	// (non-stream) or 180s to headers (stream), five times the
	// original's patience, and failover arrived minutes late.
	defaultChatTimeout        = 60 * time.Second
	defaultStreamStallTimeout = 90 * time.Second
)

func (s *Service) chatTimeout() time.Duration {
	if s.ChatTimeout > 0 {
		return s.ChatTimeout
	}
	return defaultChatTimeout
}

// streamHeaderTimeout bounds time to response headers on a
// streaming attempt: the original's first-byte grace budget,
// max(chat timeout, stall timeout), so a long prefill is not
// killed by the mid-stream stall watchdog. The silent-window
// cap (routing_live.go) separately bounds zero bytes after the
// stream opens.
func (s *Service) streamHeaderTimeout(platform string) time.Duration {
	if s.StreamHeaderTimeout > 0 {
		return s.StreamHeaderTimeout
	}
	return max(s.providerTimeout(platform), s.streamStallTimeout())
}

// providerTimeout is one attempt's chat timeout: the
// PROVIDER_TIMEOUT_<PLATFORM> env override in milliseconds
// (the original's unit; 0 disables), else the platform's
// registered default, else 60s.
func (s *Service) providerTimeout(platform string) time.Duration {
	name := "PROVIDER_TIMEOUT_" + strings.ToUpper(strings.NewReplacer("-", "_", ".", "_").Replace(platform))
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		if ms, err := strconv.ParseInt(v, 10, 64); err == nil && ms >= 0 {
			return time.Duration(ms) * time.Millisecond
		}
	}
	if s.ChatTimeout > 0 {
		return s.ChatTimeout
	}
	if d, ok := platformChatTimeouts[platform]; ok {
		return d
	}
	return s.chatTimeout()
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
// of credits) 12h, 429 the provider's Retry-After capped short
// (saturation, §47) or 60s. Before this, chat only benched 429 for a fixed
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
		// Saturación (§47): cooldown corto, nunca el Retry-After
		// de horas/día que pide un relay cargado por terceros.
		dur = time.Minute
		if retryAfterSec > 0 {
			dur = time.Duration(retryAfterSec) * time.Second
			if dur < 30*time.Second {
				dur = 30 * time.Second
			}
			if dur > saturationCooldownCap {
				dur = saturationCooldownCap
			}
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

// benchKeyClase aplica el bench que toca por clase (§55):
// key inválida 1 h, cuota 12 h (402) o Retry-After/1 h (429
// de cuota diaria, nunca el cooldown corto de saturación),
// el resto sin bench de key.
func (s *Service) benchKeyClase(ctx context.Context, model Model, keyID int64, clase clasificacionError, status int, retryAfterSec int64) {
	switch clase.Clase {
	case ClaseKeyInvalida:
		s.benchKey(ctx, model, keyID, 401, 0)
	case ClaseCuota:
		if status == 402 {
			s.benchKey(ctx, model, keyID, 402, 0)
			return
		}
		dur := time.Hour
		if retryAfterSec > 0 {
			dur = time.Duration(retryAfterSec) * time.Second
			if dur < time.Hour {
				dur = time.Hour
			}
			if dur > 24*time.Hour {
				dur = 24 * time.Hour
			}
		}
		until := s.now().Add(dur).UnixMilli()
		if cs, ok := s.Store.(interface {
			CooldownSource(ctx context.Context, platform, modelID string, keyID int64, untilMs int64, source string)
		}); ok {
			cs.CooldownSource(ctx, model.Platform, model.ModelID, keyID, until, "credit")
			return
		}
		s.Store.Cooldown(ctx, model.Platform, model.ModelID, keyID, until)
	}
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

// ModelsBody renders GET /v1/models: auto and fusion first
// (with the advertised auto context window, context_max.go),
// claude-family discovery aliases, profile chains, then the
// enabled catalog deduped by model_id (available row first,
// then smartest). Context fields are the advertised window
// (raw/1.25), matching the original: a harness sizes compaction
// from context_length, and an entry without it compacts against
// a small assumed default even on a 1M model.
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
	available := map[int64]bool{}
	for _, m := range s.availableModels(ctx, models) {
		available[m.DBID] = true
	}
	autoCtx := s.autoContextWindow(ctx, models)
	autoMax := s.autoMaxContextWindow(ctx, models)
	// Every virtual entry advertises its own chain's servable
	// window and max (context_max.go): auto:<provider> its
	// provider's, auto:<profile> its profile's servable rows,
	// never one global number for all.
	virtual := func(id, name string, ctxWin, maxWin int64, avail bool) map[string]any {
		entry := map[string]any{
			"id": id, "object": "model", "created": 0,
			"owned_by": "gollm-api", "name": name, "favorite": false,
			"available": avail,
		}
		if ctxWin > 0 {
			entry["context_window"] = ctxWin
			entry["context_length"] = ctxWin
		}
		if maxWin > 0 {
			entry["max_context_window"] = maxWin
		}
		return entry
	}
	data := []map[string]any{
		virtual("auto", "Auto (router picks the best available model)", autoCtx, autoMax, len(available) > 0),
		virtual("fusion", "Fusion (panel of models answer in parallel, a judge synthesizes one answer)", autoCtx, autoMax, len(available) > 0),
	}
	for _, alias := range []struct{ id, name string }{
		{"claude-opus-4-5", "Opus (auto)"},
		{"claude-sonnet-4-5", "Sonnet (auto)"},
		{"claude-haiku-4-5", "Haiku (auto)"},
	} {
		collides := false
		for _, m := range models {
			if m.ModelID == alias.id {
				collides = true
				break
			}
		}
		if !collides && len(available) > 0 {
			data = append(data, virtual(alias.id, alias.name, autoCtx, autoMax, true))
		}
	}
	// auto:<provider> first (provider wins a profile name
	// collision, §52), then auto:<profile>.
	for _, id := range s.virtualModelIDs(ctx, models) {
		name := strings.TrimPrefix(id, "auto:")
		ctxWin, maxWin, avail, _ := s.resolveAdvertisedWindow(ctx, id, models)
		label := "Auto: " + name + " (named fallback chain)"
		if p, ok := Platforms[name]; ok {
			// Only label as provider when it really is one
			// with available rows; a profile may share a
			// platform name only when the provider is down.
			isProvider := false
			for _, m := range models {
				if m.Platform == name && available[m.DBID] {
					isProvider = true
					break
				}
			}
			if isProvider {
				label = "Auto · " + p.Name + " (solo este provider)"
			}
		}
		data = append(data, virtual(id, label, ctxWin, maxWin, avail))
	}
	seen := map[string]bool{}
	for _, d := range data {
		seen[d["id"].(string)] = true
	}
	// Representative row per model_id: available first, then
	// smartest, like the original's dedupe. The advertised
	// window is the servable window of the whole group.
	representative := map[string]Model{}
	groupAvailable := map[string]bool{}
	groupTools := map[string]bool{}
	for _, m := range models {
		if available[m.DBID] {
			groupAvailable[m.ModelID] = true
			if m.SupportsTools {
				groupTools[m.ModelID] = true
			}
		}
		cur, ok := representative[m.ModelID]
		if !ok ||
			(available[m.DBID] && !available[cur.DBID]) ||
			(available[m.DBID] == available[cur.DBID] && m.IntelligenceRank < cur.IntelligenceRank) {
			representative[m.ModelID] = m
		}
	}
	for _, m := range models {
		if seen[m.ModelID] {
			continue
		}
		seen[m.ModelID] = true
		rep := representative[m.ModelID]
		entry := map[string]any{
			"id": rep.ModelID, "object": "model", "created": 0, "owned_by": rep.Platform,
			"favorite": favoriteByModelID[rep.ModelID],
			"name":     rep.DisplayName,
		}
		ctxWin, maxWin := s.groupContextWindow(ctx, rep.ModelID, models)
		if ctxWin > 0 {
			entry["context_window"] = ctxWin
			entry["context_length"] = ctxWin
		}
		if maxWin > 0 {
			entry["max_context_window"] = maxWin
		}
		if groupAvailable[rep.ModelID] {
			entry["available"] = true
			entry["unavailable_reason"] = nil
		} else {
			entry["available"] = false
			entry["unavailable_reason"] = "no_key"
		}
		params := []string{"temperature", "top_p", "max_tokens", "max_completion_tokens", "stop", "stream"}
		if groupTools[rep.ModelID] || rep.SupportsTools {
			params = append(params, "tools", "tool_choice")
		}
		entry["supported_parameters"] = params
		data = append(data, entry)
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
	// Trail is the fallback ladder walked (platform/model:status),
	// surfaced as X-Fallback-Trail like the original.
	Trail string
	// Compression is the X-FreeLLM-Compress header value
	// ("standard; saved~=1234") for chat-shaped surfaces.
	Compression string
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
func (s *Service) chatOnce(ctx context.Context, raw []byte) (result Result) {
	// Compression first (off by default): routing, quotas and
	// the guardrail all see the compressed request, like the
	// original. Session identity (sticky, handoff, reasoning)
	// keys off the caller's original first user turn, before
	// an aging/budget engine can rewrite it (#1889).
	identityRaw := raw
	raw, compressionHeader := s.compressChatBody(ctx, raw)
	defer func() {
		if result.Compression == "" {
			result.Compression = compressionHeader
		}
	}()
	var req chatRequest
	if err := json.Unmarshal(raw, &req); err != nil || req.Model == "" {
		return Result{Status: 400, Body: ErrorBody("falta el campo model o el cuerpo no es JSON válido", "invalid_request_error", "invalid_model")}
	}

	if req.Model == "fusion" || strings.HasPrefix(req.Model, "fusion:") {
		return s.fusionChat(ctx, raw, req)
	}
	// Guardrail: per-request token budget (settings.guardrail_max_tokens,
	// off by default), estimated input + requested output.
	if budgetText := s.setting(ctx, "guardrail_max_tokens"); budgetText != "" {
		if budget, err := strconv.ParseInt(budgetText, 10, 64); err == nil && budget > 0 {
			if EstimateTokens(raw)+requestedMaxTokens(raw) > budget {
				return Result{Status: 413, Body: ErrorBody(
					"la petición supera el presupuesto de tokens por petición configurado",
					"invalid_request_error", "guardrail_token_budget")}
			}
		}
	}

	var candidates []Model
	// prefetched usable keys per model DBID (auto/profile only):
	// auto only ever walks models whose provider has a usable key,
	// like the original. Favorites without a key are skipped
	// silently; a key that does not decrypt is not usable.
	var prefetched map[int64][]Key
	isAuto := req.Model == "auto" || strings.HasPrefix(req.Model, "auto:")
	// Sticky scope: plain auto shares one conversation slot,
	// auto:<profile> and a pinned model group each get their
	// own, like the original's strategyKey.
	stickyScope := ""
	if !isAuto {
		stickyScope = req.Model
	}
	providerAuto := "" // auto:<provider> oficial
	customAuto := ""   // auto:<nombre visible custom>
	disabled := s.disabledProviders(ctx)
	if req.Model == "auto" || strings.HasPrefix(req.Model, "auto:") {
		profileName := strings.TrimSpace(strings.TrimPrefix(req.Model, "auto:"))
		if req.Model == "auto" {
			profileName = ""
		}
		stickyScope = profileName
		if profileName != "" {
			if _, isPlatform := Platforms[profileName]; isPlatform {
				providerAuto = profileName
			}
		}
		if providerAuto != "" {
			if disabled[providerAuto] {
				return Result{Status: 503, Body: ErrorBody("el provider "+providerAuto+" está desactivado en Claves API; actívalo para usar auto:"+providerAuto, "server_error", "provider_disabled")}
			}
			auto, err := s.Store.AutoModels(ctx)
			if err != nil {
				return Result{Status: 500, Body: ErrorBody(err.Error(), "server_error", "store_error")}
			}
			favoriteIDs, err := s.Store.FavoriteIDs(ctx)
			if err != nil {
				return Result{Status: 500, Body: ErrorBody(err.Error(), "server_error", "store_error")}
			}
			mine := auto[:0:0]
			for _, m := range auto {
				if m.Platform == providerAuto {
					mine = append(mine, m)
				}
			}
			now := s.now()
			candidates = OrderAutoChain(mine, favoriteIDs,
				func(id int64) float64 { return ModelPenalty(id, now) })
		} else if profileName != "" {
			// auto:<profile> walks that profile's chain; favorites
			// do not reorder a profile. The profile's keyword rule
			// filters candidates and its routing_strategy orders
			// them (routing.go): priority = manual order demoted
			// by the live failure penalty, presets = the original's
			// bandit scoring over measured stats.
			ps, ok := s.Store.(ProfileStore)
			if !ok {
				customAuto = profileName
				if auto, aerr := s.Store.AutoModels(ctx); aerr == nil {
					for _, m := range auto {
						if m.Platform == "custom" {
							candidates = append(candidates, m)
						}
					}
				}
			} else {
				if pcs, ok := s.Store.(ProfileChainStore); ok {
					chain, found, err := pcs.ProfileChain(ctx, profileName)
					if err != nil {
						return Result{Status: 500, Body: ErrorBody(err.Error(), "server_error", "store_error")}
					}
					if !found {
						customAuto = profileName
						if auto, aerr := s.Store.AutoModels(ctx); aerr == nil {
							for _, m := range auto {
								if m.Platform == "custom" {
									candidates = append(candidates, m)
								}
							}
						}
					}
					candidates = FilterByKeywords(chain.Models, chain.IncludeKeywords, chain.ExcludeKeywords)
					if len(chain.Models) > 0 && len(candidates) == 0 {
						return Result{Status: 503, Body: ErrorBody(
							"ningún modelo del perfil "+profileName+" pasa su regla de keywords (include/exclude); revísala en Perfiles",
							"server_error", "profile_keywords_empty")}
					}
					var stats map[int64]ModelStats
					if isScoredStrategy(chain.Strategy) {
						// A stats failure degrades to unmeasured priors,
						// never to a failed request.
						stats, _ = pcs.RoutingStats(ctx, candidates)
					}
					candidates = s.orderWithStrategy(ctx, candidates, chain.Strategy, stats)
				} else {
					chain, found, err := ps.ProfileModels(ctx, profileName)
					if err != nil {
						return Result{Status: 500, Body: ErrorBody(err.Error(), "server_error", "store_error")}
					}
					if !found {
						customAuto = profileName
						if auto, aerr := s.Store.AutoModels(ctx); aerr == nil {
							for _, m := range auto {
								if m.Platform == "custom" {
									candidates = append(candidates, m)
								}
							}
						}
					}
					candidates = chain
				}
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
			// Orden auto guardado (§44): la prioridad de
			// fallback_config que se ve/edita en Orden auto,
			// favoritos primero y rutas de pago/no-chat al
			// final. La puntuación por calidad solo reescribe
			// esas prioridades al reordenar (botón/comando);
			// con estrategia global, este orden es la base y
			// el preset puntúa encima.
			var stats map[int64]ModelStats
			if pcs, ok := s.Store.(ProfileChainStore); ok {
				stats, _ = pcs.RoutingStats(ctx, auto)
			}
			now := s.now()
			candidates = OrderAutoChain(auto, favoriteIDs,
				func(id int64) float64 { return ModelPenalty(id, now) })
			if strategy := strings.ToLower(strings.TrimSpace(s.setting(ctx, "routing_strategy"))); strategy != "" && strategy != "priority" {
				candidates = s.orderWithStrategy(ctx, candidates, strategy, stats)
			}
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
			usable := keysForModel(s.usableKeys(keys), m)
			kept := usable[:0:0]
			for _, k := range usable {
				if disabled[providerIDForKey(k)] {
					continue
				}
				if customAuto != "" && VisibleProviderName(k.Platform, k.Label, k.GroupLabel, func() string {
					if k.BaseURL != nil {
						return *k.BaseURL
					}
					return ""
				}()) != customAuto {
					continue
				}
				kept = append(kept, k)
			}
			if len(kept) > 0 {
				usable = kept
				prefetched[m.DBID] = usable
				routable = append(routable, m)
			}
		}
		candidates = routable
		if len(candidates) == 0 {
			if customAuto != "" && disabled["custom:"+customAuto] {
				return Result{Status: 503, Body: ErrorBody("el provider "+customAuto+" está desactivado en Claves API", "server_error", "provider_disabled")}
			}
			if customAuto != "" {
				return Result{Status: 404, Body: ErrorBody("el perfil o provider \""+customAuto+"\" no existe; créalo en Perfiles o revisa el nombre del provider", "invalid_request_error", "profile_not_found")}
			}
			scope := "auto"
			if profileName != "" {
				scope = "el perfil " + profileName
			}
			return Result{Status: 503, Body: ErrorBody(
				"ningún modelo de "+scope+" tiene una API key utilizable; añade una key de algún proveedor en API Keys",
				"server_error", "no_key_available")}
		}
		if requestHasImages(raw) {
			// Con imagen, auto/auto:<provider>/perfil solo prueba
			// modelos con visión (§55): mandar la imagen a uno sin
			// visión quemaba el intento y devolvía el error crudo
			// del relay («no endpoints found that support image
			// input»). Sin candidato con visión y key, error claro
			// sin gastar cuota.
			vision := candidates[:0:0]
			for _, m := range candidates {
				if m.Vision {
					vision = append(vision, m)
				}
			}
			if len(vision) == 0 {
				scope := "auto"
				if profileName != "" {
					scope = "auto:" + profileName
				}
				return Result{Status: 400, Body: ErrorBodyClase(
					"la petición lleva imagen y ningún modelo con visión de "+scope+" tiene una API key utilizable; añade una key de un provider con visión o quita la imagen",
					"invalid_request_error", ClaseSinVision, ClaseSinVision)}
			}
			candidates = vision
		}
		candidates = s.filterCandidates(ctx, candidates, raw)
		// Sticky session: the model that served this
		// conversation goes first (30 min TTL), so a chat does
		// not hop models mid-thread; failover walks the rest.
		if !freshRoute(ctx) {
			if stickyID, ok := stickyModel(identityRaw, sessionID(ctx), stickyScope, s.now()); ok {
				candidates = stickyFirst(candidates, stickyID)
			}
		}
	} else {
		// A pinned model id may live on several providers: try
		// every row (model group), not just the first.
		if group, ok := s.Store.(interface {
			ModelsByModelID(ctx context.Context, modelID string) ([]Model, error)
		}); ok {
			rows, err := group.ModelsByModelID(ctx, req.Model)
			if err != nil {
				return Result{Status: 500, Body: ErrorBody(err.Error(), "server_error", "store_error")}
			}
			if len(rows) == 0 {
				return Result{Status: 404, Body: ErrorBodyClase(fmt.Sprintf("el modelo %q no existe en el catálogo o está deshabilitado; revisa Modelos en el panel", req.Model), "invalid_request_error", ClaseModeloNoEncontrado, ClaseModeloNoEncontrado)}
			}
			candidates = rows
		} else {
			model, err := s.Store.ModelByModelID(ctx, req.Model)
			if err != nil {
				return Result{Status: 500, Body: ErrorBody(err.Error(), "server_error", "store_error")}
			}
			if model == nil {
				return Result{Status: 404, Body: ErrorBodyClase(fmt.Sprintf("el modelo %q no existe en el catálogo o está deshabilitado; revisa Modelos en el panel", req.Model), "invalid_request_error", ClaseModeloNoEncontrado, ClaseModeloNoEncontrado)}
			}
			candidates = []Model{*model}
		}
	}
	if !isAuto && requestHasImages(raw) {
		// Modelo exacto con imagen (§55): si el mismo model_id
		// vive en varios providers y alguno tiene visión, solo
		// se prueban esos (failover dentro del grupo); si ninguno
		// tiene visión, error claro sin gastar cuota en vez del
		// rechazo crudo del provider. En auto ya filtró arriba.
		vision := candidates[:0:0]
		for _, m := range candidates {
			if m.Vision {
				vision = append(vision, m)
			}
		}
		if len(vision) == 0 {
			return Result{Status: 400, Body: ErrorBodyClase(
				fmt.Sprintf("el modelo %q no tiene visión y la petición lleva imagen; elige un modelo con visión (ojo en el selector) o usa auto", req.Model),
				"invalid_request_error", ClaseSinVision, ClaseSinVision)}
		}
		candidates = vision
	}
	if !isAuto && len(candidates) > 1 && !freshRoute(ctx) {
		if stickyID, ok := stickyModel(identityRaw, sessionID(ctx), stickyScope, s.now()); ok {
			candidates = stickyFirst(candidates, stickyID)
		}
	}
	if len(candidates) == 0 {
		return Result{Status: 503, Body: ErrorBody("ningún modelo habilitado puede servir esta petición", "server_error", "no_model_available")}
	}

	// Context handoff (opt-in, auto chat only) + reasoning
	// replay keys, caller-scoped (#1890). The session key
	// hashes the pre-compression first user turn.
	handoffOn := isAuto && surfaceOf(ctx) == "chat" && s.handoffEnabled(ctx)
	rawSessionKey := sessionKey(identityRaw, sessionID(ctx), stickyScope)
	scopedSessionKey := ""
	if rawSessionKey != "" {
		scopedSessionKey = callerScope(ctx) + ":" + rawSessionKey
	}
	handoffKey := ""
	if handoffOn {
		handoffKey = scopedSessionKey
		if handoffKey != "" {
			var fields struct {
				Messages []map[string]any `json:"messages"`
			}
			if json.Unmarshal(raw, &fields) == nil {
				recordHandoffIncoming(handoffKey, fields.Messages, s.now())
			}
		}
	}
	reasoningKey := scopedSessionKey
	handoffPossible := handoffOn && handoffHasPriorModel(handoffKey, s.now())

	var lastErr string
	allSaturated := true        // §47: todo fallo fue saturación transitoria
	clases := map[string]bool{} // §55: clases de los intentos fallidos
	ultimaClase := ""
	var trail []string
	var allowanceNote string
	allowanceCode := "tokenharbor_allowance_exhausted"
	var quotaNote string
	circuitNote := false
	var quotaRetryAfter int64
	estimatedTokens := EstimateTokens(raw)
	if handoffPossible {
		// Pad quota/context estimates for the injected
		// handoff message, only on turns where it can fire.
		estimatedTokens += handoffMaxTokens
	}
	tried := 0
	// Wall-clock retry budget (routing_live.go): serial failover
	// had no time bound — candidates x keys x a 300s attempt
	// timeout. Attempts 0 and 1 always run; from attempt 2 the
	// budget (45s default, widened for historically slow
	// endpoints) stops new attempts and hedge-aborts a silent
	// in-flight one. Max 20 attempts, like the original.
	requestStart := s.now()
	baseBudget := s.fallbackBudget(ctx)
	silentCap := s.attemptSilentCap(ctx)
	budgetNote := ""
	// Interleaved passes, like the original re-routing after
	// every attempt: pass 0 tries each candidate's first key,
	// pass 1 the second, and so on. Exhausting one model's
	// keys before the next model meant a stalled model burned
	// the silent window once per key (measured live: 3 keys x
	// 800ms before the fast model was reached).
	orderedKeys := map[int64][]Key{}
loop:
	for pass := 0; ; pass++ {
		progressed := false
		for _, model := range candidates {
			platform, ok := Platforms[model.Platform]
			if !ok {
				lastErr = fmt.Sprintf("platform %q has no generic adapter yet", model.Platform)
				continue
			}
			keys, cached := orderedKeys[model.DBID]
			if !cached {
				keys, ok = prefetched[model.DBID]
				if !ok {
					fetched, err := s.Store.KeysFor(ctx, model)
					if err != nil {
						return Result{Status: 500, Body: ErrorBody(err.Error(), "server_error", "store_error")}
					}
					keys = keysForModel(s.usableKeys(fetched), model)
					if len(fetched) > 0 && len(keys) == 0 && !isAuto {
						return Result{Status: 503, Body: ErrorBody(
							"la API key guardada para este modelo no descifra (¿clave de cifrado distinta?); vuelve a pegarla en API Keys",
							"server_error", "key_undecryptable")}
					}
				}
				// Key order for THIS model (bandit / round-robin /
				// least-remaining + idle first), resolved when the
				// walk reaches the model so unreached candidates do
				// not consume rotation.
				keys = s.orderKeys(ctx, model, keys)
				orderedKeys[model.DBID] = keys
			}
			if pass >= len(keys) {
				continue
			}
			progressed = true
			key := keys[pass]
			{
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
				// Cuota oficial XKiro/Numes (§48), misma idea:
				// lectura cacheada 60s, error = desconocido, no
				// bloquea. XKiro free agotado salta la key en
				// modelos free; Numes salta key deshabilitada o
				// sin límite de gasto en rutas de pago.
				if model.Platform == "xkiro" &&
					(strings.HasSuffix(model.ModelID, ":free") || strings.HasSuffix(model.ModelID, "-free")) {
					if usage, errText := s.XKiroUsageFor(ctx, key); errText == "" && usage.FreeExhausted() {
						allowanceNote = "cuota free diaria de XKiro agotada para esta key (reset 00:00 UTC)"
						allowanceCode = "provider_allowance_exhausted"
						continue
					}
				}
				if model.Platform == "numes" {
					if info, errText := s.NumesKeyFor(ctx, key); errText == "" {
						if blocked, why := info.Blocked(model.ModelID); blocked {
							allowanceNote = why
							allowanceCode = "provider_allowance_exhausted"
							continue
						}
					}
				}
				// Cuota real del resto de providers (§58):
				// lectores curados (openrouter, ollama, ...),
				// CommandCode sin créditos, Google aprendido de
				// su 429, headers rate-limit frescos y sonda
				// genérica ya cacheada por el Panel. Error de
				// lectura = desconocido, nunca bloquea.
				if blocked, why := s.providerQuotaBlocked(ctx, model, key); blocked {
					allowanceNote = why
					allowanceCode = "provider_allowance_exhausted"
					continue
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
				if tried >= maxFallbackAttempts {
					break loop
				}
				budget := baseBudget
				if tried > 1 {
					budget = s.endpointBudget(ctx, baseBudget, model.Platform)
					if budget > 0 && s.now().Sub(requestStart) >= budget {
						budgetNote = fmt.Sprintf("; se detuvo al agotar el presupuesto de reintento de %ds", int(budget.Seconds()))
						break loop
					}
				}
				opts := attemptOpts{ordinal: tried, requestStart: requestStart, silentCap: silentCap,
					handoffKey: handoffKey, reasoningKey: reasoningKey, handoffOn: handoffOn}
				if tried > 1 && budget > 0 {
					opts.hedgeDeadline = requestStart.Add(budget)
					opts.budget = budget
				}
				// Circuit breaker (§66): modelo con circuito
				// abierto se salta sin gastar intento.
				if !s.circuitAllow(ctx, model) {
					circuitNote = true
					continue
				}
				// Reserva atómica (§62): con tope por key, la
				// comprobación y la ocupación son una sola sección
				// crítica; key al tope = siguiente candidato.
				release, reserved := reserveKeyAtomic(key.ID, s.maxConcurrentPerKey(ctx))
				if !reserved {
					allowanceNote = "key al tope de concurrencia configurado"
					allowanceCode = "key_concurrency_limit"
					continue
				}
				tried++
				outboundRaw := applyHandoffAndReplay(raw, model, handoffKey, reasoningKey, handoffOn, s.now())
				res, retryable, done := s.attempt(ctx, outboundRaw, req, model, platform, key, opts)
				trail = append(trail, fmt.Sprintf("%s/%s:%d", model.Platform, model.ModelID, res.status))
				if done {
					circuitRecordSuccess(model)
				} else {
					s.circuitRecordFailure(ctx, model, res.clase, requestStart)
				}
				if done {
					setStickyModel(identityRaw, sessionID(ctx), stickyScope, model.DBID, s.now())
					finish := res.finish
					stream := res.stream
					if stream != nil {
						// Release the key lease on stream close as
						// well as Finish: a caller that closes
						// without finishing must not leave the key
						// marked busy forever.
						stream = &leaseStream{ReadCloser: stream, release: release}
						if finish != nil {
							inner := finish
							finish = func(in, out int64, err error) {
								release()
								inner(in, out, err)
							}
						}
					} else {
						release()
					}
					return Result{Status: res.status, Body: res.body, Stream: stream, Finish: finish,
						Platform: model.Platform, ServedModel: model.ModelID, ModelDBID: model.DBID,
						KeyLabel: key.Label, KeyID: key.ID,
						InputTokens: res.inputTokens, OutputTokens: res.outputTokens,
						Trail: strings.Join(trail, ",")}
				}
				release()
				lastErr = res.message
				if res.clase != "" {
					clases[res.clase] = true
					ultimaClase = res.clase
				}
				if !res.saturated {
					allSaturated = false
				}
				if !retryable {
					return Result{Status: res.status, Body: res.body}
				}
			}
		}
		if !progressed {
			break
		}
	}
	if tried == 0 {
		if circuitNote && quotaNote == "" && allowanceNote == "" {
			return Result{Status: 503, Body: ErrorBodyClase(
				"circuito abierto: el proveedor falló varias veces seguidas y se está dejando enfriar",
				"overloaded_error", "circuit_open", ClaseProveedorError)}
		}
		if quotaNote != "" {
			return Result{Status: 429, Body: ErrorBody(quotaNote, "rate_limit_error", "quota_exceeded"), RetryAfterSec: quotaRetryAfter}
		}
		if allowanceNote != "" {
			return Result{Status: 429, Body: ErrorBody(allowanceNote, "rate_limit_error", allowanceCode)}
		}
		if lastErr != "" {
			return Result{Status: 501, Body: ErrorBody(lastErr, "server_error", "platform_not_supported")}
		}
		return Result{Status: 503, Body: ErrorBody("No hay API key habilitada para este modelo. Añade una en API Keys o elige otro modelo.", "server_error", "no_key_available")}
	}
	lastErr += budgetNote
	if allowanceNote != "" {
		lastErr += "; además se saltó por cuota del provider: " + allowanceNote
	}
	if quotaNote != "" {
		lastErr += "; además se saltó por cuota: " + quotaNote
	}
	if allSaturated && tried > 0 {
		return Result{Status: 503, Body: ErrorBodyClase("todos los proveedores están saturados (carga transitoria de otros usuarios, no es error de tu key): "+lastErr, "overloaded_error", "provider_saturated", ClaseSaturado)}
	}
	if len(clases) == 1 && ultimaClase != "" {
		// Todos los intentos fallaron por lo mismo: el cliente
		// recibe esa clase con su HTTP, no un 502 genérico.
		c := clasificacion(ultimaClase)
		return Result{Status: c.HTTP, Body: ErrorBodyClase(
			"["+c.Clase+"] ningún proveedor pudo servir la petición: "+lastErr,
			c.Tipo, c.Codigo, c.Clase)}
	}
	return Result{Status: 502, Body: ErrorBodyClase("todos los proveedores fallaron: "+lastErr, "server_error", "upstream_error", ClaseProveedorError)}
}

type leaseStream struct {
	io.ReadCloser
	release func()
}

func (l *leaseStream) Close() error {
	err := l.ReadCloser.Close()
	l.release()
	return err
}

type attemptResult struct {
	status       int
	body         []byte
	stream       io.ReadCloser
	finish       func(inputTokens, outputTokens int64, err error)
	message      string
	saturated    bool   // saturación transitoria (§47), no error real
	clase        string // clase §55 del error, si lo hubo
	inputTokens  int64
	outputTokens int64
}

// attemptOpts carries the fallback loop's per-attempt bounds
// (routing_live.go). Zero value = unbounded (fusion panel).
type attemptOpts struct {
	ordinal       int
	requestStart  time.Time
	hedgeDeadline time.Time // abort a silent attempt at this instant
	budget        time.Duration
	silentCap     time.Duration
	// handoff/reasoning session keys (handoff.go); empty =
	// no recording (fusion panel, inner turns).
	handoffKey   string
	reasoningKey string
	handoffOn    bool
}

// attempt tries one key. done=true means the result is final
// (success, or a stream already started). Retryable failures fall
// through to the next key/model: 429, 401/403 (dead key), 5xx,
// timeout and network errors. A provider 400 returns as-is.
func (s *Service) attempt(ctx context.Context, raw []byte, req chatRequest, model Model, platform Platform, key Key, opts attemptOpts) (attemptResult, bool, bool) {
	ctx = s.withEgressFor(ctx, &model, &key)
	start := s.now()
	var ttfbMs *int64
	recordOrdinal := (*int)(nil)
	var startOffsetMs int64
	if !opts.requestStart.IsZero() {
		ordinal := opts.ordinal
		recordOrdinal = &ordinal
		startOffsetMs = start.Sub(opts.requestStart).Milliseconds()
	}
	record := func(status string, in, out int64, errText string) {
		if status == "success" {
			if qs, ok := s.Store.(QuotaStore); ok {
				qs.RecordUsage(ctx, model, key, in+out, s.now())
			}
		}
		keyID := key.ID
		ip, ua, agent := requestMeta(ctx)
		s.Store.RecordAttempt(ctx, Attempt{
			Platform: model.Platform, ModelID: model.ModelID, ModelDBID: model.DBID,
			KeyID: &keyID, Status: status, InputTokens: in, OutputTokens: out,
			LatencyMs: s.now().Sub(start).Milliseconds(), Error: errText,
			RequestedModel: req.Model, ServedModel: model.ModelID,
			ClientIP: ip, ClientUA: ua, ClientAgent: agent,
			TTFBMs: ttfbMs, Ordinal: recordOrdinal,
			StartOffsetMs: startOffsetMs, KeyLabel: key.Label,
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
	// Platform quirks + enforced prompts, applied to the body:
	// nvidia single tool call, client-profile system prompt,
	// opt-in system date.
	{
		var fields map[string]json.RawMessage
		if json.Unmarshal(body, &fields) == nil {
			changed := false
			if model.Platform == "nvidia" && declaresTools(body) {
				fields["parallel_tool_calls"] = json.RawMessage("false")
				changed = true
			}
			if prompt := clientPrompt(ctx); prompt != "" {
				fields["messages"] = prependSystemRaw(fields["messages"], prompt)
				changed = true
			}
			dateMode := s.setting(ctx, "system_date_injection")
			if dateMode == "always" || (dateMode == "web_search" && strings.Contains(string(body), "web_search")) {
				fields["messages"] = prependSystemRaw(fields["messages"],
					"Current date (UTC): "+s.now().UTC().Format("2006-01-02")+".")
				changed = true
			}
			if changed {
				if encoded, err := json.Marshal(fields); err == nil {
					body = encoded
				}
			}
		}
	}
	// max_tokens resolution for THIS served model (context_max.go):
	// min(requested or provider/model default, unified cap,
	// provider cap, model cap, learned ceiling, context budget).
	// Resolved per attempt, so failover to a model with a
	// different limit clamps that hop to its own ceiling.
	{
		var fields map[string]json.RawMessage
		if json.Unmarshal(body, &fields) == nil {
			normalizeChatFields(fields)
			s.resolveMaxTokensFor(ctx, model, fields, EstimateTokens(raw)-requestedMaxTokens(raw))
			if encoded, err := json.Marshal(fields); err == nil {
				body = encoded
			}
		}
	}
	if model.Platform == "cohere" {
		body = sanitizeCohereBody(body)
	}
	// Adaptadores nativos (§63): sail/puter siempre, google con
	// gollm_google_native=1. El resultado ya viene en formato
	// OpenAI; errores clasifican y benchean como el resto.
	if s.nativeAdapterEnabled(ctx, model.Platform) {
		outcome := s.runNativeAdapter(ctx, body, req, model, base, bearer)
		if outcome.status >= 200 && outcome.status < 300 {
			if req.Stream && outcome.stream != nil {
				finish := func(in, out int64, copyErr error) {
					if copyErr != nil {
						RecordModelFailure(model.DBID, penaltyPerFail, s.now())
						record("error", in, out, copyErr.Error())
						return
					}
					RecordModelSuccess(model.DBID, s.now())
					record("success", in, out, "")
				}
				return attemptResult{status: 200, stream: outcome.stream, finish: finish}, false, true
			}
			respBody := normalizeChatResponseBody(outcome.body, raw)
			respBody = rewriteServedModel(respBody, model.ModelID)
			in, out := usageOf(respBody)
			RecordModelSuccess(model.DBID, s.now())
			record("success", in, out, "")
			return attemptResult{status: 200, body: respBody, inputTokens: in, outputTokens: out}, false, true
		}
		msg := outcome.errMsg
		if msg == "" {
			msg = upstreamMessage(outcome.body, outcome.status)
		}
		clase := clasificarErrorProveedor(outcome.status, msg, requestHasImages(raw))
		record("error", 0, 0, mensajeClase(clase.Clase, msg))
		if clase.Descartar {
			s.markSinAcceso(ctx, model, outcome.status, msg)
		}
		s.benchKeyClase(ctx, model, key.ID, clase, outcome.status, 0)
		return attemptResult{status: clase.HTTP,
			body:    ErrorBodyClase("["+clase.Clase+"] "+msg, clase.Tipo, clase.Codigo, clase.Clase),
			message: msg, clase: clase.Clase, saturated: clase.Clase == ClaseSaturado}, clase.Retryable, false
	}
	url := strings.TrimRight(base, "/") + "/chat/completions"
	if model.Platform == CommandCodePlatform {
		// Adaptador alpha (§57): el cuerpo OpenAI ya resuelto se
		// traduce al envelope del CLI y el POST va a
		// /alpha/generate; la Provider API da 403 en plan Go.
		envelope, envErr := commandCodeEnvelope(body, model.ModelID, s.now())
		if envErr != nil {
			return attemptResult{status: 400, body: ErrorBody("invalid JSON body", "invalid_request_error", "invalid_json"), message: "invalid JSON"}, false, false
		}
		body = envelope
		url = commandCodeAPIBase(base) + "/alpha/generate"
	}
	// One corrected retry on a parameter-dialect 400 (stream_options
	// rejected, max_tokens naming, output ceiling): the same key
	// retries with the transformed body instead of the request
	// dying or failing over over a field name.
	var resp *http.Response
	var cancel context.CancelFunc
	// Hedge abort + silent cap (routing_live.go): timers cancel
	// the in-flight attempt only while it has produced no byte.
	// Once it proves alive, firstByte disarms both — cancelling
	// a healthy response would buy nothing.
	var hedgeFired, silentFired atomic.Bool
	var hedgeTimer, silentTimer *time.Timer
	firstByte := func() {
		if ttfbMs == nil {
			ms := s.now().Sub(start).Milliseconds()
			ttfbMs = &ms
		}
		if hedgeTimer != nil {
			hedgeTimer.Stop()
		}
		if silentTimer != nil {
			silentTimer.Stop()
		}
	}
	if !opts.hedgeDeadline.IsZero() {
		if remaining := time.Until(opts.hedgeDeadline); remaining > 0 {
			hedgeTimer = time.AfterFunc(remaining, func() {
				hedgeFired.Store(true)
				if cancel != nil {
					cancel()
				}
			})
			defer hedgeTimer.Stop()
		}
	}
	max429Retries := s.rateLimitRetries(ctx)
	retries429 := 0
	for try := 0; ; try++ {
		// Per-attempt timeouts: a hung provider must fail over, not
		// eat the whole route budget. Non-streaming bounds the
		// whole attempt; streaming bounds time to headers here and
		// silence between bytes in stallReader below.
		reqCtx, reqCancel := context.WithCancel(ctx)
		cancel = reqCancel
		var headerTimer *time.Timer
		if req.Stream {
			headerTimer = time.AfterFunc(s.streamHeaderTimeout(model.Platform), reqCancel)
		} else if timeout := s.providerTimeout(model.Platform); timeout > 0 {
			var timeoutCancel context.CancelFunc
			reqCtx, timeoutCancel = context.WithTimeout(reqCtx, timeout)
			defer timeoutCancel()
			defer reqCancel()
		} else {
			defer reqCancel()
		}
		httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			record("error", 0, 0, err.Error())
			return attemptResult{status: 502, body: ErrorBody(err.Error(), "server_error", "upstream_error"), message: err.Error()}, true, false
		}
		httpReq.Header.Set("Content-Type", "application/json")
		if bearer != "" && bearer != "no-key" && bearer != "none" {
			httpReq.Header.Set("Authorization", "Bearer "+bearer)
		}
		for name, value := range platform.Headers {
			httpReq.Header.Set(name, value)
		}
		if model.Platform == CommandCodePlatform {
			commandCodeHeaders(httpReq, bearer)
		}
		resp, err = s.clientCtx(ctx).Do(httpReq)
		if headerTimer != nil {
			headerTimer.Stop()
		}
		if err != nil {
			if req.Stream {
				cancel()
			}
			if hedgeFired.Load() {
				// The retry budget expired with no first byte.
				// Bench the model only when this attempt owned
				// most of the budget in silence; one that
				// inherited scraps proves nothing.
				msg := fmt.Sprintf("presupuesto de reintento agotado sin primer byte de %s/%s", model.Platform, model.ModelID)
				if opts.budget > 0 && float64(s.now().Sub(start)) >= hedgeBenchMinSilentFraction*float64(opts.budget) {
					RecordModelFailure(model.DBID, penaltyPerFail, s.now())
				}
				record("error", 0, 0, msg)
				return attemptResult{status: 502, body: ErrorBody(msg, "server_error", "upstream_error"), message: msg}, true, false
			}
			RecordModelFailure(model.DBID, penaltyPerFail, s.now())
			record("error", 0, 0, err.Error())
			return attemptResult{status: 502, body: ErrorBody("proveedor inalcanzable: "+err.Error(), "server_error", "upstream_error"), message: err.Error()}, true, false
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			// Cuota real en headers (§58): Groq/Cerebras/
			// Cohere/OpenAI/Reka declaran remaining aquí; se
			// guarda para la card y el skip del router.
			s.RecordRateLimitHeaders(ctx, model, key, resp.Header, resp.StatusCode)
			if !req.Stream {
				firstByte()
			}
			break
		}
		s.RecordRateLimitHeaders(ctx, model, key, resp.Header, resp.StatusCode)
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if model.Platform == "google" && resp.StatusCode == 429 {
			// Google no expone cuota (§42); su 429 trae
			// quotaId/retryDelay: se aprende hasta cuándo.
			s.LearnGoogleQuota429(ctx, model, key, errBody)
		}
		msg := upstreamMessage(errBody, resp.StatusCode)
		if model.Platform == CommandCodePlatform {
			msg = commandCodeErrorText(errBody, resp.StatusCode)
		}
		retryAfter := resp.Header.Get("Retry-After")
		status := resp.StatusCode
		resp.Body.Close()
		if req.Stream {
			cancel()
		}
		if ceiling := parseOutputCeiling(msg); ceiling > 0 {
			learnOutputCap(model.Platform, model.ModelID, ceiling)
		}
		if try == 0 {
			if fixed, ok := retryTransform(body, status, msg); ok {
				body = fixed
				continue
			}
		}
		clase := clasificarErrorProveedor(status, msg, requestHasImages(raw))
		saturated := clase.Clase == ClaseSaturado
		if saturated && retries429 < max429Retries {
			// Saturación transitoria (§47: 429, 503/529 overloaded
			// o rate limit/capacidad de un relay compartido):
			// reintentar la misma key con espera (Retry-After o
			// backoff) antes de pasar a la otra key/modelo. La
			// espera no cruza el presupuesto total de routing: si
			// no cabe, se cae al failover de siempre.
			wait := rateLimitWaitFn(parseRetryAfterSec(retryAfter, errBody, s.now()), retries429)
			if opts.hedgeDeadline.IsZero() || s.now().Add(wait).Before(opts.hedgeDeadline) {
				retries429++
				timer := time.NewTimer(wait)
				select {
				case <-ctx.Done():
					timer.Stop()
					msg := "cliente desconectado durante la espera por saturación del proveedor"
					record("error", 0, 0, msg)
					return attemptResult{status: 502, body: ErrorBody(msg, "server_error", "upstream_error"), message: msg}, false, false
				case <-timer.C:
				}
				continue
			}
		}
		if saturated {
			// No es error de la key ni del modelo: sin penalización
			// de routing, cooldown corto y failover. Queda registrado
			// como saturado para distinguirlo en Uso/panel.
			satMsg := saturationMessage(msg)
			record("error", 0, 0, satMsg)
			s.benchSaturation(ctx, model, key.ID,
				parseRetryAfterSec(retryAfter, errBody, s.now()))
			return attemptResult{status: 503, body: ErrorBodyClase(satMsg, "overloaded_error", "provider_saturated", ClaseSaturado), message: satMsg, saturated: true, clase: ClaseSaturado}, true, false
		}
		if status >= 500 {
			RecordModelFailure(model.DBID, penaltyPerFail, s.now())
		}
		record("error", 0, 0, mensajeClase(clase.Clase, msg))
		// Acción por clase (§55): modelo no encontrado / sin
		// acceso se descarta de auto/picker con marca (§54);
		// sin visión NO se descarta (sirve para texto) y solo
		// hace failover; key inválida y cuota benchean la key.
		if clase.Descartar {
			s.markSinAcceso(ctx, model, status, msg)
		}
		s.benchKeyClase(ctx, model, key.ID, clase, status,
			parseRetryAfterSec(retryAfter, errBody, s.now()))
		retryable := clase.Retryable || status == 408
		if !retryable {
			return attemptResult{status: clase.HTTP,
				body:    ErrorBodyClase("["+clase.Clase+"] "+msg, clase.Tipo, clase.Codigo, clase.Clase),
				message: msg, clase: clase.Clase}, false, false
		}
		return attemptResult{status: clase.HTTP,
			body:    ErrorBodyClase("["+clase.Clase+"] "+msg, clase.Tipo, clase.Codigo, clase.Clase),
			message: msg, clase: clase.Clase}, true, false
	}

	if req.Stream {
		// Silent-window cap: the stream opened but may send
		// nothing. Arm unless the platform declared longer
		// first-byte patience than standard (nvidia/cheapllm/
		// radeon/ollama, or a raised PROVIDER_TIMEOUT) or the
		// hedge deadline would fire first anyway.
		if opts.silentCap > 0 && s.providerTimeout(model.Platform) <= standardFirstBytePatience &&
			(opts.hedgeDeadline.IsZero() || time.Until(opts.hedgeDeadline) > opts.silentCap) {
			silentTimer = time.AfterFunc(opts.silentCap, func() {
				silentFired.Store(true)
				if hedgeTimer != nil {
					hedgeTimer.Stop()
				}
				cancel()
			})
			defer silentTimer.Stop()
		}
		var streamBody io.ReadCloser = &stallReader{src: resp.Body, timeout: s.streamStallTimeout(), cancel: cancel}
		if model.Platform == "cloudflare" {
			streamBody = newTextifyStream(streamBody)
		}
		if model.Platform == CommandCodePlatform {
			// NDJSON alpha -> SSE OpenAI (§57): peekFirstToken,
			// CopyStream y las superficies ven chunks normales.
			streamBody = newCCStream(streamBody, model.ModelID, s.now())
		}
		// Hold the stream until the first useful token: an empty
		// stream, an in-band error, or a reasoning-only answer
		// can still fail over instead of reaching the client as
		// a dead stream (the original buffers the same way).
		buffered, meaningful, peekErr := peekFirstToken(streamBody, firstByte)
		if peekErr != nil || !meaningful {
			msg := "el proveedor devolvió un stream vacío"
			if silentFired.Load() {
				msg = fmt.Sprintf("upstream detenido: sin bytes de %s/%s en la ventana silenciosa de %s", model.Platform, model.ModelID, opts.silentCap)
			} else if hedgeFired.Load() {
				msg = fmt.Sprintf("presupuesto de reintento agotado sin primer byte de %s/%s", model.Platform, model.ModelID)
			} else if peekErr != nil {
				msg = peekErr.Error()
			}
			streamBody.Close()
			cancel()
			RecordModelFailure(model.DBID, penaltyPerFail, s.now())
			record("error", 0, 0, msg)
			return attemptResult{status: 502, body: ErrorBody(msg, "server_error", "upstream_error"), message: msg}, true, false
		}
		streamBody = buffered
		capture := newReasoningCaptureReader(streamBody)
		if opts.reasoningKey != "" {
			streamBody = capture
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
			if opts.handoffOn {
				recordHandoffModel(opts.handoffKey, model.Platform+":"+model.ModelID, s.now())
			}
			rememberReasoning(opts.reasoningKey, model.Platform+":"+model.ModelID,
				capture.reasoning.String(), s.now())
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
	if model.Platform == CommandCodePlatform {
		// NDJSON alpha -> chat.completion (§57). Un evento error
		// o un stream cortado clasifica como error de intento
		// (plan/cuota/key/saturado) y hace failover, no éxito.
		converted, errMsg := commandCodeToOpenAI(respBody, model.ModelID, s.now())
		if errMsg != "" {
			clase := commandCodeErrorClase(errMsg)
			if clase.Clase == ClaseSaturado {
				satMsg := saturationMessage(errMsg)
				record("error", 0, 0, satMsg)
				s.benchSaturation(ctx, model, key.ID, 0)
				return attemptResult{status: 503, body: ErrorBodyClase(satMsg, "overloaded_error", "provider_saturated", ClaseSaturado), message: satMsg, saturated: true, clase: ClaseSaturado}, true, false
			}
			record("error", 0, 0, mensajeClase(clase.Clase, errMsg))
			if clase.Descartar {
				s.markSinAcceso(ctx, model, clase.HTTP, errMsg)
			}
			s.benchKeyClase(ctx, model, key.ID, clase, clase.HTTP, 0)
			if clase.Retryable {
				return attemptResult{status: clase.HTTP, body: ErrorBodyClase("["+clase.Clase+"] "+errMsg, clase.Tipo, clase.Codigo, clase.Clase), message: errMsg, clase: clase.Clase}, true, false
			}
			return attemptResult{status: clase.HTTP, body: ErrorBodyClase("["+clase.Clase+"] "+errMsg, clase.Tipo, clase.Codigo, clase.Clase), message: errMsg, clase: clase.Clase}, false, false
		}
		respBody = converted
	}
	// Think-tag extraction, inline tool-call rescue and JSON
	// fence stripping; a JSON-mode answer that still is not JSON
	// is a provider failure, so failover tries the next
	// candidate instead of returning prose as success.
	respBody = normalizeChatResponseBody(respBody, raw)
	respBody = rewriteServedModel(respBody, model.ModelID)
	if !structuredSatisfied(respBody, raw) {
		msg := "el proveedor no devolvió JSON válido en modo JSON"
		RecordModelFailure(model.DBID, penaltyPerFail, s.now())
		record("error", 0, 0, msg)
		return attemptResult{status: 502, body: ErrorBody(msg, "server_error", "upstream_error"), message: msg}, true, false
	}
	in, out := usageOf(respBody)
	RecordModelSuccess(model.DBID, s.now())
	record("success", in, out, "")
	if opts.handoffOn {
		recordHandoffModel(opts.handoffKey, model.Platform+":"+model.ModelID, s.now())
	}
	rememberReasoning(opts.reasoningKey, model.Platform+":"+model.ModelID,
		reasoningFromBody(respBody), s.now())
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
	normalizeChatFields(fields)
	normalizeInboundMessages(fields)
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
	// Keepalive comments during long silent reasoning, so
	// proxies and agent watchdogs do not kill the stream.
	type readResult struct {
		data []byte
		err  error
	}
	reads := make(chan readResult, 1)
	go func() {
		buf := make([]byte, 8192)
		for {
			n, readErr := src.Read(buf)
			var data []byte
			if n > 0 {
				data = append(data, buf[:n]...)
			}
			reads <- readResult{data, readErr}
			if readErr != nil {
				return
			}
		}
	}()
	var tail []byte
	for {
		var chunk []byte
		var readErr error
		select {
		case rr := <-reads:
			chunk, readErr = rr.data, rr.err
		case <-time.After(15 * time.Second):
			if _, writeErr := io.WriteString(w, ": keepalive\n\n"); writeErr != nil {
				return in, out, fmt.Errorf("%w: %v", ErrClientDisconnected, writeErr)
			}
			if flusher, ok := w.(interface{ Flush() }); ok {
				flusher.Flush()
			}
			continue
		}
		n := len(chunk)
		if n > 0 {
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
