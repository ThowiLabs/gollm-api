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

type usageCard struct {
	Label, Value, Level, Detail string
	Pct                         *int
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

func usageCardsHTML(cards []usageCard, emptyText string) string {
	if len(cards) == 0 {
		if emptyText == "" {
			return ""
		}
		return `<p class="muted">` + esc(emptyText) + `</p>`
	}
	var b strings.Builder
	for _, c := range cards {
		b.WriteString(`<div class="card"><div class="usage-head"><b>` + esc(c.Label) + `</b><span class="usage-value v-` + c.Level + `">` + esc(c.Value) + `</span></div>`)
		if c.Pct != nil {
			b.WriteString(barSVG(*c.Pct, c.Level))
		}
		if c.Detail != "" {
			b.WriteString(`<p class="muted">` + esc(c.Detail) + `</p>`)
		}
		b.WriteString(`</div>`)
	}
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
			cards = append(cards, usageCard{Label: label, Value: "sin datos", Level: "danger",
				Detail: "no se pudo leer la allowance: " + status.Err})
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
		cards = append(cards, usageCard{Label: label, Value: value, Level: level, Pct: &pct,
			Detail: strings.Join(parts, " · ")})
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
	return []usageCard{{Label: fmt.Sprintf("Google AI Studio · %d key(s)", est.Keys),
		Value: fmt.Sprintf("%d%%", pct), Level: level, Pct: &pct, Detail: detail}}
}

// Dashboard es /panel: stats, mejores modelos, cupos TokenHarbor
// y Google, clave unificada y endpoints con copiar.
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

	var b strings.Builder
	b.WriteString(heading("layout-dashboard", "Panel", "GoLLM-API · gateway de providers free. En <code>auto</code> se prueban primero tus favoritos y los mejores modelos free."))
	b.WriteString(`<p><a class="btn ghost" href="/cuenta#clave-revelar"><i data-lucide="eye"></i> Revelar clave unificada</a> <a class="btn ghost" href="/cuenta#clave-regenerar"><i data-lucide="refresh-ccw"></i> Regenerar clave unificada</a></p>`)
	fmt.Fprintf(&b, `<div class="grid">
<div class="stat"><a href="/modelos"><b>%d</b><span>modelos habilitados de %d en el catálogo</span></a></div>
<div class="stat"><a href="/claves-api"><b>%d</b><span>claves API habilitadas de %d guardadas</span></a></div>
<div class="stat"><a href="/uso"><b>%d</b><span>peticiones hoy vía /v1</span></a></div>
<div class="stat"><a href="/uso"><b>%d</b><span>tokens hoy (entrada + salida)</span></a></div>
<div class="stat"><b>%s</b><span>clave unificada, la que usan tus clientes</span></div>
</div>`, modelsEnabled, modelsTotal, keysEnabled, keysTotal, requestsToday, tokensToday, esc(freellmdb.MaskKey(unified)))

	// Mejores modelos 7d.
	b.WriteString(`<div class="grid2"><div class="card"><h2>Mejores modelos</h2>`)
	best, _ := llmapi.BestModels(r, conn, 5)
	favorites, _ := llmapi.FavoriteSet(r, conn)
	if len(best) == 0 {
		b.WriteString(`<p class="muted">Sin peticiones en 7 días: usa /v1 y aquí saldrán las estrellas.</p>`)
	} else {
		b.WriteString(`<table><tr><th>Modelo</th><th>Estrellas 7d</th><th class="n">Peticiones</th><th class="n">Latencia media</th></tr>`)
		for _, m := range best {
			name := m.DisplayName
			if favorites[m.DBID] {
				name = "★ " + name
			}
			fmt.Fprintf(&b, `<tr><td>%s<br><span class="muted">%s</span></td><td>%s %.1f</td><td class="n">%d</td><td class="n">%.0f ms</td></tr>`,
				esc(name), esc(m.Platform), llmapi.Stars(m.Rating), m.Rating.Score, m.Rating.Requests, m.Rating.AvgLatencyMs)
		}
		b.WriteString(`</table>`)
	}
	b.WriteString(`</div><div>`)
	b.WriteString(`<h2>TokenHarbor</h2>` + usageCardsHTML(tokenHarborCards(r),
		"Sin claves de TokenHarbor: añade una en Claves API y aquí verás tu cupo gratuito de 7 días."))
	if g := googleCards(r); len(g) > 0 {
		b.WriteString(`<h2>Google AI Studio</h2>` + usageCardsHTML(g, ""))
	}
	b.WriteString(`</div></div>`)

	b.WriteString(`<div class="card"><h2>Endpoints para conectarte</h2>
<p class="sub">Construidos desde el origen actual de esta página; en un VPS saldrá tu dominio. En tu cliente: Base URL la de abajo, API Key tu clave unificada, Modelo auto.</p>
<div class="ep-row"><pre class="code"><code id="epOpenAI"></code></pre><button type="button" class="btn ghost" data-copy="epOpenAI"><i data-lucide="copy"></i> Copiar</button></div>
<div class="ep-row"><pre class="code"><code id="epAnthropic"></code></pre><button type="button" class="btn ghost" data-copy="epAnthropic"><i data-lucide="copy"></i> Copiar</button></div>
</div>
<script>
document.getElementById("epOpenAI").textContent = window.location.origin + "/v1";
document.getElementById("epAnthropic").textContent = window.location.origin;
document.querySelectorAll("[data-copy]").forEach(function(btn){
  btn.addEventListener("click", function(){
    var text = document.getElementById(btn.getAttribute("data-copy")).textContent;
    if (navigator.clipboard) { navigator.clipboard.writeText(text); }
    btn.textContent = "Copiado";
  });
});
</script>`)
	return page(r, "panel", "Panel", b.String())
}
