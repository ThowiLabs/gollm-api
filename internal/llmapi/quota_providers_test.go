package llmapi

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Cuota real por provider (§58): lectores curados con mocks,
// headers rate-limit, aprendizaje Google 429, sonda genérica y
// CommandCode sin org (forma real verificada en vivo).

var quotaTestSeq int64 = 9000

func quotaKey(platform string) Key {
	quotaTestSeq++
	return Key{ID: quotaTestSeq, Platform: platform,
		EncryptedKey: fmt.Sprintf("plain-%d", quotaTestSeq)}
}

func quotaService(platform, url string) *Service {
	svc := testService(&fakeStore{})
	svc.QuotaURLs = map[string]string{platform: url}
	return svc
}

func TestOpenRouterQuotaAgotadoSoloPago(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"data":{"disabled":false,"limit":10,"limit_remaining":0,"limit_reset":"monthly","usage":10,"usage_daily":1,"usage_weekly":2,"usage_monthly":10}}`)
	}))
	defer upstream.Close()
	svc := quotaService("openrouter", upstream.URL)
	reading := svc.ProviderQuotaFor(context.Background(), quotaKey("openrouter"), false)
	if !reading.Known || !reading.Exhausted || reading.Scope != "paid" {
		t.Fatalf("reading %+v", reading)
	}
	if !reading.BlockedFor("openai/gpt-x") || reading.BlockedFor("meta/llama:free") {
		t.Fatalf("scope pago mal aplicado: %+v", reading)
	}
}

func TestOllamaBalanceCreditosYVentanas(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"included":{"balance_usd":2,"allowance_usd":10,"period":{"until":"2027-01-01T00:00:00Z"}},"purchased":{"balance_usd":0}}`)
	}))
	defer upstream.Close()
	reading := quotaService("ollama", upstream.URL).
		ProviderQuotaFor(context.Background(), quotaKey("ollama"), false)
	if !reading.Known || reading.Exhausted || reading.Pct == nil || *reading.Pct != 80 {
		t.Fatalf("reading %+v", reading)
	}

	legacy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"included":{"session":{"remaining_percent":0,"resets_at":"2027-01-01T00:00:00Z"},"weekly":{"remaining_percent":50}},"purchased":{"balance_usd":0}}`)
	}))
	defer legacy.Close()
	reading = quotaService("ollama", legacy.URL).
		ProviderQuotaFor(context.Background(), quotaKey("ollama"), false)
	if !reading.Exhausted || !reading.BlockedFor("gpt-oss:120b") {
		t.Fatalf("legacy agotado no bloquea: %+v", reading)
	}
}

func TestPollinationsHuggingFaceOrcaSilicon(t *testing.T) {
	cases := []struct {
		platform, body string
		exhausted      bool
	}{
		{"pollinations", `{"balance":0}`, true},
		{"pollinations", `{"balance":3.5}`, false},
		{"huggingface", `{"balance_usd":0,"billing_mode":"prepaid"}`, true},
		{"huggingface", `{"balance_usd":12}`, false},
		{"orcarouter", `{"wallet_usd":5,"spendable_usd":0}`, true},
		{"siliconflow", `{"data":{"balance":"0","totalBalance":"0","status":"normal"}}`, true},
		{"siliconflow", `{"data":{"balance":"2.5","totalBalance":"2.5"}}`, false},
	}
	for _, tc := range cases {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, tc.body)
		}))
		reading := quotaService(tc.platform, upstream.URL).
			ProviderQuotaFor(context.Background(), quotaKey(tc.platform), false)
		upstream.Close()
		if !reading.Known || reading.Exhausted != tc.exhausted {
			t.Errorf("%s %s: %+v", tc.platform, tc.body, reading)
		}
	}
	// Error de lectura = desconocido, nunca bloquea.
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusGone)
		io.WriteString(w, `{"error":{"message":"retirado"}}`)
	}))
	defer down.Close()
	reading := quotaService("siliconflow", down.URL).
		ProviderQuotaFor(context.Background(), quotaKey("siliconflow"), false)
	if reading.Known || reading.BlockedFor("modelo") {
		t.Fatalf("410 debe degradar a desconocido: %+v", reading)
	}
}

func TestAIHordeKudosNoBloquea(t *testing.T) {
	var gotKey string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKey = r.Header.Get("apikey")
		io.WriteString(w, `{"kudos":0,"usage":{"requests":42,"tokens":1000}}`)
	}))
	defer upstream.Close()
	key := quotaKey("aihorde")
	reading := quotaService("aihorde", upstream.URL).
		ProviderQuotaFor(context.Background(), key, false)
	if !reading.Known || reading.Exhausted || gotKey != key.EncryptedKey {
		t.Fatalf("reading %+v apikey %q", reading, gotKey)
	}
}

func TestZhipuSinPlanYConPlan(t *testing.T) {
	sinPlan := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"success":false,"code":500,"msg":"sin plan"}`)
	}))
	defer sinPlan.Close()
	reading := quotaService("zhipu", sinPlan.URL).
		ProviderQuotaFor(context.Background(), quotaKey("zhipu"), false)
	if !reading.NotApplicable || reading.BlockedFor("glm") {
		t.Fatalf("sin plan debe ser no-aplica: %+v", reading)
	}

	conPlan := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"success":true,"data":{"limits":[{"type":"TOKENS_LIMIT","unit":3,"percentage":100,"nextResetTime":1893456000000},{"type":"TOKENS_LIMIT","unit":6,"percentage":40}]}}`)
	}))
	defer conPlan.Close()
	reading = quotaService("zhipu", conPlan.URL).
		ProviderQuotaFor(context.Background(), quotaKey("zhipu"), false)
	if !reading.Known || !reading.Exhausted || reading.Pct == nil || *reading.Pct != 100 {
		t.Fatalf("con plan agotado: %+v", reading)
	}
}

func TestOpenCodeSinGoNoAplica(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		io.WriteString(w, `{"error":{"message":"sin suscripcion"}}`)
	}))
	defer upstream.Close()
	reading := quotaService("opencode", upstream.URL).
		ProviderQuotaFor(context.Background(), quotaKey("opencode"), false)
	if !reading.NotApplicable || reading.BlockedFor("modelo") {
		t.Fatalf("403 sin Go debe ser no-aplica sin alerta: %+v", reading)
	}
}

func TestHeadersGroqCerebrasCohere(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	h := http.Header{}
	h.Set("x-ratelimit-limit-requests", "1000")
	h.Set("x-ratelimit-remaining-requests", "0")
	h.Set("x-ratelimit-reset-requests", "2m59.56s")
	h.Set("x-ratelimit-limit-tokens", "6000")
	h.Set("x-ratelimit-remaining-tokens", "5900")
	h.Set("x-ratelimit-reset-tokens", "7.66s")
	windows := parseRateLimitHeaders("groq", h, now)
	if len(windows) != 2 || windows[0].Scope != "day" || windows[1].Scope != "minute" {
		t.Fatalf("groq windows %+v", windows)
	}
	if !windows[0].ResetAt.After(now.Add(2 * time.Minute)) {
		t.Fatalf("reset groq %+v", windows[0].ResetAt)
	}

	h = http.Header{}
	h.Set("x-ratelimit-limit-requests-day", "14400")
	h.Set("x-ratelimit-remaining-requests-day", "10")
	h.Set("x-ratelimit-reset-requests-day", "3600")
	h.Set("ratelimit-limit-requests", "100")
	h.Set("ratelimit-remaining-requests", "99")
	h.Set("ratelimit-reset-requests", "1893456000")
	windows = parseRateLimitHeaders("cerebras", h, now)
	if len(windows) != 2 {
		t.Fatalf("cerebras/cohere windows %+v", windows)
	}
}

func TestHeadersBloqueanSoloFrescos(t *testing.T) {
	svc := testService(&fakeStore{})
	now := time.Now()
	svc.Now = func() time.Time { return now }
	key := quotaKey("groq")
	model := Model{Platform: "groq", ModelID: "llama-test"}
	h := http.Header{}
	h.Set("x-ratelimit-limit-requests", "1000")
	h.Set("x-ratelimit-remaining-requests", "0")
	h.Set("x-ratelimit-reset-requests", "3600")
	svc.RecordRateLimitHeaders(context.Background(), model, key, h, 200)
	if blocked, _ := svc.providerQuotaBlocked(context.Background(), model, key); !blocked {
		t.Fatal("remaining 0 fresco con reset futuro debe saltar la key")
	}
	// Observación vieja: nunca bloquea.
	svc.Now = func() time.Time { return now.Add(11 * time.Minute) }
	if blocked, _ := svc.providerQuotaBlocked(context.Background(), model, key); blocked {
		t.Fatal("headers de hace 11 min no deben bloquear")
	}
	reading, ok := LatestRateLimitObservation("groq", key.ID)
	if !ok || !strings.Contains(reading.Reading(now).Detail, "peticiones/día") {
		t.Fatalf("observación %+v ok=%v", reading, ok)
	}
}

func TestGoogle429Aprendido(t *testing.T) {
	body := []byte(`{"error":{"code":429,"message":"quota","status":"RESOURCE_EXHAUSTED","details":[{"@type":"type.googleapis.com/google.rpc.QuotaFailure","violations":[{"quotaMetric":"generativelanguage.googleapis.com/generate_content_free_tier_requests","quotaId":"GenerateRequestsPerDayPerProjectPerModel-FreeTier"}]},{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"3600s"}]}}`)
	quotaID, perDay, delay, ok := parseGoogleQuotaError(body)
	if !ok || !perDay || delay != time.Hour || !strings.Contains(quotaID, "PerDay") {
		t.Fatalf("parse %q perDay=%v delay=%v ok=%v", quotaID, perDay, delay, ok)
	}
	svc := testService(&fakeStore{})
	key := quotaKey("google")
	model := Model{Platform: "google", ModelID: "gemini-test"}
	svc.LearnGoogleQuota429(context.Background(), model, key, body)
	if blocked, why := svc.providerQuotaBlocked(context.Background(), model, key); !blocked ||
		!strings.Contains(why, "Google confirmó") {
		t.Fatalf("google aprendido debe bloquear: %v %q", blocked, why)
	}
	// Sin retryDelay y PerDay: hasta medianoche Pacífico.
	body2 := []byte(`{"error":{"details":[{"violations":[{"quotaId":"GenerateRequestsPerDayPerProjectPerModel-FreeTier"}]}]}}`)
	key2 := quotaKey("google")
	svc.LearnGoogleQuota429(context.Background(), model, key2, body2)
	learned, found := svc.GoogleQuotaBlockedUntil(context.Background(), key2.ID, model.ModelID)
	if !found || !learned.PerDay || learned.Until.Before(time.Now()) {
		t.Fatalf("learned %+v found=%v", learned, found)
	}
}

func TestSondaGenericaOneAPIYNewAPI(t *testing.T) {
	oneAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/dashboard/billing/subscription":
			io.WriteString(w, `{"hard_limit_usd":10}`)
		case "/v1/dashboard/billing/usage":
			io.WriteString(w, `{"total_usage":1000}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer oneAPI.Close()
	svc := testService(&fakeStore{})
	base := oneAPI.URL + "/v1"
	key := quotaKey("cheapllm")
	key.BaseURL = &base
	reading := svc.ProviderQuotaFor(context.Background(), key, true)
	if !reading.Known || reading.Exhausted || reading.Value != "$0.00" {
		// total 10, usado 1000 centavos = $10: restante 0.
		if !reading.Exhausted {
			t.Fatalf("one-api reading %+v", reading)
		}
	}
	if !reading.BlockedFor("modelo") {
		t.Fatalf("one-api sin saldo debe bloquear: %+v", reading)
	}
	// El router usa lo cacheado sin sondear.
	model := Model{Platform: "cheapllm", ModelID: "modelo"}
	if blocked, _ := svc.providerQuotaBlocked(context.Background(), model, key); !blocked {
		t.Fatal("router debe usar la sonda cacheada")
	}

	newAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/usage/token/" {
			io.WriteString(w, `{"success":true,"data":{"total_granted":5000000,"total_used":2500000,"total_available":2500000,"unlimited_quota":false}}`)
			return
		}
		http.NotFound(w, r)
	}))
	defer newAPI.Close()
	base2 := newAPI.URL + "/v1"
	key2 := quotaKey("kenari")
	key2.BaseURL = &base2
	reading = svc.ProviderQuotaFor(context.Background(), key2, true)
	if !reading.Known || reading.Exhausted || reading.Pct == nil || *reading.Pct != 50 {
		t.Fatalf("new-api reading %+v", reading)
	}

	// Gateway sin forma conocida: desconocido, no bloquea.
	raro := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer raro.Close()
	base3 := raro.URL + "/v1"
	key3 := quotaKey("kado")
	key3.BaseURL = &base3
	reading = svc.ProviderQuotaFor(context.Background(), key3, true)
	if reading.Known || reading.BlockedFor("modelo") {
		t.Fatalf("gateway raro debe degradar: %+v", reading)
	}
}

// Forma real verificada en vivo 2026-12-20: whoami org=null y
// credits/subscriptions/summary sin orgId.
func TestCommandCodeUsageSinOrg(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("orgId") != "" {
			t.Errorf("orgId inesperado en %s", r.URL.Path)
		}
		switch r.URL.Path {
		case "/alpha/whoami":
			io.WriteString(w, `{"success":true,"user":{"id":"u1","userName":"dueno"},"org":null}`)
		case "/alpha/billing/credits":
			io.WriteString(w, `{"credits":{"belowThreshold":false,"monthlyCredits":6.88,"purchasedCredits":0,"freeCredits":0},"windowLimits":{"limited":true,"fiveHour":{"used":0,"cap":3,"resetAt":0},"weekly":{"used":0.56,"cap":6,"resetAt":1798081216956}}}`)
		case "/alpha/billing/subscriptions":
			io.WriteString(w, `{"success":true,"data":{"status":"active","planId":"individual-go","currentPeriodStart":"2026-12-01T00:00:00Z","currentPeriodEnd":"2027-01-01T00:00:00Z"}}`)
		case "/alpha/usage/summary":
			io.WriteString(w, `{"totalCount":1439,"totalCost":3.07}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	svc := testService(&fakeStore{})
	usage, errText := svc.CommandCodeUsageFor(context.Background(), ccKey(4242, upstream.URL))
	if errText != "" || usage == nil {
		t.Fatalf("usage %+v err %q", usage, errText)
	}
	if usage.MonthlyRemaining != 6.88 || usage.WeeklyCap != 6 || usage.Spent != 3.07 {
		t.Fatalf("usage %+v", usage)
	}
}
