// Package vendor defines the interface every video generation vendor
// implements, so vendors can be compared and swapped without touching the
// rest of the pipeline.
package vendor

import (
	"context"
	"fmt"
	"os/exec"
	"sort"

	"ugc-agency/internal/core"
	"ugc-agency/internal/media"
)

// Request is one video to generate.
type Request struct {
	Variant     int
	Script      core.Script
	Creator     core.Creator
	Seconds     int
	AspectRatio string
	OutPath     string
}

// Result describes a finished video. CostUSD is what the vendor charged.
type Result struct {
	Model   string
	CostUSD float64
}

// Generator turns a script into a video file at req.OutPath.
type Generator interface {
	Name() string
	Generate(ctx context.Context, req Request) (Result, error)
}

var registry = map[string]func() (Generator, error){
	"mock":  func() (Generator, error) { return NewMock("mock", "0x3A3A55") },
	"mock2": func() (Generator, error) { return NewMock("mock2", "0xE0441F") },
}

// New returns the vendor registered under name.
func New(name string) (Generator, error) {
	newGen, ok := registry[name]
	if !ok {
		return nil, fmt.Errorf("unknown vendor %q (available: %v)", name, Names())
	}
	return newGen()
}

// Names lists the registered vendors.
func Names() []string {
	names := make([]string, 0, len(registry))
	for n := range registry {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// Mock renders a placeholder video with FFmpeg and charges nothing. It lets
// the pipeline run end to end before any real vendor is connected.
type Mock struct {
	name   string
	color  string
	ffmpeg string
}

// NewMock returns a mock vendor that renders solid-color videos.
func NewMock(name, color string) (*Mock, error) {
	path, err := exec.LookPath("ffmpeg")
	if err != nil {
		return nil, fmt.Errorf("mock vendor needs ffmpeg on PATH: %w", err)
	}
	return &Mock{name: name, color: color, ffmpeg: path}, nil
}

func (m *Mock) Name() string { return m.name }

func (m *Mock) Generate(ctx context.Context, req Request) (Result, error) {
	w, h, err := media.Dimensions(req.AspectRatio)
	if err != nil {
		return Result{}, err
	}
	if err := media.RenderPlaceholder(ctx, m.ffmpeg, req.OutPath, w, h, req.Seconds, m.color); err != nil {
		return Result{}, err
	}
	return Result{Model: "placeholder", CostUSD: 0}, nil
}
