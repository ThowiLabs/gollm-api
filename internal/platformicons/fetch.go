// Favicon discovery for custom providers: when the owner adds or
// edits a custom provider (or imports one), GoLLM-API downloads
// the provider's own favicon from its origin and serves it from
// here, like the embedded official favicons, instead of the
// generated initial. The fetch is best-effort: any failure leaves
// the fallback in place and never blocks creating the provider.
//
// The origin comes from user input (the provider base_url), so
// the fetch is SSRF-guarded: http/https only, no credentials in
// the URL, every resolved IP must be public (private, loopback,
// link-local, CGNAT, documentation and other special ranges are
// refused, including on redirects, because the dialer validates
// each connection), no proxy from the environment, bounded
// redirects, time and size, and the payload must really be a
// png/ico/svg/jpeg/webp image (magic bytes and structure, not
// the declared Content-Type). A custom provider on the LAN or
// localhost therefore keeps the generated initial: reaching
// private addresses for a decorative icon is not worth it.
package platformicons

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/html"
)

// MaxIconBytes caps a downloaded favicon. Real favicons are a
// few KB; apple-touch icons reach tens of KB. Anything bigger
// is not a favicon.
const MaxIconBytes = 256 << 10

const (
	maxHTMLBytes = 512 << 10
	maxIconTries = 10
	fetchTimeout = 12 * time.Second
	maxRedirects = 5
	userAgent    = "GoLLM-API favicon fetcher"
	acceptIcon   = "image/png,image/svg+xml,image/x-icon,image/vnd.microsoft.icon,image/jpeg,image/webp,image/*;q=0.8"
	acceptPage   = "text/html,application/xhtml+xml;q=0.9,*/*;q=0.5"
)

// Icon is one downloaded provider favicon, validated.
type Icon struct {
	ContentType string
	Data        []byte
	SourceURL   string
}

// OriginOf returns the normalized origin (scheme://host[:port])
// of a provider base_url, or false when it is not an http/https
// URL with a host. The origin is the identity a downloaded
// favicon is stored under: renaming the provider keeps its
// icon, changing the base_url to another origin fetches a new
// one.
func OriginOf(baseURL string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || u.Host == "" {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", false
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" {
		return "", false
	}
	port := u.Port()
	if port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return "", false
		}
		if (scheme == "http" && n == 80) || (scheme == "https" && n == 443) {
			port = ""
		}
	}
	authority := host
	if strings.Contains(host, ":") { // IPv6 literal
		authority = "[" + host + "]"
	}
	if port != "" {
		authority += ":" + port
	}
	return scheme + "://" + authority, true
}

// HostOf returns the host of a provider base_url, for the
// fallback initial when no display name is known.
func HostOf(baseURL string) string {
	origin, ok := OriginOf(baseURL)
	if !ok {
		return ""
	}
	u, err := url.Parse(origin)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// originsFor lists the origins discovery tries: the provider
// origin first, and for an api.* host also the parent origin
// (api.example.com rarely serves a favicon; example.com does).
// Both go through the same SSRF validation.
func originsFor(baseURL string) []string {
	origin, ok := OriginOf(baseURL)
	if !ok {
		return nil
	}
	out := []string{origin}
	u, _ := url.Parse(origin)
	host := u.Hostname()
	if strings.HasPrefix(host, "api.") && u.Port() == "" {
		parent := strings.TrimPrefix(host, "api.")
		if strings.Contains(parent, ".") {
			out = append(out, u.Scheme+"://"+parent)
		}
	}
	return out
}

// blockedIP reports whether ip is not a public unicast address
// the fetcher may connect to.
func blockedIP(ip net.IP) bool {
	if ip == nil || ip.IsUnspecified() || ip.IsLoopback() ||
		ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsMulticast() ||
		ip.IsInterfaceLocalMulticast() {
		return true
	}
	// Special ranges net.IP does not classify: this-host
	// 0.0.0.0/8, CGNAT 100.64.0.0/10, IETF protocol assignments
	// 192.0.0.0/24, documentation TEST-NETs, benchmarking
	// 198.18.0.0/15, reserved 240.0.0.0/4, broadcast, and the
	// IPv6 discard/documentation/NAT64/6to4/Teredo ranges
	// (NAT64 and 6to4 can embed a private IPv4).
	for _, cidr := range []string{
		"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24",
		"192.0.2.0/24", "198.51.100.0/24", "203.0.113.0/24",
		"198.18.0.0/15", "240.0.0.0/4", "255.255.255.255/32",
		"64:ff9b::/96", "64:ff9b:1::/48", "100::/64",
		"2001:db8::/32", "2001::/32", "2002::/16",
	} {
		_, network, err := net.ParseCIDR(cidr)
		if err == nil && network.Contains(ip) {
			return true
		}
	}
	return false
}

// fetcher is the SSRF-guarded HTTP client. allowIP and lookup
// exist for tests against a local mock server; the production
// fetcher (allowIP nil) only connects to public addresses.
type fetcher struct {
	allowIP func(net.IP) bool
	lookup  func(ctx context.Context, host string) ([]net.IP, error)
}

var defaultFetcher = &fetcher{}

func (f *fetcher) resolve(ctx context.Context, host string) ([]net.IP, error) {
	if ip := net.ParseIP(host); ip != nil {
		return []net.IP{ip}, nil
	}
	if f.lookup != nil {
		return f.lookup(ctx, host)
	}
	return net.DefaultResolver.LookupIP(ctx, "ip", host)
}

// dialContext resolves the host, refuses the connection when
// any answer is not public (a mixed answer is a rebinding
// attempt), and dials a validated IP directly, so DNS cannot
// change between check and connect. The transport still uses
// the original hostname for TLS SNI and certificate checks.
func (f *fetcher) dialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ips, err := f.resolve(ctx, host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("favicon: %s no resuelve", host)
	}
	for _, ip := range ips {
		allowed := !blockedIP(ip)
		if f.allowIP != nil {
			allowed = f.allowIP(ip)
		}
		if !allowed {
			return nil, fmt.Errorf("favicon: %s resuelve a una dirección no pública (%s)", host, ip)
		}
	}
	dialer := &net.Dialer{Timeout: 3 * time.Second}
	var lastErr error
	for _, ip := range ips {
		conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

func (f *fetcher) client() *http.Client {
	transport := &http.Transport{
		Proxy:                 nil, // a proxy would bypass IP validation
		DialContext:           f.dialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          4,
		IdleConnTimeout:       5 * time.Second,
		TLSHandshakeTimeout:   3 * time.Second,
		ResponseHeaderTimeout: 5 * time.Second,
		ExpectContinueTimeout: time.Second,
	}
	return &http.Client{
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return errors.New("favicon: demasiadas redirecciones")
			}
			if err := validateFetchURL(req.URL); err != nil {
				return err
			}
			// No downgrade: an https origin redirecting the
			// icon to plain http is not followed.
			if via[0].URL.Scheme == "https" && req.URL.Scheme == "http" {
				return errors.New("favicon: redirección https a http rechazada")
			}
			return nil
		},
	}
}

func validateFetchURL(u *url.URL) error {
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("favicon: esquema no permitido %q", u.Scheme)
	}
	if u.Host == "" || u.Hostname() == "" {
		return errors.New("favicon: URL sin host")
	}
	if u.User != nil {
		return errors.New("favicon: URL con credenciales rechazada")
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return errors.New("favicon: puerto no válido")
		}
	}
	return nil
}

// get downloads rawURL bounded to maxBytes. It returns the body,
// the final URL after redirects and the declared content type.
func (f *fetcher) get(ctx context.Context, client *http.Client, rawURL, accept string, maxBytes int64) ([]byte, string, string, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, "", "", err
	}
	if err := validateFetchURL(u); err != nil {
		return nil, "", "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, "", "", err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", accept)
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", "", fmt.Errorf("favicon: %s respondió %d", rawURL, resp.StatusCode)
	}
	if resp.ContentLength > maxBytes {
		return nil, "", "", fmt.Errorf("favicon: %s supera %d bytes", rawURL, maxBytes)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, "", "", err
	}
	if int64(len(body)) > maxBytes {
		return nil, "", "", fmt.Errorf("favicon: %s supera %d bytes", rawURL, maxBytes)
	}
	final := rawURL
	if resp.Request != nil && resp.Request.URL != nil {
		final = resp.Request.URL.String()
	}
	return body, final, resp.Header.Get("Content-Type"), nil
}

type iconCandidate struct {
	url   string
	score int
}

// parseIconLinks extracts <link rel="icon"> family candidates
// from an HTML page, resolved against the page URL (and a
// <base href> when present), best first: apple-touch-icon and
// larger declared sizes win, SVG gets a small bonus.
func parseIconLinks(page []byte, pageURL string) []iconCandidate {
	base, err := url.Parse(pageURL)
	if err != nil {
		return nil
	}
	doc, err := html.Parse(bytes.NewReader(page))
	if err != nil {
		return nil
	}
	var candidates []iconCandidate
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			switch n.Data {
			case "base":
				if href := attr(n, "href"); href != "" {
					if resolved, err := base.Parse(href); err == nil {
						base = resolved
					}
				}
			case "link":
				if candidate, ok := linkCandidate(n, base); ok {
					candidates = append(candidates, candidate)
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	sort.SliceStable(candidates, func(i, j int) bool {
		return candidates[i].score > candidates[j].score
	})
	return candidates
}

func attr(n *html.Node, name string) string {
	for _, a := range n.Attr {
		if a.Key == name {
			return a.Val
		}
	}
	return ""
}

func linkCandidate(n *html.Node, base *url.URL) (iconCandidate, bool) {
	rel := strings.Fields(strings.ToLower(attr(n, "rel")))
	href := strings.TrimSpace(attr(n, "href"))
	if href == "" || strings.HasPrefix(href, "#") {
		return iconCandidate{}, false
	}
	lower := strings.ToLower(href)
	for _, prefix := range []string{"data:", "javascript:", "blob:", "about:"} {
		if strings.HasPrefix(lower, prefix) {
			return iconCandidate{}, false
		}
	}
	if typ := strings.ToLower(strings.TrimSpace(attr(n, "type"))); typ != "" &&
		!strings.HasPrefix(typ, "image/") {
		return iconCandidate{}, false
	}
	score := 0
	joined := strings.Join(rel, " ")
	switch {
	case strings.Contains(joined, "apple-touch-icon"):
		score = 50
	case joined == "icon" || joined == "shortcut icon" || strings.Contains(joined, "fluid-icon"):
		score = 40
	case strings.Contains(joined, "mask-icon"):
		score = 20
	default:
		return iconCandidate{}, false
	}
	if size := declaredSize(attr(n, "sizes")); size > 0 {
		if size > 192 {
			size = 192
		}
		score += size / 10
	}
	resolved, err := base.Parse(href)
	if err != nil || validateFetchURL(resolved) != nil {
		return iconCandidate{}, false
	}
	if strings.HasSuffix(strings.ToLower(resolved.Path), ".svg") {
		score += 5
	}
	resolved.Fragment = ""
	return iconCandidate{url: resolved.String(), score: score}, true
}

// declaredSize parses a sizes attribute ("32x32", "16x16 32x32",
// "any") to its largest dimension.
func declaredSize(sizes string) int {
	best := 0
	for _, part := range strings.Fields(strings.ToLower(sizes)) {
		if part == "any" {
			return 192
		}
		if w, _, ok := strings.Cut(part, "x"); ok {
			if n, err := strconv.Atoi(w); err == nil && n > best {
				best = n
			}
		}
	}
	return best
}

var wellKnownIcons = []string{
	"/favicon.ico",
	"/apple-touch-icon.png",
	"/apple-touch-icon-precomposed.png",
	"/favicon.svg",
	"/favicon.png",
}

// Fetch discovers and downloads the favicon for a provider
// base_url: <link rel="icon"> family on the origin home page
// first, then the well-known paths. The first payload that
// validates as an image wins.
func Fetch(ctx context.Context, baseURL string) (Icon, error) {
	return defaultFetcher.fetch(ctx, baseURL)
}

func (f *fetcher) fetch(ctx context.Context, baseURL string) (Icon, error) {
	origins := originsFor(baseURL)
	if len(origins) == 0 {
		return Icon{}, fmt.Errorf("favicon: base_url no válida %q", baseURL)
	}
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	client := f.client()
	defer client.CloseIdleConnections()

	seen := map[string]bool{}
	var queue []string
	enqueue := func(rawURL string) {
		if rawURL != "" && !seen[rawURL] {
			seen[rawURL] = true
			queue = append(queue, rawURL)
		}
	}
	// Declared icons from every origin first, well-known paths
	// after: an api.* origin's generic /favicon.ico must not
	// shadow the parent domain's declared logo.
	for _, origin := range origins {
		page, finalURL, contentType, err := f.get(ctx, client, origin+"/", acceptPage, maxHTMLBytes)
		if err != nil {
			continue
		}
		if contentType != "" && !strings.Contains(strings.ToLower(contentType), "html") &&
			!bytes.HasPrefix(bytes.TrimSpace(page), []byte("<")) {
			continue
		}
		for _, candidate := range parseIconLinks(page, finalURL) {
			enqueue(candidate.url)
		}
	}
	for _, origin := range origins {
		for _, path := range wellKnownIcons {
			enqueue(origin + path)
		}
	}

	var lastErr error
	tries := 0
	for _, candidate := range queue {
		if tries >= maxIconTries {
			break
		}
		tries++
		body, finalURL, _, err := f.get(ctx, client, candidate, acceptIcon, MaxIconBytes)
		if err != nil {
			lastErr = err
			continue
		}
		contentType, err := ValidateIcon(body)
		if err != nil {
			lastErr = err
			continue
		}
		return Icon{ContentType: contentType, Data: body, SourceURL: finalURL}, nil
	}
	if lastErr == nil {
		lastErr = errors.New("favicon: sin candidatos")
	}
	return Icon{}, lastErr
}

// ValidateIcon checks the payload really is a png, ico, svg,
// jpeg or webp image within sane favicon dimensions and
// returns its content type. The declared Content-Type of the
// response is never trusted.
func ValidateIcon(data []byte) (string, error) {
	if len(data) == 0 {
		return "", errors.New("favicon: respuesta vacía")
	}
	if len(data) > MaxIconBytes {
		return "", fmt.Errorf("favicon: supera %d bytes", MaxIconBytes)
	}
	switch {
	case bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")):
		return rasterType(data, "png", "image/png")
	case len(data) >= 3 && data[0] == 0xff && data[1] == 0xd8 && data[2] == 0xff:
		return rasterType(data, "jpeg", "image/jpeg")
	case len(data) >= 16 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		chunk := string(data[12:16])
		if chunk != "VP8 " && chunk != "VP8L" && chunk != "VP8X" {
			return "", errors.New("favicon: webp sin chunk de imagen")
		}
		riffSize := int64(uint32(data[4]) | uint32(data[5])<<8 | uint32(data[6])<<16 | uint32(data[7])<<24)
		if riffSize+8 > int64(len(data))+1 {
			return "", errors.New("favicon: webp truncado")
		}
		return "image/webp", nil
	case len(data) >= 6 && data[0] == 0 && data[1] == 0 && data[2] == 1 && data[3] == 0:
		return icoType(data)
	default:
		if err := validateSVG(data); err == nil {
			return "image/svg+xml", nil
		} else {
			return "", err
		}
	}
}

func rasterType(data []byte, format, contentType string) (string, error) {
	cfg, got, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || got != format {
		return "", fmt.Errorf("favicon: %s no decodifica", format)
	}
	if cfg.Width < 1 || cfg.Height < 1 || cfg.Width > 1024 || cfg.Height > 1024 {
		return "", fmt.Errorf("favicon: dimensiones %dx%d fuera de rango", cfg.Width, cfg.Height)
	}
	return contentType, nil
}

func icoType(data []byte) (string, error) {
	count := int(data[4]) | int(data[5])<<8
	if count < 1 || count > 64 || len(data) < 6+16*count {
		return "", errors.New("favicon: ico con directorio no válido")
	}
	for i := 0; i < count; i++ {
		entry := data[6+16*i : 6+16*(i+1)]
		size := int64(uint32(entry[8]) | uint32(entry[9])<<8 | uint32(entry[10])<<16 | uint32(entry[11])<<24)
		offset := int64(uint32(entry[12]) | uint32(entry[13])<<8 | uint32(entry[14])<<16 | uint32(entry[15])<<24)
		if size <= 0 || offset < 0 || offset+size > int64(len(data)) {
			return "", errors.New("favicon: ico con imagen fuera del archivo")
		}
		embedded := data[offset : offset+size]
		isPNG := bytes.HasPrefix(embedded, []byte("\x89PNG\r\n\x1a\n"))
		isDIB := len(embedded) >= 4 && embedded[0] == 40 && embedded[1] == 0 && embedded[2] == 0 && embedded[3] == 0
		if !isPNG && !isDIB {
			return "", errors.New("favicon: ico con imagen no reconocida")
		}
	}
	return "image/x-icon", nil
}

// validateSVG accepts only a plain SVG document: root <svg>,
// no script, foreignObject, links, event handlers, external
// references or entity declarations. The icon is later served
// from this origin, so a hostile SVG must not carry active
// content even if someone opens it directly.
func validateSVG(data []byte) error {
	text := strings.TrimSpace(strings.TrimPrefix(string(data), "\ufeff"))
	if !strings.HasPrefix(text, "<") || !strings.Contains(text, "<svg") {
		return errors.New("favicon: no es una imagen reconocida")
	}
	decoder := xml.NewDecoder(strings.NewReader(text))
	decoder.Strict = true
	rootSeen := false
	nodes := 0
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("favicon: svg no válido: %w", err)
		}
		nodes++
		if nodes > 5000 {
			return errors.New("favicon: svg demasiado complejo")
		}
		switch tok := token.(type) {
		case xml.StartElement:
			name := strings.ToLower(tok.Name.Local)
			if !rootSeen {
				if name != "svg" {
					return errors.New("favicon: el documento no es svg")
				}
				rootSeen = true
			}
			switch name {
			case "script", "foreignobject", "iframe", "object", "embed", "form", "a", "animate", "set":
				return fmt.Errorf("favicon: svg con elemento %s rechazado", name)
			}
			for _, a := range tok.Attr {
				attrName := strings.ToLower(a.Name.Local)
				value := strings.TrimSpace(a.Value)
				lower := strings.ToLower(value)
				if strings.HasPrefix(attrName, "on") {
					return errors.New("favicon: svg con manejador de eventos rechazado")
				}
				if attrName == "href" && !strings.HasPrefix(value, "#") {
					return errors.New("favicon: svg con referencia externa rechazado")
				}
				if strings.Contains(lower, "javascript:") || strings.Contains(lower, "data:text/html") {
					return errors.New("favicon: svg con URL activa rechazado")
				}
				if attrName == "style" && (strings.Contains(lower, "url(") || strings.Contains(lower, "expression(")) {
					return errors.New("favicon: svg con estilo externo rechazado")
				}
			}
		case xml.Directive:
			if strings.Contains(strings.ToUpper(string(tok)), "ENTITY") {
				return errors.New("favicon: svg con entidades rechazado")
			}
		case xml.ProcInst:
			if strings.Contains(strings.ToLower(tok.Target), "stylesheet") {
				return errors.New("favicon: svg con stylesheet externo rechazado")
			}
		}
	}
	if !rootSeen {
		return errors.New("favicon: svg sin raíz")
	}
	return nil
}
