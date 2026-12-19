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
//   - The virtual auto/fusion/auto:<profile>/claude-* entries
//     advertise the upper median of the available models'
//     advertised windows, not the max and not nothing: a harness
//     that sees no context_length assumes a small default
//     (opencode assumes 200k and compacts around 170k) even when
//     the served model holds 1M, which is exactly the premature
//     "Context compacted" the owner hit through auto while
//     TokenHarbor direct reported 1048576.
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

// servableContextWindow is the upper median of known windows.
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
// entries: upper median of available models' advertised windows.
func (s *Service) autoContextWindow(ctx context.Context, models []Model) int64 {
	available := s.availableModels(ctx, models)
	// One window per model_id: the representative row a pinned
	// request would land on (available first, then smartest).
	byID := map[string]Model{}
	for _, m := range available {
		cur, ok := byID[m.ModelID]
		if !ok || m.IntelligenceRank < cur.IntelligenceRank {
			byID[m.ModelID] = m
		}
	}
	windows := make([]int64, 0, len(byID))
	for _, m := range byID {
		windows = append(windows, advertisedContextWindow(m.ContextWindow))
	}
	return servableContextWindow(windows)
}

// autoMaxContextWindow is the largest advertised window among
// available tool-capable models, capped by TPM (the router skips
// a model whose TPM cannot hold the request).
func (s *Service) autoMaxContextWindow(ctx context.Context, models []Model) int64 {
	var best int64
	for _, m := range s.availableModels(ctx, models) {
		if !m.SupportsTools {
			continue
		}
		adv := advertisedContextWindow(m.ContextWindow)
		if adv == 0 {
			continue
		}
		if m.TPMLimit != nil && *m.TPMLimit > 0 && *m.TPMLimit < adv {
			adv = *m.TPMLimit
		}
		if adv > best {
			best = adv
		}
	}
	return best
}

// profileContextStore is the optional Store extension reporting
// raw context windows per profile name for auto:<profile>.
type profileContextStore interface {
	ProfileContextWindows(ctx context.Context) (map[string][]int64, error)
}

func (s *Service) profileContextWindow(ctx context.Context, name string, fallback int64) int64 {
	if pcs, ok := s.Store.(profileContextStore); ok {
		if byProfile, err := pcs.ProfileContextWindows(ctx); err == nil {
			windows := make([]int64, 0, len(byProfile[name]))
			for _, raw := range byProfile[name] {
				windows = append(windows, advertisedContextWindow(raw))
			}
			if ctxWin := servableContextWindow(windows); ctxWin > 0 {
				return ctxWin
			}
		}
	}
	return fallback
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
}

// builtinModelMaxTokensCaps are per-model output ceilings known
// from the provider's own catalog (TokenHarbor model pages:
// DeepSeek V4/V4.1 Flash and MiMo V2.6 Flash, 128K out).
var builtinModelMaxTokensCaps = map[string]int64{
	"tokenharbor/deepseek-v4.1-flash:free": 128000,
	"tokenharbor/deepseek-v4-flash:free":   128000,
	"tokenharbor/mimo-v2.6-flash:free":     128000,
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
