package llmapi

import (
	"encoding/json"
	"strings"
)

// Clasificador de errores del proveedor (§55). Antes casi todo
// caía en 502 upstream_error y el dueño no podía distinguir un
// modelo muerto de una key mala, de saturación de un relay o de
// mandar una imagen a un modelo sin visión. Cada clase lleva su
// código para el cliente (campo error.code, con error.clase en
// español), su HTTP y su acción en el routing:
//
//	modelo_no_encontrado  descartar modelo (fuera de auto/picker) + failover
//	sin_acceso_modelo     descartar modelo + failover
//	sin_vision_con_imagen failover a un modelo con visión, sin descartar
//	saturado              reintentar misma key con espera + failover, cooldown corto
//	key_invalida          bench de la key 1 h + failover a otra key
//	cuota_agotada         bench largo de la key + failover
//	peticion_invalida     aviso al cliente, sin reintento ni failover
//	proveedor_error       failover (5xx/red sin frase de saturación)
//
// El intento queda registrado en requests con prefijo
// "[clase] " (saturado conserva su prefijo histórico) para que
// Uso/panel lo distingan sin adivinar del texto del proveedor.

const (
	ClaseModeloNoEncontrado = "modelo_no_encontrado"
	ClaseSinAccesoModelo    = "sin_acceso_modelo"
	ClaseModeloFueraDePlan  = "modelo_fuera_de_plan"
	ClaseSinVision          = "sin_vision_con_imagen"
	ClaseSaturado           = "saturado"
	ClaseKeyInvalida        = "key_invalida"
	ClaseCuota              = "cuota_agotada"
	ClasePeticionInvalida   = "peticion_invalida"
	ClaseProveedorError     = "proveedor_error"
)

// clasificacionError es el veredicto sobre un error de intento.
type clasificacionError struct {
	Clase     string
	Codigo    string // error.code para el cliente
	Tipo      string // error.type
	HTTP      int    // status si este error es el que se devuelve
	Accion    string // descartar_modelo|failover|reintentar_y_failover|bench_key_y_failover|aviso
	Retryable bool   // failover a otra key/modelo
	Descartar bool   // fuera de auto/picker con marca sin acceso
}

func clasificacion(clase string) clasificacionError {
	switch clase {
	case ClaseModeloNoEncontrado:
		return clasificacionError{clase, clase, "invalid_request_error", 404, "descartar_modelo_y_failover", true, true}
	case ClaseSinAccesoModelo:
		return clasificacionError{clase, clase, "invalid_request_error", 403, "descartar_modelo_y_failover", true, true}
	case ClaseModeloFueraDePlan:
		// Plan sin ese modelo (CommandCode Go: MODEL_NOT_IN_PLAN /
		// upgrade_required, §57): la key es válida para otros
		// modelos y el modelo puede servir con otra key/plan.
		// Failover sin bench de key y sin descarte global.
		return clasificacionError{clase, clase, "invalid_request_error", 403, "failover_sin_bench", true, false}
	case ClaseSinVision:
		return clasificacionError{clase, clase, "invalid_request_error", 400, "failover_a_vision", true, false}
	case ClaseSaturado:
		// Código histórico §47: los clientes ya lo conocen.
		return clasificacionError{clase, "provider_saturated", "overloaded_error", 503, "reintentar_y_failover", true, false}
	case ClaseKeyInvalida:
		return clasificacionError{clase, clase, "authentication_error", 401, "bench_key_y_failover", true, false}
	case ClaseCuota:
		return clasificacionError{clase, "quota_exceeded", "rate_limit_error", 429, "bench_key_y_failover", true, false}
	case ClasePeticionInvalida:
		return clasificacionError{clase, clase, "invalid_request_error", 400, "aviso_sin_reintento", false, false}
	default:
		return clasificacionError{ClaseProveedorError, "upstream_error", "server_error", 502, "failover", true, false}
	}
}

func contieneAlguna(lower string, needles ...string) bool {
	for _, n := range needles {
		if strings.Contains(lower, n) {
			return true
		}
	}
	return false
}

// esErrorVision: el proveedor rechaza la imagen, no el modelo
// en sí. El modelo sigue sirviendo para texto: no se descarta.
func esErrorVision(status int, lower string) bool {
	if status != 400 && status != 403 && status != 404 && status != 422 {
		return false
	}
	return contieneAlguna(lower,
		"support image", "image input", "image_url", "vision",
		"multimodal", "does not accept image", "images are not",
		"image content", "input_image")
}

// esErrorCuota: cuota/créditos de ESTA cuenta, no carga de
// terceros. Un 429 de cuota diaria no se arregla en 30 s como
// la saturación de un relay: bench largo y failover.
func esErrorCuota(status int, lower string) bool {
	if status == 402 {
		return true
	}
	if status != 429 && status != 403 && status != 400 {
		return false
	}
	return contieneAlguna(lower,
		"quota", "insufficient credit", "insufficient balance",
		"out of credit", "no credits", "credits exhausted",
		"billing", "payment required", "allowance exhausted",
		"daily limit", "per day", "tokens per day",
		"requests per day", "límite diario", "limite diario",
		"cuota agotada", "sin créditos", "sin creditos", "saldo")
}

// clasificarErrorProveedor clasifica un error HTTP del upstream.
// hasImages: la petición llevaba imagen (un rechazo de imagen
// sin imagen en la petición es petición inválida, no visión).
func clasificarErrorProveedor(status int, message string, hasImages bool) clasificacionError {
	lower := strings.ToLower(message)
	// Visión primero: «no endpoints found that support image
	// input» es 404 en algunos relays y no es modelo muerto.
	if hasImages && esErrorVision(status, lower) {
		return clasificacion(ClaseSinVision)
	}
	// Fuera de plan (§57): antes que cuota/acceso/key, porque el
	// 403 de plan trae frases de acceso y de billing que las
	// otras reglas leerían mal.
	if contieneAlguna(lower, "model_not_in_plan", "upgrade_required",
		"doesn't include api access", "does not include api access",
		"not included in your plan", "not in your plan",
		"plan does not include", "upgrade to pro") &&
		(status == 403 || status == 400 || status == 402) {
		return clasificacion(ClaseModeloFueraDePlan)
	}
	if esErrorCuota(status, lower) {
		return clasificacion(ClaseCuota)
	}
	// «does not exist or you do not have access to it» (Groq):
	// ambiguo, pero la acción es la misma: fuera de auto.
	if contieneAlguna(lower, "do not have access", "don't have access",
		"no access to", "access to this model", "access to the model",
		"sin acceso", "requires special access", "special access",
		"not authorized for", "not authorised for") &&
		(status == 403 || status == 404 || status == 400) {
		return clasificacion(ClaseSinAccesoModelo)
	}
	if status == 404 || status == 410 {
		c := clasificacion(ClaseModeloNoEncontrado)
		if !contieneAlguna(lower, "model", "modelo", "not found",
			"does not exist", "no longer available", "not available",
			"unknown", "retired", "deprecated", "decommissioned") {
			// 404 sin mención al modelo (endpoint mal puesto):
			// failover, pero no descartar un modelo sano.
			c.Descartar = false
			c.Accion = "failover"
		}
		return c
	}
	if (status == 400 || status == 422) && contieneAlguna(lower,
		"model_not_found", "no such model", "unknown model", "invalid model") {
		return clasificacion(ClaseModeloNoEncontrado)
	}
	if status == 401 || contieneAlguna(lower,
		"invalid api key", "invalid_api_key", "incorrect api key",
		"api key not valid", "unauthorized", "authentication failed",
		"invalid token", "key is invalid", "clave no válida") {
		if status == 401 || status == 403 || status == 400 {
			return clasificacion(ClaseKeyInvalida)
		}
	}
	if status == 403 && contieneAlguna(lower, "permission", "forbidden", "not allowed") {
		// 403 genérico de cuenta/key sin mención al modelo:
		// se trata como key sin permiso, bench y failover.
		return clasificacion(ClaseKeyInvalida)
	}
	if isSaturation(status, message) {
		return clasificacion(ClaseSaturado)
	}
	if status == 400 || status == 422 || status == 413 {
		// 4xx de dialecto del modelo (contexto, tools, params):
		// classifyModelError ya decide failover; la clase para
		// el cliente sigue siendo petición inválida si nadie
		// puede servirla.
		c := clasificacion(ClasePeticionInvalida)
		c.HTTP = status
		if classifyModelError(status, message) {
			c.Retryable = true
			c.Accion = "failover"
		}
		return c
	}
	if status == 403 {
		return clasificacion(ClaseKeyInvalida)
	}
	return clasificacion(ClaseProveedorError)
}

// ErrorBodyClase es ErrorBody con error.clase: el código
// histórico se conserva (provider_saturated, quota_exceeded)
// y la clase en español distingue el caso sin romper clientes.
func ErrorBodyClase(message, typ, code, clase string) []byte {
	errObj := map[string]any{"message": message, "type": typ, "code": code, "param": nil}
	if clase != "" {
		errObj["clase"] = clase
	}
	body, _ := json.Marshal(map[string]any{"error": errObj})
	return body
}

// mensajeClase prefija el error registrado para Uso/panel.
func mensajeClase(clase, message string) string {
	if clase == "" || clase == ClaseSaturado {
		return message // saturado ya lleva su prefijo histórico
	}
	prefix := "[" + clase + "] "
	if strings.HasPrefix(message, prefix) {
		return message
	}
	return prefix + message
}
