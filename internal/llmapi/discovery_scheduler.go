package llmapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Descubrimiento programado de modelos (punto 2, §61).
//
// Cada gollm_discovery_hours (24 por defecto, 0 apaga) se pide el
// /models gratuito de las plataformas elegibles con key
// utilizable y se registran los modelos de chat nuevos con
// source='discovered'. Elegibles por defecto, como el original:
// longcat y siliconflow (sin filas en el catálogo firmado) más
// custom (relays del dueño, que cambian cada semana). La lista se
// cambia en Ajustes (gollm_discovery_platforms, CSV; 'all' = toda
// plataforma con adaptador y key).
//
// Seguridad de cuota: solo se auto-habilita lo claramente gratis
// (id :free/-free o precio cero declarado); el resto queda
// registrado deshabilitado para revisión en Modelos, nunca entra
// a auto gastando saldo. No-chat (TTS/embed/rerank), tombstones y
// marcas sin acceso se respetan: no se resucita nada. Nada se
// borra ni se deshabilita por ausencia (eso es Revisar modelos).

var discoveryOnce sync.Once

func StartDiscoveryScheduler(dbPath string, open func(string) (*sql.DB, error)) {
	discoveryOnce.Do(func() {
		go func() {
			pool, err := open(dbPath)
			if err != nil {
				slog.Warn("discovery scheduler not started", "db", dbPath, "error", err)
				return
			}
			defer pool.Close()
			last := time.Now()
			for {
				time.Sleep(5 * time.Minute)
				hours := settingInt(pool, "gollm_discovery_hours", 24)
				if hours > 0 && time.Since(last) >= time.Duration(hours)*time.Hour {
					last = time.Now()
					svc := &Service{Store: struct{ Store }{DBStore{}}}
					RunDiscoveryPass(context.Background(), pool, svc)
				}
			}
		}()
	})
}

func discoveryPlatforms(pool *sql.DB) map[string]bool {
	var raw string
	_ = pool.QueryRow("SELECT value FROM settings WHERE key = 'gollm_discovery_platforms'").Scan(&raw)
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return map[string]bool{"longcat": true, "siliconflow": true, "custom": true}
	}
	if strings.EqualFold(raw, "all") {
		out := map[string]bool{}
		for name := range Platforms {
			out[name] = true
		}
		return out
	}
	out := map[string]bool{}
	for _, part := range strings.Split(raw, ",") {
		if p := strings.ToLower(strings.TrimSpace(part)); p != "" {
			out[p] = true
		}
	}
	return out
}

type discoveredEntry struct {
	ID            string
	ContextWindow int64
	Free          bool
}

func discoveredFree(id string, pricingFree bool) bool {
	lower := strings.ToLower(id)
	return pricingFree || strings.HasSuffix(lower, ":free") ||
		strings.HasSuffix(lower, "-free") || strings.Contains(lower, "/free") ||
		strings.HasPrefix(lower, "free-") || strings.HasPrefix(lower, "free/")
}

func parseDiscoveredEntries(body []byte) []discoveredEntry {
	var envelope struct {
		Data []struct {
			ID            string `json:"id"`
			ContextLength int64  `json:"context_length"`
			ContextWindow int64  `json:"context_window"`
			Free          *bool  `json:"free"`
			Pricing       *struct {
				Prompt     string `json:"prompt"`
				Completion string `json:"completion"`
			} `json:"pricing"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &envelope) != nil {
		// Forma {models:[...]} de algunos relays.
		listed, ok := parseListedModelIDs(body)
		if !ok {
			return nil
		}
		out := make([]discoveredEntry, 0, len(listed))
		for id := range listed {
			out = append(out, discoveredEntry{ID: id, Free: discoveredFree(id, false)})
		}
		return out
	}
	out := make([]discoveredEntry, 0, len(envelope.Data))
	for _, m := range envelope.Data {
		if m.ID == "" || len(m.ID) > 256 {
			continue
		}
		ctxWin := m.ContextLength
		if ctxWin == 0 {
			ctxWin = m.ContextWindow
		}
		pricingFree := m.Free != nil && *m.Free
		if m.Pricing != nil {
			p, errP := strconv.ParseFloat(m.Pricing.Prompt, 64)
			c, errC := strconv.ParseFloat(m.Pricing.Completion, 64)
			if errP == nil && errC == nil && p == 0 && c == 0 {
				pricingFree = true
			}
		}
		out = append(out, discoveredEntry{ID: m.ID, ContextWindow: ctxWin, Free: discoveredFree(m.ID, pricingFree)})
		if len(out) >= 500 {
			break
		}
	}
	return out
}

func (s *Service) fetchDiscovered(ctx context.Context, key Key) ([]discoveredEntry, bool) {
	ctx = s.withEgressFor(ctx, nil, &key)
	platformDef, ok := Platforms[key.Platform]
	if !ok {
		return nil, false
	}
	plain, err := s.decrypt(key)
	if err != nil || plain == "" {
		return nil, false
	}
	base := platformDef.BaseURL
	if key.BaseURL != nil && *key.BaseURL != "" {
		base = *key.BaseURL
	}
	if base == "" {
		return nil, false
	}
	bearer := plain
	if key.Platform == "cloudflare" {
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
	entries := parseDiscoveredEntries(body)
	return entries, len(entries) > 0
}

// DiscoveryResult resume una pasada.
type DiscoveryResult struct {
	KeysChecked int
	Registered  int
	Enabled     int
	Skipped     int
}

// RunDiscoveryPass ejecuta una pasada completa y la registra en
// settings gollm_discovery_last (JSON con fecha y conteos).
func RunDiscoveryPass(ctx context.Context, pool *sql.DB, svc *Service) DiscoveryResult {
	var result DiscoveryResult
	eligible := discoveryPlatforms(pool)
	rows, err := pool.QueryContext(ctx, `
		SELECT id, platform, label, encrypted_key, iv, auth_tag, base_url, status
		FROM api_keys WHERE enabled = 1 AND status != 'invalid' ORDER BY id ASC`)
	if err != nil {
		return result
	}
	var keys []Key
	for rows.Next() {
		var k Key
		var baseURL sql.NullString
		if rows.Scan(&k.ID, &k.Platform, &k.Label, &k.EncryptedKey, &k.IV, &k.AuthTag, &baseURL, &k.Status) != nil {
			continue
		}
		if !eligible[k.Platform] {
			continue
		}
		if baseURL.Valid {
			k.BaseURL = &baseURL.String
		}
		keys = append(keys, k)
	}
	rows.Close()
	// Una key por plataforma (custom: una por endpoint).
	seenEndpoint := map[string]bool{}
	for _, key := range keys {
		endpoint := key.Platform
		if key.Platform == "custom" && key.BaseURL != nil {
			endpoint = "custom:" + *key.BaseURL
		}
		if seenEndpoint[endpoint] {
			continue
		}
		seenEndpoint[endpoint] = true
		entries, ok := svc.fetchDiscovered(ctx, key)
		if !ok {
			continue
		}
		result.KeysChecked++
		for _, entry := range entries {
			reg, enabled := registerDiscovered(ctx, pool, key, entry)
			if reg {
				result.Registered++
				if enabled {
					result.Enabled++
				}
			} else {
				result.Skipped++
			}
		}
	}
	summary, _ := json.Marshal(map[string]any{
		"at": time.Now().UTC().Format(time.RFC3339), "keys": result.KeysChecked,
		"registered": result.Registered, "enabled": result.Enabled, "skipped": result.Skipped,
	})
	_, _ = pool.ExecContext(ctx, `
		INSERT INTO settings (key, value) VALUES ('gollm_discovery_last', ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, string(summary))
	if result.Registered > 0 {
		slog.Info("descubrimiento programado", "registrados", result.Registered, "habilitados", result.Enabled)
		LogEventPool(ctx, pool, "info", "discovery", "", "", "discovery_pass",
			"descubrimiento programado: registrados y habilitados según resumen gollm_discovery_last")
	}
	return result
}

func registerDiscovered(ctx context.Context, pool *sql.DB, key Key, entry discoveredEntry) (registered, enabled bool) {
	modelID := strings.TrimSpace(entry.ID)
	if modelID == "" || ModeloNoChat(modelID) != "" {
		return false, false
	}
	// Tombstone o marca sin acceso: no resucitar por descubrimiento.
	var tomb int
	_ = pool.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM catalog_model_tombstones
		WHERE kind = 'chat' AND platform = ? AND model_id = ?`, key.Platform, modelID).Scan(&tomb)
	if tomb > 0 {
		return false, false
	}
	var raw string
	_ = pool.QueryRowContext(ctx, "SELECT value FROM settings WHERE key = ?", SinAccesoSetting).Scan(&raw)
	if _, marked := ParseSinAcceso(raw)[SinAccesoKey(key.Platform, modelID)]; marked {
		return false, false
	}
	scope := ""
	var keyID any
	sizeLabel := ""
	if key.Platform == "custom" {
		if key.BaseURL != nil {
			scope = strings.TrimSuffix(strings.TrimSpace(*key.BaseURL), "/")
		}
		keyID = key.ID
		sizeLabel = "Custom"
	}
	var existing int64
	err := pool.QueryRowContext(ctx,
		"SELECT id FROM models WHERE platform = ? AND model_id = ? AND endpoint_scope = ?",
		key.Platform, modelID, scope).Scan(&existing)
	if err == nil {
		return false, false // ya registrado: no tocar la decisión del dueño
	}
	enabledInt := 0
	if entry.Free && key.Platform != "ollama" {
		enabledInt = 1
	}
	vision := 0
	if ModeloConVisionConocida(modelID) {
		vision = 1
	}
	var ctxWin any
	if entry.ContextWindow > 0 {
		ctxWin = entry.ContextWindow
	}
	res, err := pool.ExecContext(ctx, `
		INSERT INTO models
			(platform, model_id, display_name, intelligence_rank, speed_rank, size_label,
			 context_window, enabled, supports_vision, key_id, supports_tools, source, endpoint_scope)
		VALUES (?, ?, ?, 50, 5, ?, ?, ?, ?, ?, 1, 'discovered', ?)`,
		key.Platform, modelID, modelID, sizeLabel, ctxWin, enabledInt, vision, keyID, scope)
	if err != nil {
		return false, false
	}
	modelDBID, _ := res.LastInsertId()
	if enabledInt == 1 {
		_, _ = pool.ExecContext(ctx, `
			INSERT INTO fallback_config (model_db_id, priority, enabled)
			VALUES (?, (SELECT COALESCE(MAX(priority), 0) + 1 FROM fallback_config), 1)`, modelDBID)
		_ = EnsureModelInProfiles(ctx, pool, modelDBID)
	}
	return true, enabledInt == 1
}
