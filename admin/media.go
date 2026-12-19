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

// MediaModels is the minimal media panel (ronda B): the
// media_models rows /v1/images/generations, /v1/audio/speech and
// /v1/audio/transcriptions route over. Catalog rows arrive via
// catalog sync (Datos); here the owner toggles enabled, fixes
// priority, and registers custom-endpoint media models by hand
// (platform custom + the API Keys row id of that endpoint — its
// base_url is the upstream). Provider rows need a key of that
// platform in API Keys; without one the endpoint answers a clear
// 503 no_key_available.
func MediaModels() *Resource[models.MediaModel] {
	platformOptions := platformFilterOptions()
	return panels.NewResource[models.MediaModel]().
		Slug("media-models").
		NavigationLabel("Modelos media").
		ModelLabel("modelo media").PluralModelLabel("modelos media").
		NavigationIcon(schema.IconImages).
		NavigationSort(7).
		// Fuera del sidebar (foco LLM de texto); recurso y
		// endpoints siguen registrados.
		WithoutNavigation().
		QueryFunc(func(_ context.Context, query *model.Builder[models.MediaModel], _ *models.User) *model.Builder[models.MediaModel] {
			// Search/decision/specialist rows have their own resources.
			return query.WhereIn("modality", []string{"image", "audio", "transcription"})
		}).
		Policy(Policy[models.MediaModel]{
			Owner:   "MediaModelPolicy",
			ViewAny: allowAny,
			Create:  allowAny,
			Update:  allowRecord[models.MediaModel],
			Delete:  allowRecord[models.MediaModel],
		}).
		Form(func(m *models.MediaModel) *form.Form {
			return form.New(
				form.NewSelect(&m.Platform).Label("Plataforma").Required().
					Options(platformOptions...).Searchable().
					HelperText("custom = tu propio endpoint OpenAI-compatible (pon el ID de su key abajo). El resto usa las keys de esa plataforma en API Keys."),
				form.NewTextInput(&m.ModelID).Label("ID del modelo").Required(),
				form.NewTextInput(&m.DisplayName).Label("Nombre"),
				form.NewSelect(&m.Modality).Label("Modalidad").Required().Options(
					form.Option("image", "Imagen (image)"),
					form.Option("audio", "Audio TTS (audio)"),
					form.Option("transcription", "Transcripción STT (transcription)"),
				),
				form.NewTextInput(&m.Priority).Label("Prioridad").Integer().MinValue(0).
					HelperText("Orden de failover dentro de la modalidad: menor primero."),
				form.NewTextInput(&m.KeyID).Label("ID de clave custom (opcional)").Integer().MinValue(1).
					HelperText("Solo para plataforma custom: el ID de la fila en API Keys cuyo base_url sirve este modelo."),
				form.NewTextInput(&m.QuotaLabel).Label("Nota / cuota"),
				form.NewToggle(&m.Enabled).Label("Habilitado").Default(true),
			)
		}).
		CreateRecordFunc(func(ctx context.Context, record *models.MediaModel) (*models.MediaModel, error) {
			if err := validateMediaModel(ctx, record); err != nil {
				return nil, err
			}
			res, err := db.From(ctx).ExecContext(ctx, `
				INSERT INTO media_models
					(platform, model_id, display_name, modality, priority, enabled,
					 quota_label, key_id, endpoint_scope, source)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 'user')`,
				record.Platform, record.ModelID, record.DisplayName, record.Modality,
				record.Priority, boolToInt(record.Enabled), record.QuotaLabel,
				record.KeyID, record.EndpointScope)
			if err != nil {
				return nil, err
			}
			record.ID, _ = res.LastInsertId()
			record.Source = "user"
			return record, nil
		}).
		SaveRecordFunc(func(ctx context.Context, record *models.MediaModel, values db.Values) error {
			applyMediaValues(record, values)
			if err := validateMediaModel(ctx, record); err != nil {
				return err
			}
			_, err := db.From(ctx).ExecContext(ctx, `
				UPDATE media_models
				SET platform = ?, model_id = ?, display_name = ?, modality = ?,
				    priority = ?, enabled = ?, quota_label = ?, key_id = ?,
				    endpoint_scope = ?
				WHERE id = ?`,
				record.Platform, record.ModelID, record.DisplayName, record.Modality,
				record.Priority, boolToInt(record.Enabled), record.QuotaLabel,
				record.KeyID, record.EndpointScope, record.ID)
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
				table.NewTextColumn(&m.Modality).Label("Modalidad").Sortable(),
				table.NewTextColumn(&m.Priority).Label("Prioridad").Sortable(),
				table.NewTextColumn(&m.QuotaLabel).Label("Nota / cuota"),
				table.NewTextColumn(&m.Source).Label("Origen"),
				table.NewToggleColumn(&m.Enabled).Label("Habilitado"),
			).DefaultSortBy(
				table.NewSort(&m.Modality, table.SortDirectionAsc),
				table.NewSort(&m.Priority, table.SortDirectionAsc),
				table.NewSort(&m.ID, table.SortDirectionAsc),
			).
				Description("Imagen, TTS y transcripción de /v1. auto recorre la modalidad por prioridad con failover; un model_id concreto fija ese modelo. Sin key utilizable responde 503 claro. Las filas del catálogo llegan con la sincronización de Datos.").
				Filters(
					table.NewSelectFilter(&m.Modality).Label("Modalidad").Options(
						form.Option("image", "Imagen"),
						form.Option("audio", "Audio TTS"),
						form.Option("transcription", "Transcripción"),
					),
					table.NewTernaryFilter(&m.Enabled).Label("Habilitado"),
				).
				SimplePaginate().ExtremePaginationLinks()
		}).
		RecordActions(
			action.NewEditAction(),
			action.NewDeleteAction(),
		)
}

func validateMediaModel(ctx context.Context, record *models.MediaModel) error {
	record.Platform = strings.TrimSpace(record.Platform)
	record.ModelID = strings.TrimSpace(record.ModelID)
	record.DisplayName = strings.TrimSpace(record.DisplayName)
	if record.DisplayName == "" {
		record.DisplayName = record.ModelID
	}
	switch record.Modality {
	case "image", "audio", "transcription":
	default:
		return fmt.Errorf("modalidad no válida: %s (image, audio o transcription)", record.Modality)
	}
	if record.ModelID == "" {
		return fmt.Errorf("el Model ID es obligatorio")
	}
	if record.Platform == "custom" {
		if record.KeyID == nil {
			return fmt.Errorf("un modelo custom necesita el ID de su key en API Keys (su base_url es el upstream)")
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
	if !llmapi.MediaRoutablePlatform(record.Platform) {
		return fmt.Errorf("la plataforma %s no tiene ruta media genérica en GoLLM-API; usa custom con tu endpoint", record.Platform)
	}
	return nil
}

func applyMediaValues(record *models.MediaModel, values db.Values) {
	if v, ok := values["platform"]; ok {
		record.Platform = valueString(v)
	}
	if v, ok := values["model_id"]; ok {
		record.ModelID = valueString(v)
	}
	if v, ok := values["display_name"]; ok {
		record.DisplayName = valueString(v)
	}
	if v, ok := values["modality"]; ok {
		record.Modality = valueString(v)
	}
	if v, ok := values["priority"]; ok {
		record.Priority = valueInt64(v)
	}
	if v, ok := values["enabled"]; ok {
		record.Enabled = valueBool(v)
	}
	if v, ok := values["quota_label"]; ok {
		record.QuotaLabel = valueString(v)
	}
	if v, ok := values["key_id"]; ok {
		record.KeyID = valueInt64Ptr(v)
	}
}
