package claves

import "testing"

// §47: una key en error por saturación o sondeo interrumpido no
// cuenta como rota en el panel; un error real sí.
func TestClassifySaturadoNoEsError(t *testing.T) {
	base := keyRow{Enabled: true, Decrypts: true, Status: "error"}
	for _, errText := range []string{
		"saturado (transitorio, no es error de la key): HTTP 503: overloaded",
		"sondeo de salud interrumpido",
	} {
		k := base
		k.LastHealthError = errText
		if bucket, reason := classify(k); bucket != "sinProbar" || reason != "saturado" {
			t.Fatalf("classify(%q) = %s/%s", errText, bucket, reason)
		}
	}
	k := base
	k.LastHealthError = "HTTP 500: internal"
	if bucket, _ := classify(k); bucket != "mal" {
		t.Fatalf("classify error real = %s", bucket)
	}
}
