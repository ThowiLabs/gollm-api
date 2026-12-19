package freellmdb

import (
	"database/sql"
	"fmt"
)

// exec runs one statement inside the migration transaction. Multi
// statement SQL (the original's db.exec template literals) works as-is
// with the modernc driver.
func exec(tx *sql.Tx, query string, args ...any) error {
	_, err := tx.Exec(query, args...)
	if err != nil {
		return fmt.Errorf("%s: %w", firstLine(query), err)
	}
	return nil
}

func firstLine(s string) string {
	for i, r := range s {
		if r == '\n' {
			if i > 80 {
				return s[:80]
			}
			return s[:i]
		}
	}
	if len(s) > 80 {
		return s[:80]
	}
	return s
}

// hasColumn mirrors the guard helper repeated across the original
// migrations (PRAGMA table_info).
func hasColumn(tx *sql.Tx, table, column string) (bool, error) {
	rows, err := tx.Query(fmt.Sprintf("PRAGMA table_info(%s)", table))
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, typ string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			return false, err
		}
		if name == column {
			return true, rows.Err()
		}
	}
	return false, rows.Err()
}

func hasTable(tx *sql.Tx, table string) (bool, error) {
	var name string
	err := tx.QueryRow("SELECT name FROM sqlite_master WHERE type = 'table' AND name = ?", table).Scan(&name)
	if err == sql.ErrNoRows {
		return false, nil
	}
	return err == nil, err
}

// addColumnIfMissing adds column with the given definition (type and
// constraints, e.g. "INTEGER" or "TEXT NOT NULL DEFAULT ”") only when
// absent, matching the original guards.
func addColumnIfMissing(tx *sql.Tx, table, column, definition string) error {
	ok, err := hasColumn(tx, table, column)
	if err != nil || ok {
		return err
	}
	return exec(tx, fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", table, column, definition))
}

func dropColumnIfExists(tx *sql.Tx, table, column string) error {
	ok, err := hasColumn(tx, table, column)
	if err != nil || !ok {
		return err
	}
	return exec(tx, fmt.Sprintf("ALTER TABLE %s DROP COLUMN %s", table, column))
}

// queryInt returns a single integer, or found=false when no row matches.
func queryInt(tx *sql.Tx, query string, args ...any) (value int64, found bool, err error) {
	err = tx.QueryRow(query, args...).Scan(&value)
	if err == sql.ErrNoRows {
		return 0, false, nil
	}
	return value, err == nil, err
}

// queryString returns a single string, or found=false when no row matches.
func queryString(tx *sql.Tx, query string, args ...any) (value string, found bool, err error) {
	err = tx.QueryRow(query, args...).Scan(&value)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	return value, err == nil, err
}
