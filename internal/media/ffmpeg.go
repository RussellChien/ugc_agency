// Package media wraps the FFmpeg command-line tools.
package media

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// Dimensions returns the output size in pixels for an aspect ratio.
func Dimensions(aspect string) (width, height int, err error) {
	switch aspect {
	case "9:16":
		return 1080, 1920, nil
	case "1:1":
		return 1080, 1080, nil
	case "16:9":
		return 1920, 1080, nil
	}
	return 0, 0, fmt.Errorf("unsupported aspect ratio %q", aspect)
}

// RenderPlaceholder writes a solid-color MP4 with a test tone. The mock vendor
// uses it so the whole pipeline can run without paid API calls.
func RenderPlaceholder(ctx context.Context, ffmpeg, out string, width, height, seconds int, color string) error {
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return err
	}
	args := []string{
		"-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", fmt.Sprintf("color=c=%s:s=%dx%d:d=%d:r=30", color, width, height, seconds),
		"-f", "lavfi", "-i", fmt.Sprintf("sine=frequency=440:duration=%d", seconds),
		"-shortest", "-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac",
		out,
	}
	return run(ctx, ffmpeg, args...)
}

// ProbeDuration returns a media file's duration in seconds, using ffprobe.
func ProbeDuration(ctx context.Context, ffprobe, path string) (float64, error) {
	out, err := exec.CommandContext(ctx, ffprobe,
		"-v", "error", "-show_entries", "format=duration",
		"-of", "default=noprint_wrappers=1:nokey=1", path).Output()
	if err != nil {
		return 0, fmt.Errorf("ffprobe %s: %w", path, err)
	}
	d, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
	if err != nil {
		return 0, fmt.Errorf("ffprobe %s: unexpected output %q", path, strings.TrimSpace(string(out)))
	}
	return d, nil
}

func run(ctx context.Context, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s: %w: %s", filepath.Base(name), err, strings.TrimSpace(stderr.String()))
	}
	return nil
}
