package llmapi

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Search key probes (ronda C), mirroring the original's
// SearchOnlyProvider.probe contract: 2xx or any other 4xx proves
// the key authenticated (healthy); 401/403 is a bad key (invalid);
// 5xx/transport is inconclusive (error, never invalid — benching a
// working key over a network blip is the #1717 bug). Each probe is
// the original provider's cheapest authenticated call; none spends
// search credits. SerpSearch is never probed (its maintainer asked
// for no automated checks, #1599): the verdict stays unknown until
// a real search confirms the key.

func (s *Service) probeSearchKey(ctx context.Context, key Key, plain string) ProbeResult {
	if key.Platform == "serpsearch" {
		return ProbeResult{Status: "error",
			Error: "SerpSearch no se prueba con peticiones (petición de su mantenedor); la primera búsqueda real confirma la key"}
	}
	anon := isAnonymousKey(plain)
	base := func(def string) string { return searchBase(key, plain, def) }
	method, rawURL := http.MethodGet, ""
	headers := map[string]string{}
	var body string
	switch key.Platform {
	case "tavily":
		rawURL = base(TavilyBaseURL) + "/usage"
		headers["Authorization"] = "Bearer " + plain
	case "exa":
		method, rawURL, body = http.MethodPost, base(ExaBaseURL)+"/search", "{}"
		headers["x-api-key"] = plain
		headers["Content-Type"] = "application/json"
	case "firecrawl":
		rawURL = base(FirecrawlBaseURL) + "/team/credit-usage"
		headers["Authorization"] = "Bearer " + plain
	case "linkup":
		rawURL = base(LinkupBaseURL) + "/credits/balance"
		headers["Authorization"] = "Bearer " + plain
	case "parallel":
		method, body = http.MethodPost, "{}"
		headers["Content-Type"] = "application/json"
		if anon {
			rawURL = ParallelMCPURL
			if key.BaseURL != nil && strings.TrimSpace(*key.BaseURL) != "" {
				rawURL = strings.TrimSuffix(strings.TrimSpace(*key.BaseURL), "/") + "/mcp"
			}
			headers["Accept"] = "application/json, text/event-stream"
			body = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"freellmapi","version":"1"}}}`
		} else {
			rawURL = base(ParallelBaseURL) + "/search"
			headers["x-api-key"] = strings.TrimSpace(plain)
		}
	case "keenable":
		method, body = http.MethodPost, "{}"
		headers["Content-Type"] = "application/json"
		headers["X-Keenable-Title"] = keenableAppTitle
		if anon {
			rawURL = base(KeenableBaseURL) + "/search/public"
		} else {
			rawURL = base(KeenableBaseURL) + "/search"
			headers["X-API-Key"] = strings.TrimSpace(plain)
		}
	case "brave":
		return s.probeBraveKey(ctx, key, plain)
	case "outcrawl":
		rawURL = base(OutcrawlBaseURL) + "/credits"
		headers["Authorization"] = "Bearer " + plain
	case "tinyfish":
		method, body = http.MethodPost, `{"urls":[]}`
		rawURL = TinyFishFetchURL
		if key.BaseURL != nil && strings.TrimSpace(*key.BaseURL) != "" {
			rawURL = strings.TrimSuffix(strings.TrimSpace(*key.BaseURL), "/") + "/"
		}
		headers["X-API-Key"] = strings.TrimSpace(plain)
		headers["Content-Type"] = "application/json"
		headers["Accept"] = "application/json"
	default:
		return ProbeResult{Status: "error",
			Error: fmt.Sprintf("plataforma %q sin adaptador", key.Platform)}
	}

	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, reader)
	if err != nil {
		return ProbeResult{Status: "error", Error: err.Error()}
	}
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	client := s.clientCtx(ctx)
	noRedirect := *client
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	resp, err := noRedirect.Do(req)
	if err != nil {
		return ProbeResult{Status: "error",
			Error: SearchPlatformName(key.Platform) + " key validation inconclusive: " + err.Error()}
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return ProbeResult{Status: "healthy"}
	case resp.StatusCode == 401 || resp.StatusCode == 403:
		return ProbeResult{Status: "invalid", Error: fmt.Sprintf(
			"%s key validation failed (HTTP %d): invalid API key",
			SearchPlatformName(key.Platform), resp.StatusCode)}
	case resp.StatusCode >= 400 && resp.StatusCode < 500:
		// Usage cap / malformed probe still proves authentication.
		_ = data
		return ProbeResult{Status: "healthy"}
	default:
		return ProbeResult{Status: "error", Error: fmt.Sprintf(
			"%s key validation inconclusive (HTTP %d)",
			SearchPlatformName(key.Platform), resp.StatusCode)}
	}
}

// probeBraveKey: one-hit web search (Brave bills it, like the
// original); a non-Search plan answers 200 with only type+query
// and is invalid for this engine.
func (s *Service) probeBraveKey(ctx context.Context, key Key, plain string) ProbeResult {
	rawURL := searchBase(key, plain, BraveBaseURL) + "/web/search?q=ping&count=1"
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return ProbeResult{Status: "error", Error: err.Error()}
	}
	req.Header.Set("X-Subscription-Token", plain)
	req.Header.Set("Accept", "application/json")
	client := s.clientCtx(ctx)
	noRedirect := *client
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	resp, err := noRedirect.Do(req)
	if err != nil {
		return ProbeResult{Status: "error",
			Error: "Brave Search key validation inconclusive: " + err.Error()}
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode == 401 || resp.StatusCode == 403 ||
		strings.Contains(string(data), braveBadKeyCode) {
		return ProbeResult{Status: "invalid", Error: fmt.Sprintf(
			"Brave Search key validation failed (HTTP %d): invalid API key", resp.StatusCode)}
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		parsed, serr := searchJSON("brave", resp.Header, data)
		if serr != nil {
			return ProbeResult{Status: "error", Error: fmt.Sprintf(
				"Brave Search key validation inconclusive (HTTP %d): response was not JSON",
				resp.StatusCode)}
		}
		m := asMap(parsed)
		if _, hasWeb := m["web"]; hasWeb {
			return ProbeResult{Status: "healthy"}
		}
		if _, hasMixed := m["mixed"]; hasMixed {
			return ProbeResult{Status: "healthy"}
		}
		if bravePlanMismatch(m) {
			return ProbeResult{Status: "invalid", Error: fmt.Sprintf(
				"Brave Search key validation failed (HTTP %d): %s",
				resp.StatusCode,
				braveNonSearchPlanMessage(bravePerSecondLimit(resp.Header.Get("X-Ratelimit-Limit"))))}
		}
	}
	return ProbeResult{Status: "error", Error: fmt.Sprintf(
		"Brave Search key validation inconclusive (HTTP %d)", resp.StatusCode)}
}
