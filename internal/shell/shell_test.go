package shell

import (
	"strings"
	"testing"
)

func TestSidebar(t *testing.T) {
	s := Sidebar("datos", "tok123")
	for _, want := range []string{
		`href="/admin"`, `href="/playground"`, `href="/claves-api"`,
		`href="/admin/models"`, `href="/admin/profiles"`, `href="/admin/fallback"`,
		`href="/admin/profile-models"`, `href="/uso"`, `href="/datos"`, `href="/cuenta"`,
		`action="/logout"`, `value="tok123"`, "Cerrar sesión",
		`<a href="/datos" class="active" aria-current="page">`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("sidebar missing %q", want)
		}
	}
	if n := strings.Count(s, `class="active"`); n != 1 {
		t.Errorf("active entries = %d, want 1", n)
	}
	// Foco LLM de texto: estas opciones no salen en el sidebar
	// (recursos/endpoints siguen registrados, solo sin item).
	for _, banned := range []string{
		`href="/admin/media-models"`, `href="/admin/search-engines"`,
		`href="/admin/decision-models"`, `href="/admin/specialist-models"`,
		"Modelos media", "Búsqueda", "Decisiones", "Especialistas",
	} {
		if strings.Contains(s, banned) {
			t.Errorf("sidebar still contains %q", banned)
		}
	}
}
