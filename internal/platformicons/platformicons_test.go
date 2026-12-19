package platformicons

import (
	"strings"
	"testing"
)

func TestEveryMappedIconIsEmbeddedAndAnImage(t *testing.T) {
	if len(files) != 27 {
		t.Fatalf("mapped platforms = %d, want 27", len(files))
	}
	for platform, name := range files {
		data, ct := Serve(platform)
		if len(data) < 80 {
			t.Errorf("%s (%s): %d bytes, too small to be a real favicon", platform, name, len(data))
		}
		if !strings.HasPrefix(ct, "image/") {
			t.Errorf("%s: content type %q", platform, ct)
		}
		switch {
		case strings.HasSuffix(name, ".png"):
			if len(data) < 8 || data[0] != 0x89 || data[1] != 'P' {
				t.Errorf("%s: not a PNG", platform)
			}
		case strings.HasSuffix(name, ".ico"):
			if len(data) < 4 || data[0] != 0 || data[2] != 1 {
				t.Errorf("%s: not an ICO", platform)
			}
		case strings.HasSuffix(name, ".svg"):
			if !strings.Contains(string(data), "<svg") || strings.Contains(string(data), "<script") {
				t.Errorf("%s: not a clean SVG", platform)
			}
		}
		if !Has(platform) {
			t.Errorf("%s: Has() = false", platform)
		}
	}
}

func TestFallbackForCustomAndUnknown(t *testing.T) {
	for platform, initial := range map[string]string{
		"custom": "C", "desconocida": "D", "": "?", "<script>": "S",
	} {
		data, ct := Serve(platform)
		if ct != "image/svg+xml" || !strings.Contains(string(data), ">"+initial+"<") {
			t.Errorf("Serve(%q) = %q %s", platform, ct, data)
		}
		if strings.Contains(string(data), "<script") {
			t.Errorf("Serve(%q) leaks markup: %s", platform, data)
		}
	}
	if Has("custom") {
		t.Error("custom must use the fallback, not a downloaded icon")
	}
}

func TestCellHTMLEscapesText(t *testing.T) {
	got := CellHTML("groq", "<b>x</b>")
	if !strings.Contains(got, `<img src="/assets/platforms/groq"`) || strings.Contains(got, "<b>") {
		t.Errorf("CellHTML = %s", got)
	}
}
