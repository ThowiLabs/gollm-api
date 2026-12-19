package playground

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.laravel.com/auth"
	"go.laravel.com/web"

	"app/internal/llmapi"
	"app/internal/playground"
	"app/models"

	_ "app/internal/freellmdb" // registers the sqlite driver
)

func testDeps(t *testing.T) {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	for _, stmt := range []string{
		`CREATE TABLE playground_conversations (id INTEGER PRIMARY KEY AUTOINCREMENT,
			title TEXT NOT NULL DEFAULT '', messages_json TEXT NOT NULL DEFAULT '[]',
			model TEXT, system_prompt TEXT, created_at_ms INTEGER NOT NULL, updated_at_ms INTEGER NOT NULL)`,
		`CREATE TABLE models (id INTEGER PRIMARY KEY, platform TEXT, model_id TEXT,
			display_name TEXT, enabled INTEGER, key_id INTEGER, supports_vision INTEGER)`,
		`CREATE TABLE playground_attachments (sha256 TEXT PRIMARY KEY, mime TEXT, data BLOB, size INTEGER, created_at_ms INTEGER)`,
		`CREATE TABLE api_keys (id INTEGER PRIMARY KEY, platform TEXT, enabled INTEGER)`,
		`CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT)`,
		`CREATE TABLE requests (model_db_id INTEGER, status TEXT, latency_ms INTEGER, created_at TEXT)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	old := makeDeps
	makeDeps = func(r *web.Request) deps {
		return deps{svc: &playground.Service{Q: db, Chat: func(context.Context, []byte) llmapi.Result {
			return llmapi.Result{Status: 503, Body: llmapi.ErrorBody("no key", "server_error", "no_key_available")}
		}}}
	}
	t.Cleanup(func() { makeDeps = old; db.Close() })
}

func request(method, path, body string, signedIn bool) *web.Request {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if i := strings.LastIndex(path, "/conversations/"); i >= 0 {
		req.SetPathValue("id", path[i+len("/conversations/"):])
	}
	if signedIn {
		req = req.WithContext(auth.WithUser(req.Context(), &models.User{ID: 1, Email: "demo"}))
	}
	return web.NewRequest(req)
}

func TestPlaygroundRequiresSession(t *testing.T) {
	testDeps(t)
	if res := Show(request(http.MethodGet, "/playground", "", false)); res.Status != http.StatusFound {
		t.Fatalf("guest page status %d", res.Status)
	}
	if res := Models(request(http.MethodGet, "/playground/models", "", false)); res.Status != http.StatusUnauthorized {
		t.Fatalf("guest models status %d", res.Status)
	}
	if res := Chat(request(http.MethodPost, "/playground/chat", `{"content":"hola"}`, false)); res.Status != http.StatusUnauthorized {
		t.Fatalf("guest chat status %d", res.Status)
	}
	if res := DeleteConversation(request(http.MethodDelete, "/playground/conversations/1", "", false)); res.Status != http.StatusUnauthorized {
		t.Fatalf("guest delete status %d", res.Status)
	}
	if res := RenameConversation(request(http.MethodPut, "/playground/conversations/1", `{"title":"x"}`, false)); res.Status != http.StatusUnauthorized {
		t.Fatalf("guest rename status %d", res.Status)
	}
	if res := RenderMarkdown(request(http.MethodPost, "/playground/render", `{"text":"hola"}`, false)); res.Status != http.StatusUnauthorized {
		t.Fatalf("guest render status %d", res.Status)
	}
}

func TestPlaygroundPageAndModelsSignedIn(t *testing.T) {
	testDeps(t)
	res := Show(request(http.MethodGet, "/playground", "", true))
	if res.Status != 0 && res.Status != http.StatusOK {
		t.Fatalf("page status %d", res.Status)
	}
	if !strings.Contains(string(res.Body), "Playground") ||
		!strings.Contains(string(res.Body), "/playground/chat") ||
		!strings.Contains(string(res.Body), "--lime:#a3e635") ||
		!strings.Contains(string(res.Body), "composer") ||
		!strings.Contains(string(res.Body), "lucide-paperclip") ||
		!strings.Contains(string(res.Body), "application/pdf") ||
		!strings.Contains(string(res.Body), "/playground/render") ||
		!strings.Contains(string(res.Body), "codewrap") ||
		!strings.Contains(string(res.Body), "editIndex") ||
		!strings.Contains(string(res.Body), "Regenerar") ||
		!strings.Contains(string(res.Body), "refresh-cw") {
		t.Fatalf("page body missing chat wiring: %.200s", res.Body)
	}
	// Ronda B (correcciones del dueño): iconos SVG inline sin CDN,
	// sin historial/lista de conversaciones y Nueva borra la
	// anterior vía DELETE. Foco texto: el sidebar ya no muestra
	// media/búsqueda/decisiones/especialistas.
	body := string(res.Body)
	for _, want := range []string{
		"lucide-layout-dashboard", "lucide-messages-square",
		"lucide-paperclip", "lucide-arrow-up", "lucide-pencil",
		"lucide-refresh-cw", "lucide-copy", "lucide-check",
		"Nueva conversación", "ICON_SVG",
		"api(\"/playground/conversations/\" + previous, {method: \"DELETE\"})",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("page missing %q", want)
		}
	}
	for _, banned := range []string{
		"unpkg.com/lucide", "id=\"convs\"", "loadConversations", "Renombrar",
		"/admin/media-models", "/admin/search-engines",
		"/admin/decision-models", "/admin/specialist-models",
	} {
		if strings.Contains(body, banned) {
			t.Fatalf("page still contains %q", banned)
		}
	}
	res = Models(request(http.MethodGet, "/playground/models", "", true))
	if !strings.Contains(string(res.Body), `"auto"`) {
		t.Fatalf("models body %s", res.Body)
	}
	res = Conversations(request(http.MethodGet, "/playground/conversations", "", true))
	if !strings.Contains(string(res.Body), `"conversations":[]`) {
		t.Fatalf("conversations body %s", res.Body)
	}
}

func TestPlaygroundRenameAndRenderSignedIn(t *testing.T) {
	testDeps(t)
	// Seed through the service the handler uses.
	res := RenderMarkdown(request(http.MethodPost, "/playground/render",
		`{"text":"**hola** <script>alert(1)</script>"}`, true))
	if !strings.Contains(string(res.Body), "<strong>hola</strong>") ||
		strings.Contains(string(res.Body), "<script") {
		t.Fatalf("render body %s", res.Body)
	}
	res = RenameConversation(request(http.MethodPut, "/playground/conversations/999",
		`{"title":"nuevo"}`, true))
	if res.Status != http.StatusNotFound {
		t.Fatalf("rename missing status %d body %s", res.Status, res.Body)
	}
}

func TestMsgActionsVisiblesEnReposo(t *testing.T) {
	html := pageHTML
	// Causa raíz de «invisibles» (2026-12-19): opacity .62 en reposo,
	// icono 14px en color muted y borde casi negro. Deben verse sin
	// hover: opacidad plena, texto claro, borde visible, 34px/17px.
	for _, want := range []string{
		".msg-actions{display:flex; gap:6px; margin-top:7px; padding:0 2px; opacity:1}",
		"width:34px; height:34px; background:var(--panel2); border:1px solid var(--user-line); color:var(--text);",
		".msg-actions .lucide{width:17px;height:17px}",
		".msg-actions button:hover{color:var(--lime-ink); background:var(--lime);",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("falta CSS de acciones visibles: %s", want)
		}
	}
	for _, banned := range []string{"opacity:.62", ".msg-actions .lucide{width:14px"} {
		if strings.Contains(html, banned) {
			t.Fatalf("acciones tenues en reposo: %s", banned)
		}
	}
	// Causa raíz real (2026-12-19): los botones se creaban con
	// placeholder <i data-lucide> y refreshIcons() corría antes de
	// insertar la fila en el documento, así que nunca los
	// encontraba y quedaban vacíos. El SVG debe ir directo en el
	// botón desde ICON_SVG, con path/rect no vacío por icono.
	for _, want := range []string{
		`btn.innerHTML = ICON_SVG[icon] || "";`,
		`btn.innerHTML = ICON_SVG["check"];`,
		`btn.innerHTML = ICON_SVG["copy"];`,
		`"copy": "<svg class=\"lucide lucide-copy\"`,
		`"pencil": "<svg class=\"lucide lucide-pencil\"`,
		`"refresh-cw": "<svg class=\"lucide lucide-refresh-cw\"`,
		`stroke=\"currentColor\"`,
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("botón de acción sin SVG directo: %s", want)
		}
	}
	if strings.Contains(html, `btn.innerHTML = '<i data-lucide="' + icon + '"></i>';`) {
		t.Fatal("iconBtn volvió al placeholder que refreshIcons no alcanza")
	}
	appendAt := strings.Index(html, `$("thread").appendChild(row);`)
	refreshAt := strings.Index(html[appendAt:], "refreshIcons();")
	if appendAt < 0 || refreshAt < 0 {
		t.Fatal("la fila debe insertarse antes de refreshIcons()")
	}
}

// TestLogoTogglePlayground: el logo es el botón mostrar/ocultar
// sidebar también en el playground; sideBtn queda solo móvil.
func TestLogoTogglePlayground(t *testing.T) {
	html := page("tok")
	for _, want := range []string{
		`class="logo-toggle" id="logoBtn"`,
		`aria-controls="side"`, ".logo-toggle:hover .logo-icon",
		"#sideBtn{display:none;flex:none}",
		`$("logoBtn").onclick = toggleSide;`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("playground logo toggle missing %q", want)
		}
	}
}
