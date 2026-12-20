package llmapi

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// §55: cada clase con su acción.
func TestClasificarErrorProveedor(t *testing.T) {
	cases := []struct {
		status int
		msg    string
		img    bool
		clase  string
		desc   bool
		retry  bool
	}{
		{404, "The 'google/gemini-3.8-flash-lite-tts:free' model was not found", false, ClaseModeloNoEncontrado, true, true},
		{404, "The model `meta-llama/llama-4-scout-17b-16e-instruct` does not exist or you do not have access to it.", false, ClaseSinAccesoModelo, true, true},
		{403, "You do not have access to this model", false, ClaseSinAccesoModelo, true, true},
		{404, "No endpoints found that support image input", true, ClaseSinVision, false, true},
		{400, "This model does not support image input", true, ClaseSinVision, false, true},
		{429, "temporarily rate-limited upstream", false, ClaseSaturado, false, true},
		{503, "overloaded", false, ClaseSaturado, false, true},
		{401, "Invalid API key provided", false, ClaseKeyInvalida, false, true},
		{403, "Invalid API key", false, ClaseKeyInvalida, false, true},
		{402, "Insufficient credits", false, ClaseCuota, false, true},
		{429, "Quota exceeded: requests per day limit", false, ClaseCuota, false, true},
		{400, "messages: at least one message is required", false, ClasePeticionInvalida, false, false},
		{500, "internal error", false, ClaseProveedorError, false, true},
	}
	for _, c := range cases {
		got := clasificarErrorProveedor(c.status, c.msg, c.img)
		if got.Clase != c.clase || got.Descartar != c.desc || got.Retryable != c.retry {
			t.Errorf("%d %q img=%v: %+v, quiero clase=%s desc=%v retry=%v",
				c.status, c.msg, c.img, got, c.clase, c.desc, c.retry)
		}
		if got.Codigo == "" || got.Accion == "" || got.HTTP == 0 {
			t.Errorf("%d %q: clasificación incompleta %+v", c.status, c.msg, got)
		}
	}
}

// Mock por clase: el cliente recibe la clase y el intento queda
// registrado con prefijo [clase] en Uso/panel.
func TestChatClaseAlClienteYRegistro(t *testing.T) {
	cases := []struct {
		status int
		msg    string
		clase  string
		http   int
	}{
		{404, "model was not found", ClaseModeloNoEncontrado, 404},
		{403, "You do not have access to this model", ClaseSinAccesoModelo, 403},
		{401, "Invalid API key", ClaseKeyInvalida, 401},
		{402, "Insufficient credits", ClaseCuota, 429},
		{400, "messages is required", ClasePeticionInvalida, 400},
	}
	for _, c := range cases {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(c.status)
			io.WriteString(w, `{"error":{"message":"`+c.msg+`"}}`)
		}))
		model := Model{DBID: 1, Platform: "custom", ModelID: "m1"}
		store := &fakeStore{models: []Model{model},
			keys: map[int64][]Key{1: {customKey(7, upstream.URL+"/v1")}}}
		res := testService(store).Chat(context.Background(),
			[]byte(`{"model":"m1","messages":[{"role":"user","content":"hi"}]}`))
		upstream.Close()
		if res.Status != c.http || !strings.Contains(string(res.Body), `"clase":"`+c.clase+`"`) {
			t.Errorf("%s: status %d body %s", c.clase, res.Status, res.Body)
		}
		if len(store.attempts) != 1 ||
			!strings.HasPrefix(store.attempts[0].Error, "["+c.clase+"] ") {
			t.Errorf("%s: intento registrado %+v", c.clase, store.attempts)
		}
	}
}

const chatConImagen = `{"model":"%s","messages":[{"role":"user","content":[{"type":"text","text":"qué es"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}}]}]}`

// Auto con imagen solo prueba modelos con visión; sin ninguno,
// error sin_vision_con_imagen sin llamar al upstream.
func TestAutoConImagenSoloVision(t *testing.T) {
	var llamados []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		llamados = append(llamados, string(body))
		io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}))
	defer upstream.Close()
	sinVision := Model{DBID: 1, Platform: "custom", ModelID: "texto"}
	conVision := Model{DBID: 2, Platform: "custom", ModelID: "ojos", Vision: true}
	store := &fakeStore{models: []Model{sinVision, conVision},
		auto: []Model{sinVision, conVision},
		keys: map[int64][]Key{
			1: {customKey(7, upstream.URL+"/v1")},
			2: {customKey(8, upstream.URL+"/v1")},
		}}
	res := testService(store).Chat(context.Background(),
		[]byte(strings.Replace(chatConImagen, "%s", "auto", 1)))
	if res.Status != 200 || len(llamados) != 1 ||
		!strings.Contains(llamados[0], `"ojos"`) {
		t.Fatalf("auto imagen: status %d llamados %v body %s", res.Status, llamados, res.Body)
	}
	// Sin modelo con visión: error claro, cero llamadas.
	llamados = nil
	store2 := &fakeStore{models: []Model{sinVision}, auto: []Model{sinVision},
		keys: map[int64][]Key{1: {customKey(7, upstream.URL+"/v1")}}}
	res = testService(store2).Chat(context.Background(),
		[]byte(strings.Replace(chatConImagen, "%s", "auto", 1)))
	if res.Status != 400 || !strings.Contains(string(res.Body), ClaseSinVision) ||
		len(llamados) != 0 {
		t.Fatalf("auto imagen sin visión: status %d llamados %v body %s",
			res.Status, llamados, res.Body)
	}
}

// Modelo exacto sin visión con imagen: error claro sin cuota;
// exacto con visión pasa.
func TestExactoSinVisionConImagen(t *testing.T) {
	llamadas := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		llamadas++
		io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}]}`)
	}))
	defer upstream.Close()
	model := Model{DBID: 1, Platform: "custom", ModelID: "texto"}
	store := &fakeStore{models: []Model{model},
		keys: map[int64][]Key{1: {customKey(7, upstream.URL+"/v1")}}}
	res := testService(store).Chat(context.Background(),
		[]byte(strings.Replace(chatConImagen, "%s", "texto", 1)))
	if res.Status != 400 || !strings.Contains(string(res.Body), ClaseSinVision) ||
		llamadas != 0 {
		t.Fatalf("exacto sin visión: status %d llamadas %d body %s",
			res.Status, llamadas, res.Body)
	}
}

// Upstream rechaza la imagen en un modelo marcado con visión:
// failover al siguiente con visión, sin descartar el modelo.
func TestSinVisionUpstreamFailover(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), `"falso-vision"`) {
			w.WriteHeader(404)
			io.WriteString(w, `{"error":{"message":"No endpoints found that support image input"}}`)
			return
		}
		io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}]}`)
	}))
	defer upstream.Close()
	falso := Model{DBID: 1, Platform: "custom", ModelID: "falso-vision", Vision: true}
	bueno := Model{DBID: 2, Platform: "custom", ModelID: "ojos", Vision: true}
	store := &fakeStore{models: []Model{falso, bueno}, auto: []Model{falso, bueno},
		keys: map[int64][]Key{
			1: {customKey(7, upstream.URL+"/v1")},
			2: {customKey(8, upstream.URL+"/v1")},
		}}
	res := testService(store).Chat(context.Background(),
		[]byte(strings.Replace(chatConImagen, "%s", "auto", 1)))
	if res.Status != 200 {
		t.Fatalf("failover visión: status %d body %s", res.Status, res.Body)
	}
	if len(store.attempts) != 2 ||
		!strings.HasPrefix(store.attempts[0].Error, "["+ClaseSinVision+"] ") {
		t.Fatalf("intentos %+v", store.attempts)
	}
}
