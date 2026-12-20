package llmapi

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"

	_ "modernc.org/sqlite"
)

func TestDiscoveryRegistraSoloChatYHabilitaFree(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	defer db.Close()
	for _, stmt := range []string{
		`CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT)`,
		`CREATE TABLE api_keys (id INTEGER PRIMARY KEY, platform TEXT, label TEXT, encrypted_key TEXT, iv TEXT, auth_tag TEXT, base_url TEXT, status TEXT, enabled INTEGER)`,
		`CREATE TABLE models (id INTEGER PRIMARY KEY, platform TEXT, model_id TEXT, display_name TEXT, intelligence_rank INTEGER, speed_rank INTEGER, size_label TEXT, context_window INTEGER, enabled INTEGER, supports_vision INTEGER, key_id INTEGER, supports_tools INTEGER, source TEXT, endpoint_scope TEXT)`,
		`CREATE TABLE fallback_config (id INTEGER PRIMARY KEY, model_db_id INTEGER, priority INTEGER, enabled INTEGER, disabled_by_retirement INTEGER DEFAULT 0)`,
		`CREATE TABLE profiles (id INTEGER PRIMARY KEY, auto_include_new_models INTEGER, include_keywords TEXT, exclude_keywords TEXT)`,
		`CREATE TABLE profile_models (id INTEGER PRIMARY KEY, profile_id INTEGER, model_db_id INTEGER, priority INTEGER, enabled INTEGER, disabled_by_retirement INTEGER DEFAULT 0)`,
		`CREATE TABLE catalog_model_tombstones (kind TEXT, platform TEXT, model_id TEXT, PRIMARY KEY(kind, platform, model_id))`,
		`INSERT INTO profiles VALUES (1,1,'','')`,
		`INSERT INTO settings VALUES ('gollm_discovery_platforms','custom')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[
			{"id":"modelo-bueno:free","context_length":128000},
			{"id":"modelo-pago","context_length":64000},
			{"id":"whisper-large-v3"},
			{"id":"modelo-tombstone:free"}
		]}`))
	}))
	defer srv.Close()
	_, _ = db.Exec(`INSERT INTO api_keys VALUES (1,'custom','relay','enc','','',?,'healthy',1)`, srv.URL+"/v1")
	_, _ = db.Exec(`INSERT INTO catalog_model_tombstones VALUES ('chat','custom','modelo-tombstone:free')`)
	svc := &Service{Decrypt: func(string, string, string) (string, error) { return "plain", nil }}
	res := RunDiscoveryPass(context.Background(), db, svc)
	if res.Registered != 2 || res.Enabled != 1 {
		t.Fatalf("resultado %+v, want registered=2 enabled=1", res)
	}
	var enabled int
	_ = db.QueryRow(`SELECT enabled FROM models WHERE model_id='modelo-bueno:free'`).Scan(&enabled)
	if enabled != 1 {
		t.Fatal("free debe habilitarse")
	}
	_ = db.QueryRow(`SELECT enabled FROM models WHERE model_id='modelo-pago'`).Scan(&enabled)
	if enabled != 0 {
		t.Fatal("pago queda deshabilitado para revisión")
	}
	var fb int
	_ = db.QueryRow(`SELECT COUNT(*) FROM fallback_config`).Scan(&fb)
	if fb != 1 {
		t.Fatalf("fallback rows=%d, want 1", fb)
	}
	// Segunda pasada: idempotente.
	res = RunDiscoveryPass(context.Background(), db, svc)
	if res.Registered != 0 {
		t.Fatalf("segunda pasada registró %d", res.Registered)
	}
}
