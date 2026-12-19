package portability

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Ronda B: scheduler de backups, declarativa admin/oidc/license,
// catálogo media e import custom con probe.

func TestBackupDueAndNext(t *testing.T) {
	loc := time.FixedZone("CST", -6*3600)
	at := func(day, hh, mm int) time.Time { return time.Date(2026, 12, day, hh, mm, 0, 0, loc) }
	sched := BackupSchedule{Enabled: true, Time: "03:00", IntervalDays: 1}
	cases := []struct {
		name string
		s    BackupSchedule
		last string
		now  time.Time
		due  bool
		next string
	}{
		{"antes de hora", sched, "", at(19, 2, 0), false, "2026-12-19T03:00:00-06:00"},
		{"después sin correr", sched, "", at(19, 4, 0), true, "2026-12-19T03:00:00-06:00"},
		{"ya corrió hoy", sched, "2026-12-19", at(19, 4, 0), false, "2026-12-20T03:00:00-06:00"},
		{"ayer intervalo 1", sched, "2026-12-18", at(19, 4, 0), true, "2026-12-19T03:00:00-06:00"},
		{"intervalo 3 no toca", BackupSchedule{Enabled: true, Time: "03:00", IntervalDays: 3}, "2026-12-17", at(19, 4, 0), false, "2026-12-20T03:00:00-06:00"},
		{"intervalo 3 toca", BackupSchedule{Enabled: true, Time: "03:00", IntervalDays: 3}, "2026-12-16", at(19, 4, 0), true, "2026-12-19T03:00:00-06:00"},
		{"deshabilitado", BackupSchedule{Enabled: false, Time: "03:00", IntervalDays: 1}, "", at(19, 4, 0), false, ""},
	}
	for _, c := range cases {
		if got := backupDue(c.s, c.last, c.now); got != c.due {
			t.Errorf("%s: due=%v want %v", c.name, got, c.due)
		}
		next := NextBackupRun(c.s, c.last, c.now)
		gotNext := ""
		if !next.IsZero() {
			gotNext = next.Format(time.RFC3339)
		}
		if gotNext != c.next {
			t.Errorf("%s: next=%q want %q", c.name, gotNext, c.next)
		}
	}
}

func TestBackupRetentionResolution(t *testing.T) {
	ctx := context.Background()
	db, _ := testDB(t)
	t.Setenv("AUTO_BACKUP_DUMP_RETENTION", "")
	if got := AutoDumpRetention(ctx, db); got != 10 {
		t.Fatalf("default retention = %d", got)
	}
	if err := SetBackupRetention(ctx, db, 3); err != nil {
		t.Fatal(err)
	}
	if got := AutoDumpRetention(ctx, db); got != 3 {
		t.Fatalf("setting retention = %d", got)
	}
	t.Setenv("AUTO_BACKUP_DUMP_RETENTION", "7")
	if got := AutoDumpRetention(ctx, db); got != 7 {
		t.Fatalf("env retention = %d (env gana)", got)
	}
	t.Setenv("AUTO_BACKUP_DUMP_RETENTION", "basura")
	if got := AutoDumpRetention(ctx, db); got != 10 {
		t.Fatalf("invalid env retention = %d", got)
	}
	if err := SetBackupRetention(ctx, db, -1); err == nil {
		t.Fatal("negative retention accepted")
	}
}

func TestPruneAutoDumpsAndTick(t *testing.T) {
	ctx := context.Background()
	db, path := testDB(t)
	dir := filepath.Dir(path)
	insert := func(name, source string, created int64) {
		t.Helper()
		full := filepath.Join(dir, name)
		if err := os.WriteFile(full, []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO backups (filename, filepath, filesize, is_full, source, created_at, tables_json)
			VALUES (?, ?, 2, 1, ?, ?, '[]')`, name, full, source, created); err != nil {
			t.Fatal(err)
		}
	}
	insert("auto-backup-1.json", "scheduled", 1000)
	insert("auto-backup-2.json", "scheduled", 2000)
	insert("auto-backup-3.json", "pre-update", 3000)
	insert("manual-1.json", "manual", 500)
	insert("pre-restore-1.json", "pre-restore", 600)
	if deleted := PruneAutoDumps(ctx, db, path, 0); deleted != 0 {
		t.Fatalf("retention 0 pruned %d", deleted)
	}
	if deleted := PruneAutoDumps(ctx, db, path, 2); deleted != 1 {
		t.Fatalf("pruned %d want 1", deleted)
	}
	var names []string
	rows, err := db.Query(`SELECT filename FROM backups ORDER BY filename`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	rows.Close()
	joined := strings.Join(names, ",")
	for _, want := range []string{"auto-backup-2.json", "auto-backup-3.json", "manual-1.json", "pre-restore-1.json"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("backups after prune = %s, falta %s", joined, want)
		}
	}
	if strings.Contains(joined, "auto-backup-1.json") {
		t.Fatalf("oldest scheduled survived: %s", joined)
	}
	if _, err := os.Stat(filepath.Join(dir, "auto-backup-1.json")); !os.IsNotExist(err) {
		t.Fatalf("pruned file still on disk: %v", err)
	}

	// Tick: due crea auto-backup, marca el día y no repite.
	if err := WriteBackupSchedule(ctx, db, BackupSchedule{Enabled: true, Time: "00:00", IntervalDays: 1}); err != nil {
		t.Fatal(err)
	}
	if err := SetBackupRetention(ctx, db, 10); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	meta, err := RunBackupTick(ctx, db, path, now)
	if err != nil || meta == nil {
		t.Fatalf("tick meta=%v err=%v", meta, err)
	}
	if !strings.HasPrefix(meta.Filename, "auto-backup-") {
		t.Fatalf("tick filename = %s", meta.Filename)
	}
	meta2, err := RunBackupTick(ctx, db, path, now)
	if err != nil || meta2 != nil {
		t.Fatalf("second tick same day meta=%v err=%v", meta2, err)
	}
	state := ReadBackupScheduleState(ctx, db, now)
	if state.LastRunDay != localDayKey(now) || state.LastBackup == nil || state.NextRun == "" {
		t.Fatalf("state = %+v", state)
	}
}

func TestDeclarativeAdminOIDCLicense(t *testing.T) {
	ctx := context.Background()
	db, _ := testDB(t)
	var licenseCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/license/activate" {
			http.NotFound(w, r)
			return
		}
		licenseCalls.Add(1)
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["key"] == "licencia-buena-123" {
			fmt.Fprint(w, `{"valid":true,"plan":"annual","status":"active","expiresAt":"2027-12-19"}`)
			return
		}
		fmt.Fprint(w, `{"valid":false,"reason":"unknown key"}`)
	}))
	defer srv.Close()
	t.Setenv("CATALOG_BASE_URL", srv.URL)

	doc := `{
		"admin": {"email": "dueno@example.com", "password": "clave-larga-1"},
		"oidc": {"issuerUrl": "https://idp.example.com", "clientId": "gollm",
			"clientSecret": "secreto-oidc-fake", "allowedEmails": ["dueno@example.com"],
			"autoProvision": true},
		"license": "licencia-buena-123"
	}`
	result, err := ApplyDeclarativeConfig(ctx, db, []byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	if !result.Admin || !result.OIDC || !result.License {
		t.Fatalf("result = %+v warnings=%v", result, result.Warnings)
	}
	var users int
	var email, hash string
	if err := db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&users); err != nil || users != 1 {
		t.Fatalf("users=%d err=%v", users, err)
	}
	if err := db.QueryRow(`SELECT email, password_hash FROM users`).Scan(&email, &hash); err != nil {
		t.Fatal(err)
	}
	if email != "dueno@example.com" || !strings.HasPrefix(hash, "scrypt$") {
		t.Fatalf("admin row email=%s hash prefix ok=%v", email, strings.HasPrefix(hash, "scrypt$"))
	}
	rawOIDC, ok := getSetting(ctx, db, settingOIDCConfig)
	if !ok || strings.Contains(rawOIDC, "secreto-oidc-fake") {
		t.Fatalf("oidc stored ok=%v secret in clear=%v", ok, strings.Contains(rawOIDC, "secreto-oidc-fake"))
	}
	summary := StoredOIDCConfig(ctx, db)
	if summary == nil || summary["clientId"] != "gollm" {
		t.Fatalf("oidc summary = %v", summary)
	}
	if _, leaked := summary["clientSecretEncrypted"]; leaked {
		t.Fatal("oidc summary leaks encrypted secret block")
	}
	if key, _ := getSetting(ctx, db, "premium_license_key"); key != "licencia-buena-123" {
		t.Fatalf("premium_license_key = %q", key)
	}
	statusRaw, _ := getSetting(ctx, db, "premium_license_status")
	if !strings.Contains(statusRaw, `"plan":"annual"`) {
		t.Fatalf("premium_license_status = %s", statusRaw)
	}

	// Segunda aplicación: admin degrada a warning exacto, license
	// idempotente sin segunda llamada de red.
	result, err = ApplyDeclarativeConfig(ctx, db, []byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	if result.Admin {
		t.Fatal("admin recreated on claimed install")
	}
	foundWarning := false
	for _, w := range result.Warnings {
		if w == "admin: a dashboard account already exists — entry ignored" {
			foundWarning = true
		}
	}
	if !foundWarning {
		t.Fatalf("warnings = %v", result.Warnings)
	}
	if licenseCalls.Load() != 1 {
		t.Fatalf("license calls = %d want 1 (idempotent)", licenseCalls.Load())
	}

	// License rechazada: warning y settings intactos.
	result, err = ApplyDeclarativeConfig(ctx, db, []byte(`{"license":"licencia-mala-123"}`))
	if err != nil {
		t.Fatal(err)
	}
	if result.License {
		t.Fatal("rejected license reported applied")
	}
	if key, _ := getSetting(ctx, db, "premium_license_key"); key != "licencia-buena-123" {
		t.Fatalf("rejected license touched settings: %q", key)
	}

	// Schema inválida falla todo sin escribir.
	for _, bad := range []string{
		`{"admin":{"email":"no-es-email","password":"clave-larga-1"}}`,
		`{"admin":{"email":"a@example.com","password":"corta"}}`,
		`{"oidc":{"issuerUrl":"no-url","clientId":"x"}}`,
		`{"oidc":{"issuerUrl":"https://idp.example.com","clientId":"x","sorpresa":1}}`,
		`{"license":"corta"}`,
	} {
		if _, err := ApplyDeclarativeConfig(ctx, db, []byte(bad)); err == nil {
			t.Fatalf("bad doc accepted: %s", bad)
		}
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&users); err != nil || users != 1 {
		t.Fatalf("users after bad docs=%d err=%v", users, err)
	}
}

func TestCatalogMediaApply(t *testing.T) {
	ctx := context.Background()
	db, _ := testDB(t)
	// Fila user que el catálogo no debe pisar + fila catalog vieja
	// que debe podarse + disable local que gana.
	if _, err := db.Exec(`INSERT INTO media_models (platform, model_id, display_name, modality, priority, enabled, source)
		VALUES ('groq', 'img-user', 'Mía', 'image', 5, 1, 'user'),
		       ('groq', 'img-vieja', 'Vieja', 'image', 9, 1, 'catalog'),
		       ('groq', 'img-off', 'Apagada local', 'image', 7, 0, 'catalog')`); err != nil {
		t.Fatal(err)
	}
	// Marcar img-off como disable local vía meta? El apply respeta
	// enabled=0 de fila catalog existente (disable local gana).
	doc := catalogDocument{
		Version: "2026.12.19",
		Models: []catalogModel{
			{Platform: "groq", ModelID: "img-user", DisplayName: "Catálogo", IntelligenceRank: 1, Enabled: true, Modality: "image"},
			{Platform: "groq", ModelID: "img-nueva", DisplayName: "Nueva", IntelligenceRank: 2, Enabled: true, Modality: "image", MediaNote: "cuota x"},
			{Platform: "groq", ModelID: "img-off", DisplayName: "Off", IntelligenceRank: 3, Enabled: true, Modality: "image"},
			{Platform: "siliconflow", ModelID: "flux-x", DisplayName: "Flux", IntelligenceRank: 4, Enabled: true, Modality: "image"},
			{Platform: "groq", ModelID: "tts-1", DisplayName: "Voz", IntelligenceRank: 5, Enabled: true, Modality: "audio"},
			{Platform: "proveedor-raro", ModelID: "img-rara", DisplayName: "Rara", IntelligenceRank: 6, Enabled: true, Modality: "image"},
		},
		TranscriptionModels: []catalogTranscription{
			{Platform: "groq", ModelID: "whisper-x", DisplayName: "Whisper X", Priority: 1, Enabled: true, QuotaLabel: "q"},
		},
		VideoModels:   []json.RawMessage{json.RawMessage(`{"platform":"groq","modelId":"v1"}`)},
		SearchEngines: []catalogSearchEngine{{Platform: "tavily", EngineID: "tavily-search", DisplayName: "Tavily Search", Priority: 1, Enabled: true}},
	}
	counts, err := applyCatalog(ctx, db, doc)
	if err != nil {
		t.Fatal(err)
	}
	check := func(modelID string) (name string, enabled int, source string, found bool) {
		err := db.QueryRow(`SELECT display_name, enabled, source FROM media_models WHERE model_id = ?`, modelID).
			Scan(&name, &enabled, &source)
		return name, enabled, source, err == nil
	}
	if name, _, source, ok := check("img-user"); !ok || name != "Mía" || source != "user" {
		t.Fatalf("user row pisada: %s %s %v", name, source, ok)
	}
	if _, enabled, _, ok := check("img-nueva"); !ok || enabled != 1 {
		t.Fatalf("img-nueva ok=%v enabled=%d", ok, enabled)
	}
	if _, enabled, _, ok := check("img-off"); !ok || enabled != 0 {
		t.Fatalf("disable local no ganó: ok=%v enabled=%d", ok, enabled)
	}
	if _, _, _, ok := check("flux-x"); !ok {
		t.Fatal("siliconflow image no aplicada")
	}
	if _, _, _, ok := check("tts-1"); !ok {
		t.Fatal("audio no aplicada")
	}
	if _, _, _, ok := check("whisper-x"); !ok {
		t.Fatal("transcription no aplicada")
	}
	if _, _, _, ok := check("img-rara"); ok {
		t.Fatal("plataforma no enrutable aplicada")
	}
	if _, _, _, ok := check("img-vieja"); ok {
		t.Fatal("fila catalog ausente no podada")
	}
	if counts.SkippedUnknownPlatform < 1 {
		t.Fatalf("counts = %+v", counts)
	}
}

func TestClassifyAndImportCustomProbe(t *testing.T) {
	cases := map[string]modelKind{
		"llama-3.3-70b":          kindChat,
		"sdk-model":              kindChat,
		"tootsie":                kindChat,
		"text-embedding-3-small": kindEmbedding,
		"bge-m3":                 kindEmbedding,
		"whisper-large-v3":       kindTranscription,
		"kokoro-tts":             kindAudio,
		"flux-schnell":           kindImage,
		"sdxl-turbo":             kindImage,
		"wan2.1-t2v":             kindVideo,
	}
	for id, want := range cases {
		if got := classifyModelID(id); got != want {
			t.Errorf("classify %s = %q want %q", id, got, want)
		}
	}

	ctx := context.Background()
	db, _ := testDB(t)
	var probes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/embeddings" {
			probes.Add(1)
			fmt.Fprint(w, `{"data":[{"embedding":[0.1,0.2,0.3,0.4]}]}`)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	base := srv.URL + "/v1"
	models := []ParsedModel{
		{ID: "chat-local"}, {ID: "mi-embedding"}, {ID: "flux-local"},
		{ID: "voz-tts"}, {ID: "whisper-local"}, {ID: "wan-video"},
	}
	result, err := ImportSelected(ctx, db, []SelectedKey{{
		KeyName: "mock", KeyValue: "sk-mock-fake", Platform: "custom",
		BaseURL: base, Models: models,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if result.Imported != 1 {
		t.Fatalf("result = %+v", result)
	}
	videoErr := false
	for _, e := range result.Errors {
		if strings.Contains(e.Error, "video generation models are not supported") {
			videoErr = true
		}
	}
	if !videoErr {
		t.Fatalf("errors = %+v", result.Errors)
	}
	var dims int
	if err := db.QueryRow(`SELECT dimensions FROM embedding_models WHERE platform='custom' AND model_id='mi-embedding'`).Scan(&dims); err != nil || dims != 4 {
		t.Fatalf("embedding dims=%d err=%v", dims, err)
	}
	if probes.Load() != 1 {
		t.Fatalf("probes = %d want 1", probes.Load())
	}
	for modelID, modality := range map[string]string{
		"flux-local": "image", "voz-tts": "audio", "whisper-local": "transcription",
	} {
		var got string
		if err := db.QueryRow(`SELECT modality FROM media_models WHERE platform='custom' AND model_id=?`, modelID).Scan(&got); err != nil || got != modality {
			t.Fatalf("media %s modality=%s err=%v", modelID, got, err)
		}
	}
	var chatRows int
	if err := db.QueryRow(`SELECT COUNT(*) FROM models WHERE platform='custom' AND model_id='chat-local'`).Scan(&chatRows); err != nil || chatRows != 1 {
		t.Fatalf("chat rows=%d err=%v", chatRows, err)
	}
	// Reimport: dimensión almacenada gana, sin segundo probe.
	if _, err := ImportSelected(ctx, db, []SelectedKey{{
		KeyName: "mock", KeyValue: "sk-mock-fake", Platform: "custom",
		BaseURL: base, Models: []ParsedModel{{ID: "mi-embedding"}},
	}}); err != nil {
		t.Fatal(err)
	}
	if probes.Load() != 1 {
		t.Fatalf("probes tras reimport = %d want 1", probes.Load())
	}
}
