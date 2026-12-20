package llmapi

import (
	"context"
	"encoding/json"
	"strings"
)

// Descarte automático de modelos sin acceso (§54): cuando un
// provider responde 404 «modelo no encontrado» o 403 «sin
// acceso a este modelo» en un intento de chat, el modelo sale
// de auto y del picker al momento (enabled=0 en la fila y en
// fallback, sin borrar nada) y queda marcado en settings con
// motivo y fecha. Si vuelve a aparecer usable en el /models
// del provider, «Revisar modelos» lo propone para reactivar
// (limpiar/importar quita la marca y rehabilita).
//
// No se descarta por saturación (§47), ni por 401/403 de key
// inválida, ni por «no endpoints found that support image
// input» (eso es visión, no acceso al modelo).

// SinAccesoSetting guarda el mapa JSON de marcas:
// "plataforma/model_id" -> {reason, at}.
const SinAccesoSetting = "gollm_modelos_sin_acceso"

type SinAccesoMark struct {
	Reason string `json:"reason"`
	At     string `json:"at"`
}

// ParseSinAcceso lee las marcas guardadas.
func ParseSinAcceso(raw string) map[string]SinAccesoMark {
	out := map[string]SinAccesoMark{}
	_ = json.Unmarshal([]byte(raw), &out)
	return out
}

// SinAccesoKey identifica un modelo en el mapa de marcas.
func SinAccesoKey(platform, modelID string) string {
	return platform + "/" + modelID
}

// isModelNoAccess decide si un error de intento es «este modelo
// no existe / no tienes acceso a este modelo» de forma
// definitiva para esta cuenta, no un fallo transitorio.
func isModelNoAccess(status int, message string) bool {
	if isSaturation(status, message) {
		return false
	}
	lower := strings.ToLower(message)
	// Visión/params no es acceso al modelo.
	for _, notAccess := range []string{
		"support image", "image input", "does not support",
		"not supported", "unsupported",
	} {
		if strings.Contains(lower, notAccess) {
			return false
		}
	}
	switch status {
	case 404, 410:
		for _, needle := range []string{
			"model", "modelo", "not found", "does not exist",
			"no longer available", "not available", "no endpoints found",
			"unknown model", "invalid model", "retired", "deprecated",
			"decommissioned",
		} {
			if strings.Contains(lower, needle) {
				return true
			}
		}
		return false
	case 403:
		for _, needle := range []string{
			"do not have access", "don't have access", "no access to",
			"access to it", "access to this model", "access to the model",
			"sin acceso", "requires special access", "special access",
			"not authorized for", "not authorised for", "permission",
			"model_not_found", "model not found",
		} {
			if strings.Contains(lower, needle) {
				return true
			}
		}
		return false
	}
	return false
}

// markSinAcceso descarta el modelo si el store lo soporta
// (DBStore sí; los fakes de test pueden no implementarlo).
func (s *Service) markSinAcceso(ctx context.Context, model Model, status int, message string) {
	if !isModelNoAccess(status, message) &&
		!clasificarErrorProveedor(status, message, false).Descartar {
		return
	}
	if ms, ok := s.Store.(interface {
		MarkModelSinAcceso(ctx context.Context, model Model, reason string)
	}); ok {
		ms.MarkModelSinAcceso(ctx, model, message)
	}
}

// sinAccesoReason recorta el mensaje del provider para la marca.
func sinAccesoReason(message string) string {
	message = strings.TrimSpace(message)
	if len(message) > 240 {
		message = message[:240]
	}
	return message
}
