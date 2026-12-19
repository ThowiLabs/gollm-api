package llmapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"
)

// Decision models (ronda D1): POST /v1/decisions, POST
// /v1/systemone (alias) and GET /v1/decisions/models, ported in
// semantics from the original's services/decision.ts +
// routes/proxy.ts (pinned c40b958), not its code.
//
// A decision model answers typed questions about `state` (choice,
// noul, score) with probabilities instead of generated text, in
// the "System One" shape {model?, state, questions:{id:{type,
// instructions, criteria?}}}; Cloudflare Clairic instead extracts
// typed `fields`. Rows are media_models modality='decision',
// maintained by the catalog's decisionModels registry
// (internal/portability) or registered by hand in the panel's
// Decisiones resource (custom endpoints pick a wire format:
// 'decide' POST {base_url}/decide, or 'systemone' POST
// {base_url}/systemone). Keys live in the normal api_keys pool
// under each platform; halx/aisense/classifierdev/tanod are
// keyless (the stored 'no-key' sentinel activates them, no
// credential is sent). Routing: pinned model/row, else every
// enabled model in priority order (nyckel and meganova are
// pin-only, Clairic only serves fields), then every
// healthy/unknown enabled key of the platform not in cooldown
// and inside its monthly caps (admission estimate 500 tokens).
// Failover across keys and models; a 400/422 moves to the next
// model. Cooldowns per (platform, model, key): 401/403 1h,
// 402 12h source 'credit', 429 Retry-After or 60s. Every attempt
// logs to decision_requests (original format) and a served
// decision settles into key_monthly_usage directly — NOT a
// requests row, exactly like the original, so chat analytics
// stay clean while monthly caps and /v1/usage see the spend.

const (
	decisionFetchTimeout  = 30 * time.Second
	decisionRateCooldown  = 60 * time.Second
	decisionBadKeyCool    = time.Hour
	decisionNoCreditCool  = 12 * time.Hour
	decisionEstimatedToks = 500
	clairicModel          = "@cf/cloudflare/clairic"
)

// DecisionPlatforms are the platforms with a decision adapter
// (the original's ADAPTERS keys), with display names and keyless
// flags. custom is the user's own endpoint.
var DecisionPlatforms = []struct {
	Platform string
	Name     string
	Keyless  bool
}{
	{"60db", "60db", false},
	{"nyckel", "Nyckel", false},
	{"munito", "Munito AI", false},
	{"meganova", "MegaNova", false},
	{"kilo", "Kilo Gateway", false},
	{"nutrient", "Nutrient", false},
	{"tanod", "Tanod", true},
	{"silvr", "SilvR AI", false},
	{"google", "Google AI Studio (Gemini)", false},
	{"classifierdev", "classifier.dev", true},
	{"halx", "HAL-X", true},
	{"aisense", "AI SENSE", true},
	{"blockrun", "BlockRun", false},
	{"apinex", "APINex", false},
	{"beatapi", "BeatAPI", false},
	{"cloudflare", "Cloudflare Workers AI", false},
	{"openrouter", "OpenRouter", false},
}

// IsDecisionPlatform reports whether platform has a decision
// adapter (custom included).
func IsDecisionPlatform(platform string) bool {
	if platform == "custom" {
		return true
	}
	for _, p := range DecisionPlatforms {
		if p.Platform == platform {
			return true
		}
	}
	return false
}

// DecisionPlatformName is the display name, or the platform.
func DecisionPlatformName(platform string) string {
	for _, p := range DecisionPlatforms {
		if p.Platform == platform {
			return p.Name
		}
	}
	return platform
}

func decisionKeyless(platform string) bool {
	for _, p := range DecisionPlatforms {
		if p.Platform == platform {
			return p.Keyless
		}
	}
	return false
}

// Decision base URLs, from the original's provider files. Vars so
// tests can point adapters at a mock; a key's own base_url also
// overrides its platform base (relay/mock, like search).
var (
	SixtyDBBaseURL         = "https://api.60db.ai"
	NyckelBaseURL          = "https://www.nyckel.com"
	MunitoBaseURL          = "https://api.munito.ai/inference/v1"
	MegaNovaBaseURL        = "https://api.meganova.ai/v1"
	KiloDecisionBaseURL    = "https://api.kilo.ai/api/gateway/v1"
	NutrientBaseURL        = "https://api.nutrient.io/ai/v1"
	TanodBaseURL           = "https://tanod.dev/v1"
	SilvrBaseURL           = "https://api.silvrai.net/v1"
	GoogleDecisionBaseURL  = "https://generativelanguage.googleapis.com/v1beta"
	ClassifierDevBaseURL   = "https://classifier.dev/v1"
	HalXBaseURL            = "https://api.hal-x.ai/v1"
	AISenseBaseURL         = "https://aisenseapi.com/services/v1"
	BlockRunBaseURL        = "https://api.blockrun.ai/v1"
	ApinexBaseURL          = "https://api.apinex.bond/v1"
	BeatapiBaseURL         = "https://api.beatapi.io/v1"
	CloudflareDecisionBase = "https://api.cloudflare.com/client/v4"
	OpenRouterDecisionBase = "https://openrouter.ai/api/alpha"
	OpenRouterChatBaseURL  = "https://openrouter.ai/api/v1"
)

// DecisionModel is one media_models modality='decision' row as
// routing and the models listing need it.
type DecisionModel struct {
	MediaModel
	Enabled         bool
	KeyCount        int64
	HealthyKeyCount int64
	DecisionsMonth  int64
	ContextWindow   *int64
	// KeyHealthError is the bound custom key's last_health_error
	// when that key is enabled but not healthy/unknown (the
	// original's failing-custom 503 guidance).
	KeyHealthError string
}

// DecisionAttempt is one upstream try, logged to
// decision_requests (see DBStore.RecordDecision).
type DecisionAttempt struct {
	ModelID       string
	Platform      string
	KeyID         *int64
	Status        string // ok|error
	LatencyMs     int64
	QuestionCount int64
	InputTokens   int64
	ClientAgent   string
	Error         string
}

// DecisionStore is the optional Store extension for decisions.
type DecisionStore interface {
	// DecisionModels returns every modality='decision' row
	// (enabled or not) in priority order, with key counts.
	DecisionModels(ctx context.Context) ([]DecisionModel, error)
	RecordDecision(ctx context.Context, attempt DecisionAttempt)
	// ReserveMonthlyCalls is the original's specialist allowance
	// (nyckel 100/month per account, settings-backed).
	ReserveMonthlyCalls(ctx context.Context, provider, account string, units int64) bool
}

// DecisionOptions mirrors the original DecisionOptions (minus
// skipPlatforms, which only decision routing for chat used).
type DecisionOptions struct {
	Model       string // ""|auto|<model id>
	RowID       int64  // panel test: pin one row
	ClientAgent string
}

type decisionError struct {
	status     int
	message    string
	code       string
	retryAfter int64 // seconds, 0 = unstated
}

func (e *decisionError) Error() string { return e.message }

func decisionErrResult(status int, message, code string, retryAfter int64) Result {
	typ := "server_error"
	switch status {
	case 400:
		typ = "invalid_request_error"
	case 429:
		typ = "rate_limit_error"
	}
	errObj := map[string]any{"message": "decision error: " + message, "type": typ}
	if code != "" {
		errObj["code"] = code
	}
	body, _ := json.Marshal(map[string]any{"error": errObj})
	return Result{Status: status, Body: body, RetryAfterSec: retryAfter}
}

type decisionQuestion struct {
	Type         string                     `json:"type"`
	Instructions json.RawMessage            `json:"instructions"`
	Criteria     json.RawMessage            `json:"criteria,omitempty"`
	Extra        map[string]json.RawMessage `json:"-"`
}

type decisionField struct {
	Type         string  `json:"type"`
	Instructions *string `json:"instructions,omitempty"`
	Decimals     *int    `json:"decimals,omitempty"`
	Unit         *string `json:"unit,omitempty"`
}

type decisionRequest struct {
	Model     string
	State     json.RawMessage
	Questions map[string]decisionQuestion
	Fields    map[string]decisionField
	// Order preserves question order as sent (JSON object order),
	// for adapters that answer one call per question.
	Order []string
}

func isClairic(model string) bool {
	return model == clairicModel || model == clairicModel+"-flash"
}

// parseDecisionBody validates like the original's zod schema:
// model optional non-empty, state required (not null/""), exactly
// one of questions (1..64, type choice|noul|score, instructions
// required) or fields (1..64, type text|number, strict keys,
// text state). Extra question keys pass through (passthrough).
func parseDecisionBody(raw []byte) (*decisionRequest, string) {
	var top map[string]json.RawMessage
	if json.Unmarshal(raw, &top) != nil || top == nil {
		return nil, "body: Invalid JSON"
	}
	req := &decisionRequest{}
	var problems []string
	if v, ok := top["model"]; ok {
		if json.Unmarshal(v, &req.Model) != nil || req.Model == "" {
			problems = append(problems, "model: model must be a non-empty string")
		}
	}
	state, ok := top["state"]
	if !ok || string(state) == "null" || string(state) == `""` {
		problems = append(problems, "state: state is required")
	} else {
		req.State = state
	}
	questionsRaw, hasQuestions := top["questions"]
	fieldsRaw, hasFields := top["fields"]
	if hasQuestions == hasFields {
		problems = append(problems, "body: Send either questions or fields")
	}
	if hasQuestions && !hasFields {
		var qs map[string]map[string]json.RawMessage
		if json.Unmarshal(questionsRaw, &qs) != nil || qs == nil {
			problems = append(problems, "questions: questions must be an object")
		} else {
			if len(qs) < 1 || len(qs) > 64 {
				problems = append(problems, "questions: questions must hold 1 to 64 entries")
			}
			req.Questions = map[string]decisionQuestion{}
			for id, q := range qs {
				if id == "" || len(id) > 100 {
					problems = append(problems, "questions: question ids must hold 1 to 100 characters")
				}
				var dq decisionQuestion
				dq.Extra = map[string]json.RawMessage{}
				for k, v := range q {
					switch k {
					case "type":
						_ = json.Unmarshal(v, &dq.Type)
					case "instructions":
						dq.Instructions = v
					case "criteria":
						dq.Criteria = v
					default:
						dq.Extra[k] = v
					}
				}
				if dq.Type != "choice" && dq.Type != "noul" && dq.Type != "score" {
					problems = append(problems, fmt.Sprintf("questions.%s.type: type must be choice, noul or score", id))
				}
				if len(dq.Instructions) == 0 || string(dq.Instructions) == "null" || string(dq.Instructions) == `""` {
					problems = append(problems, fmt.Sprintf("questions.%s.instructions: instructions is required", id))
				}
				req.Questions[id] = dq
			}
			req.Order = orderedKeys(questionsRaw)
		}
	}
	if hasFields && !hasQuestions {
		var fs map[string]map[string]json.RawMessage
		if json.Unmarshal(fieldsRaw, &fs) != nil || fs == nil {
			problems = append(problems, "fields: fields must be an object")
		} else {
			if len(fs) < 1 || len(fs) > 64 {
				problems = append(problems, "fields: fields must hold 1 to 64 entries")
			}
			req.Fields = map[string]decisionField{}
			for id, f := range fs {
				if id == "" || len(id) > 100 {
					problems = append(problems, "fields: field ids must hold 1 to 100 characters")
				}
				var df decisionField
				for k, v := range f {
					switch k {
					case "type":
						_ = json.Unmarshal(v, &df.Type)
					case "instructions":
						var s string
						if json.Unmarshal(v, &s) != nil || len(s) > 2000 {
							problems = append(problems, fmt.Sprintf("fields.%s.instructions: instructions must be a string up to 2000 characters", id))
						} else {
							df.Instructions = &s
						}
					case "decimals":
						var n float64
						if json.Unmarshal(v, &n) != nil || n != math.Trunc(n) || n < 0 || n > 10 {
							problems = append(problems, fmt.Sprintf("fields.%s.decimals: decimals must be an integer 0 to 10", id))
						} else {
							d := int(n)
							df.Decimals = &d
						}
					case "unit":
						var s string
						if json.Unmarshal(v, &s) != nil || len(s) > 100 {
							problems = append(problems, fmt.Sprintf("fields.%s.unit: unit must be a string up to 100 characters", id))
						} else {
							df.Unit = &s
						}
					default:
						problems = append(problems, fmt.Sprintf("fields.%s: unknown field %q", id, k))
					}
				}
				if df.Type != "text" && df.Type != "number" {
					problems = append(problems, fmt.Sprintf("fields.%s.type: type must be text or number", id))
				}
				req.Fields[id] = df
			}
			req.Order = orderedKeys(fieldsRaw)
		}
		var stateText string
		if json.Unmarshal(req.State, &stateText) != nil {
			problems = append(problems, "body: Extraction requires text state")
		}
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		return nil, strings.Join(problems, "; ")
	}
	return req, ""
}

// orderedKeys returns a JSON object's keys in document order.
func orderedKeys(raw json.RawMessage) []string {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return nil
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil
	}
	var keys []string
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return keys
		}
		if key, ok := tok.(string); ok {
			keys = append(keys, key)
		}
		var skip json.RawMessage
		if dec.Decode(&skip) != nil {
			return keys
		}
	}
	return keys
}

func (q decisionQuestion) instructionsText() string {
	var s string
	if json.Unmarshal(q.Instructions, &s) == nil {
		return s
	}
	return string(q.Instructions)
}

// criteriaMap decodes criteria as an object, preserving order.
func (q decisionQuestion) criteriaMap() (map[string]json.RawMessage, []string, bool) {
	if len(q.Criteria) == 0 {
		return nil, nil, false
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(q.Criteria, &m) != nil || m == nil {
		return nil, nil, false
	}
	return m, orderedKeys(q.Criteria), true
}

func (r *decisionRequest) stateText() (string, bool) {
	var s string
	if json.Unmarshal(r.State, &s) == nil {
		return s, true
	}
	return "", false
}

// questionsJSON re-renders questions as sent (extra keys kept).
func (r *decisionRequest) questionsJSON() json.RawMessage {
	out := map[string]map[string]json.RawMessage{}
	for id, q := range r.Questions {
		m := map[string]json.RawMessage{}
		for k, v := range q.Extra {
			m[k] = v
		}
		typ, _ := json.Marshal(q.Type)
		m["type"] = typ
		m["instructions"] = q.Instructions
		if len(q.Criteria) > 0 {
			m["criteria"] = q.Criteria
		}
		out[id] = m
	}
	encoded, _ := json.Marshal(out)
	return encoded
}

func (r *decisionRequest) fieldsJSON() json.RawMessage {
	encoded, _ := json.Marshal(r.Fields)
	return encoded
}

type decisionOutcome struct {
	answers      map[string]json.RawMessage
	inputTokens  int64
	outputTokens int64
	modelVersion string
	truncated    *bool
}

// Decisions runs POST /v1/decisions and /v1/systemone.
func (s *Service) Decisions(ctx context.Context, raw []byte) Result {
	req, problem := parseDecisionBody(raw)
	if problem != "" {
		body, _ := json.Marshal(map[string]any{"error": map[string]any{
			"message": "Invalid request: " + problem,
			"type":    "invalid_request_error",
		}})
		return Result{Status: 400, Body: body}
	}
	return s.RunDecision(ctx, req, DecisionOptions{Model: req.Model})
}

// DecisionsPinned runs one decision body pinned to a row id
// (panel test, client_agent=dashboard).
func (s *Service) DecisionsPinned(ctx context.Context, raw []byte, rowID int64) Result {
	req, problem := parseDecisionBody(raw)
	if problem != "" {
		return decisionErrResult(400, "Invalid request: "+problem, "", 0)
	}
	return s.RunDecision(ctx, req, DecisionOptions{RowID: rowID, ClientAgent: "dashboard"})
}

// RunDecision is the chain walk, also used by the panel test
// (RowID pin, ClientAgent "dashboard").
func (s *Service) RunDecision(ctx context.Context, req *decisionRequest, opts DecisionOptions) Result {
	store, ok := s.Store.(DecisionStore)
	if !ok {
		return decisionErrResult(501, "decisions are not available in this store", "decision_unavailable", 0)
	}
	extraction := req.Fields != nil
	if !extraction && isClairic(opts.Model) {
		return decisionErrResult(400, "Clairic requires fields, not questions", "", 0)
	}
	if extraction && opts.Model != "" && opts.Model != "auto" && !isClairic(opts.Model) {
		return decisionErrResult(400, "This model does not support extraction fields", "", 0)
	}
	rows, err := store.DecisionModels(ctx)
	if err != nil {
		return decisionErrResult(502, err.Error(), "decision_store_error", 0)
	}
	chain, chainErr := decisionChain(rows, opts, extraction)
	if chainErr != nil {
		return decisionErrResult(chainErr.status, chainErr.message, chainErr.code, 0)
	}
	questionCount := int64(len(req.Questions))
	if extraction {
		questionCount = int64(len(req.Fields))
	}

	var lastErr *decisionError
	attempted := 0
	var retryHint int64
	for _, row := range chain {
		keys, err := s.Store.KeysFor(ctx, Model{Platform: row.Platform, ModelID: row.ModelID, KeyID: row.KeyID})
		if err != nil {
			continue
		}
		for _, key := range keys {
			if key.Status != "" && key.Status != "healthy" && key.Status != "unknown" {
				continue
			}
			plain, err := s.decrypt(key)
			if err != nil || plain == "" {
				continue
			}
			if qs, ok := s.Store.(QuotaStore); ok {
				verdict, qerr := qs.CheckQuota(ctx,
					Model{Platform: row.Platform, ModelID: row.ModelID}, key, decisionEstimatedToks, s.now())
				if qerr == nil && !verdict.Allowed {
					lastErr = &decisionError{status: 429, message: "Monthly key budget exhausted", code: "quota_exceeded"}
					retryHint = SecondsUntilNextMonth(s.now())
					continue
				}
			}
			attempted++
			started := s.now()
			var out *decisionOutcome
			var aerr *decisionError
			if extraction {
				out, aerr = s.extractClairic(ctx, row, key, plain, req)
			} else {
				out, aerr = s.decisionAdapter(ctx, row, key, plain, req)
			}
			latency := s.now().Sub(started).Milliseconds()
			keyID := key.ID
			if aerr == nil {
				store.RecordDecision(ctx, DecisionAttempt{
					ModelID: row.ModelID, Platform: row.Platform, KeyID: &keyID,
					Status: "ok", LatencyMs: latency, QuestionCount: questionCount,
					InputTokens: out.inputTokens, ClientAgent: opts.ClientAgent,
				})
				body := map[string]any{
					"object":   "decision",
					"model":    row.ModelID,
					"provider": row.Platform,
					"answers":  out.answers,
					"usage": map[string]any{
						"input_tokens":  out.inputTokens,
						"output_tokens": out.outputTokens,
					},
				}
				if out.modelVersion != "" {
					body["model_version"] = out.modelVersion
				}
				if out.truncated != nil {
					body["truncated"] = *out.truncated
				}
				encoded, _ := json.Marshal(body)
				return Result{Status: 200, Body: encoded,
					Platform: row.Platform, ServedModel: row.ModelID, ModelDBID: row.DBID,
					KeyLabel: key.Label, KeyID: key.ID,
					InputTokens: out.inputTokens, OutputTokens: out.outputTokens}
			}
			store.RecordDecision(ctx, DecisionAttempt{
				ModelID: row.ModelID, Platform: row.Platform, KeyID: &keyID,
				Status: "error", LatencyMs: latency, QuestionCount: questionCount,
				ClientAgent: opts.ClientAgent, Error: truncate(aerr.message, 300),
			})
			s.decisionCooldown(ctx, row, key.ID, aerr)
			lastErr = aerr
			if aerr.status == 429 && aerr.retryAfter > 0 {
				retryHint = aerr.retryAfter
			}
			if ctx.Err() != nil {
				return decisionErrResult(499, "decision cancelled by the client", "", 0)
			}
			// Malformed for this model: next model, not every key.
			if aerr.status == 400 || aerr.status == 422 {
				break
			}
		}
	}

	if attempted == 0 && lastErr == nil {
		for _, row := range chain {
			if row.Platform == "custom" && row.KeyHealthError != "" {
				otherUsable := false
				for _, other := range chain {
					if other.Platform != "custom" && other.HealthyKeyCount > 0 {
						otherUsable = true
					}
				}
				if !otherUsable {
					return decisionErrResult(503,
						"The custom decision endpoint failed its key check: "+truncate(row.KeyHealthError, 300),
						"no_decision_keys", 0)
				}
			}
		}
		for _, row := range chain {
			if row.HealthyKeyCount > 0 {
				return decisionErrResult(429,
					"Every decision key is cooling down (rate limited or rejected). Try again later.",
					"decision_keys_cooling_down", 0)
			}
		}
		return decisionErrResult(503,
			"No decision model is available. Add a Cloudflare or OpenRouter key on the Keys page.",
			"no_decision_keys", 0)
	}
	status := 502
	var retry int64
	code := ""
	if lastErr != nil {
		code = lastErr.code
		switch {
		case lastErr.status == 429:
			status = 429
			retry = retryHint
			if code == "quota_exceeded" && retry == 0 {
				retry = SecondsUntilNextMonth(s.now())
			}
		case lastErr.status == 400 || lastErr.status == 422:
			status = 400
		}
	}
	detail := "no usable keys"
	if lastErr != nil {
		detail = "last: " + truncate(lastErr.message, 160)
	}
	return decisionErrResult(status,
		fmt.Sprintf("All decision models failed (%s).", detail), code, retry)
}

// decisionChain mirrors the original: enabled adapter rows,
// Clairic only for extraction (and extraction only Clairic),
// auto excludes nyckel/meganova, pin by row or model id.
func decisionChain(rows []DecisionModel, opts DecisionOptions, extraction bool) ([]DecisionModel, *decisionError) {
	var enabled []DecisionModel
	for _, r := range rows {
		if r.Enabled && IsDecisionPlatform(r.Platform) && isClairic(r.ModelID) == extraction {
			enabled = append(enabled, r)
		}
	}
	if opts.RowID != 0 {
		for _, r := range enabled {
			if r.DBID == opts.RowID {
				return []DecisionModel{r}, nil
			}
		}
		return nil, &decisionError{status: 400, message: "Decision model is unavailable or turned off"}
	}
	if opts.Model == "" || opts.Model == "auto" {
		var chain []DecisionModel
		for _, r := range enabled {
			if r.Platform != "nyckel" && r.Platform != "meganova" {
				chain = append(chain, r)
			}
		}
		return chain, nil
	}
	var pinned []DecisionModel
	for _, r := range enabled {
		if r.ModelID == opts.Model {
			pinned = append(pinned, r)
		}
	}
	if len(pinned) == 0 {
		known := false
		for _, r := range rows {
			if r.ModelID == opts.Model {
				known = true
			}
		}
		if known {
			return nil, &decisionError{status: 400, message: fmt.Sprintf(
				"Decision model '%s' is turned off. Turn it on from Models → Decision, or use 'auto'.", opts.Model)}
		}
		return nil, &decisionError{status: 400, message: fmt.Sprintf(
			"Unknown decision model '%s'. Use 'auto' or a model id from GET /v1/decisions/models.", opts.Model)}
	}
	return pinned, nil
}

// decisionCooldown benches the key for this model like the
// original's coolDown: 401/403 1h, 402 12h 'credit', 429
// Retry-After or 60s.
func (s *Service) decisionCooldown(ctx context.Context, row DecisionModel, keyID int64, e *decisionError) {
	var dur time.Duration
	source := "heuristic"
	switch {
	case e.status == 401 || e.status == 403:
		dur = decisionBadKeyCool
	case e.status == 402:
		dur = decisionNoCreditCool
		source = "credit"
	case e.status == 429:
		dur = decisionRateCooldown
		if e.retryAfter > 0 {
			dur = time.Duration(e.retryAfter) * time.Second
		}
	default:
		return
	}
	until := s.now().Add(dur).UnixMilli()
	if cs, ok := s.Store.(interface {
		CooldownSource(ctx context.Context, platform, modelID string, keyID int64, untilMs int64, source string)
	}); ok {
		cs.CooldownSource(ctx, row.Platform, row.ModelID, keyID, until, source)
		return
	}
	s.Store.Cooldown(ctx, row.Platform, row.ModelID, keyID, until)
}

// DecisionModelsBody renders GET /v1/decisions/models.
func (s *Service) DecisionModelsBody(ctx context.Context) ([]byte, error) {
	store, ok := s.Store.(DecisionStore)
	if !ok {
		return nil, fmt.Errorf("decisions are not available in this store")
	}
	rows, err := store.DecisionModels(ctx)
	if err != nil {
		return nil, err
	}
	data := []map[string]any{}
	for _, r := range rows {
		if !r.Enabled {
			continue
		}
		var contextWindow any
		if r.ContextWindow != nil {
			contextWindow = *r.ContextWindow
		}
		data = append(data, map[string]any{
			"id": r.ModelID, "object": "decision_model",
			"provider": r.Platform, "name": r.DisplayName,
			"context_window": contextWindow,
			"available":      r.HealthyKeyCount > 0,
		})
	}
	return json.Marshal(map[string]any{"object": "list", "data": data})
}

// ---- upstream plumbing ----

// decisionUpstream is searchUpstream with decision error
// semantics: body-suppressed platforms (60db/nyckel/silvr/
// nutrient) never echo the upstream body.
func (s *Service) decisionUpstream(ctx context.Context, platform, method, rawURL string,
	headers map[string]string, body []byte) (http.Header, []byte, *decisionError) {
	_, header, data, serr := s.searchUpstream(ctx, platform, method, rawURL, headers, body)
	if serr == nil {
		return header, data, nil
	}
	e := &decisionError{status: serr.status, message: serr.message, retryAfter: serr.retryAfter}
	switch platform {
	case "60db":
		e.message = fmt.Sprintf("60db decision failed (%d)", serr.status)
	case "nyckel":
		e.message = fmt.Sprintf("Nyckel request failed (%d)", serr.status)
	case "silvr":
		e.message = fmt.Sprintf("SilvR decision request failed (%d)", serr.status)
	case "nutrient":
		e.message = fmt.Sprintf("Nutrient decision request failed (%d)", serr.status)
	}
	if serr.status == 502 && strings.Contains(serr.message, "context") {
		// Transport/timeout: keep the diagnostic.
		e.message = serr.message
	}
	return header, data, e
}

func (s *Service) decisionPostJSON(ctx context.Context, platform, rawURL string,
	headers map[string]string, payload any) (any, *decisionError) {
	body, _ := json.Marshal(payload)
	if headers == nil {
		headers = map[string]string{}
	}
	headers["Content-Type"] = "application/json"
	header, data, derr := s.decisionUpstream(ctx, platform, http.MethodPost, rawURL, headers, body)
	if derr != nil {
		return nil, derr
	}
	parsed, serr := searchJSON(platform, header, data)
	if serr != nil {
		return nil, &decisionError{status: serr.status, message: serr.message}
	}
	return parsed, nil
}

// decisionBase resolves a platform base: key base_url wins.
func decisionBase(key Key, def string) string {
	if key.BaseURL != nil && strings.TrimSpace(*key.BaseURL) != "" {
		return strings.TrimSuffix(strings.TrimSpace(*key.BaseURL), "/")
	}
	return def
}

func usageTokens(raw any) (int64, int64) {
	m := asMap(raw)
	return int64(numOf(m["input_tokens"])), int64(numOf(m["output_tokens"]))
}

func numOf(v any) float64 {
	n, _ := v.(float64)
	return n
}

func probability(v any) bool {
	n, ok := v.(float64)
	return ok && !math.IsNaN(n) && !math.IsInf(n, 0) && n >= 0 && n <= 1
}

// checkedDecisionResult validates a System One reply the way the
// original does: same model, no error, every question answered
// with a typed, in-range answer.
func checkedDecisionResult(raw any, platform, model string, req *decisionRequest) (*decisionOutcome, *decisionError) {
	m := asMap(raw)
	if m == nil || m["error"] != nil || strOf(m["model"]) != model {
		return nil, &decisionError{status: 502, message: platform + " returned a different model or an error"}
	}
	answersRaw := asMap(m["answers"])
	if answersRaw == nil {
		return nil, &decisionError{status: 502, message: platform + " returned no answers"}
	}
	answers := map[string]json.RawMessage{}
	for id, q := range req.Questions {
		answer := asMap(answersRaw[id])
		if answer == nil || strOf(answer["type"]) != q.Type {
			return nil, &decisionError{status: 502, message: platform + " omitted a typed answer"}
		}
		valid := false
		switch q.Type {
		case "choice":
			criteria, _, ok := q.criteriaMap()
			_, inCriteria := criteria[strOf(answer["choice"])]
			valid = ok && strOf(answer["choice"]) != "" && inCriteria
		case "noul":
			valid = probability(answer["noul"])
		case "score":
			_, isNum := answer["score"].(float64)
			valid = isNum && !math.IsNaN(numOf(answer["score"])) && !math.IsInf(numOf(answer["score"]), 0)
		}
		if !valid {
			return nil, &decisionError{status: 502, message: platform + " returned an invalid answer"}
		}
		encoded, _ := json.Marshal(answer)
		answers[id] = encoded
	}
	in, out := usageTokens(m["usage"])
	outcome := &decisionOutcome{answers: answers, inputTokens: in, outputTokens: out}
	if v := strOf(m["model_version"]); v != "" {
		outcome.modelVersion = v
	}
	return outcome, nil
}

func answersOutcome(answers map[string]any, in, out int64) *decisionOutcome {
	encoded := map[string]json.RawMessage{}
	for id, a := range answers {
		raw, _ := json.Marshal(a)
		encoded[id] = raw
	}
	return &decisionOutcome{answers: encoded, inputTokens: in, outputTokens: out}
}
