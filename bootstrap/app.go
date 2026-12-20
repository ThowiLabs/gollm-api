package bootstrap

import (
	"context"
	"log/slog"
	"os"
	"strings"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/auth"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/middleware"

	"app/commands"
	"app/internal/freellmdb"
	"app/internal/gollmauth"
	"app/internal/llmapi"
	"app/internal/portability"
	"app/jobs"
	"app/listeners"
	"app/models"
	"app/resources"
	"app/routes"
	"app/services"
)

// Sin APP_URL definida (Docker sin dominio, acceso por IP o
// localhost en la LAN) no hay host que confiar: TrustHosts se
// abre a cualquier Host y la app funciona en 0.0.0.0 tal cual.
// Con APP_URL definida manda el comportamiento del framework:
// solo ese host y sus subdominios (producción tras proxy con
// dominio). Configure deja cfg.App.URL vacío cuando APP_URL no
// viene en el entorno; el defecto del framework
// (http://localhost) bloquearía la IP de la LAN con 400.
func trustAllHosts(cfg *config.Config) bool {
	return cfg != nil && strings.TrimSpace(cfg.App.URL) == ""
}

func Options() laravel.Options {
	return laravel.Options{
		Routes: laravel.Routes{
			Web:      routes.Web,
			API:      routes.API,
			Channels: routes.Channels,
			Health:   "/up",
		},
		Middleware: func(m *laravel.Middleware, cfg *config.Config) {
			// auth.Session resolves the framework guard; the gollmauth
			// middleware right after it keeps that guard honest against
			// the original sessions table (revocation and expiry are
			// real, and a valid 30-day cookie bridges back in).
			m.Web.Append(auth.Session[models.User]{})
			m.Web.Append(gollmauth.Middleware{})
			// The gollm_session cookie carries the raw original
			// session token (only its SHA-256 is stored), exactly
			// like the original's bearer token; exempt it from the
			// framework's cookie encryption so the value stays the
			// token itself.
			m.Replace(middleware.EncryptCookies{Except: []string{gollmauth.CookieName}})
			if trustAllHosts(cfg) {
				m.Replace(middleware.TrustHosts{Hosts: []string{"*"}})
			}
		},
		Views: resources.Views,

		// Login reads the original users table with scrypt hashes;
		// the framework's bcrypt ModelUsers cannot.
		Users: []laravel.UserProvider{
			laravel.Users[models.User](gollmauth.Provider{}),
		},

		Drivers: []db.Driver{sqlite.Driver},
		// The skeleton's Laravel migrations/seeders/schema are NOT
		// registered: their users/sessions/cache/jobs tables collide
		// with the original's schema in the shared Level B database.
		// Schema comes from internal/freellmdb (the original's 64
		// migrations), applied on boot and by freellm:migrate /
		// gollm:setup. The skeleton files stay on disk unused.

		// Sin Halogen (§43): todas las vistas son páginas propias
		// con el shell único; el binario ya no lo incluye.

		Commands:  commands.All,
		Schedule:  commands.Schedule,
		Listeners: listeners.All,
		Jobs:      jobs.All,

		Services: laravel.BuildServices(services.New),

		Configure: func(cfg *config.Config, env *config.Env) {
			if strings.TrimSpace(env.String("APP_URL", "")) == "" {
				cfg.App.URL = ""
			}
			// Framework tables, if a database driver ever asks for
			// them, live under gollm_* names so they never collide
			// with the original's sessions/cache tables. The default
			// cookie session + memory cache need no tables at all.
			if cfg.Session.Table == "" || cfg.Session.Table == "sessions" {
				cfg.Session.Table = "gollm_sessions"
			}
			if cfg.Cache.Table == "" || cfg.Cache.Table == "cache" {
				cfg.Cache.Table = "gollm_cache"
			}
			if cfg.Cache.LockTable == "" || cfg.Cache.LockTable == "cache_locks" {
				cfg.Cache.LockTable = "gollm_cache_locks"
			}
			// The framework session cookie should live as long as the
			// original 30-day session it bridges, unless configured.
			if env.String("SESSION_LIFETIME", "") == "" {
				cfg.Session.Lifetime = 30 * 24 * time.Hour
			}
		},

		Register: func(app *laravel.Registrar) error {
			// Copy-the-binary-and-it-starts: apply pending Level B
			// migrations on boot, like the original's initDb. Cheap
			// when up to date (one status read). A database that is
			// not Level B (the Phase 0 spike file) only warns, so
			// commands still run and can point elsewhere; serving
			// against it will fail login queries until DATABASE_URL
			// names a Level B file.
			cfg := app.Config()
			path := freellmdb.ResolvePath("", cfg.Database.URL)
			applied, err := commands.ApplyLevelBMigrations(context.Background(), path)
			if err != nil {
				slog.Warn("level B migrations not applied on boot",
					"db", path, "error", err)
				return nil
			}
			if len(applied) > 0 {
				slog.Info("level B migrations applied on boot",
					"db", path, "count", len(applied))
			}
			// TokenHarbor is not in the original's catalog: seed its
			// free models idempotently so a fresh database has them
			// too. Cheap when already seeded.
			if seedDB, err := freellmdb.Open(path); err == nil {
				// Providers del dueño a oficiales (§48): antes de
				// sembrar, para que sus modelos importados ocupen
				// la fila oficial y no nazca un duplicado.
				if moved, merr := llmapi.EnsureOfficialProviders(context.Background(), seedDB); merr != nil {
					slog.Warn("official providers not transitioned", "db", path, "error", merr)
				} else if moved > 0 {
					slog.Info("custom keys transitioned to official providers", "db", path, "count", moved)
				}
				inserted, err := llmapi.EnsureTokenHarborModels(context.Background(), seedDB)
				if err == nil {
					// Google vigente para usuarios nuevos y
					// 2.5 muertos deshabilitados (§42).
					var gInserted int
					gInserted, err = llmapi.EnsureGoogleModels(context.Background(), seedDB)
					inserted += gInserted
				}
				if err == nil {
					// Providers free del original (§43): modelos
					// semilla por plataforma nueva.
					var pInserted int
					pInserted, err = llmapi.EnsureProviderModels(context.Background(), seedDB)
					inserted += pInserted
				}
				if err == nil {
					// Catálogo vigente (§54): muertos/no-chat
					// fuera de auto y Groq vigente sembrado.
					var vInserted int
					vInserted, err = llmapi.EnsureCatalogoVigente(context.Background(), seedDB)
					inserted += vInserted
				}
				if err == nil {
					// Repair profile chains that predate a seeded
					// or synced model (Default follows the whole
					// catalog): without this, auto:Default misses
					// models plain auto can route to.
					var backfilled int
					backfilled, err = llmapi.EnsureAllModelsInProfiles(context.Background(), seedDB)
					if err == nil && backfilled > 0 {
						slog.Info("profile chains backfilled on boot", "db", path, "count", backfilled)
					}
				}
				seedDB.Close()
				if err != nil {
					slog.Warn("tokenharbor models not seeded", "db", path, "error", err)
				} else if inserted > 0 {
					slog.Info("tokenharbor models seeded", "db", path, "count", inserted)
				}
			}
			// Provider keys encrypt/decrypt with the original's
			// key (ENCRYPTION_KEY or .encryption-key beside the
			// DB); load it once so the panel and /v1 can use it.
			if err := freellmdb.LoadEncryptionKey(path); err != nil {
				slog.Warn("encryption key not loaded", "db", path, "error", err)
			}
			// Serve-only background work: declarative config from
			// env (FREEAPI_CONFIG_JSON/PATH, like the original's
			// boot apply — admin first-run, oidc, license) and the
			// in-process backup scheduler. CLI commands must not
			// fire either. A declarative error warns and serving
			// continues (the original stops boot; a typo must not
			// brick a VPS — PROYECTO.md §27).
			serving := false
			for _, arg := range os.Args[1:] {
				if arg == "serve" {
					serving = true
				}
			}
			if serving {
				if declDB, err := freellmdb.Open(path); err == nil {
					result, applied, err := portability.ApplyDeclarativeConfigFromEnv(context.Background(), declDB)
					declDB.Close()
					switch {
					case err != nil:
						slog.Warn("declarative config from env not applied", "error", err)
					case applied:
						slog.Info("declarative config applied from env",
							"admin", result.Admin, "oidc", result.OIDC, "license", result.License,
							"keys", result.Keys, "customModels", result.CustomModels,
							"models", result.Models, "fallback", result.Fallback,
							"routing", result.Routing, "warnings", len(result.Warnings))
						for _, warning := range result.Warnings {
							slog.Warn("declarative config", "warning", warning)
						}
					}
				}
				portability.StartBackupScheduler(path, freellmdb.Open)
				llmapi.StartHealthScheduler(path, freellmdb.Open)
				llmapi.StartCooldownProbeScheduler(path, freellmdb.Open)
				llmapi.StartDiscoveryScheduler(path, freellmdb.Open)
			}
			return nil
		},
	}
}
