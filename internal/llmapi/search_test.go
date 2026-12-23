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

// Ronda C: búsqueda web con mocks (sin gastar cuota real). Las
// keys de test llevan base_url al mock, como haría un relay.

type searchFakeStore struct {
	*fakeStore
	engines   []SearchEngine
	keysByEng map[string][]Key // platform/model_id
	logged    []SearchAttempt
	cools     []string // platform/model/key/source
}

func (f *searchFakeStore) SearchEngines(context.Context) ([]SearchEngine, error) {
	return f.engines, nil
}
func (f *searchFakeStore) KeysFor(_ context.Context, m Model) ([]Key, error) {
	return f.keysByEng[m.Platform+"/"+m.ModelID], nil
}
func (f *searchFakeStore) SearchPlatformKeyCounts(_ context.Context) map[string]int64 { return nil }
func (f *searchFakeStore) RecordSearch(_ context.Context, a SearchAttempt) {
	f.logged = append(f.logged, a)
}
func (f *searchFakeStore) CooldownSource(_ context.Context, platform, modelID string, keyID int64, _ int64, source string) {
	f.cools = append(f.cools, fmt.Sprintf("%s/%s/%d/%s", platform, modelID, keyID, source))
}

func searchService(store *searchFakeStore) *Service {
	return &Service{Store: store, Decrypt: func(encrypted, iv, tag string) (string, error) {
		return encrypted, nil
	}}
}

func searchKey(id int64, platform, plain, base string) Key {
	k := Key{ID: id, Platform: platform, EncryptedKey: plain, Status: "unknown"}
	if base != "" {
		k.BaseURL = &base
	}
	return k
}

func engine(id int64, platform, modelID string, priority int64) SearchEngine {
	return SearchEngine{
		MediaModel: MediaModel{DBID: id, Platform: platform, ModelID: modelID,
			DisplayName: modelID, Modality: "search", Priority: priority},
		Enabled: true, EffectivePriority: priority, KeyCount: 1, HealthyKeyCount: 1,
	}
}

func TestSearchTavilyShapeAndAnswer(t *testing.T) {
	var gotPath, gotAuth string
	var gotBody map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth = r.URL.Path, r.Header.Get("Authorization")
		json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"answer":"París","results":[
			{"title":"Capital &amp; más","url":"https://example.com/a","content":"París es…","score":0.9},
			{"title":"Sin URL","url":"","content":"x"}]}`)
	}))
	defer upstream.Close()
	store := &searchFakeStore{
		fakeStore: &fakeStore{},
		engines:   []SearchEngine{engine(1, "tavily", "tavily-search", 1)},
		keysByEng: map[string][]Key{
			"tavily/tavily-search": {searchKey(7, "tavily", "tvly-test", upstream.URL)},
		},
	}
	res := searchService(store).Search(context.Background(),
		[]byte(`{"query":"capital de Francia","max_results":2,"include_answer":true}`))
	if res.Status != 200 {
		t.Fatalf("status %d body %s", res.Status, res.Body)
	}
	var body map[string]any
	json.Unmarshal(res.Body, &body)
	if body["provider"] != "tavily" || body["engine"] != "tavily-search" ||
		body["answer"] != "París" || body["query"] != "capital de Francia" {
		t.Fatalf("body %s", res.Body)
	}
	results := body["results"].([]any)
	if len(results) != 1 {
		t.Fatalf("results %v", results)
	}
	hit := results[0].(map[string]any)
	if hit["title"] != "Capital & más" || hit["score"] != 0.9 {
		t.Fatalf("hit %v", hit)
	}
	if gotPath != "/search" || gotAuth != "Bearer tvly-test" ||
		gotBody["max_results"] != float64(2) || gotBody["include_answer"] != true {
		t.Fatalf("upstream path=%s auth=%s body=%v", gotPath, gotAuth, gotBody)
	}
	if len(store.logged) != 1 || store.logged[0].Status != "ok" ||
		store.logged[0].ResultCount != 1 || *store.logged[0].KeyID != 7 {
		t.Fatalf("logged %+v", store.logged)
	}
}

func TestSearchFailoverKeysAndEngines(t *testing.T) {
	var badCalls, goodCalls int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("x-api-key") {
		case "bad":
			badCalls++
			w.WriteHeader(401)
			io.WriteString(w, `{"error":"invalid"}`)
		default:
			goodCalls++
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"results":[{"title":"T","url":"https://e.example","text":"contenido"}]}`)
		}
	}))
	defer upstream.Close()
	store := &searchFakeStore{
		fakeStore: &fakeStore{},
		engines:   []SearchEngine{engine(1, "exa", "exa-search", 1)},
		keysByEng: map[string][]Key{
			"exa/exa-search": {
				searchKey(1, "exa", "bad", upstream.URL),
				searchKey(2, "exa", "good", upstream.URL),
			},
		},
	}
	res := searchService(store).Search(context.Background(), []byte(`{"query":"q"}`))
	if res.Status != 200 || badCalls != 1 || goodCalls != 1 {
		t.Fatalf("status %d bad=%d good=%d body %s", res.Status, badCalls, goodCalls, res.Body)
	}
	if len(store.logged) != 2 || store.logged[0].Status != "error" || store.logged[1].Status != "ok" {
		t.Fatalf("logged %+v", store.logged)
	}
	if len(store.cools) != 1 || store.cools[0] != "exa/exa-search/1/heuristic" {
		t.Fatalf("cools %v", store.cools)
	}
	// Rank score when the engine does not score.
	if !strings.Contains(string(res.Body), `"score":1`) {
		t.Fatalf("rank score missing: %s", res.Body)
	}
}

func TestSearchCustomRelayFirstAndCreditCooldown(t *testing.T) {
	var order []string
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		order = append(order, "relay")
		w.WriteHeader(429)
		io.WriteString(w, "rate limited")
	}))
	defer relay.Close()
	tavily := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		order = append(order, "tavily")
		w.WriteHeader(402)
		io.WriteString(w, "no credits")
	}))
	defer tavily.Close()
	keyID := int64(3)
	custom := engine(9, "custom", "mi-relay", 99)
	custom.KeyID = &keyID
	store := &searchFakeStore{
		fakeStore: &fakeStore{},
		engines: []SearchEngine{
			engine(1, "tavily", "tavily-search", 1), custom,
		},
		keysByEng: map[string][]Key{
			"custom/mi-relay":      {searchKey(3, "custom", "relay-key", relay.URL+"/v1")},
			"tavily/tavily-search": {searchKey(4, "tavily", "tv", tavily.URL)},
		},
	}
	res := searchService(store).Search(context.Background(), []byte(`{"query":"q"}`))
	if res.Status != 502 {
		t.Fatalf("status %d body %s", res.Status, res.Body)
	}
	if strings.Join(order, ",") != "relay,tavily" {
		t.Fatalf("order %v (custom must go first)", order)
	}
	joined := strings.Join(store.cools, " ")
	if !strings.Contains(joined, "custom/mi-relay/3/heuristic") ||
		!strings.Contains(joined, "tavily/tavily-search/4/credit") {
		t.Fatalf("cools %v", store.cools)
	}
	if !strings.Contains(string(res.Body), "search error: All search engines failed") {
		t.Fatalf("body %s", res.Body)
	}
}

func TestSearchNoKey503AndValidation(t *testing.T) {
	store := &searchFakeStore{
		fakeStore: &fakeStore{},
		engines:   []SearchEngine{engine(1, "tavily", "tavily-search", 1)},
		keysByEng: map[string][]Key{},
	}
	store.engines[0].KeyCount, store.engines[0].HealthyKeyCount = 0, 0
	svc := searchService(store)
	res := svc.Search(context.Background(), []byte(`{"query":"q"}`))
	if res.Status != 503 || !strings.Contains(string(res.Body), "no_search_keys") ||
		!strings.Contains(string(res.Body), "add a Tavily key") {
		t.Fatalf("no key status %d body %s", res.Status, res.Body)
	}
	// Catálogo vacío: mensaje del original.
	store.engines = nil
	res = svc.Search(context.Background(), []byte(`{"query":"q"}`))
	if res.Status != 503 || !strings.Contains(string(res.Body), "No search engines are enabled") {
		t.Fatalf("empty catalog status %d body %s", res.Status, res.Body)
	}
	// Validación zod del original.
	for _, raw := range []string{`{}`, `{"query":""}`, `{"query":"q","max_results":0}`,
		`{"query":"q","topic":"deportes"}`, `{"query":"q","engine":""}`} {
		if res := svc.Search(context.Background(), []byte(raw)); res.Status != 400 {
			t.Fatalf("validation %s status %d", raw, res.Status)
		}
	}
	// Pin desconocido / apagado: 400 con el mensaje del original.
	store.engines = []SearchEngine{engine(1, "tavily", "tavily-search", 1)}
	res = svc.Search(context.Background(), []byte(`{"query":"q","engine":"nope"}`))
	if res.Status != 400 || !strings.Contains(string(res.Body), "Unknown search engine 'nope'") {
		t.Fatalf("unknown pin %d %s", res.Status, res.Body)
	}
	store.engines[0].Enabled = false
	res = svc.Search(context.Background(), []byte(`{"query":"q","engine":"tavily-search"}`))
	if res.Status != 400 || !strings.Contains(string(res.Body), "turned off") {
		t.Fatalf("disabled pin %d %s", res.Status, res.Body)
	}
}

func TestSearchAdaptersShapes(t *testing.T) {
	cases := []struct {
		platform, engineID, response, wantPath string
	}{
		{"firecrawl", "firecrawl-search",
			`{"data":{"web":[{"title":"T","url":"https://e.example","description":"d"}]}}`, "/search"},
		{"linkup", "linkup-search",
			`{"results":[{"name":"T","url":"https://e.example","content":"c","type":"text"}]}`, "/search"},
		{"outcrawl", "outcrawl-search",
			`{"hits":[{"title":"T","url":"https://e.example","snippet":"s"}]}`, "/search"},
		{"serpsearch", "serpsearch-search",
			`{"organic_results":[{"title":"T","url":"https://e.example","description":"d"}]}`, "/search"},
		{"brave", "brave-search",
			`{"web":{"results":[{"title":"T","url":"https://e.example","description":"d"}]},"mixed":{}}`, "/web/search"},
		{"tinyfish", "tinyfish-search",
			`{"results":[{"title":"T","url":"https://e.example","snippet":"s"}]}`, "/"},
		{"keenable", "keenable-search",
			`{"results":[{"title":"T","url":"https://e.example","snippet":"s"}]}`, "/search"},
		{"parallel", "parallel-search",
			`{"results":[{"title":"T","url":"https://e.example","excerpts":["e1","e2"]}]}`, "/search"},
	}
	for _, tc := range cases {
		t.Run(tc.platform, func(t *testing.T) {
			var gotPath string
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotPath = r.URL.Path
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, tc.response)
			}))
			defer upstream.Close()
			store := &searchFakeStore{
				fakeStore: &fakeStore{},
				engines:   []SearchEngine{engine(1, tc.platform, tc.engineID, 1)},
				keysByEng: map[string][]Key{
					tc.platform + "/" + tc.engineID: {
						searchKey(1, tc.platform, "key-test", upstream.URL),
					},
				},
			}
			res := searchService(store).Search(context.Background(),
				[]byte(`{"query":"q","engine":"`+tc.engineID+`"}`))
			if res.Status != 200 || !strings.Contains(string(res.Body), "https://e.example") {
				t.Fatalf("status %d body %s", res.Status, res.Body)
			}
			if gotPath != tc.wantPath {
				t.Fatalf("path %s want %s", gotPath, tc.wantPath)
			}
		})
	}
}

func TestSearchKeylessParallelAndKeenable(t *testing.T) {
	// Parallel anónimo: MCP tools/call con sentinel no-key.
	var mcpBody map[string]any
	mcp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&mcpBody)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"{\"results\":[{\"title\":\"T\",\"url\":\"https://e.example\",\"excerpts\":[\"x\"]}]}"}]}}`)
	}))
	defer mcp.Close()
	store := &searchFakeStore{
		fakeStore: &fakeStore{},
		engines:   []SearchEngine{engine(1, "parallel", "parallel-search", 1)},
		keysByEng: map[string][]Key{
			"parallel/parallel-search": {searchKey(1, "parallel", "no-key", mcp.URL)},
		},
	}
	res := searchService(store).Search(context.Background(), []byte(`{"query":"q"}`))
	if res.Status != 200 {
		t.Fatalf("parallel keyless status %d body %s", res.Status, res.Body)
	}
	if mcpBody["method"] != "tools/call" {
		t.Fatalf("mcp body %v", mcpBody)
	}
	// Keenable anónimo: /search/public con X-Keenable-Title, sin key.
	var gotPath, gotTitle, gotKey string
	keen := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotTitle = r.Header.Get("X-Keenable-Title")
		gotKey = r.Header.Get("X-API-Key")
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"results":[{"title":"T","url":"https://e.example","snippet":"s"}]}`)
	}))
	defer keen.Close()
	store.engines = []SearchEngine{engine(1, "keenable", "keenable-search", 1)}
	store.keysByEng = map[string][]Key{
		"keenable/keenable-search": {searchKey(1, "keenable", "no-key", keen.URL)},
	}
	res = searchService(store).Search(context.Background(), []byte(`{"query":"q"}`))
	if res.Status != 200 || gotPath != "/search/public" || gotTitle == "" || gotKey != "" {
		t.Fatalf("keenable status %d path=%s title=%s key=%q", res.Status, gotPath, gotTitle, gotKey)
	}
}

func TestSearchBravePlanMismatchAndBadKey(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Subscription-Token") == "bad" {
			w.WriteHeader(422)
			io.WriteString(w, `{"error":{"code":"SUBSCRIPTION_TOKEN_INVALID"}}`)
			return
		}
		w.Header().Set("X-Ratelimit-Limit", "100, 1000")
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"type":"search","query":{"original":"q"}}`)
	}))
	defer upstream.Close()
	store := &searchFakeStore{
		fakeStore: &fakeStore{},
		engines:   []SearchEngine{engine(1, "brave", "brave-search", 1)},
		keysByEng: map[string][]Key{
			"brave/brave-search": {
				searchKey(1, "brave", "bad", upstream.URL),
				searchKey(2, "brave", "autosuggest", upstream.URL),
			},
		},
	}
	res := searchService(store).Search(context.Background(), []byte(`{"query":"q"}`))
	if res.Status != 502 || !strings.Contains(string(res.Body), "Autosuggest or Spellcheck") {
		t.Fatalf("status %d body %s", res.Status, res.Body)
	}
	if len(store.cools) != 2 {
		t.Fatalf("cools %v (both keys benched 1h as bad keys)", store.cools)
	}
}

func TestSearchEnginesBodyAndProbe(t *testing.T) {
	store := &searchFakeStore{
		fakeStore: &fakeStore{},
		engines: []SearchEngine{
			engine(1, "tavily", "tavily-search", 1),
			engine(2, "exa", "exa-search", 2),
		},
		keysByEng: map[string][]Key{},
	}
	store.engines[1].HealthyKeyCount = 0
	body, err := searchService(store).SearchEnginesBody(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Object string `json:"object"`
		Data   []struct {
			ID        string `json:"id"`
			Object    string `json:"object"`
			Provider  string `json:"provider"`
			Available bool   `json:"available"`
		} `json:"data"`
	}
	json.Unmarshal(body, &parsed)
	if parsed.Object != "list" || len(parsed.Data) != 2 ||
		parsed.Data[0].Object != "search_engine" || !parsed.Data[0].Available ||
		parsed.Data[1].Available {
		t.Fatalf("engines body %s", body)
	}
	// Probe: 4xx no-auth prueba autenticación; 401 invalida;
	// SerpSearch nunca se prueba.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.Header.Get("Authorization"), "bad") {
			w.WriteHeader(401)
			return
		}
		w.WriteHeader(400)
	}))
	defer upstream.Close()
	svc := searchService(store)
	good := svc.ProbeKey(context.Background(), searchKey(1, "tavily", "good", upstream.URL))
	if good.Status != "healthy" {
		t.Fatalf("probe good %+v", good)
	}
	bad := svc.ProbeKey(context.Background(), searchKey(2, "tavily", "bad", upstream.URL))
	if bad.Status != "invalid" {
		t.Fatalf("probe bad %+v", bad)
	}
	serp := svc.ProbeKey(context.Background(), searchKey(3, "serpsearch", "x", upstream.URL))
	if serp.Status != "error" || !strings.Contains(serp.Error, "no se prueba") {
		t.Fatalf("probe serp %+v", serp)
	}
}
