package claves

import (
	"fmt"
	"html"
	"net/url"
	"strings"

	"app/internal/icons"
	"app/internal/llmapi"
	"app/internal/platformicons"
	"app/internal/shell"
)

// page renders the grouped keys UI, server-side: cards per
// platform (favicon, totals, healthy/broken counts), the
// drill-down list for one platform, and the create/edit form.
// Material dark-lime like Datos/Uso; Lucide icons inline, platform
// favicons from /assets/platforms, no CDN, no inline styles.
func page(csrfToken string, groups []group, keys []keyRow, platform, crear, provider string) string {
	var b strings.Builder
	title := "Claves API"
	if platform != "" {
		title = platformName(platform)
		if provider != "" {
			title = provider
		}
	}
	active, headerIcon, headerTitle := "api-keys", "key-round", "Claves API"
	if _, isSearch := llmapi.SearchPlatform(platform); isSearch {
		active, headerIcon, headerTitle = "busqueda", "search", "Búsqueda web"
	}
	b.WriteString(`<!DOCTYPE html>
<html lang="es"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>` + html.EscapeString(title) + ` · Claves API · GoLLM-API</title>
<link rel="icon" type="image/svg+xml" href="/favicon.svg">` + styleBlock + shell.Style + `</head>
<body class="gshell">` + shell.Sidebar(active, csrfToken) + `<div class="g-main"><main>
<header class="top">` + shell.MenuButton + `<h1><i data-lucide="` + headerIcon + `"></i>` + headerTitle + `</h1>
<button type="button" class="btn" id="crearBtn"><i data-lucide="plus"></i>Crear clave API</button></header>
`)
	if platform == "" {
		b.WriteString(mainView(groups))
	} else {
		b.WriteString(drillView(platform, groups, keys, provider))
	}
	b.WriteString(formView(crear, platform))
	b.WriteString(modalView())
	b.WriteString(`<section class="card oculto" id="modelosBox"></section>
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
const ayudas = {
  google: "Google AI Studio: pega la API key de AI Studio tal cual. Los modelos Gemini free ya están en el catálogo con sus límites rpm/rpd del original.",
  cloudflare: "Cloudflare: pega account_id:api_token (tu Account ID, dos puntos, y el token de Workers AI).",
  commandcode: "CommandCode: usa Conectar CommandCode en su tarjeta (login de Studio) o pega la clave user_... tal cual. El chat va por el endpoint alpha del CLI; los modelos free/contributor pueden retener prompts para entrenamiento.",
  custom: "Custom: URL base obligatoria, p. ej. http://127.0.0.1:8080/v1 para tu llama.cpp. Sin key real, pon cualquier texto, p. ej. local.",
  tavily: "Tavily (búsqueda web): pega tu clave de app.tavily.com. Sirve para /v1/search y web_search, no para chat.",
  exa: "Exa (búsqueda web): pega tu clave de dashboard.exa.ai. Sirve para /v1/search y web_search, no para chat.",
  firecrawl: "Firecrawl (búsqueda web): pega tu clave de firecrawl.dev. Sirve para /v1/search y web_search, no para chat.",
  linkup: "Linkup (búsqueda web): pega tu clave de app.linkup.so. Sirve para /v1/search y web_search, no para chat.",
  parallel: "Parallel (búsqueda web, sin clave): deja la clave en blanco y guarda para activar el tier anónimo, o pega una clave de platform.parallel.ai para limites mayores.",
  serpsearch: "SerpSearch (búsqueda web): pega tu clave de serpsearch.com. No se prueba con peticiones de control (pedido de su mantenedor): la primera búsqueda real confirma la clave.",
  keenable: "Keenable (búsqueda web, sin clave): deja la clave en blanco y guarda para activar el tier anónimo, o pega una clave de keenable.ai para quitar el tope por hora.",
  brave: "Brave Search (búsqueda web): pega la clave del plan Search de api-dashboard.search.brave.com (las de Answers/Autosuggest no sirven para buscar).",
  outcrawl: "Outcrawl (búsqueda web): pega tu clave de outcrawl.ai. Sirve para /v1/search y web_search, no para chat.",
  tinyfish: "TinyFish (búsqueda web): pega tu clave de agent.tinyfish.ai. La búsqueda es gratis con limites por hora."
};
const sinClave = {parallel: true, keenable: true};
function ayuda() {
  const p = $("fPlatform").value;
  $("fAyuda").textContent = ayudas[p] || "Se cifra al guardar (AES-256-GCM, formato del original) y nunca se muestra de vuelta. En edición, déjala vacía para conservar la actual.";
  if (!$("fId").value) $("fKey").required = !sinClave[p];
  $("baseRow").classList.toggle("oculto", p !== "custom");
  $("groupRow").classList.toggle("oculto", p !== "custom");
}
// Proveedor: <select> nativo + buscador separado que filtra las
// opciones reconstruyéndolas. El combobox propio anterior (lista
// DOM absoluta con favicons dentro de botones) se quedaba abierto
// sobre Etiqueta/Clave en el navegador real del dueño tras dos
// correcciones que la simulación DOM daba por buenas, y los clics
// en Etiqueta/token caían en esa lista. Con el select nativo el
// popup lo abre y lo cierra el navegador: al elegir o al hacer
// clic fuera se cierra, y ningún clic en otro campo lo reabre.
// Sin imágenes en las opciones (un <option> nativo no las admite
// y un <img> arrastrable dentro de un botón puede cancelar el
// clic); los favicons quedan en las tarjetas y el drill-down.
// No es Halogen: esta página es propia (handlers/claves); el
// recurso Halogen es /admin/api-keys, aparte.
const platformSelect = $("fPlatform");
const platformSearch = $("fPlatformSearch");
const platformOptions = Array.from(platformSelect.options).map(opt => ({
  value: opt.value, label: opt.textContent, search: opt.dataset.search || opt.value
}));
function renderPlatformOptions() {
  const q = platformSearch.value.trim().toLowerCase();
  const current = platformSelect.value;
  platformSelect.innerHTML = "";
  platformOptions.forEach(o => {
    if (q !== "" && !o.search.includes(q) && o.value !== current) return;
    const opt = document.createElement("option");
    opt.value = o.value;
    opt.textContent = o.label;
    opt.dataset.search = o.search;
    platformSelect.appendChild(opt);
  });
  platformSelect.value = current;
}
function syncPlatform(value) {
  if (!platformOptions.some(o => o.value === value)) {
    platformOptions.push({value: value, label: value, search: value});
  }
  platformSelect.value = value;
  platformSearch.value = "";
  renderPlatformOptions();
  platformSelect.value = value;
  ayuda();
}
platformSelect.addEventListener("change", ayuda);
platformSearch.addEventListener("input", renderPlatformOptions);
platformSearch.addEventListener("keydown", ev => {
  if (ev.key !== "Enter") return;
  ev.preventDefault();
  const q = platformSearch.value.trim().toLowerCase();
  if (q === "") { platformSelect.focus({preventScroll: true}); return; }
  const first = platformOptions.find(o => o.search.includes(q));
  if (first) {
    syncPlatform(first.value);
    $("fLabel").focus({preventScroll: true});
  }
});
function mostrarForm(foco) {
  $("formCard").classList.remove("oculto");
  // Scroll instantáneo y foco sin desplazamiento: nada se mueve
  // después de abrir, así el popup nativo del select no se
  // descarta por mover su ancla (el bug original del select).
  $("formCard").scrollIntoView({behavior: "auto", block: "start"});
  foco.focus({preventScroll: true});
}
function abrirCrear(platform) {
  $("formTitle").textContent = "Crear clave API";
  $("fId").value = "";
  syncPlatform(platform || $("fPlatform").value);
  $("fLabel").value = "";
  $("fKey").value = "";
  $("fKey").required = !sinClave[$("fPlatform").value];
  $("fBase").value = "";
  $("fGroup").value = "";
  $("fEnabled").checked = true;
  $("fCapReq").value = "";
  $("fCapTok").value = "";
  mostrarForm(platform ? $("fKey") : platformSearch);
}
function abrirEditar(btn) {
  const d = btn.dataset;
  $("formTitle").textContent = d.platform === "custom" ? "Editar provider" : "Editar clave API";
  $("fId").value = d.id;
  syncPlatform(d.platform);
  $("fLabel").value = d.label || "";
  $("fKey").value = "";
  $("fKey").required = false;
  $("fBase").value = d.base || "";
  $("fGroup").value = d.group || "";
  $("fEnabled").checked = d.enabled === "1";
  $("fCapReq").value = d.capreq && d.capreq !== "0" ? d.capreq : "";
  $("fCapTok").value = d.captok && d.captok !== "0" ? d.captok : "";
  if (d.base) $("baseRow").classList.remove("oculto");
  mostrarForm($("fLabel"));
}
// Solo botones: la sección del formulario llevaba data-crear
// (la preselección inicial) y el selector genérico [data-crear]
// le enganchaba este handler; cualquier clic en un input
// burbujeaba hasta la sección, reabría «Crear» y el foco volvía
// a «Buscar proveedor». La preselección viaja ahora en
// data-crear-inicial, que ningún handler escucha.
// Agregar clave desde la card de un provider o su drill-down:
// modal con el provider preseleccionado y fijo. Desde la card
// solo se pide clave y etiqueta, sin más datos; en el drill-down
// custom se pide todo menos el nombre del provider (ya se sabe:
// viaja fijo en groupLabel, nunca se vuelve a preguntar).
let agregar = null;
function abrirAgregarCon(datos) {
  agregar = datos;
  $("agregarTitle").textContent = "Agregar clave API";
  $("agregarSub").textContent = datos.nombre + " · provider fijo, no se puede cambiar aquí.";
  $("mKey").value = "";
  $("mLabel").value = "";
  $("mBase").value = datos.base || "";
  $("mEnabled").checked = true;
  $("mCapReq").value = "";
  $("mCapTok").value = "";
  $("mCustomExtra").classList.toggle("oculto", !datos.customDrill);
  $("mKey").required = !sinClave[datos.platform];
  $("mKey").placeholder = sinClave[datos.platform] ? "En blanco = activar sin clave" : "Se cifra al guardar";
  $("mAyuda").textContent = ayudas[datos.platform] || "Se cifra al guardar (AES-256-GCM, formato del original) y nunca se muestra de vuelta.";
  $("agregarModal").classList.add("open");
  $("mKey").focus({preventScroll: true});
}
function cerrarAgregar() { $("agregarModal").classList.remove("open"); agregar = null; }
document.querySelectorAll("button[data-agregar]").forEach(el => {
  el.addEventListener("click", ev => {
    ev.preventDefault();
    if (el.dataset.agregar === "custom" && !el.dataset.provider) { abrirCrear("custom"); return; }
    abrirAgregarCon({platform: el.dataset.agregar, nombre: el.dataset.nombre || el.dataset.agregar,
      provider: el.dataset.provider || "", group: el.dataset.group || "", base: el.dataset.base || "", customDrill: false});
  });
});
document.querySelectorAll("button[data-agregar-custom]").forEach(el => {
  el.addEventListener("click", ev => {
    ev.preventDefault();
    abrirAgregarCon({platform: "custom", nombre: el.dataset.provider,
      provider: el.dataset.provider, group: el.dataset.group || el.dataset.provider,
      base: el.dataset.base || "", customDrill: true});
  });
});
$("agregarCancel").onclick = cerrarAgregar;
$("agregarModal").addEventListener("click", ev => { if (ev.target === $("agregarModal")) cerrarAgregar(); });
document.addEventListener("keydown", ev => { if (ev.key === "Escape") cerrarAgregar(); });
$("agregarForm").addEventListener("submit", async ev => {
  ev.preventDefault();
  if (!agregar) return;
  const cap = id => $(id).value === "" ? null : Number($(id).value);
  const body = {
    platform: agregar.platform,
    label: $("mLabel").value,
    groupLabel: agregar.group || "",
    plainKey: $("mKey").value,
    baseUrl: agregar.customDrill ? $("mBase").value : (agregar.base || ""),
    enabled: agregar.customDrill ? $("mEnabled").checked : true,
    monthlyRequestCap: agregar.customDrill ? cap("mCapReq") : null,
    monthlyTokenCap: agregar.customDrill ? cap("mCapTok") : null
  };
  try {
    const data = await apiJSON("/claves-api/keys", {method: "POST", body: JSON.stringify(body)});
    show("Clave creada para " + (data.provider || data.platform) + ".");
    location.href = "/claves-api/" + encodeURIComponent(data.platform) + (data.provider ? "?provider=" + encodeURIComponent(data.provider) : "");
  } catch (e) { show(e.message, true); }
});
$("crearBtn").onclick = () => abrirCrear("");
document.querySelectorAll("button[data-activar-sin-clave]").forEach(el => {
  el.addEventListener("click", async ev => {
    ev.preventDefault();
    el.disabled = true;
    try {
      const data = await apiJSON("/claves-api/keys", {method: "POST", body: JSON.stringify({platform: el.dataset.activarSinClave, label: "", plainKey: "", enabled: true})});
      show(data.yaActivado ? "Ya estaba activado sin clave." : "Activado sin clave: ya puede buscar.");
      location.href = "/claves-api/" + encodeURIComponent(data.platform);
    } catch (e) { show(e.message, true); el.disabled = false; }
  });
});
document.querySelectorAll("button[data-crear]").forEach(el => {
  el.addEventListener("click", ev => { ev.preventDefault(); abrirCrear(el.dataset.crear); });
});
document.querySelectorAll("button[data-editar]").forEach(el => {
  el.addEventListener("click", () => abrirEditar(el));
});
$("cancelBtn").onclick = () => $("formCard").classList.add("oculto");
$("keyForm").addEventListener("submit", async ev => {
  ev.preventDefault();
  const cap = id => $(id).value === "" ? null : Number($(id).value);
  const body = {
    platform: $("fPlatform").value,
    label: $("fLabel").value,
    groupLabel: $("fGroup").value,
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
    location.href = "/claves-api/" + encodeURIComponent(data.platform) + (data.provider ? "?provider=" + encodeURIComponent(data.provider) : "");
  } catch (e) { show(e.message, true); }
});
document.querySelectorAll("button[data-probar]").forEach(el => {
  el.addEventListener("click", async () => {
    el.disabled = true;
    try {
      const data = await apiJSON("/claves-api/keys/" + el.dataset.probar + "/probar", {method: "POST", body: "{}"});
      show(data.status === "healthy" ? "Key sana: el proveedor la acepta." : data.status === "saturado" ? "Proveedor saturado (transitorio, no es error de la key): " + (data.error || "") : data.status === "transitorio" ? "Red inestable al probar (transitorio, no es error de la key; se conserva su estado): " + (data.error || "") : "Key " + data.status + ": " + (data.error || ""), data.status !== "healthy" && data.status !== "saturado" && data.status !== "transitorio");
      setTimeout(() => location.reload(), 900);
    } catch (e) { show(e.message, true); el.disabled = false; }
  });
});
document.querySelectorAll("button[data-borrar]").forEach(el => {
  el.addEventListener("click", async () => {
    if (!confirm("¿Borrar esta clave API? No se puede deshacer.")) return;
    try {
      await apiJSON("/claves-api/keys/" + el.dataset.borrar, {method: "DELETE", body: "{}"});
      show("Clave borrada.");
      location.reload();
    } catch (e) { show(e.message, true); }
  });
});
let modelosKeyId = null;
let modelosData = [];
let modelosStale = [];
let modelosReactivables = [];
function renderModelos(provider) {
  const box = $("modelosBox");
  box.classList.remove("oculto");
  const freeCount = modelosData.filter(m => m.free && m.usable && !m.imported).length;
  let html = "<h2>Modelos de " + provider + "</h2>" +
    "<p class=\"muted\">Detectados con GET /models en el provider. Los free van marcados y preseleccionados; el contexto es editable antes de importar.</p>";
  if (freeCount > 0) html += '<div class="row"><button type="button" class="btn" id="importFreeBtn">Importar ' + freeCount + ' free detectados</button></div>';
  if (modelosStale.length > 0 || modelosReactivables.length > 0) {
    html += '<h3>Limpieza propuesta</h3>';
    modelosStale.forEach(m => { html += '<p class="muted">Deshabilitar <code>' + m.id + '</code>: ' + m.reason + '</p>'; });
    modelosReactivables.forEach(m => { html += '<p class="muted">Reactivar <code>' + m.id + '</code>: vuelve a aparecer usable (antes: ' + m.reason + ')</p>'; });
    html += '<div class="row"><button type="button" class="btn" id="limpiarBtn">Aplicar limpieza</button></div>';
  }
  html += '<div class="tabla"><table><tr><th></th><th>Modelo</th><th>Contexto</th><th>Datos</th></tr>';
  modelosData.forEach((m, i) => {
    const datos = [];
    if (m.free) datos.push('<span class="badge ok">free</span>');
    if (m.known) datos.push("catálogo: " + m.knownAs);
    if (m.rpm || m.rpd) datos.push(m.rpm + " rpm · " + m.rpd + " rpd");
    if (m.imported) datos.push('<span class="badge warn">ya importado</span>');
    if (!m.usable) datos.push('<span class="badge bad">' + (m.reason || "no usable") + '</span>');
    html += '<tr><td><input type="checkbox" data-modelo="' + i + '"' + (m.free && m.usable && !m.imported ? " checked" : "") + (m.usable ? "" : " disabled") + '></td>' +
      '<td><code>' + m.id + '</code><br><span class="muted">' + m.displayName + '</span></td>' +
      '<td><input type="number" min="0" data-contexto="' + i + '" value="' + (m.contextWindow || "") + '" placeholder="desconocido"></td>' +
      '<td>' + datos.join(" · ") + '</td></tr>';
  });
  html += '</table></div><div class="row"><button type="button" class="btn" id="importBtn">Importar seleccionados</button></div>';
  box.innerHTML = html;
  box.scrollIntoView({behavior: "auto", block: "start"});
  const importar = async (soloFree) => {
    const sel = [];
    modelosData.forEach((m, i) => {
      const check = box.querySelector('[data-modelo="' + i + '"]');
      if (!m.usable) return;
      if (soloFree ? !(m.free && !m.imported) : !(check && check.checked)) return;
      const ctx = box.querySelector('[data-contexto="' + i + '"]');
      sel.push({id: m.id, displayName: m.displayName, contextWindow: ctx && ctx.value ? Number(ctx.value) : 0,
        rpm: m.rpm, rpd: m.rpd, tpm: m.tpm, tpd: m.tpd, vision: m.vision, tools: m.tools});
    });
    if (sel.length === 0) { show("Selecciona al menos un modelo.", true); return; }
    try {
      const data = await apiJSON("/claves-api/keys/" + modelosKeyId + "/modelos/importar",
        {method: "POST", body: JSON.stringify({models: sel})});
      show("Modelos importados en " + data.provider + ": " + data.inserted + " nuevos, " + data.updated + " actualizados. Ya enrutan en auto.");
      setTimeout(() => location.reload(), 1200);
    } catch (e) { show(e.message, true); }
  };
  $("importBtn").onclick = () => importar(false);
  const fb = $("importFreeBtn");
  if (fb) fb.onclick = () => importar(true);
  const lb = $("limpiarBtn");
  if (lb) lb.onclick = async () => {
    lb.disabled = true;
    try {
      const data = await apiJSON("/claves-api/keys/" + modelosKeyId + "/modelos/limpiar", {method: "POST", body: "{}"});
      show("Limpieza aplicada en " + data.provider + ": " + data.disabled + " deshabilitados, " + data.reactivated + " reactivados.");
      setTimeout(() => location.reload(), 1200);
    } catch (e) { show(e.message, true); lb.disabled = false; }
  };
}
document.querySelectorAll("button[data-modelos]").forEach(el => {
  el.addEventListener("click", async () => {
    el.disabled = true;
    try {
      const data = await apiJSON("/claves-api/keys/" + el.dataset.modelos + "/modelos", {method: "POST", body: "{}"});
      modelosKeyId = el.dataset.modelos;
      modelosData = data.models || [];
      modelosStale = data.stale || [];
      modelosReactivables = data.reactivables || [];
      renderModelos(data.provider);
      show(modelosData.length + " modelos detectados en " + data.provider + ".");
    } catch (e) { show(e.message, true); }
    el.disabled = false;
  });
});
document.querySelectorAll("button[data-toggle-provider]").forEach(el => {
  el.addEventListener("click", async () => {
    el.disabled = true;
    try {
      const data = await apiJSON("/claves-api/provider/toggle", {method: "POST",
        body: JSON.stringify({provider: el.dataset.toggleProvider, disabled: el.dataset.disabled === "1"})});
      show(data.disabled ? "Provider desactivado: ya no entra en auto." : "Provider activado en auto.");
      setTimeout(() => location.reload(), 700);
    } catch (e) { show(e.message, true); el.disabled = false; }
  });
});

let ccPoll = null;
let ccFirmaInicial = "";
let ccIntentoExpiraEn = 0;
function ccFirma(data) {
  return (data.claves || []).map(k => [k.id, k.label, k.masked, k.status, k.lastCheckedAt || ""].join(":")).join("|");
}
async function ccEstadoPoll() {
  try {
    const data = await apiJSON("/claves-api/commandcode/estado", {method: "GET"});
    if (data.intentoPendiente) return;
    if (ccPoll) { clearInterval(ccPoll); ccPoll = null; }
    const cambio = ccFirma(data) !== ccFirmaInicial;
    if (data.conectado && (cambio || Date.now() < ccIntentoExpiraEn)) {
      show("CommandCode conectado. Recargando...");
      setTimeout(() => location.href = "/claves-api/commandcode", 700);
    } else if (ccIntentoExpiraEn) {
      show("El intento de conexión caducó o no se completó. Pulsa Conectar CommandCode para intentarlo de nuevo.", true);
    }
  } catch (e) { /* el sondeo no interrumpe el flujo manual */ }
}
async function ccIniciarConexion(el) {
  if (el) el.disabled = true;
  try {
    const antes = await apiJSON("/claves-api/commandcode/estado", {method: "GET"});
    ccFirmaInicial = ccFirma(antes);
    const data = await apiJSON("/claves-api/commandcode/conectar", {method: "POST", body: "{}"});
    ccIntentoExpiraEn = Date.now() + ((data.expiraEnSegundos || 600) * 1000);
    const box = $("ccBox");
    box.scrollIntoView({behavior: "auto", block: "start"});
    $("ccFlujo").classList.remove("oculto");
    $("ccInstrucciones").textContent = data.modo === "local"
      ? "Se abrió Studio en otra pestaña. Al autorizar, Studio devuelve la clave al callback local (" + data.callback + ") y la conexión se completa sola; esta página lo detecta. El intento caduca en 10 minutos."
      : "Se abrió Studio en otra pestaña. El callback de Studio es localhost, así que solo llega si tu navegador está en la misma máquina que GoLLM-API; si no, al autorizar Studio muestra la clave: pega abajo esa clave user_... o la URL devuelta. El intento caduca en 10 minutos.";
    const enlace = $("ccStudioLink");
    if (enlace) {
      enlace.href = data.url;
      enlace.classList.remove("oculto");
    }
    const abierta = window.open(data.url, "_blank", "noopener");
    show(abierta
      ? "Intento de conexión creado (" + data.modo + "). Completa el login en Studio."
      : "Intento de conexión creado (" + data.modo + "). Pulsa Abrir Studio para completar el login.");
    if (ccPoll) clearInterval(ccPoll);
    ccPoll = setInterval(ccEstadoPoll, 3000);
  } catch (e) { show(e.message, true); }
  if (el) el.disabled = false;
}
document.querySelectorAll("button[data-cc-conectar]").forEach(el => {
  el.addEventListener("click", () => {
    if (!$("ccBox")) {
      location.href = "/claves-api/commandcode?conectar=1";
      return;
    }
    ccIniciarConexion(el);
  });
});
if ($("ccBox") && new URLSearchParams(location.search).get("conectar") === "1") {
  history.replaceState(null, "", "/claves-api/commandcode");
  ccIniciarConexion(null);
}
const ccPegarBtn = $("ccPegarBtn");
if (ccPegarBtn) ccPegarBtn.addEventListener("click", async () => {
  ccPegarBtn.disabled = true;
  try {
    await apiJSON("/claves-api/commandcode/pegar", {method: "POST", body: JSON.stringify({texto: $("ccPegar").value})});
    show("CommandCode conectado. Recargando...");
    setTimeout(() => location.reload(), 700);
  } catch (e) { show(e.message, true); ccPegarBtn.disabled = false; }
});
document.querySelectorAll("button[data-cc-desconectar]").forEach(el => {
  el.addEventListener("click", async () => {
    if (!confirm("Desconectar CommandCode borra sus claves guardadas de GoLLM-API. ¿Continuar?")) return;
    el.disabled = true;
    try {
      const data = await apiJSON("/claves-api/commandcode/desconectar", {method: "POST", body: "{}"});
      show("CommandCode desconectado: " + data.borradas + " clave(s) borradas.");
      setTimeout(() => location.reload(), 700);
    } catch (e) { show(e.message, true); el.disabled = false; }
  });
});
const buscador = $("buscar");
if (buscador) {
  buscador.addEventListener("input", () => {
    const q = buscador.value.trim().toLowerCase();
    document.querySelectorAll("[data-buscar]").forEach(el => {
      el.classList.toggle("oculto", q !== "" && !el.dataset.buscar.includes(q));
    });
    ["sinClaves", "busquedaSinClaves"].forEach(id => {
      const sin = $(id);
      if (sin && q !== "") sin.open = true;
    });
  });
}
const crearInicial = $("formCard").dataset.crearInicial;
if (crearInicial && crearInicial !== "custom") {
  abrirAgregarCon({platform: crearInicial, nombre: crearInicial, provider: "", group: "", base: "", customDrill: false});
} else if (crearInicial) {
  abrirCrear(crearInicial);
}
</script>
</body></html>`)
	s := strings.Replace(b.String(), "__CSRF__", html.EscapeString(csrfToken), 1)
	return icons.Inline(s)
}

func disabledBadge(g group) string {
	if !g.Disabled {
		return ""
	}
	return ` <span class="badge bad">desactivado en auto</span>`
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

// editButton abre el formulario de edición de esa clave; en
// custom es «Editar provider» con el nombre visible actual
// precargado (group_label u host, p. ej. api.numes.ai).
func editButton(k keyRow, label string) string {
	enabled := "0"
	if k.Enabled {
		enabled = "1"
	}
	group := k.GroupLabel
	if k.Platform == "custom" {
		group = customProviderName(k)
	}
	return fmt.Sprintf(`<button type="button" class="btn-ghost" data-editar="1" data-id="%d" data-platform="%s" data-label="%s" data-group="%s" data-base="%s" data-enabled="%s" data-capreq="%d" data-captok="%d"><i data-lucide="pencil"></i>%s</button>`,
		k.ID, html.EscapeString(k.Platform), html.EscapeString(k.Label),
		html.EscapeString(group), html.EscapeString(k.BaseURL), enabled,
		k.MonthlyRequestCap, k.MonthlyTokenCap, html.EscapeString(label))
}

// toggleButton: interruptor del provider para auto (§52).
func toggleButton(g group) string {
	if g.Total == 0 {
		return ""
	}
	label := "Desactivar en auto"
	dis := "1"
	if g.Disabled {
		label = "Activar en auto"
		dis = "0"
	}
	return fmt.Sprintf(`<button type="button" class="btn-ghost" data-toggle-provider="%s" data-disabled="%s"><i data-lucide="power"></i>%s</button>`,
		html.EscapeString(g.ProviderID), dis, label)
}

// iconURL: favicon ya resuelto en el handler (descargado
// para custom); en tests sin resolver, el embebido/inicial.
func iconURL(g group) string {
	if g.IconURL != "" {
		return g.IconURL
	}
	return platformicons.URL(g.Platform)
}

func cardHTML(g group, compact bool) string {
	cls := "card"
	if compact {
		cls = "card compact"
	}
	search := strings.ToLower(g.Name + " " + g.Platform + " " + g.Kind)
	link := "/claves-api/" + url.PathEscape(g.Platform)
	if g.Provider != "" {
		link = "/claves-api/custom?provider=" + url.QueryEscape(g.Provider)
	}
	edit := ""
	agregarAttrs := fmt.Sprintf(`data-agregar="%s" data-nombre="%s"`,
		html.EscapeString(g.Platform), html.EscapeString(g.Name))
	if g.Provider != "" && g.EditKey != nil {
		edit = editButton(*g.EditKey, "Editar provider")
		agregarAttrs = fmt.Sprintf(`data-agregar="custom" data-nombre="%s" data-provider="%s" data-base="%s" data-group="%s"`,
			html.EscapeString(g.Name), html.EscapeString(g.Provider),
			html.EscapeString(g.EditKey.BaseURL), html.EscapeString(g.EditKey.GroupLabel))
	}
	quota := ""
	if g.QuotaLabel != "" {
		quota = `<br><span class="muted">` + html.EscapeString(g.QuotaLabel) + `</span>`
	}
	activar := ""
	if g.Keyless && g.Total == 0 {
		activar = fmt.Sprintf(`<button type="button" class="btn-ghost" data-activar-sin-clave="%s"><i data-lucide="zap"></i>Activar sin clave</button>`, html.EscapeString(g.Platform))
	}
	ccButtons := ""
	if g.Platform == "commandcode" {
		ccButtons = `<button type="button" class="btn-ghost" data-cc-conectar="1"><i data-lucide="log-in"></i>Conectar CommandCode</button>`
		if g.Total > 0 {
			ccButtons += `<button type="button" class="btn-ghost danger" data-cc-desconectar="1"><i data-lucide="log-out"></i>Desconectar</button>`
		}
	}
	return fmt.Sprintf(`<article class="%s" data-buscar="%s">
<div class="card-head"><img class="fav" src="%s" alt="" width="28" height="28">
<div><h3><a href="%s">%s</a></h3><span class="muted mono">%s · %s</span></div></div>
<p class="counts">%s</p>
<div class="row"><a class="btn-ghost" href="%s">Ver claves</a>
<button type="button" class="btn-ghost" %s><i data-lucide="plus"></i>Agregar clave API</button>%s%s%s</div>
</article>`,
		cls, html.EscapeString(search), html.EscapeString(iconURL(g)),
		link, html.EscapeString(g.Name),
		html.EscapeString(g.Platform), html.EscapeString(g.Kind),
		countsLine(g)+disabledBadge(g)+quota, link, agregarAttrs, edit+toggleButton(g), ccButtons+activar, signupLink(g.Platform))
}

func mainView(groups []group) string {
	var con, sin, búsqueda []group
	var google *group
	total, bien, mal := 0, 0, 0
	hasCustomProvider := false
	for _, g := range groups {
		if g.Provider != "" {
			hasCustomProvider = true
		}
	}
	for i := range groups {
		g := groups[i]
		if hasCustomProvider && g.Platform == "custom" && g.Provider == "" && g.Total == 0 {
			continue
		}
		total += g.Total
		bien += g.Bien
		mal += g.Mal
		if g.Kind == "búsqueda" {
			búsqueda = append(búsqueda, g)
		} else if g.Total > 0 {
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
	if len(búsqueda) > 0 {
		// Como los LLM: con clave visibles y sin clave
		// plegados; Parallel/Keenable son keyless/opcional,
		// así que aparecen visibles aunque no tengan clave.
		orden := map[string]int{}
		for i, info := range llmapi.SearchPlatforms {
			orden[info.Platform] = i
		}
		for i := 0; i < len(búsqueda); i++ {
			for j := i + 1; j < len(búsqueda); j++ {
				if orden[búsqueda[j].Platform] < orden[búsqueda[i].Platform] {
					búsqueda[i], búsqueda[j] = búsqueda[j], búsqueda[i]
				}
			}
		}
		var visibles, plegados []group
		for _, g := range búsqueda {
			if g.Total > 0 || g.Keyless {
				visibles = append(visibles, g)
			} else {
				plegados = append(plegados, g)
			}
		}
		b.WriteString(`<h2 id="busqueda-web"><i data-lucide="search"></i>Búsqueda web</h2>
<p class="sub">Providers de búsqueda del original para <code>POST /v1/search</code> y la herramienta <code>web_search</code> del chat. Agrega una clave de cada uno que quieras usar; Parallel y Keenable funcionan sin clave. Orden, estado y prueba de cada motor en <a href="/busqueda">Búsqueda</a>.</p><div class="grid">`)
		for _, g := range visibles {
			b.WriteString(cardHTML(g, false))
		}
		b.WriteString(`</div>`)
		if len(plegados) > 0 {
			b.WriteString(fmt.Sprintf(`<details id="busquedaSinClaves"><summary>Providers de búsqueda sin claves (%d)</summary><div class="grid">`, len(plegados)))
			for _, g := range plegados {
				b.WriteString(cardHTML(g, true))
			}
			b.WriteString(`</div></details>`)
		}
	}
	b.WriteString(fmt.Sprintf(`<details id="sinClaves"><summary>Plataformas sin claves (%d)</summary><div class="grid">`, len(sin)))
	for _, g := range sin {
		b.WriteString(cardHTML(g, true))
	}
	b.WriteString(`</div></details>`)
	return b.String()
}

func signupLink(platform string) string {
	url := llmapi.SignupURL(platform)
	if url == "" {
		return ""
	}
	return `<a class="btn-ghost" href="` + html.EscapeString(url) + `" target="_blank" rel="noopener noreferrer"><i data-lucide="external-link"></i>Crear cuenta / Obtener clave</a>`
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

func drillView(platform string, groups []group, keys []keyRow, provider string) string {
	var mine []keyRow
	for _, k := range keys {
		if k.Platform == platform && (provider == "" || customProviderName(k) == provider) {
			mine = append(mine, k)
		}
	}
	var g group
	for _, candidate := range groups {
		if candidate.Platform == platform && (provider == "" || candidate.Provider == provider) {
			g = candidate
		}
	}
	if g.Platform == "" {
		g.Platform = platform
	}
	drillName := platformName(platform)
	if provider != "" {
		drillName = provider
	}
	var b strings.Builder
	agregarBtn := fmt.Sprintf(`<button type="button" class="btn" data-agregar="%s" data-nombre="%s"><i data-lucide="plus"></i>Agregar clave API</button>`,
		html.EscapeString(platform), html.EscapeString(drillName))
	if platform == "custom" && provider != "" {
		base, group := "", provider
		if len(mine) > 0 {
			base, group = mine[0].BaseURL, mine[0].GroupLabel
		}
		agregarBtn = fmt.Sprintf(`<button type="button" class="btn" data-agregar-custom="1" data-provider="%s" data-base="%s" data-group="%s"><i data-lucide="plus"></i>Agregar clave API</button>`,
			html.EscapeString(provider), html.EscapeString(base), html.EscapeString(group))
	} else if platform == "custom" {
		agregarBtn = `<button type="button" class="btn" data-crear="custom"><i data-lucide="plus"></i>Crear clave API</button>`
	}
	backHref, backLabel := "/claves-api", "Todas las plataformas"
	if _, isSearch := llmapi.SearchPlatform(platform); isSearch {
		backHref, backLabel = "/claves-api#busqueda-web", "Búsqueda web"
	}
	b.WriteString(fmt.Sprintf(`<p class="sub"><a href="`+backHref+`"><i data-lucide="chevron-left"></i>`+backLabel+`</a></p>
<div class="card-head grande"><img class="fav" src="%s" alt="" width="36" height="36">
<div><h2>%s</h2><span class="muted mono">%s · %s</span></div></div>
<p class="counts">%s</p>
<div class="row">%s</div>
`, html.EscapeString(iconURL(g)), html.EscapeString(drillName),
		html.EscapeString(platform), html.EscapeString(g.Kind), countsLine(g)+disabledBadge(g),
		agregarBtn+toggleButton(g)))
	if platform == "custom" && len(mine) > 0 {
		b.WriteString(editButton(mine[0], "Editar provider"))
	}
	b.WriteString(signupLink(platform))
	if platform == "commandcode" {
		b.WriteString(commandCodeBox(len(mine) > 0))
	}
	if info, ok := llmapi.SearchPlatform(platform); ok {
		b.WriteString(`<p class="muted">Provider de búsqueda web (cupo free: ` + html.EscapeString(info.QuotaLabel) + `). Sus claves sirven para <code>POST /v1/search</code> y <code>web_search</code>, no para chat. Motor, orden y prueba en <a href="/busqueda">Búsqueda</a>.</p>`)
		if info.Keyless && len(mine) == 0 {
			b.WriteString(fmt.Sprintf(`<div class="row"><button type="button" class="btn" data-activar-sin-clave="%s"><i data-lucide="zap"></i>Activar sin clave</button></div>`, html.EscapeString(platform)))
		}
		if platform == "serpsearch" {
			b.WriteString(`<p class="muted">SerpSearch no admite peticiones de control: Probar no envía nada y la primera búsqueda real confirma la clave.</p>`)
		}
	}
	if len(mine) > 0 && !llmapi.IsSearchPlatform(platform) {
		// «Revisar modelos» del provider: usa la primera key sana
		// (habilitada y que descifra); si ninguna, la primera.
		probe := mine[0]
		for _, k := range mine {
			if k.Enabled && k.Decrypts {
				probe = k
				break
			}
		}
		b.WriteString(fmt.Sprintf(`<button type="button" class="btn" data-modelos="%d"><i data-lucide="search"></i>Revisar modelos</button>`, probe.ID))
	}
	if platform == "ollama" {
		b.WriteString(`<p class="muted">Ollama Cloud es de pago: pay as you go por token o plan con créditos (lo gratis es correr Ollama en tu máquina, como provider custom local). Sus modelos van tras las rutas free en auto y el saldo se lee de /api/balance. Precios: <a href="https://ollama.com/pricing" target="_blank" rel="noopener noreferrer">ollama.com/pricing</a>.</p>`)
	}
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
%s
<button type="button" class="btn-ghost danger" data-borrar="%d"><i data-lucide="trash-2"></i>Borrar</button>%s
</div></td></tr>`,
			html.EscapeString(label), baseLine, html.EscapeString(k.Masked),
			statusBadge(k), errLine, capText(k.MonthlyRequestCap), capText(k.MonthlyTokenCap),
			html.EscapeString(k.LastCheckedAt),
			k.ID, editButton(k, "Editar"), k.ID, customActions(k)))
	}
	b.WriteString(`</table></div>`)
	return b.String()
}

// customActions: «Revisar modelos» en TODOS los providers
// (plataformas normales y custom): lista los modelos reales del
// endpoint con esta key, detecta free y propone importar.
func customActions(k keyRow) string {
	if llmapi.IsSearchPlatform(k.Platform) {
		return ""
	}
	return fmt.Sprintf(`<button type="button" class="btn-ghost" data-modelos="%d"><i data-lucide="search"></i>Revisar modelos</button>`, k.ID)
}

// commandCodeBox es la caja de conexión con Studio (§57):
// Conectar levanta el listener efímero localhost:<5959-5968>
// /callback y abre Studio; si el navegador está en otra
// máquina que GoLLM-API, se pega la key user_... que Studio
// muestra.
func commandCodeBox(conectado bool) string {
	estado := "Sin conectar. Pulsa Conectar CommandCode para iniciar sesión en Studio."
	if conectado {
		estado = "Conectado: hay una clave guardada y verificada con whoami. Puedes reconectar para sustituirla o desconectar para borrarla."
	}
	desconectar := ""
	if conectado {
		desconectar = `<button type="button" class="btn-ghost danger" data-cc-desconectar="1"><i data-lucide="log-out"></i>Desconectar</button>`
	}
	return `<section class="card" id="ccBox">
<h2><i data-lucide="log-in"></i>Conectar CommandCode</h2>
<p class="muted" id="ccEstado">` + estado + `</p>
<div class="row"><button type="button" class="btn" data-cc-conectar="1"><i data-lucide="log-in"></i>Conectar CommandCode</button>` + desconectar + `</div>
<div id="ccFlujo" class="oculto">
<p class="muted" id="ccInstrucciones"></p>
<p class="row"><a id="ccStudioLink" class="btn-ghost oculto" href="#" target="_blank" rel="noopener"><i data-lucide="external-link"></i>Abrir Studio</a></p>
<p class="muted">Si Studio no completa solo (navegador en otra máquina o servidor/VPS), pega aquí la clave user_... que Studio muestra o la URL que devolvió el navegador:</p>
<div class="field"><label for="ccPegar">URL devuelta o clave user_...</label>
<input type="password" id="ccPegar" autocomplete="off" data-bwignore="true" data-lpignore="true" placeholder="https://...apiKey=... o user_..."></div>
<div class="row"><button type="button" class="btn" id="ccPegarBtn"><i data-lucide="check"></i>Guardar conexión</button></div>
</div>
<p class="muted">El chat usa el endpoint alpha del CLI de CommandCode (no documentado: puede cambiar). Los modelos free/contributor pueden retener prompts para entrenamiento según las condiciones de CommandCode; tenlo en cuenta antes de mandar código privado.</p>
</section>`
}

func formView(crear, platform string) string {
	preselect := crear
	if preselect == "" {
		preselect = platform
	}
	universe := platformUniverse()
	var options strings.Builder
	for _, p := range universe {
		label := p.Name + " (" + p.Platform + ")"
		if p.Kind != "chat" && p.Kind != "custom" {
			label += " · " + p.Kind
		}
		if p.Keyless {
			label += " · sin key"
		}
		search := strings.ToLower(p.Name + " " + p.Platform + " " + p.Kind + " " + label)
		selected := ""
		if p.Platform == preselect {
			selected = " selected"
		}
		options.WriteString(fmt.Sprintf(`<option value="%s" data-search="%s"%s>%s</option>`,
			html.EscapeString(p.Platform), html.EscapeString(search),
			selected, html.EscapeString(label)))
	}
	// Sin preselección, el navegador deja elegida la primera
	// opción del select, como antes de la vista agrupada, y
	// syncPlatform() lo fija al abrir el formulario.
	// data-bwignore/data-lpignore + autocomplete=off: los gestores
	// de contraseñas no deben inyectar su menú en este formulario
	// (la clave API no es una contraseña de login). El login no
	// lleva estos atributos y sigue autocompletando.
	const noAutofill = ` autocomplete="off" data-bwignore="true" data-lpignore="true"`
	return `<section class="card form oculto" id="formCard" data-crear-inicial="` + html.EscapeString(crear) + `">
<h2 id="formTitle">Crear clave API</h2>
<form id="keyForm" autocomplete="off">
<input type="hidden" id="fId">
<div class="field"><label for="fPlatform">Proveedor</label>
<input type="search" id="fPlatformSearch" placeholder="Buscar proveedor…" aria-label="Buscar proveedor"` + noAutofill + `>
<select id="fPlatform">` + options.String() + `</select></div>
<div class="field"><label for="fLabel">Etiqueta</label><input type="text" id="fLabel" maxlength="120" placeholder="Opcional"` + noAutofill + `></div>
<div class="field"><label for="fKey">Clave API</label><input type="password" id="fKey"` + noAutofill + ` placeholder="Se cifra al guardar; en edición, vacía = conservar"></div>
<p class="muted" id="fAyuda"></p>
<div class="field oculto" id="groupRow"><label for="fGroup">Nombre visible del provider (custom)</label><input type="text" id="fGroup" maxlength="80" placeholder="p. ej. numes.ai — vacío = host de la URL"` + noAutofill + `></div>
<div class="field oculto" id="baseRow"><label for="fBase">URL base (custom)</label><input type="text" id="fBase" placeholder="http://127.0.0.1:8080/v1"` + noAutofill + `></div>
<div class="checkrow"><input type="checkbox" id="fEnabled" checked` + noAutofill + `><label for="fEnabled">Habilitada</label></div>
<div class="field"><label for="fCapReq">Cap mensual de peticiones (opcional)</label><input type="number" id="fCapReq" min="0" placeholder="Vacío = sin límite"` + noAutofill + `></div>
<div class="field"><label for="fCapTok">Cap mensual de tokens (opcional)</label><input type="number" id="fCapTok" min="0" placeholder="Vacío = sin límite"` + noAutofill + `></div>
<div class="row"><button type="submit" class="btn"><i data-lucide="check"></i>Guardar</button>
<button type="button" class="btn-ghost" id="cancelBtn"><i data-lucide="x"></i>Cancelar</button></div>
</form></section>`
}

// modalView es el modal «Agregar clave API» con provider fijo:
// desde la card solo clave y etiqueta; en el drill-down custom
// se muestran además URL base, habilitada y caps (todo menos el
// nombre del provider, que nunca se vuelve a pedir).
func modalView() string {
	const noAutofill = ` autocomplete="off" data-bwignore="true" data-lpignore="true"`
	return `<div class="agregar-back" id="agregarModal" role="dialog" aria-modal="true" aria-labelledby="agregarTitle">
<div class="agregar-modal">
<div class="agregar-icono"><i data-lucide="key-round"></i></div>
<h3 id="agregarTitle">Agregar clave API</h3>
<p class="muted" id="agregarSub"></p>
<form id="agregarForm" autocomplete="off">
<div class="field"><label for="mKey">Clave API</label><input type="password" id="mKey" required` + noAutofill + ` placeholder="Se cifra al guardar"></div>
<div class="field"><label for="mLabel">Etiqueta</label><input type="text" id="mLabel" maxlength="120" placeholder="Opcional"` + noAutofill + `></div>
<div id="mCustomExtra" class="oculto">
<div class="field"><label for="mBase">URL base (custom)</label><input type="text" id="mBase" placeholder="http://127.0.0.1:8080/v1"` + noAutofill + `></div>
<div class="checkrow"><input type="checkbox" id="mEnabled" checked` + noAutofill + `><label for="mEnabled">Habilitada</label></div>
<div class="field"><label for="mCapReq">Cap mensual de peticiones (opcional)</label><input type="number" id="mCapReq" min="0" placeholder="Vacío = sin límite"` + noAutofill + `></div>
<div class="field"><label for="mCapTok">Cap mensual de tokens (opcional)</label><input type="number" id="mCapTok" min="0" placeholder="Vacío = sin límite"` + noAutofill + `></div>
</div>
<p class="muted" id="mAyuda"></p>
<div class="agregar-acciones"><button type="button" class="btn-ghost" id="agregarCancel">Cancelar</button>
<button type="submit" class="btn"><i data-lucide="check"></i>Guardar</button></div>
</form>
</div>
</div>`
}

const styleBlock = `<style>
:root{--bg:#0c0f0a;--card:#141a10;--card2:#1a2113;--border:#2a331f;--text:#e8f0dc;--muted:#9db08a;--lime:#a3e635;--danger:#f87171;--warn:#fbbf24}
*{box-sizing:border-box}body{margin:0;background:var(--bg);color:var(--text);font-family:system-ui,-apple-system,"Segoe UI",sans-serif}
main{max-width:1080px;margin:0 auto;padding:28px 20px 48px;display:grid;gap:16px}
.top{display:flex;align-items:center;gap:12px;flex-wrap:wrap}
.top h1{font-size:24px;margin:0;display:flex;align-items:center;gap:9px;flex:1}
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
.fav{border-radius:8px;background:#fff;object-fit:contain;flex:none;pointer-events:none}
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
.checkrow{display:flex;align-items:center;gap:8px}
.checkrow input{width:auto}
.checkrow label{color:var(--text);font-size:14px}
.agregar-back{display:none;position:fixed;inset:0;z-index:60;place-items:center;padding:18px;background:rgba(4,6,3,.72)}
.agregar-back.open{display:grid}
.agregar-modal{width:min(480px,100%);max-height:92vh;overflow:auto;background:var(--panel);border:1px solid var(--line);border-radius:18px;padding:22px;box-shadow:0 24px 60px rgba(0,0,0,.55)}
.agregar-modal h3{margin:10px 0 4px;font-size:19px}
.agregar-icono{width:44px;height:44px;border-radius:13px;display:grid;place-items:center;background:var(--panel2);border:1px solid var(--user-line);color:var(--lime)}
.agregar-acciones{display:flex;justify-content:flex-end;gap:10px;margin-top:4px}
#agregarForm{display:grid;gap:12px;margin-top:16px}
#mCustomExtra{display:grid;gap:12px}

#agregarSub{margin:0;font-size:13px}
.field{display:grid;gap:6px;font-size:13px;color:var(--muted)}
.out{white-space:pre-wrap;font-size:14px;color:var(--lime)}
.out.error{color:var(--danger)}
.oculto{display:none!important}
</style>`
