package ajustes

import (
	"fmt"
	"html"
	"strconv"
	"strings"

	"go.laravel.com/db"
	"go.laravel.com/web"

	"app/internal/llmapi"
	"app/internal/shell"
)

// Proxy de salida (§64): global, por key y por modelo, todo en
// Ajustes. Las URLs se guardan cifradas y solo se muestran
// enmascaradas (esquema://host). Campo vacío = conservar; casilla
// borrar = quitar.

func proxyProblem(r *web.Request, msg string) *web.Response {
	res := shell.Page(page(r, msg, ""))
	res.WithStatus(400)
	return res
}

func SaveGlobalProxy(r *web.Request) *web.Response {
	if currentUser(r) == nil {
		return web.Redirect("/login")
	}
	if r.FormValue("clear") != "" {
		setSetting(r, llmapi.GlobalProxySetting, "")
		setSetting(r, llmapi.LegacyProxySetting, "")
		return shell.Page(page(r, "", "Proxy global borrado. La salida vuelve a ser directa (salvo proxy por key/modelo o variable de entorno)."))
	}
	raw := strings.TrimSpace(r.FormValue("proxy_url"))
	if raw == "" {
		return shell.Page(page(r, "", "Proxy global sin cambios."))
	}
	enc, err := llmapi.EncodeGlobalProxy(raw)
	if err != nil {
		return proxyProblem(r, err.Error())
	}
	setSetting(r, llmapi.GlobalProxySetting, enc)
	setSetting(r, llmapi.LegacyProxySetting, "")
	return shell.Page(page(r, "", "Proxy global guardado cifrado: "+llmapi.MaskProxyURL(raw)))
}

func SaveKeyProxy(r *web.Request) *web.Response {
	if currentUser(r) == nil {
		return web.Redirect("/login")
	}
	id, err := strconv.ParseInt(r.FormValue("key_id"), 10, 64)
	if err != nil || id <= 0 {
		return proxyProblem(r, "Elige una key.")
	}
	if r.FormValue("clear") != "" {
		if _, err := db.From(r).ExecContext(r,
			`UPDATE api_keys SET proxy_encrypted = NULL, proxy_iv = NULL, proxy_auth_tag = NULL WHERE id = ?`, id); err != nil {
			return web.Fail(err)
		}
		return shell.Page(page(r, "", "Proxy de la key borrado; hereda el global."))
	}
	raw := strings.TrimSpace(r.FormValue("proxy_url"))
	if raw == "" {
		return shell.Page(page(r, "", "Proxy de la key sin cambios."))
	}
	enc, iv, tag, err := llmapi.EncryptProxyURL(raw)
	if err != nil {
		return proxyProblem(r, err.Error())
	}
	res, err := db.From(r).ExecContext(r,
		`UPDATE api_keys SET proxy_encrypted = ?, proxy_iv = ?, proxy_auth_tag = ? WHERE id = ?`,
		enc, iv, tag, id)
	if err != nil {
		return web.Fail(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return proxyProblem(r, "Esa key ya no existe.")
	}
	return shell.Page(page(r, "", "Proxy de la key guardado cifrado: "+llmapi.MaskProxyURL(raw)))
}

func SaveModelProxy(r *web.Request) *web.Response {
	if currentUser(r) == nil {
		return web.Redirect("/login")
	}
	id, err := strconv.ParseInt(r.FormValue("model_id"), 10, 64)
	if err != nil || id <= 0 {
		return proxyProblem(r, "Elige un modelo.")
	}
	mode := strings.TrimSpace(r.FormValue("mode"))
	switch mode {
	case "inherit":
		if _, err := db.From(r).ExecContext(r,
			`DELETE FROM model_egress WHERE model_db_id = ?`, id); err != nil {
			return web.Fail(err)
		}
		return shell.Page(page(r, "", "Modelo en modo heredar: manda la key o el global."))
	case "direct":
		if _, err := db.From(r).ExecContext(r, `
			INSERT INTO model_egress (model_db_id, mode, proxy_encrypted, proxy_iv, proxy_auth_tag, updated_at)
			VALUES (?, 'direct', NULL, NULL, NULL, datetime('now'))
			ON CONFLICT(model_db_id) DO UPDATE SET mode = 'direct',
				proxy_encrypted = NULL, proxy_iv = NULL, proxy_auth_tag = NULL,
				updated_at = datetime('now')`, id); err != nil {
			return web.Fail(err)
		}
		return shell.Page(page(r, "", "Modelo en modo directo: ignora proxy de key y global."))
	case "proxy":
		raw := strings.TrimSpace(r.FormValue("proxy_url"))
		enc, iv, tag, err := llmapi.EncryptProxyURL(raw)
		if err != nil {
			return proxyProblem(r, err.Error())
		}
		// URL vacía en modo proxy = usar el proxy global.
		if _, err := db.From(r).ExecContext(r, `
			INSERT INTO model_egress (model_db_id, mode, proxy_encrypted, proxy_iv, proxy_auth_tag, updated_at)
			VALUES (?, 'proxy', ?, ?, ?, datetime('now'))
			ON CONFLICT(model_db_id) DO UPDATE SET mode = 'proxy',
				proxy_encrypted = excluded.proxy_encrypted,
				proxy_iv = excluded.proxy_iv,
				proxy_auth_tag = excluded.proxy_auth_tag,
				updated_at = datetime('now')`, id, enc, iv, tag); err != nil {
			return web.Fail(err)
		}
		if raw == "" {
			return shell.Page(page(r, "", "Modelo en modo proxy usando el proxy global."))
		}
		return shell.Page(page(r, "", "Proxy del modelo guardado cifrado: "+llmapi.MaskProxyURL(raw)))
	default:
		return proxyProblem(r, "Modo de salida no válido.")
	}
}

func maskedStored(encrypted, iv, tag string) string {
	plain, err := llmapi.DecryptProxyColumns(encrypted, iv, tag)
	if err != nil {
		return "(no descifra)"
	}
	if plain == "" {
		return ""
	}
	return llmapi.MaskProxyURL(plain)
}

func proxyCard(r *web.Request) string {
	globalMasked := "sin proxy global"
	if raw := setting(r, llmapi.GlobalProxySetting); raw != "" {
		if plain, err := llmapi.DecodeGlobalProxy(raw); err == nil {
			globalMasked = llmapi.MaskProxyURL(plain)
		} else {
			globalMasked = "(guardado, no descifra)"
		}
	} else if raw := strings.TrimSpace(setting(r, llmapi.LegacyProxySetting)); raw != "" {
		globalMasked = llmapi.MaskProxyURL(raw) + " (heredado del original; al guardar se cifra)"
	}
	var keyOptions, keyRows strings.Builder
	krows, err := db.From(r).QueryContext(r, `
		SELECT id, platform, COALESCE(label,''), COALESCE(group_label,''),
		       COALESCE(proxy_encrypted,''), COALESCE(proxy_iv,''), COALESCE(proxy_auth_tag,'')
		FROM api_keys ORDER BY platform, id`)
	if err == nil {
		for krows.Next() {
			var id int64
			var platform, label, group, enc, iv, tag string
			if krows.Scan(&id, &platform, &label, &group, &enc, &iv, &tag) != nil {
				continue
			}
			name := platform
			if group != "" {
				name += " · " + group
			}
			if label != "" {
				name += " · " + label
			}
			keyOptions.WriteString(fmt.Sprintf(`<option value="%d">%s (#%d)</option>`,
				id, html.EscapeString(name), id))
			if masked := maskedStored(enc, iv, tag); masked != "" {
				keyRows.WriteString(fmt.Sprintf(`<tr><td>%s (#%d)</td><td class="mono">%s</td></tr>`,
					html.EscapeString(name), id, html.EscapeString(masked)))
			}
		}
		krows.Close()
	}
	var modelOptions, modelRows strings.Builder
	mrows, err := db.From(r).QueryContext(r, `
		SELECT m.id, m.platform, m.model_id, COALESCE(e.mode,''),
		       COALESCE(e.proxy_encrypted,''), COALESCE(e.proxy_iv,''), COALESCE(e.proxy_auth_tag,'')
		FROM models m LEFT JOIN model_egress e ON e.model_db_id = m.id
		ORDER BY m.platform, m.model_id`)
	if err == nil {
		for mrows.Next() {
			var id int64
			var platform, modelID, mode, enc, iv, tag string
			if mrows.Scan(&id, &platform, &modelID, &mode, &enc, &iv, &tag) != nil {
				continue
			}
			label := platform + " · " + modelID
			modelOptions.WriteString(fmt.Sprintf(`<option value="%d">%s</option>`,
				id, html.EscapeString(label)))
			if mode != "" {
				detail := mode
				if masked := maskedStored(enc, iv, tag); masked != "" {
					detail += " · " + masked
				} else if mode == "proxy" {
					detail += " · proxy global"
				}
				modelRows.WriteString(fmt.Sprintf(`<tr><td>%s</td><td class="mono">%s</td></tr>`,
					html.EscapeString(label), html.EscapeString(detail)))
			}
		}
		mrows.Close()
	}
	token := csrf(r)
	return fmt.Sprintf(`<div class="card"><h2><i data-lucide="route"></i> Proxy de salida</h2>
<p class="sub">Precedencia: modelo, luego key, luego global. Sin proxy configurado la salida es la de siempre. Las URL se guardan cifradas y solo se muestran enmascaradas. Esquemas: http, https, socks4, socks4a, socks5, socks5h.</p>
<p class="help">Global actual: <span class="mono">%s</span></p>
<form method="post" action="/ajustes/proxy/global">
<input type="hidden" name="_token" value="%s">
<label for="proxy_global">Proxy global</label>
<input id="proxy_global" name="proxy_url" type="password" autocomplete="off" placeholder="socks5://usuario:clave@host:1080">
<p class="help">Vacío = conservar. También se honran PROXY_URL/ALL_PROXY/HTTPS_PROXY/HTTP_PROXY si no hay global guardado.</p>
<label><input type="checkbox" name="clear" value="1" style="width:auto"> Borrar proxy global</label>
<button type="submit"><i data-lucide="save"></i> Guardar global</button>
</form>
<form method="post" action="/ajustes/proxy/key" class="mt14">
<input type="hidden" name="_token" value="%s">
<label for="proxy_key_id">Proxy por key</label>
<select id="proxy_key_id" name="key_id">%s</select>
<input name="proxy_url" type="password" autocomplete="off" placeholder="http://usuario:clave@host:8080">
<label><input type="checkbox" name="clear" value="1" style="width:auto"> Borrar proxy de esta key</label>
<button type="submit"><i data-lucide="save"></i> Guardar key</button>
</form>
<table><tr><th>Key con proxy</th><th>Proxy</th></tr>%s</table>
<form method="post" action="/ajustes/proxy/model" class="mt14">
<input type="hidden" name="_token" value="%s">
<label for="proxy_model_id">Salida por modelo</label>
<select id="proxy_model_id" name="model_id">%s</select>
<select name="mode">
<option value="inherit">Heredar (key o global)</option>
<option value="direct">Directo siempre</option>
<option value="proxy">Proxy (URL propia o global si va vacía)</option>
</select>
<input name="proxy_url" type="password" autocomplete="off" placeholder="socks5://usuario:clave@host:1080">
<button type="submit"><i data-lucide="save"></i> Guardar modelo</button>
</form>
<table><tr><th>Modelo con salida propia</th><th>Modo</th></tr>%s</table>
</div>`,
		html.EscapeString(globalMasked), token, token, keyOptions.String(),
		keyRows.String(), token, modelOptions.String(), modelRows.String())
}
