package llmapi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"
)

// More text-gap semantics (PROYECTO.md §39): 4xx classification
// with failover, context-window fit, tool-capability filtering,
// key model-scope, inbound history normalization, client meta in
// the requests log, and the fusion virtual model.

type ctxKey string

const (
	ctxClientPrompt ctxKey = "gollm_client_prompt"
	ctxClientIP     ctxKey = "gollm_client_ip"
	ctxClientUA     ctxKey = "gollm_client_ua"
	ctxClientAgent  ctxKey = "gollm_client_agent"
	ctxSessionID    ctxKey = "gollm_session_id"
	ctxFreshRoute   ctxKey = "gollm_fresh_route"
	ctxSurface      ctxKey = "gollm_surface"
	ctxCompressDir  ctxKey = "gollm_compress_directive"
	ctxCallerScope  ctxKey = "gollm_caller_scope"
)

// WithSurface names the client surface ("chat", "messages",
// "responses"): context handoff only applies to chat (the
// original's proxy), compression to all three.
func WithSurface(ctx context.Context, surface string) context.Context {
	return context.WithValue(ctx, ctxSurface, surface)
}

func surfaceOf(ctx context.Context) string {
	v, _ := ctx.Value(ctxSurface).(string)
	if v == "" {
		return "chat"
	}
	return v
}

// WithCompressDirective carries the client's x-freellm-compress
// header into the compression pipeline.
func WithCompressDirective(ctx context.Context, directive string) context.Context {
	if directive == "" {
		return ctx
	}
	return context.WithValue(ctx, ctxCompressDir, directive)
}

func compressDirective(ctx context.Context) string {
	v, _ := ctx.Value(ctxCompressDir).(string)
	return v
}

// WithCallerScope separates per-session state (handoff,
// reasoning replay) by credential: a client-profile key must
// never read state the unified key's traffic wrote (#1890).
func WithCallerScope(ctx context.Context, scope string) context.Context {
	if scope == "" {
		return ctx
	}
	return context.WithValue(ctx, ctxCallerScope, scope)
}

func callerScope(ctx context.Context) string {
	v, _ := ctx.Value(ctxCallerScope).(string)
	if v == "" {
		return "unified"
	}
	return v
}

// WithSessionID carries the client's session header
// (x-session-id and friends) into sticky routing.
func WithSessionID(ctx context.Context, id string) context.Context {
	if id == "" {
		return ctx
	}
	return context.WithValue(ctx, ctxSessionID, id)
}

func sessionID(ctx context.Context) string {
	v, _ := ctx.Value(ctxSessionID).(string)
	return v
}

// WithFreshRoute marks an explicit re-roll (playground
// regenerar): sticky must not pin the model that served the
// previous answer, because the owner may have just changed
// the picker — or wants auto to walk its current order again
// from the top. The new served model still becomes the
// sticky one for the following turns.
func WithFreshRoute(ctx context.Context) context.Context {
	return context.WithValue(ctx, ctxFreshRoute, true)
}

func freshRoute(ctx context.Context) bool {
	v, _ := ctx.Value(ctxFreshRoute).(bool)
	return v
}

// WithClientProfile carries a client profile's enforced system
// prompt into the chat engine.
func WithClientProfile(ctx context.Context, systemPrompt string) context.Context {
	return context.WithValue(ctx, ctxClientPrompt, systemPrompt)
}

func clientPrompt(ctx context.Context) string {
	v, _ := ctx.Value(ctxClientPrompt).(string)
	return v
}

// WithRequestMeta records who is calling (IP, user agent, agent
// name) so requests rows carry the original's client columns.
func WithRequestMeta(ctx context.Context, ip, ua string) context.Context {
	ctx = context.WithValue(ctx, ctxClientIP, ip)
	ctx = context.WithValue(ctx, ctxClientUA, ua)
	ctx = context.WithValue(ctx, ctxClientAgent, classifyAgent(ua))
	return ctx
}

func requestMeta(ctx context.Context) (ip, ua, agent string) {
	ip, _ = ctx.Value(ctxClientIP).(string)
	ua, _ = ctx.Value(ctxClientUA).(string)
	agent, _ = ctx.Value(ctxClientAgent).(string)
	return ip, ua, agent
}

// classifyAgent names the calling agent from its user agent, the
// original's client classifier in miniature.
func classifyAgent(ua string) string {
	lower := strings.ToLower(ua)
	for _, pair := range [][2]string{
		{"claude-code", "claude-code"}, {"claude code", "claude-code"},
		{"codex", "codex"}, {"cline", "cline"}, {"roo", "roo-code"},
		{"continue", "continue"}, {"aider", "aider"},
		{"opencode", "opencode"}, {"goose", "goose"},
		{"qwen", "qwen-code"}, {"kilo", "kilo-code"},
		{"crush", "crush"}, {"cursor", "cursor"},
		{"open-webui", "open-webui"}, {"litellm", "litellm"},
		{"ollama", "ollama"}, {"gemini", "gemini-cli"},
	} {
		if strings.Contains(lower, pair[0]) {
			return pair[1]
		}
	}
	return ""
}

// classifyModelError decides whether a provider 4xx is about this
// model/key/parameter dialect (fail over to the next candidate)
// or about the client's request itself (return it). The original
// has a 53 KB classifier; this covers the failures free providers
// actually produce: context overflow, unsupported tools/params,
// retired or unknown models, access denied for this key.
func classifyModelError(status int, message string) bool {
	if status == 404 || status == 410 {
		return true
	}
	if status != 400 && status != 422 {
		return false
	}
	lower := strings.ToLower(message)
	for _, needle := range []string{
		"context", "too long", "too large", "maximum", "exceeds",
		"tool", "function call", "function_call", "unsupported",
		"not supported", "does not support", "model not found",
		"does not exist", "no such model", "invalid model",
		"retired", "deprecated", "decommissioned", "access denied",
		"not available", "unavailable", "parameter", "unknown field",
		"unrecognized", "unexpected", "max_tokens", "max_completion",
		"stream_options", "reasoning", "thinking", "temperature",
		"top_p", "seed", "logprobs", "logit_bias", "response_format",
		"json_schema", "structured", "vision", "image", "multimodal",
		"content filter", "safety", "blocked",
	} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

// keysForModel applies a key's model scope: a key restricted to
// listed model ids is never tried for other models.
func keysForModel(keys []Key, model Model) []Key {
	out := keys[:0:0]
	for _, k := range keys {
		if strings.TrimSpace(k.ModelScope) == "" {
			out = append(out, k)
			continue
		}
		var scope []string
		if json.Unmarshal([]byte(k.ModelScope), &scope) != nil {
			out = append(out, k)
			continue
		}
		for _, id := range scope {
			if id == model.ModelID || id == model.Platform+"/"+model.ModelID {
				out = append(out, k)
				break
			}
		}
	}
	return out
}

// requestedMaxTokens reads max_tokens/max_completion_tokens.
func requestedMaxTokens(raw []byte) int64 {
	var parsed struct {
		MaxTokens           int64 `json:"max_tokens"`
		MaxCompletionTokens int64 `json:"max_completion_tokens"`
	}
	if json.Unmarshal(raw, &parsed) != nil {
		return 0
	}
	if parsed.MaxTokens > 0 {
		return parsed.MaxTokens
	}
	return parsed.MaxCompletionTokens
}

// filterCandidates applies the routing filters the original has
// and GoLLM lacked: context-window fit (estimate x1.25 + output
// reserve), tool capability when tools are declared, and the
// operator's min-context floor. A filter that would empty the
// chain is skipped: trying a too-small model beats refusing.
func (s *Service) filterCandidates(ctx context.Context, candidates []Model, raw []byte) []Model {
	if minText := s.setting(ctx, "min_context_window"); minText != "" {
		if minCtx, err := strconv.ParseInt(minText, 10, 64); err == nil && minCtx > 0 {
			var kept []Model
			for _, m := range candidates {
				if m.ContextWindow == 0 || m.ContextWindow >= minCtx {
					kept = append(kept, m)
				}
			}
			if len(kept) > 0 {
				candidates = kept
			}
		}
	}
	estimated := EstimateTokens(raw)
	if estimated > 0 {
		reserve := requestedMaxTokens(raw)
		if reserve <= 0 || reserve > 2000 {
			reserve = 2000
		}
		need := estimated*5/4 + reserve
		var kept []Model
		for _, m := range candidates {
			if m.ContextWindow == 0 || m.ContextWindow >= need {
				kept = append(kept, m)
			}
		}
		if len(kept) > 0 {
			candidates = kept
		}
	}
	if declaresTools(raw) {
		var kept []Model
		for _, m := range candidates {
			if m.SupportsTools {
				kept = append(kept, m)
			}
		}
		if len(kept) > 0 {
			candidates = kept
		}
	}
	return candidates
}

// normalizeInboundMessages repairs the history dialects strict
// providers reject: tool_call arguments as an object (must be a
// JSON string), missing tool_call id/type, content parts without
// a type. The raw body is otherwise forwarded untouched.
func normalizeInboundMessages(fields map[string]json.RawMessage) {
	rawMsgs, ok := fields["messages"]
	if !ok {
		return
	}
	var messages []map[string]json.RawMessage
	if json.Unmarshal(rawMsgs, &messages) != nil {
		return
	}
	changed := false
	for _, msg := range messages {
		if rawCalls, ok := msg["tool_calls"]; ok {
			var calls []map[string]json.RawMessage
			if json.Unmarshal(rawCalls, &calls) == nil {
				for _, call := range calls {
					if _, ok := call["id"]; !ok {
						call["id"], _ = json.Marshal(newID("call_"))
						changed = true
					}
					if _, ok := call["type"]; !ok {
						call["type"] = json.RawMessage(`"function"`)
						changed = true
					}
					if rawFn, ok := call["function"]; ok {
						var fn map[string]json.RawMessage
						if json.Unmarshal(rawFn, &fn) == nil {
							if args, ok := fn["arguments"]; ok && len(args) > 0 && args[0] == '{' {
								encoded, _ := json.Marshal(string(args))
								fn["arguments"] = encoded
								call["function"], _ = json.Marshal(fn)
								changed = true
							}
						}
					}
				}
				msg["tool_calls"], _ = json.Marshal(calls)
			}
		}
		if rawContent, ok := msg["content"]; ok && len(rawContent) > 0 && rawContent[0] == '[' {
			var parts []map[string]json.RawMessage
			if json.Unmarshal(rawContent, &parts) == nil {
				for _, part := range parts {
					if _, ok := part["type"]; !ok {
						if _, hasText := part["text"]; hasText {
							part["type"] = json.RawMessage(`"text"`)
							changed = true
						}
					}
				}
				msg["content"], _ = json.Marshal(parts)
			}
		}
	}
	if changed {
		fields["messages"], _ = json.Marshal(messages)
	}
}

// repairToolArgs unwraps double-encoded argument JSON (a string
// containing the object) that breaks agent clients expecting an
// object, and strips markdown fences around the arguments.
func repairToolArgs(args string) string {
	trimmed := strings.TrimSpace(args)
	if strings.HasPrefix(trimmed, "```") {
		trimmed = stripJSONFence(trimmed)
	}
	var asString string
	if json.Unmarshal([]byte(trimmed), &asString) == nil {
		inner := strings.TrimSpace(asString)
		if json.Valid([]byte(inner)) && (strings.HasPrefix(inner, "{") || strings.HasPrefix(inner, "[")) {
			return inner
		}
	}
	if trimmed == "" {
		return "{}"
	}
	return args
}

// fusionChat serves the virtual "fusion" model (§66): a panel of
// usable auto models answers in parallel and a judge synthesizes
// one answer. Panel size, judge model and timeout are settings
// (gollm_fusion_*); "fusion:<modelo>" fija el juez por petición.
// Si el juez falla, se devuelve la respuesta de panel más larga
// en vez de un error: el panel ya gastó cuota y respondió.
func (s *Service) fusionChat(ctx context.Context, raw []byte, req chatRequest) Result {
	panelSize := 4
	if v, err := strconv.Atoi(strings.TrimSpace(s.setting(ctx, "gollm_fusion_panel_size"))); err == nil && v > 0 {
		panelSize = min(v, 8)
	}
	if v, err := strconv.Atoi(strings.TrimSpace(s.setting(ctx, "gollm_fusion_timeout_seconds"))); err == nil && v > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(v)*time.Second)
		defer cancel()
	}
	auto, err := s.Store.AutoModels(ctx)
	if err != nil {
		return Result{Status: 500, Body: ErrorBody(err.Error(), "server_error", "store_error")}
	}
	type panelist struct {
		model    Model
		platform Platform
		key      Key
	}
	var panel []panelist
	for _, m := range auto {
		if len(panel) >= panelSize {
			break
		}
		platform, ok := Platforms[m.Platform]
		if !ok {
			continue
		}
		keys, err := s.Store.KeysFor(ctx, m)
		if err != nil {
			continue
		}
		usable := keysForModel(s.usableKeys(keys), m)
		if len(usable) == 0 {
			continue
		}
		panel = append(panel, panelist{m, platform, usable[0]})
	}
	if len(panel) == 0 {
		return Result{Status: 503, Body: ErrorBody(
			"ningún modelo de auto tiene una API key utilizable para fusion",
			"server_error", "no_key_available")}
	}
	// Panel calls are non-streaming copies of the request.
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return Result{Status: 400, Body: ErrorBody("cuerpo no es JSON válido", "invalid_request_error", "invalid_json")}
	}
	delete(fields, "fusion")
	fields["stream"] = json.RawMessage("false")
	panelRaw, _ := json.Marshal(fields)
	panelReq := chatRequest{Model: "auto", Stream: false}

	answers := make([]string, len(panel))
	panelIn := make([]int64, len(panel))
	panelOut := make([]int64, len(panel))
	var wg sync.WaitGroup
	for i, p := range panel {
		wg.Add(1)
		go func(i int, p panelist) {
			defer wg.Done()
			res, _, done := s.attempt(ctx, panelRaw, panelReq, p.model, p.platform, p.key, attemptOpts{})
			if !done {
				return
			}
			if ans, err := parseChatAnswer(res.body); err == nil {
				answers[i] = ans.Text
				panelIn[i], panelOut[i] = ans.InputTokens, ans.OutputTokens
			}
		}(i, p)
	}
	wg.Wait()
	var got []string
	var usageIn, usageOut int64
	best := ""
	for i, a := range answers {
		if strings.TrimSpace(a) != "" {
			got = append(got, fmt.Sprintf("Respuesta %d (modelo %s):\n%s", i+1, panel[i].model.ModelID, a))
			usageIn += panelIn[i]
			usageOut += panelOut[i]
			if len(a) > len(best) {
				best = a
			}
		}
	}
	if len(got) == 0 {
		return Result{Status: 502, Body: ErrorBody("todos los proveedores del panel fusion fallaron", "server_error", "upstream_error")}
	}
	if len(got) == 1 {
		// One survivor: its answer is the answer.
		body, _ := json.Marshal(map[string]any{
			"id": newID("chatcmpl-"), "object": "chat.completion",
			"created": s.now().Unix(), "model": "fusion",
			"choices": []map[string]any{{
				"index": 0, "finish_reason": "stop",
				"message": map[string]any{"role": "assistant", "content": strings.TrimSpace(strings.SplitN(got[0], ":\n", 2)[1])},
			}},
			"usage": map[string]any{"prompt_tokens": usageIn, "completion_tokens": usageOut, "total_tokens": usageIn + usageOut},
		})
		if req.Stream {
			return s.streamSynthetic(body)
		}
		return Result{Status: 200, Body: body, Platform: panel[0].model.Platform, ServedModel: "fusion",
			InputTokens: usageIn, OutputTokens: usageOut}
	}
	judgePrompt := "Eres un juez que sintetiza varias respuestas de modelos distintos a la misma petición. " +
		"Produce una única respuesta final, correcta y completa, quedándote con lo mejor de cada una y descartando errores. " +
		"No menciones el panel ni que hubo varias respuestas.\n\n" + strings.Join(got, "\n\n---\n\n")
	judgeModel := strings.TrimSpace(s.setting(ctx, "gollm_fusion_judge_model"))
	if suffix := strings.TrimPrefix(req.Model, "fusion:"); suffix != req.Model && strings.TrimSpace(suffix) != "" {
		judgeModel = strings.TrimSpace(suffix)
	}
	if judgeModel == "" {
		judgeModel = "auto"
	}
	judgeFields := map[string]any{
		"model": judgeModel, "stream": false,
		"messages": []map[string]any{{"role": "user", "content": judgePrompt}},
	}
	if temp, err := strconv.ParseFloat(strings.TrimSpace(s.setting(ctx, "gollm_fusion_judge_temperature")), 64); err == nil {
		judgeFields["temperature"] = temp
	}
	judgeBody, _ := json.Marshal(judgeFields)
	judge := s.chatOnce(ctx, judgeBody)
	ans, err := parseChatAnswer(judge.Body)
	if judge.Status != 200 || err != nil || strings.TrimSpace(ans.Text) == "" {
		// Juez caído: la mejor respuesta del panel, no un error.
		body, _ := json.Marshal(map[string]any{
			"id": newID("chatcmpl-"), "object": "chat.completion",
			"created": s.now().Unix(), "model": "fusion",
			"choices": []map[string]any{{
				"index": 0, "finish_reason": "stop",
				"message": map[string]any{"role": "assistant", "content": strings.TrimSpace(best)},
			}},
			"usage": map[string]any{
				"prompt_tokens": usageIn, "completion_tokens": usageOut,
				"total_tokens": usageIn + usageOut,
			},
		})
		if req.Stream {
			return s.streamSynthetic(body)
		}
		return Result{Status: 200, Body: body, ServedModel: "fusion",
			InputTokens: usageIn, OutputTokens: usageOut}
	}
	usageIn += ans.InputTokens
	usageOut += ans.OutputTokens
	body, _ := json.Marshal(map[string]any{
		"id": newID("chatcmpl-"), "object": "chat.completion",
		"created": s.now().Unix(), "model": "fusion",
		"choices": []map[string]any{{
			"index": 0, "finish_reason": "stop",
			"message": map[string]any{"role": "assistant", "content": ans.Text},
		}},
		"usage": map[string]any{
			"prompt_tokens": usageIn, "completion_tokens": usageOut,
			"total_tokens": usageIn + usageOut,
		},
	})
	if req.Stream {
		res := s.streamSynthetic(body)
		res.Platform, res.ServedModel = judge.Platform, "fusion"
		return res
	}
	judge.Body = body
	judge.ServedModel = "fusion"
	judge.InputTokens, judge.OutputTokens = usageIn, usageOut
	return judge
}

// streamSynthetic renders a finished chat body as one SSE chunk
// plus [DONE], for surfaces that synthesize their answer.
func (s *Service) streamSynthetic(body []byte) Result {
	ans, _ := parseChatAnswer(body)
	text, model := "", "fusion"
	if ans != nil {
		text = ans.Text
	}
	chunk, _ := json.Marshal(map[string]any{
		"id": newID("chatcmpl-"), "object": "chat.completion.chunk",
		"created": s.now().Unix(), "model": model,
		"choices": []map[string]any{{
			"index": 0, "finish_reason": "stop",
			"delta": map[string]any{"role": "assistant", "content": text},
		}},
	})
	payload := "data: " + string(chunk) + "\n\ndata: [DONE]\n\n"
	return Result{
		Status: 200, Stream: &syntheticStream{Reader: strings.NewReader(payload)},
		Finish: func(int64, int64, error) {},
	}
}

type syntheticStream struct{ *strings.Reader }

func (s *syntheticStream) Close() error { return nil }

// peekFirstToken reads SSE events until one carries useful
// content (text, refusal, tool delta) or the stream ends/errors.
// Reasoning alone does not count: a reasoning-only stream that
// then dies must fail over, not reach the client. The buffered
// prefix is replayed through the returned reader.
func peekFirstToken(src io.ReadCloser, onFirstByte func()) (io.ReadCloser, bool, error) {
	reader := bufio.NewReader(src)
	var prefix bytes.Buffer
	for {
		line, err := reader.ReadString('\n')
		if len(line) > 0 && onFirstByte != nil {
			onFirstByte()
			onFirstByte = nil
		}
		prefix.WriteString(line)
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "data:") {
			payload := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
			if payload == "[DONE]" {
				return nil, false, nil
			}
			var probe struct {
				Error *struct {
					Message string `json:"message"`
				} `json:"error"`
			}
			if json.Unmarshal([]byte(payload), &probe) == nil && probe.Error != nil && probe.Error.Message != "" {
				return nil, false, fmt.Errorf("error del proveedor en stream: %s", probe.Error.Message)
			}
			if chunk, _ := parseChatChunk(payload); chunk != nil {
				if chunk.Text != "" || chunk.Refusal != "" || len(chunk.ToolDeltas) > 0 {
					return &prefixReader{
						Reader: io.MultiReader(&prefix, reader),
						closer: src,
					}, true, nil
				}
				if chunk.FinishReason != "" && chunk.Reasoning == "" {
					return nil, false, nil
				}
			}
		}
		if err != nil {
			if err == io.EOF {
				return nil, false, nil
			}
			return nil, false, err
		}
		if prefix.Len() > 1<<20 {
			// A megabyte of reasoning with no answer yet: hand
			// the stream over rather than buffering forever.
			return &prefixReader{
				Reader: io.MultiReader(&prefix, reader),
				closer: src,
			}, true, nil
		}
	}
}

type prefixReader struct {
	io.Reader
	closer io.Closer
}

func (p *prefixReader) Close() error { return p.closer.Close() }

var _ = time.Now
