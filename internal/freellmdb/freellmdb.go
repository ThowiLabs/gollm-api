// Package freellmdb ports the original FreeLLMAPI database layer
// (tashfeenahmed/freellmapi, MIT, pinned commit c40b958) to Go so that
// gollm-api opens the very same SQLite file as the original: same tables,
// same columns, same migration filenames and order, same AES-256-GCM
// encryption format. This is the Level B compatibility decision recorded
// in PROYECTO.md section 11.
//
// The runner deliberately replicates the original runner
// (server/src/db/migrate/runner.ts) instead of using Laravel Go's
// migrator: both track applied migrations in a table named "migrations"
// but with different schemas (original: id/filename/applied_at; Laravel:
// id/migration/batch), so sharing one would corrupt the other's state.
//
// Only up() is ported. The original down() functions are mostly trivial
// drops, but several are documented as lossy or irreversible (the legacy
// baseline throws), and nothing in gollm-api rolls back yet. Porting them
// half-heartedly would fake a guarantee the original does not make; see
// PROYECTO.md section 13.
package freellmdb

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

// Migration is one ported original migration. Filename is the exact
// string the original records in the migrations table, .ts suffix
// included. Up receives the transaction the migration runs in and the
// database file path (the baseline needs it to place .encryption-key
// beside the database, exactly like the original).
type Migration struct {
	Filename string
	Up       func(tx *sql.Tx, dbPath string) error
}

// Status mirrors the original MigrationStatus.
type Status struct {
	Filename  string
	Applied   bool
	AppliedAt string
}

// createMigrationsTableSQL is byte-identical to the original runner's.
const createMigrationsTableSQL = `
  CREATE TABLE IF NOT EXISTS migrations (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    filename TEXT NOT NULL UNIQUE,
    applied_at TEXT NOT NULL DEFAULT (datetime('now'))
  )
`

// Open opens the SQLite database at path with the pragmas the app relies
// on. A single connection keeps migration transactions and PRAGMA
// toggles coherent.
func Open(path string) (*sql.DB, error) {
	if dir := filepath.Dir(path); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
	}
	dsn := "file:" + path + "?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// PathFromURL converts a Laravel-style DATABASE_URL (sqlite:storage/x.db
// or sqlite:///abs/x.db) or a bare path into a filesystem path.
func PathFromURL(url string) string {
	s := strings.TrimSpace(url)
	s = strings.TrimPrefix(s, "sqlite://")
	s = strings.TrimPrefix(s, "sqlite:")
	return s
}

// ResolvePath picks the database path like the original and the app:
// explicit flag wins, then FREEAPI_DB_PATH (the original's variable),
// then DATABASE_URL, then the default storage/freeapi.db.
func ResolvePath(flagValue, databaseURL string) string {
	if flagValue != "" {
		return PathFromURL(flagValue)
	}
	if v := os.Getenv("FREEAPI_DB_PATH"); v != "" {
		return v
	}
	if databaseURL != "" {
		if p := PathFromURL(databaseURL); p != "" && p != ":memory:" {
			return p
		}
	}
	return filepath.Join("storage", "freeapi.db")
}

func ensureMigrationsTable(db *sql.DB) error {
	_, err := db.Exec(createMigrationsTableSQL)
	return err
}

func appliedMigrations(db *sql.DB) (map[string]string, error) {
	rows, err := db.Query("SELECT filename, applied_at FROM migrations ORDER BY filename ASC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	applied := map[string]string{}
	for rows.Next() {
		var filename, appliedAt string
		if err := rows.Scan(&filename, &appliedAt); err != nil {
			return nil, err
		}
		applied[filename] = appliedAt
	}
	return applied, rows.Err()
}

// Statuses reports every migration as applied or pending, in order.
func Statuses(db *sql.DB) ([]Status, error) {
	if err := ensureMigrationsTable(db); err != nil {
		return nil, err
	}
	applied, err := appliedMigrations(db)
	if err != nil {
		return nil, err
	}
	statuses := make([]Status, 0, len(All))
	for _, m := range All {
		at, ok := applied[m.Filename]
		statuses = append(statuses, Status{Filename: m.Filename, Applied: ok, AppliedAt: at})
	}
	return statuses, nil
}

// Run applies pending migrations in registry order, each in its own
// transaction together with its migrations-table record, exactly like
// the original runner. limit > 0 applies at most that many pending
// migrations (used to simulate a partially migrated original database
// in tests). It returns the filenames applied by this call.
func Run(ctx context.Context, db *sql.DB, dbPath string, limit int) ([]string, error) {
	if err := ensureMigrationsTable(db); err != nil {
		return nil, err
	}
	applied, err := appliedMigrations(db)
	if err != nil {
		return nil, err
	}
	var done []string
	for _, m := range All {
		if _, ok := applied[m.Filename]; ok {
			continue
		}
		if limit > 0 && len(done) >= limit {
			break
		}
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return done, err
		}
		if err := m.Up(tx, dbPath); err != nil {
			tx.Rollback()
			return done, fmt.Errorf("migration %s: %w", m.Filename, err)
		}
		if _, err := tx.Exec("INSERT INTO migrations (filename) VALUES (?)", m.Filename); err != nil {
			tx.Rollback()
			return done, fmt.Errorf("migration %s: record: %w", m.Filename, err)
		}
		if err := tx.Commit(); err != nil {
			return done, fmt.Errorf("migration %s: commit: %w", m.Filename, err)
		}
		done = append(done, m.Filename)
	}
	return done, nil
}
