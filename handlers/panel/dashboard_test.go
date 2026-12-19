package panel

import (
	"strings"
	"testing"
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
