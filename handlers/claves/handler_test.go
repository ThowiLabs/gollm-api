package claves

import (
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
	drill := page("tok", groupKeys(keys), keys, "google", "google")
	for _, want := range []string{"Google AI Studio", "Crear clave API", "AI Studio", `value="google" selected`} {
		if !strings.Contains(drill, want) {
			t.Errorf("drill missing %q", want)
		}
	}
}
