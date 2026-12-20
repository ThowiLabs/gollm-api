package llmapi

import (
	"context"
	"database/sql"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Sondeo de cooldown y retiro programado (punto 1, §60).
//
// Cooldown: los bench heurísticos (source='heuristic', nuestra
// estimación) se sondean con la lectura gratuita de salud
// (ProbeKey: GET /models o equivalente) cuando ya se sirvió la
// mitad del bench; si la key responde sana, sus cooldowns
// heurísticos se levantan antes de tiempo. Los bench con fuente
// autoritativa (credit/cuota con Retry-After) nunca se sondean ni
// se levantan: son hechos declarados por el provider. Un sondeo
// fallido no extiende el bench; solo retrasa el siguiente sondeo
// con backoff exponencial en memoria. Máximo 5 keys por pasada.
//
// Retiro: las marcas de modelo sin acceso (§54) y las tombstones
// del catálogo se revisan periódicamente contra el /models
// gratuito del provider: si el modelo vuelve a listarse, se
// levanta la marca y se rehabilita la fila y su fallback; si no
// aparece, sigue retirado. Nada se borra. Sin key utilizable de
// la plataforma no se toca nada (no hay evidencia).

var cooldownProbeOnce sync.Once

var cooldownProbeState = struct {
	sync.Mutex
	nextTry map[int64]time.Time
	fails   map[int64]int
}{nextTry: map[int64]time.Time{}, fails: map[int64]int{}}

func resetCooldownProbeState() {
	cooldownProbeState.Lock()
	defer cooldownProbeState.Unlock()
	cooldownProbeState.nextTry = map[int64]time.Time{}
	cooldownProbeState.fails = map[int64]int{}
}

// StartCooldownProbeScheduler arranca el sondeo de cooldown (cada
// minuto) y la revisión de retiros (cada
// gollm_retirement_review_hours, vacío=24, 0=apagado). El sondeo
// se apaga con settings gollm_cooldown_probe=0.
func StartCooldownProbeScheduler(dbPath string, open func(string) (*sql.DB, error)) {
	cooldownProbeOnce.Do(func() {
		go func() {
			pool, err := open(dbPath)
			if err != nil {
				slog.Warn("cooldown probe not started", "db", dbPath, "error", err)
				return
			}
			defer pool.Close()
			lastRetirement := time.Now()
			for {
				time.Sleep(time.Minute)
				if settingBool(pool, "gollm_cooldown_probe", true) {
					svc := &Service{Store: struct{ Store }{DBStore{}}}
					RunCooldownProbePass(context.Background(), pool, svc, time.Now())
				}
				hours := settingInt(pool, "gollm_retirement_review_hours", 24)
				if hours > 0 && time.Since(lastRetirement) >= time.Duration(hours)*time.Hour {
					lastRetirement = time.Now()
					svc := &Service{Store: struct{ Store }{DBStore{}}}
					RunRetirementReview(context.Background(), pool, svc, time.Now())
				}
			}
		}()
	})
}

func settingBool(pool *sql.DB, key string, def bool) bool {
	var v string
	_ = pool.QueryRow("SELECT value FROM settings WHERE key = ?", key).Scan(&v)
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "":
		return def
	case "0", "false", "off", "no":
		return false
	default:
		return true
	}
}

func settingInt(pool *sql.DB, key string, def int) int {
	var v string
	_ = pool.QueryRow("SELECT value FROM settings WHERE key = ?", key).Scan(&v)
	if strings.TrimSpace(v) == "" {
		return def
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n < 0 {
		return def
	}
	return n
}

// probeableCooldown es una fila heurística lista para sondear.
type probeableCooldown struct {
	KeyID     int64
	ExpiresMs int64
	SetAtMs   int64
}

// cooldownProbeEligible: bench heurístico vigente con al menos la
// mitad servida (o sin set_at y menos de 5 min restantes).
func cooldownProbeEligible(c probeableCooldown, now time.Time) bool {
	nowMs := now.UnixMilli()
	if c.ExpiresMs <= nowMs {
		return false
	}
	if c.SetAtMs <= 0 {
		return c.ExpiresMs-nowMs <= 5*60*1000
	}
	total := c.ExpiresMs - c.SetAtMs
	if total <= 0 {
		return false
	}
	return nowMs-c.SetAtMs >= total/2
}

// RunCooldownProbePass sondea hasta 5 keys con cooldown heurístico
// elegible y levanta sus bench si la key está sana. Devuelve
// cuántas keys se sondearon y cuántos cooldowns se levantaron.
func RunCooldownProbePass(ctx context.Context, pool *sql.DB, svc *Service, now time.Time) (probed, cleared int) {
	rows, err := pool.QueryContext(ctx, `
		SELECT key_id, expires_at_ms, COALESCE(set_at_ms, 0)
		FROM rate_limit_cooldowns
		WHERE source = 'heuristic' AND expires_at_ms > ?
		ORDER BY expires_at_ms ASC`, now.UnixMilli())
	if err != nil {
		return 0, 0
	}
	seen := map[int64]bool{}
	var keyIDs []int64
	for rows.Next() {
		var c probeableCooldown
		if rows.Scan(&c.KeyID, &c.ExpiresMs, &c.SetAtMs) != nil {
			continue
		}
		if seen[c.KeyID] || !cooldownProbeEligible(c, now) {
			continue
		}
		seen[c.KeyID] = true
		keyIDs = append(keyIDs, c.KeyID)
	}
	rows.Close()
	for _, keyID := range keyIDs {
		if probed >= 5 {
			break
		}
		cooldownProbeState.Lock()
		next, hasNext := cooldownProbeState.nextTry[keyID]
		cooldownProbeState.Unlock()
		if hasNext && now.Before(next) {
			continue
		}
		var key Key
		var baseURL sql.NullString
		err := pool.QueryRowContext(ctx, `
			SELECT id, platform, label, encrypted_key, iv, auth_tag, base_url, status
			FROM api_keys WHERE id = ? AND enabled = 1`, keyID).
			Scan(&key.ID, &key.Platform, &key.Label, &key.EncryptedKey, &key.IV, &key.AuthTag, &baseURL, &key.Status)
		if err != nil {
			continue
		}
		if baseURL.Valid {
			key.BaseURL = &baseURL.String
		}
		probed++
		result := func() (r ProbeResult) {
			defer func() {
				if recover() != nil {
					r = ProbeResult{Status: "error", Error: "sondeo de cooldown interrumpido"}
				}
			}()
			return svc.ProbeKey(ctx, key)
		}()
		cooldownProbeState.Lock()
		if result.Status == "healthy" {
			delete(cooldownProbeState.nextTry, keyID)
			delete(cooldownProbeState.fails, keyID)
		} else {
			cooldownProbeState.fails[keyID]++
			backoff := time.Duration(1<<min(cooldownProbeState.fails[keyID], 5)) * time.Minute
			cooldownProbeState.nextTry[keyID] = now.Add(backoff)
		}
		cooldownProbeState.Unlock()
		if result.Status != "healthy" {
			continue
		}
		res, err := pool.ExecContext(ctx, `
			DELETE FROM rate_limit_cooldowns
			WHERE key_id = ? AND source = 'heuristic' AND expires_at_ms > ?`,
			keyID, now.UnixMilli())
		if err == nil {
			n, _ := res.RowsAffected()
			cleared += int(n)
			if n > 0 {
				slog.Info("cooldown levantado por sondeo", "key", keyID, "platform", key.Platform, "cooldowns", n)
				LogEventPool(ctx, pool, "info", "cooldown_probe", key.Platform, "", "cooldown_cleared",
					"cooldown heurístico levantado por sondeo de salud")
			}
		}
	}
	// Limpieza de bench vencidos: no quedan filas muertas.
	_, _ = pool.ExecContext(ctx, "DELETE FROM rate_limit_cooldowns WHERE expires_at_ms <= ?", now.UnixMilli())
	return probed, cleared
}

// retirementSignal clasifica un error como retiro definitivo
// (410/end-of-life) o probable (404 con frase de retiro), como el
// original: el definitivo retira al momento, el probable exige
// corroboración de otra petición distinta en una hora.
func retirementSignal(status int, message string) string {
	lower := strings.ToLower(message)
	definitive := []string{"end of life", "has been retired", "reached its end", "permanently removed", "decommissioned"}
	for _, needle := range definitive {
		if strings.Contains(lower, needle) && (status == 410 || status == 404) {
			return "definitive"
		}
	}
	if status == 410 {
		return "definitive"
	}
	probable := []string{"no longer available", "model has been retired", "retired model", "deprecated and removed"}
	for _, needle := range probable {
		if strings.Contains(lower, needle) && (status == 404 || status == 403) {
			return "probable"
		}
	}
	return ""
}

var retirementObservations = struct {
	sync.Mutex
	seen map[string][]time.Time
}{seen: map[string][]time.Time{}}

func resetRetirementObservations() {
	retirementObservations.Lock()
	defer retirementObservations.Unlock()
	retirementObservations.seen = map[string][]time.Time{}
}

// noteRetirementSignal registra la señal y dice si toca retirar ya
// (definitiva, o probable corroborada 2 veces en 1 h).
func noteRetirementSignal(platform, modelID string, status int, message string, now time.Time) bool {
	signal := retirementSignal(status, message)
	if signal == "" {
		return false
	}
	if signal == "definitive" {
		return true
	}
	key := platform + "/" + modelID
	retirementObservations.Lock()
	defer retirementObservations.Unlock()
	var recent []time.Time
	for _, at := range retirementObservations.seen[key] {
		if now.Sub(at) <= time.Hour {
			recent = append(recent, at)
		}
	}
	recent = append(recent, now)
	retirementObservations.seen[key] = recent
	return len(recent) >= 2
}

// RunRetirementReview revisa las marcas sin acceso contra el
// /models gratuito de cada plataforma con key utilizable: si el
// modelo vuelve a listarse, levanta marca y rehabilita fila y
// fallback (respetando disabled_by_retirement en perfiles).
// Devuelve cuántos modelos se rehabilitaron.
func RunRetirementReview(ctx context.Context, pool *sql.DB, svc *Service, now time.Time) int {
	var raw string
	_ = pool.QueryRowContext(ctx, "SELECT value FROM settings WHERE key = ?", SinAccesoSetting).Scan(&raw)
	marks := ParseSinAcceso(raw)
	if len(marks) == 0 {
		return 0
	}
	byPlatform := map[string][]string{}
	for key := range marks {
		platform, modelID, ok := strings.Cut(key, "/")
		if ok {
			byPlatform[platform] = append(byPlatform[platform], modelID)
		}
	}
	revived := 0
	for platform, modelIDs := range byPlatform {
		listed, ok := svc.listedModelIDs(ctx, pool, platform)
		if !ok {
			continue // sin evidencia: no tocar
		}
		for _, modelID := range modelIDs {
			if !listed[modelID] {
				continue
			}
			_, _ = pool.ExecContext(ctx, "UPDATE models SET enabled = 1 WHERE platform = ? AND model_id = ?", platform, modelID)
			_, _ = pool.ExecContext(ctx, `
				UPDATE fallback_config SET enabled = 1, disabled_by_retirement = 0
				WHERE model_db_id IN (SELECT id FROM models WHERE platform = ? AND model_id = ?)`, platform, modelID)
			_, _ = pool.ExecContext(ctx, `
				UPDATE profile_models SET enabled = 1, disabled_by_retirement = 0
				WHERE disabled_by_retirement = 1
				  AND model_db_id IN (SELECT id FROM models WHERE platform = ? AND model_id = ?)`, platform, modelID)
			_, _ = pool.ExecContext(ctx, "DELETE FROM catalog_model_tombstones WHERE kind = 'chat' AND platform = ? AND model_id = ?", platform, modelID)
			delete(marks, SinAccesoKey(platform, modelID))
			revived++
			slog.Info("modelo retirado rehabilitado por revisión programada", "platform", platform, "model", modelID)
			LogEventPool(ctx, pool, "info", "retirement_review", platform, modelID, "model_revived",
				"modelo retirado rehabilitado: volvió a listarse en /models")
		}
	}
	if revived > 0 {
		encoded := marshalSinAcceso(marks)
		_, _ = pool.ExecContext(ctx, `
			INSERT INTO settings (key, value) VALUES (?, ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value`, SinAccesoSetting, encoded)
	}
	return revived
}

func marshalSinAcceso(marks map[string]SinAccesoMark) string {
	// JSON estable sin importar encoding/json otra vez en sin_acceso.
	keys := make([]string, 0, len(marks))
	for k := range marks {
		keys = append(keys, k)
	}
	for i := 0; i < len(keys); i++ {
		for j := i + 1; j < len(keys); j++ {
			if keys[j] < keys[i] {
				keys[i], keys[j] = keys[j], keys[i]
			}
		}
	}
	var b strings.Builder
	b.WriteString("{")
	for i, k := range keys {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(strconv.Quote(k))
		b.WriteString(":{\"reason\":")
		b.WriteString(strconv.Quote(marks[k].Reason))
		b.WriteString(",\"at\":")
		b.WriteString(strconv.Quote(marks[k].At))
		b.WriteString("}")
	}
	b.WriteString("}")
	return b.String()
}
