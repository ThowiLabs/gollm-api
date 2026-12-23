package portability

// Configuración global (§73): mueve providers, claves, modelos,
// perfiles y ajustes a una instancia limpia. El payload JSON lleva
// las claves descifradas de la instancia origen para re-cifrarlas
// con la ENCRYPTION_KEY destino, así que el archivo siempre viaja
// cifrado con contraseña (scrypt + AES-256-GCM) y nunca se imprime
// una clave en preview, logs ni respuestas.

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"golang.org/x/crypto/scrypt"

	"app/internal/freellmdb"
	"app/internal/llmapi"
)

const (
	globalConfigFormat  = "gollm-global-config"
	globalConfigVersion = 1
)

// Tablas de configuración en orden de importación (padres antes
// que hijos). Fuera: usuarios/sesiones, historial, uso, cooldowns,
// caché, playground y backups.
var globalConfigTables = []string{
	"profiles", "api_keys", "models", "embedding_models",
	"media_models", "fallback_config", "profile_models", "settings",
	"client_profiles", "model_overrides", "model_egress",
	"quirks", "quirk_targets", "catalog_model_tombstones",
	"custom_model_tombstones",
}

// Ajustes que no viajan: la clave de cifrado de la instancia, el
// intento de login efímero y contadores transitorios.
var globalConfigExcludedSettings = map[string]bool{
	"encryption_key": true, "gollm_commandcode_login": true,
	"gollm_health_transient_failures": true, "gollm_discovery_last": true,
}

type globalConfigPayload struct {
	Format    string                      `json:"format"`
	Version   int                         `json:"version"`
	CreatedAt string                      `json:"createdAt"`
	Tables    map[string][]map[string]any `json:"tables"`
}

type globalConfigEnvelope struct {
	Format     string `json:"format"`
	Version    int    `json:"version"`
	KDF        string `json:"kdf"`
	Salt       string `json:"salt"`
	Cipher     string `json:"cipher"`
	Nonce      string `json:"nonce"`
	Ciphertext string `json:"ciphertext"`
}

// GlobalConfigPreview resume sin secretos.
type GlobalConfigPreview struct {
	CreatedAt string         `json:"createdAt"`
	Counts    map[string]int `json:"counts"`
	Providers []string       `json:"providers"`
	Warnings  []string       `json:"warnings"`
}

func globalConfigKey(password string, salt []byte) ([]byte, error) {
	if len([]rune(password)) < 8 {
		return nil, httpErr(400, "La contraseña del archivo debe tener al menos 8 caracteres.")
	}
	return scrypt.Key([]byte(password), salt, 32768, 8, 1, 32)
}

func existingTables(ctx context.Context, q Querier) (map[string]bool, error) {
	rows, err := q.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type='table'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out[name] = true
	}
	return out, rows.Err()
}

func readTableRows(ctx context.Context, q Querier, table string) ([]map[string]any, error) {
	cols, err := tableColumns(ctx, q, table)
	if err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `SELECT * FROM "`+table+`"`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		holders := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range holders {
			ptrs[i] = &holders[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		row := map[string]any{}
		for i, c := range cols {
			if b, ok := holders[i].([]byte); ok {
				row[c] = string(b)
			} else {
				row[c] = holders[i]
			}
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func strVal(row map[string]any, key string) string {
	if v, ok := row[key].(string); ok {
		return v
	}
	return ""
}

// transformForExport descifra secretos de instancia para que el
// destino los re-cifre con su propia ENCRYPTION_KEY.
func transformForExport(table string, row map[string]any) error {
	if enc := strVal(row, "encrypted_key"); enc != "" {
		plain, err := freellmdb.DecryptSecret(enc, strVal(row, "iv"), strVal(row, "auth_tag"))
		if err != nil {
			return httpErr(409, "Una clave guardada no se pudo descifrar; revisa Claves API antes de exportar la configuración global.")
		}
		row["plain_key"] = plain
	}
	delete(row, "encrypted_key")
	delete(row, "iv")
	delete(row, "auth_tag")
	if enc := strVal(row, "proxy_encrypted"); enc != "" {
		plain, err := freellmdb.DecryptSecret(enc, strVal(row, "proxy_iv"), strVal(row, "proxy_auth_tag"))
		if err != nil {
			return httpErr(409, "Un proxy guardado no se pudo descifrar; revísalo en Ajustes antes de exportar.")
		}
		row["proxy_url"] = plain
	}
	delete(row, "proxy_encrypted")
	delete(row, "proxy_iv")
	delete(row, "proxy_auth_tag")
	if table == "settings" {
		switch strVal(row, "key") {
		case llmapi.GlobalProxySetting:
			if raw := strVal(row, "value"); raw != "" {
				plain, err := llmapi.DecodeGlobalProxy(raw)
				if err != nil {
					return httpErr(409, "El proxy global guardado no se pudo descifrar; revísalo en Ajustes antes de exportar.")
				}
				row["value"] = plain
				row["_plain_proxy"] = true
			}
		case settingOIDCConfig:
			var doc map[string]any
			if json.Unmarshal([]byte(strVal(row, "value")), &doc) == nil {
				if sec, ok := doc["clientSecretEncrypted"].(map[string]any); ok {
					plain, err := freellmdb.DecryptSecret(
						fmt.Sprint(sec["encrypted"]), fmt.Sprint(sec["iv"]), fmt.Sprint(sec["authTag"]))
					if err != nil {
						return httpErr(409, "El secreto OIDC guardado no se pudo descifrar.")
					}
					doc["clientSecret"] = plain
					delete(doc, "clientSecretEncrypted")
					encoded, _ := json.Marshal(doc)
					row["value"] = string(encoded)
					row["_plain_oidc"] = true
				}
			}
		}
	}
	return nil
}

// ExportGlobalConfig devuelve el archivo cifrado listo para bajar.
func ExportGlobalConfig(ctx context.Context, q Querier, filePassword string) ([]byte, string, error) {
	existing, err := existingTables(ctx, q)
	if err != nil {
		return nil, "", err
	}
	payload := globalConfigPayload{
		Format: globalConfigFormat, Version: globalConfigVersion,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
		Tables:    map[string][]map[string]any{},
	}
	for _, table := range globalConfigTables {
		if !existing[table] {
			continue
		}
		rows, err := readTableRows(ctx, q, table)
		if err != nil {
			return nil, "", err
		}
		kept := []map[string]any{}
		for _, row := range rows {
			if table == "settings" && globalConfigExcludedSettings[strVal(row, "key")] {
				continue
			}
			if err := transformForExport(table, row); err != nil {
				return nil, "", err
			}
			kept = append(kept, row)
		}
		payload.Tables[table] = kept
	}
	plain, err := json.Marshal(payload)
	if err != nil {
		return nil, "", err
	}
	salt := make([]byte, 16)
	nonce := make([]byte, 12)
	if _, err := rand.Read(salt); err != nil {
		return nil, "", err
	}
	if _, err := rand.Read(nonce); err != nil {
		return nil, "", err
	}
	key, err := globalConfigKey(filePassword, salt)
	if err != nil {
		return nil, "", err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, "", err
	}
	env := globalConfigEnvelope{
		Format: globalConfigFormat, Version: globalConfigVersion,
		KDF: "scrypt-32768-8-1", Salt: base64.StdEncoding.EncodeToString(salt),
		Cipher: "aes-256-gcm", Nonce: base64.StdEncoding.EncodeToString(nonce),
		Ciphertext: base64.StdEncoding.EncodeToString(gcm.Seal(nil, nonce, plain, nil)),
	}
	out, err := json.MarshalIndent(env, "", "  ")
	if err != nil {
		return nil, "", err
	}
	filename := "gollm-config-" + time.Now().UTC().Format("20060102-150405") + ".gollmconfig.json"
	return out, filename, nil
}

func decryptGlobalConfig(content []byte, filePassword string) (globalConfigPayload, error) {
	var env globalConfigEnvelope
	if json.Unmarshal(content, &env) != nil || env.Format != globalConfigFormat {
		return globalConfigPayload{}, httpErr(400, "Ese archivo no es una configuración global de GoLLM-API.")
	}
	if env.Version != globalConfigVersion {
		return globalConfigPayload{}, httpErr(409, "Versión de configuración global no soportada: %d.", env.Version)
	}
	salt, err1 := base64.StdEncoding.DecodeString(env.Salt)
	nonce, err2 := base64.StdEncoding.DecodeString(env.Nonce)
	ciphertext, err3 := base64.StdEncoding.DecodeString(env.Ciphertext)
	if err1 != nil || err2 != nil || err3 != nil {
		return globalConfigPayload{}, httpErr(400, "Archivo de configuración global dañado.")
	}
	key, err := globalConfigKey(filePassword, salt)
	if err != nil {
		return globalConfigPayload{}, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return globalConfigPayload{}, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return globalConfigPayload{}, err
	}
	plain, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return globalConfigPayload{}, httpErr(401, "Contraseña del archivo incorrecta o archivo dañado.")
	}
	var payload globalConfigPayload
	if json.Unmarshal(plain, &payload) != nil || payload.Format != globalConfigFormat {
		return globalConfigPayload{}, httpErr(400, "Contenido de configuración global no válido.")
	}
	allowed := map[string]bool{}
	for _, t := range globalConfigTables {
		allowed[t] = true
	}
	for table := range payload.Tables {
		if !allowed[table] {
			return globalConfigPayload{}, httpErr(400, "Tabla no permitida en la configuración global: %s.", table)
		}
	}
	return payload, nil
}

func previewOf(payload globalConfigPayload) GlobalConfigPreview {
	preview := GlobalConfigPreview{
		CreatedAt: payload.CreatedAt, Counts: map[string]int{},
		Warnings: []string{
			"La importación reemplaza providers, claves, modelos, perfiles y ajustes actuales.",
			"Antes de importar se guarda una copia pre-restore de esta instancia.",
			"Usuarios, sesiones e historial no viajan en el archivo.",
		},
	}
	providers := map[string]bool{}
	for table, rows := range payload.Tables {
		preview.Counts[table] = len(rows)
		if table == "api_keys" {
			for _, row := range rows {
				if p := strVal(row, "platform"); p != "" {
					providers[p] = true
				}
			}
		}
	}
	for p := range providers {
		preview.Providers = append(preview.Providers, p)
	}
	sort.Strings(preview.Providers)
	return preview
}

// PreviewGlobalConfig descifra y resume sin mostrar secretos.
func PreviewGlobalConfig(content []byte, filePassword string) (GlobalConfigPreview, error) {
	payload, err := decryptGlobalConfig(content, filePassword)
	if err != nil {
		return GlobalConfigPreview{}, err
	}
	return previewOf(payload), nil
}

// transformForImport re-cifra secretos con la clave destino.
func transformForImport(table string, row map[string]any) error {
	if plain, ok := row["plain_key"].(string); ok && plain != "" {
		enc, iv, tag, err := freellmdb.EncryptSecret(plain)
		if err != nil {
			return err
		}
		row["encrypted_key"], row["iv"], row["auth_tag"] = enc, iv, tag
	}
	delete(row, "plain_key")
	if plain, ok := row["proxy_url"].(string); ok && plain != "" {
		enc, iv, tag, err := freellmdb.EncryptSecret(plain)
		if err != nil {
			return err
		}
		row["proxy_encrypted"], row["proxy_iv"], row["proxy_auth_tag"] = enc, iv, tag
	}
	delete(row, "proxy_url")
	if table == "settings" {
		if plain, ok := row["_plain_proxy"].(bool); ok && plain {
			encoded, err := llmapi.EncodeGlobalProxy(strVal(row, "value"))
			if err != nil {
				return err
			}
			row["value"] = encoded
		}
		delete(row, "_plain_proxy")
		if plain, ok := row["_plain_oidc"].(bool); ok && plain {
			var doc map[string]any
			if json.Unmarshal([]byte(strVal(row, "value")), &doc) == nil {
				if secret, ok := doc["clientSecret"].(string); ok && secret != "" {
					enc, iv, tag, err := freellmdb.EncryptSecret(secret)
					if err != nil {
						return err
					}
					doc["clientSecretEncrypted"] = map[string]string{
						"encrypted": enc, "iv": iv, "authTag": tag,
					}
					delete(doc, "clientSecret")
					encoded, _ := json.Marshal(doc)
					row["value"] = string(encoded)
				}
			}
		}
		delete(row, "_plain_oidc")
	}
	return nil
}

// ImportGlobalConfig reemplaza la configuración en una transacción,
// con copia pre-restore previa. Devuelve el resumen importado.
func ImportGlobalConfig(ctx context.Context, pool *sql.DB, dbPath string, content []byte, filePassword string) (GlobalConfigPreview, BackupMeta, error) {
	payload, err := decryptGlobalConfig(content, filePassword)
	if err != nil {
		return GlobalConfigPreview{}, BackupMeta{}, err
	}
	snapshot, err := CreateBackup(ctx, pool, dbPath, nil, "pre-restore")
	if err != nil {
		return GlobalConfigPreview{}, BackupMeta{}, err
	}
	existing, err := existingTables(ctx, pool)
	if err != nil {
		return GlobalConfigPreview{}, snapshot, err
	}
	conn, err := pool.Conn(ctx)
	if err != nil {
		return GlobalConfigPreview{}, snapshot, err
	}
	defer conn.Close()
	var fkWasOn int
	_ = conn.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&fkWasOn)
	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
		return GlobalConfigPreview{}, snapshot, err
	}
	defer func() {
		if fkWasOn == 1 {
			_, _ = conn.ExecContext(ctx, `PRAGMA foreign_keys = ON`)
		}
	}()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return GlobalConfigPreview{}, snapshot, err
	}
	rollback := func(cause error) (GlobalConfigPreview, BackupMeta, error) {
		_ = tx.Rollback()
		return GlobalConfigPreview{}, snapshot,
			httpErr(400, "Importación revertida; la configuración actual no cambió (%s). Copia previa: %s.", cause.Error(), snapshot.Filename)
	}
	// Borrar hijos antes que padres.
	for i := len(globalConfigTables) - 1; i >= 0; i-- {
		table := globalConfigTables[i]
		if !existing[table] {
			continue
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM "`+table+`"`); err != nil {
			return rollback(err)
		}
	}
	for _, table := range globalConfigTables {
		if !existing[table] {
			continue
		}
		cols, err := tableColumns(ctx, tx, table)
		if err != nil {
			return rollback(err)
		}
		colSet := map[string]bool{}
		for _, c := range cols {
			colSet[c] = true
		}
		for _, row := range payload.Tables[table] {
			if table == "settings" && globalConfigExcludedSettings[strVal(row, "key")] {
				continue
			}
			if err := transformForImport(table, row); err != nil {
				return rollback(err)
			}
			var names []string
			var args []any
			for _, c := range cols {
				if v, ok := row[c]; ok && colSet[c] {
					names = append(names, `"`+c+`"`)
					args = append(args, v)
				}
			}
			if len(names) == 0 {
				continue
			}
			placeholders := strings.TrimSuffix(strings.Repeat("?,", len(names)), ",")
			query := `INSERT INTO "` + table + `" (` + strings.Join(names, ",") + `) VALUES (` + placeholders + `)`
			if _, err := tx.ExecContext(ctx, query, args...); err != nil {
				return rollback(err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return GlobalConfigPreview{}, snapshot, err
	}
	return previewOf(payload), snapshot, nil
}
