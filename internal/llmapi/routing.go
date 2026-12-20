package llmapi

import (
	"context"
	"math"
	"math/rand/v2"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Profile routing strategies (auto:<profile>), semantics ported
// from the original's services/scoring.ts + router.ts orderChain
// (pinned c40b958), not its code. A profile's routing_strategy is
// one of priority|balanced|smartest|fastest|reliable (the original
// enum); empty means priority here (see deviations below).
//
// priority: the manual chain order, demoted by the live failure
// penalty — dense rank (1..N in priority order) + penalty, where a
// 429 adds 3 positions, another upstream failure 1, a success
// removes 1, capped at 10, decaying 1 per 2 minutes (in-memory,
// like the original).
//
// The presets score every candidate as a convex combination of
// three [0,1] axes, times two guardrail multipliers:
//
//	base      = w_rel·reliability + w_speed·speed + w_intel·intelligence
//	effective = base × headroom × rateLimitFactor
//
//	weights: balanced {.50,.25,.25} smartest {.35,.10,.55}
//	         fastest {.35,.55,.10} reliable {.70,.15,.15}
//
// reliability is a Thompson draw from Beta(successes+1, failures+1)
// over decay-weighted (half-life 2 days) requests of the last 7
// days, canceled rows excluded, key_scoped failures excluded from
// the model aggregate. speed blends throughput (1-exp(-tok/s/60),
// weight .6) with TTFB (1 at ≤300ms, 0 at ≥5000ms, weight .4);
// unmeasured models get the exploration prior 0.6. intelligence is
// tier*1000 - sqrt(rank)*31 (Frontier 4, Large 3, Medium 2,
// Small 1, unknown 0), min-max normalized across the chain.
// headroom is the worse of monthly-budget headroom (parseBudget
// label × usable keys vs this month's tokens) and rate-window
// headroom (binding rpm/rpd/tpm/tpd utilization of the key with
// most headroom): 1 while ≥20% remains, linear down to 0.1 at 0.
// rateLimitFactor maps the failure penalty 0..10 to 1..0.4.
// Ties keep manual priority order.
//
// Deviations from the original, deliberately: only the profile's
// own preset is honored — no global strategy setting, custom
// weights, decision model, peak-hours or task-type weight shifts,
// community reliability prior, exploration slot, or reliability
// floor (all operator extras around the same core formula; an
// unset profile strategy stays priority instead of inheriting a
// global balanced). Timeout rows do not drag the speed axis (the
// original counts capped timeout latency as zero-token speed
// samples; gollm-api does not classify timeouts in requests).
// Keywords: the original applies include/exclude to chain
// MEMBERSHIP (matching models are added/switched on, manual rows
// are never removed); here they filter candidates at routing time
// instead — include (when set) requires a case-insensitive
// substring match on model_id, exclude always removes matches —
// which is stricter for manually added non-matching rows and does
// not add missing matches to the chain.

// ProfileChain is one profile's enabled chain plus its routing
// rule, as ProfileChainStore returns it.
type ProfileChain struct {
	Models          []Model
	Strategy        string
	IncludeKeywords string
	ExcludeKeywords string
}

// ModelStats is the measured input to the scoring axes for one
// model. Zero value = unmeasured (exploration priors apply).
type ModelStats struct {
	Successes         float64 // decay-weighted, last 7 days
	Failures          float64
	TokPerSec         float64 // successful output tokens / latency
	AvgTTFBMs         *float64
	MonthlyUsedTokens float64
	UsableKeys        int // enabled keys on the platform (budget pooling)
	// WindowUsedFraction is the binding rate-window utilization
	// (0..1) of the key with most headroom; nil = no opinion.
	WindowUsedFraction *float64
}

// ProfileChainStore is the optional Store extension for profile
// strategies/keywords. Stores without it keep priority order.
type ProfileChainStore interface {
	ProfileChain(ctx context.Context, name string) (ProfileChain, bool, error)
	RoutingStats(ctx context.Context, models []Model) (map[int64]ModelStats, error)
}

// ParseKeywords splits a stored keyword rule like the original:
// comma-separated, trimmed, lowercased, deduplicated.
func ParseKeywords(value string) []string {
	seen := map[string]bool{}
	var out []string
	for _, word := range strings.Split(value, ",") {
		word = strings.ToLower(strings.TrimSpace(word))
		if word == "" || seen[word] {
			continue
		}
		seen[word] = true
		out = append(out, word)
	}
	return out
}

// MatchesKeywords is the original's rule: plain case-insensitive
// substrings of the model id, no regex.
func MatchesKeywords(modelID string, include, exclude []string) bool {
	id := strings.ToLower(modelID)
	matched := false
	for _, word := range include {
		if strings.Contains(id, word) {
			matched = true
			break
		}
	}
	if !matched {
		return false
	}
	for _, word := range exclude {
		if strings.Contains(id, word) {
			return false
		}
	}
	return true
}

// FilterByKeywords applies a profile's keyword rule to candidates
// at routing time (see the deviation note above): an include rule
// requires a match; exclude removes matches even without include.
func FilterByKeywords(models []Model, include, exclude string) []Model {
	inc, exc := ParseKeywords(include), ParseKeywords(exclude)
	if len(inc) == 0 && len(exc) == 0 {
		return models
	}
	out := models[:0:0]
	for _, m := range models {
		if len(inc) > 0 {
			if MatchesKeywords(m.ModelID, inc, exc) {
				out = append(out, m)
			}
			continue
		}
		id := strings.ToLower(m.ModelID)
		excluded := false
		for _, word := range exc {
			if strings.Contains(id, word) {
				excluded = true
				break
			}
		}
		if !excluded {
			out = append(out, m)
		}
	}
	return out
}

type routingWeights struct{ reliability, speed, intelligence float64 }

var routingPresets = map[string]routingWeights{
	"balanced": {0.50, 0.25, 0.25},
	"smartest": {0.35, 0.10, 0.55},
	"fastest":  {0.35, 0.55, 0.10},
	"reliable": {0.70, 0.15, 0.15},
}

// ValidRoutingStrategy reports whether s is a storable strategy
// (empty = unset). The panel validates with it.
func ValidRoutingStrategy(s string) bool {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" || s == "priority" || s == "custom" {
		return true
	}
	_, ok := routingPresets[s]
	return ok
}

// OrderProfileChain orders a profile's candidates under its
// strategy. models arrive in manual priority order; stats may be
// nil (unmeasured priors); penalty is the live failure penalty
// (0..10); sample draws reliability from Beta(alpha, beta) —
// tests inject a deterministic draw, production Thompson-samples.
func OrderProfileChain(models []Model, strategy string, stats map[int64]ModelStats,
	penalty func(modelDBID int64) float64, sample func(alpha, beta float64) float64) []Model {
	weights, scored := routingPresets[strings.ToLower(strings.TrimSpace(strategy))]
	if !scored {
		return orderProfileChainWeights(models, routingWeights{}, stats, penalty, sample)
	}
	return orderProfileChainWeights(models, weights, stats, penalty, sample)
}

// orderProfileChainWeights es el motor: pesos ya resueltos (preset,
// custom o ajustados por peak-hours, strategies.go). Pesos cero =
// priority (orden manual demotado por penalización).
func orderProfileChainWeights(models []Model, weights routingWeights, stats map[int64]ModelStats,
	penalty func(modelDBID int64) float64, sample func(alpha, beta float64) float64) []Model {
	if penalty == nil {
		penalty = func(int64) float64 { return 0 }
	}
	scored := weights.reliability+weights.speed+weights.intelligence > 0
	type entry struct {
		model Model
		index int
		score float64
	}
	entries := make([]entry, len(models))
	for i, m := range models {
		entries[i] = entry{model: m, index: i}
	}
	if !scored {
		// priority: dense rank + penalty positions.
		for i := range entries {
			entries[i].score = float64(i+1) + penalty(entries[i].model.DBID)
		}
		sort.SliceStable(entries, func(a, b int) bool {
			if entries[a].score != entries[b].score {
				return entries[a].score < entries[b].score
			}
			return entries[a].index < entries[b].index
		})
	} else {
		if sample == nil {
			sample = SampleBeta
		}
		composites := make([]float64, len(models))
		intelMin, intelMax := math.Inf(1), math.Inf(-1)
		for i, m := range models {
			composites[i] = intelligenceComposite(m.SizeLabel, m.IntelligenceRank)
			intelMin = math.Min(intelMin, composites[i])
			intelMax = math.Max(intelMax, composites[i])
		}
		for i, m := range models {
			st := stats[m.DBID]
			reliability := sample(st.Successes+1, st.Failures+1)
			speed := speedScore(st.TokPerSec, st.AvgTTFBMs)
			intelligence := intelligenceScore(composites[i], intelMin, intelMax)
			budget := ParseBudget(m.MonthlyTokenBudget) * float64(max(1, st.UsableKeys))
			headroom := math.Min(
				headroomFactor(st.MonthlyUsedTokens, budget),
				rateWindowHeadroomFactor(st.WindowUsedFraction))
			base := weights.reliability*reliability +
				weights.speed*speed +
				weights.intelligence*intelligence
			entries[i].score = base * headroom * rateLimitFactor(penalty(m.DBID))
		}
		sort.SliceStable(entries, func(a, b int) bool {
			if entries[a].score != entries[b].score {
				return entries[a].score > entries[b].score
			}
			return entries[a].index < entries[b].index
		})
	}
	out := make([]Model, len(entries))
	for i, e := range entries {
		out[i] = e.model
	}
	return out
}

func speedScore(tokPerSec float64, ttfbMs *float64) float64 {
	if tokPerSec <= 0 && ttfbMs == nil {
		return 0.6 // exploration prior
	}
	throughput := 0.0
	if tokPerSec > 0 {
		throughput = 1 - math.Exp(-tokPerSec/60)
	}
	if ttfbMs == nil {
		return throughput
	}
	ttfb := 1.0
	switch {
	case *ttfbMs <= 300:
		ttfb = 1
	case *ttfbMs >= 5000:
		ttfb = 0
	default:
		ttfb = 1 - (*ttfbMs-300)/(5000-300)
	}
	if tokPerSec <= 0 {
		return ttfb
	}
	return 0.6*throughput + 0.4*ttfb
}

func intelligenceComposite(sizeLabel string, rank int64) float64 {
	tier := map[string]float64{"Frontier": 4, "Large": 3, "Medium": 2, "Small": 1}[sizeLabel]
	return tier*1000 - math.Sqrt(float64(max(int64(1), rank)))*31
}

func intelligenceScore(composite, min, max float64) float64 {
	if max <= min {
		return 1
	}
	return (composite - min) / (max - min)
}

func headroomRamp(remaining float64) float64 {
	const rampStart, floor = 0.2, 0.1
	remaining = math.Max(0, math.Min(1, remaining))
	if remaining >= rampStart {
		return 1
	}
	return floor + (1-floor)*(remaining/rampStart)
}

func headroomFactor(usedTokens, budgetTokens float64) float64 {
	if budgetTokens <= 0 {
		return 1
	}
	return headroomRamp(1 - usedTokens/budgetTokens)
}

func rateWindowHeadroomFactor(usedFraction *float64) float64 {
	if usedFraction == nil || math.IsNaN(*usedFraction) {
		return 1
	}
	return headroomRamp(1 - *usedFraction)
}

func rateLimitFactor(penalty float64) float64 {
	p := math.Min(math.Max(0, penalty), 10)
	return 1 - (p/10)*0.6
}

var budgetRe = regexp.MustCompile(`~?([\d.]+)(?:-([\d.]+))?([mk])(?:[^a-z]|$)`)
var budgetTailRequestRe = regexp.MustCompile(`^\s*(?:rpd|rpm|rph|rps|req|requests?|calls?|messages?|prompts?|neurons?)\b`)
var budgetPerDayRe = regexp.MustCompile(`\b(?:per\s*)?days?\b|\bdaily\b|\b24\s*h(?:rs?|ours?)?\b`)
var budgetParenRe = regexp.MustCompile(`\([^)]*\)`)

// ParseBudget reads a monthly_token_budget label ("~120M",
// "~50-100M", "~500K", "500K tokens/day") as tokens, ported from
// the original's lib/budget.ts: upper bound of a range, magnitude
// unit required (a bare number is a rate, not a budget),
// request-shaped tails ("14.4K rpd") are not token budgets, and a
// per-day cap scales ×30. Unknown labels return 0 = no opinion.
func ParseBudget(label string) float64 {
	head := strings.TrimSpace(budgetParenRe.ReplaceAllString(strings.ToLower(label), ""))
	m := budgetRe.FindStringSubmatchIndex(head)
	if m == nil {
		return 0
	}
	highText := head[m[2]:m[3]]
	if m[4] >= 0 {
		highText = head[m[4]:m[5]]
	}
	high, err := strconv.ParseFloat(highText, 64)
	if err != nil {
		return 0
	}
	tail := head[m[1]:]
	if budgetTailRequestRe.MatchString(tail) {
		return 0
	}
	tokens := high * 1000
	if head[m[6]:m[7]] == "m" {
		tokens = high * 1_000_000
	}
	period := tail
	if i := strings.IndexAny(period, ",·;"); i >= 0 {
		period = period[:i]
	}
	if budgetPerDayRe.MatchString(period) {
		return tokens * 30
	}
	return tokens
}

// SampleBeta draws from Beta(alpha, beta) via two Gamma draws
// (Marsaglia–Tsang), the original's Thompson-sampling step.
func SampleBeta(alpha, beta float64) float64 {
	x := sampleGamma(alpha)
	y := sampleGamma(beta)
	if x+y > 0 {
		return x / (x + y)
	}
	return 0.5
}

func sampleGamma(shape float64) float64 {
	if shape < 1 {
		return sampleGamma(shape+1) * math.Pow(rand.Float64(), 1/shape)
	}
	d := shape - 1.0/3.0
	c := 1 / math.Sqrt(9*d)
	for {
		var x, v float64
		for {
			x = rand.NormFloat64()
			v = 1 + c*x
			if v > 0 {
				break
			}
		}
		v = v * v * v
		u := rand.Float64()
		if u < 1-0.0331*x*x*x*x {
			return d * v
		}
		if math.Log(u) < 0.5*x*x+d*(1-v+math.Log(v)) {
			return d * v
		}
	}
}

// --- live failure penalty (in-memory, like the original) ---

type penaltyEntry struct {
	penalty float64
	lastHit time.Time
}

var penalties = struct {
	sync.Mutex
	byModel map[int64]*penaltyEntry
}{byModel: map[int64]*penaltyEntry{}}

// Sin penalización por saturación (§47): 429/503 overloaded de
// un relay compartido no degrada el modelo en el routing.
const (
	penaltyPerFail = 1.0
	penaltyDecay   = 2 * time.Minute
)

// RecordModelFailure demotes a model: weight positions, capped 10.
func RecordModelFailure(modelDBID int64, weight float64, now time.Time) {
	if modelDBID == 0 {
		return
	}
	penalties.Lock()
	defer penalties.Unlock()
	e := penalties.byModel[modelDBID]
	if e == nil {
		e = &penaltyEntry{}
		penalties.byModel[modelDBID] = e
	}
	e.penalty = math.Min(decayedPenalty(e, now)+weight, 10)
	e.lastHit = now
}

// RecordModelSuccess lifts a model one position.
func RecordModelSuccess(modelDBID int64, now time.Time) {
	if modelDBID == 0 {
		return
	}
	penalties.Lock()
	defer penalties.Unlock()
	if e := penalties.byModel[modelDBID]; e != nil {
		e.penalty = math.Max(0, decayedPenalty(e, now)-1)
		e.lastHit = now
		if e.penalty == 0 {
			delete(penalties.byModel, modelDBID)
		}
	}
}

// ModelPenalty is a model's current demotion, decay applied.
func ModelPenalty(modelDBID int64, now time.Time) float64 {
	penalties.Lock()
	defer penalties.Unlock()
	if e := penalties.byModel[modelDBID]; e != nil {
		return decayedPenalty(e, now)
	}
	return 0
}

func decayedPenalty(e *penaltyEntry, now time.Time) float64 {
	steps := int(now.Sub(e.lastHit) / penaltyDecay)
	if steps <= 0 {
		return e.penalty
	}
	return math.Max(0, e.penalty-float64(steps))
}

// resetPenalties clears the live penalty map (tests).
func resetPenalties() {
	penalties.Lock()
	defer penalties.Unlock()
	penalties.byModel = map[int64]*penaltyEntry{}
}
