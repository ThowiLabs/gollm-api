package portability

import (
	"bytes"
	"encoding/json"
	"regexp"
	"sort"
	"strings"
)

// Parser replicated from the original lib/key-parser.ts (pinned
// c40b958): same detection, same skipped messages, same folding of
// CUSTOM_<n>_BASE_URL/_KEY/_MODELS env pairs. JSON object order is
// preserved like JSON.parse does.

// ParsedModel is one declared model entry (#382).
type ParsedModel struct {
	ID             string `json:"id"`
	SupportsTools  *bool  `json:"supportsTools,omitempty"`
	SupportsVision *bool  `json:"supportsVision,omitempty"`
}

// ParsedKey is one detected credential. Platform "" means the
// original's null (looks like a key, platform unknown).
type ParsedKey struct {
	RawKey   string        `json:"rawKey"`
	Prefix   string        `json:"prefix"`
	Platform string        `json:"platform"`
	BaseURL  string        `json:"baseUrl,omitempty"`
	Models   []ParsedModel `json:"models,omitempty"`
	Label    string        `json:"label,omitempty"`
}

// ParseResult mirrors the original ParseResult.
type ParseResult struct {
	Keys    []ParsedKey `json:"keys"`
	Skipped []string    `json:"skipped"`
}

type keyPair struct {
	key, value, platform, baseURL, label string
	models                               []ParsedModel
}

func detectPlatform(prefix string) string {
	for _, e := range prefixMap {
		if e.prefix == prefix {
			return e.platform
		}
	}
	return ""
}

func firstPrefixForPlatform(platform string) string {
	for _, e := range prefixMap {
		if e.platform == platform {
			return e.prefix
		}
	}
	return strings.ToUpper(platform) + "_"
}

var exportPrefixRe = regexp.MustCompile(`^export\s+`)

// ParseDotEnv mirrors parseDotEnv: BOM/CRLF normalized, comments and
// blank lines skipped, export prefix stripped, quoted values end at
// the closing quote, unquoted cut at " #", duplicate names last-wins
// keeping first position.
func ParseDotEnv(content string) []keyPair {
	text := strings.TrimPrefix(content, "\ufeff")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	order := []string{}
	values := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = exportPrefixRe.ReplaceAllString(line, "")
		eq := strings.Index(line, "=")
		if eq == -1 {
			continue
		}
		key := strings.TrimSpace(line[:eq])
		value := strings.TrimLeft(line[eq+1:], " \t")
		var quote byte
		if strings.HasPrefix(value, "\"") || strings.HasPrefix(value, "'") {
			quote = value[0]
		}
		closeIdx := -1
		if quote != 0 {
			closeIdx = strings.IndexByte(value[1:], quote)
			if closeIdx != -1 {
				closeIdx++
			}
		}
		if closeIdx != -1 {
			value = value[1:closeIdx]
		} else {
			if ci := strings.Index(value, " #"); ci != -1 {
				value = value[:ci]
			}
			value = strings.TrimRight(value, " \t")
			if quote != 0 && len(value) > 0 {
				value = value[1:]
			}
		}
		if _, seen := values[key]; !seen {
			order = append(order, key)
		}
		values[key] = value
	}
	out := make([]keyPair, 0, len(order))
	for _, k := range order {
		out = append(out, keyPair{key: k, value: values[k]})
	}
	return out
}

// StripJSONCComments mirrors stripJsoncComments (string-aware).
func StripJSONCComments(text string) string {
	var out strings.Builder
	i := 0
	for i < len(text) {
		if text[i] == '"' {
			out.WriteByte('"')
			i++
			for i < len(text) {
				out.WriteByte(text[i])
				if text[i] == '\\' {
					i++
					if i < len(text) {
						out.WriteByte(text[i])
						i++
					}
				} else if text[i] == '"' {
					i++
					break
				} else {
					i++
				}
			}
			continue
		}
		if text[i] == '/' && i+1 < len(text) && text[i+1] == '/' {
			i += 2
			for i < len(text) && text[i] != '\n' {
				i++
			}
			continue
		}
		if text[i] == '/' && i+1 < len(text) && text[i+1] == '*' {
			i += 2
			for i+1 < len(text) && !(text[i] == '*' && text[i+1] == '/') {
				i++
			}
			i += 2
			continue
		}
		out.WriteByte(text[i])
		i++
	}
	return out.String()
}

// StripTrailingCommas mirrors stripTrailingCommas (string-aware).
func StripTrailingCommas(text string) string {
	var out strings.Builder
	i := 0
	for i < len(text) {
		if text[i] == '"' {
			out.WriteByte('"')
			i++
			for i < len(text) {
				out.WriteByte(text[i])
				if text[i] == '\\' {
					i++
					if i < len(text) {
						out.WriteByte(text[i])
						i++
					}
				} else if text[i] == '"' {
					i++
					break
				} else {
					i++
				}
			}
			continue
		}
		if text[i] == ',' {
			j := i + 1
			for j < len(text) && (text[j] == ' ' || text[j] == '\t' || text[j] == '\n' || text[j] == '\r') {
				j++
			}
			if j < len(text) && (text[j] == '}' || text[j] == ']') {
				i++
				continue
			}
		}
		out.WriteByte(text[i])
		i++
	}
	return out.String()
}

// ordered JSON value: object keeps key order like JSON.parse.
type jObj struct {
	keys []string
	vals map[string]any
}

func parseJSONOrdered(content string) (any, error) {
	dec := json.NewDecoder(bytes.NewReader([]byte(content)))
	dec.UseNumber()
	v, err := readJSONValue(dec)
	if err != nil {
		return nil, err
	}
	return v, nil
}

func readJSONValue(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			obj := &jObj{vals: map[string]any{}}
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, err
				}
				key, _ := kt.(string)
				val, err := readJSONValue(dec)
				if err != nil {
					return nil, err
				}
				if _, seen := obj.vals[key]; !seen {
					obj.keys = append(obj.keys, key)
				}
				obj.vals[key] = val
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return obj, nil
		case '[':
			var arr []any
			for dec.More() {
				val, err := readJSONValue(dec)
				if err != nil {
					return nil, err
				}
				arr = append(arr, val)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			if arr == nil {
				arr = []any{}
			}
			return arr, nil
		}
	}
	return tok, nil
}

func parseFlatJSON(content string) []keyPair {
	parsed, err := parseJSONOrdered(content)
	if err != nil {
		return nil
	}
	obj, ok := parsed.(*jObj)
	if !ok {
		return nil
	}
	var out []keyPair
	for _, k := range obj.keys {
		if s, ok := obj.vals[k].(string); ok {
			out = append(out, keyPair{key: k, value: s})
		}
	}
	return out
}

// ParseExportJSON mirrors parseExportJson; nil means not export format.
func ParseExportJSON(content string) *ParseResult {
	parsed, err := parseJSONOrdered(content)
	if err != nil {
		return nil
	}
	obj, ok := parsed.(*jObj)
	if !ok {
		return nil
	}
	rawKeys, present := obj.vals["keys"]
	if !present {
		return nil
	}
	keys, isArr := rawKeys.([]any)
	if !isArr {
		return nil
	}
	if len(keys) == 0 {
		return nil
	}
	first, isObj := keys[0].(*jObj)
	if !isObj {
		return nil
	}
	if _, has := first.vals["platform"]; !has {
		return nil
	}
	if _, has := first.vals["key"]; !has {
		return nil
	}
	result := &ParseResult{Keys: []ParsedKey{}, Skipped: []string{}}
	for _, entry := range keys {
		row, isObj := entry.(*jObj)
		if !isObj {
			continue
		}
		platform, _ := row.vals["platform"].(string)
		keyValue, _ := row.vals["key"].(string)
		label, isStr := row.vals["label"].(string)
		if !isStr {
			label = platform
			if label == "" {
				label = "imported"
			}
		}
		if strings.TrimSpace(keyValue) == "" {
			result.Skipped = append(result.Skipped, label+": empty key value")
			continue
		}
		prefix := ""
		if platform != "" {
			prefix = firstPrefixForPlatform(platform)
		}
		baseURL := ""
		if s, ok := row.vals["baseUrl"].(string); ok {
			baseURL = strings.TrimSpace(s)
		}
		result.Keys = append(result.Keys, ParsedKey{
			RawKey: label + "=" + keyValue, Prefix: prefix, Platform: platform,
			Label: label, BaseURL: baseURL,
		})
	}
	return result
}

func splitCSVLine(line string) []string {
	var fields []string
	var cur strings.Builder
	inQuotes := false
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if inQuotes {
			if ch == '"' {
				if i+1 < len(line) && line[i+1] == '"' {
					cur.WriteByte('"')
					i++
				} else {
					inQuotes = false
				}
			} else {
				cur.WriteByte(ch)
			}
		} else if ch == '"' {
			inQuotes = true
		} else if ch == ',' {
			fields = append(fields, cur.String())
			cur.Reset()
		} else {
			cur.WriteByte(ch)
		}
	}
	fields = append(fields, cur.String())
	return fields
}

func splitCSVRecords(content string) []string {
	var records []string
	start := 0
	inQuotes := false
	for i := 0; i < len(content); i++ {
		ch := content[i]
		if ch == '"' {
			if inQuotes && i+1 < len(content) && content[i+1] == '"' {
				i++
			} else {
				inQuotes = !inQuotes
			}
		} else if !inQuotes && (ch == '\n' || (ch == '\r' && i+1 < len(content) && content[i+1] == '\n')) {
			records = append(records, content[start:i])
			if ch == '\r' {
				i++
			}
			start = i + 1
		}
	}
	records = append(records, content[start:])
	out := records[:0]
	for _, r := range records {
		if strings.TrimSpace(r) != "" {
			out = append(out, r)
		}
	}
	return out
}

func csvUnguard(v string) string {
	if len(v) >= 2 && v[0] == 39 && strings.ContainsRune("=+-@\t\r", rune(v[1])) {
		return v[1:]
	}
	return v
}

// ParseCSV mirrors parseCsv: platform,key,label[,base_url].
func ParseCSV(content string) []keyPair {
	records := splitCSVRecords(content)
	if len(records) == 0 {
		return nil
	}
	start := 0
	if strings.HasPrefix(strings.ToLower(records[0]), "platform,") {
		start = 1
	}
	var out []keyPair
	for i := start; i < len(records); i++ {
		fields := splitCSVLine(records[i])
		get := func(idx int) string {
			if idx < len(fields) {
				return strings.TrimSpace(fields[idx])
			}
			return ""
		}
		platform := get(0)
		key := get(1)
		label := csvUnguard(get(2))
		baseURL := csvUnguard(get(3))
		if key == "" || platform == "" {
			continue
		}
		out = append(out, keyPair{
			key: strings.ToUpper(platform) + "_KEY", value: key,
			platform: platform, label: label, baseURL: baseURL,
		})
	}
	return out
}

// ParseAuthJSON mirrors parseAuthJson (credential_pool).
func ParseAuthJSON(content string) ParseResult {
	result := ParseResult{Keys: []ParsedKey{}, Skipped: []string{}}
	parsed, err := parseJSONOrdered(content)
	if err != nil {
		return result
	}
	obj, ok := parsed.(*jObj)
	if !ok {
		return result
	}
	pool, ok := obj.vals["credential_pool"].(*jObj)
	if !ok {
		return result
	}
	for _, providerName := range pool.keys {
		credentials, isArr := pool.vals[providerName].([]any)
		if !isArr {
			result.Skipped = append(result.Skipped, providerName+": not an array")
			continue
		}
		for _, credential := range credentials {
			row, isObj := credential.(*jObj)
			if !isObj {
				continue
			}
			label := providerName
			if s, ok := row.vals["label"].(string); ok {
				label = s
			} else if s, ok := row.vals["id"].(string); ok {
				label = s
			}
			if authType, present := row.vals["auth_type"]; present && authType != "api_key" {
				result.Skipped = append(result.Skipped, providerName+"/"+label+": auth_type is "+jsString(authType))
				continue
			}
			token, isStr := row.vals["access_token"].(string)
			if !isStr || strings.TrimSpace(token) == "" {
				result.Skipped = append(result.Skipped, providerName+"/"+label+": no access_token")
				continue
			}
			platform := authJSONProviderMap[providerName]
			if platform == "" {
				result.Skipped = append(result.Skipped, providerName+"/"+label+": no platform mapping")
				continue
			}
			result.Keys = append(result.Keys, ParsedKey{
				RawKey: label + "=" + token, Prefix: firstPrefixForPlatform(platform), Platform: platform,
			})
		}
	}
	return result
}

func jsString(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case nil:
		return "null"
	case bool:
		if t {
			return "true"
		}
		return "false"
	case json.Number:
		return t.String()
	default:
		return "[object Object]"
	}
}

// ParseModelList mirrors parseModelList (-TOOLS/-VISION suffixes).
func ParseModelList(value string) []ParsedModel {
	var entries []ParsedModel
	seen := map[string]bool{}
	for _, raw := range strings.Split(value, ",") {
		id := strings.TrimSpace(raw)
		var tools, vision *bool
		for {
			if strings.HasSuffix(id, "-TOOLS") {
				b := true
				tools = &b
				id = strings.TrimSuffix(id, "-TOOLS")
			} else if strings.HasSuffix(id, "-VISION") {
				b := true
				vision = &b
				id = strings.TrimSuffix(id, "-VISION")
			} else {
				break
			}
		}
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		entries = append(entries, ParsedModel{ID: id, SupportsTools: tools, SupportsVision: vision})
	}
	return entries
}

var (
	customBaseURLRe   = regexp.MustCompile(`^CUSTOM_(.+)_BASE_URL$`)
	customModelsRe    = regexp.MustCompile(`^CUSTOM_(.+)_MODELS$`)
	prefixCustomModRe = regexp.MustCompile(`^(.+)_CUSTOM_MODELS$`)
	anyBaseURLRe      = regexp.MustCompile(`^(.+)_BASE_URL$`)
	customKeyRe       = regexp.MustCompile(`^CUSTOM_(.+)_KEY$`)
	apiKeySuffixRe    = regexp.MustCompile(`^(.+)_API_KEY$`)
	keySuffixRe       = regexp.MustCompile(`^(.+)_KEY$`)
)

func pairCustomEndpointEnv(pairs []keyPair) ([]keyPair, []string) {
	baseURLs := map[string]string{}
	var baseOrder []string
	modelLists := map[string][]ParsedModel{}
	var modelOrder []string
	prefixModels := map[string][]ParsedModel{}
	var prefixOrder []string
	for _, p := range pairs {
		upper := strings.ToUpper(p.key)
		if m := customBaseURLRe.FindStringSubmatch(upper); m != nil && strings.TrimSpace(p.value) != "" {
			if _, seen := baseURLs[m[1]]; !seen {
				baseOrder = append(baseOrder, m[1])
			}
			baseURLs[m[1]] = strings.TrimSpace(p.value)
			continue
		}
		if m := customModelsRe.FindStringSubmatch(upper); m != nil {
			if _, seen := modelLists[m[1]]; !seen {
				modelOrder = append(modelOrder, m[1])
			}
			modelLists[m[1]] = ParseModelList(p.value)
			continue
		}
		if m := prefixCustomModRe.FindStringSubmatch(upper); m != nil {
			if _, seen := prefixModels[m[1]]; !seen {
				prefixOrder = append(prefixOrder, m[1])
			}
			prefixModels[m[1]] = ParseModelList(p.value)
		}
	}
	prefixURLs := map[string]string{}
	for _, p := range pairs {
		if m := anyBaseURLRe.FindStringSubmatch(strings.ToUpper(p.key)); m != nil {
			if _, has := prefixModels[m[1]]; has && strings.TrimSpace(p.value) != "" {
				prefixURLs[m[1]] = strings.TrimSpace(p.value)
			}
		}
	}
	if len(baseURLs) == 0 && len(modelLists) == 0 && len(prefixModels) == 0 {
		return pairs, nil
	}
	var out []keyPair
	attachedLists := map[string]bool{}
	attachedPrefixes := map[string]bool{}
	for _, pair := range pairs {
		upper := strings.ToUpper(pair.key)
		if customBaseURLRe.MatchString(upper) {
			continue
		}
		if customModelsRe.MatchString(upper) || prefixCustomModRe.MatchString(upper) {
			continue
		}
		if m := anyBaseURLRe.FindStringSubmatch(upper); m != nil {
			if _, has := prefixURLs[m[1]]; has {
				continue
			}
		}
		if m := customKeyRe.FindStringSubmatch(upper); m != nil {
			if customURL, has := baseURLs[m[1]]; has {
				models, hasModels := modelLists[m[1]]
				if hasModels {
					attachedLists[m[1]] = true
				}
				np := pair
				np.platform = "custom"
				np.baseURL = customURL
				if len(models) > 0 {
					np.models = models
				}
				out = append(out, np)
				continue
			}
		}
		folded := false
		for _, re := range []*regexp.Regexp{apiKeySuffixRe, keySuffixRe} {
			m := re.FindStringSubmatch(upper)
			if m == nil {
				continue
			}
			prefixURL, has := prefixURLs[m[1]]
			if !has {
				continue
			}
			var models []ParsedModel
			if !attachedPrefixes[m[1]] {
				models = prefixModels[m[1]]
			}
			attachedPrefixes[m[1]] = true
			np := pair
			np.platform = "custom"
			np.baseURL = prefixURL
			if len(models) > 0 {
				np.models = models
			}
			out = append(out, np)
			folded = true
			break
		}
		if folded {
			continue
		}
		out = append(out, pair)
	}
	var skipped []string
	for _, n := range modelOrder {
		if !attachedLists[n] {
			skipped = append(skipped, "CUSTOM_"+n+"_MODELS: no CUSTOM_"+n+"_BASE_URL / CUSTOM_"+n+"_KEY pair to attach to")
		}
	}
	for _, p := range prefixOrder {
		if !attachedPrefixes[p] {
			skipped = append(skipped, p+"_CUSTOM_MODELS: needs "+p+"_BASE_URL and "+p+"_API_KEY (or "+p+"_KEY) in the same paste")
		}
	}
	return out, skipped
}

func extractPrefix(key string) string {
	upper := strings.ToUpper(key)
	prefixes := make([]string, 0, len(prefixMap))
	for _, e := range prefixMap {
		prefixes = append(prefixes, e.prefix)
	}
	sort.SliceStable(prefixes, func(i, j int) bool { return len(prefixes[i]) > len(prefixes[j]) })
	for _, prefix := range prefixes {
		if strings.HasPrefix(upper, prefix) {
			return prefix
		}
	}
	first := strings.Index(upper, "_")
	if first == -1 {
		return ""
	}
	candidate := upper[:first+1]
	rest := upper[first+1:]
	if strings.Contains(rest, "_") {
		return candidate
	}
	return ""
}

var (
	numericRe = regexp.MustCompile(`^-?\d+(\.\d+)?$`)
	httpRe    = regexp.MustCompile(`(?i)^https?://`)
	letterRe  = regexp.MustCompile(`(?i)[a-z]`)
)

// LooksLikeAPIKey mirrors looksLikeApiKey.
func LooksLikeAPIKey(value string) bool {
	if len(value) < 8 {
		return false
	}
	switch strings.ToLower(value) {
	case "true", "false", "yes", "no":
		return false
	}
	if numericRe.MatchString(value) {
		return false
	}
	if httpRe.MatchString(value) {
		return false
	}
	if strings.Contains(value, "/") {
		return false
	}
	return letterRe.MatchString(value)
}

var (
	jamaiKeyRe   = regexp.MustCompile(`(?i)^JAMAI_(API_KEY|PAT|KEY)$`)
	cloudinaryRe = regexp.MustCompile(`(?i)^CLOUDINARY_URL$`)
	nyckelRe     = regexp.MustCompile(`(?i)^NYCKEL_(API_)?KEY$`)
	speechflowRe = regexp.MustCompile(`(?i)^SPEECHFLOW_(API_)?KEY$`)
)

func toParsedKeys(pairs []keyPair) ParseResult {
	result := ParseResult{Keys: []ParsedKey{}, Skipped: []string{}}
	project := ""
	for _, p := range pairs {
		if strings.ToUpper(p.key) == "JAMAI_PROJECT_ID" {
			project = strings.TrimSpace(p.value)
			break
		}
	}
	for _, pair := range pairs {
		if strings.ToUpper(pair.key) == "JAMAI_PROJECT_ID" {
			continue
		}
		value := pair.value
		if project != "" && jamaiKeyRe.MatchString(pair.key) && !strings.Contains(pair.value, ":") {
			value = project + ":" + strings.TrimSpace(pair.value)
		}
		prefix := extractPrefix(pair.key)
		platform := pair.platform
		if platform == "" {
			switch {
			case cloudinaryRe.MatchString(pair.key):
				platform = "cloudinary"
			case nyckelRe.MatchString(pair.key):
				platform = "nyckel"
			case speechflowRe.MatchString(pair.key):
				platform = "speechflow"
			default:
				platform = detectPlatform(prefix)
			}
		}
		name := strings.TrimSpace(pair.label)
		if name == "" {
			name = pair.key
		}
		if platform != "" {
			pk := ParsedKey{RawKey: name + "=" + value, Prefix: prefix, Platform: platform}
			if pair.label != "" {
				pk.Label = pair.label
			}
			if pair.baseURL != "" {
				pk.BaseURL = pair.baseURL
			}
			if len(pair.models) > 0 {
				pk.Models = pair.models
			}
			result.Keys = append(result.Keys, pk)
			continue
		}
		if LooksLikeAPIKey(value) {
			pk := ParsedKey{RawKey: name + "=" + value, Prefix: prefix}
			if pair.label != "" {
				pk.Label = pair.label
			}
			result.Keys = append(result.Keys, pk)
		} else {
			result.Skipped = append(result.Skipped, pair.key+": value does not look like an API key")
		}
	}
	return result
}

func parseEnvText(text string) ParseResult {
	pairs, foldSkipped := pairCustomEndpointEnv(ParseDotEnv(text))
	result := toParsedKeys(pairs)
	result.Skipped = append(result.Skipped, foldSkipped...)
	return result
}

// ParseKeysFromFile mirrors parseKeysFromFile.
func ParseKeysFromFile(content, filename string) ParseResult {
	text := strings.TrimPrefix(content, "\ufeff")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	ext := ""
	if idx := strings.LastIndex(filename, "."); idx != -1 {
		ext = strings.ToLower(filename[idx:])
	}
	if ext == ".json" || ext == ".jsonc" {
		clean := StripTrailingCommas(StripJSONCComments(text))
		if exportResult := ParseExportJSON(clean); exportResult != nil {
			return *exportResult
		}
		parsed, err := parseJSONOrdered(clean)
		if err != nil {
			return parseEnvText(text)
		}
		if obj, ok := parsed.(*jObj); ok {
			if _, has := obj.vals["credential_pool"]; has {
				return ParseAuthJSON(clean)
			}
		}
		return toParsedKeys(parseFlatJSON(clean))
	}
	if ext == ".csv" {
		return toParsedKeys(ParseCSV(text))
	}
	return parseEnvText(text)
}

// SplitParsedKey mirrors the import route's splitParsedKey: the
// label (when present) is the name and a leading "label=" is
// stripped from rawKey; otherwise split on the first '='.
func SplitParsedKey(pk ParsedKey) (name, value string) {
	if pk.Label != "" {
		name = pk.Label
		if strings.HasPrefix(pk.RawKey, pk.Label+"=") {
			return name, pk.RawKey[len(pk.Label)+1:]
		}
		return name, pk.RawKey
	}
	if idx := strings.Index(pk.RawKey, "="); idx != -1 {
		return pk.RawKey[:idx], pk.RawKey[idx+1:]
	}
	return pk.RawKey, ""
}
