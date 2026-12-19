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
	return web.HTML(icons.Inline(page(r, "", "")))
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
		res := web.HTML(icons.Inline(page(r, email,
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
		res := web.HTML(icons.Inline(page(r, email, "Las credenciales no coinciden con nuestros registros.")))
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
		alert = fmt.Sprintf(`<p class="alert" role="alert">%s</p>`, html.EscapeString(problem))
	}
	return fmt.Sprintf(`<!DOCTYPE html>
<html lang="es">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Iniciar sesión · GoLLM-API</title>
<link rel="icon" type="image/svg+xml" href="/favicon.svg">
<style>
:root{color-scheme:light;--ms-primary:#6750a4;--ms-surface:#fdf7ff;--ms-lowest:#fff;--ms-low:#f7f1fa;--ms-on:#1d1b20;--ms-variant:#49454f;--ms-outline:#79747e;--ms-ov:#cac4d0}
@media(prefers-color-scheme:dark){:root{color-scheme:dark;--ms-primary:#d0bcff;--ms-surface:#141218;--ms-lowest:#1d1a22;--ms-low:#211f26;--ms-on:#e6e0e9;--ms-variant:#cac4d0;--ms-outline:#938f99;--ms-ov:#49454f}}
*{box-sizing:border-box}
body{font-family:Inter,Roboto,ui-sans-serif,system-ui,-apple-system,"Segoe UI",Arial,sans-serif;
background:var(--ms-surface);
color:var(--ms-on);display:grid;place-items:center;min-height:100vh;margin:0;padding:20px}
main{background:var(--ms-lowest);border:1px solid var(--ms-ov);border-radius:18px;padding:2rem;width:min(23rem,94vw);
box-shadow:0 1px 2px #211a2b14,0 6px 18px #211a2b0d}
.mark{width:52px;height:52px;display:block;margin-bottom:14px}
h1{font-size:1.35rem;margin:0 0 .25rem;letter-spacing:-.01em}
p.sub{color:var(--ms-variant);margin:0 0 1.5rem;font-size:.92rem}
label{display:block;font-size:.85rem;margin:0 0 .35rem;color:var(--ms-variant);font-weight:600}
input{width:100%%;box-sizing:border-box;padding:.68rem .8rem;margin:0 0 1rem;border-radius:11px;
border:1px solid var(--ms-outline);background:var(--ms-lowest);color:inherit;font:inherit}
input:focus{outline:2px solid var(--ms-primary);outline-offset:1px;border-color:transparent}
button{width:100%%;padding:.72rem;border:0;border-radius:999px;background:var(--ms-primary);color:#fff;
font-weight:700;cursor:pointer;font:inherit;display:flex;align-items:center;justify-content:center;gap:8px}
button:hover{filter:brightness(1.08)}
button .lucide{width:18px;height:18px}
.alert{background:#ffdad6;border:1px solid #ba1a1a;color:#601410;border-radius:11px;padding:.6rem .8rem;font-size:.9rem}
</style>
</head>
<body>
<main>
<img class="mark" src="/favicon.svg" alt="GoLLM-API" width="52" height="52">
<h1>GoLLM-API</h1>
<p class="sub">Inicia sesión en el panel de administración.</p>
%s
<form method="post" action="/login">
<input type="hidden" name="_token" value="%s">
<label for="username">Usuario</label>
<input id="username" name="username" type="text" autocomplete="username" required value="%s">
<label for="password">Contraseña</label>
<input id="password" name="password" type="password" autocomplete="current-password" required>
<button type="submit"><i data-lucide="log-in"></i> Entrar</button>
</form>
</main>
</body>
</html>`, alert, html.EscapeString(token), html.EscapeString(email))
}
