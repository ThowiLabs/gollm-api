package llmapi

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// Shared translation helpers for the additional /v1 surfaces
// (embeddings, responses, messages; block 3). Responses and
// messages are translated to an internal chat-completions request
// and run through Service.Chat, so routing, favorites, vision
// preference, cooldowns, TokenHarbor allowance, quotas, failover
// and the requests log are exactly the chat engine's. The chat
// answer (or its SSE stream) is translated back into each
// surface's wire format.

func newID(prefix string) string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return prefix + "000000000000000000000000"
	}
	return prefix + hex.EncodeToString(b[:])
}

// chatToolCall is one tool call in chat-completions shape.
type chatToolCall struct {
	ID       string
	Name     string
	Args     string // JSON text
	Index    int
	HasIndex bool
}

// chatAnswer is the parsed essence of a chat completion.
type chatAnswer struct {
	Text         string
	Refusal      string
	Reasoning    string
	Signature    string
	ToolCalls    []chatToolCall
	FinishReason string
	InputTokens  int64
	OutputTokens int64
	CachedTokens int64
	ReasonTokens int64
	Model        string
}

func contentText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) == nil {
		var texts []string
		for _, p := range parts {
			if p.Text != "" {
				texts = append(texts, p.Text)
			}
		}
		return strings.Join(texts, "")
	}
	return ""
}

// argsText normalizes a tool-call arguments value (string per the
// OpenAI spec, object from some providers) to JSON text.
func argsText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return "{}"
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if strings.TrimSpace(s) == "" {
			return "{}"
		}
		return s
	}
	return string(raw)
}

type rawToolCall struct {
	ID       string `json:"id"`
	Index    *int   `json:"index"`
	Function struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	} `json:"function"`
}

func parseChatAnswer(body []byte) (*chatAnswer, error) {
	var parsed struct {
		Model   string `json:"model"`
		Choices []struct {
			Message struct {
				Content          json.RawMessage `json:"content"`
				Refusal          string          `json:"refusal"`
				ReasoningContent string          `json:"reasoning_content"`
				Reasoning        string          `json:"reasoning"`
				Signature        string          `json:"signature"`
				ReasoningSig     string          `json:"reasoning_signature"`
				ToolCalls        []rawToolCall   `json:"tool_calls"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int64 `json:"prompt_tokens"`
			CompletionTokens int64 `json:"completion_tokens"`
			PromptDetails    struct {
				CachedTokens int64 `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
			CompletionDetails struct {
				ReasoningTokens int64 `json:"reasoning_tokens"`
			} `json:"completion_tokens_details"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, err
	}
	ans := &chatAnswer{
		Model:        parsed.Model,
		InputTokens:  parsed.Usage.PromptTokens,
		OutputTokens: parsed.Usage.CompletionTokens,
		CachedTokens: parsed.Usage.PromptDetails.CachedTokens,
		ReasonTokens: parsed.Usage.CompletionDetails.ReasoningTokens,
	}
	if len(parsed.Choices) > 0 {
		c := parsed.Choices[0]
		ans.Text = contentText(c.Message.Content)
		ans.Refusal = c.Message.Refusal
		ans.Reasoning = c.Message.ReasoningContent
		if ans.Reasoning == "" {
			ans.Reasoning = c.Message.Reasoning
		}
		ans.Signature = c.Message.Signature
		if ans.Signature == "" {
			ans.Signature = c.Message.ReasoningSig
		}
		if ans.Reasoning == "" {
			if reasoning, rest := extractThink(ans.Text); reasoning != "" {
				ans.Reasoning, ans.Text = reasoning, rest
			}
		}
		ans.FinishReason = c.FinishReason
		for i, tc := range c.Message.ToolCalls {
			call := chatToolCall{ID: tc.ID, Name: tc.Function.Name, Args: argsText(tc.Function.Arguments), Index: i, HasIndex: true}
			if tc.Index != nil {
				call.Index = *tc.Index
			}
			if call.ID == "" {
				call.ID = newID("call_")
			}
			ans.ToolCalls = append(ans.ToolCalls, call)
		}
	}
	return ans, nil
}

// estimateTextTokens is the ~4 chars/token estimate used when a
// provider reports no usage.
func estimateTextTokens(texts ...string) int64 {
	var chars int64
	for _, t := range texts {
		chars += int64(len(t))
	}
	n := (chars + 3) / 4
	if n < 1 && chars > 0 {
		n = 1
	}
	return n
}

// chatChunk is one parsed SSE chunk of a streaming chat answer.
type chatChunk struct {
	Text         string
	Refusal      string
	Reasoning    string
	Signature    string
	CachedTokens int64
	ToolDeltas   []chatToolCall // Args carries the fragment
	FinishReason string
	InputTokens  int64
	OutputTokens int64
	HasUsage     bool
}

func parseChatChunk(payload string) (*chatChunk, bool) {
	if payload == "" || payload == "[DONE]" {
		return nil, payload == "[DONE]"
	}
	var parsed struct {
		Choices []struct {
			Delta struct {
				Content          json.RawMessage `json:"content"`
				Refusal          string          `json:"refusal"`
				ReasoningContent string          `json:"reasoning_content"`
				Reasoning        string          `json:"reasoning"`
				Signature        string          `json:"signature"`
				ReasoningSig     string          `json:"reasoning_signature"`
				ToolCalls        []rawToolCall   `json:"tool_calls"`
			} `json:"delta"`
			FinishReason *string `json:"finish_reason"`
		} `json:"choices"`
		Usage *struct {
			PromptTokens     int64 `json:"prompt_tokens"`
			CompletionTokens int64 `json:"completion_tokens"`
			PromptDetails    struct {
				CachedTokens int64 `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
		} `json:"usage"`
	}
	if json.Unmarshal([]byte(payload), &parsed) != nil {
		return nil, false
	}
	chunk := &chatChunk{}
	if parsed.Usage != nil {
		chunk.HasUsage = true
		chunk.InputTokens = parsed.Usage.PromptTokens
		chunk.OutputTokens = parsed.Usage.CompletionTokens
		chunk.CachedTokens = parsed.Usage.PromptDetails.CachedTokens
	}
	if len(parsed.Choices) > 0 {
		c := parsed.Choices[0]
		chunk.Text = contentText(c.Delta.Content)
		chunk.Refusal = c.Delta.Refusal
		chunk.Reasoning = c.Delta.ReasoningContent
		if chunk.Reasoning == "" {
			chunk.Reasoning = c.Delta.Reasoning
		}
		chunk.Signature = c.Delta.Signature
		if chunk.Signature == "" {
			chunk.Signature = c.Delta.ReasoningSig
		}
		if c.FinishReason != nil {
			chunk.FinishReason = *c.FinishReason
		}
		for i, tc := range c.Delta.ToolCalls {
			frag := chatToolCall{ID: tc.ID, Name: tc.Function.Name, Index: i, HasIndex: tc.Index != nil}
			if tc.Index != nil {
				frag.Index = *tc.Index
			}
			// In a delta, arguments is a fragment, not a whole
			// document: keep it verbatim (no "{}" default).
			var s string
			if json.Unmarshal(tc.Function.Arguments, &s) == nil {
				frag.Args = s
			} else if len(tc.Function.Arguments) > 0 {
				frag.Args = string(tc.Function.Arguments)
			}
			chunk.ToolDeltas = append(chunk.ToolDeltas, frag)
		}
	}
	return chunk, false
}

// sseTransform is the plumbing shared by the streaming surface
// translators: it reads upstream chat SSE lines, lets the surface
// turn each chunk into its own events, and serves the generated
// bytes as a stream. Usage harvested from the upstream is exposed
// so the handler can record the attempt with real tokens even
// though the translated stream no longer carries chat usage.
type sseTransform struct {
	src     io.ReadCloser
	reader  *bufio.Reader
	pending []byte
	done    bool
	readErr error

	// onChunk returns events for one upstream chunk; onDone is
	// called once at upstream EOF (or read error) for the closing
	// events. Both may be nil.
	onChunk func(chunk *chatChunk) []byte
	onDone  func(readErr error) []byte

	InputTokens  int64
	OutputTokens int64
	FinishReason string
	CachedTokens int64

	// Inline <think> splitting state (streaming): undecided
	// buffers the first text until the prefix is known.
	thinkDecided bool
	inThink      bool
	thinkBuf     string
	// Tool deltas without index get a stable synthetic index by
	// id/name, so parallel calls do not collide on index 0.
	toolIndexByKey map[string]int
	nextToolIndex  int
}

// splitThink routes inline <think>...</think> content to
// Reasoning and assigns stable indexes to index-less tool deltas.
func (t *sseTransform) splitThink(chunk *chatChunk) {
	for i := range chunk.ToolDeltas {
		frag := &chunk.ToolDeltas[i]
		if frag.HasIndex {
			if frag.Index >= t.nextToolIndex {
				t.nextToolIndex = frag.Index + 1
			}
			continue
		}
		key := frag.ID
		if key == "" {
			key = "name:" + frag.Name
		}
		if t.toolIndexByKey == nil {
			t.toolIndexByKey = map[string]int{}
		}
		idx, ok := t.toolIndexByKey[key]
		if !ok {
			idx = t.nextToolIndex
			t.nextToolIndex++
			t.toolIndexByKey[key] = idx
		}
		frag.Index = idx
		frag.HasIndex = true
	}
	if chunk.Text == "" || chunk.Reasoning != "" {
		return
	}
	text := t.thinkBuf + chunk.Text
	t.thinkBuf = ""
	if !t.thinkDecided {
		trimmed := strings.TrimLeft(text, " \t\r\n")
		if len(trimmed) < len("<think>") && strings.HasPrefix("<think>", trimmed) {
			t.thinkBuf = text
			chunk.Text = ""
			return
		}
		t.thinkDecided = true
		if strings.HasPrefix(trimmed, "<think>") {
			t.inThink = true
			text = trimmed[len("<think>"):]
		}
	}
	if t.inThink {
		if end := strings.Index(text, "</think>"); end >= 0 {
			chunk.Reasoning = text[:end]
			chunk.Text = strings.TrimLeft(text[end+len("</think>"):], " \t\r\n")
			t.inThink = false
		} else {
			// Hold a possible partial closing tag.
			hold := 0
			for n := 1; n < len("</think>") && n <= len(text); n++ {
				if strings.HasSuffix(text, "</think>"[:n]) {
					hold = n
				}
			}
			chunk.Reasoning = text[:len(text)-hold]
			t.thinkBuf = text[len(text)-hold:]
			chunk.Text = ""
		}
		return
	}
	chunk.Text = text
}

func newSSETransform(src io.ReadCloser, initial []byte, onChunk func(*chatChunk) []byte, onDone func(error) []byte) *sseTransform {
	return &sseTransform{
		src: src, reader: bufio.NewReader(src), pending: initial,
		onChunk: onChunk, onDone: onDone,
	}
}

func (t *sseTransform) Read(p []byte) (int, error) {
	for len(t.pending) == 0 {
		if t.done {
			if t.readErr != nil {
				return 0, t.readErr
			}
			return 0, io.EOF
		}
		line, err := t.reader.ReadString('\n')
		if trimmed := strings.TrimSpace(line); strings.HasPrefix(trimmed, "data:") {
			payload := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
			if msg, isErr := StreamErrorMessage(payload); isErr {
				// A provider error chunk mid-stream ({"error":...}
				// after some deltas) is a failed stream, not a
				// short successful one: surface it through
				// onDone so Responses emits response.failed and
				// Messages an error event, and Finish records
				// the attempt as error.
				err = errors.New(msg)
			} else if chunk, _ := parseChatChunk(payload); chunk != nil {
				t.splitThink(chunk)
				if chunk.HasUsage {
					t.InputTokens, t.OutputTokens = chunk.InputTokens, chunk.OutputTokens
					t.CachedTokens = chunk.CachedTokens
				}
				if chunk.FinishReason != "" {
					t.FinishReason = chunk.FinishReason
				}
				if t.onChunk != nil {
					t.pending = append(t.pending, t.onChunk(chunk)...)
				}
			}
		}
		if err != nil {
			t.done = true
			if err != io.EOF {
				t.readErr = err
			}
			if t.onDone != nil {
				t.pending = append(t.pending, t.onDone(t.readErr)...)
			}
		}
	}
	n := copy(p, t.pending)
	t.pending = t.pending[n:]
	return n, nil
}

func (t *sseTransform) Close() error { return t.src.Close() }

// wrapStreamResult replaces a chat streaming Result's stream with
// the translated one and makes Finish record the tokens harvested
// from the upstream chat stream (CopyStream over the translated
// bytes would find no chat usage block).
func wrapStreamResult(result Result, transform *sseTransform) Result {
	origFinish := result.Finish
	result.Stream = transform
	result.Finish = func(in, out int64, err error) {
		if origFinish == nil {
			return
		}
		if transform.InputTokens > 0 || transform.OutputTokens > 0 {
			in, out = transform.InputTokens, transform.OutputTokens
		}
		origFinish(in, out, err)
	}
	return result
}

func sseEvent(event string, payload any) []byte {
	body, _ := json.Marshal(payload)
	return []byte(fmt.Sprintf("event: %s\ndata: %s\n\n", event, body))
}

// StreamErrorMessage reports a mid-stream provider error chunk:
// {"error":{"message":...}} (or a bare string error) with no
// choices. Chat passthrough forwards it untouched; the translated
// surfaces and the playground must not read it as success.
func StreamErrorMessage(payload string) (string, bool) {
	if payload == "" || payload == "[DONE]" {
		return "", false
	}
	var parsed struct {
		Error   json.RawMessage   `json:"error"`
		Choices []json.RawMessage `json:"choices"`
	}
	if json.Unmarshal([]byte(payload), &parsed) != nil || len(parsed.Error) == 0 ||
		string(parsed.Error) == "null" || len(parsed.Choices) > 0 {
		return "", false
	}
	var obj struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(parsed.Error, &obj) == nil && obj.Message != "" {
		return obj.Message, true
	}
	var str string
	if json.Unmarshal(parsed.Error, &str) == nil && str != "" {
		return str, true
	}
	return "el proveedor devolvió un error a mitad del stream", true
}

// openAIErrorParts extracts message/code from an OpenAI error body
// produced by the chat engine.
func openAIErrorParts(body []byte) (message, code string) {
	message, code, _ = openAIErrorPartsClase(body)
	return message, code
}

// openAIErrorPartsClase también extrae error.clase (§55) para
// que Messages no pierda la clasificación del motor de chat.
func openAIErrorPartsClase(body []byte) (message, code, clase string) {
	var parsed struct {
		Error struct {
			Message string `json:"message"`
			Code    string `json:"code"`
			Clase   string `json:"clase"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &parsed) == nil && parsed.Error.Message != "" {
		return parsed.Error.Message, parsed.Error.Code, parsed.Error.Clase
	}
	return strings.TrimSpace(string(body)), "", ""
}
