package database

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

func TestURLFromEnvRequiresValue(t *testing.T) {
	t.Setenv("DATABASE_URL", "")
	if _, err := URLFromEnv(); err == nil {
		t.Fatal("expected an error when DATABASE_URL is empty")
	}
}

func TestConnectRejectsInvalidURL(t *testing.T) {
	_, err := Connect(t.Context(), "postgres://user:hunter2@localhost:notaport/db", "velrod-test")
	if err == nil {
		t.Fatal("expected an error for an invalid URL")
	}
	if strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("error leaks the password: %v", err)
	}
}

func TestConnectFailsFastWhenUnreachable(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	// Port 1 on loopback refuses connections immediately
	_, err := Connect(ctx, "postgres://velrod:secret@127.0.0.1:1/velrod?sslmode=disable", "velrod-test")
	if err == nil {
		t.Fatal("expected an error for an unreachable database")
	}
	if strings.Contains(err.Error(), "secret") {
		t.Fatalf("error leaks the password: %v", err)
	}
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestConnectToRealDatabase(t *testing.T) {
	url := os.Getenv("VELROD_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set VELROD_TEST_DATABASE_URL to run against a real database")
	}

	pool, err := Connect(t.Context(), url, "velrod-test")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	var appName, timezone string
	err = pool.QueryRow(t.Context(), "select current_setting('application_name'), current_setting('TimeZone')").Scan(&appName, &timezone)
	if err != nil {
		t.Fatal(err)
	}
	if appName != "velrod-test" {
		t.Fatalf("application_name = %q, want %q", appName, "velrod-test")
	}
	if timezone != "UTC" {
		t.Fatalf("TimeZone = %q, want %q", timezone, "UTC")
	}

	// A time read back is in UTC, not time.Local, whatever zone the process runs in
	var at time.Time
	if err := pool.QueryRow(t.Context(), "select now()").Scan(&at); err != nil {
		t.Fatal(err)
	}
	if at.Location() != time.UTC {
		t.Fatalf("now() read in %v, want UTC", at.Location())
	}
}
