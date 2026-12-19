package llmapi

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// Google (Gemini) and Cloudflare Workers AI, the two platforms the
// generic adapter could not serve before. Both are called through
// their official OpenAI-compatible endpoints:
//
//   - Google: https://generativelanguage.googleapis.com/v1beta/openai
//     (chat, streaming, function calling, structured output and
//     images; thought signatures ride the extra_content member the
//     endpoint itself emits, so multi-turn tools keep working when
//     the client echoes assistant messages back). The catalog's
//     model_ids (gemini-2.5-flash, gemma-4-31b-it, ...) are the ids
//     that endpoint takes. The layer is beta and may ignore some
//     OpenAI fields; the native generateContent mapping the
//     original maintains (40KB of quirks: thought-signature cache,
//     Gemma system folding, thinking budgets) is not replicated
//     until a real quirk breaks a real request.
//   - Cloudflare: https://api.cloudflare.com/client/v4/accounts/
//     {account_id}/ai/v1/chat/completions, exactly as the original
//     calls it. The stored key is "account_id:api_token"; the
//     account builds the URL and only the token goes in the Bearer
//     header. A key-level base_url override replaces the whole
//     account-scoped base (used by tests against a local mock).

// parseCloudflareKey splits "account_id:api_token".
func parseCloudflareKey(plain string) (account, token string, err error) {
	sep := strings.Index(plain, ":")
	if sep <= 0 || sep == len(plain)-1 {
		return "", "", fmt.Errorf("cloudflare key must be in format \"account_id:api_token\" (pega account_id:token en el panel)")
	}
	return plain[:sep], plain[sep+1:], nil
}

// googleKeyError mirrors the original's ASCII guard: a pasted key
// with an ellipsis or control character would otherwise fail as an
// opaque header error upstream.
func googleKeyError(plain string) error {
	for i, c := range plain {
		if c < 0x20 || c > 0x7e {
			return fmt.Errorf("google API key contains a non-ASCII/control character at index %d (key truncada al pegar?)", i)
		}
	}
	return nil
}

// normalizeCloudflareBody rewrites the model and flattens message
// content the way Workers AI requires: it rejects content:null on
// assistant tool-call messages and does not accept the array
// content envelope, except user messages carrying images, which
// keep the envelope. Text parts join with newlines.
func normalizeCloudflareBody(raw []byte, modelID string, stream bool) ([]byte, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	encoded, _ := json.Marshal(modelID)
	fields["model"] = encoded
	normalizeChatFields(fields)
	if stream {
		if _, ok := fields["stream_options"]; !ok {
			fields["stream_options"] = json.RawMessage(`{"include_usage":true}`)
		}
	}
	var messages []map[string]json.RawMessage
	if rawMessages, ok := fields["messages"]; ok {
		if err := json.Unmarshal(rawMessages, &messages); err == nil {
			for _, m := range messages {
				var role string
				_ = json.Unmarshal(m["role"], &role)
				content, has := m["content"]
				if !has || string(content) == "null" {
					m["content"] = json.RawMessage(`""`)
					continue
				}
				var parts []map[string]json.RawMessage
				if err := json.Unmarshal(content, &parts); err != nil {
					continue // already a string
				}
				if role == "user" && contentHasImage(parts) {
					continue
				}
				var texts []string
				for _, part := range parts {
					var typ, text string
					_ = json.Unmarshal(part["type"], &typ)
					_ = json.Unmarshal(part["text"], &text)
					if typ == "text" || typ == "" {
						texts = append(texts, text)
					}
				}
				flat, _ := json.Marshal(strings.Join(texts, "\n"))
				m["content"] = flat
			}
			if encodedMessages, err := json.Marshal(messages); err == nil {
				fields["messages"] = encodedMessages
			}
		}
	}
	return json.Marshal(fields)
}

func contentHasImage(parts []map[string]json.RawMessage) bool {
	for _, part := range parts {
		var typ string
		_ = json.Unmarshal(part["type"], &typ)
		if typ == "image_url" || typ == "image" || typ == "input_image" {
			return true
		}
	}
	return false
}

// textifyScalarContent turns number/boolean content back into text.
// Workers AI streams a bare-number token as a JSON number
// ("delta":{"content":2}); OpenAI clients expect a string and drop
// the digits otherwise (seen live by the original, Dec 2026).
func textifyScalarContent(body []byte) []byte {
	var root map[string]any
	if err := json.Unmarshal(body, &root); err != nil {
		return body
	}
	choices, _ := root["choices"].([]any)
	changed := false
	for _, c := range choices {
		choice, _ := c.(map[string]any)
		for _, field := range []string{"message", "delta"} {
			msg, _ := choice[field].(map[string]any)
			for _, f := range []string{"content", "reasoning_content"} {
				switch v := msg[f].(type) {
				case float64:
					msg[f] = strconv.FormatFloat(v, 'f', -1, 64)
					changed = true
				case bool:
					msg[f] = strconv.FormatBool(v)
					changed = true
				}
			}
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

// textifyStream wraps an SSE body rewriting each data: line through
// textifyScalarContent. Non-data lines and [DONE] pass untouched.
type textifyStream struct {
	src io.ReadCloser
	r   *bufio.Reader
	buf []byte
	err error
}

func newTextifyStream(src io.ReadCloser) *textifyStream {
	return &textifyStream{src: src, r: bufio.NewReader(src)}
}

func (t *textifyStream) Read(p []byte) (int, error) {
	for len(t.buf) == 0 {
		if t.err != nil {
			return 0, t.err
		}
		line, err := t.r.ReadString('\n')
		if line != "" {
			t.buf = []byte(textifySSELine(line))
		}
		if err != nil {
			t.err = err
			if len(t.buf) == 0 {
				return 0, err
			}
		}
	}
	n := copy(p, t.buf)
	t.buf = t.buf[n:]
	return n, nil
}

func (t *textifyStream) Close() error { return t.src.Close() }

func textifySSELine(line string) string {
	trimmed := strings.TrimRight(line, "\r\n")
	if !strings.HasPrefix(trimmed, "data:") {
		return line
	}
	payload := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
	if payload == "" || payload == "[DONE]" {
		return line
	}
	return "data: " + string(textifyScalarContent([]byte(payload))) + "\n"
}
