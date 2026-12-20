package llmapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"
)

// POST /v1/embeddings (block 3). Semantics follow the original's
// services/embeddings.ts (pinned c40b958), not its code:
//
//   - The routing unit is a FAMILY (embedding_models.family: one
//     model identity + dimension). Vectors from different models
//     live in incompatible spaces, so failover only ever walks the
//     providers serving the SAME family, in priority order, and
//     within a provider its usable keys. Never across families.
//   - model "auto" (or omitted/empty) routes to the configured
//     default family (settings.embeddings_default_family, seeded
//     'gemini-embedding-001'); a family name routes to itself; a
//     provider model_id routes to its family.
//   - Attempts are recorded in requests with
//     request_type='embedding' (model_db_id/requested/served stay
//     NULL, as in the original: model_db_id is the chat catalog).
//   - Quotas use the embedding row's rpm/rpd/tpm/tpd limits over
//     rate_limit_usage with the original's namespaced ledger id
//     "embedding:<model_id>", plus monthly key caps; cooldowns
//     (rate_limit_cooldowns, set on upstream 429) are honored via
//     KeysFor, exactly like chat.
//   - Response is OpenAI-shaped: {object:list, data:[{object:
//     embedding,index,embedding}], model:<family>, provider,
//     usage:{prompt_tokens,total_tokens}}.
//
// Provider adapters: the catalog platforms ride their
// OpenAI-compatible /embeddings endpoint (google, nvidia with
// input_type, openrouter, cloudflare account-scoped, custom
// base_url, and any other registry platform generically), except
// huggingface (feature-extraction pipeline, as in the original)
// and cohere (native /v2/embed). A platform with no adapter is
// skipped in failover and reported 501 if nothing could be tried.

// EmbeddingModel is one embedding_models row as routing needs it.
type EmbeddingModel struct {
	DBID        int64
	Family      string
	Platform    string
	ModelID     string
	DisplayName string
	Dimensions  int64
	Priority    int64
	Enabled     bool
	KeyID       *int64
	InputType   string
	RPMLimit    *int64
	RPDLimit    *int64
	TPMLimit    *int64
	TPDLimit    *int64
}

// EmbeddingStore is the optional Store extension for embeddings.
// The production DBStore implements it.
type EmbeddingStore interface {
	// EmbeddingCatalog returns every embedding_models row (enabled
	// or not), ordered by family, priority: family resolution must
	// see disabled rows so a disabled family answers 503, not 400.
	EmbeddingCatalog(ctx context.Context) ([]EmbeddingModel, error)
	// DefaultEmbeddingFamily reads settings.embeddings_default_family.
	DefaultEmbeddingFamily(ctx context.Context) (string, error)
}

type embeddingsRequest struct {
	Model          *string         `json:"model"`
	Input          json.RawMessage `json:"input"`
	Dimensions     *int64          `json:"dimensions"`
	EncodingFormat string          `json:"encoding_format"`
	InputType      json.RawMessage `json:"input_type"`
	User           string          `json:"user"`
}

// clientInputType maps the client's input_type dialects to
// query|passage; anything unrecognized is ignored (never a 400),
// as in the original.
func clientInputType(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "query", "search_query":
		return "query"
	case "passage", "document", "search_document":
		return "passage"
	}
	return ""
}

func embeddingsError(status int, message, code string) Result {
	typ := "server_error"
	switch {
	case status == 400 || status == 404:
		typ = "invalid_request_error"
	case status == 429:
		typ = "rate_limit_error"
	case status == 401 || status == 403:
		typ = "invalid_request_error"
	}
	return Result{Status: status, Body: ErrorBody(message, typ, code)}
}

// Embeddings runs one embeddings request. Result.Stream is never
// set: embeddings do not stream.
func (s *Service) Embeddings(ctx context.Context, raw []byte) Result {
	var req embeddingsRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return embeddingsError(400, "Invalid request: body must be JSON with `input` (string or array of strings)", "invalid_request")
	}
	var inputs []string
	var single string
	if json.Unmarshal(req.Input, &single) == nil {
		inputs = []string{single}
	} else if json.Unmarshal(req.Input, &inputs) != nil {
		return embeddingsError(400, "Invalid request: `input` is required (string or array of strings; token arrays are not supported)", "invalid_request")
	}
	if len(inputs) == 0 {
		return embeddingsError(400, "Invalid request: `input` must not be empty", "invalid_request")
	}
	for _, in := range inputs {
		if in == "" {
			return embeddingsError(400, "Invalid request: `input` entries must not be empty strings", "invalid_request")
		}
	}
	if req.Dimensions != nil && *req.Dimensions <= 0 {
		return embeddingsError(400, "Invalid request: `dimensions` must be a positive integer", "invalid_request")
	}
	encoding := req.EncodingFormat
	if encoding == "" {
		encoding = "float"
	}
	if encoding != "float" && encoding != "base64" {
		return embeddingsError(400, "Invalid request: `encoding_format` must be \"float\" or \"base64\"", "invalid_request")
	}
	es, ok := s.Store.(EmbeddingStore)
	if !ok {
		return embeddingsError(501, "embeddings are not available in this store", "embeddings_unavailable")
	}
	catalog, err := es.EmbeddingCatalog(ctx)
	if err != nil {
		return embeddingsError(500, err.Error(), "store_error")
	}
	modelName := ""
	if req.Model != nil {
		modelName = strings.TrimSpace(*req.Model)
	}
	family := ""
	if modelName == "" || modelName == "auto" {
		family, err = es.DefaultEmbeddingFamily(ctx)
		if err != nil {
			return embeddingsError(500, err.Error(), "store_error")
		}
		if family == "" {
			family = "gemini-embedding-001"
		}
	} else {
		for _, row := range catalog {
			if row.Family == modelName {
				family = modelName
				break
			}
		}
		if family == "" {
			for _, row := range catalog {
				if row.ModelID == modelName {
					family = row.Family
					break
				}
			}
		}
		if family == "" {
			return embeddingsError(400, fmt.Sprintf("Unknown embedding model '%s'. Use 'auto', a family name, or a provider model id.", modelName), "model_not_found")
		}
	}
	var chain []EmbeddingModel
	for _, row := range catalog {
		if row.Family == family && row.Enabled {
			chain = append(chain, row)
		}
	}
	sort.SliceStable(chain, func(i, j int) bool { return chain[i].Priority < chain[j].Priority })
	if len(chain) == 0 {
		return embeddingsError(503, fmt.Sprintf("No enabled providers for embedding family '%s'.", family), "no_model_available")
	}
	// A family is one vector space: rows whose dimension disagrees
	// with the family's first enabled row can never serve it.
	dims := chain[0].Dimensions
	sameDims := chain[:0:0]
	for _, row := range chain {
		if row.Dimensions == dims {
			sameDims = append(sameDims, row)
		}
	}
	chain = sameDims

	inputType := clientInputType(req.InputType)
	estimated := estimateTextTokens(inputs...)
	var lastErr string
	var quotaNote string
	var quotaRetryAfter int64
	var unsupportedNote string
	tried := 0
	for _, row := range chain {
		chatModel := Model{
			DBID: row.DBID, Platform: row.Platform, ModelID: row.ModelID,
			DisplayName: row.DisplayName, KeyID: row.KeyID,
			RPMLimit: row.RPMLimit, RPDLimit: row.RPDLimit,
			TPMLimit: row.TPMLimit, TPDLimit: row.TPDLimit,
		}
		keys, err := s.Store.KeysFor(ctx, chatModel)
		if err != nil {
			return embeddingsError(500, err.Error(), "store_error")
		}
		keys = s.usableKeys(keys)
		for _, key := range keys {
			if qs, ok := s.Store.(QuotaStore); ok {
				// Namespaced ledger id, as in the original, so an
				// embedding row never shares a window with a chat
				// model of the same id.
				quotaModel := chatModel
				quotaModel.ModelID = "embedding:" + row.ModelID
				verdict, err := qs.CheckQuota(ctx, quotaModel, key, estimated, s.now())
				if err != nil {
					return embeddingsError(500, err.Error(), "store_error")
				}
				if !verdict.Allowed {
					quotaNote = verdict.Message
					if quotaRetryAfter == 0 || verdict.RetryAfterSec < quotaRetryAfter {
						quotaRetryAfter = verdict.RetryAfterSec
					}
					continue
				}
			}
			vectors, inputTokens, status, message, supported := s.embedAttempt(ctx, row, key, inputs, req.Dimensions, inputType, req.User, estimated)
			if !supported {
				unsupportedNote = message
				continue
			}
			tried++
			if status == 200 {
				tokens := inputTokens
				if tokens <= 0 {
					tokens = estimated
				}
				if qs, ok := s.Store.(QuotaStore); ok {
					quotaModel := chatModel
					quotaModel.ModelID = "embedding:" + row.ModelID
					qs.RecordUsage(ctx, quotaModel, key, tokens, s.now())
				}
				data := make([]map[string]any, len(vectors))
				for i, v := range vectors {
					var embedding any = v
					if encoding == "base64" {
						embedding = encodeEmbeddingBase64(v)
					}
					data[i] = map[string]any{"object": "embedding", "index": i, "embedding": embedding}
				}
				body, _ := json.Marshal(map[string]any{
					"object":   "list",
					"data":     data,
					"model":    family,
					"provider": row.Platform,
					"usage":    map[string]any{"prompt_tokens": tokens, "total_tokens": tokens},
				})
				return Result{Status: 200, Body: body, Platform: row.Platform, ServedModel: row.ModelID, InputTokens: tokens}
			}
			lastErr = message
			// A provider 400 that is about the request itself
			// (bad dimensions for this family) will fail the same
			// way on every provider of the family only when the
			// dimensions override is the cause; other 400s may be
			// provider-specific. Fail over within the family on
			// any upstream error, like the original; the chain is
			// short and same-family by construction.
			_ = status
		}
	}
	if tried == 0 {
		if quotaNote != "" {
			res := embeddingsError(429, quotaNote, "quota_exceeded")
			res.RetryAfterSec = quotaRetryAfter
			return res
		}
		if unsupportedNote != "" {
			return embeddingsError(501, unsupportedNote, "platform_not_supported")
		}
		return embeddingsError(503, fmt.Sprintf("All providers for embedding family '%s' failed (no usable keys). Añade una key de algún proveedor de la familia en API Keys.", family), "no_key_available")
	}
	note := ""
	if quotaNote != "" {
		note = "; además se saltó por cuota: " + quotaNote
	}
	return embeddingsError(502, fmt.Sprintf("All providers for embedding family '%s' failed (last: %s)%s", family, lastErr, note), "upstream_error")
}

func encodeEmbeddingBase64(v []float64) string {
	buf := make([]byte, 4*len(v))
	for i, f := range v {
		binary.LittleEndian.PutUint32(buf[i*4:], math.Float32bits(float32(f)))
	}
	return base64.StdEncoding.EncodeToString(buf)
}

// embedAttempt tries one key of one family row. supported=false
// means the platform has no embeddings adapter (skip, do not
// record an attempt). Every real attempt is recorded with
// request_type='embedding'.
func (s *Service) embedAttempt(ctx context.Context, row EmbeddingModel, key Key, inputs []string, dimensions *int64, inputType string, user string, estimated int64) (vectors [][]float64, inputTokens int64, status int, message string, supported bool) {
	start := s.now()
	record := func(st string, tokens int64, errText string) {
		keyID := key.ID
		s.Store.RecordAttempt(ctx, Attempt{
			Platform: row.Platform, ModelID: row.ModelID,
			KeyID: &keyID, Status: st, InputTokens: tokens,
			LatencyMs: s.now().Sub(start).Milliseconds(), Error: errText,
			RequestType: "embedding",
		})
	}
	plain, err := s.decrypt(key)
	if err != nil || plain == "" {
		// usableKeys already filtered these; stay defensive.
		return nil, 0, 502, "stored key cannot be decrypted (encryption key mismatch?)", true
	}
	platform, known := Platforms[row.Platform]
	base := platform.BaseURL
	if key.BaseURL != nil && *key.BaseURL != "" {
		base = *key.BaseURL
	}
	bearer := plain
	var url string
	var body []byte
	switch row.Platform {
	case "huggingface":
		// HF serves embeddings as the feature-extraction task,
		// not /v1/embeddings (as in the original). A key-level
		// base_url override replaces the router host (tests).
		host := "https://router.huggingface.co"
		if key.BaseURL != nil && *key.BaseURL != "" {
			host = strings.TrimRight(*key.BaseURL, "/")
		}
		url = host + "/hf-inference/models/" + row.ModelID + "/pipeline/feature-extraction"
		body, _ = json.Marshal(map[string]any{"inputs": inputs})
	case "cohere":
		host := "https://api.cohere.com"
		if key.BaseURL != nil && *key.BaseURL != "" {
			host = strings.TrimRight(*key.BaseURL, "/")
		}
		cohereType := "search_document"
		if inputType == "query" {
			cohereType = "search_query"
		}
		url = host + "/v2/embed"
		payload := map[string]any{
			"model": row.ModelID, "texts": inputs,
			"input_type": cohereType, "embedding_types": []string{"float"},
		}
		if dimensions != nil {
			payload["output_dimension"] = *dimensions
		}
		body, _ = json.Marshal(payload)
	case "google":
		if err := googleKeyError(plain); err != nil {
			record("error", 0, err.Error())
			return nil, 0, 502, err.Error(), true
		}
		url, body = openAIEmbeddingsCall(base, row, inputs, dimensions, "", user)
	case "cloudflare":
		account, token, err := parseCloudflareKey(plain)
		if err != nil {
			record("error", 0, err.Error())
			return nil, 0, 502, err.Error(), true
		}
		bearer = token
		if row.ModelID == "@cf/google/embeddinggemma-2" {
			// Native ai/run schema, not ai/v1/embeddings (as in
			// the original). The account-scoped host comes from
			// the registry template or a key base_url override.
			host := "https://api.cloudflare.com/client/v4/accounts/" + account
			if key.BaseURL != nil && *key.BaseURL != "" {
				host = strings.TrimRight(strings.Replace(*key.BaseURL, "{account}", account, 1), "/")
				host = strings.TrimSuffix(host, "/ai/v1")
			}
			url = host + "/ai/run/@cf/google/embeddinggemma-2"
			body, _ = json.Marshal(map[string]any{"input": inputs})
		} else {
			// Dimensions override is not forwarded: Workers AI
			// ignores it and returns the native width.
			url, body = openAIEmbeddingsCall(strings.Replace(base, "{account}", account, 1), row, inputs, nil, "", user)
		}
	case "nvidia":
		// NeMo Retriever NIMs require input_type; default query.
		effective := inputType
		if effective == "" {
			effective = "query"
		}
		url, body = openAIEmbeddingsCall(base, row, inputs, dimensions, effective, user)
	case "custom":
		if base == "" {
			msg := fmt.Sprintf("custom key %d has no base_url", key.ID)
			record("error", 0, msg)
			return nil, 0, 502, msg, true
		}
		// The client's side only overrides a stored input_type, so
		// it never reaches a symmetric endpoint (original rule).
		effective := ""
		if row.InputType == "query" || row.InputType == "passage" {
			effective = row.InputType
			if inputType != "" {
				effective = inputType
			}
		}
		url, body = openAIEmbeddingsCall(base, row, inputs, dimensions, effective, user)
	default:
		if !known {
			return nil, 0, 501, fmt.Sprintf("no embeddings adapter for platform '%s'", row.Platform), false
		}
		if base == "" {
			return nil, 0, 501, fmt.Sprintf("no embeddings adapter for platform '%s'", row.Platform), false
		}
		url, body = openAIEmbeddingsCall(base, row, inputs, dimensions, "", user)
	}

	reqCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		record("error", 0, err.Error())
		return nil, 0, 502, err.Error(), true
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if bearer != "" && bearer != "no-key" {
		httpReq.Header.Set("Authorization", "Bearer "+bearer)
	}
	for name, value := range platform.Headers {
		httpReq.Header.Set(name, value)
	}
	resp, err := s.clientCtx(ctx).Do(httpReq)
	if err != nil {
		record("error", 0, err.Error())
		return nil, 0, 502, "upstream unreachable: " + err.Error(), true
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	s.benchKey(ctx, Model{Platform: row.Platform, ModelID: row.ModelID}, key.ID,
		resp.StatusCode, parseRetryAfterSec(resp.Header.Get("Retry-After"), respBody, s.now()))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := upstreamMessage(respBody, resp.StatusCode)
		record("error", 0, msg)
		return nil, 0, resp.StatusCode, fmt.Sprintf("%s embeddings error (HTTP %d): %s", row.Platform, resp.StatusCode, msg), true
	}
	vectors, inputTokens, err = parseEmbeddingVectors(row.Platform, respBody, len(inputs))
	if err != nil {
		record("error", 0, err.Error())
		return nil, 0, 502, err.Error(), true
	}
	if dimensions != nil && int64(len(vectors[0])) != *dimensions {
		// Providers that ignore dimensions (Workers AI, HF) must
		// not silently return a different width than asked: the
		// caller's store would mix vector spaces. Fail over; if
		// every provider does it, the client gets the reason.
		msg := fmt.Sprintf("%s devolvió vectores de %d dimensiones y se pidieron %d", row.Platform, len(vectors[0]), *dimensions)
		record("error", 0, msg)
		return nil, 0, 502, msg, true
	}
	if inputTokens <= 0 {
		inputTokens = estimated
	}
	record("success", inputTokens, "")
	return vectors, inputTokens, 200, "", true
}

func openAIEmbeddingsCall(base string, row EmbeddingModel, inputs []string, dimensions *int64, inputType string, user string) (string, []byte) {
	payload := map[string]any{"model": row.ModelID, "input": inputs}
	if dimensions != nil {
		payload["dimensions"] = *dimensions
	}
	if inputType != "" {
		payload["input_type"] = inputType
	}
	if user != "" {
		payload["user"] = user
	}
	body, _ := json.Marshal(payload)
	return strings.TrimRight(base, "/") + "/embeddings", body
}

// parseEmbeddingVectors validates count and shape: a malformed or
// mismatched vector set must never reach the caller's store.
func parseEmbeddingVectors(platform string, body []byte, want int) ([][]float64, int64, error) {
	var vectors [][]float64
	var tokens int64
	switch platform {
	case "huggingface":
		// Per-token output (batch x tokens x dims) from models
		// without pooling: mean-pool over tokens, the standard
		// sentence-embedding reduction, instead of failing.
		var perToken [][][]float64
		if json.Unmarshal(body, &perToken) == nil && len(perToken) > 0 && len(perToken[0]) > 0 && len(perToken[0][0]) > 0 {
			for _, tokens := range perToken {
				dims := len(tokens[0])
				vec := make([]float64, dims)
				for _, tok := range tokens {
					for i := 0; i < dims && i < len(tok); i++ {
						vec[i] += tok[i]
					}
				}
				for i := range vec {
					vec[i] /= float64(len(tokens))
				}
				vectors = append(vectors, vec)
			}
			break
		}
		var multi [][]float64
		if json.Unmarshal(body, &multi) == nil && len(multi) > 0 {
			vectors = multi
		} else {
			var single []float64
			if json.Unmarshal(body, &single) != nil {
				return nil, 0, fmt.Errorf("huggingface returned malformed embeddings")
			}
			vectors = [][]float64{single}
		}
	case "cohere":
		var parsed struct {
			Embeddings struct {
				Float [][]float64 `json:"float"`
			} `json:"embeddings"`
			Meta struct {
				BilledUnits struct {
					InputTokens int64 `json:"input_tokens"`
				} `json:"billed_units"`
			} `json:"meta"`
		}
		if json.Unmarshal(body, &parsed) != nil {
			return nil, 0, fmt.Errorf("cohere returned malformed embeddings")
		}
		vectors = parsed.Embeddings.Float
		tokens = parsed.Meta.BilledUnits.InputTokens
	default:
		var parsed struct {
			Data []struct {
				Index     int       `json:"index"`
				Embedding []float64 `json:"embedding"`
			} `json:"data"`
			Result *struct {
				Data []struct {
					Index     int       `json:"index"`
					Embedding []float64 `json:"embedding"`
				} `json:"data"`
				Usage struct {
					PromptTokens int64 `json:"prompt_tokens"`
				} `json:"usage"`
			} `json:"result"`
			Usage struct {
				PromptTokens int64 `json:"prompt_tokens"`
				TotalTokens  int64 `json:"total_tokens"`
			} `json:"usage"`
		}
		if json.Unmarshal(body, &parsed) != nil {
			return nil, 0, fmt.Errorf("%s returned malformed embeddings", platform)
		}
		data := parsed.Data
		tokens = parsed.Usage.PromptTokens
		if tokens == 0 {
			tokens = parsed.Usage.TotalTokens
		}
		if len(data) == 0 && parsed.Result != nil {
			// Cloudflare ai/run envelope.
			data = parsed.Result.Data
			tokens = parsed.Result.Usage.PromptTokens
		}
		sort.SliceStable(data, func(i, j int) bool { return data[i].Index < data[j].Index })
		for _, d := range data {
			vectors = append(vectors, d.Embedding)
		}
	}
	if len(vectors) != want {
		return nil, 0, fmt.Errorf("%s returned %d embeddings for %d inputs", platform, len(vectors), want)
	}
	width := 0
	for _, v := range vectors {
		if len(v) == 0 {
			return nil, 0, fmt.Errorf("%s returned an empty embedding", platform)
		}
		if width == 0 {
			width = len(v)
		} else if len(v) != width {
			return nil, 0, fmt.Errorf("%s returned embeddings of mismatched width", platform)
		}
		for _, f := range v {
			if math.IsNaN(f) || math.IsInf(f, 0) {
				return nil, 0, fmt.Errorf("%s returned a non-finite embedding value", platform)
			}
		}
	}
	return vectors, tokens, nil
}
