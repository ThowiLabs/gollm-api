package llmapi

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// Ollama and Gemini client surfaces (PROYECTO.md §39): the doors
// Open WebUI / Ollama clients and Gemini CLI knock on. Both ride
// the chat/embeddings engine; auth and the ollama_emulation gate
// live in the HTTP layer.

func ollamaModelName(name string) string {
	name = strings.TrimSpace(strings.TrimSuffix(name, ":latest"))
	if name == "" {
		return "auto"
	}
	return name
}

// OllamaTags serves GET /api/tags.
func (s *Service) OllamaTags(ctx context.Context) Result {
	models, err := s.Store.EnabledModels(ctx)
	if err != nil {
		return Result{Status: 500, Body: ErrorBody(err.Error(), "server_error", "store_error")}
	}
	modified := s.now().UTC().Format("2006-01-02T15:04:05Z")
	data := []map[string]any{{
		"name": "auto", "model": "auto", "modified_at": modified, "size": 0,
		"details": map[string]any{"family": "gollm-api", "parameter_size": "", "quantization_level": ""},
	}}
	seen := map[string]bool{"auto": true}
	for _, m := range models {
		if seen[m.ModelID] {
			continue
		}
		seen[m.ModelID] = true
		data = append(data, map[string]any{
			"name": m.ModelID, "model": m.ModelID,
			"modified_at": modified, "size": 0,
			"details": map[string]any{
				"family": m.Platform, "parameter_size": m.SizeLabel,
				"quantization_level": "",
			},
		})
	}
	body, _ := json.Marshal(map[string]any{"models": data})
	return Result{Status: 200, Body: body}
}

func (s *Service) OllamaVersion() Result {
	body, _ := json.Marshal(map[string]any{"version": "0.0.0-gollm-api"})
	return Result{Status: 200, Body: body}
}

// OllamaShow serves POST /api/show. The context length is
// the same advertised window as /v1/models (virtual chains
// included); the shape demands a number, so unknown falls
// back to the auto window, then 128000.
func (s *Service) OllamaShow(ctx context.Context, raw []byte) Result {
	var req struct {
		Name  string `json:"name"`
		Model string `json:"model"`
	}
	_ = json.Unmarshal(raw, &req)
	name := ollamaModelName(req.Name)
	if req.Model != "" {
		name = ollamaModelName(req.Model)
	}
	contextWindow := int64(0)
	if models, err := s.Store.EnabledModels(ctx); err == nil {
		if ctxWin, _, _, found := s.resolveAdvertisedWindow(ctx, name, models); found {
			contextWindow = ctxWin
		} else {
			contextWindow, _ = s.groupContextWindow(ctx, name, models)
		}
		if contextWindow == 0 {
			contextWindow = s.autoContextWindow(ctx, models)
		}
	}
	if contextWindow == 0 {
		contextWindow = 128000
	}
	body, _ := json.Marshal(map[string]any{
		"modelfile": "", "parameters": "", "template": "",
		"details": map[string]any{"family": "gollm-api"},
		"model_info": map[string]any{
			"general.architecture": "gollm-api",
			"gollm.context_length": contextWindow,
			"llama.context_length": contextWindow,
		},
		"capabilities": []string{"completion", "tools"},
	})
	return Result{Status: 200, Body: body}
}

type ollamaOptions struct {
	NumPredict  *int64   `json:"num_predict"`
	Temperature *float64 `json:"temperature"`
	TopP        *float64 `json:"top_p"`
	TopK        *int64   `json:"top_k"`
	Stop        []string `json:"stop"`
	Seed        *int64   `json:"seed"`
}

func (o *ollamaOptions) apply(chat map[string]any) {
	if o == nil {
		return
	}
	if o.NumPredict != nil && *o.NumPredict > 0 {
		chat["max_tokens"] = *o.NumPredict
	}
	if o.Temperature != nil {
		chat["temperature"] = *o.Temperature
	}
	if o.TopP != nil {
		chat["top_p"] = *o.TopP
	}
	if o.TopK != nil {
		chat["top_k"] = *o.TopK
	}
	if len(o.Stop) > 0 {
		chat["stop"] = o.Stop
	}
	if o.Seed != nil {
		chat["seed"] = *o.Seed
	}
}

func ollamaFormat(chat map[string]any, format json.RawMessage) {
	if len(format) == 0 || string(format) == "null" {
		return
	}
	var name string
	if json.Unmarshal(format, &name) == nil {
		if name == "json" {
			chat["response_format"] = map[string]any{"type": "json_object"}
		}
		return
	}
	chat["response_format"] = map[string]any{
		"type": "json_schema",
		"json_schema": map[string]any{
			"name": "ollama_format", "schema": json.RawMessage(format),
		},
	}
}

// OllamaChat serves POST /api/chat (NDJSON when streaming).
func (s *Service) OllamaChat(ctx context.Context, raw []byte) Result {
	var req struct {
		Model    string            `json:"model"`
		Messages []json.RawMessage `json:"messages"`
		Stream   *bool             `json:"stream"`
		Format   json.RawMessage   `json:"format"`
		Options  *ollamaOptions    `json:"options"`
		Tools    json.RawMessage   `json:"tools"`
		Think    json.RawMessage   `json:"think"`
	}
	if json.Unmarshal(raw, &req) != nil || len(req.Messages) == 0 {
		return Result{Status: 400, Body: ollamaError("messages is required")}
	}
	stream := req.Stream == nil || *req.Stream
	chat := map[string]any{
		"model": ollamaModelName(req.Model), "stream": stream,
		"messages": ollamaMessages(req.Messages),
	}
	if _, ok := chat["max_tokens"]; !ok {
		chat["max_tokens"] = 8192
	}
	req.Options.apply(chat)
	ollamaFormat(chat, req.Format)
	if len(req.Tools) > 0 && string(req.Tools) != "null" {
		chat["tools"] = json.RawMessage(req.Tools)
	}
	chatBody, _ := json.Marshal(chat)
	result := s.Chat(ctx, chatBody)
	return s.ollamaResult(result, req.Model, stream, false)
}

// OllamaGenerate serves POST /api/generate.
func (s *Service) OllamaGenerate(ctx context.Context, raw []byte) Result {
	var req struct {
		Model   string          `json:"model"`
		Prompt  string          `json:"prompt"`
		System  string          `json:"system"`
		Stream  *bool           `json:"stream"`
		Format  json.RawMessage `json:"format"`
		Options *ollamaOptions  `json:"options"`
	}
	if json.Unmarshal(raw, &req) != nil {
		return Result{Status: 400, Body: ollamaError("invalid JSON body")}
	}
	stream := req.Stream == nil || *req.Stream
	messages := []map[string]any{}
	if req.System != "" {
		messages = append(messages, map[string]any{"role": "system", "content": req.System})
	}
	messages = append(messages, map[string]any{"role": "user", "content": req.Prompt})
	chat := map[string]any{
		"model": ollamaModelName(req.Model), "stream": stream,
		"messages": messages, "max_tokens": 8192,
	}
	req.Options.apply(chat)
	ollamaFormat(chat, req.Format)
	chatBody, _ := json.Marshal(chat)
	result := s.Chat(ctx, chatBody)
	return s.ollamaResult(result, req.Model, stream, true)
}

func ollamaError(message string) []byte {
	body, _ := json.Marshal(map[string]any{"error": message})
	return body
}

func ollamaMessages(raw []json.RawMessage) []map[string]any {
	out := []map[string]any{}
	for _, item := range raw {
		var msg struct {
			Role      string          `json:"role"`
			Content   string          `json:"content"`
			Images    []string        `json:"images"`
			ToolCalls json.RawMessage `json:"tool_calls"`
		}
		if json.Unmarshal(item, &msg) != nil {
			continue
		}
		role := msg.Role
		if role == "" {
			role = "user"
		}
		entry := map[string]any{"role": role}
		if len(msg.Images) > 0 {
			parts := []map[string]any{{"type": "text", "text": msg.Content}}
			for _, img := range msg.Images {
				url := img
				if !strings.HasPrefix(url, "data:") && !strings.HasPrefix(url, "http") {
					url = "data:image/png;base64," + img
				}
				parts = append(parts, map[string]any{
					"type": "image_url", "image_url": map[string]any{"url": url},
				})
			}
			entry["content"] = parts
		} else {
			entry["content"] = msg.Content
		}
		if len(msg.ToolCalls) > 0 {
			entry["tool_calls"] = json.RawMessage(msg.ToolCalls)
		}
		out = append(out, entry)
	}
	return out
}

func (s *Service) ollamaResult(result Result, requested string, stream, generate bool) Result {
	if result.Stream == nil {
		if result.Status != 200 {
			return Result{Status: result.Status, Body: ollamaError(errorMessageOf(result.Body))}
		}
		ans, err := parseChatAnswer(result.Body)
		if err != nil {
			return Result{Status: 502, Body: ollamaError("malformed upstream answer")}
		}
		text := ans.Text
		if text == "" {
			text = ans.Refusal
		}
		doneReason := "stop"
		if ans.FinishReason == "length" {
			doneReason = "length"
		}
		obj := map[string]any{
			"model": requested, "created_at": s.now().UTC().Format("2006-01-02T15:04:05Z"),
			"done": true, "done_reason": doneReason,
			"prompt_eval_count": ans.InputTokens, "eval_count": ans.OutputTokens,
		}
		if generate {
			obj["response"] = text
		} else {
			message := map[string]any{"role": "assistant", "content": text}
			if ans.Reasoning != "" {
				message["thinking"] = ans.Reasoning
			}
			if len(ans.ToolCalls) > 0 {
				calls := []map[string]any{}
				for _, call := range ans.ToolCalls {
					var args any
					if json.Unmarshal([]byte(call.Args), &args) != nil {
						args = map[string]any{}
					}
					calls = append(calls, map[string]any{
						"function": map[string]any{"name": call.Name, "arguments": args},
					})
				}
				message["tool_calls"] = calls
			}
			obj["message"] = message
		}
		body, _ := json.Marshal(obj)
		result.Body = body
		return result
	}
	// Streaming: NDJSON lines instead of SSE.
	transform := newSSETransform(result.Stream, nil, func(chunk *chatChunk) []byte {
		text := chunk.Text
		if text == "" {
			text = chunk.Refusal
		}
		if text == "" && chunk.Reasoning == "" && len(chunk.ToolDeltas) == 0 {
			return nil
		}
		obj := map[string]any{
			"model": requested, "created_at": s.now().UTC().Format("2006-01-02T15:04:05Z"),
			"done": false,
		}
		if generate {
			obj["response"] = text
		} else {
			message := map[string]any{"role": "assistant", "content": text}
			if chunk.Reasoning != "" {
				message["thinking"] = chunk.Reasoning
			}
			obj["message"] = message
		}
		body, _ := json.Marshal(obj)
		return append(body, '\n')
	}, func(readErr error) []byte {
		obj := map[string]any{
			"model": requested, "created_at": s.now().UTC().Format("2006-01-02T15:04:05Z"),
			"done": true, "done_reason": "stop",
		}
		if generate {
			obj["response"] = ""
		} else {
			obj["message"] = map[string]any{"role": "assistant", "content": ""}
		}
		body, _ := json.Marshal(obj)
		return append(body, '\n')
	})
	return wrapStreamResult(result, transform)
}

func errorMessageOf(body []byte) string {
	var parsed struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &parsed) == nil && parsed.Error.Message != "" {
		return parsed.Error.Message
	}
	return string(body)
}

// OllamaEmbed serves POST /api/embed and /api/embeddings.
func (s *Service) OllamaEmbed(ctx context.Context, raw []byte, legacy bool) Result {
	var req struct {
		Model  string          `json:"model"`
		Input  json.RawMessage `json:"input"`
		Prompt string          `json:"prompt"`
	}
	if json.Unmarshal(raw, &req) != nil {
		return Result{Status: 400, Body: ollamaError("invalid JSON body")}
	}
	input := req.Input
	if len(input) == 0 && req.Prompt != "" {
		input, _ = json.Marshal(req.Prompt)
	}
	model := ollamaModelName(req.Model)
	embBody, _ := json.Marshal(map[string]any{"model": model, "input": json.RawMessage(input)})
	result := s.Embeddings(ctx, embBody)
	if result.Status != 200 {
		return Result{Status: result.Status, Body: ollamaError(errorMessageOf(result.Body))}
	}
	var parsed struct {
		Data []struct {
			Embedding []float64 `json:"embedding"`
		} `json:"data"`
		Usage struct {
			PromptTokens int64 `json:"prompt_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(result.Body, &parsed) != nil || len(parsed.Data) == 0 {
		return Result{Status: 502, Body: ollamaError("malformed embeddings answer")}
	}
	if legacy {
		body, _ := json.Marshal(map[string]any{"embedding": parsed.Data[0].Embedding})
		return Result{Status: 200, Body: body}
	}
	vectors := [][]float64{}
	for _, d := range parsed.Data {
		vectors = append(vectors, d.Embedding)
	}
	body, _ := json.Marshal(map[string]any{
		"model": req.Model, "embeddings": vectors,
		"prompt_eval_count": parsed.Usage.PromptTokens,
	})
	return Result{Status: 200, Body: body}
}

// --- Gemini surface ---

func geminiError(status int, message, statusText string) Result {
	body, _ := json.Marshal(map[string]any{
		"error": map[string]any{
			"code": status, "message": message, "status": statusText,
		},
	})
	return Result{Status: status, Body: body}
}

func (s *Service) resolveGeminiModel(ctx context.Context, model string) string {
	model = strings.TrimSpace(strings.TrimPrefix(model, "models/"))
	if mapText := s.setting(ctx, "gemini_map"); mapText != "" {
		var familyMap map[string]string
		if json.Unmarshal([]byte(mapText), &familyMap) == nil {
			if target, ok := familyMap[model]; ok && target != "" {
				return target
			}
			if target, ok := familyMap["default"]; ok && target != "" &&
				strings.HasPrefix(model, "gemini-") {
				return target
			}
		}
	}
	if model == "" || strings.HasPrefix(model, "gemini-") {
		return "auto"
	}
	return model
}

// GeminiModels serves GET /v1beta/models. inputTokenLimit is
// the same advertised window as /v1/models (virtual chains
// included); unknown falls back to the auto window, then
// 128000, because the shape demands a number.
func (s *Service) GeminiModels(ctx context.Context) Result {
	models, err := s.Store.EnabledModels(ctx)
	if err != nil {
		return geminiError(500, err.Error(), "INTERNAL")
	}
	autoCtx := s.autoContextWindow(ctx, models)
	shape := func(id, name string, contextWindow int64) map[string]any {
		if contextWindow == 0 {
			contextWindow = autoCtx
		}
		if contextWindow == 0 {
			contextWindow = 128000
		}
		return map[string]any{
			"name": "models/" + id, "displayName": name,
			"description":     "GoLLM-API catalog model",
			"inputTokenLimit": contextWindow, "outputTokenLimit": 8192,
			"supportedGenerationMethods": []string{"generateContent", "streamGenerateContent", "countTokens"},
			"version":                    id,
		}
	}
	data := []map[string]any{shape("auto", "Auto (router picks the best available model)", autoCtx)}
	seen := map[string]bool{"auto": true}
	for _, id := range s.virtualModelIDs(ctx, models) {
		ctxWin, _, _, _ := s.resolveAdvertisedWindow(ctx, id, models)
		data = append(data, shape(id, "Auto ("+strings.TrimPrefix(id, "auto:")+")", ctxWin))
		seen[id] = true
	}
	for _, m := range models {
		if seen[m.ModelID] {
			continue
		}
		seen[m.ModelID] = true
		ctxWin, _ := s.groupContextWindow(ctx, m.ModelID, models)
		data = append(data, shape(m.ModelID, m.DisplayName, ctxWin))
	}
	body, _ := json.Marshal(map[string]any{"models": data})
	return Result{Status: 200, Body: body}
}

// GeminiGenerate serves :generateContent / :streamGenerateContent.
func (s *Service) GeminiGenerate(ctx context.Context, model string, raw []byte, stream bool) Result {
	var req struct {
		Contents []struct {
			Role  string            `json:"role"`
			Parts []json.RawMessage `json:"parts"`
		} `json:"contents"`
		SystemInstruction *struct {
			Parts []json.RawMessage `json:"parts"`
		} `json:"systemInstruction"`
		GenerationConfig *struct {
			Temperature     *float64        `json:"temperature"`
			TopP            *float64        `json:"topP"`
			TopK            *int64          `json:"topK"`
			MaxOutputTokens *int64          `json:"maxOutputTokens"`
			StopSequences   []string        `json:"stopSequences"`
			ResponseMime    string          `json:"responseMimeType"`
			ResponseSchema  json.RawMessage `json:"responseSchema"`
		} `json:"generationConfig"`
		Tools []struct {
			FunctionDeclarations []struct {
				Name        string          `json:"name"`
				Description string          `json:"description"`
				Parameters  json.RawMessage `json:"parameters"`
			} `json:"functionDeclarations"`
		} `json:"tools"`
	}
	if json.Unmarshal(raw, &req) != nil {
		return geminiError(400, "invalid JSON body", "INVALID_ARGUMENT")
	}
	messages := []map[string]any{}
	if req.SystemInstruction != nil {
		if text := geminiPartsText(req.SystemInstruction.Parts); text != "" {
			messages = append(messages, map[string]any{"role": "system", "content": text})
		}
	}
	for _, content := range req.Contents {
		role := "user"
		if content.Role == "model" {
			role = "assistant"
		}
		parts, toolCalls, toolResults := geminiParts(content.Parts)
		for _, result := range toolResults {
			messages = append(messages, result)
		}
		if len(parts) == 0 && len(toolCalls) == 0 {
			continue
		}
		entry := map[string]any{"role": role}
		if len(parts) == 1 {
			if text, ok := parts[0]["text"].(string); ok {
				entry["content"] = text
			} else {
				entry["content"] = parts
			}
		} else if len(parts) > 0 {
			entry["content"] = parts
		} else {
			entry["content"] = ""
		}
		if len(toolCalls) > 0 {
			entry["tool_calls"] = toolCalls
		}
		messages = append(messages, entry)
	}
	chat := map[string]any{
		"model": s.resolveGeminiModel(ctx, model), "stream": stream,
		"messages": messages,
	}
	if gc := req.GenerationConfig; gc != nil {
		if gc.Temperature != nil {
			chat["temperature"] = *gc.Temperature
		}
		if gc.TopP != nil {
			chat["top_p"] = *gc.TopP
		}
		if gc.TopK != nil {
			chat["top_k"] = *gc.TopK
		}
		if gc.MaxOutputTokens != nil && *gc.MaxOutputTokens > 0 {
			chat["max_tokens"] = *gc.MaxOutputTokens
		}
		if len(gc.StopSequences) > 0 {
			chat["stop"] = gc.StopSequences
		}
		if gc.ResponseMime == "application/json" {
			if len(gc.ResponseSchema) > 0 {
				chat["response_format"] = map[string]any{
					"type": "json_schema",
					"json_schema": map[string]any{
						"name": "gemini_schema", "schema": json.RawMessage(gc.ResponseSchema),
					},
				}
			} else {
				chat["response_format"] = map[string]any{"type": "json_object"}
			}
		}
	}
	var tools []map[string]any
	for _, tool := range req.Tools {
		for _, fn := range tool.FunctionDeclarations {
			decl := map[string]any{"name": fn.Name, "description": fn.Description}
			if len(fn.Parameters) > 0 {
				decl["parameters"] = json.RawMessage(fn.Parameters)
			}
			tools = append(tools, map[string]any{"type": "function", "function": decl})
		}
	}
	if len(tools) > 0 {
		chat["tools"] = tools
	}
	chatBody, _ := json.Marshal(chat)
	result := s.Chat(ctx, chatBody)
	if result.Stream == nil {
		if result.Status != 200 {
			return geminiError(result.Status, errorMessageOf(result.Body), "UNAVAILABLE")
		}
		ans, err := parseChatAnswer(result.Body)
		if err != nil {
			return geminiError(502, "malformed upstream answer", "INTERNAL")
		}
		body, _ := json.Marshal(geminiResponse(ans, result.ServedModel))
		result.Body = body
		return result
	}
	transform := newSSETransform(result.Stream, nil, func(chunk *chatChunk) []byte {
		ans := &chatAnswer{
			Text: chunk.Text, Refusal: chunk.Refusal, Reasoning: chunk.Reasoning,
			FinishReason: chunk.FinishReason,
			InputTokens:  chunk.InputTokens, OutputTokens: chunk.OutputTokens,
		}
		for _, frag := range chunk.ToolDeltas {
			ans.ToolCalls = append(ans.ToolCalls, chatToolCall{
				ID: frag.ID, Name: frag.Name, Args: frag.Args,
			})
		}
		if ans.Text == "" && ans.Reasoning == "" && len(ans.ToolCalls) == 0 && chunk.FinishReason == "" {
			return nil
		}
		body, _ := json.Marshal(geminiResponse(ans, result.ServedModel))
		return []byte("data: " + string(body) + "\n\n")
	}, func(error) []byte { return nil })
	return wrapStreamResult(result, transform)
}

func geminiResponse(ans *chatAnswer, served string) map[string]any {
	parts := []map[string]any{}
	if ans.Reasoning != "" {
		parts = append(parts, map[string]any{"text": ans.Reasoning, "thought": true})
	}
	text := ans.Text
	if text == "" {
		text = ans.Refusal
	}
	if text != "" {
		parts = append(parts, map[string]any{"text": text})
	}
	for _, call := range ans.ToolCalls {
		var args any
		if json.Unmarshal([]byte(call.Args), &args) != nil {
			args = map[string]any{"_raw": call.Args}
		}
		parts = append(parts, map[string]any{
			"functionCall": map[string]any{"name": call.Name, "args": args},
		})
	}
	finish := "STOP"
	if ans.FinishReason == "length" {
		finish = "MAX_TOKENS"
	}
	return map[string]any{
		"candidates": []map[string]any{{
			"content": map[string]any{"role": "model", "parts": parts},
			"index":   0, "finishReason": finish,
		}},
		"usageMetadata": map[string]any{
			"promptTokenCount":     ans.InputTokens,
			"candidatesTokenCount": ans.OutputTokens,
			"totalTokenCount":      ans.InputTokens + ans.OutputTokens,
		},
		"modelVersion": served,
	}
}

func geminiPartsText(parts []json.RawMessage) string {
	var texts []string
	for _, raw := range parts {
		var part struct {
			Text string `json:"text"`
		}
		if json.Unmarshal(raw, &part) == nil && part.Text != "" {
			texts = append(texts, part.Text)
		}
	}
	return strings.Join(texts, "")
}

func geminiParts(parts []json.RawMessage) (chatParts []map[string]any, toolCalls []map[string]any, toolResults []map[string]any) {
	for _, raw := range parts {
		var part struct {
			Text       string `json:"text"`
			InlineData *struct {
				MimeType string `json:"mimeType"`
				Data     string `json:"data"`
			} `json:"inlineData"`
			FileData *struct {
				MimeType string `json:"mimeType"`
				FileURI  string `json:"fileUri"`
			} `json:"fileData"`
			FunctionCall *struct {
				Name string          `json:"name"`
				Args json.RawMessage `json:"args"`
			} `json:"functionCall"`
			FunctionResponse *struct {
				Name     string          `json:"name"`
				Response json.RawMessage `json:"response"`
			} `json:"functionResponse"`
		}
		if json.Unmarshal(raw, &part) != nil {
			continue
		}
		switch {
		case part.Text != "":
			chatParts = append(chatParts, map[string]any{"type": "text", "text": part.Text})
		case part.InlineData != nil:
			url := fmt.Sprintf("data:%s;base64,%s", part.InlineData.MimeType, part.InlineData.Data)
			chatParts = append(chatParts, map[string]any{
				"type": "image_url", "image_url": map[string]any{"url": url},
			})
		case part.FileData != nil:
			chatParts = append(chatParts, map[string]any{
				"type": "image_url", "image_url": map[string]any{"url": part.FileData.FileURI},
			})
		case part.FunctionCall != nil:
			args := string(part.FunctionCall.Args)
			if args == "" {
				args = "{}"
			}
			toolCalls = append(toolCalls, map[string]any{
				"id": newID("call_"), "type": "function",
				"function": map[string]any{"name": part.FunctionCall.Name, "arguments": args},
			})
		case part.FunctionResponse != nil:
			toolResults = append(toolResults, map[string]any{
				"role": "tool", "tool_call_id": part.FunctionResponse.Name,
				"content": string(part.FunctionResponse.Response),
			})
		}
	}
	return chatParts, toolCalls, toolResults
}

// GeminiCountTokens serves :countTokens (estimate).
func (s *Service) GeminiCountTokens(raw []byte) Result {
	tokens := EstimateTokens(raw)
	if tokens == 0 {
		tokens = int64(len(raw)) / 4
	}
	body, _ := json.Marshal(map[string]any{"totalTokens": tokens})
	return Result{Status: 200, Body: body}
}
