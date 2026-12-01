package cli

import (
	"log/slog"

	"github.com/spf13/cobra"

	"github.com/darseen/yore/apps/server/internal/database"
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
			pool, err := database.Connect(cmd.Context(), url, "yore-worker")
			if err != nil {
				return err
			}
			defer pool.Close()

			// Job processing arrives with the queue; until then the worker idles until stopped
			slog.Info("worker started")
			<-cmd.Context().Done()
			slog.Info("worker stopped")
			return nil
		},
	}
}
