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

// Models is the seeded catalog. Only Enabled is editable; the rest
// is catalog data.
func Models() *Resource[models.CatalogModel] {
	return panels.NewResource[models.CatalogModel]().
		Slug("models").
		NavigationLabel("Modelos").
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
				form.NewTextInput(&m.ModelID).Label("Model ID").Disabled(),
				form.NewToggle(&m.Enabled).Label("Habilitado"),
			)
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
				table.NewTextColumn(&m.DisplayName).Label("Modelo").Sortable().SearchableBy(&m.DisplayName, &m.Platform, &m.ModelID).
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
				table.NewTextColumn(&m.ModelID).Label("Model ID").Searchable(),
				table.NewTextColumn(&m.ContextWindow).Label("Contexto").Sortable(),
				table.NewTextColumn(&m.RPMLimit).Label("RPM"),
				table.NewTextColumn(&m.RPDLimit).Label("RPD"),
				table.NewToggleColumn(&m.Enabled).Label("Habilitado"),
				table.NewTextColumn(&m.SupportsTools).Label("Tools"),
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
func APIKeys() *Resource[models.APIKey] {
	platformOptions := make([]form.SelectOption, 0, len(llmapi.PlatformNames()))
	for _, name := range llmapi.PlatformNames() {
		label := name
		if p, ok := llmapi.Platforms[name]; ok {
			label = p.Name + " (" + name + ")"
		}
		platformOptions = append(platformOptions, form.Option(name, label))
	}
	return panels.NewResource[models.APIKey]().
		Slug("api-keys").
		NavigationLabel("API Keys").
		NavigationIcon(schema.IconKeyRound).
		NavigationSort(2).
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
				form.NewTextInput(&in.PlainKey).Label("API key").
					Password().RequiredOn(schema.OperationCreate).
					HelperText("Se cifra al guardar (AES-256-GCM, formato del original) y nunca se muestra de vuelta. En edición, déjala vacía para conservar la actual. Google: pega la API key de AI Studio tal cual. Cloudflare: pega account_id:api_token (tu Account ID, dos puntos, y el token de Workers AI). Para un llama.cpp local sin key, pon cualquier texto, p. ej. local."),
				form.NewTextInput(&k.BaseURL).Label("Base URL (custom)").
					HelperText("Obligatoria para la plataforma custom, p. ej. http://127.0.0.1:8080/v1 para tu llama.cpp."),
				form.NewToggle(&k.Enabled).Label("Habilitada").Default(true),
				form.NewTextInput(&k.MonthlyRequestCap).Label("Cap mensual de peticiones").Integer().MinValue(0).
					HelperText("0 = sin cap. Al alcanzarlo, el router salta esta key hasta el mes siguiente (UTC)."),
				form.NewTextInput(&k.MonthlyTokenCap).Label("Cap mensual de tokens").Integer().MinValue(0).
					HelperText("0 = sin cap. Cuenta tokens de peticiones exitosas del mes UTC."),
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
				boolToInt(record.Enabled), record.BaseURL, record.MonthlyRequestCap, record.MonthlyTokenCap)
			if err != nil {
				return nil, err
			}
			record.ID, _ = res.LastInsertId()
			return record, nil
		}).
		SaveRecordFunc(func(ctx context.Context, record *models.APIKey, _ db.Values) error {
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
				record.MonthlyRequestCap, record.MonthlyTokenCap, record.ID)
			return err
		}).
		Table(func(k *models.APIKey) *table.Table {
			return table.New(
				table.NewTextColumn(&k.Platform).Label("Plataforma").Sortable().Searchable(),
				table.NewTextColumn(&k.Label).Label("Etiqueta").Searchable(),
				table.NewComputedTextColumn("masked_key", func(_ context.Context, record *models.APIKey) string {
					plain, err := freellmdb.DecryptSecret(record.EncryptedKey, record.IV, record.AuthTag)
					if err != nil {
						return "(no descifra)"
					}
					return freellmdb.MaskKey(plain)
				}).Label("Key"),
				table.NewTextColumn(&k.Status).Label("Estado"),
				table.NewTextColumn(&k.LastCheckedAt).Label("Probada"),
				table.NewTextColumn(&k.LastHealthError).Label("Error de salud"),
				table.NewTextColumn(&k.MonthlyRequestCap).Label("Cap req/mes"),
				table.NewTextColumn(&k.MonthlyTokenCap).Label("Cap tok/mes"),
				table.NewToggleColumn(&k.Enabled).Label("Habilitada"),
				table.NewTextColumn(&k.BaseURL).Label("Base URL"),
				table.NewTextColumn(&k.CreatedAt).Label("Creada").Sortable(),
			).Filters(table.NewSelectFilter(&k.Platform).Label("Plataforma").Options(platformFilterOptions()...)).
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
// or deleted. routing_strategy is stored as the original's enum
// but gollm-api routing is priority-order only for now (the
// original's balanced/smartest/fastest/reliable scoring is not
// replicated; documented in PROYECTO.md §21).
func Profiles() *Resource[models.Profile] {
	return panels.NewResource[models.Profile]().
		Slug("profiles").
		NavigationLabel("Perfiles").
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
				form.NewTextInput(&p.RoutingStrategy).Label("Estrategia (routing_strategy)").
					HelperText("priority, balanced, smartest, fastest o reliable; vacío hereda. Hoy GoLLM-API rutea siempre por prioridad del perfil."),
				form.NewTextInput(&p.IncludeKeywords).Label("Incluir keywords"),
				form.NewTextInput(&p.ExcludeKeywords).Label("Excluir keywords"),
			)
		}).
		CreateRecordFunc(func(ctx context.Context, record *models.Profile) (*models.Profile, error) {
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
		SaveRecordFunc(func(ctx context.Context, record *models.Profile, _ db.Values) error {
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
				}).Label("Modelo API"),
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
				form.NewTextInput(&pm.ProfileID).Label("Perfil (id)").Integer().Required().
					HelperText("El ID de la tabla Perfiles."),
				form.NewTextInput(&pm.ModelDBID).Label("Modelo (id)").Integer().Required().
					HelperText("El ID de la tabla Modelos."),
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
					return name + " · " + platform
				}).Label("Modelo"),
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
		NavigationLabel("Orden auto (fallback)").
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
					return name + " · " + platform
				}).Label("Modelo"),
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
