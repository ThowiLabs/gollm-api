package llmapi

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// POST /v1/responses (OpenAI Responses API, block 3), translated
// onto the chat engine: the request becomes an internal
// chat-completions call (same routing/quota/failover/requests
// log), the answer becomes a response object or a responses.*
// SSE event stream.
//
// Supported: input as string or items (message, function_call,
// function_call_output, web_search_call replay; reasoning items
// are accepted and dropped, as a stateless gateway cannot replay
// another model's trace), instructions, function tools, the
// built-in web_search tool served from the search pool
// (websearch_surfaces.go), tool_choice, parallel_tool_calls,
// temperature/top_p, max_output_tokens, text.format
// (json_object/json_schema -> response_format), reasoning.effort
// (-> reasoning_effort), input_image parts, streaming.
// Not supported, with a clear 400 instead of silence:
// previous_response_id (no stored responses), background mode,
// other built-in tools (file_search, computer, ...), input_file
// parts, and unknown input item types. `store` and
// `metadata` are accepted and ignored: responses are not stored
// or retrievable here.

type responsesRequest struct {
	Model              string          `json:"model"`
	Input              json.RawMessage `json:"input"`
	Instructions       *string         `json:"instructions"`
	Stream             bool            `json:"stream"`
	Temperature        *float64        `json:"temperature"`
	TopP               *float64        `json:"top_p"`
	MaxOutputTokens    *int64          `json:"max_output_tokens"`
	Tools              []responsesTool `json:"tools"`
	ToolChoice         json.RawMessage `json:"tool_choice"`
	ParallelToolCalls  *bool           `json:"parallel_tool_calls"`
	Text               json.RawMessage `json:"text"`
	Reasoning          json.RawMessage `json:"reasoning"`
	PreviousResponseID *string         `json:"previous_response_id"`
	Background         bool            `json:"background"`
}

type responsesTool struct {
	Type        string          `json:"type"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
	Strict      *bool           `json:"strict"`
	Function    *struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Parameters  json.RawMessage `json:"parameters"`
		Strict      *bool           `json:"strict"`
	} `json:"function"`
}

func responsesError(status int, message, code string) Result {
	typ := "server_error"
	if status == 400 || status == 404 || status == 401 || status == 403 {
		typ = "invalid_request_error"
	}
	if status == 429 {
		typ = "rate_limit_error"
	}
	return Result{Status: status, Body: ErrorBody(message, typ, code)}
}

// responsesToChat converts the request to a chat-completions body.
// The returned error is a ready Result when conversion fails.
func responsesToChat(req *responsesRequest) ([]byte, *Result) {
	fail := func(message, code string) ([]byte, *Result) {
		res := responsesError(400, message, code)
		return nil, &res
	}
	if req.PreviousResponseID != nil && *req.PreviousResponseID != "" {
		return fail("previous_response_id is not supported: this gateway is stateless and does not store responses; send the full input instead", "unsupported_parameter")
	}
	if req.Background {
		return fail("background mode is not supported", "unsupported_parameter")
	}
	var messages []map[string]any
	// A replayed web_search_call becomes a note merged into the
	// next assistant message (or its own, at the end).
	searchNote := ""
	flushSearchNote := func() {
		if searchNote != "" {
			messages = append(messages, map[string]any{"role": "assistant", "content": searchNote})
			searchNote = ""
		}
	}
	if req.Instructions != nil && *req.Instructions != "" {
		messages = append(messages, map[string]any{"role": "system", "content": *req.Instructions})
	}
	var inputString string
	if json.Unmarshal(req.Input, &inputString) == nil {
		messages = append(messages, map[string]any{"role": "user", "content": inputString})
	} else {
		var items []map[string]json.RawMessage
		if json.Unmarshal(req.Input, &items) != nil {
			return fail("Invalid request: `input` is required (string or array of items)", "invalid_request")
		}
		for _, item := range items {
			var itemType, role string
			_ = json.Unmarshal(item["type"], &itemType)
			_ = json.Unmarshal(item["role"], &role)
			switch {
			case itemType == "message" || (itemType == "" && role != ""):
				if role == "" {
					role = "user"
				}
				if role == "developer" {
					role = "system"
				}
				if role != "user" && role != "assistant" && role != "system" {
					return fail(fmt.Sprintf("unsupported message role %q", role), "unsupported_parameter")
				}
				content, res := responsesContent(item["content"])
				if res != nil {
					return nil, res
				}
				if role == "assistant" && searchNote != "" {
					if text, ok := content.(string); ok {
						content = searchNote + "\n" + text
						searchNote = ""
					} else {
						flushSearchNote()
					}
				}
				messages = append(messages, map[string]any{"role": role, "content": content})
			case itemType == "function_call":
				var callID, name string
				_ = json.Unmarshal(item["call_id"], &callID)
				if callID == "" {
					_ = json.Unmarshal(item["id"], &callID)
				}
				_ = json.Unmarshal(item["name"], &name)
				if callID == "" {
					callID = newID("call_")
				}
				call := map[string]any{
					"id": callID, "type": "function",
					"function": map[string]any{"name": name, "arguments": argsText(item["arguments"])},
				}
				// Consecutive function_call items are one assistant
				// turn with parallel calls; splitting them into one
				// message each makes strict providers reject the
				// history (tool results must follow their calls).
				if n := len(messages); n > 0 && messages[n-1]["role"] == "assistant" {
					if calls, ok := messages[n-1]["tool_calls"].([]map[string]any); ok {
						messages[n-1]["tool_calls"] = append(calls, call)
						continue
					}
				}
				messages = append(messages, map[string]any{
					"role":       "assistant",
					"content":    "",
					"tool_calls": []map[string]any{call},
				})
			case itemType == "function_call_output":
				var callID string
				_ = json.Unmarshal(item["call_id"], &callID)
				content, res := responsesContent(item["output"])
				if res != nil {
					return nil, res
				}
				if text, ok := content.(string); ok {
					messages = append(messages, map[string]any{"role": "tool", "tool_call_id": callID, "content": text})
				} else {
					messages = append(messages, map[string]any{"role": "tool", "tool_call_id": callID, "content": content})
				}
			case itemType == "web_search_call":
				rawItem := map[string]any{}
				for k, v := range item {
					var decoded any
					_ = json.Unmarshal(v, &decoded)
					rawItem[k] = decoded
				}
				if note := webSearchCallToText(rawItem); note != "" {
					if searchNote != "" {
						searchNote += "\n"
					}
					searchNote += note
				}
			case itemType == "reasoning":
				// Accepted and dropped: a stateless gateway cannot
				// replay another model's reasoning trace.
				continue
			default:
				return fail(fmt.Sprintf("unsupported input item type %q", itemType), "unsupported_parameter")
			}
		}
	}
	flushSearchNote()
	if len(messages) == 0 {
		return fail("Invalid request: `input` must contain at least one message", "invalid_request")
	}
	if req.Temperature != nil && (*req.Temperature < 0 || *req.Temperature > 2) {
		return fail("Invalid request: `temperature` must be between 0 and 2", "invalid_request")
	}
	if req.TopP != nil && (*req.TopP < 0 || *req.TopP > 1) {
		return fail("Invalid request: `top_p` must be between 0 and 1", "invalid_request")
	}
	chat := map[string]any{"model": req.Model, "messages": messages, "stream": req.Stream}
	if req.Temperature != nil {
		chat["temperature"] = *req.Temperature
	}
	if req.TopP != nil {
		chat["top_p"] = *req.TopP
	}
	if req.MaxOutputTokens != nil {
		if *req.MaxOutputTokens <= 0 {
			return fail("Invalid request: `max_output_tokens` must be positive", "invalid_request")
		}
		chat["max_tokens"] = *req.MaxOutputTokens
	}
	if len(req.Tools) > 0 {
		var tools []map[string]any
		for _, tool := range req.Tools {
			if tool.Type != "function" {
				return fail(fmt.Sprintf("unsupported tool type %q: only function tools are supported", tool.Type), "unsupported_tool")
			}
			name, description, params, strict := tool.Name, tool.Description, tool.Parameters, tool.Strict
			if tool.Function != nil {
				name, description, params, strict = tool.Function.Name, tool.Function.Description, tool.Function.Parameters, tool.Function.Strict
			}
			if name == "" {
				return fail("Invalid request: function tool without a name", "invalid_request")
			}
			fn := map[string]any{"name": name}
			if description != "" {
				fn["description"] = description
			}
			if len(params) > 0 {
				fn["parameters"] = json.RawMessage(params)
			} else {
				fn["parameters"] = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			if strict != nil {
				fn["strict"] = *strict
			}
			tools = append(tools, map[string]any{"type": "function", "function": fn})
		}
		chat["tools"] = tools
	}
	if len(req.ToolChoice) > 0 && string(req.ToolChoice) != "null" {
		var choiceString string
		if json.Unmarshal(req.ToolChoice, &choiceString) == nil {
			switch choiceString {
			case "auto", "none", "required":
				chat["tool_choice"] = choiceString
			default:
				return fail(fmt.Sprintf("unsupported tool_choice %q", choiceString), "unsupported_parameter")
			}
		} else {
			var choice struct {
				Type string `json:"type"`
				Name string `json:"name"`
			}
			if json.Unmarshal(req.ToolChoice, &choice) != nil {
				return fail("unsupported tool_choice: use \"auto\", \"none\", \"required\" or {type:\"function\",name}", "unsupported_parameter")
			}
			if responsesWebSearchType.MatchString(choice.Type) {
				choice.Type, choice.Name = "function", webSearchToolName
			}
			if choice.Type != "function" || choice.Name == "" {
				return fail("unsupported tool_choice: use \"auto\", \"none\", \"required\" or {type:\"function\",name}", "unsupported_parameter")
			}
			chat["tool_choice"] = map[string]any{"type": "function", "function": map[string]any{"name": choice.Name}}
		}
	}
	if req.ParallelToolCalls != nil {
		chat["parallel_tool_calls"] = *req.ParallelToolCalls
	}
	if len(req.Text) > 0 && string(req.Text) != "null" {
		var text struct {
			Verbosity string `json:"verbosity"`
			Format    struct {
				Type   string          `json:"type"`
				Name   string          `json:"name"`
				Schema json.RawMessage `json:"schema"`
				Strict *bool           `json:"strict"`
			} `json:"format"`
		}
		if json.Unmarshal(req.Text, &text) == nil {
			// Verbosity has no chat field: it becomes a system
			// instruction, the only channel free models honor.
			switch text.Verbosity {
			case "low":
				chat["messages"] = prependSystem(chat["messages"], "Answer concisely; keep the response brief.")
			case "high":
				chat["messages"] = prependSystem(chat["messages"], "Answer thoroughly and in detail.")
			case "", "medium":
			default:
				return fail(fmt.Sprintf("unsupported text.verbosity %q", text.Verbosity), "unsupported_parameter")
			}
		}
		if json.Unmarshal(req.Text, &text) == nil && text.Format.Type != "" {
			switch text.Format.Type {
			case "text":
			case "json_object":
				chat["response_format"] = map[string]any{"type": "json_object"}
			case "json_schema":
				schema := map[string]any{"name": text.Format.Name}
				if len(text.Format.Schema) > 0 {
					schema["schema"] = json.RawMessage(text.Format.Schema)
				}
				if text.Format.Strict != nil {
					schema["strict"] = *text.Format.Strict
				}
				chat["response_format"] = map[string]any{"type": "json_schema", "json_schema": schema}
			default:
				return fail(fmt.Sprintf("unsupported text.format type %q", text.Format.Type), "unsupported_parameter")
			}
		}
	}
	if len(req.Reasoning) > 0 && string(req.Reasoning) != "null" {
		var reasoning struct {
			Effort  string `json:"effort"`
			Summary string `json:"summary"`
		}
		if json.Unmarshal(req.Reasoning, &reasoning) == nil {
			if reasoning.Effort != "" {
				chat["reasoning_effort"] = reasoning.Effort
			}
			// summary auto/detailed asks for visible reasoning:
			// reasoning_effort is the lever free models expose,
			// and the reasoning item is emitted whenever the
			// provider returns reasoning (see responseObject).
			if (reasoning.Summary == "auto" || reasoning.Summary == "detailed") && reasoning.Effort == "" {
				chat["reasoning_effort"] = "medium"
			}
		}
	}
	body, err := json.Marshal(chat)
	if err != nil {
		res := responsesError(400, "Invalid request: "+err.Error(), "invalid_request")
		return nil, &res
	}
	return body, nil
}

// responsesContent converts a Responses content value (string or
// parts) to a chat content value (string, or parts when an image
// is present).
func responsesContent(raw json.RawMessage) (any, *Result) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, nil
	}
	var parts []map[string]json.RawMessage
	if json.Unmarshal(raw, &parts) != nil {
		res := responsesError(400, "Invalid request: content must be a string or an array of parts", "invalid_request")
		return nil, &res
	}
	var chatParts []map[string]any
	hasImage := false
	var texts []string
	for _, part := range parts {
		var partType, text string
		_ = json.Unmarshal(part["type"], &partType)
		_ = json.Unmarshal(part["text"], &text)
		switch partType {
		case "input_text", "output_text", "text", "summary_text", "":
			texts = append(texts, text)
			chatParts = append(chatParts, map[string]any{"type": "text", "text": text})
		case "refusal":
			var refusal string
			_ = json.Unmarshal(part["refusal"], &refusal)
			texts = append(texts, refusal)
			chatParts = append(chatParts, map[string]any{"type": "text", "text": refusal})
		case "input_image":
			var imageURL, detail, fileID string
			_ = json.Unmarshal(part["image_url"], &imageURL)
			_ = json.Unmarshal(part["detail"], &detail)
			_ = json.Unmarshal(part["file_id"], &fileID)
			if imageURL == "" {
				res := responsesError(400, "input_image with file_id is not supported; send image_url (https or data: URL)", "unsupported_parameter")
				return nil, &res
			}
			hasImage = true
			image := map[string]any{"url": imageURL}
			if detail != "" {
				image["detail"] = detail
			}
			chatParts = append(chatParts, map[string]any{"type": "image_url", "image_url": image})
		default:
			res := responsesError(400, fmt.Sprintf("unsupported content part type %q", partType), "unsupported_parameter")
			return nil, &res
		}
	}
	if !hasImage {
		return strings.Join(texts, ""), nil
	}
	return chatParts, nil
}

func incompleteReason(finishReason string) string {
	switch finishReason {
	case "length":
		return "max_output_tokens"
	case "content_filter":
		return "content_filter"
	}
	return ""
}

// responseObject builds the Responses API object from a chat answer.
func (s *Service) responseObject(id string, req *responsesRequest, servedModel string, ans *chatAnswer) map[string]any {
	output := []map[string]any{}
	if ans.Reasoning != "" {
		output = append(output, map[string]any{
			"id": newID("rs_"), "type": "reasoning",
			"summary": []map[string]any{{"type": "summary_text", "text": ans.Reasoning}},
		})
	}
	if ans.Refusal != "" {
		output = append(output, map[string]any{
			"id": newID("msg_"), "type": "message", "status": "completed", "role": "assistant",
			"content": []map[string]any{{"type": "refusal", "refusal": ans.Refusal}},
		})
	} else if ans.Text != "" || len(ans.ToolCalls) == 0 {
		output = append(output, map[string]any{
			"id": newID("msg_"), "type": "message", "status": "completed", "role": "assistant",
			"content": []map[string]any{{"type": "output_text", "text": ans.Text, "annotations": []any{}}},
		})
	}
	for _, call := range ans.ToolCalls {
		output = append(output, map[string]any{
			"id": newID("fc_"), "type": "function_call", "status": "completed",
			"call_id": call.ID, "name": call.Name, "arguments": call.Args,
		})
	}
	status := "completed"
	obj := map[string]any{
		"id": id, "object": "response",
		"created_at":  s.now().Unix(),
		"status":      status,
		"model":       servedModel,
		"output":      output,
		"output_text": ans.Text,
		"usage": map[string]any{
			"input_tokens":          ans.InputTokens,
			"input_tokens_details":  map[string]any{"cached_tokens": ans.CachedTokens},
			"output_tokens":         ans.OutputTokens,
			"output_tokens_details": map[string]any{"reasoning_tokens": ans.ReasonTokens},
			"total_tokens":          ans.InputTokens + ans.OutputTokens,
		},
		"error":               nil,
		"incomplete_details":  nil,
		"instructions":        req.Instructions,
		"max_output_tokens":   req.MaxOutputTokens,
		"parallel_tool_calls": req.ParallelToolCalls == nil || *req.ParallelToolCalls,
		"temperature":         req.Temperature,
		"top_p":               req.TopP,
		"tool_choice":         json.RawMessage(orJSON(req.ToolChoice, `"auto"`)),
		"tools":               responsesToolsEcho(req),
		"metadata":            map[string]any{},
		"store":               false,
	}
	if reason := incompleteReason(ans.FinishReason); reason != "" {
		obj["status"] = "incomplete"
		obj["incomplete_details"] = map[string]any{"reason": reason}
	}
	return obj
}

func orJSON(raw json.RawMessage, fallback string) []byte {
	if len(raw) == 0 || string(raw) == "null" {
		return []byte(fallback)
	}
	return raw
}

func responsesToolsEcho(req *responsesRequest) []map[string]any {
	tools := []map[string]any{}
	for _, tool := range req.Tools {
		name, description, params := tool.Name, tool.Description, tool.Parameters
		if tool.Function != nil {
			name, description, params = tool.Function.Name, tool.Function.Description, tool.Function.Parameters
		}
		echo := map[string]any{"type": "function", "name": name, "description": description}
		if len(params) > 0 {
			echo["parameters"] = json.RawMessage(params)
		}
		tools = append(tools, echo)
	}
	return tools
}

// responsesOnce runs one Responses API request through the chat
// engine. Responses (websearch_surfaces.go) wraps it with the
// agent web-search loop.
func (s *Service) responsesOnce(ctx context.Context, raw []byte) Result {
	ctx = WithSurface(ctx, "responses")
	var req responsesRequest
	if err := json.Unmarshal(raw, &req); err != nil || strings.TrimSpace(req.Model) == "" {
		return responsesError(400, "Invalid request: `model` is required and the body must be JSON", "invalid_request")
	}
	chatBody, failRes := responsesToChat(&req)
	if failRes != nil {
		return *failRes
	}
	result := s.Chat(ctx, chatBody)
	id := newID("resp_")
	if result.Stream != nil {
		transform := newResponsesStream(result, &req, id, s.now())
		return wrapStreamResult(result, transform)
	}
	if result.Status != 200 {
		// Chat errors are already OpenAI-shaped.
		return result
	}
	ans, err := parseChatAnswer(result.Body)
	if err != nil {
		return responsesError(502, "upstream returned a malformed chat completion", "upstream_error")
	}
	if ans.InputTokens == 0 {
		ans.InputTokens = result.InputTokens
	}
	if ans.OutputTokens == 0 {
		ans.OutputTokens = result.OutputTokens
	}
	served := result.ServedModel
	if served == "" {
		served = ans.Model
	}
	body, _ := json.Marshal(s.responseObject(id, &req, served, ans))
	result.Body = body
	return result
}

// --- streaming ---

type responsesStreamState struct {
	seq          int
	id           string
	req          *responsesRequest
	servedModel  string
	createdAt    int64
	nextIndex    int
	textItemID   string
	textIndex    int
	textOpen     bool
	textBuf      strings.Builder
	reasonItemID string
	reasonIndex  int
	reasonOpen   bool
	reasonBuf    strings.Builder
	tools        map[int]*responsesToolState
	toolOrder    []int
	finishReason string
	segments     []responsesSegment
	usageIn      int64
	usageOut     int64
	sawAny       bool
}

type responsesSegment struct {
	kind  string // message | reasoning
	index int
	id    string
	text  string
}

type responsesToolState struct {
	itemID  string
	index   int
	callID  string
	name    string
	args    strings.Builder
	started bool
}

func (st *responsesStreamState) event(name string, payload map[string]any) []byte {
	payload["type"] = name
	payload["sequence_number"] = st.seq
	st.seq++
	return sseEvent(name, payload)
}

func (st *responsesStreamState) skeleton(status string) map[string]any {
	return map[string]any{
		"id": st.id, "object": "response", "created_at": st.createdAt,
		"status": status, "model": st.servedModel,
		"output": []any{}, "output_text": "",
		"error": nil, "incomplete_details": nil,
		"instructions": st.req.Instructions, "max_output_tokens": st.req.MaxOutputTokens,
		"parallel_tool_calls": st.req.ParallelToolCalls == nil || *st.req.ParallelToolCalls,
		"temperature":         st.req.Temperature, "top_p": st.req.TopP,
		"tool_choice": json.RawMessage(orJSON(st.req.ToolChoice, `"auto"`)),
		"tools":       responsesToolsEcho(st.req),
		"metadata":    map[string]any{}, "store": false,
	}
}

func (st *responsesStreamState) closeText() []byte {
	if !st.textOpen {
		return nil
	}
	st.textOpen = false
	text := st.textBuf.String()
	st.segments = append(st.segments, responsesSegment{kind: "message", index: st.textIndex, id: st.textItemID, text: text})
	var out []byte
	out = append(out, st.event("response.output_text.done", map[string]any{
		"item_id": st.textItemID, "output_index": st.textIndex, "content_index": 0, "text": text,
	})...)
	out = append(out, st.event("response.content_part.done", map[string]any{
		"item_id": st.textItemID, "output_index": st.textIndex, "content_index": 0,
		"part": map[string]any{"type": "output_text", "text": text, "annotations": []any{}},
	})...)
	out = append(out, st.event("response.output_item.done", map[string]any{
		"output_index": st.textIndex,
		"item": map[string]any{
			"id": st.textItemID, "type": "message", "status": "completed", "role": "assistant",
			"content": []map[string]any{{"type": "output_text", "text": text, "annotations": []any{}}},
		},
	})...)
	return out
}

func (st *responsesStreamState) closeReasoning() []byte {
	if !st.reasonOpen {
		return nil
	}
	st.reasonOpen = false
	text := st.reasonBuf.String()
	st.segments = append(st.segments, responsesSegment{kind: "reasoning", index: st.reasonIndex, id: st.reasonItemID, text: text})
	var out []byte
	out = append(out, st.event("response.reasoning_summary_text.done", map[string]any{
		"item_id": st.reasonItemID, "output_index": st.reasonIndex, "summary_index": 0, "text": text,
	})...)
	out = append(out, st.event("response.reasoning_summary_part.done", map[string]any{
		"item_id": st.reasonItemID, "output_index": st.reasonIndex, "summary_index": 0,
		"part": map[string]any{"type": "summary_text", "text": text},
	})...)
	out = append(out, st.event("response.output_item.done", map[string]any{
		"output_index": st.reasonIndex,
		"item": map[string]any{
			"id": st.reasonItemID, "type": "reasoning",
			"summary": []map[string]any{{"type": "summary_text", "text": text}},
		},
	})...)
	return out
}

func newResponsesStream(result Result, req *responsesRequest, id string, now time.Time) *sseTransform {
	st := &responsesStreamState{
		id: id, req: req, servedModel: result.ServedModel,
		createdAt: now.Unix(), tools: map[int]*responsesToolState{},
	}
	var initial []byte
	initial = append(initial, st.event("response.created", map[string]any{"response": st.skeleton("in_progress")})...)
	initial = append(initial, st.event("response.in_progress", map[string]any{"response": st.skeleton("in_progress")})...)

	onChunk := func(chunk *chatChunk) []byte {
		var out []byte
		if chunk.HasUsage {
			st.usageIn, st.usageOut = chunk.InputTokens, chunk.OutputTokens
		}
		if chunk.FinishReason != "" {
			st.finishReason = chunk.FinishReason
		}
		if chunk.Reasoning != "" {
			st.sawAny = true
			out = append(out, st.closeText()...)
			if !st.reasonOpen {
				st.reasonOpen = true
				st.reasonItemID = newID("rs_")
				st.reasonIndex = st.nextIndex
				st.nextIndex++
				st.reasonBuf.Reset()
				out = append(out, st.event("response.output_item.added", map[string]any{
					"output_index": st.reasonIndex,
					"item":         map[string]any{"id": st.reasonItemID, "type": "reasoning", "summary": []any{}},
				})...)
				out = append(out, st.event("response.reasoning_summary_part.added", map[string]any{
					"item_id": st.reasonItemID, "output_index": st.reasonIndex, "summary_index": 0,
					"part": map[string]any{"type": "summary_text", "text": ""},
				})...)
			}
			st.reasonBuf.WriteString(chunk.Reasoning)
			out = append(out, st.event("response.reasoning_summary_text.delta", map[string]any{
				"item_id": st.reasonItemID, "output_index": st.reasonIndex, "summary_index": 0, "delta": chunk.Reasoning,
			})...)
		}
		if chunk.Text != "" {
			st.sawAny = true
			out = append(out, st.closeReasoning()...)
			if !st.textOpen {
				st.textOpen = true
				st.textItemID = newID("msg_")
				st.textIndex = st.nextIndex
				st.nextIndex++
				st.textBuf.Reset()
				out = append(out, st.event("response.output_item.added", map[string]any{
					"output_index": st.textIndex,
					"item": map[string]any{
						"id": st.textItemID, "type": "message", "status": "in_progress", "role": "assistant",
						"content": []any{},
					},
				})...)
				out = append(out, st.event("response.content_part.added", map[string]any{
					"item_id": st.textItemID, "output_index": st.textIndex, "content_index": 0,
					"part": map[string]any{"type": "output_text", "text": "", "annotations": []any{}},
				})...)
			}
			st.textBuf.WriteString(chunk.Text)
			out = append(out, st.event("response.output_text.delta", map[string]any{
				"item_id": st.textItemID, "output_index": st.textIndex, "content_index": 0, "delta": chunk.Text,
			})...)
		}
		for _, frag := range chunk.ToolDeltas {
			st.sawAny = true
			out = append(out, st.closeReasoning()...)
			out = append(out, st.closeText()...)
			tool, ok := st.tools[frag.Index]
			if !ok {
				tool = &responsesToolState{itemID: newID("fc_"), index: st.nextIndex, callID: frag.ID, name: frag.Name}
				st.nextIndex++
				if tool.callID == "" {
					tool.callID = newID("call_")
				}
				st.tools[frag.Index] = tool
				st.toolOrder = append(st.toolOrder, frag.Index)
			}
			if frag.ID != "" {
				tool.callID = frag.ID
			}
			if frag.Name != "" {
				tool.name = frag.Name
			}
			if !tool.started {
				// Wait for the name (some providers send it after
				// the first fragment) or for arguments, instead of
				// announcing a nameless function_call.
				if tool.name == "" && frag.Args == "" {
					continue
				}
				tool.started = true
				out = append(out, st.event("response.output_item.added", map[string]any{
					"output_index": tool.index,
					"item": map[string]any{
						"id": tool.itemID, "type": "function_call", "status": "in_progress",
						"call_id": tool.callID, "name": tool.name, "arguments": "",
					},
				})...)
			}
			if frag.Args != "" {
				tool.args.WriteString(frag.Args)
				out = append(out, st.event("response.function_call_arguments.delta", map[string]any{
					"item_id": tool.itemID, "output_index": tool.index, "delta": frag.Args,
				})...)
			}
		}
		return out
	}

	onDone := func(readErr error) []byte {
		var out []byte
		if readErr != nil {
			failed := st.skeleton("failed")
			failed["error"] = map[string]any{"code": "stream_error", "message": "provider stream interrupted: " + readErr.Error()}
			out = append(out, st.event("response.failed", map[string]any{"response": failed})...)
			return out
		}
		out = append(out, st.closeReasoning()...)
		out = append(out, st.closeText()...)
		// Final output array, in output_index order, from the
		// closed text/reasoning segments plus the tool items.
		type indexed struct {
			index int
			item  map[string]any
		}
		var items []indexed
		var fullText strings.Builder
		for _, seg := range st.segments {
			if seg.kind == "reasoning" {
				items = append(items, indexed{seg.index, map[string]any{
					"id": seg.id, "type": "reasoning",
					"summary": []map[string]any{{"type": "summary_text", "text": seg.text}},
				}})
			} else {
				fullText.WriteString(seg.text)
				items = append(items, indexed{seg.index, map[string]any{
					"id": seg.id, "type": "message", "status": "completed", "role": "assistant",
					"content": []map[string]any{{"type": "output_text", "text": seg.text, "annotations": []any{}}},
				}})
			}
		}
		for _, idx := range st.toolOrder {
			tool := st.tools[idx]
			if !tool.started {
				tool.started = true
				out = append(out, st.event("response.output_item.added", map[string]any{
					"output_index": tool.index,
					"item": map[string]any{
						"id": tool.itemID, "type": "function_call", "status": "in_progress",
						"call_id": tool.callID, "name": tool.name, "arguments": "",
					},
				})...)
			}
			args := tool.args.String()
			if strings.TrimSpace(args) == "" {
				args = "{}"
			}
			out = append(out, st.event("response.function_call_arguments.done", map[string]any{
				"item_id": tool.itemID, "output_index": tool.index, "arguments": args,
			})...)
			item := map[string]any{
				"id": tool.itemID, "type": "function_call", "status": "completed",
				"call_id": tool.callID, "name": tool.name, "arguments": args,
			}
			out = append(out, st.event("response.output_item.done", map[string]any{
				"output_index": tool.index, "item": item,
			})...)
			items = append(items, indexed{tool.index, item})
		}
		if len(items) == 0 {
			// Empty answer: still emit one empty message item so
			// clients see a well-formed output array.
			itemID := newID("msg_")
			out = append(out, st.event("response.output_item.added", map[string]any{
				"output_index": 0,
				"item": map[string]any{
					"id": itemID, "type": "message", "status": "in_progress", "role": "assistant", "content": []any{},
				},
			})...)
			item := map[string]any{
				"id": itemID, "type": "message", "status": "completed", "role": "assistant",
				"content": []map[string]any{{"type": "output_text", "text": "", "annotations": []any{}}},
			}
			out = append(out, st.event("response.output_item.done", map[string]any{
				"output_index": 0, "item": item,
			})...)
			items = append(items, indexed{0, item})
		}
		// Sort by output_index (insertion sort; item counts are tiny).
		for i := 1; i < len(items); i++ {
			for j := i; j > 0 && items[j].index < items[j-1].index; j-- {
				items[j], items[j-1] = items[j-1], items[j]
			}
		}
		output := make([]map[string]any, len(items))
		for i, it := range items {
			output[i] = it.item
		}
		final := st.skeleton("completed")
		final["output"] = output
		final["output_text"] = fullText.String()
		final["usage"] = map[string]any{
			"input_tokens":          st.usageIn,
			"input_tokens_details":  map[string]any{"cached_tokens": 0},
			"output_tokens":         st.usageOut,
			"output_tokens_details": map[string]any{"reasoning_tokens": 0},
			"total_tokens":          st.usageIn + st.usageOut,
		}
		if reason := incompleteReason(st.finishReason); reason != "" {
			final["status"] = "incomplete"
			final["incomplete_details"] = map[string]any{"reason": reason}
			out = append(out, st.event("response.incomplete", map[string]any{"response": final})...)
		} else {
			out = append(out, st.event("response.completed", map[string]any{"response": final})...)
		}
		return out
	}

	return newSSETransform(result.Stream, initial, onChunk, onDone)
}

// prependSystem inserts a system instruction at the head of the
// chat messages value built by responsesToChat.
func prependSystem(messages any, instruction string) any {
	list, _ := messages.([]map[string]any)
	return append([]map[string]any{{"role": "system", "content": instruction}}, list...)
}
