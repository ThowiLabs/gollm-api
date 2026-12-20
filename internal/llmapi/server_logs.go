package llmapi

import (
	"context"
	"database/sql"
	"regexp"
	"strings"
	"time"

	"go.laravel.com/db"
)

// Escritura en server_logs del original (§65). Best effort: si la
// tabla no existe en una BD parcial, se ignora. Nunca secretos: se
// redactan Bearer/sk-/user_ y URL con credenciales.

var (
	logBearerRe  = regexp.MustCompile(`(?i)bearer\s+[A-Za-z0-9._\-]+`)
	logKeyRe     = regexp.MustCompile(`\b(?:sk|user|thk|flmurl)_[A-Za-z0-9._\-]+|\bsk-[A-Za-z0-9._\-]+`)
	logURLCredRe = regexp.MustCompile(`://[^/\s:@]+:[^/\s@]+@`)
)

func sanitizeLogMessage(msg string) string {
	msg = logBearerRe.ReplaceAllString(msg, "Bearer ***")
	msg = logKeyRe.ReplaceAllString(msg, "***")
	msg = logURLCredRe.ReplaceAllString(msg, "://***@")
	if len(msg) > 1000 {
		msg = msg[:1000]
	}
	return strings.TrimSpace(msg)
}

// LogEvent inserta una fila en server_logs. Nunca panica: sin
// contexto de aplicación (tests, CLI) simplemente no escribe.
func LogEvent(ctx context.Context, level, source, provider, model, event, message string) {
	defer func() { _ = recover() }()
	if level == "" {
		level = "info"
	}
	_, _ = db.From(ctx).ExecContext(ctx, `
		INSERT INTO server_logs (level, source, provider, model, event, message, created_at_ms)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		level, nullIfEmpty(source), nullIfEmpty(provider), nullIfEmpty(model),
		nullIfEmpty(event), sanitizeLogMessage(message), time.Now().UnixMilli())
}

// LogEventPool igual que LogEvent pero sobre el pool de un scheduler.
func LogEventPool(ctx context.Context, pool *sql.DB, level, source, provider, model, event, message string) {
	if pool == nil {
		return
	}
	if level == "" {
		level = "info"
	}
	_, _ = pool.ExecContext(ctx, `
		INSERT INTO server_logs (level, source, provider, model, event, message, created_at_ms)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		level, nullIfEmpty(source), nullIfEmpty(provider), nullIfEmpty(model),
		nullIfEmpty(event), sanitizeLogMessage(message), time.Now().UnixMilli())
}
