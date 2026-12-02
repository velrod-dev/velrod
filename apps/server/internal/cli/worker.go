package cli

import (
	"log/slog"

	"github.com/spf13/cobra"

	"github.com/darseen/velrod/apps/server/internal/database"
)

func newWorkerCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "worker",
		Short: "Run the background job worker",
		Long:  "Run the background job worker. Reads the database connection from DATABASE_URL.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			url, err := database.URLFromEnv()
			if err != nil {
				return err
			}
			pool, err := database.Connect(cmd.Context(), url, "velrod-worker")
			if err != nil {
				return err
			}
			defer pool.Close()

			// River won't start without a registered job kind, so the worker idles until the first one lands
			slog.Info("worker started")
			<-cmd.Context().Done()
			slog.Info("worker stopped")
			return nil
		},
	}
}
