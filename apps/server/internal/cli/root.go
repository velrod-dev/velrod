// Package cli defines the velrod command and its subcommands.
package cli

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"
)

func newRootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:   "velrod",
		Short: "Velrod is a self-hosted platform for creating and managing Kubernetes clusters and running apps on them",
		// Print usage only for usage mistakes, not for runtime failures
		SilenceUsage: true,
		Version:      Version(),
	}
	root.SetVersionTemplate("velrod {{.Version}}\n")
	root.AddCommand(newAPICmd(), newWorkerCmd(), newMigrateCmd(), newUsersCmd(), newVersionCmd())
	return root
}

// Execute runs the CLI and returns the process exit code.
func Execute() int {
	// Ctrl+C or SIGTERM cancels the context so long-running commands can shut down cleanly
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := newRootCmd().ExecuteContext(ctx); err != nil {
		return 1
	}
	return 0
}
