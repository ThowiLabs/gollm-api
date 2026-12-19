package admin

import (
	"context"
	"fmt"
	"strings"

	"go.laravel.com/auth"
	"go.laravel.com/db"
	"go.laravel.com/model"

	"halogenhq.dev/halogen/action"
	"halogenhq.dev/halogen/form"
	"halogenhq.dev/halogen/schema"
	"halogenhq.dev/halogen/table"

	"app/internal/freellmdb"
	"app/internal/llmapi"
	"app/internal/platformicons"
	"app/models"
)

// Policies: gollm-api is a single-operator tool for now, so any
// authenticated user may administer everything (accounts are made
// only from the server with gollm:create-admin). Read-only
// resources deny writes explicitly. Tighten with roles before
// adding operators who should not administer everything.
func allowAny() auth.Ability[models.User] {
	return func(_ context.Context, user *models.User) error {
		if user == nil {
			return auth.Deny("Sign in to use the admin panel.")
		}
		return nil
	}
}

func allowRecord[M any](*M) auth.Ability[models.User] { return allowAny() }

func denyAny() auth.Ability[models.User] {
	return func(_ context.Context, _ *models.User) error {
		return auth.Deny("Read-only: the catalog is owned by the database.")
	}
}

func denyRecord[M any](*M) auth.Ability[models.User] { return denyAny() }

func platformFilterOptions() []form.SelectOption {
	options := make([]form.SelectOption, 0, len(llmapi.PlatformNames()))
	for _, name := range llmapi.PlatformNames() {
		options = append(options, form.Option(name, name))
	}
	return options
}

// Models is the seeded catalog. Identity fields are catalog data;
// limits, context and capability flags are editable (the router
// honors them: context fit, tool filtering, quotas).
func Models() *Resource[models.CatalogModel] {
	return panels.NewResource[models.CatalogModel]().
		Slug("models").
		NavigationLabel("Modelos").
		ModelLabel("modelo").PluralModelLabel("modelos").
		NavigationIcon(schema.IconSparkles).
		NavigationSort(3).
		Policy(Policy[models.CatalogModel]{
			ViewAny: allowAny,
			Create:  denyAny,
			Update:  allowRecord[models.CatalogModel],
			Delete:  denyRecord[models.CatalogModel],
		}).
		Form(func(m *models.CatalogModel) *form.Form {
			return form.New(
				form.NewTextInput(&m.DisplayName).Label("Nombre").Disabled(),
				form.NewTextInput(&m.Platform).Label("Plataforma").Disabled(),
				form.NewTextInput(&m.ModelID).Label("ID del modelo").Disabled(),
				form.NewToggle(&m.Enabled).Label("Habilitado"),
				form.NewTextInput(&m.ContextWindow).Label("Ventana de contexto").Integer().MinValue(0).
					Placeholder("Vacío = desconocida").
					HelperText("Tokens de contexto del modelo; auto salta modelos donde la petición no cabe."),
				form.NewTextInput(&m.RPMLimit).Label("RPM (peticiones/min)").Integer().MinValue(0).
					Placeholder("Vacío o 0 = sin límite"),
				form.NewTextInput(&m.RPDLimit).Label("RPD (peticiones/día)").Integer().MinValue(0).
					Placeholder("Vacío o 0 = sin límite"),
				form.NewTextInput(&m.TPMLimit).Label("TPM (tokens/min)").Integer().MinValue(0).
					Placeholder("Vacío o 0 = sin límite"),
				form.NewTextInput(&m.TPDLimit).Label("TPD (tokens/día)").Integer().MinValue(0).
					Placeholder("Vacío o 0 = sin límite"),
				form.NewToggle(&m.SupportsTools).Label("Soporta herramientas"),
				form.NewToggle(&m.SupportsVision).Label("Soporta visión"),
			)
		}).
		SaveRecordFunc(func(ctx context.Context, record *models.CatalogModel, values db.Values) error {
			if v, ok := values["enabled"]; ok {
				record.Enabled = valueBool(v)
			}
			if v, ok := values["context_window"]; ok {
				record.ContextWindow = valueInt64Ptr(v)
			}
			if v, ok := values["rpm_limit"]; ok {
				record.RPMLimit = valueInt64Ptr(v)
			}
			if v, ok := values["rpd_limit"]; ok {
				record.RPDLimit = valueInt64Ptr(v)
			}
			if v, ok := values["tpm_limit"]; ok {
				record.TPMLimit = valueInt64Ptr(v)
			}
			if v, ok := values["tpd_limit"]; ok {
				record.TPDLimit = valueInt64Ptr(v)
			}
			if v, ok := values["supports_tools"]; ok {
				record.SupportsTools = valueBool(v)
			}
			if v, ok := values["supports_vision"]; ok {
				record.SupportsVision = valueBool(v)
			}
			_, err := db.From(ctx).ExecContext(ctx, `
				UPDATE models
				SET enabled = ?, context_window = ?, rpm_limit = ?, rpd_limit = ?,
				    tpm_limit = ?, tpd_limit = ?, supports_tools = ?, supports_vision = ?
				WHERE id = ?`,
				boolToInt(record.Enabled), record.ContextWindow, record.RPMLimit,
				record.RPDLimit, record.TPMLimit, record.TPDLimit,
				boolToInt(record.SupportsTools), boolToInt(record.SupportsVision), record.ID)
			return err
		}).
		Table(func(m *models.CatalogModel) *table.Table {
			return table.New(
				table.NewComputedTextColumn("stars", func(ctx context.Context, record *models.CatalogModel) string {
					_, ratings := cachedStars(ctx)
					r := ratings[record.ID]
					if r.Requests == 0 {
						return "—"
					}
					return fmt.Sprintf("%s %.1f (%d)", llmapi.Stars(r), r.Score, r.Requests)
				}).Label("Estrellas 7d"),
				table.NewTextColumn(&m.ID).Label("ID"),
				// Icono del provider junto al nombre (sin columna
				// de plataforma, como pidió el dueño): celda HTML
				// computada con el favicon embebido de la plataforma.
				table.NewComputedTextColumn("display_name_icon", func(_ context.Context, record *models.CatalogModel) string {
					return platformicons.CellHTML(record.Platform, record.DisplayName)
				}).Label("Modelo").HTML().SortableBy(&m.DisplayName).SearchableBy(&m.DisplayName, &m.Platform, &m.ModelID).
					DescriptionFunc(func(ctx context.Context, record *models.CatalogModel) string {
						if record.Platform != "tokenharbor" {
							return ""
						}
						lineup, known := cachedTokenHarborLineup(ctx)
						if !known {
							return "sin comprobar"
						}
						if lineup[record.ModelID] {
							return "vigente"
						}
						return "no vigente"
					}),
				table.NewTextColumn(&m.ModelID).Label("ID del modelo").Searchable(),
				table.NewTextColumn(&m.ContextWindow).Label("Contexto").Sortable(),
				table.NewTextColumn(&m.RPMLimit).Label("RPM"),
				table.NewTextColumn(&m.RPDLimit).Label("RPD"),
				table.NewToggleColumn(&m.Enabled).Label("Habilitado"),
				table.NewTextColumn(&m.SupportsTools).Label("Herramientas"),
				table.NewTextColumn(&m.SupportsVision).Label("Visión"),
			).DefaultSortBy(
				table.NewSort(&m.Platform, table.SortDirectionAsc),
				table.NewSort(&m.DisplayName, table.SortDirectionAsc),
				table.NewSort(&m.ID, table.SortDirectionAsc),
			).
				Description("★ marca tus favoritos con la acción de cada fila: en auto se prueban primero. Las estrellas salen de requests de los últimos 7 días (éxito y latencia). TokenHarbor: vigente/no vigente según la última allowance leída; si la allowance free está agotada, auto salta esa key hasta el reinicio de su ventana de 7 días.").
				Filters(
					table.NewSelectFilter(&m.Platform).Label("Plataforma").Options(platformFilterOptions()...),
					table.NewTernaryFilter(&m.Enabled).Label("Habilitado"),
					table.NewQueryFilter("favoritos").Label("Solo favoritos ★").Toggle().
						QueryFunc(func(ctx context.Context, query *model.Builder[models.CatalogModel], _ *models.User) *model.Builder[models.CatalogModel] {
							ids, err := llmapi.FavoriteIDs(ctx, db.From(ctx))
							if err != nil || len(ids) == 0 {
								return query.WhereEq("id", -1)
							}
							return query.WhereIn("id", ids)
						}),
				).
				// Pagination window: Halogen does not expose OnEachSide;
				// SimplePaginate = prev/next + first link, no number run.
				SimplePaginate().ExtremePaginationLinks()
		}).
		RecordActions(
			action.NewRecordAction[models.CatalogModel, models.User, struct{}](ToggleFavorite{}),
			action.NewEditAction(),
		)
}

// apiKeyInput is the extra form input carrying the clear provider
// key. It is never a column: MutateBeforeCreate/Save encrypt it
// into the original triple and it is never shown back.
type apiKeyInput struct {
	PlainKey string `json:"plain_key"`
}

// APIKeys manages provider keys. Listings show the key masked by
// decrypting in memory; the clear key only ever travels in the
// create/edit form submission.
// apiKeyPlatformOptions: chat platforms + search-only platforms
// (ronda C; their keys serve POST /v1/search, never chat) + custom
// (already last in PlatformNames).
func apiKeyPlatformOptions() []form.SelectOption {
	options := make([]form.SelectOption, 0, len(llmapi.PlatformNames())+len(llmapi.SearchPlatforms))
	for _, name := range llmapi.PlatformNames() {
		if name == "custom" {
			continue
		}
		label := name
		if p, ok := llmapi.Platforms[name]; ok {
			label = p.Name + " (" + name + ")"
		}
		options = append(options, form.Option(name, label))
	}
	for _, p := range llmapi.SearchPlatforms {
		label := p.Name + " (" + p.Platform + ") · búsqueda"
		if p.Keyless {
			label += " · sin key"
		}
		options = append(options, form.Option(p.Platform, label))
	}
	seen := map[string]bool{}
	for _, name := range llmapi.PlatformNames() {
		seen[name] = true
	}
	for _, p := range llmapi.SearchPlatforms {
		seen[p.Platform] = true
	}
	for _, p := range llmapi.DecisionPlatforms {
		if seen[p.Platform] {
			continue
		}
		seen[p.Platform] = true
		label := p.Name + " (" + p.Platform + ") · decisión"
		if p.Keyless {
			label += " · sin key"
		}
		options = append(options, form.Option(p.Platform, label))
	}
	for _, p := range llmapi.SpecialistPlatforms {
		if seen[p.Platform] {
			continue
		}
		seen[p.Platform] = true
		label := p.Name + " (" + p.Platform + ") · especialista"
		if p.Keyless {
			label += " · sin key"
		}
		options = append(options, form.Option(p.Platform, label))
	}
	options = append(options, form.Option("custom", "Custom (OpenAI-compatible) (custom)"))
	return options
}

func APIKeys() *Resource[models.APIKey] {
	platformOptions := apiKeyPlatformOptions()
	return panels.NewResource[models.APIKey]().
		Slug("api-keys").
		NavigationLabel("Claves API").
		ModelLabel("clave API").PluralModelLabel("claves API").
		NavigationIcon(schema.IconKeyRound).
		NavigationSort(2).
		// La vista principal es la página agrupada /claves-api;
		// este recurso queda como CRUD plano sin item de sidebar.
		WithoutNavigation().
		Policy(Policy[models.APIKey]{
			ViewAny: allowAny,
			Create:  allowAny,
			Update:  allowRecord[models.APIKey],
			Delete:  allowRecord[models.APIKey],
		}).
		FormWithExtra(func(k *models.APIKey, in *apiKeyInput) *form.Form {
			return form.New(
				form.NewSelect(&k.Platform).Label("Plataforma").Required().
					Options(platformOptions...).Searchable(),
				form.NewTextInput(&k.Label).Label("Etiqueta").MaxLength(120),
				form.NewTextInput(&in.PlainKey).Label("Clave API").
					Password().RequiredOn(schema.OperationCreate).
					HelperText("Se cifra al guardar (AES-256-GCM, formato del original) y nunca se muestra de vuelta. En edición, déjala vacía para conservar la actual. Google: pega la API key de AI Studio tal cual. Cloudflare: pega account_id:api_token (tu Account ID, dos puntos, y el token de Workers AI). Para un llama.cpp local sin key, pon cualquier texto, p. ej. local. Búsqueda: Parallel y Keenable funcionan sin key — guarda no-key como key; el resto pega la key del proveedor. Decisión: HAL-X, AI SENSE, classifier.dev y Tanod sin key (no-key); Nyckel pega clientId:clientSecret:functionId. Especialistas: OVH sin key."),
				form.NewTextInput(&k.BaseURL).Label("URL base (custom)").
					HelperText("Obligatoria para la plataforma custom, p. ej. http://127.0.0.1:8080/v1 para tu llama.cpp."),
				form.NewToggle(&k.Enabled).Label("Habilitada").Default(true),
				// Caps are optional and never block saving: the
				// owner may not know a provider's limits (the
				// TokenHarbor case). Empty = no cap (stored 0),
				// like the original, which never asks for data
				// the user does not have.
				form.NewTextInput(&k.MonthlyRequestCap).Label("Cap mensual de peticiones (opcional)").Integer().MinValue(0).
					Placeholder("Opcional, vacío = sin límite").
					HelperText("Opcional, vacío = sin límite. Solo ponlo si quieres frenar esta key al llegar a tantas peticiones en el mes UTC; el router la saltará hasta el mes siguiente."),
				form.NewTextInput(&k.MonthlyTokenCap).Label("Cap mensual de tokens (opcional)").Integer().MinValue(0).
					Placeholder("Opcional, vacío = sin límite").
					HelperText("Opcional, vacío = sin límite. Cuenta tokens de peticiones exitosas del mes UTC."),
			)
		}).
		// Custom writes: the encrypted triple is not a form field,
		// so it never travels to the browser in props. The clear
		// key arrives as the extra input and encrypts here.
		CreateRecordFunc(func(ctx context.Context, record *models.APIKey) (*models.APIKey, error) {
			if err := encryptPlainKey(ctx, record, true); err != nil {
				return nil, err
			}
			res, err := db.From(ctx).ExecContext(ctx, `
				INSERT INTO api_keys (platform, label, encrypted_key, iv, auth_tag, status, enabled, base_url, monthly_request_cap, monthly_token_cap)
				VALUES (?, ?, ?, ?, ?, 'unknown', ?, ?, ?, ?)`,
				record.Platform, record.Label, record.EncryptedKey, record.IV, record.AuthTag,
				boolToInt(record.Enabled), record.BaseURL, capValue(record.MonthlyRequestCap), capValue(record.MonthlyTokenCap))
			if err != nil {
				return nil, err
			}
			record.ID, _ = res.LastInsertId()
			return record, nil
		}).
		SaveRecordFunc(func(ctx context.Context, record *models.APIKey, values db.Values) error {
			// Halogen hands SaveRecordFunc the record as stored
			// plus the form's new column values; the values must
			// be applied before saving (ignoring them silently
			// re-saved the old row).
			applyAPIKeyValues(record, values)
			if err := encryptPlainKey(ctx, record, false); err != nil {
				return err
			}
			_, err := db.From(ctx).ExecContext(ctx, `
				UPDATE api_keys
				SET platform = ?, label = ?, base_url = ?, enabled = ?,
				    encrypted_key = ?, iv = ?, auth_tag = ?,
				    monthly_request_cap = ?, monthly_token_cap = ?
				WHERE id = ?`,
				record.Platform, record.Label, record.BaseURL, boolToInt(record.Enabled),
				record.EncryptedKey, record.IV, record.AuthTag,
				capValue(record.MonthlyRequestCap), capValue(record.MonthlyTokenCap), record.ID)
			return err
		}).
		Table(func(k *models.APIKey) *table.Table {
			return table.New(
				table.NewComputedTextColumn("platform_icon", func(_ context.Context, record *models.APIKey) string {
					return platformicons.CellHTML(record.Platform, record.Platform)
				}).Label("Plataforma").HTML().SortableBy(&k.Platform).SearchableBy(&k.Platform),
				table.NewTextColumn(&k.Label).Label("Etiqueta").Searchable(),
				table.NewComputedTextColumn("masked_key", func(_ context.Context, record *models.APIKey) string {
					plain, err := freellmdb.DecryptSecret(record.EncryptedKey, record.IV, record.AuthTag)
					if err != nil {
						return "(no descifra)"
					}
					return freellmdb.MaskKey(plain)
				}).Label("Clave"),
				table.NewTextColumn(&k.Status).Label("Estado"),
				table.NewTextColumn(&k.LastCheckedAt).Label("Probada"),
				table.NewTextColumn(&k.LastHealthError).Label("Error de salud"),
				table.NewComputedTextColumn("monthly_request_cap_label", func(_ context.Context, record *models.APIKey) string {
					return capLabel(record.MonthlyRequestCap)
				}).Label("Tope pet./mes"),
				table.NewComputedTextColumn("monthly_token_cap_label", func(_ context.Context, record *models.APIKey) string {
					return capLabel(record.MonthlyTokenCap)
				}).Label("Tope tok./mes"),
				table.NewToggleColumn(&k.Enabled).Label("Habilitada"),
				table.NewTextColumn(&k.BaseURL).Label("URL base"),
				table.NewTextColumn(&k.CreatedAt).Label("Creada").Sortable(),
			).Filters(table.NewSelectFilter(&k.Platform).Label("Plataforma").Options(platformOptions...)).
				// Pagination window: Halogen does not expose OnEachSide;
				// SimplePaginate = prev/next + first link, no number run.
				SimplePaginate().ExtremePaginationLinks()
		}).
		RecordActions(
			action.NewRecordAction[models.APIKey, models.User, struct{}](TestKey{}),
			action.NewEditAction(),
			action.NewDeleteAction(),
		)
}

// applyAPIKeyValues / applyProfileValues copy the form's submitted
// column values onto the stored record Halogen passes to
// SaveRecordFunc. Only form columns are applied; the encrypted
// triple and other stored columns stay as they are.
func applyAPIKeyValues(record *models.APIKey, values db.Values) {
	if v, ok := values["platform"]; ok {
		record.Platform = valueString(v)
	}
	if v, ok := values["label"]; ok {
		record.Label = valueString(v)
	}
	if v, ok := values["base_url"]; ok {
		record.BaseURL = valueStringPtr(v)
	}
	if v, ok := values["enabled"]; ok {
		record.Enabled = valueBool(v)
	}
	if v, ok := values["monthly_request_cap"]; ok {
		record.MonthlyRequestCap = valueInt64Ptr(v)
	}
	if v, ok := values["monthly_token_cap"]; ok {
		record.MonthlyTokenCap = valueInt64Ptr(v)
	}
}

func applyProfileValues(record *models.Profile, values db.Values) {
	if v, ok := values["name"]; ok {
		record.Name = valueString(v)
	}
	if v, ok := values["emoji"]; ok {
		record.Emoji = valueString(v)
	}
	if v, ok := values["color"]; ok {
		record.Color = valueString(v)
	}
	if v, ok := values["is_favorite"]; ok {
		record.IsFavorite = valueBool(v)
	}
	if v, ok := values["sort_order"]; ok {
		record.SortOrder = valueInt64(v)
	}
	if v, ok := values["auto_include_new_models"]; ok {
		record.AutoIncludeNewModels = valueBool(v)
	}
	if v, ok := values["routing_strategy"]; ok {
		record.RoutingStrategy = valueStringPtr(v)
	}
	if v, ok := values["include_keywords"]; ok {
		record.IncludeKeywords = valueStringPtr(v)
	}
	if v, ok := values["exclude_keywords"]; ok {
		record.ExcludeKeywords = valueStringPtr(v)
	}
}

func valueString(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case *string:
		if t == nil {
			return ""
		}
		return *t
	default:
		return fmt.Sprint(t)
	}
}

func valueStringPtr(v any) *string {
	switch t := v.(type) {
	case nil:
		return nil
	case string:
		return &t
	case *string:
		return t
	default:
		s := fmt.Sprint(t)
		return &s
	}
}

func valueBool(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case int64:
		return t != 0
	case int:
		return t != 0
	case float64:
		return t != 0
	case string:
		return t == "1" || t == "true"
	default:
		return false
	}
}

func valueInt64(v any) int64 {
	switch t := v.(type) {
	case int64:
		return t
	case int:
		return int64(t)
	case float64:
		return int64(t)
	case *int64:
		if t == nil {
			return 0
		}
		return *t
	default:
		return 0
	}
}

func valueInt64Ptr(v any) *int64 {
	if v == nil {
		return nil
	}
	if t, ok := v.(*int64); ok {
		return t
	}
	n := valueInt64(v)
	return &n
}

// capValue converts an optional form cap to its stored form:
// empty (nil) or negative means no cap, stored as 0.
func capValue(cap *int64) int64 {
	if cap == nil || *cap < 0 {
		return 0
	}
	return *cap
}

func capLabel(cap *int64) string {
	if cap == nil || *cap <= 0 {
		return "sin límite"
	}
	return fmt.Sprintf("%d", *cap)
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func encryptPlainKey(ctx context.Context, record *models.APIKey, creating bool) error {
	in := form.Extra[apiKeyInput](ctx)
	plain := strings.TrimSpace(in.PlainKey)
	if record.Platform == "custom" && (record.BaseURL == nil || strings.TrimSpace(*record.BaseURL) == "") {
		return fmt.Errorf("la plataforma custom necesita Base URL, p. ej. http://127.0.0.1:8080/v1")
	}
	if plain != "" && record.Platform == "cloudflare" && !strings.Contains(plain, ":") {
		return fmt.Errorf("la key de Cloudflare va como account_id:api_token (Account ID, dos puntos, token de Workers AI)")
	}
	if plain != "" && record.Platform == "google" {
		for _, c := range plain {
			if c < 0x20 || c > 0x7e {
				return fmt.Errorf("la key de Google trae un carácter no ASCII (¿se pegó truncada con …?)")
			}
		}
	}
	if plain == "" {
		if creating || record.EncryptedKey == "" {
			return fmt.Errorf("la API key es obligatoria")
		}
		return nil // edit keeping the stored key
	}
	encrypted, iv, tag, err := freellmdb.EncryptSecret(plain)
	if err != nil {
		return err
	}
	record.EncryptedKey, record.IV, record.AuthTag = encrypted, iv, tag
	return nil
}

// Profiles are the original routing profiles: auto:<name> walks
// the profile's chain (profile_models). Names follow the
// original's rules (1-20 chars, letters/digits/-/_ , reserved
// names refused); the default/builtin profile cannot be renamed
// or deleted. routing_strategy is the original's enum and now
// scores the chain (internal/llmapi/routing.go, PROYECTO.md §26):
// priority = manual order demoted by live failure penalties, the
// presets = the original's bandit formula over measured stats.
// include/exclude keywords filter candidates at routing time.
func Profiles() *Resource[models.Profile] {
	return panels.NewResource[models.Profile]().
		Slug("profiles").
		NavigationLabel("Perfiles").
		ModelLabel("perfil").PluralModelLabel("perfiles").
		NavigationIcon(schema.IconUsers).
		NavigationSort(4).
		Policy(Policy[models.Profile]{
			ViewAny: allowAny,
			Create:  allowAny,
			Update:  allowRecord[models.Profile],
			Delete:  allowRecord[models.Profile],
		}).
		Form(func(p *models.Profile) *form.Form {
			return form.New(
				form.NewTextInput(&p.Name).Label("Nombre").Required().MaxLength(20).
					HelperText("Se usa como auto:<nombre> en /v1 y el playground. Letras, dígitos, - y _. Reservados: auto, smart, fast, cheap, budget, intelligence, speed, active, default."),
				form.NewTextInput(&p.Emoji).Label("Emoji").MaxLength(4),
				form.NewTextInput(&p.Color).Label("Color"),
				form.NewToggle(&p.IsFavorite).Label("Favorito"),
				form.NewTextInput(&p.SortOrder).Label("Orden").Integer(),
				form.NewToggle(&p.AutoIncludeNewModels).Label("Incluir modelos nuevos"),
				form.NewTextInput(&p.RoutingStrategy).Label("Estrategia de enrutado").
					HelperText("priority (orden manual), balanced, smartest, fastest o reliable (scoring del original sobre fiabilidad/velocidad/inteligencia medidas); vacío = priority."),
				form.NewTextInput(&p.IncludeKeywords).Label("Palabras clave a incluir").HelperText("Separadas por comas; si hay alguna, solo rutean modelos cuyo id contenga una (sin distinguir mayúsculas)."),
				form.NewTextInput(&p.ExcludeKeywords).Label("Palabras clave a excluir").HelperText("Separadas por comas; los modelos cuyo id contenga una nunca rutean en este perfil."),
			)
		}).
		CreateRecordFunc(func(ctx context.Context, record *models.Profile) (*models.Profile, error) {
			if err := normalizeProfileRouting(record); err != nil {
				return nil, err
			}
			if err := validateProfileName(ctx, record.Name, 0); err != nil {
				return nil, err
			}
			if record.Color == "" {
				record.Color = "#6366f1"
			}
			res, err := db.From(ctx).ExecContext(ctx, `
				INSERT INTO profiles (name, emoji, color, type, is_favorite, sort_order, auto_include_new_models, routing_strategy, include_keywords, exclude_keywords)
				VALUES (?, ?, ?, 'custom', ?, ?, ?, ?, ?, ?)`,
				record.Name, record.Emoji, record.Color, boolToInt(record.IsFavorite),
				record.SortOrder, boolToInt(record.AutoIncludeNewModels),
				record.RoutingStrategy, record.IncludeKeywords, record.ExcludeKeywords)
			if err != nil {
				return nil, err
			}
			record.ID, _ = res.LastInsertId()
			// A new profile starts as a copy of the auto chain, like
			// the original's create (without source); trim/reorder it
			// in Modelos de perfil.
			_, err = db.From(ctx).ExecContext(ctx, `
				INSERT INTO profile_models (profile_id, model_db_id, priority, enabled, disabled_by_retirement)
				SELECT ?, model_db_id, priority, enabled, disabled_by_retirement
				FROM fallback_config ORDER BY priority ASC`, record.ID)
			return record, err
		}).
		SaveRecordFunc(func(ctx context.Context, record *models.Profile, values db.Values) error {
			applyProfileValues(record, values)
			if err := normalizeProfileRouting(record); err != nil {
				return err
			}
			var currentType, currentName string
			err := db.From(ctx).QueryRowContext(ctx,
				"SELECT type, name FROM profiles WHERE id = ?", record.ID).Scan(&currentType, &currentName)
			if err != nil {
				return err
			}
			if (currentType == "default" || currentType == "builtin") && record.Name != currentName {
				return fmt.Errorf("el perfil por defecto no se puede renombrar")
			}
			if err := validateProfileName(ctx, record.Name, record.ID); err != nil {
				return err
			}
			_, err = db.From(ctx).ExecContext(ctx, `
				UPDATE profiles SET name = ?, emoji = ?, color = ?, is_favorite = ?,
					sort_order = ?, auto_include_new_models = ?, routing_strategy = ?,
					include_keywords = ?, exclude_keywords = ?
				WHERE id = ?`,
				record.Name, record.Emoji, record.Color, boolToInt(record.IsFavorite),
				record.SortOrder, boolToInt(record.AutoIncludeNewModels),
				record.RoutingStrategy, record.IncludeKeywords, record.ExcludeKeywords, record.ID)
			return err
		}).
		Table(func(p *models.Profile) *table.Table {
			return table.New(
				table.NewTextColumn(&p.ID).Label("ID"),
				table.NewTextColumn(&p.Emoji).Label(""),
				table.NewTextColumn(&p.Name).Label("Perfil").Sortable().Searchable(),
				table.NewComputedTextColumn("auto_id", func(_ context.Context, record *models.Profile) string {
					return "auto:" + record.Name
				}).Label("Modelo en la API"),
				table.NewTextColumn(&p.Type).Label("Tipo"),
				table.NewTextColumn(&p.RoutingStrategy).Label("Estrategia"),
				table.NewTextColumn(&p.SortOrder).Label("Orden").Sortable(),
			).Description("Crea perfiles y úsalos como auto:<nombre>. La cadena de cada perfil se edita en Modelos de perfil; un perfil nuevo nace como copia del orden auto.").
				// Pagination window: Halogen does not expose OnEachSide;
				// SimplePaginate = prev/next + first link, no number run.
				SimplePaginate().ExtremePaginationLinks()
		}).
		RecordActions(
			action.NewEditAction(),
			action.NewDeleteAction(),
		)
}

// normalizeProfileRouting validates/normalizes the strategy enum
// and keyword rules (original caps: 20 keywords, 40 chars each;
// stored normalized, comma-joined, lowercased; empty = NULL).
func normalizeProfileRouting(record *models.Profile) error {
	strategy := ""
	if record.RoutingStrategy != nil {
		strategy = strings.ToLower(strings.TrimSpace(*record.RoutingStrategy))
	}
	if !llmapi.ValidRoutingStrategy(strategy) {
		return fmt.Errorf("estrategia no válida: usa priority, balanced, smartest, fastest o reliable (o déjala vacía)")
	}
	if strategy == "" {
		record.RoutingStrategy = nil
	} else {
		record.RoutingStrategy = &strategy
	}
	for _, field := range []**string{&record.IncludeKeywords, &record.ExcludeKeywords} {
		value := ""
		if *field != nil {
			value = **field
		}
		words := llmapi.ParseKeywords(value)
		if len(words) > 20 {
			return fmt.Errorf("máximo 20 keywords por regla")
		}
		for _, word := range words {
			if len([]rune(word)) > 40 {
				return fmt.Errorf("cada keyword puede tener hasta 40 caracteres")
			}
		}
		if len(words) == 0 {
			*field = nil
		} else {
			joined := strings.Join(words, ", ")
			*field = &joined
		}
	}
	return nil
}

var reservedProfileNames = map[string]bool{
	"auto": true, "smart": true, "fast": true, "cheap": true, "budget": true,
	"intelligence": true, "speed": true, "active": true, "default": true,
}

func validateProfileName(ctx context.Context, name string, exceptID int64) error {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 20 {
		return fmt.Errorf("el nombre del perfil va de 1 a 20 caracteres")
	}
	for _, c := range name {
		ok := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_'
		if !ok {
			return fmt.Errorf("solo letras, dígitos, guion y guion bajo en el nombre del perfil")
		}
	}
	if reservedProfileNames[strings.ToLower(name)] {
		return fmt.Errorf("ese nombre de perfil está reservado")
	}
	var dup int64
	err := db.From(ctx).QueryRowContext(ctx,
		"SELECT COUNT(*) FROM profiles WHERE LOWER(name) = LOWER(?) AND id != ?", name, exceptID).Scan(&dup)
	if err != nil {
		return err
	}
	if dup > 0 {
		return fmt.Errorf("ya existe un perfil con ese nombre")
	}
	return nil
}

// ProfileModels assigns models to profiles with order: the chain
// auto:<profile> walks. Profile/model are numeric ids (see the ID
// columns in Perfiles and Modelos); names resolve in the table.
func ProfileModels() *Resource[models.ProfileModel] {
	return panels.NewResource[models.ProfileModel]().
		Slug("profile-models").
		NavigationLabel("Modelos de perfil").
		ModelLabel("modelo de perfil").PluralModelLabel("modelos de perfil").
		NavigationIcon(schema.IconListOrdered).
		NavigationSort(6).
		Policy(Policy[models.ProfileModel]{
			ViewAny: allowAny,
			Create:  allowAny,
			Update:  allowRecord[models.ProfileModel],
			Delete:  allowRecord[models.ProfileModel],
		}).
		Form(func(pm *models.ProfileModel) *form.Form {
			return form.New(
				form.NewSelect(&pm.ProfileID).Label("Perfil").Required().Searchable().
					SearchResultsFunc(profileSearchResults).OptionLabelsFunc(profileOptionLabels),
				form.NewSelect(&pm.ModelDBID).Label("Modelo").Required().Searchable().
					SearchResultsFunc(modelSearchResults).OptionLabelsFunc(modelOptionLabels),
				form.NewTextInput(&pm.Priority).Label("Prioridad").Integer().
					HelperText("Menor = se prueba antes dentro del perfil."),
				form.NewToggle(&pm.Enabled).Label("Habilitado").Default(true),
			)
		}).
		Table(func(pm *models.ProfileModel) *table.Table {
			return table.New(
				table.NewComputedTextColumn("profile_name", func(ctx context.Context, record *models.ProfileModel) string {
					var name string
					if err := db.From(ctx).QueryRowContext(ctx,
						"SELECT name FROM profiles WHERE id = ?", record.ProfileID).Scan(&name); err != nil {
						return fmt.Sprintf("#%d", record.ProfileID)
					}
					return name
				}).Label("Perfil"),
				table.NewTextColumn(&pm.Priority).Label("Prioridad").Sortable(),
				table.NewComputedTextColumn("model_name", func(ctx context.Context, record *models.ProfileModel) string {
					var name, platform string
					err := db.From(ctx).QueryRowContext(ctx,
						"SELECT display_name, platform FROM models WHERE id = ?", record.ModelDBID).
						Scan(&name, &platform)
					if err != nil {
						return fmt.Sprintf("#%d", record.ModelDBID)
					}
					return platformicons.CellHTML(platform, name+" · "+platform)
				}).Label("Modelo").HTML(),
				table.NewToggleColumn(&pm.Enabled).Label("Habilitado"),
			).DefaultSort(&pm.Priority, table.SortDirectionAsc).
				Description("La cadena de cada perfil en orden de prioridad. Sube/baja con las acciones de fila; auto:<perfil> la recorre tal cual.").
				// Pagination window: Halogen does not expose OnEachSide;
				// SimplePaginate = prev/next + first link, no number run.
				SimplePaginate().ExtremePaginationLinks()
		}).
		RecordActions(
			action.NewRecordAction[models.ProfileModel, models.User, struct{}](MoveProfileModelUp{}),
			action.NewRecordAction[models.ProfileModel, models.User, struct{}](MoveProfileModelDown{}),
			action.NewRecordAction[models.ProfileModel, models.User, struct{}](ToggleProfileModel{}),
			action.NewEditAction(),
			action.NewDeleteAction(),
		)
}

// Fallback is the auto routing order, editable: up/down swaps
// priority with the neighbour, toggle flips enabled. Changes hit
// routing immediately (the engine reads fallback_config per
// request). The model name resolves from the catalog for display.
func Fallback() *Resource[models.FallbackEntry] {
	return panels.NewResource[models.FallbackEntry]().
		Slug("fallback").
		NavigationLabel("Orden auto").
		ModelLabel("entrada del orden auto").PluralModelLabel("orden auto").
		NavigationIcon(schema.IconRoute).
		NavigationSort(5).
		Policy(Policy[models.FallbackEntry]{
			ViewAny: allowAny,
			Create:  denyAny,
			Update:  allowRecord[models.FallbackEntry],
			Delete:  denyRecord[models.FallbackEntry],
		}).
		Form(func(f *models.FallbackEntry) *form.Form {
			return form.New(
				form.NewTextInput(&f.Priority).Label("Prioridad").Integer().
					HelperText("Menor = se prueba antes en auto. También puedes usar Subir/Bajar en la tabla."),
				form.NewTextInput(&f.ModelDBID).Label("Modelo (id)").Disabled(),
				form.NewToggle(&f.Enabled).Label("Habilitado en auto"),
			)
		}).
		Table(func(f *models.FallbackEntry) *table.Table {
			return table.New(
				table.NewTextColumn(&f.Priority).Label("Prioridad").Sortable(),
				table.NewComputedTextColumn("model_name", func(ctx context.Context, record *models.FallbackEntry) string {
					var name, platform string
					err := db.From(ctx).QueryRowContext(ctx,
						"SELECT display_name, platform FROM models WHERE id = ?", record.ModelDBID).
						Scan(&name, &platform)
					if err != nil {
						return fmt.Sprintf("#%d", record.ModelDBID)
					}
					return platformicons.CellHTML(platform, name+" · "+platform)
				}).Label("Modelo").HTML(),
				table.NewToggleColumn(&f.Enabled).Label("Habilitado"),
			).DefaultSort(&f.Priority, table.SortDirectionAsc).
				Description("El orden que recorre auto (tus favoritos ★ van primero). Subir/Bajar y el toggle se aplican al instante.").
				// Pagination window: Halogen does not expose OnEachSide;
				// SimplePaginate = prev/next + first link, no number run.
				SimplePaginate().ExtremePaginationLinks()
		}).
		RecordActions(
			action.NewRecordAction[models.FallbackEntry, models.User, struct{}](MoveFallbackUp{}),
			action.NewRecordAction[models.FallbackEntry, models.User, struct{}](MoveFallbackDown{}),
			action.NewRecordAction[models.FallbackEntry, models.User, struct{}](ToggleFallback{}),
			action.NewEditAction(),
		)
}
