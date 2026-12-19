package llmapi

import (
	"fmt"
	"io"
	"net/http"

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

func readBody(r *web.Request) ([]byte, *web.Response) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 32<<20))
	if err != nil {
		return nil, web.Fail(err)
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
		svc, denied := authorizeAnthropic(r)
		if denied != nil {
			return denied
		}
		body, err := svc.AnthropicModelsBody(r)
		if err != nil {
			return web.Fail(err)
		}
		return web.JSON(rawJSON(body))
	}
	svc, denied := authorizeOpenAI(r)
	if denied != nil {
		return denied
	}
	body, err := svc.ModelsBody(r)
	if err != nil {
		return web.Fail(err)
	}
	return web.JSON(rawJSON(body))
}

// ChatCompletions serves POST /v1/chat/completions.
func ChatCompletions(r *web.Request) *web.Response {
	svc, denied := authorizeOpenAI(r)
	if denied != nil {
		return denied
	}
	raw, failRes := readBody(r)
	if failRes != nil {
		return failRes
	}
	return resultResponse(svc.Chat(r, raw))
}

// Embeddings serves POST /v1/embeddings.
func Embeddings(r *web.Request) *web.Response {
	svc, denied := authorizeOpenAI(r)
	if denied != nil {
		return denied
	}
	raw, failRes := readBody(r)
	if failRes != nil {
		return failRes
	}
	return resultResponse(svc.Embeddings(r, raw))
}

// Responses serves POST /v1/responses.
func Responses(r *web.Request) *web.Response {
	svc, denied := authorizeOpenAI(r)
	if denied != nil {
		return denied
	}
	raw, failRes := readBody(r)
	if failRes != nil {
		return failRes
	}
	return resultResponse(svc.Responses(r, raw))
}

// Messages serves POST /v1/messages (Anthropic Messages API).
func Messages(r *web.Request) *web.Response {
	svc, denied := authorizeAnthropic(r)
	if denied != nil {
		return denied
	}
	raw, failRes := readBody(r)
	if failRes != nil {
		return failRes
	}
	return resultResponse(svc.Messages(r, raw))
}

// CountTokens serves POST /v1/messages/count_tokens.
func CountTokens(r *web.Request) *web.Response {
	svc, denied := authorizeAnthropic(r)
	if denied != nil {
		return denied
	}
	raw, failRes := readBody(r)
	if failRes != nil {
		return failRes
	}
	return resultResponse(svc.CountTokens(raw))
}
