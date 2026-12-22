package services

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	appsv1 "k8s.io/api/apps/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/velrod-dev/velrod/apps/server/internal/actor"
	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/images"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/kube"
	"github.com/velrod-dev/velrod/apps/server/internal/projects"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
)

const (
	// rolloutTimeout bounds applying a release and following its rollout, past the Deployment's own progress deadline of
	// 10 minutes, and closing what it doesn't have
	rolloutTimeout = 12 * time.Minute
	// closeTimeout bounds closing and deleting what the release doesn't have
	closeTimeout = time.Minute
	// rollbackTimeout bounds going back to the live release, whose replicas never stopped
	rollbackTimeout = 5 * time.Minute
	// busyRetry is how soon a release waiting for another of its service tries again
	busyRetry = 3 * time.Second
	// clusterRetry is how soon one waiting for its cluster's upgrade or rollback does
	clusterRetry = 10 * time.Second
)

// ClusterGetter reads a cluster with its nodes, as *clusters.Store does.
type ClusterGetter interface {
	Get(ctx context.Context, id uuid.UUID) (clusters.Cluster, error)
}

// Namespaces makes an environment's namespace ready for services, and deletes one, waiting for it to go or only starting
// to, as *projects.Namespaces does.
type Namespaces interface {
	Prepare(ctx context.Context, cl clusters.Cluster, p projects.Project, env projects.Environment) error
	Delete(ctx context.Context, cl clusters.Cluster, env projects.Environment) error
	Discard(ctx context.Context, cl clusters.Cluster, env projects.Environment) error
}

// Connector connects to a cluster's API server as one of Velrod's accounts, as *kube.ControlPlanes does.
type Connector interface {
	Connect(ctx context.Context, cl clusters.Cluster, a kube.Account) (*kube.Conn, error)
}

// ImageReader reads images from their registries, as images.Reader does.
type ImageReader interface {
	Read(ctx context.Context, ref string, login *images.Login, arch string) (images.Image, error)
}

// Deployer deploys releases, and deletes services, on their clusters, as Velrod's deployer.
type Deployer struct {
	store      *Store
	clusters   ClusterGetter
	namespaces Namespaces
	connect    Connector
	images     ImageReader
	poll       time.Duration
	now        func() time.Time
}

// NewDeployer returns a Deployer of the releases and services in store.
func NewDeployer(store *Store, clusters ClusterGetter, namespaces Namespaces, connect Connector, images ImageReader) *Deployer {
	return &Deployer{store: store, clusters: clusters, namespaces: namespaces, connect: connect, images: images, poll: 2 * time.Second, now: time.Now}
}

// DeployWorker deploys releases.
type DeployWorker struct {
	river.WorkerDefaults[DeployArgs]
	deployer *Deployer
}

// NewDeployWorker returns a DeployWorker that deploys as d.
func NewDeployWorker(d *Deployer) *DeployWorker { return &DeployWorker{deployer: d} }

// Timeout is past the longest a deploy takes: stopping an earlier command, running its own, a rollout's deadline, and a
// rollback after it.
func (w *DeployWorker) Timeout(*river.Job[DeployArgs]) time.Duration {
	return stopTimeout + preDeployOver + rolloutTimeout + rollbackTimeout + 2*closeTimeout + 2*time.Minute
}

func (w *DeployWorker) Work(ctx context.Context, job *river.Job[DeployArgs]) (err error) {
	defer jobs.Recover(&err)
	return w.deployer.deploy(ctx, job.Args.ReleaseID, job.Attempt < job.MaxAttempts)
}

// deploy deploys the release once no other of its service is, and nothing else changes its cluster, and records how it
// ended. As the worker stops, it leaves the release as it is, for the next worker to carry on with. again is whether an
// error has it tried again.
func (d *Deployer) deploy(ctx context.Context, id uuid.UUID, again bool) error {
	// What a deploy does is said even as the worker stops
	write := ReleaseLogs.Writer(context.WithoutCancel(ctx), d.store.pool, id)
	log := func(level runlog.Level, format string, args ...any) {
		write(uuid.Nil, level, fmt.Sprintf(format, args...))
	}
	r, err := d.store.begin(ctx, id)
	switch {
	case errors.Is(err, errGone):
		return nil
	case errors.Is(err, errBusy):
		return river.JobSnooze(busyRetry)
	case errors.Is(err, scope.ErrUpgrading), errors.Is(err, scope.ErrRollingBack):
		// Said once, however often it's tried
		if lines, err := d.store.Logs(ctx, id, 0, 1); err == nil && len(lines) == 0 {
			log(runlog.Info, "Waiting for the cluster's upgrade, or its rollback, to finish.")
		}
		return river.JobSnooze(clusterRetry)
	case err != nil:
		return err
	}
	o := d.roll(ctx, r, log)
	if o.err != nil {
		if stopped := jobs.Interrupted(ctx, o.err); stopped != nil {
			log(runlog.Info, "Velrod's worker is stopping. It carries on with v%d once it's started again.", r.release.Number)
			return stopped
		}
		if r.resumed && !o.begun && again {
			// What the earlier try applied would stay as it is, so failing to reach the cluster once isn't the end of it
			return o.err
		}
	}
	// What it did is done, so a database that's away for a while, as while it restarts, mustn't undo it
	for wait := d.poll; ; wait *= 2 {
		err := d.store.finish(context.WithoutCancel(ctx), id, o)
		if err == nil || wait > 16*d.poll {
			return err
		}
		select {
		case <-ctx.Done():
			return cmp.Or(jobs.Interrupted(ctx, err), err)
		case <-time.After(wait):
		}
	}
}

// roll deploys the release, and when it fails or is cancelled, goes back to how the service was.
func (d *Deployer) roll(ctx context.Context, r *run, log logf) outcome {
	started := d.now()
	rel, env := r.release, r.service.Environment
	switch {
	case r.resumed:
		log(runlog.Info, "Carrying on with v%d of %s, as Velrod's worker stopped part way.", rel.Number, r.service.Name)
	case rel.PutsBack:
		log(runlog.Info, "Putting v%d of %s back, as v%d: rolling the cluster's upgrade back undid it.", rel.RedeployOfNumber, r.service.Name, rel.Number)
	case rel.RedeployOfNumber > 0:
		log(runlog.Info, "Deploying v%d of %s, with the settings, variables and image of v%d.", rel.Number, r.service.Name, rel.RedeployOfNumber)
	default:
		log(runlog.Info, "Deploying v%d of %s.", rel.Number, r.service.Name)
	}
	var o outcome
	fail := func(err error) outcome {
		o.err = err
		if stopping(ctx) {
			// Which is why, and the next try carries on
		} else if c, ok := errors.AsType[*cancelled](err); ok {
			log(runlog.Info, "%s", c.line())
		} else {
			log(runlog.Error, "%s", reasonOf(err, deployFailed))
		}
		return o
	}
	cl, err := d.clusterOf(ctx, env)
	if err != nil {
		return fail(err)
	}
	if err := d.namespaces.Prepare(ctx, cl, projects.Project{ID: r.service.ProjectID, Environment: env}, env); err != nil {
		return fail(err)
	}
	conn, err := d.connect.Connect(ctx, cl, kube.Deployer)
	if err != nil {
		return fail(err)
	}
	defer conn.Close()
	archs, userNamespaces, err := nodeFacts(ctx, conn.Clients)
	if err != nil {
		return fail(err)
	}

	// An earlier try read the image already, whose tag may lead elsewhere by now
	if len(rel.Platforms) == 0 {
		img, err := d.images.Read(ctx, cmp.Or(rel.Image, rel.Settings.Image), r.deployed.login, archs[0])
		if err == nil {
			err = d.store.pin(ctx, rel.ID, img)
		}
		if err != nil {
			return fail(err)
		}
		log(runlog.Info, "Read %s: %s, built for %s.", rel.Settings.Image, short(img.Digest), prose.JoinAnd(img.Platforms))
		rel.Image, rel.Platforms, rel.User = img.Pinned(), img.Platforms, img.User
	}
	t := targetOf(r.service)
	t.userNamespaces = userNamespaces
	if t.archs, err = runsOn(images.Image{Platforms: rel.Platforms}, archs); err != nil {
		return fail(err)
	}
	if t.archs != nil {
		log(runlog.Warning, "It's built for %s only, so it runs only on the cluster's nodes of that architecture.", prose.JoinAnd(t.archs))
	}
	if !userNamespaces {
		log(runlog.Warning, "Not every node of %s can run containers in user namespaces of their own, so root in its containers is root on their node.", cl.Name)
	}

	s := r.deployed.spec()
	s.image, s.user, s.since = rel.Image, rel.User, r.since
	if rel.PutsBack {
		s.settings.PreDeploy, s.stopped = "", r.service.Stopped
	}
	stop := func() error { return d.store.cancelled(ctx, rel.ID) }
	// One an earlier deploy couldn't stop must not run beside this release or its own command
	if err := d.stopCommands(ctx, conn.Clients, t, preDeployName(t, rel.Number), stopTimeout, log); err != nil {
		return fail(&failure{reasonOf(err, "Velrod couldn't make sure no earlier pre-deploy command still runs")})
	}
	var was []Port
	if r.previous != nil {
		was = r.previous.release.Settings.Ports
	}
	o.begun = true
	began, commandOver := d.now(), true
	switch {
	case rel.Reason != "":
		// It failed before the worker stopped, so all that's left is going back
		err, commandOver = &failure{rel.Reason}, s.settings.PreDeploy == ""
	case s.settings.PreDeploy != "":
		commandOver, err = d.preDeploy(ctx, conn.Clients, t, s, log, stop)
	}
	if err == nil {
		o.nodePorts, err = d.put(ctx, conn.Clients, t, s, was, log, stop)
	}
	if err != nil {
		fail(err)
		if stopping(ctx) {
			return o
		}
		if _, ok := errors.AsType[*cancelled](err); !ok {
			if err := d.store.failing(ctx, rel.ID, reasonOf(err, deployFailed)); err != nil {
				slog.Warn("couldn't record why a deploy failed before going back", "release", rel.ID, "err", err)
			}
		}
		if !commandOver {
			// It can't go on beside what's put back, however long stopping it takes
			d.endCommands(ctx, conn.Clients, t, max(stopTimeout, began.Add(preDeployOver).Sub(d.now())), log)
		}
		if !stopping(ctx) {
			d.goBack(ctx, conn.Clients, t, archs, r, err, log)
		}
		return o
	}
	log(runlog.Success, "v%d is live, after %s.", rel.Number, d.now().Sub(started).Round(time.Second))
	return o
}

// unapplied is why a release's Deployment couldn't be applied, so it's still the one before's.
type unapplied struct{ error }

func (u unapplied) Unwrap() error { return u.error }

// put makes the service run s: it applies its objects, follows the rollout until its replicas are the only ones, and
// deletes what s doesn't have. The ports that were open stay so until then, for the replicas that answer at them, and s
// isn't running until they're closed. Going back, they close whatever keeps s from running, as nothing else would. It
// returns the ports on every node its ports opened on. It ends early with stop's error, asked between steps.
func (d *Deployer) put(ctx context.Context, c kubernetes.Interface, t target, s spec, was []Port, log logf,
	stop func() error) (map[int]int, error) {
	if err := stop(); err != nil {
		return nil, err
	}
	objs, w := render(t, s), d.waiter(stop)
	nodePorts, err := d.follow(ctx, c, t, s, objs, was, w, log)
	if err != nil && !s.back {
		return nodePorts, err
	}
	_, stuck := errors.AsType[unapplied](err)
	doing := fmt.Sprintf("close or delete what v%d doesn't have", s.number)
	return nodePorts, cmp.Or(err, w.retry(ctx, closeTimeout, log, doing, func(ctx context.Context) (bool, error) {
		_, _, err := applyReach(ctx, c, objs)
		err = cmp.Or(err, prune(ctx, c, t, objs, !stuck))
		return err == nil, err
	}))
}

// follow applies what runs s and reaches it, with the ports in was still open, and follows the rollout until its replicas
// are the only ones, within rolloutTimeout, or rollbackTimeout going back. Going back, it applies them until it can, since
// the release that failed would otherwise go on rolling out once the cluster is back. It returns an unapplied when it
// couldn't.
func (d *Deployer) follow(ctx context.Context, c kubernetes.Interface, t target, s spec, objs objects, was []Port, w waiter, log logf) (map[int]int, error) {
	within := rolloutTimeout
	if s.back {
		within = rollbackTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	objs.services, objs.policies = reach(t, portsDuring(s.settings.Ports, was))
	ro := &rollout{podWatch: podWatch{waiter: w, clients: c, namespace: t.namespace, memory: s.settings.Memory, log: log},
		hostname: t.hostname, service: t.service.String(), number: s.number}
	var nodePorts map[int]int
	applied := func(ctx context.Context) (_ bool, err error) {
		if ro.before, err = restartsBefore(ctx, c, t); err != nil {
			return false, err
		}
		var dep *appsv1.Deployment
		if nodePorts, dep, err = apply(ctx, c, objs, log); err != nil {
			return false, err
		}
		ro.timedOut = timedOut(dep)
		return true, nil
	}
	var err error
	if s.back {
		err = w.retry(ctx, within, log, fmt.Sprintf("put v%d back", s.number), applied)
	} else {
		_, err = applied(ctx)
	}
	if err != nil {
		return nil, unapplied{err}
	}
	maps.DeleteFunc(nodePorts, func(port, _ int) bool { return !slices.Contains(s.settings.Ports, Port{Number: port, OnNodes: true}) })
	for _, port := range slices.Sorted(maps.Keys(nodePorts)) {
		log(runlog.Info, "Port %d is open on every node's address at port %d.", port, nodePorts[port])
	}
	return nodePorts, ro.wait(ctx)
}

// waiter waits as the Deployer does, until stop returns an error.
func (d *Deployer) waiter(stop func() error) waiter {
	return waiter{poll: d.poll, now: d.now, stop: stop}
}

// goBack puts the live release back after a deploy that ended with err, stopped if the service was. With no live release,
// what was cancelled goes, and what failed stays as it is. A service being deleted is left for its deletion, which waits
// for the deploy, and as the worker stops, the rest is for the next try.
func (d *Deployer) goBack(ctx context.Context, c kubernetes.Interface, t target, archs []string, r *run, err error, log logf) {
	ctx, cancel := context.WithTimeout(ctx, rollbackTimeout+2*closeTimeout)
	defer cancel()
	deleted := func() error {
		if c, ok := errors.AsType[*cancelled](d.store.cancelled(ctx, r.release.ID)); ok && c.deleting {
			return c
		}
		return nil
	}
	if deleted() != nil {
		return
	}
	if r.previous == nil {
		if _, ok := errors.AsType[*cancelled](err); !ok {
			log(runlog.Info, "There's no earlier release to go back to, so this one stays as it is, for you to fix.")
		} else if err := deleteAll(ctx, c, t); err != nil {
			log(runlog.Warning, "Velrod couldn't delete what it applied: %s", prose.Sentence(err))
		} else {
			log(runlog.Info, "There's no earlier release to go back to, so Velrod deleted what this one applied.")
		}
		return
	}
	s := r.previous.spec()
	s.stopped, s.back = r.service.Stopped, true
	// Its image ran on them before, whatever they are now
	t.archs, _ = runsOn(images.Image{Platforms: r.previous.release.Platforms}, archs)
	log(runlog.Info, "Going back to v%d.", s.number)
	if _, err := d.put(ctx, c, t, s, nil, log, deleted); err != nil {
		if stopping(ctx) {
			return
		}
		log(runlog.Error, "v%d didn't come back: %s", s.number, reasonOf(err, "Velrod couldn't put it back"))
		if _, ok := errors.AsType[unapplied](err); ok {
			log(runlog.Warning, "The cluster still has v%d, which may run in place of v%d until you deploy again.", r.release.Number, s.number)
		}
		return
	}
	if s.stopped {
		log(runlog.Info, "v%d is back, stopped as it was.", s.number)
		return
	}
	log(runlog.Info, "v%d is live again; the service kept running throughout.", s.number)
}

// stopping reports whether the worker is stopping, which cancels its jobs' contexts, and so whatever they waited for.
func stopping(ctx context.Context) bool { return errors.Is(ctx.Err(), context.Canceled) }

// cancelled is a deploy that stopped part way: someone cancelled it, or its service or project is being deleted.
type cancelled struct {
	by       actor.Actor
	deleting bool
}

func (c *cancelled) Error() string { return "the deploy was cancelled" }

// line says so in the release's log.
func (c *cancelled) line() string {
	if c.deleting {
		return deletingLine
	}
	return cancelledLine(c.by, "while it deployed")
}

const deletingLine = "Cancelled, as the service is being deleted."

// clusterOf is the cluster the environment is on, or a *failure when nothing can run on it any more.
func (d *Deployer) clusterOf(ctx context.Context, env projects.Environment) (clusters.Cluster, error) {
	cl, err := d.clusters.Get(ctx, env.ClusterID)
	if err == nil && !projects.TakesProjects(cl) {
		err = &failure{fmt.Sprintf("%s isn't set up any more, so nothing can run on it.", cl.Name)}
	}
	return cl, err
}

// nodeFacts reads the cluster's Nodes: their architectures, the most common first, and whether every one can run
// Pods in user namespaces of their own.
func nodeFacts(ctx context.Context, c kubernetes.Interface) ([]string, bool, error) {
	nodes, err := c.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, false, err
	}
	if len(nodes.Items) == 0 {
		return nil, false, &failure{"The cluster has no Nodes to run it on."}
	}
	count := map[string]int{}
	userNamespaces := true
	for _, n := range nodes.Items {
		count[n.Status.NodeInfo.Architecture]++
		userNamespaces = userNamespaces && kube.NodeUserNamespaces(n)
	}
	archs := slices.SortedFunc(maps.Keys(count), func(a, b string) int { return cmp.Or(count[b]-count[a], strings.Compare(a, b)) })
	return archs, userNamespaces, nil
}

// runsOn is the architectures of the cluster's the image is built for, or nil when it's built for all of them; a
// *failure when it's built for none.
func runsOn(img images.Image, archs []string) ([]string, error) {
	var built []string
	for _, a := range archs {
		if img.Builds(a) {
			built = append(built, a)
		}
	}
	switch {
	case len(built) == 0:
		return nil, &failure{fmt.Sprintf("The image isn't built for %s, which the cluster's nodes run, only for %s.",
			prose.JoinAnd(archs), prose.JoinAnd(img.Platforms))}
	case len(built) == len(archs):
		return nil, nil
	}
	slices.Sort(built)
	return built, nil
}

// deployFailed starts why a deploy failed when nothing Velrod knows explains it.
const deployFailed = "Velrod couldn't finish the deploy"

// reasonOf says why something Velrod did on a cluster failed, in a sentence or two for the person to act on: what
// explains itself, or else the error after failed, which says what Velrod couldn't do.
func reasonOf(err error, failed string) string {
	return cmp.Or(knownReason(err), failed+": "+prose.Sentence(err))
}

// knownReason is what an error that explains itself says, whatever wraps it, and empty for any other.
func knownReason(err error) string {
	if f, ok := errors.AsType[*failure](err); ok {
		return f.reason
	}
	if e, ok := errors.AsType[*images.Error](err); ok {
		return e.Reason
	}
	if e, ok := errors.AsType[*projects.ClusterError](err); ok {
		return e.Reason
	}
	if e, ok := errors.AsType[*kube.LoginError](err); ok {
		return e.Reason
	}
	if status, ok := errors.AsType[*k8serrors.StatusError](err); ok {
		return "Kubernetes refused it: " + prose.EndSentence(status.ErrStatus.Message)
	}
	return ""
}

// short is a digest cut to its algorithm and first twelve hex digits, as people read them.
func short(digest string) string {
	algo, hex, ok := strings.Cut(digest, ":")
	if !ok || len(hex) < 12 {
		return digest
	}
	return algo + ":" + hex[:12]
}
