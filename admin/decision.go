package admin

import (
	"context"
	"encoding/json"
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

// DecisionModels is the Decisiones panel (ronda D1): the
// media_models modality='decision' rows POST /v1/decisions
// routes over, mirroring the original's Models → Decision page
// (toggle, per-row test, decisions this month). Catalog rows
// arrive via catalog sync (Datos); here the owner also registers
// models by hand — including custom endpoints (platform custom +
// the API Keys row id, wire format decide/systemone). Provider
// models need a key of that platform in API Keys (halx, aisense,
// classifierdev and tanod accept the keyless 'no-key' sentinel);
// without one /v1/decisions answers a clear 503.
func DecisionModels() *Resource[models.MediaModel] {
	platformOptions := decisionPlatformOptions()
	return panels.NewResource[models.MediaModel]().
		Slug("decision-models").
		NavigationLabel("Decisiones").
		ModelLabel("modelo de decisión").PluralModelLabel("modelos de decisión").
		NavigationIcon(schema.IconScale).
		NavigationSort(8).
		// Fuera del sidebar (foco LLM de texto); recurso y
		// endpoints siguen registrados.
		WithoutNavigation().
		QueryFunc(func(_ context.Context, query *model.Builder[models.MediaModel], _ *models.User) *model.Builder[models.MediaModel] {
			return query.WhereEq("modality", "decision")
		}).
		Policy(Policy[models.MediaModel]{
			Owner:   "DecisionModelPolicy",
			ViewAny: allowAny,
			Create:  allowAny,
			Update:  allowRecord[models.MediaModel],
			Delete:  allowRecord[models.MediaModel],
		}).
		Form(func(m *models.MediaModel) *form.Form {
			return form.New(
				form.NewSelect(&m.Platform).Label("Plataforma").Required().
					Options(platformOptions...).Searchable().
					HelperText("custom = tu propio endpoint de decisión (pon el ID de su key y el formato abajo). El resto usa las keys de esa plataforma en API Keys; HAL-X, AI SENSE, classifier.dev y Tanod funcionan sin key (guarda «no-key» como key)."),
				form.NewTextInput(&m.ModelID).Label("ID del modelo").Required().
					HelperText("El id que los clientes fijan con «model» en POST /v1/decisions, p. ej. @cf/cloudflare/clef-flash."),
				form.NewTextInput(&m.DisplayName).Label("Nombre"),
				form.NewTextInput(&m.Priority).Label("Prioridad").Integer().MinValue(0).
					HelperText("Orden de failover en auto: menor primero. Nyckel y MegaNova solo responden si se fijan por model."),
				form.NewTextInput(&m.KeyID).Label("ID de clave custom (opcional)").Integer().MinValue(1).
					HelperText("Solo para plataforma custom: el ID de la fila en API Keys cuyo base_url sirve este modelo."),
				form.NewSelect(&m.DecisionFormat).Label("Formato custom").Options(
					form.Option("decide", "/decide (una llamada por pregunta)"),
					form.Option("systemone", "System One (POST /systemone)"),
				).HelperText("Solo para plataforma custom. Vacío = /decide."),
				form.NewTextInput(&m.QuotaLabel).Label("Nota / cuota"),
				form.NewToggle(&m.Enabled).Label("Habilitado").Default(true),
			)
		}).
		CreateRecordFunc(func(ctx context.Context, record *models.MediaModel) (*models.MediaModel, error) {
			if err := validateDecisionModel(ctx, record); err != nil {
				return nil, err
			}
			res, err := db.From(ctx).ExecContext(ctx, `
				INSERT INTO media_models
					(platform, model_id, display_name, modality, priority, enabled,
					 quota_label, key_id, endpoint_scope, source, decision_format)
				VALUES (?, ?, ?, 'decision', ?, ?, ?, ?, ?, 'user', ?)`,
				record.Platform, record.ModelID, record.DisplayName,
				record.Priority, boolToInt(record.Enabled), record.QuotaLabel,
				record.KeyID, record.EndpointScope, record.DecisionFormat)
			if err != nil {
				return nil, err
			}
			record.ID, _ = res.LastInsertId()
			record.Modality = "decision"
			record.Source = "user"
			return record, nil
		}).
		SaveRecordFunc(func(ctx context.Context, record *models.MediaModel, values db.Values) error {
			applyMediaValues(record, values)
			if v, ok := values["decision_format"]; ok {
				record.DecisionFormat = valueStringPtr(v)
			}
			if err := validateDecisionModel(ctx, record); err != nil {
				return err
			}
			_, err := db.From(ctx).ExecContext(ctx, `
				UPDATE media_models
				SET platform = ?, model_id = ?, display_name = ?, modality = 'decision',
				    priority = ?, enabled = ?, quota_label = ?, key_id = ?,
				    endpoint_scope = ?, decision_format = ?
				WHERE id = ?`,
				record.Platform, record.ModelID, record.DisplayName,
				record.Priority, boolToInt(record.Enabled), record.QuotaLabel,
				record.KeyID, record.EndpointScope, record.DecisionFormat, record.ID)
			return err
		}).
		Table(func(m *models.MediaModel) *table.Table {
			return table.New(
				table.NewTextColumn(&m.DisplayName).Label("Modelo").Sortable().
					SearchableBy(&m.DisplayName, &m.Platform, &m.ModelID),
				table.NewTextColumn(&m.ModelID).Label("ID del modelo").Searchable(),
				table.NewComputedTextColumn("platform_icon", func(_ context.Context, record *models.MediaModel) string {
					return platformicons.CellHTML(record.Platform, record.Platform)
				}).Label("Plataforma").HTML().SortableBy(&m.Platform),
				table.NewComputedTextColumn("decision_keys", func(ctx context.Context, record *models.MediaModel) string {
					return searchKeySummary(ctx, record)
				}).Label("Claves"),
				table.NewComputedTextColumn("decision_month", func(ctx context.Context, record *models.MediaModel) string {
					var n int64
					_ = db.From(ctx).QueryRowContext(ctx, `
						SELECT COUNT(*) FROM decision_requests
						WHERE status = 'ok' AND platform = ? AND model_id = ?
						  AND created_at >= datetime('now', 'start of month')`,
						record.Platform, record.ModelID).Scan(&n)
					return fmt.Sprint(n)
				}).Label("Decisiones mes"),
				table.NewComputedTextColumn("decision_format_label", func(_ context.Context, record *models.MediaModel) string {
					if record.Platform != "custom" {
						return "—"
					}
					if record.DecisionFormat != nil && *record.DecisionFormat == "systemone" {
						return "System One"
					}
					return "/decide"
				}).Label("Formato"),
				table.NewTextColumn(&m.Priority).Label("Prioridad").Sortable(),
				table.NewTextColumn(&m.QuotaLabel).Label("Nota / cuota"),
				table.NewTextColumn(&m.Source).Label("Origen"),
				table.NewToggleColumn(&m.Enabled).Label("Habilitado"),
			).DefaultSortBy(
				table.NewSort(&m.Priority, table.SortDirectionAsc),
				table.NewSort(&m.ID, table.SortDirectionAsc),
			).
				Description("Modelos de POST /v1/decisions y /v1/systemone: auto recorre la cadena por prioridad con failover entre keys (Nyckel y MegaNova solo fijados por model; Clairic extrae fields). Las filas del catálogo llegan con la sincronización de Datos. Sin key utilizable responde 503 claro.").
				Filters(
					table.NewSelectFilter(&m.Platform).Label("Plataforma").Options(platformOptions...),
					table.NewTernaryFilter(&m.Enabled).Label("Habilitado"),
				).
				SimplePaginate().ExtremePaginationLinks()
		}).
		RecordActions(
			action.NewRecordAction[models.MediaModel, models.User, struct{}](TestDecisionModel{}),
			action.NewEditAction(),
			action.NewDeleteAction(),
		)
}

func decisionPlatformOptions() []form.SelectOption {
	options := make([]form.SelectOption, 0, len(llmapi.DecisionPlatforms)+1)
	seen := map[string]bool{}
	for _, p := range llmapi.DecisionPlatforms {
		seen[p.Platform] = true
		label := p.Name + " (" + p.Platform + ")"
		if p.Keyless {
			label += " · sin key"
		}
		options = append(options, form.Option(p.Platform, label))
	}
	options = append(options, form.Option("custom", "Custom endpoint (custom)"))
	return options
}

func validateDecisionModel(ctx context.Context, record *models.MediaModel) error {
	record.Platform = strings.TrimSpace(record.Platform)
	record.ModelID = strings.TrimSpace(record.ModelID)
	record.DisplayName = strings.TrimSpace(record.DisplayName)
	if record.DisplayName == "" {
		record.DisplayName = record.ModelID
	}
	record.Modality = "decision"
	if record.ModelID == "" {
		return fmt.Errorf("el ID del modelo es obligatorio")
	}
	if record.Platform == "custom" {
		if record.KeyID == nil {
			return fmt.Errorf("un endpoint custom necesita el ID de su key en API Keys (su base_url es el upstream)")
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
		if record.DecisionFormat == nil || *record.DecisionFormat == "" {
			format := "decide"
			record.DecisionFormat = &format
		}
		if *record.DecisionFormat != "decide" && *record.DecisionFormat != "systemone" {
			return fmt.Errorf("formato custom no válido: %s (decide o systemone)", *record.DecisionFormat)
		}
		return nil
	}
	record.EndpointScope = ""
	record.DecisionFormat = nil
	if !llmapi.IsDecisionPlatform(record.Platform) {
		return fmt.Errorf("la plataforma %s no tiene adaptador de decisión en GoLLM-API; usa custom con tu endpoint", record.Platform)
	}
	return nil
}

// TestDecisionModel runs one fixed decision pinned to this row
// (client_agent=dashboard), like the original's per-card Test.
type TestDecisionModel struct{}

func (TestDecisionModel) Definition(d *action.Definition[models.MediaModel, struct{}]) *action.Definition[models.MediaModel, struct{}] {
	return d.Label("Probar (1 decisión)")
}
func (TestDecisionModel) Authorize(_ context.Context, user *models.User, _ *models.MediaModel) error {
	return authorizeSignedIn(user)
}
func (TestDecisionModel) Handle(ctx context.Context, record *models.MediaModel, _ *models.User, _ struct{}) (*action.Result, error) {
	body := `{"state":"Ordered Tuesday, arrived Thursday. Packaging was clean and nothing was missing.","questions":{"answer":{"type":"choice","instructions":"Is this review positive or negative?","criteria":{"positive":null,"negative":null}}}}`
	if record.Platform == "nyckel" {
		body = `{"state":"This camera is excellent!","questions":{"answer":{"type":"choice","instructions":"Classify sentiment","criteria":{"positive":null,"negative":null,"neutral":null}}}}`
	}
	if strings.HasPrefix(record.ModelID, "@cf/cloudflare/clairic") {
		body = `{"state":"Invoice INV-2291: four units at $250 each, plus $80 shipping.","fields":{"total":{"type":"number","decimals":2,"unit":"USD"}}}`
	}
	result := llmapi.DBService().DecisionsPinned(ctx, []byte(body), record.ID)
	if result.Status == 200 {
		var parsed struct {
			Model   string `json:"model"`
			Answers map[string]struct {
				Choice string `json:"choice"`
			} `json:"answers"`
		}
		_ = json.Unmarshal(result.Body, &parsed)
		answer := parsed.Answers["answer"].Choice
		if answer != "" {
			return action.Success(fmt.Sprintf("Modelo OK: %s respondió «%s»", record.DisplayName, answer)), nil
		}
		return action.Success("Modelo OK: " + record.DisplayName + " respondió"), nil
	}
	return action.Danger(fmt.Sprintf("Modelo %s falló (HTTP %d): %s",
		record.DisplayName, result.Status, truncateForPanel(string(result.Body), 220))), nil
}

// SpecialistModels is the Especialistas panel (ronda D1): the
// translation/summarization rows /v1/text/* routes over. The
// original has no dedicated page (catalog rows only); here the
// owner can toggle and register the known specialist models.
func SpecialistModels() *Resource[models.MediaModel] {
	platformOptions := specialistPlatformOptions()
	return panels.NewResource[models.MediaModel]().
		Slug("specialist-models").
		NavigationLabel("Especialistas").
		ModelLabel("modelo especialista").PluralModelLabel("modelos especialistas").
		NavigationIcon(schema.IconLanguages).
		NavigationSort(8).
		// Fuera del sidebar (foco LLM de texto); recurso y
		// endpoints siguen registrados.
		WithoutNavigation().
		QueryFunc(func(_ context.Context, query *model.Builder[models.MediaModel], _ *models.User) *model.Builder[models.MediaModel] {
			return query.WhereIn("modality", []string{"translation", "summarization"})
		}).
		Policy(Policy[models.MediaModel]{
			Owner:   "SpecialistModelPolicy",
			ViewAny: allowAny,
			Create:  allowAny,
			Update:  allowRecord[models.MediaModel],
			Delete:  allowRecord[models.MediaModel],
		}).
		Form(func(m *models.MediaModel) *form.Form {
			return form.New(
				form.NewSelect(&m.Platform).Label("Plataforma").Required().
					Options(platformOptions...).Searchable().
					HelperText("OVH y Tanod funcionan sin key (guarda «no-key» como key si hace falta fila); el resto usa las keys de esa plataforma."),
				form.NewTextInput(&m.ModelID).Label("ID del modelo").Required().
					HelperText("Solo los modelos especialistas conocidos, p. ej. Olala-v1.0-translate (ovh) o argos-translate (tanod)."),
				form.NewTextInput(&m.DisplayName).Label("Nombre"),
				form.NewSelect(&m.Modality).Label("Tarea").Required().Options(
					form.Option("translation", "Traducción (translation)"),
					form.Option("summarization", "Resumen (summarization)"),
				),
				form.NewTextInput(&m.QuotaLabel).Label("Nota / cuota"),
				form.NewToggle(&m.Enabled).Label("Habilitado").Default(true),
			)
		}).
		CreateRecordFunc(func(ctx context.Context, record *models.MediaModel) (*models.MediaModel, error) {
			if err := validateSpecialistModel(record); err != nil {
				return nil, err
			}
			res, err := db.From(ctx).ExecContext(ctx, `
				INSERT INTO media_models
					(platform, model_id, display_name, modality, priority, enabled,
					 quota_label, key_id, endpoint_scope, source)
				VALUES (?, ?, ?, ?, 0, ?, ?, NULL, '', 'user')`,
				record.Platform, record.ModelID, record.DisplayName, record.Modality,
				boolToInt(record.Enabled), record.QuotaLabel)
			if err != nil {
				return nil, err
			}
			record.ID, _ = res.LastInsertId()
			record.Source = "user"
			return record, nil
		}).
		SaveRecordFunc(func(ctx context.Context, record *models.MediaModel, values db.Values) error {
			applyMediaValues(record, values)
			if err := validateSpecialistModel(record); err != nil {
				return err
			}
			_, err := db.From(ctx).ExecContext(ctx, `
				UPDATE media_models
				SET platform = ?, model_id = ?, display_name = ?, modality = ?,
				    priority = 0, enabled = ?, quota_label = ?, key_id = NULL,
				    endpoint_scope = ''
				WHERE id = ?`,
				record.Platform, record.ModelID, record.DisplayName, record.Modality,
				boolToInt(record.Enabled), record.QuotaLabel, record.ID)
			return err
		}).
		Table(func(m *models.MediaModel) *table.Table {
			return table.New(
				table.NewTextColumn(&m.DisplayName).Label("Modelo").Sortable().
					SearchableBy(&m.DisplayName, &m.Platform, &m.ModelID),
				table.NewTextColumn(&m.ModelID).Label("ID del modelo").Searchable(),
				table.NewComputedTextColumn("platform_icon", func(_ context.Context, record *models.MediaModel) string {
					return platformicons.CellHTML(record.Platform, record.Platform)
				}).Label("Plataforma").HTML().SortableBy(&m.Platform),
				table.NewComputedTextColumn("task_label", func(_ context.Context, record *models.MediaModel) string {
					if record.Modality == "summarization" {
						return "Resumen"
					}
					return "Traducción"
				}).Label("Tarea"),
				table.NewComputedTextColumn("specialist_keys", func(ctx context.Context, record *models.MediaModel) string {
					if record.Platform == "ovh" {
						return "sin key"
					}
					return searchKeySummary(ctx, record)
				}).Label("Claves"),
				table.NewTextColumn(&m.QuotaLabel).Label("Nota / cuota"),
				table.NewTextColumn(&m.Source).Label("Origen"),
				table.NewToggleColumn(&m.Enabled).Label("Habilitado"),
			).DefaultSortBy(
				table.NewSort(&m.ModelID, table.SortDirectionAsc),
			).
				Description("Modelos de POST /v1/text/translate y /v1/text/summarize: el cliente fija el model exacto, sin failover. Las filas del catálogo llegan con la sincronización de Datos.").
				Filters(
					table.NewSelectFilter(&m.Platform).Label("Plataforma").Options(platformOptions...),
					table.NewTernaryFilter(&m.Enabled).Label("Habilitado"),
				).
				SimplePaginate().ExtremePaginationLinks()
		}).
		RecordActions(
			action.NewEditAction(),
			action.NewDeleteAction(),
		)
}

func specialistPlatformOptions() []form.SelectOption {
	options := make([]form.SelectOption, 0, len(llmapi.SpecialistPlatforms))
	for _, p := range llmapi.SpecialistPlatforms {
		label := p.Name + " (" + p.Platform + ")"
		if p.Keyless {
			label += " · sin key"
		}
		options = append(options, form.Option(p.Platform, label))
	}
	return options
}

func validateSpecialistModel(record *models.MediaModel) error {
	record.Platform = strings.TrimSpace(record.Platform)
	record.ModelID = strings.TrimSpace(record.ModelID)
	record.DisplayName = strings.TrimSpace(record.DisplayName)
	if record.DisplayName == "" {
		record.DisplayName = record.ModelID
	}
	if llmapi.SpecialistTask(record.Platform, record.ModelID) != record.Modality {
		return fmt.Errorf("el modelo %s de %s no es un especialista de %s conocido", record.ModelID, record.Platform, record.Modality)
	}
	record.Priority = 0
	record.KeyID = nil
	record.EndpointScope = ""
	return nil
}
