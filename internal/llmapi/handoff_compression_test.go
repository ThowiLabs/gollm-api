package llmapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// Handoff + compression + advertised-context round (§56).
// Every upstream is a local mock: no real quota.

type hcStore struct {
	*fakeStore
	keyPlatforms map[string]bool
	profiles     map[string][]Model
}

func (s *hcStore) KeyPlatforms(context.Context) (map[string]bool, error) {
	return s.keyPlatforms, nil
}
func (s *hcStore) ProfileNames(context.Context) ([]string, error) {
	var names []string
	for name := range s.profiles {
		names = append(names, name)
	}
	return names, nil
}
func (s *hcStore) ProfileModels(_ context.Context, name string) ([]Model, bool, error) {
	models, ok := s.profiles[name]
	return models, ok, nil
}
func (s *hcStore) ProfileContextModels(context.Context) (map[string][]Model, error) {
	return s.profiles, nil
}

func hcService(store *hcStore) *Service {
	return &Service{Store: store, Decrypt: func(encrypted, iv, tag string) (string, error) {
		return encrypted, nil
	}}
}

func resetSessionStores() {
	resetStickySessions()
	resetHandoffStore()
	resetReasoningMemory()
	resetPrefixFreeze()
	resetCompressionStats()
}

// captureUpstream records every request body and answers with
// the queued bodies (last one repeats).
type captureUpstream struct {
	mu     sync.Mutex
	bodies []map[string]any
	raws   []string
	queue  []string
	status []int
}

func (c *captureUpstream) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		c.mu.Lock()
		c.bodies = append(c.bodies, body)
		c.raws = append(c.raws, string(raw))
		idx := len(c.bodies) - 1
		if idx >= len(c.queue) {
			idx = len(c.queue) - 1
		}
		status := 200
		if idx < len(c.status) && c.status[idx] != 0 {
			status = c.status[idx]
		}
		resp := c.queue[idx]
		c.mu.Unlock()
		if strings.Contains(resp, "data:") {
			w.Header().Set("Content-Type", "text/event-stream")
		} else {
			w.Header().Set("Content-Type", "application/json")
		}
		w.WriteHeader(status)
		io.WriteString(w, resp)
	}
}

func okBody(content string) string {
	return fmt.Sprintf(`{"id":"x","choices":[{"message":{"role":"assistant","content":%q}}],"usage":{"prompt_tokens":10,"completion_tokens":2}}`, content)
}

func bodyMessages(body map[string]any) []map[string]any {
	raw, _ := json.Marshal(body["messages"])
	var out []map[string]any
	_ = json.Unmarshal(raw, &out)
	return out
}

func countHandoff(body map[string]any) int {
	n := 0
	for _, m := range bodyMessages(body) {
		if m["role"] == "system" {
			if text, _ := m["content"].(string); strings.HasPrefix(text, handoffPrefix) {
				n++
			}
		}
	}
	return n
}

// --- context_length coherence (the "Context compacted" bug) ---

func TestAdvertisedContextCoherentWithServedModels(t *testing.T) {
	mk := func(id int64, platform, modelID string, window int64, tools bool) Model {
		return Model{DBID: id, Platform: platform, ModelID: modelID,
			DisplayName: modelID, ContextWindow: window, SupportsTools: tools,
			IntelligenceRank: id}
	}
	var models []Model
	id := int64(0)
	add := func(platform, modelID string, window int64, tools bool) Model {
		id++
		m := mk(id, platform, modelID, window, tools)
		models = append(models, m)
		return m
	}
	// Chain head: several 1M tool models, one 4M outlier, and a
	// long tail of small models routing only reaches on deep
	// failover. The old catalog median advertised 209715 here.
	var google []Model
	for i := 0; i < 3; i++ {
		google = append(google, add("google", fmt.Sprintf("gemini-%d", i), 1048576, true))
	}
	for i := 0; i < 3; i++ {
		add("groq", fmt.Sprintf("groq-%d", i), 131072, true)
	}
	add("naga", "glm-free", 1048576, false)
	add("naga", "flint-free", 262144, true)
	add("naga", "gemma-free", 262144, false)
	add("naga", "nemotron-free", 1048576, false)
	add("xkiro", "savant", 4194304, true)
	add("xkiro", "qwen-a", 1048576, true)
	add("xkiro", "qwen-b", 1048576, true)
	for i := 0; i < 3; i++ {
		add("tokenharbor", fmt.Sprintf("th-%d", i), 1048576, true)
	}
	numes := add("numes", "numes-1", 1048576, true)
	// TPM is a rate limit, not a context window: a tiny TPM
	// must not shrink the advertised context_length.
	tinyTPM := int64(8000)
	numes.TPMLimit = &tinyTPM
	models[len(models)-1] = numes
	for i := 0; i < 40; i++ {
		add("xkiro", fmt.Sprintf("tiny-%d", i), 32768, true)
	}
	dead := add("deadprov", "dead-huge", 4194304, true)
	sharedBig := add("google", "shared-x", 1048576, true)
	add("groq", "shared-x", 131072, true)
	_ = sharedBig

	store := &hcStore{
		fakeStore: &fakeStore{models: models},
		keyPlatforms: map[string]bool{
			"google": true, "groq": true, "naga": true,
			"xkiro": true, "tokenharbor": true, "numes": true,
		},
		profiles: map[string][]Model{
			"Default":  append(append([]Model{}, google...), dead),
			"SinClave": {dead},
		},
	}
	svc := hcService(store)
	ctx := context.Background()

	body, err := svc.ModelsBody(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Data []map[string]any `json:"data"`
	}
	if json.Unmarshal(body, &parsed) != nil {
		t.Fatalf("body %s", body)
	}
	byID := map[string]map[string]any{}
	for _, e := range parsed.Data {
		byID[e["id"].(string)] = e
		if ctxLen, ok := e["context_length"].(float64); ok {
			if maxWin, ok := e["max_context_window"].(float64); !ok || maxWin < ctxLen {
				t.Fatalf("%s max_context_window %v < context_length %v", e["id"], e["max_context_window"], ctxLen)
			}
			if e["context_window"] != ctxLen {
				t.Fatalf("%s context_window %v != context_length %v", e["id"], e["context_window"], ctxLen)
			}
		}
	}
	want := map[string]float64{
		"auto": 838860, "fusion": 838860, "claude-sonnet-4-5": 838860,
		"auto:google": 838860, "auto:groq": 104857, "auto:naga": 209715,
		"auto:numes": 838860, "auto:tokenharbor": 838860, "auto:xkiro": 838860,
		"auto:Default": 838860, "shared-x": 838860,
	}
	for entryID, window := range want {
		e := byID[entryID]
		if e == nil || e["context_length"] != window {
			t.Fatalf("%s context_length %v, want %v (entry %v)", entryID, e["context_length"], window, e)
		}
		if e["available"] != true {
			t.Fatalf("%s available %v", entryID, e["available"])
		}
	}
	if byID["auto"]["max_context_window"] != float64(3355443) {
		t.Fatalf("auto max %v, want the 4M outlier as max only", byID["auto"]["max_context_window"])
	}
	if byID["auto:naga"]["max_context_window"] != float64(838860) {
		t.Fatalf("auto:naga max %v", byID["auto:naga"]["max_context_window"])
	}
	if e := byID["auto:SinClave"]; e == nil || e["available"] != false {
		t.Fatalf("profile without servable models must not borrow a window: %v", e)
	} else if _, has := e["context_length"]; has {
		t.Fatalf("auto:SinClave advertises %v with no servable model", e["context_length"])
	}
	if _, has := byID["auto:deadprov"]; has {
		t.Fatalf("provider without key listed: %v", byID["auto:deadprov"])
	}

	// Retrieve, Anthropic, Codex, Gemini and Ollama agree.
	for entryID, window := range map[string]int64{
		"auto": 838860, "auto:naga": 209715, "auto:groq": 104857,
		"auto:Default": 838860, "shared-x": 838860,
	} {
		res := svc.ModelRetrieve(ctx, entryID)
		var obj map[string]any
		if res.Status != 200 || json.Unmarshal(res.Body, &obj) != nil ||
			obj["context_length"] != float64(window) {
			t.Fatalf("retrieve %s: %d %s", entryID, res.Status, res.Body)
		}
	}
	anthropic, err := svc.AnthropicModelsBody(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var anthropicParsed struct {
		Data []map[string]any `json:"data"`
	}
	if json.Unmarshal(anthropic, &anthropicParsed) != nil {
		t.Fatalf("anthropic %s", anthropic)
	}
	anthropicByID := map[string]map[string]any{}
	for _, e := range anthropicParsed.Data {
		anthropicByID[e["id"].(string)] = e
	}
	for entryID, window := range map[string]float64{
		"auto": 838860, "auto:naga": 209715, "auto:groq": 104857, "shared-x": 838860,
	} {
		e := anthropicByID[entryID]
		if e == nil || e["max_input_tokens"] != window || e["context_length"] != window {
			t.Fatalf("anthropic %s: %v", entryID, e)
		}
	}
	codex := svc.CodexModels(ctx)
	var codexParsed struct {
		Models []map[string]any `json:"models"`
	}
	if json.Unmarshal(codex.Body, &codexParsed) != nil {
		t.Fatalf("codex %s", codex.Body)
	}
	codexBySlug := map[string]map[string]any{}
	for _, e := range codexParsed.Models {
		codexBySlug[e["slug"].(string)] = e
	}
	for slug, window := range map[string]float64{
		"auto": 838860, "auto:naga": 209715, "auto:groq": 104857, "shared-x": 838860,
	} {
		e := codexBySlug[slug]
		if e == nil || e["context_window"] != window {
			t.Fatalf("codex %s: %v", slug, e)
		}
		if e["max_context_window"].(float64) < window {
			t.Fatalf("codex %s max %v", slug, e["max_context_window"])
		}
	}
	gemini := svc.GeminiModels(ctx)
	if !strings.Contains(string(gemini.Body), `"inputTokenLimit":209715`) {
		t.Fatalf("gemini models missing auto:naga window: %s", gemini.Body)
	}
	show := svc.OllamaShow(ctx, []byte(`{"name":"auto:naga"}`))
	if !strings.Contains(string(show.Body), `"gollm.context_length":209715`) {
		t.Fatalf("ollama show auto:naga: %s", show.Body)
	}
}

// --- handoff ---

// handoffFixture: two custom models on one mock upstream.
// AutoModels order decides who serves; the test flips it to
// force a model switch inside one session.
func handoffFixture(t *testing.T, settings map[string]string, queue []string) (*Service, *fakeStore, *captureUpstream, Model, Model) {
	t.Helper()
	resetSessionStores()
	capture := &captureUpstream{queue: queue}
	upstream := httptest.NewServer(capture.handler())
	t.Cleanup(upstream.Close)
	m1 := Model{DBID: 1, Platform: "custom", ModelID: "modelo-uno", ContextWindow: 1048576, SupportsTools: true}
	m2 := Model{DBID: 2, Platform: "custom", ModelID: "modelo-dos", ContextWindow: 1048576, SupportsTools: true}
	store := &fakeStore{
		models: []Model{m1, m2}, auto: []Model{m1, m2},
		keys:     map[int64][]Key{1: {customKey(1, upstream.URL)}, 2: {customKey(2, upstream.URL)}},
		settings: settings,
	}
	return testService(store), store, capture, m1, m2
}

func chatBody(model string, messages string) []byte {
	return []byte(fmt.Sprintf(`{"model":%q,"messages":%s}`, model, messages))
}

func TestHandoffInjectsOnceOnModelSwitch(t *testing.T) {
	svc, store, capture, m1, m2 := handoffFixture(t,
		map[string]string{"gollm_context_handoff": "on_model_switch"},
		[]string{okBody("primera"), okBody("segunda"), okBody("tercera")})
	ctx := WithSessionID(context.Background(), "sesion-handoff")

	res := svc.Chat(ctx, chatBody("auto", `[{"role":"user","content":"hola, armemos el plan"}]`))
	if res.Status != 200 {
		t.Fatalf("first %d %s", res.Status, res.Body)
	}
	if countHandoff(capture.bodies[0]) != 0 {
		t.Fatalf("handoff on first turn: %v", capture.bodies[0])
	}
	// Same model again: no handoff.
	res = svc.Chat(ctx, chatBody("auto",
		`[{"role":"user","content":"hola, armemos el plan"},{"role":"assistant","content":"primera"},{"role":"user","content":"sigue"}]`))
	if res.Status != 200 || countHandoff(capture.bodies[1]) != 0 {
		t.Fatalf("same-model handoff: %d %v", res.Status, capture.bodies[1])
	}
	// Switch the chain head (sticky expired): handoff fires
	// exactly once, after leading system messages, naming
	// both models.
	resetStickySessions()
	store.auto = []Model{m2, m1}
	res = svc.Chat(ctx, chatBody("auto",
		`[{"role":"system","content":"eres util"},{"role":"user","content":"hola, armemos el plan"},{"role":"assistant","content":"primera"},{"role":"user","content":"sigue"},{"role":"assistant","content":"segunda"},{"role":"user","content":"y ahora?"}]`))
	if res.Status != 200 {
		t.Fatalf("switch %d %s", res.Status, res.Body)
	}
	if got := capture.bodies[2]["model"]; got != "modelo-dos" {
		t.Fatalf("served by %v", got)
	}
	if countHandoff(capture.bodies[2]) != 1 {
		t.Fatalf("handoff count %d body %v", countHandoff(capture.bodies[2]), capture.bodies[2])
	}
	msgs := bodyMessages(capture.bodies[2])
	if msgs[0]["content"] != "eres util" ||
		!strings.HasPrefix(msgs[1]["content"].(string), handoffPrefix) {
		t.Fatalf("handoff position: %v", msgs)
	}
	handoffText := msgs[1]["content"].(string)
	for _, want := range []string{"custom:modelo-uno", "custom:modelo-dos", "User: hola, armemos el plan"} {
		if !strings.Contains(handoffText, want) {
			t.Fatalf("handoff missing %q: %s", want, handoffText)
		}
	}
}

func TestHandoffOffByDefaultAndExactModel(t *testing.T) {
	svc, store, capture, m1, m2 := handoffFixture(t, nil,
		[]string{okBody("a"), okBody("b")})
	ctx := WithSessionID(context.Background(), "sesion-off")
	svc.Chat(ctx, chatBody("auto", `[{"role":"user","content":"hola"}]`))
	resetStickySessions()
	store.auto = []Model{m2, m1}
	res := svc.Chat(ctx, chatBody("auto",
		`[{"role":"user","content":"hola"},{"role":"assistant","content":"a"},{"role":"user","content":"sigue"}]`))
	if res.Status != 200 || countHandoff(capture.bodies[1]) != 0 {
		t.Fatalf("handoff fired while off: %v", capture.bodies[1])
	}

	// Exact model with handoff on: never injects.
	svc2, _, capture2, _, _ := handoffFixture(t,
		map[string]string{"gollm_context_handoff": "on_model_switch"},
		[]string{okBody("a"), okBody("b")})
	ctx2 := WithSessionID(context.Background(), "sesion-exacta")
	svc2.Chat(ctx2, chatBody("auto", `[{"role":"user","content":"hola"}]`))
	res = svc2.Chat(ctx2, chatBody("modelo-dos",
		`[{"role":"user","content":"hola"},{"role":"assistant","content":"a"},{"role":"user","content":"sigue"}]`))
	if res.Status != 200 || countHandoff(capture2.bodies[1]) != 0 {
		t.Fatalf("handoff fired for exact model: %v", capture2.bodies[1])
	}
}

func TestHandoffFreshConversationClearsPriorModel(t *testing.T) {
	svc, store, capture, m1, m2 := handoffFixture(t,
		map[string]string{"gollm_context_handoff": "on_model_switch"},
		[]string{okBody("a"), okBody("b")})
	ctx := WithSessionID(context.Background(), "sesion-reusada")
	svc.Chat(ctx, chatBody("auto", `[{"role":"user","content":"primera conversacion"}]`))
	resetStickySessions()
	store.auto = []Model{m2, m1}
	// Same session id, brand-new conversation (no assistant
	// turn): no spurious handoff.
	res := svc.Chat(ctx, chatBody("auto", `[{"role":"user","content":"otra cosa distinta"}]`))
	if res.Status != 200 || countHandoff(capture.bodies[1]) != 0 {
		t.Fatalf("spurious handoff on reused session: %v", capture.bodies[1])
	}
}

func TestHandoffCallerScopeSeparatesSessions(t *testing.T) {
	now := time.Now()
	recordHandoffIncoming("unified:s", []map[string]any{
		{"role": "user", "content": "hola"}, {"role": "assistant", "content": "a"},
	}, now)
	recordHandoffModel("unified:s", "custom:modelo-uno", now)
	msgs := []map[string]any{{"role": "user", "content": "sigue"}}
	if _, injected := maybeInjectHandoff("profile:7:s", msgs, "custom:modelo-dos", now); injected {
		t.Fatal("handoff leaked across caller scopes")
	}
	if _, injected := maybeInjectHandoff("unified:s", msgs, "custom:modelo-dos", now); !injected {
		t.Fatal("handoff did not fire in its own scope")
	}
	// TTL: after 3h the session is forgotten.
	if _, injected := maybeInjectHandoff("unified:s", msgs, "custom:modelo-dos", now.Add(4*time.Hour)); injected {
		t.Fatal("handoff fired after TTL")
	}
}

// --- reasoning replay ---

func TestReasoningReplayRestoresForSameModel(t *testing.T) {
	reasoningBody := `{"id":"x","choices":[{"message":{"role":"assistant","content":"respuesta","reasoning_content":"pienso luego existo 12345"}}],"usage":{"prompt_tokens":10,"completion_tokens":2}}`
	svc, _, capture, _, _ := handoffFixture(t, nil,
		[]string{reasoningBody, okBody("segunda")})
	ctx := WithSessionID(context.Background(), "sesion-reasoning")
	res := svc.Chat(ctx, chatBody("auto", `[{"role":"user","content":"piensa"}]`))
	if res.Status != 200 {
		t.Fatalf("first %d %s", res.Status, res.Body)
	}
	// Client strips reasoning_content; same model serves again
	// and the trace is restored on the outbound copy only.
	res = svc.Chat(ctx, chatBody("auto",
		`[{"role":"user","content":"piensa"},{"role":"assistant","content":"respuesta"},{"role":"user","content":"sigue"}]`))
	if res.Status != 200 {
		t.Fatalf("second %d %s", res.Status, res.Body)
	}
	msgs := bodyMessages(capture.bodies[1])
	if msgs[1]["reasoning_content"] != "pienso luego existo 12345" {
		t.Fatalf("reasoning not restored: %v", msgs)
	}
}

func TestReasoningReplayNotForOtherModel(t *testing.T) {
	now := time.Now()
	resetReasoningMemory()
	rememberReasoning("unified:s", "custom:modelo-uno", "traza", now)
	if got := rememberedReasoning("unified:s", "custom:modelo-dos", now); got != "" {
		t.Fatalf("reasoning leaked to another model: %q", got)
	}
	if got := rememberedReasoning("unified:s", "custom:modelo-uno", now.Add(31*time.Minute)); got != "" {
		t.Fatalf("reasoning survived TTL: %q", got)
	}
	// opencode fills older assistant turns with "".
	msgs := []map[string]any{
		{"role": "user", "content": "a"},
		{"role": "assistant", "content": "vieja"},
		{"role": "user", "content": "b"},
		{"role": "assistant", "content": "nueva"},
		{"role": "user", "content": "c"},
	}
	out := restoreSessionReasoning(msgs, "traza", "opencode")
	if out[3]["reasoning_content"] != "traza" || out[1]["reasoning_content"] != "" {
		t.Fatalf("opencode fill: %v", out)
	}
	out = restoreSessionReasoning(msgs, "traza", "custom")
	if out[3]["reasoning_content"] != "traza" {
		t.Fatalf("restore latest: %v", out)
	}
	if _, has := out[1]["reasoning_content"]; has {
		t.Fatalf("older turn touched outside opencode: %v", out[1])
	}
}

func TestReasoningUnsupportedRetriesWithoutField(t *testing.T) {
	reasoningBody := `{"id":"x","choices":[{"message":{"role":"assistant","content":"respuesta","reasoning_content":"traza secreta"}}],"usage":{"prompt_tokens":10,"completion_tokens":2}}`
	resetSessionStores()
	capture := &captureUpstream{
		queue: []string{
			reasoningBody,
			`{"error":{"message":"'reasoning_content' is unsupported for this model"}}`,
			okBody("sin traza"),
		},
		status: []int{200, 400, 200},
	}
	upstream := httptest.NewServer(capture.handler())
	defer upstream.Close()
	m1 := Model{DBID: 1, Platform: "custom", ModelID: "modelo-uno", ContextWindow: 1048576, SupportsTools: true}
	store := &fakeStore{models: []Model{m1}, auto: []Model{m1},
		keys: map[int64][]Key{1: {customKey(1, upstream.URL)}}}
	svc := testService(store)
	ctx := WithSessionID(context.Background(), "sesion-retry")
	svc.Chat(ctx, chatBody("auto", `[{"role":"user","content":"piensa"}]`))
	res := svc.Chat(ctx, chatBody("auto",
		`[{"role":"user","content":"piensa"},{"role":"assistant","content":"respuesta"},{"role":"user","content":"sigue"}]`))
	if res.Status != 200 {
		t.Fatalf("retry %d %s bodies %v", res.Status, res.Body, capture.raws)
	}
	if !strings.Contains(capture.raws[1], "traza secreta") {
		t.Fatalf("first retry attempt lacked restored reasoning: %s", capture.raws[1])
	}
	if strings.Contains(capture.raws[2], "reasoning_content") {
		t.Fatalf("retry kept reasoning_content: %s", capture.raws[2])
	}
}

func TestReasoningStreamCapture(t *testing.T) {
	stream := "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"pienso \"}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"mas\",\"content\":\"hola\"}}]}\n\n" +
		"data: [DONE]\n\n"
	svc, _, capture, _, _ := handoffFixture(t, nil,
		[]string{stream, okBody("segunda")})
	ctx := WithSessionID(context.Background(), "sesion-stream")
	res := svc.Chat(ctx, []byte(`{"model":"auto","stream":true,"messages":[{"role":"user","content":"piensa"}]}`))
	if res.Status != 200 || res.Stream == nil {
		t.Fatalf("stream %d %s", res.Status, res.Body)
	}
	data, err := io.ReadAll(res.Stream)
	if err != nil || !strings.Contains(string(data), "hola") {
		t.Fatalf("stream bytes %q err %v", data, err)
	}
	res.Finish(int64(len(data)), 0, nil)
	res = svc.Chat(ctx, chatBody("auto",
		`[{"role":"user","content":"piensa"},{"role":"assistant","content":"hola"},{"role":"user","content":"sigue"}]`))
	if res.Status != 200 {
		t.Fatalf("second %d %s", res.Status, res.Body)
	}
	msgs := bodyMessages(capture.bodies[len(capture.bodies)-1])
	if msgs[1]["reasoning_content"] != "pienso mas" {
		t.Fatalf("stream reasoning not restored: %v", msgs)
	}
}

// --- compression ---

func compCfg(mode string) compressionConfig {
	return compressionConfig{Mode: mode, Engines: defaultCompressionEngines(), PrefixFreeze: false}
}

func compTextOf(messages []map[string]any) string { return compAllText(messages) }

func TestCompressionOffDoesNotTouchBody(t *testing.T) {
	resetSessionStores()
	svc, _, capture, _, _ := handoffFixture(t, nil, []string{okBody("ok")})
	raw := []byte(`{"model":"auto","messages":[{"role":"user","content":"hola    mundo\n\n\n\nrepetido"}]}`)
	res := svc.Chat(context.Background(), raw)
	if res.Status != 200 {
		t.Fatalf("status %d %s", res.Status, res.Body)
	}
	if res.Compression != "off; saved~=0" {
		t.Fatalf("header %q", res.Compression)
	}
	if !strings.Contains(capture.raws[0], "hola    mundo") {
		t.Fatalf("off mode rewrote the body: %s", capture.raws[0])
	}
	// Client directive cannot turn compression on.
	ctx := WithCompressDirective(context.Background(), "aggressive")
	res = svc.Chat(ctx, raw)
	if res.Compression != "off; saved~=0" {
		t.Fatalf("directive turned compression on: %q", res.Compression)
	}
}

func TestCompressionLosslessSavesAndPreserves(t *testing.T) {
	resetSessionStores()
	block := "linea uno del bloque con https://example.com/doc?x=12345\n" +
		"linea dos con el numero 987654 y la ruta /srv/app/main.go\n" +
		"linea tres suficientemente larga para pasar el minimo"
	rows := make([]map[string]any, 0, 10)
	for i := 0; i < 10; i++ {
		rows = append(rows, map[string]any{
			"id": i, "nombre": fmt.Sprintf("fila-%d", i), "valor": 1000 + i,
		})
	}
	rowsJSON, _ := json.Marshal(rows)
	messages := []map[string]any{
		{"role": "system", "content": "eres util"},
		{"role": "system", "content": "eres util"},
		{"role": "user", "content": block + "\n\npregunta corta"},
		{"role": "assistant", "content": "entendido"},
		{"role": "user", "content": block + "\n\notra vez lo mismo"},
		{"role": "tool", "tool_call_id": "call-1", "content": string(rowsJSON)},
	}
	result := compressMessages(messages, compCfg("lossless"), "default", "", time.Now)
	if result.Mode != "lossless" || result.SavedTokens <= 0 ||
		result.CompressedChars >= result.OriginalChars {
		t.Fatalf("lossless result %+v", result)
	}
	text := compTextOf(result.Messages)
	for _, want := range []string{
		"https://example.com/doc?x=12345", "987654", "/srv/app/main.go",
		"repeated from earlier", "json-table:v1",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("lossless lost %q:\n%s", want, text)
		}
	}
	if strings.Count(text, "eres util") != 1 {
		t.Fatalf("duplicate system not removed:\n%s", text)
	}
	// JSON table round-trips back to the original rows.
	var toolContent string
	for _, m := range result.Messages {
		if m["role"] == "tool" {
			toolContent, _ = m["content"].(string)
		}
	}
	decoded := decodeJSONTables(toolContent)
	var back []map[string]any
	if json.Unmarshal([]byte(decoded), &back) != nil || len(back) != 10 ||
		back[3]["nombre"] != "fila-3" || back[3]["valor"] != float64(1003) {
		t.Fatalf("json table roundtrip: %s", decoded)
	}
}

func toolCallMsg(id, name, args string) map[string]any {
	return map[string]any{"role": "assistant", "content": "", "tool_calls": []any{
		map[string]any{"id": id, "type": "function", "function": map[string]any{
			"name": name, "arguments": args}},
	}}
}

func TestCompressionStandardReadLifecycleAndToolFilter(t *testing.T) {
	resetSessionStores()
	oldRead := strings.Repeat("contenido viejo del archivo linea tras linea\n", 30)
	var noisy strings.Builder
	for i := 0; i < 200; i++ {
		fmt.Fprintf(&noisy, "ok paquete-%d sin novedad\n", i)
	}
	noisy.WriteString("ERROR: fallo critico 424242 en /srv/app/main.go\n")
	messages := []map[string]any{
		{"role": "user", "content": "revisa el archivo"},
		toolCallMsg("c1", "read_file", `{"path":"/srv/app/main.go"}`),
		{"role": "tool", "tool_call_id": "c1", "content": oldRead},
		toolCallMsg("c2", "write_file", `{"path":"/srv/app/main.go","content":"nuevo"}`),
		{"role": "tool", "tool_call_id": "c2", "content": "escrito"},
		toolCallMsg("c3", "bash", `{"command":"go test ./..."}`),
		{"role": "tool", "tool_call_id": "c3", "content": noisy.String()},
		{"role": "user", "content": "que paso?"},
	}
	result := compressMessages(messages, compCfg("standard"), "default", "", time.Now)
	if result.SavedTokens <= 0 {
		t.Fatalf("standard saved nothing: %+v", result)
	}
	text := compTextOf(result.Messages)
	if !strings.Contains(text, "read superseded") {
		t.Fatalf("stale read not superseded:\n%s", text)
	}
	if strings.Contains(text, "contenido viejo") {
		t.Fatalf("stale read content kept:\n%s", text)
	}
	if !strings.Contains(text, "ERROR: fallo critico 424242 en /srv/app/main.go") {
		t.Fatalf("error line lost by toolfilter:\n%s", text)
	}
	// Lossless must not do the lossy engines' work.
	lossless := compressMessages(messages, compCfg("lossless"), "default", "", time.Now)
	if strings.Contains(compTextOf(lossless.Messages), "read superseded") {
		t.Fatal("lossless superseded a read")
	}
}

func TestCompressionAggressiveAndAutoTrigger(t *testing.T) {
	resetSessionStores()
	words := []string{"alfa", "bravo", "charlie", "delta", "eco", "foxtrot",
		"golf", "hotel", "india", "juliet", "kilo", "lima"}
	var messages []map[string]any
	for i := 0; i < 12; i++ {
		messages = append(messages,
			map[string]any{"role": "user", "content": "turno " + words[i] +
				" sobre cocina y viajes. " +
				strings.Repeat("Detalle extenso sin relacion con el despliegue. ", 12)},
			map[string]any{"role": "assistant", "content": "respuesta " + words[i] +
				" tambien extensa. " +
				strings.Repeat("Relleno adicional sin relacion con el error. ", 12)},
		)
	}
	messages = append(messages, map[string]any{"role": "user",
		"content": "despliegue: revisa el error 31337 en https://example.com/deploy"})
	cfg := compCfg("aggressive")
	cfg.TargetTokens = 120
	result := compressMessages(messages, cfg, "default", "", time.Now)
	if result.Mode != "aggressive" || result.SavedTokens <= 0 {
		t.Fatalf("aggressive %+v", result)
	}
	text := compTextOf(result.Messages)
	if !strings.Contains(text, "31337") || !strings.Contains(text, "https://example.com/deploy") {
		t.Fatalf("aggressive lost the live turn:\n%s", text)
	}
	if result.CompressedChars >= result.OriginalChars/2 {
		t.Fatalf("aggressive barely shrank: %d -> %d", result.OriginalChars, result.CompressedChars)
	}

	// autoTrigger: standard config, big request -> aggressive.
	triggerCfg := compCfg("standard")
	triggerCfg.AutoTriggerTokens = 10
	triggered := compressMessages(messages, triggerCfg, "default", "", time.Now)
	if triggered.Mode != "aggressive" {
		t.Fatalf("autoTrigger mode %q", triggered.Mode)
	}
	// A client directive lowering the mode also disables the
	// trigger raise.
	lowered := compressMessages(messages, triggerCfg, "lossless", "", time.Now)
	if lowered.Mode != "lossless" {
		t.Fatalf("directive mode %q", lowered.Mode)
	}
}

func TestCompressionDirectiveAndConfigShapes(t *testing.T) {
	if resolveCompressionMode(compCfg("off"), "on") != "off" {
		t.Fatal("directive turned compression on")
	}
	if resolveCompressionMode(compCfg("aggressive"), "lossless") != "lossless" {
		t.Fatal("directive did not lower the mode")
	}
	if resolveCompressionMode(compCfg("lossless"), "aggressive") != "lossless" {
		t.Fatal("directive raised the mode")
	}
	if resolveCompressionMode(compCfg("standard"), "off") != "off" {
		t.Fatal("directive off ignored")
	}
	// Original JSON config shape and bare mode word both parse.
	store := &fakeStore{settings: map[string]string{
		"compression": `{"mode":"standard","autoTriggerEstTokens":100000,"targetTokens":80000,"engines":{"toolfilter":{"enabled":false,"maxLinesPerResult":40}}}`,
	}}
	cfg := testService(store).compressionConfigOf(context.Background())
	if cfg.Mode != "standard" || cfg.AutoTriggerTokens != 100000 || cfg.TargetTokens != 80000 {
		t.Fatalf("json config %+v", cfg)
	}
	if engineEnabled(cfg.Engines["toolfilter"]) {
		t.Fatal("engine patch ignored")
	}
	store.settings["compression"] = "lossless"
	if got := testService(store).compressionConfigOf(context.Background()).Mode; got != "lossless" {
		t.Fatalf("bare mode %q", got)
	}
	store.settings["compression"] = "{roto"
	if got := testService(store).compressionConfigOf(context.Background()).Mode; got != "off" {
		t.Fatalf("invalid config mode %q, want safe off", got)
	}
}

func TestFidelityGateRejectsLoss(t *testing.T) {
	before := []map[string]any{
		{"role": "user", "content": "el error 424242 esta en https://example.com/x y en /srv/app/main.go con mucho relleno para poder encoger el mensaje entero sin problema"},
		toolCallMsg("c1", "bash", `{"command":"go test"}`),
	}
	after := []map[string]any{
		{"role": "user", "content": "resumen corto"},
	}
	gate := checkFidelity(before, after)
	if gate.accepted {
		t.Fatalf("gate accepted a lossy rewrite: %+v", gate)
	}
	// Inflation is rejected too.
	bigger := []map[string]any{
		{"role": "user", "content": strings.Repeat("mas texto ", 100)},
	}
	if checkFidelity(before, bigger).accepted {
		t.Fatal("gate accepted inflation")
	}
}

func TestCompressionHeaderOnSurfaces(t *testing.T) {
	resetSessionStores()
	block := "bloque repetido con suficiente texto para dedup\n" +
		"segunda linea del bloque repetido aqui\n" +
		"tercera linea del bloque repetido aqui"
	settings := map[string]string{"compression": "lossless"}
	svc, _, capture, _, _ := handoffFixture(t, settings, []string{okBody("ok"), okBody("ok"), okBody("ok")})
	raw := []byte(fmt.Sprintf(
		`{"model":"auto","messages":[{"role":"user","content":%q},{"role":"assistant","content":"va"},{"role":"user","content":%q}]}`,
		block, block))
	res := svc.Chat(context.Background(), raw)
	if res.Status != 200 || !strings.HasPrefix(res.Compression, "lossless; saved~=") ||
		res.Compression == "lossless; saved~=0" {
		t.Fatalf("chat compression header %q status %d", res.Compression, res.Status)
	}
	if !strings.Contains(capture.raws[0], "repeated from earlier") {
		t.Fatalf("upstream did not see compressed body: %s", capture.raws[0])
	}
	// Messages surface.
	msgRaw := []byte(fmt.Sprintf(
		`{"model":"auto","max_tokens":64,"messages":[{"role":"user","content":%q},{"role":"assistant","content":"va"},{"role":"user","content":%q}]}`,
		block, block))
	res = svc.Messages(context.Background(), msgRaw)
	if res.Status != 200 || !strings.HasPrefix(res.Compression, "lossless;") {
		t.Fatalf("messages compression %q status %d body %s", res.Compression, res.Status, res.Body)
	}
	// Responses surface.
	respRaw := []byte(fmt.Sprintf(
		`{"model":"auto","input":[{"role":"user","content":%q},{"role":"assistant","content":"va"},{"role":"user","content":%q}]}`,
		block, block))
	res = svc.Responses(context.Background(), respRaw)
	if res.Status != 200 || !strings.HasPrefix(res.Compression, "lossless;") {
		t.Fatalf("responses compression %q status %d body %s", res.Compression, res.Status, res.Body)
	}
	// count_tokens reports the mode and counts the compressed
	// conversation (less than the raw estimate).
	count := svc.CountTokensCtx(context.Background(), msgRaw)
	if count.Status != 200 || !strings.HasPrefix(count.Compression, "lossless;") {
		t.Fatalf("count_tokens %q status %d", count.Compression, count.Status)
	}
	var counted struct {
		InputTokens int64 `json:"input_tokens"`
	}
	if json.Unmarshal(count.Body, &counted) != nil || counted.InputTokens <= 0 {
		t.Fatalf("count body %s", count.Body)
	}
}

// Anthropic usage: input_tokens excludes cache reads, or a
// harness summing input+cache_read double-counts the cached
// prefix and compacts early.
func TestAnthropicUsageExcludesCacheRead(t *testing.T) {
	resetSessionStores()
	upstreamBody := `{"id":"x","choices":[{"message":{"role":"assistant","content":"hola"}}],"usage":{"prompt_tokens":1000,"completion_tokens":5,"prompt_tokens_details":{"cached_tokens":800}}}`
	svc, _, _, _, _ := handoffFixture(t, nil, []string{upstreamBody})
	res := svc.Messages(context.Background(),
		[]byte(`{"model":"auto","max_tokens":64,"messages":[{"role":"user","content":"hola"}]}`))
	if res.Status != 200 {
		t.Fatalf("messages %d %s", res.Status, res.Body)
	}
	var parsed struct {
		Usage struct {
			InputTokens     int64 `json:"input_tokens"`
			CacheReadTokens int64 `json:"cache_read_input_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(res.Body, &parsed) != nil {
		t.Fatalf("body %s", res.Body)
	}
	if parsed.Usage.CacheReadTokens != 800 || parsed.Usage.InputTokens != 200 {
		t.Fatalf("usage input=%d cache_read=%d, want 200/800 (sum = prompt 1000)",
			parsed.Usage.InputTokens, parsed.Usage.CacheReadTokens)
	}
}
