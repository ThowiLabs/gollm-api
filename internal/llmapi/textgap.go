package llmapi

import (
	"context"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
)

// Text-gap round (PROYECTO.md §39): the clear §35 leftovers plus
// the text surfaces the original exposes that GoLLM-API did not.
// Everything here rides the same chat engine, so routing, quotas,
// cooldowns and the requests log stay identical across surfaces.

// SettingStore is the optional Store extension for settings rows
// the text path honors (unified_max_tokens, ollama_emulation,
// system_date_injection, min_context_window, response cache).
type SettingStore interface {
	Setting(ctx context.Context, key string) (string, error)
}

func (s *Service) setting(ctx context.Context, key string) string {
	if ss, ok := s.Store.(SettingStore); ok {
		if v, err := ss.Setting(ctx, key); err == nil {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// normalizeChatFields resolves the parameter dialects clients send
// into the one shape every OpenAI-compatible provider accepts:
// max_completion_tokens (OpenAI's newer alias) becomes max_tokens,
// and reasoning:{effort,max_tokens} becomes reasoning_effort +
// thinking_budget. Before this, a client sending only
// max_completion_tokens got the provider's tiny server-side
// default, and strict providers 400'd on the unknown field.
func normalizeChatFields(fields map[string]json.RawMessage) {
	if v, ok := fields["max_completion_tokens"]; ok {
		if _, has := fields["max_tokens"]; !has && string(v) != "null" {
			fields["max_tokens"] = v
		}
		delete(fields, "max_completion_tokens")
	}
	if v, ok := fields["reasoning"]; ok && string(v) != "null" {
		var reasoning struct {
			Effort    string `json:"effort"`
			MaxTokens *int64 `json:"max_tokens"`
		}
		if json.Unmarshal(v, &reasoning) == nil {
			if reasoning.Effort != "" {
				if _, has := fields["reasoning_effort"]; !has {
					enc, _ := json.Marshal(reasoning.Effort)
					fields["reasoning_effort"] = enc
				}
			}
			if reasoning.MaxTokens != nil && *reasoning.MaxTokens > 0 {
				if _, has := fields["thinking_budget"]; !has {
					enc, _ := json.Marshal(*reasoning.MaxTokens)
					fields["thinking_budget"] = enc
				}
			}
			delete(fields, "reasoning")
		}
	}
}

// parseOutputCeiling reads the output ceiling a provider names
// when it rejects max_tokens as too large, mirroring the
// original's output-cap.ts: both the parameter name and a
// ceiling phrase must appear in the same clause, so a message
// like "max_tokens (128000) exceeds model's maximum output
// tokens (65536)" yields 65536, not the requested 128000, and a
// context rejection that merely mentions the parameter learns
// nothing.
var outputCeilingRe = regexp.MustCompile(`(?i)\b(?:max[_ ]tokens|max_completion_tokens|max_output_tokens|max_output|maxoutputtokens|max_new_tokens)\b[^.;]{0,60}?(?:less than or equal to|must be less than|at most|no (?:more|greater) than|(?:cannot|must not|can not) exceed|greater than the maximum|maximum output tokens|maximum allowed value|max output tokens|maximum value|output limit|maximum is|exceeds (?:the )?model(?:'s)? max_output)\W{0,4}(?:of\s+)?\W{0,2}(\d{3,7})`)

func parseOutputCeiling(message string) int64 {
	m := outputCeilingRe.FindStringSubmatch(message)
	if m == nil {
		return 0
	}
	ceiling, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil || ceiling <= 0 {
		return 0
	}
	return ceiling
}

// retryTransform rewrites an upstream request body after a 400
// that names a parameter dialect problem, so the same key gets
// one corrected retry instead of the request dying (or failing
// over to a worse model) over a field name:
//   - stream_options/include_usage rejected: drop stream_options
//     (usage is harvested when present, never required).
//   - max_tokens vs max_completion_tokens: swap to the other name.
//   - output ceiling named in the message: clamp max_tokens to it
//     (the original's learned output cap, applied immediately).
func retryTransform(body []byte, status int, message string) ([]byte, bool) {
	if status != 400 && status != 422 {
		return nil, false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) != nil {
		return nil, false
	}
	lower := strings.ToLower(message)
	changed := false
	// A provider rejecting replayed reasoning_content as an
	// unknown field (Groq/Cerebras phrasing, #2394): retry
	// once without it. A message asking FOR the field
	// (DeepSeek "required") does not match.
	if status == 400 && (strings.Contains(lower, "reasoning_content' is unsupported") ||
		strings.Contains(lower, "reasoning_content is unsupported") ||
		strings.Contains(lower, `unrecognized key: "reasoning_content`) ||
		strings.Contains(lower, "unrecognized key: reasoning_content")) {
		var messages []map[string]json.RawMessage
		if json.Unmarshal(fields["messages"], &messages) == nil {
			stripped := false
			for _, msg := range messages {
				var role string
				_ = json.Unmarshal(msg["role"], &role)
				if role == "assistant" {
					if _, has := msg["reasoning_content"]; has {
						delete(msg, "reasoning_content")
						stripped = true
					}
				}
			}
			if stripped {
				if enc, err := json.Marshal(messages); err == nil {
					fields["messages"] = enc
					changed = true
				}
			}
		}
	}
	if strings.Contains(lower, "stream_options") || strings.Contains(lower, "include_usage") {
		if _, ok := fields["stream_options"]; ok {
			delete(fields, "stream_options")
			changed = true
		}
	}
	if strings.Contains(lower, "max_completion_tokens") {
		if v, ok := fields["max_tokens"]; ok {
			fields["max_completion_tokens"] = v
			delete(fields, "max_tokens")
			changed = true
		}
	} else if strings.Contains(lower, "max_tokens") {
		if v, ok := fields["max_completion_tokens"]; ok {
			fields["max_tokens"] = v
			delete(fields, "max_completion_tokens")
			changed = true
		}
	}
	if capVal := parseOutputCeiling(message); capVal > 0 {
		for _, field := range []string{"max_tokens", "max_completion_tokens"} {
			var current int64
			if v, ok := fields[field]; ok && json.Unmarshal(v, &current) == nil && current > capVal {
				enc, _ := json.Marshal(capVal)
				fields[field] = enc
				changed = true
			}
		}
	}
	if !changed {
		return nil, false
	}
	out, err := json.Marshal(fields)
	if err != nil {
		return nil, false
	}
	return out, true
}

// extractThink splits a leading <think>...</think> block (the
// DeepSeek-style inline reasoning dialect) out of content. Models
// that serialize reasoning into content otherwise leak the trace
// into the answer on every surface.
func extractThink(text string) (reasoning, rest string) {
	trimmed := strings.TrimLeft(text, " \t\r\n")
	if !strings.HasPrefix(trimmed, "<think>") {
		return "", text
	}
	end := strings.Index(trimmed, "</think>")
	if end < 0 {
		return "", text
	}
	reasoning = strings.TrimSpace(trimmed[len("<think>"):end])
	rest = strings.TrimLeft(trimmed[end+len("</think>"):], " \t\r\n")
	return reasoning, rest
}

var toolCallTagRe = regexp.MustCompile(`(?s)<tool_call>\s*(\{.*?\})\s*</tool_call>`)
var functionTagRe = regexp.MustCompile(`(?s)<function=([A-Za-z0-9_.-]+)>\s*(\{.*?\})\s*</function>`)

// rescueToolCalls converts inline tool-call dialects a model
// emitted as text (<tool_call>{...}</tool_call>,
// <function=name>{...}</function>) into structured calls. Only
// used when the client declared tools and the provider returned
// no structured tool_calls: agent clients otherwise read the
// call as prose and the task stalls.
func rescueToolCalls(content string) (calls []chatToolCall, rest string) {
	rest = content
	for _, m := range toolCallTagRe.FindAllStringSubmatch(content, -1) {
		var parsed struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
			Args      json.RawMessage `json:"args"`
			Params    json.RawMessage `json:"parameters"`
		}
		if json.Unmarshal([]byte(m[1]), &parsed) != nil || parsed.Name == "" {
			continue
		}
		args := parsed.Arguments
		if len(args) == 0 {
			args = parsed.Args
		}
		if len(args) == 0 {
			args = parsed.Params
		}
		calls = append(calls, chatToolCall{
			ID: newID("call_"), Name: parsed.Name, Args: argsText(args),
			Index: len(calls), HasIndex: true,
		})
		rest = strings.Replace(rest, m[0], "", 1)
	}
	if len(calls) == 0 {
		for _, m := range functionTagRe.FindAllStringSubmatch(content, -1) {
			calls = append(calls, chatToolCall{
				ID: newID("call_"), Name: m[1], Args: argsText(json.RawMessage(m[2])),
				Index: len(calls), HasIndex: true,
			})
			rest = strings.Replace(rest, m[0], "", 1)
		}
	}
	return calls, strings.TrimSpace(rest)
}

// stripJSONFence unwraps a markdown fence around a JSON answer
// and, failing that, extracts the first balanced {...} object.
// Free models asked for JSON mode often answer fenced or with a
// prose preamble; the client asked for machine-readable output.
func stripJSONFence(text string) string {
	trimmed := strings.TrimSpace(text)
	if strings.HasPrefix(trimmed, "```") {
		if nl := strings.Index(trimmed, "\n"); nl >= 0 {
			inner := strings.TrimSpace(trimmed[nl+1:])
			inner = strings.TrimSuffix(inner, "```")
			inner = strings.TrimSpace(inner)
			if json.Valid([]byte(inner)) {
				return inner
			}
		}
	}
	if json.Valid([]byte(trimmed)) {
		return trimmed
	}
	start := strings.Index(trimmed, "{")
	if start < 0 {
		return text
	}
	depth := 0
	inString := false
	escaped := false
	for i := start; i < len(trimmed); i++ {
		c := trimmed[i]
		if inString {
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				candidate := trimmed[start : i+1]
				if json.Valid([]byte(candidate)) {
					return candidate
				}
				return text
			}
		}
	}
	return text
}

func wantsJSON(rawReq []byte) bool {
	var parsed struct {
		ResponseFormat struct {
			Type string `json:"type"`
		} `json:"response_format"`
	}
	if json.Unmarshal(rawReq, &parsed) != nil {
		return false
	}
	return parsed.ResponseFormat.Type == "json_object" || parsed.ResponseFormat.Type == "json_schema"
}

func declaresTools(rawReq []byte) bool {
	var parsed struct {
		Tools []json.RawMessage `json:"tools"`
	}
	return json.Unmarshal(rawReq, &parsed) == nil && len(parsed.Tools) > 0
}

// normalizeChatResponseBody repairs a non-streaming chat answer
// in place: think-tag extraction, inline tool-call rescue (when
// tools were declared) and JSON fence stripping (when JSON mode
// was requested). Returns the body untouched when nothing
// applies, so provider extras survive byte for byte.
func normalizeChatResponseBody(body, rawReq []byte) []byte {
	var root map[string]any
	if json.Unmarshal(body, &root) != nil {
		return body
	}
	choices, _ := root["choices"].([]any)
	if len(choices) == 0 {
		return body
	}
	choice, _ := choices[0].(map[string]any)
	msg, _ := choice["message"].(map[string]any)
	if msg == nil {
		return body
	}
	content, _ := msg["content"].(string)
	changed := false
	if reasoning, rest := extractThink(content); reasoning != "" {
		if existing, _ := msg["reasoning_content"].(string); existing == "" {
			msg["reasoning_content"] = reasoning
		}
		content = rest
		msg["content"] = content
		changed = true
	}
	if declaresTools(rawReq) {
		if existing, _ := msg["tool_calls"].([]any); len(existing) == 0 {
			if calls, rest := rescueToolCalls(content); len(calls) > 0 {
				encoded := make([]any, 0, len(calls))
				for _, call := range calls {
					encoded = append(encoded, map[string]any{
						"id": call.ID, "type": "function",
						"function": map[string]any{"name": call.Name, "arguments": call.Args},
					})
				}
				msg["tool_calls"] = encoded
				msg["content"] = rest
				content = rest
				choice["finish_reason"] = "tool_calls"
				changed = true
			}
		}
	}
	if calls, _ := msg["tool_calls"].([]any); len(calls) > 0 {
		for _, rawCall := range calls {
			call, _ := rawCall.(map[string]any)
			fn, _ := call["function"].(map[string]any)
			if fn == nil {
				continue
			}
			if args, _ := fn["arguments"].(string); args != "" {
				if repaired := repairToolArgs(args); repaired != args {
					fn["arguments"] = repaired
					changed = true
				}
			}
		}
	}
	if wantsJSON(rawReq) && content != "" {
		if stripped := stripJSONFence(content); stripped != content {
			msg["content"] = stripped
			changed = true
		}
	}
	if !changed {
		return body
	}
	out, err := json.Marshal(root)
	if err != nil {
		return body
	}
	return out
}

// structuredSatisfied reports whether a JSON-mode answer actually
// carries parseable JSON after fence stripping. When it does
// not, the attempt counts as a provider failure and failover
// tries the next candidate instead of returning prose as success.
func structuredSatisfied(body, rawReq []byte) bool {
	if !wantsJSON(rawReq) {
		return true
	}
	ans, err := parseChatAnswer(body)
	if err != nil || len(ans.ToolCalls) > 0 {
		return true
	}
	return json.Valid([]byte(stripJSONFence(ans.Text)))
}

// prependSystemRaw inserts a system message into a raw messages array.
func prependSystemRaw(raw json.RawMessage, prompt string) json.RawMessage {
	var messages []json.RawMessage
	if json.Unmarshal(raw, &messages) != nil {
		messages = nil
	}
	system, _ := json.Marshal(map[string]any{"role": "system", "content": prompt})
	messages = append([]json.RawMessage{system}, messages...)
	out, _ := json.Marshal(messages)
	return out
}

// rewriteServedModel reports the catalog model that served, not
// whatever alias the provider echoed (served-model drift guard).
func rewriteServedModel(body []byte, modelID string) []byte {
	var root map[string]any
	if json.Unmarshal(body, &root) != nil {
		return body
	}
	if current, _ := root["model"].(string); current == modelID {
		return body
	}
	root["model"] = modelID
	out, err := json.Marshal(root)
	if err != nil {
		return body
	}
	return out
}
