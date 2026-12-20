package claves

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCustomProviderName(t *testing.T) {
	cases := []struct {
		k    keyRow
		want string
	}{
		{keyRow{GroupLabel: "numes.ai", BaseURL: "https://api.numes.ai/v1"}, "numes.ai"},
		{keyRow{BaseURL: "https://api.numes.ai/v1"}, "api.numes.ai"},
		{keyRow{Label: "mi llama"}, "mi llama"},
		{keyRow{}, "Custom"},
	}
	for _, c := range cases {
		if got := customProviderName(c.k); got != c.want {
			t.Errorf("customProviderName(%+v) = %q, quiero %q", c.k, got, c.want)
		}
	}
}

func TestGroupKeysCustomDistinct(t *testing.T) {
	keys := []keyRow{
		{ID: 1, Platform: "custom", GroupLabel: "numes.ai", BaseURL: "https://api.numes.ai/v1", Enabled: true, Decrypts: true, Status: "healthy"},
		{ID: 2, Platform: "custom", BaseURL: "http://127.0.0.1:8080/v1", Enabled: true, Decrypts: true, Status: "unknown"},
	}
	groups := groupKeys(keys)
	var names []string
	for _, g := range groups {
		if g.Provider != "" {
			names = append(names, g.Name)
		}
	}
	if len(names) != 2 || names[0] != "numes.ai" {
		t.Fatalf("providers custom = %v, quiero numes.ai y 127.0.0.1:8080", names)
	}
}

func TestIsFreeModelID(t *testing.T) {
	for _, id := range []string{"deepseek-v4-flash:free", "glm-5.3-free", "free-gemma", "x/free", "modelo (free)", "qwen_free"} {
		if !isFreeModelID(id) {
			t.Errorf("%s debería detectarse free", id)
		}
	}
	for _, id := range []string{"deepseek-v4-flash", "freedom-model", "gpt-5.6"} {
		if isFreeModelID(id) {
			t.Errorf("%s no debería detectarse free", id)
		}
	}
}

func TestFetchUpstreamModelsMock(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		if r.URL.Path != "/v1/models" {
			t.Errorf("path = %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"deepseek-v4-flash:free","context_length":1048576},{"id":"modelo-nuevo"},{"id":"deepseek-v4-flash:free"}]}`))
	}))
	defer srv.Close()
	models, err := fetchUpstreamModels(context.Background(), srv.URL+"/v1", "clave-test")
	if err != nil {
		t.Fatal(err)
	}
	if gotAuth != "Bearer clave-test" {
		t.Fatalf("auth = %q", gotAuth)
	}
	if len(models) != 2 || models[0].ContextLength != 1048576 {
		t.Fatalf("modelos = %+v", models)
	}
	if !isFreeModelID(models[0].ID) {
		t.Fatal("deepseek-v4-flash:free no detectado free")
	}
}

func TestMatchKnown(t *testing.T) {
	catalog := []knownModel{
		{ModelID: "deepseek-v4-flash", DisplayName: "DeepSeek V4 Flash", ContextWindow: 1048576},
		{ModelID: "deepseek/deepseek-v4-flash", DisplayName: "otro", ContextWindow: 131072},
	}
	got := matchKnown(catalog, "deepseek-v4-flash:free")
	if got == nil || got.ContextWindow != 1048576 {
		t.Fatalf("match = %+v", got)
	}
	if matchKnown(catalog, "modelo-desconocido-xyz") != nil {
		t.Fatal("match inesperado")
	}
	if !strings.Contains(got.DisplayName, "DeepSeek") {
		t.Fatal(got.DisplayName)
	}
}

func TestDiscoveryTargetAllProviders(t *testing.T) {
	// Plataforma normal: base registrada + Bearer tal cual.
	base, bearer, err := discoveryTarget(keyRow{Platform: "groq"}, "gsk-test")
	if err != nil || base != "https://api.groq.com/openai/v1" || bearer != "gsk-test" {
		t.Fatalf("groq: %q %q %v", base, bearer, err)
	}
	// La base_url de la clave manda sobre la registrada.
	base, _, err = discoveryTarget(keyRow{Platform: "groq", BaseURL: "http://127.0.0.1:9999/v1/"}, "k")
	if err != nil || base != "http://127.0.0.1:9999/v1" {
		t.Fatalf("override: %q %v", base, err)
	}
	// Cloudflare: plantilla {account} y Bearer = solo el token.
	base, bearer, err = discoveryTarget(keyRow{Platform: "cloudflare"}, "acct123:tok-abc")
	if err != nil || bearer != "tok-abc" || !strings.Contains(base, "/accounts/acct123/") {
		t.Fatalf("cloudflare: %q %q %v", base, bearer, err)
	}
	// Custom: su URL base.
	base, _, err = discoveryTarget(keyRow{Platform: "custom", BaseURL: "https://api.numes.ai/api/v1"}, "k")
	if err != nil || base != "https://api.numes.ai/api/v1" {
		t.Fatalf("custom: %q %v", base, err)
	}
	// Plataforma de búsqueda sin endpoint de modelos: error claro.
	if _, _, err = discoveryTarget(keyRow{Platform: "tavily"}, "k"); err == nil {
		t.Fatal("tavily debería dar error claro")
	}
}

func TestRevisarModelosEnTodoProvider(t *testing.T) {
	keys := []keyRow{{ID: 7, Platform: "groq", Label: "principal", Status: "healthy",
		Enabled: true, Decrypts: true, Masked: "gsk_...abcd"}}
	html := page("tok", groupKeys(keys), keys, "groq", "", "")
	if !strings.Contains(html, "Revisar modelos") || !strings.Contains(html, `data-modelos="7"`) {
		t.Fatal("el drill de groq no lleva botón Revisar modelos")
	}
}

func TestEditarProviderCustomVisible(t *testing.T) {
	keys := []keyRow{{ID: 7, Platform: "custom", Label: "numes", BaseURL: "https://api.numes.ai/v1", Enabled: true, Decrypts: true, Status: "healthy"}}
	groups := groupKeys(keys)
	var g group
	for _, c := range groups {
		if c.Provider == "api.numes.ai" {
			g = c
		}
	}
	if g.EditKey == nil || g.EditKey.ID != 7 {
		t.Fatalf("EditKey = %+v, quiero la clave 7", g.EditKey)
	}
	card := cardHTML(g, false)
	if !strings.Contains(card, "Editar provider") || !strings.Contains(card, `data-group="api.numes.ai"`) {
		t.Fatalf("tarjeta sin Editar provider precargado: %s", card)
	}
	drill := drillView("custom", groups, keys, "api.numes.ai")
	if strings.Count(drill, "Editar provider") != 1 || !strings.Contains(drill, `data-base="https://api.numes.ai/v1"`) {
		t.Fatalf("drill sin Editar provider en cabecera")
	}
	if got := providerNameOf(keyInput{Platform: "custom", GroupLabel: "Numes", BaseURL: "https://api.numes.ai/v1"}); got != "Numes" {
		t.Fatalf("providerNameOf = %q, quiero Numes", got)
	}
}

// §54: metadatos reales de Naga/XKiro/Groq clasifican no-chat y
// sin acceso; Google se normaliza sin prefijo models/.
func TestUsableChatMetadata(t *testing.T) {
	no := []upstreamModel{
		{ID: "google/gemini-3.8-flash-lite-tts:free", Kinds: []string{"speech"}, PrimaryOperation: "speech"},
		{ID: "nvidia/nemotron-3.5-embed-1b:free", Kinds: []string{"embeddings"}},
		{ID: "particle-ai/particle-1:free", Kinds: []string{}},
		{ID: "whisper-large-v3", InputModalities: []string{"audio"}, OutputModalities: []string{"transcription"}},
	}
	// particle-1: kinds vacío pero availability out_of_stock.
	no[2].Availability = &struct {
		Status string `json:"status"`
	}{Status: "out_of_stock"}
	discontinued := upstreamModel{ID: "deepseek/deepseek-v4.1-flash-free", Modality: "chat"}
	available := false
	discontinued.Access = &struct {
		Available *bool  `json:"available"`
		Reason    string `json:"reason"`
	}{Available: &available, Reason: "discontinued"}
	no = append(no, discontinued)
	for _, up := range no {
		if usable, reason := usableChat(up); usable || reason == "" {
			t.Errorf("%s usable=%v reason=%q, quiero no usable con motivo", up.ID, usable, reason)
		}
	}
	yes := []upstreamModel{
		{ID: "z-ai/glm-5.3:free", Kinds: []string{"chat"}},
		{ID: "qwen/qwen3.8-27b", InputModalities: []string{"text", "image"}, OutputModalities: []string{"text"}},
		{ID: "deepseek/deepseek-v4.1-flash:free"},
	}
	for _, up := range yes {
		if usable, reason := usableChat(up); !usable {
			t.Errorf("%s no usable: %s", up.ID, reason)
		}
	}
	if got := normalizeUpstreamID("google", "models/gemini-3.8-flash"); got != "gemini-3.8-flash" {
		t.Fatalf("normalize google = %q", got)
	}
	if got := normalizeUpstreamID("naga", "google/gemini-3.8-flash-tts:free"); got != "google/gemini-3.8-flash-tts:free" {
		t.Fatalf("normalize naga = %q", got)
	}
}

// §55: visión y free desde metadatos reales del /models.
func TestUpstreamVisionYFree(t *testing.T) {
	vision := upstreamModel{ID: "qwen/qwen3.8-27b",
		InputModalities: []string{"text", "image"}}
	if v := upstreamVision(vision); v == nil || !*v {
		t.Fatalf("visión upstream = %v", v)
	}
	texto := upstreamModel{ID: "openai/gpt-oss-120b",
		InputModalities: []string{"text"}}
	if v := upstreamVision(texto); v == nil || *v {
		t.Fatalf("texto upstream = %v", v)
	}
	if v := upstreamVision(upstreamModel{ID: "x"}); v != nil {
		t.Fatalf("sin metadatos debería ser nil, no %v", *v)
	}
	free := []upstreamModel{
		{ID: "cohere/command-a", Pricing: []byte(`{"currency":"USD","input":0,"output":0}`)},
		{ID: "deepseek-v4-flash:free"},
		{ID: "google/gemma-4-31b-it:free", Pricing: []byte(`[{"meter":"input_token","price":"0"}]`)},
		{ID: "mimo-v2.5:free", Pricing: []byte(`{"input_usd_per_1m":0,"output_usd_per_1m":0}`)},
	}
	for _, up := range free {
		if !upstreamFree(up) {
			t.Errorf("%s debería ser free", up.ID)
		}
	}
	pago := upstreamModel{ID: "qwen/qwen3.8-27b",
		Pricing: []byte(`{"prompt":"0.0000008","completion":"0.000004"}`)}
	if upstreamFree(pago) {
		t.Error("qwen en Groq tiene precio de lista; free es por plan, no por precio 0")
	}
}
