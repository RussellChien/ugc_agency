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

// pricedGen estimates est per video and charges cost.
type pricedGen struct {
	fakeGen
	est float64
}

func (p pricedGen) EstimateUSD(vendor.Request) float64 { return p.est }

func TestPlanEstimatesWithoutCallingVendors(t *testing.T) {
	cfg := Config{
		Brief:      core.Brief{Seconds: 10},
		Scripts:    []core.Script{{Hook: "a"}, {Hook: "b"}},
		Generators: []vendor.Generator{pricedGen{fakeGen{name: "paid", fail: true}, 0.5}, fakeGen{name: "free"}},
	}
	jobs := Plan(cfg)
	if len(jobs) != 4 || jobs[0].Generator.Name() != "paid" || jobs[0].EstimateUSD != 0.5 || jobs[1].EstimateUSD != 0 {
		t.Fatalf("jobs = %+v", jobs)
	}
	if got := TotalUSD(jobs); got != 1 {
		t.Errorf("total = %v, want 1", got)
	}
}

func TestRunStopsAtSpendingCap(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{
		Brief:   core.Brief{Seconds: 10},
		Scripts: []core.Script{{Hook: "a"}, {Hook: "b"}, {Hook: "c"}},
		// Each video is estimated at $0.50 and charged $0.40; the cap counts
		// the larger, $0.50. With a $1.00 cap: video 1 runs (spent 0.50),
		// video 2 runs (1.00), video 3 would reach 1.50, so it is skipped.
		// The free vendor always runs.
		Generators: []vendor.Generator{pricedGen{fakeGen{name: "paid", cost: 0.4}, 0.5}, fakeGen{name: "free"}},
		OutDir:     dir,
		RunID:      "cap",
		MaxUSD:     1,
	}
	rep, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	var skipped []Row
	for _, r := range rep.Rows {
		if r.Skipped {
			skipped = append(skipped, r)
		}
	}
	if len(skipped) != 1 || skipped[0].Vendor != "paid" || skipped[0].Variant != 3 {
		t.Fatalf("skipped = %+v", skipped)
	}
	if _, err := os.Stat(filepath.Join(dir, "cap", "videos", "v03-paid.mp4")); !os.IsNotExist(err) {
		t.Error("skipped video was generated")
	}
	sum := rep.Summary()
	if sum[1].Vendor != "paid" || sum[1].OK != 2 || sum[1].Skipped != 1 || sum[0].OK != 3 {
		t.Errorf("summary = %+v", sum)
	}
}

func TestFailedJobCountsTowardCap(t *testing.T) {
	cfg := Config{
		Brief:      core.Brief{Seconds: 10},
		Scripts:    []core.Script{{Hook: "a"}, {Hook: "b"}},
		Generators: []vendor.Generator{pricedGen{fakeGen{name: "flaky", fail: true}, 0.6}},
		OutDir:     t.TempDir(),
		RunID:      "fail",
		MaxUSD:     1,
	}
	rep, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Rows) != 2 || rep.Rows[0].Skipped || !rep.Rows[1].Skipped {
		t.Fatalf("rows = %+v (a failed $0.60 job should still count, so the second is skipped)", rep.Rows)
	}
}

func TestCapCountsEstimateWhenVendorReportsNoCost(t *testing.T) {
	cfg := Config{
		Brief:   core.Brief{Seconds: 10},
		Scripts: []core.Script{{Hook: "a"}, {Hook: "b"}, {Hook: "c"}},
		// The vendor reports $0 for each video but is estimated at $0.50.
		Generators: []vendor.Generator{pricedGen{fakeGen{name: "silent", cost: 0}, 0.5}},
		OutDir:     t.TempDir(),
		RunID:      "nocost",
		MaxUSD:     1,
	}
	rep, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Rows) != 3 || rep.Rows[0].Skipped || rep.Rows[1].Skipped || !rep.Rows[2].Skipped {
		t.Fatalf("rows = %+v (a $0 report should still count the $0.50 estimate, so the third is skipped)", rep.Rows)
	}
}
