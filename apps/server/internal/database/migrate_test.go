package database

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
)

var migrationName = regexp.MustCompile(`^\d{5}_[a-z0-9_]+\.sql$`)

func TestMigrationsAreNumberedInSequence(t *testing.T) {
	// Building the migrator only reads the embedded files; this database is never contacted
	db, err := sql.Open("pgx", "postgres://localhost:1/unused")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	m, err := NewMigrator(db)
	if err != nil {
		t.Fatal(err)
	}
	for i, s := range m.ListSources() {
		if !migrationName.MatchString(s.Path) {
			t.Errorf("%s: name must look like 00001_description.sql", s.Path)
		}
		if want := int64(i + 1); s.Version != want {
			t.Errorf("%s: version %d, want %d (no gaps or duplicates)", s.Path, s.Version, want)
		}
	}
}

// Runs only when YORE_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestMigrationsApplyAndRollBack(t *testing.T) {
	m := newIsolatedMigrator(t)
	ctx := t.Context()

	if _, err := m.Up(ctx); err != nil {
		t.Fatalf("up: %v", err)
	}
	// Every Down section must run cleanly, and the schema must then rebuild from scratch
	if _, err := m.DownTo(ctx, 0); err != nil {
		t.Fatalf("down to 0: %v", err)
	}
	if version, err := m.GetDBVersion(ctx); err != nil || version != 0 {
		t.Fatalf("version after rolling back everything = %d (err %v), want 0", version, err)
	}
	if _, err := m.Up(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if pending, err := m.HasPending(ctx); err != nil || pending {
		t.Fatalf("pending after up = %v (err %v), want false", pending, err)
	}
}

// newIsolatedMigrator runs migrations in a throwaway schema, so tests never touch real data.
func newIsolatedMigrator(t *testing.T) *goose.Provider {
	t.Helper()
	rawURL := os.Getenv("YORE_TEST_DATABASE_URL")
	if rawURL == "" {
		t.Skip("set YORE_TEST_DATABASE_URL to run against a real database")
	}

	admin, err := Connect(t.Context(), rawURL, "yore-test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)

	schema := pgx.Identifier{fmt.Sprintf("yore_test_%d", time.Now().UnixNano())}.Sanitize()
	if _, err := admin.Exec(t.Context(), "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// t.Context() is already cancelled when cleanups run
		if _, err := admin.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Errorf("drop test schema: %v", err)
		}
	})

	// Unqualified names, including goose's version table, resolve to the throwaway schema
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()

	pool, err := Connect(t.Context(), u.String(), "yore-test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	db := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = db.Close() })

	m, err := NewMigrator(db)
	if err != nil {
		t.Fatal(err)
	}
	return m
}
