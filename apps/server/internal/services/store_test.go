package services

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/velrod-dev/velrod/apps/server/internal/actor"
	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/database/databasetest"
	"github.com/velrod-dev/velrod/apps/server/internal/images"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
	"github.com/velrod-dev/velrod/apps/server/internal/secrets"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
)

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func newStore(t *testing.T) (*Store, *pgxpool.Pool, context.Context) {
	t.Helper()
	pool := databasetest.NewMigrated(t)
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	box, err := secrets.New(bytes.Repeat([]byte{7}, secrets.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	ctx := actor.With(t.Context(), databasetest.Requester(t, pool, "Ada"))
	return NewStore(pool, inserter, box), pool, ctx
}

// project adds a project with its production environment on a cluster of its own, as the projects store makes them.
func project(t *testing.T, pool *pgxpool.Pool, name string) uuid.UUID {
	t.Helper()
	cl, err := clusters.NewStore(pool).Create(t.Context(), clusters.New{
		Name: name, KubernetesVersion: "1.37", ContainerRuntime: clusters.RuntimeContainerd, CNI: clusters.CNIFlannel,
		PodNetworkCIDR: "10.244.0.0/16", ServiceCIDR: "10.96.0.0/12", DNSDomain: "cluster.local",
		Nodes: []nodes.New{{Role: nodes.RoleControlPlane, Name: "cp-1", Address: name + "-cp.example.com", SSHPort: 22, SSHUser: "root"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.New()
	if _, err := pool.Exec(t.Context(), `INSERT INTO projects (id, name) VALUES ($1, $2)`, id, name); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `INSERT INTO environments (project_id, name, cluster_id, namespace) VALUES ($1, 'production', $2, $3)`,
		id, cl.ID, name+"-production"); err != nil {
		t.Fatal(err)
	}
	return id
}

func web(image string) Settings {
	return Settings{Image: image, Ports: []Port{{Number: 80}}, CPU: DefaultCPU, Memory: DefaultMemory, Replicas: DefaultReplicas}
}

func jobsQueued(t *testing.T, pool *pgxpool.Pool, kind string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM river.river_job WHERE kind = $1`, kind).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestCreate(t *testing.T) {
	store, pool, ctx := newStore(t)
	shop := project(t, pool, "shop")

	svc, err := store.Create(ctx, shop, New{Name: " Web API ", Settings: web(" nginx:1.29 "), Variables: map[string]string{"MODE": "live"},
		Login: &images.Login{Username: "ada", Password: "s3cret"}, Deploy: true})
	if err != nil {
		t.Fatal(err)
	}
	if svc.Name != "Web API" || svc.Hostname != "web-api" || svc.Settings.Image != "nginx:1.29" || !svc.Login || svc.CreatedBy.Name != "Ada" ||
		svc.Environment.Namespace != "shop-production" {
		t.Errorf("created %+v", svc)
	}
	// Deployed at once: its first release is on the way with everything the draft has, so nothing's left to deploy
	if svc.Latest == nil || svc.Latest.Number != 1 || svc.Latest.Status != ReleaseQueued || svc.Live != nil || svc.Staged {
		t.Errorf("latest %+v, live %+v, staged %v", svc.Latest, svc.Live, svc.Staged)
	}
	if n := jobsQueued(t, pool, DeployArgs{}.Kind()); n != 1 {
		t.Errorf("%d deploys queued", n)
	}
	has, err := store.releaseSecrets(ctx, pool, []uuid.UUID{svc.Latest.ID})
	if r := has[svc.Latest.ID]; err != nil || r.variables["MODE"] != "live" || r.login == nil || r.login.Password != "s3cret" {
		t.Errorf("the release holds %+v, %v", r, err)
	}

	// A name taken in any case, or one making the same hostname, clashes; another project may have it
	for _, name := range []string{"web api", "Web-API"} {
		if _, err := store.Create(ctx, shop, New{Name: name, Settings: web("nginx:1.29")}); !errors.Is(err, ErrNameTaken) {
			t.Errorf("%q: %v", name, err)
		}
	}
	blog, err := store.Create(ctx, project(t, pool, "blog"), New{Name: "Web API", Settings: web("nginx:1.29")})
	if err != nil {
		t.Errorf("another project's: %v", err)
	}
	if all, err := store.All(ctx); err != nil || len(all) != 2 || !slices.ContainsFunc(all, func(s Service) bool { return s.ID == blog.ID }) {
		t.Errorf("every project's: %d, %v", len(all), err)
	}
	if _, err := store.Create(ctx, uuid.New(), New{Name: "API", Settings: web("nginx:1.29")}); !errors.Is(err, ErrProjectNotFound) {
		t.Errorf("no such project: %v", err)
	}

	bad := web("nginx 1.29")
	bad.Memory, bad.Ports = 0, []Port{{Number: 80}, {Number: 80}}
	_, err = store.Create(ctx, shop, New{Name: "Bad", Settings: bad, Variables: map[string]string{"1X": "a"}})
	invalid, ok := errors.AsType[*validation.Error](err)
	if !ok {
		t.Fatalf("invalid settings: %v", err)
	}
	var fields []string
	for _, f := range invalid.Fields {
		fields = append(fields, f.Field)
	}
	if want := []string{"settings.image", "settings.ports[1].number", "settings.memory", "variables.1X"}; !slices.Equal(fields, want) {
		t.Errorf("invalid fields %v, want %v", fields, want)
	}
}

func TestStaged(t *testing.T) {
	store, pool, ctx := newStore(t)
	shop := project(t, pool, "shop")
	svc, err := store.Create(ctx, shop, New{Name: "API", Settings: web("nginx:1.29"), Variables: map[string]string{"MODE": "live"}})
	if err != nil {
		t.Fatal(err)
	}
	staged := func(want bool, when string) {
		t.Helper()
		got, err := store.Get(ctx, svc.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Staged != want {
			t.Errorf("%s: staged %v, want %v", when, got.Staged, want)
		}
	}
	staged(true, "never deployed")
	goLive := func() {
		t.Helper()
		list, err := store.Deploy(ctx, []uuid.UUID{svc.ID})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.begin(ctx, list[0].ID); err != nil {
			t.Fatal(err)
		}
		if err := store.finish(ctx, list[0].ID, outcome{}); err != nil {
			t.Fatal(err)
		}
	}
	goLive()
	staged(false, "live")

	bigger := web("nginx:1.29")
	bigger.Replicas = 3
	if _, err := store.Update(ctx, svc.ID, Change{Settings: &bigger}); err != nil {
		t.Fatal(err)
	}
	staged(true, "more replicas")
	if _, err := store.Update(ctx, svc.ID, Change{Settings: new(web("nginx:1.29"))}); err != nil {
		t.Fatal(err)
	}
	staged(false, "the replicas changed back")

	changed := "test"
	if _, err := store.SetVariables(ctx, svc.ID, []Variable{{Key: "MODE", Value: &changed}}); err != nil {
		t.Fatal(err)
	}
	staged(true, "a variable changed")
	live := "live"
	if _, err := store.SetVariables(ctx, svc.ID, []Variable{{Key: "MODE", Value: &live}}); err != nil {
		t.Fatal(err)
	}
	staged(false, "the variable changed back")

	if _, err := store.Update(ctx, svc.ID, Change{Login: &images.Login{Username: "ada", Password: "x"}}); err != nil {
		t.Fatal(err)
	}
	staged(true, "a login added")
	goLive()
	if _, err := store.Update(ctx, svc.ID, Change{RemoveLogin: true}); err != nil {
		t.Fatal(err)
	}
	staged(true, "the login removed")
}

func TestVariables(t *testing.T) {
	store, pool, ctx := newStore(t)
	svc, err := store.Create(ctx, project(t, pool, "shop"), New{Name: "API", Settings: web("nginx:1.29"),
		Variables: map[string]string{"TOKEN": "t0k3n", "MODE": "live"}})
	if err != nil {
		t.Fatal(err)
	}
	// TOKEN sent masked keeps its value, MODE goes, and DEBUG is new
	on := "1"
	got, err := store.SetVariables(ctx, svc.ID, []Variable{{Key: "TOKEN"}, {Key: "DEBUG", Value: &on}})
	if want := map[string]string{"TOKEN": "t0k3n", "DEBUG": "1"}; err != nil || !maps.Equal(got, want) {
		t.Errorf("got %v, %v, want %v", got, err, want)
	}
	if read, _ := store.Variables(ctx, svc.ID); !maps.Equal(read, got) {
		t.Errorf("read back %v", read)
	}

	_, err = store.SetVariables(ctx, svc.ID, []Variable{{Key: "NEW"}, {Key: "DEBUG", Value: &on}, {Key: "DEBUG", Value: &on}, {Key: "bad-key", Value: &on}})
	invalid, ok := errors.AsType[*validation.Error](err)
	if !ok || len(invalid.Fields) != 3 {
		t.Fatalf("got %v", err)
	}
	if _, err := store.Variables(ctx, uuid.New()); !errors.Is(err, ErrNotFound) {
		t.Errorf("no such service: %v", err)
	}
}

// A saved login reads and pulls images of its own registry, and goes when the image moves to another
func TestLoginFollowsItsRegistry(t *testing.T) {
	store, pool, ctx := newStore(t)
	saved := &images.Login{Username: "ada", Password: "token"}
	svc, err := store.Create(ctx, project(t, pool, "shop"), New{Name: "API", Settings: web("ghcr.io/acme/api:1"), Login: saved})
	if err != nil {
		t.Fatal(err)
	}
	for image, want := range map[string]*images.Login{"ghcr.io/acme/api:2": saved, "ghcr.io/other/web:1": saved, "nginx:1.29": nil, "ghcr.io.example.com/x:1": nil} {
		if got, err := store.LoginFor(ctx, svc.ID, image); err != nil || (got == nil) != (want == nil) || got != nil && *got != *want {
			t.Errorf("LoginFor(%s) = %v, %v", image, got, err)
		}
	}
	if _, err := store.LoginFor(ctx, uuid.New(), "nginx:1.29"); !errors.Is(err, ErrNotFound) {
		t.Errorf("of no service: %v", err)
	}
	for _, c := range []struct {
		change Change
		want   bool
	}{
		{Change{Settings: new(web("ghcr.io/acme/api:2"))}, true},
		{Change{Settings: new(web("nginx:1.29"))}, false},
		{Change{Settings: new(web("ghcr.io/acme/api:2")), Login: saved}, true},
	} {
		if got, err := store.Update(ctx, svc.ID, c.change); err != nil || got.Login != c.want {
			t.Errorf("moved to %s, has a login: %v, %v", c.change.Settings.Image, got.Login, err)
		}
	}
}

func TestReleases(t *testing.T) {
	store, pool, ctx := newStore(t)
	svc, err := store.Create(ctx, project(t, pool, "shop"), New{Name: "API", Settings: web("nginx:1.29"), Deploy: true})
	if err != nil {
		t.Fatal(err)
	}
	first := svc.Latest.ID
	r, err := store.begin(ctx, first)
	if err != nil || r.previous != nil || r.release.Number != 1 {
		t.Fatalf("begin = %+v, %v", r, err)
	}
	// Another release waits while one deploys, and a newer one makes it out of date, even once that's over
	second, _ := store.Deploy(ctx, []uuid.UUID{svc.ID})
	if _, err := store.begin(ctx, second[0].ID); !errors.Is(err, errBusy) {
		t.Errorf("while v1 deploys: %v", err)
	}
	pinned := images.Image{Repository: "docker.io/library/nginx", Tag: "1.29", Digest: "sha256:aaa", Platforms: []string{"linux/amd64"}, User: "101"}
	if err := store.pin(ctx, first, pinned); err != nil {
		t.Fatal(err)
	}
	if err := store.finish(ctx, first, outcome{nodePorts: map[int]int{80: 31080}}); err != nil {
		t.Fatal(err)
	}
	third, _ := store.Deploy(ctx, []uuid.UUID{svc.ID})
	if r, err = store.begin(ctx, third[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := store.finish(ctx, third[0].ID, outcome{err: &failure{"No node can take it."}}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.begin(ctx, second[0].ID); !errors.Is(err, errGone) {
		t.Errorf("v2, after v3 ran: %v", err)
	}

	list, err := store.Releases(ctx, svc.ID, 50)
	if err != nil {
		t.Fatal(err)
	}
	var statuses []ReleaseStatus
	for _, rel := range list {
		statuses = append(statuses, rel.Status)
	}
	if want := []ReleaseStatus{ReleaseFailed, ReleaseSuperseded, ReleaseLive}; !slices.Equal(statuses, want) {
		t.Errorf("statuses %v, want %v", statuses, want)
	}
	if v1 := list[2]; v1.Image != "docker.io/library/nginx:1.29@sha256:aaa" || v1.User != "101" || v1.NodePorts[80] != 31080 {
		t.Errorf("v1 %+v", v1)
	}
	if v3 := list[0]; v3.Reason != "No node can take it." || v3.Image != "" || r.previous == nil || r.previous.release.ID != first {
		t.Errorf("v3 %+v, going back to %+v", v3, r.previous)
	}

	// Deploying v1 again pins the image it had, whatever its tag names now, and goes live in its place
	again, err := store.Redeploy(ctx, first)
	if err != nil || again.Number != 4 || again.RedeployOfNumber != 1 || again.Image != list[2].Image {
		t.Fatalf("redeploy = %+v, %v", again, err)
	}
	if _, err := store.begin(ctx, again.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.finish(ctx, again.ID, outcome{}); err != nil {
		t.Fatal(err)
	}
	got, _ := store.Get(ctx, svc.ID)
	if v1, _ := store.Release(ctx, first); got.Live == nil || got.Live.ID != again.ID || v1.Status != ReleaseReplaced {
		t.Errorf("live %+v, v1 %s", got.Live, v1.Status)
	}
	if _, err := store.Redeploy(ctx, uuid.New()); !errors.Is(err, ErrReleaseNotFound) {
		t.Errorf("no such release: %v", err)
	}
}

// Deploys take a queue of their own, so many at once hold up nothing else
func TestDeploysQueue(t *testing.T) {
	store, pool, ctx := newStore(t)
	if _, err := store.Create(ctx, project(t, pool, "shop"), New{Name: "API", Settings: web("nginx:1.29"), Deploy: true}); err != nil {
		t.Fatal(err)
	}
	var queue string
	if err := pool.QueryRow(ctx, `SELECT queue FROM river.river_job WHERE kind = 'deploy_release'`).Scan(&queue); err != nil || queue != jobs.Deploys {
		t.Errorf("queued on %q, %v", queue, err)
	}
}

// A release's first try keeps all its pre-deploy command prints, though the node's clock may be behind the database's, and
// one that carries on keeps what came since the last wrote to the log, whatever it waited for meanwhile
func TestBeginSince(t *testing.T) {
	store, pool, ctx := newStore(t)
	svc, err := store.Create(ctx, project(t, pool, "shop"), New{Name: "API", Settings: web("nginx:1.29"), Deploy: true})
	if err != nil {
		t.Fatal(err)
	}
	id := svc.Latest.ID
	if r, err := store.begin(ctx, id); err != nil || r.resumed || !r.preDeploy.since.IsZero() {
		t.Fatalf("first: %+v, %v", r, err)
	}
	if err := store.ran(ctx, id, preDeployStarted); err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"migrating", waitingLine + "the cluster to take it."} {
		if _, err := pool.Exec(ctx, `INSERT INTO release_logs (run_id, level, message) VALUES ($1, 'info', $2)`, id, line); err != nil {
			t.Fatal(err)
		}
	}
	var printed time.Time
	if err := pool.QueryRow(ctx, `SELECT created_at FROM release_logs WHERE run_id = $1 AND message = 'migrating'`, id).Scan(&printed); err != nil {
		t.Fatal(err)
	}
	if err := store.wait(ctx, id); err != nil {
		t.Fatal(err)
	}
	if r, err := store.begin(ctx, id); err != nil || !r.resumed || r.preDeploy.state != preDeployStarted || !r.preDeploy.since.Equal(printed) {
		t.Errorf("carried on: %+v, %v, want since %v", r.preDeploy, err, printed)
	}
}

// Of the releases that wait for one to deploy, the newest that's not cancelled goes next
func TestCancelledNewer(t *testing.T) {
	store, pool, ctx := newStore(t)
	svc, err := store.Create(ctx, project(t, pool, "shop"), New{Name: "API", Settings: web("nginx:1.29"), Deploy: true})
	if err != nil {
		t.Fatal(err)
	}
	ids := []uuid.UUID{svc.Latest.ID}
	for range 3 {
		queued, err := store.Deploy(ctx, []uuid.UUID{svc.ID})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, queued[0].ID)
	}
	begin := func(i int, want error) {
		t.Helper()
		if _, err := store.begin(ctx, ids[i]); !errors.Is(err, want) {
			t.Errorf("v%d: %v, want %v", i+1, err, want)
		}
	}
	// With nothing deploying, only the newest goes, in whatever order their jobs run
	begin(0, errGone)
	begin(1, errGone)
	begin(3, nil)
	begin(2, errGone)
	if err := store.finish(ctx, ids[3], outcome{}); err != nil {
		t.Fatal(err)
	}

	for range 3 {
		queued, err := store.Deploy(ctx, []uuid.UUID{svc.ID})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, queued[0].ID)
	}
	if _, err := pool.Exec(ctx, `UPDATE releases SET status = 'deploying', started_at = now() WHERE id = $1`, ids[4]); err != nil {
		t.Fatal(err)
	}
	// v5 deploys, with v6 and then v7 asked for since: v7 cancelled, v6 goes next
	begin(5, errBusy)
	if _, err := store.Cancel(ctx, ids[6]); err != nil {
		t.Fatal(err)
	}
	if err := store.finish(ctx, ids[4], outcome{}); err != nil {
		t.Fatal(err)
	}
	begin(5, nil)
}

// Cancelling waits for a deploy that begins without holding what that needs next
func TestCancelBesideBegin(t *testing.T) {
	store, pool, ctx := newStore(t)
	svc, err := store.Create(ctx, project(t, pool, "shop"), New{Name: "API", Settings: web("nginx:1.29"), Deploy: true})
	if err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// As begin locks them
	if _, err := tx.Exec(ctx, `SELECT 1 FROM services WHERE id = $1 FOR UPDATE`, svc.ID); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := store.Cancel(ctx, svc.Latest.ID)
		done <- err
	}()
	for waiting := false; !waiting; time.Sleep(10 * time.Millisecond) {
		if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock')`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '2s'`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM releases WHERE id = $1 FOR UPDATE`, svc.Latest.ID); err != nil {
		t.Errorf("the release: %v", err)
	}
	_ = tx.Rollback(ctx)
	if err := <-done; err != nil {
		t.Errorf("cancelling it: %v", err)
	}
}

func TestCancel(t *testing.T) {
	store, pool, ctx := newStore(t)
	svc, err := store.Create(ctx, project(t, pool, "shop"), New{Name: "API", Settings: web("nginx:1.29"), Deploy: true})
	if err != nil {
		t.Fatal(err)
	}
	v1 := svc.Latest.ID
	if _, err := store.begin(ctx, v1); err != nil {
		t.Fatal(err)
	}
	if err := store.finish(ctx, v1, outcome{}); err != nil {
		t.Fatal(err)
	}

	// Queued, it never runs
	queued, _ := store.Deploy(ctx, []uuid.UUID{svc.ID})
	r, err := store.Cancel(ctx, queued[0].ID)
	if err != nil || r.Status != ReleaseCancelled || r.CancelledBy.Name != "Ada" || r.FinishedAt == nil {
		t.Fatalf("cancel queued = %+v, %v", r, err)
	}
	if _, err := store.begin(ctx, queued[0].ID); !errors.Is(err, errGone) {
		t.Errorf("begin of a cancelled release: %v", err)
	}

	// Deploying, it's asked to stop, which its deploy sees, and ends cancelled
	deploying, _ := store.Deploy(ctx, []uuid.UUID{svc.ID})
	if _, err := store.begin(ctx, deploying[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := store.cancelled(ctx, deploying[0].ID); err != nil {
		t.Error("asked to stop before anyone cancelled it")
	}
	if r, err := store.Cancel(ctx, deploying[0].ID); err != nil || r.Status != ReleaseDeploying {
		t.Fatalf("cancel deploying = %+v, %v", r, err)
	}
	err = store.cancelled(ctx, deploying[0].ID)
	if c, ok := errors.AsType[*cancelled](err); !ok || c.by.Name != "Ada" {
		t.Errorf("asked to stop: %v", err)
	}
	if err := store.finish(ctx, deploying[0].ID, outcome{err: err}); err != nil {
		t.Fatal(err)
	}
	got, _ := store.Get(ctx, svc.ID)
	if got.Live == nil || got.Live.ID != v1 || got.Latest.Status != ReleaseCancelled {
		t.Errorf("live %+v, latest %+v", got.Live, got.Latest)
	}

	// Over, there's nothing to cancel
	if _, err := store.Cancel(ctx, v1); !errors.Is(err, ErrReleaseDone) {
		t.Errorf("cancel live: %v", err)
	}
	if _, err := store.Cancel(ctx, uuid.New()); !errors.Is(err, ErrReleaseNotFound) {
		t.Errorf("cancel unknown: %v", err)
	}

	// The feed says it all, newest first, with who did each
	events, err := store.Events(ctx, svc.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	var said []string
	for _, e := range events {
		said = append(said, string(e.Kind)+" by "+e.Actor.Name+": "+e.Message)
	}
	want := []string{
		"deploy_cancelled by Ada: Cancelled v3 while it deployed.",
		"deploy_cancelled by Ada: Cancelled v2 before it ran.",
		"deployed by Ada: Deployed v1.",
	}
	if !slices.Equal(said, want) {
		t.Errorf("events %q", said)
	}
}

func TestDeployProject(t *testing.T) {
	store, pool, ctx := newStore(t)
	shop := project(t, pool, "shop")
	changed, _ := store.Create(ctx, shop, New{Name: "API", Settings: web("nginx:1.29")})
	deployed, _ := store.Create(ctx, shop, New{Name: "Web", Settings: web("nginx:1.29"), Deploy: true})
	gone, _ := store.Create(ctx, shop, New{Name: "Old", Settings: web("nginx:1.29")})
	if _, err := store.Delete(ctx, gone.ID, false); err != nil {
		t.Fatal(err)
	}
	other, _ := store.Create(ctx, project(t, pool, "blog"), New{Name: "API", Settings: web("nginx:1.29")})

	// Absent a list, each service with changes, but not one being deleted
	list, err := store.DeployProject(ctx, shop, nil)
	if err != nil || len(list) != 1 || list[0].ServiceID != changed.ID {
		t.Errorf("deployed %+v, %v", list, err)
	}
	if list, err := store.DeployProject(ctx, shop, []uuid.UUID{deployed.ID}); err != nil || len(list) != 1 || list[0].ServiceID != deployed.ID {
		t.Errorf("named: %+v, %v", list, err)
	}
	if list, err := store.DeployProject(ctx, shop, []uuid.UUID{}); err != nil || len(list) != 0 {
		t.Errorf("none named: %+v, %v", list, err)
	}
	if _, err := store.DeployProject(ctx, shop, []uuid.UUID{other.ID}); !errors.Is(err, ErrNotFound) {
		t.Errorf("another project's service: %v", err)
	}
	if _, err := store.DeployProject(ctx, shop, []uuid.UUID{gone.ID}); !errors.Is(err, ErrDeleting) {
		t.Errorf("one being deleted: %v", err)
	}
	if _, err := store.DeployProject(ctx, uuid.New(), nil); !errors.Is(err, ErrProjectNotFound) {
		t.Errorf("no such project: %v", err)
	}
}

func TestLayout(t *testing.T) {
	store, pool, ctx := newStore(t)
	shop := project(t, pool, "shop")
	blog := project(t, pool, "blog")
	first, err := store.Create(ctx, shop, New{Name: "API", Settings: web("nginx:1.29")})
	if err != nil {
		t.Fatal(err)
	}
	if first.Position != (Position{X: 0, Y: 0}) {
		t.Errorf("first at %+v", first.Position)
	}
	var placed []Service
	for _, name := range []string{"Web", "Worker", "Cache"} {
		svc, err := store.Create(ctx, shop, New{Name: name, Settings: web("nginx:1.29")})
		if err != nil {
			t.Fatal(err)
		}
		placed = append(placed, svc)
	}
	want := []Position{{X: 352, Y: 0}, {X: 704, Y: 0}, {X: 0, Y: 304}}
	for i, svc := range placed {
		if svc.Position != want[i] {
			t.Errorf("%s at %+v, want %+v", svc.Name, svc.Position, want[i])
		}
	}
	other, err := store.Create(ctx, blog, New{Name: "API", Settings: web("nginx:1.29")})
	if err != nil {
		t.Fatal(err)
	}

	// Moving several at once saves each and changes nothing else
	move := []Placement{
		{ServiceID: first.ID, Position: Position{X: 16, Y: -16}},
		{ServiceID: placed[0].ID, Position: Position{X: 320, Y: 224}},
	}
	if err := store.SetLayout(ctx, shop, move); err != nil {
		t.Fatal(err)
	}
	for _, m := range move {
		got, err := store.Get(ctx, m.ServiceID)
		if err != nil || got.Position != m.Position {
			t.Errorf("moved %s to %+v, got %+v, %v", m.ServiceID, m.Position, got.Position, err)
		}
	}
	if got, _ := store.Get(ctx, other.ID); got.Position != (Position{X: 0, Y: 0}) {
		t.Errorf("another project's service moved to %+v", got.Position)
	}
	// A new service skips a card dragged off the grid
	fifth, err := store.Create(ctx, shop, New{Name: "Queue", Settings: web("nginx:1.29")})
	if err != nil {
		t.Fatal(err)
	}
	if fifth.Position != (Position{X: 704, Y: 304}) {
		t.Errorf("fifth at %+v", fifth.Position)
	}
	if err := store.SetLayout(ctx, shop, nil); err != nil {
		t.Errorf("empty layout: %v", err)
	}

	err = store.SetLayout(ctx, shop, []Placement{
		{ServiceID: first.ID, Position: Position{X: 20, Y: 0}},
		{ServiceID: first.ID, Position: Position{X: 0, Y: 1}},
		{ServiceID: other.ID, Position: Position{X: 0, Y: 0}},
	})
	invalid, ok := errors.AsType[*validation.Error](err)
	var fields []string
	if ok {
		for _, f := range invalid.Fields {
			fields = append(fields, f.Field)
		}
	}
	if want := []string{"items[0].x", "items[1].serviceId", "items[1].y"}; !ok || !slices.Equal(fields, want) {
		t.Errorf("invalid layout: %v, fields %v, want %v", invalid, fields, want)
	}
	// An unknown service, or another project's, leaves every position as it was
	err = store.SetLayout(ctx, shop, []Placement{
		{ServiceID: first.ID, Position: Position{X: 320, Y: 0}},
		{ServiceID: uuid.New(), Position: Position{X: 0, Y: 0}},
		{ServiceID: other.ID, Position: Position{X: 0, Y: 0}},
	})
	invalid, ok = errors.AsType[*validation.Error](err)
	fields = nil
	if ok {
		for _, f := range invalid.Fields {
			fields = append(fields, f.Field)
		}
	}
	if want := []string{"items[1].serviceId", "items[2].serviceId"}; !ok || !slices.Equal(fields, want) {
		t.Errorf("unknown services: %v, fields %v, want %v", err, fields, want)
	}
	if got, _ := store.Get(ctx, first.ID); got.Position != (Position{X: 16, Y: -16}) {
		t.Errorf("after a rejected move it sits at %+v", got.Position)
	}

	if _, err := store.Delete(ctx, placed[2].ID, false); err != nil {
		t.Fatal(err)
	}
	// A card being deleted still moves
	if err := store.SetLayout(ctx, shop, []Placement{{ServiceID: placed[2].ID, Position: Position{X: 0, Y: 0}}}); err != nil {
		t.Errorf("moving one being deleted: %v", err)
	}
	if err := store.SetLayout(ctx, uuid.New(), move); !errors.Is(err, ErrProjectNotFound) {
		t.Errorf("no such project: %v", err)
	}
}

func TestDelete(t *testing.T) {
	store, pool, ctx := newStore(t)
	svc, _ := store.Create(ctx, project(t, pool, "shop"), New{Name: "API", Settings: web("nginx:1.29")})

	deleting, err := store.Delete(ctx, svc.ID, false)
	if err != nil || !deleting.Deleting || jobsQueued(t, pool, DeleteArgs{}.Kind()) != 1 {
		t.Fatalf("Delete = %+v, %v", deleting, err)
	}
	if _, err := store.Delete(ctx, svc.ID, false); err != nil || jobsQueued(t, pool, DeleteArgs{}.Kind()) != 1 {
		t.Errorf("asked again: %v", err)
	}
	if _, err := store.Update(ctx, svc.ID, Change{Name: new("Late")}); !errors.Is(err, ErrDeleting) {
		t.Errorf("update: %v", err)
	}
	if _, err := store.Deploy(ctx, []uuid.UUID{svc.ID}); !errors.Is(err, ErrDeleting) {
		t.Errorf("deploy: %v", err)
	}
	if _, err := store.Delete(ctx, uuid.New(), false); !errors.Is(err, ErrNotFound) {
		t.Errorf("no such service: %v", err)
	}
	if err := store.forget(ctx, svc.Environment.ClusterID, svc.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get(ctx, svc.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("after it's gone: %v", err)
	}
}

// A command may print bytes that aren't text, which the log keeps the rest of the line without
func TestReleaseLogTakesAnyBytes(t *testing.T) {
	store, pool, ctx := newStore(t)
	svc, err := store.Create(ctx, project(t, pool, "shop"), New{Name: "API", Settings: web("nginx:1.29"), Deploy: true})
	if err != nil {
		t.Fatal(err)
	}
	ReleaseLogs.Writer(ctx, pool, svc.Latest.ID)(uuid.Nil, runlog.Error, "caf\xe9 not found\x00")
	if lines, err := store.Logs(ctx, svc.Latest.ID, 0, 10); err != nil || len(lines) != 1 || lines[0].Message != "caf\uFFFD not found\uFFFD" {
		t.Errorf("read back %+v, %v", lines, err)
	}
}

// The last ten releases that went live stay to go back to, with those between them, and a deploy deletes the ones before
func TestReleasesKept(t *testing.T) {
	s := newShop(t)
	s.goLive(s.db)
	fail := func() {
		t.Helper()
		id := s.queue(s.api)[0]
		s.start(id)
		s.end(id, &failure{"It crashed."})
	}
	left := func(from, to int, when string) {
		t.Helper()
		list, err := s.Releases(s.ctx, s.api.ID, 100)
		if err != nil {
			t.Fatal(err)
		}
		var got, want []int
		for _, r := range list {
			got = append(got, r.Number)
		}
		for n := to; n >= from; n-- {
			want = append(want, n)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: %v left, want %v", when, got, want)
		}
	}

	fail()
	s.goLive(s.api)
	fail()
	for range releasesKept - 2 {
		s.goLive(s.api)
	}
	left(1, 11, "with nine that went live")
	s.goLive(s.api)
	left(2, 12, "with ten")
	fail()
	left(2, 13, "once one failed")

	// What Velrod put back is one of those there already
	back := s.queue(s.api)[0]
	if _, err := s.pool.Exec(s.ctx, `UPDATE releases SET puts_back = true WHERE id = $1`, back); err != nil {
		t.Fatal(err)
	}
	s.start(back)
	s.end(back, nil)
	left(2, 14, "once one was put back")

	// One that waits for it stays
	next := s.queue(s.api)[0]
	s.start(next)
	s.queue(s.api)
	s.end(next, nil)
	left(4, 16, "with eleven")
	if list, err := s.Releases(s.ctx, s.db.ID, 100); err != nil || len(list) != 1 {
		t.Errorf("another service has %d releases left, %v, want its one", len(list), err)
	}
}

func TestDeleteRelease(t *testing.T) {
	s := newShop(t)
	kept := func(id uuid.UUID, why, when string) {
		t.Helper()
		if err := s.DeleteRelease(s.ctx, id); err == nil || err.Error() != why {
			t.Errorf("%s: %v, want %q", when, err, why)
		}
	}
	gone := func(id uuid.UUID, when string) {
		t.Helper()
		if err := s.DeleteRelease(s.ctx, id); err != nil {
			t.Errorf("%s: %v", when, err)
		}
		if _, err := s.Release(s.ctx, id); !errors.Is(err, ErrReleaseNotFound) {
			t.Errorf("%s, it's still there: %v", when, err)
		}
	}

	v1 := s.queue(s.db)[0]
	kept(v1, "v1 is on its way. Releases can be deleted once it's over.", "queued")
	s.start(v1)
	if err := s.stray(s.ctx, v1); err != nil {
		t.Fatal(err)
	}
	s.end(v1, &failure{"It crashed."})
	kept(v1, "v1 is the last release that reached the cluster, which Velrod cleans up by, so it stays until another goes live.", "failed, with none live")

	v2 := s.queue(s.db)[0]
	s.start(v2)
	s.end(v2, nil)
	kept(v2, "v2 is live, so it stays until another release takes its place.", "live")
	v3 := s.queue(s.db)[0]
	kept(v1, "v3 is on its way. Releases can be deleted once it's over.", "with another on its way")
	s.start(v3)
	s.end(v3, &failure{"It crashed."})
	gone(v1, "failed, with another live")

	// The newest goes, and its number with it
	gone(v3, "the newest")
	list, err := s.Deploy(s.ctx, []uuid.UUID{s.db.ID})
	if err != nil || list[0].Number != 4 {
		t.Errorf("the next is %+v, %v, want v4", list, err)
	}
	if err := s.DeleteRelease(s.ctx, uuid.New()); !errors.Is(err, ErrReleaseNotFound) {
		t.Errorf("an unknown one: %v", err)
	}

	// One that never reached the cluster leaves nothing there, so its service is as one never deployed
	only := s.queue(s.api)[0]
	if _, err := s.Cancel(s.ctx, only); err != nil {
		t.Fatal(err)
	}
	gone(only, "cancelled before it ran")
	if got := changed(s.again(s.api)); !slices.Equal(got, []string{"service added"}) {
		t.Errorf("without its only release, its changes are %v", got)
	}
	if r := s.queue(s.api)[0]; r == only {
		t.Error("the deleted release came back")
	} else if next, _ := s.Release(s.ctx, r); next.Number != 2 {
		t.Errorf("its next is v%d, want v2", next.Number)
	}
}

func TestDeleteEvents(t *testing.T) {
	s := newShop(t)
	s.goLive(s.db)
	s.goLive(s.db)
	s.goLive(s.api)
	events, err := s.Events(s.ctx, s.db.ID, 10)
	if err != nil || len(events) != 2 {
		t.Fatalf("events %+v, %v", events, err)
	}
	if err := s.DeleteEvent(s.ctx, s.api.ID, events[0].ID); !errors.Is(err, ErrEventNotFound) {
		t.Errorf("another service's: %v", err)
	}
	if err := s.DeleteEvent(s.ctx, s.db.ID, events[0].ID); err != nil {
		t.Fatal(err)
	}
	if left, _ := s.Events(s.ctx, s.db.ID, 10); len(left) != 1 || left[0].ID != events[1].ID {
		t.Errorf("left %+v", left)
	}
	if err := s.ClearEvents(s.ctx, s.db.ID); err != nil {
		t.Fatal(err)
	}
	if left, _ := s.Events(s.ctx, s.db.ID, 10); len(left) != 0 {
		t.Errorf("after clearing: %+v", left)
	}
	if others, _ := s.Events(s.ctx, s.api.ID, 10); len(others) != 1 {
		t.Errorf("another service's: %+v", others)
	}
	if err := s.ClearEvents(s.ctx, uuid.New()); !errors.Is(err, ErrNotFound) {
		t.Errorf("an unknown service: %v", err)
	}
}
