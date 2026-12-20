package commands

import (
	"context"
	"database/sql"
	"flag"
	"fmt"

	"go.laravel.com/cache"
	"go.laravel.com/config"
	"go.laravel.com/console"
	"go.laravel.com/session"

	"app/internal/freellmdb"
)

// GollmSetup prepares the shared Level B database for serving: it
// applies any pending original migrations and creates the framework's
// own tables only when a database-backed driver asks for them. With
// the default cookie session driver and memory cache (the VPS
// configuration in .env.example) no framework table is created at
// all, so the file stays exactly the original's schema. If database
// drivers are configured, their tables are created under gollm_*
// names (forced in bootstrap), which the original simply ignores.
type GollmSetup struct {
	db string
}

func (*GollmSetup) Name() string { return "gollm:setup" }
func (*GollmSetup) Description() string {
	return "Apply Level B migrations and create framework tables if configured drivers need them"
}

func (c *GollmSetup) Flags(flags *flag.FlagSet) {
	flags.StringVar(&c.db, "db", "", "SQLite database `path` (default: FREEAPI_DB_PATH, DATABASE_URL, or storage/freeapi.db)")
}

func (c *GollmSetup) Run(ctx context.Context, con *console.Console) error {
	cfg := config.From(ctx)
	databaseURL := ""
	if cfg != nil {
		databaseURL = cfg.Database.URL
	}
	path := freellmdb.ResolvePath(c.db, databaseURL)

	applied, err := ApplyLevelBMigrations(ctx, path)
	if err != nil {
		return err
	}
	if len(applied) == 0 {
		con.Linef("Migraciones Nivel B al día en %s", path)
	} else {
		con.Successf("Migraciones Nivel B: %d aplicadas en %s", len(applied), path)
	}

	if cfg != nil && cfg.Session.Driver == "database" {
		if err := session.CreateTable(ctx); err != nil {
			return fmt.Errorf("gollm:setup: session table %s: %w", cfg.Session.Table, err)
		}
		con.Linef("Framework session table ready: %s", cfg.Session.Table)
	} else {
		con.Line("Session driver is cookie: no framework session table needed")
	}
	if cfg != nil && cfg.Cache.Store == "database" {
		if err := cache.CreateTables(ctx); err != nil {
			return fmt.Errorf("gollm:setup: cache tables: %w", err)
		}
		con.Linef("Framework cache tables ready: %s, %s", cfg.Cache.Table, cfg.Cache.LockTable)
	} else {
		con.Line("Caché en memoria: no hacen falta tablas del framework")
	}
	con.Line("Siguientes pasos: gollm:doctor para diagnosticar; gollm:create-admin si aún no hay usuario; luego arranca el servidor y entra en /login.")
	return nil
}

// ApplyLevelBMigrations opens the database at path and applies the
// pending original migrations. A database whose migrations table has
// the Laravel skeleton schema (id/migration/batch) is rejected with a
// clear message instead of a SQL error: that file is a Phase 0 spike,
// not a Level B database, and silently migrating over it would mix
// two schemas.
func ApplyLevelBMigrations(ctx context.Context, path string) ([]string, error) {
	db, err := freellmdb.Open(path)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	if err := checkMigrationsTable(db); err != nil {
		return nil, err
	}
	return freellmdb.Run(ctx, db, path, 0)
}

func checkMigrationsTable(db *sql.DB) error {
	rows, err := db.Query("PRAGMA table_info(migrations)")
	if err != nil {
		return err
	}
	defer rows.Close()
	columns := map[string]bool{}
	for rows.Next() {
		var cid int
		var name, typ string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			return err
		}
		columns[name] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(columns) > 0 && !columns["filename"] {
		return fmt.Errorf("the migrations table in this database has the Laravel skeleton schema, not the original FreeLLMAPI one; point DATABASE_URL at a Level B database (a fresh file is migrated automatically)")
	}
	return nil
}
