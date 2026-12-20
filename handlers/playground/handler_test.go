package playground

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"go.laravel.com/auth"
	"go.laravel.com/web"

	"app/internal/llmapi"
	"app/internal/playground"
	"app/models"

	_ "app/internal/freellmdb" // registers the sqlite driver
)

func testDeps(t *testing.T) {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	for _, stmt := range []string{
		`CREATE TABLE playground_conversations (id INTEGER PRIMARY KEY AUTOINCREMENT,
			title TEXT NOT NULL DEFAULT '', messages_json TEXT NOT NULL DEFAULT '[]',
			model TEXT, system_prompt TEXT, created_at_ms INTEGER NOT NULL, updated_at_ms INTEGER NOT NULL)`,
		`CREATE TABLE models (id INTEGER PRIMARY KEY, platform TEXT, model_id TEXT,
			display_name TEXT, enabled INTEGER, key_id INTEGER, supports_vision INTEGER, context_window INTEGER, endpoint_scope TEXT DEFAULT '')`,
		`CREATE TABLE playground_attachments (sha256 TEXT PRIMARY KEY, mime TEXT, data BLOB, size INTEGER, created_at_ms INTEGER)`,
		`CREATE TABLE api_keys (id INTEGER PRIMARY KEY, platform TEXT, enabled INTEGER)`,
		`CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT)`,
		`CREATE TABLE requests (model_db_id INTEGER, status TEXT, latency_ms INTEGER, created_at TEXT)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	old := makeDeps
	makeDeps = func(r *web.Request) deps {
		return deps{svc: &playground.Service{Q: db, Chat: func(context.Context, []byte) llmapi.Result {
			return llmapi.Result{Status: 503, Body: llmapi.ErrorBody("no key", "server_error", "no_key_available")}
		}}}
	}
	t.Cleanup(func() { makeDeps = old; db.Close() })
}

func request(method, path, body string, signedIn bool) *web.Request {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if i := strings.LastIndex(path, "/conversations/"); i >= 0 {
		req.SetPathValue("id", path[i+len("/conversations/"):])
	}
	if signedIn {
		req = req.WithContext(auth.WithUser(req.Context(), &models.User{ID: 1, Email: "demo"}))
	}
	return web.NewRequest(req)
}

func TestPlaygroundRequiresSession(t *testing.T) {
	testDeps(t)
	if res := Show(request(http.MethodGet, "/playground", "", false)); res.Status != http.StatusFound {
		t.Fatalf("guest page status %d", res.Status)
	}
	if res := Models(request(http.MethodGet, "/playground/models", "", false)); res.Status != http.StatusUnauthorized {
		t.Fatalf("guest models status %d", res.Status)
	}
	if res := Chat(request(http.MethodPost, "/playground/chat", `{"content":"hola"}`, false)); res.Status != http.StatusUnauthorized {
		t.Fatalf("guest chat status %d", res.Status)
	}
	if res := DeleteConversation(request(http.MethodDelete, "/playground/conversations/1", "", false)); res.Status != http.StatusUnauthorized {
		t.Fatalf("guest delete status %d", res.Status)
	}
	if res := RenameConversation(request(http.MethodPut, "/playground/conversations/1", `{"title":"x"}`, false)); res.Status != http.StatusUnauthorized {
		t.Fatalf("guest rename status %d", res.Status)
	}
	if res := RenderMarkdown(request(http.MethodPost, "/playground/render", `{"text":"hola"}`, false)); res.Status != http.StatusUnauthorized {
		t.Fatalf("guest render status %d", res.Status)
	}
}

func TestPlaygroundPageAndModelsSignedIn(t *testing.T) {
	testDeps(t)
	res := Show(request(http.MethodGet, "/playground", "", true))
	if res.Status != 0 && res.Status != http.StatusOK {
		t.Fatalf("page status %d", res.Status)
	}
	if !strings.Contains(string(res.Body), "Playground") ||
		!strings.Contains(string(res.Body), "/playground/chat") ||
		!strings.Contains(string(res.Body), "--lime:#a3e635") ||
		!strings.Contains(string(res.Body), "composer") ||
		!strings.Contains(string(res.Body), "lucide-paperclip") ||
		!strings.Contains(string(res.Body), "application/pdf") ||
		!strings.Contains(string(res.Body), "/playground/render") ||
		!strings.Contains(string(res.Body), "codewrap") ||
		!strings.Contains(string(res.Body), "editIndex") ||
		!strings.Contains(string(res.Body), "Regenerar") ||
		!strings.Contains(string(res.Body), "refresh-cw") {
		t.Fatalf("page body missing chat wiring: %.200s", res.Body)
	}
	// Ronda B (correcciones del dueño): iconos SVG inline sin CDN,
	// sin historial/lista de conversaciones y Nueva borra la
	// anterior vía DELETE. Foco texto: el sidebar ya no muestra
	// media/búsqueda/decisiones/especialistas.
	body := string(res.Body)
	for _, want := range []string{
		"lucide-layout-dashboard", "lucide-messages-square",
		"lucide-paperclip", "lucide-arrow-up", "lucide-pencil",
		"lucide-refresh-cw", "lucide-copy", "lucide-check",
		"Nueva conversación", "ICON_SVG",
		"api(\"/playground/conversations/\" + previous, {method: \"DELETE\"})",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("page missing %q", want)
		}
	}
	for _, banned := range []string{
		"unpkg.com/lucide", "id=\"convs\"", "loadConversations", "Renombrar",
		"/admin/media-models", "/admin/search-engines",
		"/admin/decision-models", "/admin/specialist-models",
	} {
		if strings.Contains(body, banned) {
			t.Fatalf("page still contains %q", banned)
		}
	}
	res = Models(request(http.MethodGet, "/playground/models", "", true))
	if !strings.Contains(string(res.Body), `"auto"`) {
		t.Fatalf("models body %s", res.Body)
	}
	res = Conversations(request(http.MethodGet, "/playground/conversations", "", true))
	if !strings.Contains(string(res.Body), `"conversations":[]`) {
		t.Fatalf("conversations body %s", res.Body)
	}
}

func TestPlaygroundRenameAndRenderSignedIn(t *testing.T) {
	testDeps(t)
	// Seed through the service the handler uses.
	res := RenderMarkdown(request(http.MethodPost, "/playground/render",
		`{"text":"**hola** <script>alert(1)</script>"}`, true))
	if !strings.Contains(string(res.Body), "<strong>hola</strong>") ||
		strings.Contains(string(res.Body), "<script") {
		t.Fatalf("render body %s", res.Body)
	}
	res = RenameConversation(request(http.MethodPut, "/playground/conversations/999",
		`{"title":"nuevo"}`, true))
	if res.Status != http.StatusNotFound {
		t.Fatalf("rename missing status %d body %s", res.Status, res.Body)
	}
}

func TestMsgActionsVisiblesEnReposo(t *testing.T) {
	html := pageHTML
	// Causa raíz de «invisibles» (2026-12-19): opacity .62 en reposo,
	// icono 14px en color muted y borde casi negro. Deben verse sin
	// hover: opacidad plena, texto claro, borde visible, 34px/17px.
	for _, want := range []string{
		".msg-actions{display:flex; gap:6px; margin-top:7px; padding:0 2px; opacity:1}",
		"width:34px; height:34px; background:var(--panel2); border:1px solid var(--user-line); color:var(--text);",
		".msg-actions .lucide{width:17px;height:17px}",
		".msg-actions button:hover{color:var(--lime-ink); background:var(--lime);",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("falta CSS de acciones visibles: %s", want)
		}
	}
	for _, banned := range []string{"opacity:.62", ".msg-actions .lucide{width:14px"} {
		if strings.Contains(html, banned) {
			t.Fatalf("acciones tenues en reposo: %s", banned)
		}
	}
	// Causa raíz real (2026-12-19): los botones se creaban con
	// placeholder <i data-lucide> y refreshIcons() corría antes de
	// insertar la fila en el documento, así que nunca los
	// encontraba y quedaban vacíos. El SVG debe ir directo en el
	// botón desde ICON_SVG, con path/rect no vacío por icono.
	for _, want := range []string{
		`btn.innerHTML = ICON_SVG[icon] || "";`,
		`btn.innerHTML = ICON_SVG["check"];`,
		`btn.innerHTML = ICON_SVG["copy"];`,
		`"copy": "<svg class=\"lucide lucide-copy\"`,
		`"pencil": "<svg class=\"lucide lucide-pencil\"`,
		`"refresh-cw": "<svg class=\"lucide lucide-refresh-cw\"`,
		`stroke=\"currentColor\"`,
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("botón de acción sin SVG directo: %s", want)
		}
	}
	if strings.Contains(html, `btn.innerHTML = '<i data-lucide="' + icon + '"></i>';`) {
		t.Fatal("iconBtn volvió al placeholder que refreshIcons no alcanza")
	}
	appendAt := strings.Index(html, `$("thread").appendChild(row);`)
	refreshAt := strings.Index(html[appendAt:], "refreshIcons();")
	if appendAt < 0 || refreshAt < 0 {
		t.Fatal("la fila debe insertarse antes de refreshIcons()")
	}
}

// TestLogoTogglePlayground: el logo es el botón mostrar/ocultar
// sidebar también en el playground; sideBtn queda solo móvil.
func TestLogoTogglePlayground(t *testing.T) {
	html := page("tok")
	for _, want := range []string{
		`class="logo-toggle" id="logoBtn"`,
		`aria-controls="side"`, ".logo-toggle:hover .logo-icon",
		"#sideBtn{display:none;flex:none}",
		`$("logoBtn").onclick = toggleSide;`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("playground logo toggle missing %q", want)
		}
	}
}

// TestDropdownModeloBuscadorDentro: el buscador vive dentro del
// dropdown propio, no como input al lado del select en la barra
// (captura del dueño, 2026-12-19). Y el foco del composer: tras
// adjuntar y al escribir sin foco en otro campo va al chat, sin
// robarlo de buscador/Ajustes/edición.
func TestDropdownModeloBuscadorDentro(t *testing.T) {
	html := pageHTML
	panel := strings.Index(html, `id="modelPanel"`)
	search := strings.Index(html, `id="modelSearch"`)
	list := strings.Index(html, `id="modelList"`)
	if panel < 0 || search < panel || list < search {
		t.Fatal("el buscador debe estar dentro del panel del dropdown, antes de la lista")
	}
	for _, want := range []string{
		`id="modelBtn"`, `aria-haspopup="listbox"`, `id="modelBtnLabel"`,
		"function openModelPanel()", "function closeModelPanel()",
		"function chooseModel(id)", "function renderModelList()",
		`$("modelSearch").focus();`,
		// foco composer tras adjuntar + escribir sin foco
		"Tras adjuntar (seleccionar/arrastrar/pegar) el foco vuelve al",
		`$("fileInput").addEventListener("cancel", () => $("input").focus());`,
		`t.tagName === "INPUT" || t.tagName === "TEXTAREA"`,
		`$("settingsOverlay").classList.contains("open")`,
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("dropdown/foco sin %q", want)
		}
	}
	if strings.Contains(html, "g.options") {
		t.Fatal("filtrarModelos volvió a usar g.options")
	}
}

// TestDropdownModeloOjoYContexto: visión con icono de ojo Lucide
// y contexto máximo legible en el dropdown; desconocido no se
// inventa (formatContext devuelve "" sin dato).
func TestDropdownModeloOjoYContexto(t *testing.T) {
	html := pageHTML
	for _, want := range []string{
		`"eye": "<svg class=\"lucide lucide-eye\"`,
		`meta.innerHTML = ICON_SVG["eye"] || "";`,
		"function formatContext(n) {",
		"formatContext(m.contextWindow)",
		`meta.className = "model-meta";`,
		".model-meta .lucide{width:15px; height:15px; color:var(--lime)}",
		"Contexto máximo ",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("dropdown ojo/contexto sin %q", want)
		}
	}
	if strings.Contains(html, `label += " · visión";`) {
		t.Fatal("visión volvió como texto en la etiqueta; va el ojo")
	}
}

// TestDropdownModeloFlujoSimulado reproduce en Node con DOM
// falso: abrir el dropdown enfoca el buscador dentro, buscar
// filtra, elegir cierra y enfoca el composer, Escape cierra, y
// escribir sin foco va al chat sin robarlo de un input.
func TestDropdownModeloFlujoSimulado(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node no disponible para la simulación DOM")
	}
	html := pageHTML
	seg := func(a, b string) string {
		i := strings.Index(html, a)
		j := strings.Index(html, b)
		if i < 0 || j < i {
			t.Fatalf("segmento %s..%s no encontrado", a, b)
		}
		return html[i:j]
	}
	script := seg("// dropdown-modelo:inicio", "// dropdown-modelo:fin") +
		seg("// foco-composer:inicio", "// foco-composer:fin")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "script.js"), []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sim.cjs"), []byte(dropdownSim), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, filepath.Join(dir, "sim.cjs"), filepath.Join(dir, "script.js")).CombinedOutput()
	if err != nil {
		t.Fatalf("simulación dropdown falló: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "TODO OK") {
		t.Fatalf("simulación dropdown sin TODO OK:\n%s", out)
	}
}

const dropdownSim = `
const fs = require('fs');
const script = fs.readFileSync(process.argv[2], 'utf8');
class El {
  constructor(tag, id) { this.tagName = (tag || 'DIV').toUpperCase(); this.id = id || '';
    this.children = []; this.listeners = {}; this.dataset = {}; this.attrs = {};
    this.classes = new Set(); this.value = ''; this.textContent = ''; this.hidden = false;
    this.disabled = false; this.parent = null; const self = this;
    this.classList = { add: c => self.classes.add(c), remove: c => self.classes.delete(c),
      toggle: (c, f) => { if (f) self.classes.add(c); else self.classes.delete(c); },
      contains: c => self.classes.has(c) }; }
  set className(v) { this.classes = new Set(String(v).split(' ').filter(Boolean)); }
  get className() { return [...this.classes].join(' '); }
  set innerHTML(v) { if (v === '') this.children = []; }
  appendChild(el) { el.parent = this; this.children.push(el); return el; }
  get nextElementSibling() { if (!this.parent) return null;
    const i = this.parent.children.indexOf(this); return this.parent.children[i + 1] || null; }
  querySelectorAll(sel) { const cls = sel.replace('.', ''); const out = [];
    const walk = el => { for (const c of el.children) { if (c.classes.has(cls)) out.push(c); walk(c); } };
    walk(this); return out; }
  contains(el) { for (let e = el; e; e = e.parent) if (e === this) return true; return false; }
  closest(sel) { const tags = sel.split(',').map(s => s.trim().toUpperCase());
    for (let e = this; e; e = e.parent) if (tags.includes(e.tagName)) return e; return null; }
  addEventListener(t, f) { (this.listeners[t] ||= []).push(f); }
  dispatch(t, ev) { ev = ev || {}; if (!ev.target) ev.target = this;
    ev.preventDefault = ev.preventDefault || (() => {}); ev.stopPropagation = () => {};
    (this.listeners[t] || []).forEach(f => f(ev)); }
  dispatchEvent(ev) { this.dispatch(ev.type, ev); return true; }
  setAttribute(k, v) { this.attrs[k] = v; }
  focus() { globalThis.document.activeElement = this; }
}
class FakeEvent { constructor(type) { this.type = type; } }
const els = {};
const mk = (tag, id) => { const el = new El(tag, id); els[id] = el; return el; };
const picker = mk('div', 'modelPicker'), btn = mk('button', 'modelBtn');
const panel = mk('div', 'modelPanel'); panel.hidden = true;
const search = mk('input', 'modelSearch'), list = mk('div', 'modelList');
const sel = mk('select', 'model'), input = mk('textarea', 'input');
const overlay = mk('div', 'settingsOverlay');
picker.appendChild(btn); picker.appendChild(panel);
panel.appendChild(search); panel.appendChild(list);
sel.value = 'auto';
globalThis.document = { activeElement: null, listeners: {},
  addEventListener(t, f) { (this.listeners[t] ||= []).push(f); },
  createElement: tag => new El(tag) };
globalThis.Event = FakeEvent;
const $ = id => els[id];
const modelLabels = new Map([['auto', 'Auto'], ['auto:groq', 'Auto · groq'],
  ['llama', 'Llama · groq'], ['deepseek', 'DeepSeek · tokenharbor']]);
let allModels = [
  { id: 'auto', displayName: 'Auto', hasKey: true },
  { id: 'auto:groq', displayName: 'Auto groq', provider: 'groq', platform: 'groq', hasKey: true },
  { id: 'llama', displayName: 'Llama', provider: 'groq', platform: 'groq', hasKey: true },
  { id: 'deepseek', displayName: 'DeepSeek', provider: 'tokenharbor', platform: 'tokenharbor', hasKey: true }];
const platformIcon = () => new El('img');
const updateModelIcon = () => {};
eval(script);
const assert = (c, m) => { if (!c) { console.error('FALLO', m); process.exit(1); } };
renderModelList();
assert(list.querySelectorAll('.model-item').length === 4, '4 items');
assert(list.children[1].dataset.value === 'auto', 'auto primero');
btn.dispatch('click');
assert(!panel.hidden, 'panel abierto');
assert(document.activeElement === search, 'foco en buscador dentro');
search.value = 'groq'; filtrarModelos();
const vis = list.querySelectorAll('.model-item').filter(i => !i.hidden).map(i => i.dataset.value);
assert(vis.join(',') === 'auto:groq,llama', 'filtro groq: ' + vis);
search.dispatch('keydown', { key: 'Enter', target: search });
assert(sel.value === 'auto:groq', 'Enter elige auto:groq');
assert(panel.hidden, 'elegir cierra');
assert(document.activeElement === input, 'elegir enfoca composer');
btn.dispatch('click');
document.listeners.keydown.forEach(f => f({ key: 'Escape', target: search, preventDefault() {} }));
assert(panel.hidden, 'Escape cierra');
assert(document.activeElement === btn, 'Escape devuelve foco al botón');
// Escribir sin foco va al chat; en un input no se roba.
input.value = ''; input.selectionStart = 0; input.selectionEnd = 0;
const body = new El('body');
document.listeners.keydown.forEach(f => f({ key: 'h', target: body, preventDefault() {} }));
assert(input.value === 'h', 'tecla va al composer: ' + input.value);
assert(document.activeElement === input, 'foco al composer al escribir');
document.listeners.keydown.forEach(f => f({ key: 'x', target: search, preventDefault() {} }));
assert(input.value === 'h', 'no roba foco del buscador');
console.log('TODO OK');
`
