package analytics_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"

	"app/internal/analytics"
)

func TestLoadLogsYExtra(t *testing.T) {
	db, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "logs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	stmts := []string{
		`CREATE TABLE server_logs (id INTEGER PRIMARY KEY, level TEXT, source TEXT,
			provider TEXT, model TEXT, event TEXT, request_id TEXT, message TEXT,
			created_at_ms INTEGER)`,
		`CREATE TABLE api_keys (id INTEGER PRIMARY KEY, platform TEXT, label TEXT)`,
		`CREATE TABLE requests (id INTEGER PRIMARY KEY, platform TEXT, model_id TEXT,
			key_id INTEGER, status TEXT, input_tokens INTEGER, output_tokens INTEGER,
			latency_ms INTEGER, ttfb_ms INTEGER, error TEXT, request_type TEXT,
			created_at TEXT DEFAULT (datetime('now')))`,
		`INSERT INTO api_keys VALUES (1,'groq','principal')`,
		`INSERT INTO server_logs VALUES (1,'error','gateway','groq','m1','attempt_error','','[cuota] sin saldo',1000)`,
		`INSERT INTO server_logs VALUES (2,'info','discovery','','','discovery_pass','','registrados=2',2000)`,
		`INSERT INTO server_logs VALUES (3,'error','gateway','naga','m2','attempt_error','','[saturado] espera',3000)`,
		`INSERT INTO requests (platform,model_id,key_id,status,input_tokens,output_tokens,latency_ms,ttfb_ms,request_type)
			VALUES ('groq','m1',1,'success',10,5,100,40,'chat')`,
		`INSERT INTO requests (platform,model_id,key_id,status,input_tokens,output_tokens,latency_ms,ttfb_ms,error,request_type)
			VALUES ('groq','m1',1,'error',0,0,300,0,'[cuota] sin saldo','chat')`,
	}
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	page, err := analytics.LoadLogs(context.Background(), db,
		analytics.LogFilter{Level: "error", Page: 1, PerPage: 1})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 2 || page.Pages != 2 || len(page.Entries) != 1 || page.Entries[0].Provider != "naga" {
		t.Fatalf("logs %+v", page)
	}
	extra, err := analytics.LoadExtra(context.Background(), db, 7)
	if err != nil {
		t.Fatal(err)
	}
	if len(extra.ByKey) != 1 || extra.ByKey[0].Name != "principal" || extra.ByKey[0].Requests != 2 {
		t.Fatalf("byKey %+v", extra.ByKey)
	}
	if len(extra.ErrorClasses) != 1 || extra.ErrorClasses[0].Name != "cuota" {
		t.Fatalf("clases %+v", extra.ErrorClasses)
	}
	if extra.P50Latency != 100 || extra.P99Latency != 300 || extra.P95TTFB != 40 {
		t.Fatalf("percentiles p50=%v p99=%v ttfb=%v", extra.P50Latency, extra.P99Latency, extra.P95TTFB)
	}
	if extra.InputTokens != 10 || extra.OutputTokens != 5 {
		t.Fatalf("tokens %d/%d", extra.InputTokens, extra.OutputTokens)
	}
}
