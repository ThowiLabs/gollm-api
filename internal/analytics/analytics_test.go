package analytics_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"app/internal/analytics"
)

func TestLoadAggregates(t *testing.T) {
	db, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "req.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE requests (
		id INTEGER PRIMARY KEY AUTOINCREMENT, platform TEXT NOT NULL,
		model_id TEXT NOT NULL, key_id INTEGER, status TEXT NOT NULL,
		input_tokens INTEGER NOT NULL DEFAULT 0,
		output_tokens INTEGER NOT NULL DEFAULT 0,
		latency_ms INTEGER NOT NULL DEFAULT 0, error TEXT,
		created_at TEXT NOT NULL DEFAULT (datetime('now')),
		served_model TEXT)`); err != nil {
		t.Fatal(err)
	}
	seed := []struct {
		platform, model, status string
		in, out, latency        int
		ageDays                 int
		errText                 string
	}{
		{"tokenharbor", "mimo:free", "success", 10, 5, 100, 0, ""},
		{"tokenharbor", "mimo:free", "success", 20, 5, 300, 0, ""},
		{"tokenharbor", "deepseek:free", "error", 0, 0, 50, 1, "boom"},
		{"groq", "llama", "success", 7, 3, 200, 2, ""},
		{"groq", "llama", "success", 7, 3, 200, 20, ""}, // outside 7d
	}
	for _, s := range seed {
		if _, err := db.Exec(`INSERT INTO requests
			(platform, model_id, status, input_tokens, output_tokens, latency_ms, error, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, datetime('now', ?))`,
			s.platform, s.model, s.status, s.in, s.out, s.latency, s.errText,
			"-"+itoa(s.ageDays)+" days"); err != nil {
			t.Fatal(err)
		}
	}
	rep, err := analytics.Load(context.Background(), db, 7, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Requests != 4 || rep.Success != 3 || rep.Tokens != 50 {
		t.Fatalf("totals req=%d ok=%d tok=%d, want 4/3/50", rep.Requests, rep.Success, rep.Tokens)
	}
	if len(rep.Daily) != 7 {
		t.Fatalf("daily buckets %d, want 7", len(rep.Daily))
	}
	if rep.Daily[6].Requests != 2 || rep.Daily[5].Requests != 1 {
		t.Fatalf("daily today=%d yesterday=%d, want 2/1", rep.Daily[6].Requests, rep.Daily[5].Requests)
	}
	if len(rep.ByPlatform) != 2 || rep.ByPlatform[0].Name != "tokenharbor" || rep.ByPlatform[0].Requests != 3 {
		t.Fatalf("by platform %+v", rep.ByPlatform)
	}
	if len(rep.TopModels) == 0 || rep.TopModels[0].Name != "mimo:free" {
		t.Fatalf("top models %+v", rep.TopModels)
	}
	if len(rep.RecentError) != 1 || rep.RecentError[0].Error != "boom" {
		t.Fatalf("recent errors %+v", rep.RecentError)
	}
	if rep.P95Latency != 300 {
		t.Fatalf("p95 %v, want 300", rep.P95Latency)
	}
	rep30, err := analytics.Load(context.Background(), db, 30, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if rep30.Requests != 5 || len(rep30.Daily) != 30 {
		t.Fatalf("30d req=%d buckets=%d, want 5/30", rep30.Requests, len(rep30.Daily))
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	s := ""
	for n > 0 {
		s = string(rune('0'+n%10)) + s
		n /= 10
	}
	return s
}
