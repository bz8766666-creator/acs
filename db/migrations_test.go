package db

import (
	"context"
	"strings"
	"testing"
)

func TestLoadMigrationsSortedAndValid(t *testing.T) {
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if len(migrations) == 0 {
		t.Fatal("no migrations")
	}
	if migrations[0].Version != "0001_baseline" {
		t.Fatalf("first migration = %s, want 0001_baseline", migrations[0].Version)
	}
	last := ""
	for _, m := range migrations {
		if m.Version <= last {
			t.Fatalf("migrations are not strictly sorted: %s after %s", m.Version, last)
		}
		last = m.Version
		if len(m.Checksum) != 64 {
			t.Fatalf("migration %s checksum = %q", m.Version, m.Checksum)
		}
		if strings.TrimSpace(m.SQL) == "" {
			t.Fatalf("migration %s is empty", m.Version)
		}
	}
}

func TestPlanMigrationsDryRunAndIdempotentOpen(t *testing.T) {
	dsn := testDSN(t)
	d, err := Open(dsn)
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	defer d.Close()

	migrations, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	var count int
	if err := d.QueryRow(`SELECT count(*) FROM schema_migrations`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != len(migrations) {
		t.Fatalf("schema_migrations rows = %d, want %d", count, len(migrations))
	}

	plan, err := PlanMigrations(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan) != len(migrations) {
		t.Fatalf("plan entries = %d, want %d", len(plan), len(migrations))
	}
	for _, p := range plan {
		if !p.Applied || !p.ChecksumMatch {
			t.Fatalf("migration %s not applied/matched after Open: %+v", p.Version, p)
		}
	}

	// Opening again must not re-run migrations or duplicate records.
	d2, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer d2.Close()
	if err := d2.QueryRow(`SELECT count(*) FROM schema_migrations`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != len(migrations) {
		t.Fatalf("after reopen schema_migrations rows = %d, want %d", count, len(migrations))
	}
}
