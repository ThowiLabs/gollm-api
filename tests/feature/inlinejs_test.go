package feature_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Ronda B: un SyntaxError en el JS inline del playground (cola
// huérfana del handler de envío de la ronda A) mataba el script
// entero en el navegador —iconos incluidos— sin que ningún test
// lo viera, porque el markup servido "parecía" correcto. Este
// test extrae cada <script> inline de las páginas propias
// (playground, datos, uso, cuenta, login, shell) y le pasa
// node --check, la misma verificación de sintaxis del navegador.
func TestInlineJavaScriptParses(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node no disponible para node --check")
	}
	scriptRe := regexp.MustCompile(`(?s)<script>(.*?)</script>`)
	placeholderRe := regexp.MustCompile(`__CSRF__|\{\{[^}]*\}\}`)
	roots := []string{"../../handlers", "../../internal/shell"}
	checked := 0
	for _, root := range roots {
		err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() || !strings.HasSuffix(path, ".go") ||
				strings.HasSuffix(path, "_test.go") {
				return err
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for i, match := range scriptRe.FindAllSubmatch(raw, -1) {
				js := placeholderRe.ReplaceAll(match[1], []byte("x"))
				if len(strings.TrimSpace(string(js))) == 0 {
					continue
				}
				file := filepath.Join(t.TempDir(), "inline.js")
				if err := os.WriteFile(file, js, 0o644); err != nil {
					return err
				}
				out, err := exec.Command(node, "--check", file).CombinedOutput()
				if err != nil {
					t.Errorf("%s script %d no parsea: %v\n%s", path, i, err, out)
				}
				checked++
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if checked == 0 {
		t.Fatal("ningún script inline encontrado: el test no cubre nada")
	}
	t.Logf("scripts inline verificados con node --check: %d", checked)
}
