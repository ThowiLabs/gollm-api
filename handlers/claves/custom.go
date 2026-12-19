package claves

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"go.laravel.com/db"
	"go.laravel.com/web"

	"app/internal/freellmdb"
	"app/internal/llmapi"
)

// Providers custom editables (§43): cada clave custom es un
// provider distinto. Su nombre visible vive en api_keys.group_label
// (columna del esquema original, sin tocar la igualdad BD); si está
// vacío se usa el host de la URL base (numes.ai, no «Custom OpenAI
// provider») y en último caso la etiqueta. «Verificar modelos»
// hace GET {base_url}/models con la clave guardada, cruza los ids
// reales con el catálogo conocido (contexto/límites de deepseek y
// demás) y permite importar los seleccionados como modelos
// platform='custom' con key_id de esa clave y endpoint_scope =
// URL base, enrutables en auto por el pool de esa clave.

// groupLabelStored: nombre visible del provider custom en
// group_label; vacío = NULL (se muestra el host).
func groupLabelStored(in keyInput) any {
	if name := strings.TrimSpace(in.GroupLabel); name != "" {
		return name
	}
	return nil
}

func customProviderName(k keyRow) string {
	if name := strings.TrimSpace(k.GroupLabel); name != "" {
		return name
	}
	if u, err := url.Parse(strings.TrimSpace(k.BaseURL)); err == nil && u.Host != "" {
		return u.Host
	}
	if label := strings.TrimSpace(k.Label); label != "" {
		return label
	}
	return "Custom"
}

// isFreeModelID detecta patrones free en el nombre del modelo:
// :free, -free, _free, /free, free-, free/, (free), " free".
func isFreeModelID(id string) bool {
	lower := strings.ToLower(strings.TrimSpace(id))
	for _, pat := range []string{":free", "-free", "_free", "/free", "(free)", " free"} {
		if strings.Contains(lower, pat) {
			return true
		}
	}
	return strings.HasPrefix(lower, "free-") || strings.HasPrefix(lower, "free/") || lower == "free"
}

type upstreamModel struct {
	ID            string `json:"id"`
	ContextLength int64  `json:"context_length"`
}

// fetchUpstreamModels lista los modelos reales del endpoint
// OpenAI-compat: GET {base}/models con Bearer. Es metadato, no
// gasta cuota de generación.
func fetchUpstreamModels(ctx context.Context, base, plain string) ([]upstreamModel, error) {
	base = strings.TrimSuffix(strings.TrimSpace(base), "/")
	if base == "" {
		return nil, fmt.Errorf("este provider custom no tiene URL base")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/models", nil)
	if err != nil {
		return nil, err
	}
	if plain != "" {
		req.Header.Set("Authorization", "Bearer "+plain)
	}
	req.Header.Set("Accept", "application/json")
	client := &http.Client{Timeout: 20 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("no se pudo contactar %s: %w", base, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("el provider respondió %d al listar modelos", resp.StatusCode)
	}
	var payload struct {
		Data []upstreamModel `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("respuesta de /models no válida: %w", err)
	}
	out := payload.Data[:0]
	seen := map[string]bool{}
	for _, m := range payload.Data {
		m.ID = strings.TrimSpace(m.ID)
		if m.ID == "" || seen[m.ID] {
			continue
		}
		seen[m.ID] = true
		out = append(out, m)
	}
	return out, nil
}

type knownModel struct {
	ModelID       string
	DisplayName   string
	SizeLabel     string
	Rank          int64
	SpeedRank     int64
	RPM, RPD      int64
	TPM, TPD      int64
	ContextWindow int64
	Vision, Tools bool
}

// matchKnown cruza un id real con el catálogo conocido: igualdad
// exacta, mismo sufijo tras '/' (deepseek/deepseek-v4-flash contra
// deepseek-v4-flash) o contención; gana el de mayor contexto.
func matchKnown(catalog []knownModel, id string) *knownModel {
	lower := strings.ToLower(id)
	suffix := lower
	if i := strings.LastIndex(lower, "/"); i >= 0 {
		suffix = lower[i+1:]
	}
	var best *knownModel
	bestScore := 0
	for i := range catalog {
		cand := strings.ToLower(catalog[i].ModelID)
		candSuffix := cand
		if j := strings.LastIndex(cand, "/"); j >= 0 {
			candSuffix = cand[j+1:]
		}
		score := 0
		switch {
		case cand == lower:
			score = 3
		case candSuffix == suffix:
			score = 2
		case strings.Contains(cand, suffix) || strings.Contains(lower, candSuffix):
			score = 1
		}
		if score == 0 {
			continue
		}
		if score > bestScore || (score == bestScore && best != nil && catalog[i].ContextWindow > best.ContextWindow) {
			best = &catalog[i]
			bestScore = score
		}
	}
	return best
}

// providerDisplayName: nombre visible del provider de la clave
// (custom editable u host; plataforma normal, su nombre).
func providerDisplayName(k keyRow) string {
	if k.Platform == "custom" {
		return customProviderName(k)
	}
	return platformName(k.Platform)
}

// discoveryTarget resuelve base URL y Bearer para GET /models de
// cualquier provider: la base_url de la clave manda; si no, la de
// la plataforma registrada. Cloudflare guarda account_id:token y
// su base es plantilla {account}. Solo listado de modelos: no
// gasta cuota de chat.
func discoveryTarget(k keyRow, plain string) (base, bearer string, err error) {
	base = strings.TrimSuffix(strings.TrimSpace(k.BaseURL), "/")
	bearer = plain
	if base == "" {
		platform, ok := llmapi.Platforms[k.Platform]
		if !ok || platform.BaseURL == "" {
			return "", "", fmt.Errorf("esta plataforma no tiene endpoint de modelos conocido; Revisar modelos es para providers de chat y custom")
		}
		base = strings.TrimSuffix(platform.BaseURL, "/")
	}
	if strings.Contains(base, "{account}") {
		account, token, found := strings.Cut(plain, ":")
		if !found || account == "" || token == "" {
			return "", "", fmt.Errorf("la clave de Cloudflare debe ser account_id:api_token")
		}
		base = strings.Replace(base, "{account}", account, 1)
		bearer = token
	}
	return base, bearer, nil
}

func loadCustomKey(r *web.Request) (keyRow, string, *web.Response) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return keyRow{}, "", jsonError(http.StatusBadRequest, "id no válido.")
	}
	var k keyRow
	var enabled int64
	err = db.From(r).QueryRowContext(r, `
		SELECT id, platform, COALESCE(label,''), COALESCE(group_label,''),
			encrypted_key, iv, auth_tag, COALESCE(status,'unknown'), enabled, COALESCE(base_url,'')
		FROM api_keys WHERE id = ?`, id).
		Scan(&k.ID, &k.Platform, &k.Label, &k.GroupLabel, &k.encrypted, &k.iv, &k.tag, &k.Status, &enabled, &k.BaseURL)
	if err == sql.ErrNoRows {
		return keyRow{}, "", jsonError(http.StatusNotFound, "Esa clave ya no existe.")
	}
	if err != nil {
		return keyRow{}, "", web.Fail(err)
	}
	k.Enabled = enabled == 1
	plain, err := freellmdb.DecryptSecret(k.encrypted, k.iv, k.tag)
	if err != nil {
		return keyRow{}, "", jsonError(http.StatusBadRequest, "La clave no descifra con la clave de cifrado actual.")
	}
	return k, plain, nil
}

// DiscoverModels: POST /claves-api/keys/{id}/modelos — lista los
// modelos reales del provider custom cruzados con el catálogo.
func DiscoverModels(r *web.Request) *web.Response {
	if denied := requireUser(r); denied != nil {
		return denied
	}
	k, plain, denied := loadCustomKey(r)
	if denied != nil {
		return denied
	}
	base, bearer, err := discoveryTarget(k, plain)
	if err != nil {
		return jsonError(http.StatusBadRequest, err.Error())
	}
	upstream, err := fetchUpstreamModels(r, base, bearer)
	if err != nil {
		return jsonError(http.StatusBadGateway, err.Error())
	}
	rows, err := db.From(r).QueryContext(r, `
		SELECT model_id, display_name, COALESCE(size_label,''), intelligence_rank, speed_rank,
			COALESCE(rpm_limit,0), COALESCE(rpd_limit,0), COALESCE(tpm_limit,0), COALESCE(tpd_limit,0),
			COALESCE(context_window,0), supports_vision, supports_tools
		FROM models WHERE enabled = 1`)
	if err != nil {
		return web.Fail(err)
	}
	defer rows.Close()
	var catalog []knownModel
	for rows.Next() {
		var m knownModel
		var vision, tools int
		if err := rows.Scan(&m.ModelID, &m.DisplayName, &m.SizeLabel, &m.Rank, &m.SpeedRank,
			&m.RPM, &m.RPD, &m.TPM, &m.TPD, &m.ContextWindow, &vision, &tools); err != nil {
			return web.Fail(err)
		}
		m.Vision, m.Tools = vision == 1, tools == 1
		catalog = append(catalog, m)
	}
	imported := map[string]bool{}
	importedQuery := "SELECT model_id FROM models WHERE platform = ? AND endpoint_scope = ''"
	importedArgs := []any{k.Platform}
	if k.Platform == "custom" {
		importedQuery = "SELECT model_id FROM models WHERE platform = 'custom' AND key_id = ?"
		importedArgs = []any{k.ID}
	}
	irows, err := db.From(r).QueryContext(r, importedQuery, importedArgs...)
	if err == nil {
		for irows.Next() {
			var mid string
			if err := irows.Scan(&mid); err == nil {
				imported[mid] = true
			}
		}
		irows.Close()
	}
	type discovered struct {
		ID            string `json:"id"`
		DisplayName   string `json:"displayName"`
		Known         bool   `json:"known"`
		Free          bool   `json:"free"`
		KnownAs       string `json:"knownAs,omitempty"`
		ContextWindow int64  `json:"contextWindow"`
		RPM           int64  `json:"rpm"`
		RPD           int64  `json:"rpd"`
		TPM           int64  `json:"tpm"`
		TPD           int64  `json:"tpd"`
		Vision        bool   `json:"vision"`
		Tools         bool   `json:"tools"`
		Imported      bool   `json:"imported"`
	}
	out := make([]discovered, 0, len(upstream))
	for _, up := range upstream {
		d := discovered{ID: up.ID, DisplayName: up.ID, ContextWindow: up.ContextLength, Tools: true, Imported: imported[up.ID], Free: isFreeModelID(up.ID)}
		if known := matchKnown(catalog, up.ID); known != nil {
			d.Known = true
			d.KnownAs = known.ModelID
			d.DisplayName = known.DisplayName
			if d.ContextWindow == 0 {
				d.ContextWindow = known.ContextWindow
			}
			d.RPM, d.RPD, d.TPM, d.TPD = known.RPM, known.RPD, known.TPM, known.TPD
			d.Vision, d.Tools = known.Vision, known.Tools
		}
		out = append(out, d)
	}
	return web.JSON(map[string]any{"ok": true, "provider": providerDisplayName(k), "models": out})
}

type importModel struct {
	ID            string `json:"id"`
	DisplayName   string `json:"displayName"`
	ContextWindow int64  `json:"contextWindow"`
	RPM           int64  `json:"rpm"`
	RPD           int64  `json:"rpd"`
	TPM           int64  `json:"tpm"`
	TPD           int64  `json:"tpd"`
	Vision        bool   `json:"vision"`
	Tools         bool   `json:"tools"`
}

// ImportModels: POST /claves-api/keys/{id}/modelos/importar —
// inserta los seleccionados como modelos del provider custom,
// enrutables en auto (fallback + perfiles). Idempotente por
// (custom, model_id, endpoint_scope=URL base).
func ImportModels(r *web.Request) *web.Response {
	if denied := requireUser(r); denied != nil {
		return denied
	}
	k, _, denied := loadCustomKey(r)
	if denied != nil {
		return denied
	}
	var payload struct {
		Models []importModel `json:"models"`
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil || json.Unmarshal(raw, &payload) != nil || len(payload.Models) == 0 {
		return jsonError(http.StatusBadRequest, "Selecciona al menos un modelo.")
	}
	// Custom: el modelo pertenece a ese provider (key_id +
	// endpoint_scope=URL base). Plataforma normal: fila de
	// catálogo compartida (sin key_id, scope vacío), enrutable
	// con cualquier key sana de la plataforma.
	scope := ""
	var keyID any
	sizeLabel := ""
	if k.Platform == "custom" {
		scope = strings.TrimSuffix(strings.TrimSpace(k.BaseURL), "/")
		keyID = k.ID
		sizeLabel = "Custom"
	}
	inserted, updated := 0, 0
	for _, m := range payload.Models {
		m.ID = strings.TrimSpace(m.ID)
		if m.ID == "" {
			continue
		}
		name := strings.TrimSpace(m.DisplayName)
		if name == "" {
			name = m.ID
		}
		vision, tools := 0, 0
		if m.Vision {
			vision = 1
		}
		if m.Tools {
			tools = 1
		}
		var existingID int64
		err := db.From(r).QueryRowContext(r,
			"SELECT id FROM models WHERE platform = ? AND model_id = ? AND endpoint_scope = ?",
			k.Platform, m.ID, scope).Scan(&existingID)
		if err == sql.ErrNoRows {
			res, err := db.From(r).ExecContext(r, `
				INSERT INTO models
					(platform, model_id, display_name, intelligence_rank, speed_rank, size_label,
					 rpm_limit, rpd_limit, tpm_limit, tpd_limit, context_window, enabled,
					 supports_vision, key_id, supports_tools, source, endpoint_scope)
				VALUES (?, ?, ?, 50, 5, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?, 'user', ?)`,
				k.Platform, m.ID, name, sizeLabel, nullIfZero(m.RPM), nullIfZero(m.RPD), nullIfZero(m.TPM), nullIfZero(m.TPD),
				nullIfZero(m.ContextWindow), vision, keyID, tools, scope)
			if err != nil {
				return web.Fail(err)
			}
			existingID, _ = res.LastInsertId()
			inserted++
		} else if err != nil {
			return web.Fail(err)
		} else {
			if _, err := db.From(r).ExecContext(r, `
				UPDATE models SET display_name = ?, context_window = ?, key_id = ?, enabled = 1
				WHERE id = ?`, name, nullIfZero(m.ContextWindow), keyID, existingID); err != nil {
				return web.Fail(err)
			}
			updated++
		}
		var fallbackID int64
		err = db.From(r).QueryRowContext(r,
			"SELECT id FROM fallback_config WHERE model_db_id = ?", existingID).Scan(&fallbackID)
		if err == sql.ErrNoRows {
			if _, err := db.From(r).ExecContext(r, `
				INSERT INTO fallback_config (model_db_id, priority, enabled)
				VALUES (?, (SELECT COALESCE(MAX(priority), 0) + 1 FROM fallback_config), 1)`,
				existingID); err != nil {
				return web.Fail(err)
			}
		} else if err != nil {
			return web.Fail(err)
		}
		if err := llmapi.EnsureModelInProfiles(r, db.From(r), existingID); err != nil {
			return web.Fail(err)
		}
	}
	return web.JSON(map[string]any{"ok": true, "inserted": inserted, "updated": updated, "provider": providerDisplayName(k)})
}

func nullIfZero(v int64) any {
	if v <= 0 {
		return nil
	}
	return v
}
