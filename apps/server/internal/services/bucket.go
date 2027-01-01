package services

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/garage"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/kube"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
)

var (
	// ErrNotBucket means the service isn't a bucket Velrod made, so it has no keys to give out or change.
	ErrNotBucket = errors.New("the service isn't a bucket")
	// ErrBucketVariables means the service is a bucket, whose variables are how it's reached, so only Velrod changes them.
	ErrBucketVariables = errors.New("a bucket's variables are Velrod's to change")
)

// checkBucketName returns a *validation.Error for a hostname the S3 API doesn't take as a bucket's name too, which Garage
// wouldn't start with. Hostnames keep to the rest of its rules already.
func checkBucketName(hostname string) error {
	var errs validation.Errors
	const shortest, reserved = 3, "-s3alias"
	switch {
	case len(hostname) < shortest:
		errs.Add("name", fmt.Sprintf("needs at least %d letters or digits, as buckets' names do", shortest))
	case strings.HasSuffix(hostname, reserved):
		errs.Add("name", fmt.Sprintf("can't end in %s, which no bucket's name can", strings.TrimPrefix(reserved, "-")))
	}
	return errs.Err()
}

// BucketUsage is what Velrod last read of a bucket.
type BucketUsage struct {
	Objects, Bytes int64
	ReadAt         time.Time
	// OldKeys are the IDs of the keys it still takes that neither what's live nor the draft has, and OldKeyUsers the
	// project's services that run with one
	OldKeys     []string
	OldKeyUsers []uuid.UUID
	// keys are the IDs of all it takes
	keys []string
}

// bucketUsage is what Velrod last read of the services that are buckets, by service.
func bucketUsage(ctx context.Context, q querier, ids []uuid.UUID) (map[uuid.UUID]*BucketUsage, error) {
	rows, _ := q.Query(ctx, `SELECT service_id, objects, bytes, keys, read_at FROM bucket_usage WHERE service_id = ANY($1)`, ids)
	out := map[uuid.UUID]*BucketUsage{}
	var id uuid.UUID
	var u BucketUsage
	_, err := pgx.ForEachRow(rows, []any{&id, &u.Objects, &u.Bytes, &u.keys, &u.ReadAt}, func() error {
		read := u
		out[id] = &read
		return nil
	})
	return out, err
}

// findOldKeys sets which of the keys a bucket takes are neither its draft's nor its live release's, whose variables these are.
// It finds none while a release is on its way, as its keys may be either's.
func (s *Service) findOldKeys(draft, live map[string]string) {
	if b := s.Settings.Bucket(); b != nil && s.Bucket != nil && !s.deploying() {
		s.Bucket.OldKeys = without(s.Bucket.keys, draft[b.KeyID], live[b.KeyID])
	}
}

// findOldKeyUsers sets which services of its project run with an old key, of each bucket that takes any. It reads what runs
// in those projects once, however many buckets they have.
func (s *Store) findOldKeyUsers(ctx context.Context, q querier, drafts []draft) error {
	var environments []uuid.UUID
	for _, d := range drafts {
		if d.Bucket != nil && len(d.Bucket.OldKeys) > 0 {
			environments = append(environments, d.Environment.ID)
		}
	}
	if len(environments) == 0 {
		return nil
	}
	rows, _ := q.Query(ctx, `SELECT r.id, r.service_id, r.environment_id FROM releases r JOIN services s ON s.id = r.service_id
		WHERE r.environment_id = ANY($1) AND r.status = 'live' AND NOT s.deleting ORDER BY r.service_id`, environments)
	type running struct{ Release, Service, Environment uuid.UUID }
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[running])
	if err != nil {
		return err
	}
	ids := make([]uuid.UUID, len(list))
	for i, r := range list {
		ids[i] = r.Release
	}
	kept, err := s.releaseSecrets(ctx, q, ids)
	if err != nil {
		return err
	}
	for _, d := range drafts {
		if d.Bucket == nil {
			continue
		}
		for _, r := range list {
			if r.Environment == d.Environment.ID && takesAny(kept[r.Release].variables, d.Bucket.OldKeys) {
				d.Bucket.OldKeyUsers = append(d.Bucket.OldKeyUsers, r.Service)
			}
		}
	}
	return nil
}

// takesAny is whether a variable has one of the keys in its value, which finds one that was pasted in, or taken through
// another service, as well.
func takesAny(vars map[string]string, keys []string) bool {
	for _, v := range vars {
		if slices.ContainsFunc(keys, func(id string) bool { return strings.Contains(v, id) }) {
			return true
		}
	}
	return false
}

func without(list []string, these ...string) []string {
	return slices.DeleteFunc(slices.Clone(list), func(s string) bool { return slices.Contains(these, s) })
}

// BucketConnection is how to connect to a bucket.
type BucketConnection struct {
	Bucket, Endpoint, Region, KeyID, Secret string
	// PublicEndpoint is the one outside the project, empty while it has no domain
	PublicEndpoint string
}

// BucketConnection returns how to connect to the bucket, as its live release has it, or its draft until it has one.
// ErrNotFound is an unknown service, and ErrNotBucket one that isn't a bucket Velrod made.
func (s *Store) BucketConnection(ctx context.Context, id uuid.UUID) (BucketConnection, error) {
	svc, err := s.Get(ctx, id)
	if err != nil {
		return BucketConnection{}, err
	}
	b := svc.Settings.Bucket()
	if b == nil {
		return BucketConnection{}, ErrNotBucket
	}
	vars, err := s.runningVariables(ctx, svc)
	if err != nil {
		return BucketConnection{}, err
	}
	c := BucketConnection{Bucket: vars[b.Name], Endpoint: vars[b.Endpoint], Region: vars[b.Region], KeyID: vars[b.KeyID], Secret: vars[b.Secret]}
	if len(svc.Domains) > 0 {
		c.PublicEndpoint = publicEndpoint(svc.Domains[0].Hostname)
	}
	return c, nil
}

// publicEndpoint is a bucket's endpoint at the domain, which always has a certificate.
func publicEndpoint(domain string) string { return "https://" + domain }

// RotateKey gives the bucket's draft a new key, and returns the bucket. The one before works until it's revoked, so what
// refers to it can follow in its own time. ErrNotFound is an unknown service, ErrDeleting one being deleted, and ErrNotBucket
// one that isn't a bucket Velrod made.
func (s *Store) RotateKey(ctx context.Context, id uuid.UUID) (Service, error) {
	if _, err := s.changeVariables(ctx, id, func(settings Settings, current map[string]string, _ *validation.Errors) (map[string]string, error) {
		if settings.Bucket() == nil {
			return nil, ErrNotBucket
		}
		next := maps.Clone(current)
		maps.Copy(next, settings.made().NewKeys())
		return next, nil
	}); err != nil {
		return Service{}, err
	}
	return s.Get(ctx, id)
}

// saveBucketUsage stores what was read of the bucket from the time at on, unless it's gone by now, or something read later
// was stored first, as when its old keys were revoked meanwhile.
func saveBucketUsage(ctx context.Context, db execer, svc Service, read garage.Bucket, at time.Time) error {
	_, err := db.Exec(ctx, `INSERT INTO bucket_usage (service_id, environment_id, objects, bytes, keys, read_at)
		SELECT $1, $2, $3, $4, $5, $6 WHERE EXISTS (SELECT 1 FROM services WHERE id = $1)
		ON CONFLICT (service_id, environment_id) DO UPDATE SET objects = excluded.objects, bytes = excluded.bytes, keys = excluded.keys, read_at = excluded.read_at
		WHERE bucket_usage.read_at <= excluded.read_at`,
		svc.ID, svc.Environment.ID, read.Objects, read.Bytes, read.Keys, at)
	return err
}

// inReplica runs commands in the bucket's one replica, over the connection.
func inReplica(conn *kube.Conn, svc Service) garage.Run {
	return func(ctx context.Context, command []string, input []byte) ([]byte, []byte, error) {
		var out, errs bytes.Buffer
		err := conn.Exec(ctx, svc.Environment.Namespace, svc.Hostname+"-0", svc.Hostname, command, bytes.NewReader(input), &out, &errs)
		return out.Bytes(), errs.Bytes(), err
	}
}

// RevokeOldKeys has the bucket take its current key alone, and returns it. Its old ones, which what still uses them fails
// with, never work again. It can't act when operate can't, or while the bucket is stopped, which is ErrStopped, and
// ErrNotBucket is a service that isn't a bucket Velrod made.
func (d *Deployer) RevokeOldKeys(ctx context.Context, id uuid.UUID) (Service, error) {
	return d.operate(ctx, id, func(svc Service) error {
		switch {
		case svc.Settings.Bucket() == nil:
			return ErrNotBucket
		case svc.idle():
			return ErrStopped
		}
		return nil
	}, func(ctx context.Context, conn *kube.Conn, tx pgx.Tx, svc Service) (bool, Event, error) {
		run, at := d.inReplica(conn, svc), d.now()
		read, err := garage.Read(ctx, run, svc.Hostname)
		if err == nil {
			err = saveBucketUsage(ctx, tx, svc, read, at)
		}
		if err == nil {
			// With the old ones among those it takes now
			svc, err = d.store.get(ctx, tx, id)
		}
		if err != nil {
			return false, Event{}, err
		}
		old := svc.Bucket.OldKeys
		for _, key := range old {
			if err := garage.DeleteKey(ctx, run, key); err != nil {
				return false, Event{}, err
			}
		}
		read.Keys = without(read.Keys, old...)
		return false, Event{Kind: EventKeysRevoked, Message: fmt.Sprintf("Revoked %s.", prose.Plural(len(old), "old key", "old keys"))},
			saveBucketUsage(ctx, tx, svc, read, d.now())
	})
}

const (
	// bucketsEvery is how often Velrod reads what buckets hold, bucketsTimeout bounds reading a cluster's, logging in
	// included, and bucketTimeout reading one
	bucketsEvery   = 5 * time.Minute
	bucketsTimeout = 2 * time.Minute
	bucketTimeout  = 30 * time.Second
)

// lookAtBuckets reads what the cluster's buckets hold, all of them running there. What it can't read keeps what it last read.
func (d *Deployer) lookAtBuckets(ctx context.Context, cl clusters.Cluster, buckets []Service) error {
	conn, err := d.connect.Connect(ctx, cl, kube.Deployer)
	if err != nil {
		return err
	}
	defer conn.Close()
	// All at once, so one that doesn't answer holds up none of the others
	var each jobs.Group
	for _, svc := range buckets {
		each.Go(func() {
			if err := d.lookAtBucket(ctx, conn, svc); err != nil {
				slog.Debug("couldn't read what a bucket holds", "service", svc.ID, "err", err)
			}
		})
	}
	return each.Wait()
}

func (d *Deployer) lookAtBucket(ctx context.Context, conn *kube.Conn, svc Service) error {
	ctx, cancel := context.WithTimeout(ctx, bucketTimeout)
	defer cancel()
	at := d.now()
	read, err := garage.Read(ctx, d.inReplica(conn, svc), svc.Hostname)
	if err != nil {
		return err
	}
	return saveBucketUsage(ctx, d.store.pool, svc, read, at)
}

// LookAtBucketsArgs is the periodic job that reads what every running bucket holds.
type LookAtBucketsArgs struct{}

func (LookAtBucketsArgs) Kind() string { return "look_at_buckets" }

// InsertOpts tries once, since the next comes soon.
func (LookAtBucketsArgs) InsertOpts() river.InsertOpts { return river.InsertOpts{MaxAttempts: 1} }

// BucketsPeriodic reads what buckets hold every few minutes, and when the worker starts.
func BucketsPeriodic() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(bucketsEvery), func() (river.JobArgs, *river.InsertOpts) { return LookAtBucketsArgs{}, nil },
		&river.PeriodicJobOpts{ID: LookAtBucketsArgs{}.Kind(), RunOnStart: true})
}

// BucketsWorker reads what buckets hold.
type BucketsWorker struct {
	river.WorkerDefaults[LookAtBucketsArgs]
	deployer *Deployer
}

// NewBucketsWorker returns a BucketsWorker that reads buckets as d does.
func NewBucketsWorker(d *Deployer) *BucketsWorker { return &BucketsWorker{deployer: d} }

func (w *BucketsWorker) Timeout(*river.Job[LookAtBucketsArgs]) time.Duration {
	return bucketsTimeout + time.Minute
}

func (w *BucketsWorker) Work(ctx context.Context, _ *river.Job[LookAtBucketsArgs]) (err error) {
	defer jobs.Recover(&err)
	list, err := w.deployer.store.All(ctx)
	if err != nil {
		return err
	}
	on := map[uuid.UUID][]Service{}
	for _, svc := range list {
		// One with a replica to ask, and no deploy on its way, which has it read once that's over
		if svc.Settings.Bucket() != nil && !svc.Deleting && svc.Live != nil && !svc.deploying() && !svc.idle() {
			on[svc.Environment.ClusterID] = append(on[svc.Environment.ClusterID], svc)
		}
	}
	// All at once, so a cluster that's away holds up none of the others
	var each jobs.Group
	for id, buckets := range on {
		each.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, bucketsTimeout)
			defer cancel()
			cl, err := w.deployer.clusterOf(ctx, buckets[0].Environment)
			if err == nil {
				err = w.deployer.lookAtBuckets(ctx, cl, buckets)
			}
			if err != nil {
				slog.Debug("couldn't read what a cluster's buckets hold", "cluster", id, "err", err)
			}
		})
	}
	return each.Wait()
}
