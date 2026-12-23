// Package claves is the grouped API-keys page (/claves-api): one
// card per provider platform with healthy/broken counts, a
// drill-down list per platform, and create/edit/delete/probe over
// the same api_keys rows the Halogen resource manages (that
// resource stays registered, without sidebar navigation, as the
// flat CRUD fallback; export/import in Datos is untouched).
//
// Why an own page and not Halogen (PROYECTO.md §41): a Halogen
// resource is a flat record table — it cannot render aggregate
// cards per platform, a drill-down, or a create form with the
// platform preselected from the card. Like Datos/Uso/Playground
// this page is top-level with the shared shell sidebar.
package claves

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"go.laravel.com/auth"
	"go.laravel.com/db"
	"go.laravel.com/web"

	"app/internal/freellmdb"
	"app/internal/llmapi"
	"app/internal/platformicons"
	"app/models"
)

// platformInfo is one provider the keys can belong to: every chat
// platform plus search/decision/specialist-only ones (same
// universe as the Halogen form select), deduplicated, custom last.
type platformInfo struct {
	Platform string `json:"platform"`
	Name     string `json:"name"`
	Kind     string `json:"kind"` // chat|búsqueda|decisión|especialista|custom
	Keyless  bool   `json:"keyless,omitempty"`
}

func platformUniverse() []platformInfo {
	seen := map[string]bool{}
	var out []platformInfo
	add := func(platform, name, kind string, keyless bool) {
		if seen[platform] {
			return
		}
		seen[platform] = true
		out = append(out, platformInfo{platform, name, kind, keyless})
	}
	for _, name := range llmapi.PlatformNames() {
		if name == "custom" {
			continue
		}
		label := name
		if p, ok := llmapi.Platforms[name]; ok {
			label = p.Name
		}
		add(name, label, "chat", false)
	}
	for _, p := range llmapi.SearchPlatforms {
		add(p.Platform, p.Name, "búsqueda", p.Keyless)
	}
	for _, p := range llmapi.DecisionPlatforms {
		add(p.Platform, p.Name, "decisión", p.Keyless)
	}
	for _, p := range llmapi.SpecialistPlatforms {
		add(p.Platform, p.Name, "especialista", p.Keyless)
	}
	add("custom", "Custom (OpenAI-compatible)", "custom", false)
	return out
}

func platformName(platform string) string {
	for _, p := range platformUniverse() {
		if p.Platform == platform {
			return p.Name
		}
	}
	return platform
}

// isKeylessPlatform: providers que funcionan sin cuenta (en
// busqueda, Parallel y Keenable); guardar en blanco activa el
// tier anonimo con el centinela 'no-key' del original.
func isKeylessPlatform(platform string) bool {
	for _, p := range platformUniverse() {
		if p.Platform == platform {
			return p.Keyless
		}
	}
	return false
}

func knownPlatform(platform string) bool {
	for _, p := range platformUniverse() {
		if p.Platform == platform {
			return true
		}
	}
	return false
}

// keyRow is one api_keys row as the page needs it. The clear key
// never leaves the server: only its mask (or the decrypt failure).
type keyRow struct {
	ID                 int64
	Platform           string
	Label              string
	GroupLabel         string
	Status             string
	Enabled            bool
	BaseURL            string
	MonthlyRequestCap  int64
	MonthlyTokenCap    int64
	LastCheckedAt      string
	LastHealthError    string
	CreatedAt          string
	Masked             string
	Decrypts           bool
	encrypted, iv, tag string
}

// classify buckets one key: funciona (healthy, enabled, decrypts),
// sinProbar (enabled, decrypts, never probed — usable, not broken),
// or noFunciona with a short reason.
func classify(k keyRow) (bucket, reason string) {
	switch {
	case !k.Decrypts:
		return "mal", "no descifra"
	case !k.Enabled:
		return "mal", "deshabilitada"
	case k.Status == "invalid":
		return "mal", "inválida"
	case k.Status == "error" && (strings.HasPrefix(k.LastHealthError, "saturado") ||
		k.LastHealthError == "sondeo de salud interrumpido"):
		// Saturación transitoria o sondeo interrumpido (§47):
		// no es una key rota, queda sin confirmar.
		return "sinProbar", "saturado"
	case k.Status == "healthy":
		// Un diagnóstico transitorio conserva el estado sano previo.
		return "bien", ""
	case llmapi.IsTransientHealthError(k.LastHealthError):
		// Timeout/red (también filas legacy en error): no es una
		// key rota ni alerta roja hasta repetirse.
		return "sinProbar", "red inestable"
	case k.Status == "error":
		return "mal", "error"
	default:
		return "sinProbar", "sin probar"
	}
}

type group struct {
	Platform string `json:"platform"`
	Name     string `json:"name"`
	// Provider distingue providers custom distintos (nombre
	// visible); vacío en plataformas normales.
	Provider  string `json:"provider,omitempty"`
	Kind      string `json:"kind"`
	Total     int    `json:"total"`
	Bien      int    `json:"bien"`
	SinProbar int    `json:"sinProbar"`
	Mal       int    `json:"mal"`
	Motivos   string `json:"motivos,omitempty"`
	// EditKey: primera clave del provider custom, para el botón
	// «Editar provider» de la tarjeta (nombre visible/URL/etiqueta).
	EditKey *keyRow `json:"-"`
	// ProviderID/Disabled: interruptor del provider (§52).
	ProviderID string `json:"providerId,omitempty"`
	Disabled   bool   `json:"disabled,omitempty"`
	// IconURL: favicon del provider (descargado en custom,
	// embebido en el resto, inicial generada si no hay).
	IconURL string `json:"-"`
	// Keyless/QuotaLabel: providers de busqueda sin clave
	// (Parallel, Keenable) y cupo free que anuncia el original.
	Keyless    bool   `json:"keyless,omitempty"`
	QuotaLabel string `json:"quotaLabel,omitempty"`
}

// groupKeys aggregates keys per platform. Platforms with keys come
// first (most keys first, then name); empty platforms follow in
// registry order so they do not bury the configured ones — Google
// AI Studio included, with its create button, before any key.
func groupKeys(keys []keyRow, disabled ...map[string]bool) []group {
	byPlatform := map[string]*group{}
	reasons := map[string]map[string]int{}
	var order []string
	ensure := func(platform string) *group {
		if g, ok := byPlatform[platform]; ok {
			return g
		}
		g := &group{Platform: platform, Name: platformName(platform), Kind: "chat"}
		for _, p := range platformUniverse() {
			if p.Platform == platform {
				g.Kind = p.Kind
				g.Keyless = p.Keyless
			}
		}
		if info, ok := llmapi.SearchPlatform(platform); ok {
			g.QuotaLabel = info.QuotaLabel
		}
		byPlatform[platform] = g
		order = append(order, platform)
		return g
	}
	for _, p := range platformUniverse() {
		ensure(p.Platform)
	}
	for _, k := range keys {
		g := ensure(k.Platform)
		if k.Platform == "custom" {
			// Cada provider custom es su propia tarjeta con su
			// nombre visible (group_label u host), no un único
			// «Custom OpenAI provider» genérico.
			name := customProviderName(k)
			key := "custom\x00" + name
			g = byPlatform[key]
			if g == nil {
				g = &group{Platform: "custom", Name: name, Kind: "custom", Provider: name}
				byPlatform[key] = g
				order = append(order, key)
			}
		}
		if g.Provider != "" && g.EditKey == nil {
			k := k
			g.EditKey = &k
		}
		g.Total++
		bucket, reason := classify(k)
		switch bucket {
		case "bien":
			g.Bien++
		case "sinProbar":
			g.SinProbar++
		default:
			g.Mal++
			rkey := k.Platform
			if k.Platform == "custom" {
				rkey = "custom\x00" + g.Provider
			}
			if reasons[rkey] == nil {
				reasons[rkey] = map[string]int{}
			}
			reasons[rkey][reason]++
		}
	}
	var dis map[string]bool
	if len(disabled) > 0 {
		dis = disabled[0]
	}
	for _, g := range byPlatform {
		g.ProviderID = g.Platform
		if g.Provider != "" {
			g.ProviderID = "custom:" + g.Provider
		}
		g.Disabled = dis[g.ProviderID]
	}
	out := make([]group, 0, len(order))
	for _, platform := range order {
		g := byPlatform[platform]
		if len(reasons[platform]) > 0 {
			var parts []string
			for _, reason := range []string{"no descifra", "inválida", "error", "deshabilitada"} {
				if n := reasons[platform][reason]; n > 0 {
					parts = append(parts, fmt.Sprintf("%d %s", n, reason))
				}
			}
			g.Motivos = strings.Join(parts, " · ")
		}
		out = append(out, *g)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if (out[i].Total > 0) != (out[j].Total > 0) {
			return out[i].Total > 0
		}
		if out[i].Total != out[j].Total {
			return out[i].Total > out[j].Total
		}
		return false // registry order otherwise (stable)
	})
	return out
}

func loadKeys(r *web.Request, platform string) ([]keyRow, error) {
	query := `SELECT id, platform, COALESCE(label,''), COALESCE(group_label,''), encrypted_key, iv, auth_tag,
		COALESCE(status,'unknown'), enabled, COALESCE(base_url,''),
		COALESCE(monthly_request_cap,0), COALESCE(monthly_token_cap,0),
		COALESCE(last_checked_at,''), COALESCE(last_health_error,''), COALESCE(created_at,'')
		FROM api_keys`
	var args []any
	if platform != "" {
		query += ` WHERE platform = ?`
		args = append(args, platform)
	}
	query += ` ORDER BY platform, id`
	rows, err := db.From(r).QueryContext(r, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []keyRow
	for rows.Next() {
		var k keyRow
		var enabled int64
		if err := rows.Scan(&k.ID, &k.Platform, &k.Label, &k.GroupLabel, &k.encrypted, &k.iv, &k.tag,
			&k.Status, &enabled, &k.BaseURL, &k.MonthlyRequestCap, &k.MonthlyTokenCap,
			&k.LastCheckedAt, &k.LastHealthError, &k.CreatedAt); err != nil {
			return nil, err
		}
		k.Enabled = enabled != 0
		if plain, err := freellmdb.DecryptSecret(k.encrypted, k.iv, k.tag); err == nil && plain != "" {
			k.Decrypts = true
			k.Masked = freellmdb.MaskKey(plain)
		} else {
			k.Masked = "(no descifra)"
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

func currentUser(r *web.Request) (user *models.User) {
	defer func() {
		if recover() != nil {
			user = nil
		}
	}()
	if !auth.Check(r) {
		return nil
	}
	return auth.User[models.User](r)
}

func jsonError(status int, message string) *web.Response {
	res := web.JSON(map[string]any{"error": map[string]string{"message": message}})
	res.WithStatus(status)
	return res
}

func requireUser(r *web.Request) *web.Response {
	if currentUser(r) == nil {
		return jsonError(http.StatusUnauthorized, "Inicia sesión primero.")
	}
	return nil
}

// Show renders /claves-api (grouped) or /claves-api/{platform}
// (drill-down). ?crear={platform} opens the create form with that
// platform preselected.
func Show(r *web.Request) *web.Response {
	if currentUser(r) == nil {
		return web.Redirect("/login")
	}
	platform := strings.TrimSpace(r.PathValue("platform"))
	crear := strings.TrimSpace(r.URL.Query().Get("crear"))
	provider := strings.TrimSpace(r.URL.Query().Get("provider"))
	if platform != "" && !knownPlatform(platform) {
		// A platform only present in stored keys still drills down.
		keys, err := loadKeys(r, platform)
		if err != nil {
			return web.Fail(err)
		}
		if len(keys) == 0 {
			return web.Redirect("/claves-api")
		}
	}
	keys, err := loadKeys(r, "")
	if err != nil {
		return web.Fail(err)
	}
	token := ""
	if r.HasSession() {
		token = r.Session().Token()
	}
	// no-store: el JS va inline en el HTML y la respuesta no
	// llevaba Cache-Control ni ETag; una pestaña o caché vieja
	// hacía parecer que las correcciones del selector no se
	// aplicaban. Esta página es de sesión: nunca se cachea.
	disabled := map[string]bool{}
	var rawDisabled string
	if err := db.From(r).QueryRowContext(r, "SELECT value FROM settings WHERE key = ?", llmapi.DisabledProvidersSetting).Scan(&rawDisabled); err == nil {
		disabled = llmapi.ParseDisabledProviders(rawDisabled)
	}
	groups := groupKeys(keys, disabled)
	versions := platformicons.Versions(r, db.From(r))
	for i := range groups {
		baseURL := ""
		if groups[i].EditKey != nil {
			baseURL = groups[i].EditKey.BaseURL
		}
		groups[i].IconURL = platformicons.IconURLFor(groups[i].Platform, baseURL, groups[i].Name, versions)
	}
	res := web.HTML(page(token, groups, keys, platform, crear, provider))
	res.WithHeader("Cache-Control", "no-store")
	return res
}

type keyInput struct {
	Platform          string `json:"platform"`
	Label             string `json:"label"`
	GroupLabel        string `json:"groupLabel"`
	PlainKey          string `json:"plainKey"`
	BaseURL           string `json:"baseUrl"`
	Enabled           *bool  `json:"enabled"`
	MonthlyRequestCap *int64 `json:"monthlyRequestCap"`
	MonthlyTokenCap   *int64 `json:"monthlyTokenCap"`
}

func readInput(r *web.Request) (keyInput, error) {
	var in keyInput
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return in, err
	}
	if len(raw) > 0 {
		err = json.Unmarshal(raw, &in)
	}
	return in, err
}

// validateInput mirrors the Halogen form rules (admin/resources.go):
// custom needs base_url, Cloudflare is account_id:token, Google
// keys are printable ASCII, caps optional (empty/negative = 0).
func validateInput(in keyInput, creating bool) error {
	if !knownPlatform(in.Platform) {
		return fmt.Errorf("plataforma no conocida: %s", in.Platform)
	}
	if len([]rune(in.Label)) > 120 {
		return fmt.Errorf("la etiqueta va hasta 120 caracteres")
	}
	if in.Platform == "custom" && strings.TrimSpace(in.BaseURL) == "" {
		return fmt.Errorf("la plataforma custom necesita URL base, p. ej. http://127.0.0.1:8080/v1")
	}
	plain := strings.TrimSpace(in.PlainKey)
	if creating && plain == "" && !isKeylessPlatform(in.Platform) {
		return fmt.Errorf("la clave API es obligatoria")
	}
	if plain != "" && in.Platform == "cloudflare" && !strings.Contains(plain, ":") {
		return fmt.Errorf("la key de Cloudflare va como account_id:api_token (Account ID, dos puntos, token de Workers AI)")
	}
	if plain != "" && in.Platform == "commandcode" && !strings.HasPrefix(plain, "user_") {
		return fmt.Errorf("la clave de CommandCode debe ser la user_... que entrega Studio; usa Conectar CommandCode o pégala tal cual")
	}
	if plain != "" && in.Platform == "google" {
		for _, c := range plain {
			if c < 0x20 || c > 0x7e {
				return fmt.Errorf("la key de Google trae un carácter no ASCII (¿se pegó truncada con …?)")
			}
		}
	}
	return nil
}

func capStored(cap *int64) int64 {
	if cap == nil || *cap < 0 {
		return 0
	}
	return *cap
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// Create inserts one key, encrypted with the original triple.
func Create(r *web.Request) *web.Response {
	if denied := requireUser(r); denied != nil {
		return denied
	}
	in, err := readInput(r)
	if err != nil {
		return jsonError(http.StatusBadRequest, "JSON no válido.")
	}
	in.Platform = strings.TrimSpace(in.Platform)
	if err := validateInput(in, true); err != nil {
		return jsonError(http.StatusBadRequest, err.Error())
	}
	plain := strings.TrimSpace(in.PlainKey)
	if plain == "" && isKeylessPlatform(in.Platform) {
		// Keyless (Parallel, Keenable): guardar en blanco activa
		// el tier anonimo con el centinela del original, sin
		// duplicarlo si ya esta activado.
		plain = "no-key"
		if existing, err := loadKeys(r, in.Platform); err == nil {
			for _, k := range existing {
				if p, err := freellmdb.DecryptSecret(k.encrypted, k.iv, k.tag); err == nil && p == "no-key" {
					return web.JSON(map[string]any{"ok": true, "id": k.ID, "platform": in.Platform, "provider": "", "yaActivado": true})
				}
			}
		}
	}
	encrypted, iv, tag, err := freellmdb.EncryptSecret(plain)
	if err != nil {
		return web.Fail(err)
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	var baseURL any
	if strings.TrimSpace(in.BaseURL) != "" {
		baseURL = strings.TrimSpace(in.BaseURL)
	}
	res, err := db.From(r).ExecContext(r, `
		INSERT INTO api_keys (platform, label, group_label, encrypted_key, iv, auth_tag, status, enabled, base_url, monthly_request_cap, monthly_token_cap)
		VALUES (?, ?, ?, ?, ?, ?, 'unknown', ?, ?, ?, ?)`,
		in.Platform, strings.TrimSpace(in.Label), groupLabelStored(in), encrypted, iv, tag,
		boolInt(enabled), baseURL, capStored(in.MonthlyRequestCap), capStored(in.MonthlyTokenCap))
	if err != nil {
		return web.Fail(err)
	}
	id, _ := res.LastInsertId()
	if in.Platform == "custom" {
		// Favicon del provider en segundo plano: nunca
		// bloquea ni hace fallar el alta.
		platformicons.EnsureAsync(db.From(r), in.BaseURL, false)
	}
	return web.JSON(map[string]any{"ok": true, "id": id, "platform": in.Platform, "provider": providerNameOf(in)})
}

// providerNameOf: nombre visible resultante de un custom.
func providerNameOf(in keyInput) string {
	if in.Platform != "custom" {
		return ""
	}
	return customProviderName(keyRow{GroupLabel: in.GroupLabel, BaseURL: in.BaseURL})
}

// Update edits label/platform/base_url/enabled/caps; an empty
// plainKey keeps the stored key (same rule as the Halogen form).
func Update(r *web.Request) *web.Response {
	if denied := requireUser(r); denied != nil {
		return denied
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return jsonError(http.StatusBadRequest, "id no válido.")
	}
	in, err := readInput(r)
	if err != nil {
		return jsonError(http.StatusBadRequest, "JSON no válido.")
	}
	in.Platform = strings.TrimSpace(in.Platform)
	if err := validateInput(in, false); err != nil {
		return jsonError(http.StatusBadRequest, err.Error())
	}
	var encrypted, iv, tag string
	err = db.From(r).QueryRowContext(r,
		`SELECT encrypted_key, iv, auth_tag FROM api_keys WHERE id = ?`, id).
		Scan(&encrypted, &iv, &tag)
	if err == sql.ErrNoRows {
		return jsonError(http.StatusNotFound, "Esa clave ya no existe.")
	}
	if err != nil {
		return web.Fail(err)
	}
	if plain := strings.TrimSpace(in.PlainKey); plain != "" {
		encrypted, iv, tag, err = freellmdb.EncryptSecret(plain)
		if err != nil {
			return web.Fail(err)
		}
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	var baseURL any
	if strings.TrimSpace(in.BaseURL) != "" {
		baseURL = strings.TrimSpace(in.BaseURL)
	}
	_, err = db.From(r).ExecContext(r, `
		UPDATE api_keys
		SET platform = ?, label = ?, group_label = ?, base_url = ?, enabled = ?,
		    encrypted_key = ?, iv = ?, auth_tag = ?,
		    monthly_request_cap = ?, monthly_token_cap = ?
		WHERE id = ?`,
		in.Platform, strings.TrimSpace(in.Label), groupLabelStored(in), baseURL, boolInt(enabled),
		encrypted, iv, tag, capStored(in.MonthlyRequestCap), capStored(in.MonthlyTokenCap), id)
	if err != nil {
		return web.Fail(err)
	}
	if in.Platform == "custom" {
		// Los modelos importados de este provider llevan
		// endpoint_scope = URL base; si cambió, se mueven con él
		// para no romper el routing (key_id no cambia).
		_, _ = db.From(r).ExecContext(r,
			`UPDATE models SET endpoint_scope = ? WHERE platform = 'custom' AND key_id = ?`,
			strings.TrimSpace(in.BaseURL), id)
		// Editar el provider refresca su favicon; si la
		// descarga falla queda el anterior o la inicial.
		platformicons.EnsureAsync(db.From(r), in.BaseURL, true)
	}
	return web.JSON(map[string]any{"ok": true, "id": id, "platform": in.Platform, "provider": providerNameOf(in)})
}

// Delete removes one key.
func Delete(r *web.Request) *web.Response {
	if denied := requireUser(r); denied != nil {
		return denied
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return jsonError(http.StatusBadRequest, "id no válido.")
	}
	res, err := db.From(r).ExecContext(r, `DELETE FROM api_keys WHERE id = ?`, id)
	if err != nil {
		return web.Fail(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return jsonError(http.StatusNotFound, "Esa clave ya no existe.")
	}
	return web.JSON(map[string]any{"ok": true, "id": id})
}

// Probe runs the existing health check (llmapi.ProbeKey) and
// persists the verdict exactly like the panel's Probar action.
func Probe(r *web.Request) *web.Response {
	if denied := requireUser(r); denied != nil {
		return denied
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return jsonError(http.StatusBadRequest, "id no válido.")
	}
	var key llmapi.Key
	var baseURL sql.NullString
	err = db.From(r).QueryRowContext(r, `
		SELECT id, platform, label, encrypted_key, iv, auth_tag, base_url,
		       COALESCE(status, 'unknown')
		FROM api_keys WHERE id = ?`, id).
		Scan(&key.ID, &key.Platform, &key.Label, &key.EncryptedKey, &key.IV, &key.AuthTag, &baseURL, &key.Status)
	if err == sql.ErrNoRows {
		return jsonError(http.StatusNotFound, "Esa clave ya no existe.")
	}
	if err != nil {
		return web.Fail(err)
	}
	if baseURL.Valid {
		key.BaseURL = &baseURL.String
	}
	verdict := llmapi.DBService().ProbeKey(r, key)
	// Saturación y red/timeout transitorio conservan el estado;
	// solo fallos seguidos o 401/403 degradan a error/invalid.
	effective, err := llmapi.PersistProbeResult(r, db.From(r), key, verdict)
	if err != nil {
		return web.Fail(err)
	}
	message := verdict.Error
	if effective == "error" && verdict.Transient {
		message = "transitorio repetido: la red o el proveedor no responden tras varios intentos; " + message
	}
	return web.JSON(map[string]any{"ok": true, "id": id, "status": effective, "error": message})
}

// ToggleProvider activa/desactiva un provider entero para auto
// (§52): guarda la lista en settings, sin tocar keys ni modelos.
func ToggleProvider(r *web.Request) *web.Response {
	if errRes := requireUser(r); errRes != nil {
		return errRes
	}
	var in struct {
		Provider string `json:"provider"`
		Disabled bool   `json:"disabled"`
	}
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if json.Unmarshal(raw, &in) != nil || strings.TrimSpace(in.Provider) == "" {
		return jsonError(http.StatusBadRequest, "Falta el provider.")
	}
	provider := strings.TrimSpace(in.Provider)
	var current string
	_ = db.From(r).QueryRowContext(r, "SELECT value FROM settings WHERE key = ?", llmapi.DisabledProvidersSetting).Scan(&current)
	disabled := llmapi.ParseDisabledProviders(current)
	if in.Disabled {
		disabled[provider] = true
	} else {
		delete(disabled, provider)
	}
	list := make([]string, 0, len(disabled))
	for id := range disabled {
		list = append(list, id)
	}
	sort.Strings(list)
	enc, _ := json.Marshal(list)
	if _, err := db.From(r).ExecContext(r,
		"INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value",
		llmapi.DisabledProvidersSetting, string(enc)); err != nil {
		return web.Fail(err)
	}
	return web.JSON(map[string]any{"provider": provider, "disabled": in.Disabled})
}
