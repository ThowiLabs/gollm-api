package claves

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestGroupKeysCountsAndOrder(t *testing.T) {
	keys := []keyRow{
		{Platform: "tokenharbor", Status: "healthy", Enabled: true, Decrypts: true},
		{Platform: "tokenharbor", Status: "healthy", Enabled: true, Decrypts: true},
		{Platform: "tokenharbor", Status: "error", Enabled: true, Decrypts: true},
		{Platform: "groq", Status: "invalid", Enabled: true, Decrypts: true},
		{Platform: "groq", Status: "healthy", Enabled: false, Decrypts: true},
		{Platform: "groq", Status: "healthy", Enabled: true, Decrypts: false},
		{Platform: "groq", Status: "unknown", Enabled: true, Decrypts: true},
	}
	groups := groupKeys(keys)
	if groups[0].Platform != "groq" || groups[0].Total != 4 || groups[0].Bien != 0 ||
		groups[0].SinProbar != 1 || groups[0].Mal != 3 {
		t.Fatalf("groq group = %+v", groups[0])
	}
	if groups[0].Motivos != "1 no descifra · 1 inválida · 1 deshabilitada" {
		t.Fatalf("motivos = %q", groups[0].Motivos)
	}
	if groups[1].Platform != "tokenharbor" || groups[1].Bien != 2 || groups[1].Mal != 1 {
		t.Fatalf("tokenharbor group = %+v", groups[1])
	}
	// Empty platforms follow, Google AI Studio among them.
	var google *group
	for i := range groups {
		if groups[i].Total == 0 && i < 2 {
			t.Fatalf("empty platform %s before configured ones", groups[i].Platform)
		}
		if groups[i].Platform == "google" {
			google = &groups[i]
		}
	}
	if google == nil || google.Total != 0 || !strings.Contains(google.Name, "AI Studio") {
		t.Fatalf("google group = %+v", google)
	}
}

func TestValidateInput(t *testing.T) {
	if err := validateInput(keyInput{Platform: "google", PlainKey: "AIza-test"}, true); err != nil {
		t.Fatal(err)
	}
	if err := validateInput(keyInput{Platform: "google", PlainKey: "AIza-…"}, true); err == nil {
		t.Fatal("google non-ASCII accepted")
	}
	if err := validateInput(keyInput{Platform: "custom", PlainKey: "local"}, true); err == nil {
		t.Fatal("custom without base_url accepted")
	}
	if err := validateInput(keyInput{Platform: "cloudflare", PlainKey: "sin-dos-puntos"}, true); err == nil {
		t.Fatal("cloudflare without account accepted")
	}
	if err := validateInput(keyInput{Platform: "groq"}, true); err == nil {
		t.Fatal("create without key accepted")
	}
	if err := validateInput(keyInput{Platform: "groq"}, false); err != nil {
		t.Fatalf("edit keeping key rejected: %v", err)
	}
	if capStored(nil) != 0 {
		t.Fatal("empty cap must be sin límite (0)")
	}
}

func TestPageGroupedMarkup(t *testing.T) {
	keys := []keyRow{{ID: 1, Platform: "tokenharbor", Label: "principal", Status: "healthy",
		Enabled: true, Decrypts: true, Masked: "thk_...abcd"}}
	html := page("tok", groupKeys(keys), keys, "", "", "")
	for _, want := range []string{
		"Claves API", "Crear clave API", "TokenHarbor", "1 en total",
		"1 funciona", "Google AI Studio", `data-agregar="google"`,
		"Plataformas sin claves", "/assets/platforms/tokenharbor",
		"/assets/platforms/google", `href="/claves-api"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("page missing %q", want)
		}
	}
	if strings.Contains(html, ` style="`) {
		t.Error("page has inline styles")
	}
	// Proveedor: select nativo + buscador separado que filtra
	// las opciones. El combobox propio (lista DOM absoluta con
	// favicons en botones) se quedaba abierto sobre
	// Etiqueta/Clave en el navegador real tras dos correcciones;
	// el popup nativo lo cierra el navegador y ningún clic en
	// otro campo lo reabre. Sin imágenes dentro de las opciones.
	for _, want := range []string{
		`id="buscar"`, `placeholder="Buscar plataforma…"`,
		`id="fPlatformSearch"`, `placeholder="Buscar proveedor…"`,
		`<select id="fPlatform">`, `<option value="google"`,
		`data-search="`, `renderPlatformOptions`,
		`behavior: "auto"`, `focus({preventScroll: true})`,
		`.fav{`, `pointer-events:none`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("page missing %q", want)
		}
	}
	for _, banned := range []string{
		`behavior: "smooth"`, `role="combobox"`, `role="listbox"`,
		`id="fPlatformList"`, `data-platform-option`, `platformBox`,
		`combo-option`, `combo-list`, `<input type="hidden" id="fPlatform"`,
	} {
		if strings.Contains(html, banned) {
			t.Errorf("page still contains %q", banned)
		}
	}
	// Todos los campos del formulario + buscador marcados para
	// que Bitwarden/LastPass no inyecten autofill.
	if n := strings.Count(html, `data-bwignore="true"`); n < 8 {
		t.Errorf("data-bwignore count = %d, want >= 8", n)
	}
	if n := strings.Count(html, `data-lpignore="true"`); n < 8 {
		t.Errorf("data-lpignore count = %d, want >= 8", n)
	}
	// Labels explícitos con for correcto e ids únicos en toda la
	// página: clic en «Etiqueta» enfoca fLabel, no la clave.
	for _, want := range []string{
		`<label for="fPlatform">Proveedor</label>`,
		`<label for="fLabel">Etiqueta</label>`,
		`<label for="fKey">Clave API</label>`,
		`<label for="fBase">URL base (custom)</label>`,
		`<label for="fEnabled">Habilitada</label>`,
		`<label for="fCapReq">`, `<label for="fCapTok">`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("page missing label %q", want)
		}
	}
	seenIDs := map[string]int{}
	for _, m := range regexp.MustCompile(` id="([^"]+)"`).FindAllStringSubmatch(html, -1) {
		seenIDs[m[1]]++
		if seenIDs[m[1]] > 1 {
			t.Errorf("id duplicado en la página: %s", m[1])
		}
	}
	for _, m := range regexp.MustCompile(`<label[^>]* for="([^"]+)"`).FindAllStringSubmatch(html, -1) {
		if seenIDs[m[1]] != 1 {
			t.Errorf("label for=%q sin id único (count=%d)", m[1], seenIDs[m[1]])
		}
	}
	// Sin trampas de clic/foco: todo botón con type explícito
	// (ningún submit implícito), ningún label envolviendo un
	// control y ninguna imagen dentro del select de proveedor.
	for _, m := range regexp.MustCompile(`<button[^>]*>`).FindAllString(html, -1) {
		if !strings.Contains(m, ` type="`) {
			t.Errorf("botón sin type: %s", m)
		}
	}
	for rest := html; ; {
		i := strings.Index(rest, "<label")
		if i < 0 {
			break
		}
		rest = rest[i:]
		j := strings.Index(rest, "</label>")
		if j < 0 {
			break
		}
		seg := rest[:j]
		if strings.Contains(seg, "<input") || strings.Contains(seg, "<select") || strings.Contains(seg, "<button") {
			t.Errorf("un label envuelve un control: %s", seg)
		}
		rest = rest[j+len("</label>"):]
	}
	if i := strings.Index(html, `<select id="fPlatform">`); i >= 0 {
		rest := html[i:]
		if j := strings.Index(rest, `</select>`); j >= 0 && strings.Contains(rest[:j], "<img") {
			t.Error("imagen dentro de las opciones del proveedor")
		}
	} else {
		t.Error("select de proveedor no encontrado")
	}
	// Regresión foco: la sección del formulario no debe llevar
	// data-crear. Lo llevaba (preselección inicial) y el handler
	// de los botones «Crear» se le enganchaba con el selector
	// genérico [data-crear]: cualquier clic en un input
	// burbujeaba hasta la sección, reabría «Crear» y el foco
	// volvía a «Buscar proveedor». La preselección viaja en
	// data-crear-inicial y los handlers solo escuchan botones.
	for _, want := range []string{
		`id="formCard" data-crear-inicial=""`,
		`querySelectorAll("button[data-crear]")`,
		`querySelectorAll("button[data-editar]")`,
		`dataset.crearInicial`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("page missing %q", want)
		}
	}
	for _, banned := range []string{
		`id="formCard" data-crear=`,
		`querySelectorAll("[data-crear]")`,
		`querySelectorAll("[data-editar]")`,
		`querySelectorAll("[data-probar]")`,
		`querySelectorAll("[data-borrar]")`,
		`autofocus`,
	} {
		if strings.Contains(html, banned) {
			t.Errorf("page still contains %q", banned)
		}
	}
	// focus() solo al abrir el formulario (mostrarForm), el
	// modal de agregar y con Enter en el buscador de proveedor:
	// 4 llamadas exactas.
	if n := strings.Count(html, ".focus("); n != 4 {
		t.Errorf(".focus( count = %d, want 4 (apertura + modal + Enter)", n)
	}
	drill := page("tok", groupKeys(keys), keys, "google", "google", "")
	for _, want := range []string{
		"Google AI Studio", "Crear clave API", "AI Studio",
		`<option value="google"`,
		`selected>Google AI Studio (Gemini) (google)</option>`,
	} {
		if !strings.Contains(drill, want) {
			t.Errorf("drill missing %q", want)
		}
	}
}

// TestSelectProveedorFlujoCompleto reproduce en Node con DOM
// falso el flujo exacto del dueño con el select nativo: buscar
// «google» filtra las opciones, Enter elige Google AI Studio y
// el foco va a Etiqueta; clic en Etiqueta/token no reabre nada
// (no hay lista DOM que abrir: el popup es del navegador).
// Regresión: el combobox propio se quedaba abierto tapando
// Etiqueta/Clave en el navegador real tras dos correcciones que
// esta misma simulación daba por buenas.
func TestSelectProveedorFlujoCompleto(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node no disponible para la simulación DOM")
	}
	html := page("tok", groupKeys(nil), nil, "", "", "")
	start := strings.LastIndex(html, "<script>")
	end := strings.LastIndex(html, "</script>")
	if start < 0 || end < start {
		t.Fatal("script inline no encontrado en la página")
	}
	script := html[start+len("<script>") : end]
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "script.js"), []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sim.cjs"), []byte(selectSim), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, filepath.Join(dir, "sim.cjs"), filepath.Join(dir, "script.js")).CombinedOutput()
	if err != nil {
		t.Fatalf("simulación select falló: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "TODO OK") {
		t.Fatalf("simulación select sin TODO OK:\n%s", out)
	}
}

const selectSim = `
const fs = require('fs');
const script = fs.readFileSync(process.argv[2], 'utf8');
class El {
  constructor(id) { this.id = id; this.value = ''; this.dataset = {}; this.listeners = {};
    this.attrs = {}; this.classes = new Set(); this.textContent = ''; this.checked = false;
    this.children = []; const self = this;
    this.classList = { add: c => self.classes.add(c), remove: c => self.classes.delete(c),
      toggle: (c, f) => { if (f) self.classes.add(c); else self.classes.delete(c); },
      contains: c => self.classes.has(c) }; }
  get options() { return this.children; }
  set innerHTML(v) { if (v === '') this.children = []; }
  appendChild(el) { this.children.push(el); return el; }
  addEventListener(t, f) { (this.listeners[t] ||= []).push(f); }
  dispatch(t, ev) { ev = ev || {}; if (!ev.target) ev.target = this;
    let prevented = false; ev.preventDefault = () => { prevented = true; };
    ev.stopPropagation = () => {};
    (this.listeners[t] || []).forEach(f => f(ev)); return prevented; }
  setAttribute(k, v) { this.attrs[k] = v; }
  focus() { globalThis.document.activeElement = this; this.dispatch('focus', {}); }
  scrollIntoView() {}
}
const els = {};
const mk = id => { if (!els[id]) els[id] = new El(id); return els[id]; };
function option(value, label) { const el = new El('');
  el.value = value; el.textContent = label;
  el.dataset = { search: (label + ' ' + value).toLowerCase() };
  return el; }
const sel = mk('fPlatform');
sel.children = [option('tokenharbor', 'TokenHarbor (tokenharbor)'),
  option('google', 'Google AI Studio (Gemini) (google)'),
  option('custom', 'Custom (OpenAI-compatible) (custom)')];
sel.value = 'tokenharbor';
mk('formCard').dataset.crear = '';
mk('formCard').classes.add('oculto');
const docListeners = {};
globalThis.document = { activeElement: null, getElementById: mk,
  createElement: tag => new El(''),
  querySelectorAll: sel2 => [],
  addEventListener: (t, f) => { (docListeners[t] ||= []).push(f); } };
globalThis.location = { href: '' };
eval(script);
let fails = 0;
function check(name, cond) { console.log((cond ? 'PASS ' : 'FAIL ') + name); if (!cond) fails++; }
const search = mk('fPlatformSearch');
const values = () => sel.children.map(o => o.value);
mk('crearBtn').onclick();
check('crear abre el formulario', !mk('formCard').classList.contains('oculto'));
check('foco inicial en el buscador', document.activeElement === search);
check('proveedor inicial tokenharbor', sel.value === 'tokenharbor');
search.value = 'google'; search.dispatch('input');
check('filtrar deja Google y el elegido', JSON.stringify(values()) === JSON.stringify(['tokenharbor', 'google']));
const prevented = search.dispatch('keydown', { key: 'Enter' });
check('Enter no envía el formulario', prevented);
check('Enter elige Google', sel.value === 'google');
check('buscador limpio tras elegir', search.value === '');
check('opciones completas tras elegir', values().length === 3);
check('foco va a Etiqueta tras elegir', document.activeElement === mk('fLabel'));
mk('fLabel').focus(); mk('fLabel').dispatch('click');
check('clic Etiqueta mantiene foco y proveedor',
  document.activeElement === mk('fLabel') && sel.value === 'google');
mk('fKey').focus(); mk('fKey').dispatch('click');
check('clic token mantiene foco y proveedor',
  document.activeElement === mk('fKey') && sel.value === 'google');
sel.value = 'custom'; sel.dispatch('change');
check('cambiar a custom muestra URL base', !mk('baseRow').classList.contains('oculto'));
check('ayuda de custom visible', mk('fAyuda').textContent.includes('Custom'));
search.value = 'sin-resultado'; search.dispatch('input');
check('filtro sin resultados conserva el elegido', JSON.stringify(values()) === JSON.stringify(['custom']));
console.log(fails === 0 ? 'TODO OK' : fails + ' FALLOS');
process.exit(fails === 0 ? 0 : 1);
`

// TestAgregarClaveModal: desde la card de un provider, «Agregar
// clave API» abre un modal con el provider fijo y solo clave y
// etiqueta; en el drill-down custom pide todo menos el nombre
// del provider (que viaja fijo, nunca se vuelve a preguntar).
func TestAgregarClaveModal(t *testing.T) {
	keys := []keyRow{
		{ID: 1, Platform: "google", Label: "principal", Status: "healthy", Enabled: true, Decrypts: true, Masked: "AIza...abcd"},
		{ID: 2, Platform: "custom", Label: "numes", GroupLabel: "numes.ai", BaseURL: "https://api.numes.ai/api/v1", Status: "healthy", Enabled: true, Decrypts: true, Masked: "sk-...wxyz"},
	}
	html := page("tok", groupKeys(keys), keys, "", "", "")
	for _, want := range []string{
		"Agregar clave API",
		`data-agregar="google"`,
		`data-agregar="custom" data-nombre="numes.ai" data-provider="numes.ai" data-base="https://api.numes.ai/api/v1" data-group="numes.ai"`,
		`id="agregarModal"`, `id="agregarForm"`,
		`<label for="mKey">Clave API</label>`,
		`<label for="mLabel">Etiqueta</label>`,
		`button[data-agregar]`, `button[data-agregar-custom]`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("page missing %q", want)
		}
	}
	// El modal no pide proveedor ni nombre del provider.
	modal := html[strings.Index(html, `id="agregarModal"`):]
	modal = modal[:strings.Index(modal, "<script>")]
	for _, banned := range []string{"fPlatform", "fGroup", "Nombre visible", "Proveedor</label>"} {
		if strings.Contains(modal, banned) {
			t.Errorf("modal de agregar pide %q y no debe", banned)
		}
	}
	// Drill-down custom: todo menos el nombre (URL base,
	// habilitada y caps en el extra; provider/base/grupo fijos).
	drill := page("tok", groupKeys(keys), keys, "custom", "", "numes.ai")
	for _, want := range []string{
		`data-agregar-custom="1" data-provider="numes.ai" data-base="https://api.numes.ai/api/v1" data-group="numes.ai"`,
		`<label for="mBase">URL base (custom)</label>`,
		`<label for="mEnabled">Habilitada</label>`,
		`<label for="mCapReq">`, `<label for="mCapTok">`,
		"customDrill: true",
	} {
		if !strings.Contains(drill, want) {
			t.Errorf("drill custom missing %q", want)
		}
	}
	// Drill-down normal: modal solo clave y etiqueta.
	drillGoogle := page("tok", groupKeys(keys), keys, "google", "", "")
	if !strings.Contains(drillGoogle, `data-agregar="google"`) {
		t.Errorf("drill google sin botón de agregar fijo")
	}
}
