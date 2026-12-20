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

// upstreamVision: visión según metadatos reales del provider
// (input_modalities / architecture / modality "text+image->text").
// nil = el provider no dice nada; entonces manda el catálogo
// conocido o la familia conocida (llmapi.ModeloConVisionConocida).
func upstreamVision(up upstreamModel) *bool {
	inputs := up.InputModalities
	if up.Architecture != nil && len(inputs) == 0 {
		inputs = up.Architecture.InputModalities
	}
	if len(inputs) > 0 {
		vision := false
		for _, in := range inputs {
			if strings.EqualFold(in, "image") {
				vision = true
			}
		}
		return &vision
	}
	modality := strings.ToLower(up.Modality)
	if up.Architecture != nil && modality == "" {
		modality = strings.ToLower(up.Architecture.Modality)
	}
	if strings.Contains(modality, "image") {
		vision := true
		return &vision
	}
	if strings.Contains(modality, "->") {
		vision := false
		return &vision
	}
	return nil
}

// upstreamFree: precio 0 en cualquiera de las formas que usan
// los providers (prompt/completion, input/output,
// input_usd_per_1m…, o lista de meters de Naga). Así los free
// sin sufijo :free (XKiro cohere/sensenova) salen etiquetados.
func upstreamFree(up upstreamModel) bool {
	if isFreeModelID(up.ID) {
		return true
	}
	if len(up.Pricing) == 0 {
		return false
	}
	var meters []struct {
		Price json.RawMessage `json:"price"`
	}
	if json.Unmarshal(up.Pricing, &meters) == nil && len(meters) > 0 {
		for _, m := range meters {
			if !precioCero(m.Price) {
				return false
			}
		}
		return true
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(up.Pricing, &obj) != nil {
		return false
	}
	seen := false
	for _, key := range []string{"prompt", "completion", "input", "output",
		"input_usd_per_1m", "output_usd_per_1m"} {
		if raw, ok := obj[key]; ok {
			seen = true
			if !precioCero(raw) {
				return false
			}
		}
	}
	return seen
}

func precioCero(raw json.RawMessage) bool {
	s := strings.Trim(strings.TrimSpace(string(raw)), `"`)
	if s == "" || s == "null" {
		return false
	}
	v, err := strconv.ParseFloat(s, 64)
	return err == nil && v == 0
}

type upstreamModel struct {
	ID               string   `json:"id"`
	ContextLength    int64    `json:"context_length"`
	ContextWindow    int64    `json:"context_window"`
	Kinds            []string `json:"kinds"`
	PrimaryOperation string   `json:"primary_operation"`
	Operations       []struct {
		Operation string `json:"operation"`
		Kind      string `json:"kind"`
	} `json:"operations"`
	Availability *struct {
		Status string `json:"status"`
	} `json:"availability"`
	Modality         string   `json:"modality"`
	InputModalities  []string `json:"input_modalities"`
	OutputModalities []string `json:"output_modalities"`
	Architecture     *struct {
		Modality         string   `json:"modality"`
		InputModalities  []string `json:"input_modalities"`
		OutputModalities []string `json:"output_modalities"`
	} `json:"architecture"`
	// Formas del catálogo CommandCode (§57): context/input/free.
	ContextAlt int64           `json:"context"`
	Input      []string        `json:"input"`
	Free       *bool           `json:"free"`
	Embeddings bool            `json:"embeddings"`
	Active     *bool           `json:"active"`
	Pricing    json.RawMessage `json:"pricing"`
	Access     *struct {
		Available *bool  `json:"available"`
		Reason    string `json:"reason"`
	} `json:"access"`
}

// usableChat decide si un modelo del /models real sirve para
// chat de texto (§54): metadatos del provider primero (kinds,
// modalidad, acceso, disponibilidad) y patrón de nombre como
// red de seguridad (TTS/embed/rerank/clasificador fuera).
func usableChat(up upstreamModel) (bool, string) {
	if up.Access != nil && up.Access.Available != nil && !*up.Access.Available {
		reason := strings.TrimSpace(up.Access.Reason)
		if reason == "" {
			reason = "sin acceso"
		}
		return false, "sin acceso en el provider (" + reason + ")"
	}
	if up.Availability != nil {
		switch strings.ToLower(up.Availability.Status) {
		case "out_of_stock", "discontinued", "unavailable", "deprecated":
			return false, "no disponible en el provider (" + up.Availability.Status + ")"
		}
	}
	if up.Active != nil && !*up.Active {
		return false, "inactivo en el provider"
	}
	if len(up.Kinds) > 0 {
		chat := false
		for _, kind := range up.Kinds {
			if strings.EqualFold(kind, "chat") {
				chat = true
			}
		}
		if !chat {
			return false, "no es chat (" + strings.Join(up.Kinds, ", ") + ")"
		}
	}
	modality := strings.ToLower(strings.TrimSpace(up.Modality))
	if modality != "" && modality != "chat" && modality != "text" {
		return false, "modalidad " + modality + ", no chat"
	}
	outputs := up.OutputModalities
	if up.Architecture != nil && len(outputs) == 0 {
		outputs = up.Architecture.OutputModalities
	}
	if len(outputs) > 0 {
		text := false
		for _, out := range outputs {
			if strings.EqualFold(out, "text") {
				text = true
			}
		}
		if !text {
			return false, "salida " + strings.Join(outputs, ", ") + ", no chat"
		}
	}
	if up.Embeddings {
		return false, "embeddings, no chat"
	}
	if reason := llmapi.ModeloNoChat(up.ID); reason != "" {
		return false, reason
	}
	return true, ""
}

// normalizeUpstreamID: Google lista «models/gemini-…» y el
// catálogo guarda «gemini-…»; sin normalizar, todo Google
// parecería ausente y la importación duplicaría filas.
func normalizeUpstreamID(platform, id string) string {
	if platform == "google" {
		return strings.TrimPrefix(id, "models/")
	}
	return id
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
	if strings.Contains(base, "commandcode.ai") {
		// CommandCode lee /models con el UA del CLI (Cloudflare
		// rechaza lecturas solo-key sin él).
		req.Header.Set("User-Agent", "cli")
	}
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
		Usable        bool   `json:"usable"`
		Reason        string `json:"reason,omitempty"`
	}
	out := make([]discovered, 0, len(upstream))
	for _, up := range upstream {
		up.ID = normalizeUpstreamID(k.Platform, up.ID)
		ctxLen := up.ContextLength
		if ctxLen == 0 {
			ctxLen = up.ContextWindow
		}
		if ctxLen == 0 {
			ctxLen = up.ContextAlt
		}
		usable, reason := usableChat(up)
		d := discovered{ID: up.ID, DisplayName: up.ID, ContextWindow: ctxLen, Tools: true, Imported: imported[up.ID], Free: upstreamFree(up) && k.Platform != "ollama", Usable: usable, Reason: reason, Vision: llmapi.ModeloConVisionConocida(up.ID)}
		if known := matchKnown(catalog, up.ID); known != nil {
			d.Known = true
			d.KnownAs = known.ModelID
			d.DisplayName = known.DisplayName
			if d.ContextWindow == 0 {
				d.ContextWindow = known.ContextWindow
			}
			d.RPM, d.RPD, d.TPM, d.TPD = known.RPM, known.RPD, known.TPM, known.TPD
			d.Vision, d.Tools = known.Vision || d.Vision, known.Tools
		}
		if up.Free != nil && *up.Free && k.Platform != "ollama" {
			// Ollama Cloud es de pago aunque un metadato diga
			// free: no preseleccionar como gratis al importar.
			d.Free = true
		}
		for _, in := range up.Input {
			if strings.EqualFold(in, "image") {
				d.Vision = true
			}
		}
		if v := upstreamVision(up); v != nil {
			// El provider manda sobre el catálogo: si dice
			// text+image es visión aunque la fila diga 0.
			d.Vision = *v
		}
		out = append(out, d)
	}
	stale, reactivables, err := auditUpstream(r, k, upstream)
	if err != nil {
		return web.Fail(err)
	}
	return web.JSON(map[string]any{"ok": true, "provider": providerDisplayName(k), "models": out,
		"stale": stale, "reactivables": reactivables})
}

type staleModel struct {
	ID          string `json:"id"`
	DisplayName string `json:"displayName"`
	Reason      string `json:"reason"`
}

// auditUpstream cruza el /models real con el catálogo del
// provider (§54): stale = habilitados que ya no aparecen o no
// son chat usable; reactivables = marcados sin acceso que
// vuelven a aparecer usables.
func auditUpstream(r *web.Request, k keyRow, upstream []upstreamModel) ([]staleModel, []staleModel, error) {
	present := map[string]upstreamModel{}
	for _, up := range upstream {
		up.ID = normalizeUpstreamID(k.Platform, up.ID)
		present[up.ID] = up
	}
	query := "SELECT model_id, display_name, enabled FROM models WHERE platform = ? AND endpoint_scope = ''"
	args := []any{k.Platform}
	if k.Platform == "custom" {
		query = "SELECT model_id, display_name, enabled FROM models WHERE platform = 'custom' AND key_id = ?"
		args = []any{k.ID}
	}
	rows, err := db.From(r).QueryContext(r, query, args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var raw string
	_ = db.From(r).QueryRowContext(r,
		"SELECT value FROM settings WHERE key = ?", llmapi.SinAccesoSetting).Scan(&raw)
	marks := llmapi.ParseSinAcceso(raw)
	stale := []staleModel{}
	reactivables := []staleModel{}
	for rows.Next() {
		var modelID, displayName string
		var enabled int
		if err := rows.Scan(&modelID, &displayName, &enabled); err != nil {
			return nil, nil, err
		}
		up, ok := present[modelID]
		if enabled == 1 {
			if !ok {
				stale = append(stale, staleModel{modelID, displayName, "ya no aparece en /models del provider"})
			} else if usable, reason := usableChat(up); !usable {
				stale = append(stale, staleModel{modelID, displayName, reason})
			}
			continue
		}
		if ok {
			if usable, _ := usableChat(up); usable {
				if mark, marked := marks[llmapi.SinAccesoKey(k.Platform, modelID)]; marked {
					reactivables = append(reactivables, staleModel{modelID, displayName, mark.Reason})
				}
			}
		}
	}
	return stale, reactivables, rows.Err()
}

// clearSinAccesoMark quita la marca de un modelo reactivado.
func clearSinAccesoMark(r *web.Request, platform, modelID string) {
	var raw string
	_ = db.From(r).QueryRowContext(r,
		"SELECT value FROM settings WHERE key = ?", llmapi.SinAccesoSetting).Scan(&raw)
	marks := llmapi.ParseSinAcceso(raw)
	if _, ok := marks[llmapi.SinAccesoKey(platform, modelID)]; !ok {
		return
	}
	delete(marks, llmapi.SinAccesoKey(platform, modelID))
	encoded, err := json.Marshal(marks)
	if err != nil {
		return
	}
	_, _ = db.From(r).ExecContext(r, `
		INSERT INTO settings (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		llmapi.SinAccesoSetting, string(encoded))
}

// LimpiarModels: POST /claves-api/keys/{id}/modelos/limpiar —
// aplica la limpieza propuesta por Revisar modelos: deshabilita
// los no usables/ausentes y reactiva los marcados sin acceso
// que vuelven a aparecer usables. Sin borrar filas.
func LimpiarModels(r *web.Request) *web.Response {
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
	stale, reactivables, err := auditUpstream(r, k, upstream)
	if err != nil {
		return web.Fail(err)
	}
	disabled, reactivated := 0, 0
	for _, m := range stale {
		if _, err := db.From(r).ExecContext(r,
			"UPDATE models SET enabled = 0 WHERE platform = ? AND model_id = ?",
			k.Platform, m.ID); err != nil {
			return web.Fail(err)
		}
		if _, err := db.From(r).ExecContext(r, `
			UPDATE fallback_config SET enabled = 0
			WHERE model_db_id IN (SELECT id FROM models WHERE platform = ? AND model_id = ?)`,
			k.Platform, m.ID); err != nil {
			return web.Fail(err)
		}
		disabled++
	}
	for _, m := range reactivables {
		if _, err := db.From(r).ExecContext(r,
			"UPDATE models SET enabled = 1 WHERE platform = ? AND model_id = ?",
			k.Platform, m.ID); err != nil {
			return web.Fail(err)
		}
		if _, err := db.From(r).ExecContext(r, `
			UPDATE fallback_config SET enabled = 1
			WHERE model_db_id IN (SELECT id FROM models WHERE platform = ? AND model_id = ?)`,
			k.Platform, m.ID); err != nil {
			return web.Fail(err)
		}
		clearSinAccesoMark(r, k.Platform, m.ID)
		reactivated++
	}
	return web.JSON(map[string]any{"ok": true, "provider": providerDisplayName(k),
		"disabled": disabled, "reactivated": reactivated,
		"stale": stale, "reactivables": reactivables})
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
	inserted, updated, skipped := 0, 0, 0
	for _, m := range payload.Models {
		m.ID = normalizeUpstreamID(k.Platform, strings.TrimSpace(m.ID))
		if m.ID == "" {
			continue
		}
		// No-chat (TTS/embed/rerank/clasificador) nunca entra
		// al catálogo de chat por importación (§54).
		if llmapi.ModeloNoChat(m.ID) != "" {
			skipped++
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
			// Reimportar actualiza visión/contexto/límites con
			// los metadatos reales (§55), no solo el nombre.
			if _, err := db.From(r).ExecContext(r, `
				UPDATE models SET display_name = ?,
					context_window = COALESCE(?, context_window),
					supports_vision = ?, supports_tools = ?,
					rpm_limit = COALESCE(?, rpm_limit),
					rpd_limit = COALESCE(?, rpd_limit),
					tpm_limit = COALESCE(?, tpm_limit),
					tpd_limit = COALESCE(?, tpd_limit),
					key_id = ?, enabled = 1
				WHERE id = ?`, name, nullIfZero(m.ContextWindow), vision, tools,
				nullIfZero(m.RPM), nullIfZero(m.RPD), nullIfZero(m.TPM), nullIfZero(m.TPD),
				keyID, existingID); err != nil {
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
		// Importar un marcado sin acceso lo reactiva (§54).
		clearSinAccesoMark(r, k.Platform, m.ID)
	}
	return web.JSON(map[string]any{"ok": true, "inserted": inserted, "updated": updated, "skipped": skipped, "provider": providerDisplayName(k)})
}

func nullIfZero(v int64) any {
	if v <= 0 {
		return nil
	}
	return v
}
