package uso

import (
	"fmt"
	"html"
	"net/url"
	"strings"
	"time"

	"app/internal/analytics"
)

// Analytics ampliados y logs del servidor (§65) en la página Uso.

func extraCard(extra *analytics.Extra) string {
	if extra == nil {
		return ""
	}
	maxKey, maxType, maxClass := int64(0), int64(0), int64(0)
	for _, g := range extra.ByKey {
		if g.Requests > maxKey {
			maxKey = g.Requests
		}
	}
	for _, g := range extra.ByType {
		if g.Requests > maxType {
			maxType = g.Requests
		}
	}
	for _, g := range extra.ErrorClasses {
		if g.Requests > maxClass {
			maxClass = g.Requests
		}
	}
	return fmt.Sprintf(`<div class="card"><h2>Latencia y tokens</h2>
<p class="sub">Latencia p50 %.0f ms · p99 %.0f ms · TTFB medio %.0f ms · TTFB p95 %.0f ms · tokens entrada %d · salida %d.</p></div>
<div class="card"><h2>Por key</h2>
<table><tr><th>Key</th><th class="n">Peticiones</th><th></th><th class="n">Éxito</th><th class="n">Tokens</th><th class="n">Latencia media</th></tr>%s</table></div>
<div class="card"><h2>Por tipo de petición</h2>
<table><tr><th>Tipo</th><th class="n">Peticiones</th><th></th><th class="n">Éxito</th><th class="n">Tokens</th><th class="n">Latencia media</th></tr>%s</table></div>
<div class="card"><h2>Errores por clase</h2>
<table><tr><th>Clase</th><th class="n">Errores</th><th></th><th class="n">Éxito</th><th class="n">Tokens</th><th class="n">Latencia media</th></tr>%s</table></div>`,
		extra.P50Latency, extra.P99Latency, extra.AvgTTFB, extra.P95TTFB,
		extra.InputTokens, extra.OutputTokens,
		groupRows(extra.ByKey, maxKey), groupRows(extra.ByType, maxType),
		groupRows(extra.ErrorClasses, maxClass))
}

func logsCard(days int, filter analytics.LogFilter, logs *analytics.LogPage) string {
	var rows strings.Builder
	if logs == nil || len(logs.Entries) == 0 {
		rows.WriteString(`<tr><td colspan="6" class="muted">Sin logs con ese filtro.</td></tr>`)
	} else {
		for _, e := range logs.Entries {
			when := time.UnixMilli(e.CreatedAtMs).UTC().Format("2006-01-02 15:04:05")
			rows.WriteString(fmt.Sprintf(
				`<tr><td>%s</td><td>%s</td><td>%s</td><td>%s</td><td>%s</td><td class="err">%s</td></tr>`,
				html.EscapeString(when), html.EscapeString(e.Level),
				html.EscapeString(e.Provider), html.EscapeString(e.Model),
				html.EscapeString(e.Event), html.EscapeString(e.Message)))
		}
	}
	page, pages, total := 1, 1, int64(0)
	if logs != nil {
		page, pages, total = logs.Page, logs.Pages, logs.Total
	}
	link := func(p int, label string) string {
		q := url.Values{}
		q.Set("days", fmt.Sprint(days))
		if filter.Level != "" {
			q.Set("level", filter.Level)
		}
		if filter.Provider != "" {
			q.Set("provider", filter.Provider)
		}
		if filter.Model != "" {
			q.Set("model", filter.Model)
		}
		if filter.Event != "" {
			q.Set("event", filter.Event)
		}
		if filter.Text != "" {
			q.Set("q", filter.Text)
		}
		q.Set("page", fmt.Sprint(p))
		return fmt.Sprintf(`<a class="tab" href="/uso?%s">%s</a>`, q.Encode(), label)
	}
	pager := ""
	if page > 1 {
		pager += link(page-1, "Anterior")
	}
	if page < pages {
		pager += link(page+1, "Siguiente")
	}
	return fmt.Sprintf(`<div class="card"><h2>Logs del servidor</h2>
<p class="sub">Tabla <code>server_logs</code>: errores de intento y eventos de schedulers, sin secretos. %d filas, página %d de %d.</p>
<form method="get" action="/uso">
<input type="hidden" name="days" value="%d">
<label>Nivel <input name="level" value="%s" placeholder="error"></label>
<label>Proveedor <input name="provider" value="%s"></label>
<label>Modelo <input name="model" value="%s"></label>
<label>Evento <input name="event" value="%s"></label>
<label>Texto <input name="q" value="%s"></label>
<button type="submit">Filtrar logs</button>
</form>
<table><tr><th>Fecha (UTC)</th><th>Nivel</th><th>Proveedor</th><th>Modelo</th><th>Evento</th><th>Mensaje</th></tr>%s</table>
<div class="tabs">%s</div></div>`,
		total, page, pages, days,
		html.EscapeString(filter.Level), html.EscapeString(filter.Provider),
		html.EscapeString(filter.Model), html.EscapeString(filter.Event),
		html.EscapeString(filter.Text), rows.String(), pager)
}
