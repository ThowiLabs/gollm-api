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
	{"routing_strategy", "Estrategia global de enrutado (auto)", "priority, balanced, smartest, fastest o reliable. Vacío = mejores modelos free primero (favoritos, calidad, medición, límites free y contexto).", "priority"},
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
	{"enable_mcp", "Servidor MCP (/mcp)", "1 = activo, 0 = apagado.", "1"},
	{"response_cache_enabled", "Caché exacta de respuestas", "1 = activo (solo no-stream, temperatura baja; ahorra cuota en reintentos idénticos).", "0"},
	{"response_cache_ttl_seconds", "TTL de la caché (segundos)", "Vacío = 3600.", "3600"},
	{"health_interval_minutes", "Intervalo de salud (minutos)", "Sondeo periódico de keys (lecturas gratis). Vacío = 30, 0 = apagado.", "30"},
	{"proxy_rate_limit_per_minute", "Límite por IP (peticiones/min)", "Freno para una key expuesta en VPS. Vacío = 600, 0 = apagado.", "600"},
	{"anthropic_map", "Mapa Anthropic por familia (JSON)", `{"opus":"auto","sonnet":"auto","haiku":"auto:rapido"}: fija cada familia Claude a un modelo o perfil.`, ""},
	{"gemini_map", "Mapa Gemini (JSON)", `{"default":"auto"} o por modelo gemini-*: destino modelo/perfil.`, ""},
	{"embeddings_default_family", "Familia de embeddings por defecto", "La que sirve auto en /v1/embeddings.", "gemini-embedding-001"},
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
.help{color:var(--on-surface-variant);font-size:11px;margin:-.6rem 0 1rem}
.card label{display:block;margin:0 0 6px}
.card input,.card textarea{width:100%;margin:0 0 1rem}
.card h2{margin-top:0}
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
<link rel="icon" type="image/svg+xml" href="/favicon.svg">%s%s%s</head><body class="gshell">%s<div class="main g-main">%s<main class="content">
<section class="hero"><div class="hero-copy"><div class="feature-icon"><i data-lucide="zap"></i></div><div class="eyebrow">Sistema</div><h1>Ajustes de texto</h1><p>Enrutado, caps, caché y superficies de cliente. Se aplican al instante, sin reiniciar.</p></div></section>
%s
<div class="card"><h2><i data-lucide="route"></i> Enrutado y límites</h2>
<form method="post" action="/ajustes">
<input type="hidden" name="_token" value="%s">
%s
<button type="submit"><i data-lucide="save"></i> Guardar ajustes</button>
</form></div>
<div class="card"><h2><i data-lucide="users"></i> Perfiles de cliente</h2>
<p class="sub">Segunda credencial solo-inferencia (sk-cp-…) con system prompt forzado por el servidor. La key completa se muestra solo al crearla o rotarla.</p>
<table><tr><th>Nombre</th><th>Estado</th><th>System prompt</th><th></th></tr>%s</table>
<form method="post" action="/ajustes/client-profiles" style="margin-top:14px">
<input type="hidden" name="_token" value="%s">
<label for="cp_name">Nombre</label><input id="cp_name" name="name" required>
<label for="cp_prompt">System prompt forzado</label><textarea id="cp_prompt" name="system_prompt" rows="3"></textarea>
<button type="submit"><i data-lucide="plus"></i> Crear perfil</button>
</form></div>
<div class="card"><h2><i data-lucide="key-round"></i> Tokens de URL</h2>
<p class="sub">Inferencia sin cabeceras: POST /v1/t/{token}/chat/completions (también responses y messages). Revocables; nunca leen /v1/usage.</p>
<table><tr><th>Etiqueta</th><th>Token</th><th>Estado</th><th>Último uso</th><th></th></tr>%s</table>
<form method="post" action="/ajustes/url-tokens" style="margin-top:14px">
<input type="hidden" name="_token" value="%s">
<label for="ut_label">Etiqueta</label><input id="ut_label" name="label">
<button type="submit"><i data-lucide="plus"></i> Crear token</button>
</form></div>
</main></div>%s</body></html>`,
		shell.ThemeInit, shell.Style, styleBlock, shell.Sidebar("ajustes", csrf(r)),
		shell.Topbar("Ajustes"), alert, csrf(r), fields.String(),
		profiles.String(), csrf(r), tokens.String(), csrf(r), shell.Script))
}
