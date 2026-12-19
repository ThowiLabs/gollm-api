package admin

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"go.laravel.com/db"

	"halogenhq.dev/halogen/action"

	"app/internal/llmapi"
	"app/models"
)

// Block 2 panel actions: reorder/toggle the auto chain and profile
// chains, and probe a provider key. Priorities are swapped with
// the neighbour row (not renumbered), so the rest of the chain —
// including rows the original seeded — keeps its values.

// swapPriority exchanges priority with the previous (dir<0) or
// next (dir>0) row in table, optionally scoped to one profile.
// Returns false when already at the edge.
func swapPriority(ctx context.Context, table string, scopeProfile *int64, id, priority int64, dir int) (bool, error) {
	if table != "fallback_config" && table != "profile_models" {
		return false, fmt.Errorf("tabla no reordenable: %s", table)
	}
	// Both updates in one transaction: a crash between them
	// used to leave duplicate priorities behind.
	q, err := db.From(ctx).Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() {
		if err != nil {
			_ = q.Rollback(ctx)
		}
	}()
	op, order := ">", "ASC"
	if dir < 0 {
		op, order = "<", "DESC"
	}
	// The neighbour is the next row in (priority, id) order, equal
	// priorities included: a strict priority comparison jumped
	// over every equal-priority row, so Subir/Bajar skipped the
	// rows seeded with the same priority.
	query := "SELECT id, priority FROM " + table +
		" WHERE (priority " + op + " ? OR (priority = ? AND id " + op + " ?))"
	args := []any{priority, priority, id}
	if scopeProfile != nil {
		query += " AND profile_id = ?"
		args = append(args, *scopeProfile)
	}
	query += " ORDER BY priority " + order + ", id " + order + " LIMIT 1"
	var otherID, otherPriority int64
	err = q.QueryRowContext(ctx, query, args...).Scan(&otherID, &otherPriority)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// Equal priorities exist in seeded data; nudge by swapping
	// values and, when equal, stepping this row past the neighbour.
	if otherPriority == priority {
		otherPriority = priority + int64(dir)
	}
	if _, err := q.ExecContext(ctx, "UPDATE "+table+" SET priority = ? WHERE id = ?", otherPriority, id); err != nil {
		return false, err
	}
	if _, err := q.ExecContext(ctx, "UPDATE "+table+" SET priority = ? WHERE id = ?", priority, otherID); err != nil {
		return false, err
	}
	if err := q.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

func authorizeSignedIn(user *models.User) error {
	if user == nil {
		return fmt.Errorf("inicia sesión primero")
	}
	return nil
}

// MoveFallbackUp / Down reorder fallback_config (Orden auto).
type MoveFallbackUp struct{}
type MoveFallbackDown struct{}

func (MoveFallbackUp) Definition(d *action.Definition[models.FallbackEntry, struct{}]) *action.Definition[models.FallbackEntry, struct{}] {
	return d.Label("↑ Subir")
}
func (MoveFallbackDown) Definition(d *action.Definition[models.FallbackEntry, struct{}]) *action.Definition[models.FallbackEntry, struct{}] {
	return d.Label("↓ Bajar")
}
func (MoveFallbackUp) Authorize(_ context.Context, user *models.User, _ *models.FallbackEntry) error {
	return authorizeSignedIn(user)
}
func (MoveFallbackDown) Authorize(_ context.Context, user *models.User, _ *models.FallbackEntry) error {
	return authorizeSignedIn(user)
}
func (MoveFallbackUp) Handle(ctx context.Context, record *models.FallbackEntry, _ *models.User, _ struct{}) (*action.Result, error) {
	return moveFallback(ctx, record, -1)
}
func (MoveFallbackDown) Handle(ctx context.Context, record *models.FallbackEntry, _ *models.User, _ struct{}) (*action.Result, error) {
	return moveFallback(ctx, record, 1)
}
func moveFallback(ctx context.Context, record *models.FallbackEntry, dir int) (*action.Result, error) {
	moved, err := swapPriority(ctx, "fallback_config", nil, record.ID, record.Priority, dir)
	if err != nil {
		return nil, err
	}
	if !moved {
		return action.Success("Ya está en el extremo de la cadena auto"), nil
	}
	return action.Success("Orden auto actualizado: se aplica al instante en el routing"), nil
}

// ToggleFallback flips one fallback_config row's enabled flag.
type ToggleFallback struct{}

func (ToggleFallback) Definition(d *action.Definition[models.FallbackEntry, struct{}]) *action.Definition[models.FallbackEntry, struct{}] {
	return d.LabelFunc(func(_ context.Context, record *models.FallbackEntry) string {
		if record.Enabled {
			return "Deshabilitar en auto"
		}
		return "Habilitar en auto"
	})
}
func (ToggleFallback) Authorize(_ context.Context, user *models.User, _ *models.FallbackEntry) error {
	return authorizeSignedIn(user)
}
func (ToggleFallback) Handle(ctx context.Context, record *models.FallbackEntry, _ *models.User, _ struct{}) (*action.Result, error) {
	_, err := db.From(ctx).ExecContext(ctx,
		"UPDATE fallback_config SET enabled = ? WHERE id = ?", boolToInt(!record.Enabled), record.ID)
	if err != nil {
		return nil, err
	}
	if record.Enabled {
		return action.Success("Fuera de la cadena auto"), nil
	}
	return action.Success("Dentro de la cadena auto"), nil
}

// MoveProfileModelUp / Down + ToggleProfileModel: same, scoped to
// the row's profile.
type MoveProfileModelUp struct{}
type MoveProfileModelDown struct{}
type ToggleProfileModel struct{}

func (MoveProfileModelUp) Definition(d *action.Definition[models.ProfileModel, struct{}]) *action.Definition[models.ProfileModel, struct{}] {
	return d.Label("↑ Subir")
}
func (MoveProfileModelDown) Definition(d *action.Definition[models.ProfileModel, struct{}]) *action.Definition[models.ProfileModel, struct{}] {
	return d.Label("↓ Bajar")
}
func (ToggleProfileModel) Definition(d *action.Definition[models.ProfileModel, struct{}]) *action.Definition[models.ProfileModel, struct{}] {
	return d.LabelFunc(func(_ context.Context, record *models.ProfileModel) string {
		if record.Enabled {
			return "Deshabilitar en el perfil"
		}
		return "Habilitar en el perfil"
	})
}
func (MoveProfileModelUp) Authorize(_ context.Context, user *models.User, _ *models.ProfileModel) error {
	return authorizeSignedIn(user)
}
func (MoveProfileModelDown) Authorize(_ context.Context, user *models.User, _ *models.ProfileModel) error {
	return authorizeSignedIn(user)
}
func (ToggleProfileModel) Authorize(_ context.Context, user *models.User, _ *models.ProfileModel) error {
	return authorizeSignedIn(user)
}
func (MoveProfileModelUp) Handle(ctx context.Context, record *models.ProfileModel, _ *models.User, _ struct{}) (*action.Result, error) {
	return moveProfileModel(ctx, record, -1)
}
func (MoveProfileModelDown) Handle(ctx context.Context, record *models.ProfileModel, _ *models.User, _ struct{}) (*action.Result, error) {
	return moveProfileModel(ctx, record, 1)
}
func moveProfileModel(ctx context.Context, record *models.ProfileModel, dir int) (*action.Result, error) {
	moved, err := swapPriority(ctx, "profile_models", &record.ProfileID, record.ID, record.Priority, dir)
	if err != nil {
		return nil, err
	}
	if !moved {
		return action.Success("Ya está en el extremo del perfil"), nil
	}
	return action.Success("Orden del perfil actualizado"), nil
}
func (ToggleProfileModel) Handle(ctx context.Context, record *models.ProfileModel, _ *models.User, _ struct{}) (*action.Result, error) {
	_, err := db.From(ctx).ExecContext(ctx,
		"UPDATE profile_models SET enabled = ? WHERE id = ?", boolToInt(!record.Enabled), record.ID)
	if err != nil {
		return nil, err
	}
	return action.Success("Perfil actualizado"), nil
}

// TestKey probes one provider key (llmapi.ProbeKey) and persists
// the verdict in the original columns, like the original's health
// pass: status healthy|invalid|error, last_checked_at always,
// last_healthy_at + verification_basis='models_only' only on a
// healthy verdict (never downgrading 'inference_verified'), basis
// cleared on invalid, last_health_error with the diagnostic.
type TestKey struct{}

func (TestKey) Definition(d *action.Definition[models.APIKey, struct{}]) *action.Definition[models.APIKey, struct{}] {
	return d.Label("Probar")
}
func (TestKey) Authorize(_ context.Context, user *models.User, _ *models.APIKey) error {
	return authorizeSignedIn(user)
}
func (TestKey) Handle(ctx context.Context, record *models.APIKey, _ *models.User, _ struct{}) (*action.Result, error) {
	// The record the panel hands over may not carry the encrypted
	// triple (it never travels in props); read the row fresh.
	var key llmapi.Key
	var baseURL sql.NullString
	err := db.From(ctx).QueryRowContext(ctx, `
		SELECT id, platform, label, encrypted_key, iv, auth_tag, base_url
		FROM api_keys WHERE id = ?`, record.ID).
		Scan(&key.ID, &key.Platform, &key.Label, &key.EncryptedKey, &key.IV, &key.AuthTag, &baseURL)
	if err != nil {
		return nil, err
	}
	if baseURL.Valid {
		key.BaseURL = &baseURL.String
	}
	verdict := llmapi.DBService().ProbeKey(ctx, key)
	var healthError any
	if verdict.Error != "" {
		healthError = verdict.Error
	}
	switch verdict.Status {
	case "healthy":
		_, err = db.From(ctx).ExecContext(ctx, `
			UPDATE api_keys SET status = 'healthy', last_health_error = NULL,
				last_checked_at = datetime('now'), last_healthy_at = datetime('now'),
				verification_basis = COALESCE(verification_basis, 'models_only')
			WHERE id = ?`, record.ID)
	case "invalid":
		_, err = db.From(ctx).ExecContext(ctx, `
			UPDATE api_keys SET status = 'invalid', last_health_error = ?,
				last_checked_at = datetime('now'), verification_basis = NULL
			WHERE id = ?`, healthError, record.ID)
	default:
		_, err = db.From(ctx).ExecContext(ctx, `
			UPDATE api_keys SET status = 'error', last_health_error = ?,
				last_checked_at = datetime('now')
			WHERE id = ?`, healthError, record.ID)
	}
	if err != nil {
		return nil, err
	}
	if verdict.Status == "healthy" {
		return action.Success("Key sana: el proveedor la acepta"), nil
	}
	return action.Danger("Key " + verdict.Status + ": " + verdict.Error), nil
}
