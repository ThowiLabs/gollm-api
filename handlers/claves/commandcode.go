package claves

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"go.laravel.com/db"
	"go.laravel.com/web"

	"app/internal/freellmdb"
	"app/internal/llmapi"
)

// Login CommandCode con Studio (PROYECTO.md §57), idéntico al
// de gopencode / cmdc login. Studio solo acepta un callback de
// la forma http://localhost:<puerto>/callback: cualquier otra
// forma (IP de LAN, otro host, otra ruta como
// /claves-api/commandcode/callback) devuelve «Invalid Request:
// The callback URL is invalid or missing». Flujo:
//  1. POST /claves-api/commandcode/conectar (sesión + CSRF)
//     levanta un servidor efímero de un solo uso en 127.0.0.1,
//     primer puerto libre en 5959-5968 y si no cualquiera libre,
//     sirviendo /callback, ANTES de mostrar la URL. El state
//     anti-CSRF queda en settings con TTL de 10 minutos.
//  2. Se abre https://commandcode.ai/studio/auth/cli?callback=
//     <urlencoded http://localhost:<puerto>/callback>&state=...
//     Studio POSTa {apiKey,state,userId,userName,keyName} al
//     callback. Si el navegador está en la misma máquina que
//     GoLLM-API, la conexión se completa sola.
//  3. En servidor/VPS (o navegador en otra máquina) ese
//     localhost es la máquina del navegador, no el servidor:
//     Studio muestra la clave para copiar y el panel la acepta
//     pegada (la URL devuelta si trae apiKey/state, o la key
//     user_...), validada igual en /pegar.
//  4. Toda key se verifica con GET /alpha/whoami antes de
//     guardarse cifrada como api_key normal de commandcode.

const (
	commandCodeLoginSetting = "gollm_commandcode_login"
	commandCodeLoginTTL     = 10 * time.Minute
	// Rango de puertos del callback, como gopencode/cmdc.
	ccCallbackPortFirst = 5959
	ccCallbackPortLast  = 5968
)

type commandCodeLogin struct {
	State     string `json:"state"`
	ExpiresAt int64  `json:"expiresAt"`
	Mode      string `json:"mode"`
	Port      int    `json:"port"`
}

// ccQuerier es lo que ccSaveKey necesita de la BD: lo cumplen
// tanto db.From(r) (petición del panel) como *sql.DB (callback
// efímero, fuera de una petición Laravel).
type ccQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func ccSetSetting(r *web.Request, key, value string) error {
	_, err := db.From(r).ExecContext(r,
		"INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value",
		key, value)
	return err
}

func ccPendingLogin(r *web.Request) (commandCodeLogin, bool) {
	var raw string
	if err := db.From(r).QueryRowContext(r,
		"SELECT value FROM settings WHERE key = ?", commandCodeLoginSetting).Scan(&raw); err != nil {
		return commandCodeLogin{}, false
	}
	var login commandCodeLogin
	if json.Unmarshal([]byte(raw), &login) != nil || login.State == "" {
		return commandCodeLogin{}, false
	}
	if time.Now().Unix() > login.ExpiresAt {
		_, _ = db.From(r).ExecContext(r, "DELETE FROM settings WHERE key = ?", commandCodeLoginSetting)
		ccCloseAttempt()
		return commandCodeLogin{}, false
	}
	return login, true
}

func ccClearLogin(r *web.Request) {
	_, _ = db.From(r).ExecContext(r, "DELETE FROM settings WHERE key = ?", commandCodeLoginSetting)
}

func ccClearLoginQ(ctx context.Context, q ccQuerier) {
	_, _ = q.ExecContext(ctx, "DELETE FROM settings WHERE key = ?", commandCodeLoginSetting)
}

// ccIsLoopbackHost: el panel se abrió desde la misma máquina
// que sirve GoLLM-API, así que el callback localhost de Studio
// llega al listener efímero. Una IP de LAN no garantiza eso:
// el navegador puede estar en otra PC.
func ccIsLoopbackHost(host string) bool {
	hostname := host
	if h, _, err := net.SplitHostPort(host); err == nil {
		hostname = h
	}
	hostname = strings.Trim(strings.ToLower(strings.TrimSpace(hostname)), "[]")
	if hostname == "localhost" {
		return true
	}
	if ip := net.ParseIP(hostname); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

// ccDBPath lee el archivo de la BD principal de la petición,
// para que el callback efímero pueda abrirla y guardar la key.
func ccDBPath(r *web.Request) string {
	rows, err := db.From(r).QueryContext(r, "PRAGMA database_list")
	if err != nil {
		return ""
	}
	defer rows.Close()
	for rows.Next() {
		var seq int
		var name, file string
		if rows.Scan(&seq, &name, &file) == nil && name == "main" {
			return file
		}
	}
	return ""
}

// ccCallbackURL y ccStudioURL construyen las URLs exactamente
// como gopencode (login.go URL()): callback
// http://localhost:<puerto>/callback, QueryEscape en ambos
// parámetros, callback primero y state después.
func ccCallbackURL(port int) string {
	return fmt.Sprintf("http://localhost:%d/callback", port)
}

func ccStudioURL(port int, state string) string {
	return llmapi.CommandCodeStudioAuth + "?callback=" + url.QueryEscape(ccCallbackURL(port)) + "&state=" + url.QueryEscape(state)
}

// ccAttempt es un intento de login en curso con su listener
// efímero, como BrowserLoginAttempt de gopencode.
type ccAttempt struct {
	state  string
	port   int
	dbPath string
	server *http.Server
	timer  *time.Timer
	once   sync.Once
}

var (
	ccMu      sync.Mutex
	ccCurrent *ccAttempt
)

// ccBindCallbackListener enlaza 127.0.0.1 en el primer puerto
// libre del rango del CLI y, si están ocupados, en cualquiera.
func ccBindCallbackListener() (net.Listener, int, error) {
	for port := ccCallbackPortFirst; port <= ccCallbackPortLast; port++ {
		if ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port)); err == nil {
			return ln, port, nil
		}
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, 0, err
	}
	return ln, ln.Addr().(*net.TCPAddr).Port, nil
}

// ccStartAttempt cierra el intento anterior, enlaza el
// listener antes de que exista la URL y lo deja sirviendo
// /callback hasta que se completa o caduca el TTL.
func ccStartAttempt(dbPath string) (*ccAttempt, error) {
	stateBytes := make([]byte, 16)
	if _, err := rand.Read(stateBytes); err != nil {
		return nil, err
	}
	listener, port, err := ccBindCallbackListener()
	if err != nil {
		return nil, err
	}
	a := &ccAttempt{
		state:  hex.EncodeToString(stateBytes),
		port:   port,
		dbPath: dbPath,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/callback", a.handleCallback)
	a.server = &http.Server{Handler: mux}
	ccMu.Lock()
	previous := ccCurrent
	ccCurrent = a
	ccMu.Unlock()
	if previous != nil {
		previous.close()
	}
	go a.server.Serve(listener)
	a.timer = time.AfterFunc(commandCodeLoginTTL, func() { ccCloseAttemptIf(a) })
	return a, nil
}

func (a *ccAttempt) close() {
	a.once.Do(func() {
		if a.timer != nil {
			a.timer.Stop()
		}
		_ = a.server.Close()
	})
}

// ccCloseAttempt cierra el intento en curso, si lo hay.
func ccCloseAttempt() {
	ccMu.Lock()
	a := ccCurrent
	ccCurrent = nil
	ccMu.Unlock()
	if a != nil {
		a.close()
	}
}

func ccCloseAttemptIf(a *ccAttempt) {
	ccMu.Lock()
	if ccCurrent == a {
		ccCurrent = nil
	}
	ccMu.Unlock()
	a.close()
}

// ConectarCommandCode inicia un intento de login: listener
// efímero enlazado y URL de Studio con su callback y state.
func ConectarCommandCode(r *web.Request) *web.Response {
	if denied := requireUser(r); denied != nil {
		return denied
	}
	dbPath := ccDBPath(r)
	if dbPath == "" {
		return jsonError(http.StatusInternalServerError, "No se pudo localizar la base de datos para completar la conexión.")
	}
	attempt, err := ccStartAttempt(dbPath)
	if err != nil {
		return jsonError(http.StatusInternalServerError, "No se pudo abrir el puerto local de callback para el login de Studio.")
	}
	mode := "servidor"
	if ccIsLoopbackHost(r.Host) {
		mode = "local"
	}
	login := commandCodeLogin{
		State:     attempt.state,
		ExpiresAt: time.Now().Add(commandCodeLoginTTL).Unix(),
		Mode:      mode,
		Port:      attempt.port,
	}
	encoded, _ := json.Marshal(login)
	if err := ccSetSetting(r, commandCodeLoginSetting, string(encoded)); err != nil {
		ccCloseAttemptIf(attempt)
		return web.Fail(err)
	}
	res := web.JSON(map[string]any{
		"ok": true, "url": ccStudioURL(attempt.port, attempt.state),
		"callback": ccCallbackURL(attempt.port), "modo": mode,
		"expiraEnSegundos": int(commandCodeLoginTTL.Seconds()),
	})
	res.WithHeader("Cache-Control", "no-store")
	return res
}

type ccCallbackPayload struct {
	APIKey   string `json:"apiKey"`
	State    string `json:"state"`
	UserID   string `json:"userId"`
	UserName string `json:"userName"`
	KeyName  string `json:"keyName"`
}

func ccTrimPayload(p ccCallbackPayload) ccCallbackPayload {
	p.APIKey = strings.TrimSpace(p.APIKey)
	p.State = strings.TrimSpace(p.State)
	p.UserID = strings.TrimSpace(p.UserID)
	p.UserName = strings.TrimSpace(p.UserName)
	p.KeyName = strings.TrimSpace(p.KeyName)
	return p
}

// ccParseCallbackBody lee el payload de Studio: JSON o form,
// los mismos cinco campos en ambos.
func ccParseCallbackBody(body []byte) ccCallbackPayload {
	var payload ccCallbackPayload
	if len(body) > 0 {
		if json.Unmarshal(body, &payload) != nil {
			if vals, err := url.ParseQuery(string(body)); err == nil {
				payload = ccCallbackPayload{
					APIKey: vals.Get("apiKey"), State: vals.Get("state"),
					UserID: vals.Get("userId"), UserName: vals.Get("userName"), KeyName: vals.Get("keyName"),
				}
			}
		}
	}
	return ccTrimPayload(payload)
}

var ccCallbackOrigins = map[string]bool{
	"https://commandcode.ai":         true,
	"https://staging.commandcode.ai": true,
	"http://localhost:3000":          true,
}

func ccCallbackPage(status int, title, body string) (int, string) {
	return status, `<!DOCTYPE html><html lang="es"><head><meta charset="utf-8"><title>` +
		html.EscapeString(title) + ` · GoLLM-API</title></head><body><h1>` +
		html.EscapeString(title) + `</h1><p>` + html.EscapeString(body) +
		`</p><script>window.close()</script></body></html>`
}

// handleCallback sirve /callback en el listener efímero, como
// gopencode: preflight OPTIONS 204 con la allowlist de Studio
// y Access-Control-Allow-Private-Network, POST con los cinco
// campos y el state exacto; un payload inválido da 400 sin
// cancelar el intento. Al guardar, el listener se cierra.
func (a *ccAttempt) handleCallback(w http.ResponseWriter, r *http.Request) {
	if origin := r.Header.Get("Origin"); ccCallbackOrigins[origin] {
		w.Header().Set("Access-Control-Allow-Origin", origin)
	}
	w.Header().Set("Access-Control-Allow-Methods", "POST, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
	w.Header().Set("Access-Control-Allow-Private-Network", "true")
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	payload := ccParseCallbackBody(body)
	if payload.APIKey == "" || payload.UserID == "" || payload.UserName == "" || payload.KeyName == "" ||
		subtle.ConstantTimeCompare([]byte(payload.State), []byte(a.state)) != 1 {
		status, page := ccCallbackPage(http.StatusBadRequest, "Respuesta no válida",
			"Studio devolvió una respuesta incompleta o con un state que no coincide. El intento sigue vigente: prueba de nuevo o pega la clave en Claves API.")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
		fmt.Fprint(w, page)
		return
	}
	label := payload.KeyName + " · " + payload.UserName
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	pool, err := freellmdb.Open(a.dbPath)
	if err != nil {
		status, page := ccCallbackPage(http.StatusInternalServerError, "No se pudo guardar",
			"No se pudo abrir la base de datos de GoLLM-API. Pega la clave en Claves API para completar la conexión.")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
		fmt.Fprint(w, page)
		return
	}
	_, errText := ccSaveKeyQ(ctx, pool, payload.APIKey, label)
	if errText == "" {
		ccClearLoginQ(ctx, pool)
	}
	pool.Close()
	if errText != "" {
		status, page := ccCallbackPage(http.StatusBadRequest, "Clave rechazada", errText)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
		fmt.Fprint(w, page)
		return
	}
	status, page := ccCallbackPage(http.StatusOK, "CommandCode conectado",
		"La clave quedó guardada y verificada. Ya puedes cerrar esta pestaña y volver a GoLLM-API.")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	fmt.Fprint(w, page)
	// Un solo uso: cerrar tras responder, sin cortar la respuesta.
	go ccCloseAttemptIf(a)
}

// ccSaveKey verifica la key con whoami y la guarda cifrada
// como api_key normal (deduplicada por valor). Devuelve el
// id y un error en español listo para mostrar.
func ccSaveKey(r *web.Request, plain, label string) (int64, string) {
	return ccSaveKeyQ(r, db.From(r), plain, label)
}

func ccSaveKeyQ(ctx context.Context, q ccQuerier, plain, label string) (int64, string) {
	plain = strings.TrimSpace(plain)
	if !strings.HasPrefix(plain, "user_") {
		return 0, "la clave de CommandCode debe ser la user_... que entrega Studio"
	}
	if _, errText := llmapi.DBService().CommandCodeWhoamiFor(ctx, plain); errText != "" {
		return 0, errText
	}
	label = strings.TrimSpace(label)
	if label == "" {
		label = "CommandCode"
	}
	if len([]rune(label)) > 120 {
		label = string([]rune(label)[:120])
	}
	rows, err := q.QueryContext(ctx,
		"SELECT id, encrypted_key, iv, auth_tag FROM api_keys WHERE platform = ?", llmapi.CommandCodePlatform)
	if err != nil {
		return 0, "no se pudo leer la base de datos"
	}
	var existingID int64
	for rows.Next() {
		var id int64
		var encrypted, iv, tag string
		if rows.Scan(&id, &encrypted, &iv, &tag) == nil {
			if stored, derr := freellmdb.DecryptSecret(encrypted, iv, tag); derr == nil && stored == plain {
				existingID = id
			}
		}
	}
	rows.Close()
	if existingID > 0 {
		_, err := q.ExecContext(ctx, `
			UPDATE api_keys SET label = ?, status = 'healthy', enabled = 1,
				last_health_error = NULL, last_checked_at = datetime('now'),
				last_healthy_at = datetime('now')
			WHERE id = ?`, label, existingID)
		if err != nil {
			return 0, "no se pudo guardar la clave"
		}
		return existingID, ""
	}
	encrypted, iv, tag, err := freellmdb.EncryptSecret(plain)
	if err != nil {
		return 0, "no se pudo cifrar la clave"
	}
	res, err := q.ExecContext(ctx, `
		INSERT INTO api_keys (platform, label, group_label, encrypted_key, iv, auth_tag, status, enabled, base_url, monthly_request_cap, monthly_token_cap, last_checked_at, last_healthy_at)
		VALUES (?, ?, NULL, ?, ?, ?, 'healthy', 1, NULL, 0, 0, datetime('now'), datetime('now'))`,
		llmapi.CommandCodePlatform, label, encrypted, iv, tag)
	if err != nil {
		return 0, "no se pudo guardar la clave"
	}
	id, _ := res.LastInsertId()
	return id, ""
}

var ccKeyRe = regexp.MustCompile(`user_[A-Za-z0-9_\-]+`)

// ccExtractPasted saca apiKey y state de lo pegado: una URL
// con query/fragment, un JSON, un form, o la key suelta.
func ccExtractPasted(text string) (apiKey, state string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return "", ""
	}
	if u, err := url.Parse(text); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
		q := u.Query()
		apiKey, state = q.Get("apiKey"), q.Get("state")
		if apiKey == "" && u.Fragment != "" {
			if frag, ferr := url.ParseQuery(u.Fragment); ferr == nil {
				apiKey, state = frag.Get("apiKey"), frag.Get("state")
			}
		}
		if apiKey != "" {
			return apiKey, state
		}
	}
	var payload ccCallbackPayload
	if json.Unmarshal([]byte(text), &payload) == nil && payload.APIKey != "" {
		return payload.APIKey, payload.State
	}
	if vals, err := url.ParseQuery(text); err == nil && vals.Get("apiKey") != "" {
		return vals.Get("apiKey"), vals.Get("state")
	}
	if found := ccKeyRe.FindString(text); found != "" {
		return found, ""
	}
	return "", ""
}

// PegarCommandCode es el fallback de servidor: la URL que
// devolvió el navegador (con apiKey/state) o la key suelta.
func PegarCommandCode(r *web.Request) *web.Response {
	if denied := requireUser(r); denied != nil {
		return denied
	}
	login, ok := ccPendingLogin(r)
	if !ok {
		return jsonError(http.StatusBadRequest, "Primero pulsa Conectar CommandCode: el intento caducó o no existe.")
	}
	var in struct {
		Texto string `json:"texto"`
	}
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if json.Unmarshal(raw, &in) != nil || strings.TrimSpace(in.Texto) == "" {
		return jsonError(http.StatusBadRequest, "Pega la URL que devolvió el navegador o la clave user_... de Studio.")
	}
	apiKey, state := ccExtractPasted(in.Texto)
	if apiKey == "" {
		return jsonError(http.StatusBadRequest, "No se encontró una clave user_... en lo pegado.")
	}
	if state != "" && subtle.ConstantTimeCompare([]byte(state), []byte(login.State)) != 1 {
		return jsonError(http.StatusBadRequest, "El state de la URL no coincide con el intento vigente. Pulsa Conectar de nuevo y repite el flujo.")
	}
	id, errText := ccSaveKey(r, apiKey, "CommandCode")
	if errText != "" {
		return jsonError(http.StatusBadRequest, errText)
	}
	ccClearLogin(r)
	ccCloseAttempt()
	res := web.JSON(map[string]any{"ok": true, "id": id, "platform": llmapi.CommandCodePlatform})
	res.WithHeader("Cache-Control", "no-store")
	return res
}

// EstadoCommandCode resume la conexión sin exponer claves.
func EstadoCommandCode(r *web.Request) *web.Response {
	if denied := requireUser(r); denied != nil {
		return denied
	}
	keys, err := loadKeys(r, llmapi.CommandCodePlatform)
	if err != nil {
		return web.Fail(err)
	}
	type keyState struct {
		ID            int64  `json:"id"`
		Label         string `json:"label"`
		Masked        string `json:"masked"`
		Status        string `json:"status"`
		LastCheckedAt string `json:"lastCheckedAt"`
	}
	out := make([]keyState, 0, len(keys))
	for _, k := range keys {
		out = append(out, keyState{ID: k.ID, Label: k.Label, Masked: k.Masked, Status: k.Status, LastCheckedAt: k.LastCheckedAt})
	}
	login, pending := ccPendingLogin(r)
	var expiraEn int64
	if pending {
		expiraEn = login.ExpiresAt
	}
	res := web.JSON(map[string]any{
		"ok": true, "conectado": len(keys) > 0, "claves": out,
		"intentoPendiente": pending, "intentoExpiraEn": expiraEn,
	})
	res.WithHeader("Cache-Control", "no-store")
	return res
}

// DesconectarCommandCode borra las claves guardadas de
// CommandCode y cualquier intento pendiente.
func DesconectarCommandCode(r *web.Request) *web.Response {
	if denied := requireUser(r); denied != nil {
		return denied
	}
	res, err := db.From(r).ExecContext(r, "DELETE FROM api_keys WHERE platform = ?", llmapi.CommandCodePlatform)
	if err != nil {
		return web.Fail(err)
	}
	ccClearLogin(r)
	ccCloseAttempt()
	n, _ := res.RowsAffected()
	out := web.JSON(map[string]any{"ok": true, "borradas": n})
	out.WithHeader("Cache-Control", "no-store")
	return out
}
