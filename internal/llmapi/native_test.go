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

// Google rides Gemini's OpenAI-compatible endpoint; a key-level
// base_url override points the same code at this mock, whose
// fixture mirrors that endpoint's chat + tool-call shape.
func TestGoogleChatToolsAndStream(t *testing.T) {
	var gotAuth, gotPath string
	var gotBody map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotPath = r.Header.Get("Authorization"), r.URL.Path
		json.NewDecoder(r.Body).Decode(&gotBody)
		if gotBody["stream"] == true {
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ho\"}}]}\n\n")
			io.WriteString(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":4,\"completion_tokens\":2}}\n\n")
			io.WriteString(w, "data: [DONE]\n\n")
			return
		}
		io.WriteString(w, `{"id":"chatcmpl-g","choices":[{"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"CDMX\"}"},"extra_content":{"google":{"thought_signature":"sig123"}}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`)
	}))
	defer upstream.Close()

	base := upstream.URL + "/v1beta/openai"
	model := Model{DBID: 1, Platform: "google", ModelID: "gemini-2.5-flash"}
	store := &fakeStore{models: []Model{model}, keys: map[int64][]Key{
		1: {{ID: 1, Platform: "google", EncryptedKey: "AIza-test", BaseURL: &base}},
	}}
	svc := testService(store)
	res := svc.Chat(context.Background(), []byte(`{"model":"gemini-2.5-flash","messages":[{"role":"user","content":"clima?"}],"tools":[{"type":"function","function":{"name":"get_weather","parameters":{"type":"object"}}}]}`))
	if res.Status != 200 || !strings.Contains(string(res.Body), "thought_signature") {
		t.Fatalf("status %d body %s", res.Status, res.Body)
	}
	if gotAuth != "Bearer AIza-test" || gotPath != "/v1beta/openai/chat/completions" {
		t.Fatalf("auth %q path %q", gotAuth, gotPath)
	}
	if gotBody["model"] != "gemini-2.5-flash" || gotBody["tools"] == nil {
		t.Fatalf("body %+v", gotBody)
	}
	if store.attempts[0].InputTokens != 10 || store.attempts[0].OutputTokens != 5 {
		t.Fatalf("attempt %+v", store.attempts[0])
	}

	res = svc.Chat(context.Background(), []byte(`{"model":"gemini-2.5-flash","stream":true,"messages":[]}`))
	if res.Status != 200 || res.Stream == nil {
		t.Fatalf("stream status %d", res.Status)
	}
	var out strings.Builder
	in, outTok, err := CopyStream(res.Stream, &out)
	res.Stream.Close()
	res.Finish(in, outTok, err)
	if err != nil || !strings.Contains(out.String(), "[DONE]") || in != 4 || outTok != 2 {
		t.Fatalf("err %v out %q usage %d/%d", err, out.String(), in, outTok)
	}
}

func TestGoogleBadKeyAnd429Failover(t *testing.T) {
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if strings.Contains(r.Header.Get("Authorization"), "bad") {
			w.WriteHeader(429)
			io.WriteString(w, `{"error":{"code":429,"message":"Resource exhausted","status":"RESOURCE_EXHAUSTED"}}`)
			return
		}
		io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}]}`)
	}))
	defer upstream.Close()
	base := upstream.URL
	model := Model{DBID: 1, Platform: "google", ModelID: "gemini-2.5-flash"}
	store := &fakeStore{models: []Model{model}, keys: map[int64][]Key{1: {
		{ID: 1, Platform: "google", EncryptedKey: "bad-key", BaseURL: &base},
		{ID: 2, Platform: "google", EncryptedKey: "good-key", BaseURL: &base},
	}}}
	res := testService(store).Chat(context.Background(), []byte(`{"model":"gemini-2.5-flash","messages":[]}`))
	if res.Status != 200 || calls != 12 || store.cooldowns != 1 { // 429: 10 reintentos misma key, luego la otra
		t.Fatalf("status %d calls %d cooldowns %d body %s", res.Status, calls, store.cooldowns, res.Body)
	}
	// Non-ASCII key never reaches the upstream.
	store.keys[1] = []Key{{ID: 3, Platform: "google", EncryptedKey: "AIza-\u2026", BaseURL: &base}}
	res = testService(store).Chat(context.Background(), []byte(`{"model":"gemini-2.5-flash","messages":[]}`))
	if res.Status != 502 || calls != 12 || !strings.Contains(string(res.Body), "non-ASCII") {
		t.Fatalf("ascii guard: status %d calls %d body %s", res.Status, calls, res.Body)
	}
}

// Cloudflare: key "account_id:api_token", only the token is Bearer,
// messages flatten, scalar content textifies (non-stream + stream).
func TestCloudflareChatNormalizeAndTextify(t *testing.T) {
	var gotAuth string
	var gotBody map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		json.NewDecoder(r.Body).Decode(&gotBody)
		if gotBody["stream"] == true {
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":2}}]}\n\n")
			io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":0}}]}\n\n")
			io.WriteString(w, "data: [DONE]\n\n")
			return
		}
		io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":2024}}],"usage":{"prompt_tokens":7,"completion_tokens":1}}`)
	}))
	defer upstream.Close()
	base := upstream.URL + "/client/v4/accounts/acct123/ai/v1"
	model := Model{DBID: 1, Platform: "cloudflare", ModelID: "@cf/meta/llama-3.3-70b-instruct-fp8-fast"}
	store := &fakeStore{models: []Model{model}, keys: map[int64][]Key{
		1: {{ID: 1, Platform: "cloudflare", EncryptedKey: "acct123:tok-abc", BaseURL: &base}},
	}}
	svc := testService(store)
	res := svc.Chat(context.Background(), []byte(`{"model":"@cf/meta/llama-3.3-70b-instruct-fp8-fast","messages":[{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"f","arguments":"{}"}}]},{"role":"user","content":[{"type":"text","text":"hola"},{"type":"text","text":"mundo"}]}]}`))
	if res.Status != 200 || !strings.Contains(string(res.Body), `"content":"2024"`) {
		t.Fatalf("status %d body %s", res.Status, res.Body)
	}
	if gotAuth != "Bearer tok-abc" {
		t.Fatalf("auth %q", gotAuth)
	}
	msgs, _ := gotBody["messages"].([]any)
	first, _ := msgs[0].(map[string]any)
	second, _ := msgs[1].(map[string]any)
	if first["content"] != "" || second["content"] != "hola\nmundo" {
		t.Fatalf("messages %+v", msgs)
	}
	if store.attempts[0].InputTokens != 7 {
		t.Fatalf("attempt %+v", store.attempts[0])
	}

	res = svc.Chat(context.Background(), []byte(`{"model":"@cf/meta/llama-3.3-70b-instruct-fp8-fast","stream":true,"messages":[]}`))
	var out strings.Builder
	in, outTok, err := CopyStream(res.Stream, &out)
	res.Stream.Close()
	res.Finish(in, outTok, err)
	if err != nil || !strings.Contains(out.String(), `"content":"2"`) || !strings.Contains(out.String(), `"content":"0"`) {
		t.Fatalf("stream err %v out %q", err, out.String())
	}
}

func TestCloudflareKeyFormatAndAccountURL(t *testing.T) {
	if _, _, err := parseCloudflareKey("sin-dos-puntos"); err == nil {
		t.Fatal("expected format error")
	}
	account, token, err := parseCloudflareKey("acct123:tok:con:colon")
	if err != nil || account != "acct123" || token != "tok:con:colon" {
		t.Fatalf("parse %q %q %v", account, token, err)
	}
	// Registry template scopes the URL by account.
	base := strings.Replace(Platforms["cloudflare"].BaseURL, "{account}", account, 1)
	if base != "https://api.cloudflare.com/client/v4/accounts/acct123/ai/v1" {
		t.Fatalf("base %q", base)
	}
	if Platforms["google"].BaseURL != "https://generativelanguage.googleapis.com/v1beta/openai" {
		t.Fatalf("google base %q", Platforms["google"].BaseURL)
	}
	// Malformed stored key fails over with a clear message, no call.
	model := Model{DBID: 1, Platform: "cloudflare", ModelID: "@cf/x"}
	store := &fakeStore{models: []Model{model}, keys: map[int64][]Key{
		1: {{ID: 1, Platform: "cloudflare", EncryptedKey: "solotoken"}},
	}}
	res := testService(store).Chat(context.Background(), []byte(`{"model":"@cf/x","messages":[]}`))
	if res.Status != 502 || !strings.Contains(string(res.Body), "account_id:api_token") {
		t.Fatalf("status %d body %s", res.Status, res.Body)
	}
}
