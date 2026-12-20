package llmapi

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Fallos transitorios de red en sondeos y lecturas de cuota: un
// timeout, DNS/TLS, conexión cortada o 5xx del proveedor no prueba
// que la key esté mal. Se reintenta con backoff, se conserva el
// estado anterior y solo tras fallos seguidos (o 401/403 real) se
// marca error/alerta. Sin esto, una red inestable dejaba claves
// sanas en "error" y el Panel gritaba cuota ilegible/agotada.
const (
	TransientPrefix         = "transitorio (red/timeout, no es error de la key): "
	TransientRepeatedPrefix = "transitorio repetido"
	TransientFailureLimit   = 3
	healthTransientSetting  = "gollm_health_transient_failures"
)

var transientRetryDelays = []time.Duration{400 * time.Millisecond, 1200 * time.Millisecond}

func IsTransientHTTPStatus(status int) bool {
	switch status {
	case 408, 425, 429, 500, 502, 503, 504, 520, 521, 522, 523, 524, 529:
		return true
	}
	return false
}

func IsAuthHTTPStatus(status int) bool { return status == 401 || status == 403 }

func IsTransientErrorText(text string) bool {
	lower := strings.ToLower(text)
	if strings.HasPrefix(lower, strings.ToLower(TransientPrefix)) ||
		strings.HasPrefix(lower, TransientRepeatedPrefix) {
		return true
	}
	for _, needle := range []string{
		"context deadline exceeded", "deadline exceeded", "context canceled",
		"client.timeout", "timeout", "timed out", "i/o timeout",
		"no such host", "server misbehaving", "temporary failure in name resolution",
		"connection refused", "connection reset", "connection aborted",
		"broken pipe", "unexpected eof", "eof", "tls handshake",
		"network is unreachable", "no route to host", "dial tcp", "dial udp",
		"sin respuesta del proveedor", "no responde:", "sondeo de salud interrumpido",
		"http 408", "http 425", "http 429", "http 500", "http 502",
		"http 503", "http 504", "http 520", "http 521", "http 522",
		"http 523", "http 524", "http 529",
		"temporarily unavailable", "service unavailable", "bad gateway",
		"gateway timeout", "internal server error",
	} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

func IsAuthErrorText(text string) bool {
	lower := strings.ToLower(text)
	return strings.Contains(lower, "http 401") || strings.Contains(lower, "http 403") ||
		strings.Contains(lower, "rechazó la clave") || strings.Contains(lower, "rechazo la clave") ||
		strings.Contains(lower, "invalid api key") || strings.Contains(lower, "invalid_api_key") ||
		strings.Contains(lower, "unauthorized") || strings.Contains(lower, "forbidden")
}

func transientMessage(message string) string {
	message = strings.TrimSpace(message)
	if strings.HasPrefix(message, TransientPrefix) {
		return message
	}
	return TransientPrefix + message
}

func IsTransientHealthError(text string) bool {
	return IsTransientErrorText(text) && !IsAuthErrorText(text) &&
		!strings.HasPrefix(strings.ToLower(text), TransientRepeatedPrefix)
}

func sleepTransient(ctx context.Context, delay time.Duration) bool {
	if delay <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// retryTransient ejecuta fn hasta 3 veces si el resultado se marca
// transitorio; entre intentos espera con backoff. El contexto del
// llamador manda: si se cancela, no se sigue reintentando.
func retryTransient[T any](ctx context.Context, fn func() (T, bool)) (T, int) {
	var last T
	for attempt := 1; attempt <= TransientFailureLimit; attempt++ {
		result, transient := fn()
		last = result
		if !transient || attempt == TransientFailureLimit {
			return last, attempt
		}
		if !sleepTransient(ctx, transientRetryDelays[attempt-1]) {
			return last, attempt
		}
	}
	return last, TransientFailureLimit
}

// Contador en memoria de lecturas de cuota transitorias seguidas
// por ámbito (provider+key+endpoint). Solo cuentan fetches reales,
// no aciertos de caché; un éxito o un 401/403 lo reinicia.
var quotaTransientFailures = struct {
	sync.Mutex
	counts map[string]int
}{counts: map[string]int{}}

func RecordQuotaTransientFailure(scope string) int {
	quotaTransientFailures.Lock()
	defer quotaTransientFailures.Unlock()
	quotaTransientFailures.counts[scope]++
	return quotaTransientFailures.counts[scope]
}

func ResetQuotaTransientFailure(scope string) {
	quotaTransientFailures.Lock()
	defer quotaTransientFailures.Unlock()
	delete(quotaTransientFailures.counts, scope)
}

func QuotaTransientFailureCount(scope string) int {
	quotaTransientFailures.Lock()
	defer quotaTransientFailures.Unlock()
	return quotaTransientFailures.counts[scope]
}

func quotaFailureScope(platform string, keyID int64, endpoint string) string {
	return platform + "|" + strconv.FormatInt(keyID, 10) + "|" + endpoint
}

// QuotaFailuresFor es el peor contador de lecturas transitorias
// seguidas de una key entre sus endpoints: un éxito en otro
// endpoint del mismo provider no borra el fallo repetido de uno.
func QuotaFailuresFor(platform string, keyID int64) int {
	prefix := platform + "|" + strconv.FormatInt(keyID, 10) + "|"
	quotaTransientFailures.Lock()
	defer quotaTransientFailures.Unlock()
	worst := 0
	for scope, count := range quotaTransientFailures.counts {
		if strings.HasPrefix(scope, prefix) && count > worst {
			worst = count
		}
	}
	return worst
}

// PersistProbeResult guarda el veredicto de un sondeo aplicando la
// regla transitoria: conserva el estado previo, cuenta fallos
// seguidos en settings (sin tablas nuevas, Nivel B intacto) y solo
// al tercer fallo seguido degrada a error. Devuelve el estado
// efectivo para la UI ("transitorio" si aún no es error).
func PersistProbeResult(ctx context.Context, q Querier, key Key, result ProbeResult) (string, error) {
	now := time.Now().UTC().Format("2006-01-02 15:04:05")
	counts := map[string]int{}
	var raw string
	_ = q.QueryRowContext(ctx, "SELECT value FROM settings WHERE key = ?", healthTransientSetting).Scan(&raw)
	if raw != "" {
		_ = json.Unmarshal([]byte(raw), &counts)
	}
	id := strconv.FormatInt(key.ID, 10)
	status := result.Status
	healthError := result.Error
	effective := result.Status
	var healthyAt, basis any
	clearBasis := 0

	switch {
	case result.Status == "healthy":
		delete(counts, id)
		healthyAt, basis = now, "models_only"
		healthError = ""
	case result.Status == "invalid" || IsAuthErrorText(result.Error):
		// 401/403 real: manda aunque el texto mencione timeout.
		status = "invalid"
		effective = "invalid"
		delete(counts, id)
		clearBasis = 1
	case result.Saturated:
		// Saturación: conserva estado, no cuenta como fallo de red.
		status = preservedProbeStatus(key.Status)
		effective = "saturado"
	case result.Transient || IsTransientHealthError(result.Error):
		counts[id]++
		healthError = transientMessage(result.Error)
		if counts[id] >= TransientFailureLimit {
			status = "error"
			effective = "error"
			healthError = fmt.Sprintf("%s (%d fallos seguidos de red/timeout): %s",
				TransientRepeatedPrefix, counts[id], strings.TrimPrefix(healthError, TransientPrefix))
		} else {
			status = preservedProbeStatus(key.Status)
			effective = "transitorio"
		}
	default:
		// Invalid (401/403) o error real de configuración: manda.
		delete(counts, id)
	}

	if enc, err := json.Marshal(counts); err == nil {
		_, _ = q.ExecContext(ctx,
			`INSERT INTO settings (key, value) VALUES (?, ?)
			 ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
			healthTransientSetting, string(enc))
	}
	var healthArg any
	if healthError != "" {
		healthArg = healthError
	}
	_, err := q.ExecContext(ctx,
		`UPDATE api_keys SET status = ?, last_checked_at = ?,
		 last_healthy_at = COALESCE(?, last_healthy_at),
		 last_health_error = ?,
		 verification_basis = CASE WHEN ? THEN NULL
			ELSE COALESCE(verification_basis, ?) END
		 WHERE id = ?`,
		status, now, healthyAt, healthArg, clearBasis, basis, key.ID)
	return effective, err
}

func preservedProbeStatus(previous string) string {
	switch previous {
	case "healthy", "unknown", "invalid":
		return previous
	default:
		// Un "error" previo pudo ser el mismo fallo transitorio
		// (filas legacy con context deadline): queda sin confirmar.
		return "unknown"
	}
}
