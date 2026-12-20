package llmapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.laravel.com/web"
)

// surfaceStore extends the chat fake with the embeddings catalog
// and quota hooks.
type surfaceStore struct {
	*fakeStore
	catalog      []EmbeddingModel
	defaultFam   string
	quotaBlocked bool
	quotaSeen    []string
	usage        int
}

func (f *surfaceStore) EmbeddingCatalog(context.Context) ([]EmbeddingModel, error) {
	return f.catalog, nil
}
func (f *surfaceStore) DefaultEmbeddingFamily(context.Context) (string, error) {
	return f.defaultFam, nil
}
func (f *surfaceStore) CheckQuota(_ context.Context, model Model, _ Key, _ int64, _ time.Time) (QuotaVerdict, error) {
	f.quotaSeen = append(f.quotaSeen, model.ModelID)
	if f.quotaBlocked {
		return QuotaVerdict{Allowed: false, Reason: "rpm_limit", Message: "cuota alcanzada", RetryAfterSec: 42}, nil
	}
	return QuotaVerdict{Allowed: true}, nil
}
func (f *surfaceStore) RecordUsage(context.Context, Model, Key, int64, time.Time) { f.usage++ }

func surfaceService(store Store) *Service {
	return &Service{
		Store: store,
		Decrypt: func(encrypted, iv, tag string) (string, error) {
			return encrypted, nil
		},
	}
}

func embeddingMock(t *testing.T, status int, calls *int) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*calls++
		if status != 200 {
			w.WriteHeader(status)
			io.WriteString(w, `{"error":{"message":"boom"}}`)
			return
		}
		var body struct {
			Input []string `json:"input"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		data := make([]map[string]any, len(body.Input))
		for i := range body.Input {
			data[i] = map[string]any{"object": "embedding", "index": i, "embedding": []float64{0.1, 0.2, 0.3}}
		}
		json.NewEncoder(w).Encode(map[string]any{
			"object": "list", "data": data,
			"usage": map[string]any{"prompt_tokens": 5, "total_tokens": 5},
		})
	}))
}

func TestEmbeddingsFailoverWithinFamilyOnly(t *testing.T) {
	failCalls, okCalls, otherCalls := 0, 0, 0
	failSrv := embeddingMock(t, 500, &failCalls)
	defer failSrv.Close()
	okSrv := embeddingMock(t, 200, &okCalls)
	defer okSrv.Close()
	otherSrv := embeddingMock(t, 200, &otherCalls)
	defer otherSrv.Close()

	store := &surfaceStore{
		fakeStore: &fakeStore{keys: map[int64][]Key{
			1: {customKey(1, failSrv.URL+"/v1")},
			2: {customKey(2, okSrv.URL+"/v1")},
			3: {customKey(3, otherSrv.URL+"/v1")},
		}},
		catalog: []EmbeddingModel{
			{DBID: 1, Family: "fam-a", Platform: "custom", ModelID: "m-a", Dimensions: 3, Priority: 1, Enabled: true},
			{DBID: 2, Family: "fam-a", Platform: "openrouter", ModelID: "m-a-or", Dimensions: 3, Priority: 2, Enabled: true},
			{DBID: 3, Family: "fam-b", Platform: "custom", ModelID: "m-b", Dimensions: 3, Priority: 1, Enabled: true},
		},
		defaultFam: "fam-a",
	}
	// The openrouter row's key carries a base_url override to the mock.
	store.keys[2][0].Platform = "openrouter"

	res := surfaceService(store).Embeddings(context.Background(),
		[]byte(`{"model":"fam-a","input":["hola","mundo"]}`))
	if res.Status != 200 {
		t.Fatalf("status %d body %s", res.Status, res.Body)
	}
	var parsed struct {
		Model    string `json:"model"`
		Provider string `json:"provider"`
		Data     []struct {
			Index     int       `json:"index"`
			Embedding []float64 `json:"embedding"`
		} `json:"data"`
		Usage struct {
			PromptTokens int64 `json:"prompt_tokens"`
			TotalTokens  int64 `json:"total_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(res.Body, &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed.Model != "fam-a" || parsed.Provider != "openrouter" || len(parsed.Data) != 2 ||
		len(parsed.Data[0].Embedding) != 3 || parsed.Usage.PromptTokens != 5 || parsed.Usage.TotalTokens != 5 {
		t.Fatalf("parsed %+v", parsed)
	}
	if failCalls != 1 || okCalls != 1 || otherCalls != 0 {
		t.Fatalf("calls fail=%d ok=%d other-family=%d", failCalls, okCalls, otherCalls)
	}
	if len(store.attempts) != 2 {
		t.Fatalf("attempts %+v", store.attempts)
	}
	for _, a := range store.attempts {
		if a.RequestType != "embedding" {
			t.Fatalf("attempt request_type %q", a.RequestType)
		}
	}
	if store.attempts[0].Status != "error" || store.attempts[1].Status != "success" ||
		store.attempts[1].InputTokens != 5 {
		t.Fatalf("attempts %+v", store.attempts)
	}
}

func TestEmbeddingsNeverMixesFamilies(t *testing.T) {
	failCalls, otherCalls := 0, 0
	failSrv := embeddingMock(t, 429, &failCalls)
	defer failSrv.Close()
	otherSrv := embeddingMock(t, 200, &otherCalls)
	defer otherSrv.Close()
	store := &surfaceStore{
		fakeStore: &fakeStore{keys: map[int64][]Key{
			1: {customKey(1, failSrv.URL)},
			2: {customKey(2, otherSrv.URL)},
		}},
		catalog: []EmbeddingModel{
			{DBID: 1, Family: "fam-a", Platform: "custom", ModelID: "m-a", Dimensions: 3, Priority: 1, Enabled: true},
			{DBID: 2, Family: "fam-b", Platform: "custom", ModelID: "m-b", Dimensions: 3, Priority: 1, Enabled: true},
		},
	}
	res := surfaceService(store).Embeddings(context.Background(),
		[]byte(`{"model":"m-a","input":"hola"}`))
	if res.Status != 502 {
		t.Fatalf("status %d body %s", res.Status, res.Body)
	}
	if otherCalls != 0 {
		t.Fatalf("other family was tried %d times", otherCalls)
	}
	if store.cooldowns != 1 {
		t.Fatalf("cooldowns %d, want 1 after upstream 429", store.cooldowns)
	}
}

func TestEmbeddingsAutoDefaultAndBase64(t *testing.T) {
	calls := 0
	srv := embeddingMock(t, 200, &calls)
	defer srv.Close()
	store := &surfaceStore{
		fakeStore: &fakeStore{keys: map[int64][]Key{1: {customKey(1, srv.URL)}}},
		catalog: []EmbeddingModel{
			{DBID: 1, Family: "def-fam", Platform: "custom", ModelID: "m", Dimensions: 3, Priority: 1, Enabled: true},
		},
		defaultFam: "def-fam",
	}
	svc := surfaceService(store)
	res := svc.Embeddings(context.Background(), []byte(`{"input":"hola","encoding_format":"base64"}`))
	if res.Status != 200 {
		t.Fatalf("status %d body %s", res.Status, res.Body)
	}
	var parsed struct {
		Model string `json:"model"`
		Data  []struct {
			Embedding string `json:"embedding"`
		} `json:"data"`
	}
	json.Unmarshal(res.Body, &parsed)
	raw, err := base64.StdEncoding.DecodeString(parsed.Data[0].Embedding)
	if parsed.Model != "def-fam" || err != nil || len(raw) != 12 {
		t.Fatalf("model %q base64 %q err %v", parsed.Model, parsed.Data[0].Embedding, err)
	}
	if res := svc.Embeddings(context.Background(), []byte(`{"model":"nope","input":"x"}`)); res.Status != 400 ||
		!strings.Contains(string(res.Body), `"invalid_request_error"`) {
		t.Fatalf("unknown: %d %s", res.Status, res.Body)
	}
	if res := svc.Embeddings(context.Background(), []byte(`{"model":"def-fam","input":[]}`)); res.Status != 400 {
		t.Fatalf("empty input: %d", res.Status)
	}
	store.keys = map[int64][]Key{}
	if res := svc.Embeddings(context.Background(), []byte(`{"model":"def-fam","input":"x"}`)); res.Status != 503 {
		t.Fatalf("no key: %d %s", res.Status, res.Body)
	}
}

func TestEmbeddingsQuotaNamespacedLedger(t *testing.T) {
	calls := 0
	srv := embeddingMock(t, 200, &calls)
	defer srv.Close()
	store := &surfaceStore{
		fakeStore: &fakeStore{keys: map[int64][]Key{1: {customKey(1, srv.URL)}}},
		catalog: []EmbeddingModel{
			{DBID: 1, Family: "fam", Platform: "custom", ModelID: "m", Dimensions: 3, Priority: 1, Enabled: true},
		},
		quotaBlocked: true,
	}
	res := surfaceService(store).Embeddings(context.Background(), []byte(`{"model":"fam","input":"hola"}`))
	if res.Status != 429 || res.RetryAfterSec != 42 || calls != 0 {
		t.Fatalf("status %d retry %d calls %d body %s", res.Status, res.RetryAfterSec, calls, res.Body)
	}
	if len(store.quotaSeen) != 1 || store.quotaSeen[0] != "embedding:m" {
		t.Fatalf("quota ledger ids %v", store.quotaSeen)
	}
}

func chatMockCapture(t *testing.T, response string, captured *map[string]any) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if captured != nil {
			json.NewDecoder(r.Body).Decode(captured)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, response)
	}))
}

func TestResponsesTextToolsAndMapping(t *testing.T) {
	var captured map[string]any
	upstream := chatMockCapture(t,
		`{"id":"x","model":"local","choices":[{"message":{"role":"assistant","content":"hola","tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"CDMX\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":10,"completion_tokens":4}}`,
		&captured)
	defer upstream.Close()
	model := Model{DBID: 1, Platform: "custom", ModelID: "local"}
	store := &fakeStore{models: []Model{model}, keys: map[int64][]Key{1: {customKey(1, upstream.URL)}}}
	res := surfaceService(store).Responses(context.Background(), []byte(`{
		"model":"local","instructions":"sé breve",
		"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"clima?"}]},
		         {"type":"function_call_output","call_id":"call_0","output":"soleado"}],
		"tools":[{"type":"function","name":"get_weather","description":"clima","parameters":{"type":"object","properties":{"city":{"type":"string"}}}}],
		"max_output_tokens":100,"temperature":0.5}`))
	if res.Status != 200 {
		t.Fatalf("status %d body %s", res.Status, res.Body)
	}
	// Upstream saw the translated chat request.
	messages, _ := captured["messages"].([]any)
	if len(messages) != 3 {
		t.Fatalf("upstream messages %v", captured["messages"])
	}
	first, _ := messages[0].(map[string]any)
	if first["role"] != "system" || first["content"] != "sé breve" {
		t.Fatalf("instructions not mapped: %v", first)
	}
	third, _ := messages[2].(map[string]any)
	if third["role"] != "tool" || third["tool_call_id"] != "call_0" {
		t.Fatalf("function_call_output not mapped: %v", third)
	}
	if captured["max_tokens"] != float64(100) {
		t.Fatalf("max_output_tokens not mapped: %v", captured["max_tokens"])
	}
	tools, _ := captured["tools"].([]any)
	tool0, _ := tools[0].(map[string]any)
	fn, _ := tool0["function"].(map[string]any)
	if fn["name"] != "get_weather" {
		t.Fatalf("tool not mapped: %v", tool0)
	}
	// Client sees a Responses object.
	var parsed struct {
		Object     string `json:"object"`
		Status     string `json:"status"`
		Model      string `json:"model"`
		OutputText string `json:"output_text"`
		Output     []struct {
			Type      string `json:"type"`
			CallID    string `json:"call_id"`
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"output"`
		Usage struct {
			InputTokens  int64 `json:"input_tokens"`
			OutputTokens int64 `json:"output_tokens"`
			TotalTokens  int64 `json:"total_tokens"`
		} `json:"usage"`
	}
	json.Unmarshal(res.Body, &parsed)
	if parsed.Object != "response" || parsed.Status != "completed" || parsed.Model != "local" ||
		parsed.OutputText != "hola" || len(parsed.Output) != 2 ||
		parsed.Output[1].Type != "function_call" || parsed.Output[1].CallID != "call_1" ||
		parsed.Usage.InputTokens != 10 || parsed.Usage.TotalTokens != 14 {
		t.Fatalf("parsed %+v body %s", parsed, res.Body)
	}
}

func TestResponsesStreamEvents(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ho\"}}]}\n\n")
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"la\",\"tool_calls\":[{\"index\":0,\"id\":\"call_9\",\"function\":{\"name\":\"f\",\"arguments\":\"{\\\"a\\\":\"}}]}}]}\n\n")
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"1}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n")
		io.WriteString(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":7,\"completion_tokens\":3}}\n\n")
		io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()
	model := Model{DBID: 1, Platform: "custom", ModelID: "local"}
	store := &fakeStore{models: []Model{model}, keys: map[int64][]Key{1: {customKey(1, upstream.URL)}}}
	res := surfaceService(store).Responses(context.Background(),
		[]byte(`{"model":"local","input":"hola","stream":true}`))
	if res.Status != 200 || res.Stream == nil {
		t.Fatalf("status %d body %s", res.Status, res.Body)
	}
	var out strings.Builder
	in, outTok, err := CopyStream(res.Stream, &out)
	res.Stream.Close()
	res.Finish(in, outTok, err)
	body := out.String()
	for _, want := range []string{
		"event: response.created", "event: response.in_progress",
		"event: response.output_item.added", "event: response.content_part.added",
		"event: response.output_text.delta", `"delta":"ho"`,
		"event: response.function_call_arguments.delta",
		"event: response.output_text.done", "event: response.content_part.done",
		"event: response.function_call_arguments.done", `"arguments":"{\"a\":1}"`,
		"event: response.completed", `"output_text":"hola"`, `"sequence_number":0`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("stream missing %q\n%s", want, body)
		}
	}
	if len(store.attempts) != 1 || store.attempts[0].InputTokens != 7 || store.attempts[0].OutputTokens != 3 {
		t.Fatalf("attempts %+v", store.attempts)
	}
}

func TestResponsesUnsupportedClearErrors(t *testing.T) {
	store := &fakeStore{models: []Model{{DBID: 1, Platform: "custom", ModelID: "local"}}}
	svc := surfaceService(store)
	cases := []string{
		`{"model":"local","input":"x","previous_response_id":"resp_1"}`,
		`{"model":"local","input":"x","tools":[{"type":"file_search"}]}`,
		`{"model":"local","input":[{"type":"computer_call"}]}`,
		`{"input":"x"}`,
	}
	for _, body := range cases {
		res := svc.Responses(context.Background(), []byte(body))
		if res.Status != 400 || !strings.Contains(string(res.Body), `"invalid_request_error"`) {
			t.Fatalf("%s -> %d %s", body, res.Status, res.Body)
		}
	}
}

func TestMessagesTextToolAndModelMap(t *testing.T) {
	var captured map[string]any
	upstream := chatMockCapture(t,
		`{"id":"x","model":"local","choices":[{"message":{"role":"assistant","content":"voy","tool_calls":[{"id":"toolu_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"CDMX\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":12,"completion_tokens":6}}`,
		&captured)
	defer upstream.Close()
	model := Model{DBID: 1, Platform: "custom", ModelID: "local", Vision: true}
	store := &fakeStore{models: []Model{model}, auto: []Model{model},
		keys: map[int64][]Key{1: {customKey(1, upstream.URL)}}}
	res := surfaceService(store).Messages(context.Background(), []byte(`{
		"model":"claude-sonnet-4-5","max_tokens":200,
		"system":[{"type":"text","text":"sé breve"}],
		"messages":[
			{"role":"user","content":[{"type":"text","text":"clima?"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"aGk="}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_0","content":"soleado"}]}
		],
		"tools":[{"name":"get_weather","description":"clima","input_schema":{"type":"object","properties":{"city":{"type":"string"}}}}],
		"tool_choice":{"type":"any"}}`))
	if res.Status != 200 {
		t.Fatalf("status %d body %s", res.Status, res.Body)
	}
	messages, _ := captured["messages"].([]any)
	if len(messages) != 3 {
		t.Fatalf("upstream messages %v", captured["messages"])
	}
	if captured["model"] != "local" || captured["max_tokens"] != float64(200) ||
		captured["tool_choice"] != "required" {
		t.Fatalf("captured model/max/tool_choice: %v %v %v", captured["model"], captured["max_tokens"], captured["tool_choice"])
	}
	user, _ := messages[1].(map[string]any)
	parts, _ := user["content"].([]any)
	if len(parts) != 2 {
		t.Fatalf("image part not mapped: %v", user)
	}
	imagePart, _ := parts[1].(map[string]any)
	imageURL, _ := imagePart["image_url"].(map[string]any)
	if imageURL["url"] != "data:image/png;base64,aGk=" {
		t.Fatalf("image url %v", imageURL)
	}
	var parsed struct {
		Type       string `json:"type"`
		Role       string `json:"role"`
		Model      string `json:"model"`
		StopReason string `json:"stop_reason"`
		Content    []struct {
			Type  string         `json:"type"`
			Text  string         `json:"text"`
			ID    string         `json:"id"`
			Name  string         `json:"name"`
			Input map[string]any `json:"input"`
		} `json:"content"`
		Usage struct {
			InputTokens  int64 `json:"input_tokens"`
			OutputTokens int64 `json:"output_tokens"`
		} `json:"usage"`
	}
	json.Unmarshal(res.Body, &parsed)
	if parsed.Type != "message" || parsed.Role != "assistant" || parsed.Model != "local" ||
		parsed.StopReason != "tool_use" || len(parsed.Content) != 2 ||
		parsed.Content[1].Type != "tool_use" || parsed.Content[1].Input["city"] != "CDMX" ||
		parsed.Usage.InputTokens != 12 || parsed.Usage.OutputTokens != 6 {
		t.Fatalf("parsed %+v body %s", parsed, res.Body)
	}
	if store.attempts[0].RequestedModel != "auto" {
		t.Fatalf("claude-* should route to auto, requested %q", store.attempts[0].RequestedModel)
	}
}

func TestMessagesStreamEvents(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"pienso\"}}]}\n\n")
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hola\"}}]}\n\n")
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"toolu_9\",\"function\":{\"name\":\"f\",\"arguments\":\"{}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n")
		io.WriteString(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":9,\"completion_tokens\":5}}\n\n")
		io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()
	model := Model{DBID: 1, Platform: "custom", ModelID: "local"}
	store := &fakeStore{models: []Model{model}, keys: map[int64][]Key{1: {customKey(1, upstream.URL)}}}
	res := surfaceService(store).Messages(context.Background(),
		[]byte(`{"model":"local","max_tokens":100,"stream":true,"messages":[{"role":"user","content":"hola"}]}`))
	if res.Status != 200 || res.Stream == nil {
		t.Fatalf("status %d body %s", res.Status, res.Body)
	}
	var out strings.Builder
	in, outTok, err := CopyStream(res.Stream, &out)
	res.Stream.Close()
	res.Finish(in, outTok, err)
	body := out.String()
	for _, want := range []string{
		"event: message_start", `"type":"thinking"`, "thinking_delta",
		"text_delta", `"text":"hola"`, "input_json_delta",
		"event: content_block_stop", "event: message_delta",
		`"stop_reason":"tool_use"`, `"input_tokens":9`, "event: message_stop",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("stream missing %q\n%s", want, body)
		}
	}
	if len(store.attempts) != 1 || store.attempts[0].InputTokens != 9 || store.attempts[0].OutputTokens != 5 {
		t.Fatalf("attempts %+v", store.attempts)
	}
}

func TestMessagesErrorsCountTokensAndAuth(t *testing.T) {
	model := Model{DBID: 1, Platform: "custom", ModelID: "local", DisplayName: "Local"}
	store := &fakeStore{unified: "sk-real", models: []Model{model}}
	svc := surfaceService(store)

	res := svc.Messages(context.Background(),
		[]byte(`{"model":"no-existe","max_tokens":10,"messages":[{"role":"user","content":"hola"}]}`))
	if res.Status != 404 || !strings.Contains(string(res.Body), `"type":"error"`) ||
		!strings.Contains(string(res.Body), `"not_found_error"`) {
		t.Fatalf("unknown model: %d %s", res.Status, res.Body)
	}
	res = svc.Messages(context.Background(),
		[]byte(`{"model":"local","messages":[{"role":"user","content":[{"type":"document","source":{"type":"base64","data":"x"}}]}]}`))
	if res.Status != 400 || !strings.Contains(string(res.Body), `"invalid_request_error"`) {
		t.Fatalf("document block: %d %s", res.Status, res.Body)
	}
	res = svc.CountTokens([]byte(`{"model":"claude-sonnet-4-5","system":"hola","messages":[{"role":"user","content":"qué tal, cómo estás hoy"}]}`))
	var counted struct {
		InputTokens int64 `json:"input_tokens"`
	}
	json.Unmarshal(res.Body, &counted)
	if res.Status != 200 || counted.InputTokens <= 0 {
		t.Fatalf("count_tokens: %d %s", res.Status, res.Body)
	}
	if got := resolveMessagesModel("claude-opus-4-5"); got != "auto" {
		t.Fatalf("claude-opus -> %q", got)
	}
	if got := resolveMessagesModel("claude/local"); got != "local" {
		t.Fatalf("claude/local -> %q", got)
	}
	if got := resolveMessagesModel("auto:rapido"); got != "auto:rapido" {
		t.Fatalf("auto:rapido -> %q", got)
	}
	body, err := svc.AnthropicModelsBody(context.Background())
	if err != nil || !strings.Contains(string(body), `"claude-sonnet-4-5"`) ||
		!strings.Contains(string(body), `"has_more":false`) {
		t.Fatalf("anthropic models: %v %s", err, body)
	}

	// x-api-key auth: accepted for the Anthropic surface, not
	// required to also carry a bearer.
	req := httptest.NewRequest("POST", "/v1/messages", nil)
	req.Header.Set("x-api-key", "sk-real")
	_, ok, err := authorizeWith(svc, &web.Request{Request: req}, true)
	if err != nil || !ok {
		t.Fatalf("x-api-key auth: ok=%v err=%v", ok, err)
	}
	req2 := httptest.NewRequest("POST", "/v1/messages", nil)
	req2.Header.Set("x-api-key", "sk-wrong")
	_, ok, _ = authorizeWith(svc, &web.Request{Request: req2}, true)
	if ok {
		t.Fatal("wrong x-api-key authorized")
	}
	req3 := httptest.NewRequest("POST", "/v1/embeddings", nil)
	req3.Header.Set("x-api-key", "sk-real")
	_, ok, _ = authorizeWith(svc, &web.Request{Request: req3}, false)
	if ok {
		t.Fatal("x-api-key authorized on a bearer-only surface")
	}
}
