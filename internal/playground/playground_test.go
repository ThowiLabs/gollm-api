package playground

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"app/internal/llmapi"

	"app/internal/freellmdb"
)

func testDB(t *testing.T) *sql.DB {
	t.Helper()
	t.Setenv("ENCRYPTION_KEY", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	if err := freellmdb.LoadEncryptionKey(":memory:"); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	stmts := []string{
		`CREATE TABLE playground_conversations (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			title TEXT NOT NULL DEFAULT '',
			messages_json TEXT NOT NULL DEFAULT '[]',
			model TEXT, system_prompt TEXT,
			created_at_ms INTEGER NOT NULL, updated_at_ms INTEGER NOT NULL)`,
		`CREATE TABLE models (id INTEGER PRIMARY KEY, platform TEXT, model_id TEXT,
			display_name TEXT, enabled INTEGER, key_id INTEGER, supports_vision INTEGER, context_window INTEGER, endpoint_scope TEXT DEFAULT '')`,
		`CREATE TABLE playground_attachments (
			sha256 TEXT PRIMARY KEY, mime TEXT NOT NULL, data BLOB NOT NULL,
			size INTEGER NOT NULL, created_at_ms INTEGER NOT NULL)`,
		`CREATE TABLE api_keys (id INTEGER PRIMARY KEY, platform TEXT, label TEXT, group_label TEXT, base_url TEXT, enabled INTEGER, encrypted_key TEXT, iv TEXT, auth_tag TEXT)`,
		`CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT)`,
		`CREATE TABLE requests (model_db_id INTEGER, status TEXT, latency_ms INTEGER, created_at TEXT)`,
		`INSERT INTO models VALUES (1,'tokenharbor','deepseek-v4-flash:free','DeepSeek V4 Flash',1,NULL,0,1048576,'')`,
		`INSERT INTO models VALUES (2,'groq','llama-3.3-70b','Llama 3.3 70B',1,NULL,1,128000,'')`,
		`INSERT INTO models VALUES (3,'groq','off-model','Off',0,NULL,0,NULL,'')`,
		`INSERT INTO models VALUES (4,'custom','deepseek/deepseek-v4.1-flash:free','DeepSeek V4.1 Flash',1,3,0,NULL,'https://api.numes.ai/api/v1')`,

		`INSERT INTO settings VALUES ('gollm_favorite_models','[1]')`,
	}
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	enc, iv, tag, err := freellmdb.EncryptSecret("thk-test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO api_keys VALUES (1,'tokenharbor','uno',NULL,NULL,1,?,?,?)`, enc, iv, tag); err != nil {
		t.Fatal(err)
	}
	// A second key that does not decrypt must not count as usable.
	if _, err := db.Exec(`INSERT INTO api_keys VALUES (2,'groq','mala',NULL,NULL,1,'zz','zz','zz')`); err != nil {
		t.Fatal(err)
	}
	enc2, iv2, tag2, err := freellmdb.EncryptSecret("numes-test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO api_keys VALUES (3,'custom','cuenta',NULL,'https://api.numes.ai/api/v1',1,?,?,?)`, enc2, iv2, tag2); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func streamResult(chunks string) llmapi.Result {
	return llmapi.Result{
		Status: 200, Platform: "tokenharbor", ServedModel: "deepseek-v4-flash:free", ModelDBID: 1,
		KeyLabel: "cuenta-uno", KeyID: 3,
		Stream: io.NopCloser(strings.NewReader(chunks)),
		Finish: func(in, out int64, err error) {},
	}
}

func TestSendStreamsAndPersistsOriginalFormat(t *testing.T) {
	db := testDB(t)
	var gotBody map[string]any
	svc := &Service{Q: db, Chat: func(_ context.Context, raw []byte) llmapi.Result {
		json.Unmarshal(raw, &gotBody)
		return streamResult("data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"pienso \"}}]}\n\n" +
			"data: {\"choices\":[{\"delta\":{\"content\":\"Ho\"}}]}\n\n" +
			"data: {\"choices\":[{\"delta\":{\"content\":\"la\"}}]}\n\n" +
			"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":7,\"completion_tokens\":2}}\n\n" +
			"data: [DONE]\n\n")
	}}
	var events []Event
	temp := 0.5
	systemPrompt := "Sé breve."
	err := svc.Send(context.Background(), SendRequest{
		Model: "auto", Content: "Hola, ¿qué tal?", SystemPrompt: &systemPrompt, Temperature: &temp,
	}, func(ev Event) error { events = append(events, ev); return nil })
	if err != nil {
		t.Fatal(err)
	}
	if len(events) < 3 || events[0].Type != "start" || events[len(events)-1].Type != "done" {
		t.Fatalf("events %+v", events)
	}
	done := events[len(events)-1]
	if done.Platform != "tokenharbor" || done.Model != "deepseek-v4-flash:free" || done.KeyLabel != "cuenta-uno" ||
		done.InputTokens != 7 || done.OutputTokens != 2 {
		t.Fatalf("done %+v", done)
	}
	if gotBody["model"] != "auto" || gotBody["stream"] != true || gotBody["temperature"] != 0.5 {
		t.Fatalf("chat body %v", gotBody)
	}
	msgs, _ := gotBody["messages"].([]any)
	if len(msgs) != 2 || msgs[0].(map[string]any)["role"] != "system" {
		t.Fatalf("messages %v", msgs)
	}

	// Persisted exactly like the original: title auto from first
	// user message, messages_json ChatMessage[] with meta.
	var title, raw string
	var model, system sql.NullString
	err = db.QueryRow(`SELECT title, messages_json, model, system_prompt
		FROM playground_conversations WHERE id = ?`, done.ConversationID).
		Scan(&title, &raw, &model, &system)
	if err != nil {
		t.Fatal(err)
	}
	if title != "Hola, ¿qué tal?" || model.String != "auto" || system.String != "Sé breve." {
		t.Fatalf("row title=%q model=%q system=%q", title, model.String, system.String)
	}
	var stored []map[string]any
	if err := json.Unmarshal([]byte(raw), &stored); err != nil {
		t.Fatalf("messages_json not JSON: %v (%s)", err, raw)
	}
	if len(stored) != 2 || stored[1]["role"] != "assistant" || stored[1]["content"] != "Hola" ||
		stored[1]["reasoning"] != "pienso " {
		t.Fatalf("stored %s", raw)
	}
	meta, _ := stored[1]["meta"].(map[string]any)
	if meta["platform"] != "tokenharbor" || meta["model"] != "deepseek-v4-flash:free" || meta["keyLabel"] != "cuenta-uno" {
		t.Fatalf("meta %v", meta)
	}

	// Follow-up replays history and appends to the same row.
	svc.Chat = func(_ context.Context, raw []byte) llmapi.Result {
		json.Unmarshal(raw, &gotBody)
		return streamResult("data: {\"choices\":[{\"delta\":{\"content\":\"Bien\"}}]}\n\ndata: [DONE]\n\n")
	}
	events = nil
	err = svc.Send(context.Background(), SendRequest{
		ConversationID: done.ConversationID, Model: "auto", Content: "¿Y tú?",
	}, func(ev Event) error { events = append(events, ev); return nil })
	if err != nil {
		t.Fatal(err)
	}
	msgs, _ = gotBody["messages"].([]any)
	if len(msgs) != 4 { // system + user + assistant + user
		t.Fatalf("replay messages %v", msgs)
	}
	list, err := svc.List(context.Background())
	if err != nil || len(list) != 1 || list[0].MessageCount != 4 {
		t.Fatalf("list %+v err %v", list, err)
	}
	if err := svc.Delete(context.Background(), done.ConversationID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Get(context.Background(), done.ConversationID); err != ErrNotFound {
		t.Fatalf("after delete err %v", err)
	}
}

func TestSendErrorSavesErrorBubble(t *testing.T) {
	db := testDB(t)
	svc := &Service{Q: db, Chat: func(_ context.Context, raw []byte) llmapi.Result {
		return llmapi.Result{Status: 503, Body: llmapi.ErrorBody(
			"No hay API key habilitada para este modelo. Añade una en API Keys o elige otro modelo.", "server_error", "no_key_available")}
	}}
	var events []Event
	err := svc.Send(context.Background(), SendRequest{Model: "llama-3.3-70b", Content: "hola"},
		func(ev Event) error { events = append(events, ev); return nil })
	if err != nil {
		t.Fatal(err)
	}
	last := events[len(events)-1]
	if last.Type != "error" || !strings.Contains(last.Message, "No hay API key") {
		t.Fatalf("events %+v", events)
	}
	conv, err := svc.Get(context.Background(), last.ConversationID)
	if err != nil {
		t.Fatal(err)
	}
	if len(conv.Messages) != 2 || !conv.Messages[1].IsError {
		t.Fatalf("messages %+v", conv.Messages)
	}
}

func TestModelsPicker(t *testing.T) {
	db := testDB(t)
	svc := &Service{Q: db}
	options, err := svc.Models(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// Solo auto + modelos realmente enrutables: groq sin key
	// usable no sale; el custom sale con su nombre visible.
	if len(options) != 5 || options[0].ID != "auto" || options[1].ID != "auto:api.numes.ai" || options[2].ID != "auto:tokenharbor" {
		t.Fatalf("options %+v", options)
	}
	if options[3].ID != "deepseek-v4-flash:free" || !options[3].Favorite || !options[3].HasKey {
		t.Fatalf("favorite option %+v", options[3])
	}
	if options[4].ID != "deepseek/deepseek-v4.1-flash:free" || options[4].Provider != "api.numes.ai" || !options[4].HasKey {
		t.Fatalf("custom option %+v", options[4])
	}
	// Contexto máximo para el selector: conocido viaja, NULL
	// queda 0 (desconocido, no se inventa).
	// Favicon del selector: custom por su origen (inicial si
	// aún no se descargó), oficial embebido, auto sin icono.
	if !strings.HasPrefix(options[4].IconURL, "/assets/provider-icons/") ||
		options[1].IconURL != options[4].IconURL ||
		options[3].IconURL != "/assets/platforms/tokenharbor" ||
		options[0].IconURL != "" {
		t.Fatalf("iconUrls auto=%q autoProvider=%q oficial=%q custom=%q",
			options[0].IconURL, options[1].IconURL, options[3].IconURL, options[4].IconURL)
	}
	if options[3].ContextWindow != 1048576 || options[4].ContextWindow != 0 {
		t.Fatalf("contextWindow %+v / %+v", options[3], options[4])
	}
}

func TestAutoTitle(t *testing.T) {
	long := strings.Repeat("palabra ", 10)
	got := AutoTitle([]Message{{Role: "user", Content: "\n  " + long + "\nsegunda línea"}})
	if len([]rune(got)) > 40 || !strings.HasSuffix(got, "…") {
		t.Fatalf("title %q", got)
	}
	if AutoTitle(nil) != "" {
		t.Fatal("empty title expected")
	}
}

func TestSendWithImageAndTextFileAttachments(t *testing.T) {
	db := testDB(t)
	// 1x1 transparent PNG.
	png := "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8Xw8AAwMCAO+ip1sAAAAASUVORK5CYII="
	var bodies []string
	svc := &Service{Q: db, Chat: func(_ context.Context, raw []byte) llmapi.Result {
		bodies = append(bodies, string(raw))
		return streamResult("data: {\"choices\":[{\"delta\":{\"content\":\"visto\"}}]}\n\ndata: [DONE]\n\n")
	}}
	var events []Event
	err := svc.Send(context.Background(), SendRequest{
		Model:   "auto",
		Content: "mira esto",
		Images:  []string{png},
		Files:   []TextFile{{Name: "notas.txt", Content: "contenido-secreto-123"}},
	}, func(ev Event) error { events = append(events, ev); return nil })
	if err != nil {
		t.Fatal(err)
	}
	if len(bodies) != 1 || !strings.Contains(bodies[0], `"type":"image_url"`) ||
		!strings.Contains(bodies[0], "data:image/png;base64,") ||
		!strings.Contains(bodies[0], "contenido-secreto-123") ||
		!strings.Contains(bodies[0], "notas.txt") {
		t.Fatalf("upstream body %s", bodies)
	}
	convID := events[0].ConversationID
	var rawJSON string
	if err := db.QueryRow("SELECT messages_json FROM playground_conversations WHERE id = ?", convID).Scan(&rawJSON); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rawJSON, `"images":["attachment:`) || strings.Contains(rawJSON, "base64") {
		t.Fatalf("transcript must hold the reference, not the data URI: %s", rawJSON)
	}
	var n int
	var mime string
	if err := db.QueryRow("SELECT COUNT(*), MAX(mime) FROM playground_attachments").Scan(&n, &mime); err != nil {
		t.Fatal(err)
	}
	if n != 1 || mime != "image/png" {
		t.Fatalf("attachments n=%d mime=%q", n, mime)
	}
	conv, err := svc.Get(context.Background(), convID)
	if err != nil || len(conv.Messages[0].Images) != 1 {
		t.Fatalf("reload: %+v err %v", conv, err)
	}
	sha := strings.TrimPrefix(conv.Messages[0].Images[0], "attachment:")
	gotMime, data, err := svc.Attachment(context.Background(), sha)
	if err != nil || gotMime != "image/png" || len(data) == 0 {
		t.Fatalf("attachment bytes mime=%q len=%d err=%v", gotMime, len(data), err)
	}
	// Second turn replays the stored image to the model.
	events = nil
	err = svc.Send(context.Background(), SendRequest{
		ConversationID: convID, Model: "auto", Content: "¿y ahora?",
	}, func(ev Event) error { events = append(events, ev); return nil })
	if err != nil {
		t.Fatal(err)
	}
	if len(bodies) != 2 || !strings.Contains(bodies[1], "data:image/png;base64,") {
		t.Fatalf("history must replay the image: %v", bodies)
	}
	// Deleting the conversation cleans the orphan attachment.
	if err := svc.Delete(context.Background(), convID); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT COUNT(*) FROM playground_attachments").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("orphan attachments left: %d", n)
	}
	// Bad image type is a clear error, not silence.
	err = svc.Send(context.Background(), SendRequest{
		Model: "auto", Content: "x",
		Images: []string{"data:application/pdf;base64,JVBERi0="},
	}, func(Event) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "PNG") {
		t.Fatalf("pdf image err %v", err)
	}
}
