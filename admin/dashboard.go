package admin

import (
	"context"
	"fmt"
	"strings"
	"time"

	"go.laravel.com/db"

	"halogenhq.dev/halogen"
	"halogenhq.dev/halogen/action"
	"halogenhq.dev/halogen/schema"
	"halogenhq.dev/halogen/widgets"

	"app/internal/freellmdb"
	"app/internal/llmapi"
	"app/models"
)

// Overview is the home dashboard's stats widget: real counts from
// the original tables, plus the unified key masked.
type Overview struct{}

func (Overview) Content(ctx context.Context, _ *widgets.Context[models.User, struct{}]) (*widgets.StatsOverview, error) {
	conn := db.From(ctx)
	count := func(query string, args ...any) int64 {
		var n int64
		_ = conn.QueryRowContext(ctx, query, args...).Scan(&n)
		return n
	}
	modelsEnabled := count("SELECT COUNT(*) FROM models WHERE enabled = 1")
	modelsTotal := count("SELECT COUNT(*) FROM models")
	keysEnabled := count("SELECT COUNT(*) FROM api_keys WHERE enabled = 1")
	keysTotal := count("SELECT COUNT(*) FROM api_keys")
	requestsToday := count("SELECT COUNT(*) FROM requests WHERE date(created_at) = date('now')")
	tokensToday := count("SELECT COALESCE(SUM(input_tokens + output_tokens), 0) FROM requests WHERE date(created_at) = date('now')")
	var unified string
	_ = conn.QueryRowContext(ctx,
		"SELECT value FROM settings WHERE key = 'unified_api_key'").Scan(&unified)

	return widgets.NewStatsOverview(
		widgets.NewStat("Modelos habilitados", modelsEnabled).
			Description(fmt.Sprintf("de %d en el catálogo", modelsTotal)).
			URL("/admin/models"),
		widgets.NewStat("Claves API", keysEnabled).
			Description(fmt.Sprintf("habilitadas de %d guardadas", keysTotal)).
			URL("/admin/api-keys"),
		widgets.NewStat("Peticiones hoy", requestsToday).
			Description("vía /v1, registradas en requests"),
		widgets.NewStat("Tokens hoy", tokensToday).
			Description("entrada + salida"),
		widgets.NewStat("Clave unificada", freellmdb.MaskKey(unified)).
			Description("Bearer para /v1 · revelar o regenerar con tu contraseña"),
	), nil
}

// Reveal/Regenerate unified key: header actions that jump to the
// Cuenta modal (read-only field + Copiar + endpoints). Halogen's
// own action modal can collect the password but its result is a
// notification with no copy button, and pre-filling a copyable
// field would expose the clear key in props before reauth, so the
// modal is our own HTML in handlers/cuenta.
type RevealUnifiedKey struct{}

func (RevealUnifiedKey) Definition(d *action.Definition[struct{}, struct{}]) *action.Definition[struct{}, struct{}] {
	return d.Label("Revelar clave unificada").Icon(schema.IconEye)
}

func (RevealUnifiedKey) Authorize(_ context.Context, user *models.User) error {
	if user == nil {
		return action.Fail("Sesión no válida.")
	}
	return nil
}

func (RevealUnifiedKey) Handle(_ context.Context, _ *models.User, _ struct{}) (*action.Result, error) {
	return action.None().RedirectExternal("/cuenta#clave-revelar"), nil
}

type RegenerateUnifiedKey struct{}

func (RegenerateUnifiedKey) Definition(d *action.Definition[struct{}, struct{}]) *action.Definition[struct{}, struct{}] {
	return d.Label("Regenerar clave unificada").Icon(schema.IconRefreshCcw)
}

func (RegenerateUnifiedKey) Authorize(_ context.Context, user *models.User) error {
	if user == nil {
		return action.Fail("Sesión no válida.")
	}
	return nil
}

func (RegenerateUnifiedKey) Handle(_ context.Context, _ *models.User, _ struct{}) (*action.Result, error) {
	return action.None().RedirectExternal("/cuenta#clave-regenerar"), nil
}

// BestModels is the "Mejores modelos" widget: the top 5 by measured
// stars over the last 7 days (llmapi.RatingScore: 70% success,
// 30% speed), with the owner's ★ favorites marked. Until /v1 sees
// traffic it says so instead of inventing a ranking.
type BestModels struct{}

func (BestModels) Content(ctx context.Context, _ *widgets.Context[models.User, struct{}]) (*widgets.StatsOverview, error) {
	best, err := llmapi.BestModels(ctx, db.From(ctx), 5)
	if err != nil {
		return nil, err
	}
	favorites, _ := cachedStars(ctx)
	if len(best) == 0 {
		return widgets.NewStatsOverview(
			widgets.NewStat("Mejores modelos", "—").
				Description("sin peticiones en 7 días: usa /v1 y aquí saldrán las estrellas"),
		), nil
	}
	stats := make([]*widgets.Stat, 0, len(best))
	for _, b := range best {
		name := b.DisplayName
		if favorites[b.DBID] {
			name = "★ " + name
		}
		stats = append(stats, widgets.NewStat(name,
			fmt.Sprintf("%s %.1f", llmapi.Stars(b.Rating), b.Rating.Score)).
			Description(fmt.Sprintf("%s · %d peticiones 7d · %.0f ms media",
				b.Platform, b.Rating.Requests, b.Rating.AvgLatencyMs)).
			URL("/admin/models"))
	}
	return widgets.NewStatsOverview(stats...), nil
}

// TokenHarborAllowance is the "TokenHarbor" widget: per enabled
// tokenharbor key, the free allowance used in the current rolling
// 7-day window (bar + %), whether it is exhausted, when it resets
// (countdown), the :free models currently live, and the Pass when
// the account holds one. Figures come from TokenHarbor's read-only
// free-tier endpoint with the stored key (cached 60s in llmapi);
// the clear key never reaches the browser, only its mask. Reading
// it also syncs the live lineup into the catalog (new :free models
// seeded, retired ones flagged "no vigente" in Modelos).
type TokenHarborAllowance struct{}

func (TokenHarborAllowance) Content(ctx context.Context, _ *widgets.Context[models.User, struct{}]) (*widgets.StatsOverview, error) {
	keys, err := llmapi.DBStore{}.TokenHarborKeys(ctx)
	if err != nil {
		return nil, err
	}
	if len(keys) == 0 {
		return widgets.NewStatsOverview(
			widgets.NewStat("TokenHarbor", "—").
				Description("sin claves de TokenHarbor: añade una en Claves API y aquí verás tu cupo gratuito de 7 días").
				URL("/admin/api-keys"),
		), nil
	}
	svc := llmapi.DBService()
	stats := make([]*widgets.Stat, 0, len(keys))
	for _, key := range keys {
		label := key.Label
		if label == "" {
			label = fmt.Sprintf("key #%d", key.ID)
		}
		if plain, err := freellmdb.DecryptSecret(key.EncryptedKey, key.IV, key.AuthTag); err == nil {
			label += " (" + freellmdb.MaskKey(plain) + ")"
		}
		status := svc.TokenHarborAllowanceFor(ctx, key)
		if status.Allowance == nil {
			stats = append(stats, widgets.NewStat("TokenHarbor · "+label, "sin datos").
				Description("no se pudo leer la allowance: "+status.Err).
				URL("/admin/api-keys"))
			continue
		}
		a := status.Allowance
		llmapi.DBStore{}.SyncTokenHarbor(ctx, a.Models)

		value := fmt.Sprintf("%d%% free usado", a.UsedPct)
		if blocked, _ := a.FreeBlocked(); blocked {
			value = fmt.Sprintf("%d%% free · agotada", a.UsedPct)
		} else if !a.Activated {
			value = "ventana sin activar"
		}
		parts := []string{llmapi.AllowanceBar(a.UsedPct)}
		if reset, ok := a.ResetTime(); ok {
			parts = append(parts, "se reinicia "+llmapi.FormatCountdown(time.Now(), reset))
		} else if !a.Activated {
			parts = append(parts, "la ventana de 7 días empieza con tu primera petición free")
		}
		if len(a.Models) > 0 {
			parts = append(parts, "vigentes: "+strings.Join(a.Models, ", "))
		}
		if a.OnPlan && a.PlanName != nil {
			pass := fmt.Sprintf("%s %d%% usado", *a.PlanName, a.PlanUsedPct)
			if a.PlanExhausted {
				pass += " · agotado"
			}
			parts = append(parts, pass)
		}
		if blocked, why := a.FreeBlocked(); blocked {
			parts = append(parts, why)
		}
		stats = append(stats, widgets.NewStat("TokenHarbor · "+label, value).
			Description(strings.Join(parts, " · ")).
			URL("/admin/models"))
	}
	return widgets.NewStatsOverview(stats...), nil
}

// HomeDashboard is the panel home: stats plus the unified-key
// actions in the header.
func HomeDashboard() *halogen.Dashboard[models.User, struct{}] {
	return panels.NewDashboard[struct{}]("").
		Title("GoLLM-API").
		NavigationLabel("Panel").
		NavigationIcon(schema.IconLayoutDashboard).
		NavigationSort(0).
		Widgets(
			widgets.New[models.User, struct{}, *widgets.StatsOverview](Overview{}),
			widgets.New[models.User, struct{}, *widgets.StatsOverview](BestModels{}),
			widgets.New[models.User, struct{}, *widgets.StatsOverview](TokenHarborAllowance{}),
		).
		HeaderActions(
			action.NewPageAction[models.User, struct{}](RevealUnifiedKey{}),
			action.NewPageAction[models.User, struct{}](RegenerateUnifiedKey{}),
		)
}
