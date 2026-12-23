package portability

import (
	"context"
	"strings"
	"testing"
)

func TestGlobalConfigRoundTripCifrado(t *testing.T) {
	ctx := context.Background()
	source, _ := testDB(t)
	insertKey(t, source, "tavily", "busqueda", "tvly-fake-secret", "", "healthy")
	if _, err := source.Exec(`INSERT INTO settings (key, value) VALUES ('unified_api_key', 'sk-fake-unified')
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`); err != nil {
		t.Fatal(err)
	}
	content, filename, err := ExportGlobalConfig(ctx, source, "contrasena-archivo")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(filename, ".gollmconfig.json") {
		t.Fatalf("filename = %s", filename)
	}
	if strings.Contains(string(content), "tvly-fake-secret") || strings.Contains(string(content), "sk-fake-unified") {
		t.Fatal("el archivo filtró una clave en claro")
	}
	if _, err := PreviewGlobalConfig(content, "otra-contrasena"); err == nil {
		t.Fatal("preview con contraseña incorrecta aceptada")
	}
	preview, err := PreviewGlobalConfig(content, "contrasena-archivo")
	if err != nil {
		t.Fatal(err)
	}
	if preview.Counts["api_keys"] != 1 || len(preview.Providers) != 1 || preview.Providers[0] != "tavily" {
		t.Fatalf("preview = %+v", preview)
	}
	target, targetPath := testDB(t)
	imported, snapshot, err := ImportGlobalConfig(ctx, target, targetPath, content, "contrasena-archivo")
	if err != nil {
		t.Fatal(err)
	}
	if imported.Counts["api_keys"] != 1 || snapshot.Filename == "" {
		t.Fatalf("import = %+v snapshot %+v", imported, snapshot)
	}
	keys, err := LoadExportKeys(ctx, target, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 1 || keys[0].Key != "tvly-fake-secret" {
		t.Fatalf("keys destino = %+v", keys)
	}
	var unified string
	if err := target.QueryRow(`SELECT value FROM settings WHERE key='unified_api_key'`).Scan(&unified); err != nil || unified != "sk-fake-unified" {
		t.Fatalf("unified = %q err %v", unified, err)
	}
}
