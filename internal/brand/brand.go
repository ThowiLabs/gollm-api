// Package brand is the site's own identity: the owner's
// favicon.svg (four colored arrows around a brain/circuit mark),
// embedded in the binary so the panel, the own pages and the
// browser tab all show the same logo with no CDN or hotlink.
package brand

import _ "embed"

// URL is where routes/web.go serves the identity SVG. Pages link
// it as their favicon and use it as the logo image.
const URL = "/favicon.svg"

// ContentType is the SVG media type served at URL.
const ContentType = "image/svg+xml"

//go:embed favicon.svg
var svg []byte

// SVG returns the embedded identity artwork, byte for byte as
// the owner supplied it.
func SVG() []byte { return svg }
