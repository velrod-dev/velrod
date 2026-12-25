package setup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"

	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
)

// Stages of a run that renews a cluster's certificates, both on its control plane.
const (
	StageRenewal = "renewal"
	StageRestart = "restart"
)

var renewalStages = map[nodes.Role][]string{nodes.RoleControlPlane: {StageRenewal, StageRestart}}

// RenewalArgs is the job that works one run that renews a cluster's certificates.
type RenewalArgs struct {
	RunID uuid.UUID `json:"runId"`
}

func (RenewalArgs) Kind() string { return "certificate-renewal" }

// InsertOpts gives a run two more tries after a database error, from where the last left off, as a setup's does.
func (RenewalArgs) InsertOpts() river.InsertOpts { return river.InsertOpts{MaxAttempts: 3} }

// RenewalWorker works the runs that renew clusters' certificates: it renews them on the control plane with kubeadm, then
// restarts the control plane, which reads them as it starts.
type RenewalWorker struct {
	river.WorkerDefaults[RenewalArgs]
	access
}

// NewRenewalWorker returns a RenewalWorker that records runs in store.
func NewRenewalWorker(store *Store, clusters ClusterGetter, keys SignerSource) *RenewalWorker {
	return &RenewalWorker{access: newAccess(store, clusters, keys)}
}

// Timeout leaves a minute beyond the longest the stages take.
func (w *RenewalWorker) Timeout(*river.Job[RenewalArgs]) time.Duration {
	return time.Duration(len(renewalStages[nodes.RoleControlPlane]))*stageTimeout + time.Minute
}

// Work takes the control plane through the run's stages and records how it went.
func (w *RenewalWorker) Work(ctx context.Context, job *river.Job[RenewalArgs]) error {
	return runJob[RenewalArgs]{store: w.store, job: job, runID: job.Args.RunID, noun: "renewal"}.guard(ctx, w.work)
}

func (w *RenewalWorker) work(ctx context.Context, j runJob[RenewalArgs]) error {
	sr, err := j.begin(ctx, w.access)
	if sr == nil {
		return err
	}
	c := sr.base.cluster
	sr.log(uuid.Nil, runlog.Info, fmt.Sprintf("Renewing the certificates of %s's control plane.", c.Name))
	sr.stage = w.runStage
	failed, err := sr.each(ctx, c.Nodes, sr.left)
	if err := firstErr(ctx.Err(), err); err != nil {
		return j.retryOrFail(ctx, err)
	}
	failure := ""
	if len(failed) > 0 {
		failure = fmt.Sprintf("Velrod couldn't finish renewing the certificates on %s.", prose.JoinAnd(failed))
	}
	slog.Info("renewed a cluster's certificates", "cluster", c.Name, "run", j.runID, "failed", len(failed))
	return j.end(ctx, sr.log, failure, fmt.Sprintf("Finished: %s's control plane runs with its new certificates.", c.Name))
}

func (w *RenewalWorker) runStage(ctx context.Context, r stageRun, stage string) ([]Change, error) {
	s := &stageChanges{node: r.conn, suffix: ".velrod-" + r.runID.String()[:8]}
	var err error
	switch stage {
	case StageRenewal:
		err = w.renew(ctx, s, r)
	case StageRestart:
		err = s.restartControlPlane(ctx, r)
	default:
		err = fmt.Errorf("unknown stage %q", stage)
	}
	return s.changes, err
}

// renew renews every certificate kubeadm manages on the control plane, and with admin.conf, the copy of it setup gave the
// SSH user, unless it's been changed since. kubeadm renews one after another and stops at the first it can't, so the ones
// from before come back when it does.
func (w *RenewalWorker) renew(ctx context.Context, s *stageChanges, r stageRun) error {
	// Before anything changes, since kubeadm can't renew one it can't read
	read, err := s.readCertificates(ctx)
	if err != nil {
		return err
	}
	if renewable, _ := read.byRenewal(); len(renewable) == 0 {
		return ErrNoneRenewable
	}
	copied := false
	if r.cluster.KubectlForSSHUser {
		if copied, err = s.sameAsAdminConf(ctx, r.node.SSHUser); err != nil {
			return err
		}
	}
	if err := s.renewAll(ctx, r.runID); err != nil {
		return err
	}
	at, err := w.store.now(ctx)
	if err != nil {
		return err
	}
	if read, err = s.readCertificates(ctx); err != nil {
		return err
	}
	renewed, external := read.byRenewal()
	s.changes = append(s.changes, Change{Kind: ChangeCertificates, Value: firstExpiry(renewed)})
	if len(external) > 0 {
		s.log(runlog.Warning, externalNote(external))
	}
	if err := w.store.recordCertificates(ctx, r.cluster.ID, at, read, ""); err != nil {
		return err
	}
	if copied {
		return s.giveKubeconfig(ctx, r.node.SSHUser)
	}
	return nil
}

// renewAll runs kubeadm certs renew all, keeping what it changes in memory until it's done, and puts that back when it
// fails. A try after one that stopped part way puts it back first.
func (s *stageChanges) renewAll(ctx context.Context, runID uuid.UUID) error {
	kept := remote.Quote("/run/velrod/certificates-" + runID.String()[:8] + ".tar")
	putBack := "tar -C / -xf " + kept
	s.log(runlog.Info, "Keeping the certificates there are, to put back if kubeadm can't renew them all.")
	if err := s.change(ctx, "if [ -e "+kept+" ]; then "+putBack+"; else install -d -m 0700 /run/velrod && tar -C / -cf "+kept+
		".part --exclude=etc/kubernetes/tmp --exclude=etc/kubernetes/manifests etc/kubernetes && mv "+kept+".part "+kept+"; fi", ""); err != nil {
		return err
	}
	err := s.change(ctx, "kubeadm certs renew all", "")
	// Even as the worker stops
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	if err != nil {
		if backErr := s.change(ctx, putBack, ""); backErr != nil {
			return fmt.Errorf("%w; the certificates from before are in %s, as Velrod couldn't put them back: %w", err, kept, backErr)
		}
		s.log(runlog.Info, "Put the certificates from before back.")
	}
	return firstErr(err, s.change(ctx, "rm -f "+kept, ""))
}

// stopGrace is how long the control plane's containers get to stop, in seconds. The API server takes all it's given, as it
// waits for watches that never end, and answers nothing new meanwhile
const stopGrace = "5"

// restartControlPlane restarts the control plane's components, which read their certificates as they start, and waits for
// each to be ready in a container of its own. Removing their Pods from the runtime has the kubelet make them again at once,
// where it would wait, longer each time, to start a container again that stopped. The cluster's workloads run on.
func (s *stageChanges) restartControlPlane(ctx context.Context, r stageRun) error {
	components, err := s.staticComponents(ctx)
	if err != nil {
		return err
	}
	socket, err := s.kubeletSocket(ctx, criSocket(r.cluster))
	if err != nil {
		return err
	}
	before, err := s.ids(ctx, "the control plane's containers", allContainers(socket, controlPlaneComponents))
	if err != nil {
		return err
	}
	pods, err := s.ids(ctx, "the control plane's Pods",
		crictl(socket)+" pods -q --namespace kube-system --name "+remote.Quote("^("+strings.Join(components, "|")+")-"+r.node.Name+"$"))
	if err != nil {
		return err
	}
	s.log(runlog.Info, fmt.Sprintf("Restarting %s with the new certificates. The API server stops answering for some seconds, and the cluster's workloads keep running.",
		prose.JoinAnd(components)))
	s.changes = append(s.changes, Change{Kind: ChangeRestart, Files: components})
	// What one of these couldn't do, as when the kubelet gets to a container first, is in the log: what counts is what comes back
	do := func(what string, ids []string) error {
		if len(ids) == 0 {
			return nil
		}
		return s.change(ctx, crictl(socket)+" "+what+" "+strings.Join(ids, " ")+" || true", "")
	}
	// Those that lead go first, while the API server is there to hear it: the scheduler gives its lease up, which the next
	// one would wait out otherwise, with no Pod given a node meanwhile
	for _, together := range [][]string{{"kube-controller-manager", "kube-scheduler"}, {"etcd", "kube-apiserver"}} {
		running, err := s.ids(ctx, "the control plane's containers", runningContainers(socket, together))
		if err != nil {
			return err
		}
		if err := do("stop --timeout "+stopGrace, running); err != nil {
			return err
		}
	}
	if err := do("rmp -f", pods); err != nil {
		return err
	}
	if err := waitFor(ctx, readyTimeout, func() (string, error) { return s.notReady(ctx, r.node.Name, components, before) }); err != nil {
		return fmt.Errorf("the certificates are renewed, but the control plane wasn't ready in time after its restart: %w; "+
			"crictl ps -a on the node lists its containers, and journalctl -u kubelet says what the kubelet does with them", err)
	}
	s.log(runlog.Info, fmt.Sprintf("The control plane is ready again: %s.", prose.JoinAnd(components)))
	return nil
}

// staticComponents are the control plane's components the kubelet runs on the node from kubeadm's manifests, which has no
// etcd when it's kept elsewhere.
func (s *stageChanges) staticComponents(ctx context.Context) ([]string, error) {
	var paths, components []string
	for _, c := range controlPlaneComponents {
		paths = append(paths, "/etc/kubernetes/manifests/"+c+".yaml")
	}
	there, err := s.existing(ctx, paths)
	if err != nil {
		return nil, err
	}
	for i, c := range controlPlaneComponents {
		if slices.Contains(there, paths[i]) {
			components = append(components, c)
		}
	}
	if len(components) == 0 {
		return nil, errors.New("/etc/kubernetes/manifests has none of the control plane's components, so Velrod can't restart them")
	}
	return components, nil
}
