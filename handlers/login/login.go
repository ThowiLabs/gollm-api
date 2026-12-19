// Package login is gollm-api's own sign-in page. The Halogen panel
// runs WithoutLogin(), so guests land here: credentials are verified
// with scrypt against the original users table (gollmauth), a row is
// minted in the original sessions table, and the user is bridged into
// the framework guard the panel reads. There is no public
// registration; the first account comes from gollm:create-user.
package login

import (
	"fmt"
	"html"
	"net/http"
	"strconv"
	"time"

	"go.laravel.com/auth"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/web"

	"app/internal/gollmauth"
	"app/internal/icons"
	"app/internal/shell"
	"app/models"
)

// limiter is process-wide, like the original's in-memory throttle.
var limiter = gollmauth.NewLimiter()

// Show renders the sign-in form. Already-authenticated visitors (the
// gollmauth middleware bridges a valid cookie before this runs on
// other paths; /login itself is excluded, so check the cookie here)
// go straight to the panel.
func Show(r *web.Request) *web.Response {
	if token := r.CookieValue(gollmauth.CookieName); token != "" {
		session, err := gollmauth.ValidateSession(r, db.From(r), token)
		if err == nil && session != nil {
			if auth.User[models.User](r) == nil {
				_ = auth.Login(r, gollmauth.ToModel(&session.User), false)
			}
			return auth.RedirectIntended("/panel")
		}
	}
	return shell.Page(icons.Inline(page(r, "", "")))
}

// Store verifies username + password and starts a session. The
// username is looked up in the original users.email column.
func Store(r *web.Request) *web.Response {
	email := r.FormValue("username")
	if email == "" {
		email = r.FormValue("email")
	}
	password := r.FormValue("password")
	ip := r.IP()

	if locked := limiter.LockedFor(email, ip); locked > 0 {
		res := shell.Page(icons.Inline(page(r, email,
			"Demasiados intentos fallidos. Inténtalo de nuevo en unos minutos.")))
		res.WithStatus(http.StatusTooManyRequests)
		res.WithHeader("Retry-After", strconv.Itoa(int(locked.Round(time.Second).Seconds())))
		return res
	}

	user, err := gollmauth.VerifyCredentials(r, db.From(r), email, password)
	if err != nil {
		return web.Fail(err)
	}
	if user == nil {
		limiter.RecordFailure(email, ip)
		res := shell.Page(icons.Inline(page(r, email, "Las credenciales no coinciden con nuestros registros.")))
		res.WithStatus(http.StatusUnauthorized)
		return res
	}
	limiter.Clear(email, ip)

	token, err := gollmauth.CreateSession(r, db.From(r), user.ID)
	if err != nil {
		return web.Fail(err)
	}
	model := gollmauth.ToModel(user)
	if err := auth.Login(r, model, false); err != nil {
		return web.Fail(err)
	}

	res := auth.RedirectIntended("/panel")
	res.WithCookie(sessionCookie(r, token, int(gollmauth.SessionTTL.Seconds())))
	return res
}

// Logout revokes the sessions row, clears the cookie and signs the
// framework guard out.
func Logout(r *web.Request) *web.Response {
	if token := r.CookieValue(gollmauth.CookieName); token != "" {
		if err := gollmauth.DeleteSession(r, db.From(r), token); err != nil {
			return web.Fail(err)
		}
	}
	_ = auth.Logout(r)
	res := web.Redirect("/login")
	res.WithCookie(sessionCookie(r, "", -1))
	return res
}

// sessionCookie builds the gollm_session cookie. Secure is set when
// the request itself is HTTPS or the app runs in production (behind
// the VPS reverse proxy TLS terminates there and the app sees plain
// HTTP, but the browser must still only send the cookie over HTTPS).
// Local development over http://127.0.0.1 stays usable.
func sessionCookie(r *web.Request, token string, maxAge int) *http.Cookie {
	secure := r.IsSecure()
	if cfg := config.From(r); cfg != nil && cfg.App.Env == config.Production {
		secure = true
	}
	return &http.Cookie{
		Name:     gollmauth.CookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	}
}

func page(r *web.Request, email, problem string) string {
	token := ""
	if r.HasSession() {
		token = r.Session().Token()
	}
	alert := ""
	if problem != "" {
		alert = fmt.Sprintf(`<p class="alert danger" role="alert">%s</p>`, html.EscapeString(problem))
	}
	return fmt.Sprintf(`<!DOCTYPE html>
<html lang="es">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Iniciar sesión · GoLLM-API</title>
<link rel="icon" type="image/svg+xml" href="/favicon.svg">%s%s
<style>
body{display:grid;place-items:center;min-height:100vh;padding:20px}
main.panel{position:relative;width:min(25rem,94vw);padding:28px}
#themeToggle{position:absolute;top:14px;right:14px}
.brand{padding:0 0 18px}
h1{font-size:clamp(27px,4vw,34px);line-height:1.1;letter-spacing:-1.3px;margin:0 0 9px;font-weight:750}
p.sub{color:var(--on-surface-variant);font-size:14px;margin:0 0 22px}
.field{margin:0 0 15px}
.alert{margin:0 0 15px}
.btn{width:100%%}
</style>
</head>
<body>
<main class="panel white">
<button class="icon-btn" id="themeToggle" type="button" aria-label="Cambiar tema" title="Cambiar tema"><span class="icon-moon"><i data-lucide="moon"></i></span><span class="icon-sun"><i data-lucide="sun"></i></span></button>
<div class="brand"><div class="brand-mark"><img src="/favicon.svg" alt="GoLLM-API"></div><div><strong>GoLLM-API</strong><small>gateway de providers free</small></div></div>
<div class="eyebrow">Panel de administración</div>
<h1>Iniciar sesión</h1>
<p class="sub">Entra con tu cuenta para administrar providers, modelos y claves.</p>
%s
<form method="post" action="/login">
<input type="hidden" name="_token" value="%s">
<div class="field"><label for="username">Usuario</label>
<input class="control" id="username" name="username" type="text" autocomplete="username" required value="%s"></div>
<div class="field"><label for="password">Contraseña</label>
<input class="control" id="password" name="password" type="password" autocomplete="current-password" required></div>
<button type="submit" class="btn filled"><i data-lucide="log-in"></i> Entrar</button>
</form>
</main>
<script>document.getElementById("themeToggle").addEventListener("click",function(){var next=document.documentElement.dataset.theme==="dark"?"light":"dark";document.documentElement.dataset.theme=next;try{localStorage.setItem("gollm-theme",next)}catch(e){}});</script>
</body>
</html>`, shell.ThemeInit, shell.Style, alert, html.EscapeString(token), html.EscapeString(email))
}
