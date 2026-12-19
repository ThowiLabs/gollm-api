package playground

import (
	"bytes"
	"html"
	"strings"

	"github.com/alecthomas/chroma/v2"
	chromahtml "github.com/alecthomas/chroma/v2/formatters/html"
	"github.com/alecthomas/chroma/v2/lexers"
	"github.com/alecthomas/chroma/v2/styles"
	"github.com/microcosm-cc/bluemonday"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/renderer"
	gmhtml "github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/util"
)

// RenderMarkdown renders an assistant bubble's markdown to safe
// HTML, server-side: goldmark (GFM: tables, strikethrough, task
// lists, linkify) with raw HTML disabled, then bluemonday as a
// second, independent sanitizer. Model output is untrusted — a
// prompt-injected answer must not become script in the owner's
// browser — so the policy is an allowlist: no script/style/iframe,
// no event handlers, links only http/https/mailto with
// rel="noopener noreferrer" target="_blank", and no <img> at all
// (a model-chosen image URL is a tracking pixel; the alt text is
// lost, deliberately).
//
// Fenced code blocks are syntax-highlighted with chroma (pure Go,
// no CDN) in the github-dark style, emitted as CSS classes; the
// matching stylesheet lives in handlers/playground/page.go. The
// block carries data-lang so the page can label it and add the
// copy button. Unknown languages fall back to plain escaped code;
// a fence without language is guessed from its content.
//
// The page re-renders the accumulated text through this (throttled)
// while streaming and once at done, so a half-written fence or
// table simply renders as its current best form and settles when
// complete — formatting never breaks mid-stream.

var markdownEngine = goldmark.New(
	goldmark.WithExtensions(extension.GFM, codeHighlight{}),
	// gmhtml.WithUnsafe is deliberately absent: raw HTML in the
	// source is omitted, not passed through.
	goldmark.WithRendererOptions(gmhtml.WithHardWraps()),
)

var markdownPolicy = func() *bluemonday.Policy {
	p := bluemonday.NewPolicy()
	p.AllowElements(
		"p", "br", "hr",
		"h1", "h2", "h3", "h4", "h5", "h6",
		"ul", "ol", "li", "blockquote",
		"pre", "code", "em", "strong", "del", "s",
		"table", "thead", "tbody", "tr", "th", "td",
		"a", "input",
		// chroma highlighting: wrapper div + token spans, classes only.
		"div", "span",
	)
	p.AllowAttrs("class").OnElements("code", "pre", "div", "span")
	p.AllowAttrs("data-lang").OnElements("div")
	p.AllowAttrs("align").OnElements("th", "td")
	// GFM task lists: a disabled checkbox, nothing else.
	p.AllowAttrs("type", "checked", "disabled").OnElements("input")
	p.AllowAttrs("href").OnElements("a")
	p.AllowURLSchemes("http", "https", "mailto")
	p.RequireNoFollowOnLinks(true)
	p.RequireNoReferrerOnLinks(true)
	p.AddTargetBlankToFullyQualifiedLinks(true)
	return p
}()

// RenderMarkdown is safe on any input, including partial markdown
// mid-stream and hostile HTML.
func RenderMarkdown(text string) string {
	var buf bytes.Buffer
	if err := markdownEngine.Convert([]byte(text), &buf); err != nil {
		// goldmark only errors on writer failure; fall back to the
		// escaped text rather than an empty bubble.
		return "<p>" + html.EscapeString(text) + "</p>"
	}
	return markdownPolicy.Sanitize(buf.String())
}

// codeHighlight replaces goldmark's fenced/indented code rendering
// with chroma-highlighted HTML.
type codeHighlight struct{}

func (codeHighlight) Extend(m goldmark.Markdown) {
	m.Renderer().AddOptions(renderer.WithNodeRenderers(
		util.Prioritized(codeRenderer{}, 100),
	))
}

type codeRenderer struct{}

func (codeRenderer) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(ast.KindFencedCodeBlock, renderCodeBlock)
	reg.Register(ast.KindCodeBlock, renderCodeBlock)
}

var (
	chromaStyle     = styles.Get("github-dark")
	chromaFormatter = chromahtml.New(chromahtml.WithClasses(true))
)

// trimBlankLines drops leading/trailing blank lines of a code
// block: models often fence with an empty first/last line, which
// rendered as ghost empty lines (visible pill fragments from the
// inline-code border) at the top and bottom of the block.
func trimBlankLines(code string) string {
	lines := strings.Split(code, "\n")
	for len(lines) > 0 && strings.TrimSpace(lines[0]) == "" {
		lines = lines[1:]
	}
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) == 0 {
		return ""
	}
	return strings.Join(lines, "\n") + "\n"
}

func renderCodeBlock(w util.BufWriter, source []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkContinue, nil
	}
	var lang string
	if fenced, ok := node.(*ast.FencedCodeBlock); ok && fenced.Info != nil {
		lang = string(fenced.Info.Segment.Value(source))
		if i := strings.IndexAny(lang, " \t"); i >= 0 {
			lang = lang[:i]
		}
	}
	var code strings.Builder
	lines := node.Lines()
	for i := 0; i < lines.Len(); i++ {
		seg := lines.At(i)
		code.Write(seg.Value(source))
	}
	text := trimBlankLines(code.String())

	lexer := lexers.Get(lang)
	if lexer == nil && lang == "" {
		lexer = lexers.Analyse(text)
	}
	if lexer != nil {
		lexer = chroma.Coalesce(lexer)
		if lang == "" {
			lang = strings.ToLower(lexer.Config().Name)
		}
		iterator, err := lexer.Tokenise(nil, text)
		if err == nil {
			var buf bytes.Buffer
			if err := chromaFormatter.Format(&buf, chromaStyle, iterator); err == nil {
				_, _ = w.WriteString(`<div class="codeblock" data-lang="`)
				_, _ = w.WriteString(html.EscapeString(lang))
				_, _ = w.WriteString(`">`)
				_, _ = w.Write(buf.Bytes())
				_, _ = w.WriteString("</div>\n")
				return ast.WalkSkipChildren, nil
			}
		}
	}
	// Unknown language or tokenise failure: plain escaped block,
	// still labelled so the page shows the language and copy button.
	_, _ = w.WriteString(`<div class="codeblock" data-lang="`)
	_, _ = w.WriteString(html.EscapeString(lang))
	_, _ = w.WriteString(`"><pre class="chroma"><code>`)
	_, _ = w.WriteString(html.EscapeString(text))
	_, _ = w.WriteString("</code></pre></div>\n")
	return ast.WalkSkipChildren, nil
}
