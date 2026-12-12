package cli

import (
	"log/slog"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/velrod-dev/velrod/apps/server/internal/api"
	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/connect"
	"github.com/velrod-dev/velrod/apps/server/internal/database"
	"github.com/velrod-dev/velrod/apps/server/internal/deletion"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/precheck"
	"github.com/velrod-dev/velrod/apps/server/internal/rollback"
	"github.com/velrod-dev/velrod/apps/server/internal/secrets"
	"github.com/velrod-dev/velrod/apps/server/internal/setup"
	"github.com/velrod-dev/velrod/apps/server/internal/sshkeys"
	"github.com/velrod-dev/velrod/apps/server/internal/users"
	"github.com/velrod-dev/velrod/apps/server/internal/web"
)

// addrEnv sets the address the API listens on, as --addr does
const addrEnv = "VELROD_ADDR"

func newAPICmd() *cobra.Command {
	var addr string
	var hosts []string

	cmd := &cobra.Command{
		Use:   "api",
		Short: "Run the HTTP API server",
		Long: "Run the HTTP API server, which serves the dashboard too. Reads the database connection from DATABASE_URL, " +
			"the key that encrypts stored secrets from " + secrets.KeyEnv + ", the address to listen on from " + addrEnv +
			", and the hostnames it's reached at, beyond localhost and IP addresses, from " + api.HostsEnv + ".",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			url, err := database.URLFromEnv()
			if err != nil {
				return err
			}
			box, err := secrets.FromEnv()
			if err != nil {
				return err
			}
			pool, err := database.Connect(cmd.Context(), url, "velrod-api")
			if err != nil {
				return err
			}
			defer pool.Close()

			keys := sshkeys.NewStore(pool, box)
			key, created, err := keys.Ensure(cmd.Context())
			if err != nil {
				return err
			}
			if created {
				slog.Info("created velrod's ssh key", "fingerprint", key.Fingerprint)
			} else {
				slog.Info("ssh key ready", "fingerprint", key.Fingerprint)
			}

			firstAdmin := users.NewFirstAdmin(users.NewStore(pool))
			needed, err := firstAdmin.Needed(cmd.Context())
			if err != nil {
				return err
			}
			if needed {
				slog.Info("velrod has no admin yet: create one in the dashboard with this setup code", "code", firstAdmin.Code())
			}

			// Insert-only: the API queues jobs, and the worker runs them
			jobClient, err := jobs.NewClient(pool, nil)
			if err != nil {
				return err
			}
			dashboard := web.Files()
			if !web.Built(dashboard) {
				slog.Info("this binary was built without the dashboard, so it serves a page saying so in its place")
			}
			clusterStore, setups := clusters.NewStore(pool), setup.NewStore(pool, jobClient)
			return api.Serve(cmd.Context(), addr, api.NewHandler(api.Stores{
				DB:         pool,
				Clusters:   clusterStore,
				Nodes:      nodes.NewStore(pool),
				SSHKeys:    keys,
				Prechecks:  precheck.NewStore(pool, jobClient),
				Setups:     setups,
				Rollbacks:  rollback.NewStore(pool),
				Deletions:  deletion.NewStore(pool, jobClient),
				Connector:  connect.NewConnector(keys),
				Upgrades:   setup.NewUpgrades(setups, clusterStore, keys),
				FirstAdmin: firstAdmin,
			}, web.Handler(dashboard), hostnames(hosts)))
		},
	}
	defaultAddr := os.Getenv(addrEnv)
	if defaultAddr == "" {
		defaultAddr = "127.0.0.1:8080"
	}
	cmd.Flags().StringVar(&addr, "addr", defaultAddr, "address to listen on, which "+addrEnv+" also sets")
	cmd.Flags().StringSliceVar(&hosts, "allowed-hosts", strings.Split(os.Getenv(api.HostsEnv), ","),
		"hostnames the dashboard is reached at, beyond localhost and IP addresses, which "+api.HostsEnv+" also sets")
	return cmd
}

// hostnames writes each name as a Host header has it, lowercase and without a trailing dot, leaving out empty ones.
func hostnames(names []string) []string {
	var out []string
	for _, n := range names {
		if n = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(n)), "."); n != "" {
			out = append(out, n)
		}
	}
	return out
}
