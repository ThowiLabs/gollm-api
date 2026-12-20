package llmapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Cuota real por provider (§58): lectores curados con evidencia
// documental de que la key de inferencia guardada puede consultar
// cuota/saldo sin credenciales extra, captura de headers
// rate-limit de las respuestas de chat (Groq/Cerebras/Cohere/
// OpenAI/Reka y familia) y aprendizaje de los 429 de Google.
// Todo degrada igual: error de lectura = desconocido, nunca
// bloquea; solo una lectura positiva de agotado salta la key en
// el router. Caché 60 s por key (fetchQuotaJSON), salvo la sonda
// genérica one-api/new-api, que va a 5 min porque new-api limita
// /api/usage/token/ a unas 20 peticiones por 20 min por IP.
//
// Fuentes (docs oficiales salvo nota, revisadas 2026-12-20):
//   - openrouter: GET /api/v1/key con cualquier key (limit,
//     limit_remaining, usage diario/semanal/mensual). /credits
//     exige management key, no se usa.
//   - ollama: GET ollama.com/api/balance (créditos incluidos +
//     comprados, o ventanas session/weekly legacy). Cloud de
//     pago (pay per token/plan, ollama.com/pricing 2026-12-20):
//     sin saldo = agotado en todas sus rutas.
//   - pollinations: GET gen.pollinations.ai/account/balance.
//   - huggingface: GET huggingface.co/api/settings/billing/credits
//     (tokens fine-grained pueden necesitar permiso de billing;
//     un 403 degrada a desconocido).
//   - aihorde: GET aihorde.net/api/v2/find_user con header apikey
//     (kudos = prioridad, no bloquea routing).
//   - orcarouter: GET api.orcarouter.ai/v1/tools/balance
//     (spendable_usd es la misma wallet que los modelos).
//   - zhipu: GET open.bigmodel.cn/api/monitor/usage/quota/limit,
//     endpoint monitor del plugin oficial de coding plan; sin
//     plan responde error de negocio y degrada a no-aplica.
//   - opencode: GET opencode.ai/zen/go/v1/usage solo con
//     suscripción Go; Zen no expone balance con API key y un 403
//     degrada a no-aplica, sin alerta.
//   - siliconflow: GET api.siliconflow.com/v1/user/info sigue en
//     docs pero hay reportes de retirada con 410; degrada solo.
//   - resto de gateways: sonda genérica one-api
//     (/v1/dashboard/billing/subscription + /usage) y new-api
//     (/api/usage/token/) sobre el origen de la propia key; si
//     ninguno responde con forma conocida, desconocido. Solo se
//     sondea desde el Panel; el router usa el resultado cacheado.
//   - groq/google/naga/mistral/nvidia/cloudflare/kilo/requesty/
//     routeway/llm7/jamai/modelscope y demás sin endpoint usable
//     con la key guardada: headers de respuesta cuando existan
//     y/o estimación local etiquetada, nunca un dato inventado.

// ProviderQuotaReading es la lectura normalizada de cuota de una
// key, lista para la card del Panel y para el skip del router.
type ProviderQuotaReading struct {
	Known         bool   // hay dato del provider (o de sus headers)
	NotApplicable bool   // el provider dice que no aplica (sin plan/scope)
	Exhausted     bool   // agotado según el provider
	Scope         string // all|paid|free: qué rutas bloquea Exhausted
	Pct           *int   // % usado si se conoce denominador
	Value         string // valor principal de la card
	Detail        string
	Hint          string
	Source        string // etiqueta de fuente: real, headers, sonda...
	ResetAt       time.Time
	Err           string // lectura fallida: desconocido, no bloquea
	Transient     bool   // fallo de red/timeout: no es agotado ni alerta inmediata
	AuthError     bool   // 401/403 real
	Failures      int    // lecturas transitorias seguidas
}

// BlockedFor aplica la lectura a un modelo concreto.
func (r ProviderQuotaReading) BlockedFor(modelID string) bool {
	if !r.Known || !r.Exhausted {
		return false
	}
	free := strings.HasSuffix(strings.ToLower(modelID), ":free") ||
		strings.HasSuffix(strings.ToLower(modelID), "-free")
	switch r.Scope {
	case "free":
		return free
	case "paid":
		return !free
	default:
		return true
	}
}

func pctPtr(v int) *int {
	if v < 0 {
		v = 0
	}
	if v > 100 {
		v = 100
	}
	return &v
}

func moneyUSD(v float64) string {
	if v != 0 && v < 0.01 && v > -0.01 {
		return fmt.Sprintf("$%.4f", v)
	}
	return fmt.Sprintf("$%.2f", v)
}

// quotaURL resuelve el endpoint de un lector: override de tests
// (Service.QuotaURLs) o el real.
func (s *Service) quotaURL(platform, real string) string {
	if s.QuotaURLs != nil {
		if u := strings.TrimSpace(s.QuotaURLs[platform]); u != "" {
			return u
		}
	}
	return real
}

// CuratedQuotaPlatforms son las plataformas con lector curado.
func CuratedQuotaPlatform(platform string) bool {
	switch platform {
	case "openrouter", "ollama", "pollinations", "huggingface",
		"aihorde", "orcarouter", "zhipu", "opencode", "siliconflow":
		return true
	}
	return false
}

// ProviderQuotaFor lee la cuota de una key: lector curado si lo
// hay; si no, última observación de headers; si tampoco, sonda
// genérica one-api/new-api (solo con probe=true, desde el Panel;
// el router pasa probe=false y usa solo lo ya cacheado).
func (s *Service) ProviderQuotaFor(ctx context.Context, key Key, probe bool) ProviderQuotaReading {
	reading := s.providerQuotaForOnce(ctx, key, probe)
	if !reading.Known && reading.Err != "" {
		reading.AuthError = IsAuthErrorText(reading.Err)
		reading.Transient = IsTransientErrorText(reading.Err) && !reading.AuthError
		reading.Failures = QuotaFailuresFor(key.Platform, key.ID)
	}
	return reading
}

func (s *Service) providerQuotaForOnce(ctx context.Context, key Key, probe bool) ProviderQuotaReading {
	switch key.Platform {
	case "openrouter":
		return s.openRouterQuota(ctx, key)
	case "ollama":
		return s.ollamaQuota(ctx, key)
	case "pollinations":
		return s.pollinationsQuota(ctx, key)
	case "huggingface":
		return s.huggingFaceQuota(ctx, key)
	case "aihorde":
		return s.aiHordeQuota(ctx, key)
	case "orcarouter":
		return s.orcaRouterQuota(ctx, key)
	case "zhipu":
		return s.zhipuQuota(ctx, key)
	case "opencode":
		return s.openCodeQuota(ctx, key)
	case "siliconflow":
		return s.siliconFlowQuota(ctx, key)
	}
	if obs, ok := LatestRateLimitObservation(key.Platform, key.ID); ok {
		return obs.Reading(s.now())
	}
	if reading, ok := s.genericQuotaCached(key); ok {
		return reading
	}
	if probe && !platformNoGenericProbe(key.Platform) {
		return s.genericQuotaProbe(ctx, key)
	}
	return ProviderQuotaReading{Source: "sin endpoint"}
}

func unknownReading(source, errText string) ProviderQuotaReading {
	return ProviderQuotaReading{Source: source, Err: errText, Value: "sin datos",
		Transient: IsTransientErrorText(errText) && !IsAuthErrorText(errText),
		AuthError: IsAuthErrorText(errText)}
}

// --- OpenRouter: GET /api/v1/key (misma forma que Numes) ---

func (s *Service) openRouterQuota(ctx context.Context, key Key) ProviderQuotaReading {
	var info NumesKeyInfo
	url := s.quotaURL("openrouter", "https://openrouter.ai/api/v1/key")
	if errText := s.fetchQuotaJSON(ctx, "openrouter", url, key, &info); errText != "" {
		return unknownReading("real · /key", errText)
	}
	d := info.Data
	parts := []string{
		"hoy " + moneyUSD(d.UsageDaily),
		"semana " + moneyUSD(d.UsageWeekly),
		"mes " + moneyUSD(d.UsageMonthly),
		"total " + moneyUSD(d.Usage),
	}
	r := ProviderQuotaReading{Known: true, Source: "real · /key",
		Value: "sin límite", Hint: "hoy " + moneyUSD(d.UsageDaily)}
	if d.Disabled {
		r.Exhausted, r.Scope, r.Value = true, "all", "deshabilitada"
	} else if d.Limit != nil && *d.Limit > 0 && d.LimitRemaining != nil {
		pct := int((*d.Limit - *d.LimitRemaining) * 100 / *d.Limit)
		r.Pct = pctPtr(pct)
		r.Value = fmt.Sprintf("%d%%", *r.Pct)
		reset := ""
		if d.LimitReset != nil && *d.LimitReset != "" {
			reset = " (" + *d.LimitReset + ")"
		}
		parts = append([]string{fmt.Sprintf("límite %s%s, quedan %s",
			moneyUSD(*d.Limit), reset, moneyUSD(*d.LimitRemaining))}, parts...)
		if *d.LimitRemaining <= 0 {
			// Como Numes: las rutas :free cuestan cero y siguen.
			r.Exhausted, r.Scope, r.Value = true, "paid", "límite agotado"
		}
	}
	r.Detail = strings.Join(parts, " · ")
	return r
}

// --- Ollama Cloud: GET /api/balance ---

type ollamaBalance struct {
	Included *struct {
		BalanceUSD   *float64 `json:"balance_usd"`
		AllowanceUSD *float64 `json:"allowance_usd"`
		Period       *struct {
			From  string `json:"from"`
			Until string `json:"until"`
		} `json:"period"`
		Session *ollamaWindow `json:"session"`
		Weekly  *ollamaWindow `json:"weekly"`
	} `json:"included"`
	Purchased *struct {
		BalanceUSD *float64 `json:"balance_usd"`
	} `json:"purchased"`
}

type ollamaWindow struct {
	RemainingPercent *float64 `json:"remaining_percent"`
	ResetsAt         string   `json:"resets_at"`
}

func (s *Service) ollamaQuota(ctx context.Context, key Key) ProviderQuotaReading {
	var bal ollamaBalance
	url := s.quotaURL("ollama", "https://ollama.com/api/balance")
	if errText := s.fetchQuotaJSON(ctx, "ollama", url, key, &bal); errText != "" {
		return unknownReading("real · /api/balance", errText)
	}
	r := ProviderQuotaReading{Known: true, Source: "real · /api/balance", Scope: "all"}
	var parts []string
	purchased := 0.0
	if bal.Purchased != nil && bal.Purchased.BalanceUSD != nil {
		purchased = *bal.Purchased.BalanceUSD
		parts = append(parts, "comprado "+moneyUSD(purchased))
	}
	if bal.Included != nil && bal.Included.BalanceUSD != nil {
		included := *bal.Included.BalanceUSD
		parts = append([]string{"incluido " + moneyUSD(included)}, parts...)
		if bal.Included.AllowanceUSD != nil && *bal.Included.AllowanceUSD > 0 {
			used := *bal.Included.AllowanceUSD - included
			r.Pct = pctPtr(int(used * 100 / *bal.Included.AllowanceUSD))
			r.Value = fmt.Sprintf("%d%%", *r.Pct)
			parts = append(parts, "concesión "+moneyUSD(*bal.Included.AllowanceUSD))
		} else {
			r.Value = moneyUSD(included + purchased)
		}
		if bal.Included.Period != nil && bal.Included.Period.Until != "" {
			if t, err := time.Parse(time.RFC3339, bal.Included.Period.Until); err == nil {
				r.ResetAt = t
				parts = append(parts, "periodo hasta "+t.Format("2006-01-02"))
			}
		}
		r.Hint = "quedan " + moneyUSD(included+purchased)
		if included+purchased <= 0 {
			r.Exhausted, r.Value = true, "sin saldo"
		}
		r.Detail = strings.Join(parts, " · ")
		return r
	}
	// Forma legacy: ventanas session/weekly en % restante.
	worst := -1
	for _, w := range []struct {
		name string
		win  *ollamaWindow
	}{{"sesión", windowOf(bal, true)}, {"semana", windowOf(bal, false)}} {
		if w.win == nil || w.win.RemainingPercent == nil {
			continue
		}
		used := int(100 - *w.win.RemainingPercent)
		if used > worst {
			worst = used
		}
		part := fmt.Sprintf("%s %d%% usado", w.name, used)
		if t, err := time.Parse(time.RFC3339, w.win.ResetsAt); err == nil {
			part += ", se reinicia " + FormatCountdown(s.now(), t)
			if r.ResetAt.IsZero() || t.Before(r.ResetAt) {
				r.ResetAt = t
			}
		}
		parts = append(parts, part)
		if *w.win.RemainingPercent <= 0 && purchased <= 0 {
			r.Exhausted = true
		}
	}
	if worst < 0 {
		return unknownReading("real · /api/balance", "ollama cuota: la respuesta no trae saldo ni ventanas")
	}
	r.Pct = pctPtr(worst)
	r.Value = fmt.Sprintf("%d%%", worst)
	if r.Exhausted {
		r.Value = "agotado"
	}
	r.Detail = strings.Join(parts, " · ")
	return r
}

func windowOf(bal ollamaBalance, session bool) *ollamaWindow {
	if bal.Included == nil {
		return nil
	}
	if session {
		return bal.Included.Session
	}
	return bal.Included.Weekly
}

// --- Pollinations: GET /account/balance ---

func (s *Service) pollinationsQuota(ctx context.Context, key Key) ProviderQuotaReading {
	var doc struct {
		Balance        *float64 `json:"balance"`
		AccountBalance *struct {
			Total *float64 `json:"total"`
			Tier  string   `json:"tier"`
		} `json:"accountBalance"`
	}
	url := s.quotaURL("pollinations", "https://gen.pollinations.ai/account/balance")
	if errText := s.fetchQuotaJSON(ctx, "pollinations", url, key, &doc); errText != "" {
		// Sin scope account:usage y sin budget en la key, el
		// endpoint rechaza: desconocido, no es key rota.
		return unknownReading("real · /account/balance", errText)
	}
	balance := doc.Balance
	detail := "saldo de la key/cuenta en pollen (USD)"
	if doc.AccountBalance != nil && doc.AccountBalance.Total != nil {
		balance = doc.AccountBalance.Total
		if doc.AccountBalance.Tier != "" {
			detail += " · tier " + doc.AccountBalance.Tier
		}
	}
	if balance == nil {
		return unknownReading("real · /account/balance", "pollinations cuota: la respuesta no trae balance")
	}
	r := ProviderQuotaReading{Known: true, Source: "real · /account/balance",
		Scope: "all", Value: moneyUSD(*balance), Hint: "quedan " + moneyUSD(*balance),
		Detail: detail}
	if *balance <= 0 {
		r.Exhausted, r.Value = true, "sin saldo"
	}
	return r
}

// --- HuggingFace: GET /api/settings/billing/credits ---

func (s *Service) huggingFaceQuota(ctx context.Context, key Key) ProviderQuotaReading {
	var doc map[string]any
	url := s.quotaURL("huggingface", "https://huggingface.co/api/settings/billing/credits")
	if errText := s.fetchQuotaJSON(ctx, "huggingface", url, key, &doc); errText != "" {
		return unknownReading("real · billing/credits", errText)
	}
	balance, ok := firstNumber(doc, "balance_usd", "balance", "credits_usd", "credits", "total_balance")
	if !ok {
		if nested, isMap := doc["balances"].(map[string]any); isMap {
			balance, ok = firstNumber(nested, "total", "balance_usd", "balance")
		}
	}
	if !ok {
		return unknownReading("real · billing/credits", "huggingface cuota: la respuesta no trae saldo conocido")
	}
	r := ProviderQuotaReading{Known: true, Source: "real · billing/credits",
		Scope: "all", Value: moneyUSD(balance), Hint: "quedan " + moneyUSD(balance),
		Detail: "créditos de billing de la cuenta"}
	if mode, isStr := doc["billing_mode"].(string); isStr && mode != "" {
		r.Detail += " · modo " + mode
	}
	if balance <= 0 {
		r.Exhausted, r.Value = true, "sin créditos"
	}
	return r
}

func firstNumber(doc map[string]any, keys ...string) (float64, bool) {
	for _, k := range keys {
		switch v := doc[k].(type) {
		case float64:
			return v, true
		case string:
			if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
				return f, true
			}
		}
	}
	return 0, false
}

// --- AI Horde: GET /api/v2/find_user (header apikey) ---

func (s *Service) aiHordeQuota(ctx context.Context, key Key) ProviderQuotaReading {
	var doc struct {
		Kudos       *float64 `json:"kudos"`
		Concurrency *int64   `json:"concurrency"`
		Usage       *struct {
			Tokens   *int64 `json:"tokens"`
			Requests *int64 `json:"requests"`
		} `json:"usage"`
	}
	url := s.quotaURL("aihorde", "https://aihorde.net/api/v2/find_user")
	if errText := s.fetchQuotaJSONAuth(ctx, "aihorde", url, key, "apikey", &doc); errText != "" {
		return unknownReading("real · find_user", errText)
	}
	if doc.Kudos == nil {
		return unknownReading("real · find_user", "aihorde cuota: la respuesta no trae kudos")
	}
	// Kudos es prioridad, no saldo: nunca bloquea (el anónimo
	// también sirve, solo más lento).
	r := ProviderQuotaReading{Known: true, Source: "real · find_user",
		Value:  fmt.Sprintf("%.0f kudos", *doc.Kudos),
		Hint:   "prioridad, no saldo",
		Detail: "kudos de prioridad; no bloquea el routing"}
	if doc.Usage != nil && doc.Usage.Requests != nil {
		r.Detail += fmt.Sprintf(" · %d peticiones históricas", *doc.Usage.Requests)
	}
	return r
}

// --- OrcaRouter: GET /v1/tools/balance ---

func (s *Service) orcaRouterQuota(ctx context.Context, key Key) ProviderQuotaReading {
	var doc struct {
		WalletUSD      *float64 `json:"wallet_usd"`
		SpendableUSD   *float64 `json:"spendable_usd"`
		AgentMonthLeft *float64 `json:"agent_month_left_usd"`
		RunLeftUSD     *float64 `json:"run_left_usd"`
	}
	url := s.quotaURL("orcarouter", "https://api.orcarouter.ai/v1/tools/balance")
	if errText := s.fetchQuotaJSON(ctx, "orcarouter", url, key, &doc); errText != "" {
		return unknownReading("real · tools/balance", errText)
	}
	spendable := doc.SpendableUSD
	if spendable == nil {
		spendable = doc.WalletUSD
	}
	if spendable == nil {
		return unknownReading("real · tools/balance", "orcarouter cuota: la respuesta no trae spendable_usd")
	}
	parts := []string{"gastable " + moneyUSD(*spendable)}
	if doc.WalletUSD != nil {
		parts = append(parts, "wallet "+moneyUSD(*doc.WalletUSD))
	}
	if doc.AgentMonthLeft != nil {
		parts = append(parts, "mes agente quedan "+moneyUSD(*doc.AgentMonthLeft))
	}
	r := ProviderQuotaReading{Known: true, Source: "real · tools/balance",
		Scope: "all", Value: moneyUSD(*spendable), Hint: "quedan " + moneyUSD(*spendable),
		Detail: strings.Join(parts, " · ")}
	if *spendable <= 0 {
		r.Exhausted, r.Value = true, "sin saldo"
	}
	return r
}

// --- Zhipu GLM coding plan: monitor quota/limit ---

func (s *Service) zhipuQuota(ctx context.Context, key Key) ProviderQuotaReading {
	var doc struct {
		Success *bool  `json:"success"`
		Code    *int   `json:"code"`
		Msg     string `json:"msg"`
		Data    *struct {
			Limits []struct {
				Type          string   `json:"type"`
				Unit          int      `json:"unit"`
				Percentage    *float64 `json:"percentage"`
				CurrentValue  *float64 `json:"currentValue"`
				Usage         *float64 `json:"usage"`
				Remaining     *float64 `json:"remaining"`
				NextResetTime *int64   `json:"nextResetTime"`
			} `json:"limits"`
		} `json:"data"`
	}
	url := s.quotaURL("zhipu", "https://open.bigmodel.cn/api/monitor/usage/quota/limit")
	if errText := s.fetchQuotaJSON(ctx, "zhipu", url, key, &doc); errText != "" {
		return unknownReading("real · monitor quota", errText)
	}
	if (doc.Success != nil && !*doc.Success) || doc.Data == nil || len(doc.Data.Limits) == 0 {
		// Cuenta sin coding plan: error de negocio con HTTP 200.
		return ProviderQuotaReading{NotApplicable: true, Source: "real · monitor quota",
			Value: "sin plan", Detail: "la cuenta no tiene coding plan de GLM; la cuota de la API normal no se expone"}
	}
	r := ProviderQuotaReading{Known: true, Source: "real · monitor quota", Scope: "all"}
	worst := -1
	var parts []string
	for _, lim := range doc.Data.Limits {
		name := "ventana"
		switch lim.Unit {
		case 3:
			name = "5 h"
		case 6:
			name = "semana"
		}
		pct := -1
		if lim.Percentage != nil {
			pct = int(*lim.Percentage)
		} else if lim.Usage != nil && *lim.Usage > 0 && lim.CurrentValue != nil {
			pct = int(*lim.CurrentValue * 100 / *lim.Usage)
		}
		if pct > worst {
			worst = pct
		}
		part := name
		if pct >= 0 {
			part += fmt.Sprintf(" %d%% usado", pct)
		}
		if lim.NextResetTime != nil && *lim.NextResetTime > 0 {
			reset := time.UnixMilli(*lim.NextResetTime).UTC()
			part += ", se reinicia " + FormatCountdown(s.now(), reset)
			if r.ResetAt.IsZero() || reset.Before(r.ResetAt) {
				r.ResetAt = reset
			}
		}
		parts = append(parts, part)
		if pct >= 100 {
			r.Exhausted = true
		}
	}
	if worst >= 0 {
		r.Pct = pctPtr(worst)
		r.Value = fmt.Sprintf("%d%%", worst)
	} else {
		r.Value = "con plan"
	}
	if r.Exhausted {
		r.Value = "agotado"
	}
	r.Detail = strings.Join(parts, " · ")
	return r
}

// --- OpenCode Go: GET /zen/go/v1/usage (403 sin suscripción) ---

func (s *Service) openCodeQuota(ctx context.Context, key Key) ProviderQuotaReading {
	var doc map[string]any
	url := s.quotaURL("opencode", "https://opencode.ai/zen/go/v1/usage")
	if errText := s.fetchQuotaJSON(ctx, "opencode", url, key, &doc); errText != "" {
		if strings.Contains(errText, "HTTP 403") || strings.Contains(errText, "HTTP 404") {
			return ProviderQuotaReading{NotApplicable: true, Source: "real · zen/go usage",
				Value: "sin Go", Detail: "OpenCode Zen no expone balance con API key; la cuota Go solo existe con suscripción Go"}
		}
		return unknownReading("real · zen/go usage", errText)
	}
	r := ProviderQuotaReading{Known: true, Source: "real · zen/go usage", Scope: "all"}
	worst := -1
	var parts []string
	for _, name := range []string{"rolling", "weekly", "monthly", "five_hour", "session"} {
		win, ok := doc[name].(map[string]any)
		if !ok {
			continue
		}
		pctF, ok := firstNumber(win, "used_percent", "usage_percent", "percent_used", "percent", "used_pct")
		if !ok {
			if rem, okRem := firstNumber(win, "remaining_percent", "remaining_pct"); okRem {
				pctF, ok = 100-rem, true
			}
		}
		if !ok {
			continue
		}
		pct := int(pctF)
		if pct > worst {
			worst = pct
		}
		label := map[string]string{"rolling": "ventana móvil", "weekly": "semana",
			"monthly": "mes", "five_hour": "5 h", "session": "sesión"}[name]
		part := fmt.Sprintf("%s %d%% usado", label, pct)
		for _, rk := range []string{"resets_at", "reset_at", "next_reset"} {
			if raw, isStr := win[rk].(string); isStr {
				if t, err := time.Parse(time.RFC3339, raw); err == nil {
					part += ", se reinicia " + FormatCountdown(s.now(), t)
					if r.ResetAt.IsZero() || t.Before(r.ResetAt) {
						r.ResetAt = t
					}
				}
				break
			}
		}
		parts = append(parts, part)
		if pct >= 100 {
			r.Exhausted = true
		}
	}
	if worst < 0 {
		return unknownReading("real · zen/go usage", "opencode cuota: la respuesta no trae ventanas conocidas")
	}
	r.Pct = pctPtr(worst)
	r.Value = fmt.Sprintf("%d%%", worst)
	if r.Exhausted {
		r.Value = "agotado"
	}
	r.Detail = strings.Join(parts, " · ")
	return r
}

// --- SiliconFlow: GET /v1/user/info (puede dar 410) ---

func (s *Service) siliconFlowQuota(ctx context.Context, key Key) ProviderQuotaReading {
	var doc struct {
		Data *struct {
			Balance       json.RawMessage `json:"balance"`
			ChargeBalance json.RawMessage `json:"chargeBalance"`
			TotalBalance  json.RawMessage `json:"totalBalance"`
			Status        string          `json:"status"`
		} `json:"data"`
	}
	url := s.quotaURL("siliconflow", "https://api.siliconflow.com/v1/user/info")
	if errText := s.fetchQuotaJSON(ctx, "siliconflow", url, key, &doc); errText != "" {
		return unknownReading("real · user/info", errText)
	}
	if doc.Data == nil {
		return unknownReading("real · user/info", "siliconflow cuota: la respuesta no trae data")
	}
	total, ok := rawNumber(doc.Data.TotalBalance)
	if !ok {
		total, ok = rawNumber(doc.Data.Balance)
	}
	if !ok {
		return unknownReading("real · user/info", "siliconflow cuota: la respuesta no trae saldo")
	}
	r := ProviderQuotaReading{Known: true, Source: "real · user/info", Scope: "all",
		Value: moneyUSD(total), Hint: "quedan " + moneyUSD(total),
		Detail: "saldo total de la cuenta"}
	if charge, ok := rawNumber(doc.Data.ChargeBalance); ok {
		r.Detail += " · recargado " + moneyUSD(charge)
	}
	if total <= 0 {
		r.Exhausted, r.Value = true, "sin saldo"
	}
	return r
}

func rawNumber(raw json.RawMessage) (float64, bool) {
	if len(raw) == 0 {
		return 0, false
	}
	var f float64
	if json.Unmarshal(raw, &f) == nil {
		return f, true
	}
	var str string
	if json.Unmarshal(raw, &str) == nil {
		if v, err := strconv.ParseFloat(strings.TrimSpace(str), 64); err == nil {
			return v, true
		}
	}
	return 0, false
}

// platformNoGenericProbe: providers con API propia donde la
// sonda one-api/new-api no tiene sentido (ya se sabe que no hay
// saldo con la key guardada, o el saldo va por otro lector).
// La sonda queda para gateways pequeños y custom.
func platformNoGenericProbe(platform string) bool {
	switch platform {
	case "groq", "cerebras", "nvidia", "mistral", "cohere", "google",
		"cloudflare", "kilo", "llm7", "requesty", "routeway", "openai",
		"reka", "sealion", "typhoon", "ovh", "qianfan", "volcengine",
		"longcat", "xfyun", "jamai", "modelscope", "naga", "tokenharbor",
		"xkiro", "numes", "commandcode":
		return true
	}
	return false
}

// --- Sonda genérica one-api / new-api ---

const genericQuotaTTL = 5 * time.Minute

var genericQuotaCache = struct {
	sync.Mutex
	entries map[string]genericQuotaEntry
}{entries: map[string]genericQuotaEntry{}}

type genericQuotaEntry struct {
	reading ProviderQuotaReading
	at      time.Time
}

func genericCacheKey(key Key) string {
	base := ""
	if key.BaseURL != nil {
		base = *key.BaseURL
	}
	return key.Platform + "|" + fmt.Sprint(key.ID) + "|" + base
}

func (s *Service) genericQuotaCached(key Key) (ProviderQuotaReading, bool) {
	genericQuotaCache.Lock()
	defer genericQuotaCache.Unlock()
	entry, ok := genericQuotaCache.entries[genericCacheKey(key)]
	if !ok || s.now().Sub(entry.at) >= genericQuotaTTL {
		return ProviderQuotaReading{}, false
	}
	return entry.reading, true
}

// genericBaseURL: origen de chat de la key (base_url propio o el
// registrado), sin plantillas {account} ni vacío.
func genericBaseURL(key Key) string {
	base := ""
	if key.BaseURL != nil {
		base = strings.TrimSpace(*key.BaseURL)
	}
	if base == "" {
		if p, ok := Platforms[key.Platform]; ok {
			base = p.BaseURL
		}
	}
	base = strings.TrimRight(base, "/")
	if base == "" || strings.Contains(base, "{") {
		return ""
	}
	return base
}

func originOf(base string) string {
	u, err := url.Parse(base)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// genericQuotaProbe prueba, sobre el origen de la propia key, los
// endpoints estándar de saldo de la familia one-api/new-api con
// la key de inferencia. Forma no reconocida = desconocido.
func (s *Service) genericQuotaProbe(ctx context.Context, key Key) ProviderQuotaReading {
	base := genericBaseURL(key)
	if base == "" {
		return ProviderQuotaReading{Source: "sin endpoint", Value: "sin datos"}
	}
	if override := s.quotaURL(key.Platform, ""); override != "" {
		base = strings.TrimRight(override, "/")
	}
	reading := ProviderQuotaReading{Source: "sonda one-api/new-api", Value: "sin datos",
		Err: "el gateway no expone saldo conocido con esta key"}
	// one-api: subscription trae hard_limit_usd (total) y usage
	// el gasto en centavos; restante = total - gasto/100.
	var sub struct {
		HardLimitUSD *float64 `json:"hard_limit_usd"`
	}
	if errText := s.fetchQuotaJSONTTL(ctx, key.Platform, base+"/dashboard/billing/subscription", key, genericQuotaTTL, &sub); errText == "" && sub.HardLimitUSD != nil {
		var usage struct {
			TotalUsage *float64 `json:"total_usage"`
		}
		used := 0.0
		if errText := s.fetchQuotaJSONTTL(ctx, key.Platform, base+"/dashboard/billing/usage", key, genericQuotaTTL, &usage); errText == "" && usage.TotalUsage != nil {
			used = *usage.TotalUsage / 100
		}
		remaining := *sub.HardLimitUSD - used
		reading = ProviderQuotaReading{Known: true, Source: "real · sonda one-api",
			Scope: "all", Value: moneyUSD(remaining), Hint: "quedan " + moneyUSD(remaining),
			Detail: fmt.Sprintf("saldo de la key según el gateway: total %s, usado %s",
				moneyUSD(*sub.HardLimitUSD), moneyUSD(used))}
		if *sub.HardLimitUSD > 0 {
			reading.Pct = pctPtr(int(used * 100 / *sub.HardLimitUSD))
		}
		if remaining <= 0 {
			reading.Exhausted, reading.Value = true, "sin saldo"
		}
	} else if origin := originOf(base); origin != "" {
		// new-api: /api/usage/token/ con la key; quota en unidades
		// del gateway (500000 = 1 USD por defecto).
		var doc struct {
			Success *bool `json:"success"`
			Data    *struct {
				TotalGranted   *float64 `json:"total_granted"`
				TotalUsed      *float64 `json:"total_used"`
				TotalAvailable *float64 `json:"total_available"`
				UnlimitedQuota *bool    `json:"unlimited_quota"`
				UserQuota      *float64 `json:"user_quota"`
			} `json:"data"`
		}
		if errText := s.fetchQuotaJSONTTL(ctx, key.Platform, origin+"/api/usage/token/", key, genericQuotaTTL, &doc); errText == "" &&
			doc.Data != nil && (doc.Success == nil || *doc.Success) {
			d := doc.Data
			switch {
			case d.UnlimitedQuota != nil && *d.UnlimitedQuota && d.UserQuota == nil:
				reading = ProviderQuotaReading{Known: true, Source: "real · sonda new-api",
					Value: "sin límite", Detail: "key sin límite propio en el gateway; el saldo de cuenta no se expone a la key"}
			case d.TotalAvailable != nil:
				remaining := *d.TotalAvailable / 500000
				reading = ProviderQuotaReading{Known: true, Source: "real · sonda new-api",
					Scope: "all", Value: moneyUSD(remaining), Hint: "quedan " + moneyUSD(remaining),
					Detail: "cuota restante de la key según el gateway (500000 unidades = $1)"}
				if d.TotalGranted != nil && *d.TotalGranted > 0 && d.TotalUsed != nil {
					reading.Pct = pctPtr(int(*d.TotalUsed * 100 / *d.TotalGranted))
				}
				if remaining <= 0 {
					reading.Exhausted, reading.Value = true, "sin saldo"
				}
			case d.UserQuota != nil:
				remaining := *d.UserQuota / 500000
				reading = ProviderQuotaReading{Known: true, Source: "real · sonda new-api",
					Scope: "all", Value: moneyUSD(remaining), Hint: "quedan " + moneyUSD(remaining),
					Detail: "saldo de cuenta según el gateway (500000 unidades = $1)"}
				if remaining <= 0 {
					reading.Exhausted, reading.Value = true, "sin saldo"
				}
			}
		}
	}
	genericQuotaCache.Lock()
	genericQuotaCache.entries[genericCacheKey(key)] = genericQuotaEntry{reading: reading, at: s.now()}
	genericQuotaCache.Unlock()
	return reading
}

// --- Headers rate-limit de respuestas de chat ---

// RateLimitWindow es una ventana leída de headers del provider.
type RateLimitWindow struct {
	Kind         string // requests|tokens
	Scope        string // day|minute|"" (sin declarar)
	Limit        int64
	HasLimit     bool
	Remaining    int64
	HasRemaining bool
	ResetAt      time.Time
}

// RateLimitObservation es la última foto de headers por key/modelo.
type RateLimitObservation struct {
	Platform string
	ModelID  string
	KeyID    int64
	At       time.Time
	Windows  []RateLimitWindow
}

var rateLimitObservations = struct {
	sync.Mutex
	byModel map[string]RateLimitObservation
	byKey   map[string]RateLimitObservation
}{byModel: map[string]RateLimitObservation{}, byKey: map[string]RateLimitObservation{}}

// parseRateLimitHeaders reconoce las familias documentadas:
// Groq/OpenAI x-ratelimit-limit/remaining/reset-requests|tokens,
// Cerebras con sufijo -day/-minute, Cohere ratelimit-* (reset
// epoch), Reka x-ratelimit-requests-limit/remaining/reset
// (segundos) y Anthropic anthropic-ratelimit-* (reset RFC3339).
func parseRateLimitHeaders(platform string, h http.Header, now time.Time) []RateLimitWindow {
	type spec struct {
		kind, scope, limit, remaining, reset string
	}
	specs := []spec{
		{"requests", "day", "x-ratelimit-limit-requests-day", "x-ratelimit-remaining-requests-day", "x-ratelimit-reset-requests-day"},
		{"tokens", "day", "x-ratelimit-limit-tokens-day", "x-ratelimit-remaining-tokens-day", "x-ratelimit-reset-tokens-day"},
		{"requests", "minute", "x-ratelimit-limit-requests-minute", "x-ratelimit-remaining-requests-minute", "x-ratelimit-reset-requests-minute"},
		{"tokens", "minute", "x-ratelimit-limit-tokens-minute", "x-ratelimit-remaining-tokens-minute", "x-ratelimit-reset-tokens-minute"},
		{"requests", "", "x-ratelimit-limit-requests", "x-ratelimit-remaining-requests", "x-ratelimit-reset-requests"},
		{"tokens", "", "x-ratelimit-limit-tokens", "x-ratelimit-remaining-tokens", "x-ratelimit-reset-tokens"},
		{"requests", "", "ratelimit-limit-requests", "ratelimit-remaining-requests", "ratelimit-reset-requests"},
		{"tokens", "", "ratelimit-limit-tokens", "ratelimit-remaining-tokens", "ratelimit-reset-tokens"},
		{"requests", "day", "x-ratelimit-requests-limit", "x-ratelimit-requests-remaining", "x-ratelimit-requests-reset"},
		{"requests", "", "anthropic-ratelimit-requests-limit", "anthropic-ratelimit-requests-remaining", "anthropic-ratelimit-requests-reset"},
		{"tokens", "", "anthropic-ratelimit-tokens-limit", "anthropic-ratelimit-tokens-remaining", "anthropic-ratelimit-tokens-reset"},
	}
	var out []RateLimitWindow
	seen := map[string]bool{}
	for _, sp := range specs {
		limitRaw, remRaw := h.Get(sp.limit), h.Get(sp.remaining)
		if limitRaw == "" && remRaw == "" {
			continue
		}
		scope := sp.scope
		if platform == "groq" && scope == "" {
			// Docs Groq: requests = RPD, tokens = TPM.
			if sp.kind == "requests" {
				scope = "day"
			} else {
				scope = "minute"
			}
		}
		id := sp.kind + "|" + scope
		if seen[id] {
			continue
		}
		seen[id] = true
		w := RateLimitWindow{Kind: sp.kind, Scope: scope}
		if v, err := strconv.ParseInt(strings.TrimSpace(limitRaw), 10, 64); err == nil {
			w.Limit, w.HasLimit = v, true
		}
		if v, err := strconv.ParseInt(strings.TrimSpace(remRaw), 10, 64); err == nil {
			w.Remaining, w.HasRemaining = v, true
		}
		w.ResetAt = parseResetValue(h.Get(sp.reset), now)
		if w.HasLimit || w.HasRemaining {
			out = append(out, w)
		}
	}
	return out
}

// parseResetValue acepta duración Go ("2m59.56s", Groq),
// segundos, epoch s/ms (Cohere) y RFC3339 (Anthropic).
func parseResetValue(raw string, now time.Time) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t
	}
	if d, err := time.ParseDuration(raw); err == nil && d > 0 {
		return now.Add(d)
	}
	if f, err := strconv.ParseFloat(raw, 64); err == nil && f > 0 {
		switch {
		case f > 1e12:
			return time.UnixMilli(int64(f)).UTC()
		case f > 1e9:
			return time.Unix(int64(f), 0).UTC()
		default:
			return now.Add(time.Duration(f * float64(time.Second)))
		}
	}
	return time.Time{}
}

// RecordRateLimitHeaders guarda la observación en memoria y la
// persiste (provider_quota_state/observations del original, sin
// tablas nuevas) como mucho una vez por minuto y key/modelo.
func (s *Service) RecordRateLimitHeaders(ctx context.Context, model Model, key Key, h http.Header, status int) {
	windows := parseRateLimitHeaders(model.Platform, h, s.now())
	if len(windows) == 0 {
		return
	}
	obs := RateLimitObservation{Platform: model.Platform, ModelID: model.ModelID,
		KeyID: key.ID, At: s.now(), Windows: windows}
	modelKey := model.Platform + "|" + fmt.Sprint(key.ID) + "|" + model.ModelID
	keyKey := model.Platform + "|" + fmt.Sprint(key.ID)
	rateLimitObservations.Lock()
	prev, hadPrev := rateLimitObservations.byModel[modelKey]
	rateLimitObservations.byModel[modelKey] = obs
	rateLimitObservations.byKey[keyKey] = obs
	rateLimitObservations.Unlock()
	if hadPrev && obs.At.Sub(prev.At) < time.Minute && !obs.exhaustedWindow() {
		return
	}
	if store, ok := s.Store.(interface {
		RecordQuotaObservation(ctx context.Context, obs RateLimitObservation, status int)
	}); ok {
		store.RecordQuotaObservation(ctx, obs, status)
	}
}

func (o RateLimitObservation) exhaustedWindow() bool {
	for _, w := range o.Windows {
		if w.HasRemaining && w.Remaining <= 0 {
			return true
		}
	}
	return false
}

// LatestRateLimitObservation devuelve la última foto por key.
func LatestRateLimitObservation(platform string, keyID int64) (RateLimitObservation, bool) {
	rateLimitObservations.Lock()
	defer rateLimitObservations.Unlock()
	obs, ok := rateLimitObservations.byKey[platform+"|"+fmt.Sprint(keyID)]
	return obs, ok
}

// Reading convierte la observación en lectura de card.
func (o RateLimitObservation) Reading(now time.Time) ProviderQuotaReading {
	r := ProviderQuotaReading{Known: true, Source: "headers del provider", Scope: "all"}
	worst := -1
	var parts []string
	for _, w := range o.Windows {
		name := "peticiones"
		if w.Kind == "tokens" {
			name = "tokens"
		}
		switch w.Scope {
		case "day":
			name += "/día"
		case "minute":
			name += "/min"
		}
		part := name
		if w.HasRemaining && w.HasLimit && w.Limit > 0 {
			part += fmt.Sprintf(" quedan %d/%d", w.Remaining, w.Limit)
			pct := int((w.Limit - w.Remaining) * 100 / w.Limit)
			if pct > worst {
				worst = pct
			}
		} else if w.HasRemaining {
			part += fmt.Sprintf(" quedan %d", w.Remaining)
		}
		if !w.ResetAt.IsZero() && w.ResetAt.After(now) {
			part += ", se reinicia " + FormatCountdown(now, w.ResetAt)
			if r.ResetAt.IsZero() || w.ResetAt.Before(r.ResetAt) {
				r.ResetAt = w.ResetAt
			}
		}
		parts = append(parts, part)
		if w.HasRemaining && w.Remaining <= 0 &&
			(w.ResetAt.IsZero() && now.Sub(o.At) < time.Minute || w.ResetAt.After(now)) {
			r.Exhausted = true
		}
	}
	age := now.Sub(o.At).Round(time.Second)
	parts = append(parts, fmt.Sprintf("visto hace %s en %s", age, o.ModelID))
	r.Detail = strings.Join(parts, " · ")
	if worst >= 0 {
		r.Pct = pctPtr(worst)
		r.Value = fmt.Sprintf("%d%%", worst)
	} else {
		r.Value = "con datos"
	}
	if r.Exhausted {
		r.Value = "agotado"
	}
	return r
}

// headersBlocked: skip del router solo con observación fresca
// (10 min), remaining 0 y reset futuro conocido (o sin reset y
// observación de hace menos de un minuto). Headers viejos nunca
// bloquean.
func headersBlocked(platform, modelID string, keyID int64, now time.Time) (bool, string) {
	rateLimitObservations.Lock()
	obs, ok := rateLimitObservations.byModel[platform+"|"+fmt.Sprint(keyID)+"|"+modelID]
	if !ok {
		obs, ok = rateLimitObservations.byKey[platform+"|"+fmt.Sprint(keyID)]
	}
	rateLimitObservations.Unlock()
	if !ok || now.Sub(obs.At) > 10*time.Minute {
		return false, ""
	}
	for _, w := range obs.Windows {
		if !w.HasRemaining || w.Remaining > 0 {
			continue
		}
		if !w.ResetAt.IsZero() && !w.ResetAt.After(now) {
			continue
		}
		if w.ResetAt.IsZero() && now.Sub(obs.At) >= time.Minute {
			continue
		}
		name := "peticiones"
		if w.Kind == "tokens" {
			name = "tokens"
		}
		why := fmt.Sprintf("cuota de %s agotada según headers de %s", name, platform)
		if !w.ResetAt.IsZero() {
			why += "; se reinicia " + FormatCountdown(now, w.ResetAt)
		}
		return true, why
	}
	return false, ""
}

// --- Aprendizaje de 429 de Google ---

// GoogleQuotaLearned es lo que un 429 real de Google enseñó:
// qué cuota se agotó y hasta cuándo, según quotaId/retryDelay
// del propio error. Google no expone endpoint de cuota (§42),
// así que esta es la señal real disponible.
type GoogleQuotaLearned struct {
	KeyID   int64
	ModelID string
	QuotaID string
	PerDay  bool
	Until   time.Time
	At      time.Time
}

var googleLearned = struct {
	sync.Mutex
	entries map[string]GoogleQuotaLearned
}{entries: map[string]GoogleQuotaLearned{}}

// parseGoogleQuotaError extrae quotaId/quotaMetric y retryDelay
// de un cuerpo de error de Gemini (details de google.rpc).
func parseGoogleQuotaError(body []byte) (quotaID string, perDay bool, retryDelay time.Duration, ok bool) {
	var doc struct {
		Error struct {
			Details []struct {
				RetryDelay string `json:"retryDelay"`
				Violations []struct {
					QuotaMetric string `json:"quotaMetric"`
					QuotaID     string `json:"quotaId"`
				} `json:"violations"`
			} `json:"details"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &doc) != nil {
		return "", false, 0, false
	}
	for _, d := range doc.Error.Details {
		if d.RetryDelay != "" {
			if parsed, err := time.ParseDuration(d.RetryDelay); err == nil && parsed > 0 {
				retryDelay = parsed
			}
		}
		for _, v := range d.Violations {
			if v.QuotaID != "" {
				quotaID = v.QuotaID
			} else if v.QuotaMetric != "" && quotaID == "" {
				quotaID = v.QuotaMetric
			}
		}
	}
	if quotaID == "" && retryDelay == 0 {
		return "", false, 0, false
	}
	lower := strings.ToLower(quotaID)
	perDay = strings.Contains(lower, "perday") || strings.Contains(lower, "per_day")
	return quotaID, perDay, retryDelay, true
}

// LearnGoogleQuota429 registra el aprendizaje en memoria y en
// provider_quota_state (Nivel B: tabla del original).
func (s *Service) LearnGoogleQuota429(ctx context.Context, model Model, key Key, body []byte) {
	quotaID, perDay, retryDelay, ok := parseGoogleQuotaError(body)
	if !ok {
		return
	}
	now := s.now()
	until := now.Add(time.Minute)
	switch {
	case retryDelay > 0:
		until = now.Add(retryDelay)
		if until.After(now.Add(48 * time.Hour)) {
			until = now.Add(48 * time.Hour)
		}
	case perDay:
		until = pacificMidnight(now).Add(24 * time.Hour)
	}
	learned := GoogleQuotaLearned{KeyID: key.ID, ModelID: model.ModelID,
		QuotaID: quotaID, PerDay: perDay, Until: until, At: now}
	googleLearned.Lock()
	googleLearned.entries[fmt.Sprint(key.ID)+"|"+model.ModelID] = learned
	googleLearned.Unlock()
	if store, ok := s.Store.(interface {
		RecordGoogleQuotaLearned(ctx context.Context, learned GoogleQuotaLearned)
	}); ok {
		store.RecordGoogleQuotaLearned(ctx, learned)
	}
}

// GoogleQuotaBlockedUntil consulta memoria y, si el store lo
// soporta, provider_quota_state (sobrevive reinicios).
func (s *Service) GoogleQuotaBlockedUntil(ctx context.Context, keyID int64, modelID string) (GoogleQuotaLearned, bool) {
	now := s.now()
	googleLearned.Lock()
	learned, ok := googleLearned.entries[fmt.Sprint(keyID)+"|"+modelID]
	googleLearned.Unlock()
	if ok && learned.Until.After(now) {
		return learned, true
	}
	if store, ok := s.Store.(interface {
		GoogleQuotaLearnedFor(ctx context.Context, keyID int64, modelID string) (GoogleQuotaLearned, bool)
	}); ok {
		if learned, found := store.GoogleQuotaLearnedFor(ctx, keyID, modelID); found && learned.Until.After(now) {
			return learned, true
		}
	}
	return GoogleQuotaLearned{}, false
}

// --- Skip del router ---

// providerQuotaBlocked decide el skip por cuota real para las
// plataformas no cubiertas ya en el bucle (tokenharbor/xkiro/
// numes tienen su bloque). Error de lectura = no bloquea.
func (s *Service) providerQuotaBlocked(ctx context.Context, model Model, key Key) (bool, string) {
	switch model.Platform {
	case "google":
		if learned, blocked := s.GoogleQuotaBlockedUntil(ctx, key.ID, model.ModelID); blocked {
			why := "Google confirmó cuota agotada"
			if learned.QuotaID != "" {
				why += " (" + learned.QuotaID + ")"
			}
			why += "; se reinicia " + FormatCountdown(s.now(), learned.Until)
			return true, why
		}
		return false, ""
	case "commandcode":
		// Solo credits (una lectura cacheada 60 s, compartida
		// con la card): sin créditos o ventana agotada, skip.
		base := s.commandCodeBase()
		if key.BaseURL != nil && strings.TrimSpace(*key.BaseURL) != "" {
			base = commandCodeAPIBase(*key.BaseURL)
		}
		var credits struct {
			Credits struct {
				MonthlyCredits   float64 `json:"monthlyCredits"`
				PurchasedCredits float64 `json:"purchasedCredits"`
				FreeCredits      float64 `json:"freeCredits"`
			} `json:"credits"`
			WindowLimits struct {
				Limited  bool `json:"limited"`
				FiveHour struct {
					Used    float64 `json:"used"`
					Cap     float64 `json:"cap"`
					ResetAt any     `json:"resetAt"`
				} `json:"fiveHour"`
				Weekly struct {
					Used    float64 `json:"used"`
					Cap     float64 `json:"cap"`
					ResetAt any     `json:"resetAt"`
				} `json:"weekly"`
			} `json:"windowLimits"`
		}
		if errText := s.fetchQuotaJSON(ctx, CommandCodePlatform, base+"/alpha/billing/credits", key, &credits); errText == "" {
			remaining := credits.Credits.MonthlyCredits + credits.Credits.PurchasedCredits + credits.Credits.FreeCredits
			if remaining <= 0 {
				return true, "CommandCode sin créditos según alpha/billing"
			}
			if credits.WindowLimits.Limited {
				five := credits.WindowLimits.FiveHour
				if five.Cap > 0 && five.Used >= five.Cap &&
					(ccBillingTime(five.ResetAt).IsZero() || ccBillingTime(five.ResetAt).After(s.now())) {
					return true, "ventana de 5 h de CommandCode agotada según alpha/billing"
				}
				weekly := credits.WindowLimits.Weekly
				if weekly.Cap > 0 && weekly.Used >= weekly.Cap &&
					(ccBillingTime(weekly.ResetAt).IsZero() || ccBillingTime(weekly.ResetAt).After(s.now())) {
					return true, "ventana semanal de CommandCode agotada según alpha/billing"
				}
			}
		}
		return false, ""
	}
	if CuratedQuotaPlatform(model.Platform) {
		reading := s.ProviderQuotaFor(ctx, key, false)
		if reading.BlockedFor(model.ModelID) {
			return true, "cuota agotada según " + model.Platform + " (" + reading.Source + ")"
		}
		return false, ""
	}
	// Resto: headers frescos y sonda genérica ya cacheada por el
	// Panel; el router nunca sondea en caliente.
	if blocked, why := headersBlocked(model.Platform, model.ModelID, key.ID, s.now()); blocked {
		return true, why
	}
	if reading, ok := s.genericQuotaCached(key); ok && reading.BlockedFor(model.ModelID) {
		return true, "saldo agotado según el gateway (" + reading.Source + ")"
	}
	return false, ""
}
