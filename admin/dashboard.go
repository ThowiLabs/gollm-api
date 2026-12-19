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
			Icon(schema.IconBot).Color(schema.ColorPrimary).
			Description(fmt.Sprintf("de %d en el catálogo", modelsTotal)).
			URL("/admin/models"),
		widgets.NewStat("Claves API", keysEnabled).
			Icon(schema.IconKeyRound).
			Description(fmt.Sprintf("habilitadas de %d guardadas", keysTotal)).
			URL("/admin/api-keys"),
		widgets.NewStat("Peticiones hoy", requestsToday).
			Icon(schema.IconActivity).
			Description("vía /v1, registradas en requests").
			URL("/uso"),
		widgets.NewStat("Tokens hoy", tokensToday).
			Icon(schema.IconCoins).
			Description("entrada + salida").
			URL("/uso"),
		// La card de la clave queda limpia: enmascarada y nada
		// más. Los endpoints viven en su propio bloque de código
		// con copiar (widget Endpoints), y revelar/regenerar son
		// las acciones de cabecera.
		widgets.NewStat("Clave unificada", freellmdb.MaskKey(unified)).
			Icon(schema.IconKey).Color(schema.ColorPrimary).
			Description("la que usan tus clientes"),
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
				Icon(schema.IconTrophy).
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
			Icon(schema.IconTrophy).Color(schema.ColorWarning).
			Description(fmt.Sprintf("%s · %d pet. 7d · %.0f ms",
				b.Platform, b.Rating.Requests, b.Rating.AvgLatencyMs)).
			URL("/admin/models"))
	}
	return widgets.NewStatsOverview(stats...), nil
}

// tokenHarborCard es una card del elemento gollm-tokenharbor
// (admin/elements): etiqueta, valor corto, % para la barra real
// (nil cuando no hay cupo que dibujar), nivel de uso y
// el detalle en texto limpio.
type tokenHarborCard struct {
	Label  string `json:"label"`
	Value  string `json:"value"`
	Pct    *int   `json:"pct"`
	Level  string `json:"level"`
	Detail string `json:"detail"`
}

// tokenHarborCards es el data del widget TokenHarbor; su contrato
// es elements/dist/tokenharbor-cards.schema.json.
type tokenHarborCards struct {
	Cards []tokenHarborCard `json:"cards"`
	// Empty es el texto sin cards; vacío = no pintar nada
	// (Google sin key). TokenHarbor lo deja vacío y el elemento
	// usa su texto por defecto.
	Empty *string `json:"empty,omitempty"`
}

func (tokenHarborCards) Component() string { return "TokenHarborCards" }

// Niveles de uso; el color de cada uno vive en la hoja del
// tema (clases g-th-value-*/g-th-fill-*), no viaja como hex
// porque la CSP del panel bloquea estilos inline (§38).
const (
	usageOK     = "ok"
	usageWarn   = "warn"
	usageDanger = "danger"
	usageGray   = "gray"
)

// TokenHarborAllowance is the "TokenHarbor" widget: per enabled
// tokenharbor key, the free allowance used in the current rolling
// 7-day window (real progress bar + %), whether it is exhausted,
// when it resets (countdown), the :free models currently live,
// and the Pass when the account holds one. Figures come from
// TokenHarbor's read-only free-tier endpoint with the stored key
// (cached 60s in llmapi); the clear key never reaches the
// browser, only its mask. Reading it also syncs the live lineup
// into the catalog (new :free models seeded, retired ones
// flagged "no vigente" in Modelos).
//
// Es un widget Custom (elemento gollm-tokenharbor) porque el Stat
// de Halogen no tiene barra de progreso: la anterior era texto
// con caracteres de bloque y se veía mal.
type TokenHarborAllowance struct{}

func (TokenHarborAllowance) Heading(_ context.Context, _ *widgets.Context[models.User, struct{}]) string {
	return "TokenHarbor"
}

func (TokenHarborAllowance) Content(ctx context.Context, _ *widgets.Context[models.User, struct{}]) (*widgets.Custom[tokenHarborCards], error) {
	keys, err := llmapi.DBStore{}.TokenHarborKeys(ctx)
	if err != nil {
		return nil, err
	}
	cards := make([]tokenHarborCard, 0, len(keys))
	svc := llmapi.DBService()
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
			cards = append(cards, tokenHarborCard{
				Label:  label,
				Value:  "sin datos",
				Level:  usageDanger,
				Detail: "no se pudo leer la allowance: " + status.Err,
			})
			continue
		}
		a := status.Allowance
		llmapi.DBStore{}.SyncTokenHarbor(ctx, a.Models)

		// Valor corto, barra y color por nivel de uso; el detalle
		// lleva reinicio y conteos (la lista completa de modelos
		// vigentes vive en Modelos, no en la card).
		blocked, why := a.FreeBlocked()
		value := fmt.Sprintf("%d%%", a.UsedPct)
		color := usageOK
		switch {
		case blocked || a.UsedPct >= 90:
			color = usageDanger
		case a.UsedPct >= 70:
			color = usageWarn
		}
		pct := a.UsedPct
		if !a.Activated && !blocked {
			value = "sin activar"
			color = usageGray
		}
		parts := []string{"cupo free 7 días"}
		if reset, ok := a.ResetTime(); ok {
			parts = append(parts, "se reinicia "+llmapi.FormatCountdown(time.Now(), reset))
		} else if !a.Activated {
			parts = append(parts, "la ventana empieza con tu primera petición free")
		}
		if len(a.Models) > 0 {
			parts = append(parts, fmt.Sprintf("%d modelos :free vigentes", len(a.Models)))
		}
		if a.OnPlan && a.PlanName != nil {
			pass := fmt.Sprintf("%s: %d%% usado", *a.PlanName, a.PlanUsedPct)
			if a.PlanExhausted {
				pass += " (agotado)"
			}
			parts = append(parts, pass)
		}
		if blocked {
			parts = append(parts, why)
		}
		cards = append(cards, tokenHarborCard{
			Label:  label,
			Value:  value,
			Pct:    &pct,
			Level:  color,
			Detail: strings.Join(parts, " · "),
		})
	}
	return widgets.NewCustom(tokenHarborCards{Cards: cards}), nil
}

// GoogleAllowance es la card de Google AI Studio: Google no
// expone endpoint de cuota/uso con API key (§42), así que es
// estimación local (límites free del catálogo menos uso vía
// GoLLM-API hoy, reinicio a medianoche del Pacífico), con la
// misma barra real que TokenHarbor. Sin key google, sin card:
// se devuelve una card vacía que el elemento no pinta.
type GoogleAllowance struct{}

func (GoogleAllowance) Heading(ctx context.Context, _ *widgets.Context[models.User, struct{}]) string {
	est, err := llmapi.GoogleUsage(ctx, db.From(ctx), time.Now())
	if err != nil || est.Keys == 0 {
		return ""
	}
	return "Google AI Studio"
}

func (GoogleAllowance) Content(ctx context.Context, _ *widgets.Context[models.User, struct{}]) (*widgets.Custom[tokenHarborCards], error) {
	est, err := llmapi.GoogleUsage(ctx, db.From(ctx), time.Now())
	if err != nil {
		return nil, err
	}
	if est.Keys == 0 || len(est.Models) == 0 {
		empty := ""
		return widgets.NewCustom(tokenHarborCards{Empty: &empty}), nil
	}
	pct := 0
	if est.LimitRequests > 0 {
		pct = int(est.UsedRequests * 100 / est.LimitRequests)
		if pct > 100 {
			pct = 100
		}
	}
	color := usageOK
	switch {
	case pct >= 90:
		color = usageDanger
	case pct >= 70:
		color = usageWarn
	}
	// Detalle por modelo con rpd conocido, mejor primero: lo que
	// queda hoy de cada uno. La estimación es solo de lo que
	// pasó por GoLLM-API; Google no da el dato por API.
	var parts []string
	for _, m := range est.Models {
		if left := m.RemainingRequests(); left != nil {
			parts = append(parts, fmt.Sprintf("%s %d/%d", m.DisplayName, *left, *m.RPDLimit))
		}
		if len(parts) == 4 {
			break
		}
	}
	detail := "estimación local vía GoLLM-API (Google no expone cuota por API) · quedan hoy: " +
		strings.Join(parts, " · ") +
		" · se reinicia " + llmapi.FormatCountdown(time.Now(), est.ResetAt) + " (medianoche Pacífico)"
	return widgets.NewCustom(tokenHarborCards{Cards: []tokenHarborCard{{
		Label:  fmt.Sprintf("Google AI Studio · %d key(s)", est.Keys),
		Value:  fmt.Sprintf("%d%%", pct),
		Pct:    &pct,
		Level:  color,
		Detail: detail,
	}}}), nil
}

// endpointsData es el data del widget Endpoints: vacío a
// propósito, porque las base URL se construyen en el navegador
// desde location.origin (el host real, nunca hardcodeado), igual
// que en Cuenta. Contrato: elements/dist/endpoints-block.schema.json.
type endpointsData struct{}

func (endpointsData) Component() string { return "EndpointsBlock" }

// Endpoints es el bloque de código con las base URL para conectar
// clientes (OpenAI-compatible con /v1, Anthropic sin /v1), cada
// una con su botón copiar, dibujado por el elemento
// gollm-endpoints. Antes los endpoints ensuciaban la descripción
// de la card de la clave unificada.
type Endpoints struct{}

func (Endpoints) Heading(_ context.Context, _ *widgets.Context[models.User, struct{}]) string {
	return "Endpoints para conectarte"
}

func (Endpoints) Content(_ context.Context, _ *widgets.Context[models.User, struct{}]) (*widgets.Custom[endpointsData], error) {
	return widgets.NewCustom(endpointsData{}), nil
}

// HomeDashboard is the panel home: stats plus the unified-key
// actions in the header.
func HomeDashboard() *halogen.Dashboard[models.User, struct{}] {
	return panels.NewDashboard[struct{}]("").
		Title("GoLLM-API").
		NavigationLabel("Panel").
		NavigationIcon(schema.IconLayoutDashboard).
		NavigationSort(0).
		ResponsiveColumns(schema.NewResponsive(1).From(schema.ContainerSizeLG, 2)).
		Widgets(
			widgets.New[models.User, struct{}, *widgets.StatsOverview](Overview{}).ColumnSpanFull(),
			widgets.New[models.User, struct{}, *widgets.StatsOverview](BestModels{}),
			widgets.New[models.User, struct{}, *widgets.Custom[tokenHarborCards]](TokenHarborAllowance{}).
				Poll(time.Minute),
			widgets.New[models.User, struct{}, *widgets.Custom[tokenHarborCards]](GoogleAllowance{}).
				Poll(time.Minute),
			widgets.New[models.User, struct{}, *widgets.Custom[endpointsData]](Endpoints{}).ColumnSpanFull(),
		).
		HeaderActions(
			action.NewPageAction[models.User, struct{}](RevealUnifiedKey{}),
			action.NewPageAction[models.User, struct{}](RegenerateUnifiedKey{}),
		)
}
