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
	html := page("tok", groupKeys(keys), keys, "", "")
	for _, want := range []string{
		"Claves API", "Crear clave API", "TokenHarbor", "1 en total",
		"1 funciona", "Google AI Studio", `data-crear="google"`,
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
	// Combobox de proveedor buscable (sin popup nativo que se
	// cierra solo) + buscador principal + anti-autofill.
	for _, want := range []string{
		`id="buscar"`, `placeholder="Buscar plataforma…"`,
		`id="fPlatformSearch"`, `placeholder="Escribe para buscar proveedor…"`,
		`role="combobox"`, `id="fPlatformList"`, `role="listbox"`,
		`data-platform-option`, `data-platform="google"`,
		`platformBox.contains(ev.target)`, `ev.stopPropagation()`,
		`filterPlatformOptions`, `behavior: "auto"`,
		`focus({preventScroll: true})`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("page missing %q", want)
		}
	}
	for _, banned := range []string{
		`<select id="fPlatform"`, `behavior: "smooth"`,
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
		`<label for="fPlatformSearch">Proveedor</label>`,
		`<label for="fLabel">Etiqueta</label>`,
		`<label for="fKey">Clave API</label>`,
		`<label for="fBase">URL base (custom)</label>`,
		`<label class="check" for="fEnabled">`,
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
	drill := page("tok", groupKeys(keys), keys, "google", "google")
	for _, want := range []string{
		"Google AI Studio", "Crear clave API", "AI Studio",
		`id="fPlatform" value="google"`,
		`data-platform="google"`,
		`value="Google AI Studio (Gemini) (google)"`,
	} {
		if !strings.Contains(drill, want) {
			t.Errorf("drill missing %q", want)
		}
	}
}

// TestComboboxProveedorFlujoCompleto reproduce en Node con DOM
// falso el flujo exacto del dueño: escribir «google», elegir
// Google AI Studio y que la lista cierre con el foco fuera del
// combobox; clic en Etiqueta/token sin reabrir el selector.
// Regresión: el handler de focus abría la lista y elegir devolvía
// el foco al buscador, así que el selector quedaba abierto
// tapando Etiqueta/Clave.
func TestComboboxProveedorFlujoCompleto(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node no disponible para la simulación DOM")
	}
	html := page("tok", groupKeys(nil), nil, "", "")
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
	if err := os.WriteFile(filepath.Join(dir, "sim.cjs"), []byte(comboboxSim), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, filepath.Join(dir, "sim.cjs"), filepath.Join(dir, "script.js")).CombinedOutput()
	if err != nil {
		t.Fatalf("simulación combobox falló: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "TODO OK") {
		t.Fatalf("simulación combobox sin TODO OK:\n%s", out)
	}
}

const comboboxSim = `
const fs = require('fs');
const script = fs.readFileSync(process.argv[2], 'utf8');
class El {
  constructor(id) { this.id = id; this.value = ''; this.dataset = {}; this.listeners = {};
    this.attrs = {}; this.classes = new Set(); this.textContent = ''; this.checked = false;
    this.children = []; this.parent = null; const self = this;
    this.classList = { add: c => self.classes.add(c), remove: c => self.classes.delete(c),
      toggle: (c, f) => { if (f) self.classes.add(c); else self.classes.delete(c); },
      contains: c => self.classes.has(c) }; }
  addEventListener(t, f) { (this.listeners[t] ||= []).push(f); }
  dispatch(t, ev) { ev = ev || {}; if (!ev.target) ev.target = this;
    let prevented = false; ev.preventDefault = () => { prevented = true; };
    ev.stopPropagation = () => {};
    (this.listeners[t] || []).forEach(f => f(ev)); return prevented; }
  setAttribute(k, v) { this.attrs[k] = v; }
  select() { this.selected = true; }
  focus() { if (globalThis.document.activeElement === this) return;
    const prev = globalThis.document.activeElement;
    globalThis.document.activeElement = this;
    if (prev) { const ev = { relatedTarget: this };
      prev.dispatch('focusout', ev);
      if (prev.parent) prev.parent.dispatch('focusout', ev); }
    this.dispatch('focus', {}); }
  contains(el) { return el === this || this.children.includes(el); }
  scrollIntoView() {}
}
const els = {};
const mk = id => { if (!els[id]) els[id] = new El(id); return els[id]; };
function option(platform, label) { const el = new El('opt-' + platform);
  el.dataset = { platform: platform, label: label, search: (label + ' ' + platform).toLowerCase() };
  return el; }
const optGoogle = option('google', 'Google AI Studio (Gemini) (google)');
const optHarbor = option('tokenharbor', 'TokenHarbor (tokenharbor)');
const options = [optHarbor, optGoogle];
const docListeners = {};
globalThis.document = { activeElement: null, getElementById: mk,
  querySelectorAll: sel => sel.includes('data-platform-option') ? options : [],
  addEventListener: (t, f) => { (docListeners[t] ||= []).push(f); } };
globalThis.location = { href: '' };
mk('fPlatform').value = 'tokenharbor';
mk('fPlatformSearch').value = 'TokenHarbor (tokenharbor)';
mk('fPlatformList').classes.add('oculto');
mk('formCard').dataset.crear = '';
const box = mk('platformBox');
box.children = [mk('fPlatformSearch'), mk('fPlatformList'), optGoogle, optHarbor];
box.children.forEach(el => { el.parent = box; });
eval(script);
let fails = 0;
function check(name, cond) { console.log((cond ? 'PASS ' : 'FAIL ') + name); if (!cond) fails++; }
const list = mk('fPlatformList'), search = mk('fPlatformSearch');
const docClick = target => { const ev = { target: target, preventDefault: () => {}, stopPropagation: () => {} };
  (docListeners['click'] || []).forEach(f => f(ev)); };
search.focus(); search.dispatch('click');
check('clic abre la lista', !list.classList.contains('oculto'));
search.value = 'google'; search.dispatch('input');
check('filtrar deja Google visible', !optGoogle.classList.contains('oculto'));
check('filtrar oculta TokenHarbor', optHarbor.classList.contains('oculto'));
const prevented = optGoogle.dispatch('mousedown');
if (!prevented) optGoogle.focus();
optGoogle.dispatch('click');
check('elegir Google cierra la lista', list.classList.contains('oculto'));
check('plataforma elegida es google', mk('fPlatform').value === 'google');
check('foco sale del combobox tras elegir', document.activeElement !== search);
check('foco va a Etiqueta tras elegir', document.activeElement === mk('fLabel'));
mk('fLabel').focus(); docClick(mk('fLabel'));
check('clic Etiqueta mantiene foco en Etiqueta', document.activeElement === mk('fLabel'));
check('clic Etiqueta no reabre combobox', list.classList.contains('oculto'));
mk('fKey').focus(); docClick(mk('fKey'));
check('clic token mantiene foco en token', document.activeElement === mk('fKey'));
check('clic token no reabre combobox', list.classList.contains('oculto'));
search.focus(); search.dispatch('click');
check('clic en proveedor reabre a proposito', !list.classList.contains('oculto'));
mk('fLabel').focus(); docClick(mk('fLabel'));
check('clic fuera cierra la lista', list.classList.contains('oculto'));
console.log(fails === 0 ? 'TODO OK' : fails + ' FALLOS');
process.exit(fails === 0 ? 0 : 1);
`
