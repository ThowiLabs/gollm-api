package llmapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// Specialist text models (ronda D1): GET /v1/text/models,
// POST /v1/text/translate and POST /v1/text/summarize, ported in
// semantics from the original's services/specialist-text.ts +
// routes/proxy.ts. Translation/summarization are fixed tasks over
// media_models rows with modality='translation'|'summarization'
// (catalog specialistTextModels registry), never chat routing and
// never failover: the caller pins the exact model id, one row
// serves it. OVH is keyless (stream passthrough allowed); the
// other translation platforms ride their platform keys
// (cohere/cloudflare/blaze/xkiro chat-shaped with a translate
// instruction, tanod free endpoint). Every attempt that reaches a
// provider logs one requests row with request_type=translation|
// summarization and estimated tokens, so monthly caps and Uso
// see it, exactly like the original.

var specialistTargets = map[string]map[string]string{
	"cohere": {
		"command-a-translate-08-2025":   "translation",
		"north-small-translate-09-2026": "translation",
	},
	"tanod": {"argos-translate": "translation"},
	"blaze": {"free/hunyuan-mt-7b": "translation"},
	"ovh": {
		"Olala-v1.0-translate": "translation",
		"Olala-v1.0-summarise": "summarization",
	},
	"cloudflare": {
		"@cf/meta/m2m100-1.2b":                  "translation",
		"@cf/ai4bharat/indictrans2-en-indic-1B": "translation",
	},
	"xkiro": {
		"cohere/command-a-translate":   "translation",
		"cohere/north-small-translate": "translation",
	},
}

// SpecialistTask is the task a (platform, model) specialist
// serves, "" when it is not a known specialist.
func SpecialistTask(platform, modelID string) string {
	if models, ok := specialistTargets[platform]; ok {
		return models[modelID]
	}
	return ""
}

// SpecialistPlatforms lists platforms that can serve specialists
// (panel/API-keys labelling).
var SpecialistPlatforms = []struct {
	Platform string
	Name     string
	Keyless  bool
}{
	{"ovh", "OVHcloud", true},
	{"cohere", "Cohere", false},
	{"tanod", "Tanod", true},
	{"blaze", "BlazeAPI", false},
	{"cloudflare", "Cloudflare Workers AI", false},
	{"xkiro", "xKiro", false},
}

var (
	OVHBaseURL    = "https://oai.endpoints.kepler.ai.cloud.ovh.net/v1"
	CohereBaseURL = "https://api.cohere.com/v2"
	BlazeBaseURL  = "https://api.blazeapi.org/paid/v1"
	XKiroBaseURL  = "https://api.xkiro.com/v1"
)

// SpecialistModel is one enabled specialist row.
type SpecialistModel struct {
	MediaModel
	Enabled bool
	Task    string
}

// SpecialistStore is the optional Store extension.
type SpecialistStore interface {
	SpecialistModels(ctx context.Context) ([]SpecialistModel, error)
}

func roughTokens(text string) int64 {
	return int64(math.Ceil(float64(len(text)) / 4))
}

func specialistError(status int, message string) Result {
	body, _ := json.Marshal(map[string]any{"error": map[string]any{"message": message}})
	return Result{Status: status, Body: body}
}

// TextModelsBody renders GET /v1/text/models.
func (s *Service) TextModelsBody(ctx context.Context) ([]byte, error) {
	store, ok := s.Store.(SpecialistStore)
	if !ok {
		return nil, fmt.Errorf("specialists are not available in this store")
	}
	rows, err := store.SpecialistModels(ctx)
	if err != nil {
		return nil, err
	}
	data := []map[string]any{}
	for _, r := range rows {
		if !r.Enabled || SpecialistTask(r.Platform, r.ModelID) != r.Task {
			continue
		}
		data = append(data, map[string]any{
			"id": r.ModelID, "platform": r.Platform, "task": r.Task,
		})
	}
	return json.Marshal(map[string]any{"object": "list", "data": data})
}

var languageRe = regexp.MustCompile(`^[a-zA-Z]{2,3}([-_][a-zA-Z0-9]{2,8})*$`)

type specialistRequest struct {
	Model          string
	Input          string
	Stream         bool
	SourceLanguage string
	TargetLanguage string
}

// parseSpecialistBody mirrors the zod strict schema.
func parseSpecialistBody(task string, raw []byte) (*specialistRequest, bool) {
	var top map[string]json.RawMessage
	if json.Unmarshal(raw, &top) != nil || top == nil {
		return nil, false
	}
	allowed := map[string]bool{"model": true, "input": true, "stream": true}
	if task == "translation" {
		allowed["source_language"] = true
		allowed["target_language"] = true
	}
	for k := range top {
		if !allowed[k] {
			return nil, false
		}
	}
	req := &specialistRequest{}
	if json.Unmarshal(top["model"], &req.Model) != nil || req.Model == "" {
		return nil, false
	}
	if json.Unmarshal(top["input"], &req.Input) != nil {
		return nil, false
	}
	req.Input = strings.TrimSpace(req.Input)
	if req.Input == "" || len(req.Input) > 32000 {
		return nil, false
	}
	if v, ok := top["stream"]; ok {
		if json.Unmarshal(v, &req.Stream) != nil {
			return nil, false
		}
	}
	if task == "translation" {
		if json.Unmarshal(top["source_language"], &req.SourceLanguage) != nil ||
			json.Unmarshal(top["target_language"], &req.TargetLanguage) != nil ||
			!languageRe.MatchString(req.SourceLanguage) || len(req.SourceLanguage) > 35 ||
			!languageRe.MatchString(req.TargetLanguage) || len(req.TargetLanguage) > 35 {
			return nil, false
		}
	}
	return req, true
}

// Specialist runs POST /v1/text/translate|summarize. Streaming
// (OVH only) returns Result.Stream with the upstream SSE body.
func (s *Service) Specialist(ctx context.Context, task string, raw []byte) Result {
	req, ok := parseSpecialistBody(task, raw)
	if !ok {
		return specialistError(400, "Provide model, input and, for translation, source_language and target_language.")
	}
	store, ok := s.Store.(SpecialistStore)
	if !ok {
		return specialistError(501, "specialists are not available in this store")
	}
	rows, err := store.SpecialistModels(ctx)
	if err != nil {
		return specialistError(502, "Specialist request failed.")
	}
	var row *SpecialistModel
	for i := range rows {
		if rows[i].Enabled && rows[i].ModelID == req.Model && rows[i].Task == task &&
			SpecialistTask(rows[i].Platform, rows[i].ModelID) == task {
			row = &rows[i]
			break
		}
	}
	if row == nil {
		return specialistError(404, "No enabled specialist matching this model and task.")
	}
	started := s.now()
	inputTokens := roughTokens(req.Input)
	logged := false
	var keyID *int64
	log := func(status, errText, output string) {
		if logged {
			return
		}
		logged = true
		var outTokens int64
		if output != "" {
			outTokens = roughTokens(output)
		}
		s.Store.RecordAttempt(ctx, Attempt{
			Platform: row.Platform, ModelID: req.Model, KeyID: keyID,
			Status: status, InputTokens: inputTokens, OutputTokens: outTokens,
			LatencyMs: s.now().Sub(started).Milliseconds(), Error: errText,
			RequestType: task,
		})
		if status == "success" && keyID != nil {
			if hs, ok := s.Store.(interface {
				MarkKeyHealthy(ctx context.Context, keyID int64)
			}); ok {
				hs.MarkKeyHealthy(ctx, *keyID)
			}
		}
	}
	done := func(output string) Result {
		log("success", "", output)
		body, _ := json.Marshal(map[string]any{
			"model": req.Model, "task": task, "output": output,
		})
		return Result{Status: 200, Body: body, Platform: row.Platform,
			ServedModel: req.Model, ModelDBID: row.DBID}
	}

	if row.Platform != "ovh" && task == "translation" {
		if req.Stream {
			return specialistError(400, "Use stream:false for this translation route.")
		}
		keys, err := s.Store.KeysFor(ctx, Model{Platform: row.Platform, ModelID: req.Model})
		if err != nil {
			keys = nil
		}
		var chosen *Key
		var plain string
		budgetBlocked := false
		for i := range keys {
			k := keys[i]
			if k.Status != "" && k.Status != "healthy" && k.Status != "unknown" {
				continue
			}
			p, err := s.decrypt(k)
			if err != nil || p == "" {
				continue
			}
			if qs, ok := s.Store.(QuotaStore); ok {
				verdict, qerr := qs.CheckQuota(ctx, Model{Platform: row.Platform, ModelID: req.Model}, k, inputTokens, s.now())
				if qerr == nil && !verdict.Allowed {
					budgetBlocked = true
					continue
				}
			}
			chosen, plain = &keys[i], p
			break
		}
		if chosen == nil {
			if budgetBlocked {
				return specialistError(429, "No usable translation credential.")
			}
			return specialistError(503, "No usable translation credential.")
		}
		keyID = &chosen.ID
		output, status, errText := s.specialistTranslate(ctx, row, *chosen, plain, req)
		if errText != "" {
			log("error", errText, "")
			return specialistError(status, errText)
		}
		return done(output)
	}

	// OVH keyless path (translation + summarization, stream ok).
	messages := []map[string]any{}
	if task == "summarization" {
		messages = append(messages, map[string]any{
			"role":    "system",
			"content": "Summarize the supplied text concisely in its original language. Return only the summary, with no greeting, commentary, or follow-up.",
		})
	}
	messages = append(messages, map[string]any{"role": "user", "content": req.Input})
	payload := map[string]any{"model": req.Model, "messages": messages, "stream": req.Stream}
	if task == "translation" {
		payload["source_language"] = req.SourceLanguage
		payload["target_language"] = req.TargetLanguage
	}
	body, _ := json.Marshal(payload)
	upCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	httpReq, err := http.NewRequestWithContext(upCtx, http.MethodPost, OVHBaseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		cancel()
		log("error", err.Error(), "")
		return specialistError(502, "Specialist request failed.")
	}
	httpReq.Header.Set("Content-Type", "application/json")
	client := s.clientCtx(ctx)
	noRedirect := *client
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	resp, err := noRedirect.Do(httpReq)
	if err != nil {
		cancel()
		log("error", truncate(err.Error(), 500), "")
		return specialistError(502, "Specialist request failed.")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		resp.Body.Close()
		cancel()
		log("error", fmt.Sprintf("OVH returned HTTP %d", resp.StatusCode), "")
		status := 502
		if resp.StatusCode == 429 {
			status = 429
		}
		return specialistError(status, fmt.Sprintf("OVH specialist returned HTTP %d", resp.StatusCode))
	}
	if req.Stream {
		if !strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
			resp.Body.Close()
			cancel()
			log("error", "Invalid event stream", "")
			return specialistError(502, "Specialist request failed.")
		}
		return Result{
			Status: 200, Stream: resp.Body,
			Platform: row.Platform, ServedModel: req.Model, ModelDBID: row.DBID,
			Finish: func(_, _ int64, copyErr error) {
				defer cancel()
				if copyErr != nil {
					log("error", truncate(copyErr.Error(), 500), "")
					return
				}
				log("success", "", "")
			},
		}
	}
	defer cancel()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	resp.Body.Close()
	var parsed any
	_ = json.Unmarshal(data, &parsed)
	m := asMap(parsed)
	content := ""
	if choices := asList(m["choices"]); len(choices) > 0 {
		content = strOf(asMap(asMap(choices[0])["message"])["content"])
	}
	if strOf(m["model"]) != req.Model || strings.TrimSpace(content) == "" {
		log("error", "Invalid completion", "")
		return specialistError(502, "Specialist request failed.")
	}
	return done(content)
}

// specialistTranslate runs one keyed translation attempt.
// Returns (output, httpStatus, errorText); errorText "" = ok.
func (s *Service) specialistTranslate(ctx context.Context, row *SpecialistModel, key Key, plain string, req *specialistRequest) (string, int, string) {
	source, target := req.SourceLanguage, req.TargetLanguage
	switch row.Platform {
	case "tanod":
		if len(req.Input) > 5000 || source == target {
			return "", 400, "Tanod free translation unavailable or unsupported."
		}
		m, derr := s.tanodCall(ctx, decisionBase(key, TanodBaseURL), "text/translate", map[string]any{
			"text": req.Input, "source": source, "target": target,
		})
		if derr != nil {
			return "", derr.status, "Tanod free translation unavailable or unsupported."
		}
		if strOf(m["engine"]) != "argos-translate (offline)" ||
			strOf(m["source_lang"]) != source || strOf(m["target_lang"]) != target ||
			strings.TrimSpace(strOf(m["text"])) == "" {
			return "", 502, "Tanod free translation unavailable or unsupported."
		}
		return strOf(m["text"]), 200, ""
	case "cohere":
		parsed, derr := s.decisionPostJSON(ctx, "cohere", decisionBase(key, CohereBaseURL)+"/chat", bearerHeaders(plain), map[string]any{
			"model": req.Model, "stream": false,
			"messages": []map[string]any{{"role": "user",
				"content": "Translate from " + source + " to " + target + ". Return only the translation:\n" + req.Input}},
		})
		if derr != nil {
			status := 502
			if derr.status == 429 {
				status = 429
			}
			return "", status, "Cohere translation unavailable."
		}
		m := asMap(parsed)
		var parts []string
		for _, part := range asList(asMap(m["message"])["content"]) {
			pm := asMap(part)
			if strOf(pm["type"]) == "text" {
				parts = append(parts, strOf(pm["text"]))
			}
		}
		output := strings.TrimSpace(strings.Join(parts, ""))
		if output == "" || (m["model"] != nil && strOf(m["model"]) != req.Model) {
			return "", 502, "Specialist request failed."
		}
		return output, 200, ""
	case "cloudflare":
		indic := strings.Contains(req.Model, "indictrans2")
		if indic && source != "en" && source != "eng_Latn" {
			return "", 400, "This model translates from English only."
		}
		rawURL, token, derr := cloudflareDecisionURL(key, plain, req.Model)
		if derr != nil {
			return "", 502, "Specialist request failed."
		}
		var payload map[string]any
		if indic {
			payload = map[string]any{"text": req.Input, "target_language": target}
		} else {
			payload = map[string]any{"text": req.Input, "source_lang": source, "target_lang": target}
		}
		parsed, derr := s.decisionPostJSON(ctx, "cloudflare", rawURL, bearerHeaders(token), payload)
		if derr != nil {
			return "", 502, "Specialist request failed."
		}
		m := asMap(parsed)
		result := asMap(m["result"])
		output := ""
		if m["success"] == true && result != nil {
			if indic {
				if list := asList(result["translations"]); len(list) > 0 {
					output, _ = list[0].(string)
				}
			} else {
				output = strOf(result["translated_text"])
			}
		}
		if strings.TrimSpace(output) == "" {
			return "", 502, "Specialist request failed."
		}
		return output, 200, ""
	case "blaze", "xkiro":
		base := BlazeBaseURL
		if row.Platform == "xkiro" {
			base = XKiroBaseURL
		}
		parsed, derr := s.decisionPostJSON(ctx, row.Platform, decisionBase(key, base)+"/chat/completions", bearerHeaders(plain), map[string]any{
			"model": req.Model, "stream": false,
			"messages": []map[string]any{{"role": "user",
				"content": "Translate from " + source + " to " + target + ". Return only the translation:\n" + req.Input}},
		})
		if derr != nil {
			return "", 502, "Specialist request failed."
		}
		m := asMap(parsed)
		content := ""
		if choices := asList(m["choices"]); len(choices) > 0 {
			content = strOf(asMap(asMap(choices[0])["message"])["content"])
		}
		if strOf(m["model"]) != req.Model || strings.TrimSpace(content) == "" {
			return "", 502, "Specialist request failed."
		}
		return content, 200, ""
	}
	return "", 502, "Specialist request failed."
}
