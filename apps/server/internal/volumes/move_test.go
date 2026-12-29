package volumes

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	corev1 "k8s.io/api/core/v1"

	"github.com/velrod-dev/velrod/apps/server/internal/remote"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
)

// moving is a lab with one volume made on w-1, whose servers have disks, and a release that moves it to w-2.
type moving struct {
	*lab
	volume uuid.UUID
	move   Move
	said   []string
}

func newMoving(t *testing.T) *moving {
	t.Helper()
	l := newLab(t)
	l.disks = map[string]string{}
	for _, name := range []string{"w-1", "w-2"} {
		l.disks[name] = filepath.Join(t.TempDir(), "volumes")
		if err := os.MkdirAll(l.disks[name], 0o700); err != nil {
			t.Fatal(err)
		}
		// As dropping the last volume deletes the folders it leaves empty, up to the disk's own
		if err := os.WriteFile(filepath.Join(filepath.Dir(l.disks[name]), "disk"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	added, err := l.add(t, l.taker, New{Path: "/data", Node: l.node("w-1")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.ensure(t, added.Volume); err != nil {
		t.Fatal(err)
	}
	m := &moving{lab: l, volume: added.Volume, move: Move{Service: l.taker.ID, Node: *l.node("w-2")}}
	m.move.Release = m.release(t, 1)
	return m
}

// release adds a release of the service that's deploying.
func (m *moving) release(t *testing.T, number int) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := m.pool.QueryRow(t.Context(), `INSERT INTO releases (service_id, environment_id, number, status, settings) VALUES ($1, $2, $3, 'deploying', '{}') RETURNING id`,
		m.taker.ID, m.taker.Environment, number).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func (m *moving) ends(t *testing.T, release uuid.UUID) {
	t.Helper()
	if _, err := m.pool.Exec(t.Context(), `UPDATE releases SET status = 'failed' WHERE id = $1`, release); err != nil {
		t.Fatal(err)
	}
}

// at is a path in the volume's folder on the server.
func (m *moving) at(node string, path ...string) string {
	return filepath.Join(append([]string{m.disks[node], m.volume.String()}, path...)...)
}

func (m *moving) write(t *testing.T, node, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(m.at(node, path)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.at(node, path), []byte(text), 0o640); err != nil {
		t.Fatal(err)
	}
}

func (m *moving) run(ctx context.Context) error {
	m.said = nil
	return m.keeper.Move(ctx, m.cl, m.move, func(line string) { m.said = append(m.said, line) })
}

func (m *moving) isOn(t *testing.T, want string) {
	t.Helper()
	if v, err := m.store.Get(t.Context(), m.volume); err != nil || v.NodeName != want {
		t.Errorf("on %q, want %q, %v", v.NodeName, want, err)
	}
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// A volume's whole folder reaches the other node as it is, and what it leaves goes once the release that moved it is over
func TestMove(t *testing.T) {
	m := newMoving(t)
	ctx := t.Context()
	m.write(t, "w-1", "base/1/16384", strings.Repeat("rows", 100_000))
	m.write(t, "w-1", "-rf", "a name like a flag")
	m.write(t, "w-1", "two\nlines and  spaces", "a name with a line break")
	m.write(t, "w-1", "empty", "")
	for _, make := range []func() error{
		func() error { return os.Link(m.at("w-1", "base/1/16384"), m.at("w-1", "linked")) },
		func() error { return os.Symlink("base/1/16384", m.at("w-1", "link")) },
		func() error { return os.Symlink("/nowhere", m.at("w-1", "broken")) },
		func() error { return os.Mkdir(m.at("w-1", "private"), 0o700) },
		func() error { return os.Chmod(m.at("w-1", "empty"), 0o600) },
		func() error { return os.Truncate(m.at("w-1", "empty"), 64<<20) },
		func() error { return os.Chtimes(m.at("w-1", "-rf"), time.Unix(1e9, 5), time.Unix(1e9, 123456789)) },
		func() error { return os.Chmod(m.at("w-1"), 0o711) },
	} {
		if err := make(); err != nil {
			t.Fatal(err)
		}
	}
	// What the service listened on is gone with it
	socket, err := (&net.ListenConfig{}).Listen(ctx, "unix", filepath.Join(t.TempDir(), "s"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = socket.Close() }()
	if err := os.Rename(socket.Addr().String(), m.at("w-1", "s")); err != nil {
		t.Skipf("the test's folders are on different disks: %v", err)
	}

	if err := m.run(ctx); err != nil {
		t.Fatal(err)
	}
	m.isOn(t, "w-2")
	if !slices.Equal(m.said, []string{"Copying Files data from w-1 to w-2, with 64 MiB to go.", "Its data is on w-2 now."}) {
		t.Errorf("said %q", m.said)
	}
	if out, err := exec.CommandContext(ctx, "diff", "-r", "--no-dereference", "--exclude=s", m.at("w-1"), m.at("w-2")).CombinedOutput(); err != nil {
		t.Errorf("differs: %s", out)
	}
	stat := func(path string) {
		t.Helper()
		// A folder's own size depends on what was ever in it
		out, err := exec.CommandContext(ctx, "stat", "--format=%f %h %Y %u:%g", m.at("w-2", path), m.at("w-1", path)).Output()
		there, here, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
		if err != nil || there != here {
			t.Errorf("%q is %q, want %q, %v", path, there, here, err)
		}
	}
	for _, path := range []string{"", "private", "empty", "-rf", "linked", "base/1", "base/1/16384"} {
		stat(path)
	}
	if exists(m.at("w-2", "s")) {
		t.Error("its socket came too")
	}
	out, err := exec.CommandContext(ctx, "du", "-sk", m.at("w-2", "empty")).Output()
	if held, _, _ := strings.Cut(string(out), "\t"); err != nil || len(held) > 2 {
		t.Errorf("a hole of 64 MiB takes %s KiB, %v", held, err)
	}

	// While its release goes on, nothing is deleted, and moving it again does nothing
	if err := errors.Join(m.keeper.Sweep(ctx, m.cl), m.run(ctx)); err != nil || len(m.said) != 0 || !exists(m.at("w-1")) {
		t.Errorf("swept early, or said %q: %v", m.said, err)
	}
	m.ends(t, m.move.Release)
	m.down["w-1"] = true
	if err := m.keeper.Sweep(ctx, m.cl); err == nil || !exists(m.at("w-1")) {
		t.Errorf("swept a node that's down: %v", err)
	}
	delete(m.down, "w-1")
	if err := m.keeper.Sweep(ctx, m.cl); err != nil || exists(m.at("w-1")) || !exists(m.at("w-2")) {
		t.Errorf("after the sweep w-1 has it: %v, w-2: %v, %v", exists(m.at("w-1")), exists(m.at("w-2")), err)
	}
	var left int
	if err := m.pool.QueryRow(ctx, `SELECT count(*) FROM volume_copies`).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d copies left to sweep, %v", left, err)
	}
}

// A try goes on from where the last one of its release was cut off, and never on what another release left
func TestMoveGoesOn(t *testing.T) {
	m := newMoving(t)
	ctx := t.Context()
	m.write(t, "w-1", "first", strings.Repeat("1", 1<<20))
	m.write(t, "w-1", "second", strings.Repeat("2", 3<<20))

	// Someone cancels it as it copies: the volume stays, and its release says why
	asked := errors.New("cancelled")
	cancelling, cancel := context.WithCancelCause(ctx)
	err := m.keeper.Move(cancelling, m.cl, m.move, func(string) { cancel(asked) })
	if err == nil || !errors.Is(context.Cause(cancelling), asked) {
		t.Fatalf("cancelled: %v", err)
	}
	m.isOn(t, "w-1")

	// Cut off in its second file
	if err := os.RemoveAll(m.at("w-2")); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.CommandContext(ctx, "cp", "-a", m.at("w-1"), m.at("w-2")).CombinedOutput(); err != nil {
		t.Fatalf("%s: %v", out, err)
	}
	m.write(t, "w-2", "second", strings.Repeat("2", 2<<20))
	if err := m.run(ctx); err != nil || m.said[0] != "Copying Files data from w-1 to w-2, with 3 MiB to go." {
		t.Fatalf("went on: %v, said %q", err, m.said)
	}
	if text, err := os.ReadFile(m.at("w-2", "second")); err != nil || len(text) != 3<<20 {
		t.Errorf("the file it was cut off in has %d bytes, %v", len(text), err)
	}

	// Back again, w-1 still has the old folder, with what the service has deleted since
	m.ends(t, m.move.Release)
	if err := os.Remove(m.at("w-2", "first")); err != nil {
		t.Fatal(err)
	}
	m.move = Move{Service: m.taker.ID, Node: *m.node("w-1"), Release: m.release(t, 2)}
	if err := m.run(ctx); err != nil {
		t.Fatal(err)
	}
	m.isOn(t, "w-1")
	if exists(m.at("w-1", "first")) || !exists(m.at("w-1", "second")) {
		t.Error("what was deleted since is back")
	}

	// A copy that failed goes too, but never the folder the volume is in
	m.ends(t, m.move.Release)
	if _, err := m.pool.Exec(ctx, `INSERT INTO volume_copies (volume_id, node_id, release_id) VALUES ($1, $2, $3)`, m.volume, m.node("w-1"), m.move.Release); err != nil {
		t.Fatal(err)
	}
	if err := m.keeper.Sweep(ctx, m.cl); err != nil || !exists(m.at("w-1", "second")) || exists(m.at("w-2")) {
		t.Errorf("w-1 has it: %v, w-2: %v, %v", exists(m.at("w-1", "second")), exists(m.at("w-2")), err)
	}
}

// While its volumes move, the service is given none that would be left behind: that joined after what checked that they can
func TestAddWhileMoving(t *testing.T) {
	m := newMoving(t)
	ctx := t.Context()
	other := m.service(t, "Other")
	kept, err := m.add(t, other, New{Path: "/data", Node: m.node("w-1")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.pool.Exec(ctx, `UPDATE volumes SET service_id = NULL, made_at = now() WHERE id = $1`, kept.Volume); err != nil {
		t.Fatal(err)
	}
	refused := func(what string, n New, want string) {
		t.Helper()
		if _, err := m.add(t, m.taker, n); (err == nil) != (want == "") || err != nil && !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", what, err, want)
		}
	}
	// One that waits yet checks them all as it begins
	refused("before a release moves them", New{Path: "/a", Node: m.node("w-1")}, "")
	if _, err := m.pool.Exec(ctx, `UPDATE releases SET move_to = $2 WHERE id = $1`, m.move.Release, m.node("w-2")); err != nil {
		t.Fatal(err)
	}
	refused("a kept one", New{Path: "/b", Kept: &kept.Volume}, "volumeId is on w-1, which the service's volumes are leaving for w-2")
	refused("a new one there", New{Path: "/b", Node: m.node("w-1")}, "nodeId is one that the service's volumes are leaving for w-2")
	refused("a new one, wherever they are once it's deployed", New{Path: "/b"}, "")
	if err := m.run(ctx); err != nil {
		t.Fatal(err)
	}
	refused("once they're there", New{Path: "/c", Node: m.node("w-2")}, "")
	var moved bool
	if err := m.pool.QueryRow(ctx, `SELECT moved_at IS NOT NULL FROM service_settings WHERE service_id = $1`, m.taker.ID).Scan(&moved); err != nil || !moved {
		t.Errorf("when they moved isn't known: %v", err)
	}
}

// A volume the service gave back while it was copied stays where it is, for whichever service takes it, and its copy goes
func TestMoveLeavesWhatsGivenBack(t *testing.T) {
	m := newMoving(t)
	ctx := t.Context()
	m.write(t, "w-1", "rows", "1, 2, 3")
	added, err := m.add(t, m.taker, New{Path: "/more", Node: m.node("w-1")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.ensure(t, added.Volume); err != nil {
		t.Fatal(err)
	}
	other := m.service(t, "Other")
	if err := m.keeper.Move(ctx, m.cl, m.move, func(string) {
		if _, err := m.pool.Exec(ctx, `UPDATE volumes SET service_id = $2 WHERE id = $1`, added.Volume, other.ID); err != nil {
			t.Error(err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	m.isOn(t, "w-2")
	if v, err := m.store.Get(ctx, added.Volume); err != nil || v.NodeName != "w-1" {
		t.Errorf("the one given back is on %q, %v", v.NodeName, err)
	}
	m.ends(t, m.move.Release)
	folder := func(node string) string { return filepath.Join(m.disks[node], added.Volume.String()) }
	if err := m.keeper.Sweep(ctx, m.cl); err != nil || !exists(folder("w-1")) || exists(folder("w-2")) || exists(m.at("w-1")) || !exists(m.at("w-2")) {
		t.Errorf("swept: %v; given back: %v on w-1, %v on w-2; moved: %v on w-1, %v on w-2", err, exists(folder("w-1")), exists(folder("w-2")), exists(m.at("w-1")), exists(m.at("w-2")))
	}
}

// Whatever keeps a copy from being all there leaves the volume where it was, saying why
func TestMoveFails(t *testing.T) {
	m := newMoving(t)
	ctx := t.Context()
	m.write(t, "w-1", "rows", "1, 2, 3")
	fails := func(what, want string) {
		t.Helper()
		if err := m.run(ctx); err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("%s: %v, want it to start %q", what, err, want)
		}
		m.isOn(t, "w-1")
		if !exists(m.at("w-1", "rows")) {
			t.Fatalf("%s: its data is gone", what)
		}
	}
	m.down["w-2"] = true
	fails("a node that's down", "Velrod couldn't log in to w-2.")
	delete(m.down, "w-2")

	disk := m.disks["w-2"]
	m.disks["w-2"] = filepath.Join(filepath.Dir(disk), "disk", "volumes")
	fails("a disk that takes nothing", "Velrod couldn't copy Files data from w-1 to w-2: mkdir: cannot create directory")
	m.disks["w-2"] = disk

	// As when a disk drops what was written to it
	real := digestScript
	digestScript = "echo $RANDOM$RANDOM\n"
	fails("a copy that isn't the same", "What reached w-2 isn't all that Files data holds, so it stays on w-1.")
	digestScript = real

	if _, err := m.pool.Exec(ctx, `UPDATE volume_copies SET bytes_left = 7, tried_at = $1`, time.Now().Add(-stuckAfter)); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(m.at("w-2")); err != nil {
		t.Fatal(err)
	}
	fails("a file too large for a try", "Copying Files data got no further in 40 minutes: ")

	if _, err := m.pool.Exec(ctx, `INSERT INTO rollbacks (cluster_id, node_id, step, status) VALUES ($1, $2, 'setup', 'running')`, m.cl.ID, m.node("w-2")); err != nil {
		t.Fatal(err)
	}
	fails("a node that's leaving", "w-2 is being removed from the cluster, so its data can't go there.")
}

// What would keep volumes from moving shows before anything stops for it
func TestCanMove(t *testing.T) {
	m := newMoving(t)
	can := func(need Need) error { return m.keeper.CanMove(t.Context(), m.clients, m.cl, m.move, need) }
	room := func(free, held int64) remote.Output {
		return remote.Output{Stdout: fmt.Appendf(nil, "=== disk\n %d %d\n=== held\n%s %d\n", int64(100<<30), free, m.volume, held)}
	}
	// Of the 20 GiB, 5 are there already, as an earlier try had copied them
	for _, c := range []struct {
		free int64
		want string
	}{
		{26 << 30, ""},
		{24 << 30, "w-2 has 24 GiB free, and its data takes 15 GiB. Velrod leaves a tenth of the disk free"},
	} {
		m.saysAt = map[string]remote.Output{"w-1": room(0, 20<<30), "w-2": room(c.free, 5<<30)}
		if err := can(Need{}); (err == nil) != (c.want == "") || err != nil && !strings.HasPrefix(err.Error(), c.want) {
			t.Errorf("with %d free: %v, want %q", c.free, err, c.want)
		}
	}
	if err := can(Need{CPU: 1_000_000}); err == nil || !strings.HasPrefix(err.Error(), "Its data can't move to w-2, which has ") {
		t.Errorf("no room to run: %v", err)
	}
	m.saysAt["w-2"] = remote.Output{Stdout: []byte("=== missing\ntar\n")}
	if err := can(Need{}); err == nil || !strings.HasPrefix(err.Error(), "w-2 has no tar, which Velrod copies volumes with.") {
		t.Errorf("without tar: %v", err)
	}
	m.saysAt["w-1"] = remote.Output{Stdout: []byte("=== disk\n1 1\n=== held\n")}
	m.saysAt["w-2"] = room(50<<30, 0)
	if err := can(Need{}); err == nil || !strings.HasPrefix(err.Error(), "The folder of Files data is gone from w-1: ") {
		t.Errorf("without its folder: %v", err)
	}
	cordoned := kubeNode("w-2", func(n *corev1.Node) { n.Spec.Unschedulable = true })
	if err := m.clients.Tracker().Update(corev1.SchemeGroupVersion.WithResource("nodes"), &cordoned, ""); err != nil {
		t.Fatal(err)
	}
	if err := can(Need{}); err == nil || err.Error() != "Its data can't move to w-2, which is cordoned, so nothing new goes there." {
		t.Errorf("cordoned: %v", err)
	}
	// Off a cordoned node it can, as before that leaves
	m.move.Node = *m.node("w-1")
	if err := can(Need{}); err != nil {
		t.Errorf("staying: %v", err)
	}

	// What stays on a disk that only w-1 reaches would keep it from starting on w-2, unless nothing mounts it
	m.saysAt = map[string]remote.Output{"w-1": room(0, 1), "w-2": room(50<<30, 0)}
	free := kubeNode("w-2")
	if err := m.clients.Tracker().Update(corev1.SchemeGroupVersion.WithResource("nodes"), &free, ""); err != nil {
		t.Fatal(err)
	}
	m.move.Node = *m.node("w-2")
	cache, err := m.add(t, m.taker, New{Path: "/cache", Class: "local-path", SizeGiB: 1})
	if err != nil {
		t.Fatal(err)
	}
	near := &corev1.PersistentVolume{Spec: corev1.PersistentVolumeSpec{NodeAffinity: &corev1.VolumeNodeAffinity{Required: &corev1.NodeSelector{NodeSelectorTerms: []corev1.NodeSelectorTerm{
		{MatchExpressions: []corev1.NodeSelectorRequirement{{Key: corev1.LabelHostname, Operator: corev1.NodeSelectorOpIn, Values: []string{"w-1.lan"}}}}}}}}}
	if err := m.store.cameAs(t.Context(), cache.Volume, near); err != nil {
		t.Fatal(err)
	}
	mounts := func(json string) {
		t.Helper()
		if _, err := m.pool.Exec(t.Context(), `UPDATE service_settings SET settings = jsonb_set(settings, '{mounts}', $2) WHERE service_id = $1`, m.taker.ID, json); err != nil {
			t.Fatal(err)
		}
	}
	mounts(fmt.Sprintf(`[{"volume": %q, "path": "/cache"}]`, cache.Volume))
	if err := can(Need{}); err == nil || err.Error() != "Its data can't move to w-2, which can't reach Files data 2, a disk of local-path." {
		t.Errorf("with a disk of w-1's: %v", err)
	}
	mounts("[]")
	if err := can(Need{}); err != nil {
		t.Errorf("with one nothing mounts: %v", err)
	}

	// The real script says the same of a real folder
	m.saysAt = nil
	m.write(t, "w-1", "rows", strings.Repeat("1", 1<<20))
	list, err := m.store.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	got, err := m.keeper.measure(t.Context(), m.cl, *m.node("w-1"), list)
	if err != nil || got.size <= 0 || got.free <= 0 || got.held[m.volume] < 1<<20 || got.held[m.volume] > 2<<20 {
		t.Errorf("measured %+v, %v", got, err)
	}
	if got, err := m.keeper.measure(t.Context(), m.cl, *m.node("w-2"), list); err != nil || got.size <= 0 || len(got.held) != 0 {
		t.Errorf("measured without its folder: %+v, %v", got, err)
	}
}

// Asking for a move has the next deploy do it, unless there's nothing to move
func TestDirect(t *testing.T) {
	l := newLab(t)
	direct := func(node *uuid.UUID) (to *uuid.UUID, err error) {
		t.Helper()
		var errs validation.Errors
		err = pgx.BeginFunc(t.Context(), l.pool, func(tx pgx.Tx) error {
			to, err = Direct(t.Context(), tx, l.taker.ID, l.cl.ID, *node, &errs)
			return errors.Join(err, errs.Err())
		})
		return to, err
	}
	if _, err := direct(l.node("w-2")); !errors.Is(err, ErrNotOnNode) {
		t.Errorf("without volumes: %v", err)
	}
	m, err := l.add(t, l.taker, New{Path: "/data", Node: l.node("w-1")})
	if err != nil {
		t.Fatal(err)
	}
	// Nothing's in one no deploy made, so it's there at once
	if to, err := direct(l.node("w-2")); to != nil || err != nil {
		t.Errorf("one that wasn't made: %v, %v", to, err)
	}
	if v, _ := l.store.Get(t.Context(), m.Volume); v.NodeName != "w-2" {
		t.Errorf("on %q", v.NodeName)
	}
	if _, err := l.ensure(t, m.Volume); err != nil {
		t.Fatal(err)
	}
	if to, err := direct(l.node("w-1")); err != nil || to == nil || *to != *l.node("w-1") {
		t.Errorf("one with data: %v, %v", to, err)
	}
	if to, err := direct(l.node("w-2")); to != nil || err != nil {
		t.Errorf("where it is: %v, %v", to, err)
	}
	if _, err := direct(new(uuid.New())); err == nil || !strings.Contains(err.Error(), "nodeId must be a node of the project's cluster") {
		t.Errorf("a node of no cluster: %v", err)
	}
}
