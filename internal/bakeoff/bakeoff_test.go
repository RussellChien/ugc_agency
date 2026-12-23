package bakeoff

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"ugc-agency/internal/core"
	"ugc-agency/internal/vendor"
)

type fakeGen struct {
	name string
	cost float64
	fail bool
}

func (f fakeGen) Name() string { return f.name }

func (f fakeGen) Generate(_ context.Context, req vendor.Request) (vendor.Result, error) {
	if f.fail {
		return vendor.Result{}, errors.New("vendor down")
	}
	if err := os.WriteFile(req.OutPath, []byte("video"), 0o644); err != nil {
		return vendor.Result{}, err
	}
	return vendor.Result{Model: f.name + "-v1", CostUSD: f.cost}, nil
}

func TestRunWritesResultsAndScoreSheet(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{
		Brief:      core.Brief{Product: "Plug", Seconds: 10, AspectRatio: "9:16"},
		Scripts:    []core.Script{{Hook: "a"}, {Hook: "b"}},
		Generators: []vendor.Generator{fakeGen{name: "good", cost: 1.25}, fakeGen{name: "bad", fail: true}},
		OutDir:     dir,
		RunID:      "test",
		Probe:      func(context.Context, string) (float64, error) { return 10, nil },
	}
	rep, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Rows) != 4 {
		t.Fatalf("got %d rows, want 4 (2 scripts x 2 vendors)", len(rep.Rows))
	}

	sum := rep.Summary()
	if len(sum) != 2 || sum[0].Vendor != "bad" || sum[0].Failed != 2 || sum[1].OK != 2 || sum[1].TotalCostUSD != 2.5 {
		t.Fatalf("unexpected summary: %+v", sum)
	}

	f, err := os.Open(filepath.Join(dir, "test", "scores.csv"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	recs, err := csv.NewReader(f).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 5 {
		t.Fatalf("scores.csv has %d lines, want header + 4", len(recs))
	}
	if got := recs[0][len(recs[0])-1]; got != "notes" {
		t.Errorf("last header column = %q, want notes", got)
	}
	if recs[1][3] != "videos/v01-good.mp4" || recs[1][6] != "10.00" {
		t.Errorf("first row = %v", recs[1])
	}

	var rows []Row
	data, err := os.ReadFile(filepath.Join(dir, "test", "results.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &rows); err != nil || rows[1].Error != "vendor down" {
		t.Fatalf("results.json rows = %+v, err = %v", rows, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "test", "videos", "v02-good.mp4")); err != nil {
		t.Errorf("expected video file: %v", err)
	}
}

func TestRunStopsWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rep, err := Run(ctx, Config{
		Scripts:    []core.Script{{Hook: "a"}},
		Generators: []vendor.Generator{fakeGen{name: "good"}},
		OutDir:     t.TempDir(),
		RunID:      "x",
	})
	if !errors.Is(err, context.Canceled) || len(rep.Rows) != 0 {
		t.Fatalf("Run() = %d rows, %v; want 0 rows and context.Canceled", len(rep.Rows), err)
	}
}
