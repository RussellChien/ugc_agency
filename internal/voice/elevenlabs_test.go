package voice

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestSpeak(t *testing.T) {
	var got struct {
		path, query, key string
		body             map[string]string
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.path, got.query, got.key = r.URL.EscapedPath(), r.URL.RawQuery, r.Header.Get("xi-api-key")
		json.NewDecoder(r.Body).Decode(&got.body)
		w.Header().Set("request-id", "req-1")
		w.Write([]byte("ID3-audio"))
	}))
	defer srv.Close()

	out := filepath.Join(t.TempDir(), "a", "v01.mp3")
	sp, err := ElevenLabs{APIKey: "k1", BaseURL: srv.URL}.Speak(context.Background(), "voice/1", "Héllo there", out)
	if err != nil {
		t.Fatal(err)
	}
	if got.path != "/v1/text-to-speech/voice%2F1" || got.query != "output_format=mp3_44100_128" || got.key != "k1" {
		t.Errorf("request = %+v", got)
	}
	if got.body["text"] != "Héllo there" || got.body["model_id"] != DefaultModel {
		t.Errorf("body = %v", got.body)
	}
	if sp.Chars != 11 || sp.RequestID != "req-1" {
		t.Errorf("speech = %+v", sp)
	}
	if data, _ := os.ReadFile(out); string(data) != "ID3-audio" {
		t.Errorf("audio file = %q", data)
	}
}

func TestSpeakErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"detail":"invalid voice"}`, http.StatusUnprocessableEntity)
	}))
	defer srv.Close()
	out := filepath.Join(t.TempDir(), "x.mp3")
	e := ElevenLabs{APIKey: "k", BaseURL: srv.URL}
	if _, err := e.Speak(context.Background(), "v", "hi", out); err == nil {
		t.Fatal("expected error on HTTP 422")
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Error("failed request left an audio file behind")
	}
	if _, err := e.Speak(context.Background(), "", "hi", out); err == nil {
		t.Error("expected error for empty voice id")
	}
}

func TestVoices(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/voices" || r.URL.Query().Get("category") != "premade" {
			t.Errorf("got %s", r.URL)
		}
		w.Write([]byte(`{"voices":[{"voice_id":"abc","name":"Sam","category":"premade"}],"has_more":false}`))
	}))
	defer srv.Close()
	vs, err := ElevenLabs{APIKey: "k", BaseURL: srv.URL}.Voices(context.Background(), "premade")
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 1 || vs[0].ID != "abc" || vs[0].Name != "Sam" {
		t.Errorf("voices = %+v", vs)
	}
}
