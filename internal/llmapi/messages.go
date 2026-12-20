package llmapi

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// POST /v1/messages (Anthropic Messages API, block 3), translated
// onto the chat engine like /v1/responses: same routing, quotas,
// failover and requests log; the answer comes back in Anthropic
// shape, streaming as Anthropic SSE events
// (message_start -> content_block_start/delta/stop ->
// message_delta -> message_stop).
//
// Auth (handler.go): x-api-key or Authorization: Bearer, both
// with the unified key, so an Anthropic client pointed at this
// server (base URL without /v1) works as-is.
//
// Model mapping, as in the original: a claude-* id routes to
// "auto" (nothing here is hosted Claude; the served model id is
// reported back in the response), "claude/<id>" strips the prefix
// and pins that catalog id, and any other id (exact catalog model,
// auto, auto:<profile>) passes through. A missing model is auto.
//
// Supported: system (string or text blocks), messages with
// text/image (base64 or url source)/tool_use/tool_result blocks
// (images inside tool_result ride a following user message),
// thinking blocks on the way in are dropped (their signature
// cannot be verified here), function tools (input_schema),
// tool_choice auto/any/tool/none + disable_parallel_tool_use,
// temperature/top_p/stop_sequences, max_tokens (default 4096
// when omitted, as the original tolerates), thinking budget ->
// reasoning_effort, streaming, reasoning_content -> thinking
// block on the way out, the web_search_* server tool served from
// the search pool (websearch_surfaces.go) and replayed
// server_tool_use / web_search_tool_result blocks. Not supported,
// clear 400: document blocks, other server tools, unknown block
// types.
// top_k and cache_control are accepted and ignored (documented);
// metadata.user_id maps to the chat `user` field.

type messagesRequest struct {
	Model         string          `json:"model"`
	MaxTokens     *int64          `json:"max_tokens"`
	System        json.RawMessage `json:"system"`
	Messages      []anthropicMsg  `json:"messages"`
	Stream        bool            `json:"stream"`
	Temperature   *float64        `json:"temperature"`
	TopP          *float64        `json:"top_p"`
	StopSequences []string        `json:"stop_sequences"`
	Tools         []anthropicTool `json:"tools"`
	ToolChoice    json.RawMessage `json:"tool_choice"`
	Thinking      json.RawMessage `json:"thinking"`
	Metadata      struct {
		UserID string `json:"user_id"`
	} `json:"metadata"`
}

type anthropicMsg struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type anthropicTool struct {
	Type        string          `json:"type"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
}

// AnthropicErrorBody is the Anthropic error envelope:
// {"type":"error","error":{"type":...,"message":...}}.
func AnthropicErrorBody(message, typ, code string) []byte {
	return AnthropicErrorBodyClase(message, typ, code, "")
}

// AnthropicErrorBodyClase añade error.clase (§55).
func AnthropicErrorBodyClase(message, typ, code, clase string) []byte {
	errObj := map[string]any{"type": typ, "message": message}
	if code != "" {
		errObj["code"] = code
	}
	if clase != "" {
		errObj["clase"] = clase
	}
	body, _ := json.Marshal(map[string]any{"type": "error", "error": errObj})
	return body
}

func anthropicErrorType(status int) string {
	switch status {
	case 400, 422:
		return "invalid_request_error"
	case 401:
		return "authentication_error"
	case 403:
		return "permission_error"
	case 404:
		return "not_found_error"
	case 413:
		return "request_too_large"
	case 429:
		return "rate_limit_error"
	case 529:
		return "overloaded_error"
	default:
		return "api_error"
	}
}

func messagesError(status int, message, code string) Result {
	return Result{Status: status, Body: AnthropicErrorBody(message, anthropicErrorType(status), code)}
}

// toAnthropicError converts a chat-engine error Result (OpenAI
// envelope) to the Anthropic envelope, keeping status and code.
func toAnthropicError(result Result) Result {
	message, code, clase := openAIErrorPartsClase(result.Body)
	if message == "" {
		message = fmt.Sprintf("request failed with status %d", result.Status)
	}
	result.Body = AnthropicErrorBodyClase(message, anthropicErrorType(result.Status), code, clase)
	return result
}

// resolveMessagesModel maps the requested Anthropic model id to
// the chat engine's model selector.
func resolveMessagesModel(model string) string {
	model = strings.TrimSpace(model)
	if model == "" {
		return "auto"
	}
	if strings.HasPrefix(model, "claude/") {
		return strings.TrimPrefix(model, "claude/")
	}
	if strings.HasPrefix(strings.ToLower(model), "claude-") || model == "opusplan" || strings.HasPrefix(model, "opusplan-") {
		return "auto"
	}
	return model
}

// messagesToChat converts the request; also returns the plain
// text of the conversation for token estimation.
func messagesToChat(req *messagesRequest) (chatBody []byte, plainText string, failRes *Result) {
	fail := func(message, code string) ([]byte, string, *Result) {
		res := messagesError(400, message, code)
		return nil, "", &res
	}
	if len(req.Messages) == 0 {
		return fail("Invalid request: `messages` must contain at least one message", "invalid_request")
	}
	var messages []map[string]any
	var texts []string
	if len(req.System) > 0 && string(req.System) != "null" {
		systemText, res := anthropicTextBlocks(req.System, "system")
		if res != nil {
			return nil, "", res
		}
		if systemText != "" {
			messages = append(messages, map[string]any{"role": "system", "content": systemText})
			texts = append(texts, systemText)
		}
	}
	for _, msg := range req.Messages {
		converted, msgTexts, res := anthropicMessageToChat(msg)
		if res != nil {
			return nil, "", res
		}
		messages = append(messages, converted...)
		texts = append(texts, msgTexts...)
	}
	if req.MaxTokens != nil && *req.MaxTokens <= 0 {
		return fail("Invalid request: `max_tokens` must be positive", "invalid_request")
	}
	if req.Temperature != nil && (*req.Temperature < 0 || *req.Temperature > 1) {
		return fail("Invalid request: `temperature` must be between 0 and 1", "invalid_request")
	}
	if req.TopP != nil && (*req.TopP < 0 || *req.TopP > 1) {
		return fail("Invalid request: `top_p` must be between 0 and 1", "invalid_request")
	}
	maxTokens := int64(4096)
	if req.MaxTokens != nil {
		maxTokens = *req.MaxTokens
	}
	chat := map[string]any{
		"model": resolveMessagesModel(req.Model), "messages": messages,
		"stream": req.Stream, "max_tokens": maxTokens,
	}
	if req.Temperature != nil {
		chat["temperature"] = *req.Temperature
	}
	if req.TopP != nil {
		chat["top_p"] = *req.TopP
	}
	if len(req.StopSequences) > 0 {
		chat["stop"] = req.StopSequences
	}
	if req.Metadata.UserID != "" {
		chat["user"] = req.Metadata.UserID
	}
	if len(req.Tools) > 0 {
		var tools []map[string]any
		for _, tool := range req.Tools {
			if anthropicWebSearchType.MatchString(tool.Type) {
				// Served by the web-search loop; here (count_tokens,
				// inner turns) it is the canonical function tool.
				tool.Name = webSearchToolName
				tool.Description = webSearchDescription
				tool.InputSchema, _ = json.Marshal(webSearchParameters)
			} else if tool.Type != "" && tool.Type != "custom" {
				return fail(fmt.Sprintf("unsupported tool type %q: server tools are not supported, only custom function tools", tool.Type), "unsupported_tool")
			}
			if tool.Name == "" {
				return fail("Invalid request: tool without a name", "invalid_request")
			}
			fn := map[string]any{"name": tool.Name}
			if tool.Description != "" {
				fn["description"] = tool.Description
			}
			if len(tool.InputSchema) > 0 {
				fn["parameters"] = json.RawMessage(tool.InputSchema)
			} else {
				fn["parameters"] = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			tools = append(tools, map[string]any{"type": "function", "function": fn})
			texts = append(texts, tool.Name, tool.Description, string(tool.InputSchema))
		}
		chat["tools"] = tools
	}
	if len(req.ToolChoice) > 0 && string(req.ToolChoice) != "null" {
		var choice struct {
			Type                   string `json:"type"`
			Name                   string `json:"name"`
			DisableParallelToolUse bool   `json:"disable_parallel_tool_use"`
		}
		if json.Unmarshal(req.ToolChoice, &choice) != nil {
			return fail("Invalid request: malformed tool_choice", "invalid_request")
		}
		switch choice.Type {
		case "auto", "":
			chat["tool_choice"] = "auto"
		case "any":
			chat["tool_choice"] = "required"
		case "none":
			chat["tool_choice"] = "none"
		case "tool":
			if choice.Name == "" {
				return fail("Invalid request: tool_choice type \"tool\" needs a name", "invalid_request")
			}
			chat["tool_choice"] = map[string]any{"type": "function", "function": map[string]any{"name": choice.Name}}
		default:
			return fail(fmt.Sprintf("unsupported tool_choice type %q", choice.Type), "unsupported_parameter")
		}
		if choice.DisableParallelToolUse {
			chat["parallel_tool_calls"] = false
		}
	}
	if effort := thinkingEffort(req.Thinking); effort != "" {
		chat["reasoning_effort"] = effort
	}
	body, err := json.Marshal(chat)
	if err != nil {
		res := messagesError(400, "Invalid request: "+err.Error(), "invalid_request")
		return nil, "", &res
	}
	return body, strings.Join(texts, "\n"), nil
}

// thinkingEffort maps Anthropic's thinking budget onto the chat
// reasoning_effort scale, with the original's thresholds. An
// adaptive/auto mode without a budget forwards no knob.
func thinkingEffort(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var thinking struct {
		Type         string `json:"type"`
		BudgetTokens *int64 `json:"budget_tokens"`
	}
	if json.Unmarshal(raw, &thinking) != nil {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(thinking.Type)) {
	case "disabled", "off", "none":
		return "none"
	}
	if thinking.BudgetTokens == nil {
		if thinking.Type == "adaptive" || thinking.Type == "auto" {
			return ""
		}
		return "medium"
	}
	switch {
	case *thinking.BudgetTokens < 4096:
		return "low"
	case *thinking.BudgetTokens < 16384:
		return "medium"
	default:
		return "high"
	}
}

// anthropicTextBlocks extracts text from a string-or-blocks value
// (system prompt). Non-text blocks are a clear 400.
func anthropicTextBlocks(raw json.RawMessage, field string) (string, *Result) {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, nil
	}
	var blocks []map[string]json.RawMessage
	if json.Unmarshal(raw, &blocks) != nil {
		res := messagesError(400, fmt.Sprintf("Invalid request: `%s` must be a string or an array of text blocks", field), "invalid_request")
		return "", &res
	}
	var texts []string
	for _, block := range blocks {
		var blockType, text string
		_ = json.Unmarshal(block["type"], &blockType)
		_ = json.Unmarshal(block["text"], &text)
		if blockType != "text" {
			res := messagesError(400, fmt.Sprintf("unsupported %s block type %q", field, blockType), "unsupported_parameter")
			return "", &res
		}
		texts = append(texts, text)
	}
	return strings.Join(texts, "\n"), nil
}

func anthropicMessageToChat(msg anthropicMsg) ([]map[string]any, []string, *Result) {
	fail := func(message, code string) ([]map[string]any, []string, *Result) {
		res := messagesError(400, message, code)
		return nil, nil, &res
	}
	role := msg.Role
	if role == "" {
		role = "user"
	}
	if role != "user" && role != "assistant" && role != "system" {
		return fail(fmt.Sprintf("unsupported message role %q", role), "unsupported_parameter")
	}
	var s string
	if json.Unmarshal(msg.Content, &s) == nil {
		return []map[string]any{{"role": role, "content": s}}, []string{s}, nil
	}
	var blocks []map[string]json.RawMessage
	if json.Unmarshal(msg.Content, &blocks) != nil {
		return fail("Invalid request: message content must be a string or an array of blocks", "invalid_request")
	}
	var texts []string
	var parts []map[string]any
	hasImage := false
	var toolCalls []map[string]any
	var out []map[string]any
	flush := func() {
		if len(parts) == 0 && len(toolCalls) == 0 {
			return
		}
		m := map[string]any{"role": role}
		if hasImage {
			m["content"] = parts
		} else {
			var joined []string
			for _, p := range parts {
				if t, ok := p["text"].(string); ok {
					joined = append(joined, t)
				}
			}
			m["content"] = strings.Join(joined, "")
		}
		if len(toolCalls) > 0 {
			m["tool_calls"] = toolCalls
		}
		out = append(out, m)
		parts, toolCalls, hasImage = nil, nil, false
	}
	for _, block := range blocks {
		var blockType string
		_ = json.Unmarshal(block["type"], &blockType)
		switch blockType {
		case "text":
			var text string
			_ = json.Unmarshal(block["text"], &text)
			texts = append(texts, text)
			parts = append(parts, map[string]any{"type": "text", "text": text})
		case "image":
			url, res := anthropicImageURL(block)
			if res != nil {
				return nil, nil, res
			}
			hasImage = true
			parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]any{"url": url}})
		case "tool_use":
			var id, name string
			_ = json.Unmarshal(block["id"], &id)
			_ = json.Unmarshal(block["name"], &name)
			if id == "" {
				id = newID("toolu_")
			}
			args := "{}"
			if input, ok := block["input"]; ok && string(input) != "null" {
				args = string(input)
			}
			texts = append(texts, name, args)
			toolCalls = append(toolCalls, map[string]any{
				"id": id, "type": "function",
				"function": map[string]any{"name": name, "arguments": args},
			})
		case "tool_result":
			flush()
			var toolUseID string
			var isError bool
			_ = json.Unmarshal(block["tool_use_id"], &toolUseID)
			_ = json.Unmarshal(block["is_error"], &isError)
			contentText, images, res := anthropicToolResultContent(block["content"])
			if res != nil {
				return nil, nil, res
			}
			if isError {
				// Chat tool messages have no is_error flag: say it
				// in the content, or the model reads a failed tool
				// as a successful one and builds on it.
				if contentText == "" {
					contentText = "[tool error]"
				} else {
					contentText = "[tool error] " + contentText
				}
			}
			texts = append(texts, contentText)
			out = append(out, map[string]any{"role": "tool", "tool_call_id": toolUseID, "content": contentText})
			if len(images) > 0 {
				// Chat tool messages cannot carry images on most
				// providers: the images ride a following user
				// message, as in the original.
				imgParts := []map[string]any{{"type": "text", "text": "[image from tool result]"}}
				for _, url := range images {
					imgParts = append(imgParts, map[string]any{"type": "image_url", "image_url": map[string]any{"url": url}})
				}
				out = append(out, map[string]any{"role": "user", "content": imgParts})
			}
		case "server_tool_use", "web_search_tool_result":
			// Replayed agent search: text the routed model can read.
			rawBlock := map[string]any{}
			for k, v := range block {
				var decoded any
				_ = json.Unmarshal(v, &decoded)
				rawBlock[k] = decoded
			}
			text := serverToolUseToText(rawBlock)
			if blockType == "web_search_tool_result" {
				text = webSearchResultToText(rawBlock)
			}
			if text != "" {
				texts = append(texts, text)
				parts = append(parts, map[string]any{"type": "text", "text": text})
			}
		case "thinking", "redacted_thinking":
			// Dropped: the signature belongs to real Anthropic
			// models and cannot be verified or replayed here.
			continue
		default:
			return fail(fmt.Sprintf("unsupported content block type %q", blockType), "unsupported_parameter")
		}
	}
	flush()
	if len(out) == 0 {
		out = append(out, map[string]any{"role": role, "content": ""})
	}
	return out, texts, nil
}

func anthropicImageURL(block map[string]json.RawMessage) (string, *Result) {
	var source struct {
		Type      string `json:"type"`
		MediaType string `json:"media_type"`
		Data      string `json:"data"`
		URL       string `json:"url"`
	}
	if json.Unmarshal(block["source"], &source) != nil {
		res := messagesError(400, "Invalid request: image block without a source", "invalid_request")
		return "", &res
	}
	switch source.Type {
	case "base64":
		mediaType := source.MediaType
		if mediaType == "" {
			mediaType = "image/png"
		}
		return "data:" + mediaType + ";base64," + source.Data, nil
	case "url":
		return source.URL, nil
	default:
		res := messagesError(400, fmt.Sprintf("unsupported image source type %q", source.Type), "unsupported_parameter")
		return "", &res
	}
}

func anthropicToolResultContent(raw json.RawMessage) (string, []string, *Result) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil, nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, nil, nil
	}
	var blocks []map[string]json.RawMessage
	if json.Unmarshal(raw, &blocks) != nil {
		res := messagesError(400, "Invalid request: tool_result content must be a string or an array of blocks", "invalid_request")
		return "", nil, &res
	}
	var texts []string
	var images []string
	for _, block := range blocks {
		var blockType, text string
		_ = json.Unmarshal(block["type"], &blockType)
		_ = json.Unmarshal(block["text"], &text)
		switch blockType {
		case "text":
			texts = append(texts, text)
		case "image":
			url, res := anthropicImageURL(block)
			if res != nil {
				return "", nil, res
			}
			images = append(images, url)
		default:
			res := messagesError(400, fmt.Sprintf("unsupported tool_result block type %q", blockType), "unsupported_parameter")
			return "", nil, &res
		}
	}
	return strings.Join(texts, "\n"), images, nil
}

func anthropicStopReason(ans *chatAnswer, stopSequences []string) (string, *string) {
	if len(ans.ToolCalls) > 0 && ans.FinishReason != "length" {
		return "tool_use", nil
	}
	switch ans.FinishReason {
	case "length":
		return "max_tokens", nil
	case "tool_calls", "function_call":
		return "tool_use", nil
	case "content_filter":
		return "refusal", nil
	}
	for _, seq := range stopSequences {
		if seq != "" && strings.Contains(ans.Text, seq) {
			found := seq
			return "stop_sequence", &found
		}
	}
	return "end_turn", nil
}

func anthropicContentBlocks(ans *chatAnswer) []map[string]any {
	blocks := []map[string]any{}
	if ans.Reasoning != "" {
		blocks = append(blocks, map[string]any{
			"type": "thinking", "thinking": ans.Reasoning, "signature": ans.Signature,
		})
	}
	text := ans.Text
	if text == "" {
		text = ans.Refusal
	}
	if text != "" || len(ans.ToolCalls) == 0 {
		blocks = append(blocks, map[string]any{"type": "text", "text": text})
	}
	for _, call := range ans.ToolCalls {
		var input any
		if json.Unmarshal([]byte(call.Args), &input) != nil {
			input = map[string]any{"_raw": call.Args}
		}
		blocks = append(blocks, map[string]any{
			"type": "tool_use", "id": call.ID, "name": call.Name, "input": input,
		})
	}
	return blocks
}

// messagesOnce runs one Anthropic Messages request through the
// chat engine. Messages (websearch_surfaces.go) wraps it with the
// agent web-search loop.
func (s *Service) messagesOnce(ctx context.Context, raw []byte) Result {
	ctx = WithSurface(ctx, "messages")
	var req messagesRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return messagesError(400, "Invalid request: body must be JSON", "invalid_request")
	}
	// Operator anthropic-map (settings.anthropic_map JSON:
	// {"opus":"...","sonnet":"...","haiku":"..."}): pin each
	// Claude family to a model/profile instead of bare auto, so
	// Claude Code's background haiku can ride a fast model.
	if mapText := s.setting(ctx, "anthropic_map"); mapText != "" {
		var familyMap map[string]string
		if json.Unmarshal([]byte(mapText), &familyMap) == nil {
			lower := strings.ToLower(req.Model)
			for _, family := range []string{"opus", "sonnet", "haiku"} {
				if strings.Contains(lower, family) {
					if target := strings.TrimSpace(familyMap[family]); target != "" {
						req.Model = target
					}
					break
				}
			}
		}
	}
	chatBody, plainText, failRes := messagesToChat(&req)
	if failRes != nil {
		return *failRes
	}
	result := s.Chat(ctx, chatBody)
	if result.Stream != nil {
		transform := newMessagesStream(result, &req, estimateTextTokens(plainText))
		return wrapStreamResult(result, transform)
	}
	if result.Status != 200 {
		return toAnthropicError(result)
	}
	ans, err := parseChatAnswer(result.Body)
	if err != nil {
		return messagesError(502, "upstream returned a malformed chat completion", "upstream_error")
	}
	if ans.InputTokens == 0 {
		ans.InputTokens = estimateTextTokens(plainText)
	}
	if ans.OutputTokens == 0 {
		ans.OutputTokens = estimateTextTokens(ans.Text, ans.Reasoning)
	}
	served := result.ServedModel
	if served == "" {
		served = ans.Model
	}
	stopReason, stopSequence := anthropicStopReason(ans, req.StopSequences)
	body, _ := json.Marshal(map[string]any{
		"id": newID("msg_"), "type": "message", "role": "assistant",
		"model":         served,
		"content":       anthropicContentBlocks(ans),
		"stop_reason":   stopReason,
		"stop_sequence": stopSequence,
		"usage": map[string]any{
			// Anthropic input_tokens excludes cache reads;
			// OpenAI prompt_tokens includes them. Reporting
			// both whole double-counts the cached prefix
			// and harnesses compact against the sum.
			"input_tokens":                max(int64(0), ans.InputTokens-ans.CachedTokens),
			"output_tokens":               ans.OutputTokens,
			"cache_creation_input_tokens": 0, "cache_read_input_tokens": ans.CachedTokens,
		},
	})
	if strings.Contains(string(raw), `"safeguards"`) {
		// Claude Code auto-mode classifier: declare the
		// safeguard unsupported instead of omitting the field,
		// which can block tool use.
		var obj map[string]any
		if json.Unmarshal(body, &obj) == nil {
			obj["safeguard_results"] = []map[string]any{
				{"type": "dangerous_tool_use", "status": "unsupported"},
			}
			body, _ = json.Marshal(obj)
		}
	}
	result.Body = body
	result.InputTokens, result.OutputTokens = ans.InputTokens, ans.OutputTokens
	return result
}

// CountTokens estimates input tokens for POST
// /v1/messages/count_tokens (~4 chars/token over the translated
// conversation and tools; an estimate, not a tokenizer).
func (s *Service) CountTokens(raw []byte) Result {
	return s.CountTokensCtx(context.Background(), raw)
}

// CountTokensCtx compresses like the original's count_tokens
// (the estimate is of what routing would actually send) and
// reports the mode/saving in the result header.
func (s *Service) CountTokensCtx(ctx context.Context, raw []byte) Result {
	var req messagesRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return messagesError(400, "Invalid request: body must be JSON", "invalid_request")
	}
	chatBody, plainText, failRes := messagesToChat(&req)
	if failRes != nil {
		return *failRes
	}
	compressedBody, compressionHeader := s.compressChatBody(
		WithSurface(ctx, "messages"), chatBody)
	if len(compressedBody) < len(chatBody) {
		// Estimate from the compressed conversation text.
		var fields struct {
			Messages []map[string]any `json:"messages"`
		}
		if json.Unmarshal(compressedBody, &fields) == nil {
			plainText = compAllText(fields.Messages)
		}
	}
	// Images cost roughly a thousand tokens each on vision
	// models; count them so the estimate is not text-only.
	var images int64
	var rawReq struct {
		Messages []struct {
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if json.Unmarshal(raw, &rawReq) == nil {
		for _, msg := range rawReq.Messages {
			images += int64(strings.Count(string(msg.Content), `"type":"image"`))
			images += int64(strings.Count(string(msg.Content), `"type": "image"`))
		}
	}
	body, _ := json.Marshal(map[string]any{"input_tokens": estimateTextTokens(plainText) + images*1000})
	return Result{Status: 200, Body: body, Compression: compressionHeader}
}

// --- streaming ---

type messagesStreamState struct {
	id            string
	servedModel   string
	stopSequences []string
	estimatedIn   int64
	cachedTokens  int64
	signature     string
	nextIndex     int
	openKind      string // "" | text | thinking
	openIndex     int
	textBuf       strings.Builder
	tools         map[int]*messagesToolState
	toolOrder     []int
	openTool      *messagesToolState
	finishReason  string
	usageIn       int64
	usageOut      int64
	outputChars   int64
	hasTool       bool
}

type messagesToolState struct {
	index   int
	id      string
	name    string
	args    strings.Builder
	started bool
}

func (st *messagesStreamState) closeBlock() []byte {
	if st.openKind == "" {
		return nil
	}
	index := st.openIndex
	st.openKind = ""
	return sseEvent("content_block_stop", map[string]any{
		"type": "content_block_stop", "index": index,
	})
}

func (st *messagesStreamState) ensureBlock(kind string) []byte {
	if st.openKind == kind {
		return nil
	}
	out := st.closeBlock()
	st.openKind = kind
	st.openIndex = st.nextIndex
	st.nextIndex++
	block := map[string]any{"type": "text", "text": ""}
	if kind == "thinking" {
		block = map[string]any{"type": "thinking", "thinking": "", "signature": ""}
	}
	out = append(out, sseEvent("content_block_start", map[string]any{
		"type": "content_block_start", "index": st.openIndex, "content_block": block,
	})...)
	return out
}

// closeTool stops the open tool_use block, if any. Anthropic
// content blocks are sequential: a new block (text, thinking or
// another tool) must not start while a tool block is still open,
// which parallel tool deltas used to do.
func (st *messagesStreamState) closeTool() []byte {
	if st.openTool == nil {
		return nil
	}
	index := st.openTool.index
	st.openTool = nil
	return sseEvent("content_block_stop", map[string]any{
		"type": "content_block_stop", "index": index,
	})
}

func (st *messagesStreamState) startTool(tool *messagesToolState) []byte {
	out := st.closeBlock()
	out = append(out, st.closeTool()...)
	tool.started = true
	st.openTool = tool
	out = append(out, sseEvent("content_block_start", map[string]any{
		"type": "content_block_start", "index": tool.index,
		"content_block": map[string]any{
			"type": "tool_use", "id": tool.id, "name": tool.name, "input": map[string]any{},
		},
	})...)
	return out
}

func newMessagesStream(result Result, req *messagesRequest, estimatedIn int64) *sseTransform {
	st := &messagesStreamState{
		id: newID("msg_"), servedModel: result.ServedModel,
		stopSequences: req.StopSequences, estimatedIn: estimatedIn,
		tools: map[int]*messagesToolState{},
	}
	initial := sseEvent("message_start", map[string]any{
		"type": "message_start",
		"message": map[string]any{
			"id": st.id, "type": "message", "role": "assistant",
			"model": st.servedModel, "content": []any{},
			"stop_reason": nil, "stop_sequence": nil,
			"usage": map[string]any{"input_tokens": estimatedIn, "output_tokens": 0},
		},
	})

	onChunk := func(chunk *chatChunk) []byte {
		var out []byte
		if chunk.HasUsage {
			st.usageIn, st.usageOut = chunk.InputTokens, chunk.OutputTokens
			st.cachedTokens = chunk.CachedTokens
		}
		if chunk.Refusal != "" && st.textBuf.Len() == 0 {
			chunk.Text = chunk.Refusal
		}
		if chunk.Signature != "" {
			st.signature = chunk.Signature
		}
		if chunk.FinishReason != "" {
			st.finishReason = chunk.FinishReason
		}
		if chunk.Reasoning != "" {
			out = append(out, st.closeTool()...)
			out = append(out, st.ensureBlock("thinking")...)
			st.outputChars += int64(len(chunk.Reasoning))
			out = append(out, sseEvent("content_block_delta", map[string]any{
				"type": "content_block_delta", "index": st.openIndex,
				"delta": map[string]any{"type": "thinking_delta", "thinking": chunk.Reasoning},
			})...)
		}
		if chunk.Text != "" {
			out = append(out, st.closeTool()...)
			out = append(out, st.ensureBlock("text")...)
			st.textBuf.WriteString(chunk.Text)
			st.outputChars += int64(len(chunk.Text))
			out = append(out, sseEvent("content_block_delta", map[string]any{
				"type": "content_block_delta", "index": st.openIndex,
				"delta": map[string]any{"type": "text_delta", "text": chunk.Text},
			})...)
		}
		for _, frag := range chunk.ToolDeltas {
			st.hasTool = true
			tool, ok := st.tools[frag.Index]
			if !ok {
				tool = &messagesToolState{index: st.nextIndex, id: frag.ID, name: frag.Name}
				st.nextIndex++
				if tool.id == "" {
					tool.id = newID("toolu_")
				}
				st.tools[frag.Index] = tool
				st.toolOrder = append(st.toolOrder, frag.Index)
			}
			if frag.ID != "" {
				tool.id = frag.ID
			}
			if frag.Name != "" {
				tool.name = frag.Name
			}
			if !tool.started {
				// Some providers send the tool name in a later
				// delta than the first fragment: wait for it (or
				// for arguments) instead of opening a nameless
				// tool_use block clients cannot dispatch.
				if tool.name == "" && frag.Args == "" {
					continue
				}
				out = append(out, st.startTool(tool)...)
			} else if st.openTool != tool {
				// Interleaved parallel calls: reopen this tool as
				// a fresh sequential block.
				tool.index = st.nextIndex
				st.nextIndex++
				out = append(out, st.startTool(tool)...)
			}
			if frag.Args != "" {
				tool.args.WriteString(frag.Args)
				st.outputChars += int64(len(frag.Args))
				out = append(out, sseEvent("content_block_delta", map[string]any{
					"type": "content_block_delta", "index": tool.index,
					"delta": map[string]any{"type": "input_json_delta", "partial_json": frag.Args},
				})...)
			}
		}
		return out
	}

	onDone := func(readErr error) []byte {
		var out []byte
		if readErr != nil {
			out = append(out, st.closeBlock()...)
			out = append(out, st.closeTool()...)
			out = append(out, sseEvent("error", map[string]any{
				"type":  "error",
				"error": map[string]any{"type": "api_error", "message": "provider stream interrupted: " + readErr.Error()},
			})...)
			return out
		}
		if st.openKind == "" && len(st.toolOrder) == 0 {
			// Empty answer: one empty text block, well-formed.
			out = append(out, st.ensureBlock("text")...)
		}
		out = append(out, st.closeBlock()...)
		out = append(out, st.closeTool()...)
		for _, idx := range st.toolOrder {
			tool := st.tools[idx]
			if !tool.started {
				// A call that never carried name or arguments
				// still gets its block, sequentially.
				out = append(out, st.startTool(tool)...)
				out = append(out, st.closeTool()...)
			}
		}
		ans := &chatAnswer{Text: st.textBuf.String(), FinishReason: st.finishReason}
		if st.hasTool {
			ans.ToolCalls = []chatToolCall{{}}
		}
		stopReason, stopSequence := anthropicStopReason(ans, st.stopSequences)
		inputTokens := st.usageIn
		if inputTokens == 0 {
			inputTokens = st.estimatedIn
		} else {
			// Anthropic input excludes cache reads (see the
			// non-streaming usage above).
			inputTokens = max(int64(0), inputTokens-st.cachedTokens)
		}
		outputTokens := st.usageOut
		if outputTokens == 0 {
			outputTokens = (st.outputChars + 3) / 4
		}
		out = append(out, sseEvent("message_delta", map[string]any{
			"type": "message_delta",
			"delta": map[string]any{
				"stop_reason": stopReason, "stop_sequence": stopSequence,
			},
			"usage": map[string]any{
				"input_tokens": inputTokens, "output_tokens": outputTokens,
				"cache_creation_input_tokens": 0, "cache_read_input_tokens": st.cachedTokens,
			},
		})...)
		out = append(out, sseEvent("message_stop", map[string]any{"type": "message_stop"})...)
		return out
	}

	return newSSETransform(result.Stream, initial, onChunk, onDone)
}

// AnthropicModelsBody renders GET /v1/models in Anthropic shape
// for clients that send anthropic-version: auto, the claude-*
// discovery aliases (which /v1/messages routes to auto),
// auto:<provider>/auto:<profile> chains, then the enabled chat
// catalog. Every entry carries the same advertised window as
// the OpenAI listing (max_input_tokens + context_length +
// context_window + max_context_window): without one a harness
// assumes a small default and compacts after a few messages
// even on a 1M chain. Embedding families are not listed, as in
// the original.
func (s *Service) AnthropicModelsBody(ctx context.Context) ([]byte, error) {
	models, err := s.Store.EnabledModels(ctx)
	if err != nil {
		return nil, err
	}
	const createdAt = "2026-01-01T00:00:00Z"
	entry := func(id, name string, ctxWin, maxWin int64) map[string]any {
		obj := map[string]any{
			"type": "model", "id": id, "display_name": name, "created_at": createdAt,
		}
		if ctxWin > 0 {
			obj["max_input_tokens"] = ctxWin
			obj["context_length"] = ctxWin
			obj["context_window"] = ctxWin
		}
		if maxWin > 0 {
			obj["max_context_window"] = maxWin
		}
		return obj
	}
	autoCtx, autoMax, _, _ := s.resolveAdvertisedWindow(ctx, "auto", models)
	data := []map[string]any{
		entry("auto", "Auto (router picks the best available model)", autoCtx, autoMax),
		entry("claude-opus-4-5", "Opus (auto)", autoCtx, autoMax),
		entry("claude-sonnet-4-5", "Sonnet (auto)", autoCtx, autoMax),
		entry("claude-haiku-4-5", "Haiku (auto)", autoCtx, autoMax),
	}
	for _, id := range s.virtualModelIDs(ctx, models) {
		ctxWin, maxWin, _, _ := s.resolveAdvertisedWindow(ctx, id, models)
		data = append(data, entry(id, "Auto ("+strings.TrimPrefix(id, "auto:")+")", ctxWin, maxWin))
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
		name := m.DisplayName
		if name == "" {
			name = m.ModelID
		}
		ctxWin, maxWin := s.groupContextWindow(ctx, m.ModelID, models)
		data = append(data, entry(m.ModelID, name, ctxWin, maxWin))
	}
	return json.Marshal(map[string]any{
		"data": data, "has_more": false,
		"first_id": data[0]["id"], "last_id": data[len(data)-1]["id"],
	})
}
