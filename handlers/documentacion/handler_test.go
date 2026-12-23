package documentacion

import (
	"strings"
	"testing"
)

func TestDocumentacionCardsYCopiar(t *testing.T) {
	html := page("tok")
	for _, want := range []string{
		"Documentación", "Copiar doc completa", `data-copy-doc="doc-full"`,
		`data-copy-doc="doc-openai"`, `data-copy-doc="doc-busqueda"`,
		`data-copy-doc="doc-config-global"`, "<details", "POST /v1/search",
		"Configuración global", "location.origin", `href="/documentacion"`,
		"lucide-book-open", "lucide-copy",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("documentación missing %q", want)
		}
	}
	if strings.Contains(html, "<i data-lucide=") {
		t.Error("icono sin sustituir en documentación")
	}
	if !strings.Contains(fullMarkdown(), "web_search") {
		t.Error("doc completa sin web_search")
	}
}
