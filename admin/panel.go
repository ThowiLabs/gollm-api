// Package admin is the application's admin panel.
package admin

import (
	"context"
	_ "embed"

	"go.laravel.com/auth"

	"halogenhq.dev/halogen"
	"halogenhq.dev/halogen/navigation"
	"halogenhq.dev/halogen/react"
	"halogenhq.dev/halogen/schema"

	"app/internal/gollmauth"
	"app/models"
)

// spanish is the panel's full es catalog: every key of Halogen's
// en catalog translated (1303 keys), so no renderer string falls
// back to English. Missing keys would keep their en message, so
// completeness is checked against the installed module's en.json
// when Halogen is upgraded.
//
//go:embed lang/es.json
var spanish []byte

// panels declares what this package's panel shows its users.
var panels = halogen.For[models.User]()

type (
	// Resource is a resource of the records M in this package's panel.
	Resource[M any] = halogen.Resource[M, models.User]
	// Policy is what the panel's users may do with the records M.
	Policy[M any] = halogen.Policy[M, models.User]
)

// Panel returns the admin panel at /admin, which react draws.
// List it in Packages in bootstrap/app.go.
//
// The panel has no login of its own: WithoutLogin sends guests to
// the application's route named "login" (/login), where credentials
// are verified with scrypt against the original users table and a
// row is minted in the original sessions table. No registration, no
// password reset and no profile page are enabled, because those
// framework flows write bcrypt hashes that would break Level B
// compatibility.
func Panel() *halogen.Panel[models.User] {
	return halogen.NewPanel("admin", viewPanel).
		Renderer(react.New()).
		BrandName("GoLLM-API").
		BrandLogo("/favicon.svg").DarkModeBrandLogo("/favicon.svg").
		BrandLogoCollapsed("/favicon.svg").BrandLogoHeight("2rem").
		Favicon("/favicon.svg").TouchIcon("/favicon.svg").
		Locale("es").Translations("es", spanish).
		// Tema Material oscuro experimental (§36): preset de tokens
		// + lima de la identidad; oscuro por defecto como las
		// páginas propias, con el switcher disponible.
		ThemePreset(materialTheme()).
		DefaultThemeMode(schema.ThemeModeDark).
		// Elementos propios del dashboard (barra TokenHarbor y
		// bloque de endpoints con copiar): custom elements en JS
		// plano embebidos, sin CDN (admin/elements.go).
		AssetModules(dashboardElements()).
		FormattingLocale("es-MX").Timezone("America/Mexico_City").
		WithoutLogin().
		Dashboards(HomeDashboard()).
		Resources(APIKeys(), Models(), Profiles(), Fallback(), ProfileModels(), MediaModels(), SearchEngines(), DecisionModels(), SpecialistModels()).
		// The playground is the application's own page (streaming
		// chat needs more than a Halogen custom page's JSON
		// handlers); this item links it into the sidebar. The URL
		// is top-level on purpose: under /admin the renderer would
		// treat it as an Inertia visit and show the plain HTML
		// page broken in a sheet instead of navigating to it.
		NavigationItems(
			// Claves API agrupadas: página propia top-level
			// (/claves-api, handlers/claves); el recurso Halogen
			// queda sin navegación como CRUD plano de respaldo.
			navigation.NewItem("Claves API").
				URL("/claves-api").
				Icon(schema.IconKeyRound).
				Sort(2),
			navigation.NewItem("Playground").
				URL("/playground").
				Icon(schema.IconMessagesSquare).
				Sort(1),
			navigation.NewItem("Uso").
				URL("/uso").
				Icon(schema.IconActivity).
				Sort(9),
			navigation.NewItem("Datos").
				URL("/datos").
				Icon(schema.IconDatabase).
				Sort(11),
			navigation.NewItem("Ajustes").
				URL("/ajustes").
				Icon(schema.IconSettings).
				Sort(12),
			navigation.NewItem("Cuenta").
				URL("/cuenta").
				Icon(schema.IconUser).
				Sort(10),
		).
		// Panel routes run in the panel's own stack, not the web
		// stack, so the sessions-table check must be added here too:
		// an expired or revoked row forces logout even though the
		// framework session cookie still looks valid.
		Middleware(gollmauth.Middleware{}).
		UserNameFunc(func(u *models.User) string { return u.Email })
}

// viewPanel admits any authenticated user. gollm-api is a
// single-operator tool for now: accounts are created only from the
// server with gollm:create-user, so being able to sign in is the
// authorization. Tighten this (roles) before adding operators who
// should not administer everything.
func viewPanel() auth.Ability[models.User] {
	return func(_ context.Context, user *models.User) error {
		if user == nil {
			return auth.Deny("Inicia sesión para usar el panel.")
		}
		return nil
	}
}
