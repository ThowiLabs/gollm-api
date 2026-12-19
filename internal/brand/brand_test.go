package brand

import (
	"bytes"
	"encoding/xml"
	"io"
	"strings"
	"testing"
)

// The identity must stay a strict-XML SVG: a "--" inside a
// comment invalidates the whole document and browsers paint it
// as a broken image (the TokenHarbor lesson, PROYECTO.md §30).
func TestFaviconIsValidSVG(t *testing.T) {
	data := SVG()
	if len(data) == 0 {
		t.Fatal("favicon.svg embebido vacío")
	}
	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.Strict = true
	root := ""
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("favicon.svg no es XML válido: %v", err)
		}
		switch v := tok.(type) {
		case xml.StartElement:
			if root == "" {
				root = v.Name.Local
			}
		case xml.Comment:
			if strings.Contains(string(v), "--") {
				t.Fatalf("comentario XML con -- invalida el SVG: %q", string(v))
			}
		}
	}
	if root != "svg" {
		t.Fatalf("raíz = %q, quiero svg", root)
	}
	if URL != "/favicon.svg" || ContentType != "image/svg+xml" {
		t.Fatalf("URL/ContentType inesperados: %s %s", URL, ContentType)
	}
}
