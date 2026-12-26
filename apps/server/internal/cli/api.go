package cli

import (
	"context"
	"crypto/tls"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/velrod-dev/velrod/apps/server/internal/api"
	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/connect"
	"github.com/velrod-dev/velrod/apps/server/internal/database"
	"github.com/velrod-dev/velrod/apps/server/internal/deletion"
	"github.com/velrod-dev/velrod/apps/server/internal/domains"
	"github.com/velrod-dev/velrod/apps/server/internal/images"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/kube"
	"github.com/velrod-dev/velrod/apps/server/internal/metrics"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/precheck"
	"github.com/velrod-dev/velrod/apps/server/internal/projects"
	"github.com/velrod-dev/velrod/apps/server/internal/rollback"
	"github.com/velrod-dev/velrod/apps/server/internal/secrets"
	"github.com/velrod-dev/velrod/apps/server/internal/services"
	"github.com/velrod-dev/velrod/apps/server/internal/setup"
	"github.com/velrod-dev/velrod/apps/server/internal/sshkeys"
	"github.com/velrod-dev/velrod/apps/server/internal/tlscerts"
	"github.com/velrod-dev/velrod/apps/server/internal/users"
	"github.com/velrod-dev/velrod/apps/server/internal/volumes"
	"github.com/velrod-dev/velrod/apps/server/internal/web"
)

const (
	// addrEnv sets the address the API listens on, as --addr does
	addrEnv = "VELROD_ADDR"
	// certFileEnv and keyFileEnv name a TLS certificate and its private key for the API to serve, as --tls-cert-file and
	// --tls-key-file do
	certFileEnv = "VELROD_TLS_CERT_FILE"
	keyFileEnv  = "VELROD_TLS_KEY_FILE"
)

func newAPICmd() *cobra.Command {
	var addr, certFile, keyFile string
	var hosts []string

	cmd := &cobra.Command{
		Use:   "api",
		Short: "Run the HTTP API server",
		Long: "Run the HTTP API server, which serves the dashboard too. Reads the database connection from DATABASE_URL, " +
			"the key that encrypts stored secrets from " + secrets.KeyEnv + ", the address to listen on from " + addrEnv +
			", the hostnames it's reached at, beyond localhost and IP addresses, from " + api.HostsEnv +
			", and a TLS certificate to serve in place of Velrod's own from " + certFileEnv + " and " + keyFileEnv + ".",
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

			tlsConfig, err := serverTLS(cmd.Context(), tlscerts.NewStore(pool, box), hostnames(hosts), certFile, keyFile)
			if err != nil {
				return err
			}

			accounts := users.NewStore(pool)
			firstAdmin := users.NewFirstAdmin(accounts)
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
			planes := kube.NewControlPlanes(pool, keys)
			namespaces, serviceStore := projects.NewNamespaces(planes), services.NewStore(pool, jobClient, box)
			volumeStore := volumes.NewStore(pool, jobClient)
			volumeKeeper := volumes.NewKeeper(volumeStore, planes)
			return api.Serve(cmd.Context(), addr, api.NewHandler(api.Stores{
				DB:           pool,
				Clusters:     clusterStore,
				Nodes:        nodes.NewStore(pool),
				SSHKeys:      keys,
				Prechecks:    precheck.NewStore(pool, jobClient),
				Setups:       setups,
				Rollbacks:    rollback.NewStore(pool),
				Deletions:    deletion.NewStore(pool, jobClient),
				Connector:    connect.NewConnector(keys),
				Upgrades:     setup.NewUpgrades(setups, clusterStore, keys),
				Certificates: setup.NewCertificates(setups),
				Gateways:     setup.NewGateways(setups, clusterStore, keys),
				Domains:      domains.NewStore(pool),
				FirstAdmin:   firstAdmin,
				Sessions:     accounts,
				Credentials:  users.NewSignIn(accounts),
				Users:        accounts,
				Metrics:      metrics.NewStore(pool),
				Projects:     projects.NewStore(pool, jobClient, clusterStore, namespaces, volumeKeeper),
				Services:     serviceStore,
				Images:       images.NewCache(images.Reader{}),
				AppLogs:      services.NewTailer(clusterStore, planes),
				Operator:     services.NewDeployer(serviceStore, clusterStore, namespaces, planes, images.Reader{}, domains.NewKeeper(pool, clusterStore, planes), volumeKeeper),
				Volumes:      volumeStore,
				VolumeKeeper: volumeKeeper,
			}, web.Handler(dashboard), hostnames(hosts)), tlsConfig)
		},
	}
	defaultAddr := os.Getenv(addrEnv)
	if defaultAddr == "" {
		defaultAddr = "127.0.0.1:8443"
	}
	cmd.Flags().StringVar(&addr, "addr", defaultAddr, "address to listen on, which "+addrEnv+" also sets")
	cmd.Flags().StringVar(&certFile, "tls-cert-file", os.Getenv(certFileEnv),
		"PEM file with a TLS certificate, and any intermediates after it, to serve in place of Velrod's own, read again whenever it changes, which "+certFileEnv+" also sets")
	cmd.Flags().StringVar(&keyFile, "tls-key-file", os.Getenv(keyFileEnv),
		"PEM file with the private key of --tls-cert-file, which "+keyFileEnv+" also sets")
	cmd.Flags().StringSliceVar(&hosts, "allowed-hosts", strings.Split(os.Getenv(api.HostsEnv), ","),
		"hostnames the dashboard is reached at, beyond localhost and IP addresses, which "+api.HostsEnv+" also sets")
	return cmd
}

// serverTLS serves the certificate in certFile and keyFile when they're given, read again whenever they change, or
// else Velrod's own, for localhost and hosts.
func serverTLS(ctx context.Context, store *tlscerts.Store, hosts []string, certFile, keyFile string) (*tls.Config, error) {
	var certs tlscerts.Source
	var err error
	switch {
	case certFile != "" && keyFile != "":
		certs, err = tlscerts.LoadFiles(certFile, keyFile)
	case certFile != "" || keyFile != "":
		return nil, fmt.Errorf("set both %s and %s, or neither to serve Velrod's own certificate", certFileEnv, keyFileEnv)
	default:
		certs, err = tlscerts.NewOwn(ctx, store, hosts)
	}
	if err != nil {
		return nil, err
	}
	leaf := certs.Certificate()
	slog.Info("tls certificate ready", "expires", leaf.NotAfter.Format(time.DateOnly), "fingerprint", tlscerts.Fingerprint(leaf))
	return &tls.Config{GetCertificate: certs.GetCertificate}, nil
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
