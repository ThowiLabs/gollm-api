package portability

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// Custom import classification + embedding probe (ronda B),
// mirroring routes/keys.ts registerImportedModels and
// services/model-discovery.ts classifyModelId: ids are matched per
// token (split on non-alphanumerics), never as raw substrings, and
// chat stays the default — a wrong media verdict makes a working
// chat model unreachable. Embedding ids reuse the stored dimension
// when already registered and otherwise probe the endpoint
// (POST {base}/embeddings, input ["dimension probe"], exactly the
// original's probeEmbeddingDimensions); media ids register into
// media_models against the endpoint key; video ids are reported
// per-model like the original. A failure skips that model only:
// the key import itself has already succeeded.

type modelKind string

const (
	kindChat          modelKind = ""
	kindEmbedding     modelKind = "embedding"
	kindImage         modelKind = "image"
	kindAudio         modelKind = "audio"
	kindTranscription modelKind = "transcription"
	kindVideo         modelKind = "video"
)

var kindMarkers = []struct {
	kind    modelKind
	pattern *regexp.Regexp
}{
	{kindEmbedding, regexp.MustCompile(`^embed(ding)?s?$`)},
	{kindEmbedding, regexp.MustCompile(`^bge$`)},
	{kindTranscription, regexp.MustCompile(`^whisper$`)},
	{kindTranscription, regexp.MustCompile(`^(asr|stt)$`)},
	{kindTranscription, regexp.MustCompile(`^transcri(be|ption)$`)},
	{kindTranscription, regexp.MustCompile(`^sensevoice(small|large)?$`)},
	{kindTranscription, regexp.MustCompile(`^voxtral$`)},
	{kindAudio, regexp.MustCompile(`^tts$`)},
	{kindAudio, regexp.MustCompile(`^cosyvoice\d*$`)},
	{kindVideo, regexp.MustCompile(`^wan\d*$`)},
	{kindVideo, regexp.MustCompile(`^[ti]2v$`)},
	{kindVideo, regexp.MustCompile(`video`)},
	{kindImage, regexp.MustCompile(`^diffusion$`)},
	{kindImage, regexp.MustCompile(`^sd(xl)?\d*$`)},
	{kindImage, regexp.MustCompile(`^flux$`)},
	{kindImage, regexp.MustCompile(`^dall-?e?\d*$`)},
	{kindImage, regexp.MustCompile(`^dalle\d*$`)},
	{kindImage, regexp.MustCompile(`^kolors$`)},
	{kindImage, regexp.MustCompile(`^imagen\d*$`)},
	{kindImage, regexp.MustCompile(`^photomaker(v\d+)?$`)},
}

var tokenSplitRe = regexp.MustCompile(`[^a-z0-9]+`)

// classifyModelID mirrors classifyModelId, with the import path's
// /embedding/ substring rule first (kindOf in registerImportedModels).
func classifyModelID(id string) modelKind {
	if embeddingIDRe.MatchString(id) {
		return kindEmbedding
	}
	for _, token := range tokenSplitRe.Split(strings.ToLower(id), -1) {
		if token == "" {
			continue
		}
		for _, marker := range kindMarkers {
			if marker.pattern.MatchString(token) {
				return marker.kind
			}
		}
	}
	return kindChat
}

// probeEmbeddingDimensions mirrors probeEmbeddingDimensions: one
// "dimension probe" input, vector length is the dimension. The
// secret is the endpoint's own key, used only for this call.
func probeEmbeddingDimensions(ctx context.Context, baseURL, secret, modelID string) (int, error) {
	body, _ := json.Marshal(map[string]any{
		"model": modelID,
		"input": []string{"dimension probe"},
	})
	reqCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost,
		strings.TrimSuffix(baseURL, "/")+"/embeddings", bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if secret != "" && secret != "no-key" {
		req.Header.Set("Authorization", "Bearer "+secret)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, fmt.Errorf("embedding dimension probe failed: %s", err.Error())
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return 0, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0, fmt.Errorf("embedding dimension probe failed (HTTP %d)", resp.StatusCode)
	}
	var parsed struct {
		Data []struct {
			Embedding json.RawMessage `json:"embedding"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &parsed) != nil || len(parsed.Data) == 0 {
		return 0, fmt.Errorf("upstream returned malformed embeddings")
	}
	var vector []float64
	if json.Unmarshal(parsed.Data[0].Embedding, &vector) == nil {
		if len(vector) == 0 {
			return 0, fmt.Errorf("upstream returned malformed embeddings")
		}
		return len(vector), nil
	}
	var encoded string
	if json.Unmarshal(parsed.Data[0].Embedding, &encoded) == nil {
		decoded, err := base64.StdEncoding.DecodeString(encoded)
		if err == nil && len(decoded) >= 4 && len(decoded)%4 == 0 {
			return len(decoded) / 4, nil
		}
	}
	return 0, fmt.Errorf("upstream returned malformed embeddings")
}

// registerImportedEmbedding mirrors the embedding branch: stored
// dimension wins, otherwise probe; family = model id; a family at
// a different dimension is a per-model error, never mixed.
func registerImportedEmbedding(ctx context.Context, q Querier, baseURL string, keyID int64, secret, modelID string) error {
	var dims sql.NullInt64
	err := q.QueryRowContext(ctx,
		`SELECT dimensions FROM embedding_models WHERE platform = 'custom' AND model_id = ?`, modelID).Scan(&dims)
	dimensions := 0
	if err == nil && dims.Valid && dims.Int64 > 0 {
		dimensions = int(dims.Int64)
	} else {
		probed, err := probeEmbeddingDimensions(ctx, baseURL, secret, modelID)
		if err != nil {
			return err
		}
		dimensions = probed
	}
	var siblingDims sql.NullInt64
	_ = q.QueryRowContext(ctx, `
		SELECT dimensions FROM embedding_models
		WHERE family = ? AND NOT (platform = 'custom' AND model_id = ?)
		LIMIT 1`, modelID, modelID).Scan(&siblingDims)
	if siblingDims.Valid && int(siblingDims.Int64) != dimensions {
		return fmt.Errorf("Embedding family '%s' is %d dimensions, but '%s' returned %d. Use a new family name.",
			modelID, siblingDims.Int64, modelID, dimensions)
	}
	var existingID sql.NullInt64
	var existingPriority sql.NullInt64
	var existingKey sql.NullInt64
	_ = q.QueryRowContext(ctx, `
		SELECT id, priority, key_id FROM embedding_models
		WHERE platform = 'custom' AND model_id = ? LIMIT 1`, modelID).
		Scan(&existingID, &existingPriority, &existingKey)
	bindKey := keyID
	if existingKey.Valid {
		var sameEndpoint int
		if err := q.QueryRowContext(ctx,
			`SELECT 1 FROM api_keys WHERE id = ? AND platform = 'custom' AND base_url = ?`,
			existingKey.Int64, baseURL).Scan(&sameEndpoint); err == nil {
			bindKey = existingKey.Int64
		}
	}
	if existingID.Valid {
		_, err := q.ExecContext(ctx, `
			UPDATE embedding_models
			SET family = ?, dimensions = ?, enabled = 1, quota_label = 'custom endpoint',
			    key_id = ?, source = 'user'
			WHERE id = ?`, modelID, dimensions, bindKey, existingID.Int64)
		return err
	}
	var maxPriority int64
	_ = q.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(priority), 0) FROM embedding_models WHERE family = ?`, modelID).Scan(&maxPriority)
	_, err = q.ExecContext(ctx, `
		INSERT INTO embedding_models
			(family, platform, model_id, display_name, dimensions, max_input_tokens,
			 priority, enabled, quota_label, key_id, source)
		VALUES (?, 'custom', ?, ?, ?, NULL, ?, 1, 'custom endpoint', ?, 'user')`,
		modelID, modelID, modelID, dimensions, maxPriority+1, bindKey)
	return err
}

// registerImportedMedia mirrors registerCustomMediaModel: upsert
// by (custom, model_id, endpoint_scope), keep the bound key when
// it belongs to the same endpoint, priority after the modality's
// current max.
func registerImportedMedia(ctx context.Context, q Querier, baseURL string, keyID int64, modelID string, kind modelKind) error {
	var existingID sql.NullInt64
	var existingModality sql.NullString
	var existingPriority sql.NullInt64
	var existingKey sql.NullInt64
	_ = q.QueryRowContext(ctx, `
		SELECT id, modality, priority, key_id FROM media_models
		WHERE platform = 'custom' AND model_id = ? AND endpoint_scope = ? LIMIT 1`,
		modelID, baseURL).Scan(&existingID, &existingModality, &existingPriority, &existingKey)
	bindKey := keyID
	if existingKey.Valid {
		var sameEndpoint int
		if err := q.QueryRowContext(ctx,
			`SELECT 1 FROM api_keys WHERE id = ? AND platform = 'custom' AND base_url = ?`,
			existingKey.Int64, baseURL).Scan(&sameEndpoint); err == nil {
			bindKey = existingKey.Int64
		}
	}
	priority := int64(0)
	if existingID.Valid && existingModality.String == string(kind) {
		priority = existingPriority.Int64
	} else {
		_ = q.QueryRowContext(ctx,
			`SELECT COALESCE(MAX(priority), 0) FROM media_models WHERE modality = ?`, string(kind)).Scan(&priority)
		priority++
	}
	if existingID.Valid {
		_, err := q.ExecContext(ctx, `
			UPDATE media_models
			SET modality = ?, priority = ?, enabled = 1,
			    quota_label = 'custom endpoint', key_id = ?, source = 'user'
			WHERE id = ?`, string(kind), priority, bindKey, existingID.Int64)
		return err
	}
	_, err := q.ExecContext(ctx, `
		INSERT INTO media_models
			(platform, model_id, display_name, modality, priority, enabled,
			 quota_label, key_id, endpoint_scope, source)
		VALUES ('custom', ?, ?, ?, ?, 1, 'custom endpoint', ?, ?, 'user')`,
		modelID, modelID, string(kind), priority, bindKey, baseURL)
	return err
}
