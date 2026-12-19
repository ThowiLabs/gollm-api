package icons

import (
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
