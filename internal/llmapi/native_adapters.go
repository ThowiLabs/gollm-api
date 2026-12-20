package llmapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Adaptadores nativos no OpenAI-compat (punto 4, §63).
//
// Inventario contra la referencia (server/src/providers): la
// mayoría ya viaja por el adaptador OpenAI-compat genérico o por
// su endpoint compat oficial (google, cloudflare, cohere, zhipu).
// Los nativos de texto viables que faltaban:
//
//   - sail: Responses en background con polling (no hay
//     /chat/completions). Adaptador completo abajo.
//   - puter: drivers/call nativo con modelos fijados
//     (puter_models.go). Sin tools, como el original.
//   - google nativo: generateContent/streamGenerateContent,
//     opt-in con gollm_google_native=1 (el compat sigue por
//     defecto; el nativo da function calling y usage reales de
//     Gemini sin la capa compat).
//   - cohere: el original usa el endpoint compat pero sanea las
//     tools (additionalProperties/$schema rompen su validador);
//     ese saneo entra aquí.
//   - nutrient y silvr: OpenAI-compat que faltaban en el registro.
//
// No viables como chat de texto y documentados como aparcados:
// freeai (solo voz/embeddings, supportsChat=false en el
// original), tanod (embeddings/decisión sin key), apify/hfspaces/
// roboflow/cloudinary (media/especialistas), rime/speechflow/
// speechify/sttai/freetts/varosity/voice-gateways (voz),
// brave/exa/firecrawl/keenable/linkup/outcrawl/parallel/
// serpsearch/tavily/tinyfish (búsqueda, ya en search.go),
// decision-only (decisión, ya en decision.go). AI Horde, ACLIDE,
// JamAI y Moondream ya viajan por su endpoint OpenAI-compat.

func (s *Service) nativeAdapterEnabled(ctx context.Context, platform string) bool {
	switch platform {
	case "sail", "puter":
		return true
	case "google":
		v := strings.ToLower(s.setting(ctx, "gollm_google_native"))
		return v == "1" || v == "true" || v == "on"
	}
	return false
}

// sanitizeCohereBody quita de las tools las claves de JSON Schema
// que el validador compat de Cohere rechaza.
func sanitizeCohereBody(body []byte) []byte {
	var fields map[string]any
	if json.Unmarshal(body, &fields) != nil {
		return body
	}
	tools, ok := fields["tools"].([]any)
	if !ok {
		return body
	}
	var strip func(v any) any
	strip = func(v any) any {
		switch t := v.(type) {
		case map[string]any:
			out := make(map[string]any, len(t))
			for k, val := range t {
				if k == "additionalProperties" || k == "$schema" {
					continue
				}
				out[k] = strip(val)
			}
			return out
		case []any:
			out := make([]any, len(t))
			for i, val := range t {
				out[i] = strip(val)
			}
			return out
		default:
			return v
		}
	}
	fields["tools"] = strip(tools)
	if encoded, err := json.Marshal(fields); err == nil {
		return encoded
	}
	return body
}

type nativeOutcome struct {
	status int
	body   []byte // OpenAI chat.completion o error upstream crudo
	stream io.ReadCloser
	errMsg string
}

// runNativeAdapter ejecuta el intento nativo y devuelve el cuerpo
// ya en formato OpenAI (o stream SSE OpenAI).
func (s *Service) runNativeAdapter(ctx context.Context, body []byte, req chatRequest, model Model, base, bearer string) nativeOutcome {
	switch model.Platform {
	case "sail":
		return s.sailAttempt(ctx, body, req, model, base, bearer)
	case "puter":
		return s.puterAttempt(ctx, body, req, model, base, bearer)
	case "google":
		return s.googleNativeAttempt(ctx, body, req, model, base, bearer)
	}
	return nativeOutcome{status: 502, errMsg: "sin adaptador nativo para " + model.Platform}
}

func (s *Service) nativePost(ctx context.Context, url, bearer string, payload any, timeout time.Duration) (int, []byte, http.Header, error) {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return 0, nil, nil, err
	}
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(encoded))
	if err != nil {
		return 0, nil, nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if bearer != "" && bearer != "no-key" && bearer != "none" {
		httpReq.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := s.clientCtx(ctx).Do(httpReq)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	return resp.StatusCode, respBody, resp.Header, err
}

func openAICompletion(modelID, content string, toolCalls []map[string]any, finish string, in, out int64, now time.Time) []byte {
	message := map[string]any{"role": "assistant", "content": content}
	if len(toolCalls) > 0 {
		message["tool_calls"] = toolCalls
		if finish == "" || finish == "stop" {
			finish = "tool_calls"
		}
	}
	if finish == "" {
		finish = "stop"
	}
	body, _ := json.Marshal(map[string]any{
		"id": "chatcmpl-native", "object": "chat.completion", "created": now.Unix(),
		"model": modelID,
		"choices": []map[string]any{{
			"index": 0, "message": message, "finish_reason": finish,
		}},
		"usage": map[string]any{
			"prompt_tokens": in, "completion_tokens": out, "total_tokens": in + out,
		},
	})
	return body
}

// sseFromCompletion sintetiza un stream SSE OpenAI desde una
// respuesta completa (Sail/Puter sin stream real útil, como el
// original hace con Sail).
func sseFromCompletion(body []byte) io.ReadCloser {
	var parsed struct {
		Model   string `json:"model"`
		Choices []struct {
			Message struct {
				Content   string           `json:"content"`
				ToolCalls []map[string]any `json:"tool_calls"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage json.RawMessage `json:"usage"`
	}
	_ = json.Unmarshal(body, &parsed)
	var b strings.Builder
	chunk := func(delta map[string]any, finish any, usage json.RawMessage) {
		payload := map[string]any{
			"id": "chatcmpl-native", "object": "chat.completion.chunk",
			"created": time.Now().Unix(), "model": parsed.Model,
			"choices": []map[string]any{{"index": 0, "delta": delta, "finish_reason": finish}},
		}
		if usage != nil {
			payload["usage"] = usage
		}
		encoded, _ := json.Marshal(payload)
		b.WriteString("data: " + string(encoded) + "\n\n")
	}
	chunk(map[string]any{"role": "assistant"}, nil, nil)
	if len(parsed.Choices) > 0 {
		c := parsed.Choices[0]
		if c.Message.Content != "" {
			chunk(map[string]any{"content": c.Message.Content}, nil, nil)
		}
		if len(c.Message.ToolCalls) > 0 {
			calls := make([]map[string]any, len(c.Message.ToolCalls))
			for i, call := range c.Message.ToolCalls {
				copyCall := map[string]any{}
				for k, v := range call {
					copyCall[k] = v
				}
				copyCall["index"] = i
				calls[i] = copyCall
			}
			chunk(map[string]any{"tool_calls": calls}, nil, nil)
		}
		finish := c.FinishReason
		if finish == "" {
			finish = "stop"
		}
		chunk(map[string]any{}, finish, parsed.Usage)
	}
	b.WriteString("data: [DONE]\n\n")
	return io.NopCloser(strings.NewReader(b.String()))
}

func chatFields(body []byte) map[string]any {
	var fields map[string]any
	_ = json.Unmarshal(body, &fields)
	if fields == nil {
		fields = map[string]any{}
	}
	return fields
}

func messageTextOf(content any) string {
	switch t := content.(type) {
	case string:
		return t
	case []any:
		var parts []string
		for _, part := range t {
			if m, ok := part.(map[string]any); ok {
				if text, ok := m["text"].(string); ok {
					parts = append(parts, text)
				}
			}
		}
		return strings.Join(parts, "")
	}
	return ""
}

// --- Sail: Responses background + polling ---

func (s *Service) sailAttempt(ctx context.Context, body []byte, req chatRequest, model Model, base, bearer string) nativeOutcome {
	fields := chatFields(body)
	var input []map[string]any
	messages, _ := fields["messages"].([]any)
	for _, rawMsg := range messages {
		msg, _ := rawMsg.(map[string]any)
		role, _ := msg["role"].(string)
		text := messageTextOf(msg["content"])
		if role == "tool" {
			callID, _ := msg["tool_call_id"].(string)
			if callID == "" {
				callID = "unknown_call"
			}
			input = append(input, map[string]any{"type": "function_call_output", "call_id": callID, "output": text})
			continue
		}
		if text != "" {
			input = append(input, map[string]any{"role": role, "content": text})
		}
		if calls, ok := msg["tool_calls"].([]any); ok {
			for _, rawCall := range calls {
				call, _ := rawCall.(map[string]any)
				fn, _ := call["function"].(map[string]any)
				input = append(input, map[string]any{
					"type": "function_call", "call_id": call["id"],
					"name": fn["name"], "arguments": fn["arguments"],
				})
			}
		}
	}
	payload := map[string]any{
		"model": model.ModelID, "input": input, "background": true,
		"metadata": map[string]any{"completion_window": "flex"},
	}
	if v, ok := fields["max_tokens"]; ok {
		payload["max_output_tokens"] = v
	}
	for _, key := range []string{"temperature", "top_p"} {
		if v, ok := fields[key]; ok {
			payload[key] = v
		}
	}
	if effort, ok := fields["reasoning_effort"].(string); ok && effort != "" {
		if model.ModelID == "openai/gpt-oss-120b" && (effort == "none" || effort == "minimal") {
			effort = "low"
		}
		payload["reasoning"] = map[string]any{"effort": effort}
	}
	if tools, ok := fields["tools"].([]any); ok && len(tools) > 0 {
		var sailTools []map[string]any
		for _, rawTool := range tools {
			tool, _ := rawTool.(map[string]any)
			fn, _ := tool["function"].(map[string]any)
			sailTools = append(sailTools, map[string]any{
				"type": "function", "name": fn["name"],
				"description": fn["description"], "parameters": fn["parameters"],
			})
		}
		payload["tools"] = sailTools
	}
	root := strings.TrimRight(base, "/")
	timeout := s.providerTimeout(model.Platform)
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	deadline := time.Now().Add(timeout)
	status, respBody, _, err := s.nativePost(ctx, root+"/responses", bearer, payload, 30*time.Second)
	if err != nil {
		return nativeOutcome{status: 502, errMsg: err.Error()}
	}
	for {
		if status < 200 || status >= 300 {
			return nativeOutcome{status: status, body: respBody, errMsg: upstreamMessage(respBody, status)}
		}
		var parsed struct {
			ID     string `json:"id"`
			Status string `json:"status"`
			Output []struct {
				Type    string `json:"type"`
				CallID  string `json:"call_id"`
				Name    string `json:"name"`
				Args    string `json:"arguments"`
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"output"`
			Usage struct {
				InputTokens  int64 `json:"input_tokens"`
				OutputTokens int64 `json:"output_tokens"`
			} `json:"usage"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
			IncompleteDetails *struct {
				Reason string `json:"reason"`
			} `json:"incomplete_details"`
		}
		if json.Unmarshal(respBody, &parsed) != nil || parsed.ID == "" {
			return nativeOutcome{status: 502, errMsg: "Sail devolvió una respuesta sin id"}
		}
		switch parsed.Status {
		case "queued", "in_progress":
			if time.Now().After(deadline) {
				return nativeOutcome{status: 502, errMsg: fmt.Sprintf("Sail no completó en %s", timeout)}
			}
			select {
			case <-ctx.Done():
				return nativeOutcome{status: 502, errMsg: ctx.Err().Error()}
			case <-time.After(time.Second):
			}
			pollReq, err := http.NewRequestWithContext(ctx, http.MethodGet, root+"/responses/"+parsed.ID, nil)
			if err != nil {
				return nativeOutcome{status: 502, errMsg: err.Error()}
			}
			pollReq.Header.Set("Authorization", "Bearer "+bearer)
			resp, err := s.clientCtx(ctx).Do(pollReq)
			if err != nil {
				return nativeOutcome{status: 502, errMsg: err.Error()}
			}
			respBody, _ = io.ReadAll(io.LimitReader(resp.Body, 64<<20))
			status = resp.StatusCode
			resp.Body.Close()
			continue
		case "failed", "cancelled":
			msg := parsed.Status
			if parsed.Error != nil && parsed.Error.Message != "" {
				msg = parsed.Error.Message
			}
			return nativeOutcome{status: 502, errMsg: "Sail: " + msg}
		case "completed", "incomplete":
			var text strings.Builder
			var toolCalls []map[string]any
			for _, item := range parsed.Output {
				if item.Type == "message" {
					for _, c := range item.Content {
						if c.Type == "output_text" {
							text.WriteString(c.Text)
						}
					}
				}
				if item.Type == "function_call" && item.Name != "" {
					toolCalls = append(toolCalls, map[string]any{
						"id": item.CallID, "type": "function",
						"function": map[string]any{"name": item.Name, "arguments": item.Args},
					})
				}
			}
			finish := "stop"
			if parsed.Status == "incomplete" && parsed.IncompleteDetails != nil &&
				parsed.IncompleteDetails.Reason == "max_output_tokens" {
				finish = "length"
			}
			completion := openAICompletion(model.ModelID, text.String(), toolCalls, finish,
				parsed.Usage.InputTokens, parsed.Usage.OutputTokens, s.now())
			if req.Stream {
				return nativeOutcome{status: 200, stream: sseFromCompletion(completion)}
			}
			return nativeOutcome{status: 200, body: completion}
		default:
			return nativeOutcome{status: 502, errMsg: "Sail devolvió estado inesperado: " + parsed.Status}
		}
	}
}

// --- Puter: drivers/call ---

func (s *Service) puterAttempt(ctx context.Context, body []byte, req chatRequest, model Model, base, bearer string) nativeOutcome {
	wire, ok := puterPinnedModels[model.ModelID]
	if !ok {
		return nativeOutcome{status: 400, errMsg: "modelo Puter no soportado: " + model.ModelID}
	}
	fields := chatFields(body)
	if tools, ok := fields["tools"].([]any); ok && len(tools) > 0 {
		return nativeOutcome{status: 400, errMsg: "Puter no soporta tool calls"}
	}
	args := map[string]any{
		"model": wire, "messages": fields["messages"], "stream": false,
		"normalize": true, "refusalFallback": false,
	}
	for _, key := range []string{"max_tokens", "temperature", "top_p", "stop"} {
		if v, ok := fields[key]; ok {
			args[key] = v
		}
	}
	payload := map[string]any{
		"interface": "puter-chat-completion", "driver": "ai-chat",
		"method": "complete", "args": args,
	}
	root := strings.TrimRight(base, "/")
	status, respBody, _, err := s.nativePost(ctx, root+"/drivers/call", bearer, payload, s.providerTimeout(model.Platform))
	if err != nil {
		return nativeOutcome{status: 502, errMsg: err.Error()}
	}
	if status < 200 || status >= 300 {
		return nativeOutcome{status: status, body: respBody, errMsg: upstreamMessage(respBody, status)}
	}
	var parsed struct {
		Error  json.RawMessage `json:"error"`
		Result *struct {
			Error   json.RawMessage `json:"error"`
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
			Usage        struct {
				PromptTokens     int64 `json:"prompt_tokens"`
				CompletionTokens int64 `json:"completion_tokens"`
				InputTokens      int64 `json:"input_tokens"`
				OutputTokens     int64 `json:"output_tokens"`
			} `json:"usage"`
			UsageDetails *struct {
				FallbackModel string `json:"fallbackModel"`
			} `json:"usageDetails"`
		} `json:"result"`
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	}
	if json.Unmarshal(respBody, &parsed) != nil {
		return nativeOutcome{status: 502, errMsg: "Puter devolvió JSON inválido"}
	}
	result := parsed.Result
	contentRaw := parsed.Message.Content
	finish := parsed.FinishReason
	var in, out int64
	if result != nil {
		if len(result.Error) > 0 && string(result.Error) != "null" {
			return nativeOutcome{status: 502, errMsg: "Puter devolvió un error"}
		}
		if result.UsageDetails != nil && result.UsageDetails.FallbackModel != "" {
			return nativeOutcome{status: 502, errMsg: "Puter sustituyó el modelo"}
		}
		contentRaw = result.Message.Content
		finish = result.FinishReason
		in = result.Usage.PromptTokens + result.Usage.InputTokens
		out = result.Usage.CompletionTokens + result.Usage.OutputTokens
	}
	var content string
	if json.Unmarshal(contentRaw, &content) != nil {
		var parts []struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(contentRaw, &parts)
		for _, p := range parts {
			content += p.Text
		}
	}
	if strings.TrimSpace(content) == "" {
		return nativeOutcome{status: 502, errMsg: "Puter devolvió una respuesta vacía"}
	}
	completion := openAICompletion(model.ModelID, content, nil, finish, in, out, s.now())
	if req.Stream {
		return nativeOutcome{status: 200, stream: sseFromCompletion(completion)}
	}
	return nativeOutcome{status: 200, body: completion}
}

// --- Google nativo: generateContent ---

func googleNativeBody(body []byte) map[string]any {
	fields := chatFields(body)
	var contents []map[string]any
	var systemParts []map[string]any
	messages, _ := fields["messages"].([]any)
	for _, rawMsg := range messages {
		msg, _ := rawMsg.(map[string]any)
		role, _ := msg["role"].(string)
		text := messageTextOf(msg["content"])
		switch role {
		case "system", "developer":
			if text != "" {
				systemParts = append(systemParts, map[string]any{"text": text})
			}
		case "assistant":
			parts := []map[string]any{}
			if text != "" {
				parts = append(parts, map[string]any{"text": text})
			}
			if calls, ok := msg["tool_calls"].([]any); ok {
				for _, rawCall := range calls {
					call, _ := rawCall.(map[string]any)
					fn, _ := call["function"].(map[string]any)
					var args any
					_ = json.Unmarshal([]byte(fmt.Sprint(fn["arguments"])), &args)
					parts = append(parts, map[string]any{"functionCall": map[string]any{
						"name": fn["name"], "args": args,
					}})
				}
			}
			if len(parts) > 0 {
				contents = append(contents, map[string]any{"role": "model", "parts": parts})
			}
		case "tool":
			name, _ := msg["name"].(string)
			if name == "" {
				name = "tool"
			}
			contents = append(contents, map[string]any{"role": "user", "parts": []map[string]any{
				{"functionResponse": map[string]any{"name": name, "response": map[string]any{"result": text}}},
			}})
		default:
			parts := []map[string]any{}
			if text != "" {
				parts = append(parts, map[string]any{"text": text})
			}
			// Imágenes data URL -> inlineData.
			if contentParts, ok := msg["content"].([]any); ok {
				for _, rawPart := range contentParts {
					part, _ := rawPart.(map[string]any)
					if part["type"] != "image_url" {
						continue
					}
					imageURL, _ := part["image_url"].(map[string]any)
					url, _ := imageURL["url"].(string)
					if strings.HasPrefix(url, "data:") {
						meta, data, found := strings.Cut(strings.TrimPrefix(url, "data:"), ",")
						if found {
							mime := strings.TrimSuffix(meta, ";base64")
							parts = append(parts, map[string]any{"inlineData": map[string]any{
								"mimeType": mime, "data": data,
							}})
						}
					}
				}
			}
			if len(parts) > 0 {
				contents = append(contents, map[string]any{"role": "user", "parts": parts})
			}
		}
	}
	payload := map[string]any{"contents": contents}
	if len(systemParts) > 0 {
		payload["systemInstruction"] = map[string]any{"parts": systemParts}
	}
	generation := map[string]any{}
	if v, ok := fields["temperature"]; ok {
		generation["temperature"] = v
	}
	if v, ok := fields["top_p"]; ok {
		generation["topP"] = v
	}
	if v, ok := fields["max_tokens"]; ok {
		generation["maxOutputTokens"] = v
	}
	if len(generation) > 0 {
		payload["generationConfig"] = generation
	}
	if tools, ok := fields["tools"].([]any); ok && len(tools) > 0 {
		var declarations []map[string]any
		for _, rawTool := range tools {
			tool, _ := rawTool.(map[string]any)
			fn, _ := tool["function"].(map[string]any)
			declarations = append(declarations, map[string]any{
				"name": fn["name"], "description": fn["description"],
				"parameters": sanitizeGeminiSchema(fn["parameters"]),
			})
		}
		payload["tools"] = []map[string]any{{"functionDeclarations": declarations}}
	}
	return payload
}

func sanitizeGeminiSchema(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			if k == "additionalProperties" || k == "$schema" || k == "strict" {
				continue
			}
			out[k] = sanitizeGeminiSchema(val)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = sanitizeGeminiSchema(val)
		}
		return out
	default:
		return v
	}
}

func googleNativeToOpenAI(respBody []byte, modelID string, now time.Time) ([]byte, string) {
	var parsed struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text         string `json:"text"`
					FunctionCall *struct {
						Name string          `json:"name"`
						Args json.RawMessage `json:"args"`
					} `json:"functionCall"`
				} `json:"parts"`
			} `json:"content"`
			FinishReason string `json:"finishReason"`
		} `json:"candidates"`
		UsageMetadata struct {
			PromptTokenCount     int64 `json:"promptTokenCount"`
			CandidatesTokenCount int64 `json:"candidatesTokenCount"`
		} `json:"usageMetadata"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(respBody, &parsed) != nil {
		return nil, "Google nativo devolvió JSON inválido"
	}
	if parsed.Error != nil && parsed.Error.Message != "" {
		return nil, parsed.Error.Message
	}
	if len(parsed.Candidates) == 0 {
		return nil, "Google nativo no devolvió candidatos"
	}
	candidate := parsed.Candidates[0]
	var text strings.Builder
	var toolCalls []map[string]any
	for i, part := range candidate.Content.Parts {
		text.WriteString(part.Text)
		if part.FunctionCall != nil {
			args := string(part.FunctionCall.Args)
			if args == "" {
				args = "{}"
			}
			toolCalls = append(toolCalls, map[string]any{
				"id": fmt.Sprintf("call_google_%d", i+1), "type": "function",
				"function": map[string]any{"name": part.FunctionCall.Name, "arguments": args},
			})
		}
	}
	finish := "stop"
	if candidate.FinishReason == "MAX_TOKENS" {
		finish = "length"
	}
	return openAICompletion(modelID, text.String(), toolCalls, finish,
		parsed.UsageMetadata.PromptTokenCount, parsed.UsageMetadata.CandidatesTokenCount, now), ""
}

func (s *Service) googleNativeAttempt(ctx context.Context, body []byte, req chatRequest, model Model, base, bearer string) nativeOutcome {
	// base compat es .../v1beta/openai; el nativo cuelga de /v1beta.
	root := strings.TrimSuffix(strings.TrimRight(base, "/"), "/openai")
	payload := googleNativeBody(body)
	if req.Stream {
		encoded, _ := json.Marshal(payload)
		url := root + "/models/" + model.ModelID + ":streamGenerateContent?alt=sse"
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(encoded))
		if err != nil {
			return nativeOutcome{status: 502, errMsg: err.Error()}
		}
		httpReq.Header.Set("Content-Type", "application/json")
		httpReq.Header.Set("x-goog-api-key", bearer)
		resp, err := s.clientCtx(ctx).Do(httpReq)
		if err != nil {
			return nativeOutcome{status: 502, errMsg: err.Error()}
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
			resp.Body.Close()
			return nativeOutcome{status: resp.StatusCode, body: respBody, errMsg: upstreamMessage(respBody, resp.StatusCode)}
		}
		return nativeOutcome{status: 200, stream: newGoogleNativeStream(resp.Body, model.ModelID, s.now())}
	}
	url := root + "/models/" + model.ModelID + ":generateContent"
	encoded, _ := json.Marshal(payload)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(encoded))
	if err != nil {
		return nativeOutcome{status: 502, errMsg: err.Error()}
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("x-goog-api-key", bearer)
	timeoutCtx := ctx
	if timeout := s.providerTimeout(model.Platform); timeout > 0 {
		var cancel context.CancelFunc
		timeoutCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
		httpReq = httpReq.WithContext(timeoutCtx)
	}
	resp, err := s.clientCtx(ctx).Do(httpReq)
	if err != nil {
		return nativeOutcome{status: 502, errMsg: err.Error()}
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nativeOutcome{status: resp.StatusCode, body: respBody, errMsg: upstreamMessage(respBody, resp.StatusCode)}
	}
	completion, errMsg := googleNativeToOpenAI(respBody, model.ModelID, s.now())
	if errMsg != "" {
		return nativeOutcome{status: 502, errMsg: errMsg}
	}
	return nativeOutcome{status: 200, body: completion}
}

// googleNativeStream traduce SSE de Gemini a SSE OpenAI línea a línea.
type googleNativeStream struct {
	src     io.ReadCloser
	modelID string
	now     time.Time
	buf     []byte
	pending []byte
	done    bool
}

func newGoogleNativeStream(src io.ReadCloser, modelID string, now time.Time) *googleNativeStream {
	return &googleNativeStream{src: src, modelID: modelID, now: now}
}

func (g *googleNativeStream) Read(p []byte) (int, error) {
	for len(g.pending) == 0 {
		if g.done {
			return 0, io.EOF
		}
		chunk := make([]byte, 8192)
		n, err := g.src.Read(chunk)
		if n > 0 {
			g.buf = append(g.buf, chunk[:n]...)
			for {
				idx := bytes.IndexByte(g.buf, '\n')
				if idx < 0 {
					break
				}
				line := strings.TrimSpace(string(g.buf[:idx]))
				g.buf = g.buf[idx+1:]
				if !strings.HasPrefix(line, "data:") {
					continue
				}
				data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
				if data == "" || data == "[DONE]" {
					continue
				}
				completion, errMsg := googleNativeToOpenAI([]byte(data), g.modelID, g.now)
				if errMsg != "" {
					continue
				}
				var parsed struct {
					Choices []struct {
						Message struct {
							Content string `json:"content"`
						} `json:"message"`
						FinishReason string `json:"finish_reason"`
					} `json:"choices"`
					Usage json.RawMessage `json:"usage"`
				}
				_ = json.Unmarshal(completion, &parsed)
				if len(parsed.Choices) == 0 {
					continue
				}
				delta := map[string]any{}
				if parsed.Choices[0].Message.Content != "" {
					delta["content"] = parsed.Choices[0].Message.Content
				}
				var finish any
				if parsed.Choices[0].FinishReason == "length" {
					finish = "length"
				}
				payload, _ := json.Marshal(map[string]any{
					"id": "chatcmpl-native", "object": "chat.completion.chunk",
					"created": g.now.Unix(), "model": g.modelID,
					"choices": []map[string]any{{"index": 0, "delta": delta, "finish_reason": finish}},
					"usage":   parsed.Usage,
				})
				g.pending = append(g.pending, []byte("data: "+string(payload)+"\n\n")...)
			}
		}
		if err != nil {
			g.done = true
			g.pending = append(g.pending, []byte("data: [DONE]\n\n")...)
		}
	}
	n := copy(p, g.pending)
	g.pending = g.pending[n:]
	return n, nil
}

func (g *googleNativeStream) Close() error { return g.src.Close() }
