// Package bakeoff runs the same scripts through several video vendors and
// writes a results file and a scoring sheet for side-by-side comparison.
package bakeoff

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"time"

	"ugc-agency/internal/core"
	"ugc-agency/internal/vendor"
)

// Row is the outcome of one script on one vendor.
type Row struct {
	Variant      int     `json:"variant"`
	Vendor       string  `json:"vendor"`
	Model        string  `json:"model"`
	File         string  `json:"file"`
	CostUSD      float64 `json:"cost_usd"`
	GenSeconds   float64 `json:"gen_seconds"`
	VideoSeconds float64 `json:"video_seconds"`
	Error        string  `json:"error,omitempty"`
}

// Config is one bake-off run.
type Config struct {
	Brief      core.Brief
	Scripts    []core.Script
	Generators []vendor.Generator
	OutDir     string
	// RunID names the run folder; a timestamp is used when empty.
	RunID string
	// Probe measures a finished video's duration; optional.
	Probe func(ctx context.Context, path string) (float64, error)
}

// Report is what a run produced.
type Report struct {
	RunDir string
	Rows   []Row
}

// ScoreColumns are filled in by a person watching the videos.
var ScoreColumns = []string{"realism_1to5", "consistency_1to5", "product_accuracy_1to5", "would_run_as_ad_yn", "notes"}

// Run generates every script with every vendor, one at a time.
func Run(ctx context.Context, cfg Config) (Report, error) {
	runID := cfg.RunID
	if runID == "" {
		runID = time.Now().Format("20060102-150405")
	}
	runDir := filepath.Join(cfg.OutDir, runID)
	if err := os.MkdirAll(filepath.Join(runDir, "videos"), 0o755); err != nil {
		return Report{}, err
	}
	if err := writeJSON(filepath.Join(runDir, "brief.json"), cfg.Brief); err != nil {
		return Report{}, err
	}
	if err := writeJSON(filepath.Join(runDir, "scripts.json"), cfg.Scripts); err != nil {
		return Report{}, err
	}

	rep := Report{RunDir: runDir}
	var runErr error
loop:
	for i, s := range cfg.Scripts {
		for _, g := range cfg.Generators {
			if err := ctx.Err(); err != nil {
				runErr = err
				break loop
			}
			rep.Rows = append(rep.Rows, generate(ctx, cfg, runDir, i+1, s, g))
		}
	}
	if err := writeJSON(filepath.Join(runDir, "results.json"), rep.Rows); err != nil {
		return rep, err
	}
	if err := writeScoreSheet(filepath.Join(runDir, "scores.csv"), rep.Rows); err != nil {
		return rep, err
	}
	return rep, runErr
}

func generate(ctx context.Context, cfg Config, runDir string, variant int, s core.Script, g vendor.Generator) Row {
	rel := filepath.Join("videos", fmt.Sprintf("v%02d-%s.mp4", variant, g.Name()))
	out := filepath.Join(runDir, rel)
	row := Row{Variant: variant, Vendor: g.Name(), File: filepath.ToSlash(rel)}

	start := time.Now()
	res, err := g.Generate(ctx, vendor.Request{
		Variant:     variant,
		Script:      s,
		Creator:     cfg.Brief.Creator,
		Seconds:     cfg.Brief.Seconds,
		AspectRatio: cfg.Brief.AspectRatio,
		OutPath:     out,
	})
	row.GenSeconds = round2(time.Since(start).Seconds())
	if err != nil {
		row.Error = err.Error()
		return row
	}
	row.Model, row.CostUSD = res.Model, res.CostUSD
	if cfg.Probe != nil {
		d, err := cfg.Probe(ctx, out)
		if err != nil {
			row.Error = "probe: " + err.Error()
		} else {
			row.VideoSeconds = round2(d)
		}
	}
	return row
}

// VendorSummary totals one vendor's results.
type VendorSummary struct {
	Vendor        string
	OK, Failed    int
	TotalCostUSD  float64
	AvgGenSeconds float64
}

// Summary groups the rows by vendor, sorted by name.
func (r Report) Summary() []VendorSummary {
	byVendor := map[string]*VendorSummary{}
	genTotal := map[string]float64{}
	for _, row := range r.Rows {
		s, ok := byVendor[row.Vendor]
		if !ok {
			s = &VendorSummary{Vendor: row.Vendor}
			byVendor[row.Vendor] = s
		}
		if row.Error != "" {
			s.Failed++
			continue
		}
		s.OK++
		s.TotalCostUSD += row.CostUSD
		genTotal[row.Vendor] += row.GenSeconds
	}
	out := make([]VendorSummary, 0, len(byVendor))
	for name, s := range byVendor {
		if s.OK > 0 {
			s.AvgGenSeconds = round2(genTotal[name] / float64(s.OK))
		}
		s.TotalCostUSD = round2(s.TotalCostUSD)
		out = append(out, *s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Vendor < out[j].Vendor })
	return out
}

func writeScoreSheet(path string, rows []Row) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	header := append([]string{"variant", "vendor", "model", "file", "cost_usd", "gen_seconds", "video_seconds", "error"}, ScoreColumns...)
	if err := w.Write(header); err != nil {
		return err
	}
	for _, r := range rows {
		rec := []string{
			strconv.Itoa(r.Variant), r.Vendor, r.Model, r.File,
			strconv.FormatFloat(r.CostUSD, 'f', 2, 64),
			strconv.FormatFloat(r.GenSeconds, 'f', 2, 64),
			strconv.FormatFloat(r.VideoSeconds, 'f', 2, 64),
			r.Error,
		}
		rec = append(rec, make([]string, len(ScoreColumns))...)
		if err := w.Write(rec); err != nil {
			return err
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return err
	}
	return f.Close()
}

func writeJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

func round2(f float64) float64 { return math.Round(f*100) / 100 }
