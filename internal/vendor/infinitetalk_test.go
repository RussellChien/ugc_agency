package vendor

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"ugc-agency/internal/core"
	"ugc-agency/internal/voice"
)

type fakeSpeaker struct{ voiceID, text string }

func (f *fakeSpeaker) Speak(_ context.Context, voiceID, text, out string) (voice.Speech, error) {
	f.voiceID, f.text = voiceID, text
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return voice.Speech{}, err
	}
	if err := os.WriteFile(out, []byte("mp3"), 0o644); err != nil {
		return voice.Speech{}, err
	}
	return voice.Speech{Path: out, Chars: len(text)}, nil
}

type fakeStore struct {
	mu   sync.Mutex
	keys []string
}

func (f *fakeStore) Put(_ context.Context, key, path, contentType string) (string, error) {
	if _, err := os.Stat(path); err != nil {
		return "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.keys = append(f.keys, key+"|"+contentType)
	return "https://files.example/" + key, nil
}

// fakeRunPod answers runsync with the given statuses in turn: the first from
// runsync, the rest from status polls. A status like "HTTP503" makes that
// call fail with that HTTP code.
func fakeRunPod(t *testing.T, statuses ...string) (*httptest.Server, *map[string]any) {
	t.Helper()
	var body map[string]any
	var mu sync.Mutex
	calls := 0
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/video.mp4" {
			w.Write([]byte("mp4-bytes"))
			return
		}
		if r.Header.Get("Authorization") != "Bearer rp-key" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/runsync":
			json.NewDecoder(r.Body).Decode(&body)
		case r.Method == http.MethodGet && r.URL.Path == "/status/job-1":
		default:
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusNotFound)
			return
		}
		st := statuses[min(calls, len(statuses)-1)]
		calls++
		// "HTTP503" and the like answer that call with that HTTP status.
		if code, ok := strings.CutPrefix(st, "HTTP"); ok {
			n, _ := strconv.Atoi(code)
			http.Error(w, "fake error", n)
			return
		}
		resp := map[string]any{"id": "job-1", "status": st}
		switch st {
		case "COMPLETED":
			resp["output"] = map[string]any{"result": srv.URL + "/video.mp4", "cost": 0.5}
		case "FAILED":
			resp["error"] = "face not detected"
		}
		json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(srv.Close)
	return srv, &body
}

func newTestInfiniteTalk(t *testing.T, base string) (*InfiniteTalk, *fakeSpeaker, *fakeStore) {
	t.Helper()
	face := filepath.Join(t.TempDir(), "face.jpg")
	if err := os.WriteFile(face, []byte("jpg"), 0o644); err != nil {
		t.Fatal(err)
	}
	sp, st := &fakeSpeaker{}, &fakeStore{}
	return &InfiniteTalk{
		APIKey: "rp-key", BaseURL: base, HTTP: http.DefaultClient,
		Voice: sp, Store: st,
		Settings:  InfiniteTalkSettings{FaceImage: face, VoiceID: "v1", Size: "720p", VoiceUSDPer1KChars: 0.3},
		PollEvery: time.Millisecond, Timeout: time.Second,
	}, sp, st
}

func testRequest(t *testing.T) Request {
	return Request{
		Variant: 1,
		Script:  core.Script{Hook: "Lamp on a schedule?", Body: "Set it in the app.", CTA: "Link below."},
		Creator: core.Creator{Look: "A woman in her late 20s"},
		Product: "Smart Plug Mini",
		OutPath: filepath.Join(t.TempDir(), "videos", "v01-infinitetalk.mp4"),
	}
}

func TestInfiniteTalkGenerate(t *testing.T) {
	srv, body := fakeRunPod(t, "COMPLETED")
	v, sp, st := newTestInfiniteTalk(t, srv.URL)
	req := testRequest(t)
	res, err := v.Generate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if sp.voiceID != "v1" || sp.text != req.Script.Text() {
		t.Errorf("voice got %q %q", sp.voiceID, sp.text)
	}
	if len(st.keys) != 2 || !strings.HasSuffix(st.keys[0], "-face.jpg|image/jpeg") || !strings.HasSuffix(st.keys[1], "-v01-infinitetalk.mp3|audio/mpeg") {
		t.Errorf("uploads = %v", st.keys)
	}
	in, _ := (*body)["input"].(map[string]any)
	if in["size"] != "720p" || in["enable_safety_checker"] != true ||
		!strings.HasPrefix(in["image"].(string), "https://files.example/") ||
		!strings.HasSuffix(in["audio"].(string), ".mp3") ||
		!strings.Contains(in["prompt"].(string), "Smart Plug Mini") {
		t.Errorf("runsync input = %v", in)
	}
	if data, _ := os.ReadFile(req.OutPath); string(data) != "mp4-bytes" {
		t.Errorf("video = %q", data)
	}
	if _, err := os.Stat(strings.TrimSuffix(req.OutPath, ".mp4") + ".mp3"); err != nil {
		t.Errorf("audio not kept next to the video: %v", err)
	}
	wantCost := 0.5 + float64(len(req.Script.Text()))/1000*0.3
	if res.Model != "infinitetalk-720p" || res.CostUSD != wantCost {
		t.Errorf("result = %+v, want cost %v", res, wantCost)
	}
	if est := v.EstimateUSD(req); est != wantCost {
		t.Errorf("estimate = %v, want %v", est, wantCost)
	}
}

func TestInfiniteTalkWaitsForUnfinishedJob(t *testing.T) {
	srv, _ := fakeRunPod(t, "IN_QUEUE", "IN_PROGRESS", "COMPLETED")
	v, _, _ := newTestInfiniteTalk(t, srv.URL)
	req := testRequest(t)
	if _, err := v.Generate(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(req.OutPath); err != nil {
		t.Fatal(err)
	}
}

func TestInfiniteTalkReportsFailure(t *testing.T) {
	srv, _ := fakeRunPod(t, "FAILED")
	v, _, _ := newTestInfiniteTalk(t, srv.URL)
	req := testRequest(t)
	_, err := v.Generate(context.Background(), req)
	if err == nil || !strings.Contains(err.Error(), "face not detected") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(req.OutPath); !os.IsNotExist(err) {
		t.Error("failed job left a video behind")
	}
}

func TestInfiniteTalkTimesOut(t *testing.T) {
	srv, _ := fakeRunPod(t, "IN_PROGRESS")
	v, _, _ := newTestInfiniteTalk(t, srv.URL)
	v.Timeout = 20 * time.Millisecond
	if _, err := v.Generate(context.Background(), testRequest(t)); err == nil || !strings.Contains(err.Error(), "gave up waiting") {
		t.Fatalf("err = %v", err)
	}
}

func TestNewInfiniteTalkListsEverythingMissing(t *testing.T) {
	for _, k := range []string{"RUNPOD_API_KEY", "ELEVENLABS_API_KEY", "R2_ACCOUNT_ID", "R2_ACCESS_KEY_ID", "R2_SECRET_ACCESS_KEY"} {
		t.Setenv(k, "")
	}
	_, err := NewInfiniteTalk(context.Background(), Settings{InfiniteTalk: InfiniteTalkSettings{Size: "1080p"}})
	if err == nil {
		t.Fatal("expected error")
	}
	for _, want := range []string{"face_image is empty", "voice_id is empty", "480p or 720p", "r2.bucket is empty", "RUNPOD_API_KEY", "R2_SECRET_ACCESS_KEY"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}

func TestLoadSettingsResolvesFaceImage(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "vendors.json")
	os.WriteFile(path, []byte(`{"infinitetalk":{"face_image":"assets/f.png","size":"480p"},"r2":{"bucket":"b"}}`), 0o644)
	s, err := LoadSettings(path)
	if err != nil {
		t.Fatal(err)
	}
	if s.InfiniteTalk.FaceImage != filepath.Join(dir, "assets", "f.png") || s.R2.Bucket != "b" {
		t.Errorf("settings = %+v", s)
	}
	os.WriteFile(path, []byte(`{"infinitetalk":{"api_key":"oops"}}`), 0o644)
	if _, err := LoadSettings(path); err == nil {
		t.Error("expected unknown fields (like a pasted key) to be rejected")
	}
}

func TestRepoSettingsFileLoads(t *testing.T) {
	if _, err := LoadSettings(filepath.Join("..", "..", "vendors.json")); err != nil {
		t.Fatal(err)
	}
}

func TestInfiniteTalkRetriesTransientStatusErrors(t *testing.T) {
	srv, _ := fakeRunPod(t, "IN_PROGRESS", "HTTP503", "HTTP429", "COMPLETED")
	v, _, _ := newTestInfiniteTalk(t, srv.URL)
	req := testRequest(t)
	if _, err := v.Generate(context.Background(), req); err != nil {
		t.Fatalf("a 503 and a 429 while waiting should be retried, got: %v", err)
	}
	if _, err := os.Stat(req.OutPath); err != nil {
		t.Fatal(err)
	}
}

func TestInfiniteTalkStopsOnClientStatusError(t *testing.T) {
	srv, _ := fakeRunPod(t, "IN_PROGRESS", "HTTP404", "COMPLETED")
	v, _, _ := newTestInfiniteTalk(t, srv.URL)
	_, err := v.Generate(context.Background(), testRequest(t))
	if err == nil || !strings.Contains(err.Error(), "HTTP 404") {
		t.Fatalf("a 404 while waiting should fail at once, got: %v", err)
	}
}
