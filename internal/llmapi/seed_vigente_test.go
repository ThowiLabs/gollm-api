package llmapi

import (
	"context"
	"database/sql"
	"testing"

	_ "modernc.org/sqlite"
)

// §54: muertos/no-chat deshabilitados sin borrar, Groq vigente
// sembrado con visión, idempotente.
func TestEnsureCatalogoVigente(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	stmts := []string{
		`CREATE TABLE models (id INTEGER PRIMARY KEY AUTOINCREMENT, platform TEXT, model_id TEXT,
			display_name TEXT, intelligence_rank INTEGER, speed_rank INTEGER, size_label TEXT DEFAULT '',
			rpm_limit INTEGER, rpd_limit INTEGER, tpm_limit INTEGER, tpd_limit INTEGER,
			monthly_token_budget TEXT DEFAULT '', context_window INTEGER, enabled INTEGER DEFAULT 1,
			supports_vision INTEGER DEFAULT 0, key_id INTEGER, supports_tools INTEGER DEFAULT 0,
			source TEXT DEFAULT 'catalog', endpoint_scope TEXT DEFAULT '',
			UNIQUE(platform, model_id, endpoint_scope))`,
		`CREATE TABLE fallback_config (id INTEGER PRIMARY KEY AUTOINCREMENT,
			model_db_id INTEGER, priority INTEGER, enabled INTEGER DEFAULT 1, disabled_by_retirement INTEGER DEFAULT 0)`,
		`CREATE TABLE profiles (id INTEGER PRIMARY KEY, name TEXT, auto_include_new_models INTEGER DEFAULT 0, include_keywords TEXT, exclude_keywords TEXT)`,
		`CREATE TABLE profile_models (id INTEGER PRIMARY KEY AUTOINCREMENT,
			profile_id INTEGER, model_db_id INTEGER, priority INTEGER, enabled INTEGER DEFAULT 1, disabled_by_retirement INTEGER DEFAULT 0)`,
		`INSERT INTO profiles (id,name,auto_include_new_models) VALUES (1,'Default',1)`,
		`INSERT INTO models (platform,model_id,display_name,enabled) VALUES
			('groq','meta-llama/llama-4-scout-17b-16e-instruct','Llama 4 Scout',1),
			('naga','google/gemini-3.8-flash-lite-tts:free','TTS',1),
			('xkiro','deepseek/deepseek-v4.1-flash-free','DeepSeek',1),
			('tokenharbor','deepseek-v4.1-flash:free','DeepSeek TH',1)`,
		`INSERT INTO fallback_config (model_db_id,priority,enabled) SELECT id,id,1 FROM models`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	inserted, err := EnsureCatalogoVigente(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if inserted != len(GroqCurrentModels) {
		t.Fatalf("insertó %d, quiero %d", inserted, len(GroqCurrentModels))
	}
	again, err := EnsureCatalogoVigente(ctx, db)
	if err != nil || again != 0 {
		t.Fatalf("segunda pasada insertó %d, err %v", again, err)
	}
	for _, dead := range []string{
		"meta-llama/llama-4-scout-17b-16e-instruct",
		"google/gemini-3.8-flash-lite-tts:free",
		"deepseek/deepseek-v4.1-flash-free",
	} {
		var enabled, fenabled int
		err := db.QueryRow(`SELECT m.enabled, f.enabled FROM models m
			JOIN fallback_config f ON f.model_db_id = m.id WHERE m.model_id = ?`, dead).
			Scan(&enabled, &fenabled)
		if err != nil || enabled != 0 || fenabled != 0 {
			t.Fatalf("%s enabled=%d fallback=%d err=%v, quiero 0/0 sin borrar", dead, enabled, fenabled, err)
		}
	}
	var thEnabled, vision int
	var ctxWin int64
	if err := db.QueryRow("SELECT enabled FROM models WHERE platform='tokenharbor'").Scan(&thEnabled); err != nil || thEnabled != 1 {
		t.Fatalf("tokenharbor vivo deshabilitado: %d %v", thEnabled, err)
	}
	if err := db.QueryRow(`SELECT supports_vision, context_window FROM models
		WHERE platform='groq' AND model_id='qwen/qwen3.8-27b'`).Scan(&vision, &ctxWin); err != nil || vision != 1 || ctxWin != 131072 {
		t.Fatalf("groq visión=%d ctx=%d err=%v", vision, ctxWin, err)
	}
}

func TestIsModelNoAccess(t *testing.T) {
	yes := []struct {
		status int
		msg    string
	}{
		{404, "The 'google/gemini-3.8-flash-lite-tts:free' model was not found. Make sure you are using the correct endpoint and model name."},
		{404, "The model `meta-llama/llama-4-scout-17b-16e-instruct` does not exist or you do not have access to it."},
		{403, "You do not have access to this model"},
		{403, "requires special access"},
		{404, "This model models/gemini-2.5-flash-lite is no longer available to new users"},
	}
	for _, c := range yes {
		if !isModelNoAccess(c.status, c.msg) {
			t.Errorf("%d %q debería descartar", c.status, c.msg)
		}
	}
	no := []struct {
		status int
		msg    string
	}{
		{404, "No endpoints found that support image input"},
		{401, "Invalid API key"},
		{403, "Invalid API key provided"},
		{429, "rate limit exceeded"},
		{503, "overloaded"},
		{400, "model not found in request"},
	}
	for _, c := range no {
		if isModelNoAccess(c.status, c.msg) {
			t.Errorf("%d %q NO debería descartar", c.status, c.msg)
		}
	}
}

func TestModeloNoChat(t *testing.T) {
	for _, id := range []string{
		"google/gemini-3.8-flash-lite-tts:free", "fish-audio/s3-pro:free",
		"nvidia/nemotron-3.5-embed-1b:free", "nvidia/nemotron-3.5-rerank-8b:free",
		"whisper-large-v3", "openai/gpt-oss-safeguard-20b",
	} {
		if ModeloNoChat(id) == "" {
			t.Errorf("%s debería ser no-chat", id)
		}
	}
	for _, id := range []string{"qwen/qwen3.8-27b", "deepseek-v4.1-flash:free", "gemini-3.8-flash"} {
		if ModeloNoChat(id) != "" {
			t.Errorf("%s debería ser chat", id)
		}
	}
}
