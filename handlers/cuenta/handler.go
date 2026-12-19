// Package cuenta is the account page: own password change on the
// original users/sessions tables (scrypt, like login). Changing
// the password revokes the user's other sessions and keeps the
// current one. Short passwords warn instead of blocking: the
// operator's demo login is short on purpose locally, and the VPS
// checklist (PROYECTO.md section 24) says to change it there.
package cuenta

import (
	"errors"
	"fmt"
	"html"
	"net/http"

	"go.laravel.com/auth"
	"go.laravel.com/db"
	"go.laravel.com/web"

	"app/internal/gollmauth"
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

// Show renders the account page.
func Show(r *web.Request) *web.Response {
	user := currentUser(r)
	if user == nil {
		return web.Redirect("/login")
	}
	return shell.Page(page(r, user, "", ""))
}

// ChangePassword handles POST /cuenta/password.
func ChangePassword(r *web.Request) *web.Response {
	user := currentUser(r)
	if user == nil {
		return web.Redirect("/login")
	}
	current := r.FormValue("current_password")
	next := r.FormValue("new_password")
	confirm := r.FormValue("confirm_password")
	fail := func(status int, msg string) *web.Response {
		res := shell.Page(page(r, user, msg, ""))
		res.WithStatus(status)
		return res
	}
	if len(next) < 4 {
		return fail(http.StatusBadRequest, "La contraseña nueva debe tener al menos 4 caracteres.")
	}
	if next != confirm {
		return fail(http.StatusBadRequest, "La confirmación no coincide con la contraseña nueva.")
	}
	revoked, err := gollmauth.ChangePassword(r, db.From(r), user.ID, current, next,
		r.CookieValue(gollmauth.CookieName))
	if errors.Is(err, gollmauth.ErrWrongCurrentPassword) {
		return fail(http.StatusUnauthorized, "La contraseña actual no es correcta.")
	}
	if err != nil {
		return web.Fail(err)
	}
	// Refresh the framework guard with the new hash fingerprint so
	// this session stays signed in.
	if fresh, err := gollmauth.FindByID(r, db.From(r), user.ID); err == nil && fresh != nil {
		_ = auth.Login(r, gollmauth.ToModel(fresh), false)
		user = gollmauth.ToModel(fresh)
	}
	msg := fmt.Sprintf("Contraseña cambiada. Sesiones revocadas: %d (la tuya sigue activa).", revoked)
	if len(next) < 8 {
		msg += " Aviso: es corta (menos de 8 caracteres); en un VPS usa una larga."
	}
	return shell.Page(page(r, user, "", msg))
}

const styleBlock = `<style>
:root{color-scheme:dark}*{box-sizing:border-box}
body{font-family:ui-sans-serif,system-ui,-apple-system,"Segoe UI",Roboto,Inter,Arial,sans-serif;background:radial-gradient(900px 420px at 50% -10%,rgba(163,230,53,.08),transparent 60%),#0a0c0a;color:#e8ede4;margin:0}
main{max-width:980px;margin:0 auto;padding:28px 20px 48px}
a{color:#a3e635;text-decoration:none}a:hover{text-decoration:underline}
h1{font-size:1.5rem;margin:.2rem 0 .3rem;display:flex;gap:10px;align-items:center}
h1 .lucide{width:26px;height:26px;color:#a3e635}
.sub{color:#9aa695;margin:0 0 1.4rem}
.card{background:#10130f;border:1px solid #232a20;border-radius:16px;padding:18px 20px;margin:0 0 16px}
.grid{display:grid;grid-template-columns:repeat(auto-fit,minmax(150px,1fr));gap:12px;margin-bottom:16px}
.stat{background:#10130f;border:1px solid #232a20;border-radius:16px;padding:16px}
.stat b{font-size:1.6rem;display:block}.stat span{color:#9aa695;font-size:.85rem}
table{width:100%;border-collapse:collapse;font-size:.92rem}
th,td{text-align:left;padding:.5rem .6rem;border-bottom:1px solid #1c221a}
th{color:#9aa695;font-weight:600}td.n,th.n{text-align:right}
.bar{height:8px;background:#1c221a;border-radius:99px;overflow:hidden;min-width:90px}
.bar i{display:block;height:100%;background:#a3e635;border-radius:99px}
.tabs{display:flex;gap:8px;margin:0 0 16px}
.tabs a{border:1px solid #232a20;border-radius:99px;padding:.4rem 1rem;color:#c6cfc0}
.tabs a.on{background:#a3e635;color:#16210a;font-weight:700;border-color:transparent}
.err{color:#ffb4c0}.muted{color:#9aa695}
label{display:block;font-size:.85rem;margin:0 0 .35rem;color:#c6cfc0;font-weight:600}
input{width:100%;padding:.68rem .8rem;margin:0 0 1rem;border-radius:11px;border:1px solid #232a20;background:#151a14;color:inherit;font:inherit}
input:focus{outline:2px solid #65a30d;outline-offset:1px;border-color:transparent}
button{padding:.72rem 1.4rem;border:0;border-radius:11px;background:#a3e635;color:#16210a;font-weight:700;cursor:pointer;font:inherit;display:inline-flex;align-items:center;gap:8px}
button:hover{background:#b6f04d}button .lucide{width:18px;height:18px}
.alert{border-radius:11px;padding:.65rem .85rem;font-size:.92rem;margin:0 0 1rem}
.alert.bad{background:#2b1416;border:1px solid #6e2430;color:#ffb4c0}
.alert.ok{background:#16210a;border:1px solid #3f6212;color:#d9f99d}
.alert.warn{background:#2a2110;border:1px solid #713f12;color:#fde68a}
.btn-ghost{background:transparent;color:#e8ede4;border:1px solid #232a20}
.btn-ghost:hover{background:#151a14}
.btn-danger{background:transparent;color:#ffb4c0;border:1px solid #6e2430}
.btn-danger:hover{background:#2b1416}
.card h2{margin:0 0 12px;font-size:1.05rem;display:flex;gap:9px;align-items:center}
.card h2 .lucide{width:20px;height:20px;color:#a3e635}
.card.narrow{max-width:30rem}
.user-mail{font-weight:700;margin:0 0 6px}
.card .hint{color:#9aa695;margin:0;line-height:1.55}
</style>
`

func page(r *web.Request, user *models.User, problem, notice string) string {
	alert := ""
	if problem != "" {
		alert = fmt.Sprintf(`<p class="alert bad" role="alert">%s</p>`, html.EscapeString(problem))
	}
	if notice != "" {
		alert = fmt.Sprintf(`<p class="alert ok" role="status">%s</p>`, html.EscapeString(notice))
	}
	return icons.Inline(fmt.Sprintf(`<!DOCTYPE html>
<html lang="es"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Cuenta · GoLLM-API</title>
<link rel="icon" type="image/svg+xml" href="/favicon.svg">%s%s</head><body class="gshell">%s<div class="g-main"><main>
<h1>%s<i data-lucide="circle-user-round"></i> Cuenta</h1>
<p class="sub">Tu usuario, tu contraseña y tu sesión.</p>
<div class="card narrow">
<h2><i data-lucide="circle-user-round"></i> Usuario</h2>
<p class="user-mail">%s</p>
<p class="hint">Es el usuario con el que inicias sesión en este panel.</p>
</div>
<div class="card narrow">
<h2><i data-lucide="key-round"></i> Contraseña</h2>
%s
<form method="post" action="/cuenta/password">
<input type="hidden" name="_token" value="%s">
<label for="current_password">Contraseña actual</label>
<input id="current_password" name="current_password" type="password" autocomplete="current-password" required>
<label for="new_password">Contraseña nueva</label>
<input id="new_password" name="new_password" type="password" autocomplete="new-password" required>
<label for="confirm_password">Confirmar contraseña nueva</label>
<input id="confirm_password" name="confirm_password" type="password" autocomplete="new-password" required>
<button type="submit"><i data-lucide="key-round"></i> Cambiar contraseña</button>
</form>
<p class="hint">Cambiarla revoca tus otras sesiones; esta sigue activa.</p>
</div>
<div class="card narrow">
<h2><i data-lucide="log-out"></i> Sesión</h2>
<p class="hint">Sesión activa de %s en este navegador.</p>
<form method="post" action="/logout">
<input type="hidden" name="_token" value="%s">
<button type="submit" class="btn-danger"><i data-lucide="log-out"></i> Cerrar sesión</button>
</form>
</div>
</main></div>
%s
</body></html>`, styleBlock, shell.Style, shell.Sidebar("cuenta", csrf(r)),
		shell.MenuButton, html.EscapeString(user.Email),
		alert, html.EscapeString(csrf(r)),
		html.EscapeString(user.Email), html.EscapeString(csrf(r)), shell.Script))
}
