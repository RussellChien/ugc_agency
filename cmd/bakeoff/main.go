// Command bakeoff runs one brief's scripts through several video vendors and
// writes a scoring sheet, so vendors can be compared on the same input.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"text/tabwriter"

	"ugc-agency/internal/bakeoff"
	"ugc-agency/internal/core"
	"ugc-agency/internal/media"
	"ugc-agency/internal/scriptgen"
	"ugc-agency/internal/vendor"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run() error {
	briefPath := flag.String("brief", "briefs/example-smart-plug.json", "path to the brief JSON file")
	vendors := flag.String("vendors", "mock,mock2", "comma-separated vendors to compare; available: "+strings.Join(vendor.Names(), ", "))
	scripts := flag.String("scripts", "brief", "where scripts come from: brief (the brief's own scripts) or claude")
	model := flag.String("model", scriptgen.DefaultModel, "Claude model used with -scripts claude")
	outDir := flag.String("out", "runs", "folder for run output")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	b, err := core.LoadBrief(*briefPath)
	if err != nil {
		return err
	}

	var writer scriptgen.Writer
	switch *scripts {
	case "brief":
		writer = scriptgen.FromBrief{}
	case "claude":
		writer = scriptgen.NewClaude(*model)
	default:
		return fmt.Errorf("-scripts must be brief or claude, not %q", *scripts)
	}
	all, err := writer.Write(ctx, b)
	if err != nil {
		return err
	}
	var usable []core.Script
	for i, s := range all {
		if problems := core.CheckScript(b, s); len(problems) > 0 {
			fmt.Printf("Skipping script %d: %s\n", i+1, strings.Join(problems, "; "))
			continue
		}
		usable = append(usable, s)
	}
	if len(usable) == 0 {
		return errors.New("no script passed the checks")
	}

	var gens []vendor.Generator
	for _, name := range strings.Split(*vendors, ",") {
		g, err := vendor.New(strings.TrimSpace(name))
		if err != nil {
			return err
		}
		gens = append(gens, g)
	}

	var probe func(context.Context, string) (float64, error)
	if ffprobe, err := exec.LookPath("ffprobe"); err == nil {
		probe = func(ctx context.Context, path string) (float64, error) {
			return media.ProbeDuration(ctx, ffprobe, path)
		}
	} else {
		fmt.Println("ffprobe not found: video lengths will not be measured")
	}

	fmt.Printf("Generating %d script(s) x %d vendor(s)...\n", len(usable), len(gens))
	rep, err := bakeoff.Run(ctx, bakeoff.Config{
		Brief:      b,
		Scripts:    usable,
		Generators: gens,
		OutDir:     *outDir,
		Probe:      probe,
	})
	if rep.RunDir != "" {
		printSummary(rep)
	}
	return err
}

func printSummary(rep bakeoff.Report) {
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "\nVENDOR\tOK\tFAILED\tTOTAL COST\tAVG GEN TIME")
	for _, s := range rep.Summary() {
		fmt.Fprintf(tw, "%s\t%d\t%d\t$%.2f\t%.2fs\n", s.Vendor, s.OK, s.Failed, s.TotalCostUSD, s.AvgGenSeconds)
	}
	tw.Flush()
	for _, r := range rep.Rows {
		if r.Error != "" {
			fmt.Printf("  variant %d on %s failed: %s\n", r.Variant, r.Vendor, r.Error)
		}
	}
	fmt.Printf("\nVideos and scoring sheet: %s\n", filepath.Join(rep.RunDir, "scores.csv"))
}
