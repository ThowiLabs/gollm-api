package llmapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Ronda D2: agent web search with mocks (no real quota). The chat
// upstream is a queue: first it calls web_search, then it answers.
// Search runs through a Tavily-shaped mock key, like ronda C.

const wsSearchCall = `{"id":"chatcmpl-s","object":"chat.completion","created":1,"model":"local","choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_s1","type":"function","function":{"name":"web_search","arguments":"{\"query\":\"version 9 release\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":10,"completion_tokens":3,"total_tokens":13}}`

const wsAnswer = `{"id":"chatcmpl-a","object":"chat.completion","created":1,"model":"local","choices":[{"index":0,"message":{"role":"assistant","content":"Version 9 shipped on Monday."},"finish_reason":"stop"}],"usage":{"prompt_tokens":20,"completion_tokens":5,"total_tokens":25}}`

func wsChatMock(t *testing.T, queue []string, bodies *[]map[string]any) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		*bodies = append(*bodies, body)
		if len(queue) == 0 {
			t.Errorf("chat mock queue empty")
			w.WriteHeader(500)
			return
		}
		next := queue[0]
		queue = queue[1:]
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, next)
	}))
}

func wsSearchMock(t *testing.T, calls *int, queries *[]string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*calls++
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		if q, ok := body["query"].(string); ok {
			*queries = append(*queries, q)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"results":[
			{"title":"Release notes","url":"https://example.com/news/1","content":"Version 9 shipped on Monday.","score":0.9},
			{"title":"Blog","url":"https://blocked.test/post","content":"Unrelated.","score":0.5}]}`)
	}))
}

// wsService wires a custom chat model and (when searchURL != "") a
// tavily search engine, both pointing at mocks.
func wsService(chatURL, searchURL string) (*Service, *searchFakeStore) {
	model := Model{DBID: 1, Platform: "custom", ModelID: "local"}
	store := &searchFakeStore{
		fakeStore: &fakeStore{models: []Model{model}, auto: []Model{model}},
		keysByEng: map[string][]Key{
			"custom/local": {customKey(1, chatURL)},
		},
	}
	if searchURL != "" {
		store.engines = []SearchEngine{engine(2, "tavily", "tavily-search", 1)}
		store.keysByEng["tavily/tavily-search"] = []Key{
			searchKey(7, "tavily", "tvly-test", searchURL),
		}
	}
	return searchService(store), store
}

func TestChatWebSearchExecutesAndAnswers(t *testing.T) {
	var bodies []map[string]any
	chat := wsChatMock(t, []string{wsSearchCall, wsAnswer}, &bodies)
	defer chat.Close()
	searchCalls := 0
	var queries []string
	search := wsSearchMock(t, &searchCalls, &queries)
	defer search.Close()
	svc, store := wsService(chat.URL+"/v1", search.URL)

	res := svc.Chat(context.Background(), []byte(`{
		"model":"local","messages":[{"role":"user","content":"What shipped?"}],
		"tools":[{"type":"function","function":{"name":"web_search",
			"description":"busca","parameters":{"type":"object",
			"properties":{"query":{"type":"string"}},"required":["query"]}}}]}`))
	if res.Status != 200 {
		t.Fatalf("status %d body %s", res.Status, res.Body)
	}
	if searchCalls != 1 || len(queries) != 1 || queries[0] != "version 9 release" {
		t.Fatalf("search calls %d queries %v", searchCalls, queries)
	}
	if !strings.Contains(string(res.Body), "Version 9 shipped on Monday.") ||
		strings.Contains(string(res.Body), "tool_calls") {
		t.Fatalf("final body %s", res.Body)
	}
	var parsed struct {
		Usage struct {
			PromptTokens     int64 `json:"prompt_tokens"`
			CompletionTokens int64 `json:"completion_tokens"`
			TotalTokens      int64 `json:"total_tokens"`
		} `json:"usage"`
	}
	json.Unmarshal(res.Body, &parsed)
	if parsed.Usage.PromptTokens != 30 || parsed.Usage.CompletionTokens != 8 ||
		parsed.Usage.TotalTokens != 38 {
		t.Fatalf("usage %+v", parsed.Usage)
	}
	// The model saw the results as a tool message on turn two.
	if len(bodies) != 2 {
		t.Fatalf("chat turns %d", len(bodies))
	}
	msgs, _ := bodies[1]["messages"].([]any)
	found := false
	for _, m := range msgs {
		msg, _ := m.(map[string]any)
		if msg["role"] == "tool" {
			content, _ := msg["content"].(string)
			found = strings.Contains(content, "https://example.com/news/1") &&
				strings.Contains(content, "Version 9 shipped on Monday.")
		}
	}
	if !found {
		t.Fatalf("tool result not fed back: %v", bodies[1]["messages"])
	}
	if len(store.logged) != 1 || store.logged[0].Status != "ok" {
		t.Fatalf("search log %+v", store.logged)
	}
	if len(store.attempts) != 2 {
		t.Fatalf("chat attempts %d", len(store.attempts))
	}
}

func TestChatWebSearchStreamAndNoCapability(t *testing.T) {
	var bodies []map[string]any
	chat := wsChatMock(t, []string{wsSearchCall, wsAnswer}, &bodies)
	defer chat.Close()
	searchCalls := 0
	var queries []string
	search := wsSearchMock(t, &searchCalls, &queries)
	defer search.Close()
	svc, _ := wsService(chat.URL+"/v1", search.URL)

	res := svc.Chat(context.Background(), []byte(`{
		"model":"local","stream":true,
		"messages":[{"role":"user","content":"What shipped?"}],
		"tools":[{"type":"web_search"}]}`))
	if res.Status != 200 || res.Stream == nil {
		t.Fatalf("status %d stream %v body %s", res.Status, res.Stream, res.Body)
	}
	raw, _ := io.ReadAll(res.Stream)
	res.Stream.Close()
	for _, want := range []string{"chat.completion.chunk", "Version 9 shipped",
		`"finish_reason":"stop"`, "[DONE]"} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("stream missing %q:\n%s", want, raw)
		}
	}
	// The built-in declaration reached the model as a function tool.
	tools, _ := bodies[0]["tools"].([]any)
	tool0, _ := tools[0].(map[string]any)
	fn, _ := tool0["function"].(map[string]any)
	if fn["name"] != "web_search" {
		t.Fatalf("inner tool %v", tool0)
	}

	// No search capability: a client function tool is handed back.
	var bodies2 []map[string]any
	chat2 := wsChatMock(t, []string{wsSearchCall}, &bodies2)
	defer chat2.Close()
	svc2, _ := wsService(chat2.URL+"/v1", "")
	res = svc2.Chat(context.Background(), []byte(`{
		"model":"local","messages":[{"role":"user","content":"What shipped?"}],
		"tools":[{"type":"function","function":{"name":"web_search",
			"parameters":{"type":"object","properties":{"query":{"type":"string"}}}}}]}`))
	if res.Status != 200 || !strings.Contains(string(res.Body), `"web_search"`) ||
		!strings.Contains(string(res.Body), "tool_calls") {
		t.Fatalf("no-capability chat %d %s", res.Status, res.Body)
	}
}

func TestResponsesWebSearchItemAndStream(t *testing.T) {
	var bodies []map[string]any
	chat := wsChatMock(t, []string{wsSearchCall, wsAnswer}, &bodies)
	defer chat.Close()
	searchCalls := 0
	var queries []string
	search := wsSearchMock(t, &searchCalls, &queries)
	defer search.Close()
	svc, _ := wsService(chat.URL+"/v1", search.URL)

	res := svc.Responses(context.Background(), []byte(`{
		"model":"local","input":"What shipped?","tools":[{"type":"web_search"}]}`))
	if res.Status != 200 {
		t.Fatalf("status %d body %s", res.Status, res.Body)
	}
	var parsed struct {
		Object     string `json:"object"`
		OutputText string `json:"output_text"`
		Output     []struct {
			Type   string `json:"type"`
			ID     string `json:"id"`
			Status string `json:"status"`
			Action struct {
				Type    string `json:"type"`
				Query   string `json:"query"`
				Sources []struct {
					Type string `json:"type"`
					URL  string `json:"url"`
				} `json:"sources"`
			} `json:"action"`
		} `json:"output"`
		Usage struct {
			InputTokens  int64 `json:"input_tokens"`
			OutputTokens int64 `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(res.Body, &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed.Object != "response" || len(parsed.Output) != 2 ||
		parsed.Output[0].Type != "web_search_call" ||
		parsed.Output[1].Type != "message" ||
		parsed.OutputText != "Version 9 shipped on Monday." {
		t.Fatalf("response %s", res.Body)
	}
	call := parsed.Output[0]
	if !strings.HasPrefix(call.ID, "ws_") || call.Status != "completed" ||
		call.Action.Query != "version 9 release" || len(call.Action.Sources) != 2 ||
		call.Action.Sources[0].URL != "https://example.com/news/1" {
		t.Fatalf("web_search_call %+v", call)
	}
	if parsed.Usage.InputTokens != 30 || parsed.Usage.OutputTokens != 8 {
		t.Fatalf("usage %+v", parsed.Usage)
	}
	if searchCalls != 1 {
		t.Fatalf("search calls %d", searchCalls)
	}

	// Streaming face.
	var bodies2 []map[string]any
	chat2 := wsChatMock(t, []string{wsSearchCall, wsAnswer}, &bodies2)
	defer chat2.Close()
	svc2, _ := wsService(chat2.URL+"/v1", search.URL)
	res = svc2.Responses(context.Background(), []byte(`{
		"model":"local","input":"What shipped?","stream":true,
		"tools":[{"type":"web_search_preview"}]}`))
	if res.Status != 200 || res.Stream == nil {
		t.Fatalf("stream status %d body %s", res.Status, res.Body)
	}
	raw, _ := io.ReadAll(res.Stream)
	res.Stream.Close()
	for _, want := range []string{"event: response.created",
		"event: response.web_search_call.searching",
		"event: response.web_search_call.completed",
		"event: response.output_text.delta",
		"event: response.completed", `"web_search_call"`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("stream missing %q:\n%s", want, raw)
		}
	}

	// No capability: the tool is dropped, plain answer.
	var bodies3 []map[string]any
	chat3 := wsChatMock(t, []string{wsAnswer}, &bodies3)
	defer chat3.Close()
	svc3, _ := wsService(chat3.URL+"/v1", "")
	res = svc3.Responses(context.Background(), []byte(`{
		"model":"local","input":"What shipped?","tools":[{"type":"web_search"}]}`))
	if res.Status != 200 || strings.Contains(string(res.Body), "web_search_call") {
		t.Fatalf("no-capability responses %d %s", res.Status, res.Body)
	}
	if _, ok := bodies3[0]["tools"]; ok {
		t.Fatalf("tool not dropped: %v", bodies3[0]["tools"])
	}
}

func TestMessagesWebSearchBlocksMaxUsesAndDomains(t *testing.T) {
	var bodies []map[string]any
	chat := wsChatMock(t, []string{wsSearchCall, wsAnswer}, &bodies)
	defer chat.Close()
	searchCalls := 0
	var queries []string
	search := wsSearchMock(t, &searchCalls, &queries)
	defer search.Close()
	svc, _ := wsService(chat.URL+"/v1", search.URL)

	res := svc.Messages(context.Background(), []byte(`{
		"model":"claude-sonnet-4-5","max_tokens":256,
		"messages":[{"role":"user","content":"What shipped?"}],
		"tools":[{"type":"web_search_20250305","name":"web_search","max_uses":3,
			"blocked_domains":["blocked.test"]}]}`))
	if res.Status != 200 {
		t.Fatalf("status %d body %s", res.Status, res.Body)
	}
	var parsed struct {
		Content []struct {
			Type      string          `json:"type"`
			ID        string          `json:"id"`
			Name      string          `json:"name"`
			ToolUseID string          `json:"tool_use_id"`
			Input     json.RawMessage `json:"input"`
			Content   json.RawMessage `json:"content"`
			Text      string          `json:"text"`
		} `json:"content"`
		StopReason string `json:"stop_reason"`
		Usage      struct {
			InputTokens   int64 `json:"input_tokens"`
			OutputTokens  int64 `json:"output_tokens"`
			ServerToolUse struct {
				WebSearchRequests int `json:"web_search_requests"`
			} `json:"server_tool_use"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(res.Body, &parsed); err != nil {
		t.Fatal(err)
	}
	if len(parsed.Content) != 3 ||
		parsed.Content[0].Type != "server_tool_use" ||
		parsed.Content[1].Type != "web_search_tool_result" ||
		parsed.Content[2].Type != "text" ||
		parsed.StopReason != "end_turn" {
		t.Fatalf("content %s", res.Body)
	}
	use, result := parsed.Content[0], parsed.Content[1]
	if !strings.HasPrefix(use.ID, "srvtoolu_") || use.Name != "web_search" ||
		result.ToolUseID != use.ID {
		t.Fatalf("use/result %+v %+v", use, result)
	}
	var hits []map[string]any
	json.Unmarshal(result.Content, &hits)
	if len(hits) != 1 || hits[0]["url"] != "https://example.com/news/1" ||
		hits[0]["type"] != "web_search_result" || hits[0]["page_age"] != nil {
		t.Fatalf("hits %v (blocked domain must be filtered)", hits)
	}
	if enc, _ := hits[0]["encrypted_content"].(string); decodeHitContent(enc) == "" {
		t.Fatalf("encrypted_content does not round-trip: %v", hits[0])
	}
	if parsed.Usage.InputTokens != 30 || parsed.Usage.OutputTokens != 8 ||
		parsed.Usage.ServerToolUse.WebSearchRequests != 1 {
		t.Fatalf("usage %+v", parsed.Usage)
	}

	// max_uses=1 with the model asking twice: second search is an
	// in-band max_uses_exceeded error, only one real search runs.
	second := strings.Replace(wsSearchCall, "call_s1", "call_s2", 1)
	second = strings.Replace(second, "version 9 release", "more news", 1)
	var bodies2 []map[string]any
	chat2 := wsChatMock(t, []string{wsSearchCall, second, wsAnswer}, &bodies2)
	defer chat2.Close()
	svc2, _ := wsService(chat2.URL+"/v1", search.URL)
	before := searchCalls
	res = svc2.Messages(context.Background(), []byte(`{
		"model":"claude-sonnet-4-5","max_tokens":256,
		"messages":[{"role":"user","content":"What shipped?"}],
		"tools":[{"type":"web_search_20250305","name":"web_search","max_uses":1}]}`))
	if res.Status != 200 {
		t.Fatalf("max_uses status %d body %s", res.Status, res.Body)
	}
	if searchCalls-before != 1 {
		t.Fatalf("real searches %d, want 1", searchCalls-before)
	}
	if !strings.Contains(string(res.Body), `"error_code":"max_uses_exceeded"`) ||
		!strings.Contains(string(res.Body), `"web_search_requests":1`) {
		t.Fatalf("max_uses body %s", res.Body)
	}

	// Streaming face.
	var bodies3 []map[string]any
	chat3 := wsChatMock(t, []string{wsSearchCall, wsAnswer}, &bodies3)
	defer chat3.Close()
	svc3, _ := wsService(chat3.URL+"/v1", search.URL)
	res = svc3.Messages(context.Background(), []byte(`{
		"model":"claude-sonnet-4-5","max_tokens":256,"stream":true,
		"messages":[{"role":"user","content":"What shipped?"}],
		"tools":[{"type":"web_search_20250305","name":"web_search"}]}`))
	if res.Status != 200 || res.Stream == nil {
		t.Fatalf("stream status %d body %s", res.Status, res.Body)
	}
	raw, _ := io.ReadAll(res.Stream)
	res.Stream.Close()
	for _, want := range []string{"event: message_start",
		`"type":"server_tool_use"`, `"type":"web_search_tool_result"`,
		`"web_search_requests":1`, "event: message_stop"} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("stream missing %q:\n%s", want, raw)
		}
	}

	// No capability: empty-schema function reaches the model.
	var bodies4 []map[string]any
	chat4 := wsChatMock(t, []string{wsAnswer}, &bodies4)
	defer chat4.Close()
	svc4, _ := wsService(chat4.URL+"/v1", "")
	res = svc4.Messages(context.Background(), []byte(`{
		"model":"claude-sonnet-4-5","max_tokens":256,
		"messages":[{"role":"user","content":"What shipped?"}],
		"tools":[{"type":"web_search_20250305","name":"web_search"}]}`))
	if res.Status != 200 || strings.Contains(string(res.Body), "server_tool_use") {
		t.Fatalf("no-capability messages %d %s", res.Status, res.Body)
	}
	tools, _ := bodies4[0]["tools"].([]any)
	fn, _ := tools[0].(map[string]any)["function"].(map[string]any)
	params, _ := fn["parameters"].(map[string]any)
	if fn["name"] != "web_search" || len(params) != 2 {
		t.Fatalf("empty-schema tool %v", fn)
	}
}

func TestWebSearchReplayAndDomainFilter(t *testing.T) {
	hits := []webSearchHit{
		{Title: "A", URL: "https://example.com/news/1", Content: "x"},
		{Title: "B", URL: "https://blocked.test/post", Content: "y"},
		{Title: "C", URL: "https://sub.example.com/other", Content: "z"},
	}
	if got := filterHitsByDomain(hits, domainFilter{allowed: []string{"example.com/news"}}); len(got) != 1 {
		t.Fatalf("allowed path filter %v", got)
	}
	if got := filterHitsByDomain(hits, domainFilter{blocked: []string{"blocked.test"}}); len(got) != 2 {
		t.Fatalf("blocked filter %v", got)
	}
	if got := scopedQuery("q", domainFilter{allowed: []string{"example.com"}}); got != "q (site:example.com)" {
		t.Fatalf("scoped %q", got)
	}
	// Replayed Anthropic blocks become readable text.
	hit := webSearchHit{Title: "Release notes", URL: "https://example.com/news/1",
		Content: "Version 9 shipped on Monday."}
	text := webSearchResultToText(map[string]any{"content": []any{
		map[string]any{"url": hit.URL, "title": hit.Title,
			"encrypted_content": encodeHitContent(hit)},
	}})
	if !strings.Contains(text, hit.URL) || !strings.Contains(text, hit.Content) {
		t.Fatalf("replay text %q", text)
	}
	if note := webSearchCallToText(map[string]any{"action": map[string]any{
		"query":   "version 9",
		"sources": []any{map[string]any{"url": hit.URL}},
	}}); note != "[Searched the web for: version 9. Sources: https://example.com/news/1]" {
		t.Fatalf("note %q", note)
	}
}
