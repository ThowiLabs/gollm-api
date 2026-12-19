package welcome

import "go.laravel.com/web"

// Show sends visitors to the Halogen panel. The public surface of
// gollm-api is the OpenAI-compatible API, not a landing page.
func Show(r *web.Request) *web.Response {
	return web.Redirect("/panel")
}
