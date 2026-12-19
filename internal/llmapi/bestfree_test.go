package llmapi

import (
	"context"
	"database/sql"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func i64p(v int64) *int64 { return &v }

func TestOrderBestFreeFirst(t *testing.T) {
	weak := Model{DBID: 1, Platform: "google", ModelID: "gemini-2.5-flash-lite",
		IntelligenceRank: 26, SizeLabel: "Medium", ContextWindow: 1048576,
		RPMLimit: i64p(15), RPDLimit: i64p(20), TPMLimit: i64p(250000)}
	strong := Model{DBID: 2, Platform: "google", ModelID: "gemini-3.5-flash",
		IntelligenceRank: 3, SizeLabel: "Frontier", ContextWindow: 1048576,
		RPMLimit: i64p(10), RPDLimit: i64p(20), TPMLimit: i64p(250000)}
	paid := Model{DBID: 3, Platform: "tokenharbor", ModelID: "deepseek-v4.1-flash",
		IntelligenceRank: 1, SizeLabel: "Frontier", ContextWindow: 1048576}
	free := Model{DBID: 4, Platform: "tokenharbor", ModelID: "deepseek-v4.1-flash:free",
		IntelligenceRank: 18, ContextWindow: 1048576, RPMLimit: i64p(60)}

	// Orden manual débil primero: el fuerte free debe ganar y la
	// ruta de pago quedar última aunque su rank sea el mejor.
	got := OrderBestFreeFirst([]Model{weak, paid, free, strong}, nil, nil, nil)
	if got[0].DBID != 2 {
		t.Fatalf("primero = %d (%s), quiero el Frontier free", got[0].DBID, got[0].ModelID)
	}
	if got[len(got)-1].DBID != 3 {
		t.Fatalf("último = %d, quiero la ruta de pago", got[len(got)-1].DBID)
	}
	// Favorito del dueño manda sobre la puntuación.
	got = OrderBestFreeFirst([]Model{weak, strong}, []int64{1}, nil, nil)
	if got[0].DBID != 1 {
		t.Fatalf("favorito no va primero: %d", got[0].DBID)
	}
	// Penalización viva fuerte demota al fuerte tras el débil sano.
	got = OrderBestFreeFirst([]Model{strong, weak}, nil, nil,
		func(id int64) float64 {
			if id == 2 {
				return 10
			}
			return 0
		})
	if got[0].DBID != 1 {
		t.Fatalf("penalizado sigue primero: %d", got[0].DBID)
	}
}

// Importados custom sin rank útil (ir=50, tier Custom): la
// estimación por nombre pone un Max por delante de un Flash y
// de un modelo pequeño, y los no-chat (embed/tts) al final
// aunque traigan contexto grande.
func TestOrderBestFreeFirstCustomEstimado(t *testing.T) {
	max := Model{DBID: 1, Platform: "custom", ModelID: "qwen/qwen3.8-max:free",
		IntelligenceRank: 50, SpeedRank: 5, SizeLabel: "Custom", ContextWindow: 1000000}
	flash := Model{DBID: 2, Platform: "custom", ModelID: "qwen/qwen3.5-flash:free",
		IntelligenceRank: 50, SpeedRank: 5, SizeLabel: "Custom", ContextWindow: 1000000}
	small := Model{DBID: 3, Platform: "custom", ModelID: "liquid/lfm-3-1.7b:free",
		IntelligenceRank: 50, SpeedRank: 5, SizeLabel: "Custom"}
	embed := Model{DBID: 4, Platform: "custom", ModelID: "nvidia/nemotron-3.5-embed-8b:free",
		IntelligenceRank: 50, SpeedRank: 5, SizeLabel: "Custom", ContextWindow: 1048576}
	tts := Model{DBID: 5, Platform: "custom", ModelID: "google/gemini-3.8-flash-tts:free",
		IntelligenceRank: 50, SpeedRank: 5, SizeLabel: "Custom", ContextWindow: 1048576}
	got := OrderBestFreeFirst([]Model{embed, small, tts, flash, max}, nil, nil, nil)
	want := []int64{1, 2, 3}
	for i, id := range want {
		if got[i].DBID != id {
			t.Fatalf("posición %d = %d (%s), quiero %d; orden %v", i, got[i].DBID, got[i].ModelID, id, got)
		}
	}
	if !LikelyNonChatRoute(got[3]) || !LikelyNonChatRoute(got[4]) {
		t.Fatalf("no-chat no quedaron al final: %v", got)
	}
}

// El recorrido en vivo respeta la prioridad guardada (la que
// edita Orden auto): un movimiento manual manda sobre la
// puntuación; favoritos primero, pago/no-chat al final y la
// penalización viva demota posiciones.
func TestOrderAutoChainRespetaPrioridadGuardada(t *testing.T) {
	weak := Model{DBID: 1, Platform: "google", ModelID: "debil",
		IntelligenceRank: 26, SizeLabel: "Medium", ContextWindow: 1048576}
	strong := Model{DBID: 2, Platform: "google", ModelID: "fuerte",
		IntelligenceRank: 3, SizeLabel: "Frontier", ContextWindow: 1048576}
	paid := Model{DBID: 3, Platform: "tokenharbor", ModelID: "de-pago",
		IntelligenceRank: 1, SizeLabel: "Frontier", ContextWindow: 1048576}
	embed := Model{DBID: 4, Platform: "custom", ModelID: "x-embed-8b:free",
		IntelligenceRank: 50, SizeLabel: "Custom"}
	// El dueño subió el débil a mano: auto lo recorre primero.
	got := OrderAutoChain([]Model{weak, strong, paid, embed}, nil, nil)
	if got[0].DBID != 1 || got[1].DBID != 2 || got[2].DBID != 3 || got[3].DBID != 4 {
		t.Fatalf("orden guardado no respetado: %v", got)
	}
	// Favorito manda; penalización fuerte demota al primero.
	got = OrderAutoChain([]Model{weak, strong}, []int64{2}, nil)
	if got[0].DBID != 2 {
		t.Fatalf("favorito no va primero: %v", got)
	}
	got = OrderAutoChain([]Model{weak, strong}, nil,
		func(id int64) float64 {
			if id == 1 {
				return 10
			}
			return 0
		})
	if got[0].DBID != 2 {
		t.Fatalf("penalizado sigue primero: %v", got)
	}
}

// ReorderAutoChains reescribe fallback y perfiles 1..N de
// mejor a peor, activos primero, sin tocar enabled ni
// membresía (custom importado incluido).
func TestReorderAutoChains(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	stmts := []string{
		`CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT)`,
		`CREATE TABLE requests (model_db_id INTEGER, status TEXT, latency_ms INTEGER, created_at TEXT)`,
		`CREATE TABLE models (id INTEGER PRIMARY KEY, platform TEXT, model_id TEXT,
			display_name TEXT, intelligence_rank INTEGER, speed_rank INTEGER,
			size_label TEXT DEFAULT '', rpm_limit INTEGER, rpd_limit INTEGER,
			tpm_limit INTEGER, tpd_limit INTEGER, monthly_token_budget TEXT DEFAULT '',
			context_window INTEGER, enabled INTEGER DEFAULT 1,
			supports_vision INTEGER DEFAULT 0, key_id INTEGER, supports_tools INTEGER DEFAULT 0)`,
		`CREATE TABLE fallback_config (id INTEGER PRIMARY KEY, model_db_id INTEGER, priority INTEGER, enabled INTEGER DEFAULT 1)`,
		`CREATE TABLE profiles (id INTEGER PRIMARY KEY, name TEXT)`,
		`CREATE TABLE profile_models (id INTEGER PRIMARY KEY, profile_id INTEGER, model_db_id INTEGER, priority INTEGER, enabled INTEGER DEFAULT 1)`,
		`INSERT INTO profiles VALUES (1,'Default')`,
		// débil primero en la cadena guardada, fuerte después,
		// custom max, embed y un Frontier deshabilitado.
		`INSERT INTO models (id,platform,model_id,display_name,intelligence_rank,speed_rank,size_label,context_window,enabled) VALUES
			(1,'google','debil','Débil',26,3,'Medium',1048576,1),
			(2,'google','fuerte','Fuerte',3,5,'Frontier',1048576,1),
			(3,'custom','qwen/qwen3.8-max:free','Qwen Max',50,5,'Custom',1000000,1),
			(4,'custom','x-embed-8b:free','Embed',50,5,'Custom',1048576,1),
			(5,'google','muerto','Muerto',1,8,'Frontier',1048576,0)`,
		`INSERT INTO fallback_config (id,model_db_id,priority,enabled) VALUES
			(1,1,10,1),(2,2,20,1),(3,3,30,1),(4,4,40,1),(5,5,5,1)`,
		`INSERT INTO profile_models (id,profile_id,model_db_id,priority,enabled) VALUES
			(1,1,1,10,1),(2,1,2,20,1),(3,1,3,30,1)`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	result, err := ReorderAutoChains(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	if result.Fallback != 5 || result.Profiles != 1 || len(result.Top) == 0 {
		t.Fatalf("resultado %+v", result)
	}
	order := func(table string) []int64 {
		rows, err := db.Query("SELECT model_db_id FROM " + table + " ORDER BY priority ASC")
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var ids []int64
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			ids = append(ids, id)
		}
		return ids
	}
	fb := order("fallback_config")
	// Activos de chat primero (fuerte/max en algún orden por
	// puntuación, débil tras ellos), embed y deshabilitado al
	// final; el deshabilitado no se reactiva.
	if fb[2] != 1 || fb[3] != 4 || fb[4] != 5 {
		t.Fatalf("fallback reordenado = %v, quiero [fuerte/max débil embed muerto]", fb)
	}
	if !((fb[0] == 2 && fb[1] == 3) || (fb[0] == 3 && fb[1] == 2)) {
		t.Fatalf("top fallback = %v", fb)
	}
	pm := order("profile_models")
	if pm[2] != 1 {
		t.Fatalf("perfil reordenado = %v", pm)
	}
	var enabled int
	if err := db.QueryRow("SELECT enabled FROM models WHERE id=5").Scan(&enabled); err != nil || enabled != 0 {
		t.Fatalf("deshabilitado reactivado: %d %v", enabled, err)
	}
	var prio int
	if err := db.QueryRow("SELECT priority FROM fallback_config WHERE model_db_id=5").Scan(&prio); err != nil || prio != 5 {
		t.Fatalf("prioridad final = %d %v, quiero 5 (1..N)", prio, err)
	}
}

func TestGoogleUsageEstimate(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	stmts := []string{
		`CREATE TABLE api_keys (id INTEGER PRIMARY KEY, platform TEXT, enabled INTEGER)`,
		`CREATE TABLE models (id INTEGER PRIMARY KEY, platform TEXT, model_id TEXT,
			display_name TEXT, enabled INTEGER, intelligence_rank INTEGER,
			rpd_limit INTEGER, tpm_limit INTEGER, rpm_limit INTEGER)`,
		`CREATE TABLE rate_limit_usage (id INTEGER PRIMARY KEY, platform TEXT,
			model_id TEXT, key_id INTEGER, kind TEXT, tokens INTEGER, created_at_ms INTEGER)`,
		`INSERT INTO api_keys VALUES (1,'google',1),(2,'tokenharbor',1)`,
		`INSERT INTO models VALUES (1,'google','gemini-3.5-flash','Gemini 3.5 Flash',1,3,20,250000,10)`,
		`INSERT INTO models VALUES (2,'google','gemma-4-31b-it','Gemma 4 31B IT',1,19,1000,250000,15)`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 12, 19, 20, 0, 0, 0, time.UTC)
	dayStart := pacificMidnight(now)
	// 5 peticiones hoy de Flash, 1 de ayer (fuera de ventana).
	for i := 0; i < 5; i++ {
		if _, err := db.Exec(`INSERT INTO rate_limit_usage
			(platform,model_id,key_id,kind,tokens,created_at_ms)
			VALUES ('google','gemini-3.5-flash',1,'request',0,?)`,
			dayStart.Add(time.Hour).UnixMilli()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO rate_limit_usage
		(platform,model_id,key_id,kind,tokens,created_at_ms)
		VALUES ('google','gemini-3.5-flash',1,'request',0,?)`,
		dayStart.Add(-time.Hour).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	est, err := GoogleUsage(context.Background(), db, now)
	if err != nil {
		t.Fatal(err)
	}
	if est.Keys != 1 || est.UsedRequests != 5 || est.LimitRequests != 1020 {
		t.Fatalf("estimación = %+v", est)
	}
	if len(est.Models) != 2 || est.Models[0].ModelID != "gemini-3.5-flash" {
		t.Fatalf("modelos = %+v", est.Models)
	}
	if left := est.Models[0].RemainingRequests(); left == nil || *left != 15 {
		t.Fatalf("quedan = %v, quiero 15", left)
	}
	if !est.ResetAt.After(now) {
		t.Fatalf("reinicio %v no es futuro", est.ResetAt)
	}
}

func TestEnsureGoogleModels(t *testing.T) {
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
		`INSERT INTO models (platform,model_id,display_name,intelligence_rank,speed_rank,enabled)
			VALUES ('google','gemini-2.5-flash-lite','Gemini 2.5 Flash-Lite',26,3,1)`,
		`INSERT INTO models (platform,model_id,display_name,intelligence_rank,speed_rank,enabled)
			VALUES ('google','gemini-3.5-flash','Gemini 3.5 Flash',3,5,1)`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	inserted, err := EnsureGoogleModels(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if inserted == 0 {
		t.Fatal("no insertó vigentes")
	}
	// Idempotente.
	again, err := EnsureGoogleModels(ctx, db)
	if err != nil || again != 0 {
		t.Fatalf("segunda pasada insertó %d, err %v", again, err)
	}
	var enabled int
	if err := db.QueryRow(
		"SELECT enabled FROM models WHERE platform='google' AND model_id='gemini-2.5-flash-lite'").
		Scan(&enabled); err != nil || enabled != 0 {
		t.Fatalf("2.5-flash-lite enabled=%d err=%v, quiero deshabilitado", enabled, err)
	}
	var ctxWin int64
	if err := db.QueryRow(
		"SELECT context_window FROM models WHERE platform='google' AND model_id='gemini-3.5-flash-lite' AND enabled=1").
		Scan(&ctxWin); err != nil || ctxWin != 1048576 {
		t.Fatalf("3.5-flash-lite contexto=%d err=%v", ctxWin, err)
	}
	var deadEnabled int
	if err := db.QueryRow(
		"SELECT COUNT(*) FROM models WHERE platform='google' AND enabled=1 AND model_id LIKE 'gemini-2.5%'").
		Scan(&deadEnabled); err != nil || deadEnabled != 0 {
		t.Fatalf("muertos habilitados=%d err=%v", deadEnabled, err)
	}
}
