package cli

import (
	"context"
	"errors"
	"log/slog"
	"sync"

	"github.com/riverqueue/river"
	"github.com/spf13/cobra"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/database"
	"github.com/velrod-dev/velrod/apps/server/internal/domains"
	"github.com/velrod-dev/velrod/apps/server/internal/images"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/kube"
	"github.com/velrod-dev/velrod/apps/server/internal/metrics"
	"github.com/velrod-dev/velrod/apps/server/internal/orphans"
	"github.com/velrod-dev/velrod/apps/server/internal/precheck"
	"github.com/velrod-dev/velrod/apps/server/internal/projects"
	"github.com/velrod-dev/velrod/apps/server/internal/secrets"
	"github.com/velrod-dev/velrod/apps/server/internal/services"
	"github.com/velrod-dev/velrod/apps/server/internal/setup"
	"github.com/velrod-dev/velrod/apps/server/internal/sshkeys"
	"github.com/velrod-dev/velrod/apps/server/internal/volumes"
)

func newWorkerCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "worker",
		Short: "Run the background job worker",
		Long: "Run the background job worker. Reads the database connection from DATABASE_URL and the key " +
			"that encrypts stored secrets from " + secrets.KeyEnv + ", the same one the API uses.",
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
			pool, err := database.Connect(cmd.Context(), url, "velrod-worker")
			if err != nil {
				return err
			}
			defer pool.Close()

			keys := sshkeys.NewStore(pool, box)
			// A wrong encryption key stops the worker now, rather than failing every job; the API creates the key itself
			if _, err := keys.Signer(cmd.Context()); errors.Is(err, sshkeys.ErrNoKey) {
				slog.Info("velrod's ssh key doesn't exist yet; the api creates it when it first starts")
			} else if err != nil {
				return err
			}

			serviceStore := services.NewStore(pool, nil, box)
			workers := river.NewWorkers()
			river.AddWorker(workers, precheck.NewWorker(precheck.NewStore(pool, nil), clusters.NewStore(pool), keys))
			river.AddWorker(workers, precheck.NewRollbackWorker(precheck.NewStore(pool, nil), clusters.NewStore(pool), keys))
			river.AddWorker(workers, setup.NewWorker(setup.NewStore(pool, nil), clusters.NewStore(pool), keys))
			river.AddWorker(workers, setup.NewRollbackWorker(setup.NewStore(pool, nil), clusters.NewStore(pool), keys))
			river.AddWorker(workers, setup.NewUpgradeWorker(setup.NewStore(pool, nil), clusters.NewStore(pool), keys))
			river.AddWorker(workers, setup.NewGatewayWorker(setup.NewStore(pool, nil), clusters.NewStore(pool), keys))
			river.AddWorker(workers, setup.NewRenewalWorker(setup.NewStore(pool, nil), clusters.NewStore(pool), keys))
			river.AddWorker(workers, setup.NewCertificatesReadWorker(setup.NewStore(pool, nil), clusters.NewStore(pool), keys))
			river.AddWorker(workers, orphans.NewWorker(pool, serviceStore))
			river.AddWorker(workers, metrics.NewMaintenanceWorker(pool))
			planes := kube.NewControlPlanes(pool, keys)
			river.AddWorker(workers, setup.NewKeepWorker(setup.NewStore(pool, nil), clusters.NewStore(pool), planes))
			namespaces := projects.NewNamespaces(planes)
			volumeKeeper := volumes.NewKeeper(volumes.NewStore(pool, nil), planes)
			river.AddWorker(workers, volumes.NewDeleteWorker(volumeKeeper, clusters.NewStore(pool)))
			river.AddWorker(workers, volumes.NewLookWorker(volumeKeeper, clusters.NewStore(pool)))
			river.AddWorker(workers, projects.NewDeleteWorker(projects.NewStore(pool, nil, clusters.NewStore(pool), namespaces, volumeKeeper)))
			keeper := domains.NewKeeper(pool, clusters.NewStore(pool), planes)
			deployer := services.NewDeployer(serviceStore, clusters.NewStore(pool), namespaces, planes, images.Reader{}, keeper, volumeKeeper)
			river.AddWorker(workers, services.NewDeployWorker(deployer))
			river.AddWorker(workers, services.NewDeleteWorker(deployer))
			river.AddWorker(workers, services.NewClearWorker(deployer))
			river.AddWorker(workers, services.NewPutBackWorker(deployer))
			river.AddWorker(workers, services.NewBucketsWorker(deployer))
			client, err := jobs.NewClient(pool, workers, orphans.Periodic(), metrics.Periodic(), setup.KeepPeriodic(), setup.CertificatesPeriodic(), volumes.Periodic(), services.BucketsPeriodic())
			if err != nil {
				return err
			}
			// Ctrl+C or SIGTERM cancels the context, which stops River gracefully, the metrics collector, the watcher and the keeper
			if err := client.Start(cmd.Context()); err != nil {
				return err
			}
			var running sync.WaitGroup
			for _, run := range []func(context.Context){
				metrics.NewCollector(pool, clusters.NewStore(pool), keys).Run,
				services.NewWatcher(pool, clusters.NewStore(pool), planes).Run,
				keeper.Run,
			} {
				running.Go(func() { run(cmd.Context()) })
			}
			slog.Info("worker started")
			<-client.Stopped()
			running.Wait()
			slog.Info("worker stopped")
			return nil
		},
	}
}
