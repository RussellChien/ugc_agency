// Package voice turns script text into speech audio.
package voice

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// DefaultModel is ElevenLabs' quality text-to-speech model, per its models page.
const DefaultModel = "eleven_v4"

// DefaultBaseURL is the ElevenLabs API.
const DefaultBaseURL = "https://api.elevenlabs.io"

// ElevenLabs calls the ElevenLabs text-to-speech API.
type ElevenLabs struct {
	APIKey  string
	BaseURL string
	Model   string
	HTTP    *http.Client
}

// Speech is one finished audio file.
type Speech struct {
	Path string
	// Chars is the length of the text sent, which is what ElevenLabs bills.
	Chars int
	// RequestID is ElevenLabs' id for the request, from its response headers.
	RequestID string
}

// Speak converts text to MP3 audio at outPath.
func (e ElevenLabs) Speak(ctx context.Context, voiceID, text, outPath string) (Speech, error) {
	if voiceID == "" {
		return Speech{}, fmt.Errorf("elevenlabs: no voice id set")
	}
	body, err := json.Marshal(map[string]string{"text": text, "model_id": e.model()})
	if err != nil {
		return Speech{}, err
	}
	u := fmt.Sprintf("%s/v1/text-to-speech/%s?output_format=mp3_44100_128", e.base(), url.PathEscape(voiceID))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return Speech{}, err
	}
	req.Header.Set("xi-api-key", e.APIKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := e.client().Do(req)
	if err != nil {
		return Speech{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 500))
		return Speech{}, fmt.Errorf("elevenlabs: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return Speech{}, err
	}
	f, err := os.Create(outPath)
	if err != nil {
		return Speech{}, err
	}
	n, err := io.Copy(f, resp.Body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && n == 0 {
		err = fmt.Errorf("elevenlabs: empty audio response")
	}
	if err != nil {
		os.Remove(outPath)
		return Speech{}, err
	}
	return Speech{Path: outPath, Chars: len([]rune(text)), RequestID: resp.Header.Get("request-id")}, nil
}

// Voice is one voice available to the account.
type Voice struct {
	ID       string `json:"voice_id"`
	Name     string `json:"name"`
	Category string `json:"category"`
}

// Voices lists up to 100 voices of the given category (premade, cloned,
// generated or professional; empty for all).
func (e ElevenLabs) Voices(ctx context.Context, category string) ([]Voice, error) {
	q := url.Values{"page_size": {"100"}}
	if category != "" {
		q.Set("category", category)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, e.base()+"/v2/voices?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("xi-api-key", e.APIKey)
	resp, err := e.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 500))
		return nil, fmt.Errorf("elevenlabs: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	var out struct {
		Voices []Voice `json:"voices"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("elevenlabs: decode voices: %w", err)
	}
	return out.Voices, nil
}

func (e ElevenLabs) base() string {
	if e.BaseURL != "" {
		return strings.TrimRight(e.BaseURL, "/")
	}
	return DefaultBaseURL
}

func (e ElevenLabs) model() string {
	if e.Model != "" {
		return e.Model
	}
	return DefaultModel
}

func (e ElevenLabs) client() *http.Client {
	if e.HTTP != nil {
		return e.HTTP
	}
	return http.DefaultClient
}
