package llmapi

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// Minimal MCP server (PROYECTO.md §39): streamable-HTTP style
// JSON-RPC with the text tools agents use — ask, list models,
// health, usage, routing. Gated by settings.enable_mcp.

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

// MCP handles one JSON-RPC request body.
func (s *Service) MCP(ctx context.Context, raw []byte) Result {
	var req mcpRequest
	if json.Unmarshal(raw, &req) != nil {
		return Result{Status: 400, Body: mcpError(nil, -32700, "parse error")}
	}
	switch req.Method {
	case "initialize":
		return Result{Status: 200, Body: mcpResult(req.ID, map[string]any{
			"protocolVersion": "2025-03-26",
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "gollm-api", "version": "1.0.0"},
		})}
	case "notifications/initialized", "ping":
		if len(req.ID) == 0 {
			return Result{Status: 202, Body: []byte{}}
		}
		return Result{Status: 200, Body: mcpResult(req.ID, map[string]any{})}
	case "tools/list":
		tools := []map[string]any{}
		for _, tool := range []struct{ name, description string }{
			{"ask_freellmapi", "Ask the gateway (auto routing) a question and get the answer text"},
			{"list_models", "List catalog models with platform and context window"},
			{"healthcheck", "Gateway readiness and provider key status"},
			{"usage", "Month-to-date usage by platform and key"},
			{"routing_info", "Auto chain order, favorites and routing strategy"},
			{"web_search", "Search the web through configured search providers"},
		} {
			tools = append(tools, map[string]any{
				"name": tool.name, "description": tool.description,
				"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
			})
		}
		return Result{Status: 200, Body: mcpResult(req.ID, map[string]any{"tools": tools})}
	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if json.Unmarshal(req.Params, &params) != nil {
			return Result{Status: 200, Body: mcpError(req.ID, -32602, "invalid params")}
		}
		text, err := s.mcpCall(ctx, params.Name, params.Arguments)
		if err != nil {
			return Result{Status: 200, Body: mcpResult(req.ID, map[string]any{
				"content": []map[string]any{{"type": "text", "text": err.Error()}},
				"isError": true,
			})}
		}
		return Result{Status: 200, Body: mcpResult(req.ID, mcpText(text))}
	default:
		return Result{Status: 200, Body: mcpError(req.ID, -32601, "method not found: "+req.Method)}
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
