package playground

import (
	"bytes"
	"strings"

	"github.com/microcosm-cc/bluemonday"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/renderer/html"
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
// lost, deliberately). Code blocks keep their language class; the
// page adds the copy button around each <pre>.
//
// The page re-renders the accumulated text through this (throttled)
// while streaming and once at done, so a half-written fence or
// table simply renders as its current best form and settles when
// complete — formatting never breaks mid-stream.

var markdownEngine = goldmark.New(
	goldmark.WithExtensions(extension.GFM),
	// html.WithUnsafe is deliberately absent: raw HTML in the
	// source is omitted, not passed through.
	goldmark.WithRendererOptions(html.WithHardWraps()),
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
	)
	p.AllowAttrs("class").OnElements("code", "pre")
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
		return "<p>" + strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(text) + "</p>"
	}
	return markdownPolicy.Sanitize(buf.String())
}
