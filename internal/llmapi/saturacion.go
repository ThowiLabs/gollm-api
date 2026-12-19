package llmapi

import (
	"context"
	"strings"
	"time"
)

// Saturación transitoria del proveedor (§47): relays gratuitos
// compartidos (Numes, Naga y similares) rechazan por carga de
// otros usuarios con 429, 503/529 overloaded o frases de rate
// limit/capacidad en otro 4xx/5xx. Eso no es una key muerta ni
// un modelo roto: se reintenta la misma key con espera, se hace
// failover a otra key/modelo y el cooldown es corto. Nunca marca
// la key como inválida/error permanente ni penaliza el modelo en
// el ranking de routing. Error real sigue siendo 401/403 (key),
// 404/410 (modelo) y 400 de la petición sin frase de saturación.

const saturationPrefix = "saturado (transitorio, no es error de la key): "

// saturationCooldownCap acota el bench por saturación: aunque el
// proveedor pida un Retry-After de horas, la carga de terceros
// baja en minutos y banquear un día dejaba el modelo fuera.
const saturationCooldownCap = 5 * time.Minute

func isSaturation(status int, message string) bool {
	switch status {
	case 429, 503, 529:
		return true
	case 401, 403, 404, 410:
		return false
	}
	if status < 400 {
		return false
	}
	lower := strings.ToLower(message)
	for _, needle := range []string{
		"rate limit", "rate-limit", "rate limited", "ratelimit",
		"too many requests", "too many concurrent",
		"concurrency limit", "overloaded", "over capacity",
		"at capacity", "capacity exceeded", "saturad",
		"temporarily unavailable", "service unavailable",
		"try again later", "try again in", "no endpoints available",
		"upstream is busy", "server is busy", "provider is busy",
		"demasiadas solicitudes", "limite de solicitudes",
		"límite de solicitudes",
	} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

func saturationMessage(message string) string {
	if strings.HasPrefix(message, saturationPrefix) {
		return message
	}
	return saturationPrefix + message
}

// benchSaturation enfría (platform, model, key) poco tiempo tras
// agotar los reintentos: Retry-After del proveedor acotado a
// [30s, 5min], 60s sin Retry-After.
func (s *Service) benchSaturation(ctx context.Context, model Model, keyID int64, retryAfterSec int64) {
	dur := time.Minute
	if retryAfterSec > 0 {
		dur = time.Duration(retryAfterSec) * time.Second
		if dur < 30*time.Second {
			dur = 30 * time.Second
		}
		if dur > saturationCooldownCap {
			dur = saturationCooldownCap
		}
	}
	until := s.now().Add(dur).UnixMilli()
	if cs, ok := s.Store.(interface {
		CooldownSource(ctx context.Context, platform, modelID string, keyID int64, untilMs int64, source string)
	}); ok {
		cs.CooldownSource(ctx, model.Platform, model.ModelID, keyID, until, "heuristic")
		return
	}
	s.Store.Cooldown(ctx, model.Platform, model.ModelID, keyID, until)
}
