package llmapi

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func probeTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	stmts := []string{
		`CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT)`,
		`CREATE TABLE api_keys (id INTEGER PRIMARY KEY, platform TEXT, label TEXT, encrypted_key TEXT, iv TEXT, auth_tag TEXT, base_url TEXT, status TEXT, enabled INTEGER)`,
		`CREATE TABLE rate_limit_cooldowns (platform TEXT, model_id TEXT, key_id INTEGER, expires_at_ms INTEGER, source TEXT, set_at_ms INTEGER, PRIMARY KEY(platform, model_id, key_id))`,
		`CREATE TABLE models (id INTEGER PRIMARY KEY, platform TEXT, model_id TEXT, enabled INTEGER)`,
		`CREATE TABLE fallback_config (id INTEGER PRIMARY KEY, model_db_id INTEGER, enabled INTEGER, disabled_by_retirement INTEGER DEFAULT 0)`,
		`CREATE TABLE profile_models (id INTEGER PRIMARY KEY, model_db_id INTEGER, enabled INTEGER, disabled_by_retirement INTEGER DEFAULT 0)`,
		`CREATE TABLE catalog_model_tombstones (kind TEXT, platform TEXT, model_id TEXT, source TEXT, reason TEXT, PRIMARY KEY(kind, platform, model_id))`,
	}
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

func TestCooldownProbeLevantaSoloHeuristicos(t *testing.T) {
	resetCooldownProbeState()
	db := probeTestDB(t)
	defer db.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"m1"}]}`))
	}))
	defer srv.Close()
	now := time.Now()
	_, _ = db.Exec(`INSERT INTO api_keys VALUES (1,'groq','k','enc','','',?,'healthy',1)`, srv.URL+"/v1")
	// Heurístico con mitad servida: elegible. Credit: intocable.
	_, _ = db.Exec(`INSERT INTO rate_limit_cooldowns VALUES ('groq','m1',1,?,'heuristic',?)`,
		now.Add(10*time.Minute).UnixMilli(), now.Add(-10*time.Minute).UnixMilli())
	_, _ = db.Exec(`INSERT INTO rate_limit_cooldowns VALUES ('groq','m2',1,?,'credit',?)`,
		now.Add(10*time.Minute).UnixMilli(), now.Add(-10*time.Minute).UnixMilli())
	// Heurístico recién puesto: aún no elegible por sí solo, pero la
	// key sana levanta todos sus heurísticos.
	_, _ = db.Exec(`INSERT INTO rate_limit_cooldowns VALUES ('groq','m3',1,?,'heuristic',?)`,
		now.Add(60*time.Minute).UnixMilli(), now.UnixMilli())
	svc := &Service{Decrypt: func(string, string, string) (string, error) { return "plain", nil }}
	probed, cleared := RunCooldownProbePass(context.Background(), db, svc, now)
	if probed != 1 || cleared != 2 {
		t.Fatalf("probed=%d cleared=%d, want 1/2", probed, cleared)
	}
	var left int
	_ = db.QueryRow(`SELECT COUNT(*) FROM rate_limit_cooldowns`).Scan(&left)
	if left != 1 {
		t.Fatalf("quedan %d cooldowns, want 1 (credit)", left)
	}
}

func TestRetirementSignalCorroboracion(t *testing.T) {
	resetRetirementObservations()
	now := time.Now()
	if retirementSignal(410, "gone") != "definitive" {
		t.Fatal("410 debe ser definitivo")
	}
	if noteRetirementSignal("groq", "m", 404, "model no longer available", now) {
		t.Fatal("probable sin corroborar no retira")
	}
	if !noteRetirementSignal("groq", "m", 404, "model no longer available", now.Add(time.Minute)) {
		t.Fatal("probable corroborado retira")
	}
	if retirementSignal(500, "no longer available") != "" {
		t.Fatal("5xx no es señal de retiro")
	}
}

func TestRetirementReviewRehabilitaSiVuelve(t *testing.T) {
	db := probeTestDB(t)
	defer db.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"m-vuelve"},{"id":"otro"}]}`))
	}))
	defer srv.Close()
	_, _ = db.Exec(`INSERT INTO api_keys VALUES (1,'groq','k','enc','','',?,'healthy',1)`, srv.URL+"/v1")
	_, _ = db.Exec(`INSERT INTO models VALUES (7,'groq','m-vuelve',0)`)
	_, _ = db.Exec(`INSERT INTO models VALUES (8,'groq','m-muerto',0)`)
	_, _ = db.Exec(`INSERT INTO fallback_config VALUES (1,7,0,1)`)
	_, _ = db.Exec(`INSERT INTO profile_models VALUES (1,7,0,1)`)
	_, _ = db.Exec(`INSERT INTO settings VALUES (?,?)`, SinAccesoSetting,
		`{"groq/m-vuelve":{"reason":"404","at":"2026-01-01T00:00:00Z"},"groq/m-muerto":{"reason":"404","at":"2026-01-01T00:00:00Z"}}`)
	svc := &Service{Decrypt: func(string, string, string) (string, error) { return "plain", nil }}
	if revived := RunRetirementReview(context.Background(), db, svc, time.Now()); revived != 1 {
		t.Fatalf("revived=%d, want 1", revived)
	}
	var enabled int
	_ = db.QueryRow(`SELECT enabled FROM models WHERE id=7`).Scan(&enabled)
	if enabled != 1 {
		t.Fatal("m-vuelve debe rehabilitarse")
	}
	_ = db.QueryRow(`SELECT enabled FROM models WHERE id=8`).Scan(&enabled)
	if enabled != 0 {
		t.Fatal("m-muerto sigue retirado")
	}
	var raw string
	_ = db.QueryRow(`SELECT value FROM settings WHERE key=?`, SinAccesoSetting).Scan(&raw)
	marks := ParseSinAcceso(raw)
	if len(marks) != 1 {
		t.Fatalf("marcas restantes %v", marks)
	}
}
