package llmapi

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// Transición §48: keys/modelos custom de Numes/XKiro/Naga pasan
// a la plataforma oficial sin perder key cifrada, orden ni
// favoritos; duplicado oficial se fusiona; idempotente.
func TestEnsureOfficialProviders(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	stmts := []string{
		`CREATE TABLE api_keys (id INTEGER PRIMARY KEY, platform TEXT, label TEXT,
			encrypted_key TEXT, iv TEXT, auth_tag TEXT, enabled INTEGER DEFAULT 1,
			base_url TEXT, group_label TEXT)`,
		`CREATE TABLE models (id INTEGER PRIMARY KEY, platform TEXT, model_id TEXT,
			display_name TEXT, enabled INTEGER DEFAULT 1, key_id INTEGER,
			endpoint_scope TEXT DEFAULT '', UNIQUE(platform, model_id, endpoint_scope))`,
		`CREATE TABLE fallback_config (id INTEGER PRIMARY KEY, model_db_id INTEGER, priority INTEGER)`,
		`CREATE TABLE profile_models (id INTEGER PRIMARY KEY, profile_id INTEGER, model_db_id INTEGER, priority INTEGER)`,
		`CREATE TABLE requests (id INTEGER PRIMARY KEY, platform TEXT, key_id INTEGER, model_db_id INTEGER)`,
		`CREATE TABLE request_attempts (id INTEGER PRIMARY KEY, platform TEXT, model_id TEXT)`,
		`CREATE TABLE rate_limit_usage (id INTEGER PRIMARY KEY, platform TEXT, model_id TEXT,
			key_id INTEGER, kind TEXT, tokens INTEGER, created_at_ms INTEGER)`,
		`CREATE TABLE rate_limit_cooldowns (platform TEXT, model_id TEXT, key_id INTEGER,
			PRIMARY KEY(platform, model_id, key_id))`,
		`CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT)`,
		// Keys del dueño: numes x2, xkiro, naga, otro custom intacto.
		`INSERT INTO api_keys VALUES (1,'custom','Numes 1','enc1','iv1','tag1',1,'https://api.numes.ai/api/v1','Numes.ai')`,
		`INSERT INTO api_keys VALUES (2,'custom','Numes 2','enc2','iv2','tag2',1,'https://api.numes.ai/api/v1/','Numes.ai')`,
		`INSERT INTO api_keys VALUES (3,'custom','XKiro','enc3','iv3','tag3',1,'https://api.xkiro.com/v1','XKiro')`,
		`INSERT INTO api_keys VALUES (4,'custom','Naga','enc4','iv4','tag4',1,'https://api.naga.ac/v1','naga.ac')`,
		`INSERT INTO api_keys VALUES (5,'custom','Local','enc5','iv5','tag5',1,'http://127.0.0.1:8080/v1','Local')`,
		// Modelos importados + fila oficial ya sembrada de uno.
		`INSERT INTO models VALUES (10,'custom','deepseek/deepseek-v4.1-flash:free','DS Numes',1,1,'https://api.numes.ai/api/v1')`,
		`INSERT INTO models VALUES (11,'custom','qwen/qwen3.8-max:free','Qwen XKiro',1,3,'https://api.xkiro.com/v1')`,
		`INSERT INTO models VALUES (12,'xkiro','qwen/qwen3.8-max:free','Qwen sembrado',0,NULL,'')`,
		`INSERT INTO models VALUES (13,'custom','z-ai/glm-5.3:free','GLM Naga',1,4,'https://api.naga.ac/v1')`,
		`INSERT INTO models VALUES (14,'custom','local-model','Local',1,5,'http://127.0.0.1:8080/v1')`,
		`INSERT INTO fallback_config VALUES (1,10,5),(2,11,3),(3,13,7),(4,14,9)`,
		`INSERT INTO profile_models VALUES (1,1,11,3),(2,1,10,5)`,
		`INSERT INTO requests VALUES (1,'custom',3,11),(2,'custom',1,10)`,
		`INSERT INTO request_attempts VALUES (1,'custom','qwen/qwen3.8-max:free')`,
		`INSERT INTO rate_limit_usage VALUES (1,'custom','z-ai/glm-5.3:free',4,'request',10,1000)`,
		`INSERT INTO rate_limit_cooldowns VALUES ('custom','z-ai/glm-5.3:free',4)`,
		`INSERT INTO settings VALUES ('gollm_favorite_models','[11,10]')`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	ctx := context.Background()
	moved, err := EnsureOfficialProviders(ctx, db)
	if err != nil || moved != 4 {
		t.Fatalf("moved=%d err=%v, quiero 4", moved, err)
	}
	check := func(query string, want any) {
		t.Helper()
		var got any
		if err := db.QueryRow(query).Scan(&got); err != nil {
			t.Errorf("%s: %v", query, err)
			return
		}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%s = %v, quiero %v", query, got, want)
		}
	}
	check("SELECT platform FROM api_keys WHERE id=1", "numes")
	check("SELECT encrypted_key FROM api_keys WHERE id=1", "enc1")
	check("SELECT COUNT(*) FROM api_keys WHERE platform='custom'", int64(1))
	check("SELECT COUNT(*) FROM api_keys WHERE platform IN ('numes','xkiro','naga') AND base_url IS NULL AND group_label IS NULL", int64(4))
	check("SELECT platform FROM models WHERE id=10", "numes")
	check("SELECT COUNT(*) FROM models WHERE id=11", int64(0)) // fusionado en 12
	check("SELECT enabled FROM models WHERE id=12", int64(1))  // hereda enabled
	check("SELECT priority FROM fallback_config WHERE model_db_id=12", int64(3))
	check("SELECT priority FROM profile_models WHERE model_db_id=12", int64(3))
	check("SELECT model_db_id FROM requests WHERE id=1", int64(12))
	check("SELECT platform FROM requests WHERE id=1", "xkiro")
	check("SELECT platform FROM request_attempts WHERE id=1", "xkiro")
	check("SELECT platform FROM rate_limit_usage WHERE id=1", "naga")
	check("SELECT COUNT(*) FROM rate_limit_cooldowns", int64(0))
	check("SELECT platform FROM models WHERE id=14", "custom")
	var fav string
	if err := db.QueryRow("SELECT value FROM settings WHERE key='gollm_favorite_models'").Scan(&fav); err != nil || fav != "[12,10]" {
		t.Errorf("favoritos=%s err=%v, quiero [12,10]", fav, err)
	}
	// Idempotente.
	moved, err = EnsureOfficialProviders(ctx, db)
	if err != nil || moved != 0 {
		t.Fatalf("segunda pasada moved=%d err=%v", moved, err)
	}
}

// Cuota XKiro/Numes con mock: parseo, agotado y bloqueo.
func TestOfficialQuotaClients(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/usage", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer plain-key" {
			t.Errorf("auth=%q", r.Header.Get("Authorization"))
		}
		w.Write([]byte(`{"free_tokens":{"used_today":1000,"limit_per_day":1000,"remaining":0,"used_this_month":5000,"limit_per_month":30000,"remaining_this_month":25000}}`))
	})
	mux.HandleFunc("/api/v1/key", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"data":{"disabled":false,"limit":5,"limit_remaining":0,"limit_reset":"monthly","usage":5,"usage_daily":1,"usage_weekly":2,"usage_monthly":5,"billing_currency":"USD"}}`))
	})
	upstream := httptest.NewServer(mux)
	defer upstream.Close()
	svc := &Service{
		Decrypt:       func(string, string, string) (string, error) { return "plain-key", nil },
		XKiroUsageURL: upstream.URL + "/v1/usage",
		NumesKeyURL:   upstream.URL + "/api/v1/key",
	}
	key := Key{ID: 99, Platform: "xkiro"}
	usage, errText := svc.XKiroUsageFor(context.Background(), key)
	if errText != "" || !usage.FreeExhausted() {
		t.Fatalf("xkiro usage=%+v err=%q", usage, errText)
	}
	info, errText := svc.NumesKeyFor(context.Background(), Key{ID: 98, Platform: "numes"})
	if errText != "" {
		t.Fatal(errText)
	}
	if blocked, _ := info.Blocked("deepseek/deepseek-v4.1-flash"); !blocked {
		t.Error("ruta de pago con límite agotado debe bloquear")
	}
	if blocked, _ := info.Blocked("deepseek/deepseek-v4.1-flash:free"); blocked {
		t.Error(":free no debe bloquear por límite de gasto")
	}
	// Error de red = desconocido, no bloquea.
	svc.XKiroUsageURL = "http://127.0.0.1:1/v1/usage"
	if _, errText := svc.XKiroUsageFor(context.Background(), Key{ID: 97}); errText == "" {
		t.Error("esperaba error de red")
	}
}

// Estimación local Naga: cuenta hoy UTC y último minuto.
func TestNagaUsageEstimate(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Date(2026, 12, 19, 16, 0, 0, 0, time.UTC)
	stmts := []string{
		`CREATE TABLE api_keys (id INTEGER PRIMARY KEY, platform TEXT, enabled INTEGER)`,
		`CREATE TABLE rate_limit_usage (id INTEGER PRIMARY KEY, platform TEXT, kind TEXT, created_at_ms INTEGER)`,
		`INSERT INTO api_keys VALUES (1,'naga',1),(2,'naga',1),(3,'google',1)`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	for i, at := range []time.Time{
		now.Add(-30 * time.Second), now.Add(-2 * time.Hour),
		now.Add(-25 * time.Hour), // ayer, no cuenta
	} {
		if _, err := db.Exec("INSERT INTO rate_limit_usage VALUES (?,'naga','request',?)",
			i+1, at.UnixMilli()); err != nil {
			t.Fatal(err)
		}
	}
	est, err := NagaUsage(context.Background(), db, now)
	if err != nil {
		t.Fatal(err)
	}
	if est.Keys != 2 || est.UsedToday != 2 || est.UsedMinute != 1 ||
		est.LimitPerDay != 100 || est.LimitPerMinute != 10 {
		t.Fatalf("est=%+v", est)
	}
}

// Registro y signup de los tres oficiales.
func TestOfficialProvidersRegistered(t *testing.T) {
	for _, p := range []string{"numes", "xkiro", "naga"} {
		if _, ok := Platforms[p]; !ok {
			t.Errorf("%s no registrada", p)
		}
		found := false
		for _, name := range PlatformNames() {
			if name == p {
				found = true
			}
		}
		if !found {
			t.Errorf("%s no está en PlatformNames", p)
		}
		if SignupURL(p) == "" {
			t.Errorf("%s sin URL de registro", p)
		}
	}
	if !LikelyPaidRoute(Model{Platform: "numes", ModelID: "deepseek/x"}) ||
		LikelyPaidRoute(Model{Platform: "numes", ModelID: "deepseek/x:free"}) ||
		LikelyPaidRoute(Model{Platform: "xkiro", ModelID: "deepseek/x-free"}) ||
		!LikelyPaidRoute(Model{Platform: "naga", ModelID: "z-ai/glm"}) ||
		!LikelyPaidRoute(Model{Platform: "ollama", ModelID: "gpt-oss:120b"}) {
		t.Error("LikelyPaidRoute oficiales incorrecto")
	}
}
