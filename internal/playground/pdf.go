package playground

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// PDF text extraction, pure Go, no new dependency: the reasonable
// pure-Go libraries (ledongthuc/pdf and friends) would add a module
// for what is, for chat attachments, a bounded job — pull the text
// out of the content streams and inline it like a text file. This
// parser handles the common shapes:
//
//   - FlateDecode (zlib) and uncompressed content streams
//   - Tj / TJ / ' / " text-showing operators, Td/TD/T* line breaks
//   - literal strings (escapes, octal) in WinAnsi/Latin-1-ish bytes
//   - hex strings, UTF-16BE when a BOM says so
//   - ToUnicode CMaps (beginbfchar / beginbfrange), the mapping
//     Chrome/Word-style producers rely on: glyph codes are decoded
//     through the union of the document's CMaps
//
// Limits, stated plainly: no OCR (a scanned PDF has no text layer
// and gets a clear error), no layout reconstruction (columns come
// out in stream order), encrypted PDFs are refused, and exotic
// encodings (custom Differences without ToUnicode, Type3 glyphs)
// may come out garbled. The original has no PDF attachments at all;
// the extracted text inlines into the user message exactly like an
// attached text file, so the transcript format is untouched.

var errPDFNoText = errors.New("no se encontró texto extraíble (¿es un PDF escaneado, sin capa de texto?)")

// extractPDFAttachment decodes one attachment (base64 or data URI),
// extracts its text and caps it at MaxTextFileBytes like a text
// file, marking the truncation in the text itself.
func extractPDFAttachment(data string) (string, error) {
	encoded := strings.TrimSpace(data)
	if strings.HasPrefix(encoded, "data:") {
		_, rest, ok := strings.Cut(encoded, ";base64,")
		if !ok {
			return "", errors.New("el PDF debe venir en base64")
		}
		encoded = rest
	}
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", errors.New("PDF en base64 inválido")
	}
	if len(raw) > MaxPDFBytes {
		return "", fmt.Errorf("el PDF supera %d MB", MaxPDFBytes>>20)
	}
	text, err := ExtractPDFText(raw)
	if err != nil {
		return "", err
	}
	if len(text) > MaxTextFileBytes {
		cut := MaxTextFileBytes
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut--
		}
		text = text[:cut] + "\n[… texto del PDF truncado a 100 KB …]"
	}
	return text, nil
}

// ExtractPDFText pulls the text layer out of a PDF document.
func ExtractPDFText(raw []byte) (string, error) {
	if !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("%PDF-")) {
		return "", errors.New("no parece un PDF (falta la cabecera %PDF-)")
	}
	if bytes.Contains(raw, []byte("/Encrypt")) {
		return "", errors.New("el PDF está cifrado/protegido con contraseña; no se puede leer")
	}
	streams := pdfStreams(raw)
	cmap := pdfToUnicode(streams)
	var out strings.Builder
	for _, stream := range streams {
		if !bytes.Contains(stream, []byte("BT")) {
			continue // CMap, metadata, image XObject: no text ops
		}
		extractContentStream(stream, cmap, &out)
	}
	text := normalizePDFText(out.String())
	if strings.TrimSpace(text) == "" {
		return "", errPDFNoText
	}
	return text, nil
}

// pdfStreams returns every stream...endstream body, inflated when
// FlateDecode. Object streams (/ObjStm) are inflated too, which is
// where compressed producers hide dictionaries — but page content
// streams stay top-level, so text extraction does not need xref
// parsing at all.
func pdfStreams(raw []byte) [][]byte {
	var streams [][]byte
	rest := raw
	for {
		i := bytes.Index(rest, []byte("stream"))
		if i < 0 {
			break
		}
		rest = rest[i+len("stream"):]
		// The keyword is followed by CRLF or LF (never part of data).
		if bytes.HasPrefix(rest, []byte("\r\n")) {
			rest = rest[2:]
		} else if bytes.HasPrefix(rest, []byte("\n")) || bytes.HasPrefix(rest, []byte("\r")) {
			rest = rest[1:]
		} else {
			continue // "endstream" or a word containing stream
		}
		j := bytes.Index(rest, []byte("endstream"))
		if j < 0 {
			break
		}
		body := bytes.TrimRight(rest[:j], "\r\n")
		rest = rest[j+len("endstream"):]
		if inflated, err := inflate(body); err == nil {
			streams = append(streams, inflated)
		} else {
			streams = append(streams, body)
		}
	}
	return streams
}

func inflate(body []byte) ([]byte, error) {
	r, err := zlib.NewReader(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(io.LimitReader(r, 64<<20))
}

var (
	bfCharRe  = regexp.MustCompile(`<([0-9A-Fa-f]+)>\s*<([0-9A-Fa-f]+)>`)
	bfRangeRe = regexp.MustCompile(`<([0-9A-Fa-f]+)>\s*<([0-9A-Fa-f]+)>\s*(?:<([0-9A-Fa-f]+)>|\[([^\]]*)\])`)
	hexInArr  = regexp.MustCompile(`<([0-9A-Fa-f]+)>`)
)

// pdfToUnicode unions every ToUnicode CMap in the document:
// glyph code (as integer) -> replacement string. Per-font maps can
// in theory collide on the same code; in practice producers reuse
// codes consistently enough that the union reads correctly, and
// tracking font resources through xref tables is the complexity
// this bounded parser deliberately skips.
func pdfToUnicode(streams [][]byte) map[uint32]string {
	cmap := map[uint32]string{}
	for _, stream := range streams {
		if !bytes.Contains(stream, []byte("beginbf")) {
			continue
		}
		text := string(stream)
		for _, section := range []string{"beginbfchar", "beginbfrange"} {
			for {
				i := strings.Index(text, section)
				if i < 0 {
					break
				}
				end := strings.Index(text[i:], "end"+strings.TrimPrefix(section, "begin"))
				if end < 0 {
					break
				}
				body := text[i : i+end]
				text = text[i+end:]
				if section == "beginbfchar" {
					for _, m := range bfCharRe.FindAllStringSubmatch(body, -1) {
						if code, err := strconv.ParseUint(m[1], 16, 32); err == nil {
							cmap[uint32(code)] = decodeUTF16Hex(m[2])
						}
					}
				} else {
					for _, m := range bfRangeRe.FindAllStringSubmatch(body, -1) {
						lo, err1 := strconv.ParseUint(m[1], 16, 32)
						hi, err2 := strconv.ParseUint(m[2], 16, 32)
						if err1 != nil || err2 != nil || hi < lo || hi-lo > 65535 {
							continue
						}
						if m[3] != "" {
							base := []rune(decodeUTF16Hex(m[3]))
							for code := lo; code <= hi; code++ {
								if len(base) > 0 {
									r := make([]rune, len(base))
									copy(r, base)
									r[len(r)-1] += rune(code - lo)
									cmap[uint32(code)] = string(r)
								}
							}
						} else {
							vals := hexInArr.FindAllStringSubmatch(m[4], -1)
							for k, v := range vals {
								if lo+uint64(k) <= hi {
									cmap[uint32(lo+uint64(k))] = decodeUTF16Hex(v[1])
								}
							}
						}
					}
				}
			}
		}
	}
	return cmap
}

func decodeUTF16Hex(h string) string {
	if len(h)%2 == 1 {
		h = "0" + h
	}
	raw, err := hex.DecodeString(h)
	if err != nil {
		return ""
	}
	if len(raw) >= 2 && len(raw)%2 == 0 {
		units := make([]uint16, len(raw)/2)
		for i := range units {
			units[i] = uint16(raw[2*i])<<8 | uint16(raw[2*i+1])
		}
		return string(utf16.Decode(units))
	}
	return string(raw)
}

// winAnsi maps the 0x80-0x9F range where WinAnsiEncoding differs
// from Latin-1 (smart quotes, dashes, euro...). Everything else is
// Latin-1, which covers Spanish text in the common producers.
var winAnsi = map[byte]rune{
	0x80: '€', 0x82: '‚', 0x83: 'ƒ', 0x84: '„', 0x85: '…',
	0x86: '†', 0x87: '‡', 0x88: 'ˆ', 0x89: '‰', 0x8A: 'Š',
	0x8B: '‹', 0x8C: 'Œ', 0x8E: 'Ž', 0x91: '‘', 0x92: '’',
	0x93: '“', 0x94: '”', 0x95: '•', 0x96: '–', 0x97: '—',
	0x98: '˜', 0x99: '™', 0x9A: 'š', 0x9B: '›', 0x9C: 'œ',
	0x9E: 'ž', 0x9F: 'Ÿ',
}

func decodePDFBytes(raw []byte, cmap map[uint32]string) string {
	// UTF-16BE with BOM (some producers write literal strings so).
	if len(raw) >= 2 && raw[0] == 0xFE && raw[1] == 0xFF {
		units := make([]uint16, 0, len(raw)/2)
		for i := 2; i+1 < len(raw); i += 2 {
			units = append(units, uint16(raw[i])<<8|uint16(raw[i+1]))
		}
		return string(utf16.Decode(units))
	}
	// Two-byte glyph codes through ToUnicode: if the bytes parse as
	// codes the CMap knows (and the CMap is non-trivial), prefer it.
	if len(cmap) > 0 && len(raw) >= 2 && len(raw)%2 == 0 {
		hits := 0
		for i := 0; i+1 < len(raw); i += 2 {
			if _, ok := cmap[uint32(raw[i])<<8|uint32(raw[i+1])]; ok {
				hits++
			}
		}
		if hits*2 >= len(raw)/2 { // at least half the codes resolve
			var b strings.Builder
			for i := 0; i+1 < len(raw); i += 2 {
				code := uint32(raw[i])<<8 | uint32(raw[i+1])
				if s, ok := cmap[code]; ok {
					b.WriteString(s)
				} else if raw[i] == 0 && raw[i+1] >= 0x20 {
					b.WriteByte(raw[i+1])
				}
			}
			return b.String()
		}
	}
	// Single-byte codes through ToUnicode (simple fonts with CMap).
	if len(cmap) > 0 {
		hits := 0
		for _, c := range raw {
			if _, ok := cmap[uint32(c)]; ok {
				hits++
			}
		}
		if hits > 0 && hits*2 >= len(raw) {
			var b strings.Builder
			for _, c := range raw {
				if s, ok := cmap[uint32(c)]; ok {
					b.WriteString(s)
				} else {
					b.WriteRune(winAnsiRune(c))
				}
			}
			return b.String()
		}
	}
	var b strings.Builder
	for _, c := range raw {
		b.WriteRune(winAnsiRune(c))
	}
	return b.String()
}

func winAnsiRune(c byte) rune {
	if r, ok := winAnsi[c]; ok {
		return r
	}
	return rune(c)
}

// extractContentStream walks one content stream's tokens and emits
// the shown text: Tj/TJ/'/" show, Td/TD/T*/Tm break lines. TJ
// kerning adjustments below -250 (a wide gap) become a space.
func extractContentStream(stream []byte, cmap map[uint32]string, out *strings.Builder) {
	i := 0
	var lastString []byte
	var lastArray [][]byte
	var lastArrayGaps []float64
	pendingNewline := false
	emit := func(s string) {
		if s == "" {
			return
		}
		if pendingNewline && out.Len() > 0 && !strings.HasSuffix(out.String(), "\n") {
			out.WriteByte('\n')
		}
		pendingNewline = false
		out.WriteString(s)
	}
	for i < len(stream) {
		c := stream[i]
		switch {
		case c == '(':
			str, next := parseLiteralString(stream, i)
			lastString, lastArray = str, nil
			i = next
		case c == '<' && i+1 < len(stream) && stream[i+1] != '<':
			end := bytes.IndexByte(stream[i:], '>')
			if end < 0 {
				return
			}
			hexText := strings.Join(strings.Fields(string(stream[i+1:i+end])), "")
			if len(hexText)%2 == 1 {
				hexText += "0"
			}
			raw, err := hex.DecodeString(hexText)
			if err == nil {
				lastString, lastArray = raw, nil
			}
			i += end + 1
		case c == '[':
			arr, gaps, next := parseTextArray(stream, i)
			lastArray, lastArrayGaps, lastString = arr, gaps, nil
			i = next
		case c == '%':
			for i < len(stream) && stream[i] != '\n' {
				i++
			}
		case isPDFSpace(c):
			i++
		default:
			// A word: operator or operand (number, name, bool).
			j := i
			for j < len(stream) && !isPDFSpace(stream[j]) && !strings.ContainsRune("()<>[]{}/%", rune(stream[j])) {
				j++
			}
			if j == i { // delimiter like /Name or << >>
				j = i + 1
				for j < len(stream) && !isPDFSpace(stream[j]) && !strings.ContainsRune("()<>[]{}%", rune(stream[j])) {
					j++
				}
			}
			word := string(stream[i:j])
			i = j
			switch word {
			case "Tj", "'", "\"":
				if word != "Tj" {
					pendingNewline = true
				}
				if lastString != nil {
					emit(decodePDFBytes(lastString, cmap))
					lastString = nil
				}
			case "TJ":
				var b strings.Builder
				for k, part := range lastArray {
					if k > 0 && k-1 < len(lastArrayGaps) && lastArrayGaps[k-1] < -250 {
						b.WriteByte(' ')
					}
					b.WriteString(decodePDFBytes(part, cmap))
				}
				emit(b.String())
				lastArray = nil
			case "Td", "TD", "T*", "Tm", "ET":
				pendingNewline = true
			}
		}
	}
	out.WriteByte('\n')
}

func isPDFSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == 0 || c == '\f'
}

// parseLiteralString reads a (...) string starting at i, honoring
// nested parens and backslash escapes (including octal and line
// continuation). Returns the raw bytes and the index past ')'.
func parseLiteralString(s []byte, i int) ([]byte, int) {
	var out []byte
	depth := 0
	for i < len(s) {
		c := s[i]
		switch c {
		case '\\':
			i++
			if i >= len(s) {
				return out, i
			}
			e := s[i]
			switch {
			case e == 'n':
				out = append(out, '\n')
			case e == 'r':
				out = append(out, '\r')
			case e == 't':
				out = append(out, '\t')
			case e == 'b':
				out = append(out, '\b')
			case e == 'f':
				out = append(out, '\f')
			case e == '(' || e == ')' || e == '\\':
				out = append(out, e)
			case e == '\r' || e == '\n':
				if e == '\r' && i+1 < len(s) && s[i+1] == '\n' {
					i++
				}
			case e >= '0' && e <= '7':
				val := int(e - '0')
				for k := 0; k < 2 && i+1 < len(s) && s[i+1] >= '0' && s[i+1] <= '7'; k++ {
					i++
					val = val*8 + int(s[i]-'0')
				}
				out = append(out, byte(val))
			default:
				out = append(out, e)
			}
			i++
		case '(':
			depth++
			if depth > 1 {
				out = append(out, c)
			}
			i++
		case ')':
			depth--
			i++
			if depth == 0 {
				return out, i
			}
			out = append(out, c)
		default:
			out = append(out, c)
			i++
		}
	}
	return out, i
}

// parseTextArray reads a TJ [...] array: strings and kerning
// numbers, returning the string parts and the gap before each
// part after the first.
func parseTextArray(s []byte, i int) ([][]byte, []float64, int) {
	var parts [][]byte
	var gaps []float64
	pendingGap := 0.0
	i++ // '['
	for i < len(s) {
		c := s[i]
		switch {
		case c == ']':
			return parts, gaps, i + 1
		case c == '(':
			str, next := parseLiteralString(s, i)
			if len(parts) > 0 {
				gaps = append(gaps, pendingGap)
			}
			pendingGap = 0
			parts = append(parts, str)
			i = next
		case c == '<' && i+1 < len(s) && s[i+1] != '<':
			end := bytes.IndexByte(s[i:], '>')
			if end < 0 {
				return parts, gaps, len(s)
			}
			hexText := strings.Join(strings.Fields(string(s[i+1:i+end])), "")
			if len(hexText)%2 == 1 {
				hexText += "0"
			}
			if raw, err := hex.DecodeString(hexText); err == nil {
				if len(parts) > 0 {
					gaps = append(gaps, pendingGap)
				}
				pendingGap = 0
				parts = append(parts, raw)
			}
			i += end + 1
		case isPDFSpace(c):
			i++
		default:
			j := i
			for j < len(s) && !isPDFSpace(s[j]) && s[j] != ']' && s[j] != '(' && s[j] != '<' {
				j++
			}
			if n, err := strconv.ParseFloat(string(s[i:j]), 64); err == nil {
				pendingGap = n
			}
			i = j
		}
	}
	return parts, gaps, i
}

// normalizePDFText tidies extraction artifacts: CRLF, trailing
// spaces, runs of blank lines, control characters.
func normalizePDFText(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	var lines []string
	blank := 0
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimRight(line, " \t")
		line = strings.Map(func(r rune) rune {
			if r < 0x20 && r != '\t' {
				return -1
			}
			return r
		}, line)
		if strings.TrimSpace(line) == "" {
			blank++
			if blank > 1 {
				continue
			}
			lines = append(lines, "")
			continue
		}
		blank = 0
		lines = append(lines, line)
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}
