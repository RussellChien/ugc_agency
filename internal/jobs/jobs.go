// Package jobs runs the slow, paid work in the background with River: writing
// scripts for a brief and making videos. Jobs are stored in Postgres, so they
// survive restarts.
package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"ugc-agency/internal/core"
	"ugc-agency/internal/scriptgen"
	"ugc-agency/internal/store"
	"ugc-agency/internal/vendor"
)

// VendorFactory builds a vendor from a creator's settings. vendor.New is the
// real one; tests pass fakes.
type VendorFactory func(ctx context.Context, name string, s vendor.Settings) (vendor.Generator, error)

// ---- Write scripts ----

// WriteScriptsArgs asks for scripts for one brief.
type WriteScriptsArgs struct {
	BriefID int64 `json:"brief_id"`
}

func (WriteScriptsArgs) Kind() string { return "write_scripts" }

// InsertOpts allows a few retries: a script request is cheap and failures
// (rate limits, timeouts) are usually temporary.
func (WriteScriptsArgs) InsertOpts() river.InsertOpts { return river.InsertOpts{MaxAttempts: 3} }

// WriteScriptsWorker writes scripts with Writer, checks each against the
// brief's rules, and stores them with any problems found.
type WriteScriptsWorker struct {
	river.WorkerDefaults[WriteScriptsArgs]
	Store  *store.Store
	Writer scriptgen.Writer
	Source string // "claude" or "template", stored on each script
}

func (w *WriteScriptsWorker) Work(ctx context.Context, job *river.Job[WriteScriptsArgs]) error {
	b, err := w.Store.GetBrief(ctx, job.Args.BriefID)
	if errors.Is(err, store.ErrNotFound) {
		return river.JobCancel(fmt.Errorf("brief %d not found", job.Args.BriefID))
	} else if err != nil {
		return err
	}
	cb := b.Core()
	scripts, err := w.Writer.Write(ctx, cb)
	if err != nil {
		return fmt.Errorf("write scripts for brief %d: %w", b.ID, err)
	}
	problems := make([][]string, len(scripts))
	for i, s := range scripts {
		problems[i] = core.CheckScript(cb, s)
	}
	_, err = w.Store.AddScripts(ctx, b.ID, w.Source, scripts, problems)
	return err
}

// ---- Make video ----

// MakeVideoArgs asks for one queued video row to be made.
type MakeVideoArgs struct {
	VideoID int64 `json:"video_id"`
}

func (MakeVideoArgs) Kind() string { return "make_video" }

// InsertOpts allows no automatic retry: a failed video may still be billed,
// so a person decides whether to try again.
func (MakeVideoArgs) InsertOpts() river.InsertOpts { return river.InsertOpts{MaxAttempts: 1} }

// MakeVideoWorker makes one video with its vendor, within the brief's cap.
type MakeVideoWorker struct {
	river.WorkerDefaults[MakeVideoArgs]
	Store   *store.Store
	Vendors VendorFactory
	OutDir  string
}

func (w *MakeVideoWorker) Work(ctx context.Context, job *river.Job[MakeVideoArgs]) error {
	v, err := w.Store.GetVideo(ctx, job.Args.VideoID)
	if errors.Is(err, store.ErrNotFound) {
		return river.JobCancel(fmt.Errorf("video %d not found", job.Args.VideoID))
	} else if err != nil {
		return err
	}
	sc, err := w.Store.GetScript(ctx, v.ScriptID)
	if err != nil {
		return err
	}
	b, err := w.Store.GetBrief(ctx, sc.BriefID)
	if err != nil {
		return err
	}
	gen, err := w.Vendors(ctx, v.Vendor, b.Creator.VendorSettings)
	if err != nil {
		// Not set up: nothing was spent, so record it and stop.
		_ = w.Store.FinishVideo(ctx, v.ID, "failed", "", 0, "", err.Error())
		return river.JobCancel(err)
	}

	started, reason, err := w.Store.StartVideo(ctx, v.ID)
	if err != nil {
		return err
	}
	if !started {
		// Either skipped by the spending cap (reason is recorded on the
		// video) or already handled by an earlier attempt. Nothing to do.
		_ = reason
		return nil
	}

	rel := filepath.Join("briefs", fmt.Sprint(b.ID), fmt.Sprintf("script%d-%s-video%d.mp4", sc.ID, v.Vendor, v.ID))
	res, genErr := gen.Generate(ctx, vendor.Request{
		Variant:     int(sc.ID),
		Script:      sc.Script,
		Creator:     b.Creator.Core(),
		Product:     b.Product,
		Seconds:     b.Seconds,
		AspectRatio: b.AspectRatio,
		OutPath:     filepath.Join(w.OutDir, rel),
	})
	// Record the outcome even if the job's context was cancelled.
	saveCtx := context.WithoutCancel(ctx)
	if genErr != nil {
		if err := w.Store.FinishVideo(saveCtx, v.ID, "failed", "", 0, "", genErr.Error()); err != nil {
			return errors.Join(genErr, err)
		}
		return genErr
	}
	return w.Store.FinishVideo(saveCtx, v.ID, "done", res.Model, res.CostUSD, filepath.ToSlash(rel), "")
}

// ---- Client and enqueueing ----

// Config is what the job runner needs.
type Config struct {
	Store   *store.Store
	Writer  scriptgen.Writer
	Source  string
	Vendors VendorFactory
	OutDir  string
	Logger  *slog.Logger
	// Workers is how many jobs run at once; default 2.
	Workers int
}

// NewClient builds a River client with both workers registered. Call Start
// to begin working jobs; a client that is never started can still enqueue.
func NewClient(pool *pgxpool.Pool, cfg Config) (*river.Client[pgx.Tx], error) {
	workers := river.NewWorkers()
	river.AddWorker(workers, &WriteScriptsWorker{Store: cfg.Store, Writer: cfg.Writer, Source: cfg.Source})
	river.AddWorker(workers, &MakeVideoWorker{Store: cfg.Store, Vendors: cfg.Vendors, OutDir: cfg.OutDir})
	n := cfg.Workers
	if n <= 0 {
		n = 2
	}
	return river.NewClient(riverpgxv5.New(pool), &river.Config{
		Queues:  map[string]river.QueueConfig{river.QueueDefault: {MaxWorkers: n}},
		Workers: workers,
		Logger:  cfg.Logger,
	})
}

// EnqueueWriteScripts queues a script-writing job for a brief.
func EnqueueWriteScripts(ctx context.Context, client *river.Client[pgx.Tx], briefID int64) error {
	_, err := client.Insert(ctx, WriteScriptsArgs{BriefID: briefID}, nil)
	return err
}

// EnqueueVideos queues one video with vendorName for every script of the
// brief that passed the rule checks. Each video row and its job are created
// in the same transaction. The vendor is built first, so a vendor that isn't
// set up fails here, before anything is queued, and its estimate is stored
// on each video for the spending cap.
func EnqueueVideos(ctx context.Context, s *store.Store, client *river.Client[pgx.Tx], vendors VendorFactory, briefID int64, vendorName string) (int, error) {
	b, err := s.GetBrief(ctx, briefID)
	if err != nil {
		return 0, err
	}
	gen, err := vendors(ctx, vendorName, b.Creator.VendorSettings)
	if err != nil {
		return 0, err
	}
	scripts, err := s.ListScripts(ctx, briefID)
	if err != nil {
		return 0, err
	}
	n := 0
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		for _, sc := range scripts {
			if !sc.Usable() {
				continue
			}
			est := vendor.EstimateUSD(gen, vendor.Request{
				Script: sc.Script, Creator: b.Creator.Core(), Product: b.Product,
				Seconds: b.Seconds, AspectRatio: b.AspectRatio,
			})
			v, err := s.CreateVideo(ctx, tx, sc.ID, vendorName, est)
			if err != nil {
				return err
			}
			if _, err := client.InsertTx(ctx, tx, MakeVideoArgs{VideoID: v.ID}, nil); err != nil {
				return err
			}
			n++
		}
		return nil
	})
	return n, err
}
