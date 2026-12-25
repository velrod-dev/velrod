package setup

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/database/databasetest"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
	"github.com/velrod-dev/velrod/apps/server/internal/rollback"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
)

func TestParseCertificates(t *testing.T) {
	out, err := os.ReadFile("testdata/certificates.json")
	if err != nil {
		t.Fatal(err)
	}
	r, err := parseCertificates(string(out))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range append(slices.Clone(r.Certificates), r.Authorities...) {
		names = append(names, c.Name)
	}
	// super-admin.conf, which the control plane doesn't have, is left out
	if want := []string{"admin.conf", "apiserver", "etcd-server", "ca", "etcd-ca"}; !slices.Equal(names, want) {
		t.Errorf("names = %q, want %q", names, want)
	}
	renewable, external := r.byRenewal()
	if got := firstExpiry(renewable); len(renewable) != 2 || got != "7 December 2027" {
		t.Errorf("the first of %+v expires on %s", renewable, got)
	}
	if got, want := externalNote(external), "kubeadm can't renew etcd-server, as the key of the authority that signs it isn't on the control plane. Renew it where that's kept, before 30 November 2027."; got != want {
		t.Errorf("note = %q", got)
	}
	for _, bad := range []string{"", "not JSON", `{"certificates":[]}`, `{"certificates":[{"name":"apiserver","expirationDate":null,"missing":true}]}`} {
		if _, err := parseCertificates(bad); err == nil {
			t.Errorf("%q was read", bad)
		}
	}
}

// certificateNode is a control plane as renewing its certificates sees it: a fake node, with the certificates kubeadm
// lists, and the control plane's containers.
type certificateNode struct {
	*fakeNode
	mu sync.Mutex
	// expires is when each certificate does, in kubeadm's order, and external those it can't renew
	names    []string
	expires  map[string]time.Time
	external []string
	// unreadable is what kubeadm says of one it can't read, and stuck the one it stops at when it renews them
	unreadable, stuck string
	// kept is what the tar of /etc/kubernetes has
	kept map[string]time.Time
	// containers are those running, by component, and stale how many more reads of the API server's show the ones before
	containers, before map[string]string
	stale              int
	made               int
	// dead components don't come back
	dead []string
	// crash and fail are commands, by how they begin, that the worker dies at once, and that fail
	crash, fail string
}

// kubeconfigOf is a kubeconfig of the cluster prod whose certificate is name's, and expires when it's said to
func kubeconfigOf(name string, until time.Time) string {
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name, Organization: []string{"kubeadm:cluster-admins"}}, NotAfter: until}
	ca := &x509.Certificate{Subject: pkix.Name{CommonName: "kubernetes"}}
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		panic(err)
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, ca, public, private)
	if err != nil {
		panic(err)
	}
	data := base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	return "server: https://prod:6443\nusers:\n- name: kubernetes-admin\n  user:\n    client-certificate-data: " + data +
		"\n    client-key-data: " + base64.StdEncoding.EncodeToString(private) + "\n"
}

// The admin.conf there is, the one a renewal makes, and the one from before the last renewal
var (
	adminNow     = kubeconfigOf("kubernetes-admin", before)
	adminRenewed = kubeconfigOf("kubernetes-admin", before.AddDate(1, 0, 0))
	adminOld     = kubeconfigOf("kubernetes-admin", before.AddDate(-1, 0, 0))
	// The same with a certificate they chose, of a user of their own
	adminAsDev = kubeconfigOf("dev", before.AddDate(-1, 0, 0))
)

var before = time.Date(2027, 1, 10, 8, 0, 0, 0, time.UTC)

func newCertificateNode() *certificateNode {
	n := &certificateNode{fakeNode: newFakeNode(), names: []string{"admin.conf", "apiserver", "etcd-server"}, expires: map[string]time.Time{},
		containers: map[string]string{}, before: map[string]string{}}
	for _, name := range n.names {
		n.expires[name] = before
	}
	for _, c := range controlPlaneComponents {
		n.files["/etc/kubernetes/manifests/"+c+".yaml"] = "kubeadm"
		n.containers[c] = "old-" + c
	}
	n.files[adminConf] = adminNow
	n.active["kubelet"] = true
	return n
}

func (n *certificateNode) Run(ctx context.Context, cmd string, stdin io.Reader) (remote.Output, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	ok := func(s string) (remote.Output, error) { return remote.Output{Stdout: []byte(s)}, nil }
	c := unquote(strings.TrimPrefix(cmd, "sudo -n bash -c "))
	c, changing := strings.CutPrefix(c, "exec 2>&1\n")
	const frozen = "trap 'systemctl kill -s CONT kubelet' EXIT; systemctl kill -s STOP kubelet; "
	runtime := crictl(containerdSocket) + " "
	crictl, isCrictl := strings.CutPrefix(c, runtime)
	switch {
	case n.crash != "" && strings.HasPrefix(c, n.crash):
		n.crash = ""
		panic("the worker is gone")
	case n.fail != "" && strings.HasPrefix(c, n.fail):
		return remote.Output{ExitCode: 1, Stdout: []byte("No space left on device\n")}, nil
	case c == "getent passwd 'ops' | cut -d: -f6":
		return ok(homes["ops"] + "\n")
	case c == certificatesRead:
		if n.unreadable != "" {
			return remote.Output{ExitCode: 1}, nil
		}
		return ok(n.list())
	case strings.HasPrefix(c, certificatesRead+" 2>&1 | "):
		return ok(n.unreadable + "\n")
	case c == "kubeadm certs renew all":
		n.changed = append(n.changed, c)
		for _, name := range n.names {
			if name == n.stuck {
				return remote.Output{ExitCode: 1, Stdout: []byte("error: failed to load existing certificate " + name + "\nTo see the stack trace of this error execute with --v=5 or higher\n")}, nil
			}
			if !slices.Contains(n.external, name) {
				n.expires[name] = before.AddDate(1, 0, 0)
			}
			if name == "admin.conf" {
				n.files[adminConf] = adminRenewed
			}
		}
		return ok("Done renewing certificates.\n")
	case strings.HasPrefix(c, "if [ -e '/run/velrod/certificates-"):
		n.changed = append(n.changed, "keep")
		if n.kept != nil {
			n.expires = clone(n.kept)
		} else {
			n.kept = clone(n.expires)
		}
		return ok("")
	case strings.HasPrefix(c, "tar -C / -xf '/run/velrod/certificates-"):
		n.changed = append(n.changed, "put back")
		n.expires, n.files[adminConf] = clone(n.kept), adminNow
		return ok("")
	case strings.HasPrefix(c, "rm -f '/run/velrod/certificates-"):
		n.changed, n.kept = append(n.changed, "forget"), nil
		return ok("")
	case isCrictl && strings.HasPrefix(crictl, "ps "):
		if !strings.Contains(crictl, "--label io.kubernetes.pod.namespace=kube-system") {
			return remote.Output{}, fmt.Errorf("lists apps' containers too: %s", c)
		}
		var ids []string
		for _, component := range controlPlaneComponents {
			if id := n.containers[component]; id != "" && strings.Contains(crictl, component) {
				ids = append(ids, id)
			}
		}
		if strings.HasPrefix(crictl, "ps -a ") {
			ids = append(ids, "older-etcd")
		}
		return ok(strings.Join(ids, "\n"))
	case isCrictl && strings.HasPrefix(crictl, "pods -q --namespace kube-system --name "):
		var ids []string
		for _, component := range controlPlaneComponents {
			if strings.Contains(crictl, component) && n.containers[component] != "" {
				ids = append(ids, "pod-"+component)
			}
		}
		if !strings.Contains(crictl, ")-cp-1$'") {
			return remote.Output{}, fmt.Errorf("lists other nodes' Pods: %s", c)
		}
		return ok(strings.Join(ids, "\n"))
	case changing && strings.HasPrefix(c, frozen):
		cmds := strings.ReplaceAll(strings.TrimPrefix(c, frozen), runtime, "")
		n.changed = append(n.changed, cmds)
		if strings.Contains(cmds, "rmp -f ") {
			n.before = map[string]string{}
			for _, component := range controlPlaneComponents {
				if strings.Contains(cmds, "pod-"+component) {
					n.before[component] = n.containers[component]
					n.made++
					if n.containers[component] = fmt.Sprintf("new-%d", n.made); slices.Contains(n.dead, component) {
						n.containers[component] = ""
					}
				}
			}
		}
		return ok("")
	case strings.HasPrefix(c, kubectl+" get --raw '/api/v1/namespaces/kube-system/pods?labelSelector=tier%3Dcontrol-plane"):
		shown := n.containers
		if n.stale > 0 {
			n.stale--
			shown = n.before
		}
		var pods []string
		for component, id := range shown {
			if id != "" {
				pods = append(pods, fmt.Sprintf(`{"metadata":{"labels":{"component":%q}},"spec":{"nodeName":"cp-1"},"status":{"conditions":[{"type":"Ready","status":"True"}],`+
					`"containerStatuses":[{"containerID":"containerd://%s"}]}}`, component, id))
			}
		}
		return ok(`{"items":[` + strings.Join(pods, ",") + `]}`)
	}
	return n.fakeNode.Run(ctx, cmd, stdin)
}

func clone(m map[string]time.Time) map[string]time.Time {
	out := map[string]time.Time{}
	for k, v := range m {
		out[k] = v
	}
	return out
}

func (n *certificateNode) list() string {
	type item struct {
		Name     string    `json:"name"`
		Expires  time.Time `json:"expirationDate"`
		External bool      `json:"externallyManaged"`
	}
	var info struct {
		Certificates []item `json:"certificates"`
		Authorities  []item `json:"certificateAuthorities"`
	}
	for _, name := range n.names {
		info.Certificates = append(info.Certificates, item{name, n.expires[name], slices.Contains(n.external, name)})
	}
	info.Authorities = []item{{"ca", before.AddDate(9, 0, 0), false}}
	out, _ := json.Marshal(info)
	return string(out)
}

// certificateLab is a set-up cluster of a control plane and a worker, whose certificates Velrod reads and renews.
type certificateLab struct {
	pool    *pgxpool.Pool
	cluster clusters.Cluster
	node    *certificateNode
	certs   *Certificates
	reader  *CertificatesReadWorker
	next    func() river.EventKind
	// down is why Velrod can't log in, when it can't
	down error
}

func newCertificateLab(t *testing.T) *certificateLab {
	t.Helper()
	quickPolls(t, 200*time.Millisecond)
	pool := databasetest.NewMigrated(t)
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := createCluster(t, pool, "prod", 1)
	key := newSigner(t).PublicKey()
	for _, n := range c.Nodes {
		if err := nodes.RecordHostKey(t.Context(), pool, n.ID, key); err != nil {
			t.Fatal(err)
		}
	}
	l := &certificateLab{pool: pool, cluster: c, node: newCertificateNode(), certs: NewCertificates(NewStore(pool, inserter))}
	signer := newSigner(t)
	keys := signerFunc(func() (ssh.Signer, error) { return signer, nil })
	dial := func(context.Context, remote.Target, ssh.Signer, ssh.PublicKey) (session, error) {
		if l.down != nil {
			return nil, l.down
		}
		return l.node, nil
	}
	worker := NewRenewalWorker(NewStore(pool, nil), clusters.NewStore(pool), keys)
	l.reader = NewCertificatesReadWorker(NewStore(pool, nil), clusters.NewStore(pool), keys)
	worker.dial, l.reader.dial = dial, dial
	undoing := NewRollbackWorker(NewStore(pool, nil), clusters.NewStore(pool), keys)
	undoing.dial = dial
	l.next = work(t, pool, func(workers *river.Workers) {
		river.AddWorker(workers, worker)
		river.AddWorker(workers, undoing)
	})
	return l
}

func (l *certificateLab) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := l.pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func (l *certificateLab) read(t *testing.T) ClusterCertificates {
	t.Helper()
	if err := l.reader.Work(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	return l.get(t)
}

func (l *certificateLab) get(t *testing.T) ClusterCertificates {
	t.Helper()
	c, err := l.certs.Get(t.Context(), l.cluster.ID)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// renew renews the certificates and returns the run, once it's over, with its log.
func (l *certificateLab) renew(t *testing.T) (Run, string) {
	t.Helper()
	if err := l.certs.Renew(t.Context(), l.cluster.ID); err != nil {
		t.Fatal(err)
	}
	if kind := l.next(); kind != river.EventKindJobCompleted {
		t.Fatalf("job ended as %s", kind)
	}
	c := l.get(t)
	lines, err := NewStore(l.pool, nil).Logs(t.Context(), c.Run.ID, 0, 500)
	if err != nil {
		t.Fatal(err)
	}
	var log strings.Builder
	for _, line := range lines {
		fmt.Fprintf(&log, "%s %s\n", line.Level, line.Message)
	}
	return *c.Run, log.String()
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestRenewCertificates(t *testing.T) {
	l := newCertificateLab(t)
	setUpCluster(t, l.pool, l.cluster)
	// The API server shows the containers from before for a while
	l.node.stale = 3
	run, log := l.renew(t)
	if run.Status != RunDone || len(run.Nodes) != 1 || run.Nodes[0].NodeID != l.cluster.Nodes[0].ID {
		t.Fatalf("run = %+v\n%s", run, log)
	}
	if stages := run.Nodes[0].Stages; len(stages) != 2 || stages[0].Title != "Renewal" || stages[1].Title != "Restart" {
		t.Errorf("stages = %+v", stages)
	}
	// Kept, renewed, then restarted with the kubelet frozen, those that lead first, by removing the Pods
	want := []string{"keep", "kubeadm certs renew all", "forget", "stop --timeout 5 old-kube-controller-manager old-kube-scheduler; " +
		"stop --timeout 5 old-kube-apiserver; stop --timeout 5 old-etcd; rmp -f pod-etcd pod-kube-apiserver pod-kube-controller-manager pod-kube-scheduler || true"}
	if !slices.Equal(l.node.changed, want) {
		t.Errorf("ran %q\nwant %q", l.node.changed, want)
	}
	if l.node.stale != 0 {
		t.Error("it took the containers from before for the new ones")
	}
	// What's recorded is the new ones, with no read of their own needed
	c := l.get(t)
	if len(c.Certificates) != 3 || !c.Certificates[0].ExpiresAt.Equal(before.AddDate(1, 0, 0)) || c.ReadAt.IsZero() || c.Problem != "" || len(c.Authorities) != 1 {
		t.Errorf("recorded %+v", c.CertificateReading)
	}
	for _, line := range []string{"info Renewed the control plane's certificates, which now last until 10 January 2028.\n",
		"info Restarted etcd, kube-apiserver, kube-controller-manager and kube-scheduler with the new certificates.\n", "success Restart: ready, after 1 change.\n"} {
		if !strings.Contains(log, line) {
			t.Errorf("the log lacks %q:\n%s", line, log)
		}
	}
	first, err := l.certs.FirstExpiry(t.Context(), []uuid.UUID{l.cluster.ID, uuid.New()})
	if err != nil || len(first) != 1 || !first[l.cluster.ID].Equal(before.AddDate(1, 0, 0)) {
		t.Errorf("first expiry = %v, %v", first, err)
	}
	// It says nothing of the nodes' own progress, nor of the cluster's
	got, err := clusters.NewStore(l.pool).Get(t.Context(), l.cluster.ID)
	if err != nil || !got.SetUp || got.Nodes[0].Status != nodes.StatusSetUp || got.Activity == nil || got.Activity.Kind != "certificates" {
		t.Errorf("cluster = %+v, %v", got, err)
	}
}

// The SSH user's copy of admin.conf is renewed with it, unless it's another by now.
func TestRenewingRenewsTheCopyOfAdminConf(t *testing.T) {
	const copied = "/home/ops/.kube/config"
	for name, tc := range map[string]struct{ had, want string }{
		"the copy setup gave":                   {adminNow, adminRenewed},
		"one of their own":                      {"another cluster's", "another cluster's"},
		"one a renewal that was cut short left": {adminOld, adminRenewed},
	} {
		t.Run(name, func(t *testing.T) {
			l := newCertificateLab(t)
			setUpCluster(t, l.pool, l.cluster)
			l.exec(t, `UPDATE clusters SET kubectl_for_ssh_user = true WHERE id = $1`, l.cluster.ID)
			l.exec(t, `UPDATE nodes SET ssh_user = 'ops' WHERE cluster_id = $1`, l.cluster.ID)
			l.node.dirs["/home/ops/.kube"], l.node.files[copied] = true, tc.had
			if run, log := l.renew(t); run.Status != RunDone {
				t.Fatalf("run = %+v\n%s", run, log)
			}
			if l.node.files[copied] != tc.want {
				t.Errorf("the copy is %q, want %q", l.node.files[copied], tc.want)
			}
		})
	}
}

func TestRenewalThatFails(t *testing.T) {
	t.Run("kubeadm stops part way", func(t *testing.T) {
		l := newCertificateLab(t)
		setUpCluster(t, l.pool, l.cluster)
		l.node.stuck = "etcd-server"
		run, log := l.renew(t)
		if run.Status != RunFailed || run.Error != "Velrod couldn't finish renewing the certificates on cp-1." {
			t.Fatalf("run = %+v", run)
		}
		// Every one is as it was, the control plane never restarted, and the reason is kubeadm's own
		if !slices.Equal(l.node.changed, []string{"keep", "kubeadm certs renew all", "put back", "forget"}) || !l.node.expires["admin.conf"].Equal(before) {
			t.Errorf("ran %q, expires %v", l.node.changed, l.node.expires)
		}
		stages := run.Nodes[0].Stages
		if want := `"kubeadm certs renew all" exited with status 1: error: failed to load existing certificate etcd-server.`; stages[0].Error != want || stages[1].Status != StagePending {
			t.Errorf("stages = %+v\n%s", stages, log)
		}
		// Another run starts over
		l.node.stuck = ""
		if run, log := l.renew(t); run.Status != RunDone {
			t.Errorf("run = %+v\n%s", run, log)
		}
	})
	t.Run("a certificate kubeadm can't read", func(t *testing.T) {
		l := newCertificateLab(t)
		setUpCluster(t, l.pool, l.cluster)
		l.node.unreadable = "failed to load existing certificate apiserver"
		run, _ := l.renew(t)
		if want := "Kubeadm couldn't read the certificates: failed to load existing certificate apiserver."; run.Status != RunFailed || run.Nodes[0].Stages[0].Error != want {
			t.Errorf("run = %+v", run)
		}
		if len(l.node.changed) > 0 {
			t.Errorf("ran %q", l.node.changed)
		}
	})
	t.Run("a component doesn't come back", func(t *testing.T) {
		l := newCertificateLab(t)
		setUpCluster(t, l.pool, l.cluster)
		l.node.dead = []string{"kube-scheduler"}
		run, _ := l.renew(t)
		if got := run.Nodes[0].Stages[1].Error; run.Status != RunFailed || !strings.Contains(got, "kube-scheduler isn't ready") || !strings.HasPrefix(got, "The certificates are renewed, but") {
			t.Errorf("run = %+v", run)
		}
	})
}

// Once they're renewed only a restart has them used, so it goes on whatever else fails, and the log says what did.
func TestRenewalGoesOnOnceTheCertificatesAreRenewed(t *testing.T) {
	restarted := func(t *testing.T, l *certificateLab, warning string) {
		t.Helper()
		run, log := l.renew(t)
		if run.Status != RunDone || !strings.Contains(l.node.changed[len(l.node.changed)-1], "rmp -f pod-etcd ") {
			t.Errorf("run = %+v, ran %q", run, l.node.changed)
		}
		if !strings.Contains(log, "warning "+warning) {
			t.Errorf("the log lacks %q:\n%s", warning, log)
		}
	}
	lab := func(t *testing.T) *certificateLab {
		l := newCertificateLab(t)
		setUpCluster(t, l.pool, l.cluster)
		l.exec(t, `UPDATE clusters SET kubectl_for_ssh_user = true WHERE id = $1`, l.cluster.ID)
		l.exec(t, `UPDATE nodes SET ssh_user = 'ops' WHERE cluster_id = $1`, l.cluster.ID)
		l.node.dirs["/home/ops/.kube"], l.node.files["/home/ops/.kube/config"] = true, adminNow
		return l
	}
	t.Run("the dates can't be recorded", func(t *testing.T) {
		l := lab(t)
		l.exec(t, `ALTER TABLE cluster_certificates ADD CONSTRAINT refuse_all CHECK (false) NOT VALID`)
		restarted(t, l, "Velrod couldn't record when they expire now")
		// The next reading has them, right after the run
		l.exec(t, `ALTER TABLE cluster_certificates DROP CONSTRAINT refuse_all`)
		if c := l.read(t); len(c.Certificates) != 3 || !c.Certificates[0].ExpiresAt.Equal(before.AddDate(1, 0, 0)) {
			t.Errorf("read %+v", c)
		}
	})
	t.Run("the user's copy can't be written", func(t *testing.T) {
		l := lab(t)
		l.node.fail = "install -m 0600 "
		restarted(t, l, "Velrod couldn't give ops the renewed kubeconfig")
		// Another renewal still knows it for a copy
		l.node.fail = ""
		if run, log := l.renew(t); run.Status != RunDone || l.node.files["/home/ops/.kube/config"] != adminRenewed {
			t.Errorf("run = %+v, the copy is %q\n%s", run, l.node.files["/home/ops/.kube/config"], log)
		}
	})
	t.Run("what was kept can't be removed", func(t *testing.T) {
		l := lab(t)
		l.node.fail = "rm -f '/run/velrod/certificates-"
		restarted(t, l, "Velrod couldn't delete the certificates from before")
	})
	t.Run("the worker dies before it gives the copy", func(t *testing.T) {
		l := lab(t)
		l.node.crash = "install -m 0600 "
		if err := l.certs.Renew(t.Context(), l.cluster.ID); err != nil {
			t.Fatal(err)
		}
		if first, second := l.next(), l.next(); first != river.EventKindJobFailed || second != river.EventKindJobCompleted {
			t.Fatalf("jobs ended as %s and %s", first, second)
		}
		if c := l.get(t); c.Run.Status != RunDone || l.node.files["/home/ops/.kube/config"] != adminRenewed {
			t.Errorf("run = %+v, the copy is %q", c.Run, l.node.files["/home/ops/.kube/config"])
		}
	})
}

// Only one that's the same but for an earlier certificate of the same user is a copy that a renewal left.
func TestOutdatedCopy(t *testing.T) {
	// As it's read from the node
	withoutKey := func(kubeconfig string) string { return clientKey.ReplaceAllString(kubeconfig, "") }
	for name, tc := range map[string]struct {
		theirs string
		want   bool
	}{
		"from before a renewal":             {adminOld, true},
		"another user's certificate":        {adminAsDev, false},
		"one that lasts longer":             {kubeconfigOf("kubernetes-admin", before.AddDate(10, 0, 0)), false},
		"another cluster's":                 {strings.Replace(adminOld, "prod", "staging", 1), false},
		"with one added":                    {adminOld + "current-context: staging\n", false},
		"with a certificate that isn't one": {clientCertificate.ReplaceAllString(adminOld, "    client-certificate-data: bm90IG9uZQ=="), false},
		"with a file for its certificate":   {strings.Replace(adminOld, "client-certificate-data", "client-certificate", 1), false},
		"none":                              {"", false},
	} {
		if got := outdatedCopy(withoutKey(adminNow), withoutKey(tc.theirs)); got != tc.want {
			t.Errorf("%s: %t, want %t", name, got, tc.want)
		}
	}
	if outdatedCopy("", "") {
		t.Error("two empty files are a copy")
	}
}

// kubeadm renews what it can, and the log names what it can't; etcd elsewhere has no static Pod to restart.
func TestRenewingWithAnAuthorityKeptElsewhere(t *testing.T) {
	l := newCertificateLab(t)
	setUpCluster(t, l.pool, l.cluster)
	l.node.external = []string{"etcd-server"}
	delete(l.node.files, "/etc/kubernetes/manifests/etcd.yaml")
	l.node.containers["etcd"] = ""
	run, log := l.renew(t)
	if run.Status != RunDone || !strings.Contains(log, "warning kubeadm can't renew etcd-server,") || !strings.Contains(log, "before 10 January 2027.") {
		t.Errorf("run = %+v\n%s", run, log)
	}
	// With none it can renew, there's nothing to start
	l.node.external = l.node.names
	l.exec(t, `UPDATE cluster_certificates SET tried_at = now() - interval '2 hours'`)
	if renewable, external := l.read(t).byRenewal(); len(renewable) != 0 || len(external) != 3 {
		t.Fatalf("read %+v and %+v", renewable, external)
	}
	if err := l.certs.Renew(t.Context(), l.cluster.ID); !errors.Is(err, ErrNoneRenewable) {
		t.Errorf("err = %v, want ErrNoneRenewable", err)
	}
	// Before Velrod has read them it can't tell, so the run says so, and restarts nothing
	l.exec(t, `DELETE FROM cluster_certificates`)
	l.node.changed = nil
	if run, _ := l.renew(t); run.Status != RunFailed || !strings.Contains(run.Nodes[0].Stages[0].Error, "kept elsewhere") || len(l.node.changed) > 0 {
		t.Errorf("run = %+v, ran %q", run, l.node.changed)
	}
}

func TestRenewRefused(t *testing.T) {
	l := newCertificateLab(t)
	ctx := t.Context()
	expect := func(want error, when string) {
		t.Helper()
		if err := l.certs.Renew(ctx, l.cluster.ID); !errors.Is(err, want) {
			t.Errorf("%s: err = %v, want %v", when, err, want)
		}
	}
	if err := l.certs.Renew(ctx, uuid.New()); !errors.Is(err, ErrClusterNotFound) {
		t.Errorf("an unknown cluster: err = %v", err)
	}
	expect(ErrClusterNotSetUp, "before it's set up")
	setUpCluster(t, l.pool, l.cluster)
	l.exec(t, `INSERT INTO setup_runs (cluster_id, node_id) SELECT cluster_id, id FROM nodes WHERE cluster_id = $1 AND role = 'worker'`, l.cluster.ID)
	expect(scope.ErrSettingUp, "while a node joins")
	l.exec(t, `UPDATE setup_runs SET status = 'done'`)
	l.exec(t, `INSERT INTO setup_runs (cluster_id, kind) VALUES ($1, 'certificates')`, l.cluster.ID)
	expect(scope.ErrRenewing, "while they're renewed already")

	// Meanwhile what changes services waits, as for an upgrade
	if err := scope.Hold(ctx, l.pool, l.cluster.ID); !errors.Is(err, scope.ErrRenewing) || !scope.Held(err) {
		t.Errorf("Hold: err = %v, want ErrRenewing", err)
	}
	l.exec(t, `UPDATE setup_runs SET status = 'done'`)
	if err := scope.Hold(ctx, l.pool, l.cluster.ID); err != nil {
		t.Errorf("Hold once it's over: %v", err)
	}
}

func TestReadCertificates(t *testing.T) {
	l := newCertificateLab(t)
	ctx := t.Context()
	due := func(want bool, when string) {
		t.Helper()
		ids, _, err := l.reader.store.certificatesDue(ctx)
		if err != nil || (len(ids) == 1) != want {
			t.Errorf("%s: due = %v, %v, want %t", when, ids, err, want)
		}
	}
	tried := func(ago string) {
		t.Helper()
		l.exec(t, `UPDATE cluster_certificates SET tried_at = now() - $1::interval`, ago)
	}
	due(false, "before it's set up")
	setUpCluster(t, l.pool, l.cluster)
	due(true, "never read")
	if c := l.read(t); c.ReadAt.IsZero() || len(c.Certificates) != 3 || !c.Certificates[0].ExpiresAt.Equal(before) {
		t.Fatalf("read %+v", c)
	}
	due(false, "just read")
	tried("61 minutes")
	due(true, "an hour later")

	// One that fails keeps what was read, says why, and is tried again sooner
	readAt := l.get(t).ReadAt
	l.down = errors.New("connection refused")
	if c := l.read(t); c.Problem == "" || !c.ReadAt.Equal(readAt) || len(c.Certificates) != 3 {
		t.Errorf("after a try that failed: %+v", c)
	}
	due(false, "just tried")
	tried("6 minutes")
	due(true, "five minutes after one that failed")
	l.down = nil
	if c := l.read(t); c.Problem != "" || !c.ReadAt.After(readAt) {
		t.Errorf("once it works again: %+v", c)
	}

	// Whatever may have changed them has them read again once it's over, and not before
	for what, start := range map[string]string{
		"an upgrade": `INSERT INTO setup_runs (cluster_id, kind, from_release, to_release, mode, status) VALUES ($1, 'upgrade', '1.37.3', '1.37.4', 'all-at-once', 'running') RETURNING id`,
		"a rollback": `INSERT INTO rollbacks (cluster_id, step, status) VALUES ($1, 'upgrade', 'running') RETURNING id`,
	} {
		var id uuid.UUID
		if err := l.pool.QueryRow(ctx, start, l.cluster.ID).Scan(&id); err != nil {
			t.Fatal(err)
		}
		tried("2 hours")
		due(false, "during "+what)
		tried("1 second")
		for _, table := range []string{"setup_runs", "rollbacks"} {
			l.exec(t, `UPDATE `+table+` SET status = 'done', finished_at = now() WHERE id = $1`, id)
		}
		due(true, "after "+what)
		l.read(t)
		due(false, "read after "+what)
	}

	// A try that began before the last one recorded is out of date
	store := NewStore(l.pool, nil)
	if err := store.recordCertificates(ctx, l.cluster.ID, time.Now().Add(-time.Hour), CertificateReading{}, "Stale."); err != nil {
		t.Fatal(err)
	}
	if c := l.get(t); c.Problem != "" || len(c.Certificates) != 3 {
		t.Errorf("a stale try was recorded: %+v", c)
	}
	// And the cluster may be gone by the time one is
	if err := store.recordCertificates(ctx, uuid.New(), time.Now(), CertificateReading{}, ""); err != nil {
		t.Errorf("a cluster deleted meanwhile: %v", err)
	}
	if _, err := l.certs.Get(ctx, uuid.New()); !errors.Is(err, ErrClusterNotFound) {
		t.Errorf("an unknown cluster: err = %v", err)
	}
}

// Rolling the cluster's setup back takes its certificates with it, renewed or not.
func TestRollingSetupBackForgetsTheCertificates(t *testing.T) {
	l := newCertificateLab(t)
	ctx := t.Context()
	setUpCluster(t, l.pool, l.cluster)
	if run, log := l.renew(t); run.Status != RunDone {
		t.Fatalf("run = %+v\n%s", run, log)
	}
	if c := l.get(t); len(c.Certificates) == 0 {
		t.Fatalf("recorded %+v", c)
	}
	r, err := l.certs.store.StartRollback(ctx, l.cluster.ID)
	if err != nil {
		t.Fatal(err)
	}
	if kind := l.next(); kind != river.EventKindJobCompleted {
		t.Fatalf("job ended as %s", kind)
	}
	lines, err := rollback.LogTable.Read(ctx, l.pool, r.ID, 0, 100)
	if err != nil || !slices.ContainsFunc(lines, func(line runlog.Line) bool { return strings.HasPrefix(line.Message, "Left the renewed certificates") }) {
		t.Errorf("log = %+v, %v", lines, err)
	}
	if c := l.get(t); len(c.Certificates) > 0 || !c.ReadAt.IsZero() || c.Run != nil {
		t.Errorf("left %+v", c)
	}
}
