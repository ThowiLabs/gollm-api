// Package ajustes is the text-settings page (§39): routing
// strategy, output cap, context floor, guardrails, response
// cache, system-date injection, Ollama emulation, MCP gate,
// anthropic/gemini family maps, plus client profiles (sk-cp-
// keys with enforced system prompts) and URL tokens. Everything
// persists in the original settings/client_profiles/url_tokens
// tables; the engine reads them per request.
package ajustes

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"html"
	"net/http"
	"strconv"
	"strings"

	"go.laravel.com/auth"
	"go.laravel.com/db"
	"go.laravel.com/web"

	"app/internal/freellmdb"
	"app/internal/icons"
	"app/internal/shell"
	"app/models"
)

func currentUser(r *web.Request) (user *models.User) {
	defer func() {
		if recover() != nil {
			user = nil
		}
	}()
	if !auth.Check(r) {
		return nil
	}
	return auth.User[models.User](r)
}

func csrf(r *web.Request) string {
	if r.HasSession() {
		return r.Session().Token()
	}
	return ""
}

func setting(r *web.Request, key string) string {
	var value string
	_ = db.From(r).QueryRowContext(r,
		"SELECT value FROM settings WHERE key = ?", key).Scan(&value)
	return value
}

func setSetting(r *web.Request, key, value string) {
	_, _ = db.From(r).ExecContext(r,
		`INSERT INTO settings (key, value) VALUES (?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
}

func Show(r *web.Request) *web.Response {
	if currentUser(r) == nil {
		return web.Redirect("/login")
	}
	return shell.Page(page(r, "", ""))
}

var settingFields = []struct {
	key, label, help, placeholder string
}{
	{"routing_strategy", "Estrategia global de enrutado (auto)", "priority, balanced, smartest, fastest, reliable o custom (pesos propios abajo). Vacío = mejores modelos free primero (favoritos, calidad, medición, límites free y contexto).", "priority"},
	{"routing_custom_weights", "Pesos custom (JSON)", `Para la estrategia custom: {"reliability":0.5,"speed":0.25,"intelligence":0.25}. Se normaliza a suma 1.`, ""},
	{"gollm_peak_hours", "Horas pico (JSON)", `En ventana pico el 60 % del peso de velocidad pasa a fiabilidad (exentas fastest, reliable, custom). {"enabled":true,"start":18,"end":6,"timezone":"UTC"} o off. Vacío = 18-6 UTC como el original.`, ""},
	{"gollm_explore_chance", "Exploración (probabilidad)", "Probabilidad de promover un modelo con menos de 5 muestras al frente en estrategias puntuadas, para que los nuevos reciban tráfico. Vacío = 0.1, 0 = apagado.", "0.1"},
	{"gollm_max_concurrent_per_key", "Concurrencia máxima por key", "Intentos simultáneos por key con reserva atómica; al tope se pasa a la siguiente key/modelo. Vacío o 0 = sin tope.", "0"},
	{"key_selection_strategy", "Selección de key entre varias del mismo proveedor", "auto = bandit por key (fiabilidad y velocidad medidas; sin datos, rotación), round-robin = rotación estricta, least-remaining = primero la key con más cuota restante. Vacío = auto.", "auto"},
	{"fallback_time_budget_ms", "Presupuesto de reintento (ms)", "Tiempo total de failover: los dos primeros intentos siempre corren; desde el tercero no se empieza ninguno con el presupuesto agotado y uno silencioso se aborta al vencer. Vacío = 45000, 0 = sin presupuesto.", "45000"},
	{"gollm_429_retries", "Reintentos ante 429 (Demasiadas solicitudes)", "Veces que se reintenta la misma key con espera (Retry-After del provider o backoff 1s, 2s, 4s… con tope 30s) antes de pasar a la otra key. Solo 429 transitorio y sin cruzar el presupuesto total de routing. Vacío = 10, 0 = sin reintentos, máximo 10.", "10"},
	{"fallback_attempt_silent_ms", "Ventana silenciosa por intento (ms)", "Un stream abierto que no envía ningún byte en esta ventana se aborta como detenido y se pasa al siguiente candidato. Vacío = 60000, 0 = apagado.", "60000"},
	{"unified_max_tokens", "Cap unificado de salida (tokens)", "Tope de max_tokens para todo cliente; los proveedores free rechazan pedidos enormes en vez de recortarlos. Vacío u off = sin cap, auto = 32768, o un entero.", "auto"},
	{"gollm_max_tokens_config", "max_tokens por proveedor y modelo (JSON)", `Clave plataforma o plataforma/modelo, valor {"default":N,"cap":N} o un número (cap). Ej.: {"tokenharbor":{"default":32000,"cap":128000},"groq/llama-3.3-70b-versatile":{"cap":32768}}. El efectivo es el mínimo entre pedido, cap unificado, proveedor, modelo, techo aprendido y contexto libre.`, ""},
	{"min_context_window", "Ventana mínima de contexto", "Excluye de auto los modelos con contexto menor (p. ej. 128000). Vacío = sin suelo.", "128000"},
	{"guardrail_max_tokens", "Presupuesto por petición (tokens)", "Rechaza con 413 peticiones cuyo estimado + salida pedida supere esto. Vacío = apagado.", "200000"},
	{"system_date_injection", "Fecha del sistema", "off, web_search o always: inyecta la fecha UTC en el system prompt.", "off"},
	{"ollama_emulation", "Emulación Ollama (/api)", "off, open-loopback (solo localhost) o key-required (Bearer con la key unificada).", "off"},
	{"enable_mcp", "Servidor MCP (/mcp)", "1 = activo, 0 = apagado. Streamable HTTP con sesión Mcp-Session-Id.", "1"},
	{"gollm_circuit_threshold", "Circuit breaker: fallos seguidos", "Fallos seguidos de proveedor (5xx/red) por modelo antes de abrir el circuito y saltarlo sin gastar intentos. Vacío = 5, 0 = apagado.", "5"},
	{"gollm_circuit_open_seconds", "Circuit breaker: segundos abierto", "Tiempo que el circuito queda abierto antes del sondeo half-open. Vacío = 60.", "60"},
	{"gollm_fusion_panel_size", "Fusion: tamaño del panel", "Modelos que responden en paralelo para el modelo virtual fusion. Vacío = 4, máximo 8.", "4"},
	{"gollm_fusion_judge_model", "Fusion: modelo juez", "Modelo o perfil que sintetiza la respuesta final. Vacío = auto. Por petición: fusion:<modelo>.", ""},
	{"gollm_fusion_judge_temperature", "Fusion: temperatura del juez", "Vacío = la del modelo juez.", ""},
	{"gollm_fusion_timeout_seconds", "Fusion: timeout total (segundos)", "Tope para panel + juez. Vacío = sin tope propio.", ""},
	{"gollm_google_native", "Google nativo (generateContent)", "1 = las keys de Google usan la API nativa de Gemini en vez del endpoint OpenAI-compat. 0 = compat (por defecto).", "0"},
	{"response_cache_enabled", "Caché exacta de respuestas", "1 = activo (solo no-stream, temperatura baja; ahorra cuota en reintentos idénticos).", "0"},
	{"response_cache_ttl_seconds", "TTL de la caché (segundos)", "Vacío = 3600.", "3600"},
	{"health_interval_minutes", "Intervalo de salud (minutos)", "Sondeo periódico de keys (lecturas gratis). Vacío = 30, 0 = apagado.", "30"},
	{"gollm_cooldown_probe", "Sondeo de cooldown", "1 = una key en bench heurístico se sondea con la lectura gratuita de salud y se libera antes si ya responde; los bench de cuota/crédito nunca se levantan por sondeo. 0 = apagado.", "1"},
	{"gollm_retirement_review_hours", "Revisión de modelos retirados (horas)", "Cada cuántas horas se revisan los modelos descartados contra el /models gratuito del proveedor y se rehabilitan si volvieron. Vacío = 24, 0 = apagado.", "24"},
	{"gollm_discovery_hours", "Descubrimiento de modelos (horas)", "Cada cuántas horas se pide el /models gratuito de las plataformas elegibles y se registran modelos de chat nuevos. Solo se habilita solo lo claramente gratis; el resto queda deshabilitado para revisión. Vacío = 24, 0 = apagado.", "24"},
	{"gollm_discovery_platforms", "Plataformas de descubrimiento", "Lista separada por comas. Vacío = longcat, siliconflow y custom (como el original más tus relays). all = toda plataforma con key.", ""},
	{"proxy_rate_limit_per_minute", "Límite por IP (peticiones/min)", "Freno para una key expuesta en VPS. Vacío = 600, 0 = apagado.", "600"},
	{"anthropic_map", "Mapa Anthropic por familia (JSON)", `{"opus":"auto","sonnet":"auto","haiku":"auto:rapido"}: fija cada familia Claude a un modelo o perfil.`, ""},
	{"gemini_map", "Mapa Gemini (JSON)", `{"default":"auto"} o por modelo gemini-*: destino modelo/perfil.`, ""},
	{"embeddings_default_family", "Familia de embeddings por defecto", "La que sirve auto en /v1/embeddings.", "gemini-embedding-001"},
	{"compression", "Compresión de contexto (chat, Messages, Responses)", "off por defecto: no toca nada. lossless: sin pérdida (bloques repetidos, líneas en blanco, JSON uniforme a tabla reversible). standard: lossless + lecturas de archivo superadas y filtro de salida de tools (conserva errores y líneas protegidas). aggressive: standard + relevancia, condensado de turnos viejos y presupuesto duro; cambia lo que el modelo ve de turnos antiguos, para sesiones largas cerca del techo. Valor: un modo o JSON del original {\"mode\":\"standard\",\"autoTriggerEstTokens\":100000,\"targetTokens\":80000,\"engines\":{\"toolfilter\":{\"enabled\":true}}}. autoTriggerEstTokens sube a aggressive al superar el estimado. El cliente puede bajar el modo con x-freellm-compress, nunca subirlo ni encenderlo. El ahorro viaja en X-FreeLLM-Compress.", "off"},
	{"gollm_context_handoff", "Handoff de contexto al cambiar de modelo (solo auto en chat)", "off por defecto. on_model_switch: al cambiar el modelo que sirve una sesión auto, inyecta un system con el resumen de los últimos 12 mensajes (500 caracteres cada uno, sesión 3 h) para que el modelo nuevo continúe sin reiniciar la tarea. El historial completo sigue viajando. También FREELLMAPI_CONTEXT_HANDOFF=on_model_switch.", "off"},
}

func Save(r *web.Request) *web.Response {
	if currentUser(r) == nil {
		return web.Redirect("/login")
	}
	for _, field := range settingFields {
		setSetting(r, field.key, strings.TrimSpace(r.FormValue(field.key)))
	}
	return shell.Page(page(r, "", "Ajustes guardados."))
}

func randomToken(prefix string, bytes int) string {
	buf := make([]byte, bytes)
	_, _ = rand.Read(buf)
	return prefix + hex.EncodeToString(buf)
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func CreateClientProfile(r *web.Request) *web.Response {
	if currentUser(r) == nil {
		return web.Redirect("/login")
	}
	name := strings.TrimSpace(r.FormValue("name"))
	prompt := r.FormValue("system_prompt")
	if name == "" {
		res := shell.Page(page(r, "El perfil de cliente necesita un nombre.", ""))
		res.WithStatus(http.StatusBadRequest)
		return res
	}
	key := randomToken("sk-cp-", 24)
	encrypted, iv, tag, err := freellmdb.EncryptSecret(key)
	if err != nil {
		return web.Fail(err)
	}
	if _, err := db.From(r).ExecContext(r,
		`INSERT INTO client_profiles (name, token_hash, encrypted_key, iv, auth_tag, system_prompt)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		name, hashToken(key), encrypted, iv, tag, prompt); err != nil {
		return web.Fail(err)
	}
	notice := fmt.Sprintf("Perfil %s creado. Su key (se muestra una sola vez aquí): %s", name, key)
	return shell.Page(page(r, "", notice))
}

func ToggleClientProfile(r *web.Request) *web.Response {
	if currentUser(r) == nil {
		return web.Redirect("/login")
	}
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	_, _ = db.From(r).ExecContext(r,
		"UPDATE client_profiles SET enabled = 1 - enabled WHERE id = ?", id)
	return shell.Page(page(r, "", "Perfil actualizado."))
}

func RotateClientProfile(r *web.Request) *web.Response {
	if currentUser(r) == nil {
		return web.Redirect("/login")
	}
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	key := randomToken("sk-cp-", 24)
	encrypted, iv, tag, err := freellmdb.EncryptSecret(key)
	if err != nil {
		return web.Fail(err)
	}
	if _, err := db.From(r).ExecContext(r,
		`UPDATE client_profiles SET token_hash = ?, encrypted_key = ?, iv = ?, auth_tag = ?,
		 updated_at = datetime('now') WHERE id = ?`,
		hashToken(key), encrypted, iv, tag, id); err != nil {
		return web.Fail(err)
	}
	return shell.Page(page(r, "", "Key rotada (la anterior ya no sirve). Nueva key: "+key))
}

func CreateURLToken(r *web.Request) *web.Response {
	if currentUser(r) == nil {
		return web.Redirect("/login")
	}
	label := strings.TrimSpace(r.FormValue("label"))
	if label == "" {
		label = "sin etiqueta"
	}
	token := randomToken("flmurl_", 24)
	prefix := token[:12] + "…"
	if _, err := db.From(r).ExecContext(r,
		"INSERT INTO url_tokens (token_hash, label, token_prefix) VALUES (?, ?, ?)",
		hashToken(token), label, prefix); err != nil {
		return web.Fail(err)
	}
	notice := fmt.Sprintf("Token creado (una sola vez): /v1/t/%s/chat/completions", token)
	return shell.Page(page(r, "", notice))
}

func RevokeURLToken(r *web.Request) *web.Response {
	if currentUser(r) == nil {
		return web.Redirect("/login")
	}
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	_, _ = db.From(r).ExecContext(r,
		"UPDATE url_tokens SET revoked_at = datetime('now') WHERE id = ?", id)
	return shell.Page(page(r, "", "Token revocado."))
}

const styleBlock = `<style>
:root{color-scheme:dark}*{box-sizing:border-box}
body{font-family:ui-sans-serif,system-ui,-apple-system,"Segoe UI",Roboto,Inter,Arial,sans-serif;background:#0a0c0a;color:#e8ede4;margin:0}
main{max-width:980px;margin:0 auto;padding:28px 20px 48px}
a{color:#a3e635;text-decoration:none}a:hover{text-decoration:underline}
h1{font-size:1.5rem;margin:.2rem 0 .3rem;display:flex;gap:10px;align-items:center}
h1 .lucide{width:26px;height:26px;color:#a3e635}
h2{font-size:1.05rem;margin:0 0 10px;display:flex;gap:9px;align-items:center}
h2 .lucide{width:19px;height:19px;color:#a3e635}
.sub{color:#9aa695;margin:0 0 1.4rem}
.card{background:#10130f;border:1px solid #232a20;border-radius:16px;padding:18px 20px;margin:0 0 16px}
label{display:block;font-size:.85rem;margin:0 0 .35rem;color:#c6cfc0;font-weight:600}
.help{color:#9aa695;font-size:.82rem;margin:-.6rem 0 1rem}
input,textarea,select{width:100%;padding:.68rem .8rem;margin:0 0 1rem;border-radius:11px;border:1px solid #232a20;background:#151a14;color:inherit;font:inherit}
input:focus,textarea:focus{outline:2px solid #65a30d;outline-offset:1px;border-color:transparent}
button{padding:.62rem 1.15rem;border:0;border-radius:11px;background:#a3e635;color:#16210a;font-weight:700;cursor:pointer;font:inherit;display:inline-flex;align-items:center;gap:8px}
button:hover{background:#b6f04d}button .lucide{width:17px;height:17px}
.btn-ghost{background:transparent;color:#e8ede4;border:1px solid #232a20}
.btn-ghost:hover{background:#151a14}
.alert{border-radius:11px;padding:.65rem .85rem;font-size:.92rem;margin:0 0 1rem;word-break:break-all}
.alert.bad{background:#2b1416;border:1px solid #6e2430;color:#ffb4c0}
.alert.ok{background:#16210a;border:1px solid #3f6212;color:#d9f99d}
table{width:100%;border-collapse:collapse;font-size:.92rem}
th,td{text-align:left;padding:.5rem .6rem;border-bottom:1px solid #1c221a}
th{color:#9aa695;font-weight:600}
.row{display:flex;gap:8px;flex-wrap:wrap}
.mono{font-family:ui-monospace,Consolas,monospace;font-size:.85rem}
.mt14{margin-top:14px}
@media(max-width:720px){table{display:block;overflow-x:auto;white-space:nowrap}}
</style>`

func page(r *web.Request, problem, notice string) string {
	alert := ""
	if problem != "" {
		alert = fmt.Sprintf(`<p class="alert bad" role="alert">%s</p>`, html.EscapeString(problem))
	}
	if notice != "" {
		alert = fmt.Sprintf(`<p class="alert ok" role="status">%s</p>`, html.EscapeString(notice))
	}
	var fields strings.Builder
	for _, field := range settingFields {
		fields.WriteString(fmt.Sprintf(
			`<label for="%s">%s</label><input id="%s" name="%s" value="%s" placeholder="%s"><p class="help">%s</p>`,
			field.key, html.EscapeString(field.label), field.key, field.key,
			html.EscapeString(setting(r, field.key)), html.EscapeString(field.placeholder),
			html.EscapeString(field.help)))
	}
	var profiles strings.Builder
	rows, err := db.From(r).QueryContext(r,
		"SELECT id, name, enabled, COALESCE(system_prompt,'') FROM client_profiles ORDER BY id")
	if err == nil {
		for rows.Next() {
			var id, enabled int64
			var name, prompt string
			if rows.Scan(&id, &name, &enabled, &prompt) == nil {
				state := "activo"
				if enabled == 0 {
					state = "apagado"
				}
				profiles.WriteString(fmt.Sprintf(
					`<tr><td>%s</td><td>%s</td><td class="mono">%s</td><td><div class="row">`+
						`<form method="post" action="/ajustes/client-profiles/%d/toggle"><input type="hidden" name="_token" value="%s"><button type="submit" class="btn-ghost">Activar/apagar</button></form>`+
						`<form method="post" action="/ajustes/client-profiles/%d/rotate"><input type="hidden" name="_token" value="%s"><button type="submit" class="btn-ghost">Rotar key</button></form>`+
						`</div></td></tr>`,
					html.EscapeString(name), state, html.EscapeString(prompt), id, csrf(r), id, csrf(r)))
			}
		}
		rows.Close()
	}
	var tokens strings.Builder
	trows, err := db.From(r).QueryContext(r,
		"SELECT id, label, token_prefix, COALESCE(last_used_at,''), COALESCE(revoked_at,'') FROM url_tokens ORDER BY id")
	if err == nil {
		for trows.Next() {
			var id int64
			var label, prefix, used, revoked string
			if trows.Scan(&id, &label, &prefix, &used, &revoked) == nil {
				state := "activo"
				if revoked != "" {
					state = "revocado"
				}
				tokens.WriteString(fmt.Sprintf(
					`<tr><td>%s</td><td class="mono">%s</td><td>%s</td><td>%s</td><td>`+
						`<form method="post" action="/ajustes/url-tokens/%d/revoke"><input type="hidden" name="_token" value="%s"><button type="submit" class="btn-ghost">Revocar</button></form></td></tr>`,
					html.EscapeString(label), html.EscapeString(prefix), state,
					html.EscapeString(used), id, csrf(r)))
			}
		}
		trows.Close()
	}
	return icons.Inline(fmt.Sprintf(`<!DOCTYPE html>
<html lang="es"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Ajustes · GoLLM-API</title>
<link rel="icon" type="image/svg+xml" href="/favicon.svg">%s%s</head><body class="gshell">%s<div class="g-main"><main>
<h1>%s<i data-lucide="zap"></i> Ajustes de texto</h1>
<p class="sub">Enrutado, caps, caché y superficies de cliente. Se aplican al instante, sin reiniciar.</p>
%s
<div class="card"><h2><i data-lucide="route"></i> Enrutado y límites</h2>
<form method="post" action="/ajustes">
<input type="hidden" name="_token" value="%s">
%s
<button type="submit"><i data-lucide="save"></i> Guardar ajustes</button>
</form></div>
%s
<div class="card"><h2><i data-lucide="users"></i> Perfiles de cliente</h2>
<p class="sub">Segunda credencial solo-inferencia (sk-cp-…) con system prompt forzado por el servidor. La key completa se muestra solo al crearla o rotarla.</p>
<table><tr><th>Nombre</th><th>Estado</th><th>System prompt</th><th></th></tr>%s</table>
<form method="post" action="/ajustes/client-profiles" class="mt14">
<input type="hidden" name="_token" value="%s">
<label for="cp_name">Nombre</label><input id="cp_name" name="name" required>
<label for="cp_prompt">System prompt forzado</label><textarea id="cp_prompt" name="system_prompt" rows="3"></textarea>
<button type="submit"><i data-lucide="plus"></i> Crear perfil</button>
</form></div>
<div class="card"><h2><i data-lucide="key-round"></i> Tokens de URL</h2>
<p class="sub">Inferencia sin cabeceras: POST /v1/t/{token}/chat/completions (también responses y messages). Revocables; nunca leen /v1/usage.</p>
<table><tr><th>Etiqueta</th><th>Token</th><th>Estado</th><th>Último uso</th><th></th></tr>%s</table>
<form method="post" action="/ajustes/url-tokens" class="mt14">
<input type="hidden" name="_token" value="%s">
<label for="ut_label">Etiqueta</label><input id="ut_label" name="label">
<button type="submit"><i data-lucide="plus"></i> Crear token</button>
</form></div>
</main></div>%s</body></html>`,
		shell.Style, styleBlock, shell.Sidebar("ajustes", csrf(r)),
		shell.MenuButton, alert, csrf(r), fields.String(), proxyCard(r),
		profiles.String(), csrf(r), tokens.String(), csrf(r), shell.Script))
}
