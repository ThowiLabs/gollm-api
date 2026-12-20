package panel

import (
	"strings"
	"testing"

	"app/internal/llmapi"
)

// Panel desaturado (§49): una card por provider con las keys en
// líneas, detalle solo si hay problema y alertas solo con fallos.
func TestProviderQuotaHTMLAgrupaPorProvider(t *testing.T) {
	pct := 40
	html := providerQuotaHTML(providerQuota{
		Name: "Numes.ai",
		Note: "límite y gasto de la key",
		Lines: []usageCard{
			{Label: "principal", Value: "40%", Level: "ok", Pct: &pct,
				Hint: "hoy $0.1000", Detail: "detalle que no debe salir"},
			{Label: "respaldo", Value: "sin límite", Level: "gray",
				Hint: "hoy $0.0000", Detail: "tampoco debe salir"},
		},
	})
	if strings.Count(html, `class="card quota"`) != 1 {
		t.Fatalf("debe ser una sola card por provider: %s", html)
	}
	if strings.Count(html, `class="qline"`) != 2 {
		t.Fatalf("deben ser dos líneas de key: %s", html)
	}
	if !strings.Contains(html, "40%") || !strings.Contains(html, `role="progressbar"`) {
		t.Fatalf("falta valor o barra: %s", html)
	}
	if strings.Contains(html, "no debe salir") {
		t.Fatalf("sin problema no se pinta el detalle: %s", html)
	}
}

func TestProviderQuotaHTMLDetalleSoloConProblema(t *testing.T) {
	pct := 100
	html := providerQuotaHTML(providerQuota{
		Name: "XKiro",
		Lines: []usageCard{
			{Label: "principal", Value: "agotado", Level: "danger", Pct: &pct,
				Detail: "tokens free hoy 100/100 · quedan 0",
				Alert:  "XKiro · principal: tokens free de hoy agotados."},
		},
	})
	if !strings.Contains(html, "revisar") {
		t.Fatalf("el resumen debe pedir revisar: %s", html)
	}
	if !strings.Contains(html, "quedan 0") {
		t.Fatalf("con problema sí se pinta el detalle: %s", html)
	}
	if got := providerQuotaHTML(providerQuota{Name: "NagaAI"}); got != "" {
		t.Fatalf("provider sin keys no pinta card: %q", got)
	}
}

func TestAlertsHTMLSoloConFallos(t *testing.T) {
	if got := alertsHTML(nil); got != "" {
		t.Fatalf("sin fallos no hay zona de alertas: %q", got)
	}
	if got := alertsHTML([]string{"", "  "}); got != "" {
		t.Fatalf("avisos vacíos no pintan nada: %q", got)
	}
	html := alertsHTML([]string{"Numes.ai · principal: key deshabilitada.",
		"Numes.ai · principal: key deshabilitada."})
	if strings.Count(html, "key deshabilitada") != 1 {
		t.Fatalf("las alertas se deduplican: %s", html)
	}
	if !strings.Contains(html, `role="alert"`) {
		t.Fatalf("falta role=alert: %s", html)
	}
}

// Cards dinámicas (§58): agotado alerta, no-aplica y desconocido
// sin lector no alertan; desconocido con lector curado sí.
func TestReadingCardAlertas(t *testing.T) {
	agotado := readingCard("Ollama Cloud", "principal", llmapi.ProviderQuotaReading{
		Known: true, Exhausted: true, Value: "sin saldo", Source: "real · /api/balance"}, true)
	if agotado.Level != "danger" || agotado.Alert == "" {
		t.Fatalf("agotado debe alertar: %+v", agotado)
	}
	sinGo := readingCard("OpenCode Zen", "principal", llmapi.ProviderQuotaReading{
		NotApplicable: true, Value: "sin Go", Source: "real · zen/go usage"}, true)
	if sinGo.Level != "gray" || sinGo.Alert != "" {
		t.Fatalf("no-aplica no debe alertar: %+v", sinGo)
	}
	desconocido := readingCard("Groq", "principal", llmapi.ProviderQuotaReading{
		Source: "sin endpoint"}, false)
	if desconocido.Alert != "" || desconocido.Level != "gray" {
		t.Fatalf("desconocido sin lector no debe alertar: %+v", desconocido)
	}
	ilegible := readingCard("OpenRouter", "principal", llmapi.ProviderQuotaReading{
		Source: "real · /key", Err: "openrouter cuota: HTTP 500"}, true)
	if ilegible.Alert == "" || ilegible.Level != "danger" {
		t.Fatalf("lector curado ilegible debe alertar: %+v", ilegible)
	}
	transitoria := readingCard("TokenHarbor", "principal", llmapi.ProviderQuotaReading{
		Source: "real · free-tier", Err: "transitorio (red/timeout): context deadline exceeded",
		Transient: true, Failures: 1}, true)
	if transitoria.Alert != "" || transitoria.Level != "gray" || transitoria.Value != "sin datos" {
		t.Fatalf("cuota transitoria no debe alertar ni parecer agotada: %+v", transitoria)
	}
	repetida := readingCard("TokenHarbor", "principal", llmapi.ProviderQuotaReading{
		Source: "real · free-tier", Err: "transitorio repetido",
		Transient: true, Failures: llmapi.TransientFailureLimit}, true)
	if repetida.Alert == "" || repetida.Level != "danger" {
		t.Fatalf("cuota transitoria repetida debe alertar: %+v", repetida)
	}
	auth := quotaUnreadCard("Google", "principal", "HTTP 401", "HTTP 401", false, true, 0)
	if auth.Alert == "" || auth.Level != "danger" {
		t.Fatalf("401 de cuota debe alertar: %+v", auth)
	}
	red := quotaUnreadCard("Google", "principal", "context deadline exceeded",
		"context deadline exceeded", true, false, 1)
	if red.Alert != "" || red.Level != "gray" {
		t.Fatalf("timeout de cuota no debe alertar: %+v", red)
	}
	if got := platformDisplay("groq", ""); got != "Groq" {
		t.Fatalf("platformDisplay groq = %q", got)
	}
}
