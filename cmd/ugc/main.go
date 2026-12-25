// Command ugc runs the internal production tool.
//
//	ugc migrate            apply database migrations (River's, then the app's)
//	ugc serve [flags]      run the web tool and the background job workers
//
// The database comes from DATABASE_URL (see docker-compose.yml).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"time"

	"ugc-agency/internal/db"
	"ugc-agency/internal/jobs"
	"ugc-agency/internal/scriptgen"
	"ugc-agency/internal/store"
	"ugc-agency/internal/vendor"
	"ugc-agency/internal/web"
)

const usage = `usage:
  ugc migrate            apply database migrations
  ugc serve [flags]      run the web tool and job workers (ugc serve -h for flags)

Set DATABASE_URL first, for example:
  postgres://ugc:ugc_local_dev@localhost:5432/ugc?sslmode=disable`

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))

	switch args[0] {
	case "migrate":
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		return migrate(ctx)
	case "serve":
		return serve(logger, args[1:])
	default:
		return fmt.Errorf("unknown command %q\n%s", args[0], usage)
	}
}

func migrate(ctx context.Context) error {
	pool, err := db.Open(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		return err
	}
	defer pool.Close()
	steps, err := db.MigrateUp(ctx, pool)
	for _, s := range steps {
		fmt.Printf("applied %s migration %d (%s)\n", s.Source, s.Version, s.Name)
	}
	if err != nil {
		return err
	}
	if len(steps) == 0 {
		fmt.Println("database is up to date")
	}
	return nil
}

func serve(logger *slog.Logger, args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	addr := fs.String("addr", "127.0.0.1:8080", "address to listen on (keep it on 127.0.0.1: the tool has no login)")
	scripts := fs.String("scripts", "template", "script writer: template (free stand-in) or claude")
	model := fs.String("model", scriptgen.DefaultModel, "Claude model used with -scripts claude")
	vendors := fs.String("vendors", "mock,mock2,infinitetalk", "vendors offered on the brief page")
	outDir := fs.String("out", "runs", "folder for generated videos")
	workers := fs.Int("workers", 2, "jobs to run at once")
	assets := fs.String("assets", "assets", "folder holding creators' face images; only files in it can be uploaded to vendors")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if host, _, err := net.SplitHostPort(*addr); err != nil {
		return fmt.Errorf("-addr: %w", err)
	} else if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return fmt.Errorf("-addr %s is reachable from other computers, and the tool has no login yet; use 127.0.0.1", *addr)
	}

	var writer scriptgen.Writer
	switch *scripts {
	case "template":
		writer = scriptgen.Template{}
	case "claude":
		writer = scriptgen.NewClaude(*model)
	default:
		return fmt.Errorf("-scripts must be template or claude, not %q", *scripts)
	}
	var vendorNames []string
	for _, v := range strings.Split(*vendors, ",") {
		if v = strings.TrimSpace(v); v != "" {
			vendorNames = append(vendorNames, v)
		}
	}

	// First Ctrl-C: stop taking new work and let running jobs finish.
	ctx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stopSignals()

	pool, err := db.Open(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		return err
	}
	defer pool.Close()
	s := store.New(pool)

	// Vendors get face images only from the assets folder.
	vendorFactory := func(ctx context.Context, name string, settings vendor.Settings) (vendor.Generator, error) {
		resolved, err := vendor.ResolveAssets(*assets, settings)
		if err != nil {
			return nil, err
		}
		return vendor.New(ctx, name, resolved)
	}

	jobClient, err := jobs.NewClient(pool, jobs.Config{
		Store: s, Writer: writer, Source: *scripts, Vendors: vendorFactory,
		OutDir: *outDir, Logger: logger, Workers: *workers,
	})
	if err != nil {
		return fmt.Errorf("job runner: %w (did you run ugc migrate?)", err)
	}
	// Start with a context Ctrl-C doesn't cancel: cancelling it would stop
	// running jobs at once, abandoning videos a vendor is already billing.
	if err := jobClient.Start(context.WithoutCancel(ctx)); err != nil {
		return fmt.Errorf("start job runner: %w (did you run ugc migrate?)", err)
	}
	go jobs.SweepStuckVideos(ctx, s, 5*time.Minute, logger)

	srv, err := web.New(s, jobClient, vendorFactory, vendorNames, logger)
	if err != nil {
		return err
	}
	httpSrv := &http.Server{Addr: *addr, Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	errc := make(chan error, 1)
	go func() { errc <- httpSrv.ListenAndServe() }()
	logger.Info("serving", "url", "http://"+*addr, "scripts", *scripts, "vendors", vendorNames)

	var serveErr error
	select {
	case serveErr = <-errc:
	case <-ctx.Done():
	}
	stopSignals()
	c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	httpSrv.Shutdown(c)
	cancel()

	// Second Ctrl-C: cancel running jobs instead of waiting for them.
	logger.Info("waiting for running jobs to finish; press Ctrl-C again to cancel them")
	force, stopForce := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stopForce()
	if err := jobClient.Stop(force); err != nil {
		logger.Warn("cancelling running jobs")
		c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		jobClient.StopAndCancel(c)
	}
	logger.Info("stopped")
	if errors.Is(serveErr, http.ErrServerClosed) {
		return nil
	}
	return serveErr
}
