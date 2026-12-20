package llmapi

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type proxyFakeStore struct {
	Store
	settings map[string]string
	egress   map[int64]ModelEgressRow
}

func (f proxyFakeStore) Setting(_ context.Context, key string) (string, error) {
	return f.settings[key], nil
}
func (f proxyFakeStore) ModelEgress(_ context.Context, id int64) (ModelEgressRow, error) {
	return f.egress[id], nil
}

func TestProxyValidationMaskSanitize(t *testing.T) {
	if err := ValidateProxyURL("socks5://user:secret@127.0.0.1:1080"); err != nil {
		t.Fatal(err)
	}
	if err := ValidateProxyURL("ftp://host:21"); err == nil {
		t.Fatal("ftp debe rechazarse")
	}
	if got := MaskProxyURL("socks5://user:secret@127.0.0.1:1080"); got != "socks5://127.0.0.1:1080" {
		t.Fatalf("mask=%s", got)
	}
	msg := SanitizeProxyError("dial socks5://user:secret@127.0.0.1:1080 failed secret",
		"socks5://user:secret@127.0.0.1:1080")
	if strings.Contains(msg, "secret") || strings.Contains(msg, "user@") {
		t.Fatalf("sin sanear: %s", msg)
	}
}

func TestProxyPrecedenceAndDirect(t *testing.T) {
	svc := &Service{
		Store: proxyFakeStore{
			settings: map[string]string{LegacyProxySetting: "http://global:pass@127.0.0.1:9000"},
			egress:   map[int64]ModelEgressRow{7: {Mode: "direct", Found: true}},
		},
		Decrypt: func(enc, iv, tag string) (string, error) { return enc, nil },
	}
	key := Key{ProxyEncrypted: "http://key:pass@127.0.0.1:9001"}
	if sel := svc.resolveEgress(context.Background(), &Model{DBID: 7}, &key); !sel.direct {
		t.Fatalf("modelo direct debe ganar: %+v", sel)
	}
	if sel := svc.resolveEgress(context.Background(), &Model{DBID: 8}, &key); !strings.Contains(sel.proxyURL, ":9001") {
		t.Fatalf("key debe ganar al global: %+v", sel)
	}
	if sel := svc.resolveEgress(context.Background(), nil, nil); !strings.Contains(sel.proxyURL, ":9000") {
		t.Fatalf("global: %+v", sel)
	}
	// Sin proxy: cliente histórico intacto.
	plain := &Service{Store: proxyFakeStore{settings: map[string]string{}}}
	if plain.clientCtx(context.Background()) != http.DefaultClient {
		t.Fatal("sin proxy no debe tocar el cliente")
	}
	// Proxy inválido configurado: no cae a directo.
	bad := &Service{Store: proxyFakeStore{settings: map[string]string{LegacyProxySetting: "ftp://x"}}}
	resp, err := bad.clientCtx(context.Background()).Get("http://127.0.0.1:1/")
	if err == nil || resp != nil {
		t.Fatalf("proxy inválido debe fallar, resp=%v err=%v", resp, err)
	}
}

func TestHTTPProxyMock(t *testing.T) {
	var sawProxyAuth, sawAbsolute string
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawProxyAuth = r.Header.Get("Proxy-Authorization")
		sawAbsolute = r.URL.String()
		_, _ = io.WriteString(w, "via proxy")
	}))
	defer proxySrv.Close()
	proxyURL := strings.Replace(proxySrv.URL, "http://", "http://user:secret@", 1)
	svc := &Service{Store: proxyFakeStore{settings: map[string]string{LegacyProxySetting: proxyURL}}}
	resp, err := svc.clientCtx(context.Background()).Get("http://example.invalid/models")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "via proxy" || sawAbsolute != "http://example.invalid/models" {
		t.Fatalf("body=%s absolute=%s", body, sawAbsolute)
	}
	if sawProxyAuth == "" {
		t.Fatal("faltó Proxy-Authorization")
	}
}
