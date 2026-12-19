package portability

import (
	"context"
	"strings"
	"testing"
)

// Ronda C: catálogo searchEngines (apply, meta, poda, snapshot
// ausente no toca, user intacta, disable local gana).

func TestCatalogSearchEnginesApply(t *testing.T) {
	ctx := context.Background()
	db, _ := testDB(t)
	if _, err := db.Exec(`INSERT INTO media_models (platform, model_id, display_name, modality, priority, enabled, source)
		VALUES ('custom', 'mi-relay', 'Relay mío', 'search', 1, 1, 'user'),
		       ('exa', 'exa-search', 'Exa viejo', 'search', 2, 1, 'catalog'),
		       ('brave', 'brave-search', 'Brave apagado local', 'search', 3, 0, 'catalog'),
		       ('tavily', 'tavily-search', 'Tavily user', 'search', 4, 1, 'user')`); err != nil {
		t.Fatal(err)
	}
	credits := 1.0
	news := true
	doc := catalogDocument{
		Version: "2026.12.19",
		SearchEngines: []catalogSearchEngine{
			{Platform: "tavily", EngineID: "tavily-search", DisplayName: "Tavily Search",
				Priority: 1, Enabled: true, QuotaLabel: "1000/mes",
				CreditsPerQuery: &credits,
				Features: &struct {
					News        *bool `json:"news"`
					Answer      *bool `json:"answer"`
					FullContent *bool `json:"fullContent"`
				}{News: &news},
				PremiumSince: "2026-12-01T00:00:00.000Z"},
			{Platform: "brave", EngineID: "brave-search", DisplayName: "Brave Search",
				Priority: 2, Enabled: true},
			{Platform: "proveedor-raro", EngineID: "raro-search", DisplayName: "Raro",
				Priority: 3, Enabled: true},
		},
	}
	counts, err := applyCatalog(ctx, db, doc)
	if err != nil {
		t.Fatal(err)
	}
	check := func(modelID string) (name string, enabled int, source, meta string, found bool) {
		var metaPtr *string
		err := db.QueryRow(`SELECT display_name, enabled, source, meta_json FROM media_models WHERE model_id = ?`, modelID).
			Scan(&name, &enabled, &source, &metaPtr)
		if metaPtr != nil {
			meta = *metaPtr
		}
		return name, enabled, source, meta, err == nil
	}
	// Fila user no pisada aunque el catálogo la liste.
	if name, _, source, _, ok := check("tavily-search"); !ok || name != "Tavily user" || source != "user" {
		t.Fatalf("user row pisada: %s %s %v", name, source, ok)
	}
	// Disable local gana sobre enable del catálogo; meta objeto JSON.
	if _, enabled, _, meta, ok := check("brave-search"); !ok || enabled != 0 || meta != "{}" {
		t.Fatalf("brave enabled=%d meta=%s ok=%v", enabled, meta, ok)
	}
	// Poda: exa catalog ausente del snapshot desaparece; el relay
	// custom user nunca se poda.
	if _, _, _, _, ok := check("exa-search"); ok {
		t.Fatal("exa catalog no podada")
	}
	if _, _, _, _, ok := check("mi-relay"); !ok {
		t.Fatal("relay custom podado")
	}
	if _, _, _, _, ok := check("raro-search"); ok {
		t.Fatal("plataforma desconocida aplicada")
	}
	if counts.SkippedUnknownPlatform < 1 || counts.Removed < 1 {
		t.Fatalf("counts %+v", counts)
	}

	// Snapshot ausente (nil): no toca motores existentes.
	doc2 := catalogDocument{Version: "2026.12.20"}
	if _, err := applyCatalog(ctx, db, doc2); err != nil {
		t.Fatal(err)
	}
	if _, _, _, _, ok := check("brave-search"); !ok {
		t.Fatal("snapshot ausente podó motores")
	}

	// Inserción nueva con meta completa.
	doc3 := catalogDocument{
		Version: "2026.12.21",
		SearchEngines: []catalogSearchEngine{
			{Platform: "linkup", EngineID: "linkup-search", DisplayName: "Linkup",
				Priority: 5, Enabled: true, CreditsPerQuery: &credits,
				PremiumSince: "2026-12-01T00:00:00.000Z"},
			{Platform: "brave", EngineID: "brave-search", DisplayName: "Brave Search",
				Priority: 2, Enabled: true},
		},
	}
	if _, err := applyCatalog(ctx, db, doc3); err != nil {
		t.Fatal(err)
	}
	_, _, source, meta, ok := check("linkup-search")
	if !ok || source != "catalog" || !strings.Contains(meta, "creditsPerQuery") ||
		!strings.Contains(meta, "premiumSince") {
		t.Fatalf("linkup ok=%v source=%s meta=%s", ok, source, meta)
	}
}
