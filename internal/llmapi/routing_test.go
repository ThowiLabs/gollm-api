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

// Deterministic reliability draw: the Beta mean, so ordering tests
// assert the formula, not the sampler.
func betaMean(alpha, beta float64) float64 { return alpha / (alpha + beta) }

func TestOrderProfileChainStrategies(t *testing.T) {
	// Priority order: slow-but-smart first, fast-small second,
	// reliable-medium third.
	smart := Model{DBID: 1, Platform: "custom", ModelID: "smart", SizeLabel: "Frontier", IntelligenceRank: 1}
	fast := Model{DBID: 2, Platform: "custom", ModelID: "fast", SizeLabel: "Small", IntelligenceRank: 90}
	reliable := Model{DBID: 3, Platform: "custom", ModelID: "reliable", SizeLabel: "Medium", IntelligenceRank: 40}
	chain := []Model{smart, fast, reliable}
	ttfbFast, ttfbSlow := 200.0, 4000.0
	stats := map[int64]ModelStats{
		1: {Successes: 5, Failures: 5, TokPerSec: 5, AvgTTFBMs: &ttfbSlow},
		2: {Successes: 8, Failures: 2, TokPerSec: 120, AvgTTFBMs: &ttfbFast},
		3: {Successes: 99, Failures: 1, TokPerSec: 30, AvgTTFBMs: &ttfbFast},
	}
	ids := func(models []Model) string {
		var parts []string
		for _, m := range models {
			parts = append(parts, m.ModelID)
		}
		return strings.Join(parts, ",")
	}
	if got := ids(OrderProfileChain(chain, "priority", stats, nil, betaMean)); got != "smart,fast,reliable" {
		t.Fatalf("priority %s", got)
	}
	if got := ids(OrderProfileChain(chain, "", stats, nil, betaMean)); got != "smart,fast,reliable" {
		t.Fatalf("empty strategy %s", got)
	}
	// smartest lifts the Frontier model despite 50% reliability;
	// fastest puts the fast small model first; reliable puts the
	// 99%-success model first. All differ from each other/priority
	// where the weights say so.
	if got := ids(OrderProfileChain(chain, "smartest", stats, nil, betaMean)); !strings.HasPrefix(got, "smart,") {
		t.Fatalf("smartest %s", got)
	}
	if got := ids(OrderProfileChain(chain, "fastest", stats, nil, betaMean)); !strings.HasPrefix(got, "fast,") {
		t.Fatalf("fastest %s", got)
	}
	if got := ids(OrderProfileChain(chain, "reliable", stats, nil, betaMean)); !strings.HasPrefix(got, "reliable,") {
		t.Fatalf("reliable %s", got)
	}
	if got := ids(OrderProfileChain(chain, "balanced", stats, nil, betaMean)); strings.HasPrefix(got, "smart,") {
		t.Fatalf("balanced should demote the flaky slow model: %s", got)
	}
	// A maxed failure penalty demotes even under a preset, and
	// under priority it costs positions.
	penalty := func(id int64) float64 {
		if id == 3 {
			return 10
		}
		return 0
	}
	if got := ids(OrderProfileChain(chain, "reliable", stats, penalty, betaMean)); strings.HasPrefix(got, "reliable,") {
		t.Fatalf("penalty ignored under preset: %s", got)
	}
	if got := ids(OrderProfileChain(chain, "priority", stats, penalty, betaMean)); got != "smart,fast,reliable" {
		t.Fatalf("priority penalty %s", got)
	}
	penaltyFirst := func(id int64) float64 {
		if id == 1 {
			return 3 // one 429: three positions down
		}
		return 0
	}
	if got := ids(OrderProfileChain(chain, "priority", stats, penaltyFirst, betaMean)); got != "fast,reliable,smart" {
		t.Fatalf("priority 429 demotion %s", got)
	}
}

func TestKeywordsFilterCandidates(t *testing.T) {
	models := []Model{
		{ModelID: "deepseek-v4-flash:free"},
		{ModelID: "mimo-v2.6-flash:free"},
		{ModelID: "llama-3.3-70b"},
		{ModelID: "deepseek-r1"},
	}
	got := FilterByKeywords(models, "deepseek, mimo", "r1")
	if len(got) != 2 || got[0].ModelID != "deepseek-v4-flash:free" || got[1].ModelID != "mimo-v2.6-flash:free" {
		t.Fatalf("include+exclude %+v", got)
	}
	got = FilterByKeywords(models, "", "FLASH")
	if len(got) != 2 || got[0].ModelID != "llama-3.3-70b" {
		t.Fatalf("exclude only %+v", got)
	}
	if got := FilterByKeywords(models, "", ""); len(got) != 4 {
		t.Fatalf("no rule %+v", got)
	}
	if !MatchesKeywords("DeepSeek-V4", []string{"deepseek"}, nil) ||
		MatchesKeywords("deepseek-r1", []string{"deepseek"}, []string{"r1"}) {
		t.Fatal("MatchesKeywords semantics")
	}
}

func TestParseBudgetLabels(t *testing.T) {
	for label, want := range map[string]float64{
		"~120M": 120_000_000, "~50-100M": 100_000_000, "~500K": 500_000,
		"free · 500K tokens/day": 15_000_000, "~3M (1k credits)": 3_000_000,
		"free · 40 RPM": 0, "free · 14.4K rpd": 0, "credits-based": 0, "": 0,
		"~6M": 6_000_000,
	} {
		if got := ParseBudget(label); got != want {
			t.Fatalf("ParseBudget(%q) = %v, want %v", label, got, want)
		}
	}
}

// chainFakeStore adds ProfileChain/RoutingStats to quotaFakeStore.
type chainFakeStore struct {
	*quotaFakeStore
	chain ProfileChain
	stats map[int64]ModelStats
}

func (f *chainFakeStore) ProfileChain(_ context.Context, name string) (ProfileChain, bool, error) {
	return f.chain, name == "perfil", nil
}
func (f *chainFakeStore) RoutingStats(_ context.Context, _ []Model) (map[int64]ModelStats, error) {
	return f.stats, nil
}

func TestAutoProfileStrategyAndKeywordsEndToEnd(t *testing.T) {
	var hits []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		hits = append(hits, string(body))
		io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":2,"completion_tokens":1}}`)
	}))
	defer upstream.Close()
	slow := Model{DBID: 11, Platform: "custom", ModelID: "slow-flash", SizeLabel: "Small", IntelligenceRank: 90}
	quick := Model{DBID: 12, Platform: "custom", ModelID: "quick-flash", SizeLabel: "Small", IntelligenceRank: 91}
	other := Model{DBID: 13, Platform: "custom", ModelID: "other-model", SizeLabel: "Frontier", IntelligenceRank: 1}
	store := &chainFakeStore{
		quotaFakeStore: &quotaFakeStore{fakeStore: &fakeStore{
			models: []Model{slow, quick, other},
			keys: map[int64][]Key{
				11: {customKey(11, upstream.URL)},
				12: {customKey(12, upstream.URL)},
				13: {customKey(13, upstream.URL)},
			},
		}},
		chain: ProfileChain{
			Models:          []Model{slow, quick, other},
			Strategy:        "fastest",
			IncludeKeywords: "flash",
		},
		stats: map[int64]ModelStats{
			11: {Successes: 9, Failures: 1, TokPerSec: 2},
			12: {Successes: 9, Failures: 1, TokPerSec: 200},
			13: {Successes: 99, Failures: 0, TokPerSec: 500},
		},
	}
	svc := testService(store.fakeStore)
	svc.Store = store
	svc.SampleBeta = betaMean
	res := svc.Chat(context.Background(), []byte(`{"model":"auto:perfil","messages":[]}`))
	// Keywords drop other-model; fastest reorders quick ahead of
	// the manual-first slow model.
	if res.Status != 200 || res.ServedModel != "quick-flash" {
		t.Fatalf("status %d served %q body %s", res.Status, res.ServedModel, res.Body)
	}
	// A keyword rule that matches nothing is its own clear error.
	store.chain.IncludeKeywords = "no-existe"
	res = svc.Chat(context.Background(), []byte(`{"model":"auto:perfil","messages":[]}`))
	if res.Status != 503 || !strings.Contains(string(res.Body), "profile_keywords_empty") {
		t.Fatalf("keywords empty: status %d body %s", res.Status, res.Body)
	}
}

func TestModelPenaltyLifecycle(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	RecordModelFailure(4242, penaltyPer429, now)
	if got := ModelPenalty(4242, now); got != 3 {
		t.Fatalf("penalty %v", got)
	}
	if got := ModelPenalty(4242, now.Add(4*time.Minute)); got != 1 {
		t.Fatalf("decayed penalty %v", got)
	}
	RecordModelSuccess(4242, now.Add(4*time.Minute))
	if got := ModelPenalty(4242, now.Add(4*time.Minute)); got != 0 {
		t.Fatalf("after success %v", got)
	}
}
