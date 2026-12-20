package portability

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"app/internal/freellmdb"
	"app/internal/platformicons"
)

// Declarative config: the original's boot-time config-as-code
// (services/declarative-config.ts, FREEAPI_CONFIG_JSON/PATH). It is
// an import format, so gollm-api applies the same document from the
// Datos page (reauth) and from the env on serve boot: admin (first
// account only), keys, customProviders, models, fallback, routing,
// oidc (validated + stored; no OIDC login yet) and license
// (validated against the catalog service + stored) with the
// original's semantics — see declarative_sections.go for the exact
// deviations. Unknown top-level keys fail the whole apply, like
// the original's .strict() schema; per-entry state problems skip
// with a warning.

type declarativeConfig struct {
	Admin           json.RawMessage `json:"admin"`
	OIDC            json.RawMessage `json:"oidc"`
	License         *string         `json:"license"`
	Keys            []declKey       `json:"keys"`
	CustomProviders []declCustom    `json:"customProviders"`
	Models          []declModel     `json:"models"`
	Fallback        []declFallback  `json:"fallback"`
	Routing         *declRouting    `json:"routing"`
}

type declKey struct {
	Platform string  `json:"platform"`
	Key      *string `json:"key"`
	Label    *string `json:"label"`
	BaseURL  *string `json:"baseUrl"`
	Enabled  *bool   `json:"enabled"`
}

type declCustom struct {
	BaseURL string            `json:"baseUrl"`
	APIKey  *string           `json:"apiKey"`
	Label   *string           `json:"label"`
	Models  []json.RawMessage `json:"models"`
}

type declModel struct {
	Platform           string          `json:"platform"`
	ModelID            string          `json:"modelId"`
	Endpoint           *string         `json:"endpoint"`
	DisplayName        *string         `json:"displayName"`
	IntelligenceRank   *int            `json:"intelligenceRank"`
	SpeedRank          *int            `json:"speedRank"`
	SizeLabel          *string         `json:"sizeLabel"`
	RPMLimit           json.RawMessage `json:"rpmLimit"`
	RPDLimit           json.RawMessage `json:"rpdLimit"`
	TPMLimit           json.RawMessage `json:"tpmLimit"`
	TPDLimit           json.RawMessage `json:"tpdLimit"`
	MonthlyTokenBudget *string         `json:"monthlyTokenBudget"`
	ContextWindow      json.RawMessage `json:"contextWindow"`
	Enabled            *bool           `json:"enabled"`
	SupportsVision     *bool           `json:"supportsVision"`
	SupportsTools      *bool           `json:"supportsTools"`
	FallbackEnabled    *bool           `json:"fallbackEnabled"`
}

type declFallback struct {
	Platform string  `json:"platform"`
	ModelID  string  `json:"modelId"`
	Endpoint *string `json:"endpoint"`
	Priority *int    `json:"priority"`
	Enabled  *bool   `json:"enabled"`
}

type declRouting struct {
	Strategy string `json:"strategy"`
	Weights  *struct {
		Reliability  float64 `json:"reliability"`
		Speed        float64 `json:"speed"`
		Intelligence float64 `json:"intelligence"`
	} `json:"weights"`
	KeySelectionStrategy *string `json:"keySelectionStrategy"`
}

// DeclarativeResult mirrors DeclarativeConfigResult counts.
type DeclarativeResult struct {
	Applied      bool     `json:"applied"`
	Admin        bool     `json:"admin"`
	OIDC         bool     `json:"oidc"`
	License      bool     `json:"license"`
	Keys         int      `json:"keys"`
	CustomModels int      `json:"customModels"`
	Models       int      `json:"models"`
	Fallback     int      `json:"fallback"`
	Routing      bool     `json:"routing"`
	Warnings     []string `json:"warnings"`
	Notes        []string `json:"notes,omitempty"`
}

type entryError struct{ msg string }

func (e *entryError) Error() string { return e.msg }

func setSetting(ctx context.Context, q Querier, key, value string) error {
	_, err := q.ExecContext(ctx, `
		INSERT INTO settings (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

func getSetting(ctx context.Context, q Querier, key string) (string, bool) {
	var value string
	if err := q.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&value); err != nil {
		return "", false
	}
	return value, true
}

// keylessPlatforms: providers the original registers keyless.
// pollinations lost keyless in the original (#573) and warns.
var keylessPlatforms = map[string]bool{}

func declUpsertCustomKey(ctx context.Context, q Querier, baseURL, providedKey, label string, enabled int) (int64, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT id, encrypted_key, iv, auth_tag FROM api_keys
		WHERE platform = 'custom' AND base_url = ? ORDER BY id`, baseURL)
	if err != nil {
		return 0, err
	}
	type stored struct {
		id     int64
		secret *string
	}
	var storedRows []stored
	for rows.Next() {
		var s stored
		var enc, iv, tag string
		if err := rows.Scan(&s.id, &enc, &iv, &tag); err != nil {
			rows.Close()
			return 0, err
		}
		if plain, err := freellmdb.DecryptSecret(enc, iv, tag); err == nil {
			s.secret = &plain
		}
		storedRows = append(storedRows, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	var target *stored
	if providedKey != "" {
		for i := range storedRows {
			if storedRows[i].secret != nil && *storedRows[i].secret == providedKey {
				target = &storedRows[i]
				break
			}
		}
	}
	if target == nil && len(storedRows) > 0 {
		target = &storedRows[0]
	}
	if target != nil && providedKey == "" {
		_, err := q.ExecContext(ctx, `UPDATE api_keys SET label = ?, enabled = ?, status = 'unknown' WHERE id = ?`, label, enabled, target.id)
		return target.id, err
	}
	secret := providedKey
	if secret == "" {
		secret = "no-key"
	}
	enc, iv, tag, err := freellmdb.EncryptSecret(secret)
	if err != nil {
		return 0, err
	}
	if target != nil {
		_, err := q.ExecContext(ctx, `
			UPDATE api_keys SET label = ?, encrypted_key = ?, iv = ?, auth_tag = ?, enabled = ?, status = 'unknown'
			WHERE id = ?`, label, enc, iv, tag, enabled, target.id)
		return target.id, err
	}
	res, err := q.ExecContext(ctx, `
		INSERT INTO api_keys (platform, label, encrypted_key, iv, auth_tag, status, enabled, base_url)
		VALUES ('custom', ?, ?, ?, ?, 'unknown', ?, ?)`, label, enc, iv, tag, enabled, baseURL)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func declUpsertKey(ctx context.Context, q Querier, input declKey) (int64, error) {
	platform := strings.TrimSpace(input.Platform)
	enabled := 1
	if input.Enabled != nil && !*input.Enabled {
		enabled = 0
	}
	isCustom := platform == "custom"
	baseURL := ""
	if input.BaseURL != nil {
		baseURL = NormalizeBaseURL(*input.BaseURL)
	}
	if !isCustom && !IsPlatform(platform) {
		return 0, &entryError{fmt.Sprintf("unknown provider platform: %s", platform)}
	}
	label := ""
	if input.Label != nil {
		label = strings.TrimSpace(*input.Label)
	}
	if label == "" {
		if isCustom {
			label = "Custom"
		} else {
			label = "env"
		}
	}
	keyValue := ""
	if input.Key != nil {
		keyValue = strings.TrimSpace(*input.Key)
	}
	if isCustom {
		if baseURL == "" {
			return 0, fmt.Errorf("baseUrl is required for custom keys")
		}
		id, err := declUpsertCustomKey(ctx, q, baseURL, keyValue, label, enabled)
		if err == nil {
			// Favicon del provider declarado, en segundo
			// plano; no bloquea la aplicación del documento.
			platformicons.EnsureAsync(q, baseURL, false)
		}
		return id, err
	}
	keyToStore := keyValue
	if keyToStore == "" && keylessPlatforms[platform] {
		keyToStore = "no-key"
	}
	if keyToStore == "" {
		return 0, fmt.Errorf("key is required for %s", platform)
	}
	enc, iv, tag, err := freellmdb.EncryptSecret(keyToStore)
	if err != nil {
		return 0, err
	}
	var existingID int64
	err = q.QueryRowContext(ctx, `SELECT id FROM api_keys WHERE platform = ? AND label = ? AND base_url IS NULL LIMIT 1`, platform, label).Scan(&existingID)
	if err == nil {
		_, err := q.ExecContext(ctx, `
			UPDATE api_keys SET encrypted_key = ?, iv = ?, auth_tag = ?, enabled = ?, status = 'unknown'
			WHERE id = ?`, enc, iv, tag, enabled, existingID)
		return existingID, err
	}
	res, err := q.ExecContext(ctx, `
		INSERT INTO api_keys (platform, label, encrypted_key, iv, auth_tag, status, enabled)
		VALUES (?, ?, ?, ?, ?, 'unknown', ?)`, platform, label, enc, iv, tag, enabled)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func ensureFallbackRow(ctx context.Context, q Querier, modelDBID int64, enabled, updateExisting bool) error {
	var exists int
	err := q.QueryRowContext(ctx, `SELECT 1 FROM fallback_config WHERE model_db_id = ?`, modelDBID).Scan(&exists)
	if err == nil {
		if updateExisting {
			enabledInt := 0
			if enabled {
				enabledInt = 1
			}
			_, err := q.ExecContext(ctx, `UPDATE fallback_config SET enabled = ? WHERE model_db_id = ?`, enabledInt, modelDBID)
			return err
		}
		return nil
	}
	var maxPriority int64
	if err := q.QueryRowContext(ctx, `SELECT COALESCE(MAX(priority), 0) FROM fallback_config`).Scan(&maxPriority); err != nil {
		return err
	}
	enabledInt := 0
	if enabled {
		enabledInt = 1
	}
	if _, err := q.ExecContext(ctx, `INSERT INTO fallback_config (model_db_id, priority, enabled) VALUES (?, ?, ?)`, modelDBID, maxPriority+1, enabledInt); err != nil {
		return err
	}
	return ensureModelInProfiles(ctx, q, modelDBID)
}

type declCustomModel struct {
	ModelID            string          `json:"model"`
	DisplayName        *string         `json:"displayName"`
	IntelligenceRank   *int            `json:"intelligenceRank"`
	SpeedRank          *int            `json:"speedRank"`
	SizeLabel          *string         `json:"sizeLabel"`
	MonthlyTokenBudget *string         `json:"monthlyTokenBudget"`
	ContextWindow      json.RawMessage `json:"contextWindow"`
	SupportsVision     *bool           `json:"supportsVision"`
	SupportsTools      *bool           `json:"supportsTools"`
	FallbackEnabled    *bool           `json:"fallbackEnabled"`
}

func nullableIntArg(raw json.RawMessage) any {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var n int64
	if err := json.Unmarshal(raw, &n); err != nil {
		return nil
	}
	return n
}

func declRegisterCustomProvider(ctx context.Context, q Querier, input declCustom) (int, error) {
	baseURL := NormalizeBaseURL(input.BaseURL)
	keyInput := declKey{Platform: "custom", Key: input.APIKey, Label: input.Label, BaseURL: &baseURL}
	enabled := true
	keyInput.Enabled = &enabled
	keyID, err := declUpsertKey(ctx, q, keyInput)
	if err != nil {
		return 0, err
	}
	sizeLabel, intel, speed := customModelSeed(ctx, q)
	registered := 0
	for _, rawEntry := range input.Models {
		var model declCustomModel
		var asString string
		if err := json.Unmarshal(rawEntry, &asString); err == nil {
			model.ModelID = strings.TrimSpace(asString)
		} else if err := json.Unmarshal(rawEntry, &model); err != nil {
			return registered, &entryError{"invalid custom model entry"}
		}
		modelID := strings.TrimSpace(model.ModelID)
		displayName := modelID
		if model.DisplayName != nil && strings.TrimSpace(*model.DisplayName) != "" {
			displayName = strings.TrimSpace(*model.DisplayName)
		}
		intelRank := intel
		if model.IntelligenceRank != nil {
			intelRank = *model.IntelligenceRank
		}
		speedRank := speed
		if model.SpeedRank != nil {
			speedRank = *model.SpeedRank
		}
		size := sizeLabel
		if model.SizeLabel != nil {
			size = *model.SizeLabel
		}
		budget := ""
		if model.MonthlyTokenBudget != nil {
			budget = *model.MonthlyTokenBudget
		}
		vision := 0
		if model.SupportsVision != nil && *model.SupportsVision {
			vision = 1
		}
		tools := 0
		if model.SupportsTools != nil && *model.SupportsTools {
			tools = 1
		}
		if _, err := q.ExecContext(ctx, `
			INSERT INTO models
				(platform, model_id, display_name, intelligence_rank, speed_rank, size_label,
				 rpm_limit, rpd_limit, tpm_limit, tpd_limit, monthly_token_budget, context_window,
				 enabled, supports_vision, supports_tools, key_id, source, endpoint_scope)
			VALUES ('custom', ?, ?, ?, ?, ?, NULL, NULL, NULL, NULL, ?, ?, 1, ?, ?, ?, 'user', ?)
			ON CONFLICT(platform, model_id, endpoint_scope)
			DO UPDATE SET
				display_name = excluded.display_name,
				intelligence_rank = excluded.intelligence_rank,
				speed_rank = excluded.speed_rank,
				size_label = excluded.size_label,
				monthly_token_budget = excluded.monthly_token_budget,
				context_window = excluded.context_window,
				supports_vision = excluded.supports_vision,
				supports_tools = excluded.supports_tools,
				key_id = excluded.key_id,
				enabled = 1`,
			modelID, displayName, intelRank, speedRank, size, budget, nullableIntArg(model.ContextWindow),
			vision, tools, keyID, baseURL); err != nil {
			return registered, err
		}
		var rowID int64
		if err := q.QueryRowContext(ctx, `SELECT id FROM models WHERE platform = 'custom' AND model_id = ? AND endpoint_scope = ?`, modelID, baseURL).Scan(&rowID); err != nil {
			return registered, err
		}
		fallbackEnabled := model.FallbackEnabled == nil || *model.FallbackEnabled
		if err := ensureFallbackRow(ctx, q, rowID, fallbackEnabled, true); err != nil {
			return registered, err
		}
		registered++
	}
	return registered, nil
}

func endpointHandle(scope string) string {
	withoutScheme := scope
	if idx := strings.Index(scope, "://"); idx != -1 {
		withoutScheme = scope[idx+3:]
	}
	var b strings.Builder
	lastDash := false
	for _, c := range strings.ToLower(withoutScheme) {
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '.' {
			b.WriteRune(c)
			lastDash = false
		} else if !lastDash {
			b.WriteByte('-')
			lastDash = true
		}
	}
	slug := strings.Trim(b.String(), "-.")
	if slug == "" {
		return "endpoint"
	}
	return slug
}

type declaredModelRow struct {
	id            int64
	platform      string
	modelID       string
	keyID         sql.NullInt64
	source        string
	endpointScope string
}

func resolveDeclaredModel(ctx context.Context, q Querier, platform, modelID string, endpoint *string) (*declaredModelRow, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, platform, model_id, key_id, source, endpoint_scope FROM models WHERE platform = ? AND model_id = ? ORDER BY id`, platform, modelID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var found []declaredModelRow
	for rows.Next() {
		var r declaredModelRow
		if err := rows.Scan(&r.id, &r.platform, &r.modelID, &r.keyID, &r.source, &r.endpointScope); err != nil {
			return nil, err
		}
		found = append(found, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if endpoint != nil && *endpoint != "" {
		var named []declaredModelRow
		for _, r := range found {
			if r.endpointScope != "" && endpointHandle(*endpoint) == endpointHandle(r.endpointScope) {
				named = append(named, r)
			}
		}
		if len(named) == 1 {
			return &named[0], nil
		}
		if len(named) == 0 {
			known := ""
			if len(found) > 0 {
				scopes := make([]string, len(found))
				for i, r := range found {
					scopes[i] = r.endpointScope
					if scopes[i] == "" {
						scopes[i] = "(none)"
					}
				}
				known = " (known: " + strings.Join(scopes, ", ") + ")"
			}
			return nil, &entryError{fmt.Sprintf("%s/%s: no custom endpoint matching '%s' serves this model%s. A \"models\" entry edits a model that already exists — register it under \"customProviders\" first.", platform, modelID, *endpoint, known)}
		}
		return nil, &entryError{fmt.Sprintf("%s/%s: endpoint '%s' matches more than one endpoint", platform, modelID, *endpoint)}
	}
	if len(found) > 1 {
		scopes := make([]string, len(found))
		for i, r := range found {
			scopes[i] = r.endpointScope
			if scopes[i] == "" {
				scopes[i] = "(none)"
			}
		}
		return nil, &entryError{fmt.Sprintf("%s/%s exists on more than one endpoint — add an \"endpoint\" to say which one (%s)", platform, modelID, strings.Join(scopes, ", "))}
	}
	if len(found) == 0 {
		return nil, nil
	}
	return &found[0], nil
}

func declUpsertModel(ctx context.Context, q Querier, input declModel) error {
	platform := strings.TrimSpace(input.Platform)
	modelID := strings.TrimSpace(input.ModelID)
	_, _ = q.ExecContext(ctx, `DELETE FROM catalog_model_tombstones WHERE kind = 'chat' AND platform = ? AND model_id = ?`, platform, modelID)
	existing, err := resolveDeclaredModel(ctx, q, platform, modelID, input.Endpoint)
	if err != nil {
		return err
	}
	if existing == nil {
		displayName := modelID
		if input.DisplayName != nil {
			displayName = *input.DisplayName
		}
		intel, speed := 50, 50
		if input.IntelligenceRank != nil {
			intel = *input.IntelligenceRank
		}
		if input.SpeedRank != nil {
			speed = *input.SpeedRank
		}
		size := "User"
		if input.SizeLabel != nil {
			size = *input.SizeLabel
		}
		budget := ""
		if input.MonthlyTokenBudget != nil {
			budget = *input.MonthlyTokenBudget
		}
		enabled := 1
		if input.Enabled != nil && !*input.Enabled {
			enabled = 0
		}
		vision, tools := 0, 0
		if input.SupportsVision != nil && *input.SupportsVision {
			vision = 1
		}
		if input.SupportsTools != nil && *input.SupportsTools {
			tools = 1
		}
		if _, err := q.ExecContext(ctx, `
			INSERT INTO models
				(platform, model_id, display_name, intelligence_rank, speed_rank, size_label,
				 rpm_limit, rpd_limit, tpm_limit, tpd_limit, monthly_token_budget, context_window,
				 enabled, supports_vision, supports_tools, source)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'user')`,
			platform, modelID, displayName, intel, speed, size,
			nullableIntArg(input.RPMLimit), nullableIntArg(input.RPDLimit),
			nullableIntArg(input.TPMLimit), nullableIntArg(input.TPDLimit),
			budget, nullableIntArg(input.ContextWindow), enabled, vision, tools); err != nil {
			return err
		}
		var createdID int64
		if err := q.QueryRowContext(ctx, `SELECT id FROM models WHERE platform = ? AND model_id = ?`, platform, modelID).Scan(&createdID); err != nil {
			return err
		}
		fallbackEnabled := input.Enabled == nil || *input.Enabled
		if input.FallbackEnabled != nil {
			fallbackEnabled = *input.FallbackEnabled
		}
		return ensureFallbackRow(ctx, q, createdID, fallbackEnabled, true)
	}
	type assignment struct {
		column string
		value  any
	}
	var assignments []assignment
	patch := map[string]any{}
	add := func(field, column string, value any, present bool) {
		if present {
			assignments = append(assignments, assignment{column, value})
			patch[field] = value
		}
	}
	if input.DisplayName != nil {
		add("displayName", "display_name", *input.DisplayName, true)
	}
	if input.IntelligenceRank != nil {
		add("intelligenceRank", "intelligence_rank", *input.IntelligenceRank, true)
	}
	if input.SpeedRank != nil {
		add("speedRank", "speed_rank", *input.SpeedRank, true)
	}
	if input.SizeLabel != nil {
		add("sizeLabel", "size_label", *input.SizeLabel, true)
	}
	add("rpmLimit", "rpm_limit", nullableIntArg(input.RPMLimit), len(input.RPMLimit) > 0)
	add("rpdLimit", "rpd_limit", nullableIntArg(input.RPDLimit), len(input.RPDLimit) > 0)
	add("tpmLimit", "tpm_limit", nullableIntArg(input.TPMLimit), len(input.TPMLimit) > 0)
	add("tpdLimit", "tpd_limit", nullableIntArg(input.TPDLimit), len(input.TPDLimit) > 0)
	if input.MonthlyTokenBudget != nil {
		add("monthlyTokenBudget", "monthly_token_budget", *input.MonthlyTokenBudget, true)
	}
	add("contextWindow", "context_window", nullableIntArg(input.ContextWindow), len(input.ContextWindow) > 0)
	if input.SupportsVision != nil {
		v := 0
		if *input.SupportsVision {
			v = 1
		}
		add("supportsVision", "supports_vision", v, true)
	}
	if input.SupportsTools != nil {
		v := 0
		if *input.SupportsTools {
			v = 1
		}
		add("supportsTools", "supports_tools", v, true)
	}
	if input.Enabled != nil {
		v := 0
		if *input.Enabled {
			v = 1
		}
		assignments = append(assignments, assignment{"enabled", v})
	}
	if len(assignments) > 0 {
		sets := make([]string, len(assignments))
		args := make([]any, 0, len(assignments)+1)
		for i, a := range assignments {
			sets[i] = a.column + " = ?"
			args = append(args, a.value)
		}
		args = append(args, existing.id)
		if _, err := q.ExecContext(ctx, `UPDATE models SET `+strings.Join(sets, ", ")+` WHERE id = ?`, args...); err != nil {
			return err
		}
	}
	if existing.source == "catalog" && len(patch) > 0 {
		if err := upsertModelOverrides(ctx, q, platform, modelID, patch); err != nil {
			return err
		}
	}
	fallbackEnabled := input.Enabled == nil || *input.Enabled
	if input.FallbackEnabled != nil {
		fallbackEnabled = *input.FallbackEnabled
	}
	return ensureFallbackRow(ctx, q, existing.id, fallbackEnabled, input.FallbackEnabled != nil)
}

// upsertModelOverrides merges a patch into model_overrides like
// model-state.ts (baseline bookkeeping simplified: the patch is
// stored as declared; catalog apply re-applies it).
func upsertModelOverrides(ctx context.Context, q Querier, platform, modelID string, patch map[string]any) error {
	var raw string
	merged := map[string]any{}
	if err := q.QueryRowContext(ctx, `SELECT overrides_json FROM model_overrides WHERE platform = ? AND model_id = ?`, platform, modelID).Scan(&raw); err == nil {
		_ = json.Unmarshal([]byte(raw), &merged)
	}
	for k, v := range patch {
		merged[k] = v
	}
	encoded, err := json.Marshal(merged)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, `
		INSERT INTO model_overrides (platform, model_id, overrides_json, updated_at)
		VALUES (?, ?, ?, datetime('now'))
		ON CONFLICT(platform, model_id) DO UPDATE SET overrides_json = excluded.overrides_json, updated_at = excluded.updated_at`,
		platform, modelID, string(encoded))
	return err
}

var routingStrategies = map[string]bool{
	"priority": true, "balanced": true, "smartest": true, "fastest": true,
	"reliable": true, "custom": true, "decision": true,
}

// ApplyDeclarativeConfig applies one declarative document.
func ApplyDeclarativeConfig(ctx context.Context, q Querier, raw []byte) (DeclarativeResult, error) {
	result := DeclarativeResult{Applied: true, Warnings: []string{}}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return result, fmt.Errorf("invalid declarative config: %s", err.Error())
	}
	allowed := map[string]bool{
		"admin": true, "oidc": true, "license": true, "keys": true,
		"customProviders": true, "models": true, "fallback": true, "routing": true,
	}
	for key := range top {
		if !allowed[key] {
			return result, fmt.Errorf("invalid declarative config: : Unrecognized key: %q", key)
		}
	}
	var config declarativeConfig
	if err := json.Unmarshal(raw, &config); err != nil {
		return result, fmt.Errorf("invalid declarative config: %s", err.Error())
	}
	for i, key := range config.Keys {
		if strings.TrimSpace(key.Platform) == "custom" && (key.BaseURL == nil || strings.TrimSpace(*key.BaseURL) == "") {
			return result, fmt.Errorf("invalid declarative config: keys.%d.baseUrl: baseUrl is required for custom keys", i)
		}
	}
	if config.Routing != nil && !routingStrategies[config.Routing.Strategy] {
		return result, fmt.Errorf("invalid declarative config: routing.strategy: Invalid option")
	}
	// Schema errors fail the whole apply before any write, like
	// the original's zod parse.
	var admin *declAdmin
	if len(config.Admin) > 0 {
		parsed, err := validateDeclAdmin(config.Admin)
		if err != nil {
			return result, err
		}
		admin = &parsed
	}
	var oidc *declOIDC
	if len(config.OIDC) > 0 {
		parsed, err := validateDeclOIDC(config.OIDC)
		if err != nil {
			return result, err
		}
		oidc = &parsed
	}
	if config.License != nil && len(strings.TrimSpace(*config.License)) < 8 {
		return result, fmt.Errorf("invalid declarative config: license: Too small: expected string to have >=8 characters")
	}
	warn := func(w string) { result.Warnings = append(result.Warnings, w) }
	if admin != nil {
		created, err := applyDeclAdmin(ctx, q, *admin, warn)
		if err != nil {
			return result, err
		}
		result.Admin = created
	}
	applyEntry := func(where string, fn func() error) bool {
		if err := fn(); err != nil {
			if ee, ok := err.(*entryError); ok {
				warn(fmt.Sprintf("%s: %s; entry skipped", where, ee.msg))
				return false
			}
			warn(fmt.Sprintf("%s: %s; entry skipped", where, err.Error()))
			return false
		}
		return true
	}
	for i, key := range config.Keys {
		platform := strings.TrimSpace(key.Platform)
		keyValue := ""
		if key.Key != nil {
			keyValue = strings.TrimSpace(*key.Key)
		}
		if platform != "custom" && keyValue == "" && IsPlatform(platform) && !keylessPlatforms[platform] {
			hint := fmt.Sprintf("%s requires an API key — add \"key\" to this entry or remove it", platform)
			if platform == "pollinations" {
				hint = "pollinations now requires an API key — get one at enter.pollinations.ai"
			}
			warn(hint + "; entry skipped")
			continue
		}
		key := key
		if applyEntry(fmt.Sprintf("keys[%d]", i), func() error {
			_, err := declUpsertKey(ctx, q, key)
			return err
		}) {
			result.Keys++
		}
	}
	for i, provider := range config.CustomProviders {
		provider := provider
		applyEntry(fmt.Sprintf("customProviders[%d]", i), func() error {
			n, err := declRegisterCustomProvider(ctx, q, provider)
			result.CustomModels += n
			return err
		})
	}
	for i, model := range config.Models {
		model := model
		if applyEntry(fmt.Sprintf("models[%d]", i), func() error {
			return declUpsertModel(ctx, q, model)
		}) {
			result.Models++
		}
	}
	for i, entry := range config.Fallback {
		entry := entry
		index := i
		applyEntry(fmt.Sprintf("fallback[%d]", i), func() error {
			row, err := resolveDeclaredModel(ctx, q, strings.TrimSpace(entry.Platform), strings.TrimSpace(entry.ModelID), entry.Endpoint)
			if err != nil {
				return err
			}
			if row == nil {
				return nil
			}
			enabled := entry.Enabled == nil || *entry.Enabled
			if err := ensureFallbackRow(ctx, q, row.id, enabled, true); err != nil {
				return err
			}
			priority := index + 1
			if entry.Priority != nil {
				priority = *entry.Priority
			}
			enabledInt := 0
			if enabled {
				enabledInt = 1
			}
			if _, err := q.ExecContext(ctx, `UPDATE fallback_config SET priority = ?, enabled = ? WHERE model_db_id = ?`, priority, enabledInt, row.id); err != nil {
				return err
			}
			result.Fallback++
			return nil
		})
	}
	if config.Routing != nil {
		if config.Routing.Weights != nil {
			w := config.Routing.Weights
			if w.Reliability+w.Speed+w.Intelligence <= 0 {
				return result, fmt.Errorf("invalid declarative config: routing.weights: weights must not all be zero")
			}
			encoded, _ := json.Marshal(map[string]float64{
				"reliability": w.Reliability, "speed": w.Speed, "intelligence": w.Intelligence,
			})
			if err := setSetting(ctx, q, "routing_custom_weights", string(encoded)); err != nil {
				return result, err
			}
		}
		if err := setSetting(ctx, q, "routing_strategy", config.Routing.Strategy); err != nil {
			return result, err
		}
		if config.Routing.KeySelectionStrategy != nil {
			if err := setSetting(ctx, q, "key_selection_strategy", *config.Routing.KeySelectionStrategy); err != nil {
				return result, err
			}
		}
		result.Routing = true
	}
	if oidc != nil {
		if err := applyDeclOIDC(ctx, q, *oidc); err != nil {
			return result, err
		}
		result.OIDC = true
		result.Notes = append(result.Notes,
			"oidc: configuración validada y almacenada (secreto cifrado); el login OIDC está aparcado en GoLLM-API, así que no habilita acceso todavía")
	}
	if config.License != nil {
		activated, err := applyDeclLicense(ctx, q, *config.License, warn)
		if err != nil {
			return result, err
		}
		result.License = activated
		if activated {
			result.Notes = append(result.Notes,
				"license: activada y almacenada; la próxima sincronización de catálogo usará el tier live (la sync sigue siendo manual desde Datos)")
		}
	}
	return result, nil
}
