package llmapi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

// Context handoff + reasoning replay, ported from the
// original (services/context-handoff.ts and the reasoning
// memory in routes/proxy.ts, pinned c40b958).
//
// Handoff is opt-in (off by default): settings
// gollm_context_handoff or env FREELLMAPI_CONTEXT_HANDOFF =
// "on_model_switch". It applies only to auto-routed chat
// requests (a pinned model is a deliberate client choice).
// Per session it remembers the last model that served and
// the last 12 user/assistant messages (500 chars each) for
// 3 hours; when the routed model changes, one system message
// tells the new model it is taking over, with that summary.
// The full history still rides the request: the handoff is
// orientation, not a replacement context.
//
// Reasoning replay is always on, like the original: the last
// assistant turn's reasoning_content is remembered per
// session (30 min, with the model that produced it) and
// restored on the outbound copy only when the same
// platform+model serves again and the client stripped the
// field. OpenCode Zen (platform "opencode") also gets ""
// on older assistant turns, which DeepSeek thinking mode
// requires. A provider that rejects the field as unsupported
// retries once without it (retryTransform).

const (
	handoffMaxRecent  = 12
	handoffMaxChars   = 6000
	handoffMaxPerMsg  = 500
	handoffTTL        = 3 * time.Hour
	handoffMaxStore   = 500
	reasoningTTL      = 30 * time.Minute
	handoffSettingKey = "gollm_context_handoff"
	handoffPrefix     = "FreeLLMAPI context handoff:"
)

// handoffMaxTokens pads routing estimates when a handoff
// could fire (the original's HANDOFF_MAX_TOKENS).
const handoffMaxTokens = (handoffMaxChars + 400 + 3) / 4

func (s *Service) handoffEnabled(ctx context.Context) bool {
	if v := strings.ToLower(s.setting(ctx, handoffSettingKey)); v != "" {
		return v == "on_model_switch" || v == "on" || v == "1" || v == "true"
	}
	return strings.ToLower(strings.TrimSpace(
		os.Getenv("FREELLMAPI_CONTEXT_HANDOFF"))) == "on_model_switch"
}

type handoffSession struct {
	lastModelKey   string
	recentMessages []handoffMessage
	updatedAt      time.Time
}

type handoffMessage struct {
	role, content string
}

var handoffStore = struct {
	sync.Mutex
	byKey map[string]*handoffSession
}{byKey: map[string]*handoffSession{}}

func resetHandoffStore() {
	handoffStore.Lock()
	defer handoffStore.Unlock()
	handoffStore.byKey = map[string]*handoffSession{}
}

func pruneHandoffLocked(now time.Time) {
	for key, session := range handoffStore.byKey {
		if now.Sub(session.updatedAt) > handoffTTL {
			delete(handoffStore.byKey, key)
		}
	}
	if len(handoffStore.byKey) > handoffMaxStore {
		type entry struct {
			key       string
			updatedAt time.Time
		}
		var entries []entry
		for key, session := range handoffStore.byKey {
			entries = append(entries, entry{key, session.updatedAt})
		}
		sort.Slice(entries, func(i, j int) bool {
			return entries[i].updatedAt.Before(entries[j].updatedAt)
		})
		for _, e := range entries[:len(entries)-handoffMaxStore] {
			delete(handoffStore.byKey, e.key)
		}
	}
}

func trimHandoffContent(text string) string {
	runes := []rune(text)
	if len(runes) > handoffMaxPerMsg {
		return string(runes[:handoffMaxPerMsg]) + "…"
	}
	return text
}

// recordHandoffIncoming stores the trimmed recent turns. A
// payload with no assistant turn is a fresh conversation and
// clears the remembered model, so a reused session id does
// not fire a spurious handoff.
func recordHandoffIncoming(sessionKey string, messages []map[string]any, now time.Time) {
	if sessionKey == "" {
		return
	}
	var trimmed []handoffMessage
	hasAssistant := false
	for _, m := range messages {
		role := compRole(m)
		if role == "assistant" {
			hasAssistant = true
		}
		if role != "user" && role != "assistant" {
			continue
		}
		trimmed = append(trimmed, handoffMessage{role, trimHandoffContent(messageAnyText(m["content"]))})
	}
	if len(trimmed) > handoffMaxRecent {
		trimmed = trimmed[len(trimmed)-handoffMaxRecent:]
	}
	handoffStore.Lock()
	defer handoffStore.Unlock()
	pruneHandoffLocked(now)
	if existing, ok := handoffStore.byKey[sessionKey]; ok {
		if !hasAssistant {
			existing.lastModelKey = ""
		}
		existing.recentMessages = trimmed
		existing.updatedAt = now
	} else {
		handoffStore.byKey[sessionKey] = &handoffSession{
			recentMessages: trimmed, updatedAt: now}
	}
	pruneHandoffLocked(now)
}

func messageAnyText(content any) string {
	switch c := content.(type) {
	case string:
		return c
	case []any:
		var sb strings.Builder
		for _, raw := range c {
			switch block := raw.(type) {
			case string:
				sb.WriteString(block)
			case map[string]any:
				if text, ok := block["text"].(string); ok {
					sb.WriteString(text)
				}
			}
		}
		return sb.String()
	}
	return ""
}

func handoffHasPriorModel(sessionKey string, now time.Time) bool {
	if sessionKey == "" {
		return false
	}
	handoffStore.Lock()
	defer handoffStore.Unlock()
	session, ok := handoffStore.byKey[sessionKey]
	return ok && session.lastModelKey != "" && now.Sub(session.updatedAt) <= handoffTTL
}

func buildHandoffSummary(messages []handoffMessage) string {
	lines := make([]string, 0, len(messages))
	for _, m := range messages {
		who := "Assistant"
		if m.role == "user" {
			who = "User"
		}
		lines = append(lines, who+": "+m.content)
	}
	joined := strings.Join(lines, "\n")
	if runes := []rune(joined); len(runes) > handoffMaxChars {
		return string(runes[:handoffMaxChars]) + "\n…[truncated]"
	}
	return joined
}

// maybeInjectHandoff returns messages with the handoff system
// message inserted after any leading system messages, when
// the selected model differs from the session's last model.
// Injected at most once: an existing handoff message (the
// client replaying it) suppresses a second one.
func maybeInjectHandoff(sessionKey string, messages []map[string]any, selectedModelKey string, now time.Time) ([]map[string]any, bool) {
	if sessionKey == "" {
		return messages, false
	}
	handoffStore.Lock()
	session, ok := handoffStore.byKey[sessionKey]
	var lastModel string
	var recent []handoffMessage
	if ok && now.Sub(session.updatedAt) <= handoffTTL {
		lastModel = session.lastModelKey
		recent = append(recent, session.recentMessages...)
	}
	handoffStore.Unlock()
	if lastModel == "" || lastModel == selectedModelKey {
		return messages, false
	}
	for _, m := range messages {
		if compRole(m) == "system" &&
			strings.HasPrefix(messageAnyText(m["content"]), handoffPrefix) {
			return messages, false
		}
	}
	content := strings.Join([]string{
		handoffPrefix,
		"You are taking over an ongoing conversation from another model (" +
			lastModel + " → " + selectedModelKey + ").",
		"Continue the user's task using the conversation context already provided in this request.",
		"Do not restart the task, re-ask already answered setup questions, or discard prior tool results.",
		"Respect the user's latest message as the highest-priority instruction.",
		"",
		"Recent session summary:",
		buildHandoffSummary(recent),
	}, "\n")
	insertAt := len(messages)
	for i, m := range messages {
		if compRole(m) != "system" {
			insertAt = i
			break
		}
	}
	out := make([]map[string]any, 0, len(messages)+1)
	out = append(out, messages[:insertAt]...)
	out = append(out, map[string]any{"role": "system", "content": content})
	out = append(out, messages[insertAt:]...)
	return out, true
}

func recordHandoffModel(sessionKey, modelKey string, now time.Time) {
	if sessionKey == "" {
		return
	}
	handoffStore.Lock()
	defer handoffStore.Unlock()
	pruneHandoffLocked(now)
	if session, ok := handoffStore.byKey[sessionKey]; ok {
		session.lastModelKey = modelKey
		session.updatedAt = now
	} else {
		handoffStore.byKey[sessionKey] = &handoffSession{
			lastModelKey: modelKey, updatedAt: now}
	}
	pruneHandoffLocked(now)
}

// --- reasoning replay ---

type reasoningEntry struct {
	reasoning string
	modelKey  string
	lastUsed  time.Time
}

var reasoningMemory = struct {
	sync.Mutex
	byKey map[string]reasoningEntry
}{byKey: map[string]reasoningEntry{}}

func resetReasoningMemory() {
	reasoningMemory.Lock()
	defer reasoningMemory.Unlock()
	reasoningMemory.byKey = map[string]reasoningEntry{}
}

func rememberReasoning(sessionKey, modelKey, reasoning string, now time.Time) {
	if sessionKey == "" || reasoning == "" {
		return
	}
	reasoningMemory.Lock()
	defer reasoningMemory.Unlock()
	reasoningMemory.byKey[sessionKey] = reasoningEntry{reasoning, modelKey, now}
	if len(reasoningMemory.byKey) > 500 {
		for key, entry := range reasoningMemory.byKey {
			if now.Sub(entry.lastUsed) > reasoningTTL {
				delete(reasoningMemory.byKey, key)
			}
		}
		if len(reasoningMemory.byKey) > 1000 {
			type entry struct {
				key      string
				lastUsed time.Time
			}
			var entries []entry
			for key, e := range reasoningMemory.byKey {
				entries = append(entries, entry{key, e.lastUsed})
			}
			sort.Slice(entries, func(i, j int) bool {
				return entries[i].lastUsed.Before(entries[j].lastUsed)
			})
			for _, e := range entries[:len(entries)-1000] {
				delete(reasoningMemory.byKey, e.key)
			}
		}
	}
}

func rememberedReasoning(sessionKey, modelKey string, now time.Time) string {
	if sessionKey == "" {
		return ""
	}
	reasoningMemory.Lock()
	defer reasoningMemory.Unlock()
	entry, ok := reasoningMemory.byKey[sessionKey]
	if !ok {
		return ""
	}
	if now.Sub(entry.lastUsed) > reasoningTTL {
		delete(reasoningMemory.byKey, sessionKey)
		return ""
	}
	if entry.modelKey != modelKey {
		return ""
	}
	return entry.reasoning
}

// restoreSessionReasoning puts the remembered trace back on
// the newest assistant turn that lost it. Only the outbound
// copy changes. Platforms that require the field on every
// assistant turn (opencode) get "" on older turns.
func restoreSessionReasoning(messages []map[string]any, reasoning, platform string) []map[string]any {
	fillOlder := platform == "opencode"
	var restored []map[string]any
	restoredLatest := false
	for i := len(messages) - 1; i >= 0; i-- {
		m := messages[i]
		if compRole(m) != "assistant" {
			continue
		}
		if existing, ok := m["reasoning_content"].(string); ok && existing != "" {
			continue
		}
		if restored == nil {
			restored = compClone(messages)
		}
		if restoredLatest {
			restored[i]["reasoning_content"] = ""
		} else {
			restored[i]["reasoning_content"] = reasoning
		}
		if !restoredLatest && !fillOlder {
			break
		}
		restoredLatest = true
	}
	if restored == nil {
		return messages
	}
	return restored
}

// applyHandoffAndReplay builds the outbound body for one
// attempt: handoff injection (auto chat only, when enabled)
// plus reasoning restoration for this exact model. Returns
// the body unchanged when neither fires.
func applyHandoffAndReplay(raw []byte, model Model, handoffKey, reasoningKey string, handoffOn bool, now time.Time) []byte {
	modelKey := model.Platform + ":" + model.ModelID
	reasoning := rememberedReasoning(reasoningKey, modelKey, now)
	if !handoffOn && reasoning == "" {
		return raw
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return raw
	}
	var messages []map[string]any
	dec := json.NewDecoder(bytes.NewReader(fields["messages"]))
	dec.UseNumber()
	if dec.Decode(&messages) != nil {
		return raw
	}
	changed := false
	if handoffOn {
		var injected bool
		messages, injected = maybeInjectHandoff(handoffKey, messages, modelKey, now)
		changed = changed || injected
	}
	if reasoning != "" {
		before := messages
		messages = restoreSessionReasoning(messages, reasoning, model.Platform)
		changed = changed || reasoningRestored(before, messages)
	}
	if !changed {
		return raw
	}
	encoded, err := json.Marshal(messages)
	if err != nil {
		return raw
	}
	fields["messages"] = encoded
	out, err := json.Marshal(fields)
	if err != nil {
		return raw
	}
	return out
}

func reasoningRestored(before, after []map[string]any) bool {
	if len(before) != len(after) {
		return true
	}
	for i := range before {
		b, _ := before[i]["reasoning_content"].(string)
		a, _ := after[i]["reasoning_content"].(string)
		if a != b {
			return true
		}
		if _, hasB := before[i]["reasoning_content"]; !hasB {
			if _, hasA := after[i]["reasoning_content"]; hasA {
				return true
			}
		}
	}
	return false
}

// reasoningFromBody extracts reasoning_content (or reasoning)
// from a non-streaming chat answer.
func reasoningFromBody(body []byte) string {
	var parsed struct {
		Choices []struct {
			Message struct {
				ReasoningContent string `json:"reasoning_content"`
				Reasoning        string `json:"reasoning"`
			} `json:"message"`
		} `json:"choices"`
	}
	if json.Unmarshal(body, &parsed) != nil || len(parsed.Choices) == 0 {
		return ""
	}
	if parsed.Choices[0].Message.ReasoningContent != "" {
		return parsed.Choices[0].Message.ReasoningContent
	}
	return parsed.Choices[0].Message.Reasoning
}

// reasoningCaptureReader tees a chat SSE stream, accumulating
// reasoning deltas so the trace can be remembered on success
// without changing the bytes the client sees.
type reasoningCaptureReader struct {
	src       io.ReadCloser
	reader    *bufio.Reader
	pending   []byte
	done      bool
	readErr   error
	reasoning strings.Builder
}

func newReasoningCaptureReader(src io.ReadCloser) *reasoningCaptureReader {
	return &reasoningCaptureReader{src: src, reader: bufio.NewReader(src)}
}

func (r *reasoningCaptureReader) Read(p []byte) (int, error) {
	for len(r.pending) == 0 {
		if r.done {
			if r.readErr != nil {
				return 0, r.readErr
			}
			return 0, io.EOF
		}
		line, err := r.reader.ReadString('\n')
		if line != "" {
			r.pending = append(r.pending, line...)
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "data:") {
				payload := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
				if chunk, _ := parseChatChunk(payload); chunk != nil {
					r.reasoning.WriteString(chunk.Reasoning)
				}
			}
		}
		if err != nil {
			r.done = true
			if err != io.EOF {
				r.readErr = err
			}
		}
	}
	n := copy(p, r.pending)
	r.pending = r.pending[n:]
	return n, nil
}

func (r *reasoningCaptureReader) Close() error { return r.src.Close() }
