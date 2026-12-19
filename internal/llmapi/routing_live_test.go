package llmapi

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// Routing-live round: key selection, sticky sessions, fallback
// budget/hedge abort and the silent-window cap, with slow mocks.
// No real quota: every upstream is a local httptest server.

type routingStore struct {
	*fakeStore
	settings map[string]string
	keyStats map[int64]KeyStats
}

func (r *routingStore) Setting(_ context.Context, key string) (string, error) {
	return r.settings[key], nil
}

func (r *routingStore) KeyStats(_ context.Context, _ Model, _ []Key) (map[int64]KeyStats, error) {
	return r.keyStats, nil
}

func okHandler(calls *[]string, mu *sync.Mutex) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		*calls = append(*calls, r.Header.Get("Authorization"))
		mu.Unlock()
		io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}
}

func TestKeyRotationRoundRobin(t *testing.T) {
	resetKeyRouting()
	resetStickySessions()
	var mu sync.Mutex
	var calls []string
	upstream := httptest.NewServer(okHandler(&calls, &mu))
	defer upstream.Close()

	model := Model{DBID: 1, Platform: "custom", ModelID: "m-rr"}
	store := &fakeStore{models: []Model{model}, auto: []Model{model},
		keys: map[int64][]Key{1: {customKey(1, upstream.URL), customKey(2, upstream.URL), customKey(3, upstream.URL)}}}
	svc := testService(store)
	for i := 0; i < 3; i++ {
		res := svc.Chat(context.Background(), []byte(`{"model":"auto","messages":[{"role":"user","content":"hola rr"}]}`))
		if res.Status != 200 {
			t.Fatalf("call %d status %d body %s", i, res.Status, res.Body)
		}
	}
	want := []string{"Bearer key-1", "Bearer key-2", "Bearer key-3"}
	if fmt.Sprint(calls) != fmt.Sprint(want) {
		t.Fatalf("rotation = %v, want %v (before: key-1 every time)", calls, want)
	}
}

func TestKeyBanditAndLeastRemaining(t *testing.T) {
	resetKeyRouting()
	var mu sync.Mutex
	var calls []string
	upstream := httptest.NewServer(okHandler(&calls, &mu))
	defer upstream.Close()

	model := Model{DBID: 1, Platform: "custom", ModelID: "m-bandit"}
	base := &fakeStore{models: []Model{model}, auto: []Model{model},
		keys: map[int64][]Key{1: {customKey(1, upstream.URL), customKey(2, upstream.URL)}}}
	roomy, tight := 0.9, 0.1
	store := &routingStore{fakeStore: base, settings: map[string]string{},
		keyStats: map[int64]KeyStats{
			1: {Successes: 1, Failures: 20, Headroom: &roomy},
			2: {Successes: 20, Failures: 0, TokPerSec: 80, Headroom: &tight},
		}}
	svc := testService(base)
	svc.Store = store
	svc.SampleBeta = func(alpha, beta float64) float64 { return alpha / (alpha + beta) }

	// auto: the reliable key wins over stored order.
	res := svc.Chat(context.Background(), []byte(`{"model":"auto","messages":[{"role":"user","content":"bandit"}]}`))
	if res.Status != 200 || len(calls) != 1 || calls[0] != "Bearer key-2" {
		t.Fatalf("bandit picked %v status %d", calls, res.Status)
	}
	// least-remaining: roomiest key first despite the bandit.
	store.settings["key_selection_strategy"] = "least-remaining"
	calls = nil
	res = svc.Chat(context.Background(), []byte(`{"model":"auto","messages":[{"role":"user","content":"bandit"}]}`))
	if res.Status != 200 || len(calls) != 1 || calls[0] != "Bearer key-1" {
		t.Fatalf("least-remaining picked %v status %d", calls, res.Status)
	}
	// round-robin ignores scores and rotates.
	store.settings["key_selection_strategy"] = "round-robin"
	calls = nil
	for i := 0; i < 2; i++ {
		svc.Chat(context.Background(), []byte(`{"model":"auto","messages":[{"role":"user","content":"bandit"}]}`))
	}
	if len(calls) != 2 || calls[0] == calls[1] {
		t.Fatalf("round-robin calls %v", calls)
	}
}

func TestIdleKeyPreferredOverBusy(t *testing.T) {
	resetKeyRouting()
	model := Model{DBID: 1, Platform: "custom", ModelID: "m-load"}
	keys := []Key{customKey(1, "http://x"), customKey(2, "http://x"), customKey(3, "http://x")}
	release := acquireKeyLease(1)
	defer release()
	svc := &Service{Store: &fakeStore{}}
	ordered := svc.orderKeys(context.Background(), model, keys)
	if ordered[0].ID == 1 {
		t.Fatalf("busy key first: %+v", ordered)
	}
	if keyInFlight(1) != 1 {
		t.Fatalf("inFlight %d", keyInFlight(1))
	}
}

func TestStickySessionKeepsModel(t *testing.T) {
	resetKeyRouting()
	resetStickySessions()
	var mu sync.Mutex
	var served []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string `json:"model"`
		}
		raw, _ := io.ReadAll(r.Body)
		_ = body
		mu.Lock()
		served = append(served, string(raw))
		mu.Unlock()
		io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}))
	defer upstream.Close()

	a := Model{DBID: 1, Platform: "custom", ModelID: "sticky-a"}
	b := Model{DBID: 2, Platform: "custom", ModelID: "sticky-b"}
	store := &fakeStore{models: []Model{a, b}, auto: []Model{a, b},
		keys: map[int64][]Key{1: {customKey(1, upstream.URL)}, 2: {customKey(2, upstream.URL)}}}
	svc := testService(store)
	res := svc.Chat(context.Background(), []byte(`{"model":"auto","messages":[{"role":"user","content":"conversacion pegajosa"}]}`))
	if res.Status != 200 || res.ServedModel != "sticky-a" {
		t.Fatalf("first turn %d %q", res.Status, res.ServedModel)
	}
	// Routing order flips; the conversation must stay on A.
	store.auto = []Model{b, a}
	res = svc.Chat(context.Background(), []byte(`{"model":"auto","messages":[{"role":"user","content":"conversacion pegajosa"},{"role":"assistant","content":"ok"},{"role":"user","content":"sigue"}]}`))
	if res.Status != 200 || res.ServedModel != "sticky-a" {
		t.Fatalf("sticky turn %d %q body %s", res.Status, res.ServedModel, res.Body)
	}
	// A new conversation follows the flipped order.
	res = svc.Chat(context.Background(), []byte(`{"model":"auto","messages":[{"role":"user","content":"otra conversacion"}]}`))
	if res.ServedModel != "sticky-b" {
		t.Fatalf("new conversation served %q", res.ServedModel)
	}
	// Session header identity works without a shared first message.
	ctx := WithSessionID(context.Background(), "sesion-1")
	svc.Chat(ctx, []byte(`{"model":"auto","messages":[{"role":"user","content":"primero"}]}`))
	store.auto = []Model{a, b}
	res = svc.Chat(ctx, []byte(`{"model":"auto","messages":[{"role":"user","content":"distinto"},{"role":"assistant","content":"ok"},{"role":"user","content":"sigue"}]}`))
	if res.ServedModel != "sticky-b" {
		t.Fatalf("header sticky served %q", res.ServedModel)
	}
}

// Regenerar (WithFreshRoute) no queda fijado por el sticky al
// modelo que sirvió la respuesta anterior: auto recorre su
// orden actual desde arriba, y el nuevo servido pasa a ser el
// sticky de los turnos siguientes (§44).
func TestStickyFreshRouteReRolls(t *testing.T) {
	resetKeyRouting()
	resetStickySessions()
	upstream := httptest.NewServer(okHandler(&[]string{}, &sync.Mutex{}))
	defer upstream.Close()

	a := Model{DBID: 1, Platform: "custom", ModelID: "fresh-a"}
	b := Model{DBID: 2, Platform: "custom", ModelID: "fresh-b"}
	store := &fakeStore{models: []Model{a, b}, auto: []Model{a, b},
		keys: map[int64][]Key{1: {customKey(1, upstream.URL)}, 2: {customKey(2, upstream.URL)}}}
	svc := testService(store)
	history := []byte(`{"model":"auto","messages":[{"role":"user","content":"re-tirada"},{"role":"assistant","content":"ok"},{"role":"user","content":"sigue"}]}`)
	res := svc.Chat(context.Background(), []byte(`{"model":"auto","messages":[{"role":"user","content":"re-tirada"}]}`))
	if res.ServedModel != "fresh-a" {
		t.Fatalf("primer turno %q", res.ServedModel)
	}
	// El orden auto cambia (b primero): sin regenerar, el
	// sticky mantiene a; regenerando, manda el orden actual.
	store.auto = []Model{b, a}
	res = svc.Chat(context.Background(), history)
	if res.ServedModel != "fresh-a" {
		t.Fatalf("sticky normal sirvió %q, quiero fresh-a", res.ServedModel)
	}
	res = svc.Chat(WithFreshRoute(context.Background()), history)
	if res.ServedModel != "fresh-b" {
		t.Fatalf("regenerar sirvió %q, quiero fresh-b (el anterior no manda)", res.ServedModel)
	}
	// Y el nuevo servido queda como sticky siguiente.
	res = svc.Chat(context.Background(), history)
	if res.ServedModel != "fresh-b" {
		t.Fatalf("sticky tras regenerar sirvió %q, quiero fresh-b", res.ServedModel)
	}
}

func TestSilentStreamFailsOverFast(t *testing.T) {
	resetKeyRouting()
	resetStickySessions()
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
	}))
	defer slow.Close()
	fast := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"rapido\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer fast.Close()

	a := Model{DBID: 1, Platform: "custom", ModelID: "slow-stream"}
	b := Model{DBID: 2, Platform: "custom", ModelID: "fast-stream"}
	// Three keys on the slow model: interleaved passes must
	// reach the fast model after ONE silent window, not three.
	store := &fakeStore{models: []Model{a, b}, auto: []Model{a, b},
		keys: map[int64][]Key{1: {customKey(1, slow.URL), customKey(3, slow.URL), customKey(4, slow.URL)}, 2: {customKey(2, fast.URL)}}}
	svc := testService(store)
	svc.AttemptSilent = 250 * time.Millisecond

	start := time.Now()
	res := svc.Chat(context.Background(), []byte(`{"model":"auto","stream":true,"messages":[{"role":"user","content":"silencio"}]}`))
	elapsed := time.Since(start)
	if res.Status != 200 || res.ServedModel != "fast-stream" {
		t.Fatalf("status %d served %q body %s", res.Status, res.ServedModel, res.Body)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("silent failover took %s, mock sleeps 10s", elapsed)
	}
	var out strings.Builder
	in, outTok, err := CopyStream(res.Stream, &out)
	res.Stream.Close()
	res.Finish(in, outTok, err)
	if !strings.Contains(out.String(), "rapido") {
		t.Fatalf("stream %q", out.String())
	}
	// ttfb + ordinal recorded on both attempts.
	if len(store.attempts) != 2 || store.attempts[1].TTFBMs == nil || store.attempts[1].Ordinal == nil || *store.attempts[1].Ordinal != 1 {
		t.Fatalf("attempts %+v", store.attempts)
	}
	if !strings.Contains(store.attempts[0].Error, "ventana silenciosa") {
		t.Fatalf("slow attempt error %q", store.attempts[0].Error)
	}
}

func TestFallbackBudgetHedgeAbortAndStop(t *testing.T) {
	resetPenalties()
	resetKeyRouting()
	resetStickySessions()
	fail := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
		io.WriteString(w, `{"error":{"message":"boom"}}`)
	}))
	defer fail.Close()
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
	}))
	defer func() { slow.CloseClientConnections(); slow.Close() }()
	var fastCalls int
	fast := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fastCalls++
		io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}]}`)
	}))
	defer fast.Close()

	mk := func(id int64, name string) Model { return Model{DBID: id, Platform: "custom", ModelID: name} }
	models := []Model{mk(1, "hedge-a"), mk(2, "hedge-b"), mk(3, "hedge-c"), mk(4, "hedge-d")}
	store := &fakeStore{models: models, auto: models, keys: map[int64][]Key{
		1: {customKey(1, fail.URL)}, 2: {customKey(2, fail.URL)},
		3: {customKey(3, slow.URL)}, 4: {customKey(4, fast.URL)}}}
	svc := testService(store)
	svc.FallbackBudget = 700 * time.Millisecond

	start := time.Now()
	res := svc.Chat(context.Background(), []byte(`{"model":"auto","messages":[{"role":"user","content":"hedge"}]}`))
	elapsed := time.Since(start)
	if res.Status != 502 {
		t.Fatalf("status %d body %s", res.Status, res.Body)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("hedge abort took %s, slow mock sleeps 10s", elapsed)
	}
	if fastCalls != 0 {
		t.Fatalf("attempt after budget ran %d times", fastCalls)
	}
	if !strings.Contains(string(res.Body), "presupuesto") {
		t.Fatalf("body %s", res.Body)
	}
}

func TestProviderTimeoutDefaultsAndEnvMs(t *testing.T) {
	svc := &Service{Store: &fakeStore{}}
	if got := svc.providerTimeout("tokenharbor"); got != 60*time.Second {
		t.Fatalf("tokenharbor timeout %s", got)
	}
	if got := svc.providerTimeout("nvidia"); got != 180*time.Second {
		t.Fatalf("nvidia timeout %s", got)
	}
	t.Setenv("PROVIDER_TIMEOUT_TOKENHARBOR", "12345")
	if got := svc.providerTimeout("tokenharbor"); got != 12345*time.Millisecond {
		t.Fatalf("env ms timeout %s", got)
	}
	t.Setenv("PROVIDER_TIMEOUT_TOKENHARBOR", "0")
	if got := svc.providerTimeout("tokenharbor"); got != 0 {
		t.Fatalf("env 0 disables, got %s", got)
	}
}

func TestMaxFallbackAttempts(t *testing.T) {
	resetKeyRouting()
	resetStickySessions()
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(500)
		io.WriteString(w, `{"error":{"message":"boom"}}`)
	}))
	defer upstream.Close()
	model := Model{DBID: 1, Platform: "custom", ModelID: "m-max"}
	var keys []Key
	for i := int64(1); i <= 25; i++ {
		keys = append(keys, customKey(i, upstream.URL))
	}
	store := &fakeStore{models: []Model{model}, auto: []Model{model},
		keys: map[int64][]Key{1: keys}}
	svc := testService(store)
	svc.FallbackBudget = -1
	res := svc.Chat(context.Background(), []byte(`{"model":"auto","messages":[{"role":"user","content":"max"}]}`))
	if res.Status != 502 || calls != maxFallbackAttempts {
		t.Fatalf("status %d calls %d want %d", res.Status, calls, maxFallbackAttempts)
	}
}
