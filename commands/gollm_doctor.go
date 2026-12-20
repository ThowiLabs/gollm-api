package commands

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"go.laravel.com/config"
	"go.laravel.com/console"

	"app/internal/freellmdb"
	"app/internal/llmapi"
)

// GollmDoctor (§65): diagnóstico de solo lectura en español. No
// imprime secretos: ni keys, ni proxy con credenciales, ni la
// clave de cifrado. Sale con error si hay fallos graves.
type GollmDoctor struct {
	db string
}

func (*GollmDoctor) Name() string { return "gollm:doctor" }
func (*GollmDoctor) Description() string {
	return "Diagnóstico de solo lectura: BD, migraciones, cifrado, keys, modelos, proxy y ranking"
}

func (c *GollmDoctor) Flags(flags *flag.FlagSet) {
	flags.StringVar(&c.db, "db", "", "ruta SQLite `path` (defecto: FREEAPI_DB_PATH, DATABASE_URL o storage/freeapi.db)")
}

func (c *GollmDoctor) Run(ctx context.Context, con *console.Console) error {
	cfg := config.From(ctx)
	databaseURL := ""
	if cfg != nil {
		databaseURL = cfg.Database.URL
	}
	path := freellmdb.ResolvePath(c.db, databaseURL)
	problems := 0
	warn := func(format string, args ...any) {
		problems++
		con.Warnf(format, args...)
	}
	ok := func(format string, args ...any) { con.Successf(format, args...) }
	info := func(format string, args ...any) { con.Linef(format, args...) }

	info("GoLLM-API doctor")
	info("Base de datos: %s", path)
	if st, err := os.Stat(path); err != nil {
		warn("La BD no existe todavía: ejecuta gollm:setup para crearla y migrarla.")
		return fmt.Errorf("gollm:doctor: %d problema(s)", problems)
	} else {
		ok("BD presente (%d bytes).", st.Size())
	}
	db, err := freellmdb.Open(path)
	if err != nil {
		return err
	}
	defer db.Close()
	if err := db.PingContext(ctx); err != nil {
		warn("SQLite no responde: %v", err)
		return fmt.Errorf("gollm:doctor: %d problema(s)", problems)
	}
	ok("SQLite responde.")

	count := func(query string, args ...any) int64 {
		var n sql.NullInt64
		_ = db.QueryRowContext(ctx, query, args...).Scan(&n)
		return n.Int64
	}
	setting := func(key string) string {
		var v string
		_ = db.QueryRowContext(ctx, "SELECT value FROM settings WHERE key = ?", key).Scan(&v)
		return strings.TrimSpace(v)
	}

	migrations := count("SELECT COUNT(*) FROM migrations")
	if migrations == 0 {
		warn("Sin migraciones registradas: ejecuta gollm:setup.")
	} else {
		ok("Migraciones aplicadas: %d.", migrations)
	}
	for _, table := range []string{"api_keys", "models", "fallback_config", "profiles",
		"profile_models", "requests", "request_attempts", "settings", "users",
		"rate_limit_cooldowns", "catalog_model_tombstones", "model_egress", "server_logs"} {
		if count("SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?", table) == 0 {
			warn("Falta la tabla %s (migraciones incompletas).", table)
		}
	}
	keys := count("SELECT COUNT(*) FROM api_keys")
	keysEnabled := count("SELECT COUNT(*) FROM api_keys WHERE enabled = 1")
	keysInvalid := count("SELECT COUNT(*) FROM api_keys WHERE status = 'invalid'")
	models := count("SELECT COUNT(*) FROM models")
	modelsEnabled := count("SELECT COUNT(*) FROM models WHERE enabled = 1")
	users := count("SELECT COUNT(*) FROM users")
	info("Keys: %d (%d habilitadas, %d inválidas). Modelos: %d (%d habilitados). Usuarios: %d.",
		keys, keysEnabled, keysInvalid, models, modelsEnabled, users)
	if keysEnabled == 0 {
		warn("No hay keys habilitadas: añade una en Claves API.")
	}
	if modelsEnabled == 0 {
		warn("No hay modelos habilitados: revisa Modelos o ejecuta el descubrimiento.")
	}
	if users == 0 {
		warn("No hay usuario admin: crea uno con gollm:create-admin.")
	}
	if setting("unified_api_key") == "" {
		warn("Falta la key unificada en settings.")
	} else {
		ok("Key unificada presente (no se muestra).")
	}
	// Cifrado: solo presencia/fuente, nunca el valor.
	switch {
	case os.Getenv("ENCRYPTION_KEY") != "":
		if len(strings.TrimSpace(os.Getenv("ENCRYPTION_KEY"))) == 64 {
			ok("ENCRYPTION_KEY presente con longitud correcta (no se muestra).")
		} else {
			warn("ENCRYPTION_KEY presente pero no tiene 64 caracteres hex.")
		}
	default:
		keyFile := filepath.Join(filepath.Dir(path), ".encryption-key")
		if _, err := os.Stat(keyFile); err == nil {
			ok("Clave de cifrado en archivo junto a la BD (no se muestra).")
			if os.Getenv("APP_ENV") == "production" {
				warn("En producción define ENCRYPTION_KEY en el entorno.")
			}
		} else {
			warn("Sin ENCRYPTION_KEY ni .encryption-key: las keys guardadas no descifrarán.")
		}
	}
	cooldowns := count("SELECT COUNT(*) FROM rate_limit_cooldowns WHERE expires_at_ms > strftime('%s','now') * 1000")
	tombstones := count("SELECT COUNT(*) FROM catalog_model_tombstones")
	logs := count("SELECT COUNT(*) FROM server_logs")
	info("Cooldowns vigentes: %d. Tombstones: %d. Logs: %d.", cooldowns, tombstones, logs)
	// Proxy: solo enmascarado.
	proxyKeys := count("SELECT COUNT(*) FROM api_keys WHERE proxy_encrypted IS NOT NULL AND proxy_encrypted <> ''")
	proxyModels := count("SELECT COUNT(*) FROM model_egress")
	if raw := setting(llmapi.GlobalProxySetting); raw != "" {
		if plain, err := llmapi.DecodeGlobalProxy(raw); err == nil {
			info("Proxy global: %s. Por key: %d. Por modelo: %d.", llmapi.MaskProxyURL(plain), proxyKeys, proxyModels)
		} else {
			warn("Proxy global guardado pero no descifra.")
		}
	} else if raw := setting(llmapi.LegacyProxySetting); raw != "" {
		info("Proxy global heredado: %s. Por key: %d. Por modelo: %d.", llmapi.MaskProxyURL(raw), proxyKeys, proxyModels)
	} else {
		info("Sin proxy global. Por key: %d. Por modelo: %d.", proxyKeys, proxyModels)
	}
	// Ranking sin duplicados.
	if data, err := os.ReadFile("ranking-modelos.txt"); err == nil {
		seen := map[string]int{}
		dups := 0
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			name := strings.Fields(line)[0]
			seen[name]++
			if seen[name] == 2 {
				dups++
			}
		}
		if dups > 0 {
			warn("ranking-modelos.txt tiene %d modelo(s) duplicado(s).", dups)
		} else {
			ok("ranking-modelos.txt sin duplicados (%d modelos).", len(seen))
		}
	} else {
		info("ranking-modelos.txt no está en el directorio actual; se omite su revisión.")
	}
	if os.Getenv("APP_DEBUG") == "true" {
		warn("APP_DEBUG=true: apágalo antes de exponer el servidor.")
	}
	if os.Getenv("APP_ENV") == "local" || os.Getenv("APP_ENV") == "" {
		info("APP_ENV local/sin definir: correcto en casa, no para VPS público.")
	}
	if problems > 0 {
		return fmt.Errorf("gollm:doctor: %d problema(s) por revisar", problems)
	}
	ok("Doctor sin problemas graves.")
	return nil
}
