package cli

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"text/tabwriter"
	"time"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/spf13/cobra"

	"github.com/velrod-dev/velrod/apps/server/internal/database"
)

func newMigrateCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "migrate",
		Short: "Apply or roll back database migrations",
		Long: "Apply or roll back the database migrations compiled into this binary. " +
			"Run \"velrod migrate up\" before starting the api and worker. Reads the database connection from DATABASE_URL.",
		Args: cobra.NoArgs,
	}
	cmd.AddCommand(
		&cobra.Command{
			Use:   "up",
			Short: "Apply all pending migrations",
			Args:  cobra.NoArgs,
			RunE:  withMigrator(migrateUp),
		},
		&cobra.Command{
			Use:   "down",
			Short: "Roll back the most recently applied migration",
			Args:  cobra.NoArgs,
			RunE:  withMigrator(migrateDown),
		},
		&cobra.Command{
			Use:   "status",
			Short: "List applied and pending migrations",
			Args:  cobra.NoArgs,
			RunE:  withMigrator(migrateStatus),
		},
	)
	return cmd
}

// withMigrator connects to the database and hands a migrator to run.
func withMigrator(run func(*cobra.Command, *goose.Provider) error) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, _ []string) error {
		url, err := database.URLFromEnv()
		if err != nil {
			return err
		}
		pool, err := database.Connect(cmd.Context(), url, "velrod-migrate")
		if err != nil {
			return err
		}
		defer pool.Close()

		// goose works on database/sql, so bridge to the pgx pool
		db := stdlib.OpenDBFromPool(pool)
		defer db.Close()

		m, err := database.NewMigrator(db)
		if err != nil {
			return err
		}
		return run(cmd, m)
	}
}

func migrateUp(cmd *cobra.Command, m *goose.Provider) error {
	results, err := m.Up(cmd.Context())
	// On failure, still report the migrations that were applied before it
	if partial, ok := errors.AsType[*goose.PartialError](err); ok {
		results = partial.Applied
	}
	for _, r := range results {
		slog.Info("migration applied", "file", r.Source.Path, "duration", r.Duration.Round(time.Millisecond))
	}
	if err != nil {
		return migrationError(err)
	}

	version, err := m.GetDBVersion(cmd.Context())
	if err != nil {
		return err
	}
	slog.Info("database is up to date", "version", version)
	return nil
}

func migrateDown(cmd *cobra.Command, m *goose.Provider) error {
	r, err := m.Down(cmd.Context())
	if errors.Is(err, goose.ErrNoNextVersion) {
		slog.Info("no migrations to roll back")
		return nil
	}
	if err != nil {
		return migrationError(err)
	}
	slog.Info("migration rolled back", "file", r.Source.Path, "duration", r.Duration.Round(time.Millisecond))
	return nil
}

// migrationError names the failing file, where goose only says "partial migration error (type:sql,version:2)".
func migrationError(err error) error {
	if partial, ok := errors.AsType[*goose.PartialError](err); ok {
		return fmt.Errorf("%s: %w", partial.Failed.Source.Path, partial.Err)
	}
	return err
}

func migrateStatus(cmd *cobra.Command, m *goose.Provider) error {
	statuses, err := m.Status(cmd.Context())
	if err != nil {
		return err
	}
	return writeStatus(cmd.OutOrStdout(), statuses)
}

func writeStatus(w io.Writer, statuses []*goose.MigrationStatus) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "MIGRATION\tSTATE\tAPPLIED AT")
	for _, s := range statuses {
		appliedAt := "-"
		if s.State == goose.StateApplied {
			// Stored in UTC because Connect pins the session timezone; show it in local time like the logs
			appliedAt = s.AppliedAt.Local().Format(time.DateTime)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\n", s.Source.Path, s.State, appliedAt)
	}
	return tw.Flush()
}
