package llmapi

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAutoProviderYDesactivado(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"choices":[{"message":{"content":"ok-`+r.Header.Get("Authorization")+`"}}]}`)
	}))
	defer upstream.Close()
	m1 := Model{DBID: 1, Platform: "custom", ModelID: "m-uno"}
	m2 := Model{DBID: 2, Platform: "groq", ModelID: "m-dos"}
	k1 := customKey(1, upstream.URL)
	k1.GroupLabel = "numes.ai"
	base := upstream.URL
	k2 := Key{ID: 2, Platform: "groq", EncryptedKey: "k2", BaseURL: &base}
	store := &fakeStore{models: []Model{m1, m2}, auto: []Model{m1, m2},
		keys: map[int64][]Key{1: {k1}, 2: {k2}}, settings: map[string]string{}}
	svc := testService(store)
	// auto:<provider> oficial solo groq
	res := svc.Chat(context.Background(), []byte(`{"model":"auto:groq","messages":[]}`))
	if res.Status != 200 || res.ServedModel != "m-dos" {
		t.Fatalf("auto:groq status %d served %q body %s", res.Status, res.ServedModel, res.Body)
	}
	// auto:<custom visible>
	res = svc.Chat(context.Background(), []byte(`{"model":"auto:numes.ai","messages":[]}`))
	if res.Status != 200 || res.ServedModel != "m-uno" {
		t.Fatalf("auto:numes.ai status %d served %q body %s", res.Status, res.ServedModel, res.Body)
	}
	// desactivar groq: fuera de auto general y auto:groq 503
	store.settings[DisabledProvidersSetting] = `["groq"]`
	res = svc.Chat(context.Background(), []byte(`{"model":"auto","messages":[]}`))
	if res.Status != 200 || res.ServedModel != "m-uno" {
		t.Fatalf("auto sin groq status %d served %q", res.Status, res.ServedModel)
	}
	res = svc.Chat(context.Background(), []byte(`{"model":"auto:groq","messages":[]}`))
	if res.Status != 503 || !strings.Contains(string(res.Body), "provider_disabled") {
		t.Fatalf("auto:groq desactivado status %d body %s", res.Status, res.Body)
	}
	// lista de modelos con auto por provider
	store.settings[DisabledProvidersSetting] = ""
	body, err := svc.ModelsBody(context.Background())
	if err != nil || !strings.Contains(string(body), `"auto:groq"`) {
		t.Fatalf("models sin auto:groq err %v body %s", err, body)
	}
}
