package llmapi

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestIsSaturation(t *testing.T) {
	casos := []struct {
		status int
		msg    string
		want   bool
	}{
		{429, "slow down", true},
		{503, "Service Unavailable", true},
		{529, "overloaded_error", true},
		{502, "temporarily rate-limited upstream", true},
		{400, "No endpoints available that can handle this request", true},
		{400, "bad messages", false},
		{401, "rate limit exceeded for invalid key", false},
		{403, "overloaded", false},
		{404, "model not found", false},
		{500, "internal error", false},
	}
	for _, c := range casos {
		if got := isSaturation(c.status, c.msg); got != c.want {
			t.Errorf("isSaturation(%d, %q) = %v, want %v", c.status, c.msg, got, c.want)
		}
	}
}

// 503 overloaded se reintenta en la misma key como el 429 y, si
// luego responde, no hay cooldown ni intento de error registrado.
func TestSaturacion503ReintentaMismaKey(t *testing.T) {
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls <= 2 {
			w.WriteHeader(503)
			io.WriteString(w, `{"error":{"message":"overloaded: too many concurrent requests"}}`)
			return
		}
		io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}))
	defer upstream.Close()
	model := Model{DBID: 4711, Platform: "custom", ModelID: "m"}
	store := &fakeStore{models: []Model{model},
		keys: map[int64][]Key{4711: {customKey(1, upstream.URL)}}}
	res := testService(store).Chat(context.Background(), []byte(`{"model":"m","messages":[]}`))
	if res.Status != 200 || calls != 3 {
		t.Fatalf("status %d calls %d body %s", res.Status, calls, res.Body)
	}
	if store.cooldowns != 0 || len(store.attempts) != 1 || store.attempts[0].Status != "success" {
		t.Fatalf("cooldowns %d attempts %+v", store.cooldowns, store.attempts)
	}
	if p := ModelPenalty(4711, time.Now()); p != 0 {
		t.Fatalf("penalty %v, la saturación no penaliza el modelo", p)
	}
}

// Saturación en todas las keys: failover entre keys, error final
// 503 provider_saturated (no 502 upstream_error), cooldown corto
// aunque el Retry-After pida un día, sin penalización del modelo.
func TestSaturacionTotal503CooldownCorto(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "86400")
		w.WriteHeader(429)
		io.WriteString(w, `{"error":{"message":"temporarily rate-limited upstream"}}`)
	}))
	defer upstream.Close()
	model := Model{DBID: 4712, Platform: "custom", ModelID: "m"}
	store := &fakeStore{models: []Model{model},
		keys: map[int64][]Key{4712: {customKey(1, upstream.URL), customKey(2, upstream.URL)}}}
	antes := time.Now()
	res := testService(store).Chat(context.Background(), []byte(`{"model":"m","messages":[]}`))
	if res.Status != 503 || !strings.Contains(string(res.Body), "provider_saturated") ||
		!strings.Contains(string(res.Body), "saturados") {
		t.Fatalf("status %d body %s", res.Status, res.Body)
	}
	if store.cooldowns != 2 {
		t.Fatalf("cooldowns %d, want failover a la segunda key", store.cooldowns)
	}
	for _, until := range store.cooldownUntil {
		if d := time.UnixMilli(until).Sub(antes); d > saturationCooldownCap+time.Minute {
			t.Fatalf("cooldown %v, want corto (tope %v)", d, saturationCooldownCap)
		}
	}
	for _, a := range store.attempts {
		if !strings.HasPrefix(a.Error, "saturado") {
			t.Fatalf("attempt error %q, want prefijo saturado", a.Error)
		}
	}
	if p := ModelPenalty(4712, time.Now()); p != 0 {
		t.Fatalf("penalty %v, la saturación no penaliza el modelo", p)
	}
}

// El sondeo de salud ante 503 marca Saturated, nunca invalid, y
// ante 401 sigue marcando invalid (error real de key).
func TestProbeSaturadoNoInvalida(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.Header.Get("Authorization"), "key-2") {
			w.WriteHeader(401)
			io.WriteString(w, `{"error":{"message":"invalid api key"}}`)
			return
		}
		w.WriteHeader(503)
		io.WriteString(w, `{"error":{"message":"overloaded"}}`)
	}))
	defer upstream.Close()
	svc := testService(&fakeStore{})
	sat := svc.ProbeKey(context.Background(), customKey(1, upstream.URL))
	if !sat.Saturated || sat.Status == "invalid" {
		t.Fatalf("probe saturado %+v", sat)
	}
	inv := svc.ProbeKey(context.Background(), customKey(2, upstream.URL))
	if inv.Saturated || inv.Status != "invalid" {
		t.Fatalf("probe 401 %+v", inv)
	}
}
