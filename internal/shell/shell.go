// Package shell is the common sidebar for the application's own
// top-level pages (Playground, Datos, Uso, Cuenta). Those pages
// live outside /admin because Halogen's renderer treats sidebar
// URLs under the panel path as Inertia visits, so they cannot
// reuse the panel sidebar; this shell mirrors it instead: same
// entries, same order, same dark-lime look, Lucide icons embedded
// as inline SVG (internal/icons; no CDN).
package shell

import (
	"html"
	"strings"

	"app/internal/icons"
)

// Item is one sidebar entry. Key identifies the active page.
type Item struct {
	Key, Label, URL, Icon string
}

// Items mirrors the Halogen panel sidebar: dashboard home first
// (the panel brand), then the resources and own pages in their
// NavigationSort order.
var Items = []Item{
	{"panel", "Panel", "/admin", "layout-dashboard"},
	{"playground", "Playground", "/playground", "messages-square"},
	{"api-keys", "Claves API", "/admin/api-keys", "key-round"},
	{"models", "Modelos", "/admin/models", "sparkles"},
	{"profiles", "Perfiles", "/admin/profiles", "users"},
	{"fallback", "Orden auto", "/admin/fallback", "route"},
	{"profile-models", "Modelos de perfil", "/admin/profile-models", "list-ordered"},
	{"media-models", "Modelos media", "/admin/media-models", "images"},
	{"search-engines", "Búsqueda", "/admin/search-engines", "search"},
	{"decision-models", "Decisiones", "/admin/decision-models", "scale"},
	{"specialist-models", "Especialistas", "/admin/specialist-models", "languages"},
	{"uso", "Uso", "/uso", "activity"},
	{"datos", "Datos", "/datos", "database"},
	{"ajustes", "Ajustes", "/ajustes", "zap"},
	{"cuenta", "Cuenta", "/cuenta", "circle-user-round"},
}

// Style is the shell CSS. Pages put class="gshell" on <body>,
// wrap their content in <div class="g-main"> and include Script
// before </body>. The sidebar is sticky on desktop and an
// off-canvas drawer (MenuButton + backdrop) on mobile.
const Style = `<style>
body.gshell{display:flex;margin:0;min-height:100vh}
.g-side{width:248px;flex:none;position:sticky;top:0;height:100dvh;display:flex;flex-direction:column;background:#10130f;border-right:1px solid #232a20;color:#e8ede4;font-family:ui-sans-serif,system-ui,-apple-system,"Segoe UI",Roboto,Inter,Arial,sans-serif;z-index:30}
.g-brand{padding:18px 18px 12px;display:flex;align-items:center;gap:10px}
.g-brand .g-mark{width:32px;height:32px;flex:none;display:block}
.g-brand .g-name{font-weight:700;letter-spacing:.01em}
.g-brand .g-sub{color:#9aa695;font-size:12.5px}
.g-nav{padding:6px 12px 12px;display:flex;flex-direction:column;gap:2px;overflow-y:auto;flex:1;min-height:0;scrollbar-width:none}
.g-nav::-webkit-scrollbar{display:none}
.g-nav a{color:#9aa695;text-decoration:none;padding:8px 10px;border-radius:9px;font-size:14px;display:flex;gap:9px;align-items:center}
.g-nav a:hover{background:#151a14;color:#e8ede4}
.g-nav a.active{background:#151a14;color:#a3e635;font-weight:600}
.g-nav a .lucide{width:17px;height:17px;flex:none}
.g-foot{padding:12px;border-top:1px solid #232a20}
.g-foot form{margin:0}
.g-foot button{width:100%;background:transparent;border:1px solid #232a20;color:#9aa695;border-radius:9px;padding:8px 10px;font:inherit;font-size:14px;font-weight:600;cursor:pointer;display:flex;gap:9px;align-items:center}
.g-foot button:hover{color:#ffb4c0;border-color:#6e2430;background:#2b1416}
.g-foot button .lucide{width:17px;height:17px}
.g-main{flex:1;min-width:0;height:100vh;overflow-y:auto}
.g-menu{display:none;background:transparent;border:1px solid #232a20;color:#9aa695;border-radius:10px;padding:8px 10px;cursor:pointer;align-items:center}
.g-menu .lucide{width:18px;height:18px}
#gBackdrop{display:none}
@media(max-width:860px){
.g-side{position:fixed;inset:0 auto 0 0;transform:translateX(-102%);transition:transform .22s ease;box-shadow:24px 0 60px rgba(0,0,0,.5)}
.g-side.open{transform:none}
#gBackdrop.open{display:block;position:fixed;inset:0;z-index:25;background:rgba(0,0,0,.55)}
.g-menu{display:inline-flex}
.g-main{height:auto;overflow:visible}
}
</style>`

// Script wires the mobile drawer (MenuButton + backdrop).
const Script = `<script>
function gToggleSide(){var s=document.getElementById("gSide"),b=document.getElementById("gBackdrop");if(s)s.classList.toggle("open");if(b)b.classList.toggle("open");}
document.addEventListener("DOMContentLoaded",function(){var b=document.getElementById("gBackdrop");if(b)b.addEventListener("click",gToggleSide);});
</script>`

// MenuButton opens the drawer on mobile; hidden on desktop.
var MenuButton = `<button type="button" class="g-menu" onclick="gToggleSide()" title="Menú" aria-label="Abrir menú">` + icons.SVG("panel-left") + `</button>`

// Sidebar renders the full navigation with active highlighted and
// a logout form (POST /logout with the session CSRF token).
func Sidebar(active, csrfToken string) string {
	var b strings.Builder
	b.WriteString(`<aside class="g-side" id="gSide">
<div class="g-brand"><img class="g-mark" src="/favicon.svg" alt="GoLLM-API" width="32" height="32"><div><div class="g-name">GoLLM-API</div><div class="g-sub">gateway de providers free</div></div></div>
<nav class="g-nav" aria-label="Principal">`)
	for _, it := range Items {
		cls, current := "", ""
		if it.Key == active {
			cls, current = ` class="active"`, ` aria-current="page"`
		}
		b.WriteString(`<a href="` + it.URL + `"` + cls + current + `>` + icons.SVG(it.Icon) + it.Label + `</a>`)
	}
	b.WriteString(`</nav>
<div class="g-foot"><form method="post" action="/logout"><input type="hidden" name="_token" value="` +
		html.EscapeString(csrfToken) +
		`"><button type="submit">` + icons.SVG("log-out") + `Cerrar sesión</button></form></div>
</aside><div id="gBackdrop"></div>`)
	return b.String()
}
