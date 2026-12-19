package freellmdb

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strings"
	"time"
)

// 20261105_000001_key_verification_basis.ts
func up20261105_000001_key_verification_basis(tx *sql.Tx, dbPath string) error {
	has, err := hasColumn(tx, "api_keys", "verification_basis")
	if err != nil {
		return err
	}
	if !has {
		if err := exec(tx, "ALTER TABLE api_keys ADD COLUMN verification_basis TEXT"); err != nil {
			return err
		}
	}
	return nil
}

// 20261111_000001_model_monthly_usage.ts
func up20261111_000001_model_monthly_usage(tx *sql.Tx, dbPath string) error {
	// Original db.exec runs all three statements in one call; split here
	// because database/sql drivers do not reliably accept multi-statement
	// Exec. Each statement's text is unchanged.
	if err := exec(tx, `
    CREATE TABLE IF NOT EXISTS model_monthly_usage (
      platform TEXT NOT NULL,
      model_id TEXT NOT NULL,
      month TEXT NOT NULL,
      tokens INTEGER NOT NULL DEFAULT 0,
      PRIMARY KEY (platform, model_id, month)
    );`); err != nil {
		return err
	}
	if err := exec(tx, `
    INSERT INTO model_monthly_usage (platform, model_id, month, tokens)
    SELECT platform, model_id, strftime('%Y-%m', created_at),
           SUM(input_tokens + output_tokens)
      FROM requests
     WHERE request_type = 'chat'
       AND strftime('%Y-%m', created_at) IS NOT NULL
     GROUP BY platform, model_id, strftime('%Y-%m', created_at)
    ON CONFLICT(platform, model_id, month) DO NOTHING;`); err != nil {
		return err
	}
	if err := exec(tx, `
    CREATE TRIGGER IF NOT EXISTS requests_model_monthly_usage
    AFTER INSERT ON requests
    WHEN NEW.request_type = 'chat'
      AND strftime('%Y-%m', NEW.created_at) IS NOT NULL
    BEGIN
      INSERT INTO model_monthly_usage (platform, model_id, month, tokens)
      VALUES (NEW.platform, NEW.model_id, strftime('%Y-%m', NEW.created_at),
              NEW.input_tokens + NEW.output_tokens)
      ON CONFLICT(platform, model_id, month) DO UPDATE SET
        tokens = tokens + excluded.tokens;
    END;
  `); err != nil {
		return err
	}
	return nil
}

// 20261111_000002_profile_routing_strategy.ts
func up20261111_000002_profile_routing_strategy(tx *sql.Tx, dbPath string) error {
	has, err := hasColumn(tx, "profiles", "routing_strategy")
	if err != nil {
		return err
	}
	if !has {
		if err := exec(tx, "ALTER TABLE profiles ADD COLUMN routing_strategy TEXT"); err != nil {
			return err
		}
	}
	return nil
}

// 20261117_000001_embedding_rate_limits.ts
func up20261117_000001_embedding_rate_limits(tx *sql.Tx, dbPath string) error {
	for _, column := range []string{"rpm_limit", "rpd_limit", "tpm_limit", "tpd_limit"} {
		has, err := hasColumn(tx, "embedding_models", column)
		if err != nil {
			return err
		}
		if !has {
			if err := exec(tx, "ALTER TABLE embedding_models ADD COLUMN "+column+" INTEGER"); err != nil {
				return err
			}
		}
	}
	return nil
}

// 20261117_000002_custom_embedding_input_type.ts
func up20261117_000002_custom_embedding_input_type(tx *sql.Tx, dbPath string) error {
	has, err := hasColumn(tx, "embedding_models", "input_type")
	if err != nil {
		return err
	}
	if !has {
		if err := exec(tx, "ALTER TABLE embedding_models ADD COLUMN input_type TEXT"); err != nil {
			return err
		}
	}
	return nil
}

// catalogSetting20261118 reads settings.catalog_applied_json the way the
// original does: a missing row is reported as found=false; a NULL value
// becomes the string "null" (JSON.parse(null) coerces to "null" in JS).
func catalogSetting20261118(tx *sql.Tx) (value string, found bool, err error) {
	var v sql.NullString
	err = tx.QueryRow("SELECT value FROM settings WHERE key = 'catalog_applied_json'").Scan(&v)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if !v.Valid {
		return "null", true, nil
	}
	return v.String, true, nil
}

// jsString20261118 mimics JS template interpolation of a possibly-NULL
// column: null renders as "null".
func jsString20261118(v sql.NullString) string {
	if !v.Valid {
		return "null"
	}
	return v.String
}

// 20261118_000001_embedding_source_provenance.ts
func up20261118_000001_embedding_source_provenance(tx *sql.Tx, dbPath string) error {
	has, err := hasColumn(tx, "embedding_models", "source")
	if err != nil {
		return err
	}
	if !has {
		if err := exec(tx, "ALTER TABLE embedding_models ADD COLUMN source TEXT NOT NULL DEFAULT 'catalog'"); err != nil {
			return err
		}
	}

	// Backfill pre-existing rows, strongest signal first: everything the old
	// prune guard already treated as user-owned is user-owned.
	if err := exec(tx, `
    UPDATE embedding_models
       SET source = 'user'
     WHERE platform = 'custom'
        OR key_id IS NOT NULL
  `); err != nil {
		return err
	}

	// Then consult the currently-applied catalog. The original wraps this in
	// try/catch and swallows every error: a corrupt cached catalog must not
	// block the migration.
	_ = func() error {
		setting, found, err := catalogSetting20261118(tx)
		if err != nil {
			return err
		}
		if !found {
			return nil
		}
		var parsed any
		if err := json.Unmarshal([]byte(setting), &parsed); err != nil {
			return err
		}
		obj, ok := parsed.(map[string]any)
		if !ok {
			return nil
		}
		// An empty embeddings array means "leave embeddings untouched".
		embeddings, ok := obj["embeddings"].([]any)
		if !ok || len(embeddings) == 0 {
			return nil
		}
		inCatalog := map[string]bool{}
		for _, e := range embeddings {
			entry, ok := e.(map[string]any)
			if !ok {
				continue
			}
			platform, pok := entry["platform"].(string)
			modelID, mok := entry["modelId"].(string)
			if pok && mok {
				inCatalog[platform+":"+modelID] = true
			}
		}
		if len(inCatalog) == 0 {
			return nil
		}
		rows, err := tx.Query("SELECT id, platform, model_id FROM embedding_models WHERE source = 'catalog'")
		if err != nil {
			return err
		}
		type row struct {
			id       int64
			platform sql.NullString
			modelID  sql.NullString
		}
		var foundRows []row
		for rows.Next() {
			var r row
			if err := rows.Scan(&r.id, &r.platform, &r.modelID); err != nil {
				rows.Close()
				return err
			}
			foundRows = append(foundRows, r)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for _, r := range foundRows {
			if !inCatalog[jsString20261118(r.platform)+":"+jsString20261118(r.modelID)] {
				if err := exec(tx, "UPDATE embedding_models SET source = 'user' WHERE id = ?", r.id); err != nil {
					return err
				}
			}
		}
		return nil
	}()
	return nil
}

// 20261124_000001_oidc_identities.ts
func up20261124_000001_oidc_identities(tx *sql.Tx, dbPath string) error {
	if err := exec(tx, `
    CREATE TABLE IF NOT EXISTS user_oidc_identities (
      id INTEGER PRIMARY KEY AUTOINCREMENT,
      user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
      issuer TEXT NOT NULL,
      subject TEXT NOT NULL,
      email TEXT,
      created_at TEXT NOT NULL DEFAULT (datetime('now')),
      UNIQUE (issuer, subject)
    )
  `); err != nil {
		return err
	}
	if err := exec(tx, `
    CREATE INDEX IF NOT EXISTS idx_user_oidc_identities_user
      ON user_oidc_identities(user_id)
  `); err != nil {
		return err
	}

	has, err := hasColumn(tx, "users", "has_local_password")
	if err != nil {
		return err
	}
	if !has {
		if err := exec(tx, "ALTER TABLE users ADD COLUMN has_local_password INTEGER NOT NULL DEFAULT 1"); err != nil {
			return err
		}
	}
	has, err = hasColumn(tx, "sessions", "auth_source")
	if err != nil {
		return err
	}
	if !has {
		if err := exec(tx, "ALTER TABLE sessions ADD COLUMN auth_source TEXT NOT NULL DEFAULT 'password'"); err != nil {
			return err
		}
	}
	has, err = hasColumn(tx, "sessions", "reauthenticated_at_ms")
	if err != nil {
		return err
	}
	if !has {
		if err := exec(tx, "ALTER TABLE sessions ADD COLUMN reauthenticated_at_ms INTEGER"); err != nil {
			return err
		}
	}
	return nil
}

// listedKeys20261125 ports listedKeys: absent or empty snapshot means "leave
// these rows untouched", so it cannot serve as an authoritative list.
func listedKeys20261125(entries any, idField string) map[string]bool {
	list, ok := entries.([]any)
	if !ok || len(list) == 0 {
		return nil
	}
	keys := map[string]bool{}
	for _, e := range list {
		entry, ok := e.(map[string]any)
		if !ok {
			continue
		}
		platform, pok := entry["platform"].(string)
		id, iok := entry[idField].(string)
		if pok && iok {
			keys[platform+":"+id] = true
		}
	}
	if len(keys) == 0 {
		return nil
	}
	return keys
}

// 20261125_000001_media_source_provenance.ts
func up20261125_000001_media_source_provenance(tx *sql.Tx, dbPath string) error {
	has, err := hasColumn(tx, "media_models", "source")
	if err != nil {
		return err
	}
	if !has {
		if err := exec(tx, "ALTER TABLE media_models ADD COLUMN source TEXT NOT NULL DEFAULT 'catalog'"); err != nil {
			return err
		}
	}

	if err := exec(tx, `
    UPDATE media_models
       SET source = 'user'
     WHERE platform = 'custom'
        OR key_id IS NOT NULL
  `); err != nil {
		return err
	}

	// Then the applied catalog. The original wraps this in try/catch and
	// swallows every error: a corrupt cached catalog must not block the
	// migration.
	_ = func() error {
		setting, found, err := catalogSetting20261118(tx)
		if err != nil {
			return err
		}
		if !found {
			return nil
		}
		var parsed any
		if err := json.Unmarshal([]byte(setting), &parsed); err != nil {
			return err
		}
		obj, ok := parsed.(map[string]any)
		if !ok {
			return nil
		}

		// Each modality is judged only against the snapshot that governs its prune.
		var models any
		if m, ok := obj["models"].([]any); ok {
			models = m
		} else {
			models = []any{}
		}
		chatMedia := listedKeys20261125(models, "modelId")
		snapshots := []struct {
			modalities []string
			listed     map[string]bool
		}{
			{[]string{"image", "audio"}, chatMedia},
			{[]string{"video"}, listedKeys20261125(obj["videoModels"], "modelId")},
			{[]string{"transcription"}, listedKeys20261125(obj["transcriptionModels"], "modelId")},
			{[]string{"search"}, listedKeys20261125(obj["searchEngines"], "engineId")},
			{[]string{"decision"}, listedKeys20261125(obj["decisionModels"], "modelId")},
		}
		for _, snapshot := range snapshots {
			if snapshot.listed == nil {
				continue
			}
			for _, modality := range snapshot.modalities {
				rows, err := tx.Query("SELECT id, platform, model_id FROM media_models WHERE source = 'catalog' AND modality = ?", modality)
				if err != nil {
					return err
				}
				type row struct {
					id       int64
					platform sql.NullString
					modelID  sql.NullString
				}
				var foundRows []row
				for rows.Next() {
					var r row
					if err := rows.Scan(&r.id, &r.platform, &r.modelID); err != nil {
						rows.Close()
						return err
					}
					foundRows = append(foundRows, r)
				}
				if err := rows.Err(); err != nil {
					rows.Close()
					return err
				}
				if err := rows.Close(); err != nil {
					return err
				}
				for _, r := range foundRows {
					if !snapshot.listed[jsString20261118(r.platform)+":"+jsString20261118(r.modelID)] {
						if err := exec(tx, "UPDATE media_models SET source = 'user' WHERE id = ?", r.id); err != nil {
							return err
						}
					}
				}
			}
		}
		return nil
	}()
	return nil
}

// 20261130_000001_custom_decision_format.ts
func up20261130_000001_custom_decision_format(tx *sql.Tx, dbPath string) error {
	has, err := hasColumn(tx, "media_models", "decision_format")
	if err != nil {
		return err
	}
	if !has {
		if err := exec(tx, "ALTER TABLE media_models ADD COLUMN decision_format TEXT"); err != nil {
			return err
		}
	}
	return nil
}

// 20261201_000001_request_attempts_pointer.ts
func up20261201_000001_request_attempts_pointer(tx *sql.Tx, dbPath string) error {
	has, err := hasColumn(tx, "requests", "attempts_request_id")
	if err != nil {
		return err
	}
	if !has {
		if err := exec(tx, "ALTER TABLE requests ADD COLUMN attempts_request_id INTEGER"); err != nil {
			return err
		}
	}
	return nil
}

// 20261203_000001_chain_retirement_mark.ts
func up20261203_000001_chain_retirement_mark(tx *sql.Tx, dbPath string) error {
	for _, table := range []string{"fallback_config", "profile_models"} {
		has, err := hasColumn(tx, table, "disabled_by_retirement")
		if err != nil {
			return err
		}
		if !has {
			if err := exec(tx, "ALTER TABLE "+table+" ADD COLUMN disabled_by_retirement INTEGER NOT NULL DEFAULT 0"); err != nil {
				return err
			}
			// Only on the run that adds the column, so a re-run never re-marks a row
			// the user has since switched off.
			tombstones, err := hasTable(tx, "catalog_model_tombstones")
			if err != nil {
				return err
			}
			if tombstones {
				if err := exec(tx, `
          UPDATE `+table+` SET disabled_by_retirement = 1
           WHERE enabled = 0
             AND model_db_id IN (
               SELECT m.id FROM models m
                 JOIN catalog_model_tombstones t
                   ON t.kind = 'chat' AND t.platform = m.platform AND t.model_id = m.model_id
                WHERE t.source = 'upstream_eol' AND m.source != 'user'
             )
        `); err != nil {
					return err
				}
			}
		}
		if err := exec(tx, `
      CREATE TRIGGER IF NOT EXISTS `+table+`_clear_retirement_mark
      AFTER UPDATE OF enabled ON `+table+`
      WHEN NEW.enabled = 1 AND NEW.disabled_by_retirement = 1
      BEGIN
        UPDATE `+table+` SET disabled_by_retirement = 0 WHERE id = NEW.id;
      END;
    `); err != nil {
			return err
		}
	}
	return nil
}

// 20261209_000001_chain_keyword_rules.ts
func up20261209_000001_chain_keyword_rules(tx *sql.Tx, dbPath string) error {
	for _, column := range []string{"include_keywords", "exclude_keywords"} {
		has, err := hasColumn(tx, "profiles", column)
		if err != nil {
			return err
		}
		if !has {
			if err := exec(tx, "ALTER TABLE profiles ADD COLUMN "+column+" TEXT"); err != nil {
				return err
			}
		}
	}
	return nil
}

// 20261209_000002_model_egress.ts
func up20261209_000002_model_egress(tx *sql.Tx, dbPath string) error {
	if err := exec(tx, `
    CREATE TABLE IF NOT EXISTS model_egress (
      model_db_id INTEGER PRIMARY KEY REFERENCES models(id) ON DELETE CASCADE,
      mode TEXT NOT NULL CHECK (mode IN ('direct', 'proxy')),
      proxy_encrypted TEXT,
      proxy_iv TEXT,
      proxy_auth_tag TEXT,
      updated_at TEXT NOT NULL DEFAULT (datetime('now'))
    );
  `); err != nil {
		return err
	}
	return nil
}

var dataURI20261211 = regexp.MustCompile(`(?i)^data:([a-z]+/[a-z0-9.+-]+);base64,([A-Za-z0-9+/]*={0,2})$`)

// decodeBase64Lenient20261211 mimics Node Buffer.from(s, 'base64') for the
// alphabet the DATA_URI regex admits: padding is optional and a dangling
// single character contributes no byte.
func decodeBase64Lenient20261211(s string) ([]byte, error) {
	s = strings.TrimRight(s, "=")
	if len(s)%4 == 1 {
		s = s[:len(s)-1]
	}
	if s == "" {
		return []byte{}, nil
	}
	return base64.RawStdEncoding.DecodeString(s)
}

// parseTranscript20261211 ports parseTranscript: only a JSON array counts.
func parseTranscript20261211(raw string) ([]json.RawMessage, bool) {
	var parsed []json.RawMessage
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return nil, false
	}
	if parsed == nil {
		// JSON null (or a non-array that failed above) is not a transcript.
		return nil, false
	}
	return parsed, true
}

// rewriteMessageImages20261211 rewrites one message's images[] entries.
// Messages that are not objects, or whose images is not an array, are
// returned unchanged. Key order and untouched values are preserved as raw
// JSON (the original re-stringifies, which normalizes whitespace/escapes
// but keeps key order and values).
func rewriteMessageImages20261211(message json.RawMessage, mapFn func(string) (string, error)) (json.RawMessage, bool, error) {
	dec := json.NewDecoder(bytes.NewReader(message))
	tok, err := dec.Token()
	if err != nil {
		return message, false, nil
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return message, false, nil
	}
	type field struct {
		key string
		raw json.RawMessage
	}
	var fields []field
	imagesIdx := -1
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return message, false, nil
		}
		key, ok := keyTok.(string)
		if !ok {
			return message, false, nil
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return message, false, nil
		}
		if key == "images" {
			imagesIdx = len(fields)
		}
		fields = append(fields, field{key: key, raw: raw})
	}
	if imagesIdx < 0 {
		return message, false, nil
	}
	var images []json.RawMessage
	if err := json.Unmarshal(fields[imagesIdx].raw, &images); err != nil || images == nil {
		return message, false, nil
	}
	changed := false
	next := make([]json.RawMessage, len(images))
	for i, image := range images {
		var s string
		if err := json.Unmarshal(image, &s); err != nil {
			next[i] = image
			continue
		}
		mapped, err := mapFn(s)
		if err != nil {
			return message, false, err
		}
		if mapped != s {
			changed = true
		}
		encoded, err := json.Marshal(mapped)
		if err != nil {
			return message, false, err
		}
		next[i] = encoded
	}
	if !changed {
		return message, false, nil
	}
	imagesJSON, err := json.Marshal(next)
	if err != nil {
		return message, false, err
	}
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, f := range fields {
		if i > 0 {
			buf.WriteByte(',')
		}
		keyJSON, err := json.Marshal(f.key)
		if err != nil {
			return message, false, err
		}
		buf.Write(keyJSON)
		buf.WriteByte(':')
		if i == imagesIdx {
			buf.Write(imagesJSON)
		} else {
			buf.Write(f.raw)
		}
	}
	buf.WriteByte('}')
	return buf.Bytes(), true, nil
}

// rewriteImages20261211 ports rewriteImages: rewrite every images[] entry of
// every conversation; rows with no change are left alone. The original runs
// this inside db.transaction; here the caller's tx already provides that.
func rewriteImages20261211(tx *sql.Tx, mapFn func(string) (string, error)) error {
	rows, err := tx.Query("SELECT id, messages_json FROM playground_conversations")
	if err != nil {
		return err
	}
	type row struct {
		id           int64
		messagesJSON string
	}
	var foundRows []row
	for rows.Next() {
		var r row
		var messagesJSON sql.NullString
		if err := rows.Scan(&r.id, &messagesJSON); err != nil {
			rows.Close()
			return err
		}
		// A NULL messages_json makes JSON.parse throw in the original, so the
		// row is skipped; "" fails to parse here the same way.
		r.messagesJSON = messagesJSON.String
		foundRows = append(foundRows, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, r := range foundRows {
		messages, ok := parseTranscript20261211(r.messagesJSON)
		if !ok {
			continue
		}
		changed := false
		next := make([]json.RawMessage, len(messages))
		for i, message := range messages {
			rewritten, messageChanged, err := rewriteMessageImages20261211(message, mapFn)
			if err != nil {
				return err
			}
			if messageChanged {
				changed = true
			}
			next[i] = rewritten
		}
		if changed {
			encoded, err := json.Marshal(next)
			if err != nil {
				return err
			}
			if err := exec(tx, "UPDATE playground_conversations SET messages_json = ? WHERE id = ?", string(encoded), r.id); err != nil {
				return err
			}
		}
	}
	return nil
}

// 20261211_000001_playground_attachments.ts
func up20261211_000001_playground_attachments(tx *sql.Tx, dbPath string) error {
	if err := exec(tx, `
    CREATE TABLE IF NOT EXISTS playground_attachments (
      sha256 TEXT PRIMARY KEY,
      mime TEXT NOT NULL,
      data BLOB NOT NULL,
      size INTEGER NOT NULL,
      created_at_ms INTEGER NOT NULL
    );
  `); err != nil {
		return err
	}

	now := time.Now().UnixMilli()
	// The original wraps rewriteImages in db.transaction; the caller's tx
	// already provides that atomicity.
	return rewriteImages20261211(tx, func(image string) (string, error) {
		match := dataURI20261211.FindStringSubmatch(image)
		if match == nil {
			return image, nil
		}
		data, err := decodeBase64Lenient20261211(match[2])
		if err != nil {
			return image, err
		}
		sum := sha256.Sum256(data)
		sha := hex.EncodeToString(sum[:])
		if err := exec(tx, `
    INSERT OR IGNORE INTO playground_attachments (sha256, mime, data, size, created_at_ms)
    VALUES (?, ?, ?, ?, ?)
  `, sha, strings.ToLower(match[1]), data, len(data), now); err != nil {
			return image, err
		}
		return "attachment:" + sha, nil
	})
}

// 20261216_000001_tombstone_catalog_ack.ts
func up20261216_000001_tombstone_catalog_ack(tx *sql.Tx, dbPath string) error {
	has, err := hasColumn(tx, "catalog_model_tombstones", "catalog_ack")
	if err != nil {
		return err
	}
	if !has {
		if err := exec(tx, "ALTER TABLE catalog_model_tombstones ADD COLUMN catalog_ack INTEGER NOT NULL DEFAULT 0"); err != nil {
			return err
		}
	}
	return nil
}
