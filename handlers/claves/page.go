package claves

import (
	"fmt"
	"html"
	"net/url"
	"strings"

	"app/internal/icons"
	"app/internal/platformicons"
	"app/internal/shell"
)

// page renders the grouped keys UI, server-side: cards per
// platform (favicon, totals, healthy/broken counts), the
// drill-down list for one platform, and the create/edit form.
// Material dark-lime like Datos/Uso; Lucide icons inline, platform
// favicons from /assets/platforms, no CDN, no inline styles.
func page(csrfToken string, groups []group, keys []keyRow, platform, crear string) string {
	var b strings.Builder
	title := "Claves API"
	if platform != "" {
		title = platformName(platform)
	}
	b.WriteString(`<!DOCTYPE html>
<html lang="es"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>` + html.EscapeString(title) + ` · Claves API · GoLLM-API</title>
<link rel="icon" type="image/svg+xml" href="/favicon.svg">` + styleBlock + shell.Style + `</head>
<body class="gshell">` + shell.Sidebar("api-keys", csrfToken) + `<div class="g-main"><main>
<header class="top">` + shell.MenuButton + `<h1><i data-lucide="key-round"></i>Claves API</h1>
<button type="button" class="btn" id="crearBtn"><i data-lucide="plus"></i>Crear clave API</button></header>
`)
	if platform == "" {
		b.WriteString(mainView(groups))
	} else {
		b.WriteString(drillView(platform, groups, keys))
	}
	b.WriteString(formView(crear, platform))
	b.WriteString(`<div class="out" id="out" role="status"></div>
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
const ayudas = {
  google: "Google AI Studio: pega la API key de AI Studio tal cual. Los modelos Gemini free ya están en el catálogo con sus límites rpm/rpd del original.",
  cloudflare: "Cloudflare: pega account_id:api_token (tu Account ID, dos puntos, y el token de Workers AI).",
  custom: "Custom: URL base obligatoria, p. ej. http://127.0.0.1:8080/v1 para tu llama.cpp. Sin key real, pon cualquier texto, p. ej. local."
};
function ayuda() {
  const p = $("fPlatform").value;
  $("fAyuda").textContent = ayudas[p] || "Se cifra al guardar (AES-256-GCM, formato del original) y nunca se muestra de vuelta. En edición, déjala vacía para conservar la actual.";
  $("baseRow").classList.toggle("oculto", p !== "custom");
}
// Combobox propio de proveedor: el popup nativo del <select> se
// cerraba solo al abrir el formulario (foco + scroll suave dentro
// del contenedor .g-main mueven el ancla y el navegador descarta
// el popup). Aquí la lista es DOM propio: abre al clic/foco, se
// filtra escribiendo y solo cierra al elegir, Escape o clic fuera.
const platformBox = $("platformBox");
const platformSearch = $("fPlatformSearch");
const platformList = $("fPlatformList");
const platformOptions = Array.from(document.querySelectorAll("[data-platform-option]"));
function platformLabel(value) {
  const opt = platformOptions.find(el => el.dataset.platform === value);
  return opt ? opt.dataset.label : value;
}
function closePlatformList() {
  platformList.classList.add("oculto");
  platformSearch.setAttribute("aria-expanded", "false");
}
function filterPlatformOptions(showAll) {
  const q = showAll ? "" : platformSearch.value.trim().toLowerCase();
  let visible = 0;
  platformOptions.forEach(el => {
    const show = q === "" || el.dataset.search.includes(q);
    el.classList.toggle("oculto", !show);
    if (show) visible++;
  });
  $("fPlatformEmpty").classList.toggle("oculto", visible !== 0);
}
function openPlatformList(showAll) {
  filterPlatformOptions(showAll);
  platformList.classList.remove("oculto");
  platformSearch.setAttribute("aria-expanded", "true");
}
function syncPlatform(value) {
  $("fPlatform").value = value;
  platformSearch.value = platformLabel(value);
  platformOptions.forEach(el => {
    const selected = el.dataset.platform === value;
    el.setAttribute("aria-selected", selected ? "true" : "false");
    el.classList.toggle("selected", selected);
  });
  closePlatformList();
  ayuda();
}
platformBox.addEventListener("click", ev => ev.stopPropagation());
// El foco NO abre la lista: abrir al enfocar hacía que elegir una
// opción reabriera el selector (el clic devolvía el foco al
// buscador) y la lista abierta tapaba Etiqueta/Clave, así que los
// clics ahí caían en la lista. Abre al clic, al escribir o con
// ArrowDown, como un select nativo; cierra al salir del combobox.
platformSearch.addEventListener("focus", () => platformSearch.select());
platformBox.addEventListener("focusout", ev => {
  if (!platformBox.contains(ev.relatedTarget)) closePlatformList();
});
platformSearch.addEventListener("click", () => openPlatformList(true));
platformSearch.addEventListener("input", () => openPlatformList(false));
platformSearch.addEventListener("keydown", ev => {
  if (ev.key === "Escape") { closePlatformList(); syncPlatform($("fPlatform").value); }
  if (ev.key === "ArrowDown") {
    ev.preventDefault();
    openPlatformList(platformSearch.value === platformLabel($("fPlatform").value));
    const first = platformOptions.find(el => !el.classList.contains("oculto"));
    if (first) first.focus();
  }
});
platformOptions.forEach(el => {
  // mousedown sin foco: el botón de la opción no roba el foco.
  el.addEventListener("mousedown", ev => ev.preventDefault());
  el.addEventListener("click", ev => {
    ev.preventDefault();
    ev.stopPropagation();
    syncPlatform(el.dataset.platform);
    // Foco al siguiente campo, no de vuelta al buscador: eso
    // reabría la lista sobre Etiqueta/Clave.
    $("fLabel").focus({preventScroll: true});
  });
});
document.addEventListener("click", ev => {
  if (!platformBox.contains(ev.target)) closePlatformList();
});
function mostrarForm(foco) {
  $("formCard").classList.remove("oculto");
  // Scroll instantáneo y foco sin desplazamiento: nada se mueve
  // después de abrir, así la lista de proveedores no se cierra.
  $("formCard").scrollIntoView({behavior: "auto", block: "start"});
  foco.focus({preventScroll: true});
}
function abrirCrear(platform) {
  $("formTitle").textContent = "Crear clave API";
  $("fId").value = "";
  syncPlatform(platform || $("fPlatform").value);
  $("fLabel").value = "";
  $("fKey").value = "";
  $("fKey").required = true;
  $("fBase").value = "";
  $("fEnabled").checked = true;
  $("fCapReq").value = "";
  $("fCapTok").value = "";
  mostrarForm(platform ? $("fKey") : platformSearch);
  if (!platform) openPlatformList(true);
}
function abrirEditar(btn) {
  const d = btn.dataset;
  $("formTitle").textContent = "Editar clave API";
  $("fId").value = d.id;
  syncPlatform(d.platform);
  $("fLabel").value = d.label || "";
  $("fKey").value = "";
  $("fKey").required = false;
  $("fBase").value = d.base || "";
  $("fEnabled").checked = d.enabled === "1";
  $("fCapReq").value = d.capreq && d.capreq !== "0" ? d.capreq : "";
  $("fCapTok").value = d.captok && d.captok !== "0" ? d.captok : "";
  if (d.base) $("baseRow").classList.remove("oculto");
  mostrarForm($("fLabel"));
}
$("crearBtn").onclick = () => abrirCrear("");
document.querySelectorAll("[data-crear]").forEach(el => {
  el.addEventListener("click", ev => { ev.preventDefault(); abrirCrear(el.dataset.crear); });
});
document.querySelectorAll("[data-editar]").forEach(el => {
  el.addEventListener("click", () => abrirEditar(el));
});
$("cancelBtn").onclick = () => $("formCard").classList.add("oculto");
$("keyForm").addEventListener("submit", async ev => {
  ev.preventDefault();
  if (platformSearch.value !== platformLabel($("fPlatform").value)) {
    const q = platformSearch.value.trim().toLowerCase();
    const exact = platformOptions.find(el =>
      el.dataset.platform === q || el.dataset.label.toLowerCase() === q);
    if (!exact) {
      show("Elige un proveedor de la lista.", true);
      openPlatformList(false);
      platformSearch.focus({preventScroll: true});
      return;
    }
    syncPlatform(exact.dataset.platform);
  }
  const cap = id => $(id).value === "" ? null : Number($(id).value);
  const body = {
    platform: $("fPlatform").value,
    label: $("fLabel").value,
    plainKey: $("fKey").value,
    baseUrl: $("fBase").value,
    enabled: $("fEnabled").checked,
    monthlyRequestCap: cap("fCapReq"),
    monthlyTokenCap: cap("fCapTok")
  };
  const id = $("fId").value;
  try {
    const data = await apiJSON(id ? "/claves-api/keys/" + id : "/claves-api/keys",
      {method: id ? "PUT" : "POST", body: JSON.stringify(body)});
    show(id ? "Clave actualizada." : "Clave creada para " + data.platform + ".");
    location.href = "/claves-api/" + encodeURIComponent(data.platform);
  } catch (e) { show(e.message, true); }
});
document.querySelectorAll("[data-probar]").forEach(el => {
  el.addEventListener("click", async () => {
    el.disabled = true;
    try {
      const data = await apiJSON("/claves-api/keys/" + el.dataset.probar + "/probar", {method: "POST", body: "{}"});
      show(data.status === "healthy" ? "Key sana: el proveedor la acepta." : "Key " + data.status + ": " + (data.error || ""), data.status !== "healthy");
      setTimeout(() => location.reload(), 900);
    } catch (e) { show(e.message, true); el.disabled = false; }
  });
});
document.querySelectorAll("[data-borrar]").forEach(el => {
  el.addEventListener("click", async () => {
    if (!confirm("¿Borrar esta clave API? No se puede deshacer.")) return;
    try {
      await apiJSON("/claves-api/keys/" + el.dataset.borrar, {method: "DELETE", body: "{}"});
      show("Clave borrada.");
      location.reload();
    } catch (e) { show(e.message, true); }
  });
});
const buscador = $("buscar");
if (buscador) {
  buscador.addEventListener("input", () => {
    const q = buscador.value.trim().toLowerCase();
    document.querySelectorAll("[data-buscar]").forEach(el => {
      el.classList.toggle("oculto", q !== "" && !el.dataset.buscar.includes(q));
    });
    const sin = $("sinClaves");
    if (sin && q !== "") sin.open = true;
  });
}
const crearInicial = $("formCard").dataset.crear;
if (crearInicial) abrirCrear(crearInicial);
</script>
</body></html>`)
	s := strings.Replace(b.String(), "__CSRF__", html.EscapeString(csrfToken), 1)
	return icons.Inline(s)
}

func countsLine(g group) string {
	if g.Total == 0 {
		return `<span class="muted">Sin claves</span>`
	}
	parts := []string{fmt.Sprintf("%d en total", g.Total)}
	if g.Bien > 0 {
		parts = append(parts, fmt.Sprintf(`<span class="ok">%d funciona%s</span>`, g.Bien, plural(g.Bien)))
	}
	if g.SinProbar > 0 {
		parts = append(parts, fmt.Sprintf(`<span class="warn">%d sin probar</span>`, g.SinProbar))
	}
	if g.Mal > 0 {
		parts = append(parts, fmt.Sprintf(`<span class="bad">%d no funciona%s</span>`, g.Mal, plural(g.Mal)))
	}
	line := strings.Join(parts, " · ")
	if g.Motivos != "" {
		line += `<br><span class="muted">` + html.EscapeString(g.Motivos) + `</span>`
	}
	return line
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "n"
}

func cardHTML(g group, compact bool) string {
	cls := "card"
	if compact {
		cls = "card compact"
	}
	search := strings.ToLower(g.Name + " " + g.Platform + " " + g.Kind)
	return fmt.Sprintf(`<article class="%s" data-buscar="%s">
<div class="card-head"><img class="fav" src="%s" alt="" width="28" height="28">
<div><h3><a href="/claves-api/%s">%s</a></h3><span class="muted mono">%s · %s</span></div></div>
<p class="counts">%s</p>
<div class="row"><a class="btn-ghost" href="/claves-api/%s">Ver claves</a>
<button type="button" class="btn-ghost" data-crear="%s"><i data-lucide="plus"></i>Crear clave API</button></div>
</article>`,
		cls, html.EscapeString(search), platformicons.URL(g.Platform),
		url.PathEscape(g.Platform), html.EscapeString(g.Name),
		html.EscapeString(g.Platform), html.EscapeString(g.Kind),
		countsLine(g), url.PathEscape(g.Platform), html.EscapeString(g.Platform))
}

func mainView(groups []group) string {
	var con, sin []group
	var google *group
	total, bien, mal := 0, 0, 0
	for i := range groups {
		g := groups[i]
		total += g.Total
		bien += g.Bien
		mal += g.Mal
		if g.Total > 0 {
			con = append(con, g)
		} else if g.Platform == "google" {
			gg := g
			google = &gg
		} else {
			sin = append(sin, g)
		}
	}
	var b strings.Builder
	b.WriteString(fmt.Sprintf(`<p class="sub">%d claves en %d plataformas · %d funcionan · %d no funcionan. Entra a una plataforma para probar, editar o borrar sus claves.</p>
<div class="row buscador"><i data-lucide="search"></i><input type="search" id="buscar" placeholder="Buscar plataforma…" aria-label="Buscar plataforma" autocomplete="off" data-bwignore="true" data-lpignore="true"></div>
`, total, len(con), bien, mal))
	if len(con) == 0 {
		b.WriteString(`<p class="muted">Todavía no hay claves. Crea la primera con el botón de arriba o desde una plataforma.</p>`)
	} else {
		b.WriteString(`<h2>Con claves</h2><div class="grid">`)
		for _, g := range con {
			b.WriteString(cardHTML(g, false))
		}
		b.WriteString(`</div>`)
	}
	if google != nil {
		// Google AI Studio stays visible even with no keys: it is
		// the free Gemini entry point the owner asked for (§41).
		b.WriteString(`<h2>Google AI Studio</h2><div class="grid">` + cardHTML(*google, false) + `</div>
<p class="muted">Modelos Gemini free ya sembrados en el catálogo con los límites rpm/rpd del original; solo falta pegar tu clave de AI Studio.</p>`)
	}
	b.WriteString(fmt.Sprintf(`<details id="sinClaves"><summary>Plataformas sin claves (%d)</summary><div class="grid">`, len(sin)))
	for _, g := range sin {
		b.WriteString(cardHTML(g, true))
	}
	b.WriteString(`</div></details>`)
	return b.String()
}

func statusBadge(k keyRow) string {
	bucket, reason := classify(k)
	switch bucket {
	case "bien":
		return `<span class="badge ok">Funciona</span>`
	case "sinProbar":
		return `<span class="badge warn">Sin probar</span>`
	default:
		return `<span class="badge bad">No funciona · ` + html.EscapeString(reason) + `</span>`
	}
}

func capText(cap int64) string {
	if cap <= 0 {
		return "sin límite"
	}
	return fmt.Sprintf("%d", cap)
}

func drillView(platform string, groups []group, keys []keyRow) string {
	var mine []keyRow
	for _, k := range keys {
		if k.Platform == platform {
			mine = append(mine, k)
		}
	}
	var g group
	for _, candidate := range groups {
		if candidate.Platform == platform {
			g = candidate
		}
	}
	var b strings.Builder
	b.WriteString(fmt.Sprintf(`<p class="sub"><a href="/claves-api"><i data-lucide="chevron-left"></i>Todas las plataformas</a></p>
<div class="card-head grande"><img class="fav" src="%s" alt="" width="36" height="36">
<div><h2>%s</h2><span class="muted mono">%s · %s</span></div></div>
<p class="counts">%s</p>
<div class="row"><button type="button" class="btn" data-crear="%s"><i data-lucide="plus"></i>Crear clave API</button></div>
`, platformicons.URL(platform), html.EscapeString(platformName(platform)),
		html.EscapeString(platform), html.EscapeString(g.Kind), countsLine(g),
		html.EscapeString(platform)))
	if platform == "google" {
		b.WriteString(`<p class="muted">Pega tu API key de Google AI Studio: los modelos Gemini free del catálogo (Flash, Flash-Lite, Gemma y previews) ya traen los límites free rpm/rpd/tpm del original y la ventana diaria de Pacífico.</p>`)
	}
	if len(mine) == 0 {
		b.WriteString(`<p class="muted">Esta plataforma todavía no tiene claves.</p>`)
		return b.String()
	}
	b.WriteString(`<div class="tabla"><table><tr><th>Etiqueta</th><th>Clave</th><th>Estado</th><th>Tope pet./mes</th><th>Tope tok./mes</th><th>Probada</th><th></th></tr>`)
	for _, k := range mine {
		label := k.Label
		if label == "" {
			label = "(sin etiqueta)"
		}
		enabled := "0"
		if k.Enabled {
			enabled = "1"
		}
		errLine := ""
		if k.LastHealthError != "" {
			errLine = `<br><span class="muted err">` + html.EscapeString(k.LastHealthError) + `</span>`
		}
		baseLine := ""
		if k.BaseURL != "" {
			baseLine = `<br><span class="muted mono">` + html.EscapeString(k.BaseURL) + `</span>`
		}
		b.WriteString(fmt.Sprintf(`<tr><td>%s%s</td><td class="mono">%s</td><td>%s%s</td><td>%s</td><td>%s</td><td>%s</td>
<td><div class="row acciones">
<button type="button" class="btn-ghost" data-probar="%d"><i data-lucide="refresh-cw"></i>Probar</button>
<button type="button" class="btn-ghost" data-editar="1" data-id="%d" data-platform="%s" data-label="%s" data-base="%s" data-enabled="%s" data-capreq="%d" data-captok="%d"><i data-lucide="pencil"></i>Editar</button>
<button type="button" class="btn-ghost danger" data-borrar="%d"><i data-lucide="trash-2"></i>Borrar</button>
</div></td></tr>`,
			html.EscapeString(label), baseLine, html.EscapeString(k.Masked),
			statusBadge(k), errLine, capText(k.MonthlyRequestCap), capText(k.MonthlyTokenCap),
			html.EscapeString(k.LastCheckedAt),
			k.ID, k.ID, html.EscapeString(k.Platform), html.EscapeString(k.Label),
			html.EscapeString(k.BaseURL), enabled, k.MonthlyRequestCap, k.MonthlyTokenCap, k.ID))
	}
	b.WriteString(`</table></div>`)
	return b.String()
}

func formView(crear, platform string) string {
	preselect := crear
	if preselect == "" {
		preselect = platform
	}
	universe := platformUniverse()
	selectedLabel := ""
	var options strings.Builder
	for _, p := range universe {
		label := p.Name + " (" + p.Platform + ")"
		if p.Kind != "chat" && p.Kind != "custom" {
			label += " · " + p.Kind
		}
		if p.Keyless {
			label += " · sin key"
		}
		selected := p.Platform == preselect
		if selected {
			selectedLabel = label
		}
		ariaSelected, cls := "false", "combo-option"
		if selected {
			ariaSelected, cls = "true", "combo-option selected"
		}
		search := strings.ToLower(p.Name + " " + p.Platform + " " + p.Kind + " " + label)
		options.WriteString(fmt.Sprintf(`<button type="button" class="%s" role="option" tabindex="-1" aria-selected="%s" data-platform-option data-platform="%s" data-label="%s" data-search="%s"><img class="fav" src="%s" alt="" width="22" height="22"><span>%s</span></button>`,
			cls, ariaSelected, html.EscapeString(p.Platform),
			html.EscapeString(label), html.EscapeString(search),
			platformicons.URL(p.Platform), html.EscapeString(label)))
	}
	if preselect == "" && len(universe) > 0 {
		// Como el <select> nativo anterior: primera plataforma por
		// defecto si no viene preseleccionada desde una tarjeta.
		preselect = universe[0].Platform
		selectedLabel = universe[0].Name + " (" + universe[0].Platform + ")"
		if universe[0].Kind != "chat" && universe[0].Kind != "custom" {
			selectedLabel += " · " + universe[0].Kind
		}
		if universe[0].Keyless {
			selectedLabel += " · sin key"
		}
	}
	// data-bwignore/data-lpignore + autocomplete=off: los gestores
	// de contraseñas no deben inyectar su menú en este formulario
	// (la clave API no es una contraseña de login). El login no
	// lleva estos atributos y sigue autocompletando.
	const noAutofill = ` autocomplete="off" data-bwignore="true" data-lpignore="true"`
	return `<section class="card form oculto" id="formCard" data-crear="` + html.EscapeString(crear) + `">
<h2 id="formTitle">Crear clave API</h2>
<form id="keyForm" autocomplete="off">
<input type="hidden" id="fId">
<div class="field"><label for="fPlatformSearch">Proveedor</label>
<div class="combo" id="platformBox">
<input type="text" id="fPlatformSearch" value="` + html.EscapeString(selectedLabel) + `" placeholder="Escribe para buscar proveedor…" role="combobox" aria-autocomplete="list" aria-expanded="false" aria-controls="fPlatformList"` + noAutofill + `>
<input type="hidden" id="fPlatform" value="` + html.EscapeString(preselect) + `">
<div class="combo-list oculto" id="fPlatformList" role="listbox" aria-label="Proveedores">` + options.String() + `
<p class="muted combo-empty oculto" id="fPlatformEmpty">Sin proveedores con ese texto.</p>
</div></div></div>
<div class="field"><label for="fLabel">Etiqueta</label><input type="text" id="fLabel" maxlength="120" placeholder="Opcional"` + noAutofill + `></div>
<div class="field"><label for="fKey">Clave API</label><input type="password" id="fKey"` + noAutofill + ` placeholder="Se cifra al guardar; en edición, vacía = conservar"></div>
<p class="muted" id="fAyuda"></p>
<div class="field oculto" id="baseRow"><label for="fBase">URL base (custom)</label><input type="text" id="fBase" placeholder="http://127.0.0.1:8080/v1"` + noAutofill + `></div>
<label class="check" for="fEnabled"><input type="checkbox" id="fEnabled" checked` + noAutofill + `> Habilitada</label>
<div class="field"><label for="fCapReq">Cap mensual de peticiones (opcional)</label><input type="number" id="fCapReq" min="0" placeholder="Vacío = sin límite"` + noAutofill + `></div>
<div class="field"><label for="fCapTok">Cap mensual de tokens (opcional)</label><input type="number" id="fCapTok" min="0" placeholder="Vacío = sin límite"` + noAutofill + `></div>
<div class="row"><button type="submit" class="btn"><i data-lucide="check"></i>Guardar</button>
<button type="button" class="btn-ghost" id="cancelBtn"><i data-lucide="x"></i>Cancelar</button></div>
</form></section>`
}

const styleBlock = `<style>
:root{--bg:#0c0f0a;--card:#141a10;--card2:#1a2113;--border:#2a331f;--text:#e8f0dc;--muted:#9db08a;--lime:#a3e635;--danger:#f87171;--warn:#fbbf24}
*{box-sizing:border-box}body{margin:0;background:var(--bg);color:var(--text);font-family:system-ui,-apple-system,"Segoe UI",sans-serif}
main{max-width:1080px;margin:0 auto;padding:24px;display:grid;gap:16px}
.top{display:flex;align-items:center;gap:12px;flex-wrap:wrap}
.top h1{font-size:22px;margin:0;display:flex;align-items:center;gap:9px;flex:1}
.top h1 svg{width:24px;height:24px;color:var(--lime)}
h2{font-size:17px;margin:10px 0 0;display:flex;align-items:center;gap:8px}
h3{font-size:15px;margin:0}h3 a{color:var(--text);text-decoration:none}h3 a:hover{color:var(--lime)}
.sub{color:var(--muted);font-size:14px;margin:0;line-height:1.5}
.sub a{color:var(--lime);text-decoration:none;display:inline-flex;align-items:center;gap:2px}
.sub a svg{width:16px;height:16px}
.muted{color:var(--muted);font-size:13px}.mono{font-family:ui-monospace,Consolas,monospace;font-size:12px;word-break:break-all}
.grid{display:grid;grid-template-columns:repeat(auto-fill,minmax(300px,1fr));gap:14px}
.card{background:var(--card);border:1px solid var(--border);border-radius:16px;padding:16px;display:grid;gap:10px;align-content:start}
.card.compact{padding:12px;background:var(--card2)}
.card-head{display:flex;gap:12px;align-items:center}
.card-head.grande h2{margin:0;font-size:20px}
.fav{border-radius:8px;background:#fff;object-fit:contain;flex:none}
.counts{margin:0;font-size:14px;line-height:1.55}
.ok{color:var(--lime)}.warn{color:var(--warn)}.bad{color:var(--danger)}
.row{display:flex;flex-wrap:wrap;gap:8px;align-items:center}
.btn{background:var(--lime);color:#141a10;border:0;border-radius:999px;padding:9px 16px;font-weight:600;cursor:pointer;font-size:14px;display:inline-flex;gap:7px;align-items:center}
.btn svg,.btn-ghost svg{width:16px;height:16px}
.btn-ghost{background:transparent;color:var(--text);border:1px solid var(--border);border-radius:999px;padding:7px 13px;cursor:pointer;font-size:13px;display:inline-flex;gap:6px;align-items:center;text-decoration:none}
.btn-ghost:hover{border-color:var(--lime);color:var(--lime)}
.btn-ghost.danger{color:var(--danger)}.btn-ghost.danger:hover{border-color:var(--danger);color:var(--danger)}
.btn-ghost:disabled{opacity:.5;cursor:wait}
.buscador svg{width:18px;height:18px;color:var(--muted)}
input,select{background:#0c0f0a;color:var(--text);border:1px solid var(--border);border-radius:10px;padding:9px 11px;font-size:14px;width:100%}
.buscador input{max-width:420px}
details{border:1px solid var(--border);border-radius:16px;padding:14px 16px;background:var(--card)}
summary{cursor:pointer;font-weight:600;font-size:15px}
details .grid{margin-top:14px}
.tabla{overflow-x:auto;background:var(--card);border:1px solid var(--border);border-radius:16px;padding:6px 14px}
table{width:100%;border-collapse:collapse;font-size:13px}
th,td{text-align:left;padding:9px 8px;border-bottom:1px solid var(--border);vertical-align:top}
th{color:var(--muted);font-weight:600}
.badge{border:1px solid var(--border);border-radius:999px;padding:2px 9px;font-size:12px;white-space:nowrap}
.badge.ok{color:var(--lime);border-color:var(--lime)}
.badge.warn{color:var(--warn);border-color:var(--warn)}
.badge.bad{color:var(--danger);border-color:var(--danger)}
.err{word-break:break-word}
.acciones{flex-wrap:nowrap}
.form{max-width:640px}
.form form{display:grid;gap:12px}
.form label{display:grid;gap:6px;font-size:13px;color:var(--muted)}
.form label.check{display:flex;align-items:center;gap:8px;color:var(--text)}
.form label.check input{width:auto}
.field{display:grid;gap:6px;font-size:13px;color:var(--muted)}
.combo{position:relative}
.combo-list{position:absolute;left:0;right:0;top:calc(100% + 6px);z-index:40;max-height:320px;overflow-y:auto;background:var(--card2);border:1px solid var(--border);border-radius:14px;padding:6px;box-shadow:0 18px 44px rgba(0,0,0,.5);display:grid;gap:2px}
.combo-option{display:flex;align-items:center;gap:10px;width:100%;text-align:left;background:transparent;color:var(--text);border:0;border-radius:10px;padding:8px 10px;font-size:14px;cursor:pointer}
.combo-option:hover,.combo-option:focus{background:#232d18;outline:none}
.combo-option.selected{background:#2a3a16;color:var(--lime)}
.combo-option .fav{width:22px;height:22px;border-radius:6px}
.combo-empty{margin:0;padding:10px}
.out{white-space:pre-wrap;font-size:14px;color:var(--lime)}
.out.error{color:var(--danger)}
.oculto{display:none!important}
</style>`
