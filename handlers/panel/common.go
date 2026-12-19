// Package panel son las vistas antes Halogen (dashboard, Modelos,
// Perfiles, Orden auto, Modelos de perfil) como páginas propias
// con el shell único (PROYECTO.md §43): mismo sidebar en todas
// las páginas, diseño Material Studio literal (shell), sin React.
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
<meta name="viewport" content="width=device-width, initial-scale=1">` + shell.ThemeInit + `
<title>` + esc(title) + ` · GoLLM-API</title>
<link rel="icon" type="image/svg+xml" href="/favicon.svg">` + styleBlock + shell.Style + `</head><body class="gshell">` +
		shell.Sidebar(active, csrf(r)) + `<div class="main g-main">` + shell.Topbar(title) + `<main class="content">` + body + `</main></div>` + shell.Script + `</body></html>`
	res := web.HTML(icons.Inline(doc))
	res.WithHeader("Cache-Control", "no-store")
	return res
}

func heading(icon, title, sub string) string {
	return `<section class="hero"><div class="hero-copy"><div class="feature-icon"><i data-lucide="` + icon + `"></i></div><div class="eyebrow">GoLLM-API</div><h1>` + esc(title) + `</h1><p>` + sub + `</p></div></section>`
}

func noticeHTML(errText, okText string) string {
	var b strings.Builder
	if errText != "" {
		b.WriteString(`<p class="notice err">` + esc(errText) + `</p>`)
	}
	if okText != "" {
		b.WriteString(`<p class="notice ok">` + esc(okText) + `</p>`)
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
.grid{grid-template-columns:repeat(auto-fit,minmax(210px,1fr));margin:0 0 14px}
.grid2{display:grid;grid-template-columns:1fr 1fr;gap:14px;margin:0 0 14px}
@media(max-width:900px){.grid2{grid-template-columns:1fr}}
.filters{display:flex;gap:10px;flex-wrap:wrap;margin:0 0 14px;align-items:end}
label.f{display:grid;gap:6px;font-size:12px;color:var(--on-surface-variant);font-weight:650}
.editgrid{display:grid;grid-template-columns:repeat(auto-fit,minmax(150px,1fr));gap:10px;margin:10px 0}
.ep-row{display:flex;gap:10px;align-items:center}.ep-row pre{flex:1}
.usage-head{display:flex;justify-content:space-between;gap:12px;align-items:baseline}
.usage-value{font-size:22px;font-weight:800;letter-spacing:-.5px}
</style>`
