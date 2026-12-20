package llmapi

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"go.laravel.com/db"
)

// Text-gap store extensions (PROYECTO.md §39): settings access,
// model-group rows, the /v1/usage ledger, client profiles, URL
// tokens, idempotency claims and the exact-match response cache.
// All tables are the original's, already migrated.

func (DBStore) Setting(ctx context.Context, key string) (string, error) {
	var value string
	err := db.From(ctx).QueryRowContext(ctx,
		"SELECT value FROM settings WHERE key = ?", key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return value, err
}

func (DBStore) SetSetting(ctx context.Context, key, value string) error {
	_, err := db.From(ctx).ExecContext(ctx,
		`INSERT INTO settings (key, value) VALUES (?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

// ModelsByModelID returns every enabled row serving one logical
// model id (the same model on several providers), so a pinned
// request fails over between providers like the original's model
// groups instead of dying with the first row.
func (DBStore) ModelsByModelID(ctx context.Context, modelID string) ([]Model, error) {
	rows, err := db.From(ctx).QueryContext(ctx,
		"SELECT "+modelColumns+" FROM models WHERE enabled = 1 AND model_id = ? ORDER BY id", modelID)
	if err != nil {
		return nil, err
	}
	return scanModels(rows)
}

type UsageKeyRow struct {
	KeyID      int64
	Platform   string
	Label      string
	Requests   int64
	Tokens     int64
	RequestCap int64
	TokenCap   int64
	Removed    bool
}

// UsageLedger is the month-to-date roll-up behind GET /v1/usage,
// read from key_monthly_usage (the caps ledger), not analytics.
func (DBStore) UsageLedger(ctx context.Context, month string) ([]UsageKeyRow, error) {
	rows, err := db.From(ctx).QueryContext(ctx, `
		SELECT u.key_id, COALESCE(k.platform, 'removed'), COALESCE(k.label, ''),
		       u.requests, u.tokens,
		       COALESCE(k.monthly_request_cap, 0), COALESCE(k.monthly_token_cap, 0),
		       CASE WHEN k.id IS NULL THEN 1 ELSE 0 END
		FROM key_monthly_usage u
		LEFT JOIN api_keys k ON k.id = u.key_id
		WHERE u.month = ?
		ORDER BY u.tokens DESC, u.requests DESC`, month)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []UsageKeyRow
	for rows.Next() {
		var r UsageKeyRow
		var removed int64
		if err := rows.Scan(&r.KeyID, &r.Platform, &r.Label, &r.Requests, &r.Tokens,
			&r.RequestCap, &r.TokenCap, &removed); err != nil {
			return nil, err
		}
		r.Removed = removed != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

// ClientProfile is a second inference-only credential with a
// server-enforced system prompt (client_profiles table).
type ClientProfile struct {
	ID           int64
	Name         string
	SystemPrompt string
}

func (DBStore) ClientProfileByHash(ctx context.Context, tokenHash string) (*ClientProfile, error) {
	var p ClientProfile
	var prompt sql.NullString
	err := db.From(ctx).QueryRowContext(ctx,
		`SELECT id, name, system_prompt FROM client_profiles
		 WHERE token_hash = ? AND enabled = 1`, tokenHash).Scan(&p.ID, &p.Name, &prompt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	p.SystemPrompt = prompt.String
	return &p, nil
}

func (DBStore) URLTokenValid(ctx context.Context, tokenHash string) (bool, error) {
	var id int64
	err := db.From(ctx).QueryRowContext(ctx,
		`SELECT id FROM url_tokens WHERE token_hash = ? AND revoked_at IS NULL`,
		tokenHash).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	_, _ = db.From(ctx).ExecContext(ctx,
		"UPDATE url_tokens SET last_used_at = ? WHERE id = ?",
		time.Now().UTC().Format("2006-01-02 15:04:05"), id)
	return true, nil
}

// IdempotencyClaim returns a stored response for a key hash, if
// any and not expired.
func (DBStore) IdempotencyClaim(ctx context.Context, keyHash string) (fingerprint string, status int, body string, found bool) {
	var st sql.NullInt64
	var bd sql.NullString
	err := db.From(ctx).QueryRowContext(ctx,
		`SELECT request_fingerprint, response_status, response_body
		 FROM idempotency_claims WHERE key_hash = ? AND expires_at_ms > ?`,
		keyHash, time.Now().UnixMilli()).Scan(&fingerprint, &st, &bd)
	if err != nil {
		return "", 0, "", false
	}
	return fingerprint, int(st.Int64), bd.String, true
}

func (DBStore) IdempotencyStore(ctx context.Context, keyHash, fingerprint string, status int, body string) {
	now := time.Now()
	_, _ = db.From(ctx).ExecContext(ctx,
		"DELETE FROM idempotency_claims WHERE key_hash = ?", keyHash)
	_, _ = db.From(ctx).ExecContext(ctx,
		`INSERT INTO idempotency_claims
		 (key_hash, request_fingerprint, response_status, response_body, execution_id, created_at_ms, expires_at_ms)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		keyHash, fingerprint, status, body, newID("exec_"),
		now.UnixMilli(), now.Add(24*time.Hour).UnixMilli())
}

// ResponseCacheGet/Put implement the opt-in exact-match cache
// over the original response_cache table.
func (DBStore) ResponseCacheGet(ctx context.Context, cacheKey string) (body, platform, modelID string, in, out int64, found bool) {
	err := db.From(ctx).QueryRowContext(ctx,
		`SELECT body_json, platform, model_id, prompt_tokens, completion_tokens
		 FROM response_cache WHERE cache_key = ? AND expires_at_ms > ?`,
		cacheKey, time.Now().UnixMilli()).Scan(&body, &platform, &modelID, &in, &out)
	if err != nil {
		return "", "", "", 0, 0, false
	}
	_, _ = db.From(ctx).ExecContext(ctx,
		`UPDATE response_cache SET hit_count = hit_count + 1, last_hit_at_ms = ?
		 WHERE cache_key = ?`, time.Now().UnixMilli(), cacheKey)
	return body, platform, modelID, in, out, true
}

func (DBStore) ResponseCachePut(ctx context.Context, cacheKey, body, platform, modelID string, in, out int64, ttl time.Duration) {
	now := time.Now()
	// No unique index on cache_key in the original schema, so
	// ON CONFLICT would error: delete + insert instead.
	_, _ = db.From(ctx).ExecContext(ctx,
		"DELETE FROM response_cache WHERE cache_key = ?", cacheKey)
	_, _ = db.From(ctx).ExecContext(ctx,
		`INSERT INTO response_cache
		 (cache_key, body_json, platform, model_id, prompt_tokens, completion_tokens, hit_count, created_at_ms, last_hit_at_ms, expires_at_ms)
		 VALUES (?, ?, ?, ?, ?, ?, 0, ?, ?, ?)`,
		cacheKey, body, platform, modelID, in, out,
		now.UnixMilli(), now.UnixMilli(), now.Add(ttl).UnixMilli())
}

// KeyPlatforms reports platforms holding at least one enabled
// key, for listing availability and the auto context window.
func (DBStore) KeyPlatforms(ctx context.Context) (map[string]bool, error) {
	q := db.From(ctx)
	rows, err := q.QueryContext(ctx, `SELECT DISTINCT platform FROM api_keys WHERE enabled = 1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var platform string
		if err := rows.Scan(&platform); err != nil {
			return nil, err
		}
		out[platform] = true
	}
	return out, rows.Err()
}

// ProfileContextModels reports enabled profile models per
// profile name, for the auto:<profile> advertised window
// (context_max.go filters to servable rows itself).
func (DBStore) ProfileContextModels(ctx context.Context) (map[string][]Model, error) {
	q := db.From(ctx)
	rows, err := q.QueryContext(ctx, `
		SELECT p.name, m.id, m.platform, m.model_id,
		       COALESCE(m.context_window, 0), COALESCE(m.supports_tools, 0),
		       m.tpm_limit
		FROM profiles p
		JOIN profile_models pm ON pm.profile_id = p.id AND pm.enabled = 1
		JOIN models m ON m.id = pm.model_db_id AND m.enabled = 1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]Model{}
	for rows.Next() {
		var name string
		var m Model
		var tools int64
		var tpm *int64
		if err := rows.Scan(&name, &m.DBID, &m.Platform, &m.ModelID,
			&m.ContextWindow, &tools, &tpm); err != nil {
			return nil, err
		}
		m.SupportsTools = tools != 0
		m.TPMLimit = tpm
		out[name] = append(out[name], m)
	}
	return out, rows.Err()
}
