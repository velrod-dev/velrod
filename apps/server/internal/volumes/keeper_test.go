package volumes

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/database/databasetest"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/kube"
	"github.com/velrod-dev/velrod/apps/server/internal/metrics"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
)

// lab is a cluster of cp-1, w-1 and w-2, set up, with a service in it, whose servers answer as says says.
type lab struct {
	pool    *pgxpool.Pool
	store   *Store
	keeper  *Keeper
	cl      clusters.Cluster
	taker   Taker
	clients *fake.Clientset
	// ran is what ran, as "where: script" with its input after it, and says what each answers, by what's in it
	mu   sync.Mutex
	ran  []string
	says map[string]remote.Output
	// saysAt is what each server answers, by its name, whatever it's asked
	saysAt map[string]remote.Output
	down   map[string]bool
	// disks are folders that stand in for servers' volume folders, by server, where scripts that work in those run for real
	disks map[string]string
}

func newLab(t *testing.T) *lab {
	t.Helper()
	l := &lab{pool: databasetest.NewMigrated(t), says: map[string]remote.Output{}, down: map[string]bool{}}
	inserter, err := jobs.NewClient(l.pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	node := func(role nodes.Role, name string) nodes.New {
		return nodes.New{Role: role, Name: name, Address: name + ".example.com", SSHPort: 22, SSHUser: "root"}
	}
	if l.cl, err = clusters.NewStore(l.pool).Create(t.Context(), clusters.New{Name: "Lab", KubernetesVersion: "1.37", ContainerRuntime: clusters.RuntimeContainerd,
		CNI: clusters.CNIFlannel, PodNetworkCIDR: "10.244.0.0/16", ServiceCIDR: "10.96.0.0/12", DNSDomain: "cluster.local",
		Nodes: []nodes.New{node(nodes.RoleControlPlane, "cp-1"), node(nodes.RoleWorker, "w-1"), node(nodes.RoleWorker, "w-2")}}); err != nil {
		t.Fatal(err)
	}
	l.cl.SetUp = true
	l.store = NewStore(l.pool, inserter)
	l.keeper = NewKeeper(l.store, l)
	free := map[string]int64{"cp-1": 900, "w-1": 100, "w-2": 300}
	l.keeper.health = func(context.Context, uuid.UUID) (map[uuid.UUID]metrics.Health, error) {
		out := map[uuid.UUID]metrics.Health{}
		for _, n := range l.cl.Nodes {
			out[n.ID] = metrics.Health{Filesystems: []metrics.Filesystem{{Path: "/", Size: free[n.Name]}}}
		}
		return out, nil
	}
	cp := kubeNode("cp-1", func(n *corev1.Node) { n.Spec.Taints = []corev1.Taint{{Effect: corev1.TaintEffectNoSchedule}} })
	w1, w2 := kubeNode("w-1"), kubeNode("w-2")
	l.clients = fake.NewClientset(&cp, &w1, &w2)
	l.taker = l.service(t, "Files")
	return l
}

// service adds a service named name to the project shop, which it makes.
func (l *lab) service(t *testing.T, name string) Taker {
	t.Helper()
	s := Taker{Cluster: l.cl.ID, Name: name, Hostname: strings.ToLower(name)}
	if err := l.pool.QueryRow(t.Context(), `WITH made AS (INSERT INTO projects (name) VALUES ('Shop') ON CONFLICT DO NOTHING RETURNING id),
			env AS (INSERT INTO environments (project_id, name, cluster_id, namespace) SELECT id, 'production', $1, 'shop-production' FROM made RETURNING id, project_id),
			e AS (SELECT * FROM env UNION SELECT id, project_id FROM environments),
			s AS (INSERT INTO services (project_id, name, hostname) SELECT project_id, $2, $3 FROM e RETURNING id)
		INSERT INTO service_settings (service_id, environment_id, settings) SELECT s.id, e.id, '{}' FROM s, e RETURNING service_id, environment_id`,
		l.cl.ID, name, s.Hostname).Scan(&s.ID, &s.Environment); err != nil {
		t.Fatal(err)
	}
	return s
}

func (l *lab) add(t *testing.T, to Taker, n New) (Mount, error) {
	t.Helper()
	var errs validation.Errors
	n = n.Normalize("", &errs)
	err := pgx.BeginFunc(t.Context(), l.pool, func(tx pgx.Tx) error {
		if err := Add(t.Context(), tx, to, n, "", &errs); err != nil {
			return err
		}
		return errs.Err()
	})
	return Mount{Volume: n.ID, Path: n.Path}, err
}

func (l *lab) node(name string) *uuid.UUID {
	i := slices.IndexFunc(l.cl.Nodes, func(n nodes.Node) bool { return n.Name == name })
	return &l.cl.Nodes[i].ID
}

// at is a login to the server named name, which runs nothing but what works on a stand-in disk.
type at struct {
	l    *lab
	name string
}

func (a at) Run(ctx context.Context, cmd string, stdin io.Reader) (remote.Output, error) {
	if cmd == "id -u" {
		return remote.Output{Stdout: []byte("0\n")}, nil
	}
	in := ""
	if stdin != nil {
		raw, _ := io.ReadAll(stdin)
		in = string(raw)
	}
	a.l.mu.Lock()
	defer a.l.mu.Unlock()
	a.l.ran = append(a.l.ran, a.name+": "+cmd+"\n<"+in)
	if out, ok := a.l.saysAt[a.name]; ok {
		return out, nil
	}
	for has, out := range a.l.says {
		if strings.Contains(cmd, has) {
			return out, nil
		}
	}
	if a.l.disks[a.name] != "" && strings.Contains(cmd, "folders="+foldersPath) {
		var printed bytes.Buffer
		out, err := a.shell(ctx, cmd, strings.NewReader(in), &printed)
		out.Stdout = printed.Bytes()
		return out, err
	}
	return remote.Output{Stdout: []byte("=== ready\n")}, nil
}

func (a at) Stream(ctx context.Context, cmd string, stdin io.Reader, stdout io.Writer) (remote.Output, error) {
	return a.shell(ctx, cmd, stdin, stdout)
}

// shell runs the command here, on the server's stand-in disk.
func (a at) shell(ctx context.Context, cmd string, stdin io.Reader, stdout io.Writer) (remote.Output, error) {
	var stderr bytes.Buffer
	run := exec.CommandContext(ctx, "sh", "-c", strings.ReplaceAll(cmd, foldersPath, a.l.disks[a.name]))
	run.Stdin, run.Stdout, run.Stderr = stdin, stdout, &stderr
	// What it started may hold its output open, as may a pipe nothing more comes through
	run.WaitDelay = time.Second
	err := run.Run()
	if ctx.Err() != nil {
		return remote.Output{}, ctx.Err()
	}
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		return remote.Output{Stderr: stderr.Bytes(), ExitCode: exit.ExitCode()}, nil
	}
	return remote.Output{Stderr: stderr.Bytes()}, err
}

func (at) DialContext(context.Context, string, string) (net.Conn, error) {
	return nil, errors.New("no network")
}
func (at) Close() error { return nil }

func (l *lab) LogInTo(ctx context.Context, _ clusters.Cluster, n nodes.Node) (*remote.RootLogin, error) {
	if l.down[n.Name] {
		return nil, &kube.LoginError{Reason: "Velrod couldn't log in to " + n.Name + "."}
	}
	return remote.NewRootLogin(ctx, at{l, n.Name}, "root")
}

func (l *lab) LogIn(ctx context.Context, cl clusters.Cluster) (*remote.RootLogin, error) {
	return l.LogInTo(ctx, cl, cl.Nodes[0])
}
func (l *lab) Root(ctx context.Context) (*remote.RootLogin, error) { return l.LogIn(ctx, l.cl) }

func (l *lab) Connect(context.Context, clusters.Cluster, kube.Account) (*kube.Conn, error) {
	return &kube.Conn{Clients: l.clients}, nil
}

func (l *lab) ensure(t *testing.T, ids ...uuid.UUID) ([]Volume, error) {
	t.Helper()
	l.ran = nil
	return l.keeper.Ensure(t.Context(), l.clients, l, l.cl, ids, Need{CPU: 100, Memory: 128}, func(string) {})
}

func TestEnsure(t *testing.T) {
	l := newLab(t)
	one, err := l.add(t, l.taker, New{Path: "/data"})
	if err != nil {
		t.Fatal(err)
	}
	two, err := l.add(t, l.taker, New{Path: "/more"})
	if err != nil {
		t.Fatal(err)
	}
	// Both go where there's the most room, of the nodes that take workloads
	list, err := l.ensure(t, one.Volume, two.Volume)
	if err != nil {
		t.Fatal(err)
	}
	if len(l.ran) != 2 || !strings.HasPrefix(l.ran[0], "w-2: ") || !strings.Contains(l.ran[0], one.Volume.String()+" new\n"+two.Volume.String()+" new\n") || !strings.HasPrefix(l.ran[1], "cp-1: ") {
		t.Fatalf("ran %q", l.ran)
	}
	for _, want := range []string{"path: " + Folder(one.Volume), "- w-2.lan", "persistentVolumeReclaimPolicy: Retain", "volumeName: velrod-" + two.Volume.String(), "namespace: shop-production"} {
		if !strings.Contains(l.ran[1], want) {
			t.Errorf("without %q: %s", want, l.ran[1])
		}
	}
	if v, _ := l.store.Get(t.Context(), one.Volume); !v.Made || v.NodeName != "w-2" || !list[0].Made || list[1].NodeName != "w-2" {
		t.Errorf("made %+v", v)
	}

	// From then on it stays there, however full, and its folder has to be there
	w2 := kubeNode("w-2", func(n *corev1.Node) { n.Status.Allocatable = nil })
	if err := l.clients.Tracker().Update(corev1.SchemeGroupVersion.WithResource("nodes"), &w2, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := l.ensure(t, one.Volume); err != nil || !strings.Contains(l.ran[0], one.Volume.String()+" made\n") {
		t.Errorf("again: %v, ran %q", err, l.ran)
	}
	l.says["=== missing"] = remote.Output{Stdout: []byte("=== missing\n" + one.Volume.String() + "\n")}
	if _, err := l.ensure(t, one.Volume); err == nil || !strings.HasPrefix(err.Error(), "The folder of Files data is gone from w-2: "+Folder(one.Volume)) || len(l.ran) != 1 {
		t.Errorf("without its folder: %v, ran %d", err, len(l.ran))
	}
	delete(l.says, "=== missing")
	l.says["=== leaving"] = remote.Output{Stdout: []byte("=== leaving\nfiles-1\n")}
	if _, err := l.ensure(t, one.Volume); err == nil || !strings.HasPrefix(err.Error(), "Someone deleted its volume's claim, files-1,") {
		t.Errorf("with its claim leaving: %v", err)
	}
	delete(l.says, "=== leaving")

	// Its node can't take it now, which waiting for a place says too late
	for problem, change := range map[string]func(*corev1.Node){
		"isn't Ready": func(n *corev1.Node) { n.Status.Conditions[0].Status = corev1.ConditionUnknown },
		"is cordoned": func(n *corev1.Node) { n.Spec.Unschedulable = true },
	} {
		w2 := kubeNode("w-2", change)
		if err := l.clients.Tracker().Update(corev1.SchemeGroupVersion.WithResource("nodes"), &w2, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := l.ensure(t, one.Volume); err == nil || !strings.HasPrefix(err.Error(), "w-2, which holds its data, "+problem) || len(l.ran) != 0 {
			t.Errorf("%s: %v, ran %d", problem, err, len(l.ran))
		}
	}
	if _, err := l.ensure(t, uuid.New()); err == nil || !strings.Contains(err.Error(), "was deleted") {
		t.Errorf("one that's gone: %v", err)
	}
}

// A service's volumes are all on one node, whichever it was given
func TestOneNode(t *testing.T) {
	l := newLab(t)
	if _, err := l.add(t, l.taker, New{Path: "/data", Node: l.node("w-1")}); err != nil {
		t.Fatal(err)
	}
	if _, err := l.add(t, l.taker, New{Path: "/more", Node: l.node("w-2")}); err == nil || !strings.Contains(err.Error(), "nodeId must be w-1, where the service's Files data is") {
		t.Errorf("on another node: %v", err)
	}
	if _, err := l.add(t, l.taker, New{Path: "/more", Node: new(uuid.New())}); err == nil {
		t.Error("on a node of no cluster")
	}
	// One with no node yet follows the other
	m, err := l.add(t, l.taker, New{Path: "/more"})
	if err != nil {
		t.Fatal(err)
	}
	list, _ := l.store.List(t.Context())
	ids := []uuid.UUID{list[0].ID, m.Volume}
	if _, err := l.ensure(t, ids...); err != nil {
		t.Fatal(err)
	}
	if v, _ := l.store.Get(t.Context(), m.Volume); v.NodeName != "w-1" {
		t.Errorf("on %q", v.NodeName)
	}
}

// Keeping disks one after another, a cluster that's slow to answer gets further with each try
func TestKeepGoesOn(t *testing.T) {
	l := newLab(t)
	var ids []uuid.UUID
	for _, path := range []string{"/a", "/b", "/c"} {
		m, err := l.add(t, l.taker, New{Path: path, Class: "fast", SizeGiB: 1})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, m.Volume)
	}
	if _, err := l.ensure(t, ids...); err != nil {
		t.Fatal(err)
	}
	disk := func(id uuid.UUID) remote.Output {
		return remote.Output{Stdout: []byte("=== disk " + id.String() + "\n" + `{"metadata": {"name": "pvc-` + id.String()[30:] + `"}}` + "\n")}
	}
	slow := remote.Output{ExitCode: 1, Stderr: []byte("Unable to connect to the server: net/http: request canceled")}
	try := func(answers map[int]remote.Output) (bool, error, int) {
		for i, id := range ids {
			l.says["ids="+id.String()] = slow
			if out, ok := answers[i]; ok {
				l.says["ids="+id.String()] = out
			}
		}
		l.ran = nil
		kept, err := l.keeper.Keep(t.Context(), l, ids)
		return kept, err, len(l.ran)
	}
	if kept, err, _ := try(nil); kept || err == nil {
		t.Errorf("when none answers: %v, %v", kept, err)
	}
	// Whichever it asks for first is kept, and the time that then runs out is no failure
	all := map[int]remote.Output{0: disk(ids[0]), 1: disk(ids[1]), 2: disk(ids[2])}
	if kept, err, ran := try(map[int]remote.Output{0: all[0]}); kept || err != nil || ran != 2 {
		t.Errorf("after one: %v, %v, asked %d times", kept, err, ran)
	}
	if kept, err, ran := try(all); !kept || err != nil || ran != 2 {
		t.Errorf("the rest: %v, %v, asked %d times", kept, err, ran)
	}
}

// A new volume goes where one its service doesn't mount now is, however little room is left, or it could never mount both
func TestFollowsUnmounted(t *testing.T) {
	l := newLab(t)
	if _, err := l.add(t, l.taker, New{Path: "/data", Node: l.node("w-1")}); err != nil {
		t.Fatal(err)
	}
	m, err := l.add(t, l.taker, New{Path: "/more"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.ensure(t, m.Volume); err != nil {
		t.Fatal(err)
	}
	if v, _ := l.store.Get(t.Context(), m.Volume); v.NodeName != "w-1" {
		t.Errorf("on %q, while w-2 has more room", v.NodeName)
	}
	// Five is the most it has, mounted or not
	for _, path := range []string{"/3", "/4", "/5"} {
		if _, err := l.add(t, l.taker, New{Path: path}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := l.add(t, l.taker, New{Path: "/6"}); err == nil || !strings.Contains(err.Error(), "is one more than the 5 volumes a service can have") {
		t.Errorf("a sixth: %v", err)
	}
}

// A StorageClass's disk needs no node, and once Velrod knows it, is written again as it was
func TestDisks(t *testing.T) {
	l := newLab(t)
	m, err := l.add(t, l.taker, New{Path: "/data", Class: "fast", SizeGiB: 10})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.ensure(t, m.Volume); err != nil || len(l.ran) != 1 || !strings.Contains(l.ran[0], "storage: 10Gi") || !strings.Contains(l.ran[0], "storageClassName: fast") || strings.Contains(l.ran[0], "=== volume\napi") {
		t.Fatalf("first: %v, ran %q", err, l.ran)
	}
	// Until the class makes it, there's nothing to keep, and once it has, Velrod can't tell what was lost if the claim is
	if kept, err := l.keeper.Keep(t.Context(), l, []uuid.UUID{m.Volume}); kept || err != nil {
		t.Errorf("before there's a disk: kept %v, %v", kept, err)
	}
	if _, err := l.ensure(t, m.Volume); err != nil || !strings.Contains(l.ran[0], `made'\'' '\'''\'' <<`) {
		t.Errorf("made before: %v, ran %q", err, l.ran)
	}
	v, _ := l.store.Get(t.Context(), m.Volume)
	l.says["=== lost"] = remote.Output{Stdout: []byte("=== lost\n" + v.Claim + "\n")}
	if _, err := l.ensure(t, m.Volume); err == nil || !strings.HasPrefix(err.Error(), "The cluster lost the disk of Files data before Velrod knew which it was.") {
		t.Errorf("with its claim lost: %v", err)
	}
	delete(l.says, "=== lost")
	pv, _ := json.Marshal(map[string]any{"metadata": map[string]any{"name": "pvc-9", "uid": "x"}, "spec": map[string]any{"csi": map[string]any{"driver": "fast", "volumeHandle": "vol-9"},
		"claimRef": map[string]any{"namespace": v.Namespace, "name": v.Claim, "uid": "y"}}})
	summary := fmt.Sprintf(`{"pods": [{"volume": [{"name": "tmp", "usedBytes": 1}, {"pvcRef": {"name": %q, "namespace": %q}, "usedBytes": 2048, "capacityBytes": 4096}]}]}`, v.Claim, v.Namespace)
	l.says["=== disk"] = remote.Output{Stdout: []byte("=== disk " + v.ID.String() + "\n" + string(pv) + "\n=== node w-1\n" + summary + "\n=== node w-2\n")}
	if kept, err := l.keeper.Keep(t.Context(), l, []uuid.UUID{m.Volume}); !kept || err != nil {
		t.Errorf("once there is: kept %v, %v", kept, err)
	}
	l.ran = nil
	if kept, err := l.keeper.Keep(t.Context(), l, []uuid.UUID{m.Volume}); !kept || err != nil || len(l.ran) != 0 {
		t.Errorf("kept already: %v, %v, ran %q", kept, err, l.ran)
	}
	if err := l.keeper.Look(t.Context(), l.cl); err != nil {
		t.Fatal(err)
	}
	if v, _ = l.store.Get(t.Context(), m.Volume); v.Used == nil || *v.Used != 2048 || v.Capacity == nil || *v.Capacity != 4096 || v.disk == nil {
		t.Errorf("looked at: %+v", v)
	}
	if _, err := l.ensure(t, m.Volume); err != nil || !strings.Contains(l.ran[0], "volumeHandle: vol-9") || !strings.Contains(l.ran[0], "volumeName: pvc-9") {
		t.Errorf("again: %v, ran %q", err, l.ran)
	}

	getter := clusters.NewStore(l.pool)
	if _, err := l.keeper.Grow(t.Context(), getter, m.Volume, 10); err == nil || !strings.Contains(err.Error(), "can only grow") {
		t.Errorf("to its own size: %v", err)
	}
	l.says["patch pvc"] = remote.Output{ExitCode: 1, Stderr: []byte("Error from server (Forbidden): only dynamically provisioned pvc can be resized")}
	if _, err := l.keeper.Grow(t.Context(), getter, m.Volume, 20); err == nil || !strings.HasPrefix(err.Error(), "The cluster didn't make it larger: ") {
		t.Errorf("where it can't: %v", err)
	}
	delete(l.says, "patch pvc")
	if v, err := l.keeper.Grow(t.Context(), getter, m.Volume, 20); err != nil || v.SizeGiB != 20 {
		t.Errorf("grown: %+v, %v", v, err)
	}
	// A request that was overtaken by a larger one says so last
	if err := l.store.grown(t.Context(), m.Volume, 15); err != nil {
		t.Fatal(err)
	}
	if v, _ := l.store.Get(t.Context(), m.Volume); v.SizeGiB != 20 {
		t.Errorf("back to %d GiB", v.SizeGiB)
	}
}

func TestLookAtFolders(t *testing.T) {
	l := newLab(t)
	m, err := l.add(t, l.taker, New{Path: "/data", Node: l.node("w-1")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.ensure(t, m.Volume); err != nil {
		t.Fatal(err)
	}
	l.says["du -sxB1"] = remote.Output{Stdout: []byte(m.Volume.String() + " 40960\nnonsense\n")}
	if err := l.keeper.Look(t.Context(), l.cl); err != nil {
		t.Fatal(err)
	}
	v, _ := l.store.Get(t.Context(), m.Volume)
	if v.Used == nil || *v.Used != 40960 || v.Capacity != nil || v.ReadAt == nil {
		t.Errorf("looked at: %+v", v)
	}
	// Its disk is the node's, whose size is known once Velrod has read the node
	if _, err := l.pool.Exec(t.Context(), `INSERT INTO node_health (node_id, filesystems) VALUES ($1, '[{"path": "/", "size": 1000, "used": 10}, {"path": "/var/lib", "size": 5000, "used": 20}]')`, *v.NodeID); err != nil {
		t.Fatal(err)
	}
	if v, _ = l.store.Get(t.Context(), m.Volume); v.Capacity == nil || *v.Capacity != 5000 {
		t.Errorf("its disk holds %v, want the 5000 of the one mounted deepest", v.Capacity)
	}
	// What can't be read keeps what was, and holds up nothing else
	other, err := l.add(t, l.service(t, "Other"), New{Path: "/data", Node: l.node("w-2")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.ensure(t, other.Volume); err != nil {
		t.Fatal(err)
	}
	l.down["w-1"] = true
	l.says["du -sxB1"] = remote.Output{Stdout: []byte(other.Volume.String() + " 8192\n")}
	if err := l.keeper.Look(t.Context(), l.cl); err == nil {
		t.Error("read a node that's down")
	}
	for id, want := range map[uuid.UUID]int64{m.Volume: 40960, other.Volume: 8192} {
		if v, _ := l.store.Get(t.Context(), id); v.Used == nil || *v.Used != want {
			t.Errorf("with w-1 down: %+v, want %d", v, want)
		}
	}
	// Only those asked for are read, as after a deploy
	if l.ran = nil; l.keeper.LookAt(t.Context(), l.cl, []uuid.UUID{other.Volume}) != nil || len(l.ran) != 1 || !strings.HasPrefix(l.ran[0], "w-2: ") {
		t.Errorf("ran %q", l.ran)
	}
}

func TestDeleteVolume(t *testing.T) {
	l := newLab(t)
	m, err := l.add(t, l.taker, New{Path: "/data", Node: l.node("w-1")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.ensure(t, m.Volume); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	// A node that holds data doesn't leave, but may once that's to go anyway
	leave := func() error {
		return pgx.BeginFunc(ctx, l.pool, func(tx pgx.Tx) error { return Leave(ctx, tx, scope.Scope{Cluster: l.cl.ID, Node: l.node("w-1")}) })
	}
	if held, ok := errors.AsType[*HeldError](leave()); !ok || !slices.Equal(held.Volumes, []string{"Files data"}) {
		t.Errorf("w-1 leaves with %+v", held)
	}
	if err := pgx.BeginFunc(ctx, l.pool, func(tx pgx.Tx) error { return Leave(ctx, tx, scope.Scope{Cluster: l.cl.ID}) }); err != nil {
		t.Errorf("a cluster Velrod made goes whole: %v", err)
	}
	if _, err := l.store.Delete(ctx, m.Volume); err != nil {
		t.Fatal(err)
	}
	if err := leave(); err != nil {
		t.Errorf("w-1 leaving with one that's being deleted: %v", err)
	}

	worker := NewDeleteWorker(l.keeper, setUp{l})
	work := func() error {
		return worker.Work(ctx, &river.Job[DeleteArgs]{Args: DeleteArgs{VolumeID: m.Volume}})
	}
	l.down["w-1"] = true
	if err := work(); err == nil {
		t.Fatal("deleted from a node that's down")
	}
	if v, _ := l.store.Get(ctx, m.Volume); v.Problem != "Velrod couldn't log in to w-1. Velrod will try again." || !v.Deleting {
		t.Errorf("problem %q", v.Problem)
	}
	delete(l.down, "w-1")
	l.ran = nil
	if err := work(); err != nil {
		t.Fatal(err)
	}
	// Its claim first, so nothing uses the folder by the time it goes
	if len(l.ran) != 2 || !strings.HasPrefix(l.ran[0], "cp-1: ") || !strings.HasPrefix(l.ran[1], "w-1: ") || !strings.Contains(l.ran[1], "id="+m.Volume.String()) {
		t.Errorf("ran %q", l.ran)
	}
	if _, err := l.store.Get(ctx, m.Volume); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleted: %v", err)
	}
	if err := work(); err != nil {
		t.Errorf("again: %v", err)
	}

	// Rolling an upgrade back to before then brings its objects back, which go again
	l.ran = nil
	if err := l.keeper.Undone(ctx, l.cl, time.Now().Add(-time.Hour)); err != nil || len(l.ran) != 1 || !strings.Contains(l.ran[0], m.Volume.String()) {
		t.Errorf("undone: %v, ran %q", err, l.ran)
	}
	if l.ran = nil; l.keeper.Undone(ctx, l.cl, time.Now().Add(time.Hour)) != nil || len(l.ran) != 0 {
		t.Errorf("nothing deleted since, yet ran %q", l.ran)
	}
}

// setUp gives the lab's cluster.
type setUp struct{ l *lab }

func (s setUp) Get(context.Context, uuid.UUID) (clusters.Cluster, error) { return s.l.cl, nil }

func TestRemoveOf(t *testing.T) {
	l := newLab(t)
	made, err := l.add(t, l.taker, New{Path: "/data", Node: l.node("w-1")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.ensure(t, made.Volume); err != nil {
		t.Fatal(err)
	}
	l.down["w-1"] = true
	if err := l.keeper.RemoveOf(t.Context(), l.cl, l.taker.Environment); err == nil || !strings.HasPrefix(err.Error(), "Velrod couldn't delete the volume Files data: Velrod couldn't log in to w-1.") {
		t.Errorf("with its node down: %v", err)
	}
	delete(l.down, "w-1")
	if err := l.keeper.RemoveOf(t.Context(), l.cl, l.taker.Environment); err != nil {
		t.Fatal(err)
	}
	if list, _ := l.store.List(t.Context()); len(list) != 0 {
		t.Errorf("left %+v", list)
	}
}

// Upgrades stop each service with a volume that runs, for as long as its node's away
func TestTied(t *testing.T) {
	l := newLab(t)
	ctx := t.Context()
	release := func(s Taker, status, settings string) {
		t.Helper()
		if _, err := l.pool.Exec(ctx, `INSERT INTO releases (service_id, environment_id, number, status, settings) VALUES ($1, $2, 1, $3, $4)`, s.ID, s.Environment, status, settings); err != nil {
			t.Fatal(err)
		}
	}
	const mounts = `{"mounts": [{"volume": "01a29500-0000-7000-8000-00000000000a", "path": "/data"}]}`
	release(l.taker, "live", mounts)
	release(l.service(t, "Web"), "live", `{}`)
	release(l.service(t, "Broken"), "failed", mounts)
	stopped := l.service(t, "Stopped")
	release(stopped, "live", mounts)
	if _, err := l.pool.Exec(ctx, `UPDATE service_settings SET stopped = true WHERE service_id = $1`, stopped.ID); err != nil {
		t.Fatal(err)
	}
	if tied, err := Tied(ctx, l.pool, l.cl.ID); err != nil || !slices.Equal(tied, []string{"Files in Shop"}) {
		t.Errorf("tied %q, %v", tied, err)
	}
}

// A node someone picked that lacks what the service needs is refused before anything's made there
func TestPickedNodeLacks(t *testing.T) {
	l := newLab(t)
	m, err := l.add(t, l.taker, New{Path: "/data", Node: l.node("w-1")})
	if err != nil {
		t.Fatal(err)
	}
	l.keeper.health = func(context.Context, uuid.UUID) (map[uuid.UUID]metrics.Health, error) {
		return map[uuid.UUID]metrics.Health{*l.node("w-1"): {AVX: new(false)}}, nil
	}
	ensure := func(need Need) error {
		_, err := l.keeper.Ensure(t.Context(), l.clients, l, l.cl, []uuid.UUID{m.Volume}, need, func(string) {})
		return err
	}
	if err := ensure(Need{AVX: true}); err == nil || !strings.HasPrefix(err.Error(), "It can't run on w-1, which has a CPU without AVX") {
		t.Errorf("needing AVX: %v", err)
	}
	if v, _ := l.store.Get(t.Context(), m.Volume); v.Made {
		t.Error("it was made all the same")
	}
	if err := ensure(Need{}); err != nil {
		t.Errorf("not needing it: %v", err)
	}
}
