package setup

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
)

const (
	// certificatesInterval is how often Velrod looks for clusters whose certificates are due a read
	certificatesInterval = time.Minute
	// certificatesTimeout bounds reading one cluster's, whose control plane may be out of reach
	certificatesTimeout = 30 * time.Second
)

// CertificatesReadArgs is the periodic job that reads when clusters' certificates expire.
type CertificatesReadArgs struct{}

func (CertificatesReadArgs) Kind() string { return "certificates-read" }

// InsertOpts tries once, since the next comes soon.
func (CertificatesReadArgs) InsertOpts() river.InsertOpts { return river.InsertOpts{MaxAttempts: 1} }

// CertificatesPeriodic reads those due every minute, and when the worker starts.
func CertificatesPeriodic() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(certificatesInterval),
		func() (river.JobArgs, *river.InsertOpts) { return CertificatesReadArgs{}, nil },
		&river.PeriodicJobOpts{ID: CertificatesReadArgs{}.Kind(), RunOnStart: true})
}

// CertificatesReadWorker reads when clusters' certificates expire, from their control planes.
type CertificatesReadWorker struct {
	river.WorkerDefaults[CertificatesReadArgs]
	access
}

// NewCertificatesReadWorker returns a CertificatesReadWorker that records what it reads in store.
func NewCertificatesReadWorker(store *Store, clusters ClusterGetter, keys SignerSource) *CertificatesReadWorker {
	return &CertificatesReadWorker{access: newAccess(store, clusters, keys)}
}

// Work reads the certificates of the clusters due, side by side.
func (w *CertificatesReadWorker) Work(ctx context.Context, _ *river.Job[CertificatesReadArgs]) error {
	due, now, err := w.store.certificatesDue(ctx)
	if err != nil {
		return err
	}
	var g jobs.Group
	for _, id := range due {
		g.Go(func() {
			if err := w.read(ctx, id, now); err != nil && ctx.Err() == nil {
				slog.Warn("couldn't read when a cluster's certificates expire", "cluster", id, "error", err)
			}
		})
	}
	return g.Wait()
}

// certificatesDue are the set-up clusters whose certificates it's time to read, and the time now: an hour after the last
// try, or five minutes after one that failed, and once a run or a rollback of the whole cluster ended since, as it may
// have renewed them or put older ones back. While one runs, they wait.
func (s *Store) certificatesDue(ctx context.Context) (due []uuid.UUID, now time.Time, err error) {
	rows, _ := s.pool.Query(ctx, `SELECT c.id, now() FROM clusters c LEFT JOIN cluster_certificates r ON r.cluster_id = c.id
		WHERE `+nodes.ClusterSetUp("c.id")+` AND NOT `+changing("c.id")+` AND (r.tried_at IS NULL
			OR r.tried_at < now() - CASE WHEN r.problem IS NULL THEN interval '1 hour' ELSE interval '5 minutes' END
			OR EXISTS (SELECT 1 FROM setup_runs e WHERE e.cluster_id = c.id AND e.node_id IS NULL AND e.finished_at > r.tried_at)
			OR EXISTS (SELECT 1 FROM rollbacks e WHERE e.cluster_id = c.id AND e.node_id IS NULL AND e.finished_at > r.tried_at))`)
	var id uuid.UUID
	_, err = pgx.ForEachRow(rows, []any{&id, &now}, func() error {
		due = append(due, id)
		return nil
	})
	return due, now, err
}

// read reads the cluster's certificates and records them, or why it couldn't. It returns an error when Velrod's own
// records or SSH key are why.
func (w *CertificatesReadWorker) read(ctx context.Context, clusterID uuid.UUID, at time.Time) error {
	c, err := w.clusters.Get(ctx, clusterID)
	if errors.Is(err, clusters.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	signer, known, err := w.credentials(ctx, c.ID)
	if err != nil {
		return err
	}
	// The cluster has one control plane, listed first
	reading, err := w.readFrom(ctx, c.Nodes[0], signer, known[c.Nodes[0].ID])
	// Stopped with the worker, which says nothing of the cluster
	if ctx.Err() != nil {
		return ctx.Err()
	}
	problem := ""
	if err != nil {
		problem = prose.Sentence(err)
	}
	return w.store.recordCertificates(ctx, c.ID, at, reading, problem)
}

// readFrom logs in to the control plane and reads its certificates.
func (w *CertificatesReadWorker) readFrom(ctx context.Context, cp nodes.Node, signer ssh.Signer, known ssh.PublicKey) (CertificateReading, error) {
	ctx, cancel := context.WithTimeout(ctx, certificatesTimeout)
	defer cancel()
	conn, err := connect(ctx, w.dial, targetOf(cp), signer, known, func(runlog.Level, string) {})
	if err != nil {
		return CertificateReading{}, err
	}
	defer conn.close()
	return conn.readCertificates(ctx)
}
