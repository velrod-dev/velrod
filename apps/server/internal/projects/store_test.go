package projects

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/velrod-dev/velrod/apps/server/internal/actor"
	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/database/databasetest"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
)

// fakePreparer records what Velrod asked of clusters' namespaces, failing as told.
type fakePreparer struct {
	prepareErr, deleteErr        error
	prepared, deleted, discarded []string
	// emptied are the environments whose volumes were deleted, each once its namespace was
	emptied []uuid.UUID
	// opening is what logging in does
	opening func(context.Context) error
}

func (f *fakePreparer) Open(ctx context.Context, _ clusters.Cluster) (Site, error) {
	if f.opening != nil {
		return f, f.opening(ctx)
	}
	return f, nil
}

func (f *fakePreparer) Close() error { return nil }

func (f *fakePreparer) Prepare(_ context.Context, _ Project, env Environment) error {
	f.prepared = append(f.prepared, env.Namespace)
	return f.prepareErr
}

func (f *fakePreparer) Delete(_ context.Context, _ clusters.Cluster, env Environment) error {
	f.deleted = append(f.deleted, env.Namespace)
	return f.deleteErr
}

func (f *fakePreparer) RemoveOf(_ context.Context, _ clusters.Cluster, environment uuid.UUID) error {
	f.emptied = append(f.emptied, environment)
	return nil
}

func (f *fakePreparer) Discard(ctx context.Context, _ clusters.Cluster, env Environment) error {
	f.discarded = append(f.discarded, env.Namespace)
	if f.opening != nil {
		return f.opening(ctx)
	}
	return nil
}

// cluster adds a cluster named name, set up when setUp is.
func cluster(t *testing.T, pool *pgxpool.Pool, name string, setUp bool) clusters.Cluster {
	t.Helper()
	c, err := clusters.NewStore(pool).Create(t.Context(), clusters.New{
		Name: name, KubernetesVersion: "1.37", ContainerRuntime: clusters.RuntimeContainerd, CNI: clusters.CNIFlannel,
		PodNetworkCIDR: "10.244.0.0/16", ServiceCIDR: "10.96.0.0/12", DNSDomain: "cluster.local",
		Nodes: []nodes.New{{Role: nodes.RoleControlPlane, Name: "cp-1", Address: name + "-cp.example.com", SSHPort: 22, SSHUser: "root"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if setUp {
		if _, err := pool.Exec(t.Context(), `INSERT INTO setup_runs (cluster_id, status) VALUES ($1, 'done')`, c.ID); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

func newStore(t *testing.T) (*Store, *fakePreparer, *pgxpool.Pool, context.Context) {
	t.Helper()
	pool := databasetest.NewMigrated(t)
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	ns := &fakePreparer{}
	ctx := actor.With(t.Context(), databasetest.Requester(t, pool, "Ada"))
	return NewStore(pool, inserter, clusters.NewStore(pool), ns, ns), ns, pool, ctx
}

// Making a project takes one connection of the pool's, as projects made at once that each waited for another could take
// them all
func TestCreateTakesOneConnection(t *testing.T) {
	store, ns, pool, ctx := newStore(t)
	lab := cluster(t, pool, "lab", true)
	alone := pool.Config()
	alone.MaxConns = 1
	one, err := pgxpool.NewWithConfig(ctx, alone)
	if err != nil {
		t.Fatal(err)
	}
	defer one.Close()
	// As logging in reads the host keys and Velrod's own
	ns.opening = func(ctx context.Context) error { return one.Ping(ctx) }
	store = NewStore(one, store.jobs, clusters.NewStore(one), ns, ns)
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := store.Create(ctx, New{Name: "Shop", ClusterID: lab.ID}); err != nil {
		t.Errorf("made: %v", err)
	}
	// Nor does undoing one that failed wait for its own
	ns.prepareErr = &ClusterError{Reason: "no", loggedIn: true}
	if _, err := store.Create(ctx, New{Name: "Blog", ClusterID: lab.ID}); !errors.Is(err, ns.prepareErr) || len(ns.discarded) != 1 {
		t.Errorf("failed: %v, discarded %v", err, ns.discarded)
	}
}

func TestCreate(t *testing.T) {
	store, ns, pool, ctx := newStore(t)
	lab := cluster(t, pool, "lab", true)

	p, err := store.Create(ctx, New{Name: " Acme Store ", Description: "The shop", ClusterID: lab.ID})
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "Acme Store" || p.CreatedBy.Name != "Ada" || p.Environment.Namespace != "acme-store-production" ||
		p.Environment.ClusterName != "lab" || p.Environment.Name != Production {
		t.Errorf("created %+v", p)
	}
	got, err := store.Get(ctx, p.ID)
	if err != nil || got.ID != p.ID || got.Environment.ID != p.Environment.ID || got.VisitedAt != nil {
		t.Errorf("Get = %+v, %v", got, err)
	}

	clash := func(t *testing.T, n New, want error) {
		t.Helper()
		ns.prepared = nil
		if _, err := store.Create(ctx, n); !errors.Is(err, want) {
			t.Errorf("err = %v, want %v", err, want)
		}
	}
	t.Run("a name taken, ignoring case", func(t *testing.T) {
		clash(t, New{Name: "acme store", ClusterID: lab.ID, Namespace: "other"}, ErrNameTaken)
	})
	t.Run("a namespace another project uses on the cluster", func(t *testing.T) {
		clash(t, New{Name: "Other", ClusterID: lab.ID, Namespace: "acme-store-production"}, ErrNamespaceTaken)
		if len(ns.prepared) != 0 {
			t.Error("asked the cluster for a namespace Velrod knows is taken")
		}
	})
	t.Run("the same namespace on another cluster", func(t *testing.T) {
		edge := cluster(t, pool, "edge", true)
		if _, err := store.Create(ctx, New{Name: "Edge Store", ClusterID: edge.ID, Namespace: "acme-store-production"}); err != nil {
			t.Error(err)
		}
	})
	t.Run("a cluster not set up", func(t *testing.T) {
		clash(t, New{Name: "Early", ClusterID: cluster(t, pool, "new", false).ID}, ErrClusterNotReady)
	})
	t.Run("no such cluster", func(t *testing.T) {
		clash(t, New{Name: "Ghost", ClusterID: uuid.New()}, ErrClusterNotFound)
	})

	// What making the namespace failed with decides whether Velrod discards one it may have made
	for _, c := range []struct {
		name        string
		err         error
		wantDiscard bool
	}{
		{"another namespace of that name", ErrNamespaceExists, false},
		{"no login", &ClusterError{Reason: "Velrod couldn't log in."}, false},
		{"the cluster refused", &ClusterError{Reason: "kubectl failed.", loggedIn: true}, true},
		{"Velrod failed", errors.New("broken"), true},
	} {
		t.Run(c.name, func(t *testing.T) {
			ns.prepareErr, ns.discarded = c.err, nil
			defer func() { ns.prepareErr = nil }()
			if _, err := store.Create(ctx, New{Name: "Failing", ClusterID: lab.ID}); !errors.Is(err, c.err) {
				t.Fatalf("err = %v, want %v", err, c.err)
			}
			if discarded := len(ns.discarded) == 1 && ns.discarded[0] == "failing-production"; discarded != c.wantDiscard {
				t.Errorf("discarded %v, want a discard: %v", ns.discarded, c.wantDiscard)
			}
			list, _ := store.List(ctx)
			for _, p := range list {
				if p.Name == "Failing" {
					t.Error("kept a project whose namespace Velrod didn't make")
				}
			}
		})
	}
}

func TestListVisitAndUpdate(t *testing.T) {
	store, _, pool, ctx := newStore(t)
	lab := cluster(t, pool, "lab", true)
	b, _ := store.Create(ctx, New{Name: "beta", ClusterID: lab.ID})
	a, _ := store.Create(ctx, New{Name: "Alpha", ClusterID: lab.ID})

	if err := store.Visit(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.Visit(ctx, uuid.New()); !errors.Is(err, ErrNotFound) {
		t.Errorf("visiting no project: %v", err)
	}
	list, err := store.List(ctx)
	if err != nil || len(list) != 2 || list[0].ID != a.ID || list[1].ID != b.ID {
		t.Fatalf("List = %+v, %v, want Alpha then beta", list, err)
	}
	if list[0].VisitedAt != nil || list[1].VisitedAt == nil {
		t.Errorf("visits: Alpha %v, beta %v", list[0].VisitedAt, list[1].VisitedAt)
	}
	// Each person's own visits
	other := actor.With(t.Context(), databasetest.Requester(t, pool, "Grace"))
	if p, _ := store.Get(other, b.ID); p.VisitedAt != nil {
		t.Error("someone else's visit shows")
	}

	name, description := "Beta Shop", "Its new line"
	p, err := store.Update(ctx, b.ID, Change{Description: &description})
	if err != nil || p.Name != "beta" || p.Description != "Its new line" {
		t.Errorf("Update = %+v, %v", p, err)
	}
	if p, err := store.Update(ctx, b.ID, Change{Name: &name}); err != nil || p.Name != "Beta Shop" || p.Description != "Its new line" {
		t.Errorf("Update = %+v, %v", p, err)
	}
	if _, err := store.Update(ctx, b.ID, Change{Name: new("ALPHA")}); !errors.Is(err, ErrNameTaken) {
		t.Errorf("renamed as another: %v", err)
	}
	if _, err := store.Update(ctx, uuid.New(), Change{Name: &name}); !errors.Is(err, ErrNotFound) {
		t.Errorf("no such project: %v", err)
	}
	if _, err := store.Delete(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(ctx, b.ID, Change{Name: new("Late")}); !errors.Is(err, ErrDeleting) {
		t.Errorf("renamed while being deleted: %v", err)
	}
}

func TestDelete(t *testing.T) {
	store, ns, pool, ctx := newStore(t)
	lab := cluster(t, pool, "lab", true)
	p, _ := store.Create(ctx, New{Name: "Shop", ClusterID: lab.ID})
	jobsQueued := func() int {
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM river.river_job WHERE kind = $1`, DeleteArgs{}.Kind()).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	deleting, err := store.Delete(ctx, p.ID)
	if err != nil || !deleting.Deleting || jobsQueued() != 1 {
		t.Fatalf("Delete = %+v, %v, %d jobs", deleting, err, jobsQueued())
	}
	if _, err := store.Delete(ctx, p.ID); err != nil || jobsQueued() != 1 {
		t.Errorf("asked again: %v, %d jobs", err, jobsQueued())
	}
	if _, err := store.Delete(ctx, uuid.New()); !errors.Is(err, ErrNotFound) {
		t.Errorf("no such project: %v", err)
	}

	worker := NewDeleteWorker(store)
	work := func(id uuid.UUID) error {
		return worker.Work(ctx, &river.Job[DeleteArgs]{Args: DeleteArgs{ProjectID: id}})
	}
	// A deploy on its way could make the namespace again, so it stops first
	if _, err := pool.Exec(ctx, `WITH s AS (INSERT INTO services (project_id, name, hostname) VALUES ($1, 'API', 'api') RETURNING id)
		INSERT INTO releases (service_id, environment_id, number, status, settings) SELECT id, $2, 1, 'deploying', '{}' FROM s`,
		p.ID, p.Environment.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := errors.AsType[*river.JobSnoozeError](work(p.ID)); !ok || len(ns.deleted) != 0 {
		t.Errorf("deleting beside a deploy: deleted %v", ns.deleted)
	}
	if _, err := pool.Exec(ctx, `UPDATE releases SET status = 'cancelled'`); err != nil {
		t.Fatal(err)
	}
	ns.deleteErr = &ClusterError{Reason: "Velrod couldn't log in to cp-1."}
	if err := work(p.ID); err == nil {
		t.Fatal("a failed try succeeded")
	}
	if got, _ := store.Get(ctx, p.ID); got.Problem != "Velrod couldn't log in to cp-1. Velrod will try again." {
		t.Errorf("problem %q", got.Problem)
	}
	ns.deleteErr = nil
	// Nor while its cluster is upgraded, which nothing else on it changes meanwhile either
	if _, err := pool.Exec(ctx, `INSERT INTO setup_runs (cluster_id, kind, from_release, to_release, mode) VALUES ($1, 'upgrade', '1.37.3', '1.37.4', 'one-at-a-time')`, lab.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := errors.AsType[*river.JobSnoozeError](work(p.ID)); !ok || len(ns.deleted) != 1 {
		t.Errorf("deleting beside an upgrade: deleted %v", ns.deleted)
	}
	if _, err := store.Create(ctx, New{Name: "Late", ClusterID: lab.ID}); !errors.Is(err, scope.ErrUpgrading) {
		t.Errorf("made beside an upgrade: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE setup_runs SET status = 'done'`); err != nil {
		t.Fatal(err)
	}
	if len(ns.emptied) != 0 {
		t.Error("its volumes went before its namespace")
	}
	if err := work(p.ID); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ns.emptied, []uuid.UUID{p.Environment.ID}) {
		t.Errorf("volumes deleted of %v", ns.emptied)
	}
	if _, err := store.Get(ctx, p.ID); !errors.Is(err, ErrNotFound) || len(ns.deleted) != 2 {
		t.Errorf("after its namespace went: %v, deleted %v", err, ns.deleted)
	}
	if err := work(p.ID); err != nil {
		t.Errorf("a project already gone: %v", err)
	}
	// Rolling the upgrade back would bring its namespace back, so it's remembered
	var removed string
	if err := pool.QueryRow(ctx, `SELECT namespace FROM removed_workloads WHERE cluster_id = $1 AND environment_id = $2 AND service_id IS NULL`,
		lab.ID, p.Environment.ID).Scan(&removed); err != nil || removed != "shop-production" {
		t.Errorf("remembered %q, %v", removed, err)
	}
	// River gives a job a minute and 25 tries, and a namespace can take longer, and a cluster be away longer
	if opts := (DeleteArgs{}).InsertOpts(); worker.Timeout(nil) <= deleteTimeout || opts.MaxAttempts < 1000 {
		t.Errorf("tried %d times, for %v each", opts.MaxAttempts, worker.Timeout(nil))
	}

	t.Run("on a cluster no longer set up", func(t *testing.T) {
		q, _ := store.Create(ctx, New{Name: "Rolled back", ClusterID: lab.ID})
		if _, err := pool.Exec(ctx, `DELETE FROM setup_runs WHERE cluster_id = $1`, lab.ID); err != nil {
			t.Fatal(err)
		}
		ns.deleted = nil
		if err := work(q.ID); err != nil || len(ns.deleted) != 0 {
			t.Fatalf("Work = %v, deleted %v", err, ns.deleted)
		}
		if _, err := store.Get(ctx, q.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("still there: %v", err)
		}
	})
}

func TestClusterGoesWithItsProjects(t *testing.T) {
	store, _, pool, ctx := newStore(t)
	lab, edge := cluster(t, pool, "lab", true), cluster(t, pool, "edge", true)
	gone, _ := store.Create(ctx, New{Name: "On lab", ClusterID: lab.ID})
	kept, _ := store.Create(ctx, New{Name: "On edge", ClusterID: edge.ID})
	if err := store.Visit(ctx, gone.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM clusters WHERE id = $1`, lab.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get(ctx, gone.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("the deleted cluster's project: %v", err)
	}
	if _, err := store.Get(ctx, kept.ID); err != nil {
		t.Errorf("another cluster's project: %v", err)
	}
}
