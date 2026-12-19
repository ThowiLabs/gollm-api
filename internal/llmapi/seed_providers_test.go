package llmapi

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

// Providers nuevos de §43: cada plataforma registrada tiene URL
// oficial de registro (salvo custom) y la semilla es idempotente.
func TestProviderSeedAndSignup(t *testing.T) {
	for _, name := range PlatformNames() {
		if name == "custom" {
			continue
		}
		if SignupURL(name) == "" {
			t.Errorf("plataforma %s sin URL de registro verificada", name)
		}
		if !strings.HasPrefix(SignupURL(name), "https://") {
			t.Errorf("URL de registro no https para %s: %s", name, SignupURL(name))
		}
	}
	for _, m := range ProviderSeedModels {
		if _, ok := Platforms[m.Platform]; !ok {
			t.Errorf("semilla con plataforma no registrada: %s", m.Platform)
		}
	}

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
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	inserted, err := EnsureProviderModels(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if inserted != len(ProviderSeedModels) {
		t.Fatalf("insertó %d, quiero %d", inserted, len(ProviderSeedModels))
	}
	again, err := EnsureProviderModels(ctx, db)
	if err != nil || again != 0 {
		t.Fatalf("segunda pasada insertó %d, err %v", again, err)
	}
	var chains int
	if err := db.QueryRow("SELECT COUNT(*) FROM fallback_config").Scan(&chains); err != nil || chains != len(ProviderSeedModels) {
		t.Fatalf("fallback_config=%d err=%v", chains, err)
	}
	var modelscope int
	if err := db.QueryRow("SELECT COUNT(*) FROM models WHERE platform='modelscope' AND enabled=1").Scan(&modelscope); err != nil || modelscope == 0 {
		t.Fatalf("modelscope sembrados=%d err=%v", modelscope, err)
	}
}
