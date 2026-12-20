package platformicons

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	_ "modernc.org/sqlite"
)

func pngBytes(t *testing.T, size int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, size, size))
	img.Set(0, 0, color.RGBA{R: 0xa3, G: 0xe6, B: 0x35, A: 0xff})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func icoBytes(t *testing.T) []byte {
	t.Helper()
	pngData := pngBytes(t, 32)
	out := make([]byte, 6+16+len(pngData))
	binary.LittleEndian.PutUint16(out[2:], 1) // type icon
	binary.LittleEndian.PutUint16(out[4:], 1) // count
	out[6], out[7] = 32, 32
	binary.LittleEndian.PutUint32(out[14:], uint32(len(pngData)))
	binary.LittleEndian.PutUint32(out[18:], 22)
	copy(out[22:], pngData)
	return out
}

const validSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64"><circle cx="32" cy="32" r="30" fill="#a3e635"/></svg>`

// testFetcher reaches the local mock server only: loopback is
// allowed, everything else (redirects to private addresses
// included) is still refused.
func testFetcher() *fetcher {
	return &fetcher{allowIP: func(ip net.IP) bool { return ip.IsLoopback() }}
}

func TestFetchDiscoversDeclaredIcon(t *testing.T) {
	apple := pngBytes(t, 180)
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><html><head>
			<link rel="icon" type="image/svg+xml" href="/logo.svg">
			<link rel="apple-touch-icon" sizes="180x180" href="/apple.png">
			<link rel="stylesheet" href="/style.css">
			</head><body>hola</body></html>`))
	})
	mux.HandleFunc("/logo.svg", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/svg+xml")
		_, _ = w.Write([]byte(validSVG))
	})
	mux.HandleFunc("/apple.png", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(apple)
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	icon, err := testFetcher().fetch(context.Background(), server.URL+"/v1")
	if err != nil {
		t.Fatal(err)
	}
	if icon.ContentType != "image/png" || !bytes.Equal(icon.Data, apple) {
		t.Fatalf("icon = %s %d bytes, quiero el apple-touch-icon png", icon.ContentType, len(icon.Data))
	}
	if !strings.HasSuffix(icon.SourceURL, "/apple.png") {
		t.Fatalf("source = %s", icon.SourceURL)
	}
}

func TestFetchWellKnownFallback(t *testing.T) {
	ico := icoBytes(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/favicon.ico" {
			w.Header().Set("Content-Type", "image/x-icon")
			_, _ = w.Write(ico)
			return
		}
		http.NotFound(w, r)
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	icon, err := testFetcher().fetch(context.Background(), server.URL+"/api/v1")
	if err != nil {
		t.Fatal(err)
	}
	if icon.ContentType != "image/x-icon" || !bytes.Equal(icon.Data, ico) {
		t.Fatalf("icon = %s, quiero el /favicon.ico", icon.ContentType)
	}
}

func TestFetchSkipsInvalidCandidates(t *testing.T) {
	good := pngBytes(t, 64)
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><head><link rel="icon" href="/fake.png"></head></html>`))
		case "/fake.png": // soft 404: HTML with image content type
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte(`<html><body>no encontrado</body></html>`))
		case "/favicon.ico":
			_, _ = w.Write([]byte("esto no es un ico"))
		case "/apple-touch-icon.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(good)
		default:
			http.NotFound(w, r)
		}
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	icon, err := testFetcher().fetch(context.Background(), server.URL+"/v1")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(icon.Data, good) {
		t.Fatal("debió saltar los candidatos inválidos y quedarse con el png válido")
	}
}

func TestFetchRejectsOversizeAndHostileSVG(t *testing.T) {
	big := append(pngBytes(t, 32), bytes.Repeat([]byte{0}, MaxIconBytes)...)
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><head>
				<link rel="apple-touch-icon" href="/big.png">
				<link rel="icon" type="image/svg+xml" href="/evil.svg">
				</head></html>`))
		case "/big.png":
			_, _ = w.Write(big)
		case "/evil.svg":
			_, _ = w.Write([]byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`))
		default:
			http.NotFound(w, r)
		}
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	if _, err := testFetcher().fetch(context.Background(), server.URL+"/v1"); err == nil {
		t.Fatal("un icono gigante y un svg con script debieron rechazarse")
	}
}

func TestFetchRefusesPrivateOriginAndRedirect(t *testing.T) {
	// Production fetcher against a loopback provider: refused
	// before connecting, fallback stays.
	if _, err := Fetch(context.Background(), "http://127.0.0.1:9/v1"); err == nil ||
		!strings.Contains(err.Error(), "no pública") {
		t.Fatalf("loopback debió rechazarse por SSRF, err = %v", err)
	}
	if _, err := Fetch(context.Background(), "http://192.168.1.10:8080/v1"); err == nil {
		t.Fatal("una IP de LAN debió rechazarse por SSRF")
	}

	// Redirect from the (mock) public origin to a private
	// address: the dialer refuses the second connection.
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><head><link rel="icon" href="/icon.png"></head></html>`))
		case "/icon.png":
			http.Redirect(w, r, "http://10.0.0.1/icon.png", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	if _, err := testFetcher().fetch(context.Background(), server.URL+"/v1"); err == nil {
		t.Fatal("la redirección a una IP privada debió rechazarse")
	}
}

func TestDialRefusesMixedDNSAnswers(t *testing.T) {
	f := &fetcher{lookup: func(ctx context.Context, host string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("8.8.8.8"), net.ParseIP("10.0.0.1")}, nil
	}}
	_, err := f.dialContext(context.Background(), "tcp", "rebind.example:443")
	if err == nil || !strings.Contains(err.Error(), "no pública") {
		t.Fatalf("DNS mixto público/privado debió rechazarse, err = %v", err)
	}
}

func TestBlockedIP(t *testing.T) {
	blocked := []string{
		"127.0.0.1", "10.0.0.1", "192.168.1.1", "172.16.0.1",
		"169.254.169.254", "100.64.0.1", "0.0.0.0", "192.0.2.1",
		"198.18.0.1", "240.0.0.1", "::1", "fe80::1", "fd00::1",
		"::ffff:127.0.0.1", "64:ff9b::a00:1",
	}
	for _, raw := range blocked {
		if !blockedIP(net.ParseIP(raw)) {
			t.Errorf("%s debió bloquearse", raw)
		}
	}
	for _, raw := range []string{"8.8.8.8", "1.1.1.1", "2606:4700:4700::1111"} {
		if blockedIP(net.ParseIP(raw)) {
			t.Errorf("%s es pública y no debió bloquearse", raw)
		}
	}
}

func TestValidateIcon(t *testing.T) {
	var jpg bytes.Buffer
	if err := jpeg.Encode(&jpg, image.NewRGBA(image.Rect(0, 0, 32, 32)), nil); err != nil {
		t.Fatal(err)
	}
	webp := []byte("RIFF\x10\x00\x00\x00WEBPVP8L\x04\x00\x00\x00\x00\x00\x00\x00")
	cases := []struct {
		name string
		data []byte
		want string // "" = reject
	}{
		{"png", pngBytes(t, 32), "image/png"},
		{"jpeg", jpg.Bytes(), "image/jpeg"},
		{"webp", webp, "image/webp"},
		{"ico", icoBytes(t), "image/x-icon"},
		{"svg", []byte(validSVG), "image/svg+xml"},
		{"svg script", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>x</script></svg>`), ""},
		{"svg onload", []byte(`<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"></svg>`), ""},
		{"svg external image", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><image href="https://evil.example/x.png"/></svg>`), ""},
		{"svg entity", []byte(`<!DOCTYPE svg [<!ENTITY x "y">]><svg xmlns="http://www.w3.org/2000/svg"></svg>`), ""},
		{"gif", []byte("GIF89a\x01\x00\x01\x00\x00\x00\x00;"), ""},
		{"html", []byte(`<html><body>hola</body></html>`), ""},
		{"empty", nil, ""},
		{"oversize", append(pngBytes(t, 16), bytes.Repeat([]byte{1}, MaxIconBytes)...), ""},
	}
	for _, c := range cases {
		got, err := ValidateIcon(c.data)
		if c.want == "" {
			if err == nil {
				t.Errorf("%s: debió rechazarse, dio %s", c.name, got)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%s: got %q err %v, quiero %q", c.name, got, err, c.want)
		}
	}
}

func TestOriginOf(t *testing.T) {
	cases := []struct{ in, want string }{
		{"https://api.example.com/v1", "https://api.example.com"},
		{"https://API.Example.com:443/v1/", "https://api.example.com"},
		{"http://example.com:8080/v1", "http://example.com:8080"},
		{"http://127.0.0.1:8080/v1", "http://127.0.0.1:8080"},
		{"ftp://example.com/v1", ""},
		{"example.com/v1", ""},
		{"", ""},
	}
	for _, c := range cases {
		got, ok := OriginOf(c.in)
		if c.want == "" && ok {
			t.Errorf("OriginOf(%q) = %q, debió fallar", c.in, got)
		}
		if c.want != "" && got != c.want {
			t.Errorf("OriginOf(%q) = %q, quiero %q", c.in, got, c.want)
		}
	}
	origins := originsFor("https://api.example.com/v1")
	if len(origins) != 2 || origins[1] != "https://example.com" {
		t.Errorf("originsFor api.* = %v, quiero origen y padre", origins)
	}
}

func TestStoreEnsureAndFallback(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT)`); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	var hits atomic.Int64
	good := pngBytes(t, 48)
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path == "/favicon.ico" {
			_, _ = w.Write(icoBytes(t))
			return
		}
		http.NotFound(w, r)
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	base := server.URL + "/v1"
	origin, _ := OriginOf(base)

	// Before storing: fallback URL with v=0 and initial SVG.
	if url := IconURLFor("custom", base, "Mi Provider", Versions(ctx, db)); !strings.Contains(url, "v=0") {
		t.Fatalf("sin icono guardado la URL debió ser fallback: %s", url)
	}
	if svg := FallbackSVG("Mi Provider"); !strings.Contains(svg, ">M<") {
		t.Fatalf("fallback sin inicial M: %s", svg)
	}

	stored, err := ensureWith(ctx, db, base, false, testFetcher())
	if err != nil || !stored {
		t.Fatalf("ensure = %v, %v", stored, err)
	}
	icon, ok := Lookup(ctx, db, IDForOrigin(origin))
	if !ok || icon.ContentType != "image/x-icon" {
		t.Fatalf("lookup = %+v, %v", icon, ok)
	}
	versions := Versions(ctx, db)
	if versions[origin] == "" {
		t.Fatal("sin versión guardada")
	}
	if url := IconURLFor("custom", base, "Mi Provider", versions); !strings.Contains(url, "v="+versions[origin]) {
		t.Fatalf("URL sin versión del icono: %s", url)
	}
	if url := IconURLFor("groq", "", "Groq", versions); url != "/assets/platforms/groq" {
		t.Fatalf("plataforma oficial debió usar el embebido: %s", url)
	}

	// Without force there is no second download; with force
	// (editing the provider) it refreshes.
	before := hits.Load()
	if _, err := ensureWith(ctx, db, base, false, testFetcher()); err != nil {
		t.Fatal(err)
	}
	if hits.Load() != before {
		t.Fatal("ensure sin force re-descargó un icono ya guardado")
	}
	_ = good

	// A provider whose origin has no icon: error, nothing
	// stored, fallback remains.
	empty := httptest.NewServer(http.NotFoundHandler())
	defer empty.Close()
	if _, err := ensureWith(ctx, db, empty.URL+"/v1", false, testFetcher()); err == nil {
		t.Fatal("un origen sin favicon debió dar error (y dejar el fallback)")
	}
	emptyOrigin, _ := OriginOf(empty.URL)
	if _, ok := Lookup(ctx, db, IDForOrigin(emptyOrigin)); ok {
		t.Fatal("no debió guardarse nada para el origen sin favicon")
	}
}
