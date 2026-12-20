package llmapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestCommandCodeEnvelope(t *testing.T) {
	body := []byte(`{"model":"auto","max_tokens":1234,"temperature":0.5,"reasoning_effort":"high",
		"messages":[
			{"role":"system","content":"eres util"},
			{"role":"user","content":[{"type":"text","text":"mira"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AA=="}}]},
			{"role":"assistant","content":"","tool_calls":[{"id":"c1","type":"function","function":{"name":"buscar","arguments":"{\"q\":\"x\"}"}}]},
			{"role":"tool","tool_call_id":"c1","content":"resultado"}
		],
		"tools":[{"type":"function","function":{"name":"buscar","description":"busca","parameters":{"type":"object","properties":{"q":{"type":"string"}}}}}]}`)
	envelope, err := commandCodeEnvelope(body, "stealth/crux-alpha:free", time.Unix(1700000000, 0))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Config map[string]any `json:"config"`
		Params struct {
			Model    string      `json:"model"`
			System   string      `json:"system"`
			Messages []ccMessage `json:"messages"`
			Tools    []ccTool    `json:"tools"`
			Max      int64       `json:"maxTokens"`
			Temp     float64     `json:"temperature"`
			Effort   string      `json:"reasoning_effort"`
			Stream   bool        `json:"stream"`
		} `json:"params"`
		PermissionMode string `json:"permissionMode"`
	}
	if err := json.Unmarshal(envelope, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Params.Model != "stealth/crux-alpha:free" || doc.Params.System != "eres util" ||
		doc.Params.Max != 1234 || doc.Params.Temp != 0.5 || doc.Params.Effort != "high" || !doc.Params.Stream {
		t.Fatalf("params %+v", doc.Params)
	}
	if doc.Config["environment"] != "production" || doc.PermissionMode != "standard" {
		t.Fatalf("config %+v modo %q", doc.Config, doc.PermissionMode)
	}
	if len(doc.Params.Messages) != 3 {
		t.Fatalf("mensajes %+v", doc.Params.Messages)
	}
	user := doc.Params.Messages[0]
	if len(user.Content) != 2 || user.Content[1].Type != "image" || !strings.HasPrefix(user.Content[1].Image, "data:image/png") {
		t.Fatalf("user %+v", user)
	}
	assistant := doc.Params.Messages[1]
	if len(assistant.Content) != 1 || assistant.Content[0].Type != "tool-call" || assistant.Content[0].ToolName != "buscar" {
		t.Fatalf("assistant %+v", assistant)
	}
	tool := doc.Params.Messages[2]
	if tool.Role != "tool" || tool.Content[0].Output == nil || tool.Content[0].Output.Value != "resultado" || tool.Content[0].ToolName != "buscar" {
		t.Fatalf("tool %+v", tool)
	}
	if len(doc.Params.Tools) != 1 || doc.Params.Tools[0].Name != "buscar" || doc.Params.Tools[0].InputSchema == nil {
		t.Fatalf("tools %+v", doc.Params.Tools)
	}
}

const ccNDJSONTools = `{"type":"start"}
{"type":"reasoning-delta","text":"pienso"}
{"type":"text-delta","text":"hola "}
{"type":"tool-input-start","id":"c1","toolName":"buscar"}
{"type":"tool-input-delta","id":"c1","delta":"{\"q\":"}
{"type":"tool-input-delta","id":"c1","delta":"\"x\"}"}
{"type":"tool-input-end","id":"c1"}
{"type":"tool-call","toolCallId":"c1","toolName":"buscar","input":{"q":"x"}}
{"type":"finish-step","finishReason":"tool-calls","usage":{"inputTokens":11,"outputTokens":7}}
{"type":"finish","finishReason":"tool-calls","usage":{"inputTokens":11,"outputTokens":7}}
`

func TestCommandCodeToOpenAI(t *testing.T) {
	body, errMsg := commandCodeToOpenAI([]byte(ccNDJSONTools), "m", time.Unix(1700000000, 0))
	if errMsg != "" {
		t.Fatalf("err %q", errMsg)
	}
	var doc struct {
		Choices []struct {
			Message struct {
				Content   string `json:"content"`
				Reasoning string `json:"reasoning_content"`
				ToolCalls []struct {
					ID       string `json:"id"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
			Finish string `json:"finish_reason"`
		} `json:"choices"`
		Usage struct {
			In  int64 `json:"prompt_tokens"`
			Out int64 `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatal(err)
	}
	msg := doc.Choices[0].Message
	if msg.Content != "hola " || msg.Reasoning != "pienso" || doc.Choices[0].Finish != "tool_calls" {
		t.Fatalf("mensaje %+v finish %q", msg, doc.Choices[0].Finish)
	}
	if len(msg.ToolCalls) != 1 || msg.ToolCalls[0].Function.Arguments != `{"q":"x"}` {
		t.Fatalf("tool calls %+v", msg.ToolCalls)
	}
	if doc.Usage.In != 11 || doc.Usage.Out != 7 {
		t.Fatalf("usage %+v", doc.Usage)
	}
	if _, errMsg := commandCodeToOpenAI([]byte("{\"type\":\"error\",\"message\":\"MODEL_NOT_IN_PLAN: sin plan\"}\n"), "m", time.Now()); !strings.Contains(errMsg, "MODEL_NOT_IN_PLAN") {
		t.Fatalf("error event %q", errMsg)
	}
	if _, errMsg := commandCodeToOpenAI([]byte("{\"type\":\"text-delta\",\"text\":\"x\"}\n"), "m", time.Now()); errMsg == "" {
		t.Fatal("stream sin terminal debe ser error")
	}
}

func TestCCStreamSSE(t *testing.T) {
	stream := newCCStream(io.NopCloser(strings.NewReader(ccNDJSONTools)), "m", time.Unix(1700000000, 0))
	raw, err := io.ReadAll(stream)
	if err != nil {
		t.Fatal(err)
	}
	out := string(raw)
	for _, want := range []string{`"content":"hola "`, `"reasoning_content":"pienso"`, `"tool_calls"`, `"arguments":"{\"q\":"`, `"finish_reason":"tool_calls"`, `"prompt_tokens":11`, "data: [DONE]"} {
		if !strings.Contains(out, want) {
			t.Fatalf("falta %q en %s", want, out)
		}
	}
	if strings.Count(out, `"q":"x"`) > 2 {
		t.Fatalf("tool-call duplicado: %s", out)
	}
}

func ccKey(id int64, base string) Key {
	return Key{ID: id, Platform: CommandCodePlatform, EncryptedKey: "user_test", BaseURL: &base}
}

func TestCommandCodeChatNonStream(t *testing.T) {
	var gotUA, gotSession, gotPath string
	var gotParams map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA, gotSession, gotPath = r.Header.Get("User-Agent"), r.Header.Get("x-session-id"), r.URL.Path
		var envelope struct {
			Params map[string]any `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&envelope)
		gotParams = envelope.Params
		w.Header().Set("Content-Type", "application/x-ndjson")
		io.WriteString(w, "{\"type\":\"text-delta\",\"text\":\"respuesta\"}\n{\"type\":\"finish\",\"finishReason\":\"stop\",\"usage\":{\"inputTokens\":5,\"outputTokens\":2}}\n")
	}))
	defer upstream.Close()
	model := Model{DBID: 1, Platform: CommandCodePlatform, ModelID: "stealth/crux-alpha:free", Vision: true, SupportsTools: true}
	store := &fakeStore{models: []Model{model}, keys: map[int64][]Key{1: {ccKey(1, upstream.URL)}}}
	res := testService(store).Chat(context.Background(), []byte(`{"model":"stealth/crux-alpha:free","messages":[{"role":"user","content":"hi"}]}`))
	if res.Status != 200 || !strings.Contains(string(res.Body), "respuesta") {
		t.Fatalf("status %d body %s", res.Status, res.Body)
	}
	if gotPath != "/alpha/generate" || gotUA != "cli" || gotSession == "" || gotParams["model"] != "stealth/crux-alpha:free" {
		t.Fatalf("path %q ua %q session %q params %v", gotPath, gotUA, gotSession, gotParams)
	}
	if len(store.attempts) != 1 || store.attempts[0].InputTokens != 5 || store.attempts[0].OutputTokens != 2 {
		t.Fatalf("attempts %+v", store.attempts)
	}
}

func TestCommandCodeChatStream(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		io.WriteString(w, ccNDJSONTools)
	}))
	defer upstream.Close()
	model := Model{DBID: 1, Platform: CommandCodePlatform, ModelID: "stealth/crux-alpha:free", SupportsTools: true}
	store := &fakeStore{models: []Model{model}, keys: map[int64][]Key{1: {ccKey(1, upstream.URL)}}}
	res := testService(store).Chat(context.Background(), []byte(`{"model":"stealth/crux-alpha:free","stream":true,"messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"buscar","parameters":{"type":"object"}}}]}`))
	if res.Status != 200 || res.Stream == nil {
		t.Fatalf("status %d body %s", res.Status, res.Body)
	}
	var buf bytes.Buffer
	in, out, err := CopyStream(res.Stream, &buf)
	if err != nil {
		t.Fatal(err)
	}
	res.Finish(in, out, err)
	if !strings.Contains(buf.String(), `"content":"hola "`) || !strings.Contains(buf.String(), "data: [DONE]") {
		t.Fatalf("stream %s", buf.String())
	}
	if in != 11 || out != 7 {
		t.Fatalf("usage %d/%d", in, out)
	}
	if len(store.attempts) != 1 || store.attempts[0].Status != "success" {
		t.Fatalf("attempts %+v", store.attempts)
	}
}

func TestCommandCodePlan403NoBenchNiDescarte(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		io.WriteString(w, `{"error":{"code":"MODEL_NOT_IN_PLAN","message":"Your Go plan doesn't include API access. Upgrade to Pro or higher."}}`)
	}))
	defer upstream.Close()
	model := Model{DBID: 1, Platform: CommandCodePlatform, ModelID: "deepseek/deepseek-v4-pro"}
	store := &fakeStore{models: []Model{model}, keys: map[int64][]Key{1: {ccKey(1, upstream.URL), ccKey(2, upstream.URL)}}}
	res := testService(store).Chat(context.Background(), []byte(`{"model":"deepseek/deepseek-v4-pro","messages":[{"role":"user","content":"hi"}]}`))
	if res.Status != 403 || !strings.Contains(string(res.Body), "modelo_fuera_de_plan") {
		t.Fatalf("status %d body %s", res.Status, res.Body)
	}
	if store.cooldowns != 0 {
		t.Fatalf("el plan no debe benchear la key: cooldowns %d", store.cooldowns)
	}
	clase := clasificarErrorProveedor(403, "upgrade_required: upgrade", false)
	if clase.Clase != ClaseModeloFueraDePlan || clase.Descartar || !clase.Retryable {
		t.Fatalf("clase %+v", clase)
	}
}

func TestCommandCodeWhoamiYProbe(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/alpha/whoami" {
			http.NotFound(w, r)
			return
		}
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer "+"user_") || strings.HasSuffix(r.Header.Get("Authorization"), "user_mala") {
			w.WriteHeader(http.StatusUnauthorized)
			io.WriteString(w, `{"error":{"message":"bad key"}}`)
			return
		}
		io.WriteString(w, `{"user":{"id":"u1","userName":"dueno"},"org":{"id":"o1","login":"dueno-org"}}`)
	}))
	defer upstream.Close()
	svc := testService(&fakeStore{})
	svc.CommandCodeBaseURL = upstream.URL
	who, errText := svc.CommandCodeWhoamiFor(context.Background(), "user_test")
	if errText != "" || who.OrgID != "o1" || who.UserName != "dueno" {
		t.Fatalf("who %+v err %q", who, errText)
	}
	if _, errText := svc.CommandCodeWhoamiFor(context.Background(), "user_mala"); errText == "" {
		t.Fatal("key mala debe fallar")
	}
	if verdict := svc.ProbeKey(context.Background(), ccKey(1, upstream.URL)); verdict.Status != "healthy" {
		t.Fatalf("probe %+v", verdict)
	}
	bad := ccKey(2, upstream.URL)
	bad.EncryptedKey = "user_mala"
	if verdict := svc.ProbeKey(context.Background(), bad); verdict.Status != "invalid" {
		t.Fatalf("probe mala %+v", verdict)
	}
}

func TestCommandCodeUsage(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/alpha/whoami":
			io.WriteString(w, `{"org":{"id":"o1","login":"dueno"},"user":{"userName":"dueno"}}`)
		case "/alpha/billing/credits":
			io.WriteString(w, `{"credits":{"planId":"individual-go","monthlyCredits":8,"purchasedCredits":1,"freeCredits":0.5},"windowLimits":{"limited":true,"fiveHour":{"used":0.2,"cap":1,"resetAt":1700000000000},"weekly":{"used":2,"cap":5}}}`)
		case "/alpha/billing/subscriptions":
			io.WriteString(w, `{"data":{"planId":"individual-go","status":"active","currentPeriodStart":"2026-12-01T00:00:00Z","currentPeriodEnd":"2027-01-01T00:00:00Z"}}`)
		case "/alpha/usage/summary":
			if r.URL.Query().Get("since") == "" {
				t.Errorf("summary sin since")
			}
			io.WriteString(w, `{"totalCost":1.5,"totalCount":42}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	svc := testService(&fakeStore{})
	usage, errText := svc.CommandCodeUsageFor(context.Background(), ccKey(99, upstream.URL))
	if errText != "" || usage == nil {
		t.Fatalf("usage %+v err %q", usage, errText)
	}
	if usage.PlanName != "Go" || usage.PlanGrant != 10 || usage.MonthlyRemaining != 8 || usage.Spent != 1.5 || usage.Requests != 42 {
		t.Fatalf("usage %+v", usage)
	}
}
