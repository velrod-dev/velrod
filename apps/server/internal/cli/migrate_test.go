package cli

import (
	"strings"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
)

func TestWriteStatus(t *testing.T) {
	appliedAt := time.Date(2026, 12, 1, 15, 4, 5, 0, time.Local)
	statuses := []*goose.MigrationStatus{
		{Source: &goose.Source{Path: "00001_baseline.sql", Version: 1}, State: goose.StateApplied, AppliedAt: appliedAt},
		{Source: &goose.Source{Path: "00002_create_machines.sql", Version: 2}, State: goose.StatePending},
	}

	var out strings.Builder
	if err := writeStatus(&out, statuses); err != nil {
		t.Fatal(err)
	}

	want := "" +
		"MIGRATION                  STATE    APPLIED AT\n" +
		"00001_baseline.sql         applied  2026-12-01 15:04:05\n" +
		"00002_create_machines.sql  pending  -\n"
	if out.String() != want {
		t.Fatalf("output:\n%s\nwant:\n%s", out.String(), want)
	}
}
