package playground

import (
	"strings"
	"testing"
)

func TestRenderMarkdownRichAndHighlighted(t *testing.T) {
	src := "# Título\n\n" +
		"Texto con **negrita**, *cursiva*, `código inline` y [enlace](https://example.com).\n\n" +
		"- uno\n- dos\n\n1. primero\n2. segundo\n\n" +
		"> una cita\n\n" +
		"| A | B |\n| --- | --- |\n| 1 | 2 |\n\n" +
		"- [x] hecho\n- [ ] pendiente\n\n" +
		"```go\npackage main\n\nfunc main() { println(\"hola\") }\n```\n\n" +
		"```python\ndef f(x):\n    return x + 1\n```\n\n" +
		"```javascript\nconst x = () => 42;\n```\n"
	html := RenderMarkdown(src)
	for _, want := range []string{
		"<h1>", "<strong>negrita</strong>", "<em>cursiva</em>",
		"<code>código inline</code>", `href="https://example.com"`,
		"<ul>", "<ol>", "<blockquote>", "<table>", `type="checkbox"`,
		`data-lang="go"`, `data-lang="python"`, `data-lang="javascript"`,
		`class="chroma"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("missing %q in:\n%s", want, html)
		}
	}
	// Highlighting real: tokens con clases chroma (keyword, string...).
	if !strings.Contains(html, `class="k`) && !strings.Contains(html, `class="kd"`) {
		t.Errorf("no keyword token class in:\n%s", html)
	}
	if strings.Count(html, "<span class=") < 10 {
		t.Errorf("too few highlighted spans:\n%s", html)
	}
}

func TestRenderMarkdownSanitizesAndUnknownLang(t *testing.T) {
	html := RenderMarkdown("<script>alert(1)</script>\n\n[mal](javascript:alert(1))\n\n```inventado\n<b>no html</b>\n```\n")
	for _, bad := range []string{"<script", "javascript:", "<b>no html</b>"} {
		if strings.Contains(html, bad) {
			t.Errorf("unsanitized %q in:\n%s", bad, html)
		}
	}
	if !strings.Contains(html, `data-lang="inventado"`) {
		t.Errorf("unknown lang block not labelled:\n%s", html)
	}
}

// Regresión captura del dueño: cerca con línea en blanco al inicio y
// al final pintaba píldoras fantasma arriba/abajo del bloque. El
// render debe recortarlas: primera línea <script>, última </script>.
func TestRenderMarkdownCodeBlockTrimsBlankEdgeLines(t *testing.T) {
	src := "También:\n\n```html\n\n<script>\nlet variable = \"Hola, mundo\";\n\n// En la consola\nconsole.log(variable);\n</script>\n\n```\n"
	html := RenderMarkdown(src)
	if !strings.Contains(html, `<code><span class="line"><span class="cl"><span class="p">&lt;</span>`) {
		t.Errorf("first line is not <script> in:\n%s", html)
	}
	if got := strings.Count(html, `class="line"`); got != 6 {
		t.Errorf("line spans = %d, want 6 in:\n%s", got, html)
	}
	// Otro lenguaje, mismo recorte.
	html = RenderMarkdown("```go\n\nfmt.Println(1)\n\n```\n")
	if got := strings.Count(html, `class="line"`); got != 1 {
		t.Errorf("go line spans = %d, want 1 in:\n%s", got, html)
	}
}
