// Command bakeoff runs one brief's scripts through several video vendors and
// writes a scoring sheet, so vendors can be compared on the same input.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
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
	"ugc-agency/internal/voice"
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
	settingsPath := flag.String("settings", "vendors.json", "vendor settings file (avatar, voice and face image choices; no keys)")
	dryRun := flag.Bool("dry-run", false, "list the videos the run would make and their estimated cost, without calling any vendor")
	maxUSD := flag.Float64("max-usd", 0, "skip any video whose estimated cost would take this run's spend past this many dollars (0 = no cap)")
	list := flag.String("list", "", "list what a vendor offers instead of running: elevenlabs (voices)")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	if *list != "" {
		return listOptions(ctx, *list)
	}
	settingsGiven := false
	flag.Visit(func(f *flag.Flag) { settingsGiven = settingsGiven || f.Name == "settings" })
	settings, err := loadSettings(*settingsPath, settingsGiven)
	if err != nil {
		return err
	}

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
		g, err := vendor.New(ctx, strings.TrimSpace(name), settings)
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

	cfg := bakeoff.Config{
		Brief:      b,
		Scripts:    usable,
		Generators: gens,
		OutDir:     *outDir,
		Probe:      probe,
		MaxUSD:     *maxUSD,
	}
	jobs := bakeoff.Plan(cfg)
	if *dryRun {
		printPlan(jobs, *maxUSD)
		return nil
	}
	fmt.Printf("Generating %d script(s) x %d vendor(s), estimated $%.2f...\n", len(usable), len(gens), bakeoff.TotalUSD(jobs))
	rep, err := bakeoff.Run(ctx, cfg)
	if rep.RunDir != "" {
		printSummary(rep)
	}
	return err
}

func printSummary(rep bakeoff.Report) {
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "\nVENDOR\tOK\tFAILED\tSKIPPED\tTOTAL COST\tAVG GEN TIME")
	for _, s := range rep.Summary() {
		fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t$%.2f\t%.2fs\n", s.Vendor, s.OK, s.Failed, s.Skipped, s.TotalCostUSD, s.AvgGenSeconds)
	}
	tw.Flush()
	for _, r := range rep.Rows {
		switch {
		case r.Skipped:
			fmt.Printf("  variant %d on %s %s\n", r.Variant, r.Vendor, r.Error)
		case r.Error != "":
			fmt.Printf("  variant %d on %s failed: %s\n", r.Variant, r.Vendor, r.Error)
		}
	}
	fmt.Printf("\nVideos and scoring sheet: %s\n", filepath.Join(rep.RunDir, "scores.csv"))
}

func printPlan(jobs []bakeoff.Job, maxUSD float64) {
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "Dry run: no vendor is called.\n\nVARIANT\tVENDOR\tEST. COST\tHOOK")
	for _, j := range jobs {
		fmt.Fprintf(tw, "%d\t%s\t$%.2f\t%s\n", j.Variant, j.Generator.Name(), j.EstimateUSD, j.Script.Hook)
	}
	tw.Flush()
	fmt.Printf("\n%d video(s), estimated total $%.2f", len(jobs), bakeoff.TotalUSD(jobs))
	if maxUSD > 0 {
		fmt.Printf(" (cap $%.2f)", maxUSD)
	}
	fmt.Println()
}

func listOptions(ctx context.Context, what string) error {
	switch what {
	case "elevenlabs":
		key := os.Getenv("ELEVENLABS_API_KEY")
		if key == "" {
			return errors.New("set the ELEVENLABS_API_KEY environment variable first")
		}
		voices, err := voice.ElevenLabs{APIKey: key}.Voices(ctx, "premade")
		if err != nil {
			return err
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "VOICE ID\tNAME\tCATEGORY")
		for _, v := range voices {
			fmt.Fprintf(tw, "%s\t%s\t%s\n", v.ID, v.Name, v.Category)
		}
		return tw.Flush()
	default:
		return fmt.Errorf("-list supports: elevenlabs (not %q)", what)
	}
}

// loadSettings reads the vendor settings file. When the default file is
// missing it returns empty settings, so runs that use only the mock vendors
// work from any folder; a vendor that needs settings then says what is
// missing. A file named with -settings must exist.
func loadSettings(path string, given bool) (vendor.Settings, error) {
	s, err := vendor.LoadSettings(path)
	if err != nil && !given && errors.Is(err, fs.ErrNotExist) {
		return vendor.Settings{}, nil
	}
	return s, err
}
