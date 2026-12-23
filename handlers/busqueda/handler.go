// Package busqueda es la pagina propia /busqueda: los providers de
// busqueda web del original (Tavily, Exa, Firecrawl, Linkup,
// Parallel, SerpSearch, Keenable, Brave Search, Outcrawl,
// TinyFish) mas relays custom con forma Tavily, con estado por
// motor, orden de failover, activar/desactivar y prueba. Las
// claves se agregan en Claves API (seccion Busqueda web); aqui se
// gestiona el motor. Sin tablas nuevas: motores incluidos y orden
// en settings, relays en media_models como el original.
package busqueda

import (
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"strings"

	"go.laravel.com/auth"
	"go.laravel.com/web"

	"app/internal/icons"
	"app/internal/llmapi"
	"app/internal/platformicons"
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

func jsonError(status int, message string) *web.Response {
	res := web.JSON(map[string]any{"error": map[string]string{"message": message}})
	res.WithStatus(status)
	return res
}

func requireUser(r *web.Request) *web.Response {
	if currentUser(r) == nil {
		return jsonError(http.StatusUnauthorized, "Inicia sesión primero.")
	}
	return nil
}

// Show renders /busqueda.
func Show(r *web.Request) *web.Response {
	if currentUser(r) == nil {
		return web.Redirect("/login")
	}
	engines, err := llmapi.DBStore{}.SearchEngines(r)
	if err != nil {
		return web.Fail(err)
	}
	token := ""
	if r.HasSession() {
		token = r.Session().Token()
	}
	return shell.Page(page(token, engines))
}

type motorInput struct {
	Platform string `json:"platform"`
	Engine   string `json:"engine"`
	Accion   string `json:"accion"`
}

// Motor sube/baja un motor en el orden de failover o lo
// activa/desactiva.
func Motor(r *web.Request) *web.Response {
	if denied := requireUser(r); denied != nil {
		return denied
	}
	var in motorInput
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if json.Unmarshal(raw, &in) != nil || in.Platform == "" || in.Engine == "" {
		return jsonError(http.StatusBadRequest, "Falta el motor.")
	}
	var ok bool
	var err error
	switch in.Accion {
	case "subir":
		ok, err = llmapi.MoveSearchEngineByKey(r, in.Platform, in.Engine, -1)
	case "bajar":
		ok, err = llmapi.MoveSearchEngineByKey(r, in.Platform, in.Engine, 1)
	case "activar":
		ok, err = llmapi.SetSearchEngineEnabled(r, in.Platform, in.Engine, true)
	case "desactivar":
		ok, err = llmapi.SetSearchEngineEnabled(r, in.Platform, in.Engine, false)
	default:
		return jsonError(http.StatusBadRequest, "Acción no conocida.")
	}
	if err != nil {
		return web.Fail(err)
	}
	if !ok {
		return jsonError(http.StatusBadRequest, "Ese motor no se puede mover o no existe.")
	}
	return web.JSON(map[string]any{"ok": true})
}

type probarInput struct {
	Engine string `json:"engine"`
	Query  string `json:"query"`
}

// Probar ejecuta una busqueda real fijada a ese motor (1 resultado,
// como la prueba del dashboard original). Gasta una busqueda del
// provider; la pagina lo avisa antes.
func Probar(r *web.Request) *web.Response {
	if denied := requireUser(r); denied != nil {
		return denied
	}
	var in probarInput
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if json.Unmarshal(raw, &in) != nil || strings.TrimSpace(in.Engine) == "" {
		return jsonError(http.StatusBadRequest, "Falta el motor.")
	}
	query := strings.TrimSpace(in.Query)
	if query == "" {
		query = "GoLLM-API"
	}
	if len([]rune(query)) > 400 {
		return jsonError(http.StatusBadRequest, "La consulta va hasta 400 caracteres.")
	}
	res := llmapi.DBService().RunSearch(r, query, llmapi.SearchOptions{
		MaxResults: 3, Engine: strings.TrimSpace(in.Engine), ClientAgent: "dashboard",
	})
	out := web.JSON(json.RawMessage(res.Body))
	out.WithStatus(res.Status)
	return out
}

type relayInput struct {
	Nombre  string `json:"nombre"`
	BaseURL string `json:"baseUrl"`
	Clave   string `json:"clave"`
	Engine  string `json:"engine"`
}

// RelayCrear registra un relay custom (forma Tavily).
func RelayCrear(r *web.Request) *web.Response {
	if denied := requireUser(r); denied != nil {
		return denied
	}
	var in relayInput
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if json.Unmarshal(raw, &in) != nil {
		return jsonError(http.StatusBadRequest, "JSON no válido.")
	}
	engineID, err := llmapi.CreateSearchRelay(r, in.Nombre, in.BaseURL, in.Clave)
	if err != nil {
		return jsonError(http.StatusBadRequest, err.Error())
	}
	return web.JSON(map[string]any{"ok": true, "engine": engineID})
}

// RelayBorrar quita la fila del relay; su clave queda en Claves API.
func RelayBorrar(r *web.Request) *web.Response {
	if denied := requireUser(r); denied != nil {
		return denied
	}
	var in relayInput
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if json.Unmarshal(raw, &in) != nil || strings.TrimSpace(in.Engine) == "" {
		return jsonError(http.StatusBadRequest, "Falta el relay.")
	}
	ok, err := llmapi.DeleteSearchRelay(r, strings.TrimSpace(in.Engine))
	if err != nil {
		return web.Fail(err)
	}
	if !ok {
		return jsonError(http.StatusNotFound, "Ese relay ya no existe.")
	}
	return web.JSON(map[string]any{"ok": true})
}

// estado resume el motor para la tarjeta.
func estado(e llmapi.SearchEngine) (clase, texto string) {
	info, _ := llmapi.SearchPlatform(e.Platform)
	switch {
	case !e.Enabled:
		return "bad", "Desactivado"
	case e.ProviderDisabled:
		return "bad", "Provider desactivado en Claves API"
	case e.HealthyKeyCount > 0:
		return "ok", "Listo para buscar"
	case e.KeyCount > 0:
		return "bad", "Clave con error: revísala en Claves API"
	case info.Keyless:
		return "warn", "Sin activar: funciona sin clave"
	default:
		return "warn", "Falta la clave"
	}
}

func page(csrfToken string, engines []llmapi.SearchEngine) string {
	listos := 0
	for _, e := range engines {
		if e.Enabled && !e.ProviderDisabled && e.HealthyKeyCount > 0 {
			listos++
		}
	}
	var cards strings.Builder
	for i, e := range engines {
		cards.WriteString(cardHTML(i, e))
	}
	doc := `<!DOCTYPE html>
<html lang="es"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Búsqueda · GoLLM-API</title>
<link rel="icon" type="image/svg+xml" href="/favicon.svg">` + styleBlock + shell.Style + `</head>
<body class="gshell">` + shell.Sidebar("busqueda", csrfToken) + `<div class="g-main"><main>
<header class="top">` + shell.MenuButton + `<h1><i data-lucide="search"></i>Búsqueda web</h1></header>
<p class="sub">Los providers de búsqueda del original, en orden de failover: se prueba el primero listo y, si falla o se agota, sigue el siguiente. Sirven para <code>POST /v1/search</code>, <code>GET /v1/search/engines</code> y la herramienta <code>web_search</code> del chat, Responses y Messages. Las claves se agregan en <a href="/claves-api#busqueda-web">Claves API</a> (sección Búsqueda web); Parallel y Keenable funcionan sin clave. ` +
		fmt.Sprintf(`<b>%d de %d motores listos.</b>`, listos, len(engines)) + `</p>
<div class="lista">` + cards.String() + `</div>
<section class="card">
<h2><i data-lucide="plus"></i>Relay propio</h2>
<p class="sub">Un endpoint tuyo que hable la forma de Tavily en <code>POST {URL base}/search</code> con <code>Authorization: Bearer</code>, como los relays custom del original. Va primero en la cadena. La clave es opcional: en blanco se guarda el centinela sin clave.</p>
<form id="relayForm" autocomplete="off">
<div class="field"><label for="rNombre">Nombre</label><input type="text" id="rNombre" maxlength="80" placeholder="p. ej. Mi relay" autocomplete="off" data-bwignore="true" data-lpignore="true"></div>
<div class="field"><label for="rBase">URL base</label><input type="text" id="rBase" placeholder="https://mi-relay.example.com" autocomplete="off" data-bwignore="true" data-lpignore="true"></div>
<div class="field"><label for="rClave">Clave (opcional)</label><input type="password" id="rClave" placeholder="En blanco = sin clave" autocomplete="off" data-bwignore="true" data-lpignore="true"></div>
<div class="row"><button type="submit" class="btn"><i data-lucide="plus"></i>Agregar relay</button></div>
</form>
</section>
<div class="out" id="out" role="status"></div>
</main></div>` + shell.Script + `
<script>
const CSRF = "__CSRF__";
const $ = id => document.getElementById(id);
async function apiJSON(path, opts) {
  opts = opts || {};
  opts.headers = Object.assign({"X-CSRF-TOKEN": CSRF, "Content-Type": "application/json"}, opts.headers || {});
  const res = await fetch(path, opts);
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error((data.error && data.error.message) || ("HTTP " + res.status));
  return data;
}
function show(text, isError) {
  const el = $("out");
  el.textContent = text;
  el.className = "out" + (isError ? " error" : "");
}
document.querySelectorAll("button[data-motor]").forEach(el => {
  el.addEventListener("click", async () => {
    el.disabled = true;
    try {
      await apiJSON("/busqueda/motor", {method: "POST", body: JSON.stringify({platform: el.dataset.platform, engine: el.dataset.engine, accion: el.dataset.motor})});
      location.reload();
    } catch (e) { show(e.message, true); el.disabled = false; }
  });
});
document.querySelectorAll("button[data-activar-sin-clave]").forEach(el => {
  el.addEventListener("click", async () => {
    el.disabled = true;
    try {
      const data = await apiJSON("/claves-api/keys", {method: "POST", body: JSON.stringify({platform: el.dataset.activarSinClave, label: "", plainKey: "", enabled: true})});
      show(data.yaActivado ? "Ya estaba activado sin clave." : "Activado sin clave: ya puede buscar.");
      location.reload();
    } catch (e) { show(e.message, true); el.disabled = false; }
  });
});
document.querySelectorAll("button[data-probar]").forEach(el => {
  el.addEventListener("click", async () => {
    const caja = document.getElementById("prueba-" + el.dataset.probar);
    const input = caja.querySelector("input");
    const salida = caja.querySelector(".prueba-out");
    el.disabled = true;
    salida.textContent = "Buscando…";
    try {
      const data = await apiJSON("/busqueda/probar", {method: "POST", body: JSON.stringify({engine: el.dataset.probar, query: input.value})});
      const lineas = (data.results || []).map((h, i) => (i + 1) + ". " + (h.title || h.url) + " — " + h.url);
      salida.textContent = "OK vía " + data.provider + " (" + data.engine + "):\n" + lineas.join("\n");
    } catch (e) { salida.textContent = "Error: " + e.message; }
    el.disabled = false;
  });
});
document.querySelectorAll("button[data-borrar-relay]").forEach(el => {
  el.addEventListener("click", async () => {
    if (!confirm("¿Borrar este relay? Su clave queda en Claves API.")) return;
    el.disabled = true;
    try {
      await apiJSON("/busqueda/relay/borrar", {method: "POST", body: JSON.stringify({engine: el.dataset.borrarRelay})});
      location.reload();
    } catch (e) { show(e.message, true); el.disabled = false; }
  });
});
$("relayForm").addEventListener("submit", async ev => {
  ev.preventDefault();
  try {
    await apiJSON("/busqueda/relay", {method: "POST", body: JSON.stringify({nombre: $("rNombre").value, baseUrl: $("rBase").value, clave: $("rClave").value})});
    location.reload();
  } catch (e) { show(e.message, true); }
});
</script>
</body></html>`
	doc = strings.Replace(doc, "__CSRF__", html.EscapeString(csrfToken), 1)
	return icons.Inline(doc)
}

func cardHTML(pos int, e llmapi.SearchEngine) string {
	info, esBusqueda := llmapi.SearchPlatform(e.Platform)
	clase, texto := estado(e)
	nombre := e.DisplayName
	if nombre == "" {
		nombre = e.Platform
	}
	cupo := e.QuotaLabel
	if cupo == "" && esBusqueda {
		cupo = info.QuotaLabel
	}
	origen := "catálogo"
	if e.Included {
		origen = "incluido"
	} else if e.Source == "user" {
		origen = "propio"
	}
	var acciones strings.Builder
	if esBusqueda {
		acciones.WriteString(fmt.Sprintf(`<a class="btn-ghost" href="/claves-api/%s"><i data-lucide="key-round"></i>Claves</a>`, html.EscapeString(e.Platform)))
		if info.Keyless && e.KeyCount == 0 {
			acciones.WriteString(fmt.Sprintf(`<button type="button" class="btn-ghost" data-activar-sin-clave="%s"><i data-lucide="zap"></i>Activar sin clave</button>`, html.EscapeString(e.Platform)))
		}
		if url := llmapi.SignupURL(e.Platform); url != "" {
			acciones.WriteString(fmt.Sprintf(`<a class="btn-ghost" href="%s" target="_blank" rel="noopener noreferrer"><i data-lucide="external-link"></i>Crear cuenta / Obtener clave</a>`, html.EscapeString(url)))
		}
	}
	acciones.WriteString(fmt.Sprintf(`<button type="button" class="btn-ghost" data-motor="subir" data-platform="%s" data-engine="%s" title="Subir en el orden"><i data-lucide="arrow-up"></i>Subir</button>`, html.EscapeString(e.Platform), html.EscapeString(e.ModelID)))
	acciones.WriteString(fmt.Sprintf(`<button type="button" class="btn-ghost" data-motor="bajar" data-platform="%s" data-engine="%s" title="Bajar en el orden"><i data-lucide="arrow-down"></i>Bajar</button>`, html.EscapeString(e.Platform), html.EscapeString(e.ModelID)))
	if e.Enabled {
		acciones.WriteString(fmt.Sprintf(`<button type="button" class="btn-ghost" data-motor="desactivar" data-platform="%s" data-engine="%s"><i data-lucide="power"></i>Desactivar</button>`, html.EscapeString(e.Platform), html.EscapeString(e.ModelID)))
	} else {
		acciones.WriteString(fmt.Sprintf(`<button type="button" class="btn-ghost" data-motor="activar" data-platform="%s" data-engine="%s"><i data-lucide="power"></i>Activar</button>`, html.EscapeString(e.Platform), html.EscapeString(e.ModelID)))
	}
	if e.Platform == "custom" && e.Source == "user" {
		acciones.WriteString(fmt.Sprintf(`<button type="button" class="btn-ghost danger" data-borrar-relay="%s"><i data-lucide="trash-2"></i>Borrar relay</button>`, html.EscapeString(e.ModelID)))
	}
	relayNota := ""
	if e.Platform == "custom" {
		relayNota = ` · relay propio, va primero en la cadena`
	}
	return fmt.Sprintf(`<article class="card motor">
<div class="card-head"><span class="pos">%d</span><img class="fav" src="%s" alt="" width="28" height="28">
<div><h3>%s</h3><span class="muted mono">%s · %s · %s%s</span></div>
<span class="badge %s">%s</span></div>
<p class="counts">%s · %d clave(s), %d lista(s) · %d búsqueda(s) este mes</p>
<div class="row">%s</div>
<div class="prueba" id="prueba-%s">
<input type="text" maxlength="400" placeholder="Consulta de prueba (gasta una búsqueda del provider)" aria-label="Consulta de prueba" autocomplete="off" data-bwignore="true" data-lpignore="true">
<button type="button" class="btn-ghost" data-probar="%s"><i data-lucide="play"></i>Probar</button>
<pre class="prueba-out muted"></pre>
</div>
</article>`,
		pos+1, html.EscapeString(platformicons.URL(e.Platform)),
		html.EscapeString(nombre), html.EscapeString(e.Platform),
		html.EscapeString(e.ModelID), html.EscapeString(origen), relayNota,
		clase, html.EscapeString(texto),
		html.EscapeString(cupo), e.KeyCount, e.HealthyKeyCount, e.SearchesThisMonth,
		acciones.String(), html.EscapeString(e.ModelID), html.EscapeString(e.ModelID))
}

const styleBlock = `<style>
:root{--bg:#0c0f0a;--card:#141a10;--border:#2a331f;--text:#e8f0dc;--muted:#9db08a;--lime:#a3e635;--danger:#f87171;--warn:#fbbf24}
*{box-sizing:border-box}body{margin:0;background:var(--bg);color:var(--text);font-family:system-ui,-apple-system,"Segoe UI",sans-serif}
main{max-width:1080px;margin:0 auto;padding:28px 20px 48px;display:grid;gap:16px}
.top{display:flex;align-items:center;gap:12px;flex-wrap:wrap}
.top h1{font-size:24px;margin:0;display:flex;align-items:center;gap:9px;flex:1}
.top h1 svg{width:24px;height:24px;color:var(--lime)}
h2{font-size:17px;margin:0 0 8px;display:flex;align-items:center;gap:8px}
h2 svg{width:18px;height:18px;color:var(--lime)}
h3{font-size:15px;margin:0}
.sub{color:var(--muted);font-size:14px;margin:0;line-height:1.5}
.sub a{color:var(--lime)}
.lista{display:grid;gap:12px}
.card{background:var(--card);border:1px solid var(--border);border-radius:14px;padding:16px;display:grid;gap:10px}
.card-head{display:flex;align-items:center;gap:10px;flex-wrap:wrap}
.card-head .fav{border-radius:7px}
.pos{color:var(--muted);font-weight:700;min-width:22px;text-align:center}
.muted{color:var(--muted)} .mono{font-family:ui-monospace,Consolas,monospace;font-size:12.5px}
.counts{margin:0;font-size:14px;color:var(--muted)}
.badge{margin-left:auto;border:1px solid var(--border);border-radius:99px;padding:3px 10px;font-size:12.5px;font-weight:600}
.badge.ok{color:var(--lime)} .badge.warn{color:var(--warn)} .badge.bad{color:var(--danger)}
.row{display:flex;gap:8px;flex-wrap:wrap;align-items:center}
.btn,.btn-ghost{display:inline-flex;align-items:center;gap:7px;border-radius:10px;padding:8px 13px;font:inherit;font-size:14px;font-weight:600;cursor:pointer;text-decoration:none}
.btn{background:var(--lime);color:#16210a;border:1px solid transparent}
.btn-ghost{background:transparent;color:var(--text);border:1px solid var(--border)}
.btn-ghost:hover{border-color:var(--lime);color:var(--lime)}
.btn-ghost.danger:hover{border-color:var(--danger);color:var(--danger)}
.btn svg,.btn-ghost svg{width:16px;height:16px}
button:disabled{opacity:.55;cursor:wait}
.prueba{display:flex;gap:8px;flex-wrap:wrap;align-items:center}
.prueba input{flex:1;min-width:240px;padding:9px 11px;border-radius:10px;border:1px solid var(--border);background:#0f130c;color:var(--text);font:inherit}
.prueba-out{flex-basis:100%;margin:0;white-space:pre-wrap;font-size:13px}
.field{display:grid;gap:5px;margin-bottom:10px}
.field label{font-size:13px;color:var(--muted);font-weight:600}
.field input{padding:9px 11px;border-radius:10px;border:1px solid var(--border);background:#0f130c;color:var(--text);font:inherit}
.out{font-size:14px;min-height:20px}.out.error{color:var(--danger)}
code{font-family:ui-monospace,Consolas,monospace;font-size:12.5px}
</style>`
