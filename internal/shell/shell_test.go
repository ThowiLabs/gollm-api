package shell

import (
	"strings"
	"testing"
)

// TestSidebar: el shell único lleva las mismas entradas y orden
// en todas las páginas propias (§43).
func TestSidebar(t *testing.T) {
	s := Sidebar("datos", "tok123")
	wantOrder := []string{
		`href="/panel"`, `href="/playground"`, `href="/claves-api"`,
		`href="/modelos"`, `href="/perfiles"`, `href="/orden-auto"`,
		`href="/modelos-perfil"`, `href="/uso"`, `href="/datos"`,
		`href="/ajustes"`, `href="/cuenta"`,
	}
	pos := -1
	for _, want := range wantOrder {
		i := strings.Index(s, want)
		if i < 0 {
			t.Errorf("sidebar missing %q", want)
			continue
		}
		if i < pos {
			t.Errorf("sidebar entry %q out of order", want)
		}
		pos = i
	}
	for _, want := range []string{
		`action="/logout"`, `value="tok123"`, "Cerrar sesión",
		`<a href="/datos" title="Datos" class="active" aria-current="page">`,
		`<span class="g-label">Datos</span>`, `gollm-sidebar`, `g-collapsed`,
		"GoLLM-API",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("sidebar missing %q", want)
		}
	}
	if n := strings.Count(s, `class="active"`); n != 1 {
		t.Errorf("active entries = %d, want 1", n)
	}
	for _, banned := range []string{
		"/admin/", "Modelos media", "Búsqueda", "Decisiones", "Especialistas",
	} {
		if strings.Contains(s, banned) {
			t.Errorf("sidebar still contains %q", banned)
		}
	}
}
