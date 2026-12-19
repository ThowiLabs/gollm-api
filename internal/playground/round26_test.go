package playground

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"app/internal/llmapi"
)

func TestRenderMarkdownSanitizesAndFormats(t *testing.T) {
	html := RenderMarkdown("# Título\n\nHola **mundo** y `código`.\n\n" +
		"- uno\n- dos\n\n| A | B |\n|---|---|\n| 1 | 2 |\n\n" +
		"```go\nfmt.Println(\"<hola>\")\n```\n\n" +
		"[ok](https://example.com) [mal](javascript:alert(1))\n\n" +
		"<script>alert(1)</script>\n\n<img src=x onerror=alert(1)>\n")
	for _, want := range []string{
		"<h1>Título</h1>", "<strong>mundo</strong>", "<code>código</code>",
		"<li>uno</li>", "<table>", "<td>1</td>",
		`<code class="language-go">`, "&lt;hola&gt;",
		`href="https://example.com"`, `rel="nofollow noreferrer noopener"`,
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("missing %q in %s", want, html)
		}
	}
	for _, banned := range []string{"<script", "javascript:", "onerror", "<img"} {
		if strings.Contains(html, banned) {
			t.Fatalf("banned %q survived: %s", banned, html)
		}
	}
	// Partial markdown mid-stream renders as its current best form.
	partial := RenderMarkdown("```go\nfmt.Println(1)")
	if !strings.Contains(partial, "<pre>") || !strings.Contains(partial, "fmt.Println(1)") {
		t.Fatalf("partial fence: %s", partial)
	}
}

// makePDF builds a minimal one-page PDF with a FlateDecode content
// stream showing the given content-stream operators.
func makePDF(t *testing.T, content string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zlib.NewWriter(&buf)
	zw.Write([]byte(content))
	zw.Close()
	return []byte(fmt.Sprintf("%%PDF-1.4\n1 0 obj<</Type/Catalog>>endobj\n"+
		"2 0 obj<</Length %d/Filter/FlateDecode>>stream\n%s\nendstream endobj\n%%%%EOF",
		buf.Len(), buf.Bytes()))
}

func TestExtractPDFText(t *testing.T) {
	pdf := makePDF(t, "BT /F1 12 Tf 72 720 Td (Hola PDF) Tj "+
		"0 -14 Td [(Segun) -300 (da) 40 ( l\\355nea)] TJ "+
		"0 -14 Td <486578> Tj ET")
	text, err := ExtractPDFText(pdf)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "Hola PDF") || !strings.Contains(text, "Segun da línea") ||
		!strings.Contains(text, "Hex") {
		t.Fatalf("text %q", text)
	}
	// Scanned: a page with no text operators is a clear error.
	if _, err := ExtractPDFText(makePDF(t, "q 612 0 0 792 0 0 cm /Im1 Do Q")); err == nil ||
		!strings.Contains(err.Error(), "escaneado") {
		t.Fatalf("scanned err %v", err)
	}
	if _, err := ExtractPDFText([]byte("not a pdf")); err == nil {
		t.Fatal("non-pdf accepted")
	}
}

func TestExtractPDFTextToUnicode(t *testing.T) {
	cmap := "/CIDInit /ProcSet findresource begin begincmap\n" +
		"2 beginbfchar\n<0001> <0048>\n<0002> <006F>\nendbfchar\n" +
		"1 beginbfrange\n<0003> <0004> <006C>\nendbfrange\nendcmap"
	var cmapBuf bytes.Buffer
	zw := zlib.NewWriter(&cmapBuf)
	zw.Write([]byte(cmap))
	zw.Close()
	content := makePDF(t, "BT /F1 12 Tf <0001000200030004> Tj ET")
	pdf := append(content, []byte(fmt.Sprintf(
		"\n3 0 obj<</Length %d/Filter/FlateDecode>>stream\n%s\nendstream endobj",
		cmapBuf.Len(), cmapBuf.Bytes()))...)
	text, err := ExtractPDFText(pdf)
	if err != nil || text != "Holm" {
		t.Fatalf("text %q err %v", text, err)
	}
}

func TestSendWithPDFAttachmentInlinesText(t *testing.T) {
	db := testDB(t)
	var bodies []string
	svc := &Service{Q: db, Chat: func(_ context.Context, raw []byte) llmapi.Result {
		bodies = append(bodies, string(raw))
		return streamResult("data: {\"choices\":[{\"delta\":{\"content\":\"leído\"}}]}\n\ndata: [DONE]\n\n")
	}}
	pdf := makePDF(t, "BT (contenido-pdf-456) Tj ET")
	var events []Event
	err := svc.Send(context.Background(), SendRequest{
		Model: "auto", Content: "resume esto",
		PDFs: []PDFFile{{Name: "informe.pdf", Data: base64.StdEncoding.EncodeToString(pdf)}},
	}, func(ev Event) error { events = append(events, ev); return nil })
	if err != nil {
		t.Fatal(err)
	}
	if len(bodies) != 1 || !strings.Contains(bodies[0], "informe.pdf") ||
		!strings.Contains(bodies[0], "contenido-pdf-456") {
		t.Fatalf("upstream body %v", bodies)
	}
	conv, err := svc.Get(context.Background(), events[0].ConversationID)
	if err != nil || !strings.Contains(conv.Messages[0].Content, "contenido-pdf-456") {
		t.Fatalf("transcript %+v err %v", conv, err)
	}
	// A scanned PDF fails clearly before anything is saved.
	err = svc.Send(context.Background(), SendRequest{
		Model: "auto", Content: "y esto",
		PDFs: []PDFFile{{Name: "scan.pdf", Data: base64.StdEncoding.EncodeToString(makePDF(t, "q /Im1 Do Q"))}},
	}, func(Event) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "scan.pdf") || !strings.Contains(err.Error(), "escaneado") {
		t.Fatalf("scanned send err %v", err)
	}
}

func TestRenamePersists(t *testing.T) {
	db := testDB(t)
	svc := &Service{Q: db}
	res, err := db.Exec(`INSERT INTO playground_conversations
		(title, messages_json, created_at_ms, updated_at_ms) VALUES ('viejo', '[]', 1, 1)`)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	if err := svc.Rename(context.Background(), id, "  Nuevo título  "); err != nil {
		t.Fatal(err)
	}
	conv, err := svc.Get(context.Background(), id)
	if err != nil || conv.Title != "Nuevo título" || conv.UpdatedAt <= 1 {
		t.Fatalf("conv %+v err %v", conv, err)
	}
	if err := svc.Rename(context.Background(), id, "   "); err == nil {
		t.Fatal("empty title accepted")
	}
	if err := svc.Rename(context.Background(), 9999, "x"); err != ErrNotFound {
		t.Fatalf("missing rename err %v", err)
	}
}

func TestMetaUnknownFieldsRoundTrip(t *testing.T) {
	db := testDB(t)
	original := `[{"role":"user","content":"busca esto"},` +
		`{"role":"assistant","content":"respuesta","streaming":true,` +
		`"pauseInfo":{"pausedKeyCount":2},` +
		`"meta":{"platform":"groq","model":"m1","latency":120,"fallbackAttempts":2,` +
		`"fusionPanel":[{"platform":"groq","model":"m1","status":"ok","content":"a"}],` +
		`"fusionJudge":{"platform":"google","model":"g1"},"fusionStreaming":true,` +
		`"webSearch":{"engine":"brave","latency":300,"sources":[{"title":"T","url":"https://example.com"}]},` +
		`"futureField":{"x":1}}}]`
	if _, err := db.Exec(`INSERT INTO playground_conversations
		(title, messages_json, created_at_ms, updated_at_ms) VALUES ('t', ?, 1, 1)`, original); err != nil {
		t.Fatal(err)
	}
	svc := &Service{Q: db, Chat: func(_ context.Context, raw []byte) llmapi.Result {
		return streamResult("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
	}}
	// A new turn re-saves the whole transcript: unknown meta must survive.
	err := svc.Send(context.Background(), SendRequest{
		ConversationID: 1, Model: "auto", Content: "sigue",
	}, func(Event) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := db.QueryRow("SELECT messages_json FROM playground_conversations WHERE id = 1").Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var messages []map[string]any
	if err := json.Unmarshal([]byte(raw), &messages); err != nil {
		t.Fatal(err)
	}
	meta, _ := messages[1]["meta"].(map[string]any)
	for _, key := range []string{"fallbackAttempts", "fusionPanel", "fusionJudge", "webSearch", "futureField"} {
		if _, ok := meta[key]; !ok {
			t.Fatalf("meta.%s lost in round-trip: %s", key, raw)
		}
	}
	if meta["platform"] != "groq" || meta["latency"] != float64(120) {
		t.Fatalf("typed meta changed: %v", meta)
	}
	// Ephemeral flags are stripped, like the original.
	for _, banned := range []string{"streaming", "pauseInfo", "fusionStreaming"} {
		if strings.Contains(raw, banned) {
			t.Fatalf("ephemeral %s persisted: %s", banned, raw)
		}
	}
}
