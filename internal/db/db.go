// Package db opens the Postgres connection pool and applies migrations: River's
// own job tables first, then ours (goose, SQL files in migrations/).
package db

import (
	"context"
	"embed"
	"fmt"
	"io/fs"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivermigrate"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Open connects to Postgres and checks the connection.
func Open(ctx context.Context, url string) (*pgxpool.Pool, error) {
	if url == "" {
		return nil, fmt.Errorf("no database URL: set DATABASE_URL (see docker-compose.yml)")
	}
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("parse database URL: %w", err)
	}
	return OpenConfig(ctx, cfg)
}

// OpenConfig connects with a parsed config and checks the connection.
func OpenConfig(ctx context.Context, cfg *pgxpool.Config) (*pgxpool.Pool, error) {
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("connect to database: %w", err)
	}
	return pool, nil
}

// Step is one applied (or rolled back) migration, for reporting.
type Step struct {
	Source  string // "river" or "app"
	Version int64
	Name    string
}

// MigrateUp applies every pending migration: River's, then the app's.
func MigrateUp(ctx context.Context, pool *pgxpool.Pool) ([]Step, error) {
	var steps []Step
	rm, err := rivermigrate.New(riverpgxv5.New(pool), nil)
	if err != nil {
		return nil, err
	}
	rres, err := rm.Migrate(ctx, rivermigrate.DirectionUp, nil)
	if err != nil {
		return nil, fmt.Errorf("river migrations: %w", err)
	}
	for _, v := range rres.Versions {
		steps = append(steps, Step{Source: "river", Version: int64(v.Version), Name: v.Name})
	}

	p, closeDB, err := provider(pool)
	if err != nil {
		return steps, err
	}
	defer closeDB()
	gres, err := p.Up(ctx)
	if err != nil {
		return steps, fmt.Errorf("app migrations: %w", err)
	}
	for _, r := range gres {
		steps = append(steps, Step{Source: "app", Version: r.Source.Version, Name: r.Source.Path})
	}
	return steps, nil
}

// MigrateDownAll rolls back every app migration, then River's tables. It
// deletes all data: for tests and local resets only.
func MigrateDownAll(ctx context.Context, pool *pgxpool.Pool) error {
	p, closeDB, err := provider(pool)
	if err != nil {
		return err
	}
	defer closeDB()
	if _, err := p.DownTo(ctx, 0); err != nil {
		return fmt.Errorf("app migrations down: %w", err)
	}
	rm, err := rivermigrate.New(riverpgxv5.New(pool), nil)
	if err != nil {
		return err
	}
	if _, err := rm.Migrate(ctx, rivermigrate.DirectionDown, &rivermigrate.MigrateOpts{TargetVersion: -1}); err != nil {
		return fmt.Errorf("river migrations down: %w", err)
	}
	return nil
}

func provider(pool *pgxpool.Pool) (*goose.Provider, func(), error) {
	sqlDB := stdlib.OpenDBFromPool(pool)
	fsys, err := subFS()
	if err != nil {
		sqlDB.Close()
		return nil, nil, err
	}
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, fsys)
	if err != nil {
		sqlDB.Close()
		return nil, nil, err
	}
	return p, func() { sqlDB.Close() }, nil
}

func subFS() (fs.FS, error) { return fs.Sub(migrations, "migrations") }
