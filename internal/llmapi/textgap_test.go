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

// Text-gap round tests (§39): §35 leftovers and the original's
// text surfaces, all against mock upstreams.

type textgapStore struct {
	*fakeStore
	settings map[string]string
}

func (s *textgapStore) Setting(_ context.Context, key string) (string, error) {
	return s.settings[key], nil
}

func (s *textgapStore) ModelsByModelID(_ context.Context, id string) ([]Model, error) {
	var out []Model
	for _, m := range s.models {
		if m.ModelID == id {
			out = append(out, m)
		}
	}
	return out, nil
}

func (s *textgapStore) UsageLedger(context.Context, string) ([]UsageKeyRow, error) {
	return []UsageKeyRow{
		{KeyID: 1, Platform: "groq", Label: "a", Requests: 3, Tokens: 100, RequestCap: 10},
		{KeyID: 2, Platform: "groq", Label: "b", Requests: 1, Tokens: 50},
	}, nil
}

func textgapService(store *textgapStore) *Service {
	return &Service{Store: store, Decrypt: func(encrypted, iv, tag string) (string, error) {
		return encrypted, nil
	}}
}

func TestNormalizeMaxCompletionTokens(t *testing.T) {
	var got map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&got)
		io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}]}`)
	}))
	defer upstream.Close()
	model := Model{DBID: 1, Platform: "custom", ModelID: "m"}
	store := &textgapStore{fakeStore: &fakeStore{models: []Model{model},
		keys: map[int64][]Key{1: {customKey(1, upstream.URL)}}}}
	res := textgapService(store).Chat(context.Background(),
		[]byte(`{"model":"m","max_completion_tokens":77,"reasoning":{"effort":"high","max_tokens":500},"messages":[{"role":"user","content":"hi"}]}`))
	if res.Status != 200 {
		t.Fatalf("status %d %s", res.Status, res.Body)
	}
	if got["max_tokens"] != float64(77) {
		t.Fatalf("max_tokens %v", got["max_tokens"])
	}
	if _, ok := got["max_completion_tokens"]; ok {
		t.Fatal("max_completion_tokens leaked")
	}
	if got["reasoning_effort"] != "high" || got["thinking_budget"] != float64(500) {
		t.Fatalf("reasoning mapping %v", got)
	}
}

func TestRetryWithoutStreamOptions(t *testing.T) {
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "stream_options") {
			w.WriteHeader(400)
			io.WriteString(w, `{"error":{"message":"stream_options is not supported"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer upstream.Close()
	model := Model{DBID: 1, Platform: "custom", ModelID: "m"}
	store := &textgapStore{fakeStore: &fakeStore{models: []Model{model},
		keys: map[int64][]Key{1: {customKey(1, upstream.URL)}}}}
	res := textgapService(store).Chat(context.Background(),
		[]byte(`{"model":"m","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	if res.Status != 200 || res.Stream == nil || calls != 2 {
		t.Fatalf("status %d calls %d", res.Status, calls)
	}
	var out strings.Builder
	_, _, _ = CopyStream(res.Stream, &out)
	res.Stream.Close()
	if !strings.Contains(out.String(), "ok") {
		t.Fatalf("out %q", out.String())
	}
}

func TestModelError400FailsOver(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/a/") {
			w.WriteHeader(400)
			io.WriteString(w, `{"error":{"message":"context length exceeded for this model"}}`)
			return
		}
		io.WriteString(w, `{"choices":[{"message":{"content":"segunda"}}]}`)
	}))
	defer upstream.Close()
	model := Model{DBID: 1, Platform: "custom", ModelID: "m"}
	store := &textgapStore{fakeStore: &fakeStore{models: []Model{model},
		keys: map[int64][]Key{1: {customKey(1, upstream.URL+"/a"), customKey(2, upstream.URL+"/b")}}}}
	res := textgapService(store).Chat(context.Background(),
		[]byte(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`))
	if res.Status != 200 || !strings.Contains(string(res.Body), "segunda") {
		t.Fatalf("status %d %s", res.Status, res.Body)
	}
}

func TestThinkTagAndToolRescue(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"choices":[{"message":{"content":"<think>pienso</think><tool_call>{\"name\":\"buscar\",\"arguments\":{\"q\":\"x\"}}</tool_call>"}}]}`)
	}))
	defer upstream.Close()
	model := Model{DBID: 1, Platform: "custom", ModelID: "m"}
	store := &textgapStore{fakeStore: &fakeStore{models: []Model{model},
		keys: map[int64][]Key{1: {customKey(1, upstream.URL)}}}}
	res := textgapService(store).Chat(context.Background(),
		[]byte(`{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"buscar","parameters":{"type":"object"}}}]}`))
	if res.Status != 200 {
		t.Fatalf("status %d %s", res.Status, res.Body)
	}
	ans, err := parseChatAnswer(res.Body)
	if err != nil || ans.Reasoning != "pienso" || len(ans.ToolCalls) != 1 || ans.ToolCalls[0].Name != "buscar" {
		t.Fatalf("ans %+v err %v body %s", ans, err, res.Body)
	}
}

func TestJSONFenceAndStructuredFailover(t *testing.T) {
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if strings.HasPrefix(r.URL.Path, "/a/") {
			io.WriteString(w, `{"choices":[{"message":{"content":"claro, aquí tienes un ensayo sobre el tema"}}]}`)
			return
		}
		io.WriteString(w, "{\"choices\":[{\"message\":{\"content\":\"```json\\n{\\\"ok\\\":true}\\n```\"}}]}")
	}))
	defer upstream.Close()
	model := Model{DBID: 1, Platform: "custom", ModelID: "m"}
	store := &textgapStore{fakeStore: &fakeStore{models: []Model{model},
		keys: map[int64][]Key{1: {customKey(1, upstream.URL+"/a"), customKey(2, upstream.URL+"/b")}}}}
	res := textgapService(store).Chat(context.Background(),
		[]byte(`{"model":"m","response_format":{"type":"json_object"},"messages":[{"role":"user","content":"hi"}]}`))
	if res.Status != 200 || calls != 2 {
		t.Fatalf("status %d calls %d %s", res.Status, calls, res.Body)
	}
	ans, _ := parseChatAnswer(res.Body)
	if ans.Text != `{"ok":true}` {
		t.Fatalf("text %q", ans.Text)
	}
}

func TestRefusalSurfaces(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"choices":[{"message":{"content":"","refusal":"no puedo ayudar con eso"},"finish_reason":"content_filter"}],"usage":{"prompt_tokens":1,"completion_tokens":2}}`)
	}))
	defer upstream.Close()
	model := Model{DBID: 1, Platform: "custom", ModelID: "m"}
	store := &textgapStore{fakeStore: &fakeStore{models: []Model{model}, auto: []Model{model},
		keys: map[int64][]Key{1: {customKey(1, upstream.URL)}}}}
	svc := textgapService(store)
	res := svc.Messages(context.Background(),
		[]byte(`{"model":"claude-sonnet-4-5","max_tokens":100,"messages":[{"role":"user","content":"hi"}]}`))
	if res.Status != 200 || !strings.Contains(string(res.Body), "no puedo ayudar") ||
		!strings.Contains(string(res.Body), `"stop_reason":"refusal"`) {
		t.Fatalf("messages %d %s", res.Status, res.Body)
	}
	res = svc.Responses(context.Background(),
		[]byte(`{"model":"m","input":"hi"}`))
	if res.Status != 200 || !strings.Contains(string(res.Body), `"type":"refusal"`) {
		t.Fatalf("responses %d %s", res.Status, res.Body)
	}
}

func TestCompletionsAndRetrieveAndUsage(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"choices":[{"message":{"content":" mundo"}}],"usage":{"prompt_tokens":2,"completion_tokens":1}}`)
	}))
	defer upstream.Close()
	model := Model{DBID: 1, Platform: "custom", ModelID: "m", DisplayName: "Modelo M", ContextWindow: 32000, SupportsTools: true}
	store := &textgapStore{fakeStore: &fakeStore{models: []Model{model},
		keys: map[int64][]Key{1: {customKey(1, upstream.URL)}}}}
	svc := textgapService(store)
	res := svc.Completions(context.Background(),
		[]byte(`{"model":"m","prompt":"hola","echo":true}`))
	if res.Status != 200 || !strings.Contains(string(res.Body), `"text":"hola mundo"`) ||
		!strings.Contains(string(res.Body), `"object":"text_completion"`) {
		t.Fatalf("completions %d %s", res.Status, res.Body)
	}
	res = svc.ModelRetrieve(context.Background(), "m")
	if res.Status != 200 || !strings.Contains(string(res.Body), `"context_window":25600`) {
		t.Fatalf("retrieve %d %s", res.Status, res.Body)
	}
	res = svc.ModelRetrieve(context.Background(), "no-existe")
	if res.Status != 404 {
		t.Fatalf("retrieve 404: %d", res.Status)
	}
	res = svc.Usage(context.Background())
	if res.Status != 200 || !strings.Contains(string(res.Body), `"tokens":150`) ||
		!strings.Contains(string(res.Body), `"monthly_request_cap":10`) {
		t.Fatalf("usage %d %s", res.Status, res.Body)
	}
}

func TestContextFitSkipsSmallModel(t *testing.T) {
	var servedBy string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		servedBy, _ = body["model"].(string)
		io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}]}`)
	}))
	defer upstream.Close()
	small := Model{DBID: 1, Platform: "custom", ModelID: "small", ContextWindow: 100}
	big := Model{DBID: 2, Platform: "custom", ModelID: "big", ContextWindow: 200000}
	store := &textgapStore{fakeStore: &fakeStore{
		models: []Model{small, big}, auto: []Model{small, big},
		keys: map[int64][]Key{1: {customKey(1, upstream.URL)}, 2: {customKey(2, upstream.URL)}},
	}}
	long := strings.Repeat("palabra ", 400)
	res := textgapService(store).Chat(context.Background(),
		[]byte(`{"model":"auto","messages":[{"role":"user","content":"`+long+`"}]}`))
	if res.Status != 200 || servedBy != "big" {
		t.Fatalf("status %d served %q %s", res.Status, servedBy, res.Body)
	}
}

func TestModelGroupFailover(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer <redacted>" {
			w.WriteHeader(500)
			io.WriteString(w, `{"error":{"message":"boom"}}`)
			return
		}
		io.WriteString(w, `{"choices":[{"message":{"content":"otro proveedor"}}]}`)
	}))
	defer upstream.Close()
	a := Model{DBID: 1, Platform: "custom", ModelID: "same"}
	b := Model{DBID: 2, Platform: "custom", ModelID: "same"}
	store := &textgapStore{fakeStore: &fakeStore{models: []Model{a, b},
		keys: map[int64][]Key{1: {customKey(1, upstream.URL)}, 2: {customKey(2, upstream.URL)}}}}
	res := textgapService(store).Chat(context.Background(),
		[]byte(`{"model":"same","messages":[{"role":"user","content":"hi"}]}`))
	if res.Status != 200 || !strings.Contains(string(res.Body), "otro proveedor") {
		t.Fatalf("status %d %s", res.Status, res.Body)
	}
}

func TestOllamaAndGemini(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"choices":[{"message":{"content":"respuesta"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":4}}`)
	}))
	defer upstream.Close()
	model := Model{DBID: 1, Platform: "custom", ModelID: "m"}
	store := &textgapStore{fakeStore: &fakeStore{models: []Model{model}, auto: []Model{model},
		keys: map[int64][]Key{1: {customKey(1, upstream.URL)}}}}
	svc := textgapService(store)
	res := svc.OllamaChat(context.Background(),
		[]byte(`{"model":"m:latest","stream":false,"messages":[{"role":"user","content":"hi"}]}`))
	if res.Status != 200 || !strings.Contains(string(res.Body), `"content":"respuesta"`) ||
		!strings.Contains(string(res.Body), `"done":true`) {
		t.Fatalf("ollama %d %s", res.Status, res.Body)
	}
	res = svc.GeminiGenerate(context.Background(), "gemini-2.5-flash",
		[]byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`), false)
	if res.Status != 200 || !strings.Contains(string(res.Body), `"text":"respuesta"`) ||
		!strings.Contains(string(res.Body), `"finishReason":"STOP"`) {
		t.Fatalf("gemini %d %s", res.Status, res.Body)
	}
	res = svc.GeminiCountTokens([]byte(`{"contents":[{"parts":[{"text":"hola mundo"}]}]}`))
	if res.Status != 200 || !strings.Contains(string(res.Body), "totalTokens") {
		t.Fatalf("count %d %s", res.Status, res.Body)
	}
}

func TestModerationsAndRerank(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/moderations") {
			io.WriteString(w, `{"id":"modr-1","model":"omni-moderation-latest","results":[{"flagged":false}]}`)
			return
		}
		io.WriteString(w, `{"results":[{"index":0,"relevance_score":0.9}]}`)
	}))
	defer upstream.Close()
	// Moderations target openrouter's real base; point the key's
	// base_url at the mock (key override wins in the handler).
	orKey := Key{ID: 5, Platform: "openrouter", EncryptedKey: "k5", BaseURL: &upstream.URL}
	coKey := Key{ID: 6, Platform: "cohere", EncryptedKey: "k6"}
	// Rerank uses cohere's fixed URL; use a custom key instead.
	custom := customKey(7, upstream.URL)
	store := &textgapStore{fakeStore: &fakeStore{
		keys: map[int64][]Key{0: {orKey, coKey, custom}},
	}}
	svc := textgapService(store)
	res := svc.Moderations(context.Background(), []byte(`{"input":"texto"}`))
	if res.Status != 200 || !strings.Contains(string(res.Body), "modr-1") {
		t.Fatalf("moderations %d %s", res.Status, res.Body)
	}
	res = svc.Rerank(context.Background(),
		[]byte(`{"query":"q","documents":["a","b"]}`))
	if res.Status != 200 || !strings.Contains(string(res.Body), "relevance_score") {
		t.Fatalf("rerank %d %s", res.Status, res.Body)
	}
}

func TestFusion(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		model, _ := body["model"].(string)
		rawBody, _ := json.Marshal(body)
		if strings.Contains(string(rawBody), "Eres un juez") {
			io.WriteString(w, `{"choices":[{"message":{"content":"síntesis final"}}]}`)
			return
		}
		io.WriteString(w, `{"choices":[{"message":{"content":"respuesta de `+model+`"}}]}`)
	}))
	defer upstream.Close()
	a := Model{DBID: 1, Platform: "custom", ModelID: "a"}
	b := Model{DBID: 2, Platform: "custom", ModelID: "judge"}
	store := &textgapStore{fakeStore: &fakeStore{
		models: []Model{a, b}, auto: []Model{a, b},
		keys: map[int64][]Key{1: {customKey(1, upstream.URL)}, 2: {customKey(2, upstream.URL)}},
	}}
	res := textgapService(store).Chat(context.Background(),
		[]byte(`{"model":"fusion","messages":[{"role":"user","content":"hi"}]}`))
	if res.Status != 200 || !strings.Contains(string(res.Body), "síntesis final") ||
		!strings.Contains(string(res.Body), `"model":"fusion"`) {
		t.Fatalf("fusion %d %s", res.Status, res.Body)
	}
}

func TestMCPTools(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"choices":[{"message":{"content":"desde mcp"}}]}`)
	}))
	defer upstream.Close()
	model := Model{DBID: 1, Platform: "custom", ModelID: "m", ContextWindow: 1000}
	store := &textgapStore{fakeStore: &fakeStore{models: []Model{model}, auto: []Model{model},
		keys: map[int64][]Key{1: {customKey(1, upstream.URL)}}}}
	svc := textgapService(store)
	res := svc.MCP(context.Background(),
		[]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if res.Status != 200 || !strings.Contains(string(res.Body), "ask_freellmapi") {
		t.Fatalf("list %d %s", res.Status, res.Body)
	}
	res = svc.MCP(context.Background(),
		[]byte(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"ask_freellmapi","arguments":{"prompt":"hi"}}}`))
	if res.Status != 200 || !strings.Contains(string(res.Body), "desde mcp") {
		t.Fatalf("call %d %s", res.Status, res.Body)
	}
}

func TestStreamThinkSplitAndToolIndex(t *testing.T) {
	transform := &sseTransform{}
	chunk := &chatChunk{Text: "<thi"}
	transform.splitThink(chunk)
	if chunk.Text != "" {
		t.Fatalf("partial think leaked %q", chunk.Text)
	}
	chunk = &chatChunk{Text: "nk>razono</think>respuesta"}
	transform.splitThink(chunk)
	if chunk.Reasoning != "razono" || chunk.Text != "respuesta" {
		t.Fatalf("split %+v", chunk)
	}
	chunk = &chatChunk{ToolDeltas: []chatToolCall{
		{ID: "a", Name: "f"}, {ID: "b", Name: "g"}, {ID: "a", Args: "{}"},
	}}
	transform.splitThink(chunk)
	if chunk.ToolDeltas[0].Index == chunk.ToolDeltas[1].Index ||
		chunk.ToolDeltas[2].Index != chunk.ToolDeltas[0].Index {
		t.Fatalf("indexes %+v", chunk.ToolDeltas)
	}
}

func TestEmptyStreamFailsOver(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if r.Header.Get("Authorization") == "Bearer <redacted>" {
			io.WriteString(w, "data: [DONE]\n\n")
			return
		}
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"vivo\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer upstream.Close()
	model := Model{DBID: 1, Platform: "custom", ModelID: "m"}
	store := &textgapStore{fakeStore: &fakeStore{models: []Model{model},
		keys: map[int64][]Key{1: {customKey(1, upstream.URL), customKey(2, upstream.URL)}}}}
	res := textgapService(store).Chat(context.Background(),
		[]byte(`{"model":"m","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	if res.Status != 200 || res.Stream == nil {
		t.Fatalf("status %d %s", res.Status, res.Body)
	}
	var out strings.Builder
	_, _, _ = CopyStream(res.Stream, &out)
	res.Stream.Close()
	if !strings.Contains(out.String(), "vivo") {
		t.Fatalf("out %q", out.String())
	}
}

func TestUnifiedCapSetting(t *testing.T) {
	var got map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&got)
		io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}]}`)
	}))
	defer upstream.Close()
	model := Model{DBID: 1, Platform: "custom", ModelID: "m"}
	store := &textgapStore{
		fakeStore: &fakeStore{models: []Model{model},
			keys: map[int64][]Key{1: {customKey(1, upstream.URL)}}},
		settings: map[string]string{"unified_max_tokens": "1000"},
	}
	res := textgapService(store).Chat(context.Background(),
		[]byte(`{"model":"m","max_tokens":128000,"messages":[{"role":"user","content":"hi"}]}`))
	if res.Status != 200 || got["max_tokens"] != float64(1000) {
		t.Fatalf("status %d max %v", res.Status, got["max_tokens"])
	}
}

// TestAutoContextAdvertised is the "Context compacted" regression:
// auto/fusion/claude aliases and the catalog must advertise a
// context_length (raw/1.25, upper median for auto), or a harness
// assumes a small default and compacts early on a 1M model.
func TestAutoContextAdvertised(t *testing.T) {
	big := Model{DBID: 1, Platform: "tokenharbor", ModelID: "deepseek-v4.1-flash:free",
		DisplayName: "DeepSeek V4.1 Flash", ContextWindow: 1048576, SupportsTools: true, IntelligenceRank: 18}
	mid := Model{DBID: 2, Platform: "tokenharbor", ModelID: "mimo-v2.6-flash:free",
		DisplayName: "MiMo V2.6 Flash", ContextWindow: 1048576, SupportsTools: true, IntelligenceRank: 21}
	small := Model{DBID: 3, Platform: "groq", ModelID: "llama-small",
		DisplayName: "Small", ContextWindow: 131072, SupportsTools: true, IntelligenceRank: 30}
	store := &textgapStore{fakeStore: &fakeStore{models: []Model{big, mid, small}}}
	body, err := textgapService(store).ModelsBody(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Data []map[string]any `json:"data"`
	}
	if json.Unmarshal(body, &parsed) != nil {
		t.Fatalf("body %s", body)
	}
	byID := map[string]map[string]any{}
	for _, entry := range parsed.Data {
		byID[entry["id"].(string)] = entry
	}
	// 1048576/1.25 = 838860 (advertised), median of the three.
	for _, id := range []string{"auto", "fusion", "claude-sonnet-4-5", "deepseek-v4.1-flash:free"} {
		entry := byID[id]
		if entry == nil || entry["context_length"] != float64(838860) {
			t.Fatalf("%s context %v body %s", id, entry, body)
		}
	}
	if byID["auto"]["max_context_window"] != float64(838860) {
		t.Fatalf("auto max %v", byID["auto"])
	}
	if byID["llama-small"]["context_length"] != float64(104857) {
		t.Fatalf("small context %v", byID["llama-small"])
	}
	res := textgapService(store).ModelRetrieve(context.Background(), "auto")
	if res.Status != 200 || !strings.Contains(string(res.Body), `"context_length":838860`) {
		t.Fatalf("retrieve auto %d %s", res.Status, res.Body)
	}
}

// TestMaxTokensClampPerModel: a client asking far beyond the
// served model's ceiling is clamped per hop — provider/model
// config, builtin TokenHarbor cap, context budget — and failover
// to a model with a smaller cap clamps to that model's cap.
func TestMaxTokensClampPerModel(t *testing.T) {
	var seen []map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		seen = append(seen, body)
		if strings.HasPrefix(r.URL.Path, "/a/") && body["max_tokens"] != float64(32000) {
			w.WriteHeader(429)
			io.WriteString(w, `{"error":{"message":"rate limited"}}`)
			return
		}
		io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}]}`)
	}))
	defer upstream.Close()
	a := Model{DBID: 1, Platform: "tokenharbor", ModelID: "deepseek-v4.1-flash:free", ContextWindow: 1048576}
	b := Model{DBID: 2, Platform: "custom", ModelID: "small-out", ContextWindow: 200000}
	store := &textgapStore{
		fakeStore: &fakeStore{models: []Model{a, b}, auto: []Model{a, b},
			keys: map[int64][]Key{1: {customKey(1, upstream.URL+"/a")}, 2: {customKey(2, upstream.URL+"/b")}}},
		settings: map[string]string{
			"gollm_max_tokens_config": `{"custom/small-out":{"cap":4096}}`,
		},
	}
	res := textgapService(store).Chat(context.Background(),
		[]byte(`{"model":"auto","max_tokens":999999,"messages":[{"role":"user","content":"hi"}]}`))
	if res.Status != 200 || len(seen) != 12 { // 429: 10 reintentos, luego failover
		t.Fatalf("status %d seen %d %s", res.Status, len(seen), res.Body)
	}
	if seen[0]["max_tokens"] != float64(128000) {
		t.Fatalf("tokenharbor hop max %v, want builtin cap 128000", seen[0]["max_tokens"])
	}
	if seen[11]["max_tokens"] != float64(4096) {
		t.Fatalf("failover hop max %v, want model cap 4096", seen[11]["max_tokens"])
	}
	// No max_tokens from the client: TokenHarbor default 32000,
	// like the gateway itself; a model with no default anywhere
	// gets no injected field.
	seen = nil
	res = textgapService(store).Chat(context.Background(),
		[]byte(`{"model":"deepseek-v4.1-flash:free","messages":[{"role":"user","content":"hi"}]}`))
	if res.Status != 200 || len(seen) != 1 || seen[0]["max_tokens"] != float64(32000) {
		t.Fatalf("default status %d seen %v", res.Status, seen)
	}
	// Learned ceiling: parse the original's phrasing correctly.
	if got := parseOutputCeiling("max_tokens (128000) exceeds model's maximum output tokens (65536) for model x"); got != 65536 {
		t.Fatalf("ceiling %d", got)
	}
	if got := parseOutputCeiling("`max_tokens` must be less than or equal to `65536`, the maximum value for `max_tokens`"); got != 65536 {
		t.Fatalf("ceiling groq %d", got)
	}
	if got := parseOutputCeiling("context length exceeded: 200000 tokens"); got != 0 {
		t.Fatalf("ceiling false positive %d", got)
	}
}
