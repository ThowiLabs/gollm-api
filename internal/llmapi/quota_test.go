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

// quotaFakeStore adds quotas/profiles to fakeStore: blocked maps
// model DBID -> verdict; usage records RecordUsage calls.
type quotaFakeStore struct {
	*fakeStore
	blocked  map[int64]QuotaVerdict
	usage    int
	profiles map[string][]Model
}

func (f *quotaFakeStore) CheckQuota(_ context.Context, model Model, _ Key, _ int64, _ time.Time) (QuotaVerdict, error) {
	if v, ok := f.blocked[model.DBID]; ok {
		return v, nil
	}
	return QuotaVerdict{Allowed: true}, nil
}
func (f *quotaFakeStore) RecordUsage(context.Context, Model, Key, int64, time.Time) { f.usage++ }
func (f *quotaFakeStore) ProfileModels(_ context.Context, name string) ([]Model, bool, error) {
	models, ok := f.profiles[name]
	return models, ok, nil
}
func (f *quotaFakeStore) ProfileNames(context.Context) ([]string, error) {
	var names []string
	for name := range f.profiles {
		names = append(names, name)
	}
	return names, nil
}

func okUpstream(t *testing.T, hits *[]string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*hits = append(*hits, r.Header.Get("Authorization"))
		io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":2,"completion_tokens":1}}`)
	}))
}

func TestQuotaBlockedModelSkippedInAuto(t *testing.T) {
	var hits []string
	upstream := okUpstream(t, &hits)
	defer upstream.Close()
	m1 := Model{DBID: 1, Platform: "custom", ModelID: "m1"}
	m2 := Model{DBID: 2, Platform: "custom", ModelID: "m2"}
	store := &quotaFakeStore{
		fakeStore: &fakeStore{models: []Model{m1, m2}, auto: []Model{m1, m2},
			keys: map[int64][]Key{1: {customKey(1, upstream.URL)}, 2: {customKey(2, upstream.URL)}}},
		blocked: map[int64]QuotaVerdict{1: {Allowed: false, Reason: "rpm_limit",
			Message: "cuota alcanzada para m1 (rpm_limit)", RetryAfterSec: 42}},
	}
	svc := testService(store.fakeStore)
	svc.Store = store
	res := svc.Chat(context.Background(), []byte(`{"model":"auto","messages":[{"role":"user","content":"hi"}]}`))
	if res.Status != 200 || res.ServedModel != "m2" || len(hits) != 1 {
		t.Fatalf("status %d served %q hits %v body %s", res.Status, res.ServedModel, hits, res.Body)
	}
	if store.usage != 1 {
		t.Fatalf("usage recorded %d times, want 1", store.usage)
	}
}

func TestQuotaExactModel429WithRetryAfter(t *testing.T) {
	var hits []string
	upstream := okUpstream(t, &hits)
	defer upstream.Close()
	m1 := Model{DBID: 1, Platform: "custom", ModelID: "m1"}
	store := &quotaFakeStore{
		fakeStore: &fakeStore{models: []Model{m1},
			keys: map[int64][]Key{1: {customKey(1, upstream.URL)}}},
		blocked: map[int64]QuotaVerdict{1: {Allowed: false, Reason: "monthly_request_cap",
			Message: "cuota alcanzada para m1 (monthly_request_cap)", RetryAfterSec: 86400}},
	}
	svc := testService(store.fakeStore)
	svc.Store = store
	res := svc.Chat(context.Background(), []byte(`{"model":"m1","messages":[]}`))
	if res.Status != 429 || res.RetryAfterSec != 86400 || len(hits) != 0 {
		t.Fatalf("status %d retry %d hits %v body %s", res.Status, res.RetryAfterSec, hits, res.Body)
	}
	if !strings.Contains(string(res.Body), "quota_exceeded") {
		t.Fatalf("body %s", res.Body)
	}
}

func TestAutoProfileOrderAndUnknownProfile(t *testing.T) {
	var hits []string
	upstream := okUpstream(t, &hits)
	defer upstream.Close()
	m1 := Model{DBID: 1, Platform: "custom", ModelID: "m1"}
	m2 := Model{DBID: 2, Platform: "custom", ModelID: "m2"}
	store := &quotaFakeStore{
		fakeStore: &fakeStore{models: []Model{m1, m2}, auto: []Model{m1, m2},
			favorites: []int64{1},
			keys:      map[int64][]Key{1: {customKey(1, upstream.URL)}, 2: {customKey(2, upstream.URL)}}},
		profiles: map[string][]Model{"rapido": {m2, m1}},
	}
	svc := testService(store.fakeStore)
	svc.Store = store
	// Profile order wins over favorites: m2 first.
	res := svc.Chat(context.Background(), []byte(`{"model":"auto:rapido","messages":[]}`))
	if res.Status != 200 || res.ServedModel != "m2" {
		t.Fatalf("status %d served %q body %s", res.Status, res.ServedModel, res.Body)
	}
	res = svc.Chat(context.Background(), []byte(`{"model":"auto:noexiste","messages":[]}`))
	if res.Status != 404 || !strings.Contains(string(res.Body), "profile_not_found") {
		t.Fatalf("status %d body %s", res.Status, res.Body)
	}
	body, err := svc.ModelsBody(context.Background())
	if err != nil || !strings.Contains(string(body), `"auto:rapido"`) {
		t.Fatalf("models body %s err %v", body, err)
	}
}

func TestProbeKeyHealthyInvalidError(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/good/models", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"data":[]}`)
	})
	mux.HandleFunc("/bad/models", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(401)
		io.WriteString(w, `{"error":{"message":"bad key"}}`)
	})
	mux.HandleFunc("/sick/models", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(503)
		io.WriteString(w, `{"error":{"message":"down"}}`)
	})
	upstream := httptest.NewServer(mux)
	defer upstream.Close()
	svc := testService(&fakeStore{})
	for path, want := range map[string]string{"/good": "healthy", "/bad": "invalid", "/sick": "error"} {
		base := upstream.URL + path
		got := svc.ProbeKey(context.Background(),
			Key{ID: 1, Platform: "custom", EncryptedKey: "k", BaseURL: &base})
		if got.Status != want {
			t.Fatalf("%s: status %q (%s), want %q", path, got.Status, got.Error, want)
		}
	}
}

func TestDailyWindowAndEstimate(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	if got := DailyWindowStart("groq", now); !got.Equal(now.Add(-24 * time.Hour)) {
		t.Fatalf("sliding day %v", got)
	}
	// December = PST (UTC-8): Pacific midnight = 08:00 UTC.
	if got := DailyWindowStart("google", now); got.Hour() != 8 || got.Day() != 19 {
		t.Fatalf("pacific midnight %v", got)
	}
	// July = PDT (UTC-7): 07:00 UTC.
	july := time.Date(2026, 7, 19, 12, 0, 0, 0, time.UTC)
	if got := DailyWindowStart("google", july); got.Hour() != 7 {
		t.Fatalf("pacific midnight PDT %v", got)
	}
	est := EstimateTokens([]byte(`{"model":"m","max_tokens":100,"messages":[{"role":"user","content":"12345678"}]}`))
	if est != 102 {
		t.Fatalf("estimate %d", est)
	}
}

// Regression (owner, 2026-12-19): auto with an image in the
// playground answered "No hay API key habilitada para este
// modelo" because the vision filter kept only keyless vision
// models and dropped TokenHarbor. Auto must only walk providers
// with a usable key; desde §55 con imagen solo modelos con
// visión entre esos.
func TestAutoOnlyUsableKeyProvidersWithImage(t *testing.T) {
	var hits []string
	upstream := okUpstream(t, &hits)
	defer upstream.Close()
	visionNoKey := Model{DBID: 1, Platform: "google", ModelID: "gemini-x", Vision: true}
	favNoKey := Model{DBID: 2, Platform: "groq", ModelID: "groq-x"}
	th := Model{DBID: 3, Platform: "tokenharbor", ModelID: "deepseek:free", Vision: true}
	corrupt := Key{ID: 1, Platform: "tokenharbor", EncryptedKey: "corrupt", BaseURL: &upstream.URL}
	good := Key{ID: 2, Platform: "tokenharbor", EncryptedKey: "thk-good", BaseURL: &upstream.URL}
	store := &fakeStore{
		models:    []Model{visionNoKey, favNoKey, th},
		auto:      []Model{visionNoKey, favNoKey, th},
		favorites: []int64{2},
		keys:      map[int64][]Key{3: {corrupt, good}},
	}
	svc := testService(store)
	svc.Decrypt = func(encrypted, iv, tag string) (string, error) {
		if encrypted == "corrupt" {
			return "", io.ErrUnexpectedEOF
		}
		return encrypted, nil
	}
	svc.AllowanceURL = upstream.URL + "/free-tier" // 200 JSON without exhausted flag
	res := svc.Chat(context.Background(), []byte(
		`{"model":"auto","messages":[{"role":"user","content":[{"type":"text","text":"mira"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}}]}]}`))
	if res.Status != 200 || res.ServedModel != "deepseek:free" {
		t.Fatalf("status %d served %q body %s", res.Status, res.ServedModel, res.Body)
	}
	// No usable key anywhere: one clear auto-level error.
	store.keys = map[int64][]Key{3: {corrupt}}
	res = svc.Chat(context.Background(), []byte(`{"model":"auto","messages":[]}`))
	if res.Status != 503 || !strings.Contains(string(res.Body), "ningún modelo de auto tiene una API key utilizable") {
		t.Fatalf("status %d body %s", res.Status, res.Body)
	}
}
