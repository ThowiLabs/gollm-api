package llmapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.laravel.com/web"
)

// HTTP layer for the text-gap surfaces (PROYECTO.md §39) plus the
// cross-cutting original behaviors: client-profile keys, URL
// tokens, request-id/routed-via/fallback-trail headers, CORS, a
// per-IP rate limiter, Idempotency-Key replay and the opt-in
// exact-match response cache.

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func clientIP(r *web.Request) string {
	if forwarded := r.Header.Get("X-Forwarded-For"); forwarded != "" {
		return strings.TrimSpace(strings.Split(forwarded, ",")[0])
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil {
		return host
	}
	return r.RemoteAddr
}

func isLoopback(r *web.Request) bool {
	ip := net.ParseIP(clientIP(r))
	return ip != nil && ip.IsLoopback()
}

// sessionHeader reads the client's session id for sticky
// routing, under any of the names the original accepts.
func sessionHeader(r *web.Request) string {
	for _, name := range []string{"x-session-id", "x-claude-code-session-id", "x-codex-session-id", "session-id", "x-ollama-session-id"} {
		if v := r.Header.Get(name); v != "" {
			return v
		}
	}
	return ""
}

// authKind distinguishes the unified key from inference-only
// credentials (usage/admin surfaces reject the latter).
type authKind int

const (
	authNone authKind = iota
	authUnified
	authClientProfile
	authURLToken
)

// authCtx authorizes and returns the context carrying client
// meta and any enforced client-profile system prompt.
func authCtx(r *web.Request, anthropic bool) (*Service, context.Context, authKind, *web.Response) {
	svc := service()
	ctx := WithSessionID(WithRequestMeta(r, clientIP(r), r.Header.Get("User-Agent")), sessionHeader(r))
	ctx = WithCompressDirective(ctx, r.Header.Get("x-freellm-compress"))
	if !rateLimitOK(ctx, clientIP(r)) {
		res := web.JSON(rawJSON(ErrorBody("demasiadas peticiones; baja el ritmo", "rate_limit_error", "rate_limited")))
		res.WithStatus(http.StatusTooManyRequests)
		res.WithHeader("Retry-After", "60")
		return nil, nil, authNone, withHeaders(res, r, nil)
	}
	candidates := []string{r.BearerToken()}
	if anthropic {
		candidates = append(candidates, r.Header.Get("x-api-key"))
	}
	for _, candidate := range candidates {
		if candidate == "" {
			continue
		}
		ok, err := svc.Authorized(r, candidate)
		if err != nil {
			return nil, nil, authNone, web.Fail(err)
		}
		if ok {
			return svc, ctx, authUnified, nil
		}
		if strings.HasPrefix(candidate, "sk-cp-") {
			if store, ok := svc.Store.(interface {
				ClientProfileByHash(ctx context.Context, tokenHash string) (*ClientProfile, error)
			}); ok {
				profile, err := store.ClientProfileByHash(r, hashToken(candidate))
				if err == nil && profile != nil {
					ctx = WithCallerScope(ctx, "profile:"+strconv.FormatInt(profile.ID, 10))
					return svc, WithClientProfile(ctx, profile.SystemPrompt), authClientProfile, nil
				}
			}
		}
	}
	if anthropic {
		return nil, nil, authNone, withHeaders(unauthorizedAnthropic(), r, nil)
	}
	return nil, nil, authNone, withHeaders(unauthorized(), r, nil)
}

func withHeaders(res *web.Response, r *web.Request, result *Result) *web.Response {
	requestID := r.Header.Get("X-Request-ID")
	if requestID == "" {
		requestID = newID("req_")
	}
	res.WithHeader("X-Request-ID", requestID)
	res.WithHeader("Access-Control-Allow-Origin", "*")
	res.WithHeader("Access-Control-Allow-Headers", "Authorization, Content-Type, x-api-key, anthropic-version, Idempotency-Key, X-Request-ID, x-freellm-compress, x-session-id")
	res.WithHeader("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
	if result != nil {
		if result.Platform != "" && result.ServedModel != "" {
			res.WithHeader("X-Routed-Via", result.Platform+"/"+result.ServedModel)
		}
		if result.Trail != "" {
			res.WithHeader("X-Fallback-Trail", result.Trail)
		}
		if result.Compression != "" {
			res.WithHeader("X-FreeLLM-Compress", result.Compression)
		}
	}
	return res
}

func respond(r *web.Request, result Result) *web.Response {
	return withHeaders(resultResponse(result), r, &result)
}

// CORSPreflight answers OPTIONS for browser clients.
func CORSPreflight(r *web.Request) *web.Response {
	res := web.Stream(func(w io.Writer) error { return nil })
	res.WithStatus(http.StatusNoContent)
	return withHeaders(res, r, nil)
}

var (
	rateMu     sync.Mutex
	rateWindow = map[string][]time.Time{}
)

// rateLimitOK is a generous per-IP limiter (setting
// proxy_rate_limit_per_minute, default 600, 0 disables): a brake
// for an exposed unified key, not a quota for agents.
func rateLimitOK(ctx context.Context, ip string) bool {
	svc := service()
	limit := int64(600)
	if text := svc.setting(ctx, "proxy_rate_limit_per_minute"); text != "" {
		if value, err := strconv.ParseInt(text, 10, 64); err == nil {
			limit = value
		}
	}
	if limit <= 0 {
		return true
	}
	now := time.Now()
	rateMu.Lock()
	defer rateMu.Unlock()
	cutoff := now.Add(-time.Minute)
	hits := rateWindow[ip][:0]
	for _, hit := range rateWindow[ip] {
		if hit.After(cutoff) {
			hits = append(hits, hit)
		}
	}
	if int64(len(hits)) >= limit {
		rateWindow[ip] = hits
		return false
	}
	rateWindow[ip] = append(hits, now)
	return true
}

// ChatCompletionsWithExtras wraps chat with Idempotency-Key
// replay and the opt-in exact-match cache (non-streaming only).
func chatWithExtras(svc *Service, ctx context.Context, r *web.Request, raw []byte) *web.Response {
	var probe struct {
		Stream      bool     `json:"stream"`
		Temperature *float64 `json:"temperature"`
	}
	_ = json.Unmarshal(raw, &probe)
	idempotencyKey := r.Header.Get("Idempotency-Key")
	fingerprint := hashToken(string(raw))
	type idemStore interface {
		IdempotencyClaim(ctx context.Context, keyHash string) (string, int, string, bool)
		IdempotencyStore(ctx context.Context, keyHash, fingerprint string, status int, body string)
	}
	store, hasStore := svc.Store.(idemStore)
	if idempotencyKey != "" && !probe.Stream && hasStore {
		if storedFingerprint, status, body, found := store.IdempotencyClaim(ctx, hashToken(idempotencyKey)); found && status != 0 {
			if storedFingerprint != fingerprint {
				res := web.JSON(rawJSON(ErrorBody(
					"Idempotency-Key ya usada con otro cuerpo",
					"invalid_request_error", "idempotency_conflict")))
				res.WithStatus(http.StatusConflict)
				return withHeaders(res, r, nil)
			}
			res := web.JSON(rawJSON(body))
			res.WithStatus(status)
			res.WithHeader("X-Idempotent-Replay", "true")
			return withHeaders(res, r, nil)
		}
	}
	cacheDirective := strings.ToLower(r.Header.Get("X-FreeLLM-Cache"))
	cacheEnabled := svc.setting(ctx, "response_cache_enabled") == "1" ||
		strings.EqualFold(svc.setting(ctx, "response_cache_enabled"), "true") ||
		cacheDirective == "on"
	if strings.Contains(strings.ToLower(r.Header.Get("Cache-Control")), "no-store") ||
		cacheDirective == "off" {
		cacheEnabled = false
	}
	if probe.Temperature != nil && *probe.Temperature > 0.2 {
		cacheEnabled = false
	}
	type cacheStore interface {
		ResponseCacheGet(ctx context.Context, cacheKey string) (string, string, string, int64, int64, bool)
		ResponseCachePut(ctx context.Context, cacheKey, body, platform, modelID string, in, out int64, ttl time.Duration)
	}
	cache, hasCache := svc.Store.(cacheStore)
	cacheKey := hashToken(string(raw))
	if cacheEnabled && !probe.Stream && hasCache {
		if body, platform, modelID, in, out, found := cache.ResponseCacheGet(ctx, cacheKey); found {
			result := Result{Status: 200, Body: []byte(body),
				Platform: platform, ServedModel: modelID,
				InputTokens: in, OutputTokens: out}
			res := respond(r, result)
			res.WithHeader("X-FreeLLM-Cache", "hit")
			return res
		}
	}
	result := svc.Chat(ctx, raw)
	if !probe.Stream && result.Status == 200 {
		if idempotencyKey != "" && hasStore {
			store.IdempotencyStore(ctx, hashToken(idempotencyKey), fingerprint, result.Status, string(result.Body))
		}
		if cacheEnabled && hasCache {
			ttl := time.Hour
			if text := svc.setting(ctx, "response_cache_ttl_seconds"); text != "" {
				if secs, err := strconv.Atoi(text); err == nil && secs > 0 {
					ttl = time.Duration(secs) * time.Second
				}
			}
			cache.ResponseCachePut(ctx, cacheKey, string(result.Body),
				result.Platform, result.ServedModel,
				result.InputTokens, result.OutputTokens, ttl)
		}
	}
	res := respond(r, result)
	if cacheEnabled && !probe.Stream {
		res.WithHeader("X-FreeLLM-Cache", "miss")
	}
	return res
}

// --- new surface handlers ---

func Completions(r *web.Request) *web.Response {
	svc, ctx, _, denied := authCtx(r, false)
	if denied != nil {
		return denied
	}
	raw, failRes := readBody(r)
	if failRes != nil {
		return failRes
	}
	return respond(r, svc.Completions(ctx, raw))
}

func ModelRetrieve(r *web.Request) *web.Response {
	svc, ctx, _, denied := authCtx(r, true)
	if denied != nil {
		return denied
	}
	id := strings.TrimPrefix(r.URL.Path, "/v1/models/")
	id = strings.TrimPrefix(id, "/v1/v1/models/")
	return respond(r, svc.ModelRetrieve(ctx, id))
}

func Usage(r *web.Request) *web.Response {
	svc, ctx, kind, denied := authCtx(r, false)
	if denied != nil {
		return denied
	}
	if kind != authUnified {
		res := web.JSON(rawJSON(ErrorBody(
			"solo la clave unificada puede leer el uso",
			"invalid_request_error", "usage_forbidden")))
		res.WithStatus(http.StatusForbidden)
		return withHeaders(res, r, nil)
	}
	return respond(r, svc.Usage(ctx))
}

func Providers(r *web.Request) *web.Response {
	svc, ctx, _, denied := authCtx(r, false)
	if denied != nil {
		return denied
	}
	return respond(r, svc.Providers(ctx))
}

func CodexModels(r *web.Request) *web.Response {
	svc, ctx, _, denied := authCtx(r, false)
	if denied != nil {
		return denied
	}
	return respond(r, svc.CodexModels(ctx))
}

func Moderations(r *web.Request) *web.Response {
	svc, ctx, _, denied := authCtx(r, false)
	if denied != nil {
		return denied
	}
	raw, failRes := readBody(r)
	if failRes != nil {
		return failRes
	}
	return respond(r, svc.Moderations(ctx, raw))
}

func Rerank(r *web.Request) *web.Response {
	svc, ctx, _, denied := authCtx(r, false)
	if denied != nil {
		return denied
	}
	raw, failRes := readBody(r)
	if failRes != nil {
		return failRes
	}
	return respond(r, svc.Rerank(ctx, raw))
}

func OpenAPI(r *web.Request) *web.Response {
	return respond(r, service().OpenAPI())
}

func Docs(r *web.Request) *web.Response {
	html := "<!DOCTYPE html><html lang=\"es\"><head><meta charset=\"utf-8\">" +
		"<title>GoLLM-API</title></head><body><h1>GoLLM-API</h1>" +
		"<p>Gateway compatible con OpenAI, Anthropic, Gemini y Ollama. " +
		"Especificación en <a href=\"/v1/openapi.json\">/v1/openapi.json</a>.</p>" +
		"<ul><li>POST /v1/chat/completions</li><li>POST /v1/responses</li>" +
		"<li>POST /v1/messages</li><li>POST /v1/embeddings</li>" +
		"<li>GET /v1/models</li><li>POST /v1beta/models/{model}:generateContent</li>" +
		"<li>POST /api/chat</li><li>POST /mcp</li></ul></body></html>"
	res := web.Stream(func(w io.Writer) error {
		_, err := io.WriteString(w, html)
		return err
	})
	res.WithHeader("Content-Type", "text/html; charset=utf-8")
	return withHeaders(res, r, nil)
}

func Livez(r *web.Request) *web.Response {
	return respond(r, service().Livez(r))
}

func Readyz(r *web.Request) *web.Response {
	return respond(r, service().Readyz(r))
}

// Ollama gate: settings.ollama_emulation off|open-loopback|
// key-required, as in the original.
func ollamaAuth(r *web.Request) (*Service, context.Context, *web.Response) {
	svc := service()
	mode := strings.ToLower(svc.setting(r, "ollama_emulation"))
	ctx := WithSessionID(WithRequestMeta(r, clientIP(r), r.Header.Get("User-Agent")), sessionHeader(r))
	switch mode {
	case "open-loopback":
		if isLoopback(r) {
			return svc, ctx, nil
		}
	case "key-required":
		if ok, err := svc.Authorized(r, r.BearerToken()); err == nil && ok {
			return svc, ctx, nil
		}
		res := web.JSON(rawJSON(ollamaError("invalid API key")))
		res.WithStatus(http.StatusUnauthorized)
		return nil, nil, withHeaders(res, r, nil)
	}
	res := web.JSON(rawJSON(ollamaError("Ollama emulation is disabled")))
	res.WithStatus(http.StatusNotFound)
	return nil, nil, withHeaders(res, r, nil)
}

func OllamaTags(r *web.Request) *web.Response {
	svc, ctx, denied := ollamaAuth(r)
	if denied != nil {
		return denied
	}
	return respond(r, svc.OllamaTags(ctx))
}

func OllamaVersion(r *web.Request) *web.Response {
	svc, _, denied := ollamaAuth(r)
	if denied != nil {
		return denied
	}
	return respond(r, svc.OllamaVersion())
}

func OllamaShow(r *web.Request) *web.Response {
	svc, ctx, denied := ollamaAuth(r)
	if denied != nil {
		return denied
	}
	raw, failRes := readBody(r)
	if failRes != nil {
		return failRes
	}
	return respond(r, svc.OllamaShow(ctx, raw))
}

func OllamaChat(r *web.Request) *web.Response {
	svc, ctx, denied := ollamaAuth(r)
	if denied != nil {
		return denied
	}
	raw, failRes := readBody(r)
	if failRes != nil {
		return failRes
	}
	result := svc.OllamaChat(ctx, raw)
	res := respond(r, result)
	if result.Stream != nil {
		res.WithHeader("Content-Type", "application/x-ndjson")
	}
	return res
}

func OllamaGenerate(r *web.Request) *web.Response {
	svc, ctx, denied := ollamaAuth(r)
	if denied != nil {
		return denied
	}
	raw, failRes := readBody(r)
	if failRes != nil {
		return failRes
	}
	result := svc.OllamaGenerate(ctx, raw)
	res := respond(r, result)
	if result.Stream != nil {
		res.WithHeader("Content-Type", "application/x-ndjson")
	}
	return res
}

func OllamaEmbed(r *web.Request) *web.Response {
	svc, ctx, denied := ollamaAuth(r)
	if denied != nil {
		return denied
	}
	raw, failRes := readBody(r)
	if failRes != nil {
		return failRes
	}
	return respond(r, svc.OllamaEmbed(ctx, raw, false))
}

func OllamaEmbeddings(r *web.Request) *web.Response {
	svc, ctx, denied := ollamaAuth(r)
	if denied != nil {
		return denied
	}
	raw, failRes := readBody(r)
	if failRes != nil {
		return failRes
	}
	return respond(r, svc.OllamaEmbed(ctx, raw, true))
}

// Gemini auth: x-goog-api-key, Bearer, or ?key= (warned in the
// original because URLs leak into logs).
func geminiAuth(r *web.Request) (*Service, context.Context, *web.Response) {
	svc := service()
	ctx := WithSessionID(WithRequestMeta(r, clientIP(r), r.Header.Get("User-Agent")), sessionHeader(r))
	candidates := []string{
		r.Header.Get("x-goog-api-key"), r.BearerToken(),
		r.URL.Query().Get("key"),
	}
	for _, candidate := range candidates {
		if candidate == "" {
			continue
		}
		if ok, err := svc.Authorized(r, candidate); err == nil && ok {
			return svc, ctx, nil
		}
		if strings.HasPrefix(candidate, "sk-cp-") {
			if store, ok := svc.Store.(interface {
				ClientProfileByHash(ctx context.Context, tokenHash string) (*ClientProfile, error)
			}); ok {
				if profile, err := store.ClientProfileByHash(r, hashToken(candidate)); err == nil && profile != nil {
					return svc, WithClientProfile(ctx, profile.SystemPrompt), nil
				}
			}
		}
	}
	res := web.JSON(rawJSON(geminiError(401, "Invalid API key", "UNAUTHENTICATED").Body))
	res.WithStatus(http.StatusUnauthorized)
	return nil, nil, withHeaders(res, r, nil)
}

func GeminiModels(r *web.Request) *web.Response {
	svc, ctx, denied := geminiAuth(r)
	if denied != nil {
		return denied
	}
	return respond(r, svc.GeminiModels(ctx))
}

// GeminiAction dispatches /v1beta/models/{model}:{action}.
func GeminiAction(r *web.Request) *web.Response {
	svc, ctx, denied := geminiAuth(r)
	if denied != nil {
		return denied
	}
	rest := strings.TrimPrefix(r.URL.Path, "/v1beta/models/")
	raw, failRes := readBody(r)
	if failRes != nil {
		return failRes
	}
	switch {
	case strings.HasSuffix(rest, ":generateContent"):
		model := strings.TrimSuffix(rest, ":generateContent")
		return respond(r, svc.GeminiGenerate(ctx, model, raw, false))
	case strings.HasSuffix(rest, ":streamGenerateContent"):
		model := strings.TrimSuffix(rest, ":streamGenerateContent")
		return respond(r, svc.GeminiGenerate(ctx, model, raw, true))
	case strings.HasSuffix(rest, ":countTokens"):
		return respond(r, svc.GeminiCountTokens(raw))
	default:
		res := web.JSON(rawJSON(geminiError(404, "unknown Gemini action", "NOT_FOUND").Body))
		res.WithStatus(http.StatusNotFound)
		return withHeaders(res, r, nil)
	}
}

// MCPHandler (§66): streamable HTTP. POST con sesión
// Mcp-Session-Id (initialize la crea), notificaciones 202,
// GET SSE de cortesía y DELETE para cerrar la sesión.
func MCPHandler(r *web.Request) *web.Response {
	svc, ctx, _, denied := authCtx(r, false)
	if denied != nil {
		return denied
	}
	if !svc.MCPEnabled(ctx) {
		res := web.JSON(rawJSON(ErrorBody("MCP está deshabilitado (enable_mcp)", "invalid_request_error", "mcp_disabled")))
		res.WithStatus(http.StatusNotFound)
		return withHeaders(res, r, nil)
	}
	sessionID := r.Header.Get("Mcp-Session-Id")
	if r.Method == http.MethodDelete {
		mcpSessionClose(sessionID)
		res := web.JSON(rawJSON([]byte("{}")))
		res.WithStatus(http.StatusNoContent)
		return withHeaders(res, r, nil)
	}
	if r.Method == http.MethodGet {
		// Stream SSE del servidor: este gateway no emite
		// notificaciones propias; se mantiene un comentario
		// inicial y el cliente puede reconectar. Sin sesión
		// válida se responde 405, como permite la spec.
		if !mcpSessionValid(sessionID) {
			res := web.JSON(rawJSON(ErrorBody("MCP: sesión no válida; inicializa con POST", "invalid_request_error", "mcp_session")))
			res.WithStatus(http.StatusMethodNotAllowed)
			return withHeaders(res, r, nil)
		}
		res := web.Stream(func(w io.Writer) error {
			_, _ = io.WriteString(w, ": gollm-api mcp\n\n")
			return nil
		})
		res.WithHeader("Content-Type", "text/event-stream")
		res.WithHeader("Cache-Control", "no-cache")
		res.WithHeader("Mcp-Session-Id", sessionID)
		return withHeaders(res, r, nil)
	}
	raw, failRes := readBody(r)
	if failRes != nil {
		return failRes
	}
	result := svc.MCP(ctx, raw)
	res := resultResponse(result)
	if strings.Contains(string(raw), `"initialize"`) {
		res.WithHeader("Mcp-Session-Id", mcpNewSession())
	} else if sessionID != "" {
		res.WithHeader("Mcp-Session-Id", sessionID)
	}
	if result.Status == 202 {
		res.WithStatus(http.StatusAccepted)
	}
	return withHeaders(res, r, nil)
}

// URLTokenChat serves /v1/t/{token}/chat/completions and the
// responses/messages siblings: headerless inference with a
// revocable token. The raw unified key is refused in URLs.
func URLTokenSurface(surface string) func(*web.Request) *web.Response {
	return func(r *web.Request) *web.Response {
		svc := service()
		token := r.PathValue("token")
		ctx := WithSessionID(WithRequestMeta(r, clientIP(r), r.Header.Get("User-Agent")), sessionHeader(r))
		valid := false
		if unified, err := svc.Store.UnifiedKey(r); err == nil && token != "" && token != unified {
			if store, ok := svc.Store.(interface {
				URLTokenValid(ctx context.Context, tokenHash string) (bool, error)
			}); ok {
				valid, _ = store.URLTokenValid(r, hashToken(token))
			}
		}
		if !valid {
			return withHeaders(unauthorized(), r, nil)
		}
		raw, failRes := readBody(r)
		if failRes != nil {
			return failRes
		}
		switch surface {
		case "responses":
			return respond(r, svc.Responses(ctx, raw))
		case "messages":
			return respond(r, svc.Messages(ctx, raw))
		default:
			return chatWithExtras(svc, ctx, r, raw)
		}
	}
}
