package llmapi

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Ronda B: superficie media con mock OpenAI-compatible.

type mediaFakeStore struct {
	*fakeStore
	media    map[string][]MediaModel
	mediaKey map[string][]Key // platform/model_id
}

func (f *mediaFakeStore) MediaModels(_ context.Context, modality string) ([]MediaModel, error) {
	return f.media[modality], nil
}
func (f *mediaFakeStore) KeysFor(_ context.Context, m Model) ([]Key, error) {
	return f.mediaKey[m.Platform+"/"+m.ModelID], nil
}

func mediaService(store *mediaFakeStore) *Service {
	return &Service{Store: store, Decrypt: func(encrypted, iv, tag string) (string, error) {
		return encrypted, nil
	}}
}

func TestMediaImagesFailoverAndFormats(t *testing.T) {
	png := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 32)...)
	pngB64 := base64.StdEncoding.EncodeToString(png)
	var firstCalls int
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		firstCalls++
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(429)
		io.WriteString(w, `{"error":{"message":"sin cuota"}}`)
	}))
	defer first.Close()
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/images/generations" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"created":1,"data":[{"b64_json":"`+pngB64+`"}]}`)
	}))
	defer second.Close()

	store := &mediaFakeStore{
		fakeStore: &fakeStore{},
		media: map[string][]MediaModel{"image": {
			{DBID: 11, Platform: "custom", ModelID: "img-a", Modality: "image", Priority: 1},
			{DBID: 12, Platform: "custom", ModelID: "img-b", Modality: "image", Priority: 2},
		}},
		mediaKey: map[string][]Key{
			"custom/img-a": {customKey(1, first.URL+"/v1")},
			"custom/img-b": {customKey(2, second.URL+"/v1")},
		},
	}
	svc := mediaService(store)
	res := svc.Images(context.Background(), []byte(`{"model":"auto","prompt":"un gato","response_format":"b64_json"}`))
	if res.Status != 200 || !strings.Contains(string(res.Body), pngB64) {
		t.Fatalf("auto image status %d body %s", res.Status, res.Body)
	}
	if firstCalls != 1 || store.cooldowns != 1 {
		t.Fatalf("firstCalls=%d cooldowns=%d", firstCalls, store.cooldowns)
	}
	if len(store.attempts) != 2 || store.attempts[0].RequestType != "image" ||
		store.attempts[0].MediaModelDBID != 11 || store.attempts[1].Status != "success" {
		t.Fatalf("attempts %+v", store.attempts)
	}
	// URL pedida, upstream da b64: data URL.
	res = svc.Images(context.Background(), []byte(`{"model":"img-b","prompt":"un gato"}`))
	if res.Status != 200 || !strings.Contains(string(res.Body), "data:image/png;base64,") {
		t.Fatalf("url format status %d body %s", res.Status, res.Body)
	}
	// Pin desconocido 400; prompt vacío 400.
	if res := svc.Images(context.Background(), []byte(`{"model":"nope","prompt":"x"}`)); res.Status != 400 {
		t.Fatalf("unknown pin status %d", res.Status)
	}
	if res := svc.Images(context.Background(), []byte(`{"model":"auto"}`)); res.Status != 400 {
		t.Fatalf("empty prompt status %d", res.Status)
	}
}

func TestMediaNoRowsNoKey(t *testing.T) {
	store := &mediaFakeStore{fakeStore: &fakeStore{}, media: map[string][]MediaModel{}, mediaKey: map[string][]Key{}}
	svc := mediaService(store)
	res := svc.Images(context.Background(), []byte(`{"prompt":"x"}`))
	if res.Status != 503 || !strings.Contains(string(res.Body), "no_image_models") {
		t.Fatalf("no rows status %d body %s", res.Status, res.Body)
	}
	out := svc.Transcribe(context.Background(), TranscriptionRequest{Model: "whisper-1", File: []byte("x"), ResponseFormat: "json"})
	if out.Status != 503 || !strings.Contains(string(out.Body), "no_transcription_models") {
		t.Fatalf("no transcription status %d body %s", out.Status, out.Body)
	}
	// Filas sin key usable: 503 no_key_available claro.
	store.media["image"] = []MediaModel{{DBID: 1, Platform: "groq", ModelID: "img", Modality: "image"}}
	res = svc.Images(context.Background(), []byte(`{"prompt":"x"}`))
	if res.Status != 503 || !strings.Contains(string(res.Body), "no_key_available") {
		t.Fatalf("no key status %d body %s", res.Status, res.Body)
	}
}

func TestMediaSpeechAndTranscription(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/audio/speech":
			w.Header().Set("Content-Type", "audio/mpeg")
			w.Write([]byte("ID3fake-mp3"))
		case "/v1/audio/transcriptions":
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				t.Errorf("multipart: %v", err)
			}
			if r.FormValue("model") != "whisper-x" || r.FormValue("language") != "es" {
				t.Errorf("form model=%q language=%q", r.FormValue("model"), r.FormValue("language"))
			}
			file, _, err := r.FormFile("file")
			if err != nil {
				t.Errorf("file: %v", err)
			} else {
				raw, _ := io.ReadAll(file)
				if string(raw) != "audio-bytes" {
					t.Errorf("file bytes %q", raw)
				}
			}
			switch r.FormValue("response_format") {
			case "vtt":
				w.Header().Set("Content-Type", "text/vtt")
				io.WriteString(w, "WEBVTT\n\n00:00.000 --> 00:01.000\nhola\n")
			case "verbose_json":
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, `{"text":"hola","language":"es","duration":1.5,"segments":[{"id":0,"text":"hola"}]}`)
			default:
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, `{"text":"hola mundo"}`)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	store := &mediaFakeStore{
		fakeStore: &fakeStore{},
		media: map[string][]MediaModel{
			"audio":         {{DBID: 21, Platform: "custom", ModelID: "tts-x", Modality: "audio"}},
			"transcription": {{DBID: 22, Platform: "custom", ModelID: "whisper-x", Modality: "transcription"}},
		},
		mediaKey: map[string][]Key{
			"custom/tts-x":     {customKey(1, upstream.URL+"/v1")},
			"custom/whisper-x": {customKey(1, upstream.URL+"/v1")},
		},
	}
	svc := mediaService(store)
	speech := svc.Speech(context.Background(), []byte(`{"model":"auto","input":"hola","voice":"alloy"}`))
	if speech.Status != 200 || string(speech.Audio) != "ID3fake-mp3" || speech.ContentType != "audio/mpeg" {
		t.Fatalf("speech status %d ct %s audio %q", speech.Status, speech.ContentType, speech.Audio)
	}
	if speech := svc.Speech(context.Background(), []byte(`{"model":"auto"}`)); speech.Status != 400 {
		t.Fatalf("speech sin input status %d", speech.Status)
	}
	for format, want := range map[string]string{"json": "hola mundo", "verbose_json": "hola", "vtt": "WEBVTT"} {
		out := svc.Transcribe(context.Background(), TranscriptionRequest{
			Model: "whisper-1", File: []byte("audio-bytes"), Filename: "a.mp3",
			MIMEType: "audio/mpeg", Language: "es", ResponseFormat: format,
		})
		if out.Status != 200 {
			t.Fatalf("transcribe %s status %d body %s", format, out.Status, out.Body)
		}
		got := out.Text
		if format == "vtt" {
			got = out.VTT
		}
		if !strings.Contains(got, want) {
			t.Fatalf("transcribe %s = %q want %q", format, got, want)
		}
		if format == "verbose_json" && (out.Duration == nil || len(out.Segments) == 0) {
			t.Fatalf("verbose sin duration/segments: %+v", out)
		}
	}
	types := map[string]bool{}
	for _, a := range store.attempts {
		types[a.RequestType] = true
		if a.MediaModelDBID == 0 {
			t.Fatalf("attempt sin media id: %+v", a)
		}
	}
	if !types["audio"] || !types["transcription"] {
		t.Fatalf("attempt types %v", types)
	}
}
