package llmapi

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// Providers de busqueda: el catalogo completo del original con
// motores incluidos, para que agregar una clave (o activar sin
// clave) baste sin sync de catalogo.
func TestSearchCatalogCompleto(t *testing.T) {
	want := []string{"tavily", "exa", "firecrawl", "linkup", "parallel",
		"serpsearch", "keenable", "brave", "outcrawl", "tinyfish"}
	if len(SearchPlatforms) != len(want) {
		t.Fatalf("plataformas = %d, quiero %d", len(SearchPlatforms), len(want))
	}
	engines := map[string]bool{}
	for i, p := range SearchPlatforms {
		if p.Platform != want[i] {
			t.Fatalf("orden[%d] = %s, quiero %s", i, p.Platform, want[i])
		}
		if p.Name == "" || p.EngineID == "" || p.QuotaLabel == "" || p.SignupURL == "" {
			t.Fatalf("ficha incompleta: %+v", p)
		}
		if engines[p.EngineID] {
			t.Fatalf("engine id duplicado %s", p.EngineID)
		}
		engines[p.EngineID] = true
		if SignupURL(p.Platform) != p.SignupURL {
			t.Fatalf("signup %s = %q, quiero %q", p.Platform, SignupURL(p.Platform), p.SignupURL)
		}
	}
	for _, p := range SearchPlatforms {
		keyless := p.Platform == "parallel" || p.Platform == "keenable"
		if p.Keyless != keyless {
			t.Fatalf("%s keyless = %v, quiero %v", p.Platform, p.Keyless, keyless)
		}
	}
}

func TestMergeIncludedEngines(t *testing.T) {
	// Sin filas: los 10 motores incluidos en orden del original.
	all := mergeIncludedEngines(nil, nil, nil)
	if len(all) != 10 {
		t.Fatalf("motores = %d, quiero 10", len(all))
	}
	for i, e := range all {
		if !e.Included || !e.Enabled || e.DBID != 0 || e.EffectivePriority != int64(i) {
			t.Fatalf("motor[%d] = %+v", i, e)
		}
	}
	// Con fila de catalogo para tavily manda la fila; el apagado
	// en settings apaga el incluido; el provider apagado se marca.
	row := engine(9, "tavily", "tavily-search", 3)
	merged := mergeIncludedEngines([]SearchEngine{row},
		map[string]bool{"exa:exa-search": true},
		map[string]bool{"brave": true})
	if len(merged) != 10 {
		t.Fatalf("motores = %d, quiero 10", len(merged))
	}
	byPlatform := map[string]SearchEngine{}
	for _, e := range merged {
		byPlatform[e.Platform] = e
	}
	if byPlatform["tavily"].Included || byPlatform["tavily"].DBID != 9 {
		t.Fatalf("tavily debia ser la fila: %+v", byPlatform["tavily"])
	}
	if byPlatform["exa"].Enabled {
		t.Fatal("exa apagado en settings sigue habilitado")
	}
	if !byPlatform["brave"].ProviderDisabled {
		t.Fatal("brave debia llevar ProviderDisabled")
	}
}

func TestSearchChainRespetaProviderApagado(t *testing.T) {
	engines := mergeIncludedEngines(nil, nil, map[string]bool{"tavily": true})
	for i := range engines {
		engines[i].KeyCount, engines[i].HealthyKeyCount = 1, 1
	}
	chain, err := searchChain(engines, SearchOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(chain) != 9 || chain[0].Platform != "exa" {
		t.Fatalf("cadena = %d motores, primero %v", len(chain), chain[0].Platform)
	}
	if _, err := searchChain(engines, SearchOptions{Engine: "tavily-search"}); err == nil ||
		!strings.Contains(err.message, "turned off") {
		t.Fatalf("pin a motor apagado: %v", err)
	}
}

func TestSearchEnginesBodyCompleto(t *testing.T) {
	engines := mergeIncludedEngines(nil, nil, nil)
	engines[0].KeyCount, engines[0].HealthyKeyCount = 1, 1
	store := &searchFakeStore{fakeStore: &fakeStore{}, engines: engines}
	body, err := searchService(store).SearchEnginesBody(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Data []map[string]any `json:"data"`
	}
	if json.Unmarshal(body, &out) != nil || len(out.Data) != 10 {
		t.Fatalf("engines body = %s", body)
	}
	if out.Data[0]["id"] != "tavily-search" || out.Data[0]["available"] != true ||
		out.Data[0]["keyless"] != false || out.Data[0]["quota_label"] == "" {
		t.Fatalf("tavily row = %v", out.Data[0])
	}
	if out.Data[4]["id"] != "parallel-search" || out.Data[4]["keyless"] != true ||
		out.Data[4]["available"] != false {
		t.Fatalf("parallel row = %v", out.Data[4])
	}
}
