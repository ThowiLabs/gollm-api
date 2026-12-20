package llmapi

import (
	"context"
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Context advertising and max_tokens resolution, mirroring the
// original (services/model-listing.ts, lib/output-cap.ts,
// lib/sampling-params.ts):
//
//   - A model's advertised context is its raw catalog window
//     divided by the router's 1.25 safety factor: the router only
//     accepts a request whose estimated size times that factor
//     fits the raw window, so advertising the raw number lets a
//     harness grow history to sizes the router then turns away.
//   - The virtual auto/fusion/auto:<profile>/auto:<provider>/
//     claude-* entries advertise the servable window of the
//     chain that would actually serve them: the window at
//     least three distinct available models hold (see
//     servableAdvertisedWindow), not the catalog median and
//     not nothing. The median over the whole available
//     catalog advertised 209715 while auto's chain head and
//     google/tokenharbor/numes all serve 1M models, so the
//     owner's harness compacted after a few messages
//     ("Context compacted" again, auto:naga round); and
//     auto:<provider> advertised that same global median for
//     every provider. The router's context-fit filter skips
//     models too small for the request, so a window several
//     chain models hold is one the chain can really serve.
//     A harness that sees no context_length assumes a small
//     default and compacts early even on a 1M model.
//   - max_tokens on the wire is min(requested or platform
//     default, unified cap, provider cap, model cap, learned
//     ceiling, context budget), resolved per served model so
//     failover between models with different limits clamps each
//     hop to its own ceiling instead of riding one invalid value
//     down the chain. Provider/model caps and defaults are
//     operator-configurable in settings.gollm_max_tokens_config,
//     a JSON object keyed by platform or platform/model_id with
//     {"default":N,"cap":N} values (a bare number means cap).

const contextSafetyFactor = 1.25

// advertisedContextWindow is the window a client may actually
// fill for a raw catalog window; 0 stays 0 (unknown).
func advertisedContextWindow(raw int64) int64 {
	if raw <= 0 {
		return 0
	}
	return int64(float64(raw) / contextSafetyFactor)
}

// servableContextWindow is the upper median of known windows
// (kept for the profile fallback path and tests of the old
// statistic).
func servableContextWindow(windows []int64) int64 {
	known := make([]int64, 0, len(windows))
	for _, w := range windows {
		if w > 0 {
			known = append(known, w)
		}
	}
	if len(known) == 0 {
		return 0
	}
	sort.Slice(known, func(i, j int) bool { return known[i] > known[j] })
	return known[len(known)/2]
}

// servableAdvertisedWindow is the context a virtual entry
// (auto, auto:<provider>, auto:<profile>) may honestly
// advertise: a window several distinct servable models hold
// (the third largest once the pool has five or more, the
// upper median for smaller pools), after the 1.25 safety
// division. TPM is a rate limit, not a context window, and
// never caps the advertisement (Groq free TPM 8000 would
// announce an 8k context on a 131072 model and compact
// after a few messages; quota routing enforces TPM). One
// outlier 4M row
// cannot inflate it, and the catalog tail of small models
// that routing only reaches on deep failover cannot drag it
// to the whole-catalog median either: the context-fit
// filter skips too-small models as the request grows, so
// what matters is that several servable models hold the
// advertised window. Tool-capable models form the pool
// whenever any of them has a known window (a harness
// session sends tools, and a big no-tools model cannot
// serve it: auto:naga's 1M rows are no-tools, its known
// tool window is 262144); a pool with no tool model at all
// counts every known window. Duplicate model_ids count
// once, at their largest available window.
func servableAdvertisedWindow(models []Model) int64 {
	return servableWindow(advertisedWindows(models, true, true))
}

// servableGroupWindow is servableAdvertisedWindow for one
// exact model_id living on several providers: rows count
// individually (each is a failover hop), not deduped.
func servableGroupWindow(models []Model) int64 {
	return servableWindow(advertisedWindows(models, false, true))
}

func servableWindow(windows []int64) int64 {
	if len(windows) == 0 {
		return 0
	}
	k := (len(windows) + 1) / 2
	if k > 3 {
		k = 3
	}
	return windows[k-1]
}

// maxAdvertisedWindow is the largest advertised window in
// the pool (max_context_window), tool-capable or not: the
// most the chain could ever hold.
func maxAdvertisedWindow(models []Model) int64 {
	windows := advertisedWindows(models, true, false)
	if len(windows) == 0 {
		return 0
	}
	return windows[0]
}

func maxGroupWindow(models []Model) int64 {
	windows := advertisedWindows(models, false, false)
	if len(windows) == 0 {
		return 0
	}
	return windows[0]
}

// advertisedWindows returns the pool's advertised windows,
// largest first. dedupe collapses duplicate model_ids to
// their largest window; toolPreferred restricts to
// tool-capable models when any has a known window.
func advertisedWindows(models []Model, dedupe, toolPreferred bool) []int64 {
	collect := func(toolOnly bool) []int64 {
		byKey := map[string]int64{}
		for i, m := range models {
			if toolOnly && !m.SupportsTools {
				continue
			}
			adv := advertisedContextWindow(m.ContextWindow)
			if adv == 0 {
				continue
			}
			key := m.ModelID
			if !dedupe {
				key = m.Platform + "/" + strconv.Itoa(i)
			}
			if adv > byKey[key] {
				byKey[key] = adv
			}
		}
		windows := make([]int64, 0, len(byKey))
		for _, w := range byKey {
			windows = append(windows, w)
		}
		sort.Slice(windows, func(i, j int) bool { return windows[i] > windows[j] })
		return windows
	}
	if toolPreferred {
		if windows := collect(true); len(windows) > 0 {
			return windows
		}
	}
	return collect(false)
}

// keyPlatformStore is the optional Store extension reporting
// which platforms hold at least one enabled key, so listing
// availability and the auto window only count servable models.
type keyPlatformStore interface {
	KeyPlatforms(ctx context.Context) (map[string]bool, error)
}

// availableModels filters enabled catalog rows to those a
// request could actually serve (platform holds an enabled key).
// Stores without the extension count every enabled row.
func (s *Service) availableModels(ctx context.Context, models []Model) []Model {
	kps, ok := s.Store.(keyPlatformStore)
	if !ok {
		return models
	}
	platforms, err := kps.KeyPlatforms(ctx)
	if err != nil || len(platforms) == 0 {
		return models
	}
	disabled := s.disabledProviders(ctx)
	out := make([]Model, 0, len(models))
	for _, m := range models {
		if platforms[m.Platform] && !disabled[m.Platform] {
			out = append(out, m)
		}
	}
	if len(out) == 0 {
		return models
	}
	return out
}

// autoContextWindow is the advertised window for the virtual
// auto entries: the servable window of the available pool.
func (s *Service) autoContextWindow(ctx context.Context, models []Model) int64 {
	return servableAdvertisedWindow(s.availableModels(ctx, models))
}

// autoMaxContextWindow is the largest advertised window among
// available models in the same pool, capped by TPM.
func (s *Service) autoMaxContextWindow(ctx context.Context, models []Model) int64 {
	return maxAdvertisedWindow(s.availableModels(ctx, models))
}

// providerContextWindow is the advertised window for
// auto:<provider>: that provider's own available models,
// never the global pool. Returns 0 when the provider has no
// available model with a known window.
func (s *Service) providerContextWindow(ctx context.Context, platform string, models []Model) (window, maxWindow int64) {
	var mine []Model
	for _, m := range s.availableModels(ctx, models) {
		if m.Platform == platform {
			mine = append(mine, m)
		}
	}
	return servableAdvertisedWindow(mine), maxAdvertisedWindow(mine)
}

// groupContextWindow is the advertised window for an exact
// model_id that may live on several providers: the servable
// window of its available rows (the router tries every row
// and the context-fit filter skips too-small ones), or of
// all its rows when none is available.
func (s *Service) groupContextWindow(ctx context.Context, modelID string, models []Model) (window, maxWindow int64) {
	var available, all []Model
	availableSet := map[int64]bool{}
	for _, m := range s.availableModels(ctx, models) {
		availableSet[m.DBID] = true
	}
	for _, m := range models {
		if m.ModelID != modelID {
			continue
		}
		all = append(all, m)
		if availableSet[m.DBID] {
			available = append(available, m)
		}
	}
	pool := available
	if len(pool) == 0 {
		pool = all
	}
	return servableGroupWindow(pool), maxGroupWindow(pool)
}

// profileContextStore is the optional Store extension
// reporting a profile's enabled models for auto:<profile>.
type profileContextStore interface {
	ProfileContextModels(ctx context.Context) (map[string][]Model, error)
}

// profileContextWindow is the advertised window for
// auto:<profile>: the servable window of the profile's
// available models. A profile whose models hold no usable
// key advertises 0 (not the global auto window: routing it
// would 503, and a borrowed window is what made harnesses
// compact against a chain that cannot serve). Stores
// without the extension fall back to the auto window.
func (s *Service) profileContextWindow(ctx context.Context, name string, models []Model, fallback int64) (window, maxWindow int64) {
	pcs, ok := s.Store.(profileContextStore)
	if !ok {
		return fallback, fallback
	}
	byProfile, err := pcs.ProfileContextModels(ctx)
	if err != nil {
		return fallback, fallback
	}
	profileModels, found := byProfile[name]
	if !found {
		return fallback, fallback
	}
	available := s.availableModels(ctx, profileModels)
	// availableModels returns its input when no platform has
	// a key; distinguish that from a real available subset.
	if kps, ok := s.Store.(keyPlatformStore); ok {
		if platforms, err := kps.KeyPlatforms(ctx); err == nil && len(platforms) > 0 {
			disabled := s.disabledProviders(ctx)
			var servable []Model
			for _, m := range profileModels {
				if platforms[m.Platform] && !disabled[m.Platform] {
					servable = append(servable, m)
				}
			}
			available = servable
		}
	}
	return servableAdvertisedWindow(available), maxAdvertisedWindow(available)
}

// resolveAdvertisedWindow resolves a virtual model id
// (auto, fusion, claude-*, auto:<provider>, auto:<profile>)
// to the window/max/availability every listing surface must
// agree on. Provider wins over a same-named profile, as in
// routing (§52). found=false means the id is not virtual.
func (s *Service) resolveAdvertisedWindow(ctx context.Context, id string, models []Model) (window, maxWindow int64, available, found bool) {
	availableSet := map[int64]bool{}
	for _, m := range s.availableModels(ctx, models) {
		availableSet[m.DBID] = true
	}
	anyAvailable := len(availableSet) > 0
	switch {
	case id == "auto" || id == "fusion" || strings.HasPrefix(strings.ToLower(id), "claude-"):
		return s.autoContextWindow(ctx, models), s.autoMaxContextWindow(ctx, models), anyAvailable, true
	case strings.HasPrefix(id, "auto:"):
		name := strings.TrimPrefix(id, "auto:")
		isProvider := false
		providerAvailable := false
		for _, m := range models {
			if m.Platform == name {
				isProvider = true
				if availableSet[m.DBID] {
					providerAvailable = true
				}
			}
		}
		if isProvider {
			w, mw := s.providerContextWindow(ctx, name, models)
			return w, mw, providerAvailable, true
		}
		if ps, ok := s.Store.(ProfileStore); ok {
			names, err := ps.ProfileNames(ctx)
			if err == nil {
				for _, n := range names {
					if n == name {
						w, mw := s.profileContextWindow(ctx, name, models, s.autoContextWindow(ctx, models))
						return w, mw, w > 0, true
					}
				}
				return 0, 0, false, false
			}
		}
		w, mw := s.profileContextWindow(ctx, name, models, s.autoContextWindow(ctx, models))
		return w, mw, w > 0, true
	}
	return 0, 0, false, false
}

// virtualModelIDs lists auto:<provider> (available providers)
// and auto:<profile> ids in listing order, provider winning
// a name collision, for surfaces that enumerate virtuals.
func (s *Service) virtualModelIDs(ctx context.Context, models []Model) []string {
	availableSet := map[int64]bool{}
	for _, m := range s.availableModels(ctx, models) {
		availableSet[m.DBID] = true
	}
	disabled := s.disabledProviders(ctx)
	seen := map[string]bool{}
	var out []string
	for _, m := range models {
		id := "auto:" + m.Platform
		if !availableSet[m.DBID] || disabled[m.Platform] || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	if ps, ok := s.Store.(ProfileStore); ok {
		if names, err := ps.ProfileNames(ctx); err == nil {
			for _, name := range names {
				id := "auto:" + name
				if seen[id] {
					continue
				}
				seen[id] = true
				out = append(out, id)
			}
		}
	}
	return out
}

// --- max_tokens resolution ---

type maxTokensPolicy struct {
	Default int64 `json:"default"`
	Cap     int64 `json:"cap"`
}

// builtinMaxTokensPolicies are the platform floors/ceilings the
// original hard-codes (sampling-params.ts) plus TokenHarbor,
// which the original does not carry: its gateway defaults
// output to 32000 and caps the free lineup at 128000 (its model
// pages and opencode integration doc), so a harness asking
// 128000+ is clamped instead of 400ing on every hop.
var builtinMaxTokensPolicies = map[string]maxTokensPolicy{
	"cloudflare":  {Default: 8192},
	"inferbase":   {Default: 1024, Cap: 1024},
	"gizmo":       {Default: 1024, Cap: 32768},
	"moondream":   {Cap: 4096},
	"tokenharbor": {Default: 32000, Cap: 128000},
	// CommandCode (§57): salida típica 128K en el catálogo alpha;
	// flint/glyph declaran más y llevan cap propio abajo.
	"commandcode": {Default: 32000, Cap: 131072},
}

// builtinModelMaxTokensCaps are per-model output ceilings known
// from the provider's own catalog (TokenHarbor model pages:
// DeepSeek V4/V4.1 Flash and MiMo V2.6 Flash, 128K out).
var builtinModelMaxTokensCaps = map[string]int64{
	"tokenharbor/deepseek-v4.1-flash:free":   128000,
	"tokenharbor/deepseek-v4-flash:free":     128000,
	"tokenharbor/mimo-v2.6-flash:free":       128000,
	"commandcode/recursive/flint-v1.1:free":  235929,
	"commandcode/stealth/glyph-cluster:free": 256000,
}

// maxTokensConfigSetting is the settings row with the operator's
// per-provider / per-model max_tokens defaults and caps.
const maxTokensConfigSetting = "gollm_max_tokens_config"

func (s *Service) maxTokensConfig(ctx context.Context) map[string]maxTokensPolicy {
	raw := s.setting(ctx, maxTokensConfigSetting)
	if raw == "" {
		return nil
	}
	var flexible map[string]json.RawMessage
	if json.Unmarshal([]byte(raw), &flexible) != nil {
		return nil
	}
	out := make(map[string]maxTokensPolicy, len(flexible))
	for key, value := range flexible {
		var policy maxTokensPolicy
		if json.Unmarshal(value, &policy) == nil && (policy.Default > 0 || policy.Cap > 0) {
			out[strings.ToLower(strings.TrimSpace(key))] = policy
			continue
		}
		var capOnly int64
		if json.Unmarshal(value, &capOnly) == nil && capOnly > 0 {
			out[strings.ToLower(strings.TrimSpace(key))] = maxTokensPolicy{Cap: capOnly}
		}
	}
	return out
}

// unifiedMaxTokensCap resolves settings.unified_max_tokens like
// the original: off/0/unset = no cap, auto = 32768, an explicit
// integer verbatim.
func (s *Service) unifiedMaxTokensCap(ctx context.Context) int64 {
	value := strings.ToLower(s.setting(ctx, "unified_max_tokens"))
	switch value {
	case "", "off", "0":
		return 0
	case "auto":
		return 32768
	}
	if n, err := strconv.ParseInt(value, 10, 64); err == nil && n > 0 {
		return n
	}
	return 0
}

// learnedOutputCaps remembers per platform/model ceilings named
// in provider rejections (the original's output-cap.ts): the
// catalog has no output-limit column, so the first rejection
// teaches the ceiling and later requests clamp to it. A restart
// forgets; the first request after it relearns via the retry.
var learnedOutputCaps = struct {
	sync.Mutex
	byRoute map[string]int64
}{byRoute: map[string]int64{}}

func learnOutputCap(platform, modelID string, ceiling int64) {
	if ceiling < 1024 {
		return
	}
	key := platform + "/" + modelID
	learnedOutputCaps.Lock()
	defer learnedOutputCaps.Unlock()
	if current, ok := learnedOutputCaps.byRoute[key]; !ok || ceiling < current {
		learnedOutputCaps.byRoute[key] = ceiling
	}
}

func learnedOutputCap(platform, modelID string) int64 {
	learnedOutputCaps.Lock()
	defer learnedOutputCaps.Unlock()
	return learnedOutputCaps.byRoute[platform+"/"+modelID]
}

// resolveMaxTokensFor clamps (or floors) fields["max_tokens"]
// for the model about to be tried: min(requested or default,
// unified cap, provider cap, model cap, learned ceiling,
// context budget). With no requested value and no default
// anywhere, the field stays absent like the original.
func (s *Service) resolveMaxTokensFor(ctx context.Context, model Model, fields map[string]json.RawMessage, estimatedInput int64) {
	config := s.maxTokensConfig(ctx)
	providerCfg := config[strings.ToLower(model.Platform)]
	modelCfg := config[strings.ToLower(model.Platform+"/"+model.ModelID)]
	builtin := builtinMaxTokensPolicies[model.Platform]

	var requested int64
	if v, ok := fields["max_tokens"]; ok {
		_ = json.Unmarshal(v, &requested)
	}
	resolved := requested
	if resolved <= 0 {
		resolved = modelCfg.Default
	}
	if resolved <= 0 {
		resolved = providerCfg.Default
	}
	if resolved <= 0 {
		resolved = builtin.Default
	}
	if resolved <= 0 {
		return
	}
	caps := []int64{
		s.unifiedMaxTokensCap(ctx),
		providerCfg.Cap,
		modelCfg.Cap,
		builtin.Cap,
		builtinModelMaxTokensCaps[model.Platform+"/"+model.ModelID],
		learnedOutputCap(model.Platform, model.ModelID),
	}
	if model.ContextWindow > 0 && estimatedInput > 0 {
		if budget := model.ContextWindow - estimatedInput; budget > 0 {
			caps = append(caps, budget)
		}
	}
	for _, capVal := range caps {
		if capVal > 0 && resolved > capVal {
			resolved = capVal
		}
	}
	if resolved < 1 {
		resolved = 1
	}
	enc, _ := json.Marshal(resolved)
	fields["max_tokens"] = enc
}
