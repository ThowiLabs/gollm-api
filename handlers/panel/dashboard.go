package panel

import (
	"fmt"
	"strings"
	"time"

	"go.laravel.com/db"
	"go.laravel.com/web"

	"app/internal/freellmdb"
	"app/internal/llmapi"
)

// usageCard es una línea de cuota dentro de la card de su
// provider (§49): etiqueta pequeña, valor, barra y, solo si hay
// problema, el detalle. Alert, si no está vacío, sube a la zona
// de alertas del panel.
type usageCard struct {
	Label, Value, Level, Detail, Hint, Alert string
	Pct                                      *int
}

func (c usageCard) problem() bool { return c.Alert != "" || c.Level == "danger" }

// quotaUnreadCard: no poder leer la cuota por red/timeout no es
// cupo agotado ni alerta roja; solo alerta si es 401/403 real, un
// error no transitorio o el tercer fallo seguido.
func quotaUnreadCard(provider, label, detail, errText string, transient, auth bool, failures int) usageCard {
	card := usageCard{Label: label, Value: "sin datos", Level: "gray", Detail: detail}
	if transient && !auth && failures < llmapi.TransientFailureLimit {
		card.Detail = "lectura transitoria por red inestable; se reintentará y no bloquea la key · " + detail
		return card
	}
	card.Level = "danger"
	card.Alert = provider + " · " + label + ": no se pudo leer la cuota."
	return card
}

// providerQuota agrupa las líneas de cuota de un provider en una
// sola card: una por provider, no una por key.
type providerQuota struct {
	Name, Note string
	Lines      []usageCard
}

func barSVG(pct int, level string) string {
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	return fmt.Sprintf(`<svg class="bar" viewBox="0 0 100 10" preserveAspectRatio="none" role="progressbar" aria-valuemin="0" aria-valuemax="100" aria-valuenow="%d"><rect class="track" width="100" height="10" rx="5"></rect><rect class="fill-%s" width="%d" height="10" rx="5"></rect></svg>`, pct, level, pct)
}

func providerQuotaHTML(q providerQuota) string {
	if len(q.Lines) == 0 {
		return ""
	}
	// Resumen de la card: revisar si algo falla; si no, el % más
	// alto; sin % (p. ej. Numes sin límite), el valor común.
	summary, summaryLevel := "", "gray"
	maxPct := -1
	for _, c := range q.Lines {
		if c.problem() {
			summary, summaryLevel = "revisar", "danger"
		}
		if c.Pct != nil && *c.Pct > maxPct {
			maxPct = *c.Pct
		}
	}
	if summary == "" && maxPct >= 0 {
		summary = fmt.Sprintf("%d%%", maxPct)
		summaryLevel = levelForPct(maxPct)
	}
	if summary == "" {
		summary, summaryLevel = q.Lines[0].Value, q.Lines[0].Level
		for _, c := range q.Lines[1:] {
			if c.Value != summary {
				summary = fmt.Sprintf("%d claves", len(q.Lines))
				summaryLevel = "gray"
				break
			}
		}
	}
	var b strings.Builder
	b.WriteString(`<div class="card quota"><div class="usage-head"><h2>` + esc(q.Name) + `</h2><span class="usage-value v-` + summaryLevel + `">` + esc(summary) + `</span></div>`)
	if q.Note != "" {
		b.WriteString(`<p class="quota-note">` + esc(q.Note) + `</p>`)
	}
	for _, c := range q.Lines {
		b.WriteString(`<div class="qline"><div class="qline-head"><span class="qline-label">` + esc(c.Label) + `</span>`)
		if c.Hint != "" && !c.problem() {
			b.WriteString(`<span class="qline-hint">` + esc(c.Hint) + `</span>`)
		}
		b.WriteString(`<span class="qline-value v-` + c.Level + `">` + esc(c.Value) + `</span></div>`)
		if c.Pct != nil {
			b.WriteString(barSVG(*c.Pct, c.Level))
		}
		if c.problem() && c.Detail != "" {
			b.WriteString(`<p class="qline-detail">` + esc(c.Detail) + `</p>`)
		}
		b.WriteString(`</div>`)
	}
	b.WriteString(`</div>`)
	return b.String()
}

// alertsHTML pinta las alertas solo si hay alguna: sin fallos,
// el panel no lleva ninguna zona de avisos.
func alertsHTML(alerts []string) string {
	seen := map[string]bool{}
	var uniq []string
	for _, a := range alerts {
		a = strings.TrimSpace(a)
		if a != "" && !seen[a] {
			seen[a] = true
			uniq = append(uniq, a)
		}
	}
	if len(uniq) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(`<div class="alerts" role="alert">`)
	shown := uniq
	if len(shown) > 8 {
		shown = shown[:8]
	}
	for _, a := range shown {
		b.WriteString(`<p class="notice err"><i data-lucide="zap"></i> ` + esc(a) + `</p>`)
	}
	if len(uniq) > len(shown) {
		fmt.Fprintf(&b, `<p class="notice err">Y %d avisos más: revísalos en Claves API.</p>`, len(uniq)-len(shown))
	}
	b.WriteString(`</div>`)
	return b.String()
}

func tokenHarborCards(r *web.Request) []usageCard {
	keys, err := llmapi.DBStore{}.TokenHarborKeys(r)
	if err != nil {
		return nil
	}
	svc := llmapi.DBService()
	var cards []usageCard
	for _, key := range keys {
		label := key.Label
		if label == "" {
			label = fmt.Sprintf("key #%d", key.ID)
		}
		if plain, err := freellmdb.DecryptSecret(key.EncryptedKey, key.IV, key.AuthTag); err == nil {
			label += " (" + freellmdb.MaskKey(plain) + ")"
		}
		status := svc.TokenHarborAllowanceFor(r, key)
		if status.Allowance == nil {
			cards = append(cards, quotaUnreadCard("TokenHarbor", label,
				"no se pudo leer la allowance: "+status.Err, status.Err,
				status.Transient, status.AuthError, status.Failures))
			continue
		}
		a := status.Allowance
		llmapi.DBStore{}.SyncTokenHarbor(r, a.Models)
		blocked, why := a.FreeBlocked()
		value := fmt.Sprintf("%d%%", a.UsedPct)
		level := "ok"
		switch {
		case blocked || a.UsedPct >= 90:
			level = "danger"
		case a.UsedPct >= 70:
			level = "warn"
		}
		pct := a.UsedPct
		if !a.Activated && !blocked {
			value = "sin activar"
			level = "gray"
		}
		parts := []string{"cupo free 7 días"}
		if reset, ok := a.ResetTime(); ok {
			parts = append(parts, "se reinicia "+llmapi.FormatCountdown(time.Now(), reset))
		} else if !a.Activated {
			parts = append(parts, "la ventana empieza con tu primera petición free")
		}
		if len(a.Models) > 0 {
			parts = append(parts, fmt.Sprintf("%d modelos :free vigentes", len(a.Models)))
		}
		if a.OnPlan && a.PlanName != nil {
			pass := fmt.Sprintf("%s: %d%% usado", *a.PlanName, a.PlanUsedPct)
			if a.PlanExhausted {
				pass += " (agotado)"
			}
			parts = append(parts, pass)
		}
		if blocked {
			parts = append(parts, why)
		}
		card := usageCard{Label: label, Value: value, Level: level, Pct: &pct,
			Detail: strings.Join(parts, " · ")}
		if reset, ok := a.ResetTime(); ok {
			card.Hint = "se reinicia " + llmapi.FormatCountdown(time.Now(), reset)
		} else if len(a.Models) > 0 {
			card.Hint = fmt.Sprintf("%d modelos :free", len(a.Models))
		}
		switch {
		case blocked:
			card.Alert = "TokenHarbor · " + label + ": cupo free bloqueado o agotado."
		case a.Activated && a.UsedPct >= 90:
			card.Alert = fmt.Sprintf("TokenHarbor · %s: cuota al %d%%.", label, a.UsedPct)
		case a.PlanExhausted:
			card.Alert = "TokenHarbor · " + label + ": plan agotado."
		}
		cards = append(cards, card)
	}
	return cards
}

func googleCards(r *web.Request) []usageCard {
	est, err := llmapi.GoogleUsage(r, db.From(r), time.Now())
	if err != nil || est.Keys == 0 || len(est.Models) == 0 {
		return nil
	}
	pct := 0
	if est.LimitRequests > 0 {
		pct = int(est.UsedRequests * 100 / est.LimitRequests)
		if pct > 100 {
			pct = 100
		}
	}
	level := "ok"
	switch {
	case pct >= 90:
		level = "danger"
	case pct >= 70:
		level = "warn"
	}
	var parts []string
	for _, m := range est.Models {
		if left := m.RemainingRequests(); left != nil {
			parts = append(parts, fmt.Sprintf("%s %d/%d", m.DisplayName, *left, *m.RPDLimit))
		}
		if len(parts) == 4 {
			break
		}
	}
	detail := "estimación local vía GoLLM-API (Google no expone cuota por API) · quedan hoy: " +
		strings.Join(parts, " · ") +
		" · se reinicia " + llmapi.FormatCountdown(time.Now(), est.ResetAt) + " (medianoche Pacífico)"
	card := usageCard{Label: fmt.Sprintf("%d key(s)", est.Keys),
		Value: fmt.Sprintf("%d%%", pct), Level: level, Pct: &pct, Detail: detail,
		Hint: "se reinicia " + llmapi.FormatCountdown(time.Now(), est.ResetAt)}
	if pct >= 90 {
		card.Alert = fmt.Sprintf("Google AI Studio: cuota estimada al %d%% de hoy.", pct)
	}
	cards := []usageCard{card}
	// Aprendizaje de 429 reales (§58): lo que Google confirmó
	// agotado, con su quotaId y reinicio, por encima de la
	// estimación.
	for _, st := range llmapi.LearnedQuotaStates(r, db.From(r), "google", time.Now()) {
		if st.Metric != "google_429" {
			continue
		}
		detail := "Google confirmó cuota agotada"
		if st.Notes != "" {
			detail += " (" + st.Notes + ")"
		}
		if !st.ResetAt.IsZero() {
			detail += " · se reinicia " + llmapi.FormatCountdown(time.Now(), st.ResetAt)
		}
		cards = append(cards, usageCard{
			Label:  fmt.Sprintf("%s · key #%d", st.PoolKey, st.KeyID),
			Value:  "agotado",
			Level:  "danger",
			Detail: detail,
			Alert:  "Google AI Studio · " + st.PoolKey + ": cuota confirmada agotada por Google.",
		})
	}
	return cards
}

// Cards de cuota de los providers oficiales del dueño (§48):
// XKiro y Numes se leen de su API con la key guardada (cache
// 60s); Naga no expone cuota a la key de inferencia, estimación
// local como Google.
func keyLabel(key llmapi.Key) string {
	label := key.Label
	if label == "" {
		label = fmt.Sprintf("key #%d", key.ID)
	}
	if plain, err := freellmdb.DecryptSecret(key.EncryptedKey, key.IV, key.AuthTag); err == nil {
		label += " (" + freellmdb.MaskKey(plain) + ")"
	}
	return label
}

func levelForPct(pct int) string {
	switch {
	case pct >= 90:
		return "danger"
	case pct >= 70:
		return "warn"
	}
	return "ok"
}

func xkiroCards(r *web.Request) []usageCard {
	keys, err := llmapi.DBStore{}.PlatformKeys(r, "xkiro")
	if err != nil || len(keys) == 0 {
		return nil
	}
	svc := llmapi.DBService()
	var cards []usageCard
	for _, key := range keys {
		label := keyLabel(key)
		usage, errText := svc.XKiroUsageFor(r, key)
		if errText != "" || usage.FreeTokens == nil {
			detail := "no se pudo leer la cuota: " + errText
			if errText == "" {
				detail = "la respuesta no trae free_tokens"
			}
			cards = append(cards, quotaUnreadCard("XKiro", label, detail, errText,
				llmapi.IsTransientErrorText(errText) && !llmapi.IsAuthErrorText(errText),
				llmapi.IsAuthErrorText(errText), llmapi.QuotaFailuresFor("xkiro", key.ID)))
			continue
		}
		ft := usage.FreeTokens
		pct := 0
		if ft.LimitPerDay != nil && *ft.LimitPerDay > 0 && ft.UsedToday != nil {
			pct = int(*ft.UsedToday * 100 / *ft.LimitPerDay)
		}
		value := fmt.Sprintf("%d%%", pct)
		level := levelForPct(pct)
		if usage.FreeExhausted() {
			value = "agotado"
			level = "danger"
		}
		var parts []string
		if ft.UsedToday != nil && ft.LimitPerDay != nil {
			parts = append(parts, fmt.Sprintf("tokens free hoy %d/%d", *ft.UsedToday, *ft.LimitPerDay))
		}
		if ft.Remaining != nil {
			parts = append(parts, fmt.Sprintf("quedan %d", *ft.Remaining))
		}
		if ft.BonusRemaining != nil && *ft.BonusRemaining > 0 {
			parts = append(parts, fmt.Sprintf("bonus %d", *ft.BonusRemaining))
		}
		if ft.UsedThisMonth != nil && ft.LimitPerMonth != nil {
			parts = append(parts, fmt.Sprintf("mes %d/%d", *ft.UsedThisMonth, *ft.LimitPerMonth))
		}
		if usage.Wallet != nil && usage.Wallet.AvailableUSD != "" &&
			usage.Wallet.AvailableUSD != "0.000000" {
			parts = append(parts, "wallet disponible $"+usage.Wallet.AvailableUSD)
		}
		parts = append(parts, "se reinicia 00:00 UTC")
		card := usageCard{Label: label, Value: value, Level: level,
			Pct: &pct, Detail: strings.Join(parts, " · ")}
		if ft.Remaining != nil {
			card.Hint = fmt.Sprintf("quedan %d", *ft.Remaining)
		}
		switch {
		case usage.FreeExhausted():
			card.Alert = "XKiro · " + label + ": tokens free de hoy agotados."
		case pct >= 90:
			card.Alert = fmt.Sprintf("XKiro · %s: cuota al %d%% de hoy.", label, pct)
		}
		cards = append(cards, card)
	}
	return cards
}

func numesCards(r *web.Request) []usageCard {
	keys, err := llmapi.DBStore{}.PlatformKeys(r, "numes")
	if err != nil || len(keys) == 0 {
		return nil
	}
	svc := llmapi.DBService()
	var cards []usageCard
	for _, key := range keys {
		label := keyLabel(key)
		info, errText := svc.NumesKeyFor(r, key)
		if errText != "" {
			cards = append(cards, quotaUnreadCard("Numes.ai", label,
				"no se pudo leer la key: "+errText, errText,
				llmapi.IsTransientErrorText(errText) && !llmapi.IsAuthErrorText(errText),
				llmapi.IsAuthErrorText(errText), llmapi.QuotaFailuresFor("numes", key.ID)))
			continue
		}
		d := info.Data
		money := func(v float64) string {
			if d.BillingCurrency == "BTC" {
				return fmt.Sprintf("%.8f BTC", v)
			}
			return fmt.Sprintf("$%.4f", v)
		}
		parts := []string{
			"hoy " + money(d.UsageDaily),
			"semana " + money(d.UsageWeekly),
			"mes " + money(d.UsageMonthly),
			"total " + money(d.Usage),
		}
		card := usageCard{Label: label, Value: "sin límite", Level: "gray",
			Hint: "hoy " + money(d.UsageDaily)}
		if d.Disabled {
			card.Value = "deshabilitada"
			card.Level = "danger"
			card.Alert = "Numes.ai · " + label + ": key deshabilitada."
		} else if d.Limit != nil && *d.Limit > 0 && d.LimitRemaining != nil {
			pct := int((*d.Limit - *d.LimitRemaining) * 100 / *d.Limit)
			if pct < 0 {
				pct = 0
			}
			if pct > 100 {
				pct = 100
			}
			card.Value = fmt.Sprintf("%d%%", pct)
			card.Level = levelForPct(pct)
			card.Pct = &pct
			if pct >= 100 {
				card.Alert = "Numes.ai · " + label + ": límite de la key agotado."
			} else if pct >= 90 {
				card.Alert = fmt.Sprintf("Numes.ai · %s: límite al %d%%.", label, pct)
			}
			reset := ""
			if d.LimitReset != nil && *d.LimitReset != "" {
				reset = " (" + *d.LimitReset + ")"
			}
			parts = append([]string{fmt.Sprintf("límite %s%s, quedan %s",
				money(*d.Limit), reset, money(*d.LimitRemaining))}, parts...)
		}
		card.Detail = strings.Join(parts, " · ")
		cards = append(cards, card)
	}
	return cards
}

func nagaCards(r *web.Request) []usageCard {
	est, err := llmapi.NagaUsage(r, db.From(r), time.Now())
	if err != nil || est.Keys == 0 {
		return nil
	}
	pct := int(est.UsedToday * 100 / est.LimitPerDay)
	if pct > 100 {
		pct = 100
	}
	detail := fmt.Sprintf(
		"estimación local vía GoLLM-API (NagaAI solo expone saldo a provisioning key) · free compartido %d/%d hoy, %d/%d este minuto · se reinicia %s (UTC)",
		est.UsedToday, est.LimitPerDay, est.UsedMinute, est.LimitPerMinute,
		llmapi.FormatCountdown(time.Now(), est.ResetAt))
	card := usageCard{Label: fmt.Sprintf("%d key(s)", est.Keys),
		Value: fmt.Sprintf("%d%%", pct), Level: levelForPct(pct), Pct: &pct, Detail: detail,
		Hint: fmt.Sprintf("%d/%d hoy", est.UsedToday, est.LimitPerDay)}
	if pct >= 90 {
		card.Alert = fmt.Sprintf("NagaAI: cuota free estimada al %d%% de hoy.", pct)
	}
	return []usageCard{card}
}

// commandCodeCards: cuota CommandCode (§57) leída de
// alpha/billing con la key guardada (cache 60 s). Un error
// de lectura se anota en la card y no bloquea nada.
func commandCodeCards(r *web.Request) []usageCard {
	keys, err := llmapi.DBStore{}.PlatformKeys(r, llmapi.CommandCodePlatform)
	if err != nil || len(keys) == 0 {
		return nil
	}
	svc := llmapi.DBService()
	var cards []usageCard
	for _, key := range keys {
		label := keyLabel(key)
		usage, errText := svc.CommandCodeUsageFor(r, key)
		if errText != "" || usage == nil {
			cards = append(cards, quotaUnreadCard("CommandCode", label,
				"no se pudo leer la cuota: "+errText, errText,
				llmapi.IsTransientErrorText(errText) && !llmapi.IsAuthErrorText(errText),
				llmapi.IsAuthErrorText(errText), llmapi.QuotaFailuresFor(llmapi.CommandCodePlatform, key.ID)))
			continue
		}
		remaining := usage.MonthlyRemaining + usage.PurchasedRemaining + usage.FreeRemaining
		parts := []string{fmt.Sprintf("quedan $%.2f", remaining)}
		if usage.PlanName != "" {
			parts = append(parts, "plan "+usage.PlanName)
		} else if usage.PlanID != "" {
			parts = append(parts, "plan "+usage.PlanID)
		}
		if usage.Account != "" {
			parts = append(parts, usage.Account)
		}
		if usage.SpentKnown {
			parts = append(parts, fmt.Sprintf("gasto del periodo $%.2f en %d peticiones", usage.Spent, usage.Requests))
		}
		if usage.WindowsLimited {
			if usage.FiveHourCap > 0 {
				parts = append(parts, fmt.Sprintf("ventana 5 h $%.2f/$%.2f", usage.FiveHourUsed, usage.FiveHourCap))
			}
			if usage.WeeklyCap > 0 {
				parts = append(parts, fmt.Sprintf("semana $%.2f/$%.2f", usage.WeeklyUsed, usage.WeeklyCap))
			}
		}
		if !usage.PeriodEnd.IsZero() {
			parts = append(parts, "periodo hasta "+usage.PeriodEnd.Format("2006-01-02"))
		}
		if usage.PartialErr != "" {
			parts = append(parts, "lectura parcial: "+usage.PartialErr)
		}
		card := usageCard{Label: label, Value: fmt.Sprintf("$%.2f", remaining), Level: "ok",
			Detail: strings.Join(parts, " · "), Hint: fmt.Sprintf("quedan $%.2f", remaining)}
		// % usado: del gasto contra gasto+restante cuando el
		// summary lo trae; si no, de la concesión del plan.
		pct := -1
		if usage.SpentKnown && usage.Spent+remaining > 0 {
			pct = int(usage.Spent * 100 / (usage.Spent + remaining))
		} else if usage.PlanGrant > 0 {
			used := usage.PlanGrant - usage.MonthlyRemaining
			if used < 0 {
				used = 0
			}
			pct = int(used * 100 / usage.PlanGrant)
		}
		if pct >= 0 {
			if pct > 100 {
				pct = 100
			}
			card.Value = fmt.Sprintf("%d%%", pct)
			card.Level = levelForPct(pct)
			card.Pct = &pct
			if pct >= 90 {
				card.Alert = fmt.Sprintf("CommandCode · %s: créditos al %d%%.", label, pct)
			}
		}
		if remaining <= 0 {
			card.Value = "sin créditos"
			card.Level = "danger"
			card.Alert = "CommandCode · " + label + ": sin créditos."
		}
		cards = append(cards, card)
	}
	return cards
}

func platformDisplay(platform, groupLabel string) string {
	switch platform {
	case "tokenharbor":
		return "TokenHarbor"
	case "google":
		return "Google AI Studio"
	case "xkiro":
		return "XKiro"
	case "numes":
		return "Numes.ai"
	case "naga":
		return "NagaAI"
	case "commandcode":
		return "CommandCode"
	case "custom":
		if groupLabel != "" {
			return groupLabel
		}
		return "custom"
	}
	if p, ok := llmapi.Platforms[platform]; ok && p.Name != "" {
		return p.Name
	}
	return platform
}

// Cards dinámicas de cuota (§58): todo provider con keys
// habilitadas que no tenga card fija entra aquí — lector curado
// si existe (openrouter, ollama, ...), headers rate-limit si se
// vieron (groq y familia), sonda one-api/new-api para gateways
// pequeños y custom, y si nada de eso, estimación local
// etiquetada. La nota de la card dice la fuente: real, headers,
// sonda o estimación; nunca se presenta una estimación como
// dato del provider.
func readingCard(provider, label string, reading llmapi.ProviderQuotaReading, curated bool) usageCard {
	card := usageCard{Label: label, Value: reading.Value, Level: "ok",
		Pct: reading.Pct, Hint: reading.Hint}
	detail := reading.Source
	if reading.Detail != "" {
		detail += " · " + reading.Detail
	}
	switch {
	case reading.NotApplicable:
		card.Level = "gray"
	case !reading.Known:
		card.Value = "sin datos"
		if curated {
			detail += " · no se pudo leer: " + reading.Err
			if reading.Transient && !reading.AuthError &&
				reading.Failures < llmapi.TransientFailureLimit {
				card.Level = "gray"
				detail = "lectura transitoria por red inestable; se reintentará y no bloquea la key · " + detail
			} else {
				card.Level = "danger"
				card.Alert = provider + " · " + label + ": no se pudo leer la cuota."
			}
		} else {
			card.Level = "gray"
		}
	case reading.Exhausted:
		card.Level = "danger"
		card.Alert = provider + " · " + label + ": cuota agotada según el provider."
	case reading.Pct != nil:
		card.Level = levelForPct(*reading.Pct)
		if *reading.Pct >= 90 {
			card.Alert = fmt.Sprintf("%s · %s: cuota al %d%%.", provider, label, *reading.Pct)
		}
	case reading.Value == "sin límite" || reading.Value == "sin plan":
		card.Level = "gray"
	}
	card.Detail = detail
	return card
}

func localUsage24h(r *web.Request, platform string) int64 {
	var n int64
	_ = db.From(r).QueryRowContext(r, `
		SELECT COUNT(*) FROM rate_limit_usage
		WHERE platform = ? AND kind = 'request' AND created_at_ms > ?`,
		platform, time.Now().Add(-24*time.Hour).UnixMilli()).Scan(&n)
	return n
}

func extraQuotaCards(r *web.Request) []providerQuota {
	rows, err := db.From(r).QueryContext(r, `
		SELECT DISTINCT platform, COALESCE(group_label, '')
		FROM api_keys WHERE enabled = 1 ORDER BY platform, group_label`)
	if err != nil {
		return nil
	}
	type providerRef struct{ platform, group string }
	var refs []providerRef
	for rows.Next() {
		var ref providerRef
		if err := rows.Scan(&ref.platform, &ref.group); err == nil {
			refs = append(refs, ref)
		}
	}
	rows.Close()
	fixed := map[string]bool{"tokenharbor": true, "xkiro": true, "numes": true,
		"naga": true, "google": true, "commandcode": true}
	svc := llmapi.DBService()
	var quotas []providerQuota
	for _, ref := range refs {
		if fixed[ref.platform] {
			continue
		}
		keys, err := llmapi.DBStore{}.PlatformKeys(r, ref.platform)
		if err != nil {
			continue
		}
		provider := platformDisplay(ref.platform, ref.group)
		var lines []usageCard
		for _, key := range keys {
			if ref.platform == "custom" && key.GroupLabel != ref.group {
				continue
			}
			label := keyLabel(key)
			reading := svc.ProviderQuotaFor(r, key, true)
			card := readingCard(provider, label, reading, llmapi.CuratedQuotaPlatform(ref.platform))
			if !reading.Known && !reading.NotApplicable &&
				!llmapi.CuratedQuotaPlatform(ref.platform) {
				// Sin endpoint ni headers todavía: estimación
				// local etiquetada, sin alerta (no es un fallo).
				used := localUsage24h(r, ref.platform)
				card.Value = "sin endpoint"
				card.Hint = fmt.Sprintf("%d pet. 24 h vía GoLLM-API", used)
				card.Detail = "estimación local · este provider no expone cuota con la key guardada; " +
					fmt.Sprintf("vía GoLLM-API van %d peticiones en 24 h", used)
				if ref.platform == "groq" {
					card.Detail = "headers del provider · Groq declara remaining en las respuestas de chat " +
						"(GET /models no los trae, verificado 2026-12-20); aún no se ha visto ninguna. " +
						fmt.Sprintf("Estimación local: %d peticiones en 24 h vía GoLLM-API", used)
				}
			}
			lines = append(lines, card)
		}
		if len(lines) == 0 {
			continue
		}
		note := "estimación local · sin endpoint de cuota"
		switch {
		case llmapi.CuratedQuotaPlatform(ref.platform):
			note = "cuota real del provider · caché 60 s"
		case ref.platform == "groq" || ref.platform == "cerebras" ||
			ref.platform == "cohere" || ref.platform == "openai" || ref.platform == "reka":
			note = "headers rate-limit del provider"
		case ref.platform == "custom":
			note = "sonda one-api/new-api · caché 5 min"
		default:
			note = "sonda one-api/new-api · caché 5 min"
		}
		quotas = append(quotas, providerQuota{Name: provider, Note: note, Lines: lines})
	}
	return quotas
}

func truncateText(text string, max int) string {
	text = strings.TrimSpace(text)
	runes := []rune(text)
	if len(runes) > max {
		return string(runes[:max]) + "…"
	}
	return text
}

// panelAlerts reúne solo fallos reales (§49): key rota o que no
// descifra, cuota agotada o ilegible (Alert de cada línea) y
// saturación reciente sin éxito posterior. Si todo va bien,
// devuelve vacío y el panel no pinta avisos. La saturación no
// marca la key como rota (§47): su diagnóstico en
// last_health_error no cuenta como error de la key.
func panelAlerts(r *web.Request, conn llmapi.Querier, quotas []providerQuota) []string {
	var keyAlerts, quotaAlerts, saturationAlerts []string
	saturated := map[string]bool{}

	rows, err := conn.QueryContext(r, `SELECT id, platform, COALESCE(label, ''),
		COALESCE(group_label, ''), encrypted_key, iv, auth_tag,
		COALESCE(status, 'unknown'), COALESCE(last_health_error, '')
		FROM api_keys WHERE enabled = 1 ORDER BY platform, id`)
	if err == nil {
		for rows.Next() {
			var id int64
			var platform, label, group, encrypted, iv, tag, status, health string
			if err := rows.Scan(&id, &platform, &label, &group, &encrypted, &iv, &tag, &status, &health); err != nil {
				continue
			}
			if label == "" {
				label = fmt.Sprintf("key #%d", id)
			}
			provider := platformDisplay(platform, group)
			if plain, err := freellmdb.DecryptSecret(encrypted, iv, tag); err != nil || plain == "" {
				keyAlerts = append(keyAlerts, provider+" · "+label+": la clave no descifra; vuelve a pegarla en Claves API.")
				continue
			}
			lowerHealth := strings.ToLower(health)
			if status != "invalid" && (strings.Contains(lowerHealth, "saturad") ||
				strings.Contains(lowerHealth, "interrumpido") ||
				llmapi.IsTransientHealthError(health)) {
				continue // saturación/red transitoria, no key rota
			}
			if status == "invalid" || status == "error" {
				msg := provider + " · " + label + ": clave en estado " + status + "."
				if health != "" {
					msg += " " + truncateText(health, 140)
				}
				keyAlerts = append(keyAlerts, msg)
			}
		}
		rows.Close()
	}

	for _, q := range quotas {
		for _, c := range q.Lines {
			if c.Alert != "" {
				quotaAlerts = append(quotaAlerts, c.Alert)
			}
		}
	}

	// Saturación reciente: intentos saturados en 6 h sin ningún
	// éxito posterior en ese provider.
	satRows, err := conn.QueryContext(r, `SELECT platform, COUNT(*), MAX(created_at)
		FROM requests
		WHERE error LIKE 'saturado (transitorio%'
		  AND created_at >= datetime('now', '-6 hours')
		GROUP BY platform ORDER BY platform`)
	if err == nil {
		type sat struct {
			platform string
			n        int64
			last     string
		}
		var sats []sat
		for satRows.Next() {
			var one sat
			if err := satRows.Scan(&one.platform, &one.n, &one.last); err == nil {
				sats = append(sats, one)
			}
		}
		satRows.Close()
		for _, one := range sats {
			var successes int64
			_ = conn.QueryRowContext(r, `SELECT COUNT(*) FROM requests
				WHERE platform = ? AND status = 'success' AND created_at > ?`,
				one.platform, one.last).Scan(&successes)
			if successes == 0 {
				saturated[one.platform] = true
				saturationAlerts = append(saturationAlerts, fmt.Sprintf(
					"Saturación reciente en %s: %d intento(s) saturados en las últimas 6 h sin éxito posterior; es transitorio, no es error de la key.",
					platformDisplay(one.platform, ""), one.n))
			}
		}
	}
	// Diagnóstico de saturación del sondeo de salud, también
	// reciente y sin duplicar el aviso del provider.
	healthRows, err := conn.QueryContext(r, `SELECT platform, COALESCE(group_label, ''), COUNT(*)
		FROM api_keys
		WHERE enabled = 1 AND last_health_error LIKE '%saturad%'
		  AND last_checked_at >= datetime('now', '-6 hours')
		GROUP BY platform, group_label ORDER BY platform`)
	if err == nil {
		for healthRows.Next() {
			var platform, group string
			var n int64
			if err := healthRows.Scan(&platform, &group, &n); err != nil || saturated[platform] {
				continue
			}
			saturated[platform] = true
			saturationAlerts = append(saturationAlerts,
				"Saturación reciente en "+platformDisplay(platform, group)+
					": el sondeo de salud lo vio saturado en las últimas 6 h; es transitorio, no es error de la key.")
		}
		healthRows.Close()
	}

	return append(append(keyAlerts, quotaAlerts...), saturationAlerts...)
}

// Dashboard es /panel, desaturado (§49): fila esencial compacta,
// alertas solo si algo falla, cuota agrupada por provider,
// mejores modelos en lista corta y «Conectarte» plegado con la
// clave unificada y los endpoints.
func Dashboard(r *web.Request) *web.Response {
	if currentUser(r) == nil {
		return web.Redirect("/login")
	}
	conn := db.From(r)
	count := func(query string) int64 {
		var n int64
		_ = conn.QueryRowContext(r, query).Scan(&n)
		return n
	}
	modelsEnabled := count("SELECT COUNT(*) FROM models WHERE enabled = 1")
	modelsTotal := count("SELECT COUNT(*) FROM models")
	keysEnabled := count("SELECT COUNT(*) FROM api_keys WHERE enabled = 1")
	keysTotal := count("SELECT COUNT(*) FROM api_keys")
	requestsToday := count("SELECT COUNT(*) FROM requests WHERE date(created_at) = date('now')")
	tokensToday := count("SELECT COALESCE(SUM(input_tokens + output_tokens), 0) FROM requests WHERE date(created_at) = date('now')")
	var unified string
	_ = conn.QueryRowContext(r, "SELECT value FROM settings WHERE key = 'unified_api_key'").Scan(&unified)

	// Cuota agrupada por provider (datos reales existentes,
	// cache 60 s en cada lector); sin keys, sin card.
	quotas := []providerQuota{
		{Name: "TokenHarbor", Note: "cuota real · cupo free 7 días", Lines: tokenHarborCards(r)},
		{Name: "XKiro", Note: "cuota real · tokens free, se reinicia 00:00 UTC", Lines: xkiroCards(r)},
		{Name: "Numes.ai", Note: "cuota real · límite y gasto de la key", Lines: numesCards(r)},
		{Name: "NagaAI", Note: "estimación local · free compartido", Lines: nagaCards(r)},
		{Name: "Google AI Studio", Note: "estimación local + 429 confirmados · medianoche Pacífico", Lines: googleCards(r)},
		{Name: "CommandCode", Note: "cuota real · créditos del plan, alpha/billing", Lines: commandCodeCards(r)},
	}
	// Resto de providers con keys (§58): lector curado, headers,
	// sonda one-api/new-api o estimación local etiquetada.
	quotas = append(quotas, extraQuotaCards(r)...)
	alerts := panelAlerts(r, conn, quotas)

	var b strings.Builder
	b.WriteString(heading("layout-dashboard", "Panel", "Gateway de providers free. En <code>auto</code> se prueban primero tus favoritos y los mejores modelos free."))
	b.WriteString(alertsHTML(alerts))
	fmt.Fprintf(&b, `<div class="essencial">
<div class="stat"><a href="/modelos"><b>%d</b><span>modelos habilitados de %d</span></a></div>
<div class="stat"><a href="/claves-api"><b>%d</b><span>claves habilitadas de %d</span></a></div>
<div class="stat"><a href="/uso"><b>%d</b><span>peticiones hoy</span></a></div>
<div class="stat"><a href="/uso"><b>%d</b><span>tokens hoy</span></a></div>
</div>`, modelsEnabled, modelsTotal, keysEnabled, keysTotal, requestsToday, tokensToday)

	// Cuota por provider: una card por provider, keys en líneas
	// pequeñas con barra; detalle solo si hay problema.
	quotaHTML := ""
	for _, q := range quotas {
		quotaHTML += providerQuotaHTML(q)
	}
	if quotaHTML != "" {
		b.WriteString(`<h2 class="section-title">Cuota por provider</h2><div class="quota-grid">` + quotaHTML + `</div>`)
	}

	// Mejores modelos 7d, lista corta.
	b.WriteString(`<div class="card"><h2>Mejores modelos</h2>`)
	best, _ := llmapi.BestModels(r, conn, 5)
	favorites, _ := llmapi.FavoriteSet(r, conn)
	if len(best) == 0 {
		b.WriteString(`<p class="muted">Sin peticiones en 7 días: usa /v1 y aquí saldrán las estrellas.</p>`)
	} else {
		b.WriteString(`<ol class="best-list">`)
		for _, m := range best {
			name := m.DisplayName
			if favorites[m.DBID] {
				name = "★ " + name
			}
			fmt.Fprintf(&b, `<li><span class="best-name">%s <span class="muted">%s</span></span><span class="best-meta">%s %.1f · %d pet. · %.0f ms</span></li>`,
				esc(name), esc(m.Platform), llmapi.Stars(m.Rating), m.Rating.Score, m.Rating.Requests, m.Rating.AvgLatencyMs)
		}
		b.WriteString(`</ol>`)
	}
	b.WriteString(`</div>`)

	// «Conectarte» plegado: clave unificada y endpoints, fuera de
	// la vista hasta que se despliega.
	b.WriteString(`<details class="card connect" id="connectBox">
<summary><span class="connect-title"><i data-lucide="key-round"></i> Conectarte</span><span class="chev"><i data-lucide="chevron-right"></i></span></summary>
<p class="sub">En tu cliente: Base URL la de abajo, API Key tu clave unificada, Modelo auto. Los endpoints se construyen desde el origen actual de esta página; en un VPS saldrá tu dominio.</p>
<p class="key-line"><span class="muted">Clave unificada</span> <b id="keyMask">` + esc(freellmdb.MaskKey(unified)) + `</b></p>
<p class="key-actions"><button type="button" class="btn ghost" id="revealBtn"><i data-lucide="eye"></i> Revelar / copiar</button> <button type="button" class="btn ghost" id="regenBtn"><i data-lucide="refresh-ccw"></i> Regenerar</button></p>
<div class="ep-row"><pre class="code"><code id="epOpenAI"></code></pre><button type="button" class="btn ghost" data-copy="epOpenAI"><i data-lucide="copy"></i> Copiar</button></div>
<div class="ep-row"><pre class="code"><code id="epAnthropic"></code></pre><button type="button" class="btn ghost" data-copy="epAnthropic"><i data-lucide="copy"></i> Copiar</button></div>
</details>
`)
	b.WriteString(`<div class="modal-back" id="keyModal" role="dialog" aria-modal="true" aria-labelledby="keyModalTitle">
<div class="modal">
<h2 id="keyModalTitle"><i data-lucide="key-round"></i> <span id="keyModalHeading">Clave unificada</span></h2>
<p class="hint" id="keyModalHint"></p>
<div id="keyStepPassword">
<label for="keyPassword">Contraseña</label>
<input id="keyPassword" type="password" autocomplete="current-password">
<p class="notice err" id="keyError" role="alert" hidden></p>
<div class="row">
<button type="button" class="btn ghost" data-close>Cancelar</button>
<button type="button" class="btn" id="keySubmit">Confirmar</button>
</div>
</div>
<div id="keyStepValue" hidden>
<label for="keyValue">Tu clave unificada</label>
<input id="keyValue" type="text" readonly autocomplete="off" spellcheck="false">
<div class="row">
<button type="button" class="btn ghost" data-close>Cerrar</button>
<button type="button" class="btn" id="copyBtn"><i data-lucide="copy"></i> <span>Copiar</span></button>
</div>
</div>
</div>
</div>
<script>
const CSRF = "` + esc(csrf(r)) + `";
const $ = id => document.getElementById(id);
$("epOpenAI").textContent = location.origin + "/v1";
$("epAnthropic").textContent = location.origin;
async function copyText(text, btn) {
  let ok = false;
  try { await navigator.clipboard.writeText(text); ok = true; }
  catch (e) {
    const ta = document.createElement("textarea");
    ta.value = text; document.body.appendChild(ta); ta.select();
    try { ok = document.execCommand("copy"); } catch (e2) {}
    ta.remove();
  }
  if (ok && btn) {
    const label = btn.querySelector("span") || btn;
    const old = label.textContent;
    label.textContent = "Copiado";
    btn.classList.add("copied");
    setTimeout(() => { label.textContent = old; btn.classList.remove("copied"); }, 1800);
  }
  return ok;
}
document.querySelectorAll("[data-copy]").forEach(btn => {
  btn.addEventListener("click", () => copyText($(btn.dataset.copy).textContent, btn));
});
let keyMode = "reveal";
function openKeyModal(mode) {
  keyMode = mode;
  $("keyModalHeading").textContent = mode === "regen" ? "Regenerar clave unificada" : "Revelar clave unificada";
  $("keyModalHint").textContent = mode === "regen"
    ? "La clave actual dejará de funcionar al instante. Confirma tu contraseña para generar una nueva."
    : "Confirma tu contraseña para ver la clave completa.";
  $("keySubmit").textContent = mode === "regen" ? "Regenerar" : "Revelar";
  $("keyStepPassword").hidden = false;
  $("keyStepValue").hidden = true;
  $("keyError").hidden = true;
  $("keyPassword").value = "";
  $("keyModal").classList.add("open");
  setTimeout(() => $("keyPassword").focus(), 30);
}
function closeKeyModal() {
  $("keyModal").classList.remove("open");
  $("keyValue").value = "";
  $("keyPassword").value = "";
}
$("revealBtn").addEventListener("click", () => openKeyModal("reveal"));
$("regenBtn").addEventListener("click", () => openKeyModal("regen"));
document.querySelectorAll("[data-close]").forEach(b => b.addEventListener("click", closeKeyModal));
$("keyModal").addEventListener("click", e => { if (e.target === $("keyModal")) closeKeyModal(); });
document.addEventListener("keydown", e => { if (e.key === "Escape") closeKeyModal(); });
$("keyPassword").addEventListener("keydown", e => { if (e.key === "Enter") $("keySubmit").click(); });
$("keySubmit").addEventListener("click", async () => {
  const btn = $("keySubmit");
  btn.disabled = true;
  try {
    const res = await fetch(keyMode === "regen" ? "/cuenta/key/regenerate" : "/cuenta/key/reveal", {
      method: "POST",
      headers: {"Content-Type": "application/json", "X-CSRF-TOKEN": CSRF},
      body: JSON.stringify({password: $("keyPassword").value}),
    });
    const data = await res.json().catch(() => ({}));
    if (!res.ok || !data.key) throw new Error(data.error || ("Error " + res.status));
    $("keyValue").value = data.key;
    $("keyStepPassword").hidden = true;
    $("keyStepValue").hidden = false;
    if (keyMode === "regen") $("keyMask").textContent = data.key.slice(0, 4) + "..." + data.key.slice(-4);
    setTimeout(() => $("keyValue").select(), 30);
  } catch (e) {
    $("keyError").textContent = e.message;
    $("keyError").hidden = false;
  }
  btn.disabled = false;
});
$("copyBtn").addEventListener("click", () => copyText($("keyValue").value, $("copyBtn")));
if (location.hash === "#clave-revelar" || location.hash === "#clave-regenerar") $("connectBox").open = true;
if (location.hash === "#clave-revelar") openKeyModal("reveal");
if (location.hash === "#clave-regenerar") openKeyModal("regen");
</script>`)
	return page(r, "panel", "Panel", b.String())
}
