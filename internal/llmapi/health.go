package llmapi

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Key health probe (block 2), status vocabulary from the
// original's services/health.ts: a provider answer that accepts
// the key is 'healthy', a confirmed rejection (401/403) is
// 'invalid', anything inconclusive (network, 5xx) is transient:
// it retries with backoff and preserves the prior status until
// repeated failures. Saturation
// (429/503 overloaded, §47) is flagged Saturated and never
// degrades a working key to 'error'. The probe is the
// cheapest authenticated call per platform: GET {base}/models for
// OpenAI-compatible platforms (custom included, base_url from the
// key), the free allowance read for tokenharbor (free, and it
// proves the thk_ key). Cloudflare's account-scoped base works
// the same with the token half of account_id:token.

// ProbeResult is one health check outcome, ready to persist.
type ProbeResult struct {
	Status string // healthy|invalid|error
	Error  string // empty when healthy
	// Saturated (§47): el proveedor rechazó por carga de otros
	// usuarios (429/503 overloaded/rate limit). No es error de
	// la key: quien persiste conserva el estado anterior y solo
	// anota el diagnóstico, nunca degrada a error/invalid.
	Saturated bool
	// Transient: timeout/red/5xx. Quien persiste conserva el
	// estado anterior y solo degrada tras fallos seguidos.
	Transient bool
	Attempts  int
}

// ProbeKey checks one stored key, retrying transient network
// failures with backoff. It never returns the clear key.
func (s *Service) ProbeKey(ctx context.Context, key Key) ProbeResult {
	result, attempts := retryTransient(ctx, func() (ProbeResult, bool) {
		r := s.probeKeyOnce(ctx, key)
		return r, r.Transient
	})
	result.Attempts = attempts
	return result
}

func (s *Service) probeKeyOnce(ctx context.Context, key Key) ProbeResult {
	ctx = s.withEgressFor(ctx, nil, &key)
	plain, err := s.decrypt(key)
	if err != nil || plain == "" {
		return ProbeResult{Status: "error", Error: "la key guardada no descifra (¿clave de cifrado distinta?)"}
	}
	if key.Platform == CommandCodePlatform {
		// Salud CommandCode (§57): GET /alpha/whoami con la key
		// user_...; /provider/v1/models no prueba el acceso alpha.
		svc := *s
		if key.BaseURL != nil && strings.TrimSpace(*key.BaseURL) != "" {
			svc.CommandCodeBaseURL = *key.BaseURL
		}
		if _, errText := svc.CommandCodeWhoamiFor(ctx, plain); errText != "" {
			if strings.Contains(errText, "rechazó la clave") {
				return ProbeResult{Status: "invalid", Error: errText}
			}
			if IsTransientErrorText(errText) {
				return ProbeResult{Status: "error", Transient: true, Error: transientMessage(errText)}
			}
			return ProbeResult{Status: "error", Error: errText}
		}
		return ProbeResult{Status: "healthy"}
	}
	if key.Platform == "tokenharbor" {
		status := s.TokenHarborAllowanceFor(ctx, key)
		if status.Allowance != nil {
			return ProbeResult{Status: "healthy"}
		}
		if strings.Contains(status.Err, "401") || strings.Contains(status.Err, "403") {
			return ProbeResult{Status: "invalid", Error: status.Err}
		}
		if status.Transient || IsTransientErrorText(status.Err) {
			return ProbeResult{Status: "error", Transient: true, Error: transientMessage(status.Err)}
		}
		return ProbeResult{Status: "error", Error: status.Err}
	}
	if IsSearchPlatform(key.Platform) {
		return classifyTransientProbe(s.probeSearchKey(ctx, key, plain))
	}
	if result, handled := s.probeDecisionKey(ctx, key, plain); handled {
		return classifyTransientProbe(result)
	}
	platform, ok := Platforms[key.Platform]
	if !ok {
		return ProbeResult{Status: "error", Error: fmt.Sprintf("plataforma %q sin adaptador", key.Platform)}
	}
	if key.Platform == "puter" {
		// Puter no tiene /models: la lectura gratuita es metering/usage.
		base := platform.BaseURL
		if key.BaseURL != nil && *key.BaseURL != "" {
			base = *key.BaseURL
		}
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+"/metering/usage", nil)
		if err != nil {
			return ProbeResult{Status: "error", Error: err.Error()}
		}
		req.Header.Set("Authorization", "Bearer "+plain)
		resp, err := s.clientCtx(ctx).Do(req)
		if err != nil {
			return ProbeResult{Status: "error", Transient: true,
				Error: transientMessage("sin respuesta del proveedor: " + err.Error())}
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		switch {
		case resp.StatusCode >= 200 && resp.StatusCode < 300:
			return ProbeResult{Status: "healthy"}
		case resp.StatusCode == 401 || resp.StatusCode == 403:
			return ProbeResult{Status: "invalid", Error: fmt.Sprintf("HTTP %d", resp.StatusCode)}
		default:
			if IsTransientHTTPStatus(resp.StatusCode) {
				return ProbeResult{Status: "error", Transient: true,
					Error: transientMessage(fmt.Sprintf("HTTP %d", resp.StatusCode))}
			}
			return ProbeResult{Status: "error", Error: fmt.Sprintf("HTTP %d", resp.StatusCode)}
		}
	}
	base := platform.BaseURL
	if key.BaseURL != nil && *key.BaseURL != "" {
		base = *key.BaseURL
	}
	if base == "" {
		return ProbeResult{Status: "error", Error: "la key custom no tiene base_url"}
	}
	bearer := plain
	switch key.Platform {
	case "google":
		if err := googleKeyError(plain); err != nil {
			return ProbeResult{Status: "invalid", Error: err.Error()}
		}
	case "cloudflare":
		account, token, err := parseCloudflareKey(plain)
		if err != nil {
			return ProbeResult{Status: "invalid", Error: err.Error()}
		}
		bearer = token
		base = strings.Replace(base, "{account}", account, 1)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	url := strings.TrimRight(base, "/") + "/models"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return ProbeResult{Status: "error", Error: err.Error()}
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	for name, value := range platform.Headers {
		req.Header.Set(name, value)
	}
	resp, err := s.clientCtx(ctx).Do(req)
	if err != nil {
		return ProbeResult{Status: "error", Transient: true,
			Error: transientMessage("sin respuesta del proveedor: " + err.Error())}
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return ProbeResult{Status: "healthy"}
	case resp.StatusCode == 401 || resp.StatusCode == 403:
		return ProbeResult{Status: "invalid", Error: upstreamMessage(body, resp.StatusCode)}
	case isSaturation(resp.StatusCode, upstreamMessage(body, resp.StatusCode)):
		return ProbeResult{Status: "error", Saturated: true,
			Error: saturationMessage(fmt.Sprintf("HTTP %d: %s", resp.StatusCode, upstreamMessage(body, resp.StatusCode)))}
	default:
		msg := fmt.Sprintf("HTTP %d: %s", resp.StatusCode, upstreamMessage(body, resp.StatusCode))
		if IsTransientHTTPStatus(resp.StatusCode) || IsTransientErrorText(msg) {
			return ProbeResult{Status: "error", Transient: true, Error: transientMessage(msg)}
		}
		return ProbeResult{Status: "error", Error: msg}
	}
}

func classifyTransientProbe(result ProbeResult) ProbeResult {
	if result.Status == "error" && !result.Saturated &&
		IsTransientErrorText(result.Error) && !IsAuthErrorText(result.Error) {
		result.Transient = true
		result.Error = transientMessage(result.Error)
	}
	return result
}
