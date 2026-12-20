package llmapi

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// CommandCode (PROYECTO.md §57): provider oficial con login de
// Studio y adaptador sobre el endpoint alpha no documentado
// POST /alpha/generate. La Provider API OpenAI-compatible
// (/provider/v1/chat/completions) devuelve 403 upgrade_required
// en el plan Go, así que el chat va por alpha con el envelope
// del CLI (config/memory/taste/skills/permissionMode/params) y
// la respuesta NDJSON se traduce a SSE/JSON OpenAI para que el
// routing, las superficies y el playground no noten la
// diferencia. La key user_... es permanente (sin refresh) y se
// guarda cifrada como una api_key normal. /provider/v1/models
// sí sirve para Revisar modelos y /alpha/whoami para salud y
// verificación del login.
//
// Riesgos asumidos y documentados en PROYECTO.md §57: alpha es
// un endpoint no documentado que puede cambiar sin aviso, y
// los modelos contributor/free pueden retener prompts para
// entrenamiento según las condiciones de CommandCode.

const (
	CommandCodePlatform     = "commandcode"
	DefaultCommandCodeBase  = "https://api.commandcode.ai"
	CommandCodeProviderBase = "https://api.commandcode.ai/provider/v1"
	CommandCodeStudioAuth   = "https://commandcode.ai/studio/auth/cli"
	CommandCodeVersion      = "1.98.1"
)

// commandCodeAPIBase resuelve la raíz alpha desde una base
// registrada o de test: la plataforma guarda /provider/v1
// (para /models) y alpha cuelga de la raíz.
func commandCodeAPIBase(base string) string {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	base = strings.TrimSuffix(base, "/provider/v1")
	return base
}

func (s *Service) commandCodeBase() string {
	if strings.TrimSpace(s.CommandCodeBaseURL) != "" {
		return commandCodeAPIBase(s.CommandCodeBaseURL)
	}
	// Override de entorno para verificación con mocks y
	// diagnóstico; en producción no se define.
	if env := strings.TrimSpace(os.Getenv("GOLLM_COMMANDCODE_API_BASE")); env != "" {
		return commandCodeAPIBase(env)
	}
	return DefaultCommandCodeBase
}

func commandCodeSessionID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "gollm-api"
	}
	return hex.EncodeToString(b)
}

func commandCodeHeaders(req *http.Request, plain string) {
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/x-ndjson")
	req.Header.Set("Authorization", "Bearer "+plain)
	req.Header.Set("User-Agent", "cli")
	req.Header.Set("x-cli-environment", "production")
	req.Header.Set("x-command-code-version", CommandCodeVersion)
	req.Header.Set("x-project-slug", "gollm-api")
	req.Header.Set("x-taste-learning", "false")
	req.Header.Set("x-session-id", commandCodeSessionID())
}

// --- Envelope alpha ---

type ccContent struct {
	Type       string    `json:"type"`
	Text       string    `json:"text,omitempty"`
	Image      string    `json:"image,omitempty"`
	ToolCallID string    `json:"toolCallId,omitempty"`
	ToolName   string    `json:"toolName,omitempty"`
	Input      any       `json:"input,omitempty"`
	Output     *ccOutput `json:"output,omitempty"`
}

type ccOutput struct {
	Type  string `json:"type"`
	Value string `json:"value"`
}

type ccMessage struct {
	Role    string      `json:"role"`
	Content []ccContent `json:"content"`
}

type ccTool struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	InputSchema any    `json:"input_schema"`
}

type ccInboundMessage struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	Name       string          `json:"name"`
	ToolCallID string          `json:"tool_call_id"`
	ToolCalls  []struct {
		ID       string `json:"id"`
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	} `json:"tool_calls"`
}

// ccTextOf extrae el texto plano de un content OpenAI (string
// o partes de texto).
func ccTextOf(raw json.RawMessage) string {
	if len(raw) == 0 {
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
	if json.Unmarshal(raw, &parts) != nil {
		return ""
	}
	var out []string
	for _, p := range parts {
		if p.Text != "" {
			out = append(out, p.Text)
		}
	}
	return strings.Join(out, "\n")
}

// ccUserParts convierte el content de un mensaje user a partes
// ModelMessage: texto e imagen (data URL o URL, forma AI SDK).
func ccUserParts(raw json.RawMessage) []ccContent {
	if len(raw) == 0 {
		return nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if s == "" {
			return nil
		}
		return []ccContent{{Type: "text", Text: s}}
	}
	var parts []struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		ImageURL *struct {
			URL string `json:"url"`
		} `json:"image_url"`
		Image string `json:"image"`
	}
	if json.Unmarshal(raw, &parts) != nil {
		return nil
	}
	var out []ccContent
	for _, p := range parts {
		switch p.Type {
		case "text", "input_text", "output_text":
			if p.Text != "" {
				out = append(out, ccContent{Type: "text", Text: p.Text})
			}
		case "image_url", "input_image":
			img := p.Image
			if p.ImageURL != nil && p.ImageURL.URL != "" {
				img = p.ImageURL.URL
			}
			if img != "" {
				out = append(out, ccContent{Type: "image", Image: img})
			}
		case "image":
			if p.Image != "" {
				out = append(out, ccContent{Type: "image", Image: p.Image})
			}
		}
	}
	return out
}

func ccParseToolInput(args string) any {
	if strings.TrimSpace(args) == "" {
		return map[string]any{}
	}
	var obj map[string]any
	if json.Unmarshal([]byte(args), &obj) != nil || obj == nil {
		return map[string]any{}
	}
	return obj
}

// commandCodeEnvelope traduce el cuerpo OpenAI ya resuelto
// (modelo y max_tokens de este intento) al envelope alpha.
func commandCodeEnvelope(body []byte, modelID string, now time.Time) ([]byte, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return nil, err
	}
	var inbound []ccInboundMessage
	_ = json.Unmarshal(fields["messages"], &inbound)
	var system []string
	var messages []ccMessage
	toolNameByID := map[string]string{}
	for _, msg := range inbound {
		switch msg.Role {
		case "system", "developer":
			if text := ccTextOf(msg.Content); text != "" {
				system = append(system, text)
			}
		case "user":
			if parts := ccUserParts(msg.Content); len(parts) > 0 {
				messages = append(messages, ccMessage{Role: "user", Content: parts})
			}
		case "assistant":
			var content []ccContent
			if text := ccTextOf(msg.Content); text != "" {
				content = append(content, ccContent{Type: "text", Text: text})
			}
			for _, call := range msg.ToolCalls {
				toolNameByID[call.ID] = call.Function.Name
				content = append(content, ccContent{
					Type: "tool-call", ToolCallID: call.ID,
					ToolName: call.Function.Name,
					Input:    ccParseToolInput(call.Function.Arguments),
				})
			}
			if len(content) > 0 {
				messages = append(messages, ccMessage{Role: "assistant", Content: content})
			}
		case "tool":
			name := msg.Name
			if name == "" {
				name = toolNameByID[msg.ToolCallID]
			}
			if name == "" {
				name = "unknown"
			}
			text := ccTextOf(msg.Content)
			outputType := "text"
			if strings.HasPrefix(text, "error: ") {
				outputType = "error-text"
			}
			block := ccContent{
				Type: "tool-result", ToolCallID: msg.ToolCallID, ToolName: name,
				Output: &ccOutput{Type: outputType, Value: text},
			}
			if n := len(messages); n > 0 && messages[n-1].Role == "tool" {
				messages[n-1].Content = append(messages[n-1].Content, block)
			} else {
				messages = append(messages, ccMessage{Role: "tool", Content: []ccContent{block}})
			}
		}
	}
	if messages == nil {
		messages = []ccMessage{}
	}
	tools := []ccTool{}
	var inboundTools []struct {
		Function struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			Parameters  json.RawMessage `json:"parameters"`
		} `json:"function"`
	}
	_ = json.Unmarshal(fields["tools"], &inboundTools)
	for _, t := range inboundTools {
		var schema any
		if len(t.Function.Parameters) > 0 {
			_ = json.Unmarshal(t.Function.Parameters, &schema)
		}
		if schema == nil {
			schema = map[string]any{"type": "object"}
		}
		tools = append(tools, ccTool{Name: t.Function.Name, Description: t.Function.Description, InputSchema: schema})
	}
	params := map[string]any{
		"model":    modelID,
		"messages": messages,
		"tools":    tools,
		"stream":   true,
	}
	if len(system) > 0 {
		params["system"] = strings.Join(system, "\n\n")
	}
	var maxTokens int64
	if v, ok := fields["max_tokens"]; ok {
		_ = json.Unmarshal(v, &maxTokens)
	}
	if maxTokens <= 0 {
		if v, ok := fields["max_completion_tokens"]; ok {
			_ = json.Unmarshal(v, &maxTokens)
		}
	}
	if maxTokens > 0 {
		params["maxTokens"] = maxTokens
	}
	if v, ok := fields["temperature"]; ok {
		var temp float64
		if json.Unmarshal(v, &temp) == nil {
			params["temperature"] = temp
		}
	}
	effort := ""
	if v, ok := fields["reasoning_effort"]; ok {
		_ = json.Unmarshal(v, &effort)
	}
	if effort == "" {
		var reasoning struct {
			Effort string `json:"effort"`
		}
		if v, ok := fields["reasoning"]; ok {
			_ = json.Unmarshal(v, &reasoning)
			effort = reasoning.Effort
		}
	}
	if effort != "" {
		params["reasoning_effort"] = effort
	}
	envelope := map[string]any{
		"config": map[string]any{
			"workingDir":    "gollm-api",
			"date":          now.UTC().Format(time.RFC3339),
			"environment":   "production",
			"structure":     []any{},
			"isGitRepo":     false,
			"currentBranch": "",
			"mainBranch":    "",
			"gitStatus":     "",
			"recentCommits": []any{},
		},
		"memory":         "",
		"taste":          nil,
		"skills":         nil,
		"permissionMode": "standard",
		"params":         params,
	}
	return json.Marshal(envelope)
}

// --- NDJSON alpha -> OpenAI ---

type ccCall struct {
	ID       string
	Name     string
	Args     strings.Builder
	Input    map[string]any
	HasInput bool
	Ended    bool
	Index    int
}

func (c *ccCall) arguments() string {
	if c.HasInput {
		raw, _ := json.Marshal(c.Input)
		return string(raw)
	}
	if args := c.Args.String(); strings.TrimSpace(args) != "" {
		return args
	}
	return "{}"
}

type ccEvent struct {
	Type         string          `json:"type"`
	Text         string          `json:"text"`
	Delta        string          `json:"delta"`
	ID           string          `json:"id"`
	ToolCallID   string          `json:"toolCallId"`
	ToolName     string          `json:"toolName"`
	Name         string          `json:"name"`
	Input        json.RawMessage `json:"input"`
	Args         json.RawMessage `json:"args"`
	FinishReason string          `json:"finishReason"`
	RawFinish    string          `json:"rawFinishReason"`
	Usage        json.RawMessage `json:"usage"`
	TotalUsage   json.RawMessage `json:"totalUsage"`
	Message      string          `json:"message"`
	Error        json.RawMessage `json:"error"`
}

func (e *ccEvent) callID() string {
	if e.ID != "" {
		return e.ID
	}
	return e.ToolCallID
}

func (e *ccEvent) callName() string {
	if e.ToolName != "" {
		return e.ToolName
	}
	return e.Name
}

func (e *ccEvent) inputObject() (map[string]any, bool) {
	for _, raw := range []json.RawMessage{e.Input, e.Args} {
		if len(raw) == 0 {
			continue
		}
		var obj map[string]any
		if json.Unmarshal(raw, &obj) == nil && obj != nil {
			return obj, true
		}
	}
	return nil, false
}

func (e *ccEvent) errorMessage() string {
	if strings.TrimSpace(e.Message) != "" {
		return e.Message
	}
	if len(e.Error) > 0 {
		var s string
		if json.Unmarshal(e.Error, &s) == nil && s != "" {
			return s
		}
		var obj struct {
			Message string `json:"message"`
			Code    string `json:"code"`
		}
		if json.Unmarshal(e.Error, &obj) == nil {
			if obj.Message != "" {
				if obj.Code != "" {
					return obj.Code + ": " + obj.Message
				}
				return obj.Message
			}
			if obj.Code != "" {
				return obj.Code
			}
		}
	}
	return "Command Code devolvió un error en el stream"
}

func ccUsageOf(raw json.RawMessage) (in, out int64) {
	if len(raw) == 0 {
		return 0, 0
	}
	var u map[string]any
	if json.Unmarshal(raw, &u) != nil {
		return 0, 0
	}
	get := func(keys ...string) int64 {
		for _, k := range keys {
			if v, ok := u[k].(float64); ok {
				return int64(v)
			}
		}
		return 0
	}
	return get("inputTokens", "input_tokens", "promptTokens", "prompt_tokens"),
		get("outputTokens", "output_tokens", "completionTokens", "completion_tokens")
}

func ccFinishReason(reason string, hasCalls bool) string {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case "tool-calls", "tool_calls", "tool_use", "tool-call":
		return "tool_calls"
	case "length", "max_tokens", "max-tokens":
		return "length"
	case "content-filter", "content_filter":
		return "content_filter"
	case "stop", "":
		if hasCalls {
			return "tool_calls"
		}
		return "stop"
	default:
		return "stop"
	}
}

// ccParser acumula un stream NDJSON completo (ruta no-stream).
type ccParser struct {
	Text         strings.Builder
	Reasoning    strings.Builder
	Calls        []*ccCall
	byID         map[string]*ccCall
	SawTerminal  bool
	FinishReason string
	In, Out      int64
	Err          string
}

func (p *ccParser) call(id, name string) *ccCall {
	if p.byID == nil {
		p.byID = map[string]*ccCall{}
	}
	if c, ok := p.byID[id]; ok {
		if c.Name == "" {
			c.Name = name
		}
		return c
	}
	c := &ccCall{ID: id, Name: name, Index: len(p.Calls)}
	p.byID[id] = c
	p.Calls = append(p.Calls, c)
	return c
}

func (p *ccParser) handle(ev ccEvent) {
	switch ev.Type {
	case "text-delta":
		text := ev.Text
		if text == "" {
			text = ev.Delta
		}
		p.Text.WriteString(text)
	case "reasoning-delta":
		text := ev.Text
		if text == "" {
			text = ev.Delta
		}
		p.Reasoning.WriteString(text)
	case "tool-input-start":
		if id := ev.callID(); id != "" {
			p.call(id, ev.callName())
		}
	case "tool-input-delta":
		if id := ev.callID(); id != "" {
			p.call(id, ev.callName()).Args.WriteString(ev.Delta)
		}
	case "tool-input-end", "tool-call":
		id := ev.callID()
		if id == "" {
			return
		}
		c := p.call(id, ev.callName())
		if c.Ended {
			if !c.HasInput {
				if input, ok := ev.inputObject(); ok {
					c.Input, c.HasInput = input, true
				}
			}
			return
		}
		if input, ok := ev.inputObject(); ok {
			c.Input, c.HasInput = input, true
		}
		c.Ended = true
	case "finish-step", "finish":
		p.SawTerminal = true
		usage := ev.Usage
		if len(usage) == 0 {
			usage = ev.TotalUsage
		}
		if in, out := ccUsageOf(usage); in > 0 || out > 0 {
			p.In, p.Out = in, out
		}
		reason := ev.FinishReason
		if reason == "" {
			reason = ev.RawFinish
		}
		p.FinishReason = ccFinishReason(reason, len(p.Calls) > 0)
	case "error":
		p.Err = ev.errorMessage()
	}
}

// commandCodeToOpenAI convierte el NDJSON completo a una
// respuesta chat.completion. Un evento error o un stream sin
// evento terminal es error (con su mensaje para clasificar).
func commandCodeToOpenAI(ndjson []byte, modelID string, now time.Time) ([]byte, string) {
	p := &ccParser{}
	for _, line := range strings.Split(string(ndjson), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var ev ccEvent
		if json.Unmarshal([]byte(line), &ev) != nil {
			return nil, "Command Code devolvió un evento NDJSON ilegible"
		}
		p.handle(ev)
	}
	if p.Err != "" {
		return nil, p.Err
	}
	if !p.SawTerminal {
		return nil, "Command Code cerró el stream antes de terminar la respuesta"
	}
	message := map[string]any{"role": "assistant", "content": p.Text.String()}
	if reasoning := p.Reasoning.String(); reasoning != "" {
		message["reasoning_content"] = reasoning
	}
	if len(p.Calls) > 0 {
		calls := make([]any, 0, len(p.Calls))
		for _, c := range p.Calls {
			calls = append(calls, map[string]any{
				"id": c.ID, "type": "function",
				"function": map[string]any{"name": c.Name, "arguments": c.arguments()},
			})
		}
		message["tool_calls"] = calls
		if p.Text.Len() == 0 {
			message["content"] = nil
		}
	}
	finish := p.FinishReason
	if finish == "" {
		finish = ccFinishReason("", len(p.Calls) > 0)
	}
	body, _ := json.Marshal(map[string]any{
		"id": "chatcmpl-commandcode", "object": "chat.completion",
		"created": now.Unix(), "model": modelID,
		"choices": []any{map[string]any{"index": 0, "message": message, "finish_reason": finish}},
		"usage": map[string]any{
			"prompt_tokens": p.In, "completion_tokens": p.Out,
			"total_tokens": p.In + p.Out,
		},
	})
	return body, ""
}

// ccStream traduce el NDJSON alpha a SSE OpenAI sobre la
// marcha: peekFirstToken y CopyStream ven chunks normales.
type ccStream struct {
	src     io.ReadCloser
	reader  *bufio.Reader
	buf     bytes.Buffer
	modelID string
	now     time.Time
	parser  ccParser
	sent    map[string]bool // tool call id -> argumentos ya enviados
	done    bool
	err     error
}

func newCCStream(src io.ReadCloser, modelID string, now time.Time) *ccStream {
	return &ccStream{src: src, reader: bufio.NewReader(src), modelID: modelID, now: now, sent: map[string]bool{}}
}

func (s *ccStream) chunk(delta map[string]any, finish any, usage bool) {
	choice := map[string]any{"index": 0, "delta": delta, "finish_reason": finish}
	payload := map[string]any{
		"id": "chatcmpl-commandcode", "object": "chat.completion.chunk",
		"created": s.now.Unix(), "model": s.modelID,
		"choices": []any{choice},
	}
	if usage {
		payload["usage"] = map[string]any{
			"prompt_tokens": s.parser.In, "completion_tokens": s.parser.Out,
			"total_tokens": s.parser.In + s.parser.Out,
		}
	}
	raw, _ := json.Marshal(payload)
	s.buf.WriteString("data: ")
	s.buf.Write(raw)
	s.buf.WriteString("\n\n")
}

func (s *ccStream) toolDelta(c *ccCall, argsDelta string, withHead bool) {
	fn := map[string]any{"arguments": argsDelta}
	call := map[string]any{"index": c.Index, "function": fn}
	if withHead {
		call["id"] = c.ID
		call["type"] = "function"
		fn["name"] = c.Name
	}
	s.chunk(map[string]any{"tool_calls": []any{call}}, nil, false)
	if argsDelta != "" {
		s.sent[c.ID] = true
	}
}

func (s *ccStream) finalChunk() {
	finish := s.parser.FinishReason
	if finish == "" {
		finish = ccFinishReason("", len(s.parser.Calls) > 0)
	}
	s.chunk(map[string]any{}, finish, true)
	s.buf.WriteString("data: [DONE]\n\n")
	s.done = true
}

func (s *ccStream) handleLine(line string) {
	line = strings.TrimSpace(line)
	if line == "" {
		return
	}
	var ev ccEvent
	if json.Unmarshal([]byte(line), &ev) != nil {
		s.err = fmt.Errorf("Command Code devolvió un evento NDJSON ilegible")
		return
	}
	s.parser.handle(ev)
	switch ev.Type {
	case "text-delta":
		text := ev.Text
		if text == "" {
			text = ev.Delta
		}
		if text != "" {
			s.chunk(map[string]any{"content": text}, nil, false)
		}
	case "reasoning-delta":
		text := ev.Text
		if text == "" {
			text = ev.Delta
		}
		if text != "" {
			s.chunk(map[string]any{"reasoning_content": text}, nil, false)
		}
	case "tool-input-start":
		if id := ev.callID(); id != "" {
			s.toolDelta(s.parser.call(id, ev.callName()), "", true)
		}
	case "tool-input-delta":
		if id := ev.callID(); id != "" && ev.Delta != "" {
			s.toolDelta(s.parser.call(id, ev.callName()), ev.Delta, false)
		}
	case "tool-input-end", "tool-call":
		id := ev.callID()
		if id == "" {
			return
		}
		c := s.parser.call(id, ev.callName())
		if !s.sent[id] {
			if input, ok := ev.inputObject(); ok {
				raw, _ := json.Marshal(input)
				s.toolDelta(c, string(raw), !s.sent[id] && c.Args.Len() == 0)
			} else if c.Args.Len() == 0 {
				s.toolDelta(c, "{}", true)
			}
		}
	case "finish":
		s.finalChunk()
	case "error":
		msg := ev.errorMessage()
		raw, _ := json.Marshal(map[string]any{"error": map[string]any{"message": msg, "type": "server_error", "code": "upstream_error"}})
		s.buf.WriteString("data: ")
		s.buf.Write(raw)
		s.buf.WriteString("\n\n")
		s.err = fmt.Errorf("%s", msg)
	}
}

func (s *ccStream) Read(p []byte) (int, error) {
	for s.buf.Len() == 0 {
		if s.done {
			return 0, io.EOF
		}
		if s.err != nil {
			return 0, s.err
		}
		line, err := s.reader.ReadString('\n')
		if line != "" {
			s.handleLine(line)
		}
		if err != nil {
			if s.err != nil {
				continue
			}
			if err == io.EOF {
				if s.parser.Err != "" {
					s.err = fmt.Errorf("%s", s.parser.Err)
					continue
				}
				if !s.parser.SawTerminal {
					s.err = fmt.Errorf("Command Code cerró el stream antes de terminar la respuesta")
					continue
				}
				s.finalChunk()
				continue
			}
			s.err = err
		}
	}
	return s.buf.Read(p)
}

func (s *ccStream) Close() error { return s.src.Close() }

// commandCodeErrorClase clasifica un error alpha sin status
// HTTP (evento error en stream o en la ruta no-stream): el
// plan (MODEL_NOT_IN_PLAN/upgrade_required) no es key mala ni
// descarta el modelo: failover a otro modelo/provider.
func commandCodeErrorClase(message string) clasificacionError {
	lower := strings.ToLower(message)
	switch {
	case contieneAlguna(lower, "model_not_in_plan", "upgrade_required",
		"doesn't include api access", "does not include api access",
		"plan does not", "not in your plan", "not included in your plan"):
		return clasificacion(ClaseModeloFueraDePlan)
	case contieneAlguna(lower, "insufficient_quota", "quota", "credit",
		"usage limit", "budget exceeded", "limit exhausted", "billing"):
		return clasificacion(ClaseCuota)
	case contieneAlguna(lower, "invalid api key", "invalid_api_key",
		"unauthorized", "authentication", "api key"):
		return clasificacion(ClaseKeyInvalida)
	case contieneAlguna(lower, "rate limit", "rate_limit", "too many requests", "overloaded"):
		return clasificacion(ClaseSaturado)
	case contieneAlguna(lower, "model_not_found", "no such model", "unknown model"):
		return clasificacion(ClaseModeloNoEncontrado)
	default:
		return clasificacion(ClaseProveedorError)
	}
}

// --- whoami, salud y cuota ---

// CommandCodeWhoami es GET /alpha/whoami, campos de contrato
// leídos con tolerancia (la forma exacta no está documentada).
type CommandCodeWhoami struct {
	UserID   string
	UserName string
	OrgID    string
	OrgLogin string
	PlanID   string
}

// CommandCodeWhoamiFor verifica una key user_... contra
// /alpha/whoami. Devuelve el error en español listo para el
// panel; la key nunca viaja en el mensaje.
func (s *Service) CommandCodeWhoamiFor(ctx context.Context, plain string) (*CommandCodeWhoami, string) {
	plain = strings.TrimSpace(plain)
	if plain == "" {
		return nil, "la clave está vacía"
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.commandCodeBase()+"/alpha/whoami", nil)
	if err != nil {
		return nil, err.Error()
	}
	req.Header.Set("Authorization", "Bearer "+plain)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "cli")
	resp, err := s.clientCtx(ctx).Do(req)
	if err != nil {
		return nil, "Command Code no responde: " + err.Error()
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, "Command Code rechazó la clave (HTTP " + strconv.Itoa(resp.StatusCode) + "): " + upstreamMessage(body, resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Sprintf("Command Code respondió HTTP %d al verificar la clave: %s", resp.StatusCode, upstreamMessage(body, resp.StatusCode))
	}
	var doc map[string]any
	if json.Unmarshal(body, &doc) != nil {
		return nil, "Command Code devolvió una respuesta ilegible al verificar la clave"
	}
	root := doc
	if data, ok := doc["data"].(map[string]any); ok {
		root = data
	}
	str := func(obj map[string]any, keys ...string) string {
		for _, k := range keys {
			if v, ok := obj[k].(string); ok && strings.TrimSpace(v) != "" {
				return v
			}
		}
		return ""
	}
	who := &CommandCodeWhoami{}
	if user, ok := root["user"].(map[string]any); ok {
		who.UserID = str(user, "id", "userId")
		who.UserName = str(user, "userName", "name", "login", "email")
	}
	if org, ok := root["org"].(map[string]any); ok {
		who.OrgID = str(org, "id", "orgId")
		who.OrgLogin = str(org, "login", "name")
	}
	who.UserID = firstNonEmpty(who.UserID, str(root, "userId", "id"))
	who.UserName = firstNonEmpty(who.UserName, str(root, "userName", "name"))
	who.OrgID = firstNonEmpty(who.OrgID, str(root, "orgId"))
	who.PlanID = str(root, "planId", "plan")
	return who, ""
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// commandCodePlanGrants: concesión mensual en USD por plan
// (tabla de presentación del CLI); un plan fuera de la tabla
// se muestra sin denominador.
var commandCodePlanGrants = map[string]struct {
	Name  string
	Grant float64
}{
	"individual-go":       {"Go", 10},
	"individual-provider": {"Provider", 15},
	"individual-pro":      {"Pro", 30},
	"individual-pro-v1":   {"Pro", 80},
	"individual-goat":     {"GOAT", 70},
	"individual-max":      {"Max", 150},
	"individual-ultra":    {"Ultra", 300},
	"teams-pro":           {"Teams Pro", 40},
}

// CommandCodeUsage es la cuota leída de alpha/billing para la
// card del Panel. Todo es best-effort: un error de lectura no
// bloquea el routing.
type CommandCodeUsage struct {
	Account            string
	PlanID             string
	PlanName           string
	PlanGrant          float64
	Status             string
	MonthlyRemaining   float64
	PurchasedRemaining float64
	FreeRemaining      float64
	WindowsLimited     bool
	FiveHourUsed       float64
	FiveHourCap        float64
	FiveHourReset      time.Time
	WeeklyUsed         float64
	WeeklyCap          float64
	WeeklyReset        time.Time
	PeriodStart        time.Time
	PeriodEnd          time.Time
	Spent              float64
	SpentKnown         bool
	Requests           int64
	PartialErr         string
}

func ccBillingTime(v any) time.Time {
	switch t := v.(type) {
	case string:
		if ts, err := time.Parse(time.RFC3339, t); err == nil {
			return ts
		}
	case float64:
		if t > 1e12 {
			return time.UnixMilli(int64(t)).UTC()
		}
		if t > 0 {
			return time.Unix(int64(t), 0).UTC()
		}
	}
	return time.Time{}
}

// CommandCodeUsageFor lee whoami?limits=1, credits,
// subscriptions y usage/summary con la key guardada (cache
// 60 s por URL vía fetchQuotaJSON). Perder credits pierde la
// respuesta; perder subscriptions o summary solo anota.
func (s *Service) CommandCodeUsageFor(ctx context.Context, key Key) (*CommandCodeUsage, string) {
	base := s.commandCodeBase()
	if key.BaseURL != nil && strings.TrimSpace(*key.BaseURL) != "" {
		base = commandCodeAPIBase(*key.BaseURL)
	}
	var who struct {
		Org struct {
			ID    string `json:"id"`
			Login string `json:"login"`
		} `json:"org"`
		User struct {
			UserName string `json:"userName"`
		} `json:"user"`
	}
	if errText := s.fetchQuotaJSON(ctx, CommandCodePlatform, base+"/alpha/whoami?limits=1", key, &who); errText != "" {
		return nil, errText
	}
	// Verificado en vivo 2026-12-20 (§58): la cuenta personal
	// trae org=null en whoami y credits/subscriptions/summary
	// responden sin orgId; exigirlo dejaba la card siempre en
	// «sin datos». El orgId solo se añade si whoami lo trae.
	orgQuery := ""
	if who.Org.ID != "" {
		orgQuery = "?orgId=" + url.QueryEscape(who.Org.ID)
	}
	var credits struct {
		Credits struct {
			PlanID           string  `json:"planId"`
			MonthlyCredits   float64 `json:"monthlyCredits"`
			PurchasedCredits float64 `json:"purchasedCredits"`
			FreeCredits      float64 `json:"freeCredits"`
		} `json:"credits"`
		WindowLimits struct {
			Limited  bool `json:"limited"`
			FiveHour struct {
				Used    float64 `json:"used"`
				Cap     float64 `json:"cap"`
				ResetAt any     `json:"resetAt"`
			} `json:"fiveHour"`
			Weekly struct {
				Used    float64 `json:"used"`
				Cap     float64 `json:"cap"`
				ResetAt any     `json:"resetAt"`
			} `json:"weekly"`
		} `json:"windowLimits"`
	}
	if errText := s.fetchQuotaJSON(ctx, CommandCodePlatform, base+"/alpha/billing/credits"+orgQuery, key, &credits); errText != "" {
		return nil, errText
	}
	usage := &CommandCodeUsage{
		Account:            firstNonEmpty(who.Org.Login, who.User.UserName),
		PlanID:             credits.Credits.PlanID,
		MonthlyRemaining:   credits.Credits.MonthlyCredits,
		PurchasedRemaining: credits.Credits.PurchasedCredits,
		FreeRemaining:      credits.Credits.FreeCredits,
		WindowsLimited:     credits.WindowLimits.Limited,
		FiveHourUsed:       credits.WindowLimits.FiveHour.Used,
		FiveHourCap:        credits.WindowLimits.FiveHour.Cap,
		FiveHourReset:      ccBillingTime(credits.WindowLimits.FiveHour.ResetAt),
		WeeklyUsed:         credits.WindowLimits.Weekly.Used,
		WeeklyCap:          credits.WindowLimits.Weekly.Cap,
		WeeklyReset:        ccBillingTime(credits.WindowLimits.Weekly.ResetAt),
	}
	var sub struct {
		Data *struct {
			PlanID             string `json:"planId"`
			Status             string `json:"status"`
			CurrentPeriodStart any    `json:"currentPeriodStart"`
			CurrentPeriodEnd   any    `json:"currentPeriodEnd"`
		} `json:"data"`
	}
	if errText := s.fetchQuotaJSON(ctx, CommandCodePlatform, base+"/alpha/billing/subscriptions"+orgQuery, key, &sub); errText != "" {
		usage.PartialErr = errText
	} else if sub.Data != nil {
		usage.Status = sub.Data.Status
		usage.PeriodStart = ccBillingTime(sub.Data.CurrentPeriodStart)
		usage.PeriodEnd = ccBillingTime(sub.Data.CurrentPeriodEnd)
		if sub.Data.PlanID != "" {
			usage.PlanID = sub.Data.PlanID
		}
	}
	if usage.PlanID != "" {
		normalized := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(usage.PlanID)), "_", "-")
		if plan, ok := commandCodePlanGrants[normalized]; ok {
			usage.PlanName, usage.PlanGrant = plan.Name, plan.Grant
		}
	}
	if !usage.PeriodStart.IsZero() {
		var summary struct {
			TotalCost  float64 `json:"totalCost"`
			TotalCount int64   `json:"totalCount"`
		}
		since := url.QueryEscape(usage.PeriodStart.Format(time.RFC3339))
		if errText := s.fetchQuotaJSON(ctx, CommandCodePlatform, base+"/alpha/usage/summary?since="+since+strings.Replace(orgQuery, "?", "&", 1), key, &summary); errText != "" {
			usage.PartialErr = firstNonEmpty(usage.PartialErr, errText)
		} else {
			usage.Spent, usage.SpentKnown, usage.Requests = summary.TotalCost, true, summary.TotalCount
		}
	}
	return usage, ""
}

// commandCodeErrorText extrae código y mensaje de un error
// alpha ({"error":{"code","message"}}, {"error":"..."},
// {"code","message"}, {"detail"}): el código importa porque
// MODEL_NOT_IN_PLAN/upgrade_required clasifica distinto que
// un 403 genérico.
func commandCodeErrorText(body []byte, status int) string {
	var doc map[string]any
	if json.Unmarshal(body, &doc) == nil {
		code, message := "", ""
		if errObj, ok := doc["error"].(map[string]any); ok {
			if v, ok := errObj["code"].(string); ok {
				code = v
			}
			if v, ok := errObj["type"].(string); ok && code == "" {
				code = v
			}
			if v, ok := errObj["message"].(string); ok {
				message = v
			}
		}
		if v, ok := doc["error"].(string); ok && message == "" {
			message = v
		}
		if v, ok := doc["code"].(string); ok && code == "" {
			code = v
		}
		for _, key := range []string{"message", "detail"} {
			if v, ok := doc[key].(string); ok && message == "" {
				message = v
			}
		}
		switch {
		case code != "" && message != "":
			return code + ": " + message
		case message != "":
			return message
		case code != "":
			return code
		}
	}
	return upstreamMessage(body, status)
}
