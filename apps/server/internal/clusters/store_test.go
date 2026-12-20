package clusters

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/database/databasetest"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
)

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestStoreCreateAndList(t *testing.T) {
	store := NewStore(databasetest.NewMigrated(t))
	ctx := t.Context()

	n := validNew()
	n.ControlPlaneEndpoint = "k8s.example.com:6443"
	n.KubectlForSSHUser = true
	// Submitted worker first: the stored cluster still lists its control plane first
	n.Nodes = []nodes.New{
		{Role: nodes.RoleWorker, Name: "worker-1", Address: "10.0.0.2", SSHPort: 22, SSHUser: "root"},
		{Role: nodes.RoleControlPlane, Name: "cp-1", Address: "10.0.0.1", SSHPort: 22, SSHUser: "root", InternalIP: "192.168.1.10"},
		{Role: nodes.RoleWorker, Name: "worker-2", Address: "10.0.0.3", SSHPort: 2222, SSHUser: "admin"},
	}
	created, err := store.Create(ctx, n)
	if err != nil {
		t.Fatal(err)
	}
	if created.ID.Version() != 7 || created.PodNetworkCIDR.String() != "10.244.0.0/16" || created.ControlPlaneEndpoint != "k8s.example.com:6443" ||
		!created.KubectlForSSHUser {
		t.Fatalf("created %+v", created)
	}
	var names []string
	for _, node := range created.Nodes {
		if node.ClusterID != created.ID || node.ClusterName != "prod" {
			t.Fatalf("node %+v doesn't point at its cluster", node)
		}
		names = append(names, node.Name)
	}
	if got := names; len(got) != 3 || got[0] != "cp-1" || got[1] != "worker-1" || got[2] != "worker-2" {
		t.Fatalf("nodes = %v, want cp-1, worker-1, worker-2", got)
	}

	// A cluster without workers is fine
	solo := validNew()
	solo.Name = "solo"
	solo.Nodes = []nodes.New{{Role: nodes.RoleControlPlane, Name: "cp-1", Address: "10.1.0.1", SSHPort: 22, SSHUser: "root"}}
	if _, err := store.Create(ctx, solo); err != nil {
		t.Fatalf("cluster with only a control plane: %v", err)
	}

	list, err := store.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].ID != created.ID || len(list[0].Nodes) != 3 || list[0].Nodes[0].Name != "cp-1" ||
		list[0].Nodes[0].InternalIP.String() != "192.168.1.10" || !list[0].KubectlForSSHUser || list[1].Name != "solo" || len(list[1].Nodes) != 1 ||
		list[1].KubectlForSSHUser {
		t.Fatalf("list = %+v", list)
	}
}

func TestStoreCreateIsAllOrNothing(t *testing.T) {
	store := NewStore(databasetest.NewMigrated(t))
	ctx := t.Context()
	if _, err := store.Create(ctx, validNew()); err != nil {
		t.Fatal(err)
	}

	t.Run("name taken, in another case", func(t *testing.T) {
		n := validNew()
		n.Name = "PROD"
		n.Nodes[0].Address, n.Nodes[1].Address = "10.1.0.1", "10.1.0.2"
		if _, err := store.Create(ctx, n); !errors.Is(err, ErrNameTaken) {
			t.Fatalf("err = %v, want ErrNameTaken", err)
		}
	})

	t.Run("a node already in another cluster", func(t *testing.T) {
		n := validNew()
		n.Name = "staging"
		n.Nodes[0].Address = "10.1.0.1"
		// prod's worker
		n.Nodes[1].Address = "10.0.0.2"
		_, err := store.Create(ctx, n)
		nodeErr, ok := errors.AsType[*NodeError](err)
		if !ok || nodeErr.Index != 1 || !errors.Is(err, nodes.ErrAddressTaken) {
			t.Fatalf("err = %v, want a NodeError for nodes[1] wrapping ErrAddressTaken", err)
		}
	})

	// Neither failure may leave a cluster or its control plane behind
	list, err := store.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Name != "prod" || len(list[0].Nodes) != 2 {
		t.Fatalf("list = %+v, want only prod and its two nodes", list)
	}
}

func TestStoreValidatesBeforeTouchingTheDatabase(t *testing.T) {
	// A nil pool would panic if Create reached the database
	n := validNew()
	n.CNI = "calico"
	_, err := NewStore(nil).Create(t.Context(), n)
	if _, ok := errors.AsType[*validation.Error](err); !ok {
		t.Fatalf("err = %v, want a *validation.Error", err)
	}
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestStoreGet(t *testing.T) {
	store := NewStore(databasetest.NewMigrated(t))
	ctx := t.Context()
	created, err := store.Create(ctx, validNew())
	if err != nil {
		t.Fatal(err)
	}

	got, err := store.Get(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "prod" || got.CNI != CNIFlannel || len(got.Nodes) != 2 || got.Nodes[0].Name != "cp-1" || got.Nodes[1].Name != "worker-1" {
		t.Fatalf("Get = %+v", got)
	}

	if _, err := store.Get(ctx, uuid.New()); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get of an unknown cluster: err = %v, want ErrNotFound", err)
	}
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestStoreSaysWhenAClusterIsSetUp(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool)
	ctx := t.Context()
	c, err := store.Create(ctx, validNew())
	if err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		// A moment apart, so each row is newer than the last
		time.Sleep(2 * time.Millisecond)
		if _, err := pool.Exec(ctx, query, append([]any{c.ID}, args...)...); err != nil {
			t.Fatal(err)
		}
	}
	setUp := func(step string, want bool) {
		t.Helper()
		got, err := store.Get(ctx, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		all, err := store.List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got.SetUp != want || len(all) != 1 || all[0].SetUp != want {
			t.Errorf("%s: SetUp = %v from Get and %v from List, want %v", step, got.SetUp, all[0].SetUp, want)
		}
	}

	setUp("never set up", false)
	exec(`INSERT INTO setup_runs (cluster_id) VALUES ($1)`)
	setUp("setting up", false)
	exec(`UPDATE setup_runs SET status = 'done' WHERE cluster_id = $1`)
	setUp("set up", true)
	// One worker's own setup or rollback leaves the cluster as it is
	exec(`INSERT INTO setup_runs (cluster_id, node_id, status) VALUES ($1, $2, 'failed')`, c.Nodes[1].ID)
	exec(`INSERT INTO rollbacks (cluster_id, node_id, step, status) VALUES ($1, $2, 'setup', 'failed')`, c.Nodes[1].ID)
	setUp("a worker's own setup and rollback failed", true)
	exec(`INSERT INTO rollbacks (cluster_id, step, status) VALUES ($1, 'setup', 'failed')`)
	setUp("the whole setup's rollback failed part way", false)
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestStoreGivesTheLatestRun(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool)
	ctx := t.Context()
	c, err := store.Create(ctx, validNew())
	if err != nil {
		t.Fatal(err)
	}
	worker := c.Nodes[1].ID
	latest := func(step string) *Activity {
		t.Helper()
		got, err := store.Get(ctx, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		all, err := store.List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got.Activity, all[0].Activity) {
			t.Errorf("%s: Get gives %+v and List %+v", step, got.Activity, all[0].Activity)
		}
		return got.Activity
	}
	exec := func(query string, args ...any) {
		t.Helper()
		// A moment apart, so each run is newer than the last
		time.Sleep(2 * time.Millisecond)
		if _, err := pool.Exec(ctx, query, append([]any{c.ID}, args...)...); err != nil {
			t.Fatal(err)
		}
	}

	if a := latest("no runs"); a != nil {
		t.Errorf("before any run: %+v", a)
	}
	exec(`INSERT INTO precheck_runs (cluster_id, status) VALUES ($1, 'running')`)
	// Checks that fail one count as failed only once they're done
	exec(`INSERT INTO precheck_results (run_id, node_id, position, check_id, title, status, message)
		SELECT id, $2, 0, 'swap', 'Swap', 'failed', 'Swap is on.' FROM precheck_runs WHERE cluster_id = $1`, worker)
	if a := latest("checking"); a == nil || a.Kind != "checks" || a.Status != "running" || a.NodeID != nil || a.FinishedAt != nil || a.ChecksFailed {
		t.Errorf("checking: %+v", a)
	}
	if _, err := pool.Exec(ctx, `UPDATE precheck_runs SET status = 'done', finished_at = now() WHERE cluster_id = $1`, c.ID); err != nil {
		t.Fatal(err)
	}
	if a := latest("checks found a failure"); a == nil || a.Status != "done" || !a.ChecksFailed {
		t.Errorf("checks found a failure: %+v", a)
	}
	// Whichever kind is newest, a node's own run as much as the cluster's
	exec(`INSERT INTO setup_runs (cluster_id, node_id, status, finished_at) VALUES ($1, $2, 'failed', now())`, worker)
	if a := latest("a worker's setup failed"); a == nil || a.Kind != "setup" || a.Status != "failed" || a.NodeID == nil || *a.NodeID != worker || a.FinishedAt == nil {
		t.Errorf("a worker's setup failed: %+v", a)
	}
	exec(`INSERT INTO setup_runs (cluster_id, kind, from_release, to_release, mode, status) VALUES ($1, 'upgrade', '1.37.3', '1.37.4', 'one-at-a-time', 'queued')`)
	if a := latest("upgrading"); a == nil || a.Kind != "upgrade" || *a.FromRelease != "1.37.3" || *a.ToRelease != "1.37.4" || a.Step != nil || a.ChecksFailed {
		t.Errorf("upgrading: %+v", a)
	}
	exec(`INSERT INTO rollbacks (cluster_id, node_id, step, then_delete, status) VALUES ($1, $2, 'setup', true, 'running')`, worker)
	if a := latest("removing a worker"); a == nil || a.Kind != "rollback" || *a.Step != "setup" || !a.ThenDelete || *a.NodeID != worker {
		t.Errorf("removing a worker: %+v", a)
	}
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestStoreSaysAConnectedClusterIsSetUp(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool)
	ctx := t.Context()
	if c, err := store.Create(ctx, validNew()); err != nil || c.Connected || c.SetUp {
		t.Fatalf("Create = Connected %v, SetUp %v, %v; want a cluster Velrod created, not set up yet", c.Connected, c.SetUp, err)
	}

	n := validNew()
	n.Name = "found"
	keys := []string{"AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl", "AAAAC3NzaC1lZDI1NTE5AAAAILYMx5ThlBUbQ9Tl5fb9lCnZ1Ep3Ov8xg0Nfvj/kSMDg"}
	for i := range n.Nodes {
		n.Nodes[i].Address = fmt.Sprintf("10.0.1.%d", i+1)
		n.Nodes[i].Connected = true
		key, _, _, _, err := ssh.ParseAuthorizedKey([]byte("ssh-ed25519 " + keys[i]))
		if err != nil {
			t.Fatal(err)
		}
		n.Nodes[i].HostKey = key
	}
	c, err := store.Create(ctx, n)
	if err != nil || !c.Connected || !c.SetUp {
		t.Fatalf("Create = Connected %v, SetUp %v, %v; want it connected and set up, with no setup of Velrod's", c.Connected, c.SetUp, err)
	}
	for _, node := range c.Nodes {
		if node.Status != nodes.StatusSetUp {
			t.Errorf("%s is %s, want set up", node.Name, node.Status)
		}
	}
	got, err := nodes.HostKeys(ctx, pool, c.ID)
	if err != nil || len(got) != len(c.Nodes) {
		t.Fatalf("HostKeys = %v, %v; want one for each node", got, err)
	}
	for i, node := range c.Nodes {
		if !bytes.Equal(got[node.ID].Marshal(), n.Nodes[i].HostKey.Marshal()) {
			t.Errorf("%s's host key is %s, want the one it presented", node.Name, ssh.FingerprintSHA256(got[node.ID]))
		}
	}
	if all, err := store.List(ctx); err != nil || len(all) != 2 || all[0].Connected || !all[1].Connected {
		t.Errorf("List = %+v, %v; want only the second connected", all, err)
	}
}
