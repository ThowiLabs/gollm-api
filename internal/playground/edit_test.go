package playground

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"app/internal/llmapi"
)

// Editing a sent user message truncates the conversation from
// there and re-answers, preserving the edited message's image
// attachments; regenerating replaces the last assistant reply
// without duplicating history.
func TestEditMessageTruncatesAndPreservesAttachments(t *testing.T) {
	db := testDB(t)
	replies := []string{"uno", "dos", "tres", "editada"}
	var bodies []map[string]any
	svc := &Service{Q: db, Chat: func(_ context.Context, raw []byte) llmapi.Result {
		var body map[string]any
		json.Unmarshal(raw, &body)
		bodies = append(bodies, body)
		reply := replies[0]
		replies = replies[1:]
		return streamResult("data: {\"choices\":[{\"delta\":{\"content\":\"" + reply + "\"}}]}\n\ndata: [DONE]\n\n")
	}}
	emit := func(Event) error { return nil }
	ctx := context.Background()

	// 1x1 transparent PNG.
	png := "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8Xw8AAwMCAO+ip1sAAAAASUVORK5CYII="
	var convID int64
	err := svc.Send(ctx, SendRequest{Model: "auto", Content: "primero", Images: []string{png}},
		func(ev Event) error { convID = ev.ConversationID; return nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Send(ctx, SendRequest{ConversationID: convID, Model: "auto", Content: "segundo"}, emit); err != nil {
		t.Fatal(err)
	}
	if err := svc.Send(ctx, SendRequest{ConversationID: convID, Model: "auto", Content: "tercero"}, emit); err != nil {
		t.Fatal(err)
	}
	conv, err := svc.Get(ctx, convID)
	if err != nil || len(conv.Messages) != 6 {
		t.Fatalf("before edit: %d messages err %v", len(conv.Messages), err)
	}
	if len(conv.Messages[0].Images) != 1 {
		t.Fatalf("first message images %v", conv.Messages[0].Images)
	}

	// Edit the second user message (index 2): everything from
	// there is dropped and replaced by the edited turn + reply.
	idx := 2
	if err := svc.Send(ctx, SendRequest{
		ConversationID: convID, Model: "auto", Content: "segundo corregido", EditIndex: &idx,
	}, emit); err != nil {
		t.Fatal(err)
	}
	conv, err = svc.Get(ctx, convID)
	if err != nil {
		t.Fatal(err)
	}
	if len(conv.Messages) != 4 {
		t.Fatalf("after edit: %d messages, want 4: %+v", len(conv.Messages), conv.Messages)
	}
	if conv.Messages[2].Role != "user" || conv.Messages[2].Content != "segundo corregido" ||
		conv.Messages[3].Role != "assistant" || conv.Messages[3].Content != "editada" {
		t.Fatalf("after edit: %+v", conv.Messages[2:])
	}
	// The engine saw the truncated history, not the dropped turns.
	last := bodies[len(bodies)-1]
	msgs, _ := last["messages"].([]any)
	if len(msgs) != 3 {
		t.Fatalf("engine history %d messages, want 3", len(msgs))
	}

	// Edit the first message: its image attachment survives.
	idx = 0
	replies = []string{"desde cero"}
	if err := svc.Send(ctx, SendRequest{
		ConversationID: convID, Model: "auto", Content: "primero corregido", EditIndex: &idx,
	}, emit); err != nil {
		t.Fatal(err)
	}
	conv, err = svc.Get(ctx, convID)
	if err != nil {
		t.Fatal(err)
	}
	if len(conv.Messages) != 2 || len(conv.Messages[0].Images) != 1 ||
		!strings.HasPrefix(conv.Messages[0].Images[0], "attachment:") {
		t.Fatalf("after first edit: %+v", conv.Messages)
	}
}

func TestRegenerateReplacesLastAssistantReply(t *testing.T) {
	db := testDB(t)
	replies := []string{"primera", "segunda", "regenerada"}
	var bodies []map[string]any
	svc := &Service{Q: db, Chat: func(_ context.Context, raw []byte) llmapi.Result {
		var body map[string]any
		json.Unmarshal(raw, &body)
		bodies = append(bodies, body)
		reply := replies[0]
		replies = replies[1:]
		return streamResult("data: {\"choices\":[{\"delta\":{\"content\":\"" + reply + "\"}}]}\n\ndata: [DONE]\n\n")
	}}
	emit := func(Event) error { return nil }
	ctx := context.Background()
	var convID int64
	if err := svc.Send(ctx, SendRequest{Model: "auto", Content: "hola"},
		func(ev Event) error { convID = ev.ConversationID; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := svc.Send(ctx, SendRequest{ConversationID: convID, Model: "auto", Content: "otra"}, emit); err != nil {
		t.Fatal(err)
	}
	if err := svc.Send(ctx, SendRequest{ConversationID: convID, Model: "auto", Regenerate: true}, emit); err != nil {
		t.Fatal(err)
	}
	conv, err := svc.Get(ctx, convID)
	if err != nil {
		t.Fatal(err)
	}
	if len(conv.Messages) != 4 {
		t.Fatalf("after regenerate: %d messages, want 4 (no duplication)", len(conv.Messages))
	}
	if conv.Messages[3].Content != "regenerada" || conv.Messages[1].Content != "primera" {
		t.Fatalf("after regenerate: %+v", conv.Messages)
	}
	// Same history went to the engine: hola, primera, otra.
	last := bodies[len(bodies)-1]
	msgs, _ := last["messages"].([]any)
	if len(msgs) != 3 {
		t.Fatalf("engine history %d messages, want 3", len(msgs))
	}

	// Regenerating with no assistant reply, and editing an
	// assistant message, are clear errors.
	if err := svc.Send(ctx, SendRequest{Model: "auto", Regenerate: true}, emit); err == nil {
		t.Fatal("regenerate without conversation accepted")
	}
	idx := 1
	if err := svc.Send(ctx, SendRequest{
		ConversationID: convID, Model: "auto", Content: "x", EditIndex: &idx,
	}, emit); err == nil {
		t.Fatal("editing an assistant message accepted")
	}
	idx = 99
	if err := svc.Send(ctx, SendRequest{
		ConversationID: convID, Model: "auto", Content: "x", EditIndex: &idx,
	}, emit); err == nil {
		t.Fatal("editing out of range accepted")
	}
}

// Regenerar tras cambiar de modelo en el picker usa el modelo
// nuevo seleccionado, no el que sirvió la respuesta anterior,
// y marca la ruta como fresca para que el sticky no fije el
// anterior (§44).
func TestRegenerateUsesCurrentlySelectedModel(t *testing.T) {
	db := testDB(t)
	var models []string
	svc := &Service{Q: db, Chat: func(ctx context.Context, raw []byte) llmapi.Result {
		var body map[string]any
		json.Unmarshal(raw, &body)
		model, _ := body["model"].(string)
		models = append(models, model)
		// El efecto del contexto fresco (sin sticky) se
		// comprueba en TestStickyFreshRouteReRolls.
		return streamResult("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
	}}
	emit := func(Event) error { return nil }
	ctx := context.Background()
	var convID int64
	if err := svc.Send(ctx, SendRequest{Model: "modelo-viejo", Content: "hola"},
		func(ev Event) error { convID = ev.ConversationID; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := svc.Send(ctx, SendRequest{ConversationID: convID, Model: "modelo-nuevo", Regenerate: true}, emit); err != nil {
		t.Fatal(err)
	}
	if len(models) != 2 || models[0] != "modelo-viejo" || models[1] != "modelo-nuevo" {
		t.Fatalf("modelos que vio el motor: %v, quiero [modelo-viejo modelo-nuevo]", models)
	}
	conv, err := svc.Get(ctx, convID)
	if err != nil {
		t.Fatal(err)
	}
	if conv.Model == nil || *conv.Model != "modelo-nuevo" {
		t.Fatalf("modelo guardado = %v, quiero modelo-nuevo", conv.Model)
	}
	if len(conv.Messages) != 2 {
		t.Fatalf("mensajes = %d, quiero 2 sin duplicar", len(conv.Messages))
	}
}
