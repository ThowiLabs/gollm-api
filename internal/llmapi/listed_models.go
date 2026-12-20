package llmapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

// listedModelIDs lee el /models gratuito de una plataforma con su
// primera key habilitada. ok=false cuando no hay evidencia (sin
// key, sin adaptador, error de red o HTTP no 2xx): quien llama no
// debe tocar nada en ese caso.
func (s *Service) listedModelIDs(ctx context.Context, pool *sql.DB, platform string) (map[string]bool, bool) {
	platformDef, ok := Platforms[platform]
	if !ok || platform == "custom" {
		return nil, false
	}
	var key Key
	var baseURL sql.NullString
	err := pool.QueryRowContext(ctx, `
		SELECT id, platform, label, encrypted_key, iv, auth_tag, base_url, status,
		       COALESCE(proxy_encrypted,''), COALESCE(proxy_iv,''), COALESCE(proxy_auth_tag,'')
		FROM api_keys WHERE platform = ? AND enabled = 1 AND status != 'invalid'
		ORDER BY id ASC LIMIT 1`, platform).
		Scan(&key.ID, &key.Platform, &key.Label, &key.EncryptedKey, &key.IV, &key.AuthTag, &baseURL, &key.Status, &key.ProxyEncrypted, &key.ProxyIV, &key.ProxyAuthTag)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		// BD sin columnas proxy_* (esquema parcial): sin proxy por key.
		err = pool.QueryRowContext(ctx, `
			SELECT id, platform, label, encrypted_key, iv, auth_tag, base_url, status
			FROM api_keys WHERE platform = ? AND enabled = 1 AND status != 'invalid'
			ORDER BY id ASC LIMIT 1`, platform).
			Scan(&key.ID, &key.Platform, &key.Label, &key.EncryptedKey, &key.IV, &key.AuthTag, &baseURL, &key.Status)
	}
	if err != nil {
		return nil, false
	}
	ctx = s.withEgressFor(ctx, nil, &key)
	plain, err := s.decrypt(key)
	if err != nil || plain == "" {
		return nil, false
	}
	base := platformDef.BaseURL
	if baseURL.Valid && baseURL.String != "" {
		base = baseURL.String
	}
	bearer := plain
	if platform == "cloudflare" {
		account, token, err := parseCloudflareKey(plain)
		if err != nil {
			return nil, false
		}
		bearer = token
		base = strings.Replace(base, "{account}", account, 1)
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+"/models", nil)
	if err != nil {
		return nil, false
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	for name, value := range platformDef.Headers {
		req.Header.Set(name, value)
	}
	resp, err := s.clientCtx(ctx).Do(req)
	if err != nil {
		return nil, false
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, false
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, false
	}
	return parseListedModelIDs(body)
}

func parseListedModelIDs(body []byte) (map[string]bool, bool) {
	var envelope struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
		Models []json.RawMessage `json:"models"`
	}
	if json.Unmarshal(body, &envelope) != nil {
		return nil, false
	}
	out := map[string]bool{}
	for _, m := range envelope.Data {
		if m.ID != "" {
			out[m.ID] = true
		}
	}
	for _, raw := range envelope.Models {
		var asString string
		if json.Unmarshal(raw, &asString) == nil && asString != "" {
			out[asString] = true
			continue
		}
		var asObject struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		}
		if json.Unmarshal(raw, &asObject) == nil {
			if asObject.ID != "" {
				out[asObject.ID] = true
			}
			if asObject.Name != "" {
				out[strings.TrimPrefix(asObject.Name, "models/")] = true
			}
		}
	}
	if len(out) == 0 {
		return nil, false
	}
	return out, true
}
