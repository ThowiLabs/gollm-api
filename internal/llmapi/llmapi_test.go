package llmapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// TestMain anula la espera real de los reintentos 429: la lógica
// de reintento se prueba con mocks sin dormir segundos.
func TestMain(m *testing.M) {
	rateLimitWaitFn = func(int64, int) time.Duration { return 0 }
	os.Exit(m.Run())
}

type fakeStore struct {
	unified       string
	models        []Model
	auto          []Model
	favorites     []int64
	keys          map[int64][]Key
	attempts      []Attempt
	cooldowns     int
	cooldownUntil []int64
	settings      map[string]string
}

func (f *fakeStore) Setting(_ context.Context, key string) (string, error) {
	return f.settings[key], nil
}

func (f *fakeStore) UnifiedKey(context.Context) (string, error) { return f.unified, nil }
func (f *fakeStore) EnabledModels(context.Context) ([]Model, error) {
	return f.models, nil
}
func (f *fakeStore) ModelByModelID(_ context.Context, id string) (*Model, error) {
	for i := range f.models {
		if f.models[i].ModelID == id {
			return &f.models[i], nil
		}
	}
	return nil, nil
}
func (f *fakeStore) AutoModels(context.Context) ([]Model, error) { return f.auto, nil }
func (f *fakeStore) FavoriteIDs(context.Context) ([]int64, error) {
	return f.favorites, nil
}
func (f *fakeStore) KeysFor(_ context.Context, m Model) ([]Key, error) {
	return f.keys[m.DBID], nil
}
func (f *fakeStore) RecordAttempt(_ context.Context, a Attempt) {
	f.attempts = append(f.attempts, a)
}
func (f *fakeStore) Cooldown(_ context.Context, _, _ string, _ int64, untilMs int64) {
	f.cooldowns++
	f.cooldownUntil = append(f.cooldownUntil, untilMs)
}

func testService(store *fakeStore) *Service {
	return &Service{
		Store: store,
		Decrypt: func(encrypted, iv, tag string) (string, error) {
			return encrypted, nil // tests store the clear key as "encrypted"
		},
	}
}

func customKey(id int64, base string) Key {
	return Key{ID: id, Platform: "custom", EncryptedKey: fmt.Sprintf("key-%d", id), BaseURL: &base}
}

func TestChatSuccessRewritesModel(t *testing.T) {
	var gotModel, gotAuth string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		gotModel, _ = body["model"].(string)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"x","choices":[{"message":{"role":"assistant","content":"hola"}}],"usage":{"prompt_tokens":3,"completion_tokens":1}}`)
	}))
	defer upstream.Close()

	model := Model{DBID: 1, Platform: "custom", ModelID: "local-model"}
	store := &fakeStore{unified: "sk-test", models: []Model{model},
		keys: map[int64][]Key{1: {customKey(7, upstream.URL+"/v1")}}}
	res := testService(store).Chat(context.Background(),
		[]byte(`{"model":"local-model","messages":[{"role":"user","content":"hi"}]}`))
	if res.Status != 200 || !strings.Contains(string(res.Body), "hola") {
		t.Fatalf("status %d body %s", res.Status, res.Body)
	}
	if gotModel != "local-model" || gotAuth != "Bearer key-7" {
		t.Fatalf("upstream saw model %q auth %q", gotModel, gotAuth)
	}
	if len(store.attempts) != 1 || store.attempts[0].Status != "success" ||
		store.attempts[0].InputTokens != 3 || store.attempts[0].OutputTokens != 1 {
		t.Fatalf("attempts %+v", store.attempts)
	}
}

func TestFailoverOn429ToSecondKey(t *testing.T) {
	// Sin dormir: la espera 429 se anula en tests. La key-1
	// reintenta 10 veces (defecto) y recién entonces pasa a la
	// otra key.
	oldWait := rateLimitWaitFn
	rateLimitWaitFn = func(int64, int) time.Duration { return 0 }
	defer func() { rateLimitWaitFn = oldWait }()
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("Authorization") == "Bearer key-1" {
			w.WriteHeader(429)
			io.WriteString(w, `{"error":{"message":"slow down"}}`)
			return
		}
		io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}))
	defer upstream.Close()

	model := Model{DBID: 1, Platform: "custom", ModelID: "m"}
	store := &fakeStore{models: []Model{model},
		keys: map[int64][]Key{1: {customKey(1, upstream.URL), customKey(2, upstream.URL)}}}
	res := testService(store).Chat(context.Background(), []byte(`{"model":"m","messages":[]}`))
	if res.Status != 200 || calls != 12 {
		t.Fatalf("status %d calls %d body %s", res.Status, calls, res.Body)
	}
	if store.cooldowns != 1 {
		t.Fatalf("cooldowns %d", store.cooldowns)
	}
	if len(store.attempts) != 2 || store.attempts[0].Status != "error" || store.attempts[1].Status != "success" {
		t.Fatalf("attempts %+v", store.attempts)
	}
}

func Test429RetrySameKeyThenSuccess(t *testing.T) {
	oldWait := rateLimitWaitFn
	var waits []int64
	rateLimitWaitFn = func(retryAfterSec int64, retry int) time.Duration {
		waits = append(waits, retryAfterSec)
		return 0
	}
	defer func() { rateLimitWaitFn = oldWait }()
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls <= 2 {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(429)
			io.WriteString(w, `{"error":{"message":"Demasiadas solicitudes"}}`)
			return
		}
		io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}))
	defer upstream.Close()
	model := Model{DBID: 1, Platform: "custom", ModelID: "m"}
	store := &fakeStore{models: []Model{model},
		keys: map[int64][]Key{1: {customKey(1, upstream.URL)}}}
	res := testService(store).Chat(context.Background(), []byte(`{"model":"m","messages":[]}`))
	if res.Status != 200 || calls != 3 {
		t.Fatalf("status %d calls %d body %s", res.Status, calls, res.Body)
	}
	if len(waits) != 2 || waits[0] != 7 || waits[1] != 7 {
		t.Fatalf("Retry-After no respetado: %v", waits)
	}
	if store.cooldowns != 0 {
		t.Fatalf("cooldowns %d, el 429 transitorio no debe banquear la key", store.cooldowns)
	}
}

func TestProvider400ReturnsAsIs(t *testing.T) {
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(400)
		io.WriteString(w, `{"error":{"message":"bad messages","type":"invalid_request_error"}}`)
	}))
	defer upstream.Close()

	model := Model{DBID: 1, Platform: "custom", ModelID: "m"}
	store := &fakeStore{models: []Model{model},
		keys: map[int64][]Key{1: {customKey(1, upstream.URL), customKey(2, upstream.URL)}}}
	res := testService(store).Chat(context.Background(), []byte(`{"model":"m","messages":[]}`))
	if res.Status != 400 || calls != 1 || !strings.Contains(string(res.Body), "bad messages") {
		t.Fatalf("status %d calls %d body %s", res.Status, calls, res.Body)
	}
}

func TestStreamSSE(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ho\"}}]}\n\n")
		io.WriteString(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":2,\"completion_tokens\":5}}\n\n")
		io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()

	model := Model{DBID: 1, Platform: "custom", ModelID: "m"}
	store := &fakeStore{models: []Model{model},
		keys: map[int64][]Key{1: {customKey(1, upstream.URL)}}}
	res := testService(store).Chat(context.Background(),
		[]byte(`{"model":"m","stream":true,"messages":[]}`))
	if res.Status != 200 || res.Stream == nil {
		t.Fatalf("status %d stream %v", res.Status, res.Stream)
	}
	var out strings.Builder
	in, outTok, err := CopyStream(res.Stream, &out)
	res.Stream.Close()
	res.Finish(in, outTok, err)
	if err != nil || !strings.Contains(out.String(), "[DONE]") {
		t.Fatalf("err %v out %q", err, out.String())
	}
	if len(store.attempts) != 1 || store.attempts[0].InputTokens != 2 || store.attempts[0].OutputTokens != 5 {
		t.Fatalf("attempts %+v", store.attempts)
	}
}

func TestAutoResolvesAndAuth(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"choices":[{"message":{"content":"auto-ok"}}]}`)
	}))
	defer upstream.Close()

	model := Model{DBID: 9, Platform: "custom", ModelID: "first"}
	store := &fakeStore{unified: "sk-real", models: []Model{model}, auto: []Model{model},
		keys: map[int64][]Key{9: {customKey(1, upstream.URL)}}}
	svc := testService(store)
	if ok, _ := svc.Authorized(context.Background(), "sk-wrong"); ok {
		t.Fatal("wrong key authorized")
	}
	if ok, _ := svc.Authorized(context.Background(), "sk-real"); !ok {
		t.Fatal("right key rejected")
	}
	res := svc.Chat(context.Background(), []byte(`{"model":"auto","messages":[]}`))
	if res.Status != 200 || !strings.Contains(string(res.Body), "auto-ok") {
		t.Fatalf("status %d body %s", res.Status, res.Body)
	}
	if store.attempts[0].RequestedModel != "auto" || store.attempts[0].ServedModel != "first" {
		t.Fatalf("attempt %+v", store.attempts[0])
	}
}

func TestNoKeyAndUnknownModel(t *testing.T) {
	model := Model{DBID: 1, Platform: "groq", ModelID: "llama"}
	store := &fakeStore{models: []Model{model}, keys: map[int64][]Key{}}
	svc := testService(store)
	if res := svc.Chat(context.Background(), []byte(`{"model":"llama","messages":[]}`)); res.Status != 503 {
		t.Fatalf("no key: status %d", res.Status)
	}
	if res := svc.Chat(context.Background(), []byte(`{"model":"nope","messages":[]}`)); res.Status != 404 {
		t.Fatalf("unknown: status %d", res.Status)
	}
	google := Model{DBID: 2, Platform: "google", ModelID: "gemini"}
	store.models = append(store.models, google)
	// No google key: 503, not the old 501 (see native_test.go).
	if res := svc.Chat(context.Background(), []byte(`{"model":"gemini","messages":[]}`)); res.Status != 503 {
		t.Fatalf("google no key: status %d body %s", res.Status, res.Body)
	}
}
