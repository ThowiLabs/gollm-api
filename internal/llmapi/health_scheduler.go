package llmapi

import (
	"context"
	"database/sql"
	"log/slog"
	"strconv"
	"sync"
	"time"
)

// Health scheduler (§39): periodically probes every enabled key
// with the cheapest authenticated call (ProbeKey) and persists
// status, so a dead key is discovered before a real request
// spends itself on it. Interval from settings
// health_interval_minutes (default 30, 0 = off). Probes are
// free reads (GET /models, TokenHarbor allowance), never
// generations.

var healthOnce sync.Once

func StartHealthScheduler(dbPath string, open func(string) (*sql.DB, error)) {
	healthOnce.Do(func() {
		go func() {
			pool, err := open(dbPath)
			if err != nil {
				slog.Warn("health scheduler not started", "db", dbPath, "error", err)
				return
			}
			defer pool.Close()
			for {
				interval := healthInterval(pool)
				if interval > 0 {
					RunHealthTick(context.Background(), pool)
				}
				wait := interval
				if wait <= 0 {
					wait = 5 * time.Minute
				}
				time.Sleep(wait)
			}
		}()
	})
}

func healthInterval(pool *sql.DB) time.Duration {
	var value string
	_ = pool.QueryRow("SELECT value FROM settings WHERE key = 'health_interval_minutes'").Scan(&value)
	if value == "" {
		return 30 * time.Minute
	}
	minutes, err := strconv.Atoi(value)
	if err != nil || minutes < 0 {
		return 30 * time.Minute
	}
	return time.Duration(minutes) * time.Minute
}

// RunHealthTick probes all enabled keys once and persists the
// outcome in the original api_keys health columns.
func RunHealthTick(ctx context.Context, pool *sql.DB) {
	rows, err := pool.QueryContext(ctx,
		`SELECT id, platform, label, encrypted_key, iv, auth_tag, base_url, status
		 FROM api_keys WHERE enabled = 1 ORDER BY id`)
	if err != nil {
		return
	}
	var keys []Key
	for rows.Next() {
		var k Key
		var baseURL sql.NullString
		if err := rows.Scan(&k.ID, &k.Platform, &k.Label, &k.EncryptedKey,
			&k.IV, &k.AuthTag, &baseURL, &k.Status); err != nil {
			continue
		}
		if baseURL.Valid {
			k.BaseURL = &baseURL.String
		}
		keys = append(keys, k)
	}
	rows.Close()
	// Store envuelto solo con la interfaz base: el sondeo custom
	// de decisión lee catálogo vía db.From(ctx), que panica sin
	// contexto de petición y marcaba TODA key custom (Numes,
	// Naga…) como error en cada tick (§47). Sin DecisionStore,
	// probeCustomKey no aplica y manda el sondeo GET /models.
	svc := &Service{Store: struct{ Store }{DBStore{}}}
	now := time.Now().UTC().Format("2006-01-02 15:04:05")
	for _, key := range keys {
		// A probe must never take the server down: the custom
		// probe path reads catalog rows through db.From, which
		// panics on the scheduler's background context.
		result := func() (result ProbeResult) {
			defer func() {
				if r := recover(); r != nil {
					slog.Warn("health probe panicked", "key", key.ID, "platform", key.Platform, "panic", r)
					result = ProbeResult{Status: "error", Error: "sondeo de salud interrumpido"}
				}
			}()
			return svc.ProbeKey(ctx, key)
		}()
		var healthyAt, basis any
		if result.Status == "healthy" {
			healthyAt = now
			basis = "models_only"
		}
		status := result.Status
		if result.Saturated || result.Error == "sondeo de salud interrumpido" {
			// Saturación o sondeo interrumpido (§47): no es error
			// de la key; se conserva el estado anterior (una key
			// sana sigue sana) y solo se anota el diagnóstico.
			status = key.Status
			if status == "" || status == "error" {
				// Un 'error' previo pudo ser esta misma saturación
				// o el sondeo interrumpido: queda sin confirmar.
				status = "unknown"
			}
		}
		_, _ = pool.ExecContext(ctx,
			`UPDATE api_keys SET status = ?, last_checked_at = ?,
			 last_healthy_at = COALESCE(?, last_healthy_at),
			 last_health_error = ?, verification_basis = COALESCE(?, verification_basis)
			 WHERE id = ?`,
			status, now, healthyAt, result.Error, basis, key.ID)
	}
}
