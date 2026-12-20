// Package uso is the usage analytics page: read-only aggregates
// over the original requests table (internal/analytics), own page
// at the top level like the playground and Datos, linked from the
// panel sidebar.
package uso

import (
	"fmt"
	"html"
	"strconv"
	"strings"
	"time"

	"go.laravel.com/auth"
	"go.laravel.com/db"
	"go.laravel.com/web"

	"app/internal/analytics"
	"app/internal/icons"
	"app/internal/shell"
	"app/models"
)

func currentUser(r *web.Request) (user *models.User) {
	defer func() {
		if recover() != nil {
			user = nil
		}
	}()
	if !auth.Check(r) {
		return nil
	}
	return auth.User[models.User](r)
}

// Show renders /uso?days=7|30.
func Show(r *web.Request) *web.Response {
	if currentUser(r) == nil {
		return web.Redirect("/login")
	}
	days, _ := strconv.Atoi(r.URL.Query().Get("days"))
	rep, err := analytics.Load(r, db.From(r), days, time.Now())
	if err != nil {
		return web.Fail(err)
	}
	extra, _ := analytics.LoadExtra(r, db.From(r), rep.Days)
	pageNum, _ := strconv.Atoi(r.URL.Query().Get("page"))
	filter := analytics.LogFilter{
		Level:    r.URL.Query().Get("level"),
		Provider: r.URL.Query().Get("provider"),
		Model:    r.URL.Query().Get("model"),
		Event:    r.URL.Query().Get("event"),
		Text:     r.URL.Query().Get("q"),
		Page:     pageNum,
		PerPage:  50,
	}
	logs, _ := analytics.LoadLogs(r, db.From(r), filter)
	token := ""
	if r.HasSession() {
		token = r.Session().Token()
	}
	return shell.Page(page(rep, token, extraCard(extra)+logsCard(rep.Days, filter, logs)))
}

func pct(v float64) string {
	if v < 0 {
		return "—"
	}
	return fmt.Sprintf("%.1f%%", v)
}

func groupRows(groups []analytics.Group, max int64) string {
	if len(groups) == 0 {
		return `<tr><td colspan="6" class="muted">Sin peticiones en la ventana.</td></tr>`
	}
	var b strings.Builder
	for _, g := range groups {
		width := 0
		if max > 0 {
			width = int(100 * g.Requests / max)
		}
		fmt.Fprintf(&b, `<tr><td>%s</td><td class="n">%d</td><td><div class="bar"><i data-w="%d"></i></div></td><td class="n">%s</td><td class="n">%d</td><td class="n">%.0f ms</td></tr>`,
			html.EscapeString(g.Name), g.Requests, width, pct(g.SuccessRate()), g.Tokens, g.AvgLatency)
	}
	return b.String()
}

func page(rep *analytics.Report, csrfToken string, extraCards ...string) string {
	var maxDay, maxPlatform, maxModel int64
	for _, d := range rep.Daily {
		if d.Requests > maxDay {
			maxDay = d.Requests
		}
	}
	for _, g := range rep.ByPlatform {
		if g.Requests > maxPlatform {
			maxPlatform = g.Requests
		}
	}
	for _, g := range rep.TopModels {
		if g.Requests > maxModel {
			maxModel = g.Requests
		}
	}
	var daily strings.Builder
	for _, d := range rep.Daily {
		width := 0
		if maxDay > 0 {
			width = int(100 * d.Requests / maxDay)
		}
		fmt.Fprintf(&daily, `<tr><td>%s</td><td class="n">%d</td><td><div class="bar"><i data-w="%d"></i></div></td><td class="n">%d</td><td class="n">%d</td></tr>`,
			d.Date, d.Requests, width, d.Success, d.Tokens)
	}
	errTable := `<p class="muted">Sin errores en la ventana.</p>`
	if len(rep.RecentError) > 0 {
		var errs strings.Builder
		for _, e := range rep.RecentError {
			fmt.Fprintf(&errs, `<tr><td>%s</td><td>%s</td><td>%s</td><td class="err">%s</td></tr>`,
				html.EscapeString(e.CreatedAt), html.EscapeString(e.Platform),
				html.EscapeString(e.ModelID), html.EscapeString(e.Error))
		}
		errTable = `<table><tr><th>Fecha (UTC)</th><th>Plataforma</th><th>Modelo</th><th>Error</th></tr>` + errs.String() + `</table>`
	}
	var maxEngine int64
	for _, g := range rep.SearchByEngine {
		if g.Requests > maxEngine {
			maxEngine = g.Requests
		}
	}
	searchRate := "—"
	if rep.SearchAttempts > 0 {
		searchRate = pct(rep.SearchSuccessRate)
	}
	searchCard := fmt.Sprintf(`<div class="card"><h2>Búsqueda web</h2>
<p class="sub">%d búsquedas OK en la ventana (%d hoy) · %d intentos · éxito %s · latencia media %.0f ms. Detalle por motor en <code>search_requests</code>.</p>
<table><tr><th>Motor</th><th class="n">Intentos</th><th></th><th class="n">Éxito</th><th class="n">Tokens</th><th class="n">Latencia media</th></tr>%s</table></div>
`, rep.SearchTotal, rep.SearchToday, rep.SearchAttempts, searchRate,
		rep.SearchAvgLatency, groupRows(rep.SearchByEngine, maxEngine))
	var maxDecisionModel int64
	for _, g := range rep.DecisionByModel {
		if g.Requests > maxDecisionModel {
			maxDecisionModel = g.Requests
		}
	}
	decisionRate := "—"
	if rep.DecisionAttempts > 0 {
		decisionRate = pct(rep.DecisionSuccessRate)
	}
	decisionCard := fmt.Sprintf(`<div class="card"><h2>Decisiones</h2>
<p class="sub">%d decisiones OK en la ventana (%d hoy) · %d intentos · éxito %s · latencia media %.0f ms. Detalle por modelo en <code>decision_requests</code>.</p>
<table><tr><th>Modelo</th><th class="n">Intentos</th><th></th><th class="n">Éxito</th><th class="n">Tokens</th><th class="n">Latencia media</th></tr>%s</table></div>
`, rep.DecisionTotal, rep.DecisionToday, rep.DecisionAttempts, decisionRate,
		rep.DecisionAvgLatency, groupRows(rep.DecisionByModel, maxDecisionModel))
	on7, on30 := " on", ""
	if rep.Days == 30 {
		on7, on30 = "", " on"
	}
	head := `<!DOCTYPE html>
<html lang="es"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Uso · GoLLM-API</title>
<link rel="icon" type="image/svg+xml" href="/favicon.svg">` + styleBlock + shell.Style + `</head><body class="gshell">` + shell.Sidebar("uso", csrfToken) + `<div class="g-main"><main>
<h1>` + shell.MenuButton + `<i data-lucide="activity"></i> Uso</h1>
`
	body := fmt.Sprintf(`<p class="sub">Peticiones registradas en <code>requests</code> (días UTC), últimos %d días.</p>
<div class="tabs"><a class="tab%s" href="/uso?days=7">7 días</a><a class="tab%s" href="/uso?days=30">30 días</a></div>
<div class="grid">
<div class="stat"><b>%d</b><span>peticiones</span></div>
<div class="stat"><b>%s</b><span>éxito</span></div>
<div class="stat"><b>%d</b><span>tokens entrada+salida</span></div>
<div class="stat"><b>%.0f ms</b><span>latencia media</span></div>
<div class="stat"><b>%.0f ms</b><span>latencia p95</span></div>
</div>
<div class="card"><h2>Por día</h2>
<table><tr><th>Día</th><th class="n">Peticiones</th><th></th><th class="n">Éxito</th><th class="n">Tokens</th></tr>%s</table></div>
<div class="card"><h2>Por plataforma</h2>
<table><tr><th>Plataforma</th><th class="n">Peticiones</th><th></th><th class="n">Éxito</th><th class="n">Tokens</th><th class="n">Latencia media</th></tr>%s</table></div>
<div class="card"><h2>Top modelos</h2>
<table><tr><th>Modelo servido</th><th class="n">Peticiones</th><th></th><th class="n">Éxito</th><th class="n">Tokens</th><th class="n">Latencia media</th></tr>%s</table></div>
<div class="card"><h2>Errores recientes</h2>%s</div>
%s</main></div><script>document.querySelectorAll(".bar i[data-w]").forEach(function(el){el.style.width=el.dataset.w+"%%";});</script>`+shell.Script+`</body></html>`,
		rep.Days, on7, on30, rep.Requests, pct(rep.SuccessRate()), rep.Tokens,
		rep.AvgLatency, rep.P95Latency, daily.String(),
		groupRows(rep.ByPlatform, maxPlatform), groupRows(rep.TopModels, maxModel), errTable, searchCard+decisionCard+strings.Join(extraCards, ""))
	return icons.Inline(head + body)
}
