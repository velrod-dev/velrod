package cli

import (
	"github.com/spf13/cobra"

	"github.com/darseen/velrod/apps/server/internal/api"
	"github.com/darseen/velrod/apps/server/internal/database"
	"github.com/darseen/velrod/apps/server/internal/machines"
)

func newAPICmd() *cobra.Command {
	var addr string

	cmd := &cobra.Command{
		Use:   "api",
		Short: "Run the HTTP API server",
		Long:  "Run the HTTP API server. Reads the database connection from DATABASE_URL.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			url, err := database.URLFromEnv()
			if err != nil {
				return err
			}
			pool, err := database.Connect(cmd.Context(), url, "velrod-api")
			if err != nil {
				return err
			}
			defer pool.Close()

			return api.Serve(cmd.Context(), addr, pool, machines.NewStore(pool))
		},
	}
	cmd.Flags().StringVar(&addr, "addr", "127.0.0.1:8080", "address to listen on")
	return cmd
}
