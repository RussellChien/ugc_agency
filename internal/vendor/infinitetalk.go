package vendor

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"ugc-agency/internal/storage"
	"ugc-agency/internal/voice"
)

// Speaker turns text into an audio file.
type Speaker interface {
	Speak(ctx context.Context, voiceID, text, outPath string) (voice.Speech, error)
}

// Uploader stores a local file and returns a link a vendor can fetch.
type Uploader interface {
	Put(ctx context.Context, key, path, contentType string) (string, error)
}

// RunPod's documented price for InfiniteTalk, per video.
var infiniteTalkPriceUSD = map[string]float64{"480p": 0.25, "720p": 0.50}

// DefaultRunPodURL is RunPod's public InfiniteTalk endpoint.
const DefaultRunPodURL = "https://api.runpod.ai/v2/infinitetalk"

// InfiniteTalk is the open-model option: the open-source InfiniteTalk model,
// hosted by RunPod, animates a still face image to match the voiced script.
type InfiniteTalk struct {
	APIKey   string
	BaseURL  string // RunPod endpoint; DefaultRunPodURL when empty
	HTTP     *http.Client
	Voice    Speaker
	Store    Uploader
	Settings InfiniteTalkSettings
	// PollEvery and Timeout bound the wait for an unfinished job.
	PollEvery, Timeout time.Duration
}

// NewInfiniteTalk builds the open-model vendor from settings and environment
// variables: RUNPOD_API_KEY, ELEVENLABS_API_KEY and the R2 keys.
func NewInfiniteTalk(ctx context.Context, s Settings) (*InfiniteTalk, error) {
	it := s.InfiniteTalk
	var problems []string
	if it.FaceImage == "" {
		problems = append(problems, "infinitetalk.face_image is empty")
	} else if fi, err := os.Stat(it.FaceImage); err != nil {
		problems = append(problems, fmt.Sprintf("face image %s not found", it.FaceImage))
	} else if !fi.Mode().IsRegular() || !imageExts[strings.ToLower(filepath.Ext(it.FaceImage))] {
		problems = append(problems, fmt.Sprintf("face image %s must be a .png, .jpg or .webp file", it.FaceImage))
	}
	if it.VoiceID == "" {
		problems = append(problems, "infinitetalk.voice_id is empty (see -list elevenlabs)")
	}
	if _, ok := infiniteTalkPriceUSD[it.Size]; !ok {
		problems = append(problems, fmt.Sprintf("infinitetalk.size must be 480p or 720p, not %q", it.Size))
	}
	if s.R2.Bucket == "" {
		problems = append(problems, "r2.bucket is empty")
	}
	env, err := requireEnv("RUNPOD_API_KEY", "ELEVENLABS_API_KEY", "R2_ACCOUNT_ID", "R2_ACCESS_KEY_ID", "R2_SECRET_ACCESS_KEY")
	if err != nil {
		problems = append(problems, err.Error())
	}
	if len(problems) > 0 {
		return nil, fmt.Errorf("infinitetalk is not set up: %s", strings.Join(problems, "; "))
	}
	store, err := storage.NewR2(ctx, storage.R2Config{
		AccountID:       env["R2_ACCOUNT_ID"],
		AccessKeyID:     env["R2_ACCESS_KEY_ID"],
		SecretAccessKey: env["R2_SECRET_ACCESS_KEY"],
		Bucket:          s.R2.Bucket,
	})
	if err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: 15 * time.Minute}
	return &InfiniteTalk{
		APIKey:   env["RUNPOD_API_KEY"],
		HTTP:     client,
		Voice:    voice.ElevenLabs{APIKey: env["ELEVENLABS_API_KEY"], Model: it.VoiceModel, HTTP: client},
		Store:    store,
		Settings: it,
	}, nil
}

func (v *InfiniteTalk) Name() string { return "infinitetalk" }

// EstimateUSD is RunPod's listed price plus the voice estimate.
func (v *InfiniteTalk) EstimateUSD(req Request) float64 {
	return infiniteTalkPriceUSD[v.Settings.Size] + v.voiceUSD(len([]rune(req.Script.Text())))
}

func (v *InfiniteTalk) voiceUSD(chars int) float64 {
	return float64(chars) / 1000 * v.Settings.VoiceUSDPer1KChars
}

// runpodJob is RunPod's response, per its InfiniteTalk docs.
type runpodJob struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Output struct {
		Result string  `json:"result"`
		Cost   float64 `json:"cost"`
	} `json:"output"`
	Error string `json:"error"`
}

func (v *InfiniteTalk) Generate(ctx context.Context, req Request) (Result, error) {
	audioPath := strings.TrimSuffix(req.OutPath, filepath.Ext(req.OutPath)) + ".mp3"
	speech, err := v.Voice.Speak(ctx, v.Settings.VoiceID, req.Script.Text(), audioPath)
	if err != nil {
		return Result{}, fmt.Errorf("voice: %w", err)
	}

	stamp := time.Now().UTC().Format("20060102-150405.000")
	faceURL, err := v.Store.Put(ctx, "bakeoff/"+stamp+"-face"+filepath.Ext(v.Settings.FaceImage), v.Settings.FaceImage, imageType(v.Settings.FaceImage))
	if err != nil {
		return Result{}, err
	}
	audioURL, err := v.Store.Put(ctx, "bakeoff/"+stamp+"-"+filepath.Base(audioPath), audioPath, "audio/mpeg")
	if err != nil {
		return Result{}, err
	}

	body := map[string]any{"input": map[string]any{
		"prompt":                prompt(req),
		"image":                 faceURL,
		"audio":                 audioURL,
		"size":                  v.Settings.Size,
		"enable_safety_checker": true,
	}}
	var job runpodJob
	if err := doJSON(ctx, v.HTTP, http.MethodPost, v.base()+"/runsync", v.auth(), body, &job); err != nil {
		return Result{}, err
	}
	// RunPod documents only runsync, which returns the finished video. If a
	// long job comes back unfinished, wait on its status. This status path
	// follows RunPod's general serverless API and is not in the model's docs.
	if job.Status == "IN_QUEUE" || job.Status == "IN_PROGRESS" {
		err := poll(ctx, v.pollEvery(), v.timeout(), func(ctx context.Context) (bool, error) {
			if err := doJSON(ctx, v.HTTP, http.MethodGet, v.base()+"/status/"+job.ID, v.auth(), nil, &job); err != nil {
				// The job is running and billed, so a passing network or
				// server error must not abandon it: keep waiting.
				if transient(ctx, err) {
					return false, nil
				}
				return false, err
			}
			return job.Status != "IN_QUEUE" && job.Status != "IN_PROGRESS", nil
		})
		if err != nil {
			return Result{}, fmt.Errorf("runpod job %s: %w", job.ID, err)
		}
	}
	if job.Status != "COMPLETED" {
		msg := job.Error
		if msg == "" {
			msg = "no error message"
		}
		return Result{}, fmt.Errorf("runpod job %s ended %s: %s", job.ID, job.Status, msg)
	}
	if job.Output.Result == "" {
		return Result{}, fmt.Errorf("runpod job %s finished without a video link", job.ID)
	}
	if err := download(ctx, v.HTTP, job.Output.Result, req.OutPath); err != nil {
		return Result{}, fmt.Errorf("download video: %w", err)
	}
	return Result{
		Model:   "infinitetalk-" + v.Settings.Size,
		CostUSD: job.Output.Cost + v.voiceUSD(speech.Chars),
	}, nil
}

func prompt(req Request) string {
	who := strings.TrimSpace(req.Creator.Look)
	if who == "" {
		who = "A friendly creator"
	}
	about := "a product"
	if req.Product != "" {
		about = req.Product
	}
	return fmt.Sprintf("%s talking directly to the camera in a casual, handheld selfie-style video about %s. Natural expressions and head movement.", who, about)
}

func imageType(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	default:
		return "image/png"
	}
}

func (v *InfiniteTalk) base() string {
	if v.BaseURL != "" {
		return strings.TrimRight(v.BaseURL, "/")
	}
	return DefaultRunPodURL
}

func (v *InfiniteTalk) auth() map[string]string {
	return map[string]string{"Authorization": "Bearer " + v.APIKey}
}

func (v *InfiniteTalk) pollEvery() time.Duration {
	if v.PollEvery > 0 {
		return v.PollEvery
	}
	return 5 * time.Second
}

func (v *InfiniteTalk) timeout() time.Duration {
	if v.Timeout > 0 {
		return v.Timeout
	}
	return 20 * time.Minute
}
