package portability

import (
	"context"
	"strings"
	"testing"
)

// Ronda D1: catálogo decisionModels + specialistTextModels
// (apply, meta, poda, snapshot ausente, user intacta).
func TestCatalogDecisionAndSpecialistApply(t *testing.T) {
	ctx := context.Background()
	db, _ := testDB(t)
	if _, err := db.Exec(`INSERT INTO media_models (platform, model_id, display_name, modality, priority, enabled, source)
		VALUES ('custom', 'mi-decider', 'Decider mío', 'decision', 1, 1, 'user'),
		       ('openrouter', 'viejo-decide', 'Viejo', 'decision', 2, 1, 'catalog'),
		       ('cloudflare', '@cf/cloudflare/clef-flash', 'Clef apagado local', 'decision', 3, 0, 'catalog'),
		       ('ovh', 'Olala-v1.0-translate', 'OVH translate viejo', 'translation', 0, 1, 'catalog'),
		       ('ovh', 'Olala-v1.0-summarise', 'OVH summarise user', 'summarization', 0, 1, 'user')`); err != nil {
		t.Fatal(err)
	}
	ctxWin := int64(32768)
	doc := catalogDocument{
		Version: "2026.12.19",
		DecisionModels: []catalogDecisionModel{
			{Platform: "cloudflare", ModelID: "@cf/cloudflare/clef-flash", DisplayName: "Clef Flash",
				Priority: 1, Enabled: true, QuotaLabel: "neurons", ContextWindow: &ctxWin,
				PremiumSince: "2026-12-01T00:00:00.000Z"},
			{Platform: "halx", ModelID: "THX-01", DisplayName: "HAL-X THX-01",
				Priority: 2, Enabled: true},
			{Platform: "proveedor-raro", ModelID: "raro-decide", DisplayName: "Raro",
				Priority: 3, Enabled: true},
			{Platform: "custom", ModelID: "custom-decide", DisplayName: "Custom",
				Priority: 4, Enabled: true},
		},
		SpecialistTextModels: []catalogSpecialistModel{
			{Platform: "ovh", ModelID: "Olala-v1.0-translate", DisplayName: "Olala Translate",
				Task: "translation", Enabled: true},
			{Platform: "tanod", ModelID: "argos-translate", DisplayName: "Argos Translate",
				Task: "translation", Enabled: true},
			{Platform: "ovh", ModelID: "Olala-v1.0-translate", DisplayName: "Duplicado tarea mala",
				Task: "summarization", Enabled: true},
		},
	}
	counts, err := applyCatalog(ctx, db, doc)
	if err != nil {
		t.Fatal(err)
	}
	check := func(modelID string) (name, modality string, enabled int, source, meta string, found bool) {
		var metaPtr *string
		err := db.QueryRow(`SELECT display_name, modality, enabled, source, meta_json FROM media_models WHERE model_id = ?`, modelID).
			Scan(&name, &modality, &enabled, &source, &metaPtr)
		if metaPtr != nil {
			meta = *metaPtr
		}
		return name, modality, enabled, source, meta, err == nil
	}
	if name, _, _, source, _, ok := check("mi-decider"); !ok || name != "Decider mío" || source != "user" {
		t.Fatalf("custom user pisada: %s %s %v", name, source, ok)
	}
	if _, modality, enabled, _, meta, ok := check("@cf/cloudflare/clef-flash"); !ok ||
		modality != "decision" || enabled != 0 || !strings.Contains(meta, "contextWindow") ||
		!strings.Contains(meta, "premiumSince") {
		t.Fatalf("clef modality=%s enabled=%d meta=%s ok=%v", modality, enabled, meta, ok)
	}
	if _, _, _, source, _, ok := check("THX-01"); !ok || source != "catalog" {
		t.Fatalf("halx no aplicado ok=%v source=%s", ok, source)
	}
	if _, _, _, _, _, ok := check("viejo-decide"); ok {
		t.Fatal("decision catalog ausente no podada")
	}
	if _, _, _, _, _, ok := check("raro-decide"); ok {
		t.Fatal("plataforma decision desconocida aplicada")
	}
	if _, _, _, _, _, ok := check("custom-decide"); ok {
		t.Fatal("custom de catálogo aplicado")
	}
	if name, modality, _, _, _, ok := check("Olala-v1.0-translate"); !ok ||
		name != "Olala Translate" || modality != "translation" {
		t.Fatalf("specialist ovh name=%s modality=%s ok=%v", name, modality, ok)
	}
	if _, _, _, source, _, ok := check("argos-translate"); !ok || source != "catalog" {
		t.Fatalf("tanod specialist ok=%v source=%s", ok, source)
	}
	if counts.SkippedUnknownPlatform < 3 || counts.Removed < 1 {
		t.Fatalf("counts %+v", counts)
	}

	// Decision snapshot ausente: no poda decision; specialist
	// ausente sí revoca filas catalog (regla del original), pero
	// la fila user de summarise queda.
	doc2 := catalogDocument{Version: "2026.12.20"}
	if _, err := applyCatalog(ctx, db, doc2); err != nil {
		t.Fatal(err)
	}
	if _, _, _, _, _, ok := check("THX-01"); !ok {
		t.Fatal("snapshot decision ausente podó modelos")
	}
	if _, _, _, _, _, ok := check("argos-translate"); ok {
		t.Fatal("specialist catalog no revocado sin registry")
	}
	if _, _, _, source, _, ok := check("Olala-v1.0-summarise"); !ok || source != "user" {
		t.Fatalf("specialist user podado ok=%v source=%s", ok, source)
	}
}
