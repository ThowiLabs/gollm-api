package claves

import (
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

func TestCCIsLoopbackHost(t *testing.T) {
	for host, want := range map[string]bool{
		"localhost:8099": true, "127.0.0.1:8099": true,
		"[::1]:8099": true,
		// LAN no garantiza que el navegador esté en esta máquina.
		"192.168.1.164:8099": false, "10.0.0.5": false,
		"mi-pc.local:8099":  false,
		"gollm.example.com": false, "8.8.8.8:8099": false,
	} {
		if got := ccIsLoopbackHost(host); got != want {
			t.Errorf("ccIsLoopbackHost(%q) = %v, want %v", host, got, want)
		}
	}
}

// La URL de Studio debe ser idéntica a la de gopencode
// (login.go URL()): callback http://localhost:<puerto>/callback
// QueryEscape, callback primero y state después. Studio
// rechaza cualquier otra forma de callback.
func TestCCStudioURLIdenticaGopencode(t *testing.T) {
	got := ccStudioURL(5959, "0123456789abcdef0123456789abcdef")
	want := "https://commandcode.ai/studio/auth/cli?callback=" +
		url.QueryEscape("http://localhost:5959/callback") +
		"&state=" + url.QueryEscape("0123456789abcdef0123456789abcdef")
	if got != want {
		t.Fatalf("url:\n got %q\nwant %q", got, want)
	}
	u, err := url.Parse(got)
	if err != nil {
		t.Fatal(err)
	}
	if cb := u.Query().Get("callback"); cb != "http://localhost:5959/callback" {
		t.Fatalf("callback %q", cb)
	}
	if strings.Contains(got, "claves-api") || strings.Contains(got, "192.168") {
		t.Fatalf("callback no local en %q", got)
	}
}

func TestCCExtractPasted(t *testing.T) {
	key, state := ccExtractPasted("http://localhost:5959/callback?apiKey=user_abc123&state=deadbeef&userId=u1")
	if key != "user_abc123" || state != "deadbeef" {
		t.Fatalf("url: %q %q", key, state)
	}
	key, state = ccExtractPasted(`{"apiKey":"user_xyz","state":"cafe"}`)
	if key != "user_xyz" || state != "cafe" {
		t.Fatalf("json: %q %q", key, state)
	}
	key, state = ccExtractPasted("mi clave es user_suelta-1 gracias")
	if key != "user_suelta-1" || state != "" {
		t.Fatalf("suelta: %q %q", key, state)
	}
	if key, _ := ccExtractPasted("sin clave aqui"); key != "" {
		t.Fatalf("sin clave: %q", key)
	}
}

func TestCCParseCallbackBody(t *testing.T) {
	payload := ccParseCallbackBody([]byte(`{"apiKey":"user_1","state":"s1","userId":"u1","userName":"dueno","keyName":"cli"}`))
	if payload.APIKey != "user_1" || payload.State != "s1" || payload.KeyName != "cli" {
		t.Fatalf("json %+v", payload)
	}
	payload = ccParseCallbackBody([]byte("apiKey=user_2&state=s2&userId=u2&userName=dueno&keyName=web"))
	if payload.APIKey != "user_2" || payload.UserID != "u2" || payload.KeyName != "web" {
		t.Fatalf("form %+v", payload)
	}
}

// El listener efímero enlaza en el rango del CLI, sirve solo
// /callback, responde el preflight y rechaza state incorrecto
// o campos ausentes con 400 sin cancelar el intento.
func TestCCAttemptCallback(t *testing.T) {
	attempt, err := ccStartAttempt("no-existe.db")
	if err != nil {
		t.Fatal(err)
	}
	defer ccCloseAttempt()
	if attempt.port < ccCallbackPortFirst || attempt.port > ccCallbackPortLast {
		t.Fatalf("puerto %d fuera de %d-%d", attempt.port, ccCallbackPortFirst, ccCallbackPortLast)
	}
	if len(attempt.state) != 32 {
		t.Fatalf("state %q, want 16 bytes hex", attempt.state)
	}
	callback := ccCallbackURL(attempt.port)
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}

	req, _ := http.NewRequest(http.MethodOptions, callback, nil)
	req.Header.Set("Origin", "https://commandcode.ai")
	req.Header.Set("Access-Control-Request-Private-Network", "true")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent ||
		resp.Header.Get("Access-Control-Allow-Origin") != "https://commandcode.ai" ||
		resp.Header.Get("Access-Control-Allow-Private-Network") != "true" {
		t.Fatalf("preflight %d %v", resp.StatusCode, resp.Header)
	}

	post := func(body, contentType string) int {
		resp, err := client.Post(callback, contentType, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.StatusCode
	}
	if code := post(`{"apiKey":"user_x","state":"nope","userId":"u","userName":"n","keyName":"k"}`, "application/json"); code != http.StatusBadRequest {
		t.Fatalf("state incorrecto %d, want 400", code)
	}
	if code := post(`{"apiKey":"user_x","state":"`+attempt.state+`"}`, "application/json"); code != http.StatusBadRequest {
		t.Fatalf("campos ausentes %d, want 400", code)
	}
	// El intento sigue vivo tras los 400: GET da 405, no conexión
	// rechazada, y otra ruta no existe.
	resp, err = client.Get(callback)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET callback %d, want 405", resp.StatusCode)
	}
	resp, err = client.Get("http://localhost:" + strconv.Itoa(attempt.port) + "/claves-api/commandcode/callback")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("ruta vieja %d, want 404", resp.StatusCode)
	}
}

func TestValidateCommandCodeKey(t *testing.T) {
	if err := validateInput(keyInput{Platform: "commandcode", PlainKey: "user_abc"}, true); err != nil {
		t.Fatal(err)
	}
	if err := validateInput(keyInput{Platform: "commandcode", PlainKey: "sk-otra"}, true); err == nil {
		t.Fatal("clave sin user_ aceptada")
	}
}

func TestCommandCodePage(t *testing.T) {
	keys := []keyRow{{ID: 1, Platform: "commandcode", Label: "cli", Status: "healthy",
		Enabled: true, Decrypts: true, Masked: "user_...abcd"}}
	html := page("tok", groupKeys(keys), keys, "commandcode", "", "")
	for _, want := range []string{
		"Conectar CommandCode", "Desconectar", "ccPegar",
		"/claves-api/commandcode/conectar", "/claves-api/commandcode/pegar",
		"/assets/platforms/commandcode", "endpoint alpha",
		"retener prompts",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("page missing %q", want)
		}
	}
	if strings.Contains(html, ` style="`) {
		t.Error("page has inline styles")
	}
}
