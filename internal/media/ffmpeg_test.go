package media

import (
	"context"
	"math"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestDimensions(t *testing.T) {
	w, h, err := Dimensions("9:16")
	if err != nil || w != 1080 || h != 1920 {
		t.Fatalf("Dimensions(9:16) = %d, %d, %v", w, h, err)
	}
	if _, _, err := Dimensions("4:3"); err == nil {
		t.Fatal("want error for 4:3")
	}
}

// TestRenderAndProbe runs the real FFmpeg tools; it is skipped when they are missing.
func TestRenderAndProbe(t *testing.T) {
	ffmpeg, err1 := exec.LookPath("ffmpeg")
	ffprobe, err2 := exec.LookPath("ffprobe")
	if err1 != nil || err2 != nil {
		t.Skip("ffmpeg/ffprobe not on PATH")
	}
	out := filepath.Join(t.TempDir(), "sub", "clip.mp4")
	ctx := context.Background()
	if err := RenderPlaceholder(ctx, ffmpeg, out, 360, 640, 2, "0x3A3A55"); err != nil {
		t.Fatal(err)
	}
	d, err := ProbeDuration(ctx, ffprobe, out)
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(d-2) > 0.2 {
		t.Fatalf("duration = %.2fs, want about 2s", d)
	}
}
