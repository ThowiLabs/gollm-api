package icons

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestSVGAndInline(t *testing.T) {
	if svg := SVG("log-in"); !strings.Contains(svg, `class="lucide lucide-log-in"`) ||
		!strings.Contains(svg, "<path") {
		t.Fatalf("svg %q", svg)
	}
	if SVG("no-existe") != "" {
		t.Fatal("unknown icon must render empty")
	}
	page := Inline(`<i data-lucide="check"></i><i data-lucide="key-round" style="color:#a3e635"></i><i data-lucide="no-existe"></i>`)
	if strings.Contains(page, `data-lucide="check"`) ||
		!strings.Contains(page, "lucide-check") ||
		!strings.Contains(page, `style="color:#a3e635"`) ||
		!strings.Contains(page, `data-lucide="no-existe"`) {
		t.Fatalf("inline %q", page)
	}
}

// TestTodosLosIconosUsadosExisten audita el patrón que dejó
// invisibles el favorito de /modelos y subir/bajar de Orden auto y
// Modelos de perfil: un placeholder data-lucide cuyo nombre no está
// en el mapa nunca se sustituye y el botón queda vacío. Todo nombre
// usado en handlers/shell debe resolver a SVG con cuerpo.
func TestTodosLosIconosUsadosExisten(t *testing.T) {
	used := map[string]string{}
	patterns := []*regexp.Regexp{
		regexp.MustCompile(`data-lucide="([a-z0-9-]+)"`),
		regexp.MustCompile(`heading\("([a-z0-9-]+)"`),
	}
	for _, root := range []string{"../../handlers", "../../internal/shell"} {
		err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, re := range patterns {
				for _, m := range re.FindAllStringSubmatch(string(raw), -1) {
					used[m[1]] = path
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(used) == 0 {
		t.Fatal("auditoría sin iconos: rutas mal")
	}
	for name, path := range used {
		svg := SVG(name)
		if svg == "" || (!strings.Contains(svg, "<path") && !strings.Contains(svg, "<polygon") && !strings.Contains(svg, "<rect") && !strings.Contains(svg, "<circle")) {
			t.Errorf("icono %q usado en %s no resuelve a SVG con cuerpo: %q", name, path, svg)
		}
	}
	for _, name := range []string{"star", "arrow-up", "arrow-down"} {
		if SVG(name) == "" {
			t.Errorf("icono %q debe existir", name)
		}
	}
}
