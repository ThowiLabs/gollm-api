package llmapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Ronda D1: decision/specialist con mocks (sin cuota real). Las
// keys de test llevan base_url al mock, como un relay.

type decisionFakeStore struct {
	*fakeStore
	rows        []DecisionModel
	specialists []SpecialistModel
	keysByModel map[string][]Key
	logged      []DecisionAttempt
	cools       []string
	nyckelUsed  int64
}

func (f *decisionFakeStore) DecisionModels(context.Context) ([]DecisionModel, error) {
	return f.rows, nil
}
func (f *decisionFakeStore) SpecialistModels(context.Context) ([]SpecialistModel, error) {
	return f.specialists, nil
}
func (f *decisionFakeStore) KeysFor(_ context.Context, m Model) ([]Key, error) {
	return f.keysByModel[m.Platform+"/"+m.ModelID], nil
}
func (f *decisionFakeStore) RecordDecision(_ context.Context, a DecisionAttempt) {
	f.logged = append(f.logged, a)
}
func (f *decisionFakeStore) ReserveMonthlyCalls(_ context.Context, _ string, _ string, units int64) bool {
	if f.nyckelUsed+units > 100 {
		return false
	}
	f.nyckelUsed += units
	return true
}
func (f *decisionFakeStore) CooldownSource(_ context.Context, platform, modelID string, keyID int64, _ int64, source string) {
	f.cools = append(f.cools, fmt.Sprintf("%s/%s/%d/%s", platform, modelID, keyID, source))
}

func decisionService(store *decisionFakeStore) *Service {
	return &Service{Store: store, Decrypt: func(encrypted, iv, tag string) (string, error) {
		return encrypted, nil
	}}
}

func decisionRow(id int64, platform, modelID string, priority int64) DecisionModel {
	return DecisionModel{
		MediaModel: MediaModel{DBID: id, Platform: platform, ModelID: modelID,
			DisplayName: modelID, Modality: "decision", Priority: priority},
		Enabled: true, KeyCount: 1, HealthyKeyCount: 1,
	}
}

const choiceBody = `{"state":"great service","questions":{"answer":{"type":"choice","instructions":"positive?","criteria":{"positive":null,"negative":null}}}}`

func TestDecisionCustomDecideAndSystemOne(t *testing.T) {
	var paths []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/decide" {
			io.WriteString(w, `{"decision":"positive","confidence":0.9,"reasoning":"suena bien"}`)
			return
		}
		io.WriteString(w, `{"model":"otro-nombre","answers":{"answer":{"type":"choice","choice":"negative","confidence":0.7}},"usage":{"input_tokens":12,"output_tokens":0}}`)
	}))
	defer upstream.Close()
	keyID := int64(3)
	row := decisionRow(9, "custom", "mi-decider", 1)
	row.KeyID = &keyID
	store := &decisionFakeStore{
		fakeStore: &fakeStore{},
		rows:      []DecisionModel{row},
		keysByModel: map[string][]Key{
			"custom/mi-decider": {searchKey(3, "custom", "relay-key", upstream.URL)},
		},
	}
	svc := decisionService(store)
	res := svc.Decisions(context.Background(), []byte(choiceBody))
	if res.Status != 200 || !strings.Contains(string(res.Body), `"choice":"positive"`) ||
		!strings.Contains(string(res.Body), `"object":"decision"`) ||
		!strings.Contains(string(res.Body), `"provider":"custom"`) {
		t.Fatalf("decide status %d body %s", res.Status, res.Body)
	}
	if len(store.logged) != 1 || store.logged[0].Status != "ok" || store.logged[0].QuestionCount != 1 {
		t.Fatalf("logged %+v", store.logged)
	}
	// System One format on the same row.
	store.rows[0].DecisionFormat = "systemone"
	res = svc.Decisions(context.Background(), []byte(choiceBody))
	if res.Status != 200 || !strings.Contains(string(res.Body), `"choice":"negative"`) ||
		!strings.Contains(string(res.Body), `"input_tokens":12`) {
		t.Fatalf("systemone status %d body %s", res.Status, res.Body)
	}
	if strings.Join(paths, ",") != "/decide,/systemone" {
		t.Fatalf("paths %v", paths)
	}
}

func TestDecisionFailoverKeysAndModels(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer bad" {
			w.WriteHeader(401)
			io.WriteString(w, `{"error":"invalid"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"model":"inception/mercury-decide:free","answers":{"answer":{"type":"choice","choice":"positive"}},"usage":{"input_tokens":5,"output_tokens":0}}`)
	}))
	defer upstream.Close()
	store := &decisionFakeStore{
		fakeStore: &fakeStore{},
		rows:      []DecisionModel{decisionRow(1, "openrouter", "inception/mercury-decide:free", 1)},
		keysByModel: map[string][]Key{
			"openrouter/inception/mercury-decide:free": {
				searchKey(1, "openrouter", "bad", upstream.URL),
				searchKey(2, "openrouter", "good", upstream.URL),
			},
		},
	}
	res := decisionService(store).Decisions(context.Background(), []byte(choiceBody))
	if res.Status != 200 {
		t.Fatalf("status %d body %s", res.Status, res.Body)
	}
	if len(store.logged) != 2 || store.logged[0].Status != "error" || store.logged[1].Status != "ok" {
		t.Fatalf("logged %+v", store.logged)
	}
	if len(store.cools) != 1 || !strings.HasSuffix(store.cools[0], "/1/heuristic") {
		t.Fatalf("cools %v", store.cools)
	}
}

func TestDecisionNoKey503ValidationAndPins(t *testing.T) {
	store := &decisionFakeStore{
		fakeStore:   &fakeStore{},
		rows:        []DecisionModel{decisionRow(1, "cloudflare", "@cf/cloudflare/clef-flash", 1)},
		keysByModel: map[string][]Key{},
	}
	store.rows[0].KeyCount, store.rows[0].HealthyKeyCount = 0, 0
	svc := decisionService(store)
	res := svc.Decisions(context.Background(), []byte(choiceBody))
	if res.Status != 503 || !strings.Contains(string(res.Body), "no_decision_keys") ||
		!strings.Contains(string(res.Body), "decision error: No decision model is available") {
		t.Fatalf("no key %d %s", res.Status, res.Body)
	}
	for _, raw := range []string{
		`{}`, `{"state":"x"}`, `{"state":"","questions":{"a":{"type":"noul","instructions":"?"}}}`,
		`{"state":"x","questions":{}}`,
		`{"state":"x","questions":{"a":{"type":"bogus","instructions":"?"}}}`,
		`{"state":"x","questions":{"a":{"type":"noul"}}}`,
		`{"state":"x","questions":{"a":{"type":"noul","instructions":"?"}},"fields":{"f":{"type":"text"}}}`,
		`{"state":123,"fields":{"f":{"type":"text"}}}`,
		`{"model":"","state":"x","questions":{"a":{"type":"noul","instructions":"?"}}}`,
	} {
		if res := svc.Decisions(context.Background(), []byte(raw)); res.Status != 400 ||
			!strings.Contains(string(res.Body), "Invalid request:") {
			t.Fatalf("validation %s -> %d %s", raw, res.Status, res.Body)
		}
	}
	res = svc.Decisions(context.Background(), []byte(
		`{"model":"nope","state":"x","questions":{"a":{"type":"noul","instructions":"?"}}}`))
	if res.Status != 400 || !strings.Contains(string(res.Body), "Unknown decision model 'nope'") {
		t.Fatalf("unknown pin %d %s", res.Status, res.Body)
	}
	store.rows[0].Enabled = false
	res = svc.Decisions(context.Background(), []byte(
		`{"model":"@cf/cloudflare/clef-flash","state":"x","questions":{"a":{"type":"noul","instructions":"?"}}}`))
	if res.Status != 400 || !strings.Contains(string(res.Body), "turned off") {
		t.Fatalf("disabled pin %d %s", res.Status, res.Body)
	}
	// Clairic with questions is a 400 before any upstream call.
	res = svc.Decisions(context.Background(), []byte(
		`{"model":"@cf/cloudflare/clairic","state":"x","questions":{"a":{"type":"noul","instructions":"?"}}}`))
	if res.Status != 400 || !strings.Contains(string(res.Body), "Clairic requires fields") {
		t.Fatalf("clairic questions %d %s", res.Status, res.Body)
	}
}

func TestDecisionAdaptersShapes(t *testing.T) {
	cases := []struct {
		platform, model, body, response, wantPath, wantInBody string
	}{
		{"nutrient", "nutrient-systemone", choiceBody,
			`{"model":"nutrient-systemone","answers":{"answer":{"type":"choice","choice":"positive"}},"usage":{"input_tokens":3,"output_tokens":0}}`,
			"/systemone", `"choice":"positive"`},
		{"apinex", "apinex-decide", choiceBody,
			`{"model":"apinex-decide","answers":{"answer":{"type":"choice","choice":"negative"}},"usage":{}}`,
			"/decisions", `"choice":"negative"`},
		{"beatapi", "beat-decide", choiceBody,
			`{"model":"beat-decide","answers":{"answer":{"type":"choice","choice":"positive"}},"usage":{}}`,
			"/systemone", `"choice":"positive"`},
		{"halx", "THX-01", choiceBody,
			`{"model":"THX-01","answers":{"answer":{"type":"choice","choice":"positive"}},"usage":{}}`,
			"/systemone", `"choice":"positive"`},
		{"aisense", "clef", choiceBody,
			`{"model":"clef","answers":{"answer":{"type":"choice","choice":"positive"}},"usage":{},"model_version":"v1"}`,
			"/decide", `"model_version":"v1"`},
		{"classifierdev", "jev-latest", choiceBody,
			`{"model":"jev-1.13.0","answers":{"answer":{"type":"choice","choice":"positive"}},"usage":{}}`,
			"/systemone", `"model_version":"jev-1.13.0"`},
		{"google", "gemini-decision-1", choiceBody,
			`{"answers":{"answer":{"type":"choice","choice":"positive","confidence":0.8}},"usage":{"total_input_tokens":9,"total_output_tokens":0}}`,
			"/decisions", `"input_tokens":9`},
		{"silvr", "gemini-decision-1",
			`{"state":"x","questions":{"a":{"type":"noul","instructions":"ok?"}}}`,
			`{"model":"gemini-decision-1","answers":[{"name":"a","type":"predicate","probability":0.42}],"usage":{"input_tokens":4,"output_tokens":0}}`,
			"/decisions", `"noul":0.42`},
		{"munito", "perplexity-ai/pplx-decider-v1.3", choiceBody,
			`{"model":"perplexity-ai/pplx-decider-v1.3","answers":[{"type":"choice","choice":"positive"}],"usage":{"input_tokens":2,"output_tokens":0}}`,
			"/decisions", `"choice":"positive"`},
		{"meganova", "BAAI/bge-reranker-v2-m3", choiceBody,
			`{"model":"BAAI/bge-reranker-v2-m3","results":[{"index":1,"relevance_score":0.9},{"index":0,"relevance_score":0.1}]}`,
			"/rerank", `"choice":"negative"`},
		{"tanod", "nli-deberta-v3-xsmall", choiceBody,
			`{"model":{"source":"cross-encoder/nli-deberta-v3-xsmall"},"labels":[{"label":"positive","score":0.8},{"label":"negative","score":0.2}]}`,
			"/classify/zero-shot", `"choice":"positive"`},
		{"blockrun", "gpt-6-luna", choiceBody,
			`{"model":"gpt-6-luna","answers":[{"name":"answer","type":"choice","choice":"positive","confidence":0.9,"probabilities":[{"value":"positive","probability":0.9},{"value":"negative","probability":0.1}]}],"usage":{"input_tokens":7,"output_tokens":0}}`,
			"/decisions", `"choice":"positive"`},
		{"cloudflare", "@cf/cloudflare/clef-flash", choiceBody,
			`{"success":true,"result":{"answers":{"answer":{"type":"choice","choice":"positive"}},"usage":{"input_tokens":6,"output_tokens":0}}}`,
			"/accounts/acct/ai/run/@cf/cloudflare/clef-flash", `"choice":"positive"`},
	}
	for _, tc := range cases {
		var gotPath string
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, tc.response)
		}))
		plain := "test-key"
		if tc.platform == "cloudflare" {
			plain = "acct:token"
		}
		if decisionKeyless(tc.platform) {
			plain = "no-key"
		}
		store := &decisionFakeStore{
			fakeStore: &fakeStore{},
			rows:      []DecisionModel{decisionRow(1, tc.platform, tc.model, 1)},
			keysByModel: map[string][]Key{
				tc.platform + "/" + tc.model: {searchKey(1, tc.platform, plain, upstream.URL)},
			},
		}
		// Pin the model (nyckel/meganova are pin-only in auto),
		// preserving criteria order in the raw body.
		raw := []byte(`{"model":"` + tc.model + `",` + tc.body[1:])
		res := decisionService(store).Decisions(context.Background(), raw)
		upstream.Close()
		if res.Status != 200 || !strings.Contains(string(res.Body), tc.wantInBody) {
			t.Fatalf("%s status %d body %s", tc.platform, res.Status, res.Body)
		}
		if gotPath != tc.wantPath {
			t.Fatalf("%s path %s want %s", tc.platform, gotPath, tc.wantPath)
		}
	}
}

func TestDecision60dbNyckelToolcallClairic(t *testing.T) {
	// 60db: plan check + systemone.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/billing/current-plan" {
			io.WriteString(w, `{"data":{"plan":{"slug":"free","next_payment_usd":null},"credits":{"remaining_credits":10}}}`)
			return
		}
		io.WriteString(w, `{"model":"60db-judge-model-v1","answers":{"answer":{"type":"choice","choice":"positive"}},"usage":{}}`)
	}))
	defer upstream.Close()
	store := &decisionFakeStore{
		fakeStore: &fakeStore{},
		rows:      []DecisionModel{decisionRow(1, "60db", "60db-judge-model-v1", 1)},
		keysByModel: map[string][]Key{
			"60db/60db-judge-model-v1": {searchKey(1, "60db", "k", upstream.URL)},
		},
	}
	if res := decisionService(store).Decisions(context.Background(), []byte(choiceBody)); res.Status != 200 {
		t.Fatalf("60db %d %s", res.Status, res.Body)
	}

	// Nyckel: token + invoke, pinned sentiment shape.
	nyckel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/connect/token" {
			io.WriteString(w, `{"access_token":"tok"}`)
			return
		}
		io.WriteString(w, `{"labelName":"Positive","confidence":0.95}`)
	}))
	defer nyckel.Close()
	store = &decisionFakeStore{
		fakeStore: &fakeStore{},
		rows:      []DecisionModel{decisionRow(1, "nyckel", "text-sentiment-analyzer", 1)},
		keysByModel: map[string][]Key{
			"nyckel/text-sentiment-analyzer": {searchKey(1, "nyckel", "cid:secret:abc123", nyckel.URL)},
		},
	}
	res := decisionService(store).Decisions(context.Background(), []byte(
		`{"model":"text-sentiment-analyzer","state":"great!","questions":{"answer":{"type":"choice","instructions":"Classify sentiment","criteria":{"positive":null,"negative":null,"neutral":null}}}}`))
	if res.Status != 200 || !strings.Contains(string(res.Body), `"choice":"positive"`) {
		t.Fatalf("nyckel %d %s", res.Status, res.Body)
	}
	if store.nyckelUsed != 1 {
		t.Fatalf("nyckel allowance used %d", store.nyckelUsed)
	}

	// Toolcall (kilo): zero-price tool selection.
	kilo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"model":"scaledown/toolcall:free","choices":[{"message":{"tool_calls":[{"type":"function","function":{"name":"option_1","arguments":"{}"}}]}}],"usage":{"prompt_tokens":10,"completion_tokens":2,"cost":0}}`)
	}))
	defer kilo.Close()
	store = &decisionFakeStore{
		fakeStore: &fakeStore{},
		rows:      []DecisionModel{decisionRow(1, "kilo", "scaledown/toolcall:free", 1)},
		keysByModel: map[string][]Key{
			"kilo/scaledown/toolcall:free": {searchKey(1, "kilo", "no-key", kilo.URL)},
		},
	}
	res = decisionService(store).Decisions(context.Background(), []byte(choiceBody))
	if res.Status != 200 || !strings.Contains(string(res.Body), `"choice":"negative"`) {
		t.Fatalf("toolcall %d %s", res.Status, res.Body)
	}

	// Clairic extraction.
	cf := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"success":true,"result":{"model":"clairic","answers":{"total":{"type":"number","value":1080,"confidence":0.99}},"usage":{"input_tokens":20,"output_tokens":0},"truncated":false}}`)
	}))
	defer cf.Close()
	store = &decisionFakeStore{
		fakeStore: &fakeStore{},
		rows:      []DecisionModel{decisionRow(1, "cloudflare", "@cf/cloudflare/clairic", 1)},
		keysByModel: map[string][]Key{
			"cloudflare/@cf/cloudflare/clairic": {searchKey(1, "cloudflare", "acct:token", cf.URL)},
		},
	}
	res = decisionService(store).Decisions(context.Background(), []byte(
		`{"model":"@cf/cloudflare/clairic","state":"Invoice total $1080","fields":{"total":{"type":"number","decimals":2,"unit":"USD"}}}`))
	if res.Status != 200 || !strings.Contains(string(res.Body), `"value":1080`) ||
		!strings.Contains(string(res.Body), `"truncated":false`) {
		t.Fatalf("clairic %d %s", res.Status, res.Body)
	}
}

func TestDecisionModelsBodyAndFormatMismatch(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"error":"unknown route"}`)
	}))
	defer upstream.Close()
	keyID := int64(3)
	row := decisionRow(9, "custom", "mi-decider", 1)
	row.KeyID = &keyID
	ctxWin := int64(8192)
	row.ContextWindow = &ctxWin
	store := &decisionFakeStore{
		fakeStore: &fakeStore{},
		rows:      []DecisionModel{row},
		keysByModel: map[string][]Key{
			"custom/mi-decider": {searchKey(3, "custom", "k", upstream.URL)},
		},
	}
	svc := decisionService(store)
	body, err := svc.DecisionModelsBody(context.Background())
	if err != nil || !strings.Contains(string(body), `"object":"decision_model"`) ||
		!strings.Contains(string(body), `"context_window":8192`) ||
		!strings.Contains(string(body), `"available":true`) {
		t.Fatalf("models body %s err %v", body, err)
	}
	res := svc.Decisions(context.Background(), []byte(choiceBody))
	if res.Status != 502 || !strings.Contains(string(res.Body), "decision_format_mismatch") {
		t.Fatalf("format mismatch %d %s", res.Status, res.Body)
	}
}

func TestSpecialistTranslateSummarizeAndList(t *testing.T) {
	ovh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["model"] == "Olala-v1.0-summarise" {
			io.WriteString(w, `{"model":"Olala-v1.0-summarise","choices":[{"message":{"content":"resumen"}}]}`)
			return
		}
		io.WriteString(w, `{"model":"Olala-v1.0-translate","choices":[{"message":{"content":"bonjour"}}]}`)
	}))
	defer ovh.Close()
	oldOVH := OVHBaseURL
	OVHBaseURL = ovh.URL
	defer func() { OVHBaseURL = oldOVH }()

	spec := func(id int64, platform, model, task string) SpecialistModel {
		return SpecialistModel{
			MediaModel: MediaModel{DBID: id, Platform: platform, ModelID: model, DisplayName: model, Modality: task},
			Enabled:    true, Task: task,
		}
	}
	store := &decisionFakeStore{
		fakeStore: &fakeStore{},
		specialists: []SpecialistModel{
			spec(1, "ovh", "Olala-v1.0-translate", "translation"),
			spec(2, "ovh", "Olala-v1.0-summarise", "summarization"),
			spec(3, "tanod", "argos-translate", "translation"),
		},
		keysByModel: map[string][]Key{},
	}
	svc := decisionService(store)
	body, err := svc.TextModelsBody(context.Background())
	if err != nil || !strings.Contains(string(body), `"task":"translation"`) ||
		!strings.Contains(string(body), "Olala-v1.0-summarise") {
		t.Fatalf("text models %s err %v", body, err)
	}
	res := svc.Specialist(context.Background(), "translation", []byte(
		`{"model":"Olala-v1.0-translate","input":"hello","source_language":"en","target_language":"fr"}`))
	if res.Status != 200 || !strings.Contains(string(res.Body), `"output":"bonjour"`) {
		t.Fatalf("translate %d %s", res.Status, res.Body)
	}
	res = svc.Specialist(context.Background(), "summarization", []byte(
		`{"model":"Olala-v1.0-summarise","input":"texto largo"}`))
	if res.Status != 200 || !strings.Contains(string(res.Body), `"output":"resumen"`) {
		t.Fatalf("summarize %d %s", res.Status, res.Body)
	}
	if len(store.attempts) != 2 || store.attempts[0].RequestType != "translation" ||
		store.attempts[1].RequestType != "summarization" || store.attempts[0].Status != "success" {
		t.Fatalf("attempts %+v", store.attempts)
	}
	// Validation + unknown model.
	if res := svc.Specialist(context.Background(), "translation", []byte(
		`{"model":"Olala-v1.0-translate","input":"hello"}`)); res.Status != 400 {
		t.Fatalf("validation %d %s", res.Status, res.Body)
	}
	if res := svc.Specialist(context.Background(), "translation", []byte(
		`{"model":"nope","input":"hello","source_language":"en","target_language":"fr"}`)); res.Status != 404 {
		t.Fatalf("unknown %d %s", res.Status, res.Body)
	}
	// Tanod keyed-path translation via mock base_url.
	tanod := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"engine":"argos-translate (offline)","source_lang":"en","target_lang":"es","text":"hola"}`)
	}))
	defer tanod.Close()
	store.keysByModel["tanod/argos-translate"] = []Key{searchKey(5, "tanod", "no-key", tanod.URL)}
	res = svc.Specialist(context.Background(), "translation", []byte(
		`{"model":"argos-translate","input":"hello","source_language":"en","target_language":"es"}`))
	if res.Status != 200 || !strings.Contains(string(res.Body), `"output":"hola"`) {
		t.Fatalf("tanod translate %d %s", res.Status, res.Body)
	}
}
