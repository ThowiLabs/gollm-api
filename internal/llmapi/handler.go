package llmapi

import (
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"go.laravel.com/web"
)

// Handlers for the /v1 surface. They live in the web route group
// (the API group mounts under /api) with CSRF removed and a long
// timeout; authentication is the unified key, not a session.
// OpenAI-shaped surfaces take Authorization: Bearer; the
// Anthropic surface (/v1/messages, count_tokens, and the
// Anthropic-shaped /v1/models) also accepts x-api-key, as an
// Anthropic client pointed at this server sends it.

func service() *Service {
	return &Service{Store: DBStore{}}
}

// DBService is the gateway over the request database, for in-process
// callers that authenticate by session instead of the unified key
// (the panel playground): same routing, failover and requests log,
// no bearer involved.
func DBService() *Service { return service() }

func unauthorized() *web.Response {
	res := web.JSON(rawJSON(ErrorBody("invalid API key", "invalid_request_error", "invalid_api_key")))
	res.WithStatus(http.StatusUnauthorized)
	return res
}

func unauthorizedAnthropic() *web.Response {
	res := web.JSON(rawJSON(AnthropicErrorBody("invalid x-api-key", "authentication_error", "invalid_api_key")))
	res.WithStatus(http.StatusUnauthorized)
	return res
}

// rawJSON keeps an already-encoded body from being re-encoded.
type rawJSON []byte

func (r rawJSON) MarshalJSON() ([]byte, error) { return r, nil }

// authorize checks the bearer key; with allowXAPIKey the unified
// key may also arrive as x-api-key (Anthropic clients). Either
// header carrying the right key authorizes.
func authorize(r *web.Request, allowXAPIKey bool) (*Service, bool, error) {
	return authorizeWith(service(), r, allowXAPIKey)
}

func authorizeWith(svc *Service, r *web.Request, allowXAPIKey bool) (*Service, bool, error) {
	candidates := []string{r.BearerToken()}
	if allowXAPIKey {
		candidates = append(candidates, r.Header.Get("x-api-key"))
	}
	for _, candidate := range candidates {
		if candidate == "" {
			continue
		}
		ok, err := svc.Authorized(r, candidate)
		if err != nil {
			return nil, false, err
		}
		if ok {
			return svc, true, nil
		}
	}
	return svc, false, nil
}

func authorizeOpenAI(r *web.Request) (*Service, *web.Response) {
	svc, ok, err := authorize(r, false)
	if err != nil {
		return nil, web.Fail(err)
	}
	if !ok {
		return nil, unauthorized()
	}
	return svc, nil
}

func authorizeAnthropic(r *web.Request) (*Service, *web.Response) {
	svc, ok, err := authorize(r, true)
	if err != nil {
		return nil, web.Fail(err)
	}
	if !ok {
		return nil, unauthorizedAnthropic()
	}
	return svc, nil
}

// resultResponse renders a finished or streaming Result. Streaming
// uses raw web.Stream (not StreamEvents, whose final update event
// would corrupt the SSE the client parses).
func resultResponse(result Result) *web.Response {
	if result.Stream != nil {
		stream, finish := result.Stream, result.Finish
		res := web.Stream(func(w io.Writer) error {
			in, out, copyErr := CopyStream(stream, w)
			stream.Close()
			if finish != nil {
				finish(in, out, copyErr)
			}
			return nil
		})
		res.WithHeader("Content-Type", "text/event-stream")
		res.WithHeader("Cache-Control", "no-cache")
		res.WithHeader("X-Accel-Buffering", "no")
		return res
	}
	res := web.JSON(rawJSON(result.Body))
	res.WithStatus(result.Status)
	if result.RetryAfterSec > 0 {
		res.WithHeader("Retry-After", fmt.Sprint(result.RetryAfterSec))
	}
	return res
}

const maxBodyBytes = 32 << 20

func readBody(r *web.Request) ([]byte, *web.Response) {
	return readBodyShape(r, false)
}

// readBodyShape reads the request body with a hard cap. One byte
// past the cap proves overflow and answers 413 in the surface's
// error shape, instead of silently truncating into a confusing
// invalid-JSON 400 (images ride base64, so the cap is generous).
func readBodyShape(r *web.Request, anthropic bool) ([]byte, *web.Response) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes+1))
	if err != nil {
		return nil, web.Fail(err)
	}
	if len(raw) > maxBodyBytes {
		msg := "el cuerpo de la petición supera los 32 MB"
		var res *web.Response
		if anthropic {
			res = web.JSON(rawJSON(AnthropicErrorBody(msg, "request_too_large", "request_too_large")))
		} else {
			res = web.JSON(rawJSON(ErrorBody(msg, "invalid_request_error", "request_too_large")))
		}
		res.WithStatus(http.StatusRequestEntityTooLarge)
		return nil, res
	}
	return raw, nil
}

// Models serves GET /v1/models. With an anthropic-version header
// (Claude Code / Anthropic SDK model discovery) it answers in
// Anthropic shape and accepts x-api-key; otherwise OpenAI shape
// with bearer auth. Embedding families are not listed, matching
// the original: /v1/models is the chat catalog (see PROYECTO §22).
func Models(r *web.Request) *web.Response {
	if r.Header.Get("anthropic-version") != "" {
		svc, ctx, _, denied := authCtx(r, true)
		if denied != nil {
			return denied
		}
		body, err := svc.AnthropicModelsBody(ctx)
		if err != nil {
			return web.Fail(err)
		}
		return withHeaders(web.JSON(rawJSON(body)), r, nil)
	}
	svc, ctx, _, denied := authCtx(r, false)
	if denied != nil {
		return denied
	}
	body, err := svc.ModelsBody(ctx)
	if err != nil {
		return web.Fail(err)
	}
	return withHeaders(web.JSON(rawJSON(body)), r, nil)
}

// ChatCompletions serves POST /v1/chat/completions.
func ChatCompletions(r *web.Request) *web.Response {
	svc, ctx, _, denied := authCtx(r, false)
	if denied != nil {
		return denied
	}
	raw, failRes := readBody(r)
	if failRes != nil {
		return failRes
	}
	return chatWithExtras(svc, ctx, r, raw)
}

// Embeddings serves POST /v1/embeddings.
func Embeddings(r *web.Request) *web.Response {
	svc, ctx, _, denied := authCtx(r, false)
	if denied != nil {
		return denied
	}
	raw, failRes := readBody(r)
	if failRes != nil {
		return failRes
	}
	return respond(r, svc.Embeddings(ctx, raw))
}

// Responses serves POST /v1/responses.
func Responses(r *web.Request) *web.Response {
	svc, ctx, _, denied := authCtx(r, false)
	if denied != nil {
		return denied
	}
	raw, failRes := readBody(r)
	if failRes != nil {
		return failRes
	}
	return respond(r, svc.Responses(ctx, raw))
}

// Messages serves POST /v1/messages (Anthropic Messages API).
func Messages(r *web.Request) *web.Response {
	svc, ctx, _, denied := authCtx(r, true)
	if denied != nil {
		return denied
	}
	raw, failRes := readBodyShape(r, true)
	if failRes != nil {
		return failRes
	}
	return respond(r, svc.Messages(ctx, raw))
}

// CountTokens serves POST /v1/messages/count_tokens.
func CountTokens(r *web.Request) *web.Response {
	svc, ctx, _, denied := authCtx(r, true)
	if denied != nil {
		return denied
	}
	raw, failRes := readBodyShape(r, true)
	if failRes != nil {
		return failRes
	}
	return respond(r, svc.CountTokensCtx(ctx, raw))
}

// Images serves POST /v1/images/generations.
func Images(r *web.Request) *web.Response {
	svc, ctx, _, denied := authCtx(r, false)
	if denied != nil {
		return denied
	}
	raw, failRes := readBody(r)
	if failRes != nil {
		return failRes
	}
	return respond(r, svc.Images(ctx, raw))
}

// Search serves POST /v1/search (web search over the key pool,
// ronda C). Error envelope and codes mirror the original.
func Search(r *web.Request) *web.Response {
	svc, ctx, _, denied := authCtx(r, false)
	if denied != nil {
		return denied
	}
	raw, failRes := readBody(r)
	if failRes != nil {
		return failRes
	}
	return respond(r, svc.Search(ctx, raw))
}

// SearchEngines serves GET /v1/search/engines: the enabled engines
// a caller can pin with `engine`, with availability.
func SearchEngines(r *web.Request) *web.Response {
	svc, ctx, _, denied := authCtx(r, false)
	if denied != nil {
		return denied
	}
	body, err := svc.SearchEnginesBody(ctx)
	if err != nil {
		return web.Fail(err)
	}
	return web.JSON(rawJSON(body))
}

// Decisions serves POST /v1/decisions and its /v1/systemone
// alias (decision models, ronda D1).
func Decisions(r *web.Request) *web.Response {
	svc, ctx, _, denied := authCtx(r, false)
	if denied != nil {
		return denied
	}
	raw, failRes := readBody(r)
	if failRes != nil {
		return failRes
	}
	return respond(r, svc.Decisions(ctx, raw))
}

// DecisionModels serves GET /v1/decisions/models.
func DecisionModels(r *web.Request) *web.Response {
	svc, ctx, _, denied := authCtx(r, false)
	if denied != nil {
		return denied
	}
	body, err := svc.DecisionModelsBody(ctx)
	if err != nil {
		return web.Fail(err)
	}
	return web.JSON(rawJSON(body))
}

// TextModels serves GET /v1/text/models (specialists).
func TextModels(r *web.Request) *web.Response {
	svc, ctx, _, denied := authCtx(r, false)
	if denied != nil {
		return denied
	}
	body, err := svc.TextModelsBody(ctx)
	if err != nil {
		return web.Fail(err)
	}
	return web.JSON(rawJSON(body))
}

// TextTranslate serves POST /v1/text/translate.
func TextTranslate(r *web.Request) *web.Response {
	return specialistHandler(r, "translation")
}

// TextSummarize serves POST /v1/text/summarize.
func TextSummarize(r *web.Request) *web.Response {
	return specialistHandler(r, "summarization")
}

func specialistHandler(r *web.Request, task string) *web.Response {
	svc, ctx, _, denied := authCtx(r, false)
	if denied != nil {
		return denied
	}
	raw, failRes := readBody(r)
	if failRes != nil {
		return failRes
	}
	return respond(r, svc.Specialist(ctx, task, raw))
}

// Speech serves POST /v1/audio/speech: raw audio bytes out, like
// OpenAI; errors keep the JSON envelope.
func Speech(r *web.Request) *web.Response {
	svc, ctx, _, denied := authCtx(r, false)
	if denied != nil {
		return denied
	}
	raw, failRes := readBody(r)
	if failRes != nil {
		return failRes
	}
	out := svc.Speech(ctx, raw)
	if out.Status != 200 || len(out.Audio) == 0 {
		return resultResponse(out.Result)
	}
	audio := out.Audio
	res := web.Stream(func(w io.Writer) error {
		_, err := w.Write(audio)
		return err
	})
	res.WithHeader("Content-Type", out.ContentType)
	res.WithHeader("X-Provider", out.Platform)
	res.WithHeader("X-Model", out.ServedModel)
	return res
}

type transcriptionForm struct {
	File           *web.Upload `json:"file"`
	Model          string      `json:"model"`
	Language       string      `json:"language"`
	Prompt         string      `json:"prompt"`
	Temperature    string      `json:"temperature"`
	ResponseFormat string      `json:"response_format"`
}

func transcriptionError(status int, message, code string) *web.Response {
	res := web.JSON(rawJSON(ErrorBody(message, "invalid_request_error", code)))
	res.WithStatus(status)
	return res
}

// Transcriptions serves POST /v1/audio/transcriptions (multipart,
// held in memory). Validation mirrors the original route: auth
// first, file required, model required (whisper-1/auto pin the
// router), response_format in json/text/verbose_json/vtt, srt
// refused 400 unsupported_format, temperature 0..1.
func Transcriptions(r *web.Request) *web.Response {
	svc, ctx, _, denied := authCtx(r, false)
	if denied != nil {
		return denied
	}
	form, err := r.Bind[transcriptionForm]()
	if err != nil || form.File == nil {
		return transcriptionError(400,
			"Invalid request: `file` is required (multipart/form-data audio upload).", "invalid_request")
	}
	if form.File.Size > MaxTranscriptionBytes {
		return transcriptionError(413,
			"Audio file too large: the maximum upload size is 25 MB.", "file_too_large")
	}
	f, err := form.File.Open()
	if err != nil {
		return web.Fail(err)
	}
	content, err := io.ReadAll(io.LimitReader(f, MaxTranscriptionBytes+1))
	f.Close()
	if err != nil {
		return web.Fail(err)
	}
	if len(content) == 0 {
		return transcriptionError(400,
			"Invalid request: `file` is required (multipart/form-data audio upload).", "invalid_request")
	}
	model := strings.TrimSpace(form.Model)
	if model == "" {
		// FormValue fallback for fields the binder left empty.
		model = strings.TrimSpace(r.FormValue("model"))
	}
	if model == "" {
		return transcriptionError(400,
			"Invalid request: `model` is required (use 'whisper-1' or 'auto' to let the router decide).",
			"invalid_request")
	}
	format := strings.TrimSpace(form.ResponseFormat)
	if format == "" {
		format = strings.TrimSpace(r.FormValue("response_format"))
	}
	if format == "" {
		format = "json"
	}
	switch format {
	case "json", "text", "verbose_json", "vtt":
	case "srt":
		return transcriptionError(400,
			"response_format 'srt' is not supported: no configured provider produces srt natively. Use json, text, verbose_json, or vtt.",
			"unsupported_format")
	default:
		return transcriptionError(400,
			fmt.Sprintf("Invalid response_format '%s'. Supported: json, text, verbose_json, vtt.", format),
			"invalid_request")
	}
	var temperature *float64
	tempRaw := strings.TrimSpace(form.Temperature)
	if tempRaw == "" {
		tempRaw = strings.TrimSpace(r.FormValue("temperature"))
	}
	if tempRaw != "" {
		value, err := strconv.ParseFloat(tempRaw, 64)
		if err != nil || value < 0 || value > 1 {
			return transcriptionError(400, "Invalid temperature: must be a number between 0 and 1.", "invalid_request")
		}
		temperature = &value
	}
	language := strings.TrimSpace(form.Language)
	if language == "" {
		language = strings.TrimSpace(r.FormValue("language"))
	}
	prompt := form.Prompt
	if prompt == "" {
		prompt = r.FormValue("prompt")
	}
	mimeType := mime.TypeByExtension(strings.ToLower(filepath.Ext(form.File.Name)))
	out := svc.Transcribe(ctx, TranscriptionRequest{
		Model:          model,
		File:           content,
		Filename:       form.File.Name,
		MIMEType:       mimeType,
		Language:       language,
		Prompt:         prompt,
		Temperature:    temperature,
		ResponseFormat: format,
	})
	if out.Status != 200 {
		return resultResponse(out.Result)
	}
	if format == "text" {
		res := web.Stream(func(w io.Writer) error {
			_, err := io.WriteString(w, out.Text)
			return err
		})
		res.WithHeader("Content-Type", "text/plain")
		res.WithHeader("X-Provider", out.Platform)
		res.WithHeader("X-Model", out.ServedModel)
		return res
	}
	if format == "vtt" {
		res := web.Stream(func(w io.Writer) error {
			_, err := io.WriteString(w, out.VTT)
			return err
		})
		res.WithHeader("Content-Type", "text/vtt")
		res.WithHeader("X-Provider", out.Platform)
		res.WithHeader("X-Model", out.ServedModel)
		return res
	}
	if format == "verbose_json" && len(out.Segments) > 0 && string(out.Segments) != "null" {
		var language any
		if out.Language != "" {
			language = out.Language
		}
		body, _ := json.Marshal(map[string]any{
			"task":     "transcribe",
			"language": language,
			"duration": out.Duration,
			"text":     out.Text,
			"segments": json.RawMessage(out.Segments),
		})
		res := web.JSON(rawJSON(body))
		res.WithHeader("X-Provider", out.Platform)
		res.WithHeader("X-Model", out.ServedModel)
		return res
	}
	res := web.JSON(map[string]string{"text": out.Text})
	res.WithHeader("X-Provider", out.Platform)
	res.WithHeader("X-Model", out.ServedModel)
	return res
}
