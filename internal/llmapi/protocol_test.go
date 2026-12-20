package llmapi

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestCircuitBreakerAbreYHalfOpen(t *testing.T) {
	resetCircuitBreakerForTest()
	defer resetCircuitBreakerForTest()
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	svc := &Service{Store: &fakeStore{settings: map[string]string{
		"gollm_circuit_threshold": "3", "gollm_circuit_open_seconds": "60",
	}}, Now: func() time.Time { return now }}
	model := Model{Platform: "groq", ModelID: "m1"}
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		svc.circuitRecordFailure(ctx, model, ClaseProveedorError)
		if !svc.circuitAllow(ctx, model) {
			t.Fatal("circuito abierto antes del umbral")
		}
	}
	// Cuota no cuenta.
	svc.circuitRecordFailure(ctx, model, ClaseCuota)
	if !svc.circuitAllow(ctx, model) {
		t.Fatal("cuota abrió el circuito")
	}
	svc.circuitRecordFailure(ctx, model, ClaseProveedorError)
	if svc.circuitAllow(ctx, model) {
		t.Fatal("circuito no abrió al llegar al umbral")
	}
	now = now.Add(61 * time.Second)
	if !svc.circuitAllow(ctx, model) {
		t.Fatal("half-open no permitió el sondeo")
	}
	if svc.circuitAllow(ctx, model) {
		t.Fatal("half-open permitió dos sondeos a la vez")
	}
	svc.circuitRecordFailure(ctx, model, ClaseProveedorError)
	if svc.circuitAllow(ctx, model) {
		t.Fatal("sondeo fallido no reabrió")
	}
	now = now.Add(61 * time.Second)
	if !svc.circuitAllow(ctx, model) {
		t.Fatal("segundo half-open no permitió sondeo")
	}
	circuitRecordSuccess(model)
	if !svc.circuitAllow(ctx, model) || len(CircuitOpenModels(now)) != 0 {
		t.Fatal("éxito no cerró el circuito")
	}
}

func TestMCPStreamableBatchYNotificaciones(t *testing.T) {
	svc := &Service{Store: &fakeStore{}}
	ctx := context.Background()
	res := svc.MCP(ctx, []byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`))
	if res.Status != 200 || !strings.Contains(string(res.Body), `"2025-03-26"`) {
		t.Fatalf("initialize %d %s", res.Status, res.Body)
	}
	res = svc.MCP(ctx, []byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`))
	if res.Status != 202 || len(res.Body) != 0 {
		t.Fatalf("notificación %d %s", res.Status, res.Body)
	}
	res = svc.MCP(ctx, []byte(`[{"jsonrpc":"2.0","id":1,"method":"ping"},{"jsonrpc":"2.0","method":"notifications/cancelled"},{"jsonrpc":"2.0","id":2,"method":"tools/list"}]`))
	body := string(res.Body)
	if res.Status != 200 || !strings.Contains(body, `"ask_freellmapi"`) ||
		!strings.Contains(body, `"required":["prompt"]`) || strings.Count(body, `"jsonrpc"`) != 2 {
		t.Fatalf("batch %d %s", res.Status, body)
	}
	res = svc.MCP(ctx, []byte(`{"jsonrpc":"2.0","id":9,"method":"nope"}`))
	if !strings.Contains(string(res.Body), "-32601") {
		t.Fatalf("method not found %s", res.Body)
	}
	id := mcpNewSession()
	if !mcpSessionValid(id) {
		t.Fatal("sesión nueva inválida")
	}
	mcpSessionClose(id)
	if mcpSessionValid(id) {
		t.Fatal("sesión cerrada sigue válida")
	}
}
