package projects

import (
	"context"
	"errors"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/velrod-dev/velrod/apps/server/internal/actor"
	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/domains"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
)

var (
	// ErrNotFound means no project has the ID.
	ErrNotFound = errors.New("the project doesn't exist")
	// ErrNameTaken means another project already has the name, ignoring case.
	ErrNameTaken = errors.New("another project has this name")
	// ErrNamespaceTaken means another project's environment runs in the namespace on the cluster.
	ErrNamespaceTaken = errors.New("another project runs in this namespace on the cluster")
	// ErrClusterNotFound means no cluster has the ID.
	ErrClusterNotFound = errors.New("the cluster doesn't exist")
	// ErrClusterNotReady means the cluster can't take projects: it isn't set up, or it's being deleted.
	ErrClusterNotReady = errors.New("the cluster isn't set up, or it's being deleted")
	// ErrDeleting means the project is being deleted, so it can't change.
	ErrDeleting = errors.New("the project is being deleted")
)

// TakesProjects reports whether projects can run on the cluster: it's set up, and not being deleted.
func TakesProjects(c clusters.Cluster) bool {
	return c.SetUp && !c.Deleting
}

// ClusterGetter reads a cluster with its nodes, as *clusters.Store does.
type ClusterGetter interface {
	Get(ctx context.Context, id uuid.UUID) (clusters.Cluster, error)
}

// Preparer makes environments' namespaces ready on their clusters, and deletes them, as *Namespaces does.
type Preparer interface {
	Open(ctx context.Context, cl clusters.Cluster) (Site, error)
	Delete(ctx context.Context, cl clusters.Cluster, env Environment) error
	Discard(ctx context.Context, cl clusters.Cluster, env Environment) error
}

// Store keeps projects in Postgres, with their namespaces on their clusters.
type Store struct {
	pool       *pgxpool.Pool
	jobs       *river.Client[pgx.Tx]
	clusters   ClusterGetter
	namespaces Preparer
	volumes    Volumes
}

// Volumes deletes every volume of an environment, with everything in them, as *volumes.Keeper does.
type Volumes interface {
	RemoveOf(ctx context.Context, cl clusters.Cluster, environment uuid.UUID) error
}

// NewStore returns a Store backed by pool, which queues deletions with jobs, makes namespaces with namespaces, and deletes
// projects' volumes with volumes.
func NewStore(pool *pgxpool.Pool, jobs *river.Client[pgx.Tx], clusters ClusterGetter, namespaces Preparer, volumes Volumes) *Store {
	return &Store{pool: pool, jobs: jobs, clusters: clusters, namespaces: namespaces, volumes: volumes}
}

// projectColumns read a project with its production environment, and when the person in $1 last visited it.
const projectColumns = `SELECT p.id, p.name, p.description, p.created_by, coalesce(p.created_by_name, ''), p.created_at,
		p.deleting, coalesce(p.problem, ''), v.visited_at, e.id, e.name, e.cluster_id, c.name, e.namespace
	FROM projects p
	JOIN environments e ON e.project_id = p.id AND e.name = '` + Production + `'
	JOIN clusters c ON c.id = e.cluster_id
	LEFT JOIN project_visits v ON v.project_id = p.id AND v.user_id = $1`

func scanProject(row pgx.CollectableRow) (Project, error) {
	var p Project
	e := &p.Environment
	err := row.Scan(&p.ID, &p.Name, &p.Description, &p.CreatedBy.ID, &p.CreatedBy.Name, &p.CreatedAt, &p.Deleting, &p.Problem,
		&p.VisitedAt, &e.ID, &e.Name, &e.ClusterID, &e.ClusterName, &e.Namespace)
	return p, err
}

// viewer is the account ctx acts for, whose visits a project read for it carries, or none.
func viewer(ctx context.Context) uuid.NullUUID {
	return actor.From(ctx).ID
}

// Create checks n and makes the project with its production environment: its namespace on the cluster, then the
// project in Velrod, or neither. Invalid input returns a *validation.Error. ErrNameTaken, ErrNamespaceTaken and
// ErrNamespaceExists are clashes, in Velrod or on the cluster; ErrClusterNotFound and ErrClusterNotReady are clusters
// that can't take it, and scope's errors one being upgraded or rolled back; and a *ClusterError says why Velrod couldn't make the namespace.
func (s *Store) Create(ctx context.Context, n New) (Project, error) {
	n, err := n.normalize()
	if err != nil {
		return Project{}, err
	}
	cl, err := s.clusters.Get(ctx, n.ClusterID)
	if errors.Is(err, clusters.ErrNotFound) {
		return Project{}, ErrClusterNotFound
	}
	if err != nil {
		return Project{}, err
	}
	if !TakesProjects(cl) {
		return Project{}, ErrClusterNotReady
	}
	making, cancel := context.WithTimeout(ctx, prepareTimeout)
	defer cancel()
	// It logs in before the transaction, whose own connection is all it has after: projects made at once that held one each
	// while they waited for another could take them all
	site, err := s.namespaces.Open(making, cl)
	if err != nil {
		return Project{}, err
	}
	defer site.Close()

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Project{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := scope.Hold(ctx, tx, cl.ID); errors.Is(err, scope.ErrClusterNotFound) {
		return Project{}, ErrClusterNotFound
	} else if err != nil {
		return Project{}, err
	}
	by := actor.From(ctx)
	p := Project{Name: n.Name, Description: n.Description, CreatedBy: by,
		Environment: Environment{Name: Production, ClusterID: cl.ID, ClusterName: cl.Name, Namespace: n.Namespace}}
	err = tx.QueryRow(ctx, `INSERT INTO projects (name, description, created_by, created_by_name) VALUES ($1, $2, $3, NULLIF($4, ''))
		RETURNING id, created_at`, p.Name, p.Description, by.ID, by.Name).Scan(&p.ID, &p.CreatedAt)
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.ConstraintName == "projects_name_key" {
		return Project{}, ErrNameTaken
	}
	if err != nil {
		return Project{}, err
	}
	// The environment's row holds a key share on the cluster's until the transaction ends, so the cluster can't be
	// deleted while its namespace is made
	err = tx.QueryRow(ctx, `INSERT INTO environments (project_id, name, cluster_id, namespace) VALUES ($1, $2, $3, $4) RETURNING id`,
		p.ID, Production, cl.ID, p.Environment.Namespace).Scan(&p.Environment.ID)
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok {
		switch pgErr.ConstraintName {
		case "environments_cluster_id_namespace_key":
			return Project{}, ErrNamespaceTaken
		case "environments_cluster_id_fkey":
			return Project{}, ErrClusterNotFound
		}
	}
	if err != nil {
		return Project{}, err
	}
	err = site.Prepare(making, p, p.Environment)
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		if mayHaveMade(err) {
			_ = tx.Rollback(context.WithoutCancel(ctx))
			s.discard(ctx, cl, p.Environment)
		}
		return Project{}, err
	}
	return p, nil
}

// mayHaveMade reports whether making a project that failed with err may have made its namespace: anything but another
// namespace of that name, or a login that failed, as nothing was made without one.
func mayHaveMade(err error) bool {
	clusterErr, ok := errors.AsType[*ClusterError](err)
	return !errors.Is(err, ErrNamespaceExists) && (!ok || clusterErr.loggedIn)
}

// discard starts deleting a namespace Velrod made for a project it then didn't keep, which would stand in the way of
// trying again, as it carries an environment no project has.
func (s *Store) discard(ctx context.Context, cl clusters.Cluster, env Environment) {
	if err := s.namespaces.Discard(context.WithoutCancel(ctx), cl, env); err != nil {
		slog.Warn("couldn't delete the namespace of a project Velrod didn't make", "cluster", cl.Name, "namespace", env.Namespace, "err", err)
	}
}

// List returns every project, by name, each with when the person ctx acts for last visited it.
func (s *Store) List(ctx context.Context) ([]Project, error) {
	rows, _ := s.pool.Query(ctx, projectColumns+` ORDER BY lower(p.name), p.id`, viewer(ctx))
	return pgx.CollectRows(rows, scanProject)
}

// Get returns the project, with when the person ctx acts for last visited it, or ErrNotFound.
func (s *Store) Get(ctx context.Context, id uuid.UUID) (Project, error) {
	rows, _ := s.pool.Query(ctx, projectColumns+` WHERE p.id = $2`, viewer(ctx), id)
	p, err := pgx.CollectExactlyOneRow(rows, scanProject)
	if errors.Is(err, pgx.ErrNoRows) {
		return Project{}, ErrNotFound
	}
	return p, err
}

// Update changes the project's settings as c says. Invalid input returns a *validation.Error, a clash ErrNameTaken,
// and a project being deleted ErrDeleting.
func (s *Store) Update(ctx context.Context, id uuid.UUID, c Change) (Project, error) {
	c, err := c.normalize()
	if err != nil {
		return Project{}, err
	}
	tag, err := s.pool.Exec(ctx, `UPDATE projects SET name = coalesce($2, name), description = coalesce($3, description)
		WHERE id = $1 AND NOT deleting`, id, c.Name, c.Description)
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.ConstraintName == "projects_name_key" {
		return Project{}, ErrNameTaken
	}
	if err != nil {
		return Project{}, err
	}
	p, err := s.Get(ctx, id)
	if err == nil && tag.RowsAffected() == 0 {
		return Project{}, ErrDeleting
	}
	return p, err
}

// Visit records that the person ctx acts for opened the project now, or returns ErrNotFound.
func (s *Store) Visit(ctx context.Context, id uuid.UUID) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO project_visits (user_id, project_id) VALUES ($1, $2)
		ON CONFLICT (user_id, project_id) DO UPDATE SET visited_at = now()`, viewer(ctx), id)
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.ConstraintName == "project_visits_project_id_fkey" {
		return ErrNotFound
	}
	return err
}

// Delete queues the deletion of the project's namespace and volumes, with everything in them, after which the project goes,
// and returns the project as it's being deleted, or ErrNotFound. Asked again while it's under way, it changes nothing.
func (s *Store) Delete(ctx context.Context, id uuid.UUID) (Project, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Project{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var deleting bool
	err = tx.QueryRow(ctx, `SELECT deleting FROM projects WHERE id = $1 FOR UPDATE`, id).Scan(&deleting)
	if errors.Is(err, pgx.ErrNoRows) {
		return Project{}, ErrNotFound
	}
	if err != nil {
		return Project{}, err
	}
	if !deleting {
		if _, err := tx.Exec(ctx, `UPDATE projects SET deleting = true, problem = NULL WHERE id = $1`, id); err != nil {
			return Project{}, err
		}
		if _, err := s.jobs.InsertTx(ctx, tx, DeleteArgs{ProjectID: id}, nil); err != nil {
			return Project{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return Project{}, err
	}
	return s.Get(ctx, id)
}

// deploying reports whether a service of the project is being deployed now.
func (s *Store) deploying(ctx context.Context, id uuid.UUID) (deploying bool, err error) {
	err = s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM releases r JOIN services s ON s.id = r.service_id
		WHERE s.project_id = $1 AND r.status = 'deploying')`, id).Scan(&deploying)
	return deploying, err
}

// failedDeleting records why deleting the project's namespace failed, for the next try to clear or replace.
func (s *Store) failedDeleting(ctx context.Context, id uuid.UUID, problem string) error {
	_, err := s.pool.Exec(ctx, `UPDATE projects SET problem = $2 WHERE id = $1`, id, problem)
	return err
}

// forget deletes the project from Velrod, with its environments, visits and domains, which its cluster is then brought in
// step with, but for that it was, should rolling the cluster's upgrade back bring its namespace back there.
func (s *Store) forget(ctx context.Context, clusterID, id uuid.UUID) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := domains.Soon(ctx, tx, clusterID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `WITH was AS (SELECT cluster_id, id, namespace FROM environments WHERE project_id = $1),
				gone AS (DELETE FROM projects WHERE id = $1)
			INSERT INTO removed_workloads (cluster_id, environment_id, namespace) SELECT cluster_id, id, namespace FROM was`, id)
		return err
	})
}
