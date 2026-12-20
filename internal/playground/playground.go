// Package playground is the panel chat: conversations persisted in
// the original playground_conversations table, in the original's own
// transcript format (messages_json is a ChatMessage[] exactly like
// client/src/lib/playground-conversations.ts writes it: role,
// content, optional images/isError/reasoning, meta with platform,
// model and latency), so a conversation saved here renders in the
// original and vice versa. Chat itself runs through the llmapi
// engine in-process: same routing, favorites-first auto, failover,
// cooldowns and requests log as /v1, authenticated by the panel
// session instead of the unified key, which never reaches the
// browser.
package playground

import (
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"sort"
	"strings"
	"time"

	"app/internal/freellmdb"
	"app/internal/llmapi"
	"app/internal/platformicons"
)

// Meta is the routing info stored on an assistant bubble, mirroring
// the original's ChatMessage.meta. The fields gollm-api fills are
// typed; everything else the original may have stored (fallbackAttempts,
// fusionPanel, fusionJudge, webSearch, and any future field) rides in
// Extra verbatim, so a conversation saved by the original survives a
// round-trip through gollm-api unchanged. The one exception is
// fusionStreaming, which the original itself strips before saving
// (toStoredMessages): a stored message is finished by definition.
type Meta struct {
	Platform string `json:"platform,omitempty"`
	Model    string `json:"model,omitempty"`
	Latency  int64  `json:"latency,omitempty"`
	// KeyLabel is the label of the api_keys row that served
	// (gollm-api extra; the original tolerates unknown meta
	// fields and round-trips them via Extra). Never the key.
	KeyLabel string `json:"keyLabel,omitempty"`
	// IconURL: favicon del provider que sirvió (descargado
	// en custom, embebido en el resto); extra de gollm-api.
	IconURL string `json:"iconUrl,omitempty"`
	// Input/OutputTokens persist so the bubble meta (tokens and
	// tok/s) survives reload; gollm-api extras like KeyLabel.
	InputTokens  int64                      `json:"inputTokens,omitempty"`
	OutputTokens int64                      `json:"outputTokens,omitempty"`
	Extra        map[string]json.RawMessage `json:"-"`
}

func (m *Meta) UnmarshalJSON(data []byte) error {
	type plain Meta
	var v plain
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	*m = Meta(v)
	var all map[string]json.RawMessage
	if err := json.Unmarshal(data, &all); err != nil {
		return err
	}
	for _, known := range []string{"platform", "model", "latency", "keyLabel", "iconUrl", "inputTokens", "outputTokens", "fusionStreaming"} {
		delete(all, known)
	}
	if len(all) > 0 {
		m.Extra = all
	}
	return nil
}

func (m Meta) MarshalJSON() ([]byte, error) {
	type plain Meta
	raw, err := json.Marshal(plain(m))
	if err != nil {
		return nil, err
	}
	if len(m.Extra) == 0 {
		return raw, nil
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(raw, &all); err != nil {
		return nil, err
	}
	for k, v := range m.Extra {
		if k == "fusionStreaming" {
			continue
		}
		all[k] = v
	}
	return json.Marshal(all)
}

// Message is one transcript bubble, the original's ChatMessage
// shape. Unknown fields ride in Extra verbatim (see Meta); the
// ephemeral streaming/pauseInfo flags are dropped, exactly like the
// original's toStoredMessages.
type Message struct {
	Role      string                     `json:"role"`
	Content   string                     `json:"content"`
	Images    []string                   `json:"images,omitempty"`
	IsError   bool                       `json:"isError,omitempty"`
	Reasoning string                     `json:"reasoning,omitempty"`
	Meta      *Meta                      `json:"meta,omitempty"`
	Extra     map[string]json.RawMessage `json:"-"`
}

func (m *Message) UnmarshalJSON(data []byte) error {
	type plain Message
	var v plain
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	*m = Message(v)
	var all map[string]json.RawMessage
	if err := json.Unmarshal(data, &all); err != nil {
		return err
	}
	for _, known := range []string{"role", "content", "images", "isError", "reasoning", "meta", "streaming", "pauseInfo"} {
		delete(all, known)
	}
	if len(all) > 0 {
		m.Extra = all
	}
	return nil
}

func (m Message) MarshalJSON() ([]byte, error) {
	type plain Message
	raw, err := json.Marshal(plain(m))
	if err != nil {
		return nil, err
	}
	if len(m.Extra) == 0 {
		return raw, nil
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(raw, &all); err != nil {
		return nil, err
	}
	for k, v := range m.Extra {
		if k == "streaming" || k == "pauseInfo" {
			continue
		}
		all[k] = v
	}
	return json.Marshal(all)
}

// Conversation is one playground_conversations row with its
// transcript decoded.
type Conversation struct {
	ID           int64     `json:"id"`
	Title        string    `json:"title"`
	Messages     []Message `json:"messages"`
	Model        *string   `json:"model"`
	SystemPrompt *string   `json:"systemPrompt"`
	CreatedAt    int64     `json:"createdAt"`
	UpdatedAt    int64     `json:"updatedAt"`
}

// Summary is a sidebar row: no transcript crosses the wire.
type Summary struct {
	ID           int64   `json:"id"`
	Title        string  `json:"title"`
	Model        *string `json:"model"`
	MessageCount int64   `json:"messageCount"`
	CreatedAt    int64   `json:"createdAt"`
	UpdatedAt    int64   `json:"updatedAt"`
}

// ModelOption is one picker entry. ID is what chat sends as model:
// "auto" or a catalog model_id.
type ModelOption struct {
	ID          string `json:"id"`
	DisplayName string `json:"displayName"`
	Platform    string `json:"platform"`
	// Provider: nombre visible para agrupar (custom: group_label
	// u host, p. ej. api.numes.ai; normal: la plataforma).
	Provider   string  `json:"provider,omitempty"`
	Favorite   bool    `json:"favorite"`
	HasKey     bool    `json:"hasKey"`
	Stars      float64 `json:"stars,omitempty"`
	Requests7d int64   `json:"requests7d,omitempty"`
	Vision     bool    `json:"vision,omitempty"`
	// ContextWindow: ventana máxima conocida (0 = desconocida,
	// no se inventa en el selector).
	ContextWindow int64 `json:"contextWindow,omitempty"`
	// IconURL: favicon a mostrar en el selector (descargado
	// para custom, embebido para el resto, vacío en auto).
	IconURL string `json:"iconUrl,omitempty"`
}

// ChatFunc runs one completion through the gateway engine.
type ChatFunc func(ctx context.Context, raw []byte) llmapi.Result

// Service binds the playground to a database connection and the
// chat engine. Q is llmapi.Querier (the framework request
// connection in production, a plain *sql.DB in tests).
type Service struct {
	Q    llmapi.Querier
	Chat ChatFunc
	Now  func() time.Time
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

var ErrNotFound = errors.New("playground: conversación no encontrada")

// Models lists the picker: auto first, then ONLY enabled models
// really routable (usable decryptable key), deduplicated by
// model_id, grouped by visible provider name. Models of
// providers the owner never configured do not appear.
// visibleProvider: nombre configurado del provider custom
// (group_label, si no el host de la URL base, si no la etiqueta).
func visibleProvider(platform, label, groupLabel, baseURL string) string {
	if platform != "custom" {
		return platform
	}
	if name := strings.TrimSpace(groupLabel); name != "" {
		return name
	}
	if u, err := url.Parse(strings.TrimSpace(baseURL)); err == nil && u.Host != "" {
		return u.Host
	}
	if name := strings.TrimSpace(label); name != "" {
		return name
	}
	return "custom"
}

func (s *Service) Models(ctx context.Context) ([]ModelOption, error) {
	// Favorites and ratings first: querying while the models rows
	// are open deadlocks a single-connection pool.
	favorites, err := llmapi.FavoriteSet(ctx, s.Q)
	if err != nil {
		return nil, err
	}
	ratings, _ := llmapi.Ratings(ctx, s.Q)
	// A key only counts when it decrypts: a stored key that no
	// longer decrypts must not make its models look selectable.
	usablePlatforms, usableKeyIDs := map[string]bool{}, map[int64]bool{}
	providerByKey := map[int64]string{}
	baseByKey := map[int64]string{}
	versions := platformicons.Versions(ctx, s.Q)
	if krows, err := s.Q.QueryContext(ctx, `
		SELECT id, platform, COALESCE(label,''), COALESCE(group_label,''),
		       COALESCE(base_url,''), encrypted_key, iv, auth_tag
		FROM api_keys WHERE enabled = 1`); err == nil {
		for krows.Next() {
			var id int64
			var platform, label, groupLabel, baseURL, enc, iv, tag string
			if krows.Scan(&id, &platform, &label, &groupLabel, &baseURL, &enc, &iv, &tag) == nil {
				if plain, err := freellmdb.DecryptSecret(enc, iv, tag); err == nil && plain != "" {
					usablePlatforms[platform] = true
					usableKeyIDs[id] = true
					providerByKey[id] = visibleProvider(platform, label, groupLabel, baseURL)
					baseByKey[id] = baseURL
				}
			}
		}
		krows.Close()
	}
	rows, err := s.Q.QueryContext(ctx, `
		SELECT m.id, m.platform, m.model_id, m.display_name, m.supports_vision, m.key_id, m.context_window, COALESCE(m.endpoint_scope, '')
		FROM models m WHERE m.enabled = 1
		ORDER BY m.platform, m.display_name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type row struct {
		opt   ModelOption
		dbID  int64
		score int
	}
	best := map[string]row{}
	var order []string
	for rows.Next() {
		var dbID int64
		var platform, modelID, display, endpointScope string
		var vision int64
		var keyID, contextWindow sql.NullInt64
		if err := rows.Scan(&dbID, &platform, &modelID, &display, &vision, &keyID, &contextWindow, &endpointScope); err != nil {
			return nil, err
		}
		hasKey := usablePlatforms[platform]
		provider := platform
		if keyID.Valid {
			hasKey = usableKeyIDs[keyID.Int64]
			if name := providerByKey[keyID.Int64]; name != "" {
				provider = name
			}
		}
		if !hasKey {
			continue // sin key usable no es realmente disponible
		}
		baseURL := endpointScope
		if keyID.Valid && baseByKey[keyID.Int64] != "" {
			baseURL = baseByKey[keyID.Int64]
		}
		opt := ModelOption{ID: modelID, DisplayName: display, Platform: platform, Provider: provider,
			Favorite: favorites[dbID], HasKey: true, Vision: vision != 0,
			IconURL: platformicons.IconURLFor(platform, baseURL, provider, versions)}
		if contextWindow.Valid && contextWindow.Int64 > 0 {
			opt.ContextWindow = contextWindow.Int64
		}
		if r, ok := ratings[dbID]; ok && r.Requests > 0 {
			opt.Stars = r.Score
			opt.Requests7d = r.Requests
		}
		score := 0
		if opt.Favorite {
			score += 2
		}
		if opt.HasKey {
			score++
		}
		if prev, seen := best[modelID]; !seen {
			best[modelID] = row{opt, dbID, score}
			order = append(order, modelID)
		} else if score > prev.score {
			best[modelID] = row{opt, dbID, score}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := []ModelOption{{ID: "auto", DisplayName: "Auto (favoritos ★ primero)", Platform: "gollm-api", HasKey: true}}
	// Profiles ride right after auto: auto:<name> walks that
	// profile's chain. A profile read failure must not break the
	// picker, so it degrades to no profile entries.
	if prows, err := s.Q.QueryContext(ctx,
		"SELECT name FROM profiles ORDER BY sort_order ASC, id ASC"); err == nil {
		for prows.Next() {
			var name string
			if prows.Scan(&name) == nil && name != "" {
				out = append(out, ModelOption{
					ID: "auto:" + name, DisplayName: "Auto · perfil " + name,
					Platform: "gollm-api", HasKey: true,
				})
			}
		}
		prows.Close()
	}
	// auto:<provider> por provider con modelos enrutables y no
	// desactivado, en el selector igual que en /v1/models.
	disabled := map[string]bool{}
	if drows, err := s.Q.QueryContext(ctx, "SELECT value FROM settings WHERE key = ?", llmapi.DisabledProvidersSetting); err == nil {
		for drows.Next() {
			var v string
			if drows.Scan(&v) == nil {
				disabled = llmapi.ParseDisabledProviders(v)
			}
		}
		drows.Close()
	}
	providerSeen := map[string]bool{}
	for _, id := range order {
		opt := best[id].opt
		pid := opt.Platform
		autoID := "auto:" + opt.Platform
		if opt.Platform == "custom" {
			pid = "custom:" + opt.Provider
			autoID = "auto:" + opt.Provider
		}
		if providerSeen[pid] || disabled[pid] {
			continue
		}
		providerSeen[pid] = true
		out = append(out, ModelOption{
			ID: autoID, DisplayName: "Auto · " + opt.Provider + " (solo este provider)",
			Platform: opt.Platform, Provider: opt.Provider, HasKey: true,
			IconURL: opt.IconURL,
		})
	}
	opts := make([]ModelOption, 0, len(order))
	for _, id := range order {
		opts = append(opts, best[id].opt)
	}
	sort.SliceStable(opts, func(i, j int) bool {
		if opts[i].Favorite != opts[j].Favorite {
			return opts[i].Favorite
		}
		if opts[i].Provider != opts[j].Provider {
			return opts[i].Provider < opts[j].Provider
		}
		return opts[i].DisplayName < opts[j].DisplayName
	})
	return append(out, opts...), nil
}

// List returns conversation summaries, newest first, like the
// original's sidebar query.
func (s *Service) List(ctx context.Context) ([]Summary, error) {
	rows, err := s.Q.QueryContext(ctx, `
		SELECT id, title, model, json_array_length(messages_json),
		       created_at_ms, updated_at_ms
		FROM playground_conversations
		ORDER BY updated_at_ms DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Summary{}
	for rows.Next() {
		var sum Summary
		var model sql.NullString
		var count sql.NullInt64
		if err := rows.Scan(&sum.ID, &sum.Title, &model, &count, &sum.CreatedAt, &sum.UpdatedAt); err != nil {
			return nil, err
		}
		if model.Valid {
			sum.Model = &model.String
		}
		sum.MessageCount = count.Int64
		out = append(out, sum)
	}
	return out, rows.Err()
}

// Get loads one conversation with its transcript.
func (s *Service) Get(ctx context.Context, id int64) (*Conversation, error) {
	var c Conversation
	var messagesJSON string
	var model, system sql.NullString
	err := s.Q.QueryRowContext(ctx, `
		SELECT id, title, messages_json, model, system_prompt, created_at_ms, updated_at_ms
		FROM playground_conversations WHERE id = ?`, id).
		Scan(&c.ID, &c.Title, &messagesJSON, &model, &system, &c.CreatedAt, &c.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	c.Messages = parseMessages(messagesJSON)
	if model.Valid {
		c.Model = &model.String
	}
	if system.Valid {
		c.SystemPrompt = &system.String
	}
	return &c, nil
}

func parseMessages(raw string) []Message {
	var messages []Message
	if err := json.Unmarshal([]byte(raw), &messages); err != nil || messages == nil {
		// Corrupt or foreign JSON: an empty transcript, like the
		// original, rather than a broken sidebar.
		return []Message{}
	}
	return messages
}

// Delete removes one conversation, then stored images no
// conversation refers to any more (the original's orphan cleanup:
// a reference is a fixed 75-char string, so the substring match
// over messages_json is exact).
func (s *Service) Delete(ctx context.Context, id int64) error {
	res, err := s.Q.ExecContext(ctx, "DELETE FROM playground_conversations WHERE id = ?", id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	_, _ = s.Q.ExecContext(ctx, `
		DELETE FROM playground_attachments
		 WHERE NOT EXISTS (
		   SELECT 1 FROM playground_conversations
		    WHERE instr(messages_json, 'attachment:' || playground_attachments.sha256) > 0)`)
	return nil
}

// Rename retitles one conversation (the sidebar pencil). Same cap
// as the original's save schema (MAX_TITLE_LEN 200); updated_at_ms
// moves, like the original's PUT. A renamed conversation keeps its
// title forever: save only auto-titles an empty title.
func (s *Service) Rename(ctx context.Context, id int64, title string) error {
	title = strings.TrimSpace(title)
	if title == "" {
		return fmt.Errorf("playground: el título no puede quedar vacío")
	}
	if len([]rune(title)) > 200 {
		return fmt.Errorf("playground: el título supera 200 caracteres")
	}
	res, err := s.Q.ExecContext(ctx,
		"UPDATE playground_conversations SET title = ?, updated_at_ms = ? WHERE id = ?",
		title, s.now().UnixMilli(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Service) save(ctx context.Context, c *Conversation) error {
	if c.Messages == nil {
		c.Messages = []Message{}
	}
	raw, err := json.Marshal(c.Messages)
	if err != nil {
		return err
	}
	if len(raw) > 20<<20 {
		return fmt.Errorf("playground: conversation too large to save (%d KB)", len(raw)/1024)
	}
	now := s.now().UnixMilli()
	if c.Title == "" {
		c.Title = AutoTitle(c.Messages)
	}
	if c.ID == 0 {
		res, err := s.Q.ExecContext(ctx, `
			INSERT INTO playground_conversations
				(title, messages_json, model, system_prompt, created_at_ms, updated_at_ms)
			VALUES (?, ?, ?, ?, ?, ?)`,
			c.Title, string(raw), c.Model, c.SystemPrompt, now, now)
		if err != nil {
			return err
		}
		c.ID, _ = res.LastInsertId()
		c.CreatedAt, c.UpdatedAt = now, now
		return nil
	}
	_, err = s.Q.ExecContext(ctx, `
		UPDATE playground_conversations
		   SET title = ?, messages_json = ?, model = ?, system_prompt = ?, updated_at_ms = ?
		 WHERE id = ?`,
		c.Title, string(raw), c.Model, c.SystemPrompt, now, c.ID)
	if err == nil {
		c.UpdatedAt = now
	}
	return err
}

// AutoTitle names a conversation after its first user message,
// first line, 40 chars — the original's autoTitle.
func AutoTitle(messages []Message) string {
	for _, m := range messages {
		if m.Role != "user" {
			continue
		}
		line := ""
		for _, part := range strings.Split(m.Content, "\n") {
			if strings.TrimSpace(part) != "" {
				line = strings.Join(strings.Fields(part), " ")
				break
			}
		}
		runes := []rune(line)
		if len(runes) <= 40 {
			return line
		}
		return strings.TrimRight(string(runes[:39]), " ") + "…"
	}
	return ""
}

// SendRequest is one playground turn from the page.
// TextFile is one attached text file: its content rides inline in
// the user message (named, fenced), so the transcript and the
// model both see exactly what was attached. The original only
// stores images; text files are gollm-api's addition and need no
// schema of their own.
type TextFile struct {
	Name    string `json:"name"`
	Content string `json:"content"`
}

type SendRequest struct {
	ConversationID int64  `json:"conversationId"`
	Model          string `json:"model"`
	Content        string `json:"content"`
	// SystemPrompt is a pointer: omitted (nil) keeps the stored
	// prompt, an explicit empty string clears it. The page always
	// sends it, so clearing it in the settings modal now sticks.
	SystemPrompt *string  `json:"systemPrompt"`
	Temperature  *float64 `json:"temperature"`
	// Images are base64 data URIs from the composer, externalised
	// into playground_attachments exactly like the original:
	// png/jpeg/webp/gif, at most MaxAttachmentBytes decoded each,
	// stored once by SHA-256, transcript holds "attachment:<sha>".
	Images []string   `json:"images,omitempty"`
	Files  []TextFile `json:"files,omitempty"`
	// PDFs are base64 (or data URI) documents whose text is
	// extracted in Go (pdf.go) and inlined like a text file.
	PDFs []PDFFile `json:"pdfs,omitempty"`
	// EditIndex, when set, edits the stored user message at that
	// index: the conversation truncates from there, Content is the
	// edited text, and the original message's image attachments
	// are preserved (new Images/Files/PDFs may ride along).
	EditIndex *int `json:"editIndex,omitempty"`
	// Regenerate drops the last assistant message and answers the
	// same history again, replacing it instead of appending a
	// duplicate turn. Content is ignored.
	Regenerate bool `json:"regenerate,omitempty"`
}

// PDFFile is one attached PDF: name plus base64 bytes (a
// data:application/pdf;base64 URI is also accepted).
type PDFFile struct {
	Name string `json:"name"`
	Data string `json:"data"`
}

// MaxPDFBytes caps one attached PDF's decoded size; the extracted
// text is capped at MaxTextFileBytes inline, like a text file.
const MaxPDFBytes = 10 << 20

// MaxAttachmentBytes matches the original's per-image cap
// (server/src/services/playground-attachments.ts); the composer
// downscales until an image fits.
const MaxAttachmentBytes = 1_200_000

// MaxTextFileBytes caps one attached text file inline.
const MaxTextFileBytes = 100_000

var attachmentMimes = map[string]bool{
	"image/png": true, "image/jpeg": true, "image/webp": true, "image/gif": true,
}

// storeImages validates data URIs and stores their bytes in
// playground_attachments, returning the original's references.
func (s *Service) storeImages(ctx context.Context, images []string) ([]string, error) {
	if len(images) > 8 {
		return nil, fmt.Errorf("playground: máximo 8 imágenes por mensaje")
	}
	refs := make([]string, 0, len(images))
	for _, image := range images {
		if strings.HasPrefix(image, "attachment:") {
			sha := strings.TrimPrefix(image, "attachment:")
			var one int
			err := s.Q.QueryRowContext(ctx,
				"SELECT 1 FROM playground_attachments WHERE sha256 = ?", sha).Scan(&one)
			if err != nil {
				return nil, fmt.Errorf("playground: adjunto desconocido")
			}
			refs = append(refs, image)
			continue
		}
		mime, encoded, ok := strings.Cut(strings.TrimPrefix(image, "data:"), ";base64,")
		if !ok || !attachmentMimes[strings.ToLower(mime)] {
			return nil, fmt.Errorf("playground: las imágenes deben ser PNG, JPEG, WebP o GIF")
		}
		raw, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return nil, fmt.Errorf("playground: imagen en base64 inválida")
		}
		if len(raw) > MaxAttachmentBytes {
			return nil, fmt.Errorf("playground: imagen demasiado grande (%d KB; el límite es %d KB)",
				len(raw)/1000, MaxAttachmentBytes/1000)
		}
		sum := sha256.Sum256(raw)
		sha := hex.EncodeToString(sum[:])
		if _, err := s.Q.ExecContext(ctx, `
			INSERT OR IGNORE INTO playground_attachments (sha256, mime, data, size, created_at_ms)
			VALUES (?, ?, ?, ?, ?)`,
			sha, strings.ToLower(mime), raw, len(raw), s.now().UnixMilli()); err != nil {
			return nil, err
		}
		refs = append(refs, "attachment:"+sha)
	}
	return refs, nil
}

// Attachment returns one stored image's mime and bytes for the
// page's <img> (session-authenticated route, like the original's
// GET /attachments/:sha).
func (s *Service) Attachment(ctx context.Context, sha string) (string, []byte, error) {
	if len(sha) != 64 {
		return "", nil, ErrNotFound
	}
	if _, err := hex.DecodeString(sha); err != nil {
		return "", nil, ErrNotFound
	}
	var mime string
	var data []byte
	err := s.Q.QueryRowContext(ctx,
		"SELECT mime, data FROM playground_attachments WHERE sha256 = ?", sha).Scan(&mime, &data)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, ErrNotFound
	}
	return mime, data, err
}

// imageDataURI resolves a transcript image (reference or legacy
// inline data URI) to the data URI a model request needs, like
// the original client's resolveImageForRequest.
func (s *Service) imageDataURI(ctx context.Context, image string) (string, bool) {
	if !strings.HasPrefix(image, "attachment:") {
		return image, strings.HasPrefix(image, "data:")
	}
	mime, data, err := s.Attachment(ctx, strings.TrimPrefix(image, "attachment:"))
	if err != nil {
		return "", false
	}
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data), true
}

// Event is one SSE frame to the page: start (conversation known),
// delta (content/reasoning chunk), done (final meta + tokens), or
// error (readable failure; the transcript already saved it as an
// error bubble).
type Event struct {
	Type           string `json:"type"`
	ConversationID int64  `json:"conversationId,omitempty"`
	Title          string `json:"title,omitempty"`
	Content        string `json:"content,omitempty"`
	Reasoning      string `json:"reasoning,omitempty"`
	Platform       string `json:"platform,omitempty"`
	Model          string `json:"model,omitempty"`
	KeyLabel       string `json:"keyLabel,omitempty"`
	IconURL        string `json:"iconUrl,omitempty"`
	LatencyMs      int64  `json:"latencyMs,omitempty"`
	InputTokens    int64  `json:"inputTokens,omitempty"`
	OutputTokens   int64  `json:"outputTokens,omitempty"`
	Message        string `json:"message,omitempty"`
}

// keyLabel names the api_keys row that served for the bubble meta:
// its label, or plataforma + id when unlabeled. Never the key.
func keyLabel(result llmapi.Result) string {
	if label := strings.TrimSpace(result.KeyLabel); label != "" {
		return label
	}
	if result.KeyID > 0 {
		return fmt.Sprintf("%s #%d", result.Platform, result.KeyID)
	}
	return ""
}

// iconURLForResult resuelve el favicon del provider que
// sirvió: en custom, el descargado de su origen (o la inicial
// con su nombre visible); en el resto, el embebido.
func (s *Service) iconURLForResult(ctx context.Context, result llmapi.Result) string {
	if result.Platform != "custom" {
		return platformicons.URL(result.Platform)
	}
	var label, groupLabel, baseURL string
	if result.KeyID > 0 {
		_ = s.Q.QueryRowContext(ctx,
			"SELECT COALESCE(label,''), COALESCE(group_label,''), COALESCE(base_url,'') FROM api_keys WHERE id = ?",
			result.KeyID).Scan(&label, &groupLabel, &baseURL)
	}
	name := visibleProvider(result.Platform, label, groupLabel, baseURL)
	return platformicons.IconURLFor(result.Platform, baseURL, name, platformicons.Versions(ctx, s.Q))
}

// Send appends the user turn, streams the assistant reply through
// emit, and persists the whole transcript in the original format
// whatever happens: a failed turn is saved as an error bubble
// (isError), never as a fake assistant reply, matching the
// original. The conversation row is created before the upstream
// call so the page learns its id in the start event.
func (s *Service) Send(ctx context.Context, req SendRequest, emit func(Event) error) error {
	if req.EditIndex != nil && req.Regenerate {
		return fmt.Errorf("playground: editar y regenerar a la vez no tiene sentido")
	}
	if !req.Regenerate && strings.TrimSpace(req.Content) == "" && len(req.Images) == 0 && len(req.Files) == 0 && len(req.PDFs) == 0 && req.EditIndex == nil {
		return fmt.Errorf("playground: el mensaje está vacío")
	}
	if req.Regenerate {
		// Same history, new answer: composer attachments and text
		// do not ride along.
		req.Content, req.Images, req.Files, req.PDFs = "", nil, nil, nil
	}
	if (req.EditIndex != nil || req.Regenerate) && req.ConversationID <= 0 {
		return fmt.Errorf("playground: editar/regenerar necesita una conversación guardada")
	}
	systemLen := 0
	if req.SystemPrompt != nil {
		systemLen = len(*req.SystemPrompt)
	}
	if len(req.Content) > 200_000 || systemLen > 32_000 || len(req.Model) > 200 {
		return fmt.Errorf("playground: el mensaje, el prompt de sistema o el modelo es demasiado largo")
	}
	if req.Temperature != nil && (*req.Temperature < 0 || *req.Temperature > 2) {
		return fmt.Errorf("playground: la temperatura debe estar entre 0 y 2")
	}
	model := req.Model
	if model == "" {
		model = "auto"
	}

	var conv *Conversation
	if req.ConversationID > 0 {
		existing, err := s.Get(ctx, req.ConversationID)
		if err != nil {
			return err
		}
		conv = existing
	} else {
		conv = &Conversation{Messages: []Message{}}
	}
	// Edit/regenerate truncate the stored transcript before the
	// new turn is built, exactly like chat UIs: editing a user
	// message drops everything after it; regenerating drops only
	// the last assistant reply.
	var preservedImages []string
	if req.EditIndex != nil {
		idx := *req.EditIndex
		if idx < 0 || idx >= len(conv.Messages) || conv.Messages[idx].Role != "user" {
			return fmt.Errorf("playground: el mensaje a editar no existe o no es tuyo")
		}
		preservedImages = conv.Messages[idx].Images
		if strings.TrimSpace(req.Content) == "" && len(preservedImages) == 0 &&
			len(req.Images) == 0 && len(req.Files) == 0 && len(req.PDFs) == 0 {
			return fmt.Errorf("playground: el mensaje está vacío")
		}
		conv.Messages = conv.Messages[:idx]
	}
	if req.Regenerate {
		last := len(conv.Messages) - 1
		if last < 1 || conv.Messages[last].Role != "assistant" {
			return fmt.Errorf("playground: no hay respuesta del asistente que regenerar")
		}
		conv.Messages = conv.Messages[:last]
	}
	conv.Model = &model
	if req.SystemPrompt != nil {
		if strings.TrimSpace(*req.SystemPrompt) == "" {
			conv.SystemPrompt = nil
		} else {
			conv.SystemPrompt = req.SystemPrompt
		}
	}
	content := req.Content
	if req.Regenerate {
		content = ""
	}
	for _, file := range req.Files {
		if len(file.Content) > MaxTextFileBytes {
			return fmt.Errorf("playground: el archivo %s supera %d KB de texto", file.Name, MaxTextFileBytes/1000)
		}
		name := strings.TrimSpace(file.Name)
		if name == "" || len(name) > 200 {
			name = "archivo.txt"
		}
		if content != "" {
			content += "\n\n"
		}
		content += "[Adjunto: " + name + "]" + ":\n```\n" + file.Content + "\n```"
	}
	if len(req.PDFs) > 4 {
		return fmt.Errorf("playground: máximo 4 PDF por mensaje")
	}
	for _, pdf := range req.PDFs {
		name := strings.TrimSpace(pdf.Name)
		if name == "" || len(name) > 200 {
			name = "documento.pdf"
		}
		text, err := extractPDFAttachment(pdf.Data)
		if err != nil {
			return fmt.Errorf("playground: %s: %w", name, err)
		}
		if content != "" {
			content += "\n\n"
		}
		content += "[Adjunto: " + name + "]" + ":\n```\n" + text + "\n```"
	}
	refs, err := s.storeImages(ctx, req.Images)
	if err != nil {
		return err
	}
	if !req.Regenerate {
		// Edited message keeps its original image attachments,
		// ahead of any newly attached ones.
		refs = append(append([]string{}, preservedImages...), refs...)
		conv.Messages = append(conv.Messages, Message{Role: "user", Content: content, Images: refs})
	}
	if err := s.save(ctx, conv); err != nil {
		return err
	}
	if err := emit(Event{Type: "start", ConversationID: conv.ID, Title: conv.Title}); err != nil {
		return err
	}

	raw, err := s.buildChatBody(ctx, conv, model, req.Temperature)
	if err != nil {
		return err
	}
	if req.Regenerate {
		// Regenerar es una re-tirada explícita con el modelo
		// actualmente seleccionado en el picker: el sticky de
		// la conversación no debe fijar el modelo que sirvió
		// la respuesta anterior (§44).
		ctx = llmapi.WithFreshRoute(ctx)
	}
	start := s.now()
	result := s.Chat(ctx, raw)
	latency := func() int64 { return s.now().Sub(start).Milliseconds() }

	if result.Stream == nil {
		msg := errorMessage(result.Body, result.Status)
		conv.Messages = append(conv.Messages, Message{Role: "assistant", Content: msg, IsError: true})
		_ = s.save(ctx, conv)
		return emit(Event{Type: "error", ConversationID: conv.ID, Message: msg, LatencyMs: latency()})
	}

	content, reasoning, inTok, outTok, streamErr := pumpStream(result.Stream, emit)
	result.Stream.Close()
	if result.Finish != nil {
		result.Finish(inTok, outTok, streamErr)
	}
	meta := &Meta{Platform: result.Platform, Model: result.ServedModel, Latency: latency(), KeyLabel: keyLabel(result), IconURL: s.iconURLForResult(ctx, result), InputTokens: inTok, OutputTokens: outTok}
	if streamErr != nil {
		// A cut stream is an error even when some text arrived:
		// saving the partial answer as a normal reply made a
		// truncated response look complete (and replayed it as
		// history). Keep the partial text visible inside the
		// error bubble; error bubbles never replay.
		msg := "La respuesta se cortó: " + streamErr.Error()
		bubble := msg
		if content != "" {
			bubble = content + "\n\n[" + msg + "]"
		}
		conv.Messages = append(conv.Messages, Message{Role: "assistant", Content: bubble, Reasoning: reasoning, IsError: true, Meta: meta})
		_ = s.save(ctx, conv)
		return emit(Event{Type: "error", ConversationID: conv.ID, Message: msg,
			Platform: result.Platform, Model: result.ServedModel, KeyLabel: meta.KeyLabel, IconURL: meta.IconURL, LatencyMs: meta.Latency})
	}
	if content == "" && reasoning == "" {
		msg := "El modelo devolvió una respuesta vacía. Prueba de nuevo o elige otro modelo."
		conv.Messages = append(conv.Messages, Message{Role: "assistant", Content: msg, IsError: true, Meta: meta})
		_ = s.save(ctx, conv)
		return emit(Event{Type: "error", ConversationID: conv.ID, Message: msg,
			Platform: result.Platform, Model: result.ServedModel, KeyLabel: meta.KeyLabel, IconURL: meta.IconURL, LatencyMs: meta.Latency})
	}
	conv.Messages = append(conv.Messages, Message{
		Role: "assistant", Content: content, Reasoning: reasoning, Meta: meta,
	})
	if err := s.save(ctx, conv); err != nil {
		return err
	}
	return emit(Event{Type: "done", ConversationID: conv.ID, Title: conv.Title,
		Platform: result.Platform, Model: result.ServedModel, KeyLabel: meta.KeyLabel, IconURL: meta.IconURL, LatencyMs: meta.Latency,
		InputTokens: inTok, OutputTokens: outTok})
}

// buildChatBody replays the transcript to the engine: system prompt
// first, error bubbles never go back as assistant turns (the
// original's requestHistory), and stored images resolve back to
// data URIs as image_url parts, so history keeps its images like
// the original client's resolveImagesForRequest.
func (s *Service) buildChatBody(ctx context.Context, conv *Conversation, model string, temperature *float64) ([]byte, error) {
	type part struct {
		Type     string `json:"type"`
		Text     string `json:"text,omitempty"`
		ImageURL *struct {
			URL string `json:"url"`
		} `json:"image_url,omitempty"`
	}
	type msg struct {
		Role    string `json:"role"`
		Content any    `json:"content"`
	}
	messages := []msg{}
	if conv.SystemPrompt != nil && strings.TrimSpace(*conv.SystemPrompt) != "" {
		messages = append(messages, msg{"system", *conv.SystemPrompt})
	}
	for _, m := range conv.Messages {
		if m.IsError {
			continue
		}
		if len(m.Images) == 0 {
			messages = append(messages, msg{m.Role, m.Content})
			continue
		}
		parts := []part{}
		if strings.TrimSpace(m.Content) != "" {
			parts = append(parts, part{Type: "text", Text: m.Content})
		}
		for _, image := range m.Images {
			uri, ok := s.imageDataURI(ctx, image)
			if !ok {
				continue
			}
			p := part{Type: "image_url"}
			p.ImageURL = &struct {
				URL string `json:"url"`
			}{URL: uri}
			parts = append(parts, p)
		}
		if len(parts) == 0 {
			parts = append(parts, part{Type: "text", Text: m.Content})
		}
		messages = append(messages, msg{m.Role, parts})
	}
	body := map[string]any{"model": model, "messages": messages, "stream": true}
	if temperature != nil {
		body["temperature"] = *temperature
	}
	return json.Marshal(body)
}

func errorMessage(body []byte, status int) string {
	var parsed struct {
		Error struct {
			Message string `json:"message"`
			Code    string `json:"code"`
			Clase   string `json:"clase"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &parsed) == nil && parsed.Error.Message != "" {
		// La clase (§55) va delante para distinguir de un
		// vistazo modelo muerto / sin visión / saturado / cuota.
		if parsed.Error.Clase != "" &&
			!strings.HasPrefix(parsed.Error.Message, "["+parsed.Error.Clase+"]") {
			return "[" + parsed.Error.Clase + "] " + parsed.Error.Message
		}
		return parsed.Error.Message
	}
	return fmt.Sprintf("El proveedor devolvió HTTP %d sin detalle.", status)
}

// pumpStream forwards upstream SSE deltas as playground events,
// accumulating content, reasoning and usage. An upstream that
// ignores stream:true and answers plain JSON is handled too: the
// non-SSE body is parsed as a chat completion at EOF.
func pumpStream(src io.Reader, emit func(Event) error) (content, reasoning string, inTok, outTok int64, err error) {
	reader := bufio.NewReader(src)
	var raw strings.Builder
	for {
		line, readErr := reader.ReadString('\n')
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "data:") {
			data := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
			if msg, isErr := llmapi.StreamErrorMessage(data); isErr {
				return content, reasoning, inTok, outTok, fmt.Errorf("%s", msg)
			}
			if data != "" && data != "[DONE]" {
				c, r, in, out := parseChunk(data)
				if in > 0 || out > 0 {
					inTok, outTok = in, out
				}
				if c != "" || r != "" {
					content += c
					reasoning += r
					if emitErr := emit(Event{Type: "delta", Content: c, Reasoning: r}); emitErr != nil {
						return content, reasoning, inTok, outTok, emitErr
					}
				}
			}
		} else if trimmed != "" {
			raw.WriteString(line)
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return content, reasoning, inTok, outTok, readErr
		}
	}
	if content == "" && raw.Len() > 0 {
		c, r, in, out := parseChunk(raw.String())
		if c != "" || r != "" {
			content, reasoning = c, r
			inTok, outTok = in, out
			if emitErr := emit(Event{Type: "delta", Content: c, Reasoning: r}); emitErr != nil {
				return content, reasoning, inTok, outTok, emitErr
			}
		}
	}
	return content, reasoning, inTok, outTok, nil
}

// parseChunk extracts delta content/reasoning and usage from one
// OpenAI chunk (or a whole non-streaming completion). Content may
// be a string or an array of parts.
func parseChunk(data string) (content, reasoning string, inTok, outTok int64) {
	var chunk struct {
		Choices []struct {
			Delta struct {
				Content          json.RawMessage `json:"content"`
				ReasoningContent string          `json:"reasoning_content"`
				Reasoning        string          `json:"reasoning"`
			} `json:"delta"`
			Message struct {
				Content          json.RawMessage `json:"content"`
				ReasoningContent string          `json:"reasoning_content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int64 `json:"prompt_tokens"`
			CompletionTokens int64 `json:"completion_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal([]byte(data), &chunk) != nil {
		return "", "", 0, 0
	}
	inTok, outTok = chunk.Usage.PromptTokens, chunk.Usage.CompletionTokens
	if len(chunk.Choices) == 0 {
		return "", "", inTok, outTok
	}
	choice := chunk.Choices[0]
	content = contentText(choice.Delta.Content)
	if content == "" {
		content = contentText(choice.Message.Content)
	}
	reasoning = choice.Delta.ReasoningContent
	if reasoning == "" {
		reasoning = choice.Delta.Reasoning
	}
	if reasoning == "" {
		reasoning = choice.Message.ReasoningContent
	}
	return content, reasoning, inTok, outTok
}

func contentText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) == nil {
		var b strings.Builder
		for _, p := range parts {
			b.WriteString(p.Text)
		}
		return b.String()
	}
	return ""
}
