package gollmauth

import (
	"net/http"
	"strings"

	"go.laravel.com/auth"
	"go.laravel.com/db"
	"go.laravel.com/web"

	"app/models"
)

// Middleware keeps the framework guard and the original sessions
// table in agreement, with the table as the source of truth. It runs
// after auth.Session in the web stack:
//
//   - framework user present but the gollm_session cookie is missing,
//     unknown, expired, or belongs to another user: the framework
//     session is logged out and the visitor is sent to /login. This
//     is what makes revoking a sessions row (logout elsewhere, expiry,
//     password change in the original) take effect immediately.
//   - framework guest but a valid gollm_session cookie: the user is
//     bridged back into the guard with auth.Login, so the 30-day
//     original session outlives the framework's shorter session
//     cookie instead of forcing a fresh password prompt.
//   - guest without a valid cookie: passes through; the panel and
//     auth.Authenticate decide where guests go.
//
// /login, /logout, /up and /v1/* are excluded: the login page must render
// for the very people this middleware would redirect, logout must be
// able to clear a broken state, and /up is the health check.
type Middleware struct{}

func (Middleware) Handle(r *web.Request, next web.Next) *web.Response {
	path := r.URL.Path
	if path == "/login" || path == "/logout" || path == "/up" || strings.HasPrefix(path, "/v1/") {
		return next(r)
	}

	token := r.CookieValue(CookieName)
	current := auth.User[models.User](r)

	if token == "" {
		if current != nil {
			return forceLogout(r)
		}
		return next(r)
	}

	session, err := ValidateSession(r, db.From(r), token)
	if err != nil {
		return web.Fail(err)
	}
	if session == nil {
		if current != nil {
			return forceLogout(r)
		}
		return next(r)
	}
	if current != nil && current.ID != session.User.ID {
		return forceLogout(r)
	}
	if current == nil {
		user := ToModel(&session.User)
		if err := auth.Login(r, user, false); err != nil {
			return web.Fail(err)
		}
		// Login writes the session for the next request; the panel
		// reads the guard from this request's context, which
		// auth.Session already resolved as guest, so put the user
		// there too or this very request still looks signed out.
		return next(r.WithContext(auth.WithUser(r.Context(), user)))
	}
	return next(r)
}

func forceLogout(r *web.Request) *web.Response {
	_ = auth.Logout(r)
	res := web.Redirect("/login")
	res.WithCookie(&http.Cookie{
		Name:     CookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	// Only GETs get a friendly redirect; a POST that lost its session
	// (expired mid-work) should not silently replay against /login.
	if r.Method != http.MethodGet && !strings.HasPrefix(r.URL.Path, "/admin") {
		res.WithStatus(http.StatusUnauthorized)
	}
	return res
}
