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
	// rolloutTimeout bounds following a rollout, past the Deployment's own progress deadline of 10 minutes
	rolloutTimeout = 11 * time.Minute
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

// Timeout is past the longest a deploy takes: its pre-deploy command, a rollout's deadline, and a rollback after it.
func (w *DeployWorker) Timeout(*river.Job[DeployArgs]) time.Duration {
	return preDeployTimeout + rolloutTimeout + rollbackTimeout + 2*time.Minute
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

// roll deploys the release, and on a failure applies the live release again, whose replicas kept running. Cancelled
// with no live release, it deletes what it applied.
func (d *Deployer) roll(ctx context.Context, r *run, log logf) outcome {
	started := d.now()
	rel := r.release
	if rel.RedeployOfNumber > 0 {
		log(runlog.Info, "Deploying v%d of %s, with the settings, variables and image of v%d.", rel.Number, r.service.Name, rel.RedeployOfNumber)
	} else {
		log(runlog.Info, "Deploying v%d of %s.", rel.Number, r.service.Name)
	}
	var o outcome
	fail := func(err error) outcome {
		if c, ok := errors.AsType[*cancelled](err); ok {
			o.cancelled, o.cancelledBy = true, c.by
			log(runlog.Info, "%s", cancelledLine(c.by, "while it deployed"))
			return o
		}
		o.failure = reasonOf(err)
		log(runlog.Error, "%s", o.failure)
		return o
	}
	stop := func() error {
		if by, ok := d.store.cancelledBy(ctx, rel.ID); ok {
			return &cancelled{by}
		}
		return nil
	}
	cl, err := d.clusters.Get(ctx, r.service.Environment.ClusterID)
	if err != nil {
		return fail(err)
	}
	if !projects.TakesProjects(cl) {
		return fail(&failure{fmt.Sprintf("%s isn't set up any more, so nothing can run on it.", cl.Name)})
	}
	env := r.service.Environment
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

	ref := cmp.Or(rel.Image, rel.Settings.Image)
	img, err := d.images.Read(ctx, ref, r.deployed.login, archs[0])
	if err != nil {
		return fail(err)
	}
	o.image, o.read = img, true
	log(runlog.Info, "Read %s: %s, built for %s.", rel.Settings.Image, short(img.Digest), prose.JoinAnd(img.Platforms))
	t := target{project: r.service.ProjectID, environment: env.ID, service: r.service.ID, namespace: env.Namespace,
		hostname: r.service.Hostname, userNamespaces: userNamespaces}
	if t.archs, err = runsOn(img, archs); err != nil {
		return fail(err)
	}
	if t.archs != nil {
		log(runlog.Warning, "It's built for %s only, so it runs only on the cluster's nodes of that architecture.", prose.JoinAnd(t.archs))
	}
	if !userNamespaces {
		log(runlog.Warning, "Not every node of %s can run containers in user namespaces of their own, so root in its containers is root on their node.", cl.Name)
	}
	if err := stop(); err != nil {
		return fail(err)
	}

	objs := render(t, spec{number: rel.Number, settings: rel.Settings, image: img.Pinned(), user: img.User,
		variables: r.deployed.variables, login: r.deployed.login})
	// What's applied may follow others applied already, which going back undoes
	undo := func(err error) outcome {
		fail(err)
		if o.cancelled && r.previous == nil {
			d.discard(context.WithoutCancel(ctx), conn.Clients, t, log)
		} else {
			d.rollBack(context.WithoutCancel(ctx), conn.Clients, t, archs, r.previous, log)
		}
		return o
	}
	// The pre-deploy command reads the variables, so their Secret goes first, and the rest after it
	if objs.job != nil {
		if _, err := apply(ctx, conn.Clients, objects{secrets: objs.secrets}, log); err != nil {
			return undo(err)
		}
		if err := d.preDeploy(ctx, conn.Clients, objs.job, rel.Settings, log, stop); err != nil {
			return undo(err)
		}
	}
	rest := objs
	if objs.job != nil {
		rest.secrets = nil
	}
	if o.nodePorts, err = apply(ctx, conn.Clients, rest, log); err != nil {
		return undo(err)
	}
	if len(o.nodePorts) > 0 {
		for _, port := range slices.Sorted(maps.Keys(o.nodePorts)) {
			log(runlog.Info, "Port %d is open on every node's address at port %d.", port, o.nodePorts[port])
		}
	}
	waitCtx, cancel := context.WithTimeout(ctx, rolloutTimeout)
	defer cancel()
	ro := &rollout{clients: conn.Clients, namespace: env.Namespace, hostname: t.hostname, service: t.service.String(), number: rel.Number,
		memory: rel.Settings.Memory, poll: d.poll, now: d.now, log: log, stop: stop}
	if err := ro.wait(waitCtx); err != nil {
		return undo(err)
	}
	if err := prune(ctx, conn.Clients, t, objs); err != nil {
		log(runlog.Warning, "Velrod couldn't delete what the last release had and this one doesn't: %s", prose.Sentence(err))
	}
	log(runlog.Success, "v%d is live, after %s.", rel.Number, d.now().Sub(started).Round(time.Second))
	return o
}

// cancelled is a deploy someone cancelled while it ran.
type cancelled struct{ by actor.Actor }

func (c *cancelled) Error() string { return "the deploy was cancelled" }

// discard deletes what a cancelled first release applied, so nothing of it runs.
func (d *Deployer) discard(ctx context.Context, c kubernetes.Interface, t target, log logf) {
	err := c.AppsV1().Deployments(t.namespace).Delete(ctx, t.hostname, metav1.DeleteOptions{})
	if err == nil || k8serrors.IsNotFound(err) {
		err = deleteObjects(ctx, c, t.namespace, t.service, func(string, string) bool { return true })
	}
	if err != nil {
		log(runlog.Warning, "Velrod couldn't delete what it applied: %s", prose.Sentence(err))
		return
	}
	log(runlog.Info, "There's no earlier release to go back to, so Velrod deleted what this one applied.")
}

// rollBack applies the live release again after a failed one, and follows it until its replicas are the only ones.
// Without one, the failed release stays as it is.
func (d *Deployer) rollBack(ctx context.Context, c kubernetes.Interface, t target, archs []string, previous *deployed, log logf) {
	if previous == nil {
		log(runlog.Info, "There's no earlier release to go back to, so this one stays as it is, for you to fix.")
		return
	}
	prev := previous.release
	img := images.Image{Platforms: prev.Platforms}
	var err error
	if t.archs, err = runsOn(img, archs); err != nil {
		t.archs = nil
	}
	objs := render(t, spec{number: prev.Number, settings: prev.Settings, image: prev.Image, user: prev.User,
		variables: previous.variables, login: previous.login})
	log(runlog.Info, "Going back to v%d.", prev.Number)
	if _, err := apply(ctx, c, objs, log); err != nil {
		log(runlog.Error, "Velrod couldn't go back to v%d: %s", prev.Number, reasonOf(err))
		return
	}
	waitCtx, cancel := context.WithTimeout(ctx, rollbackTimeout)
	defer cancel()
	ro := &rollout{clients: c, namespace: t.namespace, hostname: t.hostname, service: t.service.String(), number: prev.Number,
		memory: prev.Settings.Memory, poll: d.poll, now: d.now, log: log}
	if err := ro.wait(waitCtx); err != nil {
		log(runlog.Error, "v%d didn't come back: %s", prev.Number, reasonOf(err))
		return
	}
	if err := prune(ctx, c, t, objs); err != nil {
		log(runlog.Warning, "Velrod couldn't delete what the failed release added: %s", prose.Sentence(err))
	}
	log(runlog.Info, "v%d is live again; its replicas kept running throughout.", prev.Number)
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

// apply applies the objects in order, as Velrod's field manager, whose settings win over any made since, and returns
// the ports on every node Kubernetes assigned the service's ports. Its pre-deploy command's Job isn't among them.
func apply(ctx context.Context, c kubernetes.Interface, o objects, log logf) (map[int]int, error) {
	opts := metav1.ApplyOptions{FieldManager: "velrod", Force: true}
	var applied []string
	nodePorts := map[int]int{}
	for _, s := range o.secrets {
		if _, err := c.CoreV1().Secrets(*s.Namespace).Apply(ctx, s, opts); err != nil {
			return nil, err
		}
		applied = append(applied, "Secret "+*s.Name)
	}
	for _, s := range o.services {
		res, err := c.CoreV1().Services(*s.Namespace).Apply(ctx, s, opts)
		if err != nil {
			return nil, err
		}
		for _, p := range res.Spec.Ports {
			if p.NodePort != 0 {
				nodePorts[int(p.Port)] = int(p.NodePort)
			}
		}
		applied = append(applied, "Service "+*s.Name)
	}
	for _, p := range o.policies {
		if _, err := c.NetworkingV1().NetworkPolicies(*p.Namespace).Apply(ctx, p, opts); err != nil {
			return nil, err
		}
		applied = append(applied, "NetworkPolicy "+*p.Name)
	}
	if o.deployment != nil {
		if _, err := c.AppsV1().Deployments(*o.deployment.Namespace).Apply(ctx, o.deployment, opts); err != nil {
			return nil, err
		}
		applied = append(applied, "Deployment "+*o.deployment.Name)
	}
	for _, b := range o.budgets {
		if _, err := c.PolicyV1().PodDisruptionBudgets(*b.Namespace).Apply(ctx, b, opts); err != nil {
			return nil, err
		}
		applied = append(applied, "PodDisruptionBudget "+*b.Name)
	}
	if len(applied) > 0 {
		log(runlog.Info, "Applied %s.", prose.JoinAnd(applied))
	}
	return nodePorts, nil
}

// prune deletes the service's objects these objects don't name, as a port's or the variables' that a release before
// had: of each kind but its Deployment, which is the same one throughout.
func prune(ctx context.Context, c kubernetes.Interface, t target, o objects) error {
	keep := map[string]bool{}
	for _, s := range o.secrets {
		keep["Secret/"+*s.Name] = true
	}
	for _, s := range o.services {
		keep["Service/"+*s.Name] = true
	}
	for _, p := range o.policies {
		keep["NetworkPolicy/"+*p.Name] = true
	}
	for _, b := range o.budgets {
		keep["PodDisruptionBudget/"+*b.Name] = true
	}
	// A finished pre-deploy command's Job goes on its own, an hour after, so Logs keeps its output that long
	return deleteObjects(ctx, c, t.namespace, t.service, func(kind, name string) bool { return kind != "Job" && !keep[kind+"/"+name] })
}

// deleteObjects deletes the service's objects that drop says to, of each kind Velrod makes for it but its Deployment, a
// Job with its Pod.
func deleteObjects(ctx context.Context, c kubernetes.Interface, namespace string, service uuid.UUID, drop func(kind, name string) bool) error {
	sel := metav1.ListOptions{LabelSelector: serviceLabel + "=" + service.String()}
	gone := func(err error) error {
		if k8serrors.IsNotFound(err) {
			return nil
		}
		return err
	}
	secrets, err := c.CoreV1().Secrets(namespace).List(ctx, sel)
	if err != nil {
		return err
	}
	for _, s := range secrets.Items {
		if drop("Secret", s.Name) {
			if err := gone(c.CoreV1().Secrets(namespace).Delete(ctx, s.Name, metav1.DeleteOptions{})); err != nil {
				return err
			}
		}
	}
	svcs, err := c.CoreV1().Services(namespace).List(ctx, sel)
	if err != nil {
		return err
	}
	for _, s := range svcs.Items {
		if drop("Service", s.Name) {
			if err := gone(c.CoreV1().Services(namespace).Delete(ctx, s.Name, metav1.DeleteOptions{})); err != nil {
				return err
			}
		}
	}
	policies, err := c.NetworkingV1().NetworkPolicies(namespace).List(ctx, sel)
	if err != nil {
		return err
	}
	for _, p := range policies.Items {
		if drop("NetworkPolicy", p.Name) {
			if err := gone(c.NetworkingV1().NetworkPolicies(namespace).Delete(ctx, p.Name, metav1.DeleteOptions{})); err != nil {
				return err
			}
		}
	}
	jobs, err := c.BatchV1().Jobs(namespace).List(ctx, sel)
	if err != nil {
		return err
	}
	background := metav1.DeletePropagationBackground
	for _, j := range jobs.Items {
		if drop("Job", j.Name) {
			if err := gone(c.BatchV1().Jobs(namespace).Delete(ctx, j.Name, metav1.DeleteOptions{PropagationPolicy: &background})); err != nil {
				return err
			}
		}
	}
	budgets, err := c.PolicyV1().PodDisruptionBudgets(namespace).List(ctx, sel)
	if err != nil {
		return err
	}
	for _, b := range budgets.Items {
		if drop("PodDisruptionBudget", b.Name) {
			if err := gone(c.PolicyV1().PodDisruptionBudgets(namespace).Delete(ctx, b.Name, metav1.DeleteOptions{})); err != nil {
				return err
			}
		}
	}
	return nil
}

// reasonOf says why a deploy failed, in a sentence or two for the person to act on.
func reasonOf(err error) string {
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
	return "Velrod couldn't finish the deploy: " + prose.Sentence(err)
}

// short is a digest cut to its algorithm and first twelve hex digits, as people read them.
func short(digest string) string {
	algo, hex, ok := strings.Cut(digest, ":")
	if !ok || len(hex) < 12 {
		return digest
	}
	return algo + ":" + hex[:12]
}
