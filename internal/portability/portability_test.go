package portability

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"app/internal/freellmdb"
)

func testDB(t *testing.T) (*sql.DB, string) {
	t.Helper()
	t.Setenv("ENCRYPTION_KEY", "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff")
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	db, err := freellmdb.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := freellmdb.Run(context.Background(), db, path, 0); err != nil {
		t.Fatal(err)
	}
	if err := freellmdb.LoadEncryptionKey(path); err != nil {
		t.Fatal(err)
	}
	return db, path
}

func insertKey(t *testing.T, db *sql.DB, platform, label, plain, baseURL, status string) {
	t.Helper()
	enc, iv, tag, err := freellmdb.EncryptSecret(plain)
	if err != nil {
		t.Fatal(err)
	}
	var base any
	if baseURL != "" {
		base = baseURL
	}
	if _, err := db.Exec(`INSERT INTO api_keys (platform, label, encrypted_key, iv, auth_tag, status, enabled, base_url)
		VALUES (?, ?, ?, ?, ?, ?, 1, ?)`, platform, label, enc, iv, tag, status, base); err != nil {
		t.Fatal(err)
	}
}

func TestExportGoldenFormats(t *testing.T) {
	keys := []ExportKey{
		{Platform: "custom", Key: "no-key", Label: "llama local", BaseURL: "http://127.0.0.1:8080/v1"},
		{Platform: "groq", Key: "gsk_fake1", Label: "=formula"},
		{Platform: "groq", Key: "gsk_fake2", Label: "segunda"},
		{Platform: "tokenharbor", Key: "thk_live_fake", Label: "cuenta"},
	}
	now := time.Date(2026, 12, 19, 7, 0, 0, 0, time.UTC)
	env, name, ctype, err := RenderExport(keys, "env", now)
	if err != nil {
		t.Fatal(err)
	}
	wantEnv := "# llama local\nCUSTOM_1_BASE_URL=http://127.0.0.1:8080/v1\nCUSTOM_1_KEY=no-key\n\n" +
		"# =formula\nGROQ_KEY=gsk_fake1\n\n# segunda\nGROQ_KEY_2=gsk_fake2\n\n# cuenta\nTOKENHARBOR_KEY=thk_live_fake\n"
	if string(env) != wantEnv || name != "freellmapi-keys.env" || ctype != "text/plain; charset=utf-8" {
		t.Fatalf("env mismatch:\n%s\n%s %s", env, name, ctype)
	}
	csv, name, _, err := RenderExport(keys, "csv", now)
	if err != nil {
		t.Fatal(err)
	}
	wantCSV := "platform,key,label,base_url\n" +
		"\"custom\",\"no-key\",\"llama local\",\"http://127.0.0.1:8080/v1\"\n" +
		"\"groq\",\"gsk_fake1\",\"'=formula\",\"\"\n" +
		"\"groq\",\"gsk_fake2\",\"segunda\",\"\"\n" +
		"\"tokenharbor\",\"thk_live_fake\",\"cuenta\",\"\"\n"
	if string(csv) != wantCSV || name != "freellmapi-keys.csv" {
		t.Fatalf("csv mismatch:\n%s", csv)
	}
	js, name, _, err := RenderExport(keys, "json", now)
	if err != nil {
		t.Fatal(err)
	}
	wantJSON := `{"version":1,"exportedAt":"2026-12-19T07:00:00.000Z","source":"freellmapi","keys":[` +
		`{"platform":"custom","key":"no-key","label":"llama local","baseUrl":"http://127.0.0.1:8080/v1"},` +
		`{"platform":"groq","key":"gsk_fake1","label":"=formula"},` +
		`{"platform":"groq","key":"gsk_fake2","label":"segunda"},` +
		`{"platform":"tokenharbor","key":"thk_live_fake","label":"cuenta"}]}`
	if string(js) != wantJSON || name != "freellmapi-keys.json" {
		t.Fatalf("json mismatch:\n%s", js)
	}
	if _, _, _, err := RenderExport(nil, "json", now); err != ErrNoKeysToExport {
		t.Fatalf("empty export err = %v", err)
	}
}

func TestParserOriginalCases(t *testing.T) {
	env := "# comentario\nexport GROQ_API_KEY=\"gsk_quoted\" # nota\nGOOGLE_KEY=gemini-fake\nCUSTOM_1_BASE_URL=http://127.0.0.1:8080/v1\nCUSTOM_1_KEY=no-key\nCUSTOM_1_MODELS=llama-3-TOOLS,vision-model-VISION\nUNKNOWN_THING=abcdefgh1234\nSHORT=x\n"
	result := ParseKeysFromFile(env, "keys.env")
	if len(result.Keys) != 4 {
		t.Fatalf("keys = %+v skipped %v", result.Keys, result.Skipped)
	}
	if result.Keys[0].Platform != "groq" {
		t.Fatalf("first = %+v", result.Keys[0])
	}
	if _, v := SplitParsedKey(result.Keys[0]); v != "gsk_quoted" {
		t.Fatalf("quoted value = %q", v)
	}
	custom := result.Keys[2]
	if custom.Platform != "custom" || custom.BaseURL != "http://127.0.0.1:8080/v1" || len(custom.Models) != 2 {
		t.Fatalf("custom = %+v", custom)
	}
	if custom.Models[0].SupportsTools == nil || !*custom.Models[0].SupportsTools {
		t.Fatalf("tools flag = %+v", custom.Models[0])
	}
	if result.Keys[3].Platform != "" {
		t.Fatalf("unknown platform = %+v", result.Keys[3])
	}
	csv := "platform,key,label,base_url\n\"groq\",\"gsk_a\",\"work, primary\",\"\"\n\"custom\",\"no-key\",\"llama\",\"http://127.0.0.1:8080/v1\"\n"
	result = ParseKeysFromFile(csv, "keys.csv")
	if len(result.Keys) != 2 || result.Keys[0].Label != "work, primary" || result.Keys[1].BaseURL == "" {
		t.Fatalf("csv = %+v", result.Keys)
	}
	js := `{"version":1,"exportedAt":"x","source":"freellmapi","keys":[{"platform":"groq","key":"gsk_a","label":"team=alpha"},{"platform":"custom","key":"no-key","label":"llama","baseUrl":"http://127.0.0.1:8080/v1"}]}`
	result = ParseKeysFromFile(js, "keys.json")
	if len(result.Keys) != 2 {
		t.Fatalf("json keys = %+v", result.Keys)
	}
	name, value := SplitParsedKey(result.Keys[0])
	if name != "team=alpha" || value != "gsk_a" {
		t.Fatalf("split = %q %q", name, value)
	}
}

func TestRoundTripCustomAndDuplicates(t *testing.T) {
	ctx := context.Background()
	source, _ := testDB(t)
	insertKey(t, source, "groq", "principal", "gsk_fake_roundtrip", "", "healthy")
	insertKey(t, source, "custom", "llama local", "no-key", "http://127.0.0.1:8080/v1", "unknown")
	insertKey(t, source, "custom", "relay", "relay-secret-fake", "https://relay.example.com/v1", "unknown")
	insertKey(t, source, "tokenharbor", "cuenta", "thk_live_fake", "", "unknown")
	keys, err := LoadExportKeys(ctx, source, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 4 {
		t.Fatalf("export keys = %d", len(keys))
	}
	for _, format := range []string{"json", "env", "csv"} {
		content, filename, _, err := RenderExport(keys, format, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		target, _ := testDB(t)
		preview, err := PreviewFiles(ctx, target, []UploadedFile{{Name: filename, Content: string(content)}})
		if err != nil {
			t.Fatal(err)
		}
		if preview.Total != 4 || preview.Duplicates != 0 {
			t.Fatalf("%s preview = %+v", format, preview)
		}
		var selected []SelectedKey
		for _, pk := range preview.Keys {
			if pk.DetectedPlatform == nil {
				t.Fatalf("%s undetected %+v", format, pk)
			}
			selected = append(selected, SelectedKey{
				KeyName: pk.KeyName, KeyValue: pk.KeyValue, Platform: *pk.DetectedPlatform,
				BaseURL: pk.BaseURL, Models: pk.Models,
			})
		}
		result, err := ImportSelected(ctx, target, selected)
		if err != nil {
			t.Fatal(err)
		}
		if result.Imported != 4 || len(result.Errors) != 0 {
			t.Fatalf("%s import = %+v", format, result)
		}
		roundTrip, err := LoadExportKeys(ctx, target, false)
		if err != nil {
			t.Fatal(err)
		}
		if len(roundTrip) != 4 {
			t.Fatalf("%s round trip keys = %+v", format, roundTrip)
		}
		byPlatform := map[string][]ExportKey{}
		for _, k := range roundTrip {
			byPlatform[k.Platform] = append(byPlatform[k.Platform], k)
		}
		if byPlatform["groq"][0].Key != "gsk_fake_roundtrip" {
			t.Fatalf("%s groq = %+v", format, byPlatform["groq"])
		}
		if len(byPlatform["custom"]) != 2 {
			t.Fatalf("%s custom = %+v", format, byPlatform["custom"])
		}
		// Re-import selected: non-custom duplicates rejected, custom pooled.
		again, err := ImportSelected(ctx, target, selected)
		if err != nil {
			t.Fatal(err)
		}
		if again.Imported != 2 || len(again.Errors) != 2 {
			t.Fatalf("%s reimport = %+v", format, again)
		}
		var customRows int
		if err := target.QueryRow(`SELECT COUNT(*) FROM api_keys WHERE platform = 'custom'`).Scan(&customRows); err != nil {
			t.Fatal(err)
		}
		if customRows != 2 {
			t.Fatalf("%s custom rows after reimport = %d", format, customRows)
		}
	}
}

func TestBackupRestoreAndFingerprint(t *testing.T) {
	ctx := context.Background()
	db, path := testDB(t)
	insertKey(t, db, "groq", "principal", "gsk_fake_backup", "", "healthy")
	if _, err := db.Exec(`INSERT INTO users (email, password_hash, has_local_password) VALUES ('demo', 'scrypt$x$y', 1)`); err != nil {
		t.Fatal(err)
	}
	meta, err := CreateBackup(ctx, db, path, nil, "manual")
	if err != nil {
		t.Fatal(err)
	}
	if !meta.IsFull || len(meta.Tables) == 0 {
		t.Fatalf("meta = %+v", meta)
	}
	filePath, _, err := GetBackupFile(ctx, db, path, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(content)
	for _, want := range []string{
		"-- freellmapi database backup\n-- format: 1\n",
		"-- schema: 64 migrations, latest ",
		"-- key-fingerprint: sha256:",
		"-- excluded by policy: users, sessions, url_tokens",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("dump missing %q", want)
		}
	}
	if strings.Contains(text, "scrypt$x$y") {
		t.Fatal("dump leaks users table")
	}
	// Mutate, then restore by id.
	if _, err := db.Exec(`DELETE FROM api_keys`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE settings SET value = 'sk-changed' WHERE key = 'unified_api_key'`); err != nil {
		t.Fatal(err)
	}
	_, snapshot, err := RestoreBackupByID(ctx, db, path, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Source != "pre-restore" {
		t.Fatalf("snapshot = %+v", snapshot)
	}
	var keyCount, userCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM api_keys`).Scan(&keyCount); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&userCount); err != nil {
		t.Fatal(err)
	}
	if keyCount != 1 || userCount != 1 {
		t.Fatalf("counts keys=%d users=%d", keyCount, userCount)
	}
	keys, err := LoadExportKeys(ctx, db, false)
	if err != nil || len(keys) != 1 || keys[0].Key != "gsk_fake_backup" {
		t.Fatalf("restored keys = %+v err %v", keys, err)
	}
	// Fingerprint mismatch rejected before touching data.
	tampered := strings.Replace(text, "-- key-fingerprint: sha256:", "-- key-fingerprint: sha256:0000000000000000", 1)
	// The replacement above keeps the original suffix; rebuild the line.
	lines := strings.Split(tampered, "\n")
	for i, line := range lines {
		if strings.HasPrefix(line, "-- key-fingerprint:") {
			lines[i] = "-- key-fingerprint: sha256:0000000000000000"
		}
	}
	if _, err := RestoreDump(ctx, db, path, strings.Join(lines, "\n")); err == nil {
		t.Fatal("fingerprint mismatch was accepted")
	} else if !strings.Contains(err.Error(), "different ENCRYPTION_KEY") {
		t.Fatalf("fingerprint error = %v", err)
	}
	// Excluded-table statement rejected.
	evil := text + "\nDELETE FROM \"users\";\n"
	if _, err := RestoreDump(ctx, db, path, evil); err == nil {
		t.Fatal("excluded statement was accepted")
	}
	// Uploaded restore into a second copy.
	other, otherPath := testDB(t)
	if _, err := RestoreDump(ctx, other, otherPath, text); err != nil {
		t.Fatal(err)
	}
	otherKeys, err := LoadExportKeys(ctx, other, false)
	if err != nil || len(otherKeys) != 1 || otherKeys[0].Key != "gsk_fake_backup" {
		t.Fatalf("other keys = %+v err %v", otherKeys, err)
	}
}

func TestDeclarativeSubset(t *testing.T) {
	ctx := context.Background()
	db, _ := testDB(t)
	doc := []byte(`{
		"admin": {"email": "a@example.com", "password": "secret123"},
		"keys": [{"platform": "groq", "key": "gsk_decl_fake", "label": "decl"}],
		"customProviders": [{"baseUrl": "http://127.0.0.1:8080/v1", "label": "llama", "models": ["llama-test"]}],
		"fallback": [{"platform": "custom", "modelId": "llama-test", "priority": 1}],
		"routing": {"strategy": "priority"}
	}`)
	result, err := ApplyDeclarativeConfig(ctx, db, doc)
	if err != nil {
		t.Fatal(err)
	}
	// Ronda B: admin ya se aplica (primera cuenta), sin warning.
	if !result.Admin || result.Keys != 1 || result.CustomModels != 1 || result.Fallback != 1 || !result.Routing || len(result.Warnings) != 0 {
		t.Fatalf("result = %+v", result)
	}
	var models int
	if err := db.QueryRow(`SELECT COUNT(*) FROM models WHERE platform = 'custom' AND model_id = 'llama-test' AND source = 'user'`).Scan(&models); err != nil {
		t.Fatal(err)
	}
	if models != 1 {
		t.Fatalf("custom models = %d", models)
	}
	if _, err := ApplyDeclarativeConfig(ctx, db, []byte(`{"nope": 1}`)); err == nil {
		t.Fatal("unknown top-level key accepted")
	}
}

func TestCatalogApplyPreservesUserState(t *testing.T) {
	ctx := context.Background()
	db, _ := testDB(t)
	// Disable one catalog model locally; add a gollm row.
	var modelID string
	var platform string
	if err := db.QueryRow(`SELECT platform, model_id FROM models WHERE source = 'catalog' ORDER BY id LIMIT 1`).Scan(&platform, &modelID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE models SET enabled = 0 WHERE platform = ? AND model_id = ?`, platform, modelID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO models (platform, model_id, display_name, intelligence_rank, speed_rank, size_label, enabled, source)
		VALUES ('tokenharbor', 'deepseek-v4.1-flash:free', 'TH', 1, 1, '', 1, 'gollm')`); err != nil {
		t.Fatal(err)
	}
	catalog := catalogDocument{
		Version: "2026.12.19", Tier: "monthly",
		Models: []catalogModel{{
			Platform: platform, ModelID: modelID, DisplayName: "Renamed",
			IntelligenceRank: 1, SpeedRank: 1, SizeLabel: "Large", Enabled: true,
		}, {
			Platform: "groq", ModelID: "brand-new-model", DisplayName: "New",
			IntelligenceRank: 2, SpeedRank: 2, SizeLabel: "Medium", Enabled: true,
		}, {
			Platform: "unknown-platform", ModelID: "x", DisplayName: "X", Enabled: true,
		}},
		Quirks: []catalogQuirk{{Slug: "q1", Title: "T", Body: "B", Severity: "info"}},
	}
	counts, err := applyCatalog(ctx, db, catalog)
	if err != nil {
		t.Fatal(err)
	}
	if counts.Inserted != 1 || counts.SkippedUnknownPlatform != 1 || counts.Quirks != 1 {
		t.Fatalf("counts = %+v", counts)
	}
	var enabled int
	var display string
	if err := db.QueryRow(`SELECT enabled, display_name FROM models WHERE platform = ? AND model_id = ?`, platform, modelID).Scan(&enabled, &display); err != nil {
		t.Fatal(err)
	}
	if enabled != 0 || display != "Renamed" {
		t.Fatalf("local disable not preserved: enabled=%d display=%s", enabled, display)
	}
	var gollmRows int
	if err := db.QueryRow(`SELECT COUNT(*) FROM models WHERE source = 'gollm'`).Scan(&gollmRows); err != nil {
		t.Fatal(err)
	}
	if gollmRows != 1 {
		t.Fatalf("gollm rows = %d", gollmRows)
	}
	var fallbackRows int
	if err := db.QueryRow(`SELECT COUNT(*) FROM fallback_config f JOIN models m ON m.id = f.model_db_id WHERE m.model_id = 'brand-new-model'`).Scan(&fallbackRows); err != nil {
		t.Fatal(err)
	}
	if fallbackRows != 1 {
		t.Fatalf("fallback rows for new model = %d", fallbackRows)
	}
}
