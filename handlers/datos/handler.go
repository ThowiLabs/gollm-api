// Package datos serves the Datos page: key export/import, backups,
// declarative config and catalog sync in the original FreeLLMAPI
// formats (internal/portability). Like the playground it is the
// application's own page at the top level (/datos), linked from the
// panel sidebar, behind the same session; sensitive actions
// (export, backup create/download/restore/delete, declarative
// import) additionally require password reauth (scrypt), like the
// original's export gate.
package datos

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"go.laravel.com/auth"
	"go.laravel.com/db"
	"go.laravel.com/web"

	"app/internal/gollmauth"
	"app/internal/portability"
	"app/internal/shell"
	"app/models"
)

func currentUser(r *web.Request) (user *models.User) {
	defer func() {
		if recover() != nil {
			user = nil
		}
	}()
	if !auth.Check(r) {
		return nil
	}
	return auth.User[models.User](r)
}

func jsonError(status int, message string) *web.Response {
	res := web.JSON(map[string]any{"error": map[string]string{"message": message}})
	res.WithStatus(status)
	return res
}

func errorResponse(err error) *web.Response {
	var uploadErr *portability.UploadError
	if errors.As(err, &uploadErr) {
		return jsonError(uploadErr.Status, uploadErr.Message)
	}
	var backupErr *portability.BackupError
	if errors.As(err, &backupErr) {
		return jsonError(backupErr.Status, backupErr.Message)
	}
	if errors.Is(err, portability.ErrNoKeysToExport) {
		return jsonError(http.StatusNotFound, err.Error())
	}
	return web.Fail(err)
}

func requireUser(r *web.Request) (*models.User, *web.Response) {
	user := currentUser(r)
	if user == nil {
		return nil, jsonError(http.StatusUnauthorized, "Inicia sesión primero.")
	}
	return user, nil
}

func requireReauth(r *web.Request, user *models.User, password string) *web.Response {
	if password == "" || !gollmauth.VerifyPassword(password, user.PasswordHash) {
		return jsonError(http.StatusUnauthorized, "Contraseña incorrecta: esta acción exige reautenticación.")
	}
	return nil
}

type passwordBody struct {
	Password     string   `json:"password"`
	FilePassword string   `json:"filePassword"`
	Confirm      string   `json:"confirm"`
	Format       string   `json:"format"`
	Healthy      bool     `json:"healthy"`
	Tables       []string `json:"tables"`
}

func readBody(r *web.Request, limit int64) ([]byte, error) {
	return io.ReadAll(io.LimitReader(r.Body, limit))
}

func parsePasswordBody(r *web.Request) passwordBody {
	var body passwordBody
	raw, err := readBody(r, 1<<20)
	if err == nil && len(raw) > 0 {
		_ = json.Unmarshal(raw, &body)
	}
	if body.Password == "" {
		body.Password = r.FormValue("password")
	}
	if body.Confirm == "" {
		body.Confirm = r.FormValue("confirm")
	}
	if body.Format == "" {
		body.Format = r.FormValue("format")
	}
	if r.FormValue("healthy") == "true" {
		body.Healthy = true
	}
	return body
}

func downloadResponse(filename, contentType string, content []byte) *web.Response {
	res := web.Stream(func(w io.Writer) error {
		_, err := w.Write(content)
		return err
	})
	res.WithHeader("Content-Type", contentType)
	res.WithHeader("Content-Disposition", `attachment; filename="`+filename+`"`)
	return res
}

// Show renders the Datos page.
func Show(r *web.Request) *web.Response {
	if currentUser(r) == nil {
		return web.Redirect("/login")
	}
	token := ""
	if r.HasSession() {
		token = r.Session().Token()
	}
	return shell.Page(page(token))
}

// ExportKeys downloads keys in the original format after reauth.
func ExportKeys(r *web.Request) *web.Response {
	user, denied := requireUser(r)
	if denied != nil {
		return denied
	}
	body := parsePasswordBody(r)
	if denied := requireReauth(r, user, body.Password); denied != nil {
		return denied
	}
	keys, err := portability.LoadExportKeys(r, db.From(r), body.Healthy)
	if err != nil {
		return web.Fail(err)
	}
	content, filename, contentType, err := portability.RenderExport(keys, body.Format, time.Now())
	if err != nil {
		return errorResponse(err)
	}
	return downloadResponse(filename, contentType, content)
}

const (
	maxImportFileBytes = 5 << 20
	maxImportFiles     = 10
)

var allowedImportExt = map[string]bool{
	".env": true, ".json": true, ".jsonc": true, ".md": true, ".txt": true, ".csv": true,
}

// uploadForm binds multipart uploads through the framework's own
// parser: the router already consumed the body in ParseInput, so
// r.ParseMultipartForm would see EOF. Uploads bind by field name.
type uploadForm struct {
	Files        []*web.Upload `json:"files"`
	File         *web.Upload   `json:"file"`
	Password     string        `json:"password"`
	FilePassword string        `json:"file_password"`
	Confirm      string        `json:"confirm"`
}

func readUploads(r *web.Request, field string) ([]portability.UploadedFile, uploadForm, *web.Response) {
	return readUploadsLimit(r, field, maxImportFileBytes, true)
}

func readUploadsLimit(r *web.Request, field string, maxBytes int64, checkExt bool) ([]portability.UploadedFile, uploadForm, *web.Response) {
	form, err := r.Bind[uploadForm]()
	if err != nil {
		return nil, form, jsonError(http.StatusBadRequest, "No se pudo leer la subida: "+err.Error())
	}
	var uploads []*web.Upload
	if field == "files" {
		uploads = form.Files
	} else if form.File != nil {
		uploads = []*web.Upload{form.File}
	}
	if len(uploads) == 0 {
		return nil, form, jsonError(http.StatusBadRequest, "No files uploaded")
	}
	if len(uploads) > maxImportFiles {
		return nil, form, jsonError(http.StatusRequestEntityTooLarge, "Too many files. Maximum is 10")
	}
	var files []portability.UploadedFile
	for _, upload := range uploads {
		if checkExt {
			ext := ""
			if idx := strings.LastIndex(upload.Name, "."); idx != -1 {
				ext = strings.ToLower(upload.Name[idx:])
			}
			if ext != "" && !allowedImportExt[ext] {
				return nil, form, jsonError(http.StatusBadRequest, "Unsupported file type")
			}
		}
		if upload.Size > maxBytes {
			return nil, form, jsonError(http.StatusRequestEntityTooLarge, "File too large. Maximum size is 5MB")
		}
		f, err := upload.Open()
		if err != nil {
			return nil, form, web.Fail(err)
		}
		content, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
		f.Close()
		if err != nil {
			return nil, form, web.Fail(err)
		}
		if int64(len(content)) > maxBytes {
			return nil, form, jsonError(http.StatusRequestEntityTooLarge, "File too large. Maximum size is 5MB")
		}
		files = append(files, portability.UploadedFile{Name: upload.Name, Content: string(content)})
	}
	return files, form, nil
}

// ImportPreview parses uploads and marks duplicates.
func ImportPreview(r *web.Request) *web.Response {
	if _, denied := requireUser(r); denied != nil {
		return denied
	}
	files, _, denied := readUploads(r, "files")
	if denied != nil {
		return denied
	}
	result, err := portability.PreviewFiles(r, db.From(r), files)
	if err != nil {
		return errorResponse(err)
	}
	return web.JSON(result)
}

// ImportDirect imports one uploaded file directly (original /import).
func ImportDirect(r *web.Request) *web.Response {
	if _, denied := requireUser(r); denied != nil {
		return denied
	}
	files, _, denied := readUploads(r, "file")
	if denied != nil {
		return denied
	}
	result, err := portability.ImportFile(r, db.From(r), files[0])
	if err != nil {
		return errorResponse(err)
	}
	return web.JSON(result)
}

// ImportSelected imports the preview selection.
func ImportSelected(r *web.Request) *web.Response {
	if _, denied := requireUser(r); denied != nil {
		return denied
	}
	raw, err := readBody(r, 4<<20)
	if err != nil {
		return web.Fail(err)
	}
	var payload struct {
		Keys []portability.SelectedKey `json:"keys"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return jsonError(http.StatusBadRequest, "keys: "+err.Error())
	}
	result, err := portability.ImportSelected(r, db.From(r), payload.Keys)
	if err != nil {
		return errorResponse(err)
	}
	return web.JSON(result)
}

func dbPath(r *web.Request) (string, error) {
	return portability.DBPathOf(r, db.From(r))
}

// ExportGlobalConfig descarga toda la configuración (providers,
// claves, modelos, perfiles y ajustes) en un archivo cifrado con
// contraseña, tras reauth. Sin la contraseña del archivo no se
// puede leer ninguna clave.
func ExportGlobalConfig(r *web.Request) *web.Response {
	user, denied := requireUser(r)
	if denied != nil {
		return denied
	}
	body := parsePasswordBody(r)
	if denied := requireReauth(r, user, body.Password); denied != nil {
		return denied
	}
	content, filename, err := portability.ExportGlobalConfig(r, db.From(r), body.FilePassword)
	if err != nil {
		return errorResponse(err)
	}
	return downloadResponse(filename, "application/json", content)
}

// PreviewGlobalConfig resume el archivo sin mostrar secretos.
func PreviewGlobalConfig(r *web.Request) *web.Response {
	user, denied := requireUser(r)
	if denied != nil {
		return denied
	}
	files, form, denied := readUploadsLimit(r, "file", 64<<20, false)
	if denied != nil {
		return denied
	}
	if denied := requireReauth(r, user, form.Password); denied != nil {
		return denied
	}
	preview, err := portability.PreviewGlobalConfig([]byte(files[0].Content), form.FilePassword)
	if err != nil {
		return errorResponse(err)
	}
	return web.JSON(preview)
}

// ImportGlobalConfig reemplaza la configuración tras reauth y
// confirmación escrita; guarda copia pre-restore antes.
func ImportGlobalConfig(r *web.Request) *web.Response {
	user, denied := requireUser(r)
	if denied != nil {
		return denied
	}
	files, form, denied := readUploadsLimit(r, "file", 64<<20, false)
	if denied != nil {
		return denied
	}
	if denied := requireReauth(r, user, form.Password); denied != nil {
		return denied
	}
	if form.Confirm != "IMPORTAR" {
		return jsonError(http.StatusBadRequest, "Escribe IMPORTAR para confirmar: la importación reemplaza providers, claves, modelos, perfiles y ajustes actuales (se guarda una copia previa).")
	}
	path, err := dbPath(r)
	if err != nil {
		return web.Fail(err)
	}
	preview, snapshot, err := portability.ImportGlobalConfig(r, db.From(r).Pool(), path, []byte(files[0].Content), form.FilePassword)
	if err != nil {
		return errorResponse(err)
	}
	return web.JSON(map[string]any{"preview": preview, "snapshot": snapshot})
}

// BackupTables lists backupable tables (original GET /tables).
func BackupTables(r *web.Request) *web.Response {
	if _, denied := requireUser(r); denied != nil {
		return denied
	}
	tables, err := portability.ListBackupTables(r, db.From(r))
	if err != nil {
		return web.Fail(err)
	}
	return web.JSON(map[string]any{"tables": tables})
}

// BackupList lists stored backups.
func BackupList(r *web.Request) *web.Response {
	if _, denied := requireUser(r); denied != nil {
		return denied
	}
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	pageSize, _ := strconv.Atoi(r.URL.Query().Get("pageSize"))
	items, total, err := portability.ListBackups(r, db.From(r), page, pageSize)
	if err != nil {
		return web.Fail(err)
	}
	return web.JSON(map[string]any{"items": items, "total": total})
}

// BackupCreate creates a manual backup after reauth.
func BackupCreate(r *web.Request) *web.Response {
	user, denied := requireUser(r)
	if denied != nil {
		return denied
	}
	body := parsePasswordBody(r)
	if denied := requireReauth(r, user, body.Password); denied != nil {
		return denied
	}
	path, err := dbPath(r)
	if err != nil {
		return web.Fail(err)
	}
	meta, err := portability.CreateBackup(r, db.From(r), path, body.Tables, "manual")
	if err != nil {
		return errorResponse(err)
	}
	res := web.JSON(map[string]any{"backup": meta})
	res.WithStatus(http.StatusCreated)
	return res
}

// BackupDownload downloads a stored backup after reauth.
func BackupDownload(r *web.Request) *web.Response {
	user, denied := requireUser(r)
	if denied != nil {
		return denied
	}
	body := parsePasswordBody(r)
	if denied := requireReauth(r, user, body.Password); denied != nil {
		return denied
	}
	id, err := r.PathInt("id")
	if err != nil {
		return jsonError(http.StatusBadRequest, "Invalid backup id")
	}
	path, err := dbPath(r)
	if err != nil {
		return web.Fail(err)
	}
	filePath, filename, err := portability.GetBackupFile(r, db.From(r), path, int64(id))
	if err != nil {
		return errorResponse(err)
	}
	content, err := os.ReadFile(filePath)
	if err != nil {
		return errorResponse(err)
	}
	return downloadResponse(filename, "application/sql; charset=utf-8", content)
}

func requireRestoreConfirmation(body passwordBody) *web.Response {
	if body.Confirm != "RESTAURAR" {
		return jsonError(http.StatusBadRequest, "Escribe RESTAURAR para confirmar: la restauración reemplaza los datos actuales (se guarda una copia previa pre-restore).")
	}
	return nil
}

// BackupRestore restores a stored backup after reauth + confirmation.
func BackupRestore(r *web.Request) *web.Response {
	user, denied := requireUser(r)
	if denied != nil {
		return denied
	}
	body := parsePasswordBody(r)
	if denied := requireReauth(r, user, body.Password); denied != nil {
		return denied
	}
	if denied := requireRestoreConfirmation(body); denied != nil {
		return denied
	}
	id, err := r.PathInt("id")
	if err != nil {
		return jsonError(http.StatusBadRequest, "Invalid backup id")
	}
	path, err := dbPath(r)
	if err != nil {
		return web.Fail(err)
	}
	backup, snapshot, err := portability.RestoreBackupByID(r, db.From(r).Pool(), path, int64(id))
	if err != nil {
		return errorResponse(err)
	}
	return web.JSON(map[string]any{"backup": backup, "snapshot": snapshot})
}

// BackupRestoreUpload restores an uploaded dump file (gollm-api
// addition; same validation as the original's stored restore).
func BackupRestoreUpload(r *web.Request) *web.Response {
	user, denied := requireUser(r)
	if denied != nil {
		return denied
	}
	files, form, denied := readUploadsLimit(r, "file", 256<<20, false)
	if denied != nil {
		return denied
	}
	body := passwordBody{Password: form.Password, Confirm: form.Confirm}
	if denied := requireReauth(r, user, body.Password); denied != nil {
		return denied
	}
	if denied := requireRestoreConfirmation(body); denied != nil {
		return denied
	}
	path, err := dbPath(r)
	if err != nil {
		return web.Fail(err)
	}
	snapshot, err := portability.RestoreDump(r, db.From(r).Pool(), path, files[0].Content)
	if err != nil {
		return errorResponse(err)
	}
	return web.JSON(map[string]any{"snapshot": snapshot})
}

// BackupDelete deletes a stored backup after reauth.
func BackupDelete(r *web.Request) *web.Response {
	user, denied := requireUser(r)
	if denied != nil {
		return denied
	}
	body := parsePasswordBody(r)
	if denied := requireReauth(r, user, body.Password); denied != nil {
		return denied
	}
	id, err := r.PathInt("id")
	if err != nil {
		return jsonError(http.StatusBadRequest, "Invalid backup id")
	}
	path, err := dbPath(r)
	if err != nil {
		return web.Fail(err)
	}
	if err := portability.DeleteBackup(r, db.From(r), path, int64(id)); err != nil {
		return errorResponse(err)
	}
	return web.JSON(map[string]bool{"success": true})
}

// BackupScheduleGet returns the schedule plus retention and
// last/next run for the Datos controls.
func BackupScheduleGet(r *web.Request) *web.Response {
	if _, denied := requireUser(r); denied != nil {
		return denied
	}
	return web.JSON(portability.ReadBackupScheduleState(r, db.From(r), time.Now()))
}

// BackupSchedulePut stores the schedule (original backup_schedule
// setting) and, when present, the retention cap
// (gollm_backup_retention). The in-process scheduler reads both
// on every 60s tick, so changes apply without a restart.
func BackupSchedulePut(r *web.Request) *web.Response {
	if _, denied := requireUser(r); denied != nil {
		return denied
	}
	raw, err := readBody(r, 1<<20)
	if err != nil {
		return web.Fail(err)
	}
	var body struct {
		portability.BackupSchedule
		Retention *int `json:"retention"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return jsonError(http.StatusBadRequest, err.Error())
	}
	schedule := body.BackupSchedule
	if strings.TrimSpace(schedule.BackupPath) == "" {
		// La UI de Datos no edita backupPath: conservar el guardado
		// en vez de borrarlo al guardar frecuencia/retención.
		schedule.BackupPath = portability.ReadBackupSchedule(r, db.From(r)).BackupPath
	}
	if schedule.IntervalDays < 1 {
		schedule.IntervalDays = 1
	}
	if schedule.Time == "" {
		schedule.Time = "03:00"
	}
	path, err := dbPath(r)
	if err != nil {
		return web.Fail(err)
	}
	if strings.TrimSpace(schedule.BackupPath) != "" {
		if _, err := portability.ResolveBackupDir(path, schedule.BackupPath); err != nil {
			return errorResponse(err)
		}
	}
	if err := portability.WriteBackupSchedule(r, db.From(r), schedule); err != nil {
		return web.Fail(err)
	}
	if body.Retention != nil {
		if err := portability.SetBackupRetention(r, db.From(r), *body.Retention); err != nil {
			return errorResponse(err)
		}
	}
	return web.JSON(portability.ReadBackupScheduleState(r, db.From(r), time.Now()))
}

// CatalogState returns catalog sync state.
func CatalogState(r *web.Request) *web.Response {
	if _, denied := requireUser(r); denied != nil {
		return denied
	}
	return web.JSON(portability.GetCatalogState(r, db.From(r)))
}

// CatalogSync runs a manual signed-catalog sync.
func CatalogSync(r *web.Request) *web.Response {
	if _, denied := requireUser(r); denied != nil {
		return denied
	}
	var body struct {
		Force bool `json:"force"`
	}
	raw, _ := readBody(r, 1<<20)
	_ = json.Unmarshal(raw, &body)
	result := portability.SyncCatalog(r, db.From(r).Pool(), body.Force)
	return web.JSON(result)
}

// DeclarativeImport applies a declarative config document after
// reauth (it writes keys).
func DeclarativeImport(r *web.Request) *web.Response {
	user, denied := requireUser(r)
	if denied != nil {
		return denied
	}
	files, form, denied := readUploads(r, "file")
	if denied != nil {
		return denied
	}
	if denied := requireReauth(r, user, form.Password); denied != nil {
		return denied
	}
	result, err := portability.ApplyDeclarativeConfig(r, db.From(r), []byte(files[0].Content))
	if err != nil {
		return jsonError(http.StatusBadRequest, err.Error())
	}
	return web.JSON(result)
}
