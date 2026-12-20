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
	k.LastHealthError = "HTTP 400: petición inválida"
	if bucket, _ := classify(k); bucket != "mal" {
		t.Fatalf("classify error real = %s", bucket)
	}
}

func TestClassifyTimeoutNoEsError(t *testing.T) {
	base := keyRow{Enabled: true, Decrypts: true, Status: "error",
		LastHealthError: "sin respuesta del proveedor: context deadline exceeded"}
	if bucket, reason := classify(base); bucket != "sinProbar" || reason != "red inestable" {
		t.Fatalf("classify timeout legacy = %s/%s", bucket, reason)
	}
	base.Status = "healthy"
	if bucket, _ := classify(base); bucket != "bien" {
		t.Fatalf("classify sana con timeout = %s", bucket)
	}
	base.Status = "error"
	base.LastHealthError = "transitorio repetido (3 fallos seguidos de red/timeout): context deadline exceeded"
	if bucket, _ := classify(base); bucket != "mal" {
		t.Fatalf("classify timeout repetido = %s", bucket)
	}
	base.Status = "invalid"
	base.LastHealthError = "HTTP 401: invalid api key"
	if bucket, reason := classify(base); bucket != "mal" || reason != "inválida" {
		t.Fatalf("classify 401 = %s/%s", bucket, reason)
	}
}
