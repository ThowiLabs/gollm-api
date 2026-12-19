package playground

import (
	"context"
	"strings"
	"testing"

	"app/internal/llmapi"
)

// A stream cut after partial text, a mid-stream error chunk and an
// empty stream all persist as error bubbles, never as a complete
// assistant reply.
func TestSendCutAndEmptyStreamsAreErrors(t *testing.T) {
	cases := map[string]string{
		"error chunk": "data: {\"choices\":[{\"delta\":{\"content\":\"parcial\"}}]}\n\n" +
			"data: {\"error\":{\"message\":\"explotó\"}}\n\n",
		"empty": "data: [DONE]\n\n",
	}
	for name, chunks := range cases {
		db := testDB(t)
		svc := &Service{Q: db, Chat: func(_ context.Context, raw []byte) llmapi.Result {
			return streamResult(chunks)
		}}
		var events []Event
		err := svc.Send(context.Background(), SendRequest{Model: "auto", Content: "hola"},
			func(ev Event) error { events = append(events, ev); return nil })
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(events) == 0 || events[len(events)-1].Type != "error" {
			t.Fatalf("%s: events %+v", name, events)
		}
		conv, err := svc.Get(context.Background(), events[0].ConversationID)
		if err != nil {
			t.Fatal(err)
		}
		last := conv.Messages[len(conv.Messages)-1]
		if !last.IsError {
			t.Fatalf("%s: última burbuja no es error: %+v", name, last)
		}
		if name == "error chunk" && !strings.Contains(last.Content, "parcial") {
			t.Fatalf("parcial perdido: %q", last.Content)
		}
	}
}

// Clearing the system prompt in settings sticks (explicit empty),
// while omitting it keeps the stored one.
func TestSystemPromptClearAndKeep(t *testing.T) {
	db := testDB(t)
	svc := &Service{Q: db, Chat: func(_ context.Context, raw []byte) llmapi.Result {
		return streamResult("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
	}}
	emit := func(Event) error { return nil }
	system := "Sé breve."
	var convID int64
	err := svc.Send(context.Background(), SendRequest{Model: "auto", Content: "hola", SystemPrompt: &system},
		func(ev Event) error { convID = ev.ConversationID; return nil })
	if err != nil {
		t.Fatal(err)
	}
	// Omitted: kept.
	if err := svc.Send(context.Background(), SendRequest{ConversationID: convID, Model: "auto", Content: "otra"}, emit); err != nil {
		t.Fatal(err)
	}
	conv, _ := svc.Get(context.Background(), convID)
	if conv.SystemPrompt == nil || *conv.SystemPrompt != system {
		t.Fatalf("omitido debería conservar: %+v", conv.SystemPrompt)
	}
	// Explicit empty: cleared.
	empty := ""
	if err := svc.Send(context.Background(), SendRequest{ConversationID: convID, Model: "auto", Content: "otra", SystemPrompt: &empty}, emit); err != nil {
		t.Fatal(err)
	}
	conv, _ = svc.Get(context.Background(), convID)
	if conv.SystemPrompt != nil {
		t.Fatalf("vacío explícito debería borrar: %q", *conv.SystemPrompt)
	}
}
