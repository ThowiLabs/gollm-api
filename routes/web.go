package routes

import (
	"io"
	"net/http"
	"time"

	"go.laravel.com/auth"
	"go.laravel.com/db"

	"go.laravel.com/config"
	"go.laravel.com/middleware"
	"go.laravel.com/routing"
	"go.laravel.com/web"

	"app/handlers/ajustes"
	"app/handlers/busqueda"
	"app/handlers/claves"
	"app/handlers/cuenta"
	"app/handlers/datos"
	"app/handlers/documentacion"
	"app/handlers/login"
	"app/handlers/panel"
	"app/handlers/playground"
	"app/handlers/spike"
	"app/handlers/uso"
	"app/handlers/welcome"
	"app/internal/brand"
	"app/internal/llmapi"
	"app/internal/platformicons"
)

func Web(route *routing.Router, cfg *config.Config) {
	route.Get("/", welcome.Show)

	// The site's own identity (internal/brand): the owner's
	// favicon.svg, embedded in the binary. Served at both
	// /favicon.svg and /favicon.ico so browsers that ask for
	// the .ico by default get the same mark; public/favicon.ico
	// (skeleton artwork) is gone so nothing shadows this.
	favicon := func(*web.Request) *web.Response {
		res := web.Stream(func(w io.Writer) error {
			_, err := w.Write(brand.SVG())
			return err
		})
		res.WithHeader("Content-Type", brand.ContentType)
		res.WithHeader("Cache-Control", "public, max-age=86400")
		return res
	}
	route.Get("/favicon.svg", favicon)
	route.Get("/favicon.ico", favicon)

	// Provider favicons, embedded in the binary
	// (internal/platformicons): the panel and the playground show
	// each platform's own mark next to its name. Public and
	// cacheable — they are the providers' public favicons, nothing
	// sensitive — and unknown platforms get a generated fallback,
	// so the route never 404s.
	route.Get("/assets/platforms/{platform}", func(r *web.Request) *web.Response {
		data, contentType := platformicons.Serve(r.PathValue("platform"))
		res := web.Stream(func(w io.Writer) error {
			_, err := w.Write(data)
			return err
		})
		res.WithHeader("Content-Type", contentType)
		res.WithHeader("Cache-Control", "public, max-age=86400")
		return res
	})

	// Downloaded favicons of custom providers
	// (internal/platformicons store): fetched from the provider
	// origin when it was added, edited or imported, validated as
	// an image and kept in settings. The id is a hash of the
	// origin; without a stored icon the route serves the
	// generated initial (?n=name), so it never 404s either.
	// Public like the embedded favicons, with nosniff and a
	// sandbox CSP because the bytes came from a third party.
	route.Get("/assets/provider-icons/{id}", func(r *web.Request) *web.Response {
		data, contentType, cache := []byte(platformicons.FallbackSVG(r.URL.Query().Get("n"))),
			"image/svg+xml", "public, max-age=60"
		if icon, ok := platformicons.Lookup(r, db.From(r), r.PathValue("id")); ok {
			data, contentType, cache = icon.Data, icon.ContentType, "public, max-age=86400"
		}
		res := web.Stream(func(w io.Writer) error {
			_, err := w.Write(data)
			return err
		})
		res.WithHeader("Content-Type", contentType)
		res.WithHeader("Cache-Control", cache)
		res.WithHeader("X-Content-Type-Options", "nosniff")
		res.WithHeader("Content-Security-Policy", "default-src 'none'; sandbox")
		return res
	})

	// The application's own login. The route name "login" is what
	// the Halogen panel (WithoutLogin) and auth.Authenticate send
	// guests to; the handler verifies scrypt credentials against the
	// original users table and mints an original sessions row.
	route.Get("/login", login.Show).Name("login")
	route.Post("/login", login.Store)
	route.Post("/logout", login.Logout).Name("logout")

	// The playground: the application's own chat page (see
	// handlers/playground for why it is not a Halogen custom page),
	// behind the same session as the panel, linked from its
	// sidebar. It lives at the top level, NOT under /admin:
	// Halogen's renderer treats sidebar URLs under the panel path
	// as Inertia visits and renders this plain HTML page broken
	// inside a sheet; outside the panel path the sidebar item is a
	// plain link and navigates full-page. Chat streams through the
	// llmapi engine in-process; the unified key never reaches the
	// browser.
	// Rutas viejas del panel Halogen (§43): redirigen a las
	// páginas propias equivalentes para que marcadores y enlaces
	// guardados sigan funcionando.
	for old, nuevo := range map[string]string{
		"/admin":                "/panel",
		"/admin/models":         "/modelos",
		"/admin/profiles":       "/perfiles",
		"/admin/fallback":       "/orden-auto",
		"/admin/profile-models": "/modelos-perfil",
		"/admin/api-keys":       "/claves-api",
		"/admin/search-engines": "/busqueda",
	} {
		destino := nuevo
		route.Get(old, func(*web.Request) *web.Response { return web.Redirect(destino) })
	}
	route.Get("/admin/playground", func(*web.Request) *web.Response {
		return web.Redirect("/playground")
	})
	pg := route.Prefix("/playground").Middleware(auth.Authenticate{}).Timeout(10 * time.Minute)
	pg.Get("", playground.Show).Name("playground")
	pg.Get("/models", playground.Models)
	pg.Get("/conversations", playground.Conversations)
	pg.Get("/conversations/{id}", playground.Conversation)
	pg.Delete("/conversations/{id}", playground.DeleteConversation)
	pg.Put("/conversations/{id}", playground.RenameConversation)
	pg.Post("/render", playground.RenderMarkdown)
	pg.Post("/chat", playground.Chat)
	pg.Get("/attachments/{sha}", playground.Attachment)

	// Datos: export/import, backups, declarative config and the
	// signed catalog, in the original formats (handlers/datos).
	// Top-level like the playground so the sidebar link navigates
	// full-page instead of opening as an Inertia sheet.
	dt := route.Prefix("/datos").Middleware(auth.Authenticate{}).Timeout(10 * time.Minute)
	dt.Get("", datos.Show).Name("datos")
	dt.Post("/export", datos.ExportKeys)
	dt.Post("/config-global/export", datos.ExportGlobalConfig)
	dt.Post("/config-global/preview", datos.PreviewGlobalConfig)
	dt.Post("/config-global/import", datos.ImportGlobalConfig)
	dt.Post("/import/preview", datos.ImportPreview)
	dt.Post("/import", datos.ImportDirect)
	dt.Post("/import-selected", datos.ImportSelected)
	dt.Get("/backups/tables", datos.BackupTables)
	dt.Get("/backups", datos.BackupList)
	dt.Post("/backups", datos.BackupCreate)
	dt.Post("/backups/restore-upload", datos.BackupRestoreUpload)
	dt.Post("/backups/{id}/download", datos.BackupDownload)
	dt.Post("/backups/{id}/restore", datos.BackupRestore)
	dt.Delete("/backups/{id}", datos.BackupDelete)
	dt.Get("/backups/schedule", datos.BackupScheduleGet)
	dt.Put("/backups/schedule", datos.BackupSchedulePut)
	dt.Get("/catalog", datos.CatalogState)
	dt.Post("/catalog/sync", datos.CatalogSync)
	dt.Post("/declarative", datos.DeclarativeImport)

	// Claves API agrupadas por plataforma (handlers/claves):
	// página propia top-level como Datos; el recurso Halogen
	// /admin/api-keys queda sin navegación como CRUD plano.
	cl := route.Prefix("/claves-api").Middleware(auth.Authenticate{}).Timeout(2 * time.Minute)
	cl.Get("", claves.Show).Name("claves-api")
	cl.Get("/{platform}", claves.Show)
	cl.Post("/keys", claves.Create)
	cl.Post("/provider/toggle", claves.ToggleProvider)
	cl.Put("/keys/{id}", claves.Update)
	cl.Delete("/keys/{id}", claves.Delete)
	cl.Post("/keys/{id}/probar", claves.Probe)
	cl.Post("/keys/{id}/modelos", claves.DiscoverModels)
	cl.Post("/keys/{id}/modelos/importar", claves.ImportModels)
	cl.Post("/keys/{id}/modelos/limpiar", claves.LimpiarModels)
	cl.Post("/commandcode/conectar", claves.ConectarCommandCode)
	cl.Post("/commandcode/pegar", claves.PegarCommandCode)
	cl.Get("/commandcode/estado", claves.EstadoCommandCode)
	cl.Post("/commandcode/desconectar", claves.DesconectarCommandCode)
	// El callback del login de Studio (§57) no es una ruta de
	// este servidor: Studio solo acepta
	// http://localhost:<5959-5968>/callback, así que Conectar
	// levanta un listener efímero en 127.0.0.1 con esa forma
	// exacta (handlers/claves/commandcode.go).

	// Panel y Modelos: páginas propias con shell único (§43),
	// antes dashboard/recurso Halogen.
	pn := route.Prefix("/panel").Middleware(auth.Authenticate{})
	pn.Get("", panel.Dashboard).Name("panel")
	md := route.Prefix("/modelos").Middleware(auth.Authenticate{})
	md.Get("", panel.Modelos).Name("modelos")
	md.Post("/{id}/favorito", panel.ModeloFavorito)
	md.Post("/{id}/habilitado", panel.ModeloHabilitado)
	md.Post("/{id}", panel.ModeloGuardar)
	pf := route.Prefix("/perfiles").Middleware(auth.Authenticate{})
	pf.Get("", panel.Perfiles).Name("perfiles")
	pf.Post("", panel.PerfilCrear)
	pf.Post("/{id}", panel.PerfilGuardar)
	pf.Post("/{id}/borrar", panel.PerfilBorrar)
	oa := route.Prefix("/orden-auto").Middleware(auth.Authenticate{})
	oa.Get("", panel.OrdenAuto).Name("orden-auto")
	oa.Post("/{id}/subir", panel.OrdenAutoMover(-1))
	oa.Post("/{id}/bajar", panel.OrdenAutoMover(1))
	oa.Post("/{id}/habilitado", panel.OrdenAutoHabilitado)
	oa.Post("/reordenar", panel.OrdenAutoReordenar)
	oa.Post("/{id}", panel.OrdenAutoGuardar)
	mp := route.Prefix("/modelos-perfil").Middleware(auth.Authenticate{})
	mp.Get("", panel.ModelosPerfil).Name("modelos-perfil")
	mp.Post("", panel.ModelosPerfilCrear)
	mp.Post("/{id}/subir", panel.ModelosPerfilMover(-1))
	mp.Post("/{id}/bajar", panel.ModelosPerfilMover(1))
	mp.Post("/{id}/habilitado", panel.ModelosPerfilHabilitado)
	mp.Post("/{id}/borrar", panel.ModelosPerfilBorrar)
	mp.Post("/{id}", panel.ModelosPerfilGuardar)

	// Busqueda web: motores del original con estado, orden,
	// activar/desactivar, prueba y relays propios.
	bq := route.Prefix("/busqueda").Middleware(auth.Authenticate{}).Timeout(2 * time.Minute)
	bq.Get("", busqueda.Show).Name("busqueda")
	bq.Post("/motor", busqueda.Motor)
	bq.Post("/probar", busqueda.Probar)
	bq.Post("/relay", busqueda.RelayCrear)
	bq.Post("/relay/borrar", busqueda.RelayBorrar)

	// Uso: read-only analytics over requests. Cuenta: own
	// password change. Both top-level own pages like Datos.
	route.Get("/documentacion", documentacion.Show).Name("documentacion").Middleware(auth.Authenticate{})
	route.Get("/uso", uso.Show).Name("uso").Middleware(auth.Authenticate{})
	route.Get("/cuenta", cuenta.Show).Name("cuenta").Middleware(auth.Authenticate{})
	route.Post("/cuenta/password", cuenta.ChangePassword).Middleware(auth.Authenticate{})
	route.Post("/cuenta/key/reveal", cuenta.RevealKey).Middleware(auth.Authenticate{})
	route.Post("/cuenta/key/regenerate", cuenta.RegenerateKey).Middleware(auth.Authenticate{})

	// Ajustes: text routing settings, client profiles, URL tokens.
	aj := route.Prefix("/ajustes").Middleware(auth.Authenticate{})
	aj.Get("", ajustes.Show).Name("ajustes")
	aj.Post("", ajustes.Save)
	aj.Post("/client-profiles", ajustes.CreateClientProfile)
	aj.Post("/client-profiles/{id}/toggle", ajustes.ToggleClientProfile)
	aj.Post("/client-profiles/{id}/rotate", ajustes.RotateClientProfile)
	aj.Post("/url-tokens", ajustes.CreateURLToken)
	aj.Post("/url-tokens/{id}/revoke", ajustes.RevokeURLToken)
	aj.Post("/proxy/global", ajustes.SaveGlobalProxy)
	aj.Post("/proxy/key", ajustes.SaveKeyProxy)
	aj.Post("/proxy/model", ajustes.SaveModelProxy)

	// The OpenAI-compatible gateway. It lives in the web group
	// because the API group mounts under /api and clients expect
	// /v1 at the root; CSRF is removed (bearer-key auth, no session)
	// and the timeout covers slow providers and long streams.
	v1 := route.Prefix("/v1").Without(middleware.ValidateCSRFToken{}).Timeout(10 * time.Minute)
	v1.Get("/models", llmapi.Models)
	v1.Post("/chat/completions", llmapi.ChatCompletions)
	v1.Post("/embeddings", llmapi.Embeddings)
	v1.Post("/responses", llmapi.Responses)
	v1.Post("/messages", llmapi.Messages)
	v1.Post("/messages/count_tokens", llmapi.CountTokens)
	v1.Post("/images/generations", llmapi.Images)
	v1.Post("/audio/speech", llmapi.Speech)
	v1.Post("/audio/transcriptions", llmapi.Transcriptions)
	v1.Post("/search", llmapi.Search)
	v1.Get("/search/engines", llmapi.SearchEngines)
	v1.Post("/decisions", llmapi.Decisions)
	v1.Post("/systemone", llmapi.Decisions)
	v1.Get("/decisions/models", llmapi.DecisionModels)
	v1.Get("/text/models", llmapi.TextModels)
	v1.Post("/text/translate", llmapi.TextTranslate)
	v1.Post("/text/summarize", llmapi.TextSummarize)
	// Text-gap surfaces (§39): legacy completions, model
	// retrieve, usage ledger, moderations, rerank, Codex
	// catalog, providers, OpenAPI/docs, URL tokens.
	v1.Post("/completions", llmapi.Completions)
	v1.Get("/models/{id...}", llmapi.ModelRetrieve)
	v1.Get("/usage", llmapi.Usage)
	v1.Post("/moderations", llmapi.Moderations)
	v1.Post("/rerank", llmapi.Rerank)
	v1.Get("/codex/models", llmapi.CodexModels)
	v1.Get("/providers", llmapi.Providers)
	v1.Get("/openapi.json", llmapi.OpenAPI)
	v1.Get("/docs", llmapi.Docs)
	v1.Post("/t/{token}/chat/completions", llmapi.URLTokenSurface("chat"))
	v1.Post("/t/{token}/responses", llmapi.URLTokenSurface("responses"))
	v1.Post("/t/{token}/messages", llmapi.URLTokenSurface("messages"))
	v1.Options("/chat/completions", llmapi.CORSPreflight)
	v1.Options("/messages", llmapi.CORSPreflight)
	v1.Options("/responses", llmapi.CORSPreflight)
	v1.Options("/models", llmapi.CORSPreflight)

	// Doubled /v1/v1 and missing-/v1 tolerance, like the
	// original: clients that paste a base URL ending in /v1 and
	// then append /v1/messages (Claude Desktop) or paste the
	// bare root (Dyad) still land on the same handlers.
	doubled := route.Prefix("/v1/v1").Without(middleware.ValidateCSRFToken{}).Timeout(10 * time.Minute)
	doubled.Get("/models", llmapi.Models)
	doubled.Post("/chat/completions", llmapi.ChatCompletions)
	doubled.Post("/completions", llmapi.Completions)
	doubled.Post("/responses", llmapi.Responses)
	doubled.Post("/messages", llmapi.Messages)
	doubled.Post("/messages/count_tokens", llmapi.CountTokens)
	doubled.Post("/embeddings", llmapi.Embeddings)
	bare := route.Without(middleware.ValidateCSRFToken{}).Timeout(10 * time.Minute)
	bare.Post("/chat/completions", llmapi.ChatCompletions)
	bare.Post("/completions", llmapi.Completions)
	bare.Post("/responses", llmapi.Responses)
	bare.Post("/messages", llmapi.Messages)
	bare.Post("/embeddings", llmapi.Embeddings)
	route.Without(middleware.ValidateCSRFToken{}).Timeout(10*time.Minute).
		Post("/v1", llmapi.ChatCompletions)

	// Gemini surface (/v1beta) and Ollama emulation (/api),
	// MCP, and balancer status.
	gemini := route.Prefix("/v1beta").Without(middleware.ValidateCSRFToken{}).Timeout(10 * time.Minute)
	gemini.Get("/models", llmapi.GeminiModels)
	gemini.Post("/models/{rest...}", llmapi.GeminiAction)
	ollama := route.Prefix("/api").Without(middleware.ValidateCSRFToken{}).Timeout(10 * time.Minute)
	ollama.Get("/tags", llmapi.OllamaTags)
	ollama.Get("/version", llmapi.OllamaVersion)
	ollama.Post("/show", llmapi.OllamaShow)
	ollama.Post("/chat", llmapi.OllamaChat)
	ollama.Post("/generate", llmapi.OllamaGenerate)
	ollama.Post("/embed", llmapi.OllamaEmbed)
	ollama.Post("/embeddings", llmapi.OllamaEmbeddings)
	mcp := route.Without(middleware.ValidateCSRFToken{}).Timeout(10 * time.Minute)
	mcp.Post("/mcp", llmapi.MCPHandler)
	mcp.Get("/mcp", llmapi.MCPHandler)
	mcp.Delete("/mcp", llmapi.MCPHandler)
	route.Get("/livez", llmapi.Livez)
	route.Get("/readyz", llmapi.Readyz)

	// Phase 0 spike: proves SSE streams survive past 60 seconds.
	route.Timeout(5*time.Minute).Get("/spike/stream", spike.Stream)

	route.Fallback(func(*web.Request) *web.Response {
		return web.Abort(http.StatusNotFound)
	})
}
