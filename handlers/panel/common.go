// Package panel son las vistas antes Halogen (dashboard, Modelos,
// Perfiles, Orden auto, Modelos de perfil) como páginas propias
// con el shell único (PROYECTO.md §43): mismo sidebar en todas
// las páginas, diseño fijo Material oscuro lima, sin React.
package panel

import (
	"fmt"
	"html"
	"net/http"
	"strconv"
	"strings"

	"go.laravel.com/auth"
	"go.laravel.com/web"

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

func csrf(r *web.Request) string {
	if r.HasSession() {
		return r.Session().Token()
	}
	return ""
}

func esc(s string) string { return html.EscapeString(s) }

func csrfField(r *web.Request) string {
	return `<input type="hidden" name="_token" value="` + esc(csrf(r)) + `">`
}

// page envuelve el contenido en el shell único. no-store: página
// de sesión con JS inline, nunca se cachea.
func page(r *web.Request, active, title, body string) *web.Response {
	doc := `<!DOCTYPE html>
<html lang="es"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>` + esc(title) + ` · GoLLM-API</title>
<link rel="icon" type="image/svg+xml" href="/favicon.svg">` + styleBlock + shell.Style + `</head><body class="gshell">` +
		shell.Sidebar(active, csrf(r)) + `<div class="g-main"><main>` + body + `</main></div>` + shell.Script + `</body></html>`
	res := web.HTML(icons.Inline(doc))
	res.WithHeader("Cache-Control", "no-store")
	return res
}

func heading(icon, title, sub string) string {
	return `<h1>` + shell.MenuButton + `<i data-lucide="` + icon + `"></i> ` + esc(title) + `</h1><p class="sub">` + sub + `</p>`
}

func noticeHTML(errText, okText string) string {
	var b strings.Builder
	if errText != "" {
		b.WriteString(`<p class="notice err" role="alert">` + esc(errText) + `</p>`)
	}
	if okText != "" {
		b.WriteString(`<p class="notice ok" role="status">` + esc(okText) + `</p>`)
	}
	return b.String()
}

func redirect(path string) *web.Response { return web.Redirect(path) }

func badRequest(r *web.Request, active, title, body string) *web.Response {
	res := page(r, active, title, body)
	res.WithStatus(http.StatusBadRequest)
	return res
}

func parseID(r *web.Request) int64 {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id
}

// optInt lee un entero opcional de formulario: vacío/0 = NULL.
func optInt(v string) (any, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return nil, nil
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 {
		return nil, fmt.Errorf("valor no válido: %q", v)
	}
	if n == 0 {
		return nil, nil
	}
	return n, nil
}

func intVal(v *int64) string {
	if v == nil {
		return ""
	}
	return strconv.FormatInt(*v, 10)
}

func checked(b bool) string {
	if b {
		return " checked"
	}
	return ""
}

const styleBlock = `<style>
:root{color-scheme:dark}*{box-sizing:border-box}
body{font-family:ui-sans-serif,system-ui,-apple-system,"Segoe UI",Roboto,Inter,Arial,sans-serif;background:#0a0c0a;color:#e8ede4;margin:0}
main{max-width:1180px;margin:0 auto;padding:28px 20px 56px}
h1{font-size:24px;margin:0 0 6px;display:flex;align-items:center;gap:10px}
h1 .lucide{width:26px;height:26px;color:#a3e635}
h2{font-size:17px;margin:0 0 10px}
.sub{color:#9aa695;margin:0 0 18px;font-size:14px;line-height:1.5}
.grid{display:grid;grid-template-columns:repeat(auto-fit,minmax(210px,1fr));gap:14px;margin:0 0 14px}
.grid2{display:grid;grid-template-columns:1fr 1fr;gap:14px;margin:0 0 14px}
@media(max-width:900px){.grid2{grid-template-columns:1fr}}
.card{background:#12160f;border:1px solid #232a20;border-radius:18px;padding:18px;margin:0 0 14px;box-shadow:0 8px 24px rgba(0,0,0,.35)}
.stat{background:#12160f;border:1px solid #232a20;border-radius:18px;padding:16px;box-shadow:0 8px 24px rgba(0,0,0,.35)}
.stat b{display:block;font-size:26px;color:#a3e635}
.stat span{color:#9aa695;font-size:13px}
.stat a{color:inherit;text-decoration:none}
table{width:100%;border-collapse:collapse;font-size:14px}
th,td{text-align:left;padding:8px 8px;border-bottom:1px solid #232a20;vertical-align:middle}
th{color:#9aa695;font-weight:600;font-size:12.5px;text-transform:uppercase;letter-spacing:.04em}
td.n,th.n{text-align:right}
.muted{color:#9aa695}.err{color:#ffb4c0}
.notice{border-radius:12px;padding:10px 14px;font-size:14px}
.notice.ok{background:#16240f;border:1px solid #365314;color:#bef264}
.notice.err{background:#2b1416;border:1px solid #6e2430;color:#ffb4c0}
.btn{display:inline-flex;align-items:center;gap:7px;background:#a3e635;color:#141a08;border:0;border-radius:999px;padding:8px 16px;font:inherit;font-size:14px;font-weight:700;cursor:pointer;text-decoration:none;box-shadow:0 4px 14px rgba(163,230,53,.25)}
.btn:hover{background:#bef264}
.btn.ghost{background:#151a14;color:#e8ede4;border:1px solid #2c3628;box-shadow:none;font-weight:600}
.btn.danger{background:#2b1416;color:#ffb4c0;border:1px solid #6e2430;box-shadow:none}
.btn.small{padding:5px 12px;font-size:13px}
.btn .lucide{width:16px;height:16px}
.iconbtn{background:transparent;border:1px solid #2c3628;color:#9aa695;border-radius:999px;padding:6px 10px;cursor:pointer;font:inherit;font-size:13px;display:inline-flex;align-items:center;gap:5px}
.iconbtn:hover{color:#a3e635;border-color:#365314}
.iconbtn .lucide{width:15px;height:15px}
.iconbtn.fav{color:#facc15;border-color:#a16207;background:#292006}
.iconbtn.fav .lucide{fill:#facc15}
form.inline{display:inline}
.filters{display:flex;gap:10px;flex-wrap:wrap;margin:0 0 14px;align-items:end}
label.f{display:flex;flex-direction:column;gap:5px;font-size:13px;color:#9aa695}
input,select,textarea{background:#0d100c;border:1px solid #2c3628;color:#e8ede4;border-radius:10px;padding:8px 11px;font:inherit;font-size:14px}
input:focus,select:focus,textarea:focus{outline:2px solid #365314;border-color:#a3e635}
.bar{width:100%;height:10px;display:block;margin:8px 0}
.bar .track{fill:#232a20}.bar .fill-ok{fill:#a3e635}.bar .fill-warn{fill:#facc15}.bar .fill-danger{fill:#f87171}.bar .fill-gray{fill:#6b7565}
.usage-head{display:flex;justify-content:space-between;gap:12px;align-items:baseline}
.usage-value{font-size:22px;font-weight:800}
.v-ok{color:#a3e635}.v-warn{color:#facc15}.v-danger{color:#f87171}.v-gray{color:#9aa695}
code{background:#0d100c;border:1px solid #232a20;border-radius:8px;padding:2px 7px;font-size:13px}
pre.code{background:#0d100c;border:1px solid #232a20;border-radius:12px;padding:12px 14px;overflow-x:auto;margin:6px 0}
.ep-row{display:flex;gap:10px;align-items:center}.ep-row pre{flex:1}
.pager{display:flex;gap:8px;align-items:center;margin-top:14px;flex-wrap:wrap}
.pager a{color:#a3e635;text-decoration:none;border:1px solid #2c3628;border-radius:999px;padding:5px 12px;font-size:13px}
.pager a.on{background:#a3e635;color:#141a08;font-weight:700}
details.edit{margin-top:6px}details.edit summary{cursor:pointer;color:#a3e635;font-size:13px}
.editgrid{display:grid;grid-template-columns:repeat(auto-fit,minmax(150px,1fr));gap:10px;margin:10px 0}
.check{display:flex;gap:8px;align-items:center;font-size:14px;color:#e8ede4}
.platform-cell{display:flex;gap:9px;align-items:center}
.platform-cell img{width:20px;height:20px;border-radius:5px;pointer-events:none}
.modal-back{display:none;position:fixed;inset:0;z-index:50;background:rgba(0,0,0,.62);place-items:center;padding:18px}
.modal-back.open{display:grid}
.modal{background:#10130f;border:1px solid #232a20;border-radius:18px;max-width:34rem;width:100%;padding:22px;box-shadow:0 24px 70px rgba(0,0,0,.55)}
.modal h2{margin:0 0 8px;font-size:1.15rem;display:flex;gap:9px;align-items:center}
.modal h2 .lucide{color:#a3e635}
.modal .hint{color:#9aa695;margin:0 0 16px;line-height:1.55}
.modal .row{display:flex;gap:10px;flex-wrap:wrap;justify-content:flex-end;margin-top:6px}
.modal label{display:block;font-size:.85rem;margin:0 0 .35rem;color:#c6cfc0;font-weight:600}
.modal input{width:100%;padding:.68rem .8rem;margin:0 0 1rem;border-radius:11px;border:1px solid #232a20;background:#151a14;color:inherit;font:inherit}
#keyValue{font-family:ui-monospace,Consolas,monospace}
#copyBtn.copied{background:#36521c;color:#d9f99d}
.key-actions{display:flex;gap:10px;flex-wrap:wrap;margin:0 0 14px}
/* Panel desaturado (§49) */
.alerts{display:grid;gap:8px;margin:0 0 14px}
.alerts .notice{margin:0;display:flex;gap:9px;align-items:flex-start}
.alerts .lucide{width:17px;height:17px;flex:none;margin-top:1px}
.essencial{display:grid;grid-template-columns:repeat(4,1fr);gap:10px;margin:0 0 18px}
.essencial .stat{padding:12px 14px;border-radius:14px}
.essencial .stat b{font-size:21px;line-height:1.15}
.essencial .stat span{font-size:12.5px}
@media(max-width:720px){.essencial{grid-template-columns:repeat(2,1fr)}}
.section-title{margin:0 0 10px}
.quota-grid{display:grid;grid-template-columns:repeat(auto-fit,minmax(300px,1fr));gap:14px;margin:0 0 14px}
.quota-grid .card{margin:0}
.card.quota h2{margin:0}
.card.quota .usage-value{font-size:18px}
.quota-note{color:#9aa695;font-size:12.5px;margin:2px 0 10px}
.qline{padding:8px 0;border-top:1px solid #1d241b}
.qline:first-of-type{border-top:0}
.qline-head{display:flex;gap:10px;align-items:baseline}
.qline-label{font-size:13.5px;font-weight:600;overflow-wrap:anywhere}
.qline-hint{color:#9aa695;font-size:12.5px;margin-left:auto;text-align:right}
.qline-value{font-size:14px;font-weight:800;margin-left:auto;white-space:nowrap}
.qline-hint + .qline-value{margin-left:0}
.card.quota .bar{height:6px;margin:6px 0 2px}
.qline-detail{color:#ffb4c0;font-size:13px;margin:6px 0 0;line-height:1.45}
.best-list{list-style:none;margin:0;padding:0}
.best-list li{display:flex;gap:12px;align-items:baseline;justify-content:space-between;padding:8px 0;border-top:1px solid #1d241b;font-size:14px}
.best-list li:first-child{border-top:0;padding-top:2px}
.best-name{overflow-wrap:anywhere}
.best-meta{color:#9aa695;font-size:13px;white-space:nowrap}
details.connect{padding:0}
details.connect summary{cursor:pointer;list-style:none;display:flex;align-items:center;justify-content:space-between;gap:12px;padding:16px 18px;font-size:17px;font-weight:700}
details.connect summary::-webkit-details-marker{display:none}
details.connect summary:focus-visible{outline:2px solid #365314;outline-offset:-2px;border-radius:18px}
.connect-title{display:inline-flex;gap:9px;align-items:center}
.connect-title .lucide{width:20px;height:20px;color:#a3e635}
details.connect .chev{display:inline-flex;color:#9aa695;transition:transform .15s ease}
details.connect .chev .lucide{width:18px;height:18px}
details.connect[open] .chev{transform:rotate(90deg)}
details.connect > *:not(summary){margin-left:18px;margin-right:18px}
details.connect > *:last-child{margin-bottom:18px}
.key-line{display:flex;gap:10px;align-items:baseline;flex-wrap:wrap;margin:0 0 12px}
.key-line b{font-family:ui-monospace,Consolas,monospace;font-size:15px;color:#a3e635}
@media(max-width:720px){table{display:block;overflow-x:auto;white-space:nowrap}}
</style>`
