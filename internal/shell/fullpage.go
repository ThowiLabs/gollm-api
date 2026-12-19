package shell

import (
	"net/http"
	"strings"

	"go.laravel.com/web"
)

// FullPageMiddleware fuerza navegación completa del navegador
// cuando el panel (Inertia) intenta visitar una página propia
// (Uso, Datos, Cuenta, Playground, login) como visita Inertia.
//
// Causa raíz del «sin estilo» al dar clic en una card del
// dashboard: el Stat de Halogen enlaza con el Link de Inertia
// siempre (también fuera de /admin, a diferencia del item del
// sidebar, que fuera del panel es un enlace plano). La visita
// XHR a /uso recibía la página HTML completa con 200, que no es
// una respuesta Inertia; el cliente la mostraba en su hoja de
// respuesta inválida con el HTML del body pero sin el <style>
// del head, así que se veía fondo blanco, enlaces azules y el
// sidebar en línea.
//
// La corrección es el protocolo de Inertia para salir a una
// página externa: 409 con X-Inertia-Location hace que el cliente
// haga window.location a esa URL, y la página propia carga
// completa, con su CSS. Aplica a cualquier clic del panel
// (cards, sidebar, acciones) porque corta en el servidor, antes
// de auth: con la sesión caducada, la navegación completa cae en
// /login también completa en vez de inyectar el login sin estilo.
type FullPageMiddleware struct{}

// ownPages son las páginas propias HTML (fuera de /admin) que
// nunca deben servirse dentro de una visita Inertia.
var ownPages = map[string]bool{
	"/claves-api":       true,
	"/uso":              true,
	"/datos":            true,
	"/cuenta":           true,
	"/playground":       true,
	"/login":            true,
	"/admin/playground": true, // redirige a /playground
}

func (FullPageMiddleware) Handle(r *web.Request, next web.Next) *web.Response {
	own := ownPages[r.URL.Path] || strings.HasPrefix(r.URL.Path, "/claves-api/")
	if r.Method != http.MethodGet || r.Header.Get("X-Inertia") == "" || !own {
		return next(r)
	}
	res := web.HTML("")
	res.WithStatus(http.StatusConflict)
	res.WithHeader("X-Inertia-Location", r.FullURL())
	return res
}
