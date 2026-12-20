package platformicons

import (
	"bytes"
	"encoding/xml"
	"image"
	_ "image/png"
	"io"
	"regexp"
	"strings"
	"testing"
)

func TestEveryMappedIconIsEmbeddedAndAnImage(t *testing.T) {
	if len(files) != 57 { // +numes/naga/xkiro (§48), +commandcode (§57)
		t.Fatalf("mapped platforms = %d, want 57", len(files))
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
			cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
			if err != nil || format != "png" || cfg.Width == 0 || cfg.Height == 0 {
				t.Errorf("%s: PNG does not decode: format=%q cfg=%+v err=%v", platform, format, cfg, err)
			}
			if ct != "image/png" {
				t.Errorf("%s: content type %q, want image/png", platform, ct)
			}
		case strings.HasSuffix(name, ".ico"):
			if len(data) < 4 || data[0] != 0 || data[2] != 1 {
				t.Errorf("%s: not an ICO", platform)
			}
		case strings.HasSuffix(name, ".svg"):
			if !strings.Contains(string(data), "<svg") || strings.Contains(string(data), "<script") {
				t.Errorf("%s: not a clean SVG", platform)
			}
			if ct != "image/svg+xml" {
				t.Errorf("%s: content type %q, want image/svg+xml", platform, ct)
			}
			// A "--" inside an XML comment makes the whole SVG
			// invalid XML and browsers render it as a broken
			// image (the tokenharbor favicon shipped that way:
			// its comment mentioned a CSS variable). Reject it.
			for _, c := range regexp.MustCompile(`(?s)<!--(.*?)-->`).FindAllSubmatch(data, -1) {
				if bytes.Contains(c[1], []byte("--")) {
					t.Errorf("%s: XML comment contains --, browsers reject the SVG", platform)
				}
			}
			dec := xml.NewDecoder(bytes.NewReader(data))
			dec.Strict = true
			for {
				_, err := dec.Token()
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Errorf("%s: SVG is not well-formed XML: %v", platform, err)
					break
				}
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
