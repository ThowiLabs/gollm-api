package llmapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"app/internal/version"
)

// Text surfaces the original exposes that GoLLM-API lacked
// (PROYECTO.md §39): legacy completions, model retrieve, usage
// ledger, status, moderations, rerank, Codex catalog, OpenAPI.
// All ride the same engine/store, so routing and logging match.

// Completions serves POST /v1/completions over the chat engine.
func (s *Service) Completions(ctx context.Context, raw []byte) Result {
	var req struct {
		Model       string          `json:"model"`
		Prompt      json.RawMessage `json:"prompt"`
		Suffix      string          `json:"suffix"`
		Stream      bool            `json:"stream"`
		N           int             `json:"n"`
		Echo        bool            `json:"echo"`
		MaxTokens   *int64          `json:"max_tokens"`
		Temperature *float64        `json:"temperature"`
		TopP        *float64        `json:"top_p"`
		Stop        json.RawMessage `json:"stop"`
	}
	if json.Unmarshal(raw, &req) != nil || req.Model == "" {
		return Result{Status: 400, Body: ErrorBody("falta el campo model o el cuerpo no es JSON válido", "invalid_request_error", "invalid_model")}
	}
	var prompts []string
	var single string
	if json.Unmarshal(req.Prompt, &single) == nil {
		prompts = []string{single}
	} else if json.Unmarshal(req.Prompt, &prompts) != nil || len(prompts) == 0 {
		return Result{Status: 400, Body: ErrorBody("prompt debe ser texto o lista de textos", "invalid_request_error", "invalid_prompt")}
	}
	n := req.N
	if n <= 0 {
		n = 1
	}
	if n > 4 {
		n = 4
	}
	if req.Stream {
		chatBody := completionChatBody(req.Model, prompts[0], req.Suffix, true, req.MaxTokens, req.Temperature, req.TopP, req.Stop)
		result := s.Chat(ctx, chatBody)
		if result.Stream == nil {
			return result
		}
		transform := newSSETransform(result.Stream, nil, func(chunk *chatChunk) []byte {
			text := chunk.Text
			if text == "" {
				text = chunk.Refusal
			}
			if text == "" && chunk.FinishReason == "" {
				return nil
			}
			var finish any
			if chunk.FinishReason != "" {
				finish = chunk.FinishReason
			}
			body, _ := json.Marshal(map[string]any{
				"id": newID("cmpl-"), "object": "text_completion",
				"created": s.now().Unix(), "model": result.ServedModel,
				"choices": []map[string]any{{
					"index": 0, "text": text, "finish_reason": finish, "logprobs": nil,
				}},
			})
			return []byte("data: " + string(body) + "\n\n")
		}, func(error) []byte { return []byte("data: [DONE]\n\n") })
		return wrapStreamResult(result, transform)
	}
	choices := []map[string]any{}
	var inTokens, outTokens int64
	served := req.Model
	for _, prompt := range prompts {
		for i := 0; i < n; i++ {
			chatBody := completionChatBody(req.Model, prompt, req.Suffix, false, req.MaxTokens, req.Temperature, req.TopP, req.Stop)
			result := s.Chat(ctx, chatBody)
			if result.Status != 200 {
				return result
			}
			ans, err := parseChatAnswer(result.Body)
			if err != nil {
				return Result{Status: 502, Body: ErrorBody("respuesta malformada del proveedor", "server_error", "upstream_error")}
			}
			text := ans.Text
			if text == "" {
				text = ans.Refusal
			}
			if req.Echo {
				text = prompt + text
			}
			served = result.ServedModel
			inTokens += ans.InputTokens
			outTokens += ans.OutputTokens
			choices = append(choices, map[string]any{
				"index": len(choices), "text": text,
				"finish_reason": orStop(ans.FinishReason), "logprobs": nil,
			})
		}
	}
	body, _ := json.Marshal(map[string]any{
		"id": newID("cmpl-"), "object": "text_completion",
		"created": s.now().Unix(), "model": served,
		"choices": choices,
		"usage": map[string]any{
			"prompt_tokens": inTokens, "completion_tokens": outTokens,
			"total_tokens": inTokens + outTokens,
		},
	})
	return Result{Status: 200, Body: body, ServedModel: served,
		InputTokens: inTokens, OutputTokens: outTokens}
}

func orStop(reason string) string {
	if reason == "" {
		return "stop"
	}
	return reason
}

func completionChatBody(model, prompt, suffix string, stream bool, maxTokens *int64, temperature, topP *float64, stop json.RawMessage) []byte {
	content := prompt
	if suffix != "" {
		content = prompt + "\n[continúa el texto y termina enlazando con: " + suffix + "]"
	}
	chat := map[string]any{
		"model": model, "stream": stream,
		"messages": []map[string]any{{"role": "user", "content": content}},
	}
	if maxTokens != nil {
		chat["max_tokens"] = *maxTokens
	}
	if temperature != nil {
		chat["temperature"] = *temperature
	}
	if topP != nil {
		chat["top_p"] = *topP
	}
	if len(stop) > 0 && string(stop) != "null" {
		chat["stop"] = json.RawMessage(stop)
	}
	body, _ := json.Marshal(chat)
	return body
}

// ModelRetrieve serves GET /v1/models/{id} (ids may contain /).
// Windows resolve exactly as in the listing (context_max.go):
// auto:<provider> its provider's servable window, an exact id
// its whole group's.
func (s *Service) ModelRetrieve(ctx context.Context, id string) Result {
	id = strings.TrimSpace(strings.TrimPrefix(id, "models/"))
	entry := func(modelID, ownedBy, name string, contextWindow, maxWindow int64, avail, tools bool) Result {
		obj := map[string]any{
			"id": modelID, "object": "model", "created": 0,
			"owned_by": ownedBy, "name": name, "available": avail,
		}
		if contextWindow > 0 {
			obj["context_window"] = contextWindow
			obj["context_length"] = contextWindow
		}
		if maxWindow > 0 {
			obj["max_context_window"] = maxWindow
		}
		params := []string{"temperature", "top_p", "max_tokens", "stop", "stream"}
		if tools {
			params = append(params, "tools", "tool_choice")
		}
		obj["supported_parameters"] = params
		body, _ := json.Marshal(obj)
		return Result{Status: 200, Body: body}
	}
	models, err := s.Store.EnabledModels(ctx)
	if err != nil {
		return Result{Status: 500, Body: ErrorBody(err.Error(), "server_error", "store_error")}
	}
	if ctxWin, maxWin, avail, found := s.resolveAdvertisedWindow(ctx, id, models); found {
		name := id
		switch {
		case id == "auto":
			name = "Auto (router picks the best available model)"
		case id == "fusion":
			name = "Fusion (panel + judge)"
		case strings.HasPrefix(id, "auto:"):
			name = "Auto (" + strings.TrimPrefix(id, "auto:") + ")"
		default:
			name = id + " (auto)"
		}
		return entry(id, "gollm-api", name, ctxWin, maxWin, avail, id != "fusion")
	}
	availableSet := map[int64]bool{}
	for _, m := range s.availableModels(ctx, models) {
		availableSet[m.DBID] = true
	}
	var rep *Model
	groupAvailable, groupTools := false, false
	for i := range models {
		m := &models[i]
		if m.ModelID != id {
			continue
		}
		if availableSet[m.DBID] {
			groupAvailable = true
			if m.SupportsTools {
				groupTools = true
			}
		}
		if rep == nil || (availableSet[m.DBID] && !availableSet[rep.DBID]) {
			rep = m
		}
	}
	if rep != nil {
		ctxWin, maxWin := s.groupContextWindow(ctx, id, models)
		return entry(rep.ModelID, rep.Platform, rep.DisplayName, ctxWin, maxWin,
			groupAvailable, groupTools || rep.SupportsTools)
	}
	return Result{Status: 404, Body: ErrorBody(
		fmt.Sprintf("el modelo %q no existe en el catálogo o está deshabilitado", id),
		"invalid_request_error", "model_not_found")}
}

// Usage serves GET /v1/usage from the monthly caps ledger.
func (s *Service) Usage(ctx context.Context) Result {
	ledger, ok := s.Store.(interface {
		UsageLedger(ctx context.Context, month string) ([]UsageKeyRow, error)
	})
	if !ok {
		return Result{Status: 501, Body: ErrorBody("usage no disponible en este store", "server_error", "usage_unavailable")}
	}
	now := s.now().UTC()
	month := now.Format("2006-01")
	rows, err := ledger.UsageLedger(ctx, month)
	if err != nil {
		return Result{Status: 500, Body: ErrorBody(err.Error(), "server_error", "store_error")}
	}
	var totalReq, totalTok int64
	byPlatform := map[string]map[string]any{}
	byKey := []map[string]any{}
	for _, r := range rows {
		totalReq += r.Requests
		totalTok += r.Tokens
		agg, ok := byPlatform[r.Platform]
		if !ok {
			agg = map[string]any{"platform": r.Platform, "requests": int64(0), "tokens": int64(0)}
			byPlatform[r.Platform] = agg
		}
		agg["requests"] = agg["requests"].(int64) + r.Requests
		agg["tokens"] = agg["tokens"].(int64) + r.Tokens
		var reqCap, tokCap any
		if r.RequestCap > 0 {
			reqCap = r.RequestCap
		}
		if r.TokenCap > 0 {
			tokCap = r.TokenCap
		}
		byKey = append(byKey, map[string]any{
			"key_id": r.KeyID, "platform": r.Platform, "label": r.Label,
			"requests": r.Requests, "tokens": r.Tokens,
			"monthly_request_cap": reqCap, "monthly_token_cap": tokCap,
		})
	}
	platforms := make([]map[string]any, 0, len(byPlatform))
	for _, agg := range byPlatform {
		platforms = append(platforms, agg)
	}
	sort.Slice(platforms, func(i, j int) bool {
		return platforms[i]["tokens"].(int64) > platforms[j]["tokens"].(int64)
	})
	resets := time.Date(now.Year(), now.Month()+1, 1, 0, 0, 0, 0, time.UTC)
	body, _ := json.Marshal(map[string]any{
		"object": "usage", "month": month,
		"resetsAt": resets.Format(time.RFC3339),
		"requests": totalReq, "tokens": totalTok,
		"byPlatform": platforms, "byKey": byKey,
	})
	return Result{Status: 200, Body: body}
}

// Livez/Readyz/Providers: status for balancers and meta-gateways.
func (s *Service) Livez(ctx context.Context) Result {
	_, err := s.Store.UnifiedKey(ctx)
	status := 200
	dbOK := err == nil
	if !dbOK {
		status = 503
	}
	body, _ := json.Marshal(map[string]any{
		"status": map[bool]string{true: "ok", false: "db_unreachable"}[dbOK],
		"db":     dbOK, "version": "gollm-api",
	})
	return Result{Status: status, Body: body}
}

func (s *Service) Readyz(ctx context.Context) Result {
	models, err := s.Store.AutoModels(ctx)
	if err != nil {
		body, _ := json.Marshal(map[string]any{"status": "db_unreachable"})
		return Result{Status: 503, Body: body}
	}
	for _, m := range models {
		if _, ok := Platforms[m.Platform]; !ok {
			continue
		}
		keys, err := s.Store.KeysFor(ctx, m)
		if err == nil && len(keysForModel(s.usableKeys(keys), m)) > 0 {
			body, _ := json.Marshal(map[string]any{"status": "ready"})
			return Result{Status: 200, Body: body}
		}
	}
	body, _ := json.Marshal(map[string]any{"status": "no_upstreams_configured"})
	return Result{Status: 503, Body: body}
}

func (s *Service) Providers(ctx context.Context) Result {
	models, err := s.Store.EnabledModels(ctx)
	if err != nil {
		return Result{Status: 500, Body: ErrorBody(err.Error(), "server_error", "store_error")}
	}
	type agg struct {
		models int
		rep    Model
	}
	byPlatform := map[string]*agg{}
	for _, m := range models {
		a, ok := byPlatform[m.Platform]
		if !ok {
			a = &agg{rep: m}
			byPlatform[m.Platform] = a
		}
		a.models++
	}
	data := []map[string]any{}
	for platform, a := range byPlatform {
		_, adapter := Platforms[platform]
		hasKey := false
		if keys, err := s.Store.KeysFor(ctx, a.rep); err == nil {
			hasKey = len(s.usableKeys(keys)) > 0
		}
		data = append(data, map[string]any{
			"platform": platform, "models": a.models,
			"adapter": adapter, "has_key": hasKey,
			"name": platform,
		})
	}
	sort.Slice(data, func(i, j int) bool {
		return data[i]["platform"].(string) < data[j]["platform"].(string)
	})
	body, _ := json.Marshal(map[string]any{"object": "list", "data": data})
	return Result{Status: 200, Body: body}
}

// platformKeys returns usable keys for a platform (no model pin).
func (s *Service) platformKeys(ctx context.Context, platform string) []Key {
	keys, err := s.Store.KeysFor(ctx, Model{Platform: platform})
	if err != nil {
		return nil
	}
	return s.usableKeys(keys)
}

// Moderations serves POST /v1/moderations via openai/openrouter/
// nvidia keys, like the original.
func (s *Service) Moderations(ctx context.Context, raw []byte) Result {
	var req struct {
		Input json.RawMessage `json:"input"`
		Model string          `json:"model"`
	}
	if json.Unmarshal(raw, &req) != nil || len(req.Input) == 0 {
		return Result{Status: 400, Body: ErrorBody("falta input", "invalid_request_error", "invalid_input")}
	}
	targets := []struct{ platform, model string }{
		{"openai", "omni-moderation-latest"},
		{"openrouter", "openai/omni-moderation-latest"},
		{"nvidia", "nvidia/llama-3.1-nemoguard-8b-content-safety"},
	}
	var lastErr string
	tried := false
	for _, target := range targets {
		platform, ok := Platforms[target.platform]
		if !ok {
			continue
		}
		for _, key := range s.platformKeys(ctx, target.platform) {
			plain, err := s.decrypt(key)
			if err != nil || plain == "" {
				continue
			}
			tried = true
			payload, _ := json.Marshal(map[string]any{
				"model": target.model, "input": json.RawMessage(req.Input),
			})
			base := platform.BaseURL
			if key.BaseURL != nil && *key.BaseURL != "" {
				base = *key.BaseURL
			}
			// Moderations live at /v1/moderations on the host root
			// for openrouter/nvidia-style bases ending in /v1.
			url := strings.TrimRight(base, "/") + "/moderations"
			status, body, err := s.postJSONAuth(ctx, url, payload, plain)
			if err == nil && status >= 200 && status < 300 {
				keyID := key.ID
				s.Store.RecordAttempt(ctx, Attempt{
					Platform: target.platform, ModelID: target.model,
					KeyID: &keyID, Status: "success", RequestType: "moderation",
				})
				return Result{Status: 200, Body: body, Platform: target.platform, ServedModel: target.model}
			}
			if err != nil {
				lastErr = err.Error()
			} else {
				lastErr = upstreamMessage(body, status)
				s.benchKey(ctx, Model{Platform: target.platform, ModelID: target.model},
					key.ID, status, 0)
			}
		}
	}
	if !tried {
		return Result{Status: 503, Body: ErrorBody(
			"sin key utilizable de openai/openrouter/nvidia para moderación",
			"server_error", "no_key_available")}
	}
	return Result{Status: 502, Body: ErrorBody("moderación falló: "+lastErr, "server_error", "upstream_error")}
}

// Rerank serves POST /v1/rerank: custom Jina-compatible endpoints
// first, then Cohere, like the original.
func (s *Service) Rerank(ctx context.Context, raw []byte) Result {
	var req struct {
		Model     string   `json:"model"`
		Query     string   `json:"query"`
		Documents []string `json:"documents"`
		TopN      *int     `json:"top_n"`
	}
	if json.Unmarshal(raw, &req) != nil || req.Query == "" || len(req.Documents) == 0 {
		return Result{Status: 400, Body: ErrorBody("faltan query/documents", "invalid_request_error", "invalid_rerank")}
	}
	type target struct {
		platform, url, model string
		key                  Key
	}
	var targets []target
	for _, key := range s.platformKeys(ctx, "custom") {
		if key.BaseURL == nil || *key.BaseURL == "" {
			continue
		}
		model := req.Model
		if model == "" {
			model = "rerank"
		}
		targets = append(targets, target{"custom",
			strings.TrimRight(*key.BaseURL, "/") + "/rerank", model, key})
	}
	for _, key := range s.platformKeys(ctx, "cohere") {
		model := req.Model
		if model == "" || model == "rerank" {
			model = "rerank-v3.5"
		}
		targets = append(targets, target{"cohere",
			"https://api.cohere.com/v2/rerank", model, key})
	}
	if len(targets) == 0 {
		return Result{Status: 503, Body: ErrorBody(
			"sin key utilizable de cohere ni endpoint custom para rerank",
			"server_error", "no_key_available")}
	}
	var lastErr string
	for _, target := range targets {
		plain, err := s.decrypt(target.key)
		if err != nil || plain == "" {
			continue
		}
		payloadMap := map[string]any{
			"model": target.model, "query": req.Query,
			"documents": req.Documents,
		}
		if req.TopN != nil {
			payloadMap["top_n"] = *req.TopN
		}
		payload, _ := json.Marshal(payloadMap)
		status, body, err := s.postJSONAuth(ctx, target.url, payload, plain)
		if err == nil && status >= 200 && status < 300 {
			keyID := target.key.ID
			s.Store.RecordAttempt(ctx, Attempt{
				Platform: target.platform, ModelID: target.model,
				KeyID: &keyID, Status: "success", RequestType: "rerank",
			})
			return Result{Status: 200, Body: body, Platform: target.platform, ServedModel: target.model}
		}
		if err != nil {
			lastErr = err.Error()
		} else {
			lastErr = upstreamMessage(body, status)
			s.benchKey(ctx, Model{Platform: target.platform, ModelID: target.model},
				target.key.ID, status, 0)
		}
	}
	return Result{Status: 502, Body: ErrorBody("rerank falló: "+lastErr, "server_error", "upstream_error")}
}

func (s *Service) postJSONAuth(ctx context.Context, url string, payload []byte, bearer string) (int, []byte, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return 0, nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if bearer != "" && bearer != "no-key" {
		httpReq.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := s.clientCtx(ctx).Do(httpReq)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	return resp.StatusCode, body, err
}

// CodexModels serves GET /v1/codex/models, the catalog Codex
// reads from model_catalog_url. Windows match /v1/models
// (context_max.go); the shape demands a number, so an unknown
// window falls back to the auto window, then 128000.
func (s *Service) CodexModels(ctx context.Context) Result {
	models, err := s.Store.EnabledModels(ctx)
	if err != nil {
		return Result{Status: 500, Body: ErrorBody(err.Error(), "server_error", "store_error")}
	}
	autoCtx := s.autoContextWindow(ctx, models)
	if autoCtx == 0 {
		autoCtx = 128000
	}
	autoMax := s.autoMaxContextWindow(ctx, models)
	if autoMax == 0 {
		autoMax = autoCtx
	}
	entry := func(slug, name, desc string, ctxWin, maxWin int64, images bool) map[string]any {
		if ctxWin == 0 {
			ctxWin = autoCtx
		}
		if maxWin < ctxWin {
			maxWin = ctxWin
		}
		return map[string]any{
			"slug": slug, "display_name": name, "description": desc,
			"context_window": ctxWin, "max_context_window": maxWin,
			"supports_reasoning": true, "supports_images": images,
			"base_instructions": "You are Codex, a coding agent. Help the user with software engineering tasks.",
		}
	}
	data := []map[string]any{
		entry("auto", "Auto", "Router picks the best available model", autoCtx, autoMax, true),
	}
	seen := map[string]bool{"auto": true}
	for _, id := range s.virtualModelIDs(ctx, models) {
		ctxWin, maxWin, _, _ := s.resolveAdvertisedWindow(ctx, id, models)
		data = append(data, entry(id, "Auto ("+strings.TrimPrefix(id, "auto:")+")",
			"Named fallback chain served by GoLLM-API", ctxWin, maxWin, true))
		seen[id] = true
	}
	for _, m := range models {
		if seen[m.ModelID] {
			continue
		}
		seen[m.ModelID] = true
		ctxWin, maxWin := s.groupContextWindow(ctx, m.ModelID, models)
		data = append(data, entry(m.ModelID, m.DisplayName,
			m.Platform+" model served by GoLLM-API", ctxWin, maxWin, m.Vision))
	}
	body, _ := json.Marshal(map[string]any{"models": data})
	return Result{Status: 200, Body: body}
}

// OpenAPI serves a minimal spec of the text surface.
func (s *Service) OpenAPI() Result {
	paths := map[string]any{}
	for _, p := range []string{
		"/v1/chat/completions", "/v1/completions", "/v1/responses",
		"/v1/messages", "/v1/messages/count_tokens", "/v1/embeddings",
		"/v1/models", "/v1/models/{id}", "/v1/usage", "/v1/moderations",
		"/v1/rerank", "/v1/search", "/v1/decisions", "/v1/systemone",
		"/v1/text/translate", "/v1/text/summarize",
		"/v1/images/generations", "/v1/audio/speech",
		"/v1/audio/transcriptions", "/v1beta/models",
		"/api/chat", "/api/generate", "/api/tags", "/mcp",
	} {
		paths[p] = map[string]any{"post": map[string]any{
			"summary": p, "responses": map[string]any{"200": map[string]any{"description": "OK"}},
		}}
	}
	body, _ := json.Marshal(map[string]any{
		"openapi": "3.1.0",
		"info": map[string]any{
			"title": "GoLLM-API", "version": version.Version,
			"description": "Gateway OpenAI/Anthropic/Gemini/Ollama compatible sobre proveedores gratuitos.",
		},
		"paths": paths,
	})
	return Result{Status: 200, Body: body}
}
