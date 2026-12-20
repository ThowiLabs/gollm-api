package llmapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSailAdapterPolling(t *testing.T) {
	polls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/responses" {
			var payload map[string]any
			_ = json.NewDecoder(r.Body).Decode(&payload)
			if payload["background"] != true {
				t.Errorf("background no pedido: %v", payload)
			}
			_, _ = w.Write([]byte(`{"id":"resp_1","status":"queued"}`))
			return
		}
		polls++
		if polls < 2 {
			_, _ = w.Write([]byte(`{"id":"resp_1","status":"in_progress"}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":"resp_1","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"hola sail"}]}],"usage":{"input_tokens":3,"output_tokens":2}}`))
	}))
	defer srv.Close()
	svc := &Service{}
	out := svc.sailAttempt(context.Background(),
		[]byte(`{"model":"m","messages":[{"role":"user","content":"hola"}]}`),
		chatRequest{}, Model{Platform: "sail", ModelID: "openai/gpt-oss-120b"}, srv.URL+"/v1", "key")
	if out.status != 200 || !strings.Contains(string(out.body), "hola sail") {
		t.Fatalf("sail %d %s %s", out.status, out.body, out.errMsg)
	}
}

func TestPuterAdapter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Args struct {
				Model string `json:"model"`
			} `json:"args"`
		}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		if !strings.Contains(payload.Args.Model, ":") {
			t.Errorf("modelo wire no traducido: %s", payload.Args.Model)
		}
		_, _ = w.Write([]byte(`{"result":{"message":{"content":"hola puter"},"finish_reason":"stop","usage":{"prompt_tokens":1,"completion_tokens":2}}}`))
	}))
	defer srv.Close()
	var modelID string
	for id := range puterPinnedModels {
		modelID = id
		break
	}
	svc := &Service{}
	out := svc.puterAttempt(context.Background(),
		[]byte(`{"model":"m","messages":[{"role":"user","content":"hola"}]}`),
		chatRequest{}, Model{Platform: "puter", ModelID: modelID}, srv.URL, "key")
	if out.status != 200 || !strings.Contains(string(out.body), "hola puter") {
		t.Fatalf("puter %d %s %s", out.status, out.body, out.errMsg)
	}
	out = svc.puterAttempt(context.Background(), []byte(`{"messages":[]}`),
		chatRequest{}, Model{Platform: "puter", ModelID: "no-existe"}, srv.URL, "key")
	if out.status != 400 {
		t.Fatalf("modelo no fijado debe dar 400, dio %d", out.status)
	}
}

func TestGoogleNativeAdapter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, ":generateContent") {
			t.Errorf("ruta no nativa: %s", r.URL.Path)
		}
		if r.Header.Get("x-goog-api-key") != "key" {
			t.Errorf("falta x-goog-api-key")
		}
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"hola gemini"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":2}}`))
	}))
	defer srv.Close()
	svc := &Service{}
	out := svc.googleNativeAttempt(context.Background(),
		[]byte(`{"model":"m","messages":[{"role":"system","content":"se breve"},{"role":"user","content":"hola"}]}`),
		chatRequest{}, Model{Platform: "google", ModelID: "gemini-test"}, srv.URL+"/v1beta/openai", "key")
	if out.status != 200 || !strings.Contains(string(out.body), "hola gemini") {
		t.Fatalf("google %d %s %s", out.status, out.body, out.errMsg)
	}
	// Stream SSE nativo -> SSE OpenAI.
	streamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"parcial\"}]}}]}\n\n")
	}))
	defer streamSrv.Close()
	out = svc.googleNativeAttempt(context.Background(),
		[]byte(`{"model":"m","stream":true,"messages":[{"role":"user","content":"hola"}]}`),
		chatRequest{Stream: true}, Model{Platform: "google", ModelID: "gemini-test"}, streamSrv.URL+"/v1beta/openai", "key")
	if out.status != 200 || out.stream == nil {
		t.Fatalf("google stream %d %s", out.status, out.errMsg)
	}
	data, _ := io.ReadAll(out.stream)
	if !strings.Contains(string(data), "parcial") || !strings.Contains(string(data), "[DONE]") {
		t.Fatalf("stream traducido mal: %s", data)
	}
}

func TestSanitizeCohere(t *testing.T) {
	body := []byte(`{"tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object","additionalProperties":false,"$schema":"x","properties":{"a":{"type":"string","additionalProperties":true}}}}}]}`)
	out := string(sanitizeCohereBody(body))
	if strings.Contains(out, "additionalProperties") || strings.Contains(out, "$schema") {
		t.Fatalf("saneo incompleto: %s", out)
	}
	if _, ok := Platforms["nutrient"]; !ok {
		t.Fatal("nutrient sin registrar")
	}
	if _, ok := Platforms["silvr"]; !ok {
		t.Fatal("silvr sin registrar")
	}
}
