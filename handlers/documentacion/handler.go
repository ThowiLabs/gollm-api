// Package documentacion es la página propia /documentacion:
// markdown interpretado a HTML en cards expandibles, con botón
// para copiar la doc completa o cada card y pasársela a un LLM
// para que configure el cliente. El origen real se sustituye en
// el navegador (location.origin) al mostrar y al copiar.
package documentacion

import (
	"html"
	"strings"

	"go.laravel.com/auth"
	"go.laravel.com/web"

	"app/internal/icons"
	"app/internal/playground"
	"app/internal/shell"
	"app/models"
)

type card struct {
	ID, Title, Summary, Markdown string
}

var cards = []card{
	{ID: "inicio", Title: "Inicio rápido para tu LLM", Summary: "Configura un cliente en un minuto y pásale esta doc.", Markdown: "## Inicio rápido\n\nGoLLM-API es un gateway local: una sola clave unificada `sk-...` y un solo endpoint para todos tus providers free de texto y búsqueda.\n\n- **Base OpenAI:** `__ORIGIN__/v1`\n- **Base Anthropic:** `__ORIGIN__` (sin `/v1`)\n- **Clave:** la unificada `sk-...` de Panel → Conectarte. Nunca pegues claves de providers en el cliente.\n- **Modelo recomendado:** `auto` (elige el mejor free disponible, con failover).\n\nInstrucción para el LLM que configure el cliente: usa base OpenAI `__ORIGIN__/v1`, clave unificada `sk-...` que te dé el dueño y modelo `auto`. No inventes otra base ni otro modelo.\n"},
	{ID: "openai", Title: "LLM texto: API OpenAI", Summary: "Chat, modelos, embeddings, Responses y streaming.", Markdown: "## LLM texto (OpenAI)\n\n```http\nGET __ORIGIN__/v1/models\nAuthorization: Bearer sk-...\n```\n\n```http\nPOST __ORIGIN__/v1/chat/completions\nAuthorization: Bearer sk-...\nContent-Type: application/json\n\n{\"model\":\"auto\",\"messages\":[{\"role\":\"user\",\"content\":\"Hola\"}],\"stream\":true}\n```\n\n- `model`: `auto`, `auto:<provider>`, `auto:<perfil>` o un modelo exacto de `GET /v1/models`.\n- Streaming SSE con `stream:true`; herramientas, visión e imágenes según el modelo servido.\n- También: `POST /v1/responses`, `POST /v1/embeddings`, `POST /v1/completions`.\n- Con imagen, `auto` solo enruta a modelos con visión.\n- Saturación (429/503): el gateway reintenta y hace failover; el cliente no debe reintentar en bucle.\n"},
	{ID: "anthropic", Title: "LLM texto: API Anthropic", Summary: "Messages y count_tokens sin /v1.", Markdown: "## LLM texto (Anthropic)\n\nBase sin `/v1`: `__ORIGIN__`\n\n```http\nPOST __ORIGIN__/v1/messages\nx-api-key: sk-...\nanthropic-version: 2023-06-01\nContent-Type: application/json\n\n{\"model\":\"claude-sonnet-4-5\",\"max_tokens\":1024,\"messages\":[{\"role\":\"user\",\"content\":\"Hola\"}]}\n```\n\n- Los alias `claude-*` enrutan a `auto`; también acepta `auto` y modelos exactos.\n- `POST /v1/messages/count_tokens` estima tokens.\n- Herramientas y `web_search` del servidor están soportados.\n"},
	{ID: "busqueda", Title: "Búsqueda web", Summary: "POST /v1/search, engines y failover de motores.", Markdown: "## Búsqueda web\n\n```http\nGET __ORIGIN__/v1/search/engines\nAuthorization: Bearer sk-...\n```\n\n```http\nPOST __ORIGIN__/v1/search\nAuthorization: Bearer sk-...\nContent-Type: application/json\n\n{\"query\":\"noticias de hoy\",\"max_results\":5}\n```\n\n- Motores: Tavily, Exa, Firecrawl, Linkup, Parallel, SerpSearch, Keenable, Brave Search, Outcrawl y TinyFish, más relays propios.\n- Sin motor indicado usa el orden de failover de Panel → Búsqueda; Parallel y Keenable funcionan sin clave si están activados.\n- Las claves se agregan en Claves API → Búsqueda web. Si no hay ningún motor listo responde 503 `no_search_keys`.\n"},
	{ID: "websearch", Title: "web_search dentro del chat", Summary: "El gateway busca y le pasa resultados al modelo.", Markdown: "## web_search en el chat\n\nDeclara la herramienta `web_search` en chat, Responses o Messages y el gateway la ejecuta contra los motores configurados, sin que el cliente tenga que buscar por su cuenta.\n\n```json\n{\"model\":\"auto\",\"messages\":[{\"role\":\"user\",\"content\":\"¿Qué pasó hoy? Busca en la web.\"}],\n \"tools\":[{\"type\":\"function\",\"function\":{\"name\":\"web_search\",\"parameters\":{\"type\":\"object\",\"properties\":{\"query\":{\"type\":\"string\"}},\"required\":[\"query\"]}}}]}\n```\n\nÚsala para datos actuales; para conocimiento estable no hace falta y gasta cupo de búsqueda.\n"},
	{ID: "config-global", Title: "Exportar / importar configuración global", Summary: "Mueve todo a una instancia limpia con archivo cifrado.", Markdown: "## Configuración global\n\nEn Panel → Datos → Configuración global:\n\n1. **Exportar:** contraseña de cuenta + contraseña del archivo (mín. 8). Descarga `gollm-config-*.gollmconfig.json`, cifrado con scrypt + AES-256-GCM. Lleva todos los providers, claves, modelos, perfiles y ajustes.\n2. **Vista previa:** en la instancia destino sube el archivo, pon ambas contraseñas y revisa conteos y providers. La preview no muestra secretos.\n3. **Importar:** escribe `IMPORTAR` y confirma. Reemplaza la configuración actual, guarda antes una copia pre-restore y re-cifra las claves con la `ENCRYPTION_KEY` destino.\n\nNo viajan usuarios, sesiones ni historial. Sin la contraseña del archivo no se puede leer ninguna clave: guárdala aparte.\n"},
	{ID: "errores", Title: "Errores y seguridad", Summary: "Qué significa cada clase y qué no compartir.", Markdown: "## Errores y seguridad\n\n- `401` clave unificada incorrecta. `429/503` saturación o cupo: espera, el gateway ya reintentó y cambió de provider.\n- `503 no_search_keys`: activa Parallel/Keenable o agrega una clave en Claves API → Búsqueda web.\n- La clave unificada `sk-...` es secreta: no la pegues en repos, capturas ni chats públicos.\n- Fuera de tu red, sirve GoLLM-API tras TLS, con `APP_DEBUG=false` y contraseña de cuenta fuerte.\n- `ENCRYPTION_KEY` cifra las claves guardadas: respáldala junto a la base de datos; perderla deja las claves ilegibles.\n"},
}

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

// Show renders /documentacion.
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

func fullMarkdown() string {
	parts := []string{"# GoLLM-API: documentación para configurar tu LLM\n"}
	for _, c := range cards {
		parts = append(parts, c.Markdown)
	}
	return strings.Join(parts, "\n")
}

func page(csrfToken string) string {
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html>
<html lang="es"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Documentación · GoLLM-API</title>
<link rel="icon" type="image/svg+xml" href="/favicon.svg">` + styleBlock + shell.Style + `</head>
<body class="gshell">` + shell.Sidebar("documentacion", csrfToken) + `<div class="g-main"><main>
<header class="top">` + shell.MenuButton + `<h1><i data-lucide="book-open"></i>Documentación</h1>
<button type="button" class="btn" data-copy-doc="doc-full"><i data-lucide="copy"></i>Copiar doc completa</button></header>
<p class="sub">Markdown interpretado a HTML. Copia la doc completa o una card y pásasela a tu LLM para que configure el cliente: lleva el origen real de esta instancia, sin claves.</p>
<div class="out" id="out" role="status"></div>
`)
	for i, c := range cards {
		open := ""
		if i == 0 {
			open = " open"
		}
		b.WriteString(`<details class="card"` + open + `><summary><span><b>` +
			html.EscapeString(c.Title) + `</b><small>` + html.EscapeString(c.Summary) +
			`</small></span><button type="button" class="btn-ghost" data-copy-doc="doc-` + c.ID +
			`"><i data-lucide="copy"></i>Copiar</button></summary><div class="doc-body">` +
			playground.RenderMarkdown(c.Markdown) + `</div></details>` + "\n")
		b.WriteString(`<textarea hidden id="doc-` + c.ID + `">` + html.EscapeString(c.Markdown) + `</textarea>` + "\n")
	}
	b.WriteString(`<textarea hidden id="doc-full">` + html.EscapeString(fullMarkdown()) + `</textarea>
</main></div>` + shell.Script + `
<script>
const $ = id => document.getElementById(id);
function show(text, isError) {
  const el = $("out");
  el.textContent = text;
  el.className = "out" + (isError ? " error" : "");
}
document.querySelectorAll(".doc-body").forEach(el => {
  const walker = document.createTreeWalker(el, NodeFilter.SHOW_TEXT);
  let node;
  while ((node = walker.nextNode())) {
    if (node.nodeValue.includes("__ORIGIN__")) {
      node.nodeValue = node.nodeValue.split("__ORIGIN__").join(location.origin);
    }
  }
});
async function copyText(text) {
  try {
    await navigator.clipboard.writeText(text);
    return true;
  } catch (e) {
    const ta = document.createElement("textarea");
    ta.value = text;
    document.body.appendChild(ta);
    ta.select();
    let ok = false;
    try { ok = document.execCommand("copy"); } catch (e2) {}
    ta.remove();
    return ok;
  }
}
document.querySelectorAll("button[data-copy-doc]").forEach(btn => {
  btn.addEventListener("click", async ev => {
    ev.preventDefault();
    ev.stopPropagation();
    const src = $(btn.dataset.copyDoc);
    if (!src) return;
    const text = src.value.split("__ORIGIN__").join(location.origin);
    show(await copyText(text)
      ? "Documentación copiada en markdown, con el origen " + location.origin + ". Pégasela a tu LLM."
      : "No se pudo copiar automáticamente; abre la card y copia el texto a mano.", false);
  });
});
</script>
</body></html>`)
	return icons.Inline(b.String())
}

const styleBlock = `<style>
:root{color-scheme:dark}*{box-sizing:border-box}
body{font-family:ui-sans-serif,system-ui,-apple-system,"Segoe UI",Roboto,Inter,Arial,sans-serif;background:#0a0c0a;color:#e8ede4;margin:0}
main{max-width:980px;margin:0 auto;padding:28px 20px 56px}
header.top{display:flex;align-items:center;gap:12px;flex-wrap:wrap}
h1{font-size:24px;margin:0;display:flex;align-items:center;gap:10px;flex:1}
h1 .lucide{width:26px;height:26px;color:#a3e635}
.sub{color:#9aa695;margin:8px 0 18px;font-size:14px;line-height:1.5}
.btn{display:inline-flex;align-items:center;gap:7px;background:#a3e635;color:#141a08;border:0;border-radius:999px;padding:8px 16px;font:inherit;font-size:14px;font-weight:700;cursor:pointer}
.btn .lucide{width:16px;height:16px}
.btn-ghost{display:inline-flex;align-items:center;gap:6px;background:#151a14;color:#e8ede4;border:1px solid #2c3628;border-radius:999px;padding:6px 12px;font:inherit;font-size:13px;font-weight:600;cursor:pointer;flex:none}
.btn-ghost .lucide{width:15px;height:15px}
.card{background:#12160f;border:1px solid #232a20;border-radius:18px;padding:6px 18px;margin:0 0 14px;box-shadow:0 8px 24px rgba(0,0,0,.35)}
.card summary{display:flex;align-items:center;gap:12px;cursor:pointer;padding:12px 0;list-style:none}
.card summary::-webkit-details-marker{display:none}
.card summary span{flex:1;display:flex;flex-direction:column;gap:2px}
.card summary small{color:#9aa695;font-size:13px}
.doc-body{border-top:1px solid #232a20;padding:6px 0 14px;line-height:1.6;font-size:14.5px;overflow-wrap:anywhere}
.doc-body pre{background:#0d100c;border:1px solid #232a20;border-radius:12px;padding:12px;overflow-x:auto}
.doc-body code{font-family:ui-monospace,Consolas,monospace;font-size:13px}
.doc-body a{color:#a3e635}
.out{white-space:pre-wrap;font-size:13px;margin:0 0 14px;color:#bef264}
.out.error{color:#ffb4c0}
</style>`
