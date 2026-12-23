package llmapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Web search (ronda C): POST /v1/search and GET /v1/search/engines,
// ported in semantics from the original's services/search.ts +
// routes/proxy.ts (pinned c40b958), not its code.
//
// Engines are media_models rows with modality='search' (model_id is
// the engine id, e.g. 'tavily-search'), maintained by the catalog's
// searchEngines registry (internal/portability) or registered by
// hand in the panel's Búsqueda resource. Keys live in the normal
// api_keys pool under the search platforms below (plus custom
// relays speaking Tavily's wire shape at POST {base_url}/search,
// bound to their key_id). Parallel and Keenable are keyless: the
// stored 'no-key' sentinel runs their anonymous endpoints, a real
// key switches to the keyed API.
//
// Routing: custom relays first, then catalog engines in effective
// priority order (the dashboard reorder in
// settings.search_engine_priority wins over media_models.priority),
// then every healthy/unknown enabled key of the engine's platform
// not in cooldown and inside its monthly caps. A failed key cools
// down per engine (401/403 1h, 402/432/433 12h as 'credit', 429
// Retry-After or 60s; custom only on 429) and the chain moves on;
// a 400 moves to the next engine. The first engine with hits wins.
// Every attempt logs to search_requests (original format) and to
// requests with request_type='search' and estimated input tokens,
// so monthly caps and Uso see the spend, exactly like the original.

const (
	searchFetchTimeout   = 30 * time.Second
	searchMaxResults     = 20
	searchDefaultResults = 5
	searchContentChars   = 1500
	searchRateCooldown   = 60 * time.Second
	searchBadKeyCooldown = time.Hour
	searchNoCreditCool   = 12 * time.Hour
)

// SearchPlatformInfo es una plataforma de búsqueda del original
// (SEARCH_PLATFORMS + SEARCH_PROVIDERS del cliente, pin c40b958):
// id, nombre, keyless, engine id del catálogo, cupo free y URL
// oficial para crear cuenta / obtener la clave.
type SearchPlatformInfo struct {
	Platform   string
	Name       string
	Keyless    bool
	EngineID   string
	QuotaLabel string
	SignupURL  string
}

// SearchPlatforms are the search-only platforms, in the original's
// SEARCH_PLATFORMS order (tambien es el orden de failover por
// defecto). QuotaLabel resume el cupo free que anuncia el
// original; SignupURL es su página oficial de claves.
var SearchPlatforms = []SearchPlatformInfo{
	{"tavily", "Tavily", false, "tavily-search", "1.000 búsquedas/mes", "https://app.tavily.com/home"},
	{"exa", "Exa", false, "exa-search", "10 USD de créditos/mes", "https://dashboard.exa.ai/api-keys"},
	{"firecrawl", "Firecrawl", false, "firecrawl-search", "1.000 créditos/mes", "https://www.firecrawl.dev/app/api-keys"},
	{"linkup", "Linkup", false, "linkup-search", "5 EUR de créditos/mes", "https://app.linkup.so/api-keys"},
	{"parallel", "Parallel", true, "parallel-search", "sin clave (MCP anónimo); con clave, créditos de registro", "https://platform.parallel.ai"},
	{"serpsearch", "SerpSearch", false, "serpsearch-search", "1.000 búsquedas/mes", "https://serpsearch.com/dashboard/api-keys"},
	{"keenable", "Keenable", true, "keenable-search", "sin clave (1.000/hora por IP); con clave, sin ese tope", "https://keenable.ai"},
	{"brave", "Brave Search", false, "brave-search", "créditos mensuales free (plan Search)", "https://api-dashboard.search.brave.com/app/keys"},
	{"outcrawl", "Outcrawl", false, "outcrawl-search", "1.000 créditos/mes", "https://outcrawl.ai/console/keys"},
	{"tinyfish", "TinyFish", false, "tinyfish-search", "gratis, 500 búsquedas/hora", "https://agent.tinyfish.ai/api-keys"},
}

// SearchPlatform devuelve la ficha de una plataforma de búsqueda.
func SearchPlatform(platform string) (SearchPlatformInfo, bool) {
	for _, p := range SearchPlatforms {
		if p.Platform == platform {
			return p, true
		}
	}
	return SearchPlatformInfo{}, false
}

// IsSearchPlatform reports whether platform serves web search only.
func IsSearchPlatform(platform string) bool {
	for _, p := range SearchPlatforms {
		if p.Platform == platform {
			return true
		}
	}
	return false
}

// SearchPlatformName is the display name, or the platform itself.
func SearchPlatformName(platform string) string {
	for _, p := range SearchPlatforms {
		if p.Platform == platform {
			return p.Name
		}
	}
	return platform
}

func searchKeyless(platform string) bool {
	for _, p := range SearchPlatforms {
		if p.Platform == platform {
			return p.Keyless
		}
	}
	return false
}

// Search base URLs, from the original's provider files. They are
// vars so tests (and only tests) can point adapters at a mock; a
// key's own base_url also overrides its platform base (that is how
// the live verification runs a mock without touching code paths
// real keys use — the panel only asks base_url for custom, but a
// stored base_url on any key is honoured here like ProbeKey does).
var (
	TavilyBaseURL     = "https://api.tavily.com"
	ExaBaseURL        = "https://api.exa.ai"
	FirecrawlBaseURL  = "https://api.firecrawl.dev/v2"
	LinkupBaseURL     = "https://api.linkup.so/v1"
	ParallelBaseURL   = "https://api.parallel.ai/v1"
	ParallelMCPURL    = "https://search.parallel.ai/mcp"
	SerpSearchBaseURL = "https://api.serpsearch.com/api/v1"
	KeenableBaseURL   = "https://api.keenable.ai/v1"
	BraveBaseURL      = "https://api.search.brave.com/res/v1"
	OutcrawlBaseURL   = "https://api.outcrawl.ai/v1"
	TinyFishSearchURL = "https://api.search.tinyfish.ai/"
	TinyFishFetchURL  = "https://api.fetch.tinyfish.ai/"
)

const keenableAppTitle = "freellmapi"
const braveBadKeyCode = "SUBSCRIPTION_TOKEN_INVALID"

// SearchEngine is one media_models modality='search' row as search
// routing and the engines listing need it.
type SearchEngine struct {
	MediaModel
	Enabled           bool
	EffectivePriority int64
	KeyCount          int64
	HealthyKeyCount   int64
	SearchesThisMonth int64
	// Included: motor por defecto de una plataforma del original
	// sin fila media_models (ver search_store.go). DBID es 0 y el
	// apagado/orden viven en settings, sin tocar la BD compartida.
	Included bool
	// ProviderDisabled: el dueño apago el provider en Claves API
	// (settings gollm_disabled_providers); no entra en la cadena.
	ProviderDisabled bool
}

// SearchAttempt is one upstream try, logged to search_requests and
// requests (see DBStore.RecordSearch).
type SearchAttempt struct {
	EngineID        string
	Platform        string
	KeyID           *int64
	Status          string // ok|error (search_requests vocabulary)
	LatencyMs       int64
	ResultCount     int64
	EstimatedTokens int64
	ClientAgent     string
	Error           string
}

// SearchStore is the optional Store extension for search.
type SearchStore interface {
	// SearchEngines returns every modality='search' row (enabled or
	// not) in effective order (settings override over priority).
	SearchEngines(ctx context.Context) ([]SearchEngine, error)
	RecordSearch(ctx context.Context, attempt SearchAttempt)
	// SearchPlatformKeyCounts: enabled keys per platform, for the
	// guidance clause about keys whose engine is not installed.
	SearchPlatformKeyCounts(ctx context.Context) map[string]int64
}

// SearchOptions mirrors the original SearchOptions.
type SearchOptions struct {
	MaxResults    int
	Topic         string // ""|general|news
	IncludeAnswer *bool
	Engine        string // ""|auto|<engine id>
	EngineRowID   int64  // panel test: pin one row
	ClientAgent   string
}

type searchHit struct {
	Title   string  `json:"title"`
	URL     string  `json:"url"`
	Content string  `json:"content"`
	Score   float64 `json:"score"`
}

type searchError struct {
	status     int
	message    string
	code       string
	retryAfter int64 // seconds, 0 = unstated
}

func (e *searchError) Error() string { return e.message }

func searchErrResult(status int, message, code string, retryAfter int64) Result {
	typ := "server_error"
	switch status {
	case 400:
		typ = "invalid_request_error"
	case 429:
		typ = "rate_limit_error"
	}
	errObj := map[string]any{"message": "search error: " + message, "type": typ}
	if code != "" {
		errObj["code"] = code
	}
	body, _ := json.Marshal(map[string]any{"error": errObj})
	return Result{Status: status, Body: body, RetryAfterSec: retryAfter}
}

// Search runs POST /v1/search over the raw JSON body. Validation
// mirrors the original's zod schema: query required non-empty,
// max_results positive int, topic general|news, include_answer
// bool, engine non-empty string.
func (s *Service) Search(ctx context.Context, raw []byte) Result {
	var req struct {
		Query         *string `json:"query"`
		MaxResults    *int    `json:"max_results"`
		Topic         *string `json:"topic"`
		IncludeAnswer *bool   `json:"include_answer"`
		Engine        *string `json:"engine"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&req); err != nil || req.Query == nil || *req.Query == "" ||
		(req.MaxResults != nil && *req.MaxResults <= 0) ||
		(req.Topic != nil && *req.Topic != "general" && *req.Topic != "news") ||
		(req.Engine != nil && *req.Engine == "") {
		body, _ := json.Marshal(map[string]any{"error": map[string]any{
			"message": "Invalid request: `query` is required",
			"type":    "invalid_request_error",
		}})
		return Result{Status: 400, Body: body}
	}
	opts := SearchOptions{IncludeAnswer: req.IncludeAnswer}
	if req.MaxResults != nil {
		opts.MaxResults = *req.MaxResults
	}
	if req.Topic != nil {
		opts.Topic = *req.Topic
	}
	if req.Engine != nil {
		opts.Engine = *req.Engine
	}
	return s.RunSearch(ctx, *req.Query, opts)
}

// RunSearch is the chain walk, also used by the panel's engine test
// (EngineRowID pin, ClientAgent "dashboard").
func (s *Service) RunSearch(ctx context.Context, query string, opts SearchOptions) Result {
	store, ok := s.Store.(SearchStore)
	if !ok {
		return searchErrResult(501, "search is not available in this store", "search_unavailable", 0)
	}
	engines, err := store.SearchEngines(ctx)
	if err != nil {
		return searchErrResult(502, err.Error(), "search_store_error", 0)
	}
	chain, chainErr := searchChain(engines, opts)
	if chainErr != nil {
		return searchErrResult(chainErr.status, chainErr.message, chainErr.code, 0)
	}
	maxResults := opts.MaxResults
	if maxResults == 0 {
		maxResults = searchDefaultResults
	}
	if maxResults < 1 {
		maxResults = 1
	}
	if maxResults > searchMaxResults {
		maxResults = searchMaxResults
	}
	estTokens := int64(math.Ceil(float64(len(query)) / 4))

	var lastErr *searchError
	attempted := 0
	budgetBlocked := false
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
					Model{Platform: row.Platform, ModelID: row.ModelID}, key, 0, s.now())
				if qerr == nil && !verdict.Allowed {
					budgetBlocked = true
					continue
				}
			}
			attempted++
			started := s.now()
			answer, hits, aerr := s.searchAdapter(ctx, row, key, plain, query, opts, maxResults)
			latency := s.now().Sub(started).Milliseconds()
			keyID := key.ID
			if aerr == nil && len(hits) == 0 {
				aerr = &searchError{status: 502, message: "upstream returned no valid search hits"}
			}
			if aerr == nil {
				store.RecordSearch(ctx, SearchAttempt{
					EngineID: row.ModelID, Platform: row.Platform, KeyID: &keyID,
					Status: "ok", LatencyMs: latency, ResultCount: int64(len(hits)),
					EstimatedTokens: estTokens, ClientAgent: opts.ClientAgent,
				})
				body := map[string]any{
					"query": query, "results": hits,
					"provider": row.Platform, "engine": row.ModelID,
				}
				if answer != "" {
					body["answer"] = answer
				}
				encoded, _ := json.Marshal(body)
				return Result{Status: 200, Body: encoded,
					Platform: row.Platform, ServedModel: row.ModelID, ModelDBID: row.DBID}
			}
			store.RecordSearch(ctx, SearchAttempt{
				EngineID: row.ModelID, Platform: row.Platform, KeyID: &keyID,
				Status: "error", LatencyMs: latency,
				EstimatedTokens: estTokens, ClientAgent: opts.ClientAgent,
				Error: truncate(aerr.message, 300),
			})
			s.searchCooldown(ctx, row, key.ID, aerr)
			lastErr = aerr
			if ctx.Err() != nil {
				return searchErrResult(499, "search cancelled by the client", "", 0)
			}
			// A malformed query is the caller's problem: next engine,
			// not every key of this one.
			if aerr.status == 400 {
				break
			}
		}
	}

	if attempted == 0 {
		if budgetBlocked {
			return searchErrResult(429, "All search engines failed (last: Monthly key budget exhausted).",
				"quota_exceeded", SecondsUntilNextMonth(s.now()))
		}
		if searchAvailable(engines) {
			return searchErrResult(429,
				"Every search key is cooling down (rate limited or out of credits). Try again later or add another search key.",
				"search_keys_cooling_down", 0)
		}
		return searchErrResult(503, noSearchMessage(engines, store.SearchPlatformKeyCounts(ctx)), "no_search_keys", 0)
	}
	status := 502
	var retry int64
	code := ""
	if lastErr != nil {
		code = lastErr.code
		if lastErr.status == 429 {
			status = 429
			retry = lastErr.retryAfter
		}
	}
	detail := "no usable keys"
	if lastErr != nil {
		detail = "last: " + truncate(lastErr.message, 160)
	}
	return searchErrResult(status,
		fmt.Sprintf("All search engines failed (%s).", detail), code, retry)
}

// searchChain mirrors the original: enabled adapter rows only,
// custom relays first, pin by row id or engine id with the
// original's 400s.
func searchChain(engines []SearchEngine, opts SearchOptions) ([]SearchEngine, *searchError) {
	var enabled []SearchEngine
	for _, e := range engines {
		if e.Enabled && !e.ProviderDisabled && (IsSearchPlatform(e.Platform) || e.Platform == "custom") {
			enabled = append(enabled, e)
		}
	}
	if opts.EngineRowID != 0 {
		for _, e := range enabled {
			if e.DBID == opts.EngineRowID {
				return []SearchEngine{e}, nil
			}
		}
		return nil, &searchError{status: 400, message: "Search engine is unavailable or disabled"}
	}
	var chain []SearchEngine
	for _, e := range enabled {
		if e.Platform == "custom" {
			chain = append(chain, e)
		}
	}
	for _, e := range enabled {
		if e.Platform != "custom" {
			chain = append(chain, e)
		}
	}
	if opts.Engine == "" || opts.Engine == "auto" {
		return chain, nil
	}
	var pinned []SearchEngine
	for _, e := range chain {
		if e.ModelID == opts.Engine {
			pinned = append(pinned, e)
		}
	}
	if len(pinned) == 0 {
		known := false
		for _, e := range engines {
			if e.ModelID == opts.Engine {
				known = true
			}
		}
		if known {
			return nil, &searchError{status: 400, message: fmt.Sprintf(
				"Search engine '%s' is turned off. Turn it on from the Búsqueda page, or use 'auto'.", opts.Engine)}
		}
		return nil, &searchError{status: 400, message: fmt.Sprintf(
			"Unknown search engine '%s'. Use 'auto' or an engine id from GET /v1/search/engines.", opts.Engine)}
	}
	return pinned, nil
}

// searchAvailable: an enabled engine with a healthy/unknown key
// exists (cooldowns are not visible here — KeysFor already hid
// benched keys, so attempted==0 with availability means cooling).
func searchAvailable(engines []SearchEngine) bool {
	for _, e := range engines {
		if e.Enabled && !e.ProviderDisabled && (IsSearchPlatform(e.Platform) || e.Platform == "custom") && e.HealthyKeyCount > 0 {
			return true
		}
	}
	return false
}

// noSearchMessage builds the original's "nothing to search with"
// guidance from local state: saved search keys whose engine is not
// installed yet, broken keys, keyless/keyed remedies, turned-off
// engines, empty catalog.
func noSearchMessage(engines []SearchEngine, keyCounts map[string]int64) string {
	var parts []string
	inCatalog := map[string]bool{}
	for _, e := range engines {
		inCatalog[e.Platform] = true
	}
	var missing []string
	for _, p := range SearchPlatforms {
		if keyCounts[p.Platform] > 0 && !inCatalog[p.Platform] {
			missing = append(missing, p.Name)
		}
	}
	if len(missing) > 0 {
		parts = append(parts, fmt.Sprintf("You saved a %s key, but its search engine is not installed yet — register the engine under Búsqueda.", joinNames(missing, "and")))
	}
	named := func(pred func(SearchEngine) bool) []string {
		seen := map[string]bool{}
		var out []string
		for _, e := range engines {
			if e.Platform == "custom" || !pred(e) || seen[e.Platform] {
				continue
			}
			seen[e.Platform] = true
			out = append(out, SearchPlatformName(e.Platform))
		}
		return out
	}
	broken := named(func(e SearchEngine) bool {
		return e.Enabled && e.KeyCount > 0 && e.HealthyKeyCount == 0
	})
	if len(broken) > 0 {
		verb, poss := "failed", "its"
		if len(broken) > 1 {
			poss = "their"
		}
		parts = append(parts, fmt.Sprintf("The %s key%s %s %s last check; re-check on the Claves API page.",
			joinNames(broken, "and"), pluralS(len(broken)), verb, poss))
	}
	needKey := named(func(e SearchEngine) bool { return e.Enabled && e.KeyCount == 0 })
	var keyless, keyed []string
	for _, name := range needKey {
		platform := ""
		for _, p := range SearchPlatforms {
			if p.Name == name {
				platform = p.Platform
			}
		}
		if searchKeyless(platform) {
			keyless = append(keyless, name)
		} else {
			keyed = append(keyed, name)
		}
	}
	var remedies []string
	if len(keyless) > 0 {
		remedies = append(remedies, "add "+joinNames(keyless, "or")+" (no key needed)")
	}
	if len(keyed) > 0 {
		remedies = append(remedies, "add a "+joinNames(keyed, "or")+" key")
	}
	if len(remedies) > 0 {
		parts = append(parts, "To search, "+strings.Join(remedies, ", or ")+" on the Claves API page (or the Búsqueda page).")
	}
	off := named(func(e SearchEngine) bool { return !e.Enabled })
	if len(off) > 0 {
		parts = append(parts, "Turned off on the Búsqueda page: "+joinNames(off, "and")+".")
	}
	if len(engines) == 0 {
		parts = append(parts, "No search engines are enabled. Turn one on from the Búsqueda page.")
	}
	return strings.TrimSpace("No search engine is ready. " + strings.Join(parts, " "))
}

func pluralS(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func joinNames(names []string, joiner string) string {
	if len(names) <= 1 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " " + joiner + " " + names[len(names)-1]
}

// searchCooldown benches the key for this engine like the
// original's coolDown: custom only on 429; 401/403 1h; 402/432/433
// 12h with source 'credit'; 429 Retry-After or 60s.
func (s *Service) searchCooldown(ctx context.Context, row SearchEngine, keyID int64, e *searchError) {
	var dur time.Duration
	source := "heuristic"
	if row.Platform == "custom" {
		if e.status != 429 {
			return
		}
		dur = searchRateCooldown
	} else {
		switch {
		case e.status == 401 || e.status == 403:
			dur = searchBadKeyCooldown
		case e.status == 402 || e.status == 432 || e.status == 433:
			dur = searchNoCreditCool
			source = "credit"
		case e.status == 429:
			dur = searchRateCooldown
		default:
			return
		}
	}
	if e.status == 429 && e.retryAfter > 0 {
		dur = time.Duration(e.retryAfter) * time.Second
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

// SearchEnginesBody renders GET /v1/search/engines.
func (s *Service) SearchEnginesBody(ctx context.Context) ([]byte, error) {
	store, ok := s.Store.(SearchStore)
	if !ok {
		return nil, fmt.Errorf("search is not available in this store")
	}
	engines, err := store.SearchEngines(ctx)
	if err != nil {
		return nil, err
	}
	data := []map[string]any{}
	// Custom relays first, like the routing chain.
	ordered := append([]SearchEngine{}, engines...)
	sortCustomFirst(ordered)
	for _, e := range ordered {
		if !e.Enabled {
			continue
		}
		row := map[string]any{
			"id": e.ModelID, "object": "search_engine",
			"provider": e.Platform, "name": e.DisplayName,
			"available": e.HealthyKeyCount > 0 && !e.ProviderDisabled,
		}
		if info, ok := SearchPlatform(e.Platform); ok {
			row["keyless"] = info.Keyless
			if e.QuotaLabel != "" {
				row["quota_label"] = e.QuotaLabel
			} else {
				row["quota_label"] = info.QuotaLabel
			}
		}
		data = append(data, row)
	}
	return json.Marshal(map[string]any{"object": "list", "data": data})
}

func sortCustomFirst(engines []SearchEngine) {
	// Stable partition: custom first, effective order preserved.
	out := engines[:0:0]
	for _, e := range engines {
		if e.Platform == "custom" {
			out = append(out, e)
		}
	}
	for _, e := range engines {
		if e.Platform != "custom" {
			out = append(out, e)
		}
	}
	copy(engines, out)
}

// ---- upstream plumbing ----

func (s *Service) searchUpstream(ctx context.Context, platform, method, rawURL string,
	headers map[string]string, body []byte) (int, http.Header, []byte, *searchError) {
	ctx, cancel := context.WithTimeout(ctx, searchFetchTimeout)
	defer cancel()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, reader)
	if err != nil {
		return 0, nil, nil, &searchError{status: 502, message: err.Error()}
	}
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	client := s.clientCtx(ctx)
	// Search adapters never follow redirects (the original sets
	// redirect:'error' on the GET engines; a redirecting search API
	// is a misconfiguration, not a result).
	noRedirect := *client
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	resp, err := noRedirect.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return 0, nil, nil, &searchError{status: 502, message: err.Error()}
		}
		return 0, nil, nil, &searchError{status: 502, message: err.Error()}
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, resp.Header, data, &searchError{
			status:     resp.StatusCode,
			message:    fmt.Sprintf("%s %d: %s", platform, resp.StatusCode, truncate(string(data), 200)),
			retryAfter: parseRetryAfterSec(resp.Header.Get("Retry-After"), data, s.now()),
		}
	}
	return resp.StatusCode, resp.Header, data, nil
}

// parseRetryAfterSec: header first (seconds or HTTP date), then a
// back-off stated in the body (RetryInfo retryDelay / prose), like
// the original's parseRetryAfterMs + parseStatedRetryMs.
func parseRetryAfterSec(header string, body []byte, now time.Time) int64 {
	header = strings.TrimSpace(header)
	if header != "" {
		if secs, err := strconv.ParseInt(header, 10, 64); err == nil && secs > 0 {
			return secs
		}
		if when, err := http.ParseTime(header); err == nil {
			if secs := int64(when.Sub(now).Seconds()); secs > 0 {
				return secs
			}
		}
	}
	if m := regexp.MustCompile(`"retryDelay"\s*:\s*"([0-9]+(?:\.[0-9]+)?)s"`).FindSubmatch(body); m != nil {
		if secs, err := strconv.ParseFloat(string(m[1]), 64); err == nil && secs > 0 {
			return int64(math.Ceil(secs))
		}
	}
	if m := regexp.MustCompile(`(?i)retry (?:after|in) ([0-9]+) ?(seconds?|minutes?|hours?)`).
		FindSubmatch(body); m != nil {
		n, _ := strconv.ParseInt(string(m[1]), 10, 64)
		switch {
		case strings.HasPrefix(strings.ToLower(string(m[2])), "minute"):
			return n * 60
		case strings.HasPrefix(strings.ToLower(string(m[2])), "hour"):
			return n * 3600
		default:
			return n
		}
	}
	return 0
}

// searchJSON parses an upstream body, unwrapping a one-event SSE
// stream (Parallel MCP may answer that way).
func searchJSON(platform string, header http.Header, data []byte) (any, *searchError) {
	if strings.Contains(header.Get("Content-Type"), "text/event-stream") {
		var last string
		for _, line := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(line, "data:") {
				if v := strings.TrimSpace(line[5:]); v != "" {
					last = v
				}
			}
		}
		if last == "" {
			return nil, &searchError{status: 502, message: "upstream sent an empty event stream"}
		}
		data = []byte(last)
	}
	var parsed any
	if err := json.Unmarshal(data, &parsed); err != nil {
		return nil, &searchError{status: 502, message: platform + " returned non-JSON content"}
	}
	return parsed, nil
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func asList(v any) []any {
	l, _ := v.([]any)
	return l
}

func strOf(v any) string {
	s, _ := v.(string)
	return s
}

var entityRe = regexp.MustCompile(`&(#x[0-9a-fA-F]+|#[0-9]+|[a-zA-Z]+);`)

var namedEntities = map[string]string{
	"amp": "&", "lt": "<", "gt": ">", "quot": "\"", "apos": "'", "nbsp": " ",
}

// decodeEntities decodes the common HTML entities some engines
// leave in titles/snippets, guarding lone surrogates like the
// original.
func decodeEntities(v string) string {
	if !strings.Contains(v, "&") {
		return v
	}
	return entityRe.ReplaceAllStringFunc(v, func(m string) string {
		e := entityRe.FindStringSubmatch(m)[1]
		if strings.HasPrefix(e, "#") {
			var code int64
			var err error
			if len(e) > 1 && (e[1] == 'x' || e[1] == 'X') {
				code, err = strconv.ParseInt(e[2:], 16, 32)
			} else {
				code, err = strconv.ParseInt(e[1:], 10, 32)
			}
			if err != nil || code <= 0 || code > 0x10FFFF ||
				(code >= 0xD800 && code <= 0xDFFF) {
				return m
			}
			return string(rune(code))
		}
		if decoded, ok := namedEntities[strings.ToLower(e)]; ok {
			return decoded
		}
		return m
	})
}

func clipContent(v string) string {
	if utf8.RuneCountInString(v) > searchContentChars {
		return string([]rune(v)[:searchContentChars]) + "…"
	}
	return v
}

type rawHit struct {
	title, url, content string
	score               *float64
}

// keepHits drops URL-less hits, decodes entities, clips content
// and scores by rank when the engine does not score.
func keepHits(hits []rawHit) []searchHit {
	var valid []rawHit
	for _, h := range hits {
		if h.url != "" {
			valid = append(valid, h)
		}
	}
	out := make([]searchHit, 0, len(valid))
	for i, h := range valid {
		score := math.Round((1-float64(i)/float64(maxInt(len(valid), 1)))*1000) / 1000
		if h.score != nil && !math.IsNaN(*h.score) && !math.IsInf(*h.score, 0) {
			score = *h.score
		}
		out = append(out, searchHit{
			Title:   decodeEntities(h.title),
			URL:     h.url,
			Content: clipContent(decodeEntities(h.content)),
			Score:   score,
		})
	}
	return out
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func hitsFrom(rows []any, titleKey, contentKey string) []rawHit {
	var hits []rawHit
	for _, r := range rows {
		m := asMap(r)
		if m == nil {
			continue
		}
		hits = append(hits, rawHit{
			title: strOf(m[titleKey]), url: strOf(m["url"]),
			content: strOf(m[contentKey]),
		})
	}
	return hits
}

func isAnonymousKey(plain string) bool {
	v := strings.TrimSpace(plain)
	return v == "" || v == "no-key"
}

// searchBase resolves a platform base: the key's stored base_url
// wins (custom relays require it; a stored base on a search key
// points that key at a relay/mock), else the platform default.
func searchBase(key Key, plain, def string) string {
	if key.BaseURL != nil && strings.TrimSpace(*key.BaseURL) != "" {
		return strings.TrimSuffix(strings.TrimSpace(*key.BaseURL), "/")
	}
	return def
}

// searchAdapter dispatches to the platform adapter. It returns
// (answer, hits, err).
func (s *Service) searchAdapter(ctx context.Context, row SearchEngine, key Key, plain, query string,
	opts SearchOptions, n int) (string, []searchHit, *searchError) {
	switch row.Platform {
	case "tavily":
		return s.tavilyShaped(ctx, "tavily", searchBase(key, plain, TavilyBaseURL)+"/search",
			plain, query, opts, n)
	case "custom":
		if key.BaseURL == nil || strings.TrimSpace(*key.BaseURL) == "" {
			return "", nil, &searchError{status: 502, message: "custom search endpoint has no base URL"}
		}
		return s.tavilyShaped(ctx, "custom",
			strings.TrimSuffix(strings.TrimSpace(*key.BaseURL), "/")+"/search",
			plain, query, opts, n)
	case "serpsearch":
		return s.serpSearch(ctx, key, plain, query, opts, n)
	case "brave":
		return s.braveSearch(ctx, key, plain, query, opts, n)
	case "exa":
		return s.exaSearch(ctx, key, plain, query, opts, n)
	case "firecrawl":
		return s.firecrawlSearch(ctx, key, plain, query, opts, n)
	case "linkup":
		return s.linkupSearch(ctx, key, plain, query, opts, n)
	case "parallel":
		return s.parallelSearch(ctx, key, plain, query, opts, n)
	case "keenable":
		return s.keenableSearch(ctx, key, plain, query, opts, n)
	case "outcrawl":
		return s.outcrawlSearch(ctx, key, plain, query, opts, n)
	case "tinyfish":
		return s.tinyfishSearch(ctx, key, plain, query, opts, n)
	}
	return "", nil, &searchError{status: 501,
		message: fmt.Sprintf("no search adapter for platform '%s'", row.Platform)}
}

func (s *Service) postJSON(ctx context.Context, platform, rawURL string,
	headers map[string]string, payload map[string]any) (any, *searchError) {
	body, _ := json.Marshal(payload)
	if headers == nil {
		headers = map[string]string{}
	}
	headers["Content-Type"] = "application/json"
	_, header, data, serr := s.searchUpstream(ctx, platform, http.MethodPost, rawURL, headers, body)
	if serr != nil {
		return nil, serr
	}
	return searchJSON(platform, header, data)
}

// tavilyShaped is Tavily's wire shape, shared by Tavily and custom
// relays.
func (s *Service) tavilyShaped(ctx context.Context, platform, rawURL, plain, query string,
	opts SearchOptions, n int) (string, []searchHit, *searchError) {
	payload := map[string]any{"query": query, "max_results": n}
	if opts.Topic != "" {
		payload["topic"] = opts.Topic
	}
	if opts.IncludeAnswer != nil {
		payload["include_answer"] = *opts.IncludeAnswer
	}
	parsed, serr := s.postJSON(ctx, platform, rawURL,
		map[string]string{"Authorization": "Bearer " + plain}, payload)
	if serr != nil {
		return "", nil, serr
	}
	m := asMap(parsed)
	var hits []rawHit
	for _, r := range asList(m["results"]) {
		row := asMap(r)
		if row == nil {
			continue
		}
		hit := rawHit{title: strOf(row["title"]), url: strOf(row["url"]),
			content: strOf(row["content"])}
		if score, ok := row["score"].(float64); ok {
			hit.score = &score
		}
		hits = append(hits, hit)
	}
	return strOf(m["answer"]), keepHits(hits), nil
}

func (s *Service) serpSearch(ctx context.Context, key Key, plain, query string,
	opts SearchOptions, n int) (string, []searchHit, *searchError) {
	news := opts.Topic == "news"
	path := "/search"
	if news {
		path = "/news"
	}
	u := searchBase(key, plain, SerpSearchBaseURL) + path + "?query=" + url.QueryEscape(query)
	_, header, data, serr := s.searchUpstream(ctx, "serpsearch", http.MethodGet, u,
		map[string]string{"Authorization": "Bearer " + plain}, nil)
	if serr != nil {
		return "", nil, serr
	}
	parsed, serr := searchJSON("serpsearch", header, data)
	if serr != nil {
		return "", nil, serr
	}
	var rows []any
	if news {
		groups, ok := parsed.([]any)
		if !ok {
			return "", nil, &searchError{status: 502, message: "SerpSearch returned invalid news results"}
		}
		for _, g := range groups {
			articles, ok := asMap(g)["articles"].([]any)
			if !ok {
				return "", nil, &searchError{status: 502, message: "SerpSearch returned invalid news results"}
			}
			rows = append(rows, articles...)
		}
	} else {
		m := asMap(parsed)
		if m == nil || m["error"] != nil {
			return "", nil, &searchError{status: 502, message: "SerpSearch returned invalid search results"}
		}
		if organic, present := m["organic_results"]; present {
			list, ok := organic.([]any)
			if !ok {
				return "", nil, &searchError{status: 502, message: "SerpSearch returned invalid search results"}
			}
			rows = list
		}
	}
	hits := keepHits(hitsFrom(rows, "title", "description"))
	if len(hits) > n {
		hits = hits[:n]
	}
	return "", hits, nil
}

func (s *Service) braveSearch(ctx context.Context, key Key, plain, query string,
	opts SearchOptions, n int) (string, []searchHit, *searchError) {
	news := opts.Topic == "news"
	path := "/web/search"
	if news {
		path = "/news/search"
	}
	u := fmt.Sprintf("%s%s?q=%s&count=%d&text_decorations=false",
		searchBase(key, plain, BraveBaseURL), path, url.QueryEscape(query), n)
	_, header, data, serr := s.searchUpstream(ctx, "brave", http.MethodGet, u,
		map[string]string{"X-Subscription-Token": plain, "Accept": "application/json"}, nil)
	if serr != nil {
		// Brave: bad key = 422 + code (bench as 401), QUOTA_LIMITED
		// 429 = spent credit (402), other 429 = 1s burst window.
		switch {
		case serr.status == 422 && strings.Contains(serr.message, braveBadKeyCode):
			return "", nil, &searchError{status: 401, message: serr.message}
		case serr.status == 429 && strings.Contains(strings.ToLower(serr.message), "quota"):
			return "", nil, &searchError{status: 402, message: serr.message}
		case serr.status == 429:
			retry := serr.retryAfter
			if retry == 0 {
				retry = 1
			}
			return "", nil, &searchError{status: 429, message: serr.message, retryAfter: retry}
		}
		return "", nil, serr
	}
	parsed, serr := searchJSON("brave", header, data)
	if serr != nil {
		return "", nil, serr
	}
	m := asMap(parsed)
	if bravePlanMismatch(m) {
		return "", nil, &searchError{status: 401, message: "Brave Search: " +
			braveNonSearchPlanMessage(bravePerSecondLimit(header.Get("X-Ratelimit-Limit")))}
	}
	var rows []any
	if news {
		rows = asList(m["results"])
	} else {
		rows = asList(asMap(m["web"])["results"])
	}
	hits := keepHits(hitsFrom(rows, "title", "description"))
	if len(hits) > n {
		hits = hits[:n]
	}
	return "", hits, nil
}

// bravePlanMismatch: non-Search plans answer 200 with only
// type+query.
func bravePlanMismatch(m map[string]any) bool {
	if m == nil || len(m) != 2 {
		return false
	}
	typ := strOf(m["type"])
	if typ != "search" && typ != "news" {
		return false
	}
	_, hasQuery := m["query"].(map[string]any)
	return hasQuery
}

func bravePerSecondLimit(header string) int {
	first := strings.TrimSpace(strings.Split(header, ",")[0])
	n, err := strconv.Atoi(first)
	if err != nil {
		return 0
	}
	return n
}

func braveNonSearchPlanMessage(perSecond int) string {
	plan := map[int]string{2: "Answers", 100: "Autosuggest or Spellcheck"}[perSecond]
	if plan != "" {
		return "this key belongs to the " + plan + " plan; the Brave engine needs the Search plan"
	}
	return "this key returned only the query (no web or mixed results); the Brave engine needs the Search plan"
}

func (s *Service) exaSearch(ctx context.Context, key Key, plain, query string,
	opts SearchOptions, n int) (string, []searchHit, *searchError) {
	payload := map[string]any{
		"query": query, "numResults": n, "type": "auto",
		"contents": map[string]any{"text": map[string]any{"maxCharacters": searchContentChars}},
	}
	if opts.Topic == "news" {
		payload["category"] = "news"
	}
	parsed, serr := s.postJSON(ctx, "exa", searchBase(key, plain, ExaBaseURL)+"/search",
		map[string]string{"x-api-key": plain}, payload)
	if serr != nil {
		return "", nil, serr
	}
	var hits []rawHit
	for _, r := range asList(asMap(parsed)["results"]) {
		row := asMap(r)
		if row == nil {
			continue
		}
		content := strOf(row["text"])
		if content == "" {
			content = strOf(row["summary"])
		}
		if content == "" {
			var parts []string
			for _, h := range asList(row["highlights"]) {
				if text, ok := h.(string); ok {
					parts = append(parts, text)
				}
			}
			content = strings.Join(parts, " … ")
		}
		hits = append(hits, rawHit{title: strOf(row["title"]), url: strOf(row["url"]), content: content})
	}
	return "", keepHits(hits), nil
}

func (s *Service) firecrawlSearch(ctx context.Context, key Key, plain, query string,
	opts SearchOptions, n int) (string, []searchHit, *searchError) {
	source := "web"
	if opts.Topic == "news" {
		source = "news"
	}
	parsed, serr := s.postJSON(ctx, "firecrawl", searchBase(key, plain, FirecrawlBaseURL)+"/search",
		map[string]string{"Authorization": "Bearer " + plain},
		map[string]any{"query": query, "limit": n, "sources": []string{source}})
	if serr != nil {
		return "", nil, serr
	}
	data := asMap(parsed)["data"]
	var rows []any
	if list, ok := data.([]any); ok {
		rows = list // v1 flat array
	} else {
		grouped := asMap(data)
		rows = asList(grouped[source])
		if rows == nil {
			rows = asList(grouped["web"])
		}
	}
	var hits []rawHit
	for _, r := range rows {
		row := asMap(r)
		if row == nil {
			continue
		}
		content := strOf(row["description"])
		if content == "" {
			content = strOf(row["snippet"])
		}
		if content == "" {
			content = strOf(row["markdown"])
		}
		hits = append(hits, rawHit{title: strOf(row["title"]), url: strOf(row["url"]), content: content})
	}
	return "", keepHits(hits), nil
}

func (s *Service) linkupSearch(ctx context.Context, key Key, plain, query string,
	opts SearchOptions, n int) (string, []searchHit, *searchError) {
	answer := opts.IncludeAnswer != nil && *opts.IncludeAnswer
	outputType := "searchResults"
	if answer {
		outputType = "sourcedAnswer"
	}
	parsed, serr := s.postJSON(ctx, "linkup", searchBase(key, plain, LinkupBaseURL)+"/search",
		map[string]string{"Authorization": "Bearer " + plain},
		map[string]any{"q": query, "depth": "standard", "outputType": outputType, "maxResults": n})
	if serr != nil {
		return "", nil, serr
	}
	m := asMap(parsed)
	if answer {
		return strOf(m["answer"]), keepHits(hitsFrom(asList(m["sources"]), "name", "snippet")), nil
	}
	var hits []rawHit
	for _, r := range asList(m["results"]) {
		row := asMap(r)
		if row == nil {
			continue
		}
		if typ, present := row["type"]; present && typ != "text" {
			continue
		}
		hits = append(hits, rawHit{title: strOf(row["name"]), url: strOf(row["url"]),
			content: strOf(row["content"])})
	}
	return "", keepHits(hits), nil
}

var parallelSessionID = "gollm-api-" + strconv.FormatInt(time.Now().UnixNano(), 36)

var rateLimitText = regexp.MustCompile(`(?i)rate.?limit|too many requests|quota`)

func (s *Service) parallelSearch(ctx context.Context, key Key, plain, query string,
	opts SearchOptions, n int) (string, []searchHit, *searchError) {
	args := map[string]any{"objective": query, "search_queries": []string{query}}
	var parsed any
	var serr *searchError
	if isAnonymousKey(plain) {
		mcpURL := ParallelMCPURL
		if key.BaseURL != nil && strings.TrimSpace(*key.BaseURL) != "" {
			mcpURL = strings.TrimSuffix(strings.TrimSpace(*key.BaseURL), "/") + "/mcp"
		}
		rpc, perr := s.postJSON(ctx, "parallel", mcpURL,
			map[string]string{"Accept": "application/json, text/event-stream"},
			map[string]any{
				"jsonrpc": "2.0", "id": 1, "method": "tools/call",
				"params": map[string]any{
					"name": "web_search",
					"arguments": map[string]any{
						"objective": query, "search_queries": []string{query},
						"session_id": parallelSessionID,
					},
				},
			})
		if perr != nil {
			return "", nil, perr
		}
		parsed, serr = parallelMCPPayload(rpc)
		if serr != nil {
			return "", nil, serr
		}
	} else {
		payload := map[string]any{
			"objective": query, "search_queries": []string{query},
			"mode":              "fast",
			"advanced_settings": map[string]any{"max_results": n},
		}
		_ = args
		parsed, serr = s.postJSON(ctx, "parallel", searchBase(key, plain, ParallelBaseURL)+"/search",
			map[string]string{"x-api-key": strings.TrimSpace(plain)}, payload)
		if serr != nil {
			return "", nil, serr
		}
	}
	var hits []rawHit
	for _, r := range asList(asMap(parsed)["results"]) {
		row := asMap(r)
		if row == nil {
			continue
		}
		var parts []string
		for _, e := range asList(row["excerpts"]) {
			if text, ok := e.(string); ok {
				parts = append(parts, text)
			}
		}
		title := strOf(row["title"])
		if title == "" {
			title = strOf(row["url"])
		}
		hits = append(hits, rawHit{title: title, url: strOf(row["url"]),
			content: strings.Join(parts, " … ")})
		if len(hits) >= n {
			break
		}
	}
	return "", keepHits(hits), nil
}

// parallelMCPPayload unwraps a JSON-RPC tools/call reply.
func parallelMCPPayload(rpc any) (any, *searchError) {
	m := asMap(rpc)
	result := asMap(m["result"])
	var text string
	for _, c := range asList(result["content"]) {
		part := asMap(c)
		if part["type"] == "text" {
			text = strOf(part["text"])
			break
		}
	}
	failure := strOf(asMap(m["error"])["message"])
	if failure == "" && result["isError"] == true {
		failure = text
		if failure == "" {
			failure = "tool error"
		}
	}
	if failure != "" {
		status := 502
		if rateLimitText.MatchString(failure) {
			status = 429
		}
		return nil, &searchError{status: status,
			message: "parallel MCP: " + truncate(failure, 200)}
	}
	if text == "" {
		return nil, &searchError{status: 502, message: "parallel MCP returned no text content"}
	}
	var parsed any
	if err := json.Unmarshal([]byte(text), &parsed); err != nil {
		return nil, &searchError{status: 502, message: "parallel MCP returned non-JSON content"}
	}
	return parsed, nil
}

func (s *Service) keenableSearch(ctx context.Context, key Key, plain, query string,
	opts SearchOptions, n int) (string, []searchHit, *searchError) {
	anonymous := isAnonymousKey(plain)
	path := "/search"
	headers := map[string]string{"X-Keenable-Title": keenableAppTitle}
	if anonymous {
		path = "/search/public"
	} else {
		headers["X-API-Key"] = strings.TrimSpace(plain)
	}
	parsed, serr := s.postJSON(ctx, "keenable", searchBase(key, plain, KeenableBaseURL)+path,
		headers, map[string]any{"query": query, "max_results": n})
	if serr != nil {
		return "", nil, serr
	}
	var hits []rawHit
	for _, r := range asList(asMap(parsed)["results"]) {
		row := asMap(r)
		if row == nil {
			continue
		}
		title := strOf(row["title"])
		if title == "" {
			title = strOf(row["url"])
		}
		content := strOf(row["snippet"])
		if content == "" {
			content = strOf(row["description"])
		}
		hits = append(hits, rawHit{title: title, url: strOf(row["url"]), content: content})
		if len(hits) >= n {
			break
		}
	}
	return "", keepHits(hits), nil
}

func (s *Service) outcrawlSearch(ctx context.Context, key Key, plain, query string,
	opts SearchOptions, n int) (string, []searchHit, *searchError) {
	parsed, serr := s.postJSON(ctx, "outcrawl", searchBase(key, plain, OutcrawlBaseURL)+"/search",
		map[string]string{"Authorization": "Bearer " + plain},
		map[string]any{"query": query, "limit": n})
	if serr != nil {
		return "", nil, serr
	}
	var hits []rawHit
	for _, r := range asList(asMap(parsed)["hits"]) {
		row := asMap(r)
		if row == nil {
			continue
		}
		title := strOf(row["title"])
		if title == "" {
			title = strOf(row["url"])
		}
		hits = append(hits, rawHit{title: title, url: strOf(row["url"]),
			content: strOf(row["snippet"])})
		if len(hits) >= n {
			break
		}
	}
	return "", keepHits(hits), nil
}

func (s *Service) tinyfishSearch(ctx context.Context, key Key, plain, query string,
	opts SearchOptions, n int) (string, []searchHit, *searchError) {
	domainType := "web"
	if opts.Topic == "news" {
		domainType = "news"
	}
	base := TinyFishSearchURL
	if key.BaseURL != nil && strings.TrimSpace(*key.BaseURL) != "" {
		base = strings.TrimSuffix(strings.TrimSpace(*key.BaseURL), "/") + "/"
	}
	u := base + "?query=" + url.QueryEscape(query) + "&domain_type=" + domainType
	_, header, data, serr := s.searchUpstream(ctx, "tinyfish", http.MethodGet, u,
		map[string]string{"X-API-Key": strings.TrimSpace(plain), "Accept": "application/json"}, nil)
	if serr != nil {
		return "", nil, serr
	}
	parsed, serr := searchJSON("tinyfish", header, data)
	if serr != nil {
		return "", nil, serr
	}
	var hits []rawHit
	for _, r := range asList(asMap(parsed)["results"]) {
		row := asMap(r)
		if row == nil {
			continue
		}
		title := strOf(row["title"])
		if title == "" {
			title = strOf(row["url"])
		}
		hits = append(hits, rawHit{title: title, url: strOf(row["url"]),
			content: strOf(row["snippet"])})
		if len(hits) >= n {
			break
		}
	}
	return "", keepHits(hits), nil
}
