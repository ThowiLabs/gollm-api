package llmapi

import (
	"context"
	"fmt"
	"net/http"
	"strings"
)

// Key probes for decision/specialist-only platforms (ronda D1),
// mirroring the original's validateKey behaviour: keyless
// decision providers validate true with the sentinel, nyckel
// credentials are checked on the first request (format checked
// here), 60db checks the free plan, and the rest probe
// GET {base}/models like the chat platforms. A custom key bound
// to decision rows also gets the one-question format probe
// (unlogged), like the original's health pass.

func (s *Service) probeDecisionKey(ctx context.Context, key Key, plain string) (ProbeResult, bool) {
	if key.Platform == "custom" {
		return s.probeCustomKey(ctx, key, plain)
	}
	if decisionKeyless(key.Platform) {
		if isAnonymousKey(plain) {
			return ProbeResult{Status: "healthy"}, true
		}
		return ProbeResult{Status: "error", Error: "plataforma sin key: guarda no-key como key"}, true
	}
	switch key.Platform {
	case "nyckel":
		if nyckelCredRe.MatchString(plain) {
			return ProbeResult{Status: "healthy"}, true
		}
		return ProbeResult{Status: "invalid", Error: "formato esperado: clientId:clientSecret:sentimentFunctionId"}, true
	case "60db":
		if derr := s.checkSixtyDbPlan(ctx, decisionBase(key, SixtyDBBaseURL), plain); derr != nil {
			if derr.status == 401 || derr.status == 403 {
				return ProbeResult{Status: "invalid", Error: derr.message}, true
			}
			return ProbeResult{Status: "error", Error: derr.message}, true
		}
		return ProbeResult{Status: "healthy"}, true
	case "ovh":
		if isAnonymousKey(plain) {
			return ProbeResult{Status: "healthy"}, true
		}
		return ProbeResult{Status: "error", Error: "OVH especialista es sin key: guarda no-key"}, true
	}
	if !IsDecisionPlatform(key.Platform) && SpecialistTask(key.Platform, "") == "" {
		// Specialist platforms overlap chat (cohere/cloudflare);
		// blaze/xkiro are specialist-only.
		if key.Platform != "blaze" && key.Platform != "xkiro" {
			return ProbeResult{}, false
		}
	}
	if _, inChat := Platforms[key.Platform]; inChat && key.BaseURL == nil {
		// Chat probe (GET /models on the chat base) already
		// covers kilo/google/cloudflare/openrouter/cohere.
		return ProbeResult{}, false
	}
	base := decisionProbeBase(key)
	if base == "" {
		return ProbeResult{}, false
	}
	_, _, derr := s.decisionUpstream(ctx, key.Platform, http.MethodGet, base+"/models", bearerHeaders(plain), nil)
	if derr == nil {
		return ProbeResult{Status: "healthy"}, true
	}
	if derr.status == 401 || derr.status == 403 {
		return ProbeResult{Status: "invalid", Error: derr.message}, true
	}
	if derr.status >= 400 && derr.status < 500 {
		// Auth accepted, route shape differs: like search probes,
		// a non-auth 4xx proves the key.
		return ProbeResult{Status: "healthy"}, true
	}
	return ProbeResult{Status: "error", Error: derr.message}, true
}

func decisionProbeBase(key Key) string {
	if key.BaseURL != nil && strings.TrimSpace(*key.BaseURL) != "" {
		return strings.TrimSuffix(strings.TrimSpace(*key.BaseURL), "/")
	}
	switch key.Platform {
	case "munito":
		return MunitoBaseURL
	case "meganova":
		return MegaNovaBaseURL
	case "nutrient":
		return NutrientBaseURL
	case "silvr":
		return SilvrBaseURL
	case "blockrun":
		return BlockRunBaseURL
	case "apinex":
		return ApinexBaseURL
	case "beatapi":
		return BeatapiBaseURL
	case "blaze":
		return BlazeBaseURL
	case "xkiro":
		return XKiroBaseURL
	}
	return ""
}

// probeCustomKey: chat /models probe first (existing behaviour
// via ProbeKey's fallthrough is replaced here only when the key
// serves decision rows); a decision-only endpoint that answers
// /models but not its decision format is marked error with the
// format message, like the original.
func (s *Service) probeCustomKey(ctx context.Context, key Key, plain string) (ProbeResult, bool) {
	store, ok := s.Store.(DecisionStore)
	if !ok {
		return ProbeResult{}, false
	}
	rows, err := store.DecisionModels(ctx)
	if err != nil {
		return ProbeResult{}, false
	}
	var decisionRow *DecisionModel
	for i := range rows {
		if rows[i].Enabled && rows[i].Platform == "custom" && rows[i].KeyID != nil && *rows[i].KeyID == key.ID {
			decisionRow = &rows[i]
			break
		}
	}
	if decisionRow == nil {
		return ProbeResult{}, false
	}
	if key.BaseURL == nil || strings.TrimSpace(*key.BaseURL) == "" {
		return ProbeResult{Status: "error", Error: "la key custom no tiene base_url"}, true
	}
	base := strings.TrimSuffix(strings.TrimSpace(*key.BaseURL), "/")
	checked, probeErr := s.ProbeCustomDecision(ctx, base, plain, decisionRow.ModelID, decisionRow.DecisionFormat)
	if !checked {
		return ProbeResult{}, false
	}
	if probeErr == "" {
		return ProbeResult{Status: "healthy"}, true
	}
	return ProbeResult{Status: "error", Error: fmt.Sprintf("endpoint de decisión: %s", probeErr)}, true
}
