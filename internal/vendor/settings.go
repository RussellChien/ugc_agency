package vendor

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// Settings holds the per-vendor choices that are not secrets: which avatar,
// voice and face image each vendor uses. API keys never go here; they are read
// from environment variables.
type Settings struct {
	InfiniteTalk InfiniteTalkSettings `json:"infinitetalk"`
	R2           R2Settings           `json:"r2"`
}

// InfiniteTalkSettings configures the open-model option: ElevenLabs voices the
// script, R2 hosts the files, and InfiniteTalk on RunPod animates the face.
type InfiniteTalkSettings struct {
	// FaceImage is a local image of the creator, relative to the settings file.
	FaceImage string `json:"face_image"`
	// VoiceID is an ElevenLabs voice id (list them with -list elevenlabs).
	VoiceID string `json:"voice_id"`
	// VoiceModel is the ElevenLabs model id.
	VoiceModel string `json:"voice_model"`
	// Size is the RunPod output size: 480p or 720p.
	Size string `json:"size"`
	// VoiceUSDPer1KChars estimates ElevenLabs cost for the cost column. It
	// depends on your plan, so it is yours to set; 0 leaves voice cost out.
	VoiceUSDPer1KChars float64 `json:"voice_usd_per_1k_chars"`
}

// R2Settings names the Cloudflare R2 bucket used to give vendors links to files.
type R2Settings struct {
	Bucket string `json:"bucket"`
}

// LoadSettings reads a settings file. Relative paths in it are resolved
// against the file's folder.
func LoadSettings(path string) (Settings, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Settings{}, err
	}
	var s Settings
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return Settings{}, fmt.Errorf("parse %s: %w", path, err)
	}
	if s.InfiniteTalk.FaceImage != "" && !filepath.IsAbs(s.InfiniteTalk.FaceImage) {
		s.InfiniteTalk.FaceImage = filepath.Join(filepath.Dir(path), s.InfiniteTalk.FaceImage)
	}
	return s, nil
}

// requireEnv returns the named environment variables, or one error listing
// every one that is missing.
func requireEnv(names ...string) (map[string]string, error) {
	vals := map[string]string{}
	var missing []string
	for _, n := range names {
		v := os.Getenv(n)
		if v == "" {
			missing = append(missing, n)
			continue
		}
		vals[n] = v
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("missing environment variable(s): %v", missing)
	}
	return vals, nil
}
