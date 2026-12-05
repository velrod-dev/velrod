package database_test

import (
	"database/sql"
	"regexp"
	"testing"

	"github.com/jackc/pgx/v5/stdlib"

	"github.com/velrod-dev/velrod/apps/server/internal/database"
	"github.com/velrod-dev/velrod/apps/server/internal/database/databasetest"
)

var migrationName = regexp.MustCompile(`^\d{5}_[a-z0-9_]+\.sql$`)

func TestMigrationsAreNumberedInSequence(t *testing.T) {
	// Building the migrator only reads the embedded files; this database is never contacted
	db, err := sql.Open("pgx", "postgres://localhost:1/unused")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	m, err := database.NewMigrator(db)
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

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestMigrationsApplyAndRollBack(t *testing.T) {
	db := stdlib.OpenDBFromPool(databasetest.New(t))
	t.Cleanup(func() { _ = db.Close() })
	m, err := database.NewMigrator(db)
	if err != nil {
		t.Fatal(err)
	}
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
