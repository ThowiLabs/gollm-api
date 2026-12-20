package llmapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"app/internal/version"
)

// Servidor MCP streamable HTTP (§66): JSON-RPC 2.0 sobre POST
// /mcp con sesión Mcp-Session-Id, negociación de versión de
// protocolo, batch, notificaciones 202, GET SSE de cortesía y
// DELETE para cerrar sesión. Herramientas de texto del gateway.
// Gate: settings.enable_mcp y auth unificada en el handler.

var mcpProtocolVersions = []string{"2025-06-18", "2025-03-26", "2024-11-05"}

var mcpSessions = struct {
	sync.Mutex
	byID map[string]time.Time
}{byID: map[string]time.Time{}}

const mcpSessionTTL = 30 * time.Minute

func mcpNewSession() string {
	var buf [16]byte
	_, _ = rand.Read(buf[:])
	id := hex.EncodeToString(buf[:])
	mcpSessions.Lock()
	defer mcpSessions.Unlock()
	now := time.Now()
	for key, seen := range mcpSessions.byID {
		if now.Sub(seen) > mcpSessionTTL {
			delete(mcpSessions.byID, key)
		}
	}
	mcpSessions.byID[id] = now
	return id
}

func mcpSessionValid(id string) bool {
	if id == "" {
		return false
	}
	mcpSessions.Lock()
	defer mcpSessions.Unlock()
	seen, ok := mcpSessions.byID[id]
	if !ok {
		return false
	}
	if time.Since(seen) > mcpSessionTTL {
		delete(mcpSessions.byID, id)
		return false
	}
	mcpSessions.byID[id] = time.Now()
	return true
}

func mcpSessionClose(id string) {
	mcpSessions.Lock()
	defer mcpSessions.Unlock()
	delete(mcpSessions.byID, id)
}

func (s *Service) MCPEnabled(ctx context.Context) bool {
	value := strings.ToLower(s.setting(ctx, "enable_mcp"))
	return value != "0" && value != "false" && value != "off"
}

type mcpRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

func (r mcpRequest) isNotification() bool {
	return len(r.ID) == 0 || string(r.ID) == "null"
}

func mcpResult(id json.RawMessage, result any) []byte {
	body, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": json.RawMessage(orJSON(id, "null")), "result": result,
	})
	return body
}

func mcpError(id json.RawMessage, code int, message string) []byte {
	body, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": json.RawMessage(orJSON(id, "null")),
		"error": map[string]any{"code": code, "message": message},
	})
	return body
}

func mcpText(text string) map[string]any {
	return map[string]any{
		"content": []map[string]any{{"type": "text", "text": text}},
		"isError": false,
	}
}

func mcpNegotiateVersion(params json.RawMessage) string {
	var p struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(params, &p)
	for _, supported := range mcpProtocolVersions {
		if p.ProtocolVersion == supported {
			return supported
		}
	}
	return mcpProtocolVersions[0]
}

func mcpTools() []map[string]any {
	strProp := func(desc string) map[string]any {
		return map[string]any{"type": "string", "description": desc}
	}
	empty := map[string]any{"type": "object", "properties": map[string]any{}}
	return []map[string]any{
		{"name": "ask_freellmapi", "description": "Pregunta al gateway (enrutado auto) y devuelve el texto de la respuesta",
			"inputSchema": map[string]any{"type": "object",
				"properties": map[string]any{"prompt": strProp("Pregunta o instrucción"), "model": strProp("Modelo o perfil; vacío = auto")},
				"required":   []string{"prompt"}}},
		{"name": "list_models", "description": "Lista modelos del catálogo con plataforma y ventana de contexto", "inputSchema": empty},
		{"name": "healthcheck", "description": "Readiness del gateway y estado de keys por proveedor", "inputSchema": empty},
		{"name": "usage", "description": "Uso del mes por plataforma y key", "inputSchema": empty},
		{"name": "routing_info", "description": "Orden de la cadena auto, favoritos y estrategia de enrutado", "inputSchema": empty},
		{"name": "web_search", "description": "Busca en la web con los proveedores de búsqueda configurados",
			"inputSchema": map[string]any{"type": "object",
				"properties": map[string]any{"query": strProp("Consulta de búsqueda")},
				"required":   []string{"query"}}},
	}
}

// MCP handles one JSON-RPC request body (single or batch).
func (s *Service) MCP(ctx context.Context, raw []byte) Result {
	trimmed := strings.TrimSpace(string(raw))
	if strings.HasPrefix(trimmed, "[") {
		var batch []mcpRequest
		if json.Unmarshal(raw, &batch) != nil || len(batch) == 0 {
			return Result{Status: 400, Body: mcpError(nil, -32600, "invalid request: batch vacío o inválido")}
		}
		var responses []json.RawMessage
		for _, req := range batch {
			if res := s.mcpOne(ctx, req); res != nil {
				responses = append(responses, res)
			}
		}
		if len(responses) == 0 {
			return Result{Status: 202, Body: []byte{}}
		}
		body, _ := json.Marshal(responses)
		return Result{Status: 200, Body: body}
	}
	var req mcpRequest
	if json.Unmarshal(raw, &req) != nil {
		return Result{Status: 400, Body: mcpError(nil, -32700, "parse error")}
	}
	res := s.mcpOne(ctx, req)
	if res == nil {
		return Result{Status: 202, Body: []byte{}}
	}
	return Result{Status: 200, Body: res}
}

// mcpOne devuelve la respuesta JSON-RPC o nil para notificaciones.
func (s *Service) mcpOne(ctx context.Context, req mcpRequest) []byte {
	if req.JSONRPC != "" && req.JSONRPC != "2.0" {
		return mcpError(req.ID, -32600, "invalid request: jsonrpc debe ser 2.0")
	}
	if req.Method == "" {
		return mcpError(req.ID, -32600, "invalid request: falta method")
	}
	switch req.Method {
	case "initialize":
		return mcpResult(req.ID, map[string]any{
			"protocolVersion": mcpNegotiateVersion(req.Params),
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": "gollm-api", "version": version.Version},
		})
	case "notifications/initialized", "notifications/cancelled":
		return nil
	case "ping":
		if req.isNotification() {
			return nil
		}
		return mcpResult(req.ID, map[string]any{})
	case "tools/list":
		return mcpResult(req.ID, map[string]any{"tools": mcpTools()})
	case "resources/list":
		return mcpResult(req.ID, map[string]any{"resources": []any{}})
	case "prompts/list":
		return mcpResult(req.ID, map[string]any{"prompts": []any{}})
	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if json.Unmarshal(req.Params, &params) != nil || params.Name == "" {
			return mcpError(req.ID, -32602, "invalid params: falta name")
		}
		text, err := s.mcpCall(ctx, params.Name, params.Arguments)
		if err != nil {
			return mcpResult(req.ID, map[string]any{
				"content": []map[string]any{{"type": "text", "text": err.Error()}},
				"isError": true,
			})
		}
		return mcpResult(req.ID, mcpText(text))
	default:
		if req.isNotification() {
			return nil
		}
		return mcpError(req.ID, -32601, "method not found: "+req.Method)
	}
}

func (s *Service) mcpCall(ctx context.Context, name string, arguments json.RawMessage) (string, error) {
	switch name {
	case "ask_freellmapi":
		var args struct {
			Prompt string `json:"prompt"`
			Model  string `json:"model"`
		}
		if json.Unmarshal(arguments, &args) != nil || args.Prompt == "" {
			return "", fmt.Errorf("prompt is required")
		}
		model := args.Model
		if model == "" {
			model = "auto"
		}
		chatBody, _ := json.Marshal(map[string]any{
			"model": model, "stream": false,
			"messages": []map[string]any{{"role": "user", "content": args.Prompt}},
		})
		result := s.Chat(ctx, chatBody)
		if result.Status != 200 {
			return "", fmt.Errorf("%s", errorMessageOf(result.Body))
		}
		ans, err := parseChatAnswer(result.Body)
		if err != nil {
			return "", err
		}
		return ans.Text, nil
	case "list_models":
		models, err := s.Store.EnabledModels(ctx)
		if err != nil {
			return "", err
		}
		var lines []string
		seen := map[string]bool{}
		for _, m := range models {
			if seen[m.ModelID] {
				continue
			}
			seen[m.ModelID] = true
			lines = append(lines, fmt.Sprintf("%s (%s, contexto %d)", m.ModelID, m.Platform, m.ContextWindow))
		}
		return strings.Join(lines, "\n"), nil
	case "healthcheck":
		ready := s.Readyz(ctx)
		providers := s.Providers(ctx)
		return fmt.Sprintf("readyz %d %s\nproviders %s", ready.Status, ready.Body, providers.Body), nil
	case "usage":
		usage := s.Usage(ctx)
		return string(usage.Body), nil
	case "routing_info":
		auto, err := s.Store.AutoModels(ctx)
		if err != nil {
			return "", err
		}
		var lines []string
		for i, m := range auto {
			lines = append(lines, fmt.Sprintf("%d. %s/%s", i+1, m.Platform, m.ModelID))
		}
		strategy := s.setting(ctx, "routing_strategy")
		if strategy == "" {
			strategy = "priority"
		}
		return "estrategia: " + strategy + "\n" + strings.Join(lines, "\n"), nil
	case "web_search":
		var args struct {
			Query string `json:"query"`
		}
		if json.Unmarshal(arguments, &args) != nil || args.Query == "" {
			return "", fmt.Errorf("query is required")
		}
		searchBody, _ := json.Marshal(map[string]any{"query": args.Query})
		result := s.Search(ctx, searchBody)
		if result.Status != 200 {
			return "", fmt.Errorf("%s", errorMessageOf(result.Body))
		}
		return string(result.Body), nil
	}
	return "", fmt.Errorf("unknown tool: %s", name)
}
