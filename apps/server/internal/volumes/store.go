package volumes

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	corev1 "k8s.io/api/core/v1"

	"github.com/velrod-dev/velrod/apps/server/internal/actor"
	"github.com/velrod-dev/velrod/apps/server/internal/metrics"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
)

var (
	// ErrNotFound means no volume has the ID.
	ErrNotFound = errors.New("the volume doesn't exist")
	// ErrMounted means the volume's service mounts it, in its draft or in a release that's live or on its way.
	ErrMounted = errors.New("the volume's service mounts it")
	// ErrDeleting means the volume is being deleted, so it can't change.
	ErrDeleting = errors.New("the volume is being deleted")
	// ErrNoSize means the volume is a folder on a node, which has no size to change.
	ErrNoSize = errors.New("the volume has no size of its own")
)

// HeldError means the node can't leave its cluster, as these volumes are on its disk.
type HeldError struct{ Volumes []string }

func (e *HeldError) Error() string {
	return fmt.Sprintf("%s %s on the disk of a node that would leave", prose.JoinAnd(e.Volumes), prose.Agree(len(e.Volumes), "is", "are"))
}

// Store keeps volumes in Postgres.
type Store struct {
	pool *pgxpool.Pool
	jobs *river.Client[pgx.Tx]
}

// NewStore returns a Store backed by pool, which queues deletions with jobs, or without it, with the client that works the
// job it's called in.
func NewStore(pool *pgxpool.Pool, jobs *river.Client[pgx.Tx]) *Store {
	return &Store{pool: pool, jobs: jobs}
}

// reader is the pool or a transaction, to read with, and querier to change with too.
type reader interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}
type querier interface {
	reader
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// read reads the volumes the condition picks, by name.
func read(ctx context.Context, q reader, where string, args ...any) ([]Volume, error) {
	rows, _ := q.Query(ctx, `SELECT v.id, e.project_id, e.id, e.cluster_id, e.namespace, v.name, v.claim, v.service_id, v.node_id, coalesce(n.name, ''),
			coalesce(v.storage_class, ''), coalesce(v.size_gib, 0), v.made_at IS NOT NULL, v.disk, v.used, v.capacity, v.read_at,
			v.created_by, coalesce(v.created_by_name, ''), v.created_at, v.deleting, coalesce(v.problem, ''), h.filesystems
		FROM volumes v JOIN environments e ON e.id = v.environment_id LEFT JOIN nodes n ON n.id = v.node_id LEFT JOIN node_health h ON h.node_id = v.node_id
		WHERE `+where+` ORDER BY lower(v.name), v.id`, args...)
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Volume, error) {
		var v Volume
		var filesystems []metrics.Filesystem
		err := row.Scan(&v.ID, &v.ProjectID, &v.EnvironmentID, &v.ClusterID, &v.Namespace, &v.Name, &v.Claim, &v.ServiceID, &v.NodeID, &v.NodeName,
			&v.Class, &v.SizeGiB, &v.Made, &v.disk, &v.Used, &v.Capacity, &v.ReadAt,
			&v.CreatedBy.ID, &v.CreatedBy.Name, &v.CreatedAt, &v.Deleting, &v.Problem, &filesystems)
		if size, _ := disk(filesystems); size > 0 {
			v.Capacity = &size
		}
		return v, err
	})
}

// List returns every volume, by name.
func (s *Store) List(ctx context.Context) ([]Volume, error) { return read(ctx, s.pool, `true`) }

// Get returns the volume, or ErrNotFound.
func (s *Store) Get(ctx context.Context, id uuid.UUID) (Volume, error) { return get(ctx, s.pool, id) }

func get(ctx context.Context, q reader, id uuid.UUID) (Volume, error) {
	list, err := read(ctx, q, `v.id = $1`, id)
	if err == nil && len(list) == 0 {
		err = ErrNotFound
	}
	if err != nil {
		return Volume{}, err
	}
	return list[0], nil
}

// Of returns the services' volumes, by service.
func Of(ctx context.Context, q reader, services []uuid.UUID) (map[uuid.UUID][]Volume, error) {
	list, err := read(ctx, q, `v.service_id = ANY($1)`, services)
	out := map[uuid.UUID][]Volume{}
	for _, v := range list {
		out[*v.ServiceID] = append(out[*v.ServiceID], v)
	}
	return out, err
}

// Taker is the service a volume is added to, whose row is locked, after its cluster by Hold.
type Taker struct {
	ID, Environment, Cluster uuid.UUID
	Name, Hostname           string
}

// Hold holds the project's cluster in tx, for a change that adds volumes, before anything of the project's is locked:
// deleting the cluster locks it first, then what it had, so neither waits for the other.
func Hold(ctx context.Context, tx pgx.Tx, project uuid.UUID) error {
	_, err := tx.Exec(ctx, `SELECT 1 FROM clusters WHERE id IN (SELECT cluster_id FROM environments WHERE project_id = $1) FOR SHARE`, project)
	return err
}

// Has reports whether each of the volumes is the service's, and none is being deleted.
func Has(ctx context.Context, tx pgx.Tx, service uuid.UUID, ids ...uuid.UUID) (bool, error) {
	var n int
	err := tx.QueryRow(ctx, `SELECT count(*) FROM volumes WHERE id = ANY($1) AND service_id = $2 AND NOT deleting`, ids, service).Scan(&n)
	return n == len(ids), err
}

// Made reports whether a deploy made any of the service's volumes, so its data may be there.
func Made(ctx context.Context, tx pgx.Tx, service uuid.UUID) (made bool, err error) {
	err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM volumes WHERE service_id = $1 AND made_at IS NOT NULL)`, service).Scan(&made)
	return made, err
}

// Add gives the service the volume n asks for in tx, a new one or one that was kept. What's wrong with n it reports under
// prefix.
func Add(ctx context.Context, tx pgx.Tx, t Taker, n New, prefix string, errs *validation.Errors) error {
	have, err := read(ctx, tx, `v.service_id = $1`, t.ID)
	if err != nil {
		return err
	}
	if len(have) >= maxVolumes {
		errs.Add(prefix+"path", tooMany)
		return nil
	}
	// All of a service's volumes on nodes are on one, or none could run it
	var other *Volume
	for i := range have {
		if have[i].NodeID != nil {
			other = &have[i]
		}
	}
	elsewhere := func(node *uuid.UUID) bool { return other != nil && node != nil && *node != *other.NodeID }
	// While they move, one there now would be left behind, unseen by what checked that they can
	var to string
	if other != nil {
		if to, err = leaving(ctx, tx, t.ID, *other.NodeID); err != nil {
			return err
		}
	}
	if n.Kept != nil {
		v, err := get(ctx, tx, n.ID)
		switch {
		case errors.Is(err, ErrNotFound) || err == nil && (v.EnvironmentID != t.Environment || v.ServiceID != nil || v.Deleting):
			errs.Add(prefix+"volumeId", "isn't a volume the project keeps for a service to take")
			return nil
		case err != nil:
			return err
		case elsewhere(v.NodeID):
			errs.Add(prefix+"volumeId", fmt.Sprintf("is on %s, and the service's %s is on %s, so no node has both", v.NodeName, other.Name, other.NodeName))
			return nil
		case v.NodeID != nil && to != "":
			errs.Add(prefix+"volumeId", fmt.Sprintf("is on %s, which the service's volumes are leaving for %s", v.NodeName, to))
			return nil
		}
		tag, err := tx.Exec(ctx, `UPDATE volumes SET service_id = $2 WHERE id = $1 AND service_id IS NULL AND NOT deleting`, v.ID, t.ID)
		if err == nil && tag.RowsAffected() == 0 {
			errs.Add(prefix+"volumeId", "was taken or deleted meanwhile")
		}
		return err
	}
	if n.Node != nil {
		if elsewhere(n.Node) {
			errs.Add(prefix+"nodeId", fmt.Sprintf("must be %s, where the service's %s is", other.NodeName, other.Name))
			return nil
		}
		if to != "" {
			errs.Add(prefix+"nodeId", fmt.Sprintf("is one that the service's volumes are leaving for %s", to))
			return nil
		}
		staying, err := stays(ctx, tx, t.Cluster, *n.Node)
		if err != nil {
			return err
		}
		if !staying {
			errs.Add(prefix+"nodeId", "must be a node of the project's cluster that isn't being removed")
			return nil
		}
	}
	name, err := freeName(ctx, tx, t.Environment, t.Name+" data")
	if err != nil {
		return err
	}
	by := actor.From(ctx)
	_, err = tx.Exec(ctx, `INSERT INTO volumes (id, environment_id, service_id, name, claim, node_id, storage_class, size_gib, created_by, created_by_name)
		VALUES ($1, $2, $3, $4, $5, $6, NULLIF($7, ''), NULLIF($8, 0), $9, NULLIF($10, ''))`,
		n.ID, t.Environment, t.ID, name, claimFor(t.Hostname, n.ID), n.Node, n.Class, n.SizeGiB, by.ID, by.Name)
	return err
}

// freeName is name, with a number after it when a volume of the environment has it.
func freeName(ctx context.Context, tx pgx.Tx, env uuid.UUID, name string) (string, error) {
	// Adding volumes to an environment takes turns, so no two pick the same
	if _, err := tx.Exec(ctx, `SELECT 1 FROM environments WHERE id = $1 FOR NO KEY UPDATE`, env); err != nil {
		return "", err
	}
	rows, _ := tx.Query(ctx, `SELECT lower(name) FROM volumes WHERE environment_id = $1`, env)
	taken, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return "", err
	}
	free := name
	for n := 2; slices.Contains(taken, strings.ToLower(free)); n++ {
		free = fmt.Sprintf("%s %d", name, n)
	}
	return free, nil
}

// stays reports whether the node is the cluster's and isn't leaving it. In a transaction, it holds off its leaving until
// that ends, as that locks the cluster first.
func stays(ctx context.Context, q querier, cluster, node uuid.UUID) (staying bool, err error) {
	if _, err := q.Exec(ctx, `SELECT 1 FROM clusters WHERE id = $1 FOR SHARE`, cluster); err != nil {
		return false, err
	}
	// In a statement of its own, which sees what committed while the lock waited
	err = q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM nodes n WHERE n.id = $1 AND n.cluster_id = $2
		AND NOT EXISTS (SELECT 1 FROM rollbacks r WHERE r.node_id = n.id AND r.status IN ('queued', 'running')))`, node, cluster).Scan(&staying)
	return staying, err
}

// mustStay is stays of the node called name, for a volume to go on: an *Error when it doesn't.
func mustStay(ctx context.Context, q querier, cluster, node uuid.UUID, name string) error {
	staying, err := stays(ctx, q, cluster, node)
	if err == nil && !staying {
		err = &Error{fmt.Sprintf("%s is being removed from the cluster, so its data can't go there.", name)}
	}
	return err
}

// Leave returns a *HeldError when nodes that are about to leave a cluster that stays up hold volumes, whose data would go with
// them: the node sc covers, or of a whole cluster that was connected, those Velrod joined to it since. The cluster is locked
// in tx. Volumes being deleted don't count: that waits on their node, and may for good.
func Leave(ctx context.Context, tx pgx.Tx, sc scope.Scope) error {
	held, err := read(ctx, tx, `n.cluster_id = $1 AND NOT v.deleting AND (n.id = $2
		OR $2::uuid IS NULL AND NOT n.connected AND EXISTS (SELECT 1 FROM nodes WHERE cluster_id = $1 AND connected))`, sc.Args()...)
	if err != nil || len(held) == 0 {
		return err
	}
	names := make([]string, len(held))
	for i, v := range held {
		names[i] = v.Name
	}
	return &HeldError{names}
}

// OnNodes returns the volumes made on the disks of the cluster's nodes, by node.
func OnNodes(ctx context.Context, q reader, cluster uuid.UUID) (map[uuid.UUID][]Volume, error) {
	list, err := read(ctx, q, `e.cluster_id = $1 AND v.node_id IS NOT NULL AND v.made_at IS NOT NULL`, cluster)
	out := map[uuid.UUID][]Volume{}
	for _, v := range list {
		out[*v.NodeID] = append(out[*v.NodeID], v)
	}
	return out, err
}

// WentWithNode records that what the volumes on the node's disk held is gone, so the next deploy makes them anew.
func WentWithNode(ctx context.Context, q querier, node uuid.UUID) error {
	if _, err := q.Exec(ctx, `DELETE FROM volume_copies WHERE node_id = $1`, node); err != nil {
		return err
	}
	return emptied(ctx, q, `node_id = $1`, node)
}

// WentWithCluster records the same of all of the cluster's volumes, once its setup is rolled back. A connected cluster stays up,
// and they with it.
func WentWithCluster(ctx context.Context, q querier, cluster uuid.UUID) error {
	if _, err := q.Exec(ctx, `DELETE FROM volume_copies WHERE node_id IN (SELECT id FROM nodes WHERE cluster_id = $1)
		AND NOT EXISTS (SELECT 1 FROM nodes WHERE cluster_id = $1 AND connected)`, cluster); err != nil {
		return err
	}
	return emptied(ctx, q, `environment_id IN (SELECT id FROM environments WHERE cluster_id = $1)
		AND NOT EXISTS (SELECT 1 FROM nodes WHERE cluster_id = $1 AND connected)`, cluster)
}

func emptied(ctx context.Context, q querier, where string, of uuid.UUID) error {
	// With nothing left to move, the next deploy picks where they go
	_, err := q.Exec(ctx, `WITH gone AS (UPDATE volumes SET made_at = NULL, node_id = NULL, disk = NULL, used = NULL, capacity = NULL, read_at = NULL
			WHERE `+where+` RETURNING id, service_id), past AS (DELETE FROM volume_samples WHERE volume_id IN (SELECT id FROM gone))
		UPDATE service_settings SET move_to = NULL WHERE move_to IS NOT NULL AND service_id IN (SELECT service_id FROM gone)`, of)
	return err
}

// Tied returns the services that run on the cluster with volumes, as "Postgres in Shop": each has one replica, which stops as
// its node is drained, and one whose volumes are on the node's disk waits for the node to be back.
func Tied(ctx context.Context, q reader, cluster uuid.UUID) ([]string, error) {
	rows, _ := q.Query(ctx, `SELECT s.name || ' in ' || p.name FROM releases r JOIN environments e ON e.id = r.environment_id
			JOIN services s ON s.id = r.service_id JOIN projects p ON p.id = s.project_id JOIN service_settings st ON st.service_id = s.id AND st.environment_id = e.id
		WHERE e.cluster_id = $1 AND r.status = 'live' AND NOT st.stopped AND jsonb_array_length(coalesce(r.settings -> 'mounts', '[]')) > 0
		ORDER BY lower(p.name), lower(s.name)`, cluster)
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// of returns the volumes with the IDs, in their order. One that's gone or being deleted is an *Error.
func (s *Store) of(ctx context.Context, ids []uuid.UUID) ([]Volume, error) {
	list, err := read(ctx, s.pool, `v.id = ANY($1) AND NOT v.deleting`, ids)
	if err != nil {
		return nil, err
	}
	out := make([]Volume, len(ids))
	for i, id := range ids {
		for _, v := range list {
			if v.ID == id {
				out[i] = v
			}
		}
		if out[i].ID == uuid.Nil {
			return nil, &Error{"A volume it mounts was deleted, with what was in it."}
		}
	}
	return out, nil
}

// place records that the volumes go on the node, unless it's leaving the cluster, which is an *Error.
func (s *Store) place(ctx context.Context, cluster uuid.UUID, ids []uuid.UUID, node uuid.UUID, name string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := mustStay(ctx, tx, cluster, node, name); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE volumes SET node_id = $2 WHERE id = ANY($1) AND node_id IS NULL AND storage_class IS NULL`, ids, node)
		return err
	})
}

// made records that a deploy made the volumes.
func (s *Store) made(ctx context.Context, ids []uuid.UUID) error {
	_, err := s.pool.Exec(ctx, `UPDATE volumes SET made_at = now() WHERE id = ANY($1) AND made_at IS NULL`, ids)
	return err
}

// holds records what the volume holds, and could unless capacity is nil, as read at, and forgets what it held too long before.
func (s *Store) holds(ctx context.Context, id uuid.UUID, used int64, capacity *int64, at time.Time) error {
	_, err := s.pool.Exec(ctx, `WITH now AS (UPDATE volumes SET used = $2, capacity = $3, read_at = $4 WHERE id = $1 RETURNING id),
			old AS (DELETE FROM volume_samples WHERE volume_id = $1 AND at < $5)
		INSERT INTO volume_samples (volume_id, at, used) SELECT id, $4, $2 FROM now ON CONFLICT DO NOTHING`, id, used, capacity, at, at.Add(-historyKept))
	return err
}

// cameAs records the PersistentVolume the volume's disk came as.
func (s *Store) cameAs(ctx context.Context, id uuid.UUID, disk *corev1.PersistentVolume) error {
	_, err := s.pool.Exec(ctx, `UPDATE volumes SET disk = $2 WHERE id = $1`, id, disk)
	return err
}

// grown records the size of the volume's disk, unless another request made it larger meanwhile.
func (s *Store) grown(ctx context.Context, id uuid.UUID, size int) error {
	_, err := s.pool.Exec(ctx, `UPDATE volumes SET size_gib = greatest(size_gib, $2) WHERE id = $1`, id, size)
	return err
}

// mounted is SQL that's true when the service of volume v mounts it, in its draft or in a release that's live or on its way.
const mounted = `(EXISTS (SELECT 1 FROM service_settings st WHERE st.service_id = v.service_id
		AND st.settings -> 'mounts' @> jsonb_build_array(jsonb_build_object('volume', v.id)))
	OR EXISTS (SELECT 1 FROM releases r WHERE r.service_id = v.service_id AND r.status IN ('queued', 'deploying', 'live')
		AND r.settings -> 'mounts' @> jsonb_build_array(jsonb_build_object('volume', v.id))))`

// Delete queues the deletion of the volume with everything in it, and returns it as it's being deleted. It returns
// ErrNotFound for an unknown volume and ErrMounted for one its service mounts. Asked again while it's under way, it changes
// nothing.
func (s *Store) Delete(ctx context.Context, id uuid.UUID) (Volume, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Volume{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Its service first, as everything that locks both does
	if _, err := tx.Exec(ctx, `SELECT 1 FROM services WHERE id = (SELECT service_id FROM volumes WHERE id = $1) FOR UPDATE`, id); err != nil {
		return Volume{}, err
	}
	var deleting, inUse bool
	err = tx.QueryRow(ctx, `SELECT v.deleting, `+mounted+` FROM volumes v WHERE v.id = $1 FOR UPDATE`, id).Scan(&deleting, &inUse)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return Volume{}, ErrNotFound
	case err != nil:
		return Volume{}, err
	case !deleting && inUse:
		return Volume{}, ErrMounted
	case !deleting:
		if _, err := tx.Exec(ctx, `UPDATE volumes SET deleting = true, problem = NULL WHERE id = $1`, id); err != nil {
			return Volume{}, err
		}
		if err := s.queue(ctx, tx, id); err != nil {
			return Volume{}, err
		}
	}
	v, err := get(ctx, tx, id)
	if err != nil {
		return Volume{}, err
	}
	return v, tx.Commit(ctx)
}

// queue queues the volume's deletion in tx.
func (s *Store) queue(ctx context.Context, tx pgx.Tx, id uuid.UUID) (err error) {
	client := s.jobs
	if client == nil {
		if client, err = river.ClientFromContextSafely[pgx.Tx](ctx); err != nil {
			return err
		}
	}
	_, err = client.InsertTx(ctx, tx, DeleteArgs{VolumeID: id}, nil)
	return err
}

// Condemn has every volume of the service go with it, with everything in them, once Let does.
func Condemn(ctx context.Context, tx pgx.Tx, service uuid.UUID) error {
	_, err := tx.Exec(ctx, `UPDATE volumes SET deleting = true WHERE service_id = $1`, service)
	return err
}

// Let lets go of the service's volumes in tx, as the service is about to go: those Condemn marked are deleted next, and
// so is each no deploy made, which holds nothing. The rest stay, for another service to take.
func (s *Store) Let(ctx context.Context, tx pgx.Tx, service uuid.UUID) error {
	if _, err := tx.Exec(ctx, `DELETE FROM volumes WHERE service_id = $1 AND made_at IS NULL`, service); err != nil {
		return err
	}
	rows, _ := tx.Query(ctx, `SELECT id FROM volumes WHERE service_id = $1 AND deleting`, service)
	going, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	for _, id := range going {
		if err := s.queue(ctx, tx, id); err != nil {
			return err
		}
	}
	return nil
}

// Return undoes adding the volumes to the service, which mounts them no more: each no deploy made goes, as it holds nothing,
// and each that was kept, and no release of the service had, is the project's again.
func Return(ctx context.Context, tx pgx.Tx, service uuid.UUID, ids []uuid.UUID) error {
	if _, err := tx.Exec(ctx, `DELETE FROM volumes v WHERE id = ANY($2) AND service_id = $1 AND made_at IS NULL AND NOT `+mounted, service, ids); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE volumes v SET service_id = NULL WHERE id = ANY($2) AND service_id = $1 AND NOT deleting AND NOT EXISTS (
		SELECT 1 FROM releases r WHERE r.service_id = $1 AND r.settings -> 'mounts' @> jsonb_build_array(jsonb_build_object('volume', v.id)))`, service, ids)
	return err
}

// forget deletes the volume from Velrod, but for that it was, should rolling its cluster's upgrade back bring it back there.
func forget(ctx context.Context, q querier, v Volume) error {
	_, err := q.Exec(ctx, `WITH gone AS (DELETE FROM volumes WHERE id = $1 RETURNING id)
		INSERT INTO removed_volumes (cluster_id, volume_id, namespace, claim) SELECT $2, id, $3, $4 FROM gone`, v.ID, v.ClusterID, v.Namespace, v.Claim)
	return err
}

// failedDeleting records why deleting the volume failed, for the next try to clear or replace.
func (s *Store) failedDeleting(ctx context.Context, id uuid.UUID, problem string) error {
	_, err := s.pool.Exec(ctx, `UPDATE volumes SET problem = $2 WHERE id = $1`, id, problem)
	return err
}

// removedSince returns the volumes deleted from the cluster since then, with what's known of them still.
func (s *Store) removedSince(ctx context.Context, cluster uuid.UUID, since time.Time) ([]Volume, error) {
	rows, _ := s.pool.Query(ctx, `SELECT volume_id, namespace, claim FROM removed_volumes WHERE cluster_id = $1 AND removed_at >= $2 ORDER BY id`, cluster, since)
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Volume, error) {
		v := Volume{ClusterID: cluster}
		err := row.Scan(&v.ID, &v.Namespace, &v.Claim)
		return v, err
	})
}
