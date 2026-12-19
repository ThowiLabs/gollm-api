package portability

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"app/internal/freellmdb"
)

// Backups replicated from the original services/backups.ts: SQL
// dump format 1 with the fingerprint header, users/sessions/
// url_tokens excluded by policy, migrations/backups internal,
// restore validates format/schema/fingerprint/excluded statements
// before touching anything and snapshots pre-restore first.
// gollm-api adds restore-from-uploaded-file (the original only
// restores by stored id) through the same validation core.

const dumpFormat = 1

var excludedTables = map[string]bool{"users": true, "sessions": true, "url_tokens": true}

func isInternalTable(name string) bool {
	return name == "migrations" || name == "backups" || strings.HasPrefix(name, "sqlite_")
}

// BackupMeta mirrors the original BackupMeta.
type BackupMeta struct {
	ID        int64    `json:"id"`
	Filename  string   `json:"filename"`
	Filesize  int64    `json:"filesize"`
	IsFull    bool     `json:"isFull"`
	Source    string   `json:"source"`
	CreatedAt string   `json:"createdAt"`
	Tables    []string `json:"tables"`
}

// BackupError carries an HTTP status like the original's httpError.
type BackupError struct {
	Status  int
	Message string
}

func (e *BackupError) Error() string { return e.Message }

func httpErr(status int, format string, args ...any) error {
	return &BackupError{Status: status, Message: fmt.Sprintf(format, args...)}
}

// ListBackupTables mirrors listTables.
func ListBackupTables(ctx context.Context, q Querier) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		if !isInternalTable(name) && !excludedTables[name] {
			out = append(out, name)
		}
	}
	return out, rows.Err()
}

// SchemaVersion mirrors schemaVersion.
func SchemaVersion(ctx context.Context, q Querier) (string, error) {
	rows, err := q.QueryContext(ctx, `SELECT filename FROM migrations ORDER BY filename`)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	count := 0
	latest := "(none)"
	for rows.Next() {
		if err := rows.Scan(&latest); err != nil {
			return "", err
		}
		count++
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	return fmt.Sprintf("%d migrations, latest %s", count, latest), nil
}

func currentFingerprint() string {
	if fp := freellmdb.EncryptionKeyFingerprint(); fp != "" {
		return fp
	}
	return "none"
}

// DBPathOf reads the main database file from PRAGMA database_list.
func DBPathOf(ctx context.Context, q Querier) (string, error) {
	rows, err := q.QueryContext(ctx, `PRAGMA database_list`)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	for rows.Next() {
		var seq int
		var name, file string
		if err := rows.Scan(&seq, &name, &file); err != nil {
			return "", err
		}
		if name == "main" {
			return file, nil
		}
	}
	return "", rows.Err()
}

func isInside(root, target string) bool {
	if target == root {
		return true
	}
	return strings.HasPrefix(target, root+string(filepath.Separator))
}

// ResolveBackupDir mirrors resolveBackupDir confinement.
func ResolveBackupDir(dbPath, override string) (string, error) {
	root, err := filepath.Abs(filepath.Dir(dbPath))
	if err != nil {
		return "", err
	}
	dir := filepath.Join(root, "backups")
	if strings.TrimSpace(override) != "" {
		dir = filepath.Join(root, override)
		if filepath.IsAbs(override) {
			dir = filepath.Clean(override)
		}
	}
	dir = filepath.Clean(dir)
	if !isInside(root, dir) {
		return "", httpErr(400, "backupPath must stay inside the database directory (%s)", root)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	if realRoot, err := filepath.EvalSymlinks(root); err == nil {
		if realDir, err := filepath.EvalSymlinks(dir); err == nil && !isInside(realRoot, realDir) {
			return "", httpErr(400, "backupPath resolves outside the database directory (%s)", realRoot)
		}
	}
	return dir, nil
}

// BackupSchedule mirrors the original schedule setting.
type BackupSchedule struct {
	Enabled      bool   `json:"enabled"`
	Time         string `json:"time"`
	IntervalDays int    `json:"intervalDays"`
	BackupPath   string `json:"backupPath"`
}

var scheduleTimeRe = regexp.MustCompile(`^\d{2}:\d{2}$`)

// ReadBackupSchedule mirrors readBackupSchedule.
func ReadBackupSchedule(ctx context.Context, q Querier) BackupSchedule {
	schedule := BackupSchedule{Enabled: false, Time: "03:00", IntervalDays: 1, BackupPath: ""}
	var raw string
	if err := q.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'backup_schedule'`).Scan(&raw); err != nil {
		return schedule
	}
	var parsed BackupSchedule
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return schedule
	}
	schedule.Enabled = parsed.Enabled
	if scheduleTimeRe.MatchString(parsed.Time) {
		schedule.Time = parsed.Time
	}
	if parsed.IntervalDays >= 1 {
		schedule.IntervalDays = parsed.IntervalDays
	}
	schedule.BackupPath = parsed.BackupPath
	return schedule
}

// WriteBackupSchedule mirrors writeBackupSchedule.
func WriteBackupSchedule(ctx context.Context, q Querier, schedule BackupSchedule) error {
	raw, err := json.Marshal(schedule)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, `
		INSERT INTO settings (key, value) VALUES ('backup_schedule', ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, string(raw))
	return err
}

func sqliteEscape(value any) string {
	switch v := value.(type) {
	case nil:
		return "NULL"
	case int64:
		return strconv.FormatInt(v, 10)
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return "NULL"
		}
		return strconv.FormatFloat(v, 'g', -1, 64)
	case []byte:
		return "X'" + hex.EncodeToString(v) + "'"
	case string:
		return "'" + strings.ReplaceAll(v, "'", "''") + "'"
	default:
		return "'" + strings.ReplaceAll(fmt.Sprint(v), "'", "''") + "'"
	}
}

var createTableRe = regexp.MustCompile(`(?i)^CREATE TABLE`)

// DumpSQL renders the dump body exactly like sqliteDump.
func DumpSQL(ctx context.Context, q Querier, tables []string, createdAt string) (string, error) {
	schema, err := SchemaVersion(ctx, q)
	if err != nil {
		return "", err
	}
	header := strings.Join([]string{
		"-- freellmapi database backup",
		fmt.Sprintf("-- format: %d", dumpFormat),
		"-- created: " + createdAt,
		"-- schema: " + schema,
		"-- key-fingerprint: " + currentFingerprint(),
		"-- tables: " + strings.Join(tables, ", "),
		"-- excluded by policy: users, sessions, url_tokens",
		"",
	}, "\n")
	lines := []string{header}
	for _, table := range tables {
		var createSQL sql.NullString
		err := q.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type = 'table' AND name = ?`, table).Scan(&createSQL)
		if err == nil && createSQL.Valid && createSQL.String != "" {
			lines = append(lines, createTableRe.ReplaceAllString(createSQL.String, "CREATE TABLE IF NOT EXISTS")+";")
		}
		cols, err := tableColumns(ctx, q, table)
		if err != nil {
			return "", err
		}
		rows, err := q.QueryContext(ctx, `SELECT * FROM "`+table+`"`)
		if err != nil {
			return "", err
		}
		var valueRows []string
		for rows.Next() {
			holders := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range holders {
				ptrs[i] = &holders[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				rows.Close()
				return "", err
			}
			escaped := make([]string, len(cols))
			for i, v := range holders {
				escaped[i] = sqliteEscape(v)
			}
			valueRows = append(valueRows, "("+strings.Join(escaped, ", ")+")")
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return "", err
		}
		dumpLines := []string{`DELETE FROM "` + table + `";`}
		if len(valueRows) > 0 {
			quoted := make([]string, len(cols))
			for i, c := range cols {
				quoted[i] = `"` + c + `"`
			}
			dumpLines = append(dumpLines, `INSERT INTO "`+table+`" (`+strings.Join(quoted, ", ")+") VALUES\n  "+strings.Join(valueRows, ",\n  ")+";")
		}
		lines = append(lines, strings.Join(dumpLines, "\n"))
	}
	return strings.Join(lines, "\n") + "\n", nil
}

func tableColumns(ctx context.Context, q Querier, table string) ([]string, error) {
	rows, err := q.QueryContext(ctx, `PRAGMA table_info("`+table+`")`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var cid int
		var name, typ string
		var notNull, pk int
		var dflt any
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			return nil, err
		}
		cols = append(cols, name)
	}
	return cols, rows.Err()
}

// CreateBackup mirrors createBackup, including the auto-dump
// retention prune after the insert (scheduler.go).
func CreateBackup(ctx context.Context, q Querier, dbPath string, tables []string, source string) (BackupMeta, error) {
	available, err := ListBackupTables(ctx, q)
	if err != nil {
		return BackupMeta{}, err
	}
	availableSet := map[string]bool{}
	for _, t := range available {
		availableSet[t] = true
	}
	var requested []string
	for _, t := range tables {
		if availableSet[t] {
			requested = append(requested, t)
		}
	}
	isFull := len(requested) == 0
	selected := requested
	if isFull {
		selected = available
	}
	if len(selected) == 0 {
		return BackupMeta{}, httpErr(400, "No tables to backup")
	}
	if source == "" {
		source = "manual"
	}
	now := time.Now().UTC()
	createdAt := now.Format("2006-01-02T15:04:05.000Z")
	stamp := now.Format("20060102-150405")
	prefix := source
	if source == "scheduled" {
		prefix = "auto-backup"
	} else if source == "manual" {
		prefix = "backup"
	}
	random := make([]byte, 3)
	if _, err := rand.Read(random); err != nil {
		return BackupMeta{}, err
	}
	filename := fmt.Sprintf("%s-%s-%s.sql", prefix, stamp, hex.EncodeToString(random))
	schedule := ReadBackupSchedule(ctx, q)
	dir, err := ResolveBackupDir(dbPath, schedule.BackupPath)
	if err != nil {
		return BackupMeta{}, err
	}
	filepath := filepath.Join(dir, filename)
	dump, err := DumpSQL(ctx, q, selected, createdAt)
	if err != nil {
		return BackupMeta{}, err
	}
	if err := os.WriteFile(filepath, []byte(dump), 0o600); err != nil {
		return BackupMeta{}, err
	}
	info, err := os.Stat(filepath)
	if err != nil {
		return BackupMeta{}, err
	}
	tablesJSON, _ := json.Marshal(selected)
	isFullInt := 0
	if isFull {
		isFullInt = 1
	}
	res, err := q.ExecContext(ctx, `
		INSERT INTO backups (filename, filepath, filesize, is_full, source, created_at, tables_json)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, filename, filepath, info.Size(), isFullInt, source, createdAt, string(tablesJSON))
	if err != nil {
		return BackupMeta{}, err
	}
	id, _ := res.LastInsertId()
	meta := BackupMeta{ID: id, Filename: filename, Filesize: info.Size(), IsFull: isFull, Source: source, CreatedAt: createdAt, Tables: selected}
	// Writing a dump is the moment the auto-dump pile needs
	// re-checking (original #1675): prune scheduled/pre-update
	// dumps past the retention cap. Never fails the backup that
	// just succeeded; manual/pre-restore dumps are never pruned.
	PruneAutoDumps(ctx, q, dbPath, AutoDumpRetention(ctx, q))
	return meta, nil
}

type backupRow struct {
	meta     BackupMeta
	filepath sql.NullString
}

func scanBackupRow(rows *sql.Rows) (backupRow, error) {
	var r backupRow
	var isFull int
	var tablesJSON string
	if err := rows.Scan(&r.meta.ID, &r.meta.Filename, &r.filepath, &r.meta.Filesize, &isFull, &r.meta.Source, &r.meta.CreatedAt, &tablesJSON); err != nil {
		return r, err
	}
	r.meta.IsFull = isFull == 1
	switch r.meta.Source {
	case "manual", "scheduled", "pre-restore", "pre-update":
	default:
		r.meta.Source = "manual"
	}
	var tables []string
	if err := json.Unmarshal([]byte(tablesJSON), &tables); err == nil {
		r.meta.Tables = tables
	} else {
		r.meta.Tables = []string{}
	}
	return r, nil
}

const backupColumns = `id, filename, filepath, filesize, is_full, source, created_at, tables_json`

// ListBackups mirrors listBackups.
func ListBackups(ctx context.Context, q Querier, page, pageSize int) ([]BackupMeta, int, error) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 {
		pageSize = 20
	}
	if pageSize > 200 {
		pageSize = 200
	}
	var total int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM backups`).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := q.QueryContext(ctx, `SELECT `+backupColumns+` FROM backups ORDER BY id DESC LIMIT ? OFFSET ?`, pageSize, (page-1)*pageSize)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	items := []BackupMeta{}
	for rows.Next() {
		r, err := scanBackupRow(rows)
		if err != nil {
			return nil, 0, err
		}
		items = append(items, r.meta)
	}
	return items, total, rows.Err()
}

func readBackupRecord(ctx context.Context, q Querier, id int64) (backupRow, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+backupColumns+` FROM backups WHERE id = ?`, id)
	if err != nil {
		return backupRow{}, err
	}
	defer rows.Close()
	if !rows.Next() {
		return backupRow{}, httpErr(404, "Backup not found")
	}
	return scanBackupRow(rows)
}

func backupFilePath(ctx context.Context, q Querier, dbPath string, row backupRow) (string, error) {
	root, err := filepath.Abs(filepath.Dir(dbPath))
	if err != nil {
		return "", err
	}
	var candidate string
	if row.filepath.Valid && row.filepath.String != "" {
		candidate, err = filepath.Abs(row.filepath.String)
		if err != nil {
			return "", err
		}
	} else {
		schedule := ReadBackupSchedule(ctx, q)
		dir, err := ResolveBackupDir(dbPath, schedule.BackupPath)
		if err != nil {
			return "", err
		}
		candidate = filepath.Join(dir, row.meta.Filename)
	}
	if !isInside(root, candidate) {
		return "", httpErr(400, "Backup file lies outside the database directory")
	}
	return candidate, nil
}

// GetBackupFile mirrors getBackupFile.
func GetBackupFile(ctx context.Context, q Querier, dbPath string, id int64) (string, string, error) {
	row, err := readBackupRecord(ctx, q, id)
	if err != nil {
		return "", "", err
	}
	path, err := backupFilePath(ctx, q, dbPath, row)
	if err != nil {
		return "", "", err
	}
	if _, err := os.Stat(path); err != nil {
		return "", "", httpErr(404, "Backup file is missing")
	}
	return path, row.meta.Filename, nil
}

// DeleteBackup mirrors deleteBackup.
func DeleteBackup(ctx context.Context, q Querier, dbPath string, id int64) error {
	row, err := readBackupRecord(ctx, q, id)
	if err != nil {
		return err
	}
	path, err := backupFilePath(ctx, q, dbPath, row)
	if err != nil {
		return err
	}
	_ = os.Remove(path)
	_, err = q.ExecContext(ctx, `DELETE FROM backups WHERE id = ?`, id)
	return err
}

type dumpHeader struct {
	format         int
	schema         string
	keyFingerprint string
	tables         []string
}

func readHeaderField(sqlText, field string) (string, bool) {
	re := regexp.MustCompile(`(?m)^--\s*` + regexp.QuoteMeta(field) + `:\s*(.*)$`)
	m := re.FindStringSubmatch(sqlText)
	if m == nil {
		return "", false
	}
	return strings.TrimSpace(m[1]), true
}

func parseDumpHeader(sqlText string) (dumpHeader, error) {
	formatStr, _ := readHeaderField(sqlText, "format")
	format, err := strconv.Atoi(formatStr)
	schema, hasSchema := readHeaderField(sqlText, "schema")
	fingerprint, hasFingerprint := readHeaderField(sqlText, "key-fingerprint")
	tablesLine, _ := readHeaderField(sqlText, "tables")
	if err != nil || !hasSchema || !hasFingerprint {
		return dumpHeader{}, httpErr(400, "This file is not a freellmapi backup (its header is missing or damaged).")
	}
	var tables []string
	for _, t := range strings.Split(tablesLine, ",") {
		if t = strings.TrimSpace(t); t != "" {
			tables = append(tables, t)
		}
	}
	return dumpHeader{format: format, schema: schema, keyFingerprint: fingerprint, tables: tables}, nil
}

var excludedStatementRe = regexp.MustCompile(`(?i)\b(?:INSERT(?:\s+OR\s+\w+)?\s+INTO|REPLACE\s+INTO|DELETE\s+FROM|UPDATE(?:\s+OR\s+\w+)?|DROP\s+TABLE)\s+(?:"?main"?\s*\.\s*)?"?(?:users|sessions|url_tokens)"?\b`)

var literalTokenRe = regexp.MustCompile(`"(?:[^"]|"")*"|'(?:[^']|'')*'|--[^\n]*|/\*[\s\S]*?\*/`)

func withoutLiterals(sqlText string) string {
	return literalTokenRe.ReplaceAllStringFunc(sqlText, func(token string) string {
		switch token[0] {
		case '"':
			return token
		case '\'':
			return "''"
		default:
			return " "
		}
	})
}

// ValidateDump runs every pre-restore check the original runs.
func ValidateDump(ctx context.Context, q Querier, sqlText string) (dumpHeader, error) {
	header, err := parseDumpHeader(sqlText)
	if err != nil {
		return header, err
	}
	if header.format != dumpFormat {
		return header, httpErr(409, "This backup uses dump format %d; this server reads format %d.", header.format, dumpFormat)
	}
	current, err := SchemaVersion(ctx, q)
	if err != nil {
		return header, err
	}
	if header.schema != current {
		return header, httpErr(409, "This backup was taken at a different schema version (backup: %s; database: %s). Restore it into a server running the matching version.", header.schema, current)
	}
	fingerprint := currentFingerprint()
	if header.keyFingerprint != fingerprint {
		return header, httpErr(409, "This backup was written under a different ENCRYPTION_KEY (backup: %s; server: %s). The stored provider keys could not be decrypted. Restore it on the server that holds the original key.", header.keyFingerprint, fingerprint)
	}
	offending := ""
	for _, t := range header.tables {
		if excludedTables[t] {
			offending = t
			break
		}
	}
	if offending != "" || excludedStatementRe.MatchString(withoutLiterals(sqlText)) {
		if offending == "" {
			offending = "an account or session table"
		}
		return header, httpErr(400, "This backup writes to %s, which backups never include. Refusing to restore it.", offending)
	}
	return header, nil
}

// splitSQLStatements splits a dump into statements, respecting
// quoted literals/identifiers and comments.
func splitSQLStatements(sqlText string) []string {
	var statements []string
	var cur strings.Builder
	i := 0
	flush := func() {
		if s := strings.TrimSpace(cur.String()); s != "" {
			statements = append(statements, s)
		}
		cur.Reset()
	}
	for i < len(sqlText) {
		ch := sqlText[i]
		switch {
		case ch == '\'' || ch == '"':
			quote := ch
			cur.WriteByte(ch)
			i++
			for i < len(sqlText) {
				cur.WriteByte(sqlText[i])
				if sqlText[i] == quote {
					if i+1 < len(sqlText) && sqlText[i+1] == quote {
						cur.WriteByte(sqlText[i+1])
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
		case ch == '-' && i+1 < len(sqlText) && sqlText[i+1] == '-':
			for i < len(sqlText) && sqlText[i] != '\n' {
				cur.WriteByte(sqlText[i])
				i++
			}
		case ch == '/' && i+1 < len(sqlText) && sqlText[i+1] == '*':
			for i+1 < len(sqlText) && !(sqlText[i] == '*' && sqlText[i+1] == '/') {
				cur.WriteByte(sqlText[i])
				i++
			}
			if i+1 < len(sqlText) {
				cur.WriteString("*/")
				i += 2
			}
		case ch == ';':
			cur.WriteByte(ch)
			i++
			flush()
		default:
			cur.WriteByte(ch)
			i++
		}
	}
	flush()
	return statements
}

// RestoreDump validates, snapshots, and restores one dump text.
// pool must be the database's *sql.DB so the whole restore runs on
// one connection (PRAGMA foreign_keys is per-connection).
func RestoreDump(ctx context.Context, pool *sql.DB, dbPath, sqlText string) (BackupMeta, error) {
	header, err := ValidateDump(ctx, pool, sqlText)
	if err != nil {
		return BackupMeta{}, err
	}
	snapshot, err := CreateBackup(ctx, pool, dbPath, nil, "pre-restore")
	if err != nil {
		return BackupMeta{}, err
	}
	conn, err := pool.Conn(ctx)
	if err != nil {
		return snapshot, err
	}
	defer conn.Close()
	var fkWasOn int
	_ = conn.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&fkWasOn)
	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
		return snapshot, err
	}
	defer func() {
		if fkWasOn == 1 {
			_, _ = conn.ExecContext(ctx, `PRAGMA foreign_keys = ON`)
		}
	}()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return snapshot, err
	}
	rollback := func(cause error) (BackupMeta, error) {
		_ = tx.Rollback()
		return snapshot, httpErr(400, "Restore failed and was rolled back; the database is unchanged (%s). A snapshot of the current data was saved as %s.", cause.Error(), snapshot.Filename)
	}
	type trigger struct{ name, sql string }
	var triggers []trigger
	if len(header.tables) > 0 {
		placeholders := make([]string, len(header.tables))
		args := make([]any, len(header.tables))
		for i, t := range header.tables {
			placeholders[i] = "?"
			args[i] = t
		}
		rows, err := tx.QueryContext(ctx, `SELECT name, sql FROM sqlite_master WHERE type = 'trigger' AND tbl_name IN (`+strings.Join(placeholders, ", ")+`)`, args...)
		if err != nil {
			return rollback(err)
		}
		for rows.Next() {
			var tr trigger
			if err := rows.Scan(&tr.name, &tr.sql); err != nil {
				rows.Close()
				return rollback(err)
			}
			triggers = append(triggers, tr)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return rollback(err)
		}
	}
	for _, tr := range triggers {
		if _, err := tx.ExecContext(ctx, `DROP TRIGGER "`+tr.name+`"`); err != nil {
			return rollback(err)
		}
	}
	for _, statement := range splitSQLStatements(sqlText) {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return rollback(err)
		}
	}
	for _, tr := range triggers {
		if _, err := tx.ExecContext(ctx, tr.sql); err != nil {
			return rollback(err)
		}
	}
	if err := tx.Commit(); err != nil {
		return snapshot, httpErr(400, "Restore failed and was rolled back; the database is unchanged (%s). A snapshot of the current data was saved as %s.", err.Error(), snapshot.Filename)
	}
	return snapshot, nil
}

// RestoreBackupByID mirrors restoreBackup.
func RestoreBackupByID(ctx context.Context, pool *sql.DB, dbPath string, id int64) (BackupMeta, BackupMeta, error) {
	row, err := readBackupRecord(ctx, pool, id)
	if err != nil {
		return BackupMeta{}, BackupMeta{}, err
	}
	path, err := backupFilePath(ctx, pool, dbPath, row)
	if err != nil {
		return BackupMeta{}, BackupMeta{}, err
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return BackupMeta{}, BackupMeta{}, httpErr(404, "Backup file is missing")
	}
	snapshot, err := RestoreDump(ctx, pool, dbPath, string(content))
	if err != nil {
		return BackupMeta{}, snapshot, err
	}
	return row.meta, snapshot, nil
}
