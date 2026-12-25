package db_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"ugc-agency/internal/db"
	"ugc-agency/internal/dbtest"
)

func TestOpenNeedsURL(t *testing.T) {
	if _, err := db.Open(context.Background(), ""); err == nil {
		t.Fatal("expected an error for an empty database URL")
	}
}

func TestMigrateUpDownUp(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.EmptyPool(t, "migrations")

	steps, err := db.MigrateUp(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	var river, app int
	for _, s := range steps {
		switch s.Source {
		case "river":
			river++
		case "app":
			app++
		}
	}
	if river == 0 || app != 1 {
		t.Fatalf("first run applied %d river and %d app migrations, want >0 and 1: %+v", river, app, steps)
	}

	// A second run has nothing to do.
	again, err := db.MigrateUp(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	if len(again) != 0 {
		t.Fatalf("second run applied %d migrations, want 0: %+v", len(again), again)
	}

	for _, table := range []string{"creators", "clients", "briefs", "claims", "scripts", "videos", "approvals", "river_job"} {
		if !tableExists(t, ctx, pool, table) {
			t.Errorf("table %s missing after migrating up", table)
		}
	}

	if err := db.MigrateDownAll(ctx, pool); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"creators", "approvals", "river_job"} {
		if tableExists(t, ctx, pool, table) {
			t.Errorf("table %s still exists after migrating down", table)
		}
	}

	if _, err := db.MigrateUp(ctx, pool); err != nil {
		t.Fatalf("migrating up again after down: %v", err)
	}
	if !tableExists(t, ctx, pool, "creators") {
		t.Error("creators missing after migrating up again")
	}
}

func tableExists(t *testing.T, ctx context.Context, pool *pgxpool.Pool, name string) bool {
	t.Helper()
	var exists bool
	// to_regclass resolves the name through the pool's search_path.
	if err := pool.QueryRow(ctx, "SELECT to_regclass($1) IS NOT NULL", name).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	return exists
}
