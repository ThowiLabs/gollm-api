package shell_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"go.laravel.com/web"

	"app/internal/shell"
)

// La visita Inertia del panel a una página propia debe salir como
// navegación completa (409 + X-Inertia-Location); todo lo demás
// pasa tal cual. Sin esto, el cliente inyectaba el HTML de /uso
// sin su CSS al dar clic en una card del dashboard.
func TestFullPageMiddleware(t *testing.T) {
	next := func(r *web.Request) *web.Response { return web.HTML("ok") }
	cases := []struct {
		name     string
		method   string
		path     string
		inertia  bool
		conflict bool
	}{
		{"claves inertia", http.MethodGet, "/claves-api", true, true},
		{"claves drill inertia", http.MethodGet, "/claves-api/google", true, true},
		{"uso inertia", http.MethodGet, "/uso", true, true},
		{"datos inertia", http.MethodGet, "/datos", true, true},
		{"cuenta inertia", http.MethodGet, "/cuenta", true, true},
		{"playground inertia", http.MethodGet, "/playground", true, true},
		{"login inertia", http.MethodGet, "/login", true, true},
		{"uso completa", http.MethodGet, "/uso", false, false},
		{"panel inertia", http.MethodGet, "/admin", true, false},
		{"recurso inertia", http.MethodGet, "/admin/models", true, false},
		{"post cuenta inertia", http.MethodPost, "/cuenta/password", true, false},
		{"api inertia", http.MethodGet, "/v1/models", true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, "http://127.0.0.1:8099"+tc.path, nil)
			if tc.inertia {
				req.Header.Set("X-Inertia", "true")
			}
			res := shell.FullPageMiddleware{}.Handle(web.NewRequest(req), next)
			if tc.conflict {
				if res.Status != http.StatusConflict {
					t.Fatalf("status = %d, quiero 409", res.Status)
				}
				want := "http://127.0.0.1:8099" + tc.path
				if got := res.Header.Get("X-Inertia-Location"); got != want {
					t.Fatalf("X-Inertia-Location = %q, quiero %q", got, want)
				}
			} else if res.Status == http.StatusConflict {
				t.Fatalf("no debía cortar con 409")
			}
		})
	}
}
