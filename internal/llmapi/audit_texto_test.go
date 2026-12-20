package llmapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// 402 (out of credits) must fail over to the next key and bench
// the empty one, not kill the request.
func TestFailoverOn402BenchesKey(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer key-1" {
			w.WriteHeader(402)
			io.WriteString(w, `{"error":{"message":"out of credits"}}`)
			return
		}
		io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}))
	defer upstream.Close()
	model := Model{DBID: 1, Platform: "custom", ModelID: "m"}
	store := &fakeStore{models: []Model{model},
		keys: map[int64][]Key{1: {customKey(1, upstream.URL), customKey(2, upstream.URL)}}}
	res := testService(store).Chat(context.Background(), []byte(`{"model":"m","messages":[]}`))
	if res.Status != 200 || store.cooldowns != 1 {
		t.Fatalf("status %d cooldowns %d body %s", res.Status, store.cooldowns, res.Body)
	}
}

// A dead key (401) is benched so it is not retried every request.
func TestAuthFailureBenchesKey(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(401)
		io.WriteString(w, `{"error":{"message":"invalid key"}}`)
	}))
	defer upstream.Close()
	model := Model{DBID: 1, Platform: "custom", ModelID: "m"}
	store := &fakeStore{models: []Model{model},
		keys: map[int64][]Key{1: {customKey(1, upstream.URL)}}}
	res := testService(store).Chat(context.Background(), []byte(`{"model":"m","messages":[]}`))
	// §55: key inválida se devuelve como 401 key_invalida, no 502.
	if res.Status != 401 || store.cooldowns != 1 ||
		!strings.Contains(string(res.Body), ClaseKeyInvalida) {
		t.Fatalf("status %d cooldowns %d body %s", res.Status, store.cooldowns, res.Body)
	}
	if !strings.Contains(string(res.Body), `"param":null`) {
		t.Fatalf("error sin param null: %s", res.Body)
	}
}

// A hung non-streaming provider times out per attempt and fails
// over instead of eating the whole route budget.
func TestChatTimeoutFailsOver(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer key-1" {
			time.Sleep(2 * time.Second) // hung provider; client must time out first
			return
		}
		io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}]}`)
	}))
	defer upstream.Close()
	model := Model{DBID: 1, Platform: "custom", ModelID: "m"}
	store := &fakeStore{models: []Model{model},
		keys: map[int64][]Key{1: {customKey(1, upstream.URL), customKey(2, upstream.URL)}}}
	svc := testService(store)
	svc.ChatTimeout = 150 * time.Millisecond
	start := time.Now()
	res := svc.Chat(context.Background(), []byte(`{"model":"m","messages":[]}`))
	if res.Status != 200 || time.Since(start) > 5*time.Second {
		t.Fatalf("status %d elapsed %s body %s", res.Status, time.Since(start), res.Body)
	}
}

// A stream that goes silent mid-answer is cut by the stall
// watchdog and recorded as error, not as a short success.
func TestStreamStallIsError(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl := w.(http.Flusher)
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ho\"}}]}\n\n")
		fl.Flush()
		<-r.Context().Done()
	}))
	defer upstream.Close()
	model := Model{DBID: 1, Platform: "custom", ModelID: "m"}
	store := &fakeStore{models: []Model{model},
		keys: map[int64][]Key{1: {customKey(1, upstream.URL)}}}
	svc := testService(store)
	svc.StreamStallTimeout = 150 * time.Millisecond
	res := svc.Chat(context.Background(), []byte(`{"model":"m","stream":true,"messages":[]}`))
	if res.Stream == nil {
		t.Fatalf("status %d body %s", res.Status, res.Body)
	}
	var out strings.Builder
	in, outTok, err := CopyStream(res.Stream, &out)
	res.Stream.Close()
	res.Finish(in, outTok, err)
	if err == nil || len(store.attempts) != 1 || store.attempts[0].Status != "error" {
		t.Fatalf("err %v attempts %+v", err, store.attempts)
	}
}

// Client disconnect records canceled, without model penalty path.
func TestClientDisconnectRecordsCanceled(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ho\"}}]}\n\n")
		io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()
	model := Model{DBID: 1, Platform: "custom", ModelID: "m"}
	store := &fakeStore{models: []Model{model},
		keys: map[int64][]Key{1: {customKey(1, upstream.URL)}}}
	res := testService(store).Chat(context.Background(), []byte(`{"model":"m","stream":true,"messages":[]}`))
	in, outTok, err := CopyStream(res.Stream, failWriter{})
	res.Stream.Close()
	res.Finish(in, outTok, err)
	if err == nil || len(store.attempts) != 1 || store.attempts[0].Status != "canceled" {
		t.Fatalf("err %v attempts %+v", err, store.attempts)
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, fmt.Errorf("broken pipe") }

// Mid-stream provider error chunk: Messages emits an error event
// and Responses response.failed, never a clean completion.
func TestMidStreamErrorChunkSurfaces(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ho\"}}]}\n\n")
		io.WriteString(w, "data: {\"error\":{\"message\":\"provider exploded\"}}\n\n")
	}))
	defer upstream.Close()
	model := Model{DBID: 1, Platform: "custom", ModelID: "m"}
	newSvc := func() (*Service, *fakeStore) {
		store := &fakeStore{models: []Model{model},
			keys: map[int64][]Key{1: {customKey(1, upstream.URL)}}}
		return testService(store), store
	}
	svc, store := newSvc()
	res := svc.Messages(context.Background(),
		[]byte(`{"model":"m","max_tokens":10,"stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	body, _ := io.ReadAll(res.Stream)
	res.Stream.Close()
	if !strings.Contains(string(body), "event: error") || strings.Contains(string(body), "message_stop") {
		t.Fatalf("messages stream: %s", body)
	}
	_ = store
	svc2, _ := newSvc()
	res2 := svc2.Responses(context.Background(),
		[]byte(`{"model":"m","stream":true,"input":"hi"}`))
	body2, _ := io.ReadAll(res2.Stream)
	res2.Stream.Close()
	if !strings.Contains(string(body2), "response.failed") || strings.Contains(string(body2), "response.completed") {
		t.Fatalf("responses stream: %s", body2)
	}
}

// Anthropic tool_result is_error reaches the model as text;
// max_tokens<=0 and out-of-range temperature are 400.
func TestMessagesToolErrorAndValidation(t *testing.T) {
	var req messagesRequest
	raw := []byte(`{"model":"m","max_tokens":10,"messages":[
		{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"f","input":{}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","is_error":true,"content":"boom"}]}]}`)
	if err := json.Unmarshal(raw, &req); err != nil {
		t.Fatal(err)
	}
	chatBody, _, failRes := messagesToChat(&req)
	if failRes != nil || !strings.Contains(string(chatBody), "[tool error] boom") {
		t.Fatalf("chatBody %s fail %+v", chatBody, failRes)
	}
	for _, bad := range []string{
		`{"model":"m","max_tokens":0,"messages":[{"role":"user","content":"hi"}]}`,
		`{"model":"m","max_tokens":10,"temperature":1.5,"messages":[{"role":"user","content":"hi"}]}`,
	} {
		var r2 messagesRequest
		_ = json.Unmarshal([]byte(bad), &r2)
		if _, _, fr := messagesToChat(&r2); fr == nil || fr.Status != 400 {
			t.Fatalf("bad %s -> %+v", bad, fr)
		}
	}
}

// Parallel tool deltas in Messages stream are sequential blocks:
// every content_block_start is closed before the next starts, and
// a late tool name is waited for.
func TestMessagesStreamSequentialToolBlocks(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		// tool 0: fragment without name, then name+args; tool 1 interleaved
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"a\",\"function\":{\"arguments\":\"\"}}]}}]}\n\n")
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"name\":\"fa\",\"arguments\":\"{}\"}}]}}]}\n\n")
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":1,\"id\":\"b\",\"function\":{\"name\":\"fb\",\"arguments\":\"{}\"}}]}}]}\n\n")
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n")
		io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()
	model := Model{DBID: 1, Platform: "custom", ModelID: "m"}
	store := &fakeStore{models: []Model{model},
		keys: map[int64][]Key{1: {customKey(1, upstream.URL)}}}
	res := testService(store).Messages(context.Background(),
		[]byte(`{"model":"m","max_tokens":10,"stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	body, _ := io.ReadAll(res.Stream)
	res.Stream.Close()
	s := string(body)
	if !strings.Contains(s, `"name":"fa"`) || !strings.Contains(s, `"name":"fb"`) {
		t.Fatalf("names missing: %s", s)
	}
	open := 0
	for _, line := range strings.Split(s, "\n") {
		if strings.Contains(line, `"type":"content_block_start"`) {
			open++
			if open > 1 {
				t.Fatalf("bloques entrelazados: %s", s)
			}
		}
		if strings.Contains(line, `"type":"content_block_stop"`) {
			open--
		}
	}
	if open != 0 {
		t.Fatalf("bloques sin cerrar (%d): %s", open, s)
	}
}

// Consecutive Responses function_call items group into one
// assistant message with parallel tool_calls.
func TestResponsesGroupsParallelCalls(t *testing.T) {
	var req responsesRequest
	raw := []byte(`{"model":"m","input":[
		{"type":"function_call","call_id":"c1","name":"f","arguments":"{}"},
		{"type":"function_call","call_id":"c2","name":"g","arguments":"{}"},
		{"type":"function_call_output","call_id":"c1","output":"1"},
		{"type":"function_call_output","call_id":"c2","output":"2"}]}`)
	if err := json.Unmarshal(raw, &req); err != nil {
		t.Fatal(err)
	}
	chatBody, failRes := responsesToChat(&req)
	if failRes != nil {
		t.Fatalf("fail %+v", failRes)
	}
	var chat struct {
		Messages []struct {
			Role      string `json:"role"`
			ToolCalls []any  `json:"tool_calls"`
		} `json:"messages"`
	}
	_ = json.Unmarshal(chatBody, &chat)
	if len(chat.Messages) != 3 || len(chat.Messages[0].ToolCalls) != 2 {
		t.Fatalf("messages %+v body %s", chat.Messages, chatBody)
	}
}

// Embeddings: a provider ignoring dimensions must not silently
// return the wrong width.
func TestEmbeddingsDimensionsMismatchFails(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"data":[{"index":0,"embedding":[0.1,0.2,0.3]}],"usage":{"prompt_tokens":1}}`)
	}))
	defer upstream.Close()
	store := &surfaceStore{
		fakeStore: &fakeStore{keys: map[int64][]Key{5: {customKey(1, upstream.URL)}}},
		catalog: []EmbeddingModel{{DBID: 5, Family: "fam", Platform: "custom",
			ModelID: "emb", Dimensions: 3, Enabled: true}},
	}
	res := surfaceService(store).Embeddings(context.Background(),
		[]byte(`{"model":"fam","input":"hola","dimensions":2}`))
	if res.Status == 200 {
		t.Fatalf("dimensions ignoradas en silencio: %s", res.Body)
	}
}
