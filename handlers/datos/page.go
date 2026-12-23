package datos

import (
	"html"
	"strings"

	"app/internal/icons"
	"app/internal/shell"
)

// page renders the Datos UI: export/import keys, backups,
// declarative config and catalog sync, all in the original
// formats. Same dark-lime design as the playground and login;
// Lucide icons embedded as inline SVG, no CDN.
func page(csrfToken string) string {
	s := strings.ReplaceAll(pageHTML, "__CSRF__", html.EscapeString(csrfToken))
	s = strings.Replace(s, "__SHELL_STYLE__", shell.Style, 1)
	s = strings.Replace(s, "__SIDEBAR__", shell.Sidebar("datos", csrfToken), 1)
	s = strings.Replace(s, "__MENU_BUTTON__", shell.MenuButton, 1)
	s = strings.Replace(s, "__SHELL_SCRIPT__", shell.Script, 1)
	return icons.Inline(s)
}

const pageHTML = `<!DOCTYPE html>
<html lang="es">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Datos · GoLLM-API</title>
<link rel="icon" type="image/svg+xml" href="/favicon.svg">
<style>
:root{--bg:#0c0f0a;--card:#141a10;--border:#2a331f;--text:#e8f0dc;--muted:#9db08a;--lime:#a3e635;--danger:#f87171}
*{box-sizing:border-box}body{margin:0;background:var(--bg);color:var(--text);font-family:system-ui,-apple-system,"Segoe UI",sans-serif}
header{display:flex;align-items:center;gap:12px;padding:16px 24px;border-bottom:1px solid var(--border)}
header h1{font-size:24px;margin:0;display:flex;align-items:center;gap:10px}
h1 .lucide{width:26px;height:26px;color:var(--lime,#a3e635)}header a{color:var(--muted);text-decoration:none;font-size:14px}
main{max-width:980px;margin:0 auto;padding:28px 20px 48px;display:grid;gap:20px}
section{background:var(--card);border:1px solid var(--border);border-radius:14px;padding:20px}
section h2{margin:0 0 6px;font-size:17px;display:flex;align-items:center;gap:8px}
section h2 svg{width:20px;height:20px;color:var(--lime)}
p.hint{color:var(--muted);font-size:13px;margin:0 0 14px;line-height:1.5}
.row{display:flex;flex-wrap:wrap;gap:10px;align-items:center}
label{font-size:13px;color:var(--muted);display:flex;gap:6px;align-items:center}
input,select{background:#0c0f0a;color:var(--text);border:1px solid var(--border);border-radius:8px;padding:8px 10px;font-size:14px}
input[type=file]{padding:6px}
button{background:var(--lime);color:#141a10;border:0;border-radius:8px;padding:9px 16px;font-weight:600;cursor:pointer;font-size:14px;display:inline-flex;gap:7px;align-items:center}
button svg{width:16px;height:16px}
button.secondary{background:transparent;color:var(--text);border:1px solid var(--border)}
button.danger{background:transparent;color:var(--danger);border:1px solid var(--danger)}
button:disabled{opacity:.5;cursor:wait}
table{width:100%;border-collapse:collapse;font-size:13px;margin-top:12px}
th,td{text-align:left;padding:7px 8px;border-bottom:1px solid var(--border);vertical-align:top}
th{color:var(--muted);font-weight:600}
.mono{font-family:ui-monospace,Consolas,monospace;font-size:12px;word-break:break-all}
.out{white-space:pre-wrap;font-size:13px;margin-top:12px;color:var(--muted)}
.out.error{color:var(--danger)}
.badge{border:1px solid var(--border);border-radius:999px;padding:1px 8px;font-size:11px;color:var(--muted)}
.badge.dup{color:var(--danger);border-color:var(--danger)}
.mt12{margin-top:12px}.mt16{margin-top:16px}.subhead{margin:18px 0 6px;font-size:15px}.num-sm{width:70px}.num-md{width:80px}
@media(max-width:720px){table{display:block;overflow-x:auto;white-space:nowrap}}
</style>
__SHELL_STYLE__
</head>
<body class="gshell">
__SIDEBAR__
<div class="g-main">
<header>
  __MENU_BUTTON__
  <h1><i data-lucide="database"></i>Datos</h1>
</header>
<main>
<section>
  <h2><i data-lucide="download"></i>Exportar claves API</h2>
  <p class="hint">Formato exacto de FreeLLMAPI (json / env / csv), listo para reimportar aquí o en el original. Exige tu contraseña. Las keys custom viajan con su base_url; la opción «solo healthy» filtra por estado.</p>
  <div class="row">
    <label>Formato <select id="expFormat"><option value="json">json</option><option value="env">env</option><option value="csv">csv</option></select></label>
    <label><input type="checkbox" id="expHealthy"> Solo healthy</label>
    <label>Contraseña <input type="password" id="expPassword" autocomplete="current-password"></label>
    <button id="expBtn"><i data-lucide="download"></i>Descargar</button>
  </div>
  <div class="out" id="expOut"></div>
</section>

<section>
  <h2><i data-lucide="upload"></i>Importar claves API</h2>
  <p class="hint">Sube uno o varios archivos .env, .json, .jsonc, .csv, .md o .txt (máx. 5 MB y 10 archivos). Primero ves la vista previa con plataforma detectada y duplicados; luego importas la selección. Los endpoints custom conservan su base_url y modelos declarados.</p>
  <div class="row">
    <input type="file" id="impFiles" multiple accept=".env,.json,.jsonc,.csv,.md,.txt">
    <button id="impPreviewBtn" class="secondary"><i data-lucide="search"></i>Vista previa</button>
    <button id="impDirectBtn" class="secondary"><i data-lucide="zap"></i>Importar directo (1 archivo)</button>
  </div>
  <div id="impTable"></div>
  <div class="row mt12" id="impActions" hidden>
    <button id="impSelectedBtn"><i data-lucide="check"></i>Importar selección</button>
  </div>
  <div class="out" id="impOut"></div>
</section>

<section>
  <h2><i data-lucide="archive"></i>Configuración global</h2>
  <p class="hint">Mueve <b>todos</b> los providers, claves, modelos, perfiles y ajustes a una instancia limpia. El archivo va <b>cifrado con contraseña</b> (scrypt + AES-256-GCM): sin esa contraseña no se puede leer ninguna clave, y al importar las claves se re-cifran con la ENCRYPTION_KEY de la instancia destino. No viajan usuarios, sesiones ni historial. Exportar e importar exigen tu contraseña de cuenta; importar reemplaza la configuración actual, guarda antes una copia pre-restore y pide escribir IMPORTAR. Primero usa Vista previa: resume conteos y providers sin mostrar secretos.</p>
  <div class="row">
    <label>Contraseña de cuenta <input type="password" id="gcPassword" autocomplete="current-password"></label>
    <label>Contraseña del archivo <input type="password" id="gcFilePassword" autocomplete="new-password" placeholder="mín. 8 caracteres"></label>
    <button id="gcExportBtn"><i data-lucide="download"></i>Exportar configuración global</button>
  </div>
  <div class="row mt12">
    <input type="file" id="gcFile" accept=".json,.gollmconfig.json">
    <button id="gcPreviewBtn" class="secondary"><i data-lucide="search"></i>Vista previa</button>
    <label>Confirmación <input type="text" id="gcConfirm" placeholder="IMPORTAR"></label>
    <button id="gcImportBtn" class="danger"><i data-lucide="upload"></i>Importar y reemplazar</button>
  </div>
  <div class="out" id="gcOut"></div>
</section>

<section>
  <h2><i data-lucide="archive"></i>Backups</h2>
  <p class="hint">Dump SQL formato 1 del original, con huella de la clave de cifrado en la cabecera. No incluye usuarios ni sesiones; sí incluye settings (con la key unificada) y las keys cifradas. Restaurar exige contraseña + escribir RESTAURAR, valida formato/esquema/huella antes de tocar nada y guarda antes una copia pre-restore.</p>
  <div class="row">
    <label>Contraseña <input type="password" id="bkPassword" autocomplete="current-password"></label>
    <button id="bkCreateBtn"><i data-lucide="plus"></i>Crear backup</button>
    <button id="bkListBtn" class="secondary"><i data-lucide="refresh-cw"></i>Actualizar lista</button>
  </div>
  <div id="bkTable"></div>
  <div class="row mt16">
    <label>Restaurar desde archivo <input type="file" id="bkUpload" accept=".sql,.txt"></label>
    <label>Confirmación <input type="text" id="bkConfirm" placeholder="RESTAURAR"></label>
    <button id="bkRestoreUploadBtn" class="danger"><i data-lucide="history"></i>Restaurar archivo</button>
  </div>
  <div class="out" id="bkOut"></div>
  <h3 class="subhead">Backups automáticos</h3>
  <p class="hint">El servidor los crea solo, en proceso, a la hora local indicada cada N días (mismo formato dump 1, origen «scheduled»). La retención poda los automáticos más viejos; los manuales y pre-restore nunca se borran solos. Retención 0 = conservar todos.</p>
  <div class="row">
    <label><input type="checkbox" id="schedEnabled"> Activados</label>
    <label>Hora <input type="time" id="schedTime" value="03:00"></label>
    <label>Cada <input type="number" id="schedInterval" min="1" max="365" value="1" class="num-sm"> días</label>
    <label>Retención <input type="number" id="schedRetention" min="0" max="1000" value="10" class="num-md"></label>
    <button id="schedSaveBtn" class="secondary"><i data-lucide="save"></i>Guardar programación</button>
  </div>
  <div class="out" id="schedOut">cargando programación…</div>
</section>

<section>
  <h2><i data-lucide="file-json"></i>Config declarativa</h2>
  <p class="hint">Documento JSON del original completo (admin, oidc, license, keys, customProviders, models, fallback, routing). Se aplica con upsert, como al arrancar el original con FREEAPI_CONFIG_JSON (también se aplica desde el entorno al arrancar el servidor). admin solo crea la primera cuenta; oidc se valida y almacena cifrado (login OIDC aparcado, no habilita acceso todavía); license se valida contra el servicio de catálogo y se almacena. Exige contraseña.</p>
  <div class="row">
    <input type="file" id="declFile" accept=".json,.jsonc">
    <label>Contraseña <input type="password" id="declPassword" autocomplete="current-password"></label>
    <button id="declBtn" class="secondary"><i data-lucide="play"></i>Aplicar</button>
  </div>
  <div class="out" id="declOut"></div>
</section>

<section>
  <h2><i data-lucide="refresh-ccw"></i>Catálogo firmado</h2>
  <p class="hint">Sincronización manual con el feed firmado de FreeLLMAPI (verificación Ed25519). Sin licencia premium llega el snapshot mensual gratuito. Actualiza modelos de chat, embeddings, quirks y modelos media, de búsqueda, decision y specialist sin pisar tus enabled, favoritos, orden auto ni las filas TokenHarbor. Video no se aplica.</p>
  <div class="row">
    <button id="catSyncBtn"><i data-lucide="refresh-ccw"></i>Sincronizar ahora</button>
    <span class="badge" id="catState">estado…</span>
  </div>
  <div class="out" id="catOut"></div>
</section>
</main>
</div>
__SHELL_SCRIPT__
<script>
const CSRF = "__CSRF__";
const $ = id => document.getElementById(id);
function icons(){ /* iconos SVG inline en el HTML; nada que crear */ }
async function api(path, opts) {
  opts = opts || {};
  opts.headers = Object.assign({"X-CSRF-TOKEN": CSRF}, opts.headers || {});
  const res = await fetch(path, opts);
  return res;
}
async function apiJSON(path, opts) {
  const res = await api(path, opts);
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error((data.error && data.error.message) || ("HTTP " + res.status));
  return data;
}
function show(id, text, isError) {
  const el = $(id); el.textContent = text; el.className = "out" + (isError ? " error" : "");
}
async function download(path, body, outId) {
  const res = await api(path, {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify(body)});
  if (!res.ok) {
    const data = await res.json().catch(() => ({}));
    throw new Error((data.error && data.error.message) || ("HTTP " + res.status));
  }
  const blob = await res.blob();
  const disposition = res.headers.get("Content-Disposition") || "";
  const match = disposition.match(/filename="([^"]+)"/);
  const a = document.createElement("a");
  a.href = URL.createObjectURL(blob);
  a.download = match ? match[1] : "descarga";
  a.click();
  URL.revokeObjectURL(a.href);
  show(outId, "Descargado: " + a.download);
}
$("expBtn").onclick = async () => {
  try {
    await download("/datos/export", {format: $("expFormat").value, healthy: $("expHealthy").checked, password: $("expPassword").value}, "expOut");
  } catch (e) { show("expOut", e.message, true); }
};
let previewKeys = [];
$("impPreviewBtn").onclick = async () => {
  try {
    const form = new FormData();
    for (const f of $("impFiles").files) form.append("files", f);
    const data = await apiJSON("/datos/import/preview", {method: "POST", body: form});
    previewKeys = data.keys || [];
    let html = "<table><tr><th></th><th>Nombre</th><th>Plataforma</th><th>Base URL / modelos</th><th>Estado</th></tr>";
    previewKeys.forEach((k, i) => {
      const models = (k.models || []).map(m => m.id).join(", ");
      html += "<tr><td><input type='checkbox' class='impSel' data-i='" + i + "'" + (k.isDuplicate || !k.detectedPlatform ? "" : " checked") + "></td>" +
        "<td>" + escapeHTML(k.keyName) + "</td><td>" + escapeHTML(k.detectedPlatform || "¿?") + "</td>" +
        "<td class='mono'>" + escapeHTML(k.baseUrl || "") + (models ? "<br>" + escapeHTML(models) : "") + "</td>" +
        "<td>" + (k.isDuplicate ? "<span class='badge dup'>duplicada</span>" : "<span class='badge'>nueva</span>") + "</td></tr>";
    });
    html += "</table>";
    $("impTable").innerHTML = html;
    $("impActions").hidden = !previewKeys.length;
    show("impOut", data.total + " detectadas, " + data.duplicates + " duplicadas" + (data.skipped.length ? "\nOmitidas: " + data.skipped.join(" · ") : ""));
  } catch (e) { show("impOut", e.message, true); }
};
function escapeHTML(s) { const d = document.createElement("div"); d.textContent = s == null ? "" : String(s); return d.innerHTML; }
$("impSelectedBtn").onclick = async () => {
  try {
    const keys = [];
    document.querySelectorAll(".impSel:checked").forEach(cb => {
      const k = previewKeys[Number(cb.dataset.i)];
      if (!k.detectedPlatform) return;
      keys.push({keyName: k.keyName, keyValue: k.keyValue, platform: k.detectedPlatform, baseUrl: k.baseUrl || "", models: k.models || []});
    });
    const data = await apiJSON("/datos/import-selected", {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify({keys})});
    show("impOut", "Importadas " + data.imported + " de " + data.total + ", modelos registrados " + data.modelsRegistered +
      (data.errors.length ? "\nErrores: " + data.errors.map(e => e.key + ": " + e.error).join(" · ") : ""));
  } catch (e) { show("impOut", e.message, true); }
};
$("impDirectBtn").onclick = async () => {
  try {
    const form = new FormData();
    if (!$("impFiles").files.length) throw new Error("Elige un archivo primero.");
    form.append("file", $("impFiles").files[0]);
    const data = await apiJSON("/datos/import", {method: "POST", body: form});
    show("impOut", "Importadas " + data.imported + " de " + data.total + ", modelos registrados " + data.modelsRegistered +
      (data.skipped.length ? "\nOmitidas: " + data.skipped.join(" · ") : "") +
      (data.errors.length ? "\nErrores: " + data.errors.map(e => e.key + ": " + e.error).join(" · ") : ""));
  } catch (e) { show("impOut", e.message, true); }
};
async function listBackups() {
  const data = await apiJSON("/datos/backups");
  let html = "<table><tr><th>Archivo</th><th>Origen</th><th>Tamaño</th><th>Creado</th><th></th></tr>";
  for (const b of data.items) {
    html += "<tr><td class='mono'>" + escapeHTML(b.filename) + "</td><td>" + escapeHTML(b.source) + "</td><td>" +
      Math.round(b.filesize / 1024) + " KB</td><td>" + escapeHTML(b.createdAt) + "</td>" +
      "<td><button class='secondary' onclick='bkDownload(" + b.id + ")'>Descargar</button> " +
      "<button class='danger' onclick='bkRestore(" + b.id + ")'>Restaurar</button> " +
      "<button class='secondary' onclick='bkDelete(" + b.id + ")'>Borrar</button></td></tr>";
  }
  html += "</table>";
  $("bkTable").innerHTML = data.items.length ? html : "<p class='hint'>Sin backups todavía.</p>";
}
window.bkDownload = async id => {
  try { await download("/datos/backups/" + id + "/download", {password: $("bkPassword").value}, "bkOut"); }
  catch (e) { show("bkOut", e.message, true); }
};
window.bkRestore = async id => {
  try {
    const data = await apiJSON("/datos/backups/" + id + "/restore", {method: "POST", headers: {"Content-Type": "application/json"},
      body: JSON.stringify({password: $("bkPassword").value, confirm: $("bkConfirm").value})});
    show("bkOut", "Restaurado. Copia previa guardada como " + data.snapshot.filename);
    listBackups();
  } catch (e) { show("bkOut", e.message, true); }
};
window.bkDelete = async id => {
  try {
    await apiJSON("/datos/backups/" + id, {method: "DELETE", headers: {"Content-Type": "application/json"},
      body: JSON.stringify({password: $("bkPassword").value})});
    show("bkOut", "Backup borrado.");
    listBackups();
  } catch (e) { show("bkOut", e.message, true); }
};
$("bkCreateBtn").onclick = async () => {
  try {
    const data = await apiJSON("/datos/backups", {method: "POST", headers: {"Content-Type": "application/json"},
      body: JSON.stringify({password: $("bkPassword").value})});
    show("bkOut", "Backup creado: " + data.backup.filename + " (" + Math.round(data.backup.filesize / 1024) + " KB, " + data.backup.tables.length + " tablas)");
    listBackups();
  } catch (e) { show("bkOut", e.message, true); }
};
$("bkListBtn").onclick = () => listBackups().catch(e => show("bkOut", e.message, true));
$("bkRestoreUploadBtn").onclick = async () => {
  try {
    const form = new FormData();
    if (!$("bkUpload").files.length) throw new Error("Elige el archivo de backup primero.");
    form.append("file", $("bkUpload").files[0]);
    form.append("password", $("bkPassword").value);
    form.append("confirm", $("bkConfirm").value);
    const data = await apiJSON("/datos/backups/restore-upload", {method: "POST", body: form});
    show("bkOut", "Restaurado desde archivo. Copia previa guardada como " + data.snapshot.filename);
    listBackups();
  } catch (e) { show("bkOut", e.message, true); }
};
$("declBtn").onclick = async () => {
  try {
    const form = new FormData();
    if (!$("declFile").files.length) throw new Error("Elige el documento JSON primero.");
    form.append("file", $("declFile").files[0]);
    form.append("password", $("declPassword").value);
    const data = await apiJSON("/datos/declarative", {method: "POST", body: form});
    show("declOut", "Aplicado: " + data.keys + " keys, " + data.customModels + " modelos custom, " + data.models +
      " modelos, " + data.fallback + " fallback" + (data.routing ? ", routing" : "") +
      (data.admin ? ", cuenta admin creada" : "") + (data.oidc ? ", oidc almacenado" : "") +
      (data.license ? ", licencia activada" : "") +
      (data.notes && data.notes.length ? "\n" + data.notes.join("\n") : "") +
      (data.warnings.length ? "\nAvisos: " + data.warnings.join(" · ") : ""));
  } catch (e) { show("declOut", e.message, true); }
};
async function catalogState() {
  const s = await apiJSON("/datos/catalog");
  $("catState").textContent = s.appliedVersion ? ("aplicado " + s.appliedVersion + " (" + (s.appliedTier || "?") + ")") : "sin sincronizar";
  if (s.lastError) show("catOut", "Último error: " + s.lastError, true);
}
$("catSyncBtn").onclick = async () => {
  const btn = $("catSyncBtn"); btn.disabled = true;
  try {
    const data = await apiJSON("/datos/catalog/sync", {method: "POST", headers: {"Content-Type": "application/json"}, body: "{}"});
    if (!data.ok) throw new Error(data.detail || "la sincronización falló");
    let text = data.action + (data.version ? " · " + data.version + " (" + (data.tier || "") + ")" : "");
    if (data.counts) text += "\n" + data.counts.updated + " actualizados, " + data.counts.inserted + " nuevos, " +
      data.counts.removed + " retirados, " + data.counts.quirks + " quirks, " + data.counts.skippedUnknownPlatform + " omitidos";
    if (data.detail) text += "\n" + data.detail;
    show("catOut", text);
    catalogState();
  } catch (e) { show("catOut", e.message, true); }
  btn.disabled = false;
};
async function loadSchedule() {
  const s = await apiJSON("/datos/backups/schedule");
  $("schedEnabled").checked = !!s.enabled;
  $("schedTime").value = s.time || "03:00";
  $("schedInterval").value = s.intervalDays || 1;
  $("schedRetention").value = (s.retention == null ? 10 : s.retention);
  const last = s.lastBackup ? ("último automático: " + s.lastBackup.filename + " (" + s.lastBackup.createdAt + ")") : "sin backups automáticos todavía";
  const next = s.enabled && s.nextRun ? ("próximo: " + new Date(s.nextRun).toLocaleString()) : "programación desactivada";
  show("schedOut", last + " · " + next + (s.lastRunDay ? " · último día ejecutado: " + s.lastRunDay : ""));
}
$("schedSaveBtn").onclick = async () => {
  try {
    await apiJSON("/datos/backups/schedule", {method: "PUT", headers: {"Content-Type": "application/json"},
      body: JSON.stringify({enabled: $("schedEnabled").checked, time: $("schedTime").value,
        intervalDays: Number($("schedInterval").value), backupPath: "",
        retention: Number($("schedRetention").value)})});
    await loadSchedule();
    show("schedOut", $("schedOut").textContent + "\nProgramación guardada.");
  } catch (e) { show("schedOut", e.message, true); }
};
icons();

function gcForm() {
  const form = new FormData();
  if (!$("gcFile").files.length) throw new Error("Elige el archivo de configuración global primero.");
  form.append("file", $("gcFile").files[0]);
  form.append("password", $("gcPassword").value);
  form.append("file_password", $("gcFilePassword").value);
  form.append("confirm", $("gcConfirm").value);
  return form;
}
function gcResumen(p) {
  const counts = Object.entries(p.counts || {}).map(([t, n]) => t + ": " + n).join(" · ");
  return "Creado: " + (p.createdAt || "?") + "\nProviders: " + ((p.providers || []).join(", ") || "ninguno") +
    "\n" + counts + "\n" + ((p.warnings || []).join("\n"));
}
$("gcExportBtn").onclick = async () => {
  try {
    await download("/datos/config-global/export",
      {password: $("gcPassword").value, filePassword: $("gcFilePassword").value}, "gcOut");
  } catch (e) { show("gcOut", e.message, true); }
};
$("gcPreviewBtn").onclick = async () => {
  try {
    const data = await apiJSON("/datos/config-global/preview", {method: "POST", body: gcForm()});
    show("gcOut", gcResumen(data));
  } catch (e) { show("gcOut", e.message, true); }
};
$("gcImportBtn").onclick = async () => {
  try {
    const data = await apiJSON("/datos/config-global/import", {method: "POST", body: gcForm()});
    show("gcOut", "Configuración global importada. Copia previa: " + data.snapshot.filename + "\n" + gcResumen(data.preview));
  } catch (e) { show("gcOut", e.message, true); }
};

listBackups().catch(() => {});
catalogState().catch(() => {});
loadSchedule().catch(e => show("schedOut", e.message, true));
</script>
</body>
</html>
`
