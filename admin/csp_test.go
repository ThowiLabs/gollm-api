package admin

import (
	"io/fs"
	"strings"
	"testing"
)

// TestDashboardElementsSinEstilosInline guarda la corrección de
// §38: la CSP del panel (style-src-elem 'self' + nonce) bloquea
// el elemento <style> inyectado en runtime y los estilos inline,
// así que el módulo de elementos no puede crear ninguno; sus
// estilos viven en la hoja del tema servida same-origin.
func TestDashboardElementsSinEstilosInline(t *testing.T) {
	js, err := fs.ReadFile(elementFiles, "elements/dist/elements.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, prohibido := range []string{
		"createElement('style')",
		`createElement("style")`,
		".style.",
		"style=",
		"insertRule",
	} {
		if strings.Contains(string(js), prohibido) {
			t.Errorf("elements.js contiene %q: la CSP del panel lo bloquea", prohibido)
		}
	}

	css, err := fs.ReadFile(themeFiles, "theme/dist/theme.css")
	if err != nil {
		t.Fatal(err)
	}
	for _, clase := range []string{
		".g-th-bar", ".g-th-fill-ok", ".g-th-fill-warn",
		".g-th-fill-danger", ".g-th-fill-gray",
		".g-th-value-ok", ".g-ep-code", ".g-ep-copy",
	} {
		if !strings.Contains(string(css), clase) {
			t.Errorf("theme.css no define %s: el widget quedaría sin estilo", clase)
		}
	}
}
