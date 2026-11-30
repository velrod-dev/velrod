package cli

import (
	"log/slog"

	"github.com/spf13/cobra"
)

func newWorkerCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "worker",
		Short: "Run the background job worker",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// Job processing arrives with the queue; until then the worker idles until stopped
			slog.Info("worker started")
			<-cmd.Context().Done()
			slog.Info("worker stopped")
			return nil
		},
	}
}
