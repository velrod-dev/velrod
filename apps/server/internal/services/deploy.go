package services

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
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
)

// ClusterGetter reads a cluster with its nodes, as *clusters.Store does.
type ClusterGetter interface {
	Get(ctx context.Context, id uuid.UUID) (clusters.Cluster, error)
}

// Preparer makes an environment's namespace ready for services, as *projects.Namespaces does.
type Preparer interface {
	Prepare(ctx context.Context, cl clusters.Cluster, p projects.Project, env projects.Environment) error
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
	namespaces Preparer
	connect    Connector
	images     ImageReader
	poll       time.Duration
	now        func() time.Time
}

// NewDeployer returns a Deployer of the releases and services in store.
func NewDeployer(store *Store, clusters ClusterGetter, namespaces Preparer, connect Connector, images ImageReader) *Deployer {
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
	return stopTimeout + preDeployOver + rolloutTimeout + rollbackTimeout + 2*time.Minute
}

func (w *DeployWorker) Work(ctx context.Context, job *river.Job[DeployArgs]) (err error) {
	defer jobs.Recover(&err)
	return w.deployer.deploy(ctx, job.Args.ReleaseID)
}

// deploy deploys the release once no other of its service is, and records how it ended.
func (d *Deployer) deploy(ctx context.Context, id uuid.UUID) error {
	r, err := d.store.begin(ctx, id)
	switch {
	case errors.Is(err, errGone):
		return nil
	case errors.Is(err, errBusy):
		return river.JobSnooze(busyRetry)
	case err != nil:
		return err
	}
	write := ReleaseLogs.Writer(ctx, d.store.pool, id)
	log := func(level runlog.Level, format string, args ...any) {
		write(uuid.Nil, level, fmt.Sprintf(format, args...))
	}
	o := d.roll(ctx, r, log)
	return d.store.finish(context.WithoutCancel(ctx), id, o)
}

// roll deploys the release, and when it fails or is cancelled, goes back to how the service was.
func (d *Deployer) roll(ctx context.Context, r *run, log logf) outcome {
	started := d.now()
	rel, env := r.release, r.service.Environment
	if rel.RedeployOfNumber > 0 {
		log(runlog.Info, "Deploying v%d of %s, with the settings, variables and image of v%d.", rel.Number, r.service.Name, rel.RedeployOfNumber)
	} else {
		log(runlog.Info, "Deploying v%d of %s.", rel.Number, r.service.Name)
	}
	var o outcome
	fail := func(err error) outcome {
		o.err = err
		if c, ok := errors.AsType[*cancelled](err); ok {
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

	img, err := d.images.Read(ctx, cmp.Or(rel.Image, rel.Settings.Image), r.deployed.login, archs[0])
	if err != nil {
		return fail(err)
	}
	o.image = &img
	log(runlog.Info, "Read %s: %s, built for %s.", rel.Settings.Image, short(img.Digest), prose.JoinAnd(img.Platforms))
	t := targetOf(r.service)
	t.userNamespaces = userNamespaces
	if t.archs, err = runsOn(img, archs); err != nil {
		return fail(err)
	}
	if t.archs != nil {
		log(runlog.Warning, "It's built for %s only, so it runs only on the cluster's nodes of that architecture.", prose.JoinAnd(t.archs))
	}
	if !userNamespaces {
		log(runlog.Warning, "Not every node of %s can run containers in user namespaces of their own, so root in its containers is root on their node.", cl.Name)
	}

	s := r.deployed.spec()
	s.image, s.user = img.Pinned(), img.User
	stop := func() error { return d.store.cancelled(ctx, rel.ID) }
	// One an earlier deploy couldn't stop, or whose worker went, must not run beside this release or its own command
	if err := d.stopCommands(ctx, conn.Clients, t, stopTimeout, log); err != nil {
		return fail(&failure{reasonOf(err, "Velrod couldn't make sure no earlier pre-deploy command still runs")})
	}
	if err := stop(); err != nil {
		return fail(err)
	}
	var was []Port
	if r.previous != nil {
		was = r.previous.release.Settings.Ports
	}
	if o.nodePorts, err = d.put(ctx, conn.Clients, t, s, was, log, stop); err != nil {
		fail(err)
		d.goBack(ctx, conn.Clients, t, archs, r, err, log)
		return o
	}
	log(runlog.Success, "v%d is live, after %s.", rel.Number, d.now().Sub(started).Round(time.Second))
	return o
}

// put makes the service run s: it applies its Secrets, runs its pre-deploy command, if it has one, applies the rest,
// follows the rollout until its replicas are the only ones, and deletes what s doesn't have. The
// ports that were open stay so until then, for the replicas that answer at them, and s isn't running until they're
// closed. It returns the ports on every node its ports opened on. It ends early with stop's error, asked between steps.
func (d *Deployer) put(ctx context.Context, c kubernetes.Interface, t target, s spec, was []Port, log logf,
	stop func() error) (map[int]int, error) {
	objs := render(t, s)
	if err := applySecrets(ctx, c, objs, log); err != nil {
		return nil, err
	}
	if objs.job != nil {
		if err := d.preDeploy(ctx, c, t, objs.job, s.settings, log, stop); err != nil {
			return nil, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, rolloutTimeout)
	defer cancel()
	during := objs
	during.services, during.policies = reach(t, portsDuring(s.settings.Ports, was))
	nodePorts, err := apply(ctx, c, during, log)
	if err != nil {
		return nil, err
	}
	maps.DeleteFunc(nodePorts, func(port, _ int) bool { return !slices.Contains(s.settings.Ports, Port{Number: port, OnNodes: true}) })
	for _, port := range slices.Sorted(maps.Keys(nodePorts)) {
		log(runlog.Info, "Port %d is open on every node's address at port %d.", port, nodePorts[port])
	}
	w := d.waiter(stop)
	ro := &rollout{podWatch: podWatch{waiter: w, clients: c, namespace: t.namespace, memory: s.settings.Memory, log: log},
		hostname: t.hostname, service: t.service.String(), number: s.number}
	if err := ro.wait(ctx); err != nil {
		return nodePorts, err
	}
	doing := fmt.Sprintf("close or delete what v%d doesn't have", s.number)
	return nodePorts, w.retry(ctx, closeTimeout, log, doing, func(ctx context.Context) (bool, error) {
		_, _, err := applyReach(ctx, c, objs)
		err = cmp.Or(err, prune(ctx, c, t, objs))
		return err == nil, err
	})
}

// waiter waits as the Deployer does, until stop returns an error.
func (d *Deployer) waiter(stop func() error) waiter {
	return waiter{poll: d.poll, now: d.now, stop: stop}
}

// goBack puts the live release back after a deploy that ended with err, stopped if the service was, even as the worker
// stops, within rollbackTimeout. With no live release, what was cancelled goes, and what failed stays as it is. A service
// being deleted is left for its deletion, which waits for the deploy.
func (d *Deployer) goBack(ctx context.Context, c kubernetes.Interface, t target, archs []string, r *run, err error, log logf) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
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
	// Its command ran when it went live
	s.settings.PreDeploy = ""
	s.stopped = r.service.Stopped
	// Its image ran on them before, whatever they are now
	t.archs, _ = runsOn(images.Image{Platforms: r.previous.release.Platforms}, archs)
	log(runlog.Info, "Going back to v%d.", s.number)
	if _, err := d.put(ctx, c, t, s, nil, log, deleted); err != nil {
		log(runlog.Error, "v%d didn't come back: %s", s.number, reasonOf(err, "Velrod couldn't put it back"))
		return
	}
	if s.stopped {
		log(runlog.Info, "v%d is back, stopped as it was.", s.number)
		return
	}
	log(runlog.Info, "v%d is live again; the service kept running throughout.", s.number)
}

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
	return failed + ": " + prose.Sentence(err)
}

// short is a digest cut to its algorithm and first twelve hex digits, as people read them.
func short(digest string) string {
	algo, hex, ok := strings.Cut(digest, ":")
	if !ok || len(hex) < 12 {
		return digest
	}
	return algo + ":" + hex[:12]
}
