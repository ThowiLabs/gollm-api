package llmapi

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// allowanceFixture is the docs' example response shape
// (tokenharbor.ai/docs/api/allowance), exhausted variant.
const allowanceExhausted = `{
	"plan_name": null, "on_plan": false, "plan_used_pct": 0, "plan_exhausted": false,
	"used_pct": 100, "exhausted": true, "activated": true,
	"period_started_at": "2026-12-12T09:12:44.512+00:00",
	"period_ends_at": "2026-12-19T09:12:44.512+00:00",
	"reset_at": "2026-12-19T09:12:44.512+00:00",
	"models": ["deepseek-v4.1-flash", "mimo-v2.6-flash:free"],
	"models_enabled": true
}`

func tokenHarborMock(t *testing.T, allowance string, allowanceCalls, chatCalls *atomic.Int64) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/cli/free-tier":
			allowanceCalls.Add(1)
			if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer thk_") {
				w.WriteHeader(401)
				io.WriteString(w, `{"error":"unauthorized"}`)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, allowance)
		case "/v1/chat/completions":
			chatCalls.Add(1)
			io.WriteString(w, `{"choices":[{"message":{"content":"th-ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
		default:
			w.WriteHeader(404)
		}
	}))
}

func tokenHarborKey(id int64, base string) Key {
	return Key{ID: id, Platform: "tokenharbor", Label: "th",
		EncryptedKey: "thk_live_test", BaseURL: &base}
}

func TestAllowanceParseAndCache(t *testing.T) {
	var allowanceCalls, chatCalls atomic.Int64
	upstream := tokenHarborMock(t, allowanceExhausted, &allowanceCalls, &chatCalls)
	defer upstream.Close()

	svc := testService(&fakeStore{})
	svc.AllowanceURL = upstream.URL + "/api/cli/free-tier"
	key := tokenHarborKey(101, upstream.URL+"/v1")

	first := svc.TokenHarborAllowanceFor(context.Background(), key)
	if first.Err != "" || first.Allowance == nil {
		t.Fatalf("first read: %+v", first)
	}
	a := first.Allowance
	if a.UsedPct != 100 || !a.Exhausted || a.OnPlan || len(a.Models) != 2 || !a.Activated {
		t.Fatalf("allowance %+v", a)
	}
	// Bare ids from the live endpoint normalize to the :free route.
	if a.Models[0] != "deepseek-v4.1-flash:free" || a.Models[1] != "mimo-v2.6-flash:free" {
		t.Fatalf("allowance %+v", a)
	}
	if reset, ok := a.ResetTime(); !ok || reset.Year() != 2026 {
		t.Fatalf("reset %v %v", reset, ok)
	}
	if blocked, why := a.FreeBlocked(); !blocked || !strings.Contains(why, "2026-12-19") {
		t.Fatalf("blocked %v why %q", blocked, why)
	}
	second := svc.TokenHarborAllowanceFor(context.Background(), key)
	if second.Allowance == nil || allowanceCalls.Load() != 1 {
		t.Fatalf("cache: calls %d second %+v", allowanceCalls.Load(), second)
	}
}

func TestExhaustedSkipsTokenHarborInAuto(t *testing.T) {
	var allowanceCalls, chatCalls atomic.Int64
	upstream := tokenHarborMock(t, allowanceExhausted, &allowanceCalls, &chatCalls)
	defer upstream.Close()

	th := Model{DBID: 201, Platform: "tokenharbor", ModelID: "deepseek-v4.1-flash:free"}
	local := Model{DBID: 202, Platform: "custom", ModelID: "local-model"}
	store := &fakeStore{
		models: []Model{th, local}, auto: []Model{th, local},
		keys: map[int64][]Key{
			201: {tokenHarborKey(102, upstream.URL+"/v1")},
			202: {customKey(3, upstream.URL+"/v1")},
		},
	}
	svc := testService(store)
	svc.AllowanceURL = upstream.URL + "/api/cli/free-tier"
	res := svc.Chat(context.Background(), []byte(`{"model":"auto","messages":[]}`))
	if res.Status != 200 || res.ServedModel != "local-model" {
		t.Fatalf("status %d served %q body %s", res.Status, res.ServedModel, res.Body)
	}
	if chatCalls.Load() != 1 {
		t.Fatalf("chat calls %d (tokenharbor must be skipped, custom serves)", chatCalls.Load())
	}
}

func TestExhaustedExactFreeModelClearError(t *testing.T) {
	var allowanceCalls, chatCalls atomic.Int64
	upstream := tokenHarborMock(t, allowanceExhausted, &allowanceCalls, &chatCalls)
	defer upstream.Close()

	th := Model{DBID: 203, Platform: "tokenharbor", ModelID: "mimo-v2.6-flash:free"}
	store := &fakeStore{models: []Model{th},
		keys: map[int64][]Key{203: {tokenHarborKey(103, upstream.URL+"/v1")}}}
	svc := testService(store)
	svc.AllowanceURL = upstream.URL + "/api/cli/free-tier"
	res := svc.Chat(context.Background(),
		[]byte(`{"model":"mimo-v2.6-flash:free","messages":[]}`))
	if res.Status != 429 || !strings.Contains(string(res.Body), "tokenharbor_allowance_exhausted") ||
		!strings.Contains(string(res.Body), "2026-12-19") {
		t.Fatalf("status %d body %s", res.Status, res.Body)
	}
	if chatCalls.Load() != 0 {
		t.Fatalf("chat must not be attempted, calls %d", chatCalls.Load())
	}
}

func TestPaidTokenHarborModelNotBlocked(t *testing.T) {
	var allowanceCalls, chatCalls atomic.Int64
	upstream := tokenHarborMock(t, allowanceExhausted, &allowanceCalls, &chatCalls)
	defer upstream.Close()

	paid := Model{DBID: 204, Platform: "tokenharbor", ModelID: "deepseek-v4.1-flash"}
	store := &fakeStore{models: []Model{paid},
		keys: map[int64][]Key{204: {tokenHarborKey(104, upstream.URL+"/v1")}}}
	svc := testService(store)
	svc.AllowanceURL = upstream.URL + "/api/cli/free-tier"
	res := svc.Chat(context.Background(),
		[]byte(`{"model":"deepseek-v4.1-flash","messages":[]}`))
	if res.Status != 200 || chatCalls.Load() != 1 {
		t.Fatalf("paid model blocked: status %d calls %d body %s", res.Status, chatCalls.Load(), res.Body)
	}
	if allowanceCalls.Load() != 0 {
		t.Fatalf("paid model must not consult free allowance, calls %d", allowanceCalls.Load())
	}
}

func TestAllowanceNetworkErrorDegrades(t *testing.T) {
	var allowanceCalls, chatCalls atomic.Int64
	upstream := tokenHarborMock(t, allowanceExhausted, &allowanceCalls, &chatCalls)
	defer upstream.Close()

	th := Model{DBID: 205, Platform: "tokenharbor", ModelID: "deepseek-v4.1-flash:free"}
	store := &fakeStore{models: []Model{th},
		keys: map[int64][]Key{205: {tokenHarborKey(105, upstream.URL+"/v1")}}}
	svc := testService(store)
	svc.AllowanceURL = "http://127.0.0.1:1/api/cli/free-tier" // unreachable
	res := svc.Chat(context.Background(),
		[]byte(`{"model":"deepseek-v4.1-flash:free","messages":[]}`))
	if res.Status != 200 || chatCalls.Load() != 1 {
		t.Fatalf("unknown allowance must not block: status %d calls %d body %s",
			res.Status, chatCalls.Load(), res.Body)
	}
}
