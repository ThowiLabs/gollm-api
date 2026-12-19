package admin

import (
	"context"
	"fmt"
	"strings"

	"go.laravel.com/db"
	"go.laravel.com/model"

	"halogenhq.dev/halogen/action"
	"halogenhq.dev/halogen/form"
	"halogenhq.dev/halogen/schema"
	"halogenhq.dev/halogen/table"

	"app/internal/llmapi"
	"app/internal/platformicons"
	"app/models"
)

// SearchEngines is the Búsqueda panel (ronda C): the
// media_models modality='search' rows POST /v1/search routes
// over, mirroring the original's Models → Search page. Catalog
// rows arrive via catalog sync (Datos); here the owner toggles
// enabled, reorders (settings.search_engine_priority, the
// original's local order), tests one engine with a real search,
// and registers engines by hand — including custom relays
// (platform custom + the API Keys row id of that endpoint, which
// must speak Tavily's shape at POST {base_url}/search). Provider
// engines need a key of that platform in API Keys (Parallel and
// Keenable accept the keyless 'no-key' sentinel); without one
// /v1/search answers a clear 503 no_search_keys.
func SearchEngines() *Resource[models.MediaModel] {
	platformOptions := searchPlatformOptions()
	return panels.NewResource[models.MediaModel]().
		Slug("search-engines").
		NavigationLabel("Búsqueda").
		ModelLabel("motor de búsqueda").PluralModelLabel("motores de búsqueda").
		NavigationIcon(schema.IconSearch).
		NavigationSort(8).
		// Fuera del sidebar (foco LLM de texto); recurso y
		// endpoints siguen registrados.
		WithoutNavigation().
		QueryFunc(func(_ context.Context, query *model.Builder[models.MediaModel], _ *models.User) *model.Builder[models.MediaModel] {
			return query.WhereEq("modality", "search")
		}).
		Policy(Policy[models.MediaModel]{
			Owner:   "SearchEnginePolicy",
			ViewAny: allowAny,
			Create:  allowAny,
			Update:  allowRecord[models.MediaModel],
			Delete:  allowRecord[models.MediaModel],
		}).
		Form(func(m *models.MediaModel) *form.Form {
			return form.New(
				form.NewSelect(&m.Platform).Label("Plataforma").Required().
					Options(platformOptions...).Searchable().
					HelperText("custom = tu propio relay de búsqueda con la forma de Tavily (pon el ID de su key abajo). El resto usa las keys de esa plataforma en API Keys; Parallel y Keenable funcionan sin key (guarda «no-key» como key)."),
				form.NewTextInput(&m.ModelID).Label("ID del motor").Required().
					HelperText("El id que los clientes fijan con «engine» en POST /v1/search, p. ej. tavily-search."),
				form.NewTextInput(&m.DisplayName).Label("Nombre"),
				form.NewTextInput(&m.Priority).Label("Prioridad").Integer().MinValue(0).
					HelperText("Orden de failover: menor primero. El orden con ↑/↓ en la tabla gana sobre esta prioridad y sobrevive al sync de catálogo."),
				form.NewTextInput(&m.KeyID).Label("ID de clave custom (opcional)").Integer().MinValue(1).
					HelperText("Solo para plataforma custom: el ID de la fila en API Keys cuyo base_url sirve este motor."),
				form.NewTextInput(&m.QuotaLabel).Label("Nota / cuota"),
				form.NewToggle(&m.Enabled).Label("Habilitado").Default(true),
			)
		}).
		CreateRecordFunc(func(ctx context.Context, record *models.MediaModel) (*models.MediaModel, error) {
			if err := validateSearchEngine(ctx, record); err != nil {
				return nil, err
			}
			res, err := db.From(ctx).ExecContext(ctx, `
				INSERT INTO media_models
					(platform, model_id, display_name, modality, priority, enabled,
					 quota_label, key_id, endpoint_scope, source)
				VALUES (?, ?, ?, 'search', ?, ?, ?, ?, ?, 'user')`,
				record.Platform, record.ModelID, record.DisplayName,
				record.Priority, boolToInt(record.Enabled), record.QuotaLabel,
				record.KeyID, record.EndpointScope)
			if err != nil {
				return nil, err
			}
			record.ID, _ = res.LastInsertId()
			record.Modality = "search"
			record.Source = "user"
			return record, nil
		}).
		SaveRecordFunc(func(ctx context.Context, record *models.MediaModel, values db.Values) error {
			applyMediaValues(record, values)
			if err := validateSearchEngine(ctx, record); err != nil {
				return err
			}
			_, err := db.From(ctx).ExecContext(ctx, `
				UPDATE media_models
				SET platform = ?, model_id = ?, display_name = ?, modality = 'search',
				    priority = ?, enabled = ?, quota_label = ?, key_id = ?,
				    endpoint_scope = ?
				WHERE id = ?`,
				record.Platform, record.ModelID, record.DisplayName,
				record.Priority, boolToInt(record.Enabled), record.QuotaLabel,
				record.KeyID, record.EndpointScope, record.ID)
			return err
		}).
		Table(func(m *models.MediaModel) *table.Table {
			return table.New(
				table.NewTextColumn(&m.DisplayName).Label("Motor").Sortable().
					SearchableBy(&m.DisplayName, &m.Platform, &m.ModelID),
				table.NewTextColumn(&m.ModelID).Label("ID del motor").Searchable(),
				table.NewComputedTextColumn("platform_icon", func(_ context.Context, record *models.MediaModel) string {
					return platformicons.CellHTML(record.Platform, record.Platform)
				}).Label("Plataforma").HTML().SortableBy(&m.Platform),
				table.NewComputedTextColumn("search_keys", func(ctx context.Context, record *models.MediaModel) string {
					return searchKeySummary(ctx, record)
				}).Label("Claves"),
				table.NewComputedTextColumn("search_month", func(ctx context.Context, record *models.MediaModel) string {
					var n int64
					_ = db.From(ctx).QueryRowContext(ctx, `
						SELECT COUNT(*) FROM search_requests
						WHERE status = 'ok' AND platform = ? AND engine_id = ?
						  AND created_at >= datetime('now', 'start of month')`,
						record.Platform, record.ModelID).Scan(&n)
					return fmt.Sprint(n)
				}).Label("Búsquedas mes"),
				table.NewTextColumn(&m.Priority).Label("Prioridad").Sortable(),
				table.NewTextColumn(&m.QuotaLabel).Label("Nota / cuota"),
				table.NewTextColumn(&m.Source).Label("Origen"),
				table.NewToggleColumn(&m.Enabled).Label("Habilitado"),
			).DefaultSortBy(
				table.NewSort(&m.Priority, table.SortDirectionAsc),
				table.NewSort(&m.ID, table.SortDirectionAsc),
			).
				Description("Motores de POST /v1/search: auto prueba primero los relays custom y luego estos motores por orden (↑/↓), con failover entre keys. Las filas del catálogo llegan con la sincronización de Datos. Sin key utilizable, /v1/search responde 503 claro.").
				Filters(
					table.NewSelectFilter(&m.Platform).Label("Plataforma").Options(platformOptions...),
					table.NewTernaryFilter(&m.Enabled).Label("Habilitado"),
				).
				SimplePaginate().ExtremePaginationLinks()
		}).
		RecordActions(
			action.NewRecordAction[models.MediaModel, models.User, struct{}](TestSearchEngine{}),
			action.NewRecordAction[models.MediaModel, models.User, struct{}](MoveSearchEngineUp{}),
			action.NewRecordAction[models.MediaModel, models.User, struct{}](MoveSearchEngineDown{}),
			action.NewEditAction(),
			action.NewDeleteAction(),
		)
}

func searchPlatformOptions() []form.SelectOption {
	options := make([]form.SelectOption, 0, len(llmapi.SearchPlatforms)+1)
	for _, p := range llmapi.SearchPlatforms {
		label := p.Name + " (" + p.Platform + ")"
		if p.Keyless {
			label += " · sin key"
		}
		options = append(options, form.Option(p.Platform, label))
	}
	options = append(options, form.Option("custom", "Custom relay (custom)"))
	return options
}

// searchKeySummary: "2 keys · 1 sana" / "sin key" for the table.
func searchKeySummary(ctx context.Context, record *models.MediaModel) string {
	var total, healthy int64
	if record.Platform == "custom" {
		if record.KeyID == nil {
			return "sin key vinculada"
		}
		_ = db.From(ctx).QueryRowContext(ctx, `
			SELECT COUNT(*), COALESCE(SUM(CASE WHEN enabled = 1 AND status IN ('healthy','unknown') THEN 1 ELSE 0 END), 0)
			FROM api_keys WHERE id = ?`, *record.KeyID).Scan(&total, &healthy)
	} else {
		_ = db.From(ctx).QueryRowContext(ctx, `
			SELECT COUNT(*), COALESCE(SUM(CASE WHEN enabled = 1 AND status IN ('healthy','unknown') THEN 1 ELSE 0 END), 0)
			FROM api_keys WHERE platform = ?`, record.Platform).Scan(&total, &healthy)
	}
	if total == 0 {
		return "sin key"
	}
	return fmt.Sprintf("%d keys · %d sanas", total, healthy)
}

func validateSearchEngine(ctx context.Context, record *models.MediaModel) error {
	record.Platform = strings.TrimSpace(record.Platform)
	record.ModelID = strings.TrimSpace(record.ModelID)
	record.DisplayName = strings.TrimSpace(record.DisplayName)
	if record.DisplayName == "" {
		record.DisplayName = record.ModelID
	}
	record.Modality = "search"
	if record.ModelID == "" {
		return fmt.Errorf("el Engine ID es obligatorio")
	}
	if record.Platform == "custom" {
		if record.KeyID == nil {
			return fmt.Errorf("un relay custom necesita el ID de su key en API Keys (su base_url es el upstream)")
		}
		var baseURL *string
		err := db.From(ctx).QueryRowContext(ctx,
			`SELECT base_url FROM api_keys WHERE id = ? AND platform = 'custom'`, *record.KeyID).Scan(&baseURL)
		if err != nil {
			return fmt.Errorf("no existe una key custom con ID %d en API Keys", *record.KeyID)
		}
		if baseURL == nil || strings.TrimSpace(*baseURL) == "" {
			return fmt.Errorf("la key custom %d no tiene base_url", *record.KeyID)
		}
		record.EndpointScope = strings.TrimSuffix(strings.TrimSpace(*baseURL), "/")
		return nil
	}
	record.EndpointScope = ""
	if !llmapi.IsSearchPlatform(record.Platform) {
		return fmt.Errorf("la plataforma %s no es un motor de búsqueda en GoLLM-API; usa custom con tu relay", record.Platform)
	}
	return nil
}

// TestSearchEngine runs one real search pinned to this engine
// (max 1 result, client_agent=dashboard), like the original's
// POST /api/search/engines/:id/test. It spends one provider query.
type TestSearchEngine struct{}

func (TestSearchEngine) Definition(d *action.Definition[models.MediaModel, struct{}]) *action.Definition[models.MediaModel, struct{}] {
	return d.Label("Probar (1 búsqueda)")
}
func (TestSearchEngine) Authorize(_ context.Context, user *models.User, _ *models.MediaModel) error {
	return authorizeSignedIn(user)
}
func (TestSearchEngine) Handle(ctx context.Context, record *models.MediaModel, _ *models.User, _ struct{}) (*action.Result, error) {
	result := llmapi.DBService().RunSearch(ctx, "GoLLM-API", llmapi.SearchOptions{
		EngineRowID: record.ID, MaxResults: 1, ClientAgent: "dashboard",
	})
	if result.Status == 200 {
		return action.Success("Motor OK: " + record.DisplayName + " respondió con resultados"), nil
	}
	return action.Danger(fmt.Sprintf("Motor %s falló (HTTP %d): %s",
		record.DisplayName, result.Status, truncateForPanel(string(result.Body), 220))), nil
}

func truncateForPanel(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

// MoveSearchEngineUp / Down reorder via the original's settings
// override (llmapi.MoveSearchEngine).
type MoveSearchEngineUp struct{}
type MoveSearchEngineDown struct{}

func (MoveSearchEngineUp) Definition(d *action.Definition[models.MediaModel, struct{}]) *action.Definition[models.MediaModel, struct{}] {
	return d.Label("↑ Subir")
}
func (MoveSearchEngineDown) Definition(d *action.Definition[models.MediaModel, struct{}]) *action.Definition[models.MediaModel, struct{}] {
	return d.Label("↓ Bajar")
}
func (MoveSearchEngineUp) Authorize(_ context.Context, user *models.User, _ *models.MediaModel) error {
	return authorizeSignedIn(user)
}
func (MoveSearchEngineDown) Authorize(_ context.Context, user *models.User, _ *models.MediaModel) error {
	return authorizeSignedIn(user)
}
func (MoveSearchEngineUp) Handle(ctx context.Context, record *models.MediaModel, _ *models.User, _ struct{}) (*action.Result, error) {
	return moveSearchEngine(ctx, record, -1)
}
func (MoveSearchEngineDown) Handle(ctx context.Context, record *models.MediaModel, _ *models.User, _ struct{}) (*action.Result, error) {
	return moveSearchEngine(ctx, record, 1)
}
func moveSearchEngine(ctx context.Context, record *models.MediaModel, dir int) (*action.Result, error) {
	moved, err := llmapi.MoveSearchEngine(ctx, record.ID, dir)
	if err != nil {
		return nil, err
	}
	if !moved {
		return action.Success("Ya está en el extremo de la cadena de búsqueda"), nil
	}
	return action.Success("Orden de búsqueda actualizado: se aplica al instante"), nil
}
