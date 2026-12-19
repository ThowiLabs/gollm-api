package llmapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strings"
)

// Agent web search (ronda D2), ported in semantics from the
// original's lib/web-search-tool.ts + lib/anthropic-web-search.ts +
// lib/responses-web-search.ts (pinned c40b958), not its code: a
// client-declared built-in web search tool (Responses `web_search`,
// Anthropic `web_search_YYYYMMDD`) is served from the gateway's own
// search pool (RunSearch, ronda C). The routed model only ever sees
// a plain function tool named `web_search`; each of its calls runs
// here and the results are fed back until the model answers, a
// client tool is called (the search is deferred, as in the
// original), or the search budget runs out.
//
// Chat completions is the one extension beyond the original: there
// a client-declared `web_search` function (or built-in type) tool
// is executed by the gateway the same way instead of being handed
// back to the client. Without search capability every surface
// keeps its previous behaviour: Responses drops the tool, Anthropic
// passes it to the model as an empty-schema function, and chat
// returns the call to the client untouched.

const (
	webSearchToolName       = "web_search"
	webSearchDescription    = "Search the web for current information. Use it when the answer depends on recent events, prices, releases or anything that may have changed since your training data. Returns titles, URLs and short extracts; cite the URLs you rely on."
	webSearchDefaultMax     = 5
	webSearchMaxCeiling     = 20
	webSearchResultsPerCall = 5
	webSearchMaxQueryChars  = 400
	webSearchExtractChars   = 1200
)

var webSearchParameters = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"query": map[string]any{"type": "string", "description": "The search query."},
	},
	"required":             []string{"query"},
	"additionalProperties": false,
}

type webSearchHit struct {
	Title   string  `json:"title"`
	URL     string  `json:"url"`
	Content string  `json:"content"`
	Score   float64 `json:"score"`
}

type webSearchOutcome struct {
	ok        bool
	query     string
	results   []webSearchHit
	provider  string
	engine    string
	errorCode string // too_many_requests|invalid_tool_input|max_uses_exceeded|query_too_long|unavailable
	message   string
}

type domainFilter struct {
	allowed []string
	blocked []string
}

// searchCapability mirrors the original's searchAvailable: at least
// one enabled engine with a usable (enabled, healthy/unknown) key,
// so agent web search only switches on when a search can run.
func (s *Service) searchCapability(ctx context.Context) bool {
	store, ok := s.Store.(SearchStore)
	if !ok {
		return false
	}
	engines, err := store.SearchEngines(ctx)
	if err != nil {
		return false
	}
	for _, e := range engines {
		if e.Enabled && e.HealthyKeyCount > 0 {
			return true
		}
	}
	return false
}

type domainRule struct{ host, path string }

func normalizeDomainRule(rule string) (domainRule, bool) {
	trimmed := strings.ToLower(strings.TrimSpace(rule))
	if i := strings.Index(trimmed, "://"); i >= 0 {
		trimmed = trimmed[i+3:]
	}
	if trimmed == "" {
		return domainRule{}, false
	}
	host, path := trimmed, ""
	if i := strings.Index(trimmed, "/"); i >= 0 {
		host, path = trimmed[:i], trimmed[i:]
	}
	host = strings.TrimPrefix(host, "*.")
	host = strings.TrimPrefix(host, "www.")
	if host == "" {
		return domainRule{}, false
	}
	return domainRule{host, path}, true
}

func domainRules(raw []string) []domainRule {
	var out []domainRule
	for _, r := range raw {
		if rule, ok := normalizeDomainRule(r); ok {
			out = append(out, rule)
		}
	}
	return out
}

func urlMatchesRule(u *url.URL, rule domainRule) bool {
	host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	if host != rule.host && !strings.HasSuffix(host, "."+rule.host) {
		return false
	}
	return rule.path == "" || strings.HasPrefix(strings.ToLower(u.Path), rule.path)
}

// filterHitsByDomain applies allowed/blocked domain lists in the
// gateway, as search providers differ in native support.
func filterHitsByDomain(hits []webSearchHit, filter domainFilter) []webSearchHit {
	allowed, blocked := domainRules(filter.allowed), domainRules(filter.blocked)
	if len(allowed) == 0 && len(blocked) == 0 {
		return hits
	}
	out := hits[:0:0]
	for _, hit := range hits {
		u, err := url.Parse(hit.URL)
		if err != nil || u.Host == "" {
			continue
		}
		keep := true
		for _, rule := range blocked {
			if urlMatchesRule(u, rule) {
				keep = false
			}
		}
		if keep && len(allowed) > 0 {
			keep = false
			for _, rule := range allowed {
				if urlMatchesRule(u, rule) {
					keep = true
				}
			}
		}
		if keep {
			out = append(out, hit)
		}
	}
	return out
}

// scopedQuery restricts a query to the allowed domains with site:
// operators so a provider returns in-scope hits instead of the
// post-filter emptying them.
func scopedQuery(query string, filter domainFilter) string {
	allowed := domainRules(filter.allowed)
	if len(allowed) == 0 || len(allowed) > 5 {
		return query
	}
	sites := make([]string, len(allowed))
	for i, r := range allowed {
		sites[i] = "site:" + r.host
	}
	return query + " (" + strings.Join(sites, " OR ") + ")"
}

// performWebSearch runs one search on behalf of an agent. It never
// fails the request: failures become the protocol's in-band error
// result so the model can carry on without it.
func (s *Service) performWebSearch(ctx context.Context, rawQuery any, filter domainFilter) webSearchOutcome {
	query, _ := rawQuery.(string)
	query = strings.TrimSpace(query)
	if query == "" {
		return webSearchOutcome{errorCode: "invalid_tool_input", message: "missing query"}
	}
	if len(query) > webSearchMaxQueryChars {
		return webSearchOutcome{query: query, errorCode: "query_too_long", message: "query too long"}
	}
	result := s.RunSearch(ctx, scopedQuery(query, filter),
		SearchOptions{MaxResults: webSearchResultsPerCall * 2})
	if result.Status != 200 {
		message, _ := openAIErrorParts(result.Body)
		message = strings.TrimPrefix(message, "search error: ")
		code := "unavailable"
		if result.Status == 429 {
			code = "too_many_requests"
		}
		return webSearchOutcome{query: query, errorCode: code, message: message}
	}
	var body struct {
		Results  []webSearchHit `json:"results"`
		Provider string         `json:"provider"`
		Engine   string         `json:"engine"`
	}
	if json.Unmarshal(result.Body, &body) != nil {
		return webSearchOutcome{query: query, errorCode: "unavailable", message: "malformed search response"}
	}
	hits := filterHitsByDomain(body.Results, filter)
	if len(hits) > webSearchResultsPerCall {
		hits = hits[:webSearchResultsPerCall]
	}
	return webSearchOutcome{ok: true, query: query, results: hits,
		provider: body.Provider, engine: body.Engine}
}

var whitespaceRun = regexp.MustCompile(`\s+`)

// formatOutcomeForModel is the tool-result text the routed model
// reads for one search.
func formatOutcomeForModel(outcome webSearchOutcome) string {
	if !outcome.ok {
		if outcome.errorCode == "max_uses_exceeded" {
			return "Web search is unavailable: the search limit for this request has been reached. Answer with what you already have."
		}
		return fmt.Sprintf("Web search failed (%s). Answer from what you already know, and say the search did not work if it matters.", outcome.errorCode)
	}
	if len(outcome.results) == 0 {
		return fmt.Sprintf("No web results found for %q.", outcome.query)
	}
	lines := []string{fmt.Sprintf("Web results for %q:", outcome.query)}
	for i, hit := range outcome.results {
		title := hit.Title
		if title == "" {
			title = hit.URL
		}
		lines = append(lines, "", fmt.Sprintf("[%d] %s", i+1, title), "URL: "+hit.URL)
		extract := strings.TrimSpace(whitespaceRun.ReplaceAllString(hit.Content, " "))
		if len(extract) > webSearchExtractChars {
			extract = extract[:webSearchExtractChars]
		}
		if extract != "" {
			lines = append(lines, extract)
		}
	}
	return strings.Join(lines, "\n")
}

// Replay of earlier search results: Anthropic results carry an
// opaque encrypted_content per hit; ours is a tagged base64url JSON
// of the extract, so a later turn can restore what the model read.
// Foreign (real Anthropic) blobs are left opaque.
const hitContentTag = "fllm1."

func encodeHitContent(hit webSearchHit) string {
	content := hit.Content
	if len(content) > webSearchExtractChars {
		content = content[:webSearchExtractChars]
	}
	payload, _ := json.Marshal(map[string]string{"c": content})
	return hitContentTag + base64.RawURLEncoding.EncodeToString(payload)
}

func decodeHitContent(encrypted any) string {
	s, ok := encrypted.(string)
	if !ok || !strings.HasPrefix(s, hitContentTag) {
		return ""
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(s, hitContentTag))
	if err != nil {
		return ""
	}
	var parsed struct {
		C string `json:"c"`
	}
	if json.Unmarshal(raw, &parsed) != nil {
		return ""
	}
	return parsed.C
}

// resolveMaxSearches clamps a client-supplied max_uses /
// max_tool_calls, like the original.
func resolveMaxSearches(raw any) int {
	n, ok := raw.(float64)
	if !ok || n < 1 {
		return webSearchDefaultMax
	}
	if int(n) > webSearchMaxCeiling {
		return webSearchMaxCeiling
	}
	return int(n)
}

func stringList(raw any) []string {
	items, ok := raw.([]any)
	if !ok {
		return nil
	}
	var out []string
	for _, item := range items {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// innerService is the same gateway with the web-search loop
// disabled, so inner turns run the plain surface exactly once.
func (s *Service) innerService() *Service {
	inner := *s
	inner.webSearchInner = true
	return &inner
}

// --- chat completions ---

var responsesWebSearchType = regexp.MustCompile(`^web_search(_preview)?(_\d{4}_\d{2}_\d{2})?$`)
var anthropicWebSearchType = regexp.MustCompile(`^web_search_\d{8}$`)

// chatWebSearchTool reports how a chat tools entry declares web
// search: "function" for a client function tool, "builtin" for an
// OpenAI built-in type, "" otherwise.
func chatWebSearchTool(tool map[string]any) string {
	typ, _ := tool["type"].(string)
	if responsesWebSearchType.MatchString(typ) || anthropicWebSearchType.MatchString(typ) {
		return "builtin"
	}
	if typ == "function" {
		if fn := asMap(tool["function"]); fn != nil {
			if name, _ := fn["name"].(string); name == webSearchToolName {
				return "function"
			}
		}
		if name, _ := tool["name"].(string); name == webSearchToolName {
			return "function"
		}
	}
	return ""
}

func canonicalChatTool() map[string]any {
	return map[string]any{"type": "function", "function": map[string]any{
		"name": webSearchToolName, "description": webSearchDescription,
		"parameters": webSearchParameters,
	}}
}

// Chat runs one chat completion, executing a declared web_search
// tool in the gateway when search capability exists (see the file
// comment); otherwise it is the plain chat engine.
func (s *Service) Chat(ctx context.Context, raw []byte) Result {
	if s.webSearchInner {
		return s.chatOnce(ctx, raw)
	}
	var body map[string]any
	if json.Unmarshal(raw, &body) != nil {
		return s.chatOnce(ctx, raw)
	}
	tools := asList(body["tools"])
	kind := ""
	var declared map[string]any
	for _, t := range tools {
		if k := chatWebSearchTool(asMap(t)); k != "" {
			kind, declared = k, asMap(t)
			break
		}
	}
	if kind == "" {
		return s.chatOnce(ctx, raw)
	}
	if !s.searchCapability(ctx) {
		if kind == "function" {
			// The client's own tool: hand the call back, as before.
			return s.chatOnce(ctx, raw)
		}
		// Built-in type with nothing to search with: drop it, like
		// the original's Responses surface.
		kept := []any{}
		for _, t := range tools {
			if chatWebSearchTool(asMap(t)) == "" {
				kept = append(kept, t)
			}
		}
		if len(kept) == 0 {
			delete(body, "tools")
			delete(body, "tool_choice")
		} else {
			body["tools"] = kept
		}
		encoded, _ := json.Marshal(body)
		return s.chatOnce(ctx, encoded)
	}

	filter := domainFilter{
		allowed: stringList(asMap(declared["filters"])["allowed_domains"]),
		blocked: stringList(asMap(declared["filters"])["blocked_domains"]),
	}
	if len(filter.allowed) == 0 {
		filter.allowed = stringList(declared["allowed_domains"])
	}
	if len(filter.blocked) == 0 {
		filter.blocked = stringList(declared["blocked_domains"])
	}
	maxSearches := resolveMaxSearches(declared["max_uses"])
	if _, ok := declared["max_uses"]; !ok {
		maxSearches = resolveMaxSearches(body["max_tool_calls"])
	}
	// One function tool stands in for the declaration; a client
	// function keeps its own schema, a built-in gets the canonical.
	replaced := false
	innerTools := []any{}
	for _, t := range tools {
		k := chatWebSearchTool(asMap(t))
		if k == "" {
			innerTools = append(innerTools, t)
			continue
		}
		if replaced {
			continue
		}
		replaced = true
		if k == "function" && asMap(asMap(t)["function"]) != nil {
			innerTools = append(innerTools, t)
		} else {
			innerTools = append(innerTools, canonicalChatTool())
		}
	}
	wantsStream, _ := body["stream"].(bool)
	messages := asList(body["messages"])
	inner := s.innerService()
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
		innerBody["messages"] = messages
		innerBody["tools"] = innerTools
		delete(innerBody, "max_tool_calls")
		if turn > 0 {
			// A forced web_search choice would loop forever.
			switch choice := innerBody["tool_choice"].(type) {
			case string:
				if choice == "required" {
					innerBody["tool_choice"] = "auto"
				}
			case map[string]any:
				if fn := asMap(choice["function"]); fn != nil && fn["name"] == webSearchToolName {
					innerBody["tool_choice"] = "auto"
				}
			}
		}
		encoded, _ := json.Marshal(innerBody)
		result := inner.chatOnce(ctx, encoded)
		if result.Status != 200 || result.Stream != nil {
			return result
		}
		ans, err := parseChatAnswer(result.Body)
		if err != nil {
			return result
		}
		usageIn += ans.InputTokens
		usageOut += ans.OutputTokens
		var searchCalls, clientCalls []chatToolCall
		for _, call := range ans.ToolCalls {
			if call.Name == webSearchToolName {
				searchCalls = append(searchCalls, call)
			} else {
				clientCalls = append(clientCalls, call)
			}
		}
		if len(searchCalls) == 0 || len(clientCalls) > 0 || lastTurn {
			// Final answer: strip any unexecuted web_search calls
			// (deferred behind a client tool, or budget spent).
			final := stripChatSearchCalls(result.Body)
			final = withChatUsage(final, usageIn, usageOut)
			result.Body = final
			result.InputTokens, result.OutputTokens = usageIn, usageOut
			if wantsStream {
				result.Stream = io.NopCloser(strings.NewReader(chatSSE(final)))
				result.Body = nil
				result.Finish = nil
			}
			return result
		}
		assistant := chatAssistantMessage(result.Body)
		messages = append(messages, assistant)
		for _, call := range searchCalls {
			var args map[string]any
			_ = json.Unmarshal([]byte(call.Args), &args)
			query, _ := args["query"].(string)
			var outcome webSearchOutcome
			if searchesRun >= maxSearches {
				outcome = webSearchOutcome{query: strings.TrimSpace(query),
					errorCode: "max_uses_exceeded", message: "max uses exceeded"}
			} else {
				searchesRun++
				outcome = s.performWebSearch(ctx, args["query"], filter)
			}
			messages = append(messages, map[string]any{
				"role": "tool", "tool_call_id": call.ID,
				"content": formatOutcomeForModel(outcome),
			})
		}
	}
	return Result{Status: 502, Body: ErrorBody("web search loop did not settle", "server_error", "upstream_error")}
}

// chatAssistantMessage extracts choices[0].message as a generic map
// so the next turn replays exactly what the model sent.
func chatAssistantMessage(body []byte) map[string]any {
	var parsed map[string]any
	if json.Unmarshal(body, &parsed) != nil {
		return map[string]any{"role": "assistant", "content": ""}
	}
	choices := asList(parsed["choices"])
	if len(choices) == 0 {
		return map[string]any{"role": "assistant", "content": ""}
	}
	if msg := asMap(asMap(choices[0])["message"]); msg != nil {
		if _, ok := msg["role"]; !ok {
			msg["role"] = "assistant"
		}
		return msg
	}
	return map[string]any{"role": "assistant", "content": ""}
}

// stripChatSearchCalls removes web_search tool calls from a final
// chat body (deferred or over budget) and fixes finish_reason.
func stripChatSearchCalls(body []byte) []byte {
	var parsed map[string]any
	if json.Unmarshal(body, &parsed) != nil {
		return body
	}
	for _, c := range asList(parsed["choices"]) {
		choice := asMap(c)
		msg := asMap(choice["message"])
		if msg == nil {
			continue
		}
		kept := []any{}
		for _, tc := range asList(msg["tool_calls"]) {
			if asMap(asMap(tc)["function"])["name"] != webSearchToolName {
				kept = append(kept, tc)
			}
		}
		if len(kept) == 0 {
			delete(msg, "tool_calls")
			if choice["finish_reason"] == "tool_calls" {
				choice["finish_reason"] = "stop"
			}
			if msg["content"] == nil {
				msg["content"] = ""
			}
		} else {
			msg["tool_calls"] = kept
		}
	}
	encoded, err := json.Marshal(parsed)
	if err != nil {
		return body
	}
	return encoded
}

func withChatUsage(body []byte, in, out int64) []byte {
	var parsed map[string]any
	if json.Unmarshal(body, &parsed) != nil {
		return body
	}
	usage := asMap(parsed["usage"])
	if usage == nil {
		usage = map[string]any{}
		parsed["usage"] = usage
	}
	usage["prompt_tokens"] = in
	usage["completion_tokens"] = out
	usage["total_tokens"] = in + out
	encoded, err := json.Marshal(parsed)
	if err != nil {
		return body
	}
	return encoded
}

// chatSSE synthesizes a chat-completions SSE stream from a final
// non-streaming body. The search loop runs non-streaming turns (as
// in the original), so the stream is assembled at the end instead
// of token by token.
func chatSSE(body []byte) string {
	var parsed map[string]any
	_ = json.Unmarshal(body, &parsed)
	id, _ := parsed["id"].(string)
	if id == "" {
		id = newID("chatcmpl-")
	}
	model, _ := parsed["model"].(string)
	created := parsed["created"]
	var b strings.Builder
	chunk := func(delta map[string]any, finish any, usage any) {
		choice := map[string]any{"index": 0, "delta": delta, "finish_reason": finish}
		payload := map[string]any{
			"id": id, "object": "chat.completion.chunk", "created": created,
			"model": model, "choices": []any{choice},
		}
		if usage != nil {
			payload["usage"] = usage
			payload["choices"] = []any{}
		}
		encoded, _ := json.Marshal(payload)
		b.WriteString("data: " + string(encoded) + "\n\n")
	}
	chunk(map[string]any{"role": "assistant", "content": ""}, nil, nil)
	choices := asList(parsed["choices"])
	finish := "stop"
	if len(choices) > 0 {
		choice := asMap(choices[0])
		if fr, ok := choice["finish_reason"].(string); ok && fr != "" {
			finish = fr
		}
		msg := asMap(choice["message"])
		if text, ok := msg["content"].(string); ok && text != "" {
			chunk(map[string]any{"content": text}, nil, nil)
		}
		if reasoning, ok := msg["reasoning_content"].(string); ok && reasoning != "" {
			chunk(map[string]any{"reasoning_content": reasoning}, nil, nil)
		}
		if calls := asList(msg["tool_calls"]); len(calls) > 0 {
			deltaCalls := []any{}
			for i, tc := range calls {
				call := asMap(tc)
				deltaCalls = append(deltaCalls, map[string]any{
					"index": i, "id": call["id"], "type": "function",
					"function": call["function"],
				})
			}
			chunk(map[string]any{"tool_calls": deltaCalls}, nil, nil)
		}
	}
	chunk(map[string]any{}, finish, nil)
	if usage := parsed["usage"]; usage != nil {
		chunk(nil, nil, usage)
	}
	b.WriteString("data: [DONE]\n\n")
	return b.String()
}
