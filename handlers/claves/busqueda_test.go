package claves

import (
	"strings"
	"testing"
)

// Providers de búsqueda en Claves API: sin clave plegados como LLM,
// keyless visibles, los 10 del original, crear cuenta oficial y activacion sin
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
	if !strings.Contains(html, `id="busqueda-web"`) {
		t.Error("sección búsqueda sin ancla busqueda-web")
	}
	if !strings.Contains(html, `id="busquedaSinClaves"`) {
		t.Error("búsqueda sin clave no está plegada")
	}
	plegado := strings.Index(html, `id="busquedaSinClaves"`)
	if strings.Index(html, "Parallel") > plegado || strings.Index(html, "Keenable") > plegado {
		t.Error("keyless Parallel/Keenable deben verse sin desplegar")
	}
	if strings.Index(html, "Tavily") < plegado {
		t.Error("Tavily sin clave debe ir plegado")
	}
	tavily := page("tok", groupKeys(nil), nil, "tavily", "", "")
	for _, want := range []string{`href="/claves-api#busqueda-web"`, ">Búsqueda web</a>",
		`<a href="/busqueda" title="Búsqueda" class="active"`} {
		if !strings.Contains(tavily, want) {
			t.Errorf("drill tavily missing %q", want)
		}
	}
	if strings.Contains(tavily, "Todas las plataformas") {
		t.Error("drill de búsqueda regresa a claves LLM")
	}
	texto := page("tok", groupKeys(nil), nil, "groq", "", "")
	if !strings.Contains(texto, `href="/claves-api"`) || !strings.Contains(texto, "Todas las plataformas") {
		t.Error("drill de texto perdió su regreso")
	}
	drill := page("tok", groupKeys(nil), nil, "parallel", "", "")
	for _, want := range []string{"Activar sin clave", "sin clave", `href="/busqueda"`} {
		if !strings.Contains(drill, want) {
			t.Errorf("drill parallel missing %q", want)
		}
	}
}
