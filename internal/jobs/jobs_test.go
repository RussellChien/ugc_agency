package jobs_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"ugc-agency/internal/core"
	"ugc-agency/internal/dbtest"
	"ugc-agency/internal/jobs"
	"ugc-agency/internal/scriptgen"
	"ugc-agency/internal/store"
	"ugc-agency/internal/vendor"
)

var seq atomic.Int64

func unique(p string) string { return fmt.Sprintf("%s-%d", p, seq.Add(1)) }

// fakeVendor writes a small file, reports cost, and estimates est per video.
type fakeVendor struct {
	cost, est float64
	fail      bool
}

func (f fakeVendor) Name() string                       { return "fake" }
func (f fakeVendor) EstimateUSD(vendor.Request) float64 { return f.est }
func (f fakeVendor) Generate(_ context.Context, r vendor.Request) (vendor.Result, error) {
	if f.fail {
		return vendor.Result{}, errors.New("vendor down")
	}
	if err := os.MkdirAll(filepath.Dir(r.OutPath), 0o755); err != nil {
		return vendor.Result{}, err
	}
	return vendor.Result{Model: "fake-1", CostUSD: f.cost}, os.WriteFile(r.OutPath, []byte(r.Script.Hook), 0o644)
}

func factory(v fakeVendor) jobs.VendorFactory {
	return func(_ context.Context, name string, _ vendor.Settings) (vendor.Generator, error) {
		if name != "fake" {
			return nil, fmt.Errorf("vendor %s is not set up", name)
		}
		return v, nil
	}
}

type env struct {
	store  *store.Store
	client *river.Client[pgx.Tx]
	events <-chan *river.Event
	out    string
}

// start runs a real River client on the test database.
func start(t *testing.T, writer scriptgen.Writer, v fakeVendor) env {
	t.Helper()
	return startWith(t, writer, factory(v))
}

// startWith runs a real River client whose workers use vf.
func startWith(t *testing.T, writer scriptgen.Writer, vf jobs.VendorFactory) env {
	t.Helper()
	pool := dbtest.Pool(t, "jobs")
	s := store.New(pool)
	out := t.TempDir()
	client, err := jobs.NewClient(pool, jobs.Config{Store: s, Writer: writer, Source: "template", Vendors: vf, OutDir: out})
	if err != nil {
		t.Fatal(err)
	}
	events, cancel := client.Subscribe(river.EventKindJobCompleted, river.EventKindJobFailed, river.EventKindJobCancelled)
	ctx := context.Background()
	if err := client.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		stopCtx, done := context.WithTimeout(ctx, 10*time.Second)
		defer done()
		client.Stop(stopCtx)
	})
	return env{store: s, client: client, events: events, out: out}
}

// wait collects n finished-job events.
func (e env) wait(t *testing.T, n int) []*river.Event {
	t.Helper()
	var got []*river.Event
	timeout := time.After(20 * time.Second)
	for len(got) < n {
		select {
		case ev := <-e.events:
			got = append(got, ev)
		case <-timeout:
			t.Fatalf("timed out waiting for %d jobs, got %d", n, len(got))
		}
	}
	return got
}

func makeBrief(t *testing.T, s *store.Store, variants int, maxUSD float64) store.Brief {
	t.Helper()
	ctx := context.Background()
	c, err := s.CreateCreator(ctx, store.CreatorInput{Name: unique("Nova"), Niche: "Smart home", Active: true})
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.CreateBrief(ctx, store.BriefInput{
		ClientName: unique("Example Home"), CreatorID: c.ID, Product: "Smart Plug Mini",
		Claims:   []core.Claim{{ID: "c1", Text: "works with the app on iPhone and Android"}, {ID: "c2", Text: "set schedules and timers"}},
		Variants: variants, Seconds: 30, AspectRatio: "9:16", MaxUSD: maxUSD,
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestWriteScripts(t *testing.T) {
	ctx := context.Background()
	e := start(t, scriptgen.Template{}, fakeVendor{})
	b := makeBrief(t, e.store, 3, 0)
	if _, err := jobs.EnqueueWriteScripts(ctx, e.client, b.ID); err != nil {
		t.Fatal(err)
	}
	if ev := e.wait(t, 1)[0]; ev.Kind != river.EventKindJobCompleted {
		t.Fatalf("job ended %s: %v", ev.Kind, ev.Job.Errors)
	}
	scripts, err := e.store.ListScripts(ctx, b.ID)
	if err != nil || len(scripts) != 3 {
		t.Fatalf("scripts = %+v, %v", scripts, err)
	}
	for _, s := range scripts {
		if !s.Usable() || s.Source != "template" {
			t.Errorf("script %d: %+v", s.ID, s)
		}
	}
}

// badWriter writes one compliant and one first-person script.
type badWriter struct{}

func (badWriter) Write(context.Context, core.Brief) ([]core.Script, error) {
	return []core.Script{
		{Hook: "Schedules made easy", Body: "Set schedules and timers.", ClaimIDs: []string{"c2"}},
		{Hook: "I tried it", Body: "It changed my life.", ClaimIDs: []string{"c1"}},
	}, nil
}

func TestWriteScriptsStoresRuleProblems(t *testing.T) {
	ctx := context.Background()
	e := start(t, badWriter{}, fakeVendor{})
	b := makeBrief(t, e.store, 2, 0)
	jobs.EnqueueWriteScripts(ctx, e.client, b.ID)
	e.wait(t, 1)
	scripts, _ := e.store.ListScripts(ctx, b.ID)
	if len(scripts) != 2 || !scripts[0].Usable() || scripts[1].Usable() {
		t.Fatalf("scripts = %+v", scripts)
	}
}

func TestMakeVideosWithinCap(t *testing.T) {
	ctx := context.Background()
	// Each video costs $0.40 and is estimated at $0.50; the cap is $1.00,
	// so of 3 usable scripts, 2 videos are made and 1 is skipped.
	v := fakeVendor{cost: 0.4, est: 0.5}
	e := start(t, scriptgen.Template{}, v)
	b := makeBrief(t, e.store, 3, 1)
	jobs.EnqueueWriteScripts(ctx, e.client, b.ID)
	e.wait(t, 1)

	n, _, err := jobs.EnqueueVideos(ctx, e.store, e.client, factory(v), b.ID, "fake")
	if err != nil || n != 3 {
		t.Fatalf("queued %d, %v", n, err)
	}
	e.wait(t, 3)

	videos, err := e.store.ListVideos(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	var done, skipped int
	for _, vid := range videos {
		switch vid.Status {
		case "done":
			done++
			if vid.CostUSD != 0.4 || vid.EstimateUSD != 0.5 || vid.Model != "fake-1" {
				t.Errorf("done video = %+v", vid)
			}
			if _, err := os.Stat(filepath.Join(e.out, filepath.FromSlash(vid.FilePath))); err != nil {
				t.Errorf("video file missing: %v", err)
			}
		case "skipped":
			skipped++
			if !strings.Contains(vid.Error, "cap") {
				t.Errorf("skip reason = %q", vid.Error)
			}
		default:
			t.Errorf("unexpected video %+v", vid)
		}
	}
	if done != 2 || skipped != 1 {
		t.Fatalf("done=%d skipped=%d, want 2 and 1", done, skipped)
	}
	if spend, _ := e.store.BriefSpendUSD(ctx, b.ID); spend != 1 {
		t.Errorf("spend = %v, want 1.00", spend)
	}
}

func TestFailedVideoIsRecordedAndNotRetried(t *testing.T) {
	ctx := context.Background()
	v := fakeVendor{est: 0.5, fail: true}
	e := start(t, scriptgen.Template{}, v)
	b := makeBrief(t, e.store, 1, 0)
	jobs.EnqueueWriteScripts(ctx, e.client, b.ID)
	e.wait(t, 1)
	if _, _, err := jobs.EnqueueVideos(ctx, e.store, e.client, factory(v), b.ID, "fake"); err != nil {
		t.Fatal(err)
	}
	ev := e.wait(t, 1)[0]
	if ev.Kind != river.EventKindJobFailed || ev.Job.Attempt != 1 || ev.Job.MaxAttempts != 1 {
		t.Fatalf("event = %s attempt %d/%d", ev.Kind, ev.Job.Attempt, ev.Job.MaxAttempts)
	}
	videos, _ := e.store.ListVideos(ctx, b.ID)
	if len(videos) != 1 || videos[0].Status != "failed" || videos[0].Error != "vendor down" {
		t.Fatalf("videos = %+v", videos)
	}
}

func TestEnqueueVideosRefusesUnsetVendor(t *testing.T) {
	ctx := context.Background()
	e := start(t, scriptgen.Template{}, fakeVendor{})
	b := makeBrief(t, e.store, 1, 0)
	jobs.EnqueueWriteScripts(ctx, e.client, b.ID)
	e.wait(t, 1)
	if _, _, err := jobs.EnqueueVideos(ctx, e.store, e.client, factory(fakeVendor{}), b.ID, "heygen"); err == nil || !strings.Contains(err.Error(), "not set up") {
		t.Fatalf("err = %v", err)
	}
	if videos, _ := e.store.ListVideos(ctx, b.ID); len(videos) != 0 {
		t.Errorf("videos queued for an unset vendor: %+v", videos)
	}
}
