// Package playground serves the panel chat page and its JSON/SSE
// endpoints under /playground. It is the application's own
// page, not a Halogen custom page: Halogen custom pages render
// through a host React component registered in an asset module
// (own React + build, which this project does not do) and their
// page handlers answer one JSON value, with no streaming. So the
// page is plain Go HTML with a little inline JS, linked from the
// panel sidebar (navigation item in admin/panel.go), authenticated
// by the same session as the panel, and chat runs through the
// llmapi engine in-process — the unified key never reaches the
// browser.
package playground

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"go.laravel.com/auth"
	"go.laravel.com/db"
	"go.laravel.com/web"

	"app/internal/llmapi"
	"app/internal/playground"
	"app/internal/shell"
	"app/models"
)

// deps is what a request needs; tests swap makeDeps for a fake
// database and a mock chat engine.
type deps struct {
	svc *playground.Service
}

var makeDeps = func(r *web.Request) deps {
	engine := llmapi.DBService()
	return deps{svc: &playground.Service{
		Q:    db.From(r),
		Chat: func(ctx context.Context, raw []byte) llmapi.Result { return engine.Chat(ctx, raw) },
	}}
}

func currentUser(r *web.Request) (user *models.User) {
	// auth.Check/User panic when the context carries no
	// authentication at all (no session middleware ran); treat
	// that as a guest instead of a 500.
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

func jsonError(status int, message string) *web.Response {
	res := web.JSON(map[string]any{"error": map[string]string{"message": message}})
	res.WithStatus(status)
	return res
}

// Show renders the chat page. Guests go to /login (the route also
// sits behind auth.Authenticate; this keeps the handler honest on
// its own).
func Show(r *web.Request) *web.Response {
	if currentUser(r) == nil {
		return web.Redirect("/login")
	}
	token := ""
	if r.HasSession() {
		token = r.Session().Token()
	}
	return shell.Page(page(token))
}

// Models serves the model picker options.
func Models(r *web.Request) *web.Response {
	if currentUser(r) == nil {
		return jsonError(http.StatusUnauthorized, "Inicia sesión primero.")
	}
	options, err := makeDeps(r).svc.Models(r)
	if err != nil {
		return web.Fail(err)
	}
	return web.JSON(map[string]any{"models": options})
}

// Conversations lists saved conversation summaries.
func Conversations(r *web.Request) *web.Response {
	if currentUser(r) == nil {
		return jsonError(http.StatusUnauthorized, "Inicia sesión primero.")
	}
	list, err := makeDeps(r).svc.List(r)
	if err != nil {
		return web.Fail(err)
	}
	return web.JSON(map[string]any{"conversations": list})
}

// Conversation loads one saved conversation.
func Conversation(r *web.Request) *web.Response {
	if currentUser(r) == nil {
		return jsonError(http.StatusUnauthorized, "Inicia sesión primero.")
	}
	id, err := r.PathInt("id")
	if err != nil {
		return jsonError(http.StatusBadRequest, "Id de conversación inválido.")
	}
	conv, err := makeDeps(r).svc.Get(r, id)
	if errors.Is(err, playground.ErrNotFound) {
		return jsonError(http.StatusNotFound, "Conversación no encontrada.")
	}
	if err != nil {
		return web.Fail(err)
	}
	return web.JSON(conv)
}

// DeleteConversation removes one saved conversation.
func DeleteConversation(r *web.Request) *web.Response {
	if currentUser(r) == nil {
		return jsonError(http.StatusUnauthorized, "Inicia sesión primero.")
	}
	id, err := r.PathInt("id")
	if err != nil {
		return jsonError(http.StatusBadRequest, "Id de conversación inválido.")
	}
	err = makeDeps(r).svc.Delete(r, id)
	if errors.Is(err, playground.ErrNotFound) {
		return jsonError(http.StatusNotFound, "Conversación no encontrada.")
	}
	if err != nil {
		return web.Fail(err)
	}
	return web.JSON(map[string]bool{"success": true})
}

// RenameConversation retitles one conversation (PUT, like the
// original's update: a rename never re-sends the transcript).
func RenameConversation(r *web.Request) *web.Response {
	if currentUser(r) == nil {
		return jsonError(http.StatusUnauthorized, "Inicia sesión primero.")
	}
	id, err := r.PathInt("id")
	if err != nil {
		return jsonError(http.StatusBadRequest, "Id de conversación inválido.")
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if err != nil {
		return web.Fail(err)
	}
	var body struct {
		Title string `json:"title"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return jsonError(http.StatusBadRequest, "JSON inválido.")
	}
	err = makeDeps(r).svc.Rename(r, id, body.Title)
	if errors.Is(err, playground.ErrNotFound) {
		return jsonError(http.StatusNotFound, "Conversación no encontrada.")
	}
	if err != nil {
		return jsonError(http.StatusBadRequest, err.Error())
	}
	return web.JSON(map[string]any{"success": true, "title": body.Title})
}

// RenderMarkdown renders one assistant bubble's markdown to safe
// HTML (internal/playground.RenderMarkdown). The page calls it
// throttled while streaming and once at done, and for history
// bubbles on load; user text stays plain and never comes here.
func RenderMarkdown(r *web.Request) *web.Response {
	if currentUser(r) == nil {
		return jsonError(http.StatusUnauthorized, "Inicia sesión primero.")
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return web.Fail(err)
	}
	var body struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return jsonError(http.StatusBadRequest, "JSON inválido.")
	}
	return web.JSON(map[string]string{"html": playground.RenderMarkdown(body.Text)})
}

// Chat streams one turn as SSE events (start/delta/done/error).
// Authentication is the panel session; CSRF is the web group's,
// via the X-CSRF-TOKEN header the page sends.
func Chat(r *web.Request) *web.Response {
	if currentUser(r) == nil {
		return jsonError(http.StatusUnauthorized, "Inicia sesión primero.")
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 16<<20)) // images ride as base64 data URIs
	if err != nil {
		return web.Fail(err)
	}
	var req playground.SendRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return jsonError(http.StatusBadRequest, "JSON inválido.")
	}
	svc := makeDeps(r).svc
	res := web.Stream(func(w io.Writer) error {
		emit := func(ev playground.Event) error {
			data, err := json.Marshal(ev)
			if err != nil {
				return err
			}
			if _, err := io.WriteString(w, "data: "+string(data)+"\n\n"); err != nil {
				return err
			}
			if flusher, ok := w.(interface{ Flush() }); ok {
				flusher.Flush()
			}
			return nil
		}
		if err := svc.Send(r, req, emit); err != nil {
			// Validation and not-found land here before any event;
			// upstream failures already went out as error events.
			return emit(playground.Event{Type: "error", Message: err.Error()})
		}
		return nil
	})
	res.WithHeader("Content-Type", "text/event-stream")
	res.WithHeader("Cache-Control", "no-cache")
	res.WithHeader("X-Accel-Buffering", "no")
	return res
}

// Attachment serves one stored image's bytes to the page's <img>
// (same session auth; the original's GET /attachments/:sha).
func Attachment(r *web.Request) *web.Response {
	if currentUser(r) == nil {
		return jsonError(http.StatusUnauthorized, "Inicia sesión primero.")
	}
	mime, data, err := makeDeps(r).svc.Attachment(r, r.PathValue("sha"))
	if errors.Is(err, playground.ErrNotFound) {
		return jsonError(http.StatusNotFound, "Adjunto no encontrado.")
	}
	if err != nil {
		return web.Fail(err)
	}
	res := web.Stream(func(w io.Writer) error {
		_, err := w.Write(data)
		return err
	})
	res.WithHeader("Content-Type", mime)
	res.WithHeader("Cache-Control", "private, max-age=86400")
	return res
}
