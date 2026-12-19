package feature_test

import (
	"testing"

	"app/tests"
)

// La raíz no es una landing: redirige al panel propio, y sin
// sesión el panel manda al login. El test heredado del
// esqueleto esperaba la página Inertia Welcome, que ya no
// existe (Halogen e Inertia fuera, PROYECTO.md §43).
func TestTheWelcomePageRenders(t *testing.T) {
	client := tests.New(t)

	client.WithoutRedirects().Get("/").AssertRedirect("/panel")
	client.Get("/").AssertOK().AssertSee("GoLLM-API").AssertSee("Inicia sesión")
}
