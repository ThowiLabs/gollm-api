package portability

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"app/internal/freellmdb"
)

// Key export/import replicated from the original routes/keys.ts
// (export 645-758, import/preview/import-selected 1609-1854) plus
// services/custom-endpoint.ts pooling and the chat-model half of
// registerImportedModels. Formats are byte-for-byte the original's;
// tokenharbor is the one gollm-api extension (the original does not
// know that platform, so TOKENHARBOR_KEY only round-trips here).

// Querier is the database surface portability needs; both the
// framework *db.DB and *sql.DB satisfy it.
type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// ExportKey is one decrypted export row.
type ExportKey struct {
	Platform string `json:"platform"`
	Key      string `json:"key"`
	Label    string `json:"label"`
	BaseURL  string `json:"baseUrl,omitempty"`
}

var labelControlRe = regexp.MustCompile("[\r\n\t\x00-\x1f\x7f]+")

// SanitizeLabel mirrors sanitizeLabel: control runs collapse to one
// space, trimmed, bounded to 200.
func SanitizeLabel(label string) string {
	s := strings.TrimSpace(labelControlRe.ReplaceAllString(label, " "))
	r := []rune(s)
	if len(r) > 200 {
		r = r[:200]
	}
	return string(r)
}

func labelForExport(label string) string { return SanitizeLabel(label) }

// IsExportableKey mirrors isExportableKey.
func IsExportableKey(platform, baseURL, key string) bool {
	if platform == "custom" {
		return baseURL != ""
	}
	v := strings.TrimSpace(key)
	return v != "" && v != "no-key"
}

// LoadExportKeys reads api_keys in export order (platform,
// created_at), decrypts, and filters like the original.
func LoadExportKeys(ctx context.Context, q Querier, healthyOnly bool) ([]ExportKey, error) {
	where := ""
	if healthyOnly {
		where = "WHERE status = 'healthy'"
	}
	rows, err := q.QueryContext(ctx, `SELECT platform, label, encrypted_key, iv, auth_tag, base_url FROM api_keys `+where+` ORDER BY platform, created_at ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ExportKey
	for rows.Next() {
		var platform, encrypted, iv, tag string
		var label, baseURL sql.NullString
		if err := rows.Scan(&platform, &label, &encrypted, &iv, &tag, &baseURL); err != nil {
			return nil, err
		}
		key, err := freellmdb.DecryptSecret(encrypted, iv, tag)
		if err != nil {
			key = ""
		}
		ek := ExportKey{Platform: platform, Key: key, Label: label.String, BaseURL: baseURL.String}
		if IsExportableKey(ek.Platform, ek.BaseURL, ek.Key) {
			out = append(out, ek)
		}
	}
	return out, rows.Err()
}

var ErrNoKeysToExport = errors.New("No keys to export")

// RenderExport renders one format exactly like the original.
// format "" means json. Returns body, filename, content type.
func RenderExport(keys []ExportKey, format string, now time.Time) ([]byte, string, string, error) {
	if len(keys) == 0 {
		return nil, "", "", ErrNoKeysToExport
	}
	switch format {
	case "env":
		seen := map[string]int{}
		customIndex := 0
		blocks := make([]string, 0, len(keys))
		for _, k := range keys {
			if k.Platform == "custom" && k.BaseURL != "" {
				customIndex++
				label := labelForExport(k.Label)
				if label == "" {
					label = fmt.Sprintf("custom endpoint %d", customIndex)
				}
				blocks = append(blocks, fmt.Sprintf("# %s\nCUSTOM_%d_BASE_URL=%s\nCUSTOM_%d_KEY=%s", label, customIndex, k.BaseURL, customIndex, k.Key))
				continue
			}
			seen[k.Platform]++
			n := seen[k.Platform]
			envKey := strings.ToUpper(k.Platform) + "_KEY"
			if n > 1 {
				envKey += fmt.Sprintf("_%d", n)
			}
			envKey += "=" + k.Key
			if comment := labelForExport(k.Label); comment != "" {
				blocks = append(blocks, "# "+comment+"\n"+envKey)
			} else {
				blocks = append(blocks, envKey)
			}
		}
		return []byte(strings.Join(blocks, "\n\n") + "\n"), "freellmapi-keys.env", "text/plain; charset=utf-8", nil
	case "csv":
		esc := func(v string) string { return "\"" + strings.ReplaceAll(v, "\"", "\"\"") + "\"" }
		neutralize := func(v string) string {
			if v != "" && strings.ContainsRune("=+-@\t\r", rune(v[0])) {
				return "'" + v
			}
			return v
		}
		lines := []string{"platform,key,label,base_url"}
		for _, k := range keys {
			lines = append(lines, strings.Join([]string{
				esc(k.Platform), esc(k.Key), esc(neutralize(labelForExport(k.Label))), esc(neutralize(k.BaseURL)),
			}, ","))
		}
		return []byte(strings.Join(lines, "\n") + "\n"), "freellmapi-keys.csv", "text/csv; charset=utf-8", nil
	default:
		payload := struct {
			Version    int         `json:"version"`
			ExportedAt string      `json:"exportedAt"`
			Source     string      `json:"source"`
			Keys       []ExportKey `json:"keys"`
		}{
			Version:    1,
			ExportedAt: now.UTC().Format("2006-01-02T15:04:05.000Z"),
			Source:     "freellmapi",
			Keys:       keys,
		}
		body, err := json.Marshal(payload)
		if err != nil {
			return nil, "", "", err
		}
		return body, "freellmapi-keys.json", "application/json; charset=utf-8", nil
	}
}

// NormalizeBaseURL mirrors endpoint-scope normalizeBaseUrl.
func NormalizeBaseURL(raw string) string {
	return strings.TrimRight(strings.TrimSpace(raw), "/")
}

var metadataHosts = map[string]bool{
	"metadata.google.internal": true,
	"metadata.goog":            true,
}

// AssessBaseURL is the import SSRF guard, reduced from the
// original lib/url-guard.ts assessProviderUrl(allowUnresolved):
// http/https only, cloud-metadata and link-local always refused,
// loopback/private allowed (llama.cpp on the LAN is the point of
// custom endpoints), unresolved hostnames allowed. DNS answers are
// checked when they resolve, like the original.
func AssessBaseURL(raw string) (bool, string) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return false, "baseUrl must be a valid URL"
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return false, "only http and https base URLs are allowed"
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if metadataHosts[host] {
		return false, "cloud metadata endpoints are not reachable through custom providers"
	}
	checkIP := func(ip net.IP) (bool, string) {
		if ip == nil {
			return true, ""
		}
		if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
			return false, fmt.Sprintf("resolves to a cloud metadata address (%s)", ip.String())
		}
		s := ip.String()
		if s == "100.100.100.200" || s == "fd00:ec2::254" {
			return false, fmt.Sprintf("resolves to a cloud metadata address (%s)", s)
		}
		return true, ""
	}
	if ip := net.ParseIP(host); ip != nil {
		return checkIP(ip)
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true, ""
	}
	ips, err := net.LookupIP(host)
	if err != nil {
		return true, "" // allowUnresolved
	}
	for _, ip := range ips {
		if ok, reason := checkIP(ip); !ok {
			return false, reason
		}
	}
	return true, ""
}

// ImportError is one per-key failure, original shape.
type ImportError struct {
	Key   string `json:"key"`
	Error string `json:"error"`
}

// ImportResult mirrors the original import responses.
type ImportResult struct {
	Imported         int           `json:"imported"`
	Skipped          []string      `json:"skipped"`
	Errors           []ImportError `json:"errors"`
	Total            int           `json:"total"`
	ModelsRegistered int           `json:"modelsRegistered"`
}

func existingKeyValues(ctx context.Context, q Querier) (map[string]bool, error) {
	rows, err := q.QueryContext(ctx, `SELECT encrypted_key, iv, auth_tag FROM api_keys`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	set := map[string]bool{}
	for rows.Next() {
		var enc, iv, tag string
		if err := rows.Scan(&enc, &iv, &tag); err != nil {
			return nil, err
		}
		if plain, err := freellmdb.DecryptSecret(enc, iv, tag); err == nil {
			set[plain] = true
		}
	}
	return set, rows.Err()
}

// PreviewKey mirrors one original preview entry. KeyValue travels
// back to the authenticated page only, for selection; never log it.
type PreviewKey struct {
	KeyName          string        `json:"keyName"`
	KeyValue         string        `json:"keyValue"`
	DetectedPlatform *string       `json:"detectedPlatform"`
	Prefix           string        `json:"prefix"`
	BaseURL          string        `json:"baseUrl,omitempty"`
	Models           []ParsedModel `json:"models,omitempty"`
	IsDuplicate      bool          `json:"isDuplicate"`
}

// PreviewResult mirrors the original preview response.
type PreviewResult struct {
	Keys       []PreviewKey `json:"keys"`
	Total      int          `json:"total"`
	Skipped    []string     `json:"skipped"`
	Duplicates int          `json:"duplicates"`
}

// PreviewFiles parses uploaded files and marks duplicates against
// the stored keys, like POST /api/keys/preview.
func PreviewFiles(ctx context.Context, q Querier, files []UploadedFile) (PreviewResult, error) {
	existing, err := existingKeyValues(ctx, q)
	if err != nil {
		return PreviewResult{}, err
	}
	result := PreviewResult{Keys: []PreviewKey{}, Skipped: []string{}}
	for _, file := range files {
		parsed, err := ParseUpload(file)
		if err != nil {
			return PreviewResult{}, err
		}
		for _, pk := range parsed.Keys {
			name, value := SplitParsedKey(pk)
			dup := existing[strings.TrimSpace(value)]
			if dup {
				result.Duplicates++
			}
			var platform *string
			if pk.Platform != "" {
				p := pk.Platform
				platform = &p
			}
			result.Keys = append(result.Keys, PreviewKey{
				KeyName: name, KeyValue: value, DetectedPlatform: platform,
				Prefix: pk.Prefix, BaseURL: pk.BaseURL, Models: pk.Models, IsDuplicate: dup,
			})
		}
		result.Skipped = append(result.Skipped, parsed.Skipped...)
	}
	result.Total = len(result.Keys)
	return result, nil
}

// UploadedFile is one import upload.
type UploadedFile struct {
	Name    string
	Content string
}

// UploadError carries an HTTP status like the original's.
type UploadError struct {
	Status  int
	Message string
}

func (e *UploadError) Error() string { return e.Message }

// ParseUpload mirrors parseUpload validation.
func ParseUpload(file UploadedFile) (ParseResult, error) {
	if strings.TrimSpace(file.Content) == "" {
		return ParseResult{}, &UploadError{400, "File contains no data"}
	}
	lower := strings.ToLower(file.Name)
	if strings.HasSuffix(lower, ".json") || strings.HasSuffix(lower, ".jsonc") {
		clean := StripTrailingCommas(StripJSONCComments(file.Content))
		if _, err := parseJSONOrdered(clean); err != nil {
			return ParseResult{}, &UploadError{400, "Invalid JSON format"}
		}
	}
	return ParseKeysFromFile(file.Content, file.Name), nil
}

func insertImportedKey(ctx context.Context, q Querier, platform, keyName, keyValue string) error {
	if platform == "custom" {
		return errors.New("Custom providers must be added with a base URL")
	}
	if !IsPlatform(platform) {
		return fmt.Errorf("Unsupported platform: %s", platform)
	}
	enc, iv, tag, err := freellmdb.EncryptSecret(strings.TrimSpace(keyValue))
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, `
		INSERT INTO api_keys (platform, label, encrypted_key, iv, auth_tag, status, enabled)
		VALUES (?, ?, ?, ?, ?, 'unknown', 1)`, platform, keyName, enc, iv, tag)
	return err
}

type resolvedEndpoint struct {
	keyID     int64
	storedKey string
	created   bool
}

func customEndpointGroup(ctx context.Context, q Querier, baseURL string) (sql.NullString, error) {
	var group sql.NullString
	err := q.QueryRowContext(ctx, `
		SELECT group_label FROM api_keys
		WHERE platform = 'custom' AND base_url = ? AND group_label IS NOT NULL
		ORDER BY id LIMIT 1`, baseURL).Scan(&group)
	if err == sql.ErrNoRows {
		return sql.NullString{}, nil
	}
	return group, err
}

func defaultCustomLabel(baseURL string) string {
	if u, err := url.Parse(baseURL); err == nil && u.Host != "" {
		return u.Host
	}
	return "Custom"
}

// resolveCustomEndpointKey mirrors services/custom-endpoint.ts:
// match on (base_url, secret), placeholder upgrade in place, pool
// inserts for new secrets, label only names a row at creation.
func resolveCustomEndpointKey(ctx context.Context, q Querier, baseURL, providedKey, label string) (resolvedEndpoint, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT id, encrypted_key, iv, auth_tag FROM api_keys
		WHERE platform = 'custom' AND base_url = ? ORDER BY id`, baseURL)
	if err != nil {
		return resolvedEndpoint{}, err
	}
	type stored struct {
		id     int64
		secret *string
	}
	var storedRows []stored
	for rows.Next() {
		var id int64
		var enc, iv, tag string
		if err := rows.Scan(&id, &enc, &iv, &tag); err != nil {
			rows.Close()
			return resolvedEndpoint{}, err
		}
		s := stored{id: id}
		if plain, err := freellmdb.DecryptSecret(enc, iv, tag); err == nil {
			s.secret = &plain
		}
		storedRows = append(storedRows, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return resolvedEndpoint{}, err
	}

	insert := func(secret string) (resolvedEndpoint, error) {
		enc, iv, tag, err := freellmdb.EncryptSecret(secret)
		if err != nil {
			return resolvedEndpoint{}, err
		}
		name := label
		if name == "" {
			name = defaultCustomLabel(baseURL)
		}
		group, err := customEndpointGroup(ctx, q, baseURL)
		if err != nil {
			return resolvedEndpoint{}, err
		}
		res, err := q.ExecContext(ctx, `
			INSERT INTO api_keys (platform, label, encrypted_key, iv, auth_tag, status, enabled, base_url, group_label)
			VALUES ('custom', ?, ?, ?, ?, 'unknown', 1, ?, ?)`, name, enc, iv, tag, baseURL, group)
		if err != nil {
			return resolvedEndpoint{}, err
		}
		id, _ := res.LastInsertId()
		return resolvedEndpoint{keyID: id, storedKey: secret, created: true}, nil
	}
	touch := func(id int64) error {
		_, err := q.ExecContext(ctx, `UPDATE api_keys SET status = 'unknown', enabled = 1 WHERE id = ?`, id)
		return err
	}

	if providedKey == "" {
		if len(storedRows) == 0 {
			return insert("no-key")
		}
		first := storedRows[0]
		if err := touch(first.id); err != nil {
			return resolvedEndpoint{}, err
		}
		secret := "no-key"
		if first.secret != nil {
			secret = *first.secret
		}
		return resolvedEndpoint{keyID: first.id, storedKey: secret}, nil
	}
	for _, s := range storedRows {
		if s.secret != nil && *s.secret == providedKey {
			if err := touch(s.id); err != nil {
				return resolvedEndpoint{}, err
			}
			return resolvedEndpoint{keyID: s.id, storedKey: providedKey}, nil
		}
	}
	if len(storedRows) > 0 {
		allPlaceholder := true
		for _, s := range storedRows {
			if s.secret == nil || *s.secret != "no-key" {
				allPlaceholder = false
				break
			}
		}
		if allPlaceholder {
			enc, iv, tag, err := freellmdb.EncryptSecret(providedKey)
			if err != nil {
				return resolvedEndpoint{}, err
			}
			var labelArg any
			if label != "" {
				labelArg = label
			}
			if _, err := q.ExecContext(ctx, `
				UPDATE api_keys SET label = COALESCE(?, label), encrypted_key = ?, iv = ?, auth_tag = ?,
					status = 'unknown', enabled = 1 WHERE id = ?`, labelArg, enc, iv, tag, storedRows[0].id); err != nil {
				return resolvedEndpoint{}, err
			}
			return resolvedEndpoint{keyID: storedRows[0].id, storedKey: providedKey}, nil
		}
	}
	return insert(providedKey)
}

var tierValue = map[string]int{"Frontier": 4, "Large": 3, "Medium": 2, "Small": 1}

func customModelSeed(ctx context.Context, q Querier) (string, int, int) {
	rows, err := q.QueryContext(ctx, `SELECT size_label, intelligence_rank, speed_rank FROM models WHERE platform != 'custom'`)
	if err != nil {
		return "Medium", 50, 50
	}
	defer rows.Close()
	type rankRow struct {
		size         string
		intel, speed int
	}
	var all []rankRow
	for rows.Next() {
		var r rankRow
		if err := rows.Scan(&r.size, &r.intel, &r.speed); err == nil {
			all = append(all, r)
		}
	}
	if len(all) == 0 {
		return "Medium", 50, 50
	}
	lowerMedian := func(rows []rankRow, rank func(rankRow) int) rankRow {
		sorted := append([]rankRow(nil), rows...)
		sort.SliceStable(sorted, func(i, j int) bool { return rank(sorted[i]) < rank(sorted[j]) })
		return sorted[(len(sorted)-1)/2]
	}
	size := "Medium"
	var tiered []rankRow
	for _, r := range all {
		if _, ok := tierValue[r.size]; ok {
			tiered = append(tiered, r)
		}
	}
	if len(tiered) > 0 {
		size = lowerMedian(tiered, func(r rankRow) int { return tierValue[r.size] }).size
	}
	intel := lowerMedian(all, func(r rankRow) int { return r.intel }).intel
	speed := lowerMedian(all, func(r rankRow) int { return r.speed }).speed
	return size, intel, speed
}

func parseKeywords(value sql.NullString) []string {
	if !value.Valid {
		return nil
	}
	var out []string
	for _, part := range strings.Split(value.String, ",") {
		if p := strings.TrimSpace(strings.ToLower(part)); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func matchesKeywords(modelID string, include, exclude []string) bool {
	lower := strings.ToLower(modelID)
	for _, kw := range exclude {
		if strings.Contains(lower, kw) {
			return false
		}
	}
	if len(include) == 0 {
		return true
	}
	for _, kw := range include {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

// ensureModelInProfiles mirrors profile-models.ts.
func ensureModelInProfiles(ctx context.Context, q Querier, modelDBID int64) error {
	var fbEnabled, fbRetired int
	var modelID string
	err := q.QueryRowContext(ctx, `
		SELECT f.enabled, f.disabled_by_retirement, m.model_id
		FROM fallback_config f JOIN models m ON m.id = f.model_db_id
		WHERE f.model_db_id = ?`, modelDBID).Scan(&fbEnabled, &fbRetired, &modelID)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	rows, err := q.QueryContext(ctx, `
		SELECT id, auto_include_new_models, include_keywords, exclude_keywords
		FROM profiles
		WHERE auto_include_new_models = 1
		   OR (include_keywords IS NOT NULL AND TRIM(include_keywords) != '')
		ORDER BY id ASC`)
	if err != nil {
		return err
	}
	type profile struct {
		id      int64
		include []string
		exclude []string
	}
	var profiles []profile
	for rows.Next() {
		var id int64
		var auto int
		var inc, exc sql.NullString
		if err := rows.Scan(&id, &auto, &inc, &exc); err != nil {
			rows.Close()
			return err
		}
		p := profile{id: id, include: parseKeywords(inc), exclude: parseKeywords(exc)}
		if len(p.include) > 0 || auto == 1 {
			profiles = append(profiles, p)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, p := range profiles {
		if len(p.include) > 0 && !matchesKeywords(modelID, p.include, p.exclude) {
			continue
		}
		var exists int
		if err := q.QueryRowContext(ctx, `SELECT 1 FROM profile_models WHERE profile_id = ? AND model_db_id = ?`, p.id, modelDBID).Scan(&exists); err == nil {
			continue
		}
		var maxPriority int64
		if err := q.QueryRowContext(ctx, `SELECT COALESCE(MAX(priority), 0) FROM profile_models WHERE profile_id = ?`, p.id).Scan(&maxPriority); err != nil {
			return err
		}
		if _, err := q.ExecContext(ctx, `
			INSERT INTO profile_models (profile_id, model_db_id, priority, enabled, disabled_by_retirement)
			VALUES (?, ?, ?, ?, ?)`, p.id, modelDBID, maxPriority+1, fbEnabled, fbRetired); err != nil {
			return err
		}
	}
	return nil
}

// EnsureAllModelsInProfiles mirrors ensureAllModelsInProfiles.
func EnsureAllModelsInProfiles(ctx context.Context, q Querier) error {
	rows, err := q.QueryContext(ctx, `
		SELECT id, auto_include_new_models, include_keywords, exclude_keywords
		FROM profiles
		WHERE auto_include_new_models = 1
		   OR (include_keywords IS NOT NULL AND TRIM(include_keywords) != '')
		ORDER BY id ASC`)
	if err != nil {
		return err
	}
	type profile struct {
		id      int64
		include []string
		exclude []string
	}
	var profiles []profile
	for rows.Next() {
		var id int64
		var auto int
		var inc, exc sql.NullString
		if err := rows.Scan(&id, &auto, &inc, &exc); err != nil {
			rows.Close()
			return err
		}
		p := profile{id: id, include: parseKeywords(inc), exclude: parseKeywords(exc)}
		if len(p.include) > 0 || auto == 1 {
			profiles = append(profiles, p)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, p := range profiles {
		missing, err := q.QueryContext(ctx, `
			SELECT m.id, m.model_id, f.enabled, f.disabled_by_retirement
			FROM fallback_config f
			JOIN models m ON m.id = f.model_db_id
			LEFT JOIN profile_models pm ON pm.profile_id = ? AND pm.model_db_id = m.id
			WHERE pm.id IS NULL
			ORDER BY f.priority, m.id`, p.id)
		if err != nil {
			return err
		}
		type missingRow struct {
			id      int64
			modelID string
			enabled int
			retired int
		}
		var list []missingRow
		for missing.Next() {
			var r missingRow
			if err := missing.Scan(&r.id, &r.modelID, &r.enabled, &r.retired); err != nil {
				missing.Close()
				return err
			}
			if len(p.include) == 0 || matchesKeywords(r.modelID, p.include, p.exclude) {
				list = append(list, r)
			}
		}
		missing.Close()
		if err := missing.Err(); err != nil {
			return err
		}
		var maxPriority int64
		if err := q.QueryRowContext(ctx, `SELECT COALESCE(MAX(priority), 0) FROM profile_models WHERE profile_id = ?`, p.id).Scan(&maxPriority); err != nil {
			return err
		}
		for i, r := range list {
			if _, err := q.ExecContext(ctx, `
				INSERT INTO profile_models (profile_id, model_db_id, priority, enabled, disabled_by_retirement)
				VALUES (?, ?, ?, ?, ?)`, p.id, r.id, maxPriority+int64(i)+1, r.enabled, r.retired); err != nil {
				return err
			}
		}
	}
	return nil
}

var embeddingIDRe = regexp.MustCompile(`(?i)embedding`)

// registerImportedModels registers declared custom models. Chat
// models go through the original's registerCustomChatModels write;
// embedding ids register only when dimensions are already known
// (the original probes the endpoint for new ones — gollm-api
// reports that as a per-model error instead of calling the
// operator's endpoint during an import); media/video ids are
// reported like the original's video case. Documented in §23.
func registerImportedModels(ctx context.Context, q Querier, baseURL string, keyID int64, keyName string, models []ParsedModel, errs *[]ImportError) int {
	registered := 0
	sizeLabel, intel, speed := customModelSeed(ctx, q)
	for _, m := range models {
		if embeddingIDRe.MatchString(m.ID) {
			var dims sql.NullInt64
			err := q.QueryRowContext(ctx, `SELECT dimensions FROM embedding_models WHERE platform = 'custom' AND model_id = ?`, m.ID).Scan(&dims)
			if err != nil || !dims.Valid {
				*errs = append(*errs, ImportError{Key: keyName + ": " + m.ID, Error: "embedding model needs a dimension probe; register it from the embeddings surface first, then re-import"})
				continue
			}
			if _, err := q.ExecContext(ctx, `
				UPDATE embedding_models SET key_id = ?, enabled = 1 WHERE platform = 'custom' AND model_id = ?`, keyID, m.ID); err != nil {
				*errs = append(*errs, ImportError{Key: keyName + ": " + m.ID, Error: err.Error()})
				continue
			}
			registered++
			continue
		}
		// Explicit registration lifts a previous deletion tombstone.
		_, _ = q.ExecContext(ctx, `DELETE FROM custom_model_tombstones WHERE endpoint_scope = ? AND model_id = ?`, baseURL, m.ID)
		var boundKey sql.NullInt64
		_ = q.QueryRowContext(ctx, `SELECT key_id FROM models WHERE platform = 'custom' AND model_id = ? AND endpoint_scope = ?`, m.ID, baseURL).Scan(&boundKey)
		bindKey := keyID
		if boundKey.Valid {
			var sameEndpoint int
			if err := q.QueryRowContext(ctx, `SELECT 1 FROM api_keys WHERE id = ? AND platform = 'custom' AND base_url = ?`, boundKey.Int64, baseURL).Scan(&sameEndpoint); err == nil {
				bindKey = boundKey.Int64
			}
		}
		var toolsArg, visionArg any
		if m.SupportsTools != nil {
			if *m.SupportsTools {
				toolsArg = 1
			} else {
				toolsArg = 0
			}
		}
		if m.SupportsVision != nil {
			if *m.SupportsVision {
				visionArg = 1
			} else {
				visionArg = 0
			}
		}
		if _, err := q.ExecContext(ctx, `
			INSERT INTO models
				(platform, model_id, display_name, intelligence_rank, speed_rank, size_label,
				 rpm_limit, rpd_limit, tpm_limit, tpd_limit, monthly_token_budget, context_window, enabled, key_id,
				 supports_tools, supports_vision, source, endpoint_scope)
			VALUES ('custom', ?, ?, ?, ?, ?, NULL, NULL, NULL, NULL, '', NULL, 1, ?,
				 COALESCE(?, 1), COALESCE(?, 0), 'user', ?)
			ON CONFLICT(platform, model_id, endpoint_scope)
			DO UPDATE SET
				key_id = excluded.key_id,
				enabled = 1,
				supports_tools = COALESCE(?, supports_tools),
				supports_vision = COALESCE(?, supports_vision)`,
			m.ID, m.ID, intel, speed, sizeLabel, bindKey, toolsArg, visionArg, baseURL, toolsArg, visionArg); err != nil {
			*errs = append(*errs, ImportError{Key: keyName + ": " + m.ID, Error: err.Error()})
			continue
		}
		var modelRowID int64
		if err := q.QueryRowContext(ctx, `SELECT id FROM models WHERE platform = 'custom' AND model_id = ? AND endpoint_scope = ?`, m.ID, baseURL).Scan(&modelRowID); err != nil {
			*errs = append(*errs, ImportError{Key: keyName + ": " + m.ID, Error: err.Error()})
			continue
		}
		var inChain int
		if err := q.QueryRowContext(ctx, `SELECT 1 FROM fallback_config WHERE model_db_id = ?`, modelRowID).Scan(&inChain); err != nil {
			var maxPriority int64
			_ = q.QueryRowContext(ctx, `SELECT COALESCE(MAX(priority), 0) FROM fallback_config`).Scan(&maxPriority)
			if _, err := q.ExecContext(ctx, `INSERT INTO fallback_config (model_db_id, priority, enabled) VALUES (?, ?, 1)`, modelRowID, maxPriority+1); err != nil {
				*errs = append(*errs, ImportError{Key: keyName + ": " + m.ID, Error: err.Error()})
				continue
			}
		}
		if err := ensureModelInProfiles(ctx, q, modelRowID); err != nil {
			*errs = append(*errs, ImportError{Key: keyName + ": " + m.ID, Error: err.Error()})
			continue
		}
		registered++
	}
	return registered
}

func importCustom(ctx context.Context, q Querier, keyName, keyValue, baseURL string, models []ParsedModel, verdicts map[string]struct {
	allowed bool
	reason  string
}, errs *[]ImportError) (bool, int) {
	normalized := NormalizeBaseURL(baseURL)
	verdict, seen := verdicts[normalized]
	if !seen {
		allowed, reason := AssessBaseURL(normalized)
		verdict = struct {
			allowed bool
			reason  string
		}{allowed, reason}
		verdicts[normalized] = verdict
	}
	if !verdict.allowed {
		*errs = append(*errs, ImportError{Key: keyName, Error: "baseUrl rejected: " + verdict.reason})
		return false, 0
	}
	secret := strings.TrimSpace(keyValue)
	if secret == "no-key" {
		secret = ""
	}
	resolved, err := resolveCustomEndpointKey(ctx, q, normalized, secret, keyName)
	if err != nil {
		*errs = append(*errs, ImportError{Key: keyName, Error: err.Error()})
		return false, 0
	}
	registered := 0
	if len(models) > 0 {
		registered = registerImportedModels(ctx, q, normalized, resolved.keyID, keyName, models, errs)
	}
	return true, registered
}

// ImportFile mirrors POST /api/keys/import (direct, no duplicate
// check for non-custom platforms).
func ImportFile(ctx context.Context, q Querier, file UploadedFile) (ImportResult, error) {
	parsed, err := ParseUpload(file)
	if err != nil {
		return ImportResult{}, err
	}
	result := ImportResult{Skipped: append([]string{}, parsed.Skipped...), Errors: []ImportError{}}
	verdicts := map[string]struct {
		allowed bool
		reason  string
	}{}
	for _, pk := range parsed.Keys {
		keyName, keyValue := SplitParsedKey(pk)
		if pk.Platform == "" || !IsPlatform(pk.Platform) {
			result.Skipped = append(result.Skipped, keyName)
			continue
		}
		if pk.Platform == "custom" {
			if pk.BaseURL == "" {
				result.Skipped = append(result.Skipped, keyName)
				continue
			}
			ok, registered := importCustom(ctx, q, keyName, keyValue, pk.BaseURL, pk.Models, verdicts, &result.Errors)
			if ok {
				result.Imported++
				result.ModelsRegistered += registered
			}
			continue
		}
		if strings.TrimSpace(keyValue) == "" {
			result.Errors = append(result.Errors, ImportError{Key: keyName, Error: "keyValue must be at least 1 character"})
			continue
		}
		if err := insertImportedKey(ctx, q, pk.Platform, keyName, keyValue); err != nil {
			result.Errors = append(result.Errors, ImportError{Key: keyName, Error: err.Error()})
			continue
		}
		result.Imported++
	}
	result.Total = len(parsed.Keys) + len(parsed.Skipped)
	return result, nil
}

// SelectedKey is one import-selected entry (original schema).
type SelectedKey struct {
	KeyName  string        `json:"keyName"`
	KeyValue string        `json:"keyValue"`
	Platform string        `json:"platform"`
	BaseURL  string        `json:"baseUrl"`
	Models   []ParsedModel `json:"models"`
}

// ImportSelected mirrors POST /api/keys/import-selected.
func ImportSelected(ctx context.Context, q Querier, keys []SelectedKey) (ImportResult, error) {
	if len(keys) > 100 {
		return ImportResult{}, &UploadError{400, "keys: Too big: expected array to have <=100 items"}
	}
	existing, err := existingKeyValues(ctx, q)
	if err != nil {
		return ImportResult{}, err
	}
	result := ImportResult{Skipped: []string{}, Errors: []ImportError{}, Total: len(keys)}
	verdicts := map[string]struct {
		allowed bool
		reason  string
	}{}
	for _, key := range keys {
		keyName := strings.TrimSpace(key.KeyName)
		if keyName == "" {
			keyName = key.Platform
		}
		if !IsPlatform(key.Platform) {
			result.Errors = append(result.Errors, ImportError{Key: keyName, Error: "platform: Invalid option"})
			continue
		}
		if len(key.Models) > 200 {
			result.Errors = append(result.Errors, ImportError{Key: keyName, Error: "models: Too big: expected array to have <=200 items"})
			continue
		}
		if key.Platform == "custom" {
			if key.BaseURL == "" {
				result.Errors = append(result.Errors, ImportError{Key: keyName, Error: "Custom providers must be added with a base URL"})
				continue
			}
			ok, registered := importCustom(ctx, q, keyName, key.KeyValue, key.BaseURL, key.Models, verdicts, &result.Errors)
			if ok {
				result.Imported++
				result.ModelsRegistered += registered
			}
			continue
		}
		if strings.TrimSpace(key.KeyValue) == "" {
			result.Errors = append(result.Errors, ImportError{Key: keyName, Error: "keyValue: Too small: expected string to have >=1 characters"})
			continue
		}
		if existing[strings.TrimSpace(key.KeyValue)] {
			result.Errors = append(result.Errors, ImportError{Key: keyName, Error: "Duplicate key — already exists"})
			continue
		}
		if err := insertImportedKey(ctx, q, key.Platform, keyName, key.KeyValue); err != nil {
			result.Errors = append(result.Errors, ImportError{Key: keyName, Error: err.Error()})
			continue
		}
		result.Imported++
		existing[strings.TrimSpace(key.KeyValue)] = true
	}
	return result, nil
}
