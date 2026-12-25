package jobs_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"ugc-agency/internal/dbtest"
	"ugc-agency/internal/jobs"
	"ugc-agency/internal/scriptgen"
	"ugc-agency/internal/store"
	"ugc-agency/internal/vendor"
)

func TestJobTimeoutsOverrideRiverDefault(t *testing.T) {
	if got := (&jobs.MakeVideoWorker{}).Timeout(nil); got != jobs.VideoJobTimeout || got < 40*time.Minute {
		t.Errorf("video timeout = %v", got)
	}
	if got := (&jobs.WriteScriptsWorker{}).Timeout(nil); got != jobs.ScriptJobTimeout || got <= time.Minute {
		t.Errorf("script timeout = %v", got)
	}
	if jobs.StuckVideoAge <= jobs.VideoJobTimeout {
		t.Error("the stuck-video sweep must wait longer than a video job can run")
	}
}

func TestScriptJobNotQueuedTwiceWhileWaiting(t *testing.T) {
	ctx := context.Background()
	// Its own schema: the jobs it leaves waiting must not be picked up by
	// the running clients of other tests.
	pool := dbtest.Pool(t, "jobs_waiting")
	s := store.New(pool)
	// A client that is never started, so jobs stay waiting.
	client, err := jobs.NewClient(pool, jobs.Config{Store: s, Writer: scriptgen.Template{}, Source: "template", Vendors: factory(fakeVendor{}), OutDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	b := makeBrief(t, s, 2, 0)
	if q, err := jobs.EnqueueWriteScripts(ctx, client, b.ID); err != nil || !q {
		t.Fatalf("first: queued=%v err=%v", q, err)
	}
	if q, err := jobs.EnqueueWriteScripts(ctx, client, b.ID); err != nil || q {
		t.Fatalf("second while waiting: queued=%v err=%v, want not queued", q, err)
	}
	other := makeBrief(t, s, 2, 0)
	if q, _ := jobs.EnqueueWriteScripts(ctx, client, other.ID); !q {
		t.Error("another brief's script job should be queued")
	}
}

func TestScriptJobCanRunAgainAfterFinishing(t *testing.T) {
	ctx := context.Background()
	e := start(t, scriptgen.Template{}, fakeVendor{})
	b := makeBrief(t, e.store, 2, 0)
	jobs.EnqueueWriteScripts(ctx, e.client, b.ID)
	e.wait(t, 1)
	q, err := jobs.EnqueueWriteScripts(ctx, e.client, b.ID)
	if err != nil || !q {
		t.Fatalf("after finishing: queued=%v err=%v, want a new batch allowed", q, err)
	}
	e.wait(t, 1)
	if scripts, _ := e.store.ListScripts(ctx, b.ID); len(scripts) != 4 {
		t.Errorf("scripts = %d, want 4 (two batches)", len(scripts))
	}
}

func TestQueueVideosAgainSkipsMadeOnes(t *testing.T) {
	ctx := context.Background()
	v := fakeVendor{cost: 0.1, est: 0.1}
	e := start(t, scriptgen.Template{}, v)
	b := makeBrief(t, e.store, 2, 0)
	jobs.EnqueueWriteScripts(ctx, e.client, b.ID)
	e.wait(t, 1)
	if n, existing, err := jobs.EnqueueVideos(ctx, e.store, e.client, factory(v), b.ID, "fake"); err != nil || n != 2 || existing != 0 {
		t.Fatalf("first: %d queued, %d existing, %v", n, existing, err)
	}
	// Clicking again while they're queued or running queues nothing new...
	if n, existing, err := jobs.EnqueueVideos(ctx, e.store, e.client, factory(v), b.ID, "fake"); err != nil || n != 0 || existing != 2 {
		t.Fatalf("second: %d queued, %d existing, %v", n, existing, err)
	}
	e.wait(t, 2)
	// ...and neither does clicking after they're done.
	if n, existing, _ := jobs.EnqueueVideos(ctx, e.store, e.client, factory(v), b.ID, "fake"); n != 0 || existing != 2 {
		t.Fatalf("after done: %d queued, %d existing", n, existing)
	}
	if vids, _ := e.store.ListVideos(ctx, b.ID); len(vids) != 2 {
		t.Errorf("videos = %d, want 2", len(vids))
	}
}

func TestVendorFailingAtRunTimeCostsNothing(t *testing.T) {
	ctx := context.Background()
	// The workers' vendor can't be built, as if the face image was moved
	// after the videos were queued.
	broken := func(context.Context, string, vendor.Settings) (vendor.Generator, error) {
		return nil, errors.New("face image not found")
	}
	e := startWith(t, scriptgen.Template{}, broken)
	b := makeBrief(t, e.store, 1, 1)
	jobs.EnqueueWriteScripts(ctx, e.client, b.ID)
	e.wait(t, 1)
	var built atomic.Int64
	ok := func(context.Context, string, vendor.Settings) (vendor.Generator, error) {
		built.Add(1)
		return fakeVendor{est: 0.75}, nil
	}
	if n, _, err := jobs.EnqueueVideos(ctx, e.store, e.client, ok, b.ID, "fake"); err != nil || n != 1 {
		t.Fatalf("queued %d, %v", n, err)
	}
	e.wait(t, 1)
	vids, _ := e.store.ListVideos(ctx, b.ID)
	if len(vids) != 1 || vids[0].Status != "failed" || vids[0].StartedAt != nil {
		t.Fatalf("video = %+v, want failed and never started", vids)
	}
	if spend, _ := e.store.BriefSpendUSD(ctx, b.ID); spend != 0 {
		t.Errorf("spend = %v, want 0", spend)
	}
}
