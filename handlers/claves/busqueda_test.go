package claves

import (
	"strings"
	"testing"
)

// Providers de búsqueda en Claves API: seccion siempre visible con
// los 10 del original, crear cuenta oficial y activacion sin
// clave en Parallel/Keenable.
func TestBúsquedaEnClaves(t *testing.T) {
	if err := validateInput(keyInput{Platform: "parallel"}, true); err != nil {
		t.Fatalf("parallel sin clave rechazado: %v", err)
	}
	if err := validateInput(keyInput{Platform: "keenable"}, true); err != nil {
		t.Fatalf("keenable sin clave rechazado: %v", err)
	}
	if err := validateInput(keyInput{Platform: "tavily"}, true); err == nil {
		t.Fatal("tavily sin clave aceptado")
	}
	html := page("tok", groupKeys(nil), nil, "", "", "")
	for _, want := range []string{
		"Búsqueda web", "Tavily", "Exa", "Firecrawl", "Linkup",
		"Parallel", "SerpSearch", "Keenable", "Brave Search",
		"Outcrawl", "TinyFish", "Activar sin clave",
		"https://app.tavily.com/home",
		"https://dashboard.exa.ai/api-keys",
		"https://agent.tinyfish.ai/api-keys",
		`href="/busqueda"`, "1.000 búsquedas/mes",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("page missing %q", want)
		}
	}
	drill := page("tok", groupKeys(nil), nil, "parallel", "", "")
	for _, want := range []string{"Activar sin clave", "sin clave", `href="/busqueda"`} {
		if !strings.Contains(drill, want) {
			t.Errorf("drill parallel missing %q", want)
		}
	}
}
