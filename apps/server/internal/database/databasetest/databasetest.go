// Package databasetest gives tests their own throwaway Postgres database.
package databasetest

import (
	"context"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/velrod-dev/velrod/apps/server/internal/actor"
	"github.com/velrod-dev/velrod/apps/server/internal/database"
)

// New creates an empty database for the test and drops it when the test ends. The test is
// skipped unless VELROD_TEST_DATABASE_URL points at a server where that user may create databases.
func New(t *testing.T) *pgxpool.Pool {
	t.Helper()
	rawURL := os.Getenv("VELROD_TEST_DATABASE_URL")
	if rawURL == "" {
		t.Skip("set VELROD_TEST_DATABASE_URL to run against a real database")
	}

	admin, err := database.Connect(t.Context(), rawURL, "velrod-test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)

	name := "velrod_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	ident := pgx.Identifier{name}.Sanitize()
	if _, err := admin.Exec(t.Context(), "CREATE DATABASE "+ident); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// t.Context() is already cancelled when cleanups run
		if _, err := admin.Exec(context.Background(), "DROP DATABASE "+ident+" WITH (FORCE)"); err != nil {
			t.Errorf("drop test database: %v", err)
		}
	})

	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	pool, err := database.Connect(t.Context(), u.String(), "velrod-test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// NewMigrated is New with every migration applied.
func NewMigrated(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := New(t)
	db := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = db.Close() })

	m, err := database.NewMigrator(db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Up(t.Context()); err != nil {
		t.Fatalf("migrate up: %v", err)
	}
	return pool
}

// Requester adds an account named name, with a placeholder hash no password matches, and returns who a request made
// as it acts for, for the runs it starts to record.
func Requester(t *testing.T, pool *pgxpool.Pool, name string) actor.Actor {
	t.Helper()
	var id uuid.UUID
	if err := pool.QueryRow(t.Context(), `INSERT INTO users (email, name, password_hash, role)
		VALUES ($1, $2, '$argon2id$placeholder', 'operator') RETURNING id`, uuid.NewString()+"@example.com", name).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return actor.Actor{ID: uuid.NullUUID{UUID: id, Valid: true}, Name: name}
}
