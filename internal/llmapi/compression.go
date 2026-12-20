package llmapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Context compression, ported from the original
// (server/src/services/compression/, pinned c40b958): a
// deterministic engine pipeline over the request messages,
// OFF by default. Modes, by quality cost:
//
//   - off: nothing is touched (the default; the operator must
//     opt in, in Ajustes or FREELLMAPI_COMPRESSION).
//   - lossless: dedup + lite + jsoncompact. No information is
//     dropped: repeated blocks become a marker pointing at the
//     kept first copy, blank-line runs collapse outside
//     protected spans, and uniform JSON arrays in tool results
//     become a reversible table encoding.
//   - standard: lossless + read-lifecycle + toolfilter. Lossy
//     but guarded: superseded file reads collapse to a marker,
//     and tool output is filtered (ANSI, noise lines, repeated
//     runs, head/tail) while error/protected lines are kept.
//   - aggressive: standard + relevance + aging + hard-budget.
//     Older turns are condensed to their intent/protected
//     lines and, with a target, unprotected lines drop until
//     the budget fits. This changes what the model sees of
//     old turns; it is for long agent sessions near the
//     context ceiling, not a default.
//
// Every engine stage passes the fidelity gate: a stage whose
// output loses protected tokens (code, URLs, paths, numbers,
// JSON keys, diff hunks, error/constraint lines, tool
// envelopes) beyond the original's thresholds, or that does
// not shrink the request, is discarded whole. A request may
// only reduce the operator's mode via x-freellm-compress,
// never raise it or turn it on. The resolved mode and the
// estimated saving ride the X-FreeLLM-Compress response
// header ("standard; saved~=1234"), like the original.

const compressionSettingKey = "compression"

var compressionModes = map[string]int{
	"off": 0, "lossless": 1, "standard": 2, "aggressive": 3,
}

type compressionConfig struct {
	Mode                string
	Engines             map[string]map[string]any
	AutoTriggerTokens   int64
	TargetTokens        int64
	TrustProjectFilters bool
	PrefixFreeze        bool
}

func defaultCompressionEngines() map[string]map[string]any {
	return map[string]map[string]any{
		"dedup":          {"enabled": true, "minBlockChars": float64(80), "minBlockLines": float64(3)},
		"lite":           {"enabled": true},
		"read-lifecycle": {"enabled": true},
		"toolfilter": {"enabled": true, "intensity": "standard",
			"maxLinesPerResult": float64(120), "maxCharsPerResult": float64(12000),
			"disabledFilters": []any{}},
		"jsoncompact": {"enabled": true, "minRows": float64(8)},
		"relevance":   {"enabled": true, "maxChars": float64(18000)},
		"aging":       {"enabled": true, "liveTurns": float64(3), "condenseAfterTurns": float64(8)},
		"hard-budget": {"enabled": true},
	}
}

func envCompressionMode() string {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv("FREELLMAPI_COMPRESSION")))
	if _, ok := compressionModes[raw]; ok {
		return raw
	}
	return "off"
}

// compressionConfigOf resolves settings.compression (the
// original's JSON shape, so an imported DB keeps its config)
// over the engine defaults. A bare mode word is also accepted
// (the Ajustes field). Invalid JSON falls back to the env
// mode with defaults, never to a surprise aggressive.
func (s *Service) compressionConfigOf(ctx context.Context) compressionConfig {
	cfg := compressionConfig{
		Mode: envCompressionMode(), Engines: defaultCompressionEngines(),
		PrefixFreeze: true,
	}
	raw := s.setting(ctx, compressionSettingKey)
	if raw == "" {
		return cfg
	}
	if _, ok := compressionModes[strings.ToLower(raw)]; ok {
		cfg.Mode = strings.ToLower(raw)
		return cfg
	}
	var stored struct {
		Mode                 string                    `json:"mode"`
		Engines              map[string]map[string]any `json:"engines"`
		AutoTriggerEstTokens *int64                    `json:"autoTriggerEstTokens"`
		TargetTokens         *int64                    `json:"targetTokens"`
		TrustProjectFilters  *bool                     `json:"trustProjectFilters"`
		PrefixFreeze         *bool                     `json:"prefixFreeze"`
	}
	if json.Unmarshal([]byte(raw), &stored) != nil {
		return cfg
	}
	if _, ok := compressionModes[stored.Mode]; ok && stored.Mode != "" {
		cfg.Mode = stored.Mode
	}
	for id, patch := range stored.Engines {
		base, ok := cfg.Engines[id]
		if !ok {
			base = map[string]any{"enabled": true}
		}
		for k, v := range patch {
			base[k] = v
		}
		if _, has := base["enabled"]; !has {
			base["enabled"] = true
		}
		cfg.Engines[id] = base
	}
	if stored.AutoTriggerEstTokens != nil && *stored.AutoTriggerEstTokens > 0 {
		cfg.AutoTriggerTokens = *stored.AutoTriggerEstTokens
	}
	if stored.TargetTokens != nil && *stored.TargetTokens > 0 {
		cfg.TargetTokens = *stored.TargetTokens
	}
	if stored.TrustProjectFilters != nil {
		cfg.TrustProjectFilters = *stored.TrustProjectFilters
	}
	if stored.PrefixFreeze != nil {
		cfg.PrefixFreeze = *stored.PrefixFreeze
	}
	return cfg
}

// parseCompressionDirective reads x-freellm-compress like the
// original: off/no/0/false/bypass/skip, on/yes/1/true, or a
// mode name; anything else is "default".
func parseCompressionDirective(header string) string {
	raw := strings.ToLower(strings.TrimSpace(header))
	switch raw {
	case "":
		return "default"
	case "off", "no", "0", "false", "bypass", "skip":
		return "off"
	case "on", "yes", "1", "true":
		return "on"
	case "lossless", "standard", "aggressive":
		return raw
	}
	return "default"
}

// resolveCompressionMode: off is the operator master switch;
// a request can reduce work, never turn on or raise a mode
// the operator did not permit.
func resolveCompressionMode(cfg compressionConfig, directive string) string {
	if cfg.Mode == "off" || directive == "off" {
		return "off"
	}
	if directive == "default" || directive == "on" {
		return cfg.Mode
	}
	if compressionModes[directive] < compressionModes[cfg.Mode] {
		return directive
	}
	return cfg.Mode
}

// --- message helpers (chat-shaped maps) ---

func compRole(m map[string]any) string {
	role, _ := m["role"].(string)
	return role
}

// compText returns the string content, or false for
// array/multimodal content (engines only rewrite plain text,
// like the original's textContent).
func compText(m map[string]any) (string, bool) {
	text, ok := m["content"].(string)
	return text, ok
}

func compClone(messages []map[string]any) []map[string]any {
	raw, err := json.Marshal(messages)
	if err != nil {
		return messages
	}
	var out []map[string]any
	if json.Unmarshal(raw, &out) != nil {
		return messages
	}
	return out
}

func compMessageChars(messages []map[string]any) int {
	total := 0
	for _, m := range messages {
		switch content := m["content"].(type) {
		case string:
			total += len(content)
		case []any:
			for _, block := range content {
				switch b := block.(type) {
				case string:
					total += len(b)
				case map[string]any:
					if text, ok := b["text"].(string); ok {
						total += len(text)
					}
				}
			}
		}
	}
	return total
}

func compAllText(messages []map[string]any) string {
	parts := make([]string, 0, len(messages))
	for _, m := range messages {
		switch content := m["content"].(type) {
		case string:
			parts = append(parts, content)
		case []any:
			var sb strings.Builder
			for _, block := range content {
				switch b := block.(type) {
				case string:
					sb.WriteString(b)
				case map[string]any:
					if text, ok := b["text"].(string); ok {
						sb.WriteString(text)
					}
				}
			}
			parts = append(parts, sb.String())
		default:
			parts = append(parts, "")
		}
	}
	return strings.Join(parts, "\n")
}

func compEstimateTokens(chars int) int64 {
	return int64((chars + 3) / 4)
}

type toolCallOrigin struct {
	id, name, arguments string
	messageIndex        int
}

func compToolCallOrigins(messages []map[string]any) map[string]toolCallOrigin {
	origins := map[string]toolCallOrigin{}
	for i, m := range messages {
		calls, _ := m["tool_calls"].([]any)
		for _, raw := range calls {
			call, _ := raw.(map[string]any)
			if call == nil {
				continue
			}
			id, _ := call["id"].(string)
			if id == "" {
				continue
			}
			fn, _ := call["function"].(map[string]any)
			name, _ := fn["name"].(string)
			args, _ := fn["arguments"].(string)
			if args == "" && fn != nil && fn["arguments"] != nil {
				enc, _ := json.Marshal(fn["arguments"])
				args = string(enc)
			}
			origins[id] = toolCallOrigin{id: id, name: name, arguments: args, messageIndex: i}
		}
	}
	return origins
}

// --- preservation (protected spans) ---

type protectedSpan struct {
	start, end int
	kinds      map[string]bool
}

type protectedRule struct {
	kind string
	re   *regexp.Regexp
	// group > 0: the span/value is that capture group (the
	// number rule, whose boundaries RE2 cannot look around).
	group int
}

var protectedRules = []protectedRule{
	{"fenced-code", regexp.MustCompile("(?s)```.*?```"), 0},
	{"inline-code", regexp.MustCompile("`[^`\n]+`"), 0},
	{"url", regexp.MustCompile(`(?i)\bhttps?://[^\s<>()]+`), 0},
	{"path", regexp.MustCompile(`(?:\b[A-Za-z]:\\(?:[^\\\s:"<>|?*]+\\)*[^\\\s:"<>|?*]*|\B~?/(?:[\w.@%+~=-]+/)*[\w.@%+~=-]+|\B\.{1,2}/(?:[\w.@%+~=-]+/)*[\w.@%+~=-]+)`), 0},
	{"json-key", regexp.MustCompile(`"(?:\\.|[^"\\])+"\s*:`), 0},
	{"number", regexp.MustCompile(`(?:^|[^\w])([-+]?(?:0[xX][0-9a-fA-F]+|\d+(?:\.\d+)?(?:[eE][-+]?\d+)?))(?:[^\w]|$)`), 1},
	{"stack-trace", regexp.MustCompile(`(?m)^\s*at\s+.+$`), 0},
	{"diff-hunk", regexp.MustCompile(`(?m)^@@[^\n]*@@[^\n]*$`), 0},
	{"key-value", regexp.MustCompile(`\b[A-Za-z_][A-Za-z0-9_.-]*=(?:"[^"]*"|'[^']*'|[^\s]+)`), 0},
	{"error", regexp.MustCompile(`(?im)^.*\b(?:error|exception|fatal|failed|failure|traceback|panic)\b.*$`), 0},
	{"constraint", regexp.MustCompile(`(?im)^.*\b(?:must(?:\s+not)?|do\s+not|don't|never|always|require(?:d|ment|ments)?|constraint|important|warning|security|permission|authorization|forbidden|prohibited)\b.*$`), 0},
}

func scanProtectedSpans(text string) []protectedSpan {
	var spans []protectedSpan
	for _, rule := range protectedRules {
		for _, loc := range rule.re.FindAllStringSubmatchIndex(text, -1) {
			start, end := loc[0], loc[1]
			if rule.group > 0 {
				start, end = loc[2*rule.group], loc[2*rule.group+1]
			}
			if start < 0 || end <= start {
				continue
			}
			spans = append(spans, protectedSpan{start, end, map[string]bool{rule.kind: true}})
		}
	}
	sort.Slice(spans, func(i, j int) bool {
		if spans[i].start != spans[j].start {
			return spans[i].start < spans[j].start
		}
		return spans[i].end > spans[j].end
	})
	var merged []protectedSpan
	for _, span := range spans {
		if len(merged) == 0 || span.start > merged[len(merged)-1].end {
			merged = append(merged, span)
			continue
		}
		prev := &merged[len(merged)-1]
		if span.end > prev.end {
			prev.end = span.end
		}
		for kind := range span.kinds {
			prev.kinds[kind] = true
		}
	}
	return merged
}

func hasProtectedSpan(text string) bool {
	for _, rule := range protectedRules {
		if rule.re.MatchString(text) {
			return true
		}
	}
	return false
}

func extractProtectedValues(text, kind string) []string {
	var out []string
	for _, rule := range protectedRules {
		if rule.kind != kind {
			continue
		}
		for _, match := range rule.re.FindAllStringSubmatch(text, -1) {
			if rule.group > 0 {
				out = append(out, match[rule.group])
			} else {
				out = append(out, match[0])
			}
		}
	}
	return out
}

var placeholderRe = regexp.MustCompile("\ue000([0-9a-z]+)\ue001")

// transformUnprotectedText masks protected spans, transforms
// the rest, and restores the spans verbatim.
func transformUnprotectedText(text string, transform func(string) string) string {
	spans := scanProtectedSpans(text)
	if len(spans) == 0 {
		return transform(text)
	}
	var placeholders []string
	var masked strings.Builder
	cursor := 0
	for i, span := range spans {
		placeholders = append(placeholders, text[span.start:span.end])
		masked.WriteString(text[cursor:span.start])
		masked.WriteString("\ue000" + strconv.FormatInt(int64(i), 36) + "\ue001")
		cursor = span.end
	}
	masked.WriteString(text[cursor:])
	return placeholderRe.ReplaceAllStringFunc(transform(masked.String()), func(match string) string {
		parts := placeholderRe.FindStringSubmatch(match)
		idx, err := strconv.ParseInt(parts[1], 36, 64)
		if err != nil || idx < 0 || int(idx) >= len(placeholders) {
			return match
		}
		return placeholders[idx]
	})
}

// --- fidelity gate ---

type fidelityResult struct {
	accepted                 bool
	reason                   string // inflation | fidelity
	protectedTokenSurvival   float64
	numericLiteralsPreserved bool
	jsonKeySurvival          float64
	diffHunksPreserved       bool
	criticalLinesPreserved   bool
}

func survivalOf(values []string, output string) float64 {
	seen := map[string]bool{}
	var required []string
	for _, v := range values {
		if v != "" && !seen[v] {
			seen[v] = true
			required = append(required, v)
		}
	}
	if len(required) == 0 {
		return 1
	}
	kept := 0
	for _, v := range required {
		if strings.Contains(output, v) {
			kept++
		}
	}
	return float64(kept) / float64(len(required))
}

func toolEnvelope(messages []map[string]any) []string {
	var out []string
	for _, m := range messages {
		if calls, ok := m["tool_calls"].([]any); ok {
			for _, call := range calls {
				enc, _ := json.Marshal(call)
				out = append(out, string(enc))
			}
		}
		if id, ok := m["tool_call_id"].(string); ok && id != "" {
			out = append(out, "result:"+id)
		}
	}
	return out
}

// checkFidelity is the original's gate: a stage is accepted
// only if it shrinks the request and protected content
// survives (protected >= 95%, numbers verbatim, JSON keys
// >= 90%, diff hunks and error/constraint lines whole, tool
// envelopes intact). Only rewritten messages are scanned:
// an unchanged message preserves its spans by definition.
func checkFidelity(before, after []map[string]any) fidelityResult {
	if compMessageChars(after) >= compMessageChars(before) {
		return fidelityResult{reason: "inflation", protectedTokenSurvival: 1,
			numericLiteralsPreserved: true, jsonKeySurvival: 1,
			diffHunksPreserved: true, criticalLinesPreserved: true}
	}
	afterCounts := map[string]int{}
	for _, m := range after {
		afterCounts[compAllText([]map[string]any{m})]++
	}
	var changed []string
	for _, m := range before {
		text := compAllText([]map[string]any{m})
		if afterCounts[text] > 0 {
			afterCounts[text]--
		} else {
			changed = append(changed, text)
		}
	}
	input := strings.Join(changed, "\n")
	output := compAllText(after)
	var protected []string
	for _, span := range scanProtectedSpans(input) {
		onlyNumKey := true
		for kind := range span.kinds {
			if kind != "number" && kind != "json-key" {
				onlyNumKey = false
			}
		}
		if !onlyNumKey {
			protected = append(protected, input[span.start:span.end])
		}
	}
	outputNumbers := map[string]bool{}
	for _, n := range extractProtectedValues(output, "number") {
		outputNumbers[n] = true
	}
	numbersOK := true
	for _, n := range extractProtectedValues(input, "number") {
		if !outputNumbers[n] {
			numbersOK = false
			break
		}
	}
	var jsonKeys []string
	for _, key := range extractProtectedValues(input, "json-key") {
		jsonKeys = append(jsonKeys, strings.TrimRight(strings.TrimSuffix(strings.TrimSpace(key), ":"), " \t"))
	}
	afterEnvelope := map[string]bool{}
	for _, v := range toolEnvelope(after) {
		afterEnvelope[v] = true
	}
	envelopesOK := true
	for _, v := range toolEnvelope(before) {
		if !afterEnvelope[v] {
			envelopesOK = false
			break
		}
	}
	res := fidelityResult{
		protectedTokenSurvival:   survivalOf(protected, output),
		numericLiteralsPreserved: numbersOK,
		jsonKeySurvival:          survivalOf(jsonKeys, output),
		diffHunksPreserved:       survivalOf(extractProtectedValues(input, "diff-hunk"), output) == 1,
		criticalLinesPreserved: survivalOf(append(
			extractProtectedValues(input, "error"),
			extractProtectedValues(input, "constraint")...), output) == 1,
	}
	res.accepted = res.protectedTokenSurvival >= 0.95 && res.numericLiteralsPreserved &&
		res.jsonKeySurvival >= 0.9 && res.diffHunksPreserved &&
		res.criticalLinesPreserved && envelopesOK
	if !res.accepted {
		res.reason = "fidelity"
	}
	return res
}

// --- engines ---

type compressionEngine struct {
	id       string
	priority int
	lossless bool
	apply    func(messages []map[string]any, cfg map[string]any, ctx engineContext) []map[string]any
}

type engineContext struct {
	mode         string
	targetTokens int64
	frozen       map[int]bool
	origins      map[string]toolCallOrigin
	trustProject bool
}

func engineNum(cfg map[string]any, key string, fallback float64) float64 {
	if v, ok := cfg[key].(float64); ok {
		return v
	}
	return fallback
}

func engineEnabled(cfg map[string]any) bool {
	enabled, ok := cfg["enabled"].(bool)
	return !ok || enabled
}

var dedupMarkerRe = regexp.MustCompile(`\[repeated from earlier in this conversation: ([^\n]*?)…\]`)
var blankRunRe = regexp.MustCompile(`\n{2,}`)

func dedupPreview(part string) string {
	collapsed := strings.Join(strings.Fields(part), " ")
	runes := []rune(collapsed)
	if len(runes) > 60 {
		runes = runes[:60]
	}
	return string(runes)
}

// dedupSourceIndexes: messages holding the kept first copy of
// a block a dedup marker stands for; lossy engines must not
// rewrite them or the block vanishes everywhere (#2244).
func dedupSourceIndexes(messages []map[string]any) map[int]bool {
	lastMarker := map[string]int{}
	for i, m := range messages {
		text, ok := compText(m)
		if !ok || !strings.Contains(text, "[repeated from earlier in this conversation: ") {
			continue
		}
		for _, match := range dedupMarkerRe.FindAllStringSubmatch(text, -1) {
			lastMarker[match[1]] = i
		}
	}
	sources := map[int]bool{}
	if len(lastMarker) == 0 {
		return sources
	}
	for i, m := range messages {
		text, ok := compText(m)
		if !ok {
			continue
		}
		for _, part := range blankRunRe.Split(text, -1) {
			if strings.TrimSpace(part) == "" ||
				strings.HasPrefix(part, "[repeated from earlier in this conversation: ") {
				continue
			}
			if markerAt, ok := lastMarker[dedupPreview(part)]; ok && markerAt >= i {
				sources[i] = true
			}
		}
	}
	return sources
}

func engineDedup(messages []map[string]any, cfg map[string]any, ctx engineContext) []map[string]any {
	minChars := int(engineNum(cfg, "minBlockChars", 80))
	minLines := int(engineNum(cfg, "minBlockLines", 3))
	seen := map[string][]string{}
	out := make([]map[string]any, 0, len(messages))
	for i, m := range messages {
		text, ok := compText(m)
		if !ok || compRole(m) == "system" || ctx.frozen[i] {
			out = append(out, m)
			continue
		}
		parts := blankRunRe.Split(text, -1)
		seps := blankRunRe.FindAllString(text, -1)
		changed := false
		for pi, part := range parts {
			if len(part) < minChars || strings.Count(part, "\n")+1 < minLines {
				continue
			}
			sum := sha256.Sum256([]byte(part))
			digest := hex.EncodeToString(sum[:])
			exact := false
			for _, candidate := range seen[digest] {
				if candidate == part {
					exact = true
				}
			}
			if exact {
				parts[pi] = "[repeated from earlier in this conversation: " + dedupPreview(part) + "…]"
				changed = true
			} else {
				seen[digest] = append(seen[digest], part)
			}
		}
		if !changed {
			out = append(out, m)
			continue
		}
		var sb strings.Builder
		for pi, part := range parts {
			sb.WriteString(part)
			if pi < len(seps) {
				sb.WriteString(seps[pi])
			}
		}
		next := compClone([]map[string]any{m})[0]
		next["content"] = sb.String()
		out = append(out, next)
	}
	return out
}

var trailingSpaceRe = regexp.MustCompile(`(?m)[ \t]+$`)
var blankLinesRe = regexp.MustCompile(`\n[ \t]*\n(?:[ \t]*\n)+`)

func engineLite(messages []map[string]any, cfg map[string]any, ctx engineContext) []map[string]any {
	seenSystem := map[string]bool{}
	out := make([]map[string]any, 0, len(messages))
	for i, m := range messages {
		text, ok := compText(m)
		if !ok || ctx.frozen[i] {
			out = append(out, m)
			continue
		}
		if compRole(m) == "system" {
			if seenSystem[text] {
				continue
			}
			seenSystem[text] = true
		}
		next := transformUnprotectedText(text, func(part string) string {
			part = trailingSpaceRe.ReplaceAllString(part, "")
			return blankLinesRe.ReplaceAllString(part, "\n\n")
		})
		if next == text {
			out = append(out, m)
			continue
		}
		clone := compClone([]map[string]any{m})[0]
		clone["content"] = next
		out = append(out, clone)
	}
	return out
}

// --- jsoncompact: uniform JSON arrays -> reversible table ---

func encodeJSONTable(value any, minRows int) (string, bool) {
	rows, ok := value.([]any)
	if !ok || len(rows) < minRows {
		return "", false
	}
	var keys []string
	for i, raw := range rows {
		row, ok := raw.(map[string]any)
		if !ok || len(row) == 0 {
			return "", false
		}
		rowKeys := make([]string, 0, len(row))
		for k := range row {
			rowKeys = append(rowKeys, k)
		}
		sort.Strings(rowKeys)
		if i == 0 {
			keys = rowKeys
		} else if strings.Join(rowKeys, "\x00") != strings.Join(keys, "\x00") {
			return "", false
		}
	}
	columns, _ := json.Marshal(keys)
	var sb strings.Builder
	sb.WriteString("[[json-table:v1 columns=" + string(columns) +
		" rows=" + strconv.Itoa(len(rows)) + "]]\n")
	for _, raw := range rows {
		row := raw.(map[string]any)
		values := make([]any, len(keys))
		for i, k := range keys {
			values[i] = row[k]
		}
		enc, err := json.Marshal(values)
		if err != nil {
			return "", false
		}
		sb.Write(enc)
		sb.WriteString("\n")
	}
	sb.WriteString("[[/json-table]]")
	return sb.String(), true
}

var jsonTableRe = regexp.MustCompile(`(?s)\[\[json-table:v1 columns=(\[[^\n]+\]) rows=(\d+)\]\]\n(.*?)\n\[\[/json-table\]\]`)

// decodeJSONTables reverses encodeJSONTable (proof the
// encoding is lossless; also used by tests).
func decodeJSONTables(text string) string {
	return jsonTableRe.ReplaceAllStringFunc(text, func(full string) string {
		parts := jsonTableRe.FindStringSubmatch(full)
		var columns []string
		if json.Unmarshal([]byte(parts[1]), &columns) != nil {
			return full
		}
		count, _ := strconv.Atoi(parts[2])
		var rows []map[string]any
		for _, line := range strings.Split(parts[3], "\n") {
			if line == "" {
				continue
			}
			var values []any
			dec := json.NewDecoder(strings.NewReader(line))
			dec.UseNumber()
			if dec.Decode(&values) != nil || len(values) != len(columns) {
				return full
			}
			row := map[string]any{}
			for i, col := range columns {
				row[col] = values[i]
			}
			rows = append(rows, row)
		}
		if len(rows) != count {
			return full
		}
		enc, err := json.Marshal(rows)
		if err != nil {
			return full
		}
		return string(enc)
	})
}

type jsonCandidate struct {
	start, end int
	value      any
}

func jsonArrayCandidates(text string) []jsonCandidate {
	type opener struct {
		kind  byte
		start int
	}
	var spans [][2]int
	var stack []opener
	inString, escaped := false, false
	for i := 0; i < len(text); i++ {
		c := text[i]
		if inString {
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inString = false
			}
			continue
		}
		if c == '"' && len(stack) > 0 {
			inString = true
			continue
		}
		if c == '[' || c == '{' {
			stack = append(stack, opener{c, i})
			continue
		}
		if c != ']' && c != '}' {
			continue
		}
		expected := byte('[')
		if c == '}' {
			expected = '{'
		}
		if len(stack) == 0 || stack[len(stack)-1].kind != expected {
			stack = nil
			continue
		}
		opened := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if opened.kind == '[' {
			spans = append(spans, [2]int{opened.start, i + 1})
		}
	}
	sort.Slice(spans, func(i, j int) bool {
		return spans[i][1]-spans[i][0] > spans[j][1]-spans[j][0]
	})
	var candidates []jsonCandidate
	budget := len(text) * 4
	if budget < 100000 {
		budget = 100000
	}
	parsed := 0
	for _, span := range spans {
		size := span[1] - span[0]
		if len(candidates) >= 512 || parsed+size > budget {
			break
		}
		parsed += size
		dec := json.NewDecoder(strings.NewReader(text[span[0]:span[1]]))
		dec.UseNumber()
		var value any
		if dec.Decode(&value) == nil {
			candidates = append(candidates, jsonCandidate{span[0], span[1], value})
		}
	}
	return candidates
}

func compactJSONText(text string, minRows int) string {
	candidates := jsonArrayCandidates(text)
	type replacement struct {
		start, end int
		encoded    string
	}
	var used []replacement
	for _, candidate := range candidates {
		overlap := false
		for _, u := range used {
			if candidate.start < u.end && candidate.end > u.start {
				overlap = true
			}
		}
		if overlap {
			continue
		}
		encoded, ok := encodeJSONTable(candidate.value, minRows)
		if !ok || len(encoded) >= candidate.end-candidate.start {
			continue
		}
		used = append(used, replacement{candidate.start, candidate.end, encoded})
	}
	sort.Slice(used, func(i, j int) bool { return used[i].start > used[j].start })
	out := text
	for _, u := range used {
		out = out[:u.start] + u.encoded + out[u.end:]
	}
	return out
}

func engineJSONCompact(messages []map[string]any, cfg map[string]any, ctx engineContext) []map[string]any {
	minRows := int(engineNum(cfg, "minRows", 8))
	out := make([]map[string]any, 0, len(messages))
	for i, m := range messages {
		text, ok := compText(m)
		if compRole(m) != "tool" || !ok || ctx.frozen[i] {
			out = append(out, m)
			continue
		}
		next := compactJSONText(text, minRows)
		if next == text {
			out = append(out, m)
			continue
		}
		clone := compClone([]map[string]any{m})[0]
		clone["content"] = next
		out = append(out, clone)
	}
	return out
}

// --- read-lifecycle ---

var (
	readTools     = map[string]bool{"read": true, "read_file": true, "view": true, "cat": true, "open_file": true, "get_file": true}
	writeTools    = map[string]bool{"write": true, "write_file": true, "edit": true, "str_replace_editor": true, "apply_patch": true, "replace": true}
	pathKeys      = []string{"path", "file_path", "filepath", "file", "target"}
	rangeKeys     = []string{"offset", "limit", "start_line", "end_line", "line_start", "line_end", "view_range", "lines", "range"}
	commandPathRe = regexp.MustCompile(`(?:^|[;&|]\s*)(?:cat|sed\s+-n\s+\S+|head(?:\s+-\S+)*|tail(?:\s+-\S+)*)\s+["']?([^"'|;&\n]+)["']?`)
	shellReadRe   = regexp.MustCompile(`\b(?:cat|sed|head|tail)\b`)
	shellRangeRe  = regexp.MustCompile(`\b(?:sed|head|tail)\b`)
)

type originInfo struct {
	kind, path, readRange string
}

func originInfoOf(origin toolCallOrigin) (originInfo, bool) {
	name := strings.ToLower(origin.name)
	args := map[string]any{}
	var parsed map[string]any
	if json.Unmarshal([]byte(origin.arguments), &parsed) == nil && parsed != nil {
		args = parsed
	}
	explicitPath := ""
	for _, key := range pathKeys {
		if v, ok := args[key].(string); ok && v != "" {
			explicitPath = v
			break
		}
	}
	command, _ := args["command"].(string)
	if command == "" {
		command = origin.arguments
	}
	path := explicitPath
	if path == "" {
		if match := commandPathRe.FindStringSubmatch(command); match != nil {
			path = strings.TrimSpace(match[1])
		}
	}
	if path == "" {
		return originInfo{}, false
	}
	var rangeParts []string
	for _, key := range rangeKeys {
		if v, ok := args[key]; ok && v != nil {
			enc, _ := json.Marshal(v)
			rangeParts = append(rangeParts, key+"="+string(enc))
		}
	}
	readRange := strings.Join(rangeParts, "&")
	if readRange == "" && explicitPath == "" && shellRangeRe.MatchString(command) {
		readRange = strings.Join(strings.Fields(command), " ")
	}
	if readTools[name] || shellReadRe.MatchString(command) {
		return originInfo{"read", path, readRange}, true
	}
	if name == "str_replace_editor" && args["command"] == "view" {
		return originInfo{"read", path, readRange}, true
	}
	if writeTools[name] {
		return originInfo{"write", path, ""}, true
	}
	return originInfo{}, false
}

func engineReadLifecycle(messages []map[string]any, cfg map[string]any, ctx engineContext) []map[string]any {
	resultIndex := map[string]int{}
	for i, m := range messages {
		if compRole(m) == "tool" {
			if id, ok := m["tool_call_id"].(string); ok && id != "" {
				resultIndex[id] = i
			}
		}
	}
	type event struct {
		origin      toolCallOrigin
		info        originInfo
		resultIndex int
	}
	var events []event
	for _, origin := range ctx.origins {
		info, ok := originInfoOf(origin)
		idx, hasResult := resultIndex[origin.id]
		if ok && hasResult {
			events = append(events, event{origin, info, idx})
		}
	}
	sort.Slice(events, func(i, j int) bool {
		return events[i].origin.messageIndex < events[j].origin.messageIndex
	})
	superseded := map[int]string{}
	for i, ev := range events {
		if ev.info.kind != "read" {
			continue
		}
		for _, later := range events[i+1:] {
			if later.info.path == ev.info.path &&
				(later.info.kind == "write" || later.info.readRange == "" ||
					later.info.readRange == ev.info.readRange) {
				superseded[ev.resultIndex] = ev.info.path
				break
			}
		}
	}
	out := make([]map[string]any, 0, len(messages))
	for i, m := range messages {
		path, stale := superseded[i]
		_, ok := compText(m)
		if !stale || !ok || ctx.frozen[i] {
			out = append(out, m)
			continue
		}
		clone := compClone([]map[string]any{m})[0]
		clone["content"] = "[read superseded — \"" + path + "\" was re-read or modified later]"
		out = append(out, clone)
	}
	return out
}

// --- toolfilter ---

type toolFilterRule struct {
	ID      string `json:"id"`
	Version int    `json:"version"`
	Detect  struct {
		ToolNames []string `json:"toolNames"`
		Content   []string `json:"content"`
	} `json:"detect"`
	StripAnsi *bool `json:"stripAnsi"`
	DropLines []struct {
		Pattern string `json:"pattern"`
		Unless  string `json:"unless"`
	} `json:"dropLines"`
	KeepLines    []string `json:"keepLines"`
	CollapseRuns *struct {
		Min int `json:"min"`
	} `json:"collapseRuns"`
	HeadTail *bool `json:"headTail"`
	MaxChars int   `json:"maxChars"`
}

func boolPtr(b bool) *bool { return &b }

func builtinFilter(id string, content []string, drop []string) toolFilterRule {
	var rule toolFilterRule
	rule.ID = id
	rule.Version = 1
	rule.Detect.ToolNames = []string{"bash", "shell", "run_command"}
	rule.Detect.Content = content
	rule.StripAnsi = boolPtr(true)
	rule.HeadTail = boolPtr(true)
	rule.CollapseRuns = &struct {
		Min int `json:"min"`
	}{Min: 3}
	for _, pattern := range drop {
		rule.DropLines = append(rule.DropLines, struct {
			Pattern string `json:"pattern"`
			Unless  string `json:"unless"`
		}{Pattern: pattern})
	}
	return rule
}

func builtinFilters() []toolFilterRule {
	rules := []toolFilterRule{
		builtinFilter("git-status", []string{`^On branch `, `^Changes (?:not staged|to be committed):`}, []string{`^\s*\(use "git .+" to .+\)\s*$`}),
		builtinFilter("git-log", []string{`^(?:commit [0-9a-f]{7,40}|[0-9a-f]{7,40} )`}, []string{`^Author:\s`, `^Date:\s`}),
		builtinFilter("git-diff", []string{`^diff --git `, `^@@`}, nil),
		builtinFilter("package-install", []string{`(?:npm|pnpm|yarn) (?:warn|notice|info)`, `packages? (?:added|audited)`}, []string{`^(?:npm notice|Progress: resolved|Downloading)\b`}),
		builtinFilter("vitest-jest", []string{`(?:vitest|jest|Test Files|Tests:)`}, []string{`^\s*[✓✔]\s.*\([\d.]+m?s\)\s*$`}),
		builtinFilter("pytest", []string{`(?:pytest|test session starts|short test summary info)`}, []string{`^collecting \.+`}),
		builtinFilter("go-test", []string{`^(?:ok|\?)\s+\S+\s+[\d.]+s$`, `^--- (?:PASS|FAIL):`}, []string{`^=== RUN\s`}),
		builtinFilter("cargo", []string{`^\s*(?:Compiling|Checking|Finished)\s`, `running \d+ tests`}, []string{`^\s*(?:Compiling|Checking)\s`}),
		builtinFilter("tsc", []string{`error TS\d+:`, `Found \d+ errors?`}, nil),
		builtinFilter("lint", []string{`(?:eslint|biome|problems? \()`}, []string{`^\s*ℹ\s`}),
		builtinFilter("build", []string{`(?:vite|webpack|built in|modules transformed)`}, []string{`^transforming\.\.\.`, `^rendering chunks\.\.\.`}),
		builtinFilter("docker", []string{`^#\d+ \[`, `^CONTAINER ID\s`}, []string{`^#\d+ (?:CACHED|DONE)`}),
		builtinFilter("file-list", []string{`^(?:\.?\.\/)?[\w.-]+\/(?:[\w.-]+\/)*[\w.-]+$`}, nil),
		builtinFilter("search", []string{`^[^\n:]+:\d+:`}, nil),
		builtinFilter("json-dump", []string{`(?s)^\s*[\[{].*[\]}]\s*$`}, nil),
		builtinFilter("stack-trace", []string{`(?:Traceback \(most recent call last\)|^\s*at\s+\S+)`}, nil),
		builtinFilter("fallback", nil, nil),
	}
	for i := range rules {
		switch rules[i].ID {
		case "file-list":
			rules[i].Detect.ToolNames = []string{"bash", "shell", "run_command", "glob", "list_files"}
		case "search":
			rules[i].Detect.ToolNames = []string{"grep", "rg", "search", "bash", "shell", "run_command"}
		case "json-dump", "stack-trace", "fallback":
			rules[i].Detect.ToolNames = nil
		}
		if rules[i].ID == "stack-trace" {
			rules[i].HeadTail = boolPtr(false)
		}
	}
	return rules
}

func readFilterFile(path string) []toolFilterRule {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var list []toolFilterRule
	if json.Unmarshal(raw, &list) == nil {
		return list
	}
	var wrapped struct {
		Filters []toolFilterRule `json:"filters"`
	}
	if json.Unmarshal(raw, &wrapped) == nil && wrapped.Filters != nil {
		return wrapped.Filters
	}
	var single toolFilterRule
	if json.Unmarshal(raw, &single) == nil && single.ID != "" {
		return []toolFilterRule{single}
	}
	return nil
}

// loadCustomFilters mirrors the original: ~/.freellmapi/filters
// always, ./.freellmapi/filters.json only with trustProjectFilters.
func loadCustomFilters(trustProject bool) []toolFilterRule {
	var filters []toolFilterRule
	if home, err := os.UserHomeDir(); err == nil {
		dir := filepath.Join(home, ".freellmapi", "filters")
		if entries, err := os.ReadDir(dir); err == nil {
			var names []string
			for _, entry := range entries {
				if strings.HasSuffix(entry.Name(), ".json") {
					names = append(names, entry.Name())
				}
			}
			sort.Strings(names)
			for _, name := range names {
				filters = append(filters, readFilterFile(filepath.Join(dir, name))...)
			}
		}
	}
	if trustProject {
		if cwd, err := os.Getwd(); err == nil {
			filters = append(filters, readFilterFile(filepath.Join(cwd, ".freellmapi", "filters.json"))...)
		}
	}
	if len(filters) > 100 {
		filters = filters[:100]
	}
	return filters
}

var (
	ansiRe       = regexp.MustCompile("\x1b\\[[0-?]*[ -/]*[@-~]")
	errorGuardRe = regexp.MustCompile(`(?i)\b(?:error|exception|fatal|failed|failure|traceback|panic|assert(?:ion)?|not ok|✗|×)\b`)
	omissionRe   = regexp.MustCompile(`^\[… \d+ (?:lines|identical lines) omitted …\]$`)
)

func safeRegex(pattern, flags string) *regexp.Regexp {
	re, err := regexp.Compile("(?" + flags + ")" + pattern)
	if err != nil {
		return nil
	}
	return re
}

func filterMatches(rule toolFilterRule, content string, origin *toolCallOrigin) bool {
	if rule.ID == "fallback" {
		return true
	}
	if origin != nil {
		name := strings.ToLower(origin.name)
		for _, candidate := range rule.Detect.ToolNames {
			if strings.ToLower(candidate) == name && len(rule.Detect.Content) == 0 {
				return true
			}
		}
	}
	for _, pattern := range rule.Detect.Content {
		if re := safeRegex(pattern, "im"); re != nil && re.MatchString(content) {
			return true
		}
	}
	return false
}

func applyToolFilterRule(content string, rule toolFilterRule, intensity string, maxLines, maxChars int, mustKeep func(string) bool) string {
	if rule.StripAnsi == nil || *rule.StripAnsi {
		content = ansiRe.ReplaceAllString(content, "")
	}
	type dropPattern struct{ pattern, unless *regexp.Regexp }
	var drops []dropPattern
	for _, drop := range rule.DropLines {
		if re := safeRegex(drop.Pattern, "i"); re != nil {
			var unless *regexp.Regexp
			if drop.Unless != "" {
				unless = safeRegex(drop.Unless, "i")
			}
			drops = append(drops, dropPattern{re, unless})
		}
	}
	var keeps []*regexp.Regexp
	for _, pattern := range rule.KeepLines {
		if re := safeRegex(pattern, "i"); re != nil {
			keeps = append(keeps, re)
		}
	}
	var lines []string
	for _, line := range strings.Split(content, "\n") {
		if mustKeep(line) {
			lines = append(lines, line)
			continue
		}
		dropped := false
		for _, drop := range drops {
			if drop.pattern.MatchString(line) &&
				(drop.unless == nil || !drop.unless.MatchString(line)) {
				dropped = true
				break
			}
		}
		if dropped {
			continue
		}
		if len(rule.KeepLines) > 0 {
			kept := false
			for _, keep := range keeps {
				if keep.MatchString(line) {
					kept = true
				}
			}
			if !kept {
				continue
			}
		}
		lines = append(lines, line)
	}
	if rule.CollapseRuns != nil {
		minimum := rule.CollapseRuns.Min
		if minimum < 2 {
			minimum = 3
		}
		var collapsed []string
		for i := 0; i < len(lines); {
			end := i + 1
			for end < len(lines) && lines[end] == lines[i] {
				end++
			}
			if end-i >= minimum && !mustKeep(lines[i]) {
				collapsed = append(collapsed, lines[i],
					"[… "+strconv.Itoa(end-i-2)+" identical lines omitted …]", lines[end-1])
			} else {
				collapsed = append(collapsed, lines[i:end]...)
			}
			i = end
		}
		lines = collapsed
	}
	head, tail := 30, 20
	switch intensity {
	case "minimal":
		head, tail = 50, 35
	case "aggressive":
		head, tail = 15, 15
	}
	if maxLines < 10 {
		maxLines = 10
	}
	if (rule.HeadTail == nil || *rule.HeadTail) && len(lines) > maxLines {
		ratio := math.Min(1, float64(maxLines)/float64(head+tail))
		h := int(math.Max(5, math.Floor(float64(head)*ratio)))
		t := int(math.Max(5, math.Floor(float64(tail)*ratio)))
		selected := map[int]bool{}
		for i := 0; i < h && i < len(lines); i++ {
			selected[i] = true
		}
		for i := len(lines) - t; i < len(lines); i++ {
			if i >= 0 {
				selected[i] = true
			}
		}
		for i, line := range lines {
			if mustKeep(line) {
				selected[i] = true
			}
		}
		var picked []string
		for i := 0; i < len(lines); {
			if selected[i] {
				picked = append(picked, lines[i])
				i++
				continue
			}
			start := i
			for i < len(lines) && !selected[i] {
				i++
			}
			picked = append(picked, "[… "+strconv.Itoa(i-start)+" lines omitted …]")
		}
		lines = picked
	}
	limit := maxChars
	if rule.MaxChars > 0 && rule.MaxChars < limit {
		limit = rule.MaxChars
	}
	total := -1
	for _, line := range lines {
		total += len(line) + 1
	}
	if len(lines) > 2 && total > limit {
		middle := float64(len(lines)-1) / 2
		type removable struct {
			index    int
			distance float64
		}
		var candidates []removable
		for i, line := range lines {
			if !mustKeep(line) && !omissionRe.MatchString(line) {
				candidates = append(candidates, removable{i, math.Abs(float64(i) - middle)})
			}
		}
		sort.Slice(candidates, func(i, j int) bool { return candidates[i].distance < candidates[j].distance })
		removed := map[int]bool{}
		for _, candidate := range candidates {
			if total <= limit || len(lines)-len(removed) <= 2 {
				break
			}
			removed[candidate.index] = true
			total -= len(lines[candidate.index]) + 1
		}
		if len(removed) > 0 {
			var kept []string
			for i, line := range lines {
				if !removed[i] {
					kept = append(kept, line)
				}
			}
			lines = kept
		}
	}
	return strings.Join(lines, "\n")
}

func engineToolFilter(messages []map[string]any, cfg map[string]any, ctx engineContext) []map[string]any {
	intensity, _ := cfg["intensity"].(string)
	if intensity != "minimal" && intensity != "aggressive" {
		intensity = "standard"
	}
	maxLines := int(engineNum(cfg, "maxLinesPerResult", 120))
	maxChars := int(engineNum(cfg, "maxCharsPerResult", 12000))
	disabled := map[string]bool{}
	if list, ok := cfg["disabledFilters"].([]any); ok {
		for _, v := range list {
			if id, ok := v.(string); ok {
				disabled[id] = true
			}
		}
	}
	var rules []toolFilterRule
	for _, rule := range append(loadCustomFilters(ctx.trustProject), builtinFilters()...) {
		if !disabled[rule.ID] {
			rules = append(rules, rule)
		}
	}
	out := make([]map[string]any, 0, len(messages))
	for i, m := range messages {
		text, ok := compText(m)
		if compRole(m) != "tool" || !ok || ctx.frozen[i] {
			out = append(out, m)
			continue
		}
		var origin *toolCallOrigin
		if id, ok := m["tool_call_id"].(string); ok {
			if found, ok := ctx.origins[id]; ok {
				origin = &found
			}
		}
		var rule *toolFilterRule
		for ri := range rules {
			if filterMatches(rules[ri], text, origin) {
				rule = &rules[ri]
				break
			}
		}
		if rule == nil {
			out = append(out, m)
			continue
		}
		cache := map[string]bool{}
		mustKeep := func(line string) bool {
			if cached, ok := cache[line]; ok {
				return cached
			}
			keep := errorGuardRe.MatchString(line) || hasProtectedSpan(line)
			cache[line] = keep
			return keep
		}
		next := applyToolFilterRule(text, *rule, intensity, maxLines, maxChars, mustKeep)
		if len(next) >= len(text) {
			out = append(out, m)
			continue
		}
		clone := compClone([]map[string]any{m})[0]
		clone["content"] = next
		out = append(out, clone)
	}
	return out
}

// --- relevance / aging / hard-budget (aggressive) ---

var wordRe = regexp.MustCompile(`[\p{L}\p{N}_]{2,}`)

func compWords(text string) map[string]bool {
	words := map[string]bool{}
	for _, w := range wordRe.FindAllString(strings.ToLower(text), -1) {
		words[w] = true
	}
	return words
}

func compSentences(text string) []string {
	var out []string
	start := 0
	for i, r := range text {
		if r == '\n' {
			out = append(out, text[start:i+1])
			start = i + 1
		} else if r == '.' || r == '!' || r == '?' {
			end := i + utf8.RuneLen(r)
			for end < len(text) && (text[end] == '.' || text[end] == '!' || text[end] == '?') {
				end++
			}
			out = append(out, text[start:end])
			start = end
		}
	}
	if start < len(text) {
		out = append(out, text[start:])
	}
	if len(out) == 0 {
		return []string{text}
	}
	return out
}

func engineRelevance(messages []map[string]any, cfg map[string]any, ctx engineContext) []map[string]any {
	maxChars := int(engineNum(cfg, "maxChars", 18000))
	lastUser := -1
	for i := len(messages) - 1; i >= 0; i-- {
		if compRole(messages[i]) == "user" {
			if _, ok := compText(messages[i]); ok {
				lastUser = i
				break
			}
		}
	}
	if lastUser < 0 {
		return messages
	}
	query, _ := compText(messages[lastUser])
	queryWords := compWords(query)
	if len(queryWords) == 0 {
		return messages
	}
	type eligibleRow struct {
		index   int
		content string
	}
	var eligible []eligibleRow
	eligibleChars := 0
	for i, m := range messages {
		text, ok := compText(m)
		if !ok || i == lastUser || compRole(m) == "system" || compRole(m) == "tool" ||
			ctx.frozen[i] {
			continue
		}
		if calls, ok := m["tool_calls"].([]any); ok && len(calls) > 0 {
			continue
		}
		eligible = append(eligible, eligibleRow{i, text})
		eligibleChars += len(text)
	}
	if eligibleChars <= maxChars || len(eligible) == 0 {
		return messages
	}
	perMessage := maxChars / len(eligible)
	if perMessage < 240 {
		perMessage = 240
	}
	out := compClone(messages)
	for _, row := range eligible {
		if len(row.content) <= perMessage {
			continue
		}
		units := compSentences(row.content)
		type scored struct {
			index int
			score float64
		}
		var order []scored
		for i, unit := range units {
			score := 0.0
			if hasProtectedSpan(unit) {
				score = math.Inf(1)
			} else {
				for word := range compWords(unit) {
					if queryWords[word] {
						score++
					}
				}
			}
			order = append(order, scored{i, score})
		}
		sort.Slice(order, func(i, j int) bool {
			if order[i].score != order[j].score {
				return order[i].score > order[j].score
			}
			return order[i].index < order[j].index
		})
		selected := map[int]bool{}
		used := 0
		for _, unit := range order {
			if !math.IsInf(unit.score, 1) && used+len(units[unit.index]) > perMessage {
				continue
			}
			selected[unit.index] = true
			used += len(units[unit.index])
		}
		var sb strings.Builder
		for i, unit := range units {
			if selected[i] {
				sb.WriteString(unit)
			}
		}
		next := strings.TrimSpace(sb.String())
		if next != "" && len(next) < len(row.content) {
			out[row.index]["content"] = next
		}
	}
	return out
}

var intentRe = regexp.MustCompile(`(?i)\b(?:need|want|must|should|decid|implement|fix|change|because)\b`)

func condenseOlderTurn(text string) string {
	lines := strings.Split(text, "\n")
	var intent []string
	for _, line := range lines {
		if intentRe.MatchString(line) && len(intent) < 4 {
			intent = append(intent, strings.TrimSpace(line))
		}
	}
	lead := ""
	for _, line := range lines {
		if strings.TrimSpace(line) != "" {
			lead = strings.TrimSpace(line)
			if runes := []rune(lead); len(runes) > 240 {
				lead = string(runes[:240])
			}
			break
		}
	}
	seen := map[string]bool{}
	var pieces []string
	add := func(piece string) {
		if piece != "" && !seen[piece] {
			seen[piece] = true
			pieces = append(pieces, piece)
		}
	}
	add(lead)
	for _, line := range intent {
		add(line)
	}
	for _, span := range scanProtectedSpans(text) {
		add(text[span.start:span.end])
	}
	return "[compressed older turn]\n" + strings.Join(pieces, "\n")
}

func engineAging(messages []map[string]any, cfg map[string]any, ctx engineContext) []map[string]any {
	liveTurns := int(engineNum(cfg, "liveTurns", 3))
	condenseAfter := int(engineNum(cfg, "condenseAfterTurns", 8))
	if condenseAfter < liveTurns+1 {
		condenseAfter = liveTurns + 1
	}
	distances := make([]int, len(messages))
	distance := 0
	for i := len(messages) - 1; i >= 0; i-- {
		distances[i] = distance
		if compRole(messages[i]) == "user" {
			distance++
		}
	}
	out := make([]map[string]any, 0, len(messages))
	for i, m := range messages {
		text, ok := compText(m)
		role := compRole(m)
		hasCalls := false
		if calls, ok := m["tool_calls"].([]any); ok && len(calls) > 0 {
			hasCalls = true
		}
		if !ok || role == "system" || role == "tool" || hasCalls ||
			distances[i] < condenseAfter || ctx.frozen[i] {
			out = append(out, m)
			continue
		}
		next := condenseOlderTurn(text)
		if len(next) >= len(text) {
			out = append(out, m)
			continue
		}
		clone := compClone([]map[string]any{m})[0]
		clone["content"] = next
		out = append(out, clone)
	}
	return out
}

func engineHardBudget(messages []map[string]any, cfg map[string]any, ctx engineContext) []map[string]any {
	if ctx.targetTokens <= 0 || int64(compMessageChars(messages)) <= ctx.targetTokens*4 {
		return messages
	}
	targetChars := int(ctx.targetTokens * 4)
	type candidate struct {
		messageIndex, lineIndex, length int
		score                           float64
	}
	var candidates []candidate
	for i, m := range messages {
		text, ok := compText(m)
		if !ok || compRole(m) == "system" || ctx.frozen[i] {
			continue
		}
		for li, line := range strings.Split(text, "\n") {
			if strings.TrimSpace(line) == "" || hasProtectedSpan(line) {
				continue
			}
			recency := float64(i) / math.Max(1, float64(len(messages)))
			role := 0.8
			if compRole(m) == "tool" {
				role = 0.2
			} else if compRole(m) == "assistant" {
				role = 0.5
			}
			candidates = append(candidates, candidate{i, li, len(line) + 1, recency + role})
		}
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].score != candidates[j].score {
			return candidates[i].score < candidates[j].score
		}
		return candidates[i].length > candidates[j].length
	})
	removed := map[int]map[int]bool{}
	current := compMessageChars(messages)
	for _, candidate := range candidates {
		if current <= targetChars {
			break
		}
		if removed[candidate.messageIndex] == nil {
			removed[candidate.messageIndex] = map[int]bool{}
		}
		removed[candidate.messageIndex][candidate.lineIndex] = true
		current -= candidate.length
	}
	out := compClone(messages)
	for messageIndex, indexes := range removed {
		text, _ := compText(out[messageIndex])
		var kept []string
		for li, line := range strings.Split(text, "\n") {
			if !indexes[li] {
				kept = append(kept, line)
			}
		}
		out[messageIndex]["content"] = strings.Join(kept, "\n")
	}
	return out
}

var compressionEngines = []compressionEngine{
	{"dedup", 3, true, engineDedup},
	{"lite", 5, true, engineLite},
	{"read-lifecycle", 6, false, engineReadLifecycle},
	{"toolfilter", 10, false, engineToolFilter},
	{"jsoncompact", 15, true, engineJSONCompact},
	{"relevance", 18, false, engineRelevance},
	{"aging", 30, false, engineAging},
	{"hard-budget", 40, false, engineHardBudget},
}

var modeEngines = map[string]map[string]bool{
	"off":        {},
	"lossless":   {"dedup": true, "lite": true, "jsoncompact": true},
	"standard":   {"dedup": true, "lite": true, "read-lifecycle": true, "toolfilter": true, "jsoncompact": true},
	"aggressive": {"dedup": true, "lite": true, "read-lifecycle": true, "toolfilter": true, "jsoncompact": true, "relevance": true, "aging": true, "hard-budget": true},
}

// prefix freeze: a system prompt seen 3+ times is a stable
// cache prefix; engines leave it alone (the original's
// prefixFreeze, on by default).
var prefixOccurrences = struct {
	sync.Mutex
	byHash map[string]int
	order  []string
}{byHash: map[string]int{}}

func stablePrefixIndexes(messages []map[string]any, enabled bool) map[int]bool {
	frozen := map[int]bool{}
	if !enabled {
		return frozen
	}
	indexesByHash := map[string][]int{}
	for i, m := range messages {
		if compRole(m) != "system" {
			continue
		}
		text, ok := compText(m)
		if !ok || text == "" {
			continue
		}
		sum := sha256.Sum256([]byte(text))
		hash := hex.EncodeToString(sum[:])
		indexesByHash[hash] = append(indexesByHash[hash], i)
	}
	prefixOccurrences.Lock()
	defer prefixOccurrences.Unlock()
	for hash, indexes := range indexesByHash {
		if _, seen := prefixOccurrences.byHash[hash]; !seen {
			prefixOccurrences.order = append(prefixOccurrences.order, hash)
		}
		prefixOccurrences.byHash[hash]++
		if prefixOccurrences.byHash[hash] >= 3 {
			for _, i := range indexes {
				frozen[i] = true
			}
		}
	}
	for len(prefixOccurrences.byHash) > 5000 && len(prefixOccurrences.order) > 0 {
		oldest := prefixOccurrences.order[0]
		prefixOccurrences.order = prefixOccurrences.order[1:]
		delete(prefixOccurrences.byHash, oldest)
	}
	return frozen
}

func resetPrefixFreeze() {
	prefixOccurrences.Lock()
	defer prefixOccurrences.Unlock()
	prefixOccurrences.byHash = map[string]int{}
	prefixOccurrences.order = nil
}

// cacheControlPrefixLength: messages up to the last one
// carrying a cache_control block are a provider cache prefix;
// lossy engines leave them alone.
func cacheControlPrefixLength(messages []map[string]any) int {
	length := 0
	for i, m := range messages {
		blocks, ok := m["content"].([]any)
		if !ok {
			continue
		}
		for _, raw := range blocks {
			if block, ok := raw.(map[string]any); ok {
				if _, has := block["cache_control"]; has {
					length = i + 1
				}
			}
		}
	}
	return length
}

type compressionStage struct {
	Engine      string
	InputChars  int
	OutputChars int
	SavedChars  int
	Applied     bool
	Discarded   string // exception|fidelity|inflation|disabled|unchanged
}

type compressionResult struct {
	Messages        []map[string]any
	Mode            string
	OriginalChars   int
	CompressedChars int
	SavedTokens     int64
	EnginesApplied  []string
	DiscardedByGate []string
	Stages          []compressionStage
	Duration        time.Duration
}

func (r compressionResult) header() string {
	return r.Mode + "; saved~=" + strconv.FormatInt(r.SavedTokens, 10)
}

// compressMessages runs the pipeline. previewMode ("" = none)
// forces a mode for previews/tests, bypassing the directive.
func compressMessages(messages []map[string]any, cfg compressionConfig, directive, previewMode string, now func() time.Time) compressionResult {
	started := now()
	originalChars := compMessageChars(messages)
	originalEstimate := compEstimateTokens(originalChars)
	mode := resolveCompressionMode(cfg, directive)
	if previewMode != "" {
		mode = previewMode
	}
	autoTriggered := previewMode == "" && mode != "off" &&
		(directive == "default" || directive == "on") &&
		cfg.AutoTriggerTokens > 0 && originalEstimate >= cfg.AutoTriggerTokens
	if autoTriggered {
		mode = "aggressive"
	}
	result := compressionResult{
		Messages: messages, Mode: mode,
		OriginalChars: originalChars, CompressedChars: originalChars,
	}
	if mode == "off" {
		result.Duration = now().Sub(started)
		recordCompressionStats(result)
		return result
	}
	targetTokens := cfg.TargetTokens
	if targetTokens <= 0 && autoTriggered {
		targetTokens = cfg.AutoTriggerTokens * 9 / 10
		if targetTokens < 1 {
			targetTokens = 1
		}
	}
	stableFrozen := stablePrefixIndexes(messages, cfg.PrefixFreeze)
	cacheFrozen := map[int]bool{}
	for i := 0; i < cacheControlPrefixLength(messages); i++ {
		cacheFrozen[i] = true
	}
	current := messages
	for _, engine := range compressionEngines {
		if !modeEngines[mode][engine.id] {
			continue
		}
		if targetTokens > 0 && int64(compMessageChars(current)) <= targetTokens*4 {
			break
		}
		engineCfg := cfg.Engines[engine.id]
		if engineCfg == nil {
			engineCfg = map[string]any{"enabled": true}
		}
		inputChars := compMessageChars(current)
		if !engineEnabled(engineCfg) {
			result.Stages = append(result.Stages, compressionStage{
				Engine: engine.id, InputChars: inputChars, OutputChars: inputChars,
				Discarded: "disabled"})
			continue
		}
		frozen := stableFrozen
		if !engine.lossless {
			frozen = map[int]bool{}
			for i := range stableFrozen {
				frozen[i] = true
			}
			for i := range cacheFrozen {
				frozen[i] = true
			}
			for i := range dedupSourceIndexes(current) {
				frozen[i] = true
			}
		}
		output, panicked := func() (out []map[string]any, panicked bool) {
			defer func() {
				if recover() != nil {
					panicked = true
				}
			}()
			out = engine.apply(compClone(current), engineCfg, engineContext{
				mode: mode, targetTokens: targetTokens, frozen: frozen,
				origins: compToolCallOrigins(current), trustProject: cfg.TrustProjectFilters,
			})
			return out, false
		}()
		if panicked {
			result.DiscardedByGate = append(result.DiscardedByGate, engine.id)
			result.Stages = append(result.Stages, compressionStage{
				Engine: engine.id, InputChars: inputChars, OutputChars: inputChars,
				Discarded: "exception"})
			continue
		}
		outputChars := compMessageChars(output)
		if outputChars == inputChars {
			result.Stages = append(result.Stages, compressionStage{
				Engine: engine.id, InputChars: inputChars, OutputChars: outputChars,
				Discarded: "unchanged"})
			continue
		}
		fidelity := checkFidelity(current, output)
		if !fidelity.accepted {
			if fidelity.reason == "fidelity" {
				result.DiscardedByGate = append(result.DiscardedByGate, engine.id)
			}
			result.Stages = append(result.Stages, compressionStage{
				Engine: engine.id, InputChars: inputChars, OutputChars: outputChars,
				Discarded: fidelity.reason})
			continue
		}
		current = output
		result.EnginesApplied = append(result.EnginesApplied, engine.id)
		result.Stages = append(result.Stages, compressionStage{
			Engine: engine.id, InputChars: inputChars, OutputChars: outputChars,
			SavedChars: inputChars - outputChars, Applied: true})
	}
	result.Messages = current
	result.CompressedChars = compMessageChars(current)
	if saved := int64(result.OriginalChars-result.CompressedChars) / 4; saved > 0 {
		result.SavedTokens = saved
	}
	result.Duration = now().Sub(started)
	recordCompressionStats(result)
	return result
}

// --- stats (in-memory aggregates, like the original) ---

var compressionStats = struct {
	sync.Mutex
	requests, compressedRequests   int64
	originalChars, compressedChars int64
	totalDurationMs                float64
	byMode                         map[string]*[2]int64 // requests, savedChars
	byEngine                       map[string]*[3]int64 // applied, discarded, savedChars
}{byMode: map[string]*[2]int64{}, byEngine: map[string]*[3]int64{}}

func recordCompressionStats(result compressionResult) {
	compressionStats.Lock()
	defer compressionStats.Unlock()
	compressionStats.requests++
	if result.CompressedChars < result.OriginalChars {
		compressionStats.compressedRequests++
	}
	compressionStats.originalChars += int64(result.OriginalChars)
	compressionStats.compressedChars += int64(result.CompressedChars)
	compressionStats.totalDurationMs += float64(result.Duration) / float64(time.Millisecond)
	modeRow := compressionStats.byMode[result.Mode]
	if modeRow == nil {
		modeRow = &[2]int64{}
		compressionStats.byMode[result.Mode] = modeRow
	}
	modeRow[0]++
	modeRow[1] += int64(result.OriginalChars - result.CompressedChars)
	for _, stage := range result.Stages {
		row := compressionStats.byEngine[stage.Engine]
		if row == nil {
			row = &[3]int64{}
			compressionStats.byEngine[stage.Engine] = row
		}
		if stage.Applied {
			row[0]++
		} else if stage.Discarded != "" && stage.Discarded != "disabled" && stage.Discarded != "unchanged" {
			row[1]++
		}
		row[2] += int64(stage.SavedChars)
	}
}

// CompressionStatsSummary is the Ajustes-facing aggregate.
func CompressionStatsSummary() map[string]any {
	compressionStats.Lock()
	defer compressionStats.Unlock()
	saved := compressionStats.originalChars - compressionStats.compressedChars
	if saved < 0 {
		saved = 0
	}
	byMode := map[string]any{}
	for mode, row := range compressionStats.byMode {
		byMode[mode] = map[string]any{
			"requests": row[0], "savedChars": row[1],
			"estSavedTokens": row[1] / 4,
		}
	}
	byEngine := map[string]any{}
	for engine, row := range compressionStats.byEngine {
		byEngine[engine] = map[string]any{
			"applied": row[0], "discarded": row[1], "savedChars": row[2],
		}
	}
	var savingsPercent, avgDurationMs float64
	if compressionStats.originalChars > 0 {
		savingsPercent = math.Round(float64(saved)/float64(compressionStats.originalChars)*10000) / 100
	}
	if compressionStats.requests > 0 {
		avgDurationMs = math.Round(compressionStats.totalDurationMs/float64(compressionStats.requests)*100) / 100
	}
	return map[string]any{
		"requests":           compressionStats.requests,
		"compressedRequests": compressionStats.compressedRequests,
		"originalChars":      compressionStats.originalChars,
		"compressedChars":    compressionStats.compressedChars,
		"estSavedTokens":     saved / 4,
		"savingsPercent":     savingsPercent,
		"avgDurationMs":      avgDurationMs,
		"byMode":             byMode, "engines": byEngine,
	}
}

func resetCompressionStats() {
	compressionStats.Lock()
	defer compressionStats.Unlock()
	compressionStats.requests, compressionStats.compressedRequests = 0, 0
	compressionStats.originalChars, compressionStats.compressedChars = 0, 0
	compressionStats.totalDurationMs = 0
	compressionStats.byMode = map[string]*[2]int64{}
	compressionStats.byEngine = map[string]*[3]int64{}
}

// compressChatBody applies compression to a chat-shaped body
// and returns the (possibly rewritten) body plus the header
// value. Off mode returns the body byte-identical.
func (s *Service) compressChatBody(ctx context.Context, raw []byte) ([]byte, string) {
	cfg := s.compressionConfigOf(ctx)
	directive := parseCompressionDirective(compressDirective(ctx))
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return raw, "off; saved~=0"
	}
	var messages []map[string]any
	if rawMsgs, ok := fields["messages"]; ok {
		dec := json.NewDecoder(bytes.NewReader(rawMsgs))
		dec.UseNumber()
		if dec.Decode(&messages) != nil {
			messages = nil
		}
	}
	result := compressMessages(messages, cfg, directive, "", s.now)
	if result.Mode == "off" || result.CompressedChars == result.OriginalChars {
		return raw, result.header()
	}
	encoded, err := json.Marshal(result.Messages)
	if err != nil {
		return raw, result.header()
	}
	fields["messages"] = encoded
	out, err := json.Marshal(fields)
	if err != nil {
		return raw, result.header()
	}
	return out, result.header()
}
