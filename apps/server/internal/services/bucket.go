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
	"github.com/velrod-dev/velrod/apps/server/internal/templates"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
)

var (
	// ErrNotBucket means the service isn't a bucket Velrod made, so it has no keys to give out or change.
	ErrNotBucket = errors.New("the service isn't a bucket")
	// ErrBucketVariables means the service is a bucket, whose variables are how it's reached, so only Velrod changes them.
	ErrBucketVariables = errors.New("a bucket's variables are Velrod's to change")
)

// Bucket is how to connect to a service with the settings, nil when it isn't a bucket Velrod made.
func (s Settings) Bucket() *templates.Bucket {
	if s.Origin == nil {
		return nil
	}
	return templates.ServiceOf(s.Origin.Template, s.Origin.Service).Bucket
}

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

// findOldKeys sets the bucket's old keys, and which services run with one, none while a release of it is on its way, as its
// keys may be either's.
func (s *Store) findOldKeys(ctx context.Context, q querier, svc *Service) error {
	b, u := svc.Settings.Bucket(), svc.Bucket
	// It always takes one
	if b == nil || u == nil || len(u.keys) < 2 || svc.Live == nil || standing(svc.Live, svc.Latest) != svc.Live {
		return nil
	}
	current, err := s.currentKeys(ctx, q, *svc, b)
	if err != nil {
		return err
	}
	if u.OldKeys = without(u.keys, current); len(u.OldKeys) == 0 {
		return nil
	}
	rows, _ := q.Query(ctx, `SELECT r.id, r.service_id FROM releases r JOIN services s ON s.id = r.service_id
		WHERE r.environment_id = $1 AND r.status = 'live' AND NOT s.deleting AND s.id <> $2`, svc.Environment.ID, svc.ID)
	of := map[uuid.UUID]uuid.UUID{}
	var release, service uuid.UUID
	if _, err := pgx.ForEachRow(rows, []any{&release, &service}, func() error {
		of[release] = service
		return nil
	}); err != nil {
		return err
	}
	kept, err := s.releaseSecrets(ctx, q, slices.Collect(maps.Keys(of)))
	if err != nil {
		return err
	}
	// By their values, which finds those pasted in, or taken through another service, as well
	for release, has := range kept {
		for _, v := range has.variables {
			if slices.ContainsFunc(u.OldKeys, func(id string) bool { return strings.Contains(v, id) }) {
				u.OldKeyUsers = append(u.OldKeyUsers, of[release])
				break
			}
		}
	}
	slices.SortFunc(u.OldKeyUsers, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
	return nil
}

// currentKeys are the IDs of the keys that the bucket's live release and its draft have.
func (s *Store) currentKeys(ctx context.Context, q querier, svc Service, b *templates.Bucket) ([]string, error) {
	draft, err := s.draftVariables(ctx, q, []uuid.UUID{svc.ID})
	if err != nil {
		return nil, err
	}
	live, err := s.releaseSecrets(ctx, q, []uuid.UUID{svc.Live.ID})
	return []string{draft[svc.ID][b.KeyID], live[svc.Live.ID].variables[b.KeyID]}, err
}

func without(list, these []string) []string {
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
		maps.Copy(next, templates.ServiceOf(settings.Origin.Template, settings.Origin.Service).NewKeys())
		return next, nil
	}); err != nil {
		return Service{}, err
	}
	return s.Get(ctx, id)
}

// saveBucketUsage stores what was read of the bucket, unless it's gone by now.
func saveBucketUsage(ctx context.Context, db execer, svc Service, read garage.Bucket, keys []string, at time.Time) error {
	_, err := db.Exec(ctx, `INSERT INTO bucket_usage (service_id, environment_id, objects, bytes, keys, read_at)
		SELECT $1, $2, $3, $4, $5, $6 WHERE EXISTS (SELECT 1 FROM services WHERE id = $1)
		ON CONFLICT (service_id, environment_id) DO UPDATE SET objects = excluded.objects, bytes = excluded.bytes, keys = excluded.keys, read_at = excluded.read_at`,
		svc.ID, svc.Environment.ID, read.Objects, read.Bytes, keys, at)
	return err
}

func keyIDs(b garage.Bucket) []string {
	ids := make([]string, len(b.Keys))
	for i, k := range b.Keys {
		ids[i] = k.ID
	}
	return ids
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
		case stoppedNow(svc):
			return ErrStopped
		}
		return nil
	}, func(ctx context.Context, conn *kube.Conn, tx pgx.Tx, svc Service) (bool, Event, error) {
		run := d.inReplica(conn, svc)
		read, err := garage.Read(ctx, run, svc.Hostname)
		if err != nil {
			return false, Event{}, err
		}
		current, err := d.store.currentKeys(ctx, tx, svc, svc.Settings.Bucket())
		if err != nil {
			return false, Event{}, err
		}
		old := without(keyIDs(read), current)
		for _, key := range old {
			if err := garage.DeleteKey(ctx, run, key); err != nil {
				return false, Event{}, err
			}
		}
		return false, Event{Kind: EventKeysRevoked, Message: fmt.Sprintf("Revoked %s.", prose.Plural(len(old), "old key", "old keys"))},
			saveBucketUsage(ctx, tx, svc, read, without(keyIDs(read), old), d.now())
	})
}

// stoppedNow is whether none of the replicas of a service with a live release run on purpose.
func stoppedNow(svc Service) bool { return svc.Stopped || svc.Live.Settings.Replicas == 0 }

// runningBucket is whether the service is a bucket with a replica to ask about it, and no deploy on its way, which has it
// read once that's over.
func (s Service) runningBucket() bool {
	return s.Settings.Bucket() != nil && !s.Deleting && s.Live != nil && standing(s.Live, s.Latest) == s.Live && !stoppedNow(s)
}

// lookAtBuckets reads what the cluster's buckets hold, all of them running there.
func (d *Deployer) lookAtBuckets(ctx context.Context, cl clusters.Cluster, buckets []Service) error {
	conn, err := d.connect.Connect(ctx, cl, kube.Deployer)
	if err != nil {
		return err
	}
	defer conn.Close()
	for _, svc := range buckets {
		read, one := garage.Read(ctx, d.inReplica(conn, svc), svc.Hostname)
		if one == nil {
			one = saveBucketUsage(ctx, d.store.pool, svc, read, keyIDs(read), d.now())
		}
		if one != nil {
			err = errors.Join(err, fmt.Errorf("%s: %w", svc.ID, one))
		}
	}
	return err
}

const (
	// bucketsEvery is how often Velrod reads what buckets hold, and bucketsTimeout bounds reading those of a cluster
	bucketsEvery   = 5 * time.Minute
	bucketsTimeout = 2 * time.Minute
)

// LookArgs is the periodic job that reads what every running bucket holds.
type LookArgs struct{}

func (LookArgs) Kind() string { return "look_at_buckets" }

// InsertOpts tries once, since the next comes soon.
func (LookArgs) InsertOpts() river.InsertOpts { return river.InsertOpts{MaxAttempts: 1} }

// Periodic reads what buckets hold every few minutes, and when the worker starts.
func Periodic() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(bucketsEvery), func() (river.JobArgs, *river.InsertOpts) { return LookArgs{}, nil },
		&river.PeriodicJobOpts{ID: LookArgs{}.Kind(), RunOnStart: true})
}

// LookWorker reads what buckets hold.
type LookWorker struct {
	river.WorkerDefaults[LookArgs]
	deployer *Deployer
}

// NewLookWorker returns a LookWorker that reads buckets as d does.
func NewLookWorker(d *Deployer) *LookWorker { return &LookWorker{deployer: d} }

func (w *LookWorker) Timeout(*river.Job[LookArgs]) time.Duration { return bucketsTimeout + time.Minute }

func (w *LookWorker) Work(ctx context.Context, _ *river.Job[LookArgs]) (err error) {
	defer jobs.Recover(&err)
	list, err := w.deployer.store.All(ctx)
	if err != nil {
		return err
	}
	on := map[uuid.UUID][]Service{}
	for _, svc := range list {
		if svc.runningBucket() {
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
