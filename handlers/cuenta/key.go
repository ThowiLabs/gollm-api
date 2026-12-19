package cuenta

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"

	"go.laravel.com/db"
	"go.laravel.com/web"

	"app/internal/freellmdb"
	"app/internal/gollmauth"
	"app/models"
)

// Unified key reveal/regenerate for the Cuenta modal. Halogen's
// action modal can collect the password but its result is a
// notification: there is no supported way to then open a second
// modal with a read-only copyable field (form.TextInput.Copyable
// exists, but pre-filling it would put the clear key in the page
// props before reauth). So the modal is our own HTML here, behind
// the same session and scrypt reauth as before. The clear key is
// only ever in the JSON response to the reauthenticated request:
// never logged, never in the page markup.

func maskedUnifiedKey(r *web.Request) string {
	var unified string
	if err := db.From(r).QueryRowContext(r,
		"SELECT value FROM settings WHERE key = 'unified_api_key'").Scan(&unified); err != nil {
		return "—"
	}
	return freellmdb.MaskKey(unified)
}

func keyJSONError(status int, message string) *web.Response {
	res := web.JSON(map[string]any{"error": message})
	res.WithStatus(status)
	return res
}

// reauthKey verifies the session user and the posted password.
func reauthKey(r *web.Request) (*models.User, *web.Response) {
	user := currentUser(r)
	if user == nil {
		return nil, keyJSONError(http.StatusUnauthorized, "Sesión no válida.")
	}
	var body struct {
		Password string `json:"password"`
	}
	if raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20)); err == nil && len(raw) > 0 {
		_ = json.Unmarshal(raw, &body)
	}
	if body.Password == "" {
		body.Password = r.FormValue("password")
	}
	if body.Password == "" || !gollmauth.VerifyPassword(body.Password, user.PasswordHash) {
		return nil, keyJSONError(http.StatusUnauthorized, "Contraseña incorrecta.")
	}
	return user, nil
}

// RevealKey returns the full unified key after password reauth.
func RevealKey(r *web.Request) *web.Response {
	if _, res := reauthKey(r); res != nil {
		return res
	}
	var unified string
	if err := db.From(r).QueryRowContext(r,
		"SELECT value FROM settings WHERE key = 'unified_api_key'").Scan(&unified); err != nil {
		return web.Fail(err)
	}
	return web.JSON(map[string]any{"key": unified})
}

// RegenerateKey mints a fresh sk- key after password reauth; the
// old key stops working immediately.
func RegenerateKey(r *web.Request) *web.Response {
	if _, res := reauthKey(r); res != nil {
		return res
	}
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return web.Fail(err)
	}
	key := "sk-" + hex.EncodeToString(raw)
	if _, err := db.From(r).ExecContext(r,
		"UPDATE settings SET value = ? WHERE key = 'unified_api_key'", key); err != nil {
		return web.Fail(err)
	}
	return web.JSON(map[string]any{"key": key})
}
