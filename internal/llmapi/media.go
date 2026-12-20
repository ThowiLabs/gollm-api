package llmapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strconv"
	"strings"
	"time"
)

// Media surface (ronda B): POST /v1/images/generations,
// /v1/audio/speech and /v1/audio/transcriptions, routed over the
// original media_models table like services/media.ts: modality
// chains in priority order, model "auto"/omitted walks the chain,
// a provider model_id pins its rows, failover across providers
// (and keys on 401/402/403/429), every attempt logged in requests
// with request_type=image|audio|transcription and
// media_model_db_id set, 429s bench the (platform, model, key)
// triple in rate_limit_cooldowns.
//
// Adapter scope is the documented deviation: the original carries
// ~30 native media adapters (Blaze, AI Horde, Speechify, Rime,
// Apify, HF Spaces, ...). gollm-api rides ONE generic
// OpenAI-compatible adapter — {base}/images/generations,
// {base}/audio/speech, {base}/audio/transcriptions with Bearer —
// for custom endpoints and every registry platform whose media
// API speaks that shape (groq, mistral, pollinations, google,
// nvidia, cohere, cloudflare account-scoped, siliconflow,
// openrouter, ...). Catalog media rows for platforms without a
// generic route are not applied (counted skipped), and a pinned
// row with no route answers 501 instead of pretending. Video
// stays unbuilt; search (ronda C) and decision/specialist
// (ronda D1, PROYECTO.md §33) have their own surfaces.

// MediaModel is one media_models row as routing needs it.
type MediaModel struct {
	DBID          int64
	Platform      string
	ModelID       string
	DisplayName   string
	Modality      string
	Priority      int64
	KeyID         *int64
	QuotaLabel    string
	MetaJSON      string
	EndpointScope string
	Source        string
	// DecisionFormat is media_models.decision_format (custom
	// decision rows: 'decide'|'systemone', empty = decide).
	DecisionFormat string
}

// MediaStore is the optional Store extension for media.
type MediaStore interface {
	// MediaModels returns enabled rows of one modality in
	// failover order (priority, id).
	MediaModels(ctx context.Context, modality string) ([]MediaModel, error)
}

// mediaBaseURLs: media-only platforms with an OpenAI-compatible
// media API that are not in the chat registry.
var mediaBaseURLs = map[string]string{
	"siliconflow": "https://api.siliconflow.com/v1",
}

// MediaRoutablePlatform reports whether the generic adapter can
// route a catalog media row of this platform (catalog-sync gate).
func MediaRoutablePlatform(platform string) bool {
	if _, ok := mediaBaseURLs[platform]; ok {
		return true
	}
	_, ok := Platforms[platform]
	return ok && platform != "custom"
}

func mediaErrorResult(status int, message, code string) Result {
	typ := "server_error"
	switch {
	case status == 400 || status == 413:
		typ = "invalid_request_error"
	case status == 401:
		typ = "authentication_error"
	case status == 429:
		typ = "rate_limit_error"
	}
	return Result{Status: status, Body: ErrorBody(message, typ, code)}
}

type mediaFailure struct {
	status     int
	message    string
	code       string
	retryAfter int64 // seconds, 0 = unstated
}

// resolveMediaChain mirrors resolveMediaChain: no enabled rows =
// 503, auto/empty = whole chain, pin = exact model_id rows,
// unknown pin = 400. Transcription also accepts whisper-1 as an
// auto alias and answers no_transcription_models when empty.
func (s *Service) resolveMediaChain(ctx context.Context, model, modality string) ([]MediaModel, *Result) {
	store, ok := s.Store.(MediaStore)
	if !ok {
		r := mediaErrorResult(501, "media is not available in this store", "media_unavailable")
		return nil, &r
	}
	rows, err := store.MediaModels(ctx, modality)
	if err != nil {
		r := mediaErrorResult(502, err.Error(), "media_store_error")
		return nil, &r
	}
	if len(rows) == 0 {
		if modality == "transcription" {
			r := mediaErrorResult(503,
				"No transcription models are configured yet. The registry arrives via catalog sync; "+
					"wait for the next sync (or trigger one from the dashboard) and retry, "+
					"or register your own OpenAI-compatible endpoint from the Keys page.",
				"no_transcription_models")
			return nil, &r
		}
		r := mediaErrorResult(503, fmt.Sprintf("No enabled %s providers configured.", modality),
			"no_"+modality+"_models")
		return nil, &r
	}
	model = strings.TrimSpace(model)
	if model == "" || model == "auto" ||
		(modality == "transcription" && strings.EqualFold(model, "whisper-1")) {
		return rows, nil
	}
	var matches []MediaModel
	for _, row := range rows {
		if row.ModelID == model {
			matches = append(matches, row)
		}
	}
	if len(matches) == 0 {
		hint := "Use 'auto' or a provider model id."
		if modality == "transcription" {
			hint = "Use 'auto', 'whisper-1', or a provider model id."
		}
		r := mediaErrorResult(400, fmt.Sprintf("Unknown %s model '%s'. %s", modality, model, hint), "unknown_model")
		return nil, &r
	}
	return matches, nil
}

// mediaBaseURL resolves the upstream base + bearer for one attempt.
func mediaBaseURL(row MediaModel, key Key, plain string) (string, string, error) {
	if row.Platform == "custom" {
		if key.BaseURL == nil || strings.TrimSpace(*key.BaseURL) == "" {
			return "", "", fmt.Errorf("custom %s provider is missing base_url", row.Modality)
		}
		return strings.TrimSuffix(strings.TrimSpace(*key.BaseURL), "/"), plain, nil
	}
	if base, ok := mediaBaseURLs[row.Platform]; ok {
		return base, plain, nil
	}
	platform, ok := Platforms[row.Platform]
	if !ok || platform.BaseURL == "" {
		return "", "", fmt.Errorf("no %s adapter for platform '%s'", row.Modality, row.Platform)
	}
	base := platform.BaseURL
	if row.Platform == "cloudflare" {
		account, token, err := parseCloudflareKey(plain)
		if err != nil {
			return "", "", err
		}
		return strings.Replace(base, "{account}", account, 1), token, nil
	}
	if row.Platform == "google" {
		if err := googleKeyError(plain); err != nil {
			return "", "", err
		}
	}
	return base, plain, nil
}

// runMediaChain walks candidates x usable keys. attempt performs
// one upstream call and returns (result, failure); a nil failure
// means success. Failover rules mirror the original: within a
// provider only 401/402/403/429 move to the next key, other
// failures move to the next provider; 400/413/429 chain errors
// keep their status, the rest collapse to 502 — except the clear
// 503 when nothing had a usable key and 501 when no candidate
// had an adapter route.
func (s *Service) runMediaChain(ctx context.Context, modality string, chain []MediaModel,
	attempt func(ctx context.Context, row MediaModel, key Key, base, bearer string) (Result, *mediaFailure)) Result {
	var last *mediaFailure
	triedUpstream := false
	sawAdapter := false
	var soonestRetry int64
	for _, row := range chain {
		keys, err := s.Store.KeysFor(ctx, Model{Platform: row.Platform, ModelID: row.ModelID, KeyID: row.KeyID})
		if err != nil {
			continue
		}
		keys = s.usableKeys(keys)
		for _, key := range keys {
			plain, err := s.decrypt(key)
			if err != nil || plain == "" {
				continue
			}
			base, bearer, err := mediaBaseURL(row, key, plain)
			if err != nil {
				last = &mediaFailure{status: 501, message: err.Error(), code: "media_adapter_unavailable"}
				continue
			}
			sawAdapter = true
			triedUpstream = true
			started := s.now()
			result, failure := attempt(ctx, row, key, base, bearer)
			latency := s.now().Sub(started).Milliseconds()
			keyID := key.ID
			if failure == nil {
				s.Store.RecordAttempt(ctx, Attempt{
					Platform: row.Platform, ModelID: row.ModelID, KeyID: &keyID,
					Status: "success", LatencyMs: latency,
					RequestType: modality, MediaModelDBID: row.DBID,
					ServedModel: row.ModelID,
				})
				result.Platform = row.Platform
				result.ServedModel = row.ModelID
				result.ModelDBID = row.DBID
				return result
			}
			s.Store.RecordAttempt(ctx, Attempt{
				Platform: row.Platform, ModelID: row.ModelID, KeyID: &keyID,
				Status: "error", LatencyMs: latency, Error: truncate(failure.message, 300),
				RequestType: modality, MediaModelDBID: row.DBID,
			})
			if failure.status == 429 {
				until := s.now().Add(time.Minute)
				if failure.retryAfter > 0 {
					until = s.now().Add(time.Duration(failure.retryAfter) * time.Second)
					if soonestRetry == 0 || failure.retryAfter < soonestRetry {
						soonestRetry = failure.retryAfter
					}
				}
				s.Store.Cooldown(ctx, row.Platform, row.ModelID, key.ID, until.UnixMilli())
			}
			last = failure
			if failure.status != 401 && failure.status != 402 &&
				failure.status != 403 && failure.status != 429 {
				break // next provider, not next key
			}
		}
	}
	if !triedUpstream {
		if !sawAdapter && last != nil {
			return mediaErrorResult(501, last.message, "media_adapter_unavailable")
		}
		return mediaErrorResult(503,
			fmt.Sprintf("All %s providers failed (no usable keys). Add a provider key for an enabled %s model and retry.", modality, modality),
			"no_key_available")
	}
	status := 502
	if last != nil && (last.status == 400 || last.status == 413 || last.status == 429) {
		status = last.status
	}
	message := fmt.Sprintf("All %s providers failed", modality)
	code := ""
	if last != nil {
		message += fmt.Sprintf(" (last: %s)", truncate(last.message, 160))
		code = last.code
	}
	message += "."
	result := mediaErrorResult(status, message, code)
	if status == 429 && soonestRetry > 0 {
		result.RetryAfterSec = soonestRetry
	}
	return result
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

func parseRetryAfter(header string) int64 {
	if secs, err := strconv.ParseInt(strings.TrimSpace(header), 10, 64); err == nil && secs > 0 {
		return secs
	}
	return 0
}

// mediaCall performs one upstream request and reads the body
// (capped). Non-2xx becomes a mediaFailure with the upstream
// message when it sent one.
func (s *Service) mediaCall(ctx context.Context, row MediaModel, method, url string,
	body io.Reader, contentType, bearer string, capBytes int64) (int, http.Header, []byte, *mediaFailure) {
	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, method, url, body)
	if err != nil {
		return 0, nil, nil, &mediaFailure{status: 502, message: err.Error()}
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if bearer != "" && bearer != "no-key" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if platform, ok := Platforms[row.Platform]; ok {
		for name, value := range platform.Headers {
			req.Header.Set(name, value)
		}
	}
	resp, err := s.clientCtx(ctx).Do(req)
	if err != nil {
		return 0, nil, nil, &mediaFailure{status: 502, message: fmt.Sprintf("%s %s request failed: %s", row.Platform, row.Modality, err.Error())}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, capBytes+1))
	if err != nil {
		return resp.StatusCode, resp.Header, nil, &mediaFailure{status: 502, message: err.Error()}
	}
	if int64(len(raw)) > capBytes {
		return resp.StatusCode, resp.Header, nil, &mediaFailure{status: 502,
			message: fmt.Sprintf("%s %s output is too large", row.Platform, row.Modality)}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		message := upstreamMessage(raw, resp.StatusCode)
		return resp.StatusCode, resp.Header, raw, &mediaFailure{
			status:     resp.StatusCode,
			message:    fmt.Sprintf("%s %s request failed (%d): %s", row.Platform, row.Modality, resp.StatusCode, message),
			retryAfter: parseRetryAfter(resp.Header.Get("Retry-After")),
		}
	}
	return resp.StatusCode, resp.Header, raw, nil
}

/* ---------------- images ---------------- */

type imageRequest struct {
	Model          string          `json:"model"`
	Prompt         string          `json:"prompt"`
	N              *int            `json:"n"`
	Size           string          `json:"size"`
	Image          json.RawMessage `json:"image"`
	ResponseFormat string          `json:"response_format"`
}

// Images serves POST /v1/images/generations (OpenAI shape, plus
// the original's model/provider fields in the answer).
func (s *Service) Images(ctx context.Context, raw []byte) Result {
	var req imageRequest
	if json.Unmarshal(raw, &req) != nil || strings.TrimSpace(req.Prompt) == "" {
		return mediaErrorResult(400, "Invalid request: `prompt` is required", "invalid_request")
	}
	if req.N != nil && (*req.N < 1 || *req.N > 4) {
		return mediaErrorResult(400, "Invalid request: `n` must be between 1 and 4", "invalid_request")
	}
	format := req.ResponseFormat
	if format == "" {
		format = "url" // OpenAI default, like the original route
	}
	if format != "url" && format != "b64_json" {
		return mediaErrorResult(400, "Invalid request: `response_format` must be url or b64_json", "invalid_request")
	}
	chain, denied := s.resolveMediaChain(ctx, req.Model, "image")
	if denied != nil {
		return *denied
	}
	return s.runMediaChain(ctx, "image", chain,
		func(ctx context.Context, row MediaModel, key Key, base, bearer string) (Result, *mediaFailure) {
			upstream := map[string]any{
				"model": row.ModelID, "prompt": req.Prompt, "response_format": format,
			}
			if req.N != nil {
				upstream["n"] = *req.N
			}
			if req.Size != "" {
				upstream["size"] = req.Size
			}
			if len(req.Image) > 0 && string(req.Image) != "null" {
				var image any
				if json.Unmarshal(req.Image, &image) == nil {
					upstream["image"] = image
				}
			}
			body, _ := json.Marshal(upstream)
			_, _, rawResp, failure := s.mediaCall(ctx, row, http.MethodPost,
				base+"/images/generations", bytes.NewReader(body), "application/json", bearer, 64<<20)
			if failure != nil {
				return Result{}, failure
			}
			var parsed struct {
				Data []map[string]any `json:"data"`
			}
			if json.Unmarshal(rawResp, &parsed) != nil || len(parsed.Data) == 0 {
				return Result{}, &mediaFailure{status: 502, message: row.Platform + " returned no image data"}
			}
			images := make([]map[string]any, 0, len(parsed.Data))
			for _, entry := range parsed.Data {
				image := map[string]any{}
				if v, ok := entry["url"].(string); ok && v != "" {
					image["url"] = v
				}
				if v, ok := entry["b64_json"].(string); ok && v != "" {
					image["b64_json"] = v
				}
				if v, ok := entry["revised_prompt"].(string); ok && v != "" {
					image["revised_prompt"] = v
				}
				if len(image) == 0 {
					return Result{}, &mediaFailure{status: 502, message: row.Platform + " returned no image data"}
				}
				// Give the client the field it asked for, like
				// applyImageResponseFormat: b64 from a data: URL
				// inline or a capped download; url as data: URL.
				if format == "b64_json" && image["b64_json"] == nil {
					b64, err := s.imageURLToBase64(ctx, image["url"].(string))
					if err != nil {
						return Result{}, &mediaFailure{status: 502, message: err.Error()}
					}
					image["b64_json"] = b64
				}
				if format == "url" && image["url"] == nil {
					image["url"] = imageDataURL(image["b64_json"].(string))
				}
				images = append(images, image)
			}
			out, _ := json.Marshal(map[string]any{
				"created":  s.now().Unix(),
				"data":     images,
				"model":    row.ModelID,
				"provider": row.Platform,
			})
			return Result{Status: 200, Body: out}, nil
		})
}

func sniffImageMIME(b []byte) string {
	switch {
	case len(b) >= 8 && bytes.Equal(b[:8], []byte{137, 80, 78, 71, 13, 10, 26, 10}):
		return "image/png"
	case len(b) >= 3 && b[0] == 0xff && b[1] == 0xd8 && b[2] == 0xff:
		return "image/jpeg"
	case len(b) >= 12 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WEBP":
		return "image/webp"
	case len(b) >= 6 && (string(b[:6]) == "GIF87a" || string(b[:6]) == "GIF89a"):
		return "image/gif"
	}
	return ""
}

func imageDataURL(b64 string) string {
	head := b64
	if len(head) > 24 {
		head = head[:24]
	}
	decoded, _ := base64.StdEncoding.DecodeString(head)
	mime := sniffImageMIME(decoded)
	if mime == "" {
		mime = "application/octet-stream"
	}
	return "data:" + mime + ";base64," + b64
}

func (s *Service) imageURLToBase64(ctx context.Context, rawURL string) (string, error) {
	if strings.HasPrefix(rawURL, "data:") {
		if idx := strings.Index(rawURL, ";base64,"); idx >= 0 {
			return rawURL[idx+len(";base64,"):], nil
		}
		return "", fmt.Errorf("image data URL is not base64")
	}
	if !strings.HasPrefix(rawURL, "https://") && !strings.HasPrefix(rawURL, "http://") {
		return "", fmt.Errorf("image URL is not http(s)")
	}
	reqCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", err
	}
	resp, err := s.clientCtx(ctx).Do(req)
	if err != nil {
		return "", fmt.Errorf("image download failed: %s", err.Error())
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("image URL returned HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, (16<<20)+1))
	if err != nil || len(raw) > 16<<20 {
		return "", fmt.Errorf("image output is too large")
	}
	if sniffImageMIME(raw) == "" {
		return "", fmt.Errorf("image URL did not return a recognized image")
	}
	return base64.StdEncoding.EncodeToString(raw), nil
}

/* ---------------- speech ---------------- */

type speechRequest struct {
	Model          string `json:"model"`
	Input          string `json:"input"`
	Voice          string `json:"voice"`
	ResponseFormat string `json:"response_format"`
}

// SpeechResult is raw audio for the handler to send.
type SpeechResult struct {
	Result
	Audio       []byte
	ContentType string
}

// Speech serves POST /v1/audio/speech (raw audio bytes out).
func (s *Service) Speech(ctx context.Context, raw []byte) SpeechResult {
	var req speechRequest
	if json.Unmarshal(raw, &req) != nil || strings.TrimSpace(req.Input) == "" {
		return SpeechResult{Result: mediaErrorResult(400, "Invalid request: `input` is required", "invalid_request")}
	}
	chain, denied := s.resolveMediaChain(ctx, req.Model, "audio")
	if denied != nil {
		return SpeechResult{Result: *denied}
	}
	var audio []byte
	contentType := ""
	result := s.runMediaChain(ctx, "audio", chain,
		func(ctx context.Context, row MediaModel, key Key, base, bearer string) (Result, *mediaFailure) {
			upstream := map[string]any{"model": row.ModelID, "input": req.Input}
			if req.Voice != "" {
				upstream["voice"] = req.Voice
			}
			if req.ResponseFormat != "" {
				upstream["response_format"] = req.ResponseFormat
			}
			body, _ := json.Marshal(upstream)
			_, header, rawResp, failure := s.mediaCall(ctx, row, http.MethodPost,
				base+"/audio/speech", bytes.NewReader(body), "application/json", bearer, 64<<20)
			if failure != nil {
				return Result{}, failure
			}
			ct := header.Get("Content-Type")
			if strings.Contains(ct, "application/json") {
				// Some providers answer JSON with base64 audio.
				var parsed struct {
					Audio string `json:"audio"`
					Data  string `json:"data"`
				}
				_ = json.Unmarshal(rawResp, &parsed)
				encoded := parsed.Audio
				if encoded == "" {
					encoded = parsed.Data
				}
				decoded, err := base64.StdEncoding.DecodeString(encoded)
				if err != nil || len(decoded) == 0 {
					return Result{}, &mediaFailure{status: 502, message: row.Platform + " returned no audio"}
				}
				audio = decoded
				contentType = audioContentType(req.ResponseFormat)
				return Result{Status: 200}, nil
			}
			if len(rawResp) == 0 {
				return Result{}, &mediaFailure{status: 502, message: row.Platform + " returned no audio"}
			}
			audio = rawResp
			contentType = ct
			if contentType == "" {
				contentType = audioContentType(req.ResponseFormat)
			}
			return Result{Status: 200}, nil
		})
	return SpeechResult{Result: result, Audio: audio, ContentType: contentType}
}

func audioContentType(format string) string {
	switch strings.ToLower(format) {
	case "wav":
		return "audio/wav"
	case "opus":
		return "audio/opus"
	case "aac":
		return "audio/aac"
	case "flac":
		return "audio/flac"
	case "pcm":
		return "audio/pcm"
	default:
		return "audio/mpeg"
	}
}

/* ---------------- transcription ---------------- */

// TranscriptionRequest is one parsed multipart upload.
type TranscriptionRequest struct {
	Model          string
	File           []byte
	Filename       string
	MIMEType       string
	Language       string
	Prompt         string
	Temperature    *float64
	ResponseFormat string // json|text|verbose_json|vtt (srt refused by handler)
}

// TranscriptionResult carries the shaped answer for the handler.
type TranscriptionResult struct {
	Result
	Text     string
	VTT      string
	Language string
	Duration *float64
	Segments json.RawMessage
}

// MaxTranscriptionBytes mirrors the original route cap (25 MB).
const MaxTranscriptionBytes = 25 << 20

// Transcribe serves POST /v1/audio/transcriptions.
func (s *Service) Transcribe(ctx context.Context, req TranscriptionRequest) TranscriptionResult {
	if len(req.File) == 0 {
		return TranscriptionResult{Result: mediaErrorResult(400,
			"Invalid request: `file` is required (multipart/form-data audio upload).", "invalid_request")}
	}
	if len(req.File) > MaxTranscriptionBytes {
		return TranscriptionResult{Result: mediaErrorResult(413,
			"Audio file too large: the maximum upload size is 25 MB.", "file_too_large")}
	}
	chain, denied := s.resolveMediaChain(ctx, req.Model, "transcription")
	if denied != nil {
		return TranscriptionResult{Result: *denied}
	}
	var out TranscriptionResult
	result := s.runMediaChain(ctx, "transcription", chain,
		func(ctx context.Context, row MediaModel, key Key, base, bearer string) (Result, *mediaFailure) {
			var buf bytes.Buffer
			writer := multipart.NewWriter(&buf)
			filename := req.Filename
			if filename == "" {
				filename = "audio"
			}
			mimeType := req.MIMEType
			if mimeType == "" {
				mimeType = "application/octet-stream"
			}
			partHeader := textproto.MIMEHeader{}
			partHeader.Set("Content-Disposition",
				fmt.Sprintf(`form-data; name="file"; filename=%q`, filename))
			partHeader.Set("Content-Type", mimeType)
			part, err := writer.CreatePart(partHeader)
			if err != nil {
				return Result{}, &mediaFailure{status: 502, message: err.Error()}
			}
			if _, err := part.Write(req.File); err != nil {
				return Result{}, &mediaFailure{status: 502, message: err.Error()}
			}
			_ = writer.WriteField("model", row.ModelID)
			if req.Language != "" {
				_ = writer.WriteField("language", req.Language)
			}
			if req.Prompt != "" {
				_ = writer.WriteField("prompt", req.Prompt)
			}
			if req.Temperature != nil {
				_ = writer.WriteField("temperature", strconv.FormatFloat(*req.Temperature, 'g', -1, 64))
			}
			_ = writer.WriteField("response_format", req.ResponseFormat)
			_ = writer.Close()
			_, header, rawResp, failure := s.mediaCall(ctx, row, http.MethodPost,
				base+"/audio/transcriptions", &buf, writer.FormDataContentType(), bearer, 16<<20)
			if failure != nil {
				return Result{}, failure
			}
			ct := header.Get("Content-Type")
			if req.ResponseFormat == "text" && !strings.Contains(ct, "application/json") {
				out.Text = string(rawResp)
				return Result{Status: 200}, nil
			}
			if req.ResponseFormat == "vtt" && !strings.Contains(ct, "application/json") {
				out.VTT = string(rawResp)
				if strings.TrimSpace(out.VTT) == "" {
					return Result{}, &mediaFailure{status: 502, message: "upstream returned no vtt subtitles"}
				}
				return Result{Status: 200}, nil
			}
			var parsed struct {
				Text     *string         `json:"text"`
				VTT      string          `json:"vtt"`
				Language string          `json:"language"`
				Duration *float64        `json:"duration"`
				Segments json.RawMessage `json:"segments"`
			}
			if json.Unmarshal(rawResp, &parsed) != nil || parsed.Text == nil {
				// Plain-text answer to a json ask still counts.
				if req.ResponseFormat == "text" || req.ResponseFormat == "json" {
					if text := strings.TrimSpace(string(rawResp)); text != "" && !strings.HasPrefix(text, "{") {
						out.Text = string(rawResp)
						return Result{Status: 200}, nil
					}
				}
				return Result{}, &mediaFailure{status: 502, message: row.Platform + " returned no transcription text"}
			}
			out.Text = *parsed.Text
			out.VTT = parsed.VTT
			out.Language = parsed.Language
			out.Duration = parsed.Duration
			out.Segments = parsed.Segments
			if req.ResponseFormat == "vtt" && strings.TrimSpace(out.VTT) == "" {
				return Result{}, &mediaFailure{status: 502, message: "upstream returned no vtt subtitles"}
			}
			return Result{Status: 200}, nil
		})
	out.Result = result
	return out
}
