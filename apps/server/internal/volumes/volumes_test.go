package volumes

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/metrics"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
)

func TestNormalize(t *testing.T) {
	id := uuid.New()
	for _, c := range []struct {
		name string
		n    New
		path string
		bad  []string
	}{
		{"a folder", New{Path: " /data/ "}, "/data", nil},
		{"on a node", New{Path: "/var/lib/postgresql", Node: &id}, "/var/lib/postgresql", nil},
		{"a disk", New{Path: "/data", Class: "fast", SizeGiB: 10}, "/data", nil},
		{"within /etc", New{Path: "/etc/grafana"}, "/etc/grafana", nil},
		{"no path", New{}, "", []string{"path"}},
		{"a relative path", New{Path: "data"}, "data", []string{"path"}},
		{"the root", New{Path: "/data/.."}, "/", []string{"path"}},
		{"all of /etc", New{Path: "/etc"}, "/etc", []string{"path"}},
		{"in /proc", New{Path: "/proc/1"}, "/proc/1", []string{"path"}},
		{"a colon", New{Path: "/a:b"}, "/a:b", []string{"path"}},
		{"a folder with a size", New{Path: "/data", SizeGiB: 5}, "/data", []string{"sizeGiB"}},
		{"a disk with none", New{Path: "/data", Class: "fast"}, "/data", []string{"sizeGiB"}},
		{"a disk on a node", New{Path: "/data", Class: "fast", SizeGiB: 1, Node: &id}, "/data", []string{"storageClass"}},
		{"one that's there, elsewhere", New{Path: "/data", Kept: &id, Node: &id}, "/data", []string{"volumeId"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var errs validation.Errors
			got := c.n.Normalize("", &errs)
			var bad []string
			for _, e := range errs {
				bad = append(bad, e.Field)
			}
			if got.Path != c.path || !slices.Equal(bad, c.bad) {
				t.Errorf("path %q, problems %+v", got.Path, errs)
			}
		})
	}
}

func TestMounts(t *testing.T) {
	a, b := uuid.New(), uuid.New()
	one, problem := Mounts(nil).With(a, "/data")
	if problem != "" {
		t.Fatal(problem)
	}
	two, _ := one.With(b, "/more")
	if !slices.Equal(two.IDs(), []uuid.UUID{a, b}) {
		t.Errorf("both: %+v", two)
	}
	// Moved, it keeps its place, and what it was moved from stays as it was
	if moved, problem := two.With(a, "/files"); problem != "" || moved[0] != (Mount{a, "/files"}) || two[0].Path != "/data" {
		t.Errorf("moved: %+v, %q, from %+v", moved, problem, two)
	}
	if same, problem := two.With(b, "/data"); problem != "is where another of its volumes is" || !slices.Equal(same, two) {
		t.Errorf("where the other is: %+v, %q", same, problem)
	}
	full := two
	for _, p := range []string{"/3", "/4", "/5"} {
		full, _ = full.With(uuid.New(), p)
	}
	if _, problem := full.With(uuid.New(), "/6"); problem != "is one more than the 5 volumes a service can have" {
		t.Errorf("a sixth: %q", problem)
	}
	if _, problem := full.With(a, "/6"); problem != "" {
		t.Errorf("moving one of five: %q", problem)
	}
	if left := two.Without(b); !slices.Equal(left, one) || left.Without(a) != nil {
		t.Errorf("without one: %+v, without both: %+v", left, left.Without(a))
	}
}

func TestClaimFor(t *testing.T) {
	id := uuid.MustParse("01a29500-0000-7000-8000-0000deadbeef")
	if got := claimFor("postgres", id); got != "postgres-deadbeef" {
		t.Errorf("claim %q", got)
	}
	if got := claimFor(strings.Repeat("a", 39)+"-bcdefgh", id); got != strings.Repeat("a", 39)+"-deadbeef" {
		t.Errorf("a long hostname's claim %q", got)
	}
}

// What's free is where the folders are: on the filesystem mounted closest above them
func TestFree(t *testing.T) {
	root, varLib, near := metrics.Filesystem{Path: "/", Size: 100, Used: 90}, metrics.Filesystem{Path: "/var/lib", Size: 1000, Used: 100}, metrics.Filesystem{Path: "/var/lib/vel", Size: 5000}
	for _, c := range []struct {
		name string
		list []metrics.Filesystem
		want int64
	}{
		{"one disk", []metrics.Filesystem{root}, 10},
		{"a disk of its own", []metrics.Filesystem{varLib, root}, 900},
		{"one whose name only starts the same", []metrics.Filesystem{root, near}, 10},
		{"not read yet", nil, 0},
	} {
		if size, got := disk(c.list); got != c.want || (size == 0) != (c.list == nil) {
			t.Errorf("%s: %d of %d free, want %d", c.name, got, size, c.want)
		}
	}
}

func kubeNode(name string, change ...func(*corev1.Node)) corev1.Node {
	n := corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{corev1.LabelHostname: name + ".lan"}}}
	n.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}
	n.Status.NodeInfo.Architecture = "amd64"
	n.Status.Allocatable = corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2"), corev1.ResourceMemory: resource.MustParse("2Gi")}
	for _, f := range change {
		f(&n)
	}
	return n
}

func TestSpots(t *testing.T) {
	cl := clusters.Cluster{}
	health := map[uuid.UUID]metrics.Health{}
	add := func(name string, free int64) {
		n := nodes.Node{ID: uuid.New(), Name: name}
		cl.Nodes = append(cl.Nodes, n)
		health[n.ID] = metrics.Health{Filesystems: []metrics.Filesystem{{Path: "/", Size: free}}}
	}
	for name, free := range map[string]int64{"cp-1": 900, "w-1": 100, "w-2": 300, "arm-1": 800, "full-1": 700, "down-1": 600, "drained-1": 500} {
		add(name, free)
	}
	have := []corev1.Node{
		kubeNode("cp-1", func(n *corev1.Node) {
			n.Spec.Taints = []corev1.Taint{{Key: "node-role.kubernetes.io/control-plane", Effect: corev1.TaintEffectNoSchedule}}
		}),
		kubeNode("w-1"), kubeNode("w-2"),
		kubeNode("arm-1", func(n *corev1.Node) { n.Status.NodeInfo.Architecture = "arm64" }),
		kubeNode("full-1"),
		kubeNode("down-1", func(n *corev1.Node) { n.Status.Conditions[0].Status = corev1.ConditionUnknown }),
		kubeNode("drained-1", func(n *corev1.Node) { n.Spec.Unschedulable = true }),
	}
	busy := func(phase corev1.PodPhase, memory string) corev1.Pod {
		return corev1.Pod{Spec: corev1.PodSpec{NodeName: "full-1", Containers: []corev1.Container{{Resources: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse(memory)}}}}}, Status: corev1.PodStatus{Phase: phase}}
	}
	// What's over asks for nothing any more
	pods := []corev1.Pod{busy(corev1.PodRunning, "1800Mi"), busy(corev1.PodSucceeded, "9Gi")}
	need := Need{CPU: 250, Memory: 512, Runs: func(arch string) bool { return arch == "amd64" }}

	list := spots(cl, have, pods, health, need)
	why := map[string]string{}
	for _, s := range list {
		why[s.Node.Name] = s.Problem
	}
	want := map[string]string{"cp-1": "takes no workloads", "w-1": "", "w-2": "", "arm-1": "is arm64, which the image isn't built for",
		"full-1": "has 248 of the 512 MiB of memory it needs left", "down-1": "isn't Ready", "drained-1": "is cordoned, so nothing new goes there"}
	for name, w := range want {
		if why[name] != w {
			t.Errorf("%s: %q, want %q", name, why[name], w)
		}
	}
	// Of those that can, the most free disk wins
	if s, ok := best(list); !ok || s.Node.Name != "w-2" || s.label != "w-2.lan" {
		t.Errorf("best is %+v", s)
	}
	// A CPU without AVX rules a node out only for what needs it, and only once Velrod has read it
	i := slices.IndexFunc(cl.Nodes, func(n nodes.Node) bool { return n.Name == "w-2" })
	health[cl.Nodes[i].ID] = metrics.Health{Filesystems: health[cl.Nodes[i].ID].Filesystems, AVX: new(false)}
	if s, _ := best(spots(cl, have, pods, health, need)); s.Node.Name != "w-2" {
		t.Errorf("without needing AVX, best is %+v", s)
	}
	need.AVX = true
	if s, _ := best(spots(cl, have, pods, health, need)); s.Node.Name != "w-1" {
		t.Errorf("needing AVX, best is %+v", s)
	}
	if off, err := unfit(spots(cl, have, pods, health, need)); err != nil || !slices.Equal(off, []string{"w-2.lan"}) {
		t.Errorf("it keeps off %v, %v", off, err)
	}
	only := clusters.Cluster{Nodes: cl.Nodes[i : i+1]}
	if _, err := unfit(spots(only, have, pods, health, need)); err == nil || !strings.Contains(err.Error(), "No node can run it: w-2 has a CPU without AVX") {
		t.Errorf("with that node alone: %v", err)
	}
	alone := spots(clusters.Cluster{Nodes: []nodes.Node{{Name: "cp-1"}}}, have, nil, nil, need)
	if _, ok := best(alone); ok {
		t.Error("a node that takes no workloads took a volume")
	}
	if err := noSpot(alone); err.Error() != "No node can take its volume: cp-1 takes no workloads." {
		t.Errorf("why not: %v", err)
	}
}

// run runs the script as it does on a node, on folders of the test's own.
func run(t *testing.T, folders, script, stdin string) (string, error) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "bash", "-c", "folders="+folders+"\n"+script)
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.Output()
	return string(out), err
}

func TestFolders(t *testing.T) {
	root := t.TempDir()
	// Something else is there too, which keeps what's above them
	if err := os.WriteFile(filepath.Join(root, "other"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	folders := filepath.Join(root, "velrod", "volumes")
	a, b, lost := uuid.NewString(), uuid.NewString(), uuid.NewString()
	if out, err := run(t, folders, foldersScript, a+" new\n"+b+" new\n"); err != nil || out != "=== ready\n" {
		t.Fatalf("made: %q, %v", out, err)
	}
	for path, want := range map[string]os.FileMode{filepath.Dir(folders): 0o700, folders: 0o700, filepath.Join(folders, a): 0o755} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != want {
			t.Errorf("%s is %v, %v, want %v", path, info.Mode(), err, want)
		}
	}
	if err := os.WriteFile(filepath.Join(folders, a, "file"), make([]byte, 100_000), 0o600); err != nil {
		t.Fatal(err)
	}
	// Made again, what's in them stays
	if out, err := run(t, folders, foldersScript, a+" made\n"+b+" new\n"); err != nil || out != "=== ready\n" {
		t.Errorf("again: %q, %v", out, err)
	}
	if _, err := os.Stat(filepath.Join(folders, a, "file")); err != nil {
		t.Error(err)
	}
	// One whose data is gone isn't made anew
	if out, err := run(t, folders, foldersScript, lost+" made\n"); err != nil || out != "=== missing\n"+lost+"\n" {
		t.Errorf("lost: %q, %v", out, err)
	}
	if _, err := os.Stat(filepath.Join(folders, lost)); !os.IsNotExist(err) {
		t.Errorf("an empty folder took its place: %v", err)
	}

	out, err := run(t, folders, usageScript, a+"\n"+lost+"\n"+b+"\n")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if err != nil || len(lines) != 2 || !strings.HasPrefix(lines[0], a+" 1") || !strings.HasPrefix(lines[1], b+" ") {
		t.Errorf("held: %q, %v", out, err)
	}

	if _, err := run(t, folders, "id="+a+"\n"+dropScript, ""); err != nil {
		t.Fatal(err)
	}
	// Nothing but a volume's own ID deletes anything
	for _, id := range []string{"", ".", "..", "*", b + "/..", "'' " + b} {
		if _, err := run(t, folders, "id='"+strings.ReplaceAll(id, "'", "")+"'\n"+dropScript, ""); err == nil {
			t.Errorf("%q deleted something", id)
		}
	}
	left, err := os.ReadDir(folders)
	if err != nil || len(left) != 1 || left[0].Name() != b {
		t.Errorf("left %v, %v", left, err)
	}
	if _, err := run(t, folders, "id="+lost+"\n"+dropScript, ""); err != nil {
		t.Errorf("one that's gone already: %v", err)
	}
	// The last takes the folders above it that are empty then
	if _, err := run(t, folders, "id="+b+"\n"+dropScript, ""); err != nil {
		t.Fatal(err)
	}
	if left, err := os.ReadDir(root); err != nil || len(left) != 1 || left[0].Name() != "other" {
		t.Errorf("above them %v, %v", left, err)
	}
}

// A claim that's gone has lost the disk Velrod didn't know, but one that can't be read hasn't
func TestLostClaim(t *testing.T) {
	for _, c := range []struct {
		name, reads string
		lost, fails bool
	}{
		{"there", "echo persistentvolumeclaim/files-1", false, false},
		{"gone", "true", true, false},
		{"unread", "echo 'Unable to connect to the server' >&2; return 1", false, true},
	} {
		script := `apply() { cat; }; namespace=shop
			k() { case "$*" in *"-o name") ` + c.reads + ` ;; esac; }` + "\n" + claimsScript + "claim files-1 '' made <<'VELROD'\nkind: PersistentVolumeClaim\nVELROD\n"
		out, err := exec.CommandContext(t.Context(), "bash", "-eo", "pipefail", "-c", script).Output()
		if lost := strings.Contains(string(out), "=== lost\nfiles-1\n"); lost != c.lost || (err != nil) != c.fails {
			t.Errorf("%s: lost %v, %v", c.name, lost, err)
		}
	}
}

// Velrod deletes its own PersistentVolumes, and has a class delete its disks, which can be local paths too
func TestRemove(t *testing.T) {
	id := uuid.NewString()
	for volume, want := range map[string][]string{
		"velrod-" + id: {"delete pvc files-1", "delete pv velrod-" + id},
		"pvc-9":        {`patch pv pvc-9 --type merge -p {"spec":{"persistentVolumeReclaimPolicy":"Delete"}}`, "delete pvc files-1"},
	} {
		// What there is until it's deleted, and what was asked of it, on stderr
		script := `k() { case "$*" in
			"get pv -l"*) echo ` + volume + ` ;; "get pv ` + volume + `"*name*jsonpath*|"get pv ` + volume + ` --ignore-not-found -o jsonpath"*) echo ` + volume + ` ;;
			*spec.local.path*) echo /somewhere ;; *delete*|patch*) echo "$*" >&2 ;; esac; }
			namespace=shop claim=files-1 id=` + id + ` folder=velrod-` + id + "\n" + removeScript
		cmd := exec.CommandContext(t.Context(), "bash", "-eo", "pipefail", "-c", script)
		var did strings.Builder
		cmd.Stderr = &did
		if err := cmd.Run(); err != nil {
			t.Fatalf("%s: %v, %s", volume, err, did.String())
		}
		for _, w := range want {
			if !strings.Contains(did.String(), w) {
				t.Errorf("%s without %q: %s", volume, w, did.String())
			}
		}
		if volume == "pvc-9" && strings.Contains(did.String(), "delete pv ") {
			t.Errorf("deleted a class's PersistentVolume itself, which leaves its disk: %s", did.String())
		}
	}
}

// Disks are written again as they were, but bound to their claim by name alone, as its UID is another's by then
func TestDiskOf(t *testing.T) {
	disk, err := diskOf([]byte(`{"apiVersion": "v1", "kind": "PersistentVolume", "metadata": {"name": "pvc-1", "uid": "x", "resourceVersion": "9",
		"annotations": {"pv.kubernetes.io/provisioned-by": "ebs"}, "labels": {"velrod.dev/volume": "a"}},
		"spec": {"claimRef": {"kind": "PersistentVolumeClaim", "namespace": "shop", "name": "files", "uid": "y", "resourceVersion": "8"},
			"csi": {"driver": "ebs", "volumeHandle": "vol-1"}, "persistentVolumeReclaimPolicy": "Retain"}, "status": {"phase": "Bound"}}`))
	if err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(disk)
	for _, want := range []string{`"volumeHandle":"vol-1"`, `"provisioned-by`, `"name":"files"`, `"velrod.dev/volume":"a"`} {
		if !strings.Contains(strings.ReplaceAll(string(got), "pv.kubernetes.io/", `"`), want) {
			t.Errorf("without %s: %s", want, got)
		}
	}
	for _, gone := range []string{`"uid"`, "resourceVersion", "Bound"} {
		if strings.Contains(string(got), gone) {
			t.Errorf("with %s: %s", gone, got)
		}
	}
}
