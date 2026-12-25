// Package dbtest gives tests a migrated Postgres database. Each caller names
// its own schema, so test packages running in parallel never share tables.
// Tests are skipped when TEST_DATABASE_URL is not set.
package dbtest

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"ugc-agency/internal/db"
)

var (
	mu    sync.Mutex
	pools = map[string]*pgxpool.Pool{}
	valid = regexp.MustCompile(`^[a-z][a-z0-9_]{0,40}$`)
)

// Pool returns a pool whose search_path is a fresh schema named schema,
// with every migration applied. The schema is created once per test binary;
// tests in one package share it, so use distinct names in test data.
func Pool(t testing.TB, schema string) *pgxpool.Pool {
	t.Helper()
	pool, err := open(t, schema, true)
	if err != nil {
		t.Fatal(err)
	}
	return pool
}

// EmptyPool is like Pool but applies no migrations, for migration tests.
func EmptyPool(t testing.TB, schema string) *pgxpool.Pool {
	t.Helper()
	pool, err := open(t, schema, false)
	if err != nil {
		t.Fatal(err)
	}
	return pool
}

func open(t testing.TB, schema string, migrate bool) (*pgxpool.Pool, error) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set (start Postgres with docker compose up -d)")
	}
	if !valid.MatchString(schema) {
		return nil, fmt.Errorf("dbtest: bad schema name %q", schema)
	}
	schema = "test_" + schema
	mu.Lock()
	defer mu.Unlock()
	if p, ok := pools[schema]; ok {
		return p, nil
	}
	ctx := context.Background()

	admin, err := pgx.Connect(ctx, url)
	if err != nil {
		return nil, fmt.Errorf("dbtest: connect: %w", err)
	}
	defer admin.Close(ctx)
	ident := pgx.Identifier{schema}.Sanitize()
	if _, err := admin.Exec(ctx, "DROP SCHEMA IF EXISTS "+ident+" CASCADE"); err != nil {
		return nil, err
	}
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+ident); err != nil {
		return nil, err
	}

	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := db.OpenConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if migrate {
		if _, err := db.MigrateUp(ctx, pool); err != nil {
			pool.Close()
			return nil, fmt.Errorf("dbtest: migrate: %w", err)
		}
	}
	pools[schema] = pool
	return pool, nil
}
