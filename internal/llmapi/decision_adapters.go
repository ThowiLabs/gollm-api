package llmapi

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Decision adapters (ronda D1): one per platform, wire shapes
// from the original's ADAPTERS in services/decision.ts. A key's
// stored base_url overrides the platform base (relay/mock, the
// deliberate search extension); keyless platforms never send the
// stored sentinel.

func bearerHeaders(plain string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + plain}
}

func (s *Service) decisionAdapter(ctx context.Context, row DecisionModel, key Key, plain string, req *decisionRequest) (*decisionOutcome, *decisionError) {
	switch row.Platform {
	case "60db":
		return s.decision60db(ctx, row, key, plain, req)
	case "nyckel":
		return s.decisionNyckel(ctx, row, key, plain, req)
	case "munito":
		return s.decisionMunito(ctx, row, key, plain, req)
	case "meganova":
		return s.decisionMegaNova(ctx, row, key, plain, req)
	case "kilo":
		return s.decisionToolcall(ctx, "kilo", row, key, plain, req)
	case "nutrient":
		if row.ModelID != "nutrient-document-decision" && row.ModelID != "nutrient-systemone" {
			return nil, &decisionError{status: 400, message: "Unsupported Nutrient decision model"}
		}
		return s.decisionSystemOne(ctx, "nutrient", decisionBase(key, NutrientBaseURL)+"/systemone", bearerHeaders(plain), row.ModelID, req)
	case "tanod":
		return s.decisionTanod(ctx, row, key, req)
	case "silvr":
		return s.decisionSilvr(ctx, row, key, plain, req)
	case "google":
		return s.decisionGoogle(ctx, row, key, plain, req)
	case "classifierdev":
		return s.decisionClassifierDev(ctx, row, key, req)
	case "halx":
		return s.decisionHalX(ctx, row, key, req)
	case "aisense":
		return s.decisionAISense(ctx, row, key, req)
	case "blockrun":
		return s.decisionBlockRun(ctx, row, key, plain, req)
	case "apinex":
		return s.decisionCheckedPost(ctx, "apinex", decisionBase(key, ApinexBaseURL)+"/decisions", bearerHeaders(plain), row.ModelID, req)
	case "beatapi":
		return s.decisionCheckedPost(ctx, "beatapi", decisionBase(key, BeatapiBaseURL)+"/systemone", bearerHeaders(plain), row.ModelID, req)
	case "cloudflare":
		return s.decisionCloudflare(ctx, row, key, plain, req)
	case "openrouter":
		if isToolcallDecision("openrouter", row.ModelID) {
			return s.decisionToolcall(ctx, "openrouter", row, key, plain, req)
		}
		return s.decisionOpenRouter(ctx, row, key, plain, req)
	case "custom":
		return s.decisionCustom(ctx, row, key, plain, req)
	}
	return nil, &decisionError{status: 501, message: fmt.Sprintf("no decision adapter for platform '%s'", row.Platform)}
}

func isToolcallDecision(platform, model string) bool {
	return (platform == "openrouter" || platform == "kilo") &&
		(model == "scaledown/toolcall:free" || model == "scaledown/toolcall-fast:free")
}

// decisionSystemOne posts the System One body and checks the
// reply (60db/nutrient shape).
func (s *Service) decisionSystemOne(ctx context.Context, platform, rawURL string, headers map[string]string, model string, req *decisionRequest) (*decisionOutcome, *decisionError) {
	parsed, derr := s.decisionPostJSON(ctx, platform, rawURL, headers, map[string]any{
		"model": model, "state": req.State, "questions": req.questionsJSON(),
	})
	if derr != nil {
		return nil, derr
	}
	return checkedDecisionResult(parsed, platform, model, req)
}

// decisionCheckedPost is apinex/beatapi: same body, model must
// echo, typed answers (choice need not be in criteria there).
func (s *Service) decisionCheckedPost(ctx context.Context, platform, rawURL string, headers map[string]string, model string, req *decisionRequest) (*decisionOutcome, *decisionError) {
	parsed, derr := s.decisionPostJSON(ctx, platform, rawURL, headers, map[string]any{
		"model": model, "state": req.State, "questions": req.questionsJSON(),
	})
	if derr != nil {
		return nil, derr
	}
	m := asMap(parsed)
	if m == nil || m["error"] != nil || strOf(m["model"]) != model {
		return nil, &decisionError{status: 502, message: platform + " returned an error or a different decision model"}
	}
	answersRaw := asMap(m["answers"])
	if answersRaw == nil {
		return nil, &decisionError{status: 502, message: platform + " returned no answers"}
	}
	answers := map[string]json.RawMessage{}
	for id, q := range req.Questions {
		answer := asMap(answersRaw[id])
		valid := answer != nil && strOf(answer["type"]) == q.Type
		if valid {
			if q.Type == "choice" {
				valid = strOf(answer["choice"]) != ""
			} else {
				_, isNum := answer[q.Type].(float64)
				valid = isNum && !math.IsNaN(numOf(answer[q.Type])) && !math.IsInf(numOf(answer[q.Type]), 0)
			}
		}
		if !valid {
			return nil, &decisionError{status: 502, message: platform + " returned a missing or invalid typed answer"}
		}
		encoded, _ := json.Marshal(answer)
		answers[id] = encoded
	}
	in, out := usageTokens(m["usage"])
	return &decisionOutcome{answers: answers, inputTokens: in, outputTokens: out}, nil
}

func (s *Service) decision60db(ctx context.Context, row DecisionModel, key Key, plain string, req *decisionRequest) (*decisionOutcome, *decisionError) {
	if row.ModelID != "60db-judge-model-v1" {
		return nil, &decisionError{status: 400, message: "Unsupported 60db decision model"}
	}
	base := decisionBase(key, SixtyDBBaseURL)
	if derr := s.checkSixtyDbPlan(ctx, base, plain); derr != nil {
		return nil, derr
	}
	return s.decisionSystemOne(ctx, "60db", base+"/v1/systemone", bearerHeaders(plain), row.ModelID, req)
}

// checkSixtyDbPlan fails closed unless the workspace is a
// verified Free plan with credits remaining.
func (s *Service) checkSixtyDbPlan(ctx context.Context, base, plain string) *decisionError {
	if plain == "" || plain == "no-key" {
		return &decisionError{status: 401, message: "60db API key required"}
	}
	_, data, derr := s.decisionUpstream(ctx, "60db", http.MethodGet, base+"/billing/current-plan", bearerHeaders(plain), nil)
	if derr != nil {
		if derr.status == 502 && strings.Contains(derr.message, "failed") {
			// decisionUpstream already shaped it; plan check keeps
			// its own wording for HTTP failures.
			return derr
		}
		return derr
	}
	var parsed any
	if json.Unmarshal(data, &parsed) != nil {
		return &decisionError{status: 403, message: "A verified 60db Free workspace is required"}
	}
	plan := asMap(asMap(parsed)["data"])
	planInfo := asMap(plan["plan"])
	if strOf(planInfo["slug"]) != "free" || numOf(planInfo["next_payment_usd"]) != 0 {
		return &decisionError{status: 403, message: "A verified 60db Free workspace is required"}
	}
	remaining, ok := asMap(plan["credits"])["remaining_credits"].(float64)
	if !ok || remaining <= 0 {
		return &decisionError{status: 429, message: "No confirmed 60db credits remaining"}
	}
	return nil
}

var nyckelCredRe = regexp.MustCompile(`^([a-zA-Z0-9_-]{1,128}):([a-zA-Z0-9_~-]{1,256}):(?:function_)?([a-z0-9]{1,64})$`)

func (s *Service) decisionNyckel(ctx context.Context, row DecisionModel, key Key, plain string, req *decisionRequest) (*decisionOutcome, *decisionError) {
	labels := []string{"positive", "negative", "neutral"}
	state, isText := req.stateText()
	valid := row.ModelID == "text-sentiment-analyzer" && isText && strings.TrimSpace(state) != "" && len(req.Questions) == 1
	var id string
	if valid {
		for qid, q := range req.Questions {
			id = qid
			criteria, _, ok := q.criteriaMap()
			valid = q.Type == "choice" && q.instructionsText() == "Classify sentiment" && ok && len(criteria) == 3
			if valid {
				for _, label := range labels {
					v, present := criteria[label]
					if !present || string(v) != "null" {
						valid = false
					}
				}
			}
		}
	}
	if !valid {
		return nil, &decisionError{status: 400, message: `Nyckel accepts text and one choice: "Classify sentiment" with positive, negative and neutral set to null`}
	}
	parts := nyckelCredRe.FindStringSubmatch(plain)
	if parts == nil {
		return nil, &decisionError{status: 401, message: "Invalid Nyckel credential format"}
	}
	clientID, clientSecret, functionID := parts[1], parts[2], parts[3]
	base := decisionBase(key, NyckelBaseURL)
	form := url.Values{
		"client_id": {clientID}, "client_secret": {clientSecret},
		"grant_type": {"client_credentials"},
	}
	_, data, derr := s.decisionUpstream(ctx, "nyckel", http.MethodPost, base+"/connect/token",
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"}, []byte(form.Encode()))
	if derr != nil {
		return nil, derr
	}
	var tokenParsed any
	_ = json.Unmarshal(data, &tokenParsed)
	accessToken := strOf(asMap(tokenParsed)["access_token"])
	if accessToken == "" {
		return nil, &decisionError{status: 401, message: "Nyckel authentication failed"}
	}
	if store, ok := s.Store.(DecisionStore); ok {
		if !store.ReserveMonthlyCalls(ctx, "nyckel", clientID, 1) {
			return nil, &decisionError{status: 429, message: "Nyckel local monthly allowance exhausted"}
		}
	}
	parsed, derr := s.decisionPostJSON(ctx, "nyckel",
		base+"/v1/functions/"+url.PathEscape(functionID)+"/invoke?capture=false",
		bearerHeaders(accessToken), map[string]any{"data": state})
	if derr != nil {
		return nil, derr
	}
	m := asMap(parsed)
	choice := strings.ToLower(strOf(m["labelName"]))
	confidence, isNum := m["confidence"].(float64)
	if m == nil || m["error"] != nil || !contains(labels, choice) || !isNum || !probability(confidence) {
		return nil, &decisionError{status: 502, message: "Invalid Nyckel sentiment response"}
	}
	return answersOutcome(map[string]any{
		id: map[string]any{"type": "choice", "choice": choice, "confidence": confidence},
	}, 0, 0), nil
}

func contains(list []string, v string) bool {
	for _, item := range list {
		if item == v {
			return true
		}
	}
	return false
}

// singleChoice extracts the one choice question several adapters
// require, with criteria in document order.
func singleChoice(req *decisionRequest) (id string, q decisionQuestion, criteria map[string]json.RawMessage, order []string, ok bool) {
	if len(req.Questions) != 1 {
		return "", q, nil, nil, false
	}
	for qid, question := range req.Questions {
		id, q = qid, question
	}
	if q.Type != "choice" {
		return id, q, nil, nil, false
	}
	criteria, order, ok = q.criteriaMap()
	return id, q, criteria, order, ok
}

func criteriaText(v json.RawMessage) (string, bool) {
	if string(v) == "null" {
		return "", true
	}
	var s string
	if json.Unmarshal(v, &s) == nil {
		return s, true
	}
	return "", false
}

func (s *Service) decisionMunito(ctx context.Context, row DecisionModel, key Key, plain string, req *decisionRequest) (*decisionOutcome, *decisionError) {
	state, isText := req.stateText()
	if row.ModelID != "perplexity-ai/pplx-decider-v1.3" || !isText {
		return nil, &decisionError{status: 400, message: "Munito requires one text choice question"}
	}
	id, q, criteria, order, ok := singleChoice(req)
	if !ok {
		return nil, &decisionError{status: 400, message: "Munito requires named text choices"}
	}
	choices := []map[string]any{}
	for _, value := range order {
		desc, valid := criteriaText(criteria[value])
		if value == "" || !valid {
			return nil, &decisionError{status: 400, message: "Munito requires at least two text choices"}
		}
		choice := map[string]any{"value": value}
		if string(criteria[value]) != "null" {
			choice["description"] = desc
		} else {
			choice["description"] = nil
		}
		choices = append(choices, choice)
	}
	if len(choices) < 2 {
		return nil, &decisionError{status: 400, message: "Munito requires at least two text choices"}
	}
	headers := bearerHeaders(plain)
	headers["munito-service-tier"] = "flex"
	parsed, derr := s.decisionPostJSON(ctx, "munito", decisionBase(key, MunitoBaseURL)+"/decisions", headers, map[string]any{
		"model": row.ModelID, "input": state,
		"questions": []map[string]any{{"type": "choice", "instructions": q.Instructions, "choices": choices}},
	})
	if derr != nil {
		return nil, derr
	}
	m := asMap(parsed)
	answers := asList(m["answers"])
	var answer map[string]any
	if len(answers) == 1 {
		answer = asMap(answers[0])
	}
	if m == nil || m["error"] != nil || strOf(m["model"]) != row.ModelID || answer == nil ||
		strOf(answer["type"]) != "choice" || !contains(order, strOf(answer["choice"])) {
		return nil, &decisionError{status: 502, message: "Munito returned a substituted or invalid decision"}
	}
	in, out := usageTokens(m["usage"])
	return answersOutcome(map[string]any{
		id: map[string]any{"type": "choice", "choice": strOf(answer["choice"])},
	}, in, out), nil
}

const megaRankID = "BAAI/bge-reranker-v2-m3"

func (s *Service) decisionMegaNova(ctx context.Context, row DecisionModel, key Key, plain string, req *decisionRequest) (*decisionOutcome, *decisionError) {
	state, isText := req.stateText()
	if row.ModelID != megaRankID || !isText {
		return nil, &decisionError{status: 400, message: "This reranker takes one text relevance choice"}
	}
	id, q, criteria, order, ok := singleChoice(req)
	if !ok || len(order) == 0 {
		return nil, &decisionError{status: 400, message: "Named text choices required"}
	}
	documents := []string{}
	for _, k := range order {
		desc, valid := criteriaText(criteria[k])
		if !valid {
			return nil, &decisionError{status: 400, message: "Text choices required"}
		}
		if desc != "" {
			documents = append(documents, k+": "+desc)
		} else {
			documents = append(documents, k)
		}
	}
	query := strings.Join(nonEmpty(q.instructionsText(), state), "\n")
	parsed, derr := s.decisionPostJSON(ctx, "meganova", decisionBase(key, MegaNovaBaseURL)+"/rerank", bearerHeaders(plain), map[string]any{
		"model": row.ModelID, "query": query, "documents": documents, "top_n": 1,
	})
	if derr != nil {
		return nil, derr
	}
	m := asMap(parsed)
	results := asList(m["results"])
	if m == nil || (m["model"] != nil && strOf(m["model"]) != megaRankID) || len(results) == 0 {
		return nil, &decisionError{status: 502, message: "Invalid MegaNova ranking"}
	}
	type rank struct {
		index int
		score float64
	}
	var ranks []rank
	seen := map[int]bool{}
	for _, r := range results {
		rm := asMap(r)
		idx, isNum := rm["index"].(float64)
		score, scoreNum := rm["relevance_score"].(float64)
		if rm == nil || !isNum || idx != math.Trunc(idx) || idx < 0 || int(idx) >= len(order) ||
			seen[int(idx)] || !scoreNum || math.IsNaN(score) || math.IsInf(score, 0) {
			return nil, &decisionError{status: 502, message: "Invalid MegaNova ranking"}
		}
		seen[int(idx)] = true
		ranks = append(ranks, rank{int(idx), score})
	}
	sort.Slice(ranks, func(i, j int) bool { return ranks[i].score > ranks[j].score })
	return answersOutcome(map[string]any{
		id: map[string]any{"type": "choice", "choice": order[ranks[0].index]},
	}, 0, 0), nil
}

func nonEmpty(values ...string) []string {
	var out []string
	for _, v := range values {
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}

// decisionToolcall: the provider selects a tool; never executed,
// no invented probabilities.
func (s *Service) decisionToolcall(ctx context.Context, platform string, row DecisionModel, key Key, plain string, req *decisionRequest) (*decisionOutcome, *decisionError) {
	state, isText := req.stateText()
	if !isToolcallDecision(platform, row.ModelID) || !isText {
		return nil, &decisionError{status: 400, message: "Toolcall requires text and a single choice question"}
	}
	id, q, criteria, order, ok := singleChoice(req)
	if !ok || len(order) < 2 || len(order) > 32 {
		return nil, &decisionError{status: 400, message: "Toolcall requires 2–32 named text choices"}
	}
	type choice struct{ label, name string }
	var choices []choice
	var tools []map[string]any
	for i, label := range order {
		desc, valid := criteriaText(criteria[label])
		if label == "" || len(label) > 128 || !valid {
			return nil, &decisionError{status: 400, message: "Toolcall requires 2–32 named text choices"}
		}
		name := "option_" + strconv.Itoa(i)
		description := label
		if desc != "" {
			description = label + ": " + desc
		}
		choices = append(choices, choice{label, name})
		tools = append(tools, map[string]any{
			"type": "function",
			"function": map[string]any{
				"name": name, "description": description,
				"parameters": map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false},
			},
		})
	}
	var instructions string
	if json.Unmarshal(q.Instructions, &instructions) != nil {
		return nil, &decisionError{status: 400, message: "Toolcall requires named choice criteria"}
	}
	payload := map[string]any{
		"model": row.ModelID, "tools": tools, "tool_choice": "required",
		"messages": []map[string]any{{"role": "user", "content": instructions + "\n" + state}},
	}
	var rawURL string
	var headers map[string]string
	if platform == "openrouter" {
		rawURL = decisionBase(key, OpenRouterChatBaseURL) + "/chat/completions"
		headers = bearerHeaders(plain)
		payload["provider"] = map[string]any{"max_price": map[string]any{"prompt": 0, "completion": 0}}
	} else {
		rawURL = decisionBase(key, KiloDecisionBaseURL) + "/chat/completions"
		headers = map[string]string{}
		if plain != "" && plain != "no-key" {
			headers = bearerHeaders(plain)
		}
	}
	parsed, derr := s.decisionPostJSON(ctx, platform, rawURL, headers, payload)
	if derr != nil {
		return nil, derr
	}
	m := asMap(parsed)
	var calls []any
	if list := asList(m["choices"]); len(list) > 0 {
		calls = asList(asMap(asMap(list[0])["message"])["tool_calls"])
	}
	var selected *choice
	var callType string
	if len(calls) == 1 {
		call := asMap(calls[0])
		callType = strOf(call["type"])
		fnName := strOf(asMap(call["function"])["name"])
		for i := range choices {
			if choices[i].name == fnName {
				selected = &choices[i]
			}
		}
	}
	usage := asMap(m["usage"])
	modelOK := strOf(m["model"]) == row.ModelID || strOf(m["model"]) == strings.TrimSuffix(row.ModelID, ":free")
	if m == nil || m["error"] != nil || !modelOK || numOf(usage["cost"]) != 0 ||
		len(calls) != 1 || selected == nil || callType != "function" {
		return nil, &decisionError{status: 502, message: "Invalid zero-price tool selection"}
	}
	return answersOutcome(map[string]any{
		id: map[string]any{"type": "choice", "choice": selected.label},
	}, int64(numOf(usage["prompt_tokens"])), int64(numOf(usage["completion_tokens"]))), nil
}

func (s *Service) decisionTanod(ctx context.Context, row DecisionModel, key Key, req *decisionRequest) (*decisionOutcome, *decisionError) {
	state, isText := req.stateText()
	if row.ModelID != "nli-deberta-v3-xsmall" || !isText {
		return nil, &decisionError{status: 400, message: "Tanod takes one English choice question about text"}
	}
	id, q, criteria, order, ok := singleChoice(req)
	if !ok {
		return nil, &decisionError{status: 400, message: "Tanod requires named choice criteria"}
	}
	var instructions string
	if json.Unmarshal(q.Instructions, &instructions) != nil {
		return nil, &decisionError{status: 400, message: "Tanod requires named choice criteria"}
	}
	labels := []string{}
	for _, k := range order {
		desc, valid := criteriaText(criteria[k])
		if !valid {
			return nil, &decisionError{status: 400, message: "Tanod criteria must be text labels"}
		}
		if desc != "" {
			labels = append(labels, k+": "+desc)
		} else {
			labels = append(labels, k)
		}
	}
	scores, derr := s.tanodLabels(ctx, decisionBase(key, TanodBaseURL), state, labels, instructions)
	if derr != nil {
		return nil, derr
	}
	type scored struct {
		key   string
		score float64
	}
	var ranked []scored
	total := 0.0
	for i, k := range order {
		ranked = append(ranked, scored{k, scores[labels[i]]})
		total += scores[labels[i]]
	}
	sort.SliceStable(ranked, func(i, j int) bool { return ranked[i].score > ranked[j].score })
	if total <= 0 {
		return nil, &decisionError{status: 502, message: "Tanod returned no label evidence"}
	}
	probabilities := map[string]float64{}
	for _, r := range ranked {
		probabilities[r.key] = r.score / total
	}
	return answersOutcome(map[string]any{
		id: map[string]any{
			"type": "choice", "choice": ranked[0].key,
			"confidence": ranked[0].score, "probabilities": probabilities,
		},
	}, 0, 0), nil
}

// tanodCall is the free Tanod endpoint: no credential, ever.
func (s *Service) tanodCall(ctx context.Context, base, path string, payload any) (map[string]any, *decisionError) {
	parsed, derr := s.decisionPostJSON(ctx, "tanod", base+"/"+path,
		map[string]string{"X-Tanod-Free": "1"}, payload)
	if derr != nil {
		if derr.status == 402 {
			derr.status = 429
		}
		if derr.status >= 400 && derr.message == "" {
			derr.message = fmt.Sprintf("Tanod free endpoint returned HTTP %d", derr.status)
		}
		// Original wording for HTTP failures.
		if derr.status != 502 || strings.HasPrefix(derr.message, "tanod ") {
			derr.message = fmt.Sprintf("Tanod free endpoint returned HTTP %d", derr.status)
		}
		return nil, derr
	}
	return asMap(parsed), nil
}

func (s *Service) tanodLabels(ctx context.Context, base, text string, labels []string, instructions string) (map[string]float64, *decisionError) {
	if text == "" || len(text) > 2000 || len(labels) < 2 || len(labels) > 10 {
		return nil, &decisionError{status: 400, message: "Tanod supports 2–10 distinct labels and up to 2,000 characters"}
	}
	seen := map[string]bool{}
	for _, label := range labels {
		if label == "" || len(label) > 100 || seen[label] {
			return nil, &decisionError{status: 400, message: "Tanod supports 2–10 distinct labels and up to 2,000 characters"}
		}
		seen[label] = true
	}
	template := "This example is about {}."
	if strings.TrimSpace(instructions) != "" {
		template = strings.TrimSpace(instructions) + " " + template
	}
	if len(template) > 200 || strings.Contains(instructions, "{}") {
		return nil, &decisionError{status: 400, message: "Unsupported Tanod question instructions"}
	}
	m, derr := s.tanodCall(ctx, base, "classify/zero-shot", map[string]any{
		"text": text, "labels": labels, "hypothesis_template": template, "multi_label": true,
	})
	if derr != nil {
		return nil, derr
	}
	rows := asList(m["labels"])
	if m == nil || strOf(asMap(m["model"])["source"]) != "cross-encoder/nli-deberta-v3-xsmall" || len(rows) != len(labels) {
		return nil, &decisionError{status: 502, message: "Unexpected Tanod decision model or shape"}
	}
	scores := map[string]float64{}
	for _, r := range rows {
		rm := asMap(r)
		label := strOf(rm["label"])
		score, isNum := rm["score"].(float64)
		if rm == nil || !contains(labels, label) || !isNum || !probability(score) {
			return nil, &decisionError{status: 502, message: "Malformed Tanod label scores"}
		}
		if _, dup := scores[label]; dup {
			return nil, &decisionError{status: 502, message: "Malformed Tanod label scores"}
		}
		scores[label] = score
	}
	return scores, nil
}

func (s *Service) decisionSilvr(ctx context.Context, row DecisionModel, key Key, plain string, req *decisionRequest) (*decisionOutcome, *decisionError) {
	if row.ModelID != "gemini-decision-1" {
		return nil, &decisionError{status: 400, message: "Unsupported SilvR decision model"}
	}
	questions := []map[string]any{}
	for _, id := range req.Order {
		q := req.Questions[id]
		if q.Type != "noul" {
			return nil, &decisionError{status: 400, message: "SilvR decisions currently support noul predicate questions only"}
		}
		instructions := q.instructionsText()
		if len(q.Criteria) > 0 {
			instructions += "\nCriteria: " + string(q.Criteria)
		}
		questions = append(questions, map[string]any{
			"name": id, "type": "predicate", "instructions": instructions,
		})
	}
	state, _ := req.stateText()
	input := state
	if input == "" {
		input = string(req.State)
	}
	parsed, derr := s.decisionPostJSON(ctx, "silvr", decisionBase(key, SilvrBaseURL)+"/decisions", bearerHeaders(plain), map[string]any{
		"model": row.ModelID, "input": input, "questions": questions,
	})
	if derr != nil {
		return nil, derr
	}
	m := asMap(parsed)
	usage := asMap(m["usage"])
	rows := asList(m["answers"])
	inputTokens, inOK := usage["input_tokens"].(float64)
	if m == nil || m["error"] != nil || strOf(m["model"]) != row.ModelID || len(rows) != len(questions) ||
		!inOK || inputTokens < 0 || math.IsNaN(inputTokens) || math.IsInf(inputTokens, 0) ||
		numOf(usage["output_tokens"]) != 0 {
		return nil, &decisionError{status: 502, message: "SilvR returned an invalid or substituted decision response"}
	}
	answers := map[string]any{}
	for _, r := range rows {
		rm := asMap(r)
		name := strOf(rm["name"])
		prob, isNum := rm["probability"].(float64)
		if rm == nil || name == "" {
			return nil, &decisionError{status: 502, message: "SilvR returned an invalid or duplicate predicate answer"}
		}
		if _, known := req.Questions[name]; !known {
			return nil, &decisionError{status: 502, message: "SilvR returned an invalid or duplicate predicate answer"}
		}
		if _, dup := answers[name]; dup || strOf(rm["type"]) != "predicate" || !isNum || !probability(prob) {
			return nil, &decisionError{status: 502, message: "SilvR returned an invalid or duplicate predicate answer"}
		}
		answers[name] = map[string]any{"type": "noul", "noul": prob}
	}
	return answersOutcome(answers, int64(inputTokens), 0), nil
}

func (s *Service) decisionGoogle(ctx context.Context, row DecisionModel, key Key, plain string, req *decisionRequest) (*decisionOutcome, *decisionError) {
	if row.ModelID != "gemini-decision-1" && row.ModelID != "gemini-decision-2" {
		return nil, &decisionError{status: 400, message: "Unsupported Google decision model"}
	}
	state, _ := req.stateText()
	input := state
	if input == "" {
		input = string(req.State)
	}
	parsed, derr := s.decisionPostJSON(ctx, "google", decisionBase(key, GoogleDecisionBaseURL)+"/decisions",
		map[string]string{"x-goog-api-key": plain}, map[string]any{
			"model": row.ModelID, "input": input, "questions": req.questionsJSON(),
		})
	if derr != nil {
		return nil, derr
	}
	m := asMap(parsed)
	usage := asMap(m["usage"])
	totalIn, inOK := usage["total_input_tokens"].(float64)
	if m == nil || m["error"] != nil || (m["model"] != nil && strOf(m["model"]) != row.ModelID) ||
		!inOK || totalIn < 0 || math.IsNaN(totalIn) || math.IsInf(totalIn, 0) ||
		numOf(usage["total_output_tokens"]) != 0 {
		return nil, &decisionError{status: 502, message: "Google returned an invalid decision response"}
	}
	checked, derr := checkedDecisionResult(map[string]any{
		"model": row.ModelID, "answers": m["answers"],
		"usage": map[string]any{"input_tokens": totalIn, "output_tokens": 0},
	}, "google", row.ModelID, req)
	if derr != nil {
		return nil, derr
	}
	for _, raw := range checked.answers {
		var answer map[string]any
		_ = json.Unmarshal(raw, &answer)
		if !probability(answer["confidence"]) {
			return nil, &decisionError{status: 502, message: "Google returned an invalid decision confidence"}
		}
	}
	return checked, nil
}

func (s *Service) decisionClassifierDev(ctx context.Context, row DecisionModel, key Key, req *decisionRequest) (*decisionOutcome, *decisionError) {
	if row.ModelID != "jev-latest" {
		return nil, &decisionError{status: 400, message: "Unsupported classifier.dev model"}
	}
	parsed, derr := s.decisionPostJSON(ctx, "classifierdev", decisionBase(key, ClassifierDevBaseURL)+"/systemone",
		map[string]string{"X-Classifier-Share-Data": "false"}, map[string]any{
			"model": row.ModelID, "state": req.State, "questions": req.questionsJSON(), "share_data": false,
		})
	if derr != nil {
		return nil, derr
	}
	const version = "jev-1.13.0"
	out, derr := checkedDecisionResult(parsed, "classifierdev", version, req)
	if derr != nil {
		return nil, derr
	}
	out.modelVersion = version
	return out, nil
}

func (s *Service) decisionHalX(ctx context.Context, row DecisionModel, key Key, req *decisionRequest) (*decisionOutcome, *decisionError) {
	if row.ModelID != "THX-01" {
		return nil, &decisionError{status: 400, message: "Unsupported HAL-X model"}
	}
	questions := map[string]map[string]any{}
	for id, q := range req.Questions {
		entry := map[string]any{"type": q.Type, "question": q.instructionsText()}
		if len(q.Criteria) > 0 {
			entry["criteria"] = q.Criteria
		}
		questions[id] = entry
	}
	state, _ := req.stateText()
	var stateValue any = req.State
	if state == "" {
		stateValue = string(req.State)
	} else {
		stateValue = state
	}
	parsed, derr := s.decisionPostJSON(ctx, "halx", decisionBase(key, HalXBaseURL)+"/systemone",
		map[string]string{}, map[string]any{
			"model": row.ModelID, "state": stateValue, "questions": questions,
		})
	if derr != nil {
		return nil, derr
	}
	return checkedDecisionResult(parsed, "halx", row.ModelID, req)
}

func (s *Service) decisionAISense(ctx context.Context, row DecisionModel, key Key, req *decisionRequest) (*decisionOutcome, *decisionError) {
	if !contains([]string{"clef", "nimble", "tev1"}, row.ModelID) {
		return nil, &decisionError{status: 400, message: "Unsupported AI SENSE model"}
	}
	var stateValue any
	var stateMap map[string]any
	if json.Unmarshal(req.State, &stateMap) == nil && stateMap != nil {
		stateValue = stateMap
	} else {
		var raw any
		_ = json.Unmarshal(req.State, &raw)
		stateValue = map[string]any{"message": raw}
	}
	parsed, derr := s.decisionPostJSON(ctx, "aisense", decisionBase(key, AISenseBaseURL)+"/decide",
		map[string]string{}, map[string]any{
			"model": row.ModelID, "state": stateValue, "questions": req.questionsJSON(),
		})
	if derr != nil {
		return nil, derr
	}
	return checkedDecisionResult(parsed, "aisense", row.ModelID, req)
}

func (s *Service) decisionBlockRun(ctx context.Context, row DecisionModel, key Key, plain string, req *decisionRequest) (*decisionOutcome, *decisionError) {
	if row.ModelID != "gpt-6-luna" {
		return nil, &decisionError{status: 400, message: "Unsupported BlockRun free decision model"}
	}
	questions := []map[string]any{}
	for _, id := range req.Order {
		q := req.Questions[id]
		base := map[string]any{"name": id, "instructions": q.instructionsText()}
		switch q.Type {
		case "noul":
			base["type"] = "predicate"
			if len(q.Criteria) > 0 {
				base["instructions"] = q.instructionsText() + "\nCriteria: " + string(q.Criteria)
			}
		case "choice":
			criteria, order, ok := q.criteriaMap()
			if !ok {
				return nil, &decisionError{status: 400, message: "BlockRun choice requires a criteria map"}
			}
			if len(order) == 0 {
				return nil, &decisionError{status: 400, message: "BlockRun choice requires options"}
			}
			choices := []map[string]any{}
			for _, value := range order {
				desc, _ := criteriaText(criteria[value])
				if desc == "" {
					desc = value
				}
				choices = append(choices, map[string]any{"value": value, "description": desc})
			}
			base["type"] = "choice"
			base["choices"] = choices
		case "score":
			var levels []json.RawMessage
			if json.Unmarshal(q.Criteria, &levels) != nil || len(levels) == 0 {
				return nil, &decisionError{status: 400, message: "BlockRun score requires an ordered criteria array"}
			}
			out := []map[string]any{}
			for i, level := range levels {
				var text string
				if json.Unmarshal(level, &text) != nil {
					text = string(level)
				}
				out = append(out, map[string]any{"label": strconv.Itoa(i), "description": text})
			}
			base["type"] = "score"
			base["levels"] = out
		}
		questions = append(questions, base)
	}
	state, _ := req.stateText()
	input := state
	if input == "" {
		input = string(req.State)
	}
	parsed, derr := s.decisionPostJSON(ctx, "blockrun", decisionBase(key, BlockRunBaseURL)+"/decisions", bearerHeaders(plain), map[string]any{
		"model": row.ModelID, "input": input, "questions": questions,
	})
	if derr != nil {
		return nil, derr
	}
	m := asMap(parsed)
	rows := asList(m["answers"])
	if m == nil || m["error"] != nil || (strOf(m["model"]) != row.ModelID && strOf(m["model"]) != "openai/"+row.ModelID) || rows == nil {
		return nil, &decisionError{status: 502, message: "blockrun returned an error, invalid answers or a different decision model"}
	}
	answers := map[string]any{}
	for _, r := range rows {
		rm := asMap(r)
		name := strOf(rm["name"])
		q, known := req.Questions[name]
		if rm == nil || name == "" || !known {
			return nil, &decisionError{status: 502, message: "blockrun returned an unexpected or duplicate answer"}
		}
		if _, dup := answers[name]; dup {
			return nil, &decisionError{status: 502, message: "blockrun returned an unexpected or duplicate answer"}
		}
		if q.Type == "noul" {
			if strOf(rm["type"]) != "predicate" || !probability(rm["probability"]) {
				return nil, &decisionError{status: 502, message: "blockrun returned an invalid predicate"}
			}
			answers[name] = map[string]any{"type": "noul", "noul": rm["probability"]}
			continue
		}
		if strOf(rm["type"]) != q.Type || !probability(rm["confidence"]) {
			return nil, &decisionError{status: 502, message: "blockrun returned an invalid typed answer"}
		}
		probRows := asList(rm["probabilities"])
		if probRows == nil {
			return nil, &decisionError{status: 502, message: "blockrun returned an invalid typed answer"}
		}
		var allowed []string
		if q.Type == "choice" {
			_, order, _ := q.criteriaMap()
			allowed = order
		} else {
			var levels []json.RawMessage
			_ = json.Unmarshal(q.Criteria, &levels)
			for i := range levels {
				allowed = append(allowed, strconv.Itoa(i))
			}
		}
		probabilities := map[string]any{}
		for _, p := range probRows {
			pm := asMap(p)
			var value string
			switch v := pm["value"].(type) {
			case string:
				value = v
			case float64:
				value = strconv.FormatFloat(v, 'f', -1, 64)
			default:
				return nil, &decisionError{status: 502, message: "blockrun returned invalid answer probabilities"}
			}
			if pm == nil || !contains(allowed, value) || !probability(pm["probability"]) {
				return nil, &decisionError{status: 502, message: "blockrun returned invalid answer probabilities"}
			}
			if _, dup := probabilities[value]; dup {
				return nil, &decisionError{status: 502, message: "blockrun returned invalid answer probabilities"}
			}
			probabilities[value] = pm["probability"]
		}
		if len(probabilities) != len(allowed) {
			return nil, &decisionError{status: 502, message: "blockrun omitted answer probabilities"}
		}
		if q.Type == "choice" {
			if !contains(allowed, strOf(rm["choice"])) {
				return nil, &decisionError{status: 502, message: "blockrun returned an out-of-range answer"}
			}
			answers[name] = map[string]any{"type": "choice", "choice": rm["choice"], "probabilities": probabilities, "confidence": rm["confidence"]}
		} else {
			score, isNum := rm["score"].(float64)
			if !isNum || math.IsNaN(score) || score < 0 || score > float64(len(allowed)-1) {
				return nil, &decisionError{status: 502, message: "blockrun returned an out-of-range answer"}
			}
			answers[name] = map[string]any{"type": "score", "score": rm["score"], "probabilities": probabilities, "confidence": rm["confidence"]}
		}
	}
	if len(answers) != len(questions) {
		return nil, &decisionError{status: 502, message: "blockrun omitted requested answers"}
	}
	in, out := usageTokens(m["usage"])
	return answersOutcome(answers, in, out), nil
}

func cloudflareDecisionURL(key Key, plain, model string) (string, string, *decisionError) {
	account, token, err := parseCloudflareKey(plain)
	if err != nil {
		return "", "", &decisionError{status: 401, message: `Cloudflare key must be in format "account_id:api_token"`}
	}
	if key.BaseURL != nil && strings.TrimSpace(*key.BaseURL) != "" {
		base := strings.TrimSuffix(strings.TrimSpace(*key.BaseURL), "/")
		return base + "/accounts/" + url.PathEscape(account) + "/ai/run/" + model, token, nil
	}
	return CloudflareDecisionBase + "/accounts/" + url.PathEscape(account) + "/ai/run/" + model, token, nil
}

func (s *Service) decisionCloudflare(ctx context.Context, row DecisionModel, key Key, plain string, req *decisionRequest) (*decisionOutcome, *decisionError) {
	rawURL, token, derr := cloudflareDecisionURL(key, plain, row.ModelID)
	if derr != nil {
		return nil, derr
	}
	selector := row.ModelID
	if idx := strings.LastIndex(selector, "/"); idx >= 0 {
		selector = selector[idx+1:]
	}
	parsed, derr := s.decisionPostJSON(ctx, "cloudflare", rawURL, bearerHeaders(token), map[string]any{
		"model": selector, "state": req.State, "questions": req.questionsJSON(),
	})
	if derr != nil {
		return nil, derr
	}
	m := asMap(parsed)
	result := asMap(m["result"])
	if m == nil || m["success"] == false || result == nil {
		message := "no result"
		if errs := asList(m["errors"]); len(errs) > 0 {
			if msg := strOf(asMap(errs[0])["message"]); msg != "" {
				message = msg
			}
		}
		return nil, &decisionError{status: 502, message: "cloudflare: " + message}
	}
	answersRaw := asMap(result["answers"])
	if answersRaw == nil {
		return nil, &decisionError{status: 502, message: "cloudflare returned no answers"}
	}
	answers := map[string]json.RawMessage{}
	for id := range req.Questions {
		answer := asMap(answersRaw[id])
		if answer == nil {
			// Original passes answers through unchecked here.
			continue
		}
		encoded, _ := json.Marshal(answer)
		answers[id] = encoded
	}
	// Pass through any extra answers like the original.
	for id, raw := range answersRaw {
		if _, ok := answers[id]; !ok {
			encoded, _ := json.Marshal(raw)
			answers[id] = encoded
		}
	}
	in, out := usageTokens(result["usage"])
	return &decisionOutcome{answers: answers, inputTokens: in, outputTokens: out}, nil
}

func (s *Service) extractClairic(ctx context.Context, row DecisionModel, key Key, plain string, req *decisionRequest) (*decisionOutcome, *decisionError) {
	rawURL, token, derr := cloudflareDecisionURL(key, plain, row.ModelID)
	if derr != nil {
		return nil, derr
	}
	state, _ := req.stateText()
	payload := map[string]any{"state": state, "fields": req.fieldsJSON()}
	if row.ModelID == clairicModel {
		payload["model"] = "clairic"
	}
	parsed, derr := s.decisionPostJSON(ctx, "cloudflare", rawURL, bearerHeaders(token), payload)
	if derr != nil {
		return nil, derr
	}
	m := asMap(parsed)
	result := asMap(m["result"])
	wantModel := row.ModelID
	if idx := strings.LastIndex(wantModel, "/"); idx >= 0 {
		wantModel = wantModel[idx+1:]
	}
	if m == nil || m["success"] != true || result == nil || strOf(result["model"]) != wantModel {
		return nil, &decisionError{status: 502, message: "cloudflare returned an invalid Clairic result"}
	}
	answersRaw := asMap(result["answers"])
	if answersRaw == nil {
		return nil, &decisionError{status: 502, message: "cloudflare returned no answers"}
	}
	answers := map[string]json.RawMessage{}
	for id, field := range req.Fields {
		answer := asMap(answersRaw[id])
		if answer == nil || strOf(answer["type"]) != field.Type {
			return nil, &decisionError{status: 502, message: "cloudflare returned an invalid extraction field"}
		}
		value, present := answer["value"]
		if !present {
			return nil, &decisionError{status: 502, message: "cloudflare returned an invalid extraction field"}
		}
		if value != nil {
			if field.Type == "text" {
				if _, ok := value.(string); !ok {
					return nil, &decisionError{status: 502, message: "cloudflare returned an invalid extraction field"}
				}
			} else {
				n, ok := value.(float64)
				if !ok || math.IsNaN(n) || math.IsInf(n, 0) {
					return nil, &decisionError{status: 502, message: "cloudflare returned an invalid extraction field"}
				}
			}
		}
		encoded, _ := json.Marshal(answer)
		answers[id] = encoded
	}
	in, out := usageTokens(result["usage"])
	truncated := result["truncated"] == true
	return &decisionOutcome{answers: answers, inputTokens: in, outputTokens: out, truncated: &truncated}, nil
}

func (s *Service) decisionOpenRouter(ctx context.Context, row DecisionModel, key Key, plain string, req *decisionRequest) (*decisionOutcome, *decisionError) {
	headers := bearerHeaders(plain)
	headers["HTTP-Referer"] = "http://localhost:3001"
	headers["X-Title"] = "FreeLLMAPI"
	parsed, derr := s.decisionPostJSON(ctx, "openrouter", decisionBase(key, OpenRouterDecisionBase)+"/decisions", headers, map[string]any{
		"model": row.ModelID, "state": req.State, "questions": req.questionsJSON(),
	})
	if derr != nil {
		return nil, derr
	}
	m := asMap(parsed)
	if m == nil || m["error"] != nil {
		message := "error"
		if msg := strOf(asMap(m["error"])["message"]); msg != "" {
			message = msg
		}
		return nil, &decisionError{status: 502, message: "openrouter: " + message}
	}
	answersRaw := asMap(m["answers"])
	if answersRaw == nil {
		return nil, &decisionError{status: 502, message: "openrouter returned no answers"}
	}
	answers := map[string]json.RawMessage{}
	for id, raw := range answersRaw {
		encoded, _ := json.Marshal(raw)
		answers[id] = encoded
	}
	in, out := usageTokens(m["usage"])
	return &decisionOutcome{answers: answers, inputTokens: in, outputTokens: out}, nil
}

// ---- custom endpoints ----

const decisionFormatMismatch = "decision_format_mismatch"

func customDecisionFormatOf(raw string) string {
	if raw == "systemone" {
		return "systemone"
	}
	return "decide"
}

func formatMismatch(format string, got any) *decisionError {
	other, label, otherLabel := "systemone", "/decide", "System One"
	if format == "systemone" {
		other, label, otherLabel = "decide", "System One", "/decide"
	}
	_ = other
	sample := ""
	switch v := got.(type) {
	case string:
		sample = v
	case nil:
	default:
		encoded, _ := json.Marshal(v)
		sample = string(encoded)
	}
	sample = truncate(strings.TrimSpace(sample), 120)
	message := "custom decision endpoint did not answer in the " + label + " format"
	if sample != "" {
		message += " (got " + sample + ")"
	}
	message += ". Check the base URL, or set the endpoint's format to " + otherLabel + "."
	return &decisionError{status: 502, message: message, code: decisionFormatMismatch}
}

func (s *Service) customDecisionPost(ctx context.Context, format, rawURL string, headers map[string]string, payload any) (any, *decisionError) {
	body, _ := json.Marshal(payload)
	if headers == nil {
		headers = map[string]string{}
	}
	headers["Content-Type"] = "application/json"
	header, data, derr := s.decisionUpstream(ctx, "custom", http.MethodPost, rawURL, headers, body)
	if derr != nil {
		if derr.status == 404 || derr.status == 405 {
			return nil, formatMismatch(format, derr.message)
		}
		return nil, derr
	}
	parsed, serr := searchJSON("custom", header, data)
	if serr != nil {
		return nil, formatMismatch(format, "a body that is not JSON")
	}
	return parsed, nil
}

func (s *Service) decisionCustom(ctx context.Context, row DecisionModel, key Key, plain string, req *decisionRequest) (*decisionOutcome, *decisionError) {
	if key.BaseURL == nil || strings.TrimSpace(*key.BaseURL) == "" {
		return nil, &decisionError{status: 502, message: "custom decision endpoint has no base URL"}
	}
	base := strings.TrimSuffix(strings.TrimSpace(*key.BaseURL), "/")
	if customDecisionFormatOf(row.DecisionFormat) == "systemone" {
		return s.customSystemOne(ctx, base, row, plain, req)
	}
	return s.customDecide(ctx, base, row, plain, req)
}

func customDecisionChoices(id string, q decisionQuestion) ([]string, *decisionError) {
	switch q.Type {
	case "choice":
		_, order, ok := q.criteriaMap()
		if !ok {
			return nil, &decisionError{status: 400, message: fmt.Sprintf("Custom decision question '%s' needs a criteria map of options", id)}
		}
		if len(order) == 0 {
			return nil, &decisionError{status: 400, message: fmt.Sprintf("Custom decision question '%s' needs at least one option", id)}
		}
		return order, nil
	case "noul":
		return []string{"yes", "no"}, nil
	default:
		var levels []json.RawMessage
		if json.Unmarshal(q.Criteria, &levels) != nil || len(levels) == 0 {
			return nil, &decisionError{status: 400, message: fmt.Sprintf("Custom decision question '%s' needs an ordered criteria array of score levels", id)}
		}
		choices := []string{}
		for i := range levels {
			choices = append(choices, strconv.Itoa(i))
		}
		return choices, nil
	}
}

func spreadProbabilities(options []string, chosen string, confidence float64) map[string]float64 {
	if len(options) == 1 {
		return map[string]float64{chosen: 1}
	}
	rest := math.Round(((1-confidence)/float64(len(options)-1))*1e6) / 1e6
	out := map[string]float64{}
	for _, o := range options {
		if o == chosen {
			out[o] = confidence
		} else {
			out[o] = rest
		}
	}
	return out
}

func (s *Service) customDecide(ctx context.Context, base string, row DecisionModel, plain string, req *decisionRequest) (*decisionOutcome, *decisionError) {
	stateText, _ := req.stateText()
	if stateText == "" {
		stateText = string(req.State)
	}
	answers := map[string]any{}
	var inTokens, outTokens int64
	for _, id := range req.Order {
		q := req.Questions[id]
		choices, derr := customDecisionChoices(id, q)
		if derr != nil {
			return nil, derr
		}
		instructions := q.instructionsText()
		prompt := instructions
		if stateText != "" {
			prompt = instructions + "\n\nState: " + stateText
		}
		parsed, derr := s.customDecisionPost(ctx, "decide", base+"/decide", bearerHeaders(plain), map[string]any{
			"model": row.ModelID, "prompt": prompt, "choices": choices, "context": req.State,
		})
		if derr != nil {
			return nil, derr
		}
		m := asMap(parsed)
		in, out := usageTokens(m["usage"])
		inTokens += in
		outTokens += out
		answer, derr := customDecisionAnswer(id, q, choices, m)
		if derr != nil {
			return nil, derr
		}
		answers[id] = answer
	}
	return answersOutcome(answers, inTokens, outTokens), nil
}

func customDecisionAnswer(id string, q decisionQuestion, choices []string, m map[string]any) (map[string]any, *decisionError) {
	if m == nil || m["error"] != nil {
		return nil, formatMismatch("decide", m)
	}
	rawDecision, present := m["decision"]
	if !present {
		return nil, formatMismatch("decide", m)
	}
	var decision string
	switch v := rawDecision.(type) {
	case string:
		decision = v
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, &decisionError{status: 502, message: fmt.Sprintf("custom decision endpoint returned no decision for '%s'", id)}
		}
		decision = strconv.FormatFloat(v, 'f', -1, 64)
	default:
		return nil, &decisionError{status: 502, message: fmt.Sprintf("custom decision endpoint returned no decision for '%s'", id)}
	}
	if decision == "" {
		return nil, &decisionError{status: 502, message: fmt.Sprintf("custom decision endpoint returned no decision for '%s'", id)}
	}
	confidence := 1.0
	if raw, ok := m["confidence"]; ok {
		if !probability(raw) {
			return nil, &decisionError{status: 502, message: "custom decision endpoint returned an invalid confidence"}
		}
		confidence = raw.(float64)
	}
	reasoning := map[string]any{}
	if text := strOf(m["reasoning"]); text != "" {
		reasoning["reasoning"] = text
	}
	merge := func(answer map[string]any) map[string]any {
		for k, v := range reasoning {
			answer[k] = v
		}
		return answer
	}
	switch q.Type {
	case "choice":
		if !contains(choices, decision) {
			return nil, &decisionError{status: 502, message: fmt.Sprintf("custom decision endpoint returned '%s' for '%s', which is not one of its options", decision, id)}
		}
		return merge(map[string]any{
			"type": "choice", "choice": decision,
			"probabilities": spreadProbabilities(choices, decision, confidence),
			"confidence":    confidence,
		}), nil
	case "noul":
		if decision != "yes" && decision != "no" {
			return nil, &decisionError{status: 502, message: fmt.Sprintf("custom decision endpoint returned '%s' for '%s', expected 'yes' or 'no'", decision, id)}
		}
		noul := confidence
		if decision == "no" {
			noul = 1 - confidence
		}
		return merge(map[string]any{"type": "noul", "noul": noul, "confidence": confidence}), nil
	default:
		score, err := strconv.Atoi(decision)
		if err != nil || score < 0 || score >= len(choices) {
			return nil, &decisionError{status: 502, message: fmt.Sprintf("custom decision endpoint returned '%s' for '%s', expected a level 0–%d", decision, id, len(choices)-1)}
		}
		return merge(map[string]any{
			"type": "score", "score": score,
			"probabilities": spreadProbabilities(choices, decision, confidence),
			"confidence":    confidence,
		}), nil
	}
}

func (s *Service) customSystemOne(ctx context.Context, base string, row DecisionModel, plain string, req *decisionRequest) (*decisionOutcome, *decisionError) {
	parsed, derr := s.customDecisionPost(ctx, "systemone", base+"/systemone", bearerHeaders(plain), map[string]any{
		"model": row.ModelID, "state": req.State, "questions": req.questionsJSON(),
	})
	if derr != nil {
		return nil, derr
	}
	m := asMap(parsed)
	answersRaw := asMap(m["answers"])
	if m == nil || m["error"] != nil || answersRaw == nil ||
		(m["model"] != nil && strOf(m["model"]) == "" && m["model"] != "") {
		return nil, formatMismatch("systemone", parsed)
	}
	if m["model"] != nil {
		if _, ok := m["model"].(string); !ok {
			return nil, formatMismatch("systemone", parsed)
		}
	}
	answers := map[string]json.RawMessage{}
	for id, q := range req.Questions {
		answer := asMap(answersRaw[id])
		if answer == nil || strOf(answer["type"]) != q.Type {
			return nil, formatMismatch("systemone", parsed)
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
		if !valid || (answer["confidence"] != nil && !probability(answer["confidence"])) {
			return nil, &decisionError{status: 502, message: fmt.Sprintf("custom decision endpoint returned an invalid %s answer for '%s'", q.Type, id)}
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

// ProbeCustomDecision runs the original's one-question health
// probe for a custom decision endpoint (unlogged). checked=false
// means the result says nothing about the format.
func (s *Service) ProbeCustomDecision(ctx context.Context, baseURL, plain, modelID, format string) (checked bool, probeErr string) {
	req := &decisionRequest{
		State: json.RawMessage(`"The sky is blue."`),
		Questions: map[string]decisionQuestion{
			"probe": {Type: "noul", Instructions: json.RawMessage(`"Is this sentence about the sky?"`)},
		},
		Order: []string{"probe"},
	}
	row := DecisionModel{MediaModel: MediaModel{
		Platform: "custom", ModelID: modelID, Modality: "decision", DecisionFormat: format,
	}}
	key := Key{Platform: "custom", BaseURL: &baseURL}
	_, derr := s.decisionCustom(ctx, row, key, plain, req)
	if derr == nil {
		return true, ""
	}
	if derr.status == 429 {
		return false, ""
	}
	// Transport failures (502 without format code from a refused
	// connection) say nothing about the format; an HTTP answer
	// does. decisionUpstream transport errors carry the Go error.
	if derr.status == 502 && derr.code != decisionFormatMismatch &&
		(strings.Contains(derr.message, "connection refused") ||
			strings.Contains(derr.message, "no such host") ||
			strings.Contains(derr.message, "timeout") ||
			strings.Contains(derr.message, "deadline")) {
		return false, ""
	}
	return true, derr.message
}
