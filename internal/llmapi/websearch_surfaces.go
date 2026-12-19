package llmapi

import (
	"context"
	"encoding/json"
	"io"
	"strings"
)

// Responses and Anthropic faces of agent web search (see
// websearch.go). Each loop re-runs its own surface non-streaming
// once per model turn — auth, routing, failover and the requests
// log are the surface's own — and assembles the client-visible
// artifacts the original emits: `web_search_call` output items on
// Responses, `server_tool_use` + `web_search_tool_result` blocks
// (and usage.server_tool_use.web_search_requests) on Anthropic.

// --- Responses ---

func searchCallItem(id, query string, outcome *webSearchOutcome) map[string]any {
	status := "in_progress"
	action := map[string]any{"type": "search", "query": query}
	if outcome != nil {
		if outcome.ok {
			status = "completed"
			sources := []any{}
			for _, hit := range outcome.results {
				sources = append(sources, map[string]any{"type": "url", "url": hit.URL})
			}
			action["sources"] = sources
		} else {
			status = "failed"
		}
	}
	return map[string]any{"type": "web_search_call", "id": id, "status": status, "action": action}
}

// Responses runs one Responses API request, serving a declared
// web_search tool from the search pool when capability exists.
func (s *Service) Responses(ctx context.Context, raw []byte) Result {
	if s.webSearchInner {
		return s.responsesOnce(ctx, raw)
	}
	var body map[string]any
	if json.Unmarshal(raw, &body) != nil {
		return s.responsesOnce(ctx, raw)
	}
	tools := asList(body["tools"])
	var declared map[string]any
	for _, t := range tools {
		if typ, _ := asMap(t)["type"].(string); responsesWebSearchType.MatchString(typ) {
			declared = asMap(t)
			break
		}
	}
	if declared == nil {
		return s.responsesOnce(ctx, raw)
	}
	if !s.searchCapability(ctx) {
		// Dropped exactly as before, like the original.
		kept := []any{}
		for _, t := range tools {
			if typ, _ := asMap(t)["type"].(string); !responsesWebSearchType.MatchString(typ) {
				kept = append(kept, t)
			}
		}
		if len(kept) == 0 {
			delete(body, "tools")
		} else {
			body["tools"] = kept
		}
		if choice := asMap(body["tool_choice"]); choice != nil {
			if typ, _ := choice["type"].(string); responsesWebSearchType.MatchString(typ) {
				body["tool_choice"] = "auto"
			}
		}
		encoded, _ := json.Marshal(body)
		return s.responsesOnce(ctx, encoded)
	}

	filters := asMap(declared["filters"])
	filter := domainFilter{
		allowed: stringList(filters["allowed_domains"]),
		blocked: stringList(filters["blocked_domains"]),
	}
	maxSearches := resolveMaxSearches(body["max_tool_calls"])
	replaced := false
	innerTools := []any{}
	for _, t := range tools {
		if typ, _ := asMap(t)["type"].(string); responsesWebSearchType.MatchString(typ) {
			if replaced {
				continue
			}
			replaced = true
			innerTools = append(innerTools, map[string]any{
				"type": "function", "name": webSearchToolName,
				"description": webSearchDescription, "parameters": webSearchParameters,
				"strict": false,
			})
			continue
		}
		innerTools = append(innerTools, t)
	}
	var input []any
	if text, ok := body["input"].(string); ok {
		input = []any{map[string]any{"type": "message", "role": "user", "content": text}}
	} else {
		input = append(input, asList(body["input"])...)
	}
	wantsStream, _ := body["stream"].(bool)
	responseID := newID("resp_")
	inner := s.innerService()
	assembled := []any{}
	searchesRun := 0
	var usageIn, usageOut int64
	maxTurns := maxSearches + 2
	for turn := 0; turn < maxTurns; turn++ {
		lastTurn := turn == maxTurns-1
		innerBody := map[string]any{}
		for k, v := range body {
			innerBody[k] = v
		}
		innerBody["stream"] = false
		innerBody["input"] = input
		innerBody["tools"] = innerTools
		if turn > 0 {
			if choice, ok := innerBody["tool_choice"].(string); ok && choice == "required" {
				innerBody["tool_choice"] = "auto"
			}
			if choice := asMap(innerBody["tool_choice"]); choice != nil {
				if typ, _ := choice["type"].(string); responsesWebSearchType.MatchString(typ) {
					innerBody["tool_choice"] = "auto"
				}
			}
		}
		encoded, _ := json.Marshal(innerBody)
		result := inner.responsesOnce(ctx, encoded)
		if result.Status != 200 || result.Stream != nil {
			return result
		}
		var reply map[string]any
		if json.Unmarshal(result.Body, &reply) != nil {
			return result
		}
		usage := asMap(reply["usage"])
		usageIn += int64Of(usage["input_tokens"])
		usageOut += int64Of(usage["output_tokens"])
		output := asList(reply["output"])
		var searchCalls, clientCalls []map[string]any
		for _, item := range output {
			it := asMap(item)
			if it["type"] == "function_call" && it["name"] == webSearchToolName {
				searchCalls = append(searchCalls, it)
			} else if it["type"] == "function_call" {
				clientCalls = append(clientCalls, it)
			}
		}
		if len(searchCalls) == 0 || len(clientCalls) > 0 || lastTurn {
			for _, item := range output {
				it := asMap(item)
				if it["type"] == "function_call" && it["name"] == webSearchToolName {
					continue
				}
				assembled = append(assembled, item)
			}
			final := map[string]any{}
			for k, v := range reply {
				final[k] = v
			}
			final["id"] = responseID
			if reply["status"] != "incomplete" {
				final["status"] = "completed"
			}
			final["output"] = assembled
			final["output_text"] = responsesOutputText(assembled)
			finalUsage := map[string]any{}
			for k, v := range usage {
				finalUsage[k] = v
			}
			finalUsage["input_tokens"] = usageIn
			finalUsage["output_tokens"] = usageOut
			finalUsage["total_tokens"] = usageIn + usageOut
			final["usage"] = finalUsage
			final["tools"] = tools
			result.InputTokens, result.OutputTokens = usageIn, usageOut
			if wantsStream {
				result.Stream = io.NopCloser(strings.NewReader(responsesSSE(final, assembled)))
				result.Body = nil
				result.Finish = nil
			} else {
				result.Body, _ = json.Marshal(final)
			}
			return result
		}
		followUp := []any{}
		for _, item := range output {
			it := asMap(item)
			if !(it["type"] == "function_call" && it["name"] == webSearchToolName) {
				assembled = append(assembled, item)
				if it["type"] == "message" {
					followUp = append(followUp, item)
				}
				continue
			}
			argsText, _ := it["arguments"].(string)
			var args map[string]any
			_ = json.Unmarshal([]byte(argsText), &args)
			query, _ := args["query"].(string)
			var outcome webSearchOutcome
			if searchesRun >= maxSearches {
				outcome = webSearchOutcome{query: strings.TrimSpace(query),
					errorCode: "max_uses_exceeded", message: "max searches exceeded"}
			} else {
				searchesRun++
				outcome = s.performWebSearch(ctx, args["query"], filter)
			}
			assembled = append(assembled, searchCallItem(newID("ws_"), strings.TrimSpace(query), &outcome))
			callID, _ := it["call_id"].(string)
			followUp = append(followUp,
				map[string]any{"type": "function_call", "call_id": callID,
					"name": webSearchToolName, "arguments": argsText},
				map[string]any{"type": "function_call_output", "call_id": callID,
					"output": formatOutcomeForModel(outcome)},
			)
		}
		input = append(input, followUp...)
	}
	return responsesError(502, "web search loop did not settle", "upstream_error")
}

func int64Of(raw any) int64 {
	if n, ok := raw.(float64); ok {
		return int64(n)
	}
	return 0
}

func responsesOutputText(output []any) string {
	var b strings.Builder
	for _, item := range output {
		it := asMap(item)
		if it["type"] != "message" {
			continue
		}
		for _, part := range asList(it["content"]) {
			p := asMap(part)
			if p["type"] == "output_text" {
				if text, ok := p["text"].(string); ok {
					b.WriteString(text)
				}
			}
		}
	}
	return b.String()
}

// responsesSSE synthesizes the Responses event stream for an
// assembled final response, with web_search_call lifecycle events
// where the original emits them.
func responsesSSE(final map[string]any, output []any) string {
	var b strings.Builder
	seq := 0
	write := func(event string, payload map[string]any) {
		payload["type"] = event
		payload["sequence_number"] = seq
		seq++
		b.Write(sseEvent(event, payload))
	}
	skeleton := map[string]any{}
	for k, v := range final {
		skeleton[k] = v
	}
	skeleton["status"] = "in_progress"
	skeleton["output"] = []any{}
	skeleton["output_text"] = ""
	write("response.created", map[string]any{"response": skeleton})
	write("response.in_progress", map[string]any{"response": skeleton})
	for idx, item := range output {
		it := asMap(item)
		switch it["type"] {
		case "web_search_call":
			progress := map[string]any{}
			for k, v := range it {
				progress[k] = v
			}
			progress["status"] = "in_progress"
			write("response.output_item.added", map[string]any{"output_index": idx, "item": progress})
			write("response.web_search_call.in_progress", map[string]any{"output_index": idx, "item_id": it["id"]})
			write("response.web_search_call.searching", map[string]any{"output_index": idx, "item_id": it["id"]})
			if it["status"] == "completed" {
				write("response.web_search_call.completed", map[string]any{"output_index": idx, "item_id": it["id"]})
			}
			write("response.output_item.done", map[string]any{"output_index": idx, "item": item})
		case "message":
			text := responsesOutputText([]any{item})
			open := map[string]any{}
			for k, v := range it {
				open[k] = v
			}
			open["status"] = "in_progress"
			open["content"] = []any{}
			write("response.output_item.added", map[string]any{"output_index": idx, "item": open})
			write("response.content_part.added", map[string]any{
				"item_id": it["id"], "output_index": idx, "content_index": 0,
				"part": map[string]any{"type": "output_text", "text": "", "annotations": []any{}},
			})
			if text != "" {
				write("response.output_text.delta", map[string]any{
					"item_id": it["id"], "output_index": idx, "content_index": 0, "delta": text,
				})
			}
			write("response.output_text.done", map[string]any{
				"item_id": it["id"], "output_index": idx, "content_index": 0, "text": text,
			})
			write("response.content_part.done", map[string]any{
				"item_id": it["id"], "output_index": idx, "content_index": 0,
				"part": map[string]any{"type": "output_text", "text": text, "annotations": []any{}},
			})
			write("response.output_item.done", map[string]any{"output_index": idx, "item": item})
		case "function_call":
			open := map[string]any{}
			for k, v := range it {
				open[k] = v
			}
			open["status"] = "in_progress"
			open["arguments"] = ""
			write("response.output_item.added", map[string]any{"output_index": idx, "item": open})
			if args, ok := it["arguments"].(string); ok && args != "" {
				write("response.function_call_arguments.delta", map[string]any{
					"item_id": it["id"], "output_index": idx, "delta": args,
				})
			}
			write("response.function_call_arguments.done", map[string]any{
				"item_id": it["id"], "output_index": idx, "arguments": it["arguments"],
			})
			write("response.output_item.done", map[string]any{"output_index": idx, "item": item})
		default:
			write("response.output_item.added", map[string]any{"output_index": idx, "item": item})
			write("response.output_item.done", map[string]any{"output_index": idx, "item": item})
		}
	}
	event := "response.completed"
	if final["status"] == "incomplete" {
		event = "response.incomplete"
	}
	write(event, map[string]any{"response": final})
	return b.String()
}

// webSearchCallToText turns a replayed web_search_call item into a
// note the routed model can read.
func webSearchCallToText(item map[string]any) string {
	action := asMap(item["action"])
	query, _ := action["query"].(string)
	if query == "" {
		return ""
	}
	var sources []string
	for _, s := range asList(action["sources"]) {
		if u, ok := asMap(s)["url"].(string); ok {
			sources = append(sources, u)
		}
	}
	if len(sources) > 10 {
		sources = sources[:10]
	}
	if len(sources) > 0 {
		return "[Searched the web for: " + query + ". Sources: " + strings.Join(sources, ", ") + "]"
	}
	return "[Searched the web for: " + query + "]"
}

// --- Anthropic messages ---

func anthropicSearchResultBlock(toolUseID string, outcome webSearchOutcome) map[string]any {
	if !outcome.ok {
		return map[string]any{
			"type": "web_search_tool_result", "tool_use_id": toolUseID,
			"content": map[string]any{
				"type": "web_search_tool_result_error", "error_code": outcome.errorCode,
			},
		}
	}
	content := []any{}
	for _, hit := range outcome.results {
		title := hit.Title
		if title == "" {
			title = hit.URL
		}
		content = append(content, map[string]any{
			"type": "web_search_result", "url": hit.URL, "title": title,
			"encrypted_content": encodeHitContent(hit), "page_age": nil,
		})
	}
	return map[string]any{
		"type": "web_search_tool_result", "tool_use_id": toolUseID, "content": content,
	}
}

// Messages runs one Anthropic Messages request, serving a declared
// web_search_* server tool from the search pool when capability
// exists.
func (s *Service) Messages(ctx context.Context, raw []byte) Result {
	if s.webSearchInner {
		return s.messagesOnce(ctx, raw)
	}
	var body map[string]any
	if json.Unmarshal(raw, &body) != nil {
		return s.messagesOnce(ctx, raw)
	}
	tools := asList(body["tools"])
	var declared map[string]any
	for _, t := range tools {
		if typ, _ := asMap(t)["type"].(string); anthropicWebSearchType.MatchString(typ) {
			declared = asMap(t)
			break
		}
	}
	if declared == nil {
		return s.messagesOnce(ctx, raw)
	}
	if !s.searchCapability(ctx) {
		// Previous behaviour, like the original: the server tool
		// reaches the model as an empty-schema function.
		replaced := false
		kept := []any{}
		for _, t := range tools {
			if typ, _ := asMap(t)["type"].(string); anthropicWebSearchType.MatchString(typ) {
				if replaced {
					continue
				}
				replaced = true
				kept = append(kept, map[string]any{
					"name":         webSearchToolName,
					"input_schema": map[string]any{"type": "object", "properties": map[string]any{}},
				})
				continue
			}
			kept = append(kept, t)
		}
		body["tools"] = kept
		encoded, _ := json.Marshal(body)
		return s.messagesOnce(ctx, encoded)
	}

	filter := domainFilter{
		allowed: stringList(declared["allowed_domains"]),
		blocked: stringList(declared["blocked_domains"]),
	}
	maxUses := resolveMaxSearches(declared["max_uses"])
	replaced := false
	innerTools := []any{}
	for _, t := range tools {
		if typ, _ := asMap(t)["type"].(string); anthropicWebSearchType.MatchString(typ) {
			if replaced {
				continue
			}
			replaced = true
			innerTools = append(innerTools, map[string]any{
				"name": webSearchToolName, "description": webSearchDescription,
				"input_schema": webSearchParameters,
			})
			continue
		}
		innerTools = append(innerTools, t)
	}
	wantsStream, _ := body["stream"].(bool)
	messages := append([]any{}, asList(body["messages"])...)
	inner := s.innerService()
	assembled := []any{}
	searchesRun, searchRequests := 0, 0
	var usageIn, usageOut int64
	maxTurns := maxUses + 2
	for turn := 0; turn < maxTurns; turn++ {
		lastTurn := turn == maxTurns-1
		innerBody := map[string]any{}
		for k, v := range body {
			innerBody[k] = v
		}
		innerBody["stream"] = false
		innerBody["messages"] = messages
		innerBody["tools"] = innerTools
		if turn > 0 {
			if choice := asMap(innerBody["tool_choice"]); choice != nil {
				if choice["type"] == "any" ||
					(choice["type"] == "tool" && choice["name"] == webSearchToolName) {
					innerBody["tool_choice"] = map[string]any{"type": "auto"}
				}
			}
		}
		encoded, _ := json.Marshal(innerBody)
		result := inner.messagesOnce(ctx, encoded)
		if result.Status != 200 || result.Stream != nil {
			return result
		}
		var reply map[string]any
		if json.Unmarshal(result.Body, &reply) != nil {
			return result
		}
		usage := asMap(reply["usage"])
		usageIn += int64Of(usage["input_tokens"])
		usageOut += int64Of(usage["output_tokens"])
		content := asList(reply["content"])
		var searchCalls, clientCalls []map[string]any
		for _, block := range content {
			b := asMap(block)
			if b["type"] == "tool_use" && b["name"] == webSearchToolName {
				searchCalls = append(searchCalls, b)
			} else if b["type"] == "tool_use" {
				clientCalls = append(clientCalls, b)
			}
		}
		if len(searchCalls) == 0 || len(clientCalls) > 0 || lastTurn {
			for _, block := range content {
				b := asMap(block)
				if b["type"] == "tool_use" && b["name"] == webSearchToolName {
					continue
				}
				assembled = append(assembled, block)
			}
			stopReason, _ := reply["stop_reason"].(string)
			if stopReason == "" {
				stopReason = "end_turn"
			}
			if stopReason == "tool_use" && len(clientCalls) == 0 {
				stopReason = "end_turn"
			}
			finalUsage := map[string]any{
				"input_tokens": usageIn, "output_tokens": usageOut,
				"server_tool_use": map[string]any{"web_search_requests": searchRequests},
			}
			final := map[string]any{
				"id": reply["id"], "type": "message", "role": "assistant",
				"model": reply["model"], "content": assembled,
				"stop_reason": stopReason, "stop_sequence": reply["stop_sequence"],
				"usage": finalUsage,
			}
			result.InputTokens, result.OutputTokens = usageIn, usageOut
			if wantsStream {
				result.Stream = io.NopCloser(strings.NewReader(anthropicSSE(final, assembled, usageIn)))
				result.Body = nil
				result.Finish = nil
			} else {
				result.Body, _ = json.Marshal(final)
			}
			return result
		}
		toolResults := []any{}
		for _, block := range content {
			b := asMap(block)
			if !(b["type"] == "tool_use" && b["name"] == webSearchToolName) {
				assembled = append(assembled, block)
				continue
			}
			input := asMap(b["input"])
			query, _ := input["query"].(string)
			var outcome webSearchOutcome
			if searchesRun >= maxUses {
				outcome = webSearchOutcome{query: strings.TrimSpace(query),
					errorCode: "max_uses_exceeded", message: "max uses exceeded"}
			} else {
				searchesRun++
				outcome = s.performWebSearch(ctx, input["query"], filter)
				if outcome.ok {
					searchRequests++
				}
			}
			serverID := newID("srvtoolu_")
			assembled = append(assembled,
				map[string]any{"type": "server_tool_use", "id": serverID,
					"name": webSearchToolName, "input": map[string]any{"query": strings.TrimSpace(query)}},
				anthropicSearchResultBlock(serverID, outcome),
			)
			toolResults = append(toolResults, map[string]any{
				"type": "tool_result", "tool_use_id": b["id"],
				"content": formatOutcomeForModel(outcome),
			})
		}
		messages = append(messages,
			map[string]any{"role": "assistant", "content": content},
			map[string]any{"role": "user", "content": toolResults},
		)
	}
	return messagesError(502, "web search loop did not settle", "upstream_error")
}

// anthropicSSE synthesizes the Anthropic event stream for an
// assembled final message.
func anthropicSSE(final map[string]any, content []any, inputTokens int64) string {
	var b strings.Builder
	b.Write(sseEvent("message_start", map[string]any{
		"type": "message_start",
		"message": map[string]any{
			"id": final["id"], "type": "message", "role": "assistant",
			"model": final["model"], "content": []any{},
			"stop_reason": nil, "stop_sequence": nil,
			"usage": map[string]any{"input_tokens": inputTokens, "output_tokens": 0},
		},
	}))
	for idx, block := range content {
		blk := asMap(block)
		start := func(contentBlock any) {
			b.Write(sseEvent("content_block_start", map[string]any{
				"type": "content_block_start", "index": idx, "content_block": contentBlock,
			}))
		}
		delta := func(d map[string]any) {
			b.Write(sseEvent("content_block_delta", map[string]any{
				"type": "content_block_delta", "index": idx, "delta": d,
			}))
		}
		switch blk["type"] {
		case "text":
			start(map[string]any{"type": "text", "text": ""})
			if text, ok := blk["text"].(string); ok && text != "" {
				delta(map[string]any{"type": "text_delta", "text": text})
			}
		case "thinking":
			start(map[string]any{"type": "thinking", "thinking": ""})
			if text, ok := blk["thinking"].(string); ok && text != "" {
				delta(map[string]any{"type": "thinking_delta", "thinking": text})
			}
		case "tool_use", "server_tool_use":
			open := map[string]any{}
			for k, v := range blk {
				if k != "input" {
					open[k] = v
				}
			}
			open["input"] = map[string]any{}
			start(open)
			input, _ := json.Marshal(blk["input"])
			if len(input) == 0 || string(input) == "null" {
				input = []byte("{}")
			}
			delta(map[string]any{"type": "input_json_delta", "partial_json": string(input)})
		default:
			// web_search_tool_result is delivered whole.
			start(block)
		}
		b.Write(sseEvent("content_block_stop", map[string]any{
			"type": "content_block_stop", "index": idx,
		}))
	}
	b.Write(sseEvent("message_delta", map[string]any{
		"type": "message_delta",
		"delta": map[string]any{
			"stop_reason": final["stop_reason"], "stop_sequence": final["stop_sequence"],
		},
		"usage": final["usage"],
	}))
	b.Write(sseEvent("message_stop", map[string]any{"type": "message_stop"}))
	return b.String()
}

// serverToolUseToText / webSearchResultToText turn replayed search
// blocks into text the routed model can read.
func serverToolUseToText(block map[string]any) string {
	if block["name"] != webSearchToolName {
		return ""
	}
	query, _ := asMap(block["input"])["query"].(string)
	if query == "" {
		return ""
	}
	return "[Searched the web for: " + query + "]"
}

func webSearchResultToText(block map[string]any) string {
	content, ok := block["content"].([]any)
	if !ok {
		return "[Web search returned an error]"
	}
	if len(content) == 0 {
		return "[Web search returned no results]"
	}
	lines := []string{"[Web search results]"}
	for _, raw := range content {
		hit := asMap(raw)
		u, _ := hit["url"].(string)
		if u == "" {
			continue
		}
		title, _ := hit["title"].(string)
		if title == "" {
			title = u
		}
		lines = append(lines, "- "+title+" ("+u+")")
		if extract := decodeHitContent(hit["encrypted_content"]); extract != "" {
			lines = append(lines, "  "+strings.TrimSpace(whitespaceRun.ReplaceAllString(extract, " ")))
		}
	}
	return strings.Join(lines, "\n")
}
