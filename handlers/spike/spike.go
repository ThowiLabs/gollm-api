// Package spike holds Phase 0 verification endpoints. They prove the
// framework streams server-sent events past 60 seconds without a
// request timeout cutting the connection, which long LLM completions
// depend on. Remove once /v1 streaming is covered by its own tests.
package spike

import (
	"fmt"
	"time"

	"go.laravel.com/web"
)

// Stream emits one SSE event every five seconds, thirteen in total,
// so a full response takes just over a minute.
func Stream(r *web.Request) *web.Response {
	return web.StreamEvents(func(send func(web.Event) error) error {
		for i := 1; i <= 13; i++ {
			if err := send(web.Event{Name: "tick", Data: fmt.Sprintf("%d", i)}); err != nil {
				return err
			}
			if i < 13 {
				time.Sleep(5 * time.Second)
			}
		}
		return send(web.Event{Name: "done", Data: "[DONE]"})
	})
}
