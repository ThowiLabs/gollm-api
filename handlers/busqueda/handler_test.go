package busqueda

import (
	"strings"
	"testing"

	"app/internal/llmapi"
)

func TestPageBusqueda(t *testing.T) {
	engines := llmapi.IncludedSearchEngines()
	html := page("tok", engines)
	for _, want := range []string{
		"Búsqueda web", "Tavily", "Exa", "Firecrawl", "Linkup",
		"Parallel", "SerpSearch", "Keenable", "Brave Search",
		"Outcrawl", "TinyFish", "Activar sin clave",
		"Crear cuenta / Obtener clave", "https://app.tavily.com/home",
		"https://api-dashboard.search.brave.com/app/keys",
		`href="/busqueda"`, `href="/claves-api/tavily"`,
		"Relay propio", "data-probar=", "Falta la clave",
		"Sin activar: funciona sin clave", "0 de 10 motores listos",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("page missing %q", want)
		}
	}
	if strings.Contains(html, ` style="`) {
		t.Error("page has inline styles")
	}
	if n := strings.Count(html, "data-activar-sin-clave="); n != 2 {
		t.Errorf("activar sin clave = %d, quiero 2 (Parallel y Keenable)", n)
	}
}
