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
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/velrod-dev/velrod/apps/server/internal/actor"
	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/domains"
	"github.com/velrod-dev/velrod/apps/server/internal/garage"
	"github.com/velrod-dev/velrod/apps/server/internal/images"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/kube"
	"github.com/velrod-dev/velrod/apps/server/internal/projects"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
	"github.com/velrod-dev/velrod/apps/server/internal/volumes"
)

const (
	// tryTimeout is how long one try at a deploy goes on, the next carrying on from it, as a rollout lasts for as long as it
	// gets further: River takes a job still running after an hour for one whose worker died
	tryTimeout = 45 * time.Minute
	// reachTimeout bounds logging in to the cluster and making sure of the project's namespace
	reachTimeout = 2 * time.Minute
	// applyTimeout bounds applying a release
	applyTimeout = time.Minute
	// closeTimeout bounds closing and deleting what the release doesn't have
	closeTimeout = time.Minute
	// lookAfter bounds reading what a release's volumes hold once it's over
	lookAfter = time.Minute
	// letGoTimeout is how long a replica of a service that's gone may take to let go of its volumes, past the longest one
	// gets to stop
	letGoTimeout = 3 * time.Minute
	// backTimeout is how long going back tries to apply the live release, before a release of its own goes on with it
	backTimeout = 5 * time.Minute
	// busyRetry is how soon a release waiting for another of its service tries again
	busyRetry = 3 * time.Second
	// clusterRetry is how soon one waiting for its cluster's upgrade or rollback does
	clusterRetry = 10 * time.Second
	// reachRetry is how soon one waiting for its cluster to answer does
	reachRetry = 30 * time.Second
)

// ClusterGetter reads a cluster with its nodes, as *clusters.Store does.
type ClusterGetter interface {
	Get(ctx context.Context, id uuid.UUID) (clusters.Cluster, error)
}

// Namespaces makes an environment's namespace ready for services, and deletes one, waiting for it to go or only starting
// to, as *projects.Namespaces does.
type Namespaces interface {
	Prepare(ctx context.Context, cl clusters.Cluster, p projects.Project, env projects.Environment) error
	Admit(ctx context.Context, cl clusters.Cluster, p projects.Project, env projects.Environment) (there bool, err error)
	Delete(ctx context.Context, cl clusters.Cluster, env projects.Environment) error
	Discard(ctx context.Context, cl clusters.Cluster, env projects.Environment) error
}

// Connector connects to a cluster's API server as one of Velrod's accounts, as *kube.ControlPlanes does.
type Connector interface {
	Connect(ctx context.Context, cl clusters.Cluster, a kube.Account) (*kube.Conn, error)
}

// Domains sends visitors of a service's domains to a port of it, 0 for none, as *domains.Keeper does.
type Domains interface {
	Lead(ctx context.Context, c dynamic.Interface, s domains.Service, port int) error
}

// Volumes makes a service's volumes ready for its replica to mount, says which nodes it can never run on, has those it's made disks for outlive their claims, reads
// what they hold, moves them to another node and deletes what that left behind, and deletes those that rolling a cluster's
// upgrade back brought back, as *volumes.Keeper does.
type Volumes interface {
	Ensure(ctx context.Context, clients kubernetes.Interface, root volumes.Root, cl clusters.Cluster, ids []uuid.UUID, need volumes.Need, log func(string)) ([]volumes.Volume, error)
	Keep(ctx context.Context, root volumes.Root, ids []uuid.UUID) (bool, error)
	LookAt(ctx context.Context, cl clusters.Cluster, ids []uuid.UUID) error
	Unfit(ctx context.Context, clients kubernetes.Interface, cl clusters.Cluster, need volumes.Need) ([]string, error)
	CanMove(ctx context.Context, clients kubernetes.Interface, cl clusters.Cluster, m volumes.Move, need volumes.Need) error
	Move(ctx context.Context, cl clusters.Cluster, m volumes.Move, log func(string)) error
	Sweep(ctx context.Context, cl clusters.Cluster) error
	Undone(ctx context.Context, cl clusters.Cluster, since time.Time) error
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
	domains    Domains
	volumes    Volumes
	poll       time.Duration
	// tryFor is tryTimeout, and backFor backTimeout, but in tests
	tryFor, backFor time.Duration
	// inReplica is inReplica, but in tests
	inReplica func(conn *kube.Conn, svc Service) garage.Run
	now       func() time.Time
}

// NewDeployer returns a Deployer of the releases and services in store.
func NewDeployer(store *Store, clusters ClusterGetter, namespaces Namespaces, connect Connector, images ImageReader, domains Domains, volumes Volumes) *Deployer {
	return &Deployer{store: store, clusters: clusters, namespaces: namespaces, connect: connect, images: images, domains: domains, volumes: volumes, poll: 2 * time.Second, tryFor: tryTimeout, backFor: backTimeout,
		inReplica: inReplica, now: time.Now}
}

// DeployWorker deploys releases.
type DeployWorker struct {
	river.WorkerDefaults[DeployArgs]
	deployer *Deployer
}

// NewDeployWorker returns a DeployWorker that deploys as d.
func NewDeployWorker(d *Deployer) *DeployWorker { return &DeployWorker{deployer: d} }

// Timeout is past the longest a try goes on, and recording how it ended.
func (w *DeployWorker) Timeout(*river.Job[DeployArgs]) time.Duration {
	return tryTimeout + 5*time.Minute
}

func (w *DeployWorker) Work(ctx context.Context, job *river.Job[DeployArgs]) (err error) {
	defer jobs.Recover(&err)
	return w.deployer.deploy(ctx, job.Args.ReleaseID)
}

// deploy deploys the release once no other of its service is, and nothing else changes its cluster, and records how it
// ended. As the worker stops, or once it's gone on for tryFor, it leaves the release as it is, for the next try to carry on
// with. One that carries on, or puts the live release back, waits for a cluster it can't reach.
func (d *Deployer) deploy(ctx context.Context, id uuid.UUID) error {
	// What a deploy does is said even as the worker stops
	write := ReleaseLogs.Writer(context.WithoutCancel(ctx), d.store.pool, id)
	log := func(level runlog.Level, format string, args ...any) {
		write(uuid.Nil, level, fmt.Sprintf(format, args...))
	}
	// waitFor says once, however often it's tried, what the release waits for
	waitFor := func(what string, retry time.Duration) error {
		line := waitingLine + what
		if last, err := d.store.lastSaid(ctx, id); err == nil && last != line {
			log(runlog.Info, "%s", line)
		}
		return river.JobSnooze(retry)
	}
	r, err := d.store.begin(ctx, id)
	if first, ok := errors.AsType[*awaiting](err); ok {
		return waitFor(prose.JoinAnd(first.services)+" to deploy, which its variables refer to.", busyRetry)
	}
	switch {
	case errors.Is(err, errGone):
		return nil
	case errors.Is(err, errBusy):
		return river.JobSnooze(busyRetry)
	case scope.Held(err):
		return waitFor("the cluster's upgrade, its rollback or the renewal of its certificates to finish.", clusterRetry)
	case err != nil:
		return err
	}
	try, done := context.WithCancel(ctx)
	defer done()
	defer time.AfterFunc(d.tryFor, done).Stop()
	o := d.roll(try, r, log)
	switch stopped := jobs.Interrupted(ctx, o.err); {
	case o.err == nil:
	case stopped != nil:
		log(runlog.Info, "Velrod's worker is stopping. It carries on with v%d once it's started again.", r.release.Number)
		return stopped
	case stopping(try):
		return river.JobSnooze(0)
	case o.unreached && r.patient():
		if asked := d.store.cancelled(ctx, id); asked != nil {
			o.err = asked
			break
		}
		if err := d.store.wait(ctx, id); err != nil {
			return err
		}
		return waitFor("the cluster to take it. "+reasonOf(o.err, "Velrod couldn't reach it"), reachRetry)
	}
	// What it did is done, so a database that's away for a while, as while it restarts, mustn't undo it
	for wait := d.poll; ; wait *= 2 {
		err := d.store.finish(context.WithoutCancel(ctx), id, o)
		if err == nil {
			d.look(ctx, r)
		}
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

// look reads what the release's volumes hold, and a bucket's files, now that it's over, rather than leave them unread for a
// while, has Velrod remember a disk that a StorageClass made for it, and deletes what moving them left behind.
func (d *Deployer) look(ctx context.Context, r *run) {
	if len(r.release.Settings.Mounts) == 0 && r.release.MoveTo == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, lookAfter)
	defer cancel()
	cl, err := d.clusterOf(ctx, r.service.Environment)
	if err == nil {
		err = d.volumes.LookAt(ctx, cl, r.release.Settings.Mounts.IDs())
	}
	if err == nil && r.release.MoveTo != nil {
		err = d.volumes.Sweep(ctx, cl)
	}
	if svc, read := d.store.Get(ctx, r.service.ID); err == nil && read == nil && svc.runningBucket() {
		err = d.lookAtBuckets(ctx, cl, []Service{svc})
	}
	if err != nil {
		slog.Debug("couldn't read what a service holds after its deploy", "service", r.service.ID, "err", err)
	}
}

// patient reports whether the release waits for a cluster it can't reach, as nothing else would put right what's there.
func (r *run) patient() bool { return r.resumed || r.release.PutsBack }

// intro says in the release's log what the try at it does.
func (r *run) intro(log logf) {
	switch rel := r.release; {
	case rel.PutsBack:
		log(runlog.Info, "Putting v%d of %s back, as v%d, since the cluster may not have it.", rel.RedeployOfNumber, r.service.Name, rel.Number)
	case r.resumed:
		log(runlog.Info, "Carrying on with v%d of %s.", rel.Number, r.service.Name)
	case rel.RedeployOfNumber > 0 && rel.Settings.Bucket() != nil:
		log(runlog.Info, "Deploying v%d of %s, with the settings and image of v%d, and the key it has now.", rel.Number, r.service.Name, rel.RedeployOfNumber)
	case rel.RedeployOfNumber > 0:
		log(runlog.Info, "Deploying v%d of %s, with the settings, variables and image of v%d.", rel.Number, r.service.Name, rel.RedeployOfNumber)
	default:
		log(runlog.Info, "Deploying v%d of %s.", rel.Number, r.service.Name)
	}
	if len(r.absent) > 0 {
		log(runlog.Warning, "Its variables refer to %s, which %s nothing live, so nothing may answer there.", prose.JoinAnd(r.absent), prose.Agree(len(r.absent), "has", "have"))
	}
}

// reach gets to where the release runs: it makes sure of its project's namespace, connects to the cluster, and reads what
// its nodes are.
func (d *Deployer) reach(ctx context.Context, r *run) (conn *kube.Conn, archs []string, userNamespaces bool, cl clusters.Cluster, err error) {
	ctx, cancel := context.WithTimeout(ctx, reachTimeout)
	defer cancel()
	env := r.service.Environment
	if cl, err = d.clusterOf(ctx, env); err != nil {
		return nil, nil, false, cl, err
	}
	if err = d.namespaces.Prepare(ctx, cl, projects.Project{ID: r.service.ProjectID, Environment: env}, env); err != nil {
		return nil, nil, false, cl, err
	}
	if conn, err = d.connect.Connect(ctx, cl, kube.Deployer); err != nil {
		return nil, nil, false, cl, err
	}
	if archs, userNamespaces, err = nodeFacts(ctx, conn.Clients); err != nil {
		conn.Close()
		return nil, nil, false, cl, err
	}
	return conn, archs, userNamespaces, cl, nil
}

// roll deploys the release, and when it fails or is cancelled, goes back to how the service was.
func (d *Deployer) roll(ctx context.Context, r *run, log logf) outcome {
	started := d.now()
	rel := r.release
	if !r.patient() {
		r.intro(log)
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
	if r.problem != nil {
		return fail(r.problem)
	}
	conn, archs, userNamespaces, cl, err := d.reach(ctx, r)
	if err != nil {
		// Waiting changes nothing of a cluster that isn't set up any more, or a namespace that's someone else's
		_, final := errors.AsType[*failure](err)
		o.unreached = !final && !errors.Is(err, projects.ErrNamespaceExists)
		if o.unreached && r.patient() {
			o.err = err
			return o
		}
		return fail(err)
	}
	defer conn.Close()
	if r.patient() {
		r.intro(log)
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

	stop := func() error { return d.store.cancelled(ctx, rel.ID) }
	move := r.move()
	if t.avoids, err = d.volumes.Unfit(ctx, conn.Clients, cl, needOf(rel)); err == nil {
		err = d.readyVolumes(ctx, conn, cl, t, rel, move, log)
	}
	if err == nil {
		err = letGo(ctx, conn.Clients, t, rel.Settings.Mounts, d.waiter(stop), log)
	}
	if err != nil {
		o.unreached = rel.PutsBack
		return fail(err)
	}

	if err := d.certify(ctx, cl, r, &t, log); err != nil {
		return fail(err)
	}

	s := r.deployed.spec()
	s.image, s.user = rel.Image, rel.User
	if rel.PutsBack {
		s.settings.PreDeploy, s.stopped, s.back = "", r.service.Stopped, true
	}
	// One an earlier deploy couldn't stop must not run beside this release or its own command
	if err := d.stopCommands(ctx, conn.Clients, t, preDeployName(t, rel.Number), stopTimeout, log); err != nil {
		o.unreached = rel.PutsBack
		return fail(&failure{reasonOf(err, "Velrod couldn't make sure no earlier pre-deploy command still runs")})
	}
	var was []Port
	if r.previous != nil {
		was = r.previous.release.Settings.Ports
	}
	// From here on the cluster may not have what's live, whatever becomes of this try
	if err := d.store.stray(ctx, rel.ID); err != nil {
		return fail(err)
	}
	began, commandOver := d.now(), r.preDeploy.state != preDeployStarted
	if rel.Reason != "" {
		// It failed before its last try ended, so all that's left is going back
		err = &failure{rel.Reason}
	} else if s.settings.PreDeploy != "" && r.preDeploy.state != preDeployFinished {
		record := func(state preDeployState) error { return d.store.ran(ctx, rel.ID, state) }
		commandOver, err = d.preDeploy(ctx, conn.Clients, t, s, r.preDeploy, record, log, stop)
	}
	if err == nil {
		err = d.moveVolumes(ctx, conn, cl, t, rel, move, log, d.waiter(stop))
	}
	if err == nil {
		o.nodePorts, err = d.put(ctx, conn, t, s, was, log, stop)
	}
	if err != nil && rel.PutsBack {
		// There's nothing else to go back to, so it waits until the cluster takes it
		if _, o.unreached = errors.AsType[unapplied](err); o.unreached {
			o.err = err
			return o
		}
		return fail(err)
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
			o.nodePorts, o.settled = d.goBack(ctx, conn, cl, t, archs, r, err, log)
		}
		return o
	}
	log(runlog.Success, "v%d is live, after %s.", rel.Number, d.now().Sub(started).Round(time.Second))
	return o
}

// readyVolumes is makeVolumes, or for those that move first, makes sure that they can, as what would keep them from it shows
// while the service still runs.
func (d *Deployer) readyVolumes(ctx context.Context, conn *kube.Conn, cl clusters.Cluster, t target, rel Release, move *volumes.Move, log logf) error {
	if move != nil {
		return d.volumes.CanMove(ctx, conn.Clients, cl, *move, needOf(rel))
	}
	return d.makeVolumes(ctx, conn, cl, t, rel, log)
}

// makeVolumes makes what the release mounts ready for its replica, and has the target know where that is.
func (d *Deployer) makeVolumes(ctx context.Context, conn *kube.Conn, cl clusters.Cluster, t target, rel Release, log logf) error {
	if len(rel.Settings.Mounts) == 0 {
		return nil
	}
	made, err := d.volumes.Ensure(ctx, conn.Clients, conn, cl, rel.Settings.Mounts.IDs(), needOf(rel), func(line string) { log(runlog.Info, "%s", line) })
	for _, v := range made {
		t.volumes[v.ID] = v
	}
	return err
}

// certify has the target know the certificate of a service that has one, which it makes when that's due. A release that puts
// another back keeps the one there is, as a new one would restart what may run as it should.
func (d *Deployer) certify(ctx context.Context, cl clusters.Cluster, r *run, t *target, log logf) (err error) {
	if !r.release.Settings.runtime().Certificate {
		return nil
	}
	if r.release.PutsBack {
		if t.certificate, err = d.store.certificates.Current(ctx, t.service); err != nil || t.certificate != nil {
			return err
		}
	}
	names := []string{"localhost", "127.0.0.1", t.hostname, t.hostname + "." + t.namespace, t.hostname + "." + t.namespace + ".svc",
		t.hostname + "." + t.namespace + ".svc." + cl.DNSDomain}
	for _, n := range cl.Nodes {
		names = append(names, n.Address)
	}
	var made bool
	if t.certificate, made, err = d.store.certificates.For(ctx, t.environment, t.service, names, d.now()); made {
		log(runlog.Info, "Made it a TLS certificate, for its address in the project and the cluster's nodes.")
	}
	return err
}

// needOf is what the release asks of the node its volumes are on.
func needOf(rel Release) volumes.Need {
	return volumes.Need{CPU: rel.Settings.CPU, Memory: rel.Settings.Memory, Runs: images.Image{Platforms: rel.Platforms}.Builds, AVX: rel.Settings.runtime().AVX}
}

// move is where the release has the service's volumes go, nil when they stay, are there already, or all that's left of the
// release is going back.
func (r *run) move() *volumes.Move {
	home, to := volumes.Home(r.service.Volumes), r.release.MoveTo
	if to == nil || home == nil || *home.NodeID == to.Node || r.release.Reason != "" {
		return nil
	}
	return &volumes.Move{Service: r.service.ID, Release: r.release.ID, Node: to.Node}
}

// unapplied is why the cluster doesn't have all of a release: it couldn't be applied, or what it doesn't have couldn't be
// closed or deleted.
type unapplied struct{ error }

func (u unapplied) Unwrap() error { return u.error }

// put makes the service run s: it applies its objects, follows the rollout until its replicas are the only ones, and
// deletes what s doesn't have. The ports that were open stay so until then, for the replicas that answer at them, and s
// isn't running until they're closed. Going back, they close whatever keeps s from running, as nothing else would. It
// returns the ports on every node its ports opened on. It ends early with stop's error, asked between steps.
func (d *Deployer) put(ctx context.Context, conn *kube.Conn, t target, s spec, was []Port, log logf,
	stop func() error) (map[int]int, error) {
	if err := stop(); err != nil {
		return nil, err
	}
	objs, w := render(t, s), d.waiter(stop)
	nodePorts, err := d.follow(ctx, conn, t, s, objs, was, w, log)
	if err != nil && !s.back {
		return nodePorts, err
	}
	_, stuck := errors.AsType[unapplied](err)
	doing := fmt.Sprintf("close or delete what v%d doesn't have", s.number)
	if left := w.retry(ctx, closeTimeout, log, doing, func(ctx context.Context) (bool, error) {
		_, _, err := applyReach(ctx, conn.Clients, objs)
		err = cmp.Or(err, prune(ctx, conn.Clients, t, objs, !stuck))
		return err == nil, err
	}); left != nil {
		return nodePorts, unapplied{cmp.Or(err, left)}
	}
	return nodePorts, err
}

// follow applies what runs s and reaches it, with the ports in was still open, and follows the rollout until its replicas
// are the only ones. Going back, it goes on applying them for backFor, since the release that failed would otherwise go
// on rolling out once the cluster is back. The service's domains lead to it on the way. It returns an unapplied when it
// couldn't.
func (d *Deployer) follow(ctx context.Context, conn *kube.Conn, t target, s spec, objs objects, was []Port, w waiter, log logf) (map[int]int, error) {
	c := conn.Clients
	objs.services, objs.policies = reach(t, portsDuring(s.settings.Ports, was))
	ro := &rollout{podWatch: podWatch{waiter: w, clients: c, namespace: t.namespace, memory: s.settings.Memory, holder: t.holder(s.settings), log: log},
		runsAs: objs.runsAs, hostname: t.hostname, service: t.service.String(), number: s.number,
		lead: func(ctx context.Context) error {
			err := d.domains.Lead(ctx, conn.Dynamic, t.led(), mainPort(s.settings.Ports))
			if refused, ok := errors.AsType[*domains.RefusedError](err); ok {
				// Waiting changes nothing, and visitors come to the ports of replicas that are going meanwhile
				return &failure{refused.Error()}
			}
			return err
		},
		keep: func(ctx context.Context) (bool, error) { return d.volumes.Keep(ctx, conn, s.settings.Mounts.IDs()) },
		kept: len(s.settings.Mounts) == 0}
	var nodePorts map[int]int
	applied := func(ctx context.Context) (_ bool, err error) {
		if ro.before, err = restartsBefore(ctx, c, t); err != nil {
			return false, err
		}
		var w workload
		if nodePorts, w, err = apply(ctx, c, t, objs, log); err != nil {
			return false, err
		}
		ro.timedOut = w.timedOut
		return true, nil
	}
	var err error
	if s.back {
		err = w.retry(ctx, d.backFor, log, fmt.Sprintf("put v%d back", s.number), applied)
	} else {
		applying, cancel := context.WithTimeout(ctx, applyTimeout)
		_, err = applied(applying)
		cancel()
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
// for the deploy, and as the worker stops, the rest is for the next try. It returns the node ports the live release has
// now, as one that was closed opens at another, and whether the cluster has that release again, however its replicas do, or
// nothing, with none live.
func (d *Deployer) goBack(ctx context.Context, conn *kube.Conn, cl clusters.Cluster, t target, archs []string, r *run, err error, log logf) (nodePorts map[int]int, settled bool) {
	deleted := func() error {
		if c, ok := errors.AsType[*cancelled](d.store.cancelled(ctx, r.release.ID)); ok && c.deleting {
			return c
		}
		return nil
	}
	if deleted() != nil {
		return nil, false
	}
	if r.previous == nil {
		ctx, cancel := context.WithTimeout(ctx, closeTimeout)
		defer cancel()
		if _, ok := errors.AsType[*cancelled](err); !ok {
			log(runlog.Info, "There's no earlier release to go back to, so this one stays as it is, for you to fix.")
			return nil, false
		}
		err := deleteAll(ctx, conn.Clients, t)
		if err == nil {
			err = d.domains.Lead(ctx, conn.Dynamic, t.led(), 0)
		}
		if err != nil {
			log(runlog.Warning, "Velrod couldn't delete what it applied, so it tries again until it has: %s", prose.Sentence(err))
			return nil, false
		}
		log(runlog.Info, "There's no earlier release to go back to, so Velrod deleted what this one applied.")
		return nil, true
	}
	s := r.previous.spec()
	s.stopped, s.back = r.service.Stopped, true
	// Its image ran on them before, whatever they are now
	t.archs, _ = runsOn(images.Image{Platforms: r.previous.release.Platforms}, archs)
	log(runlog.Info, "Going back to v%d.", s.number)
	// The cluster may have lost what it mounts, which the release that failed had no need of
	unmade := d.makeVolumes(ctx, conn, cl, t, r.previous.release, log)
	if unmade != nil && !stopping(ctx) {
		log(runlog.Warning, "Velrod couldn't make sure of the volumes of v%d: %s", s.number, reasonOf(unmade, "The cluster didn't take them"))
	}
	// Its domains' visitors come to the port of the one that failed until they're led back, so that alone stays open till then
	var led []Port
	if port := mainPort(r.release.Settings.Ports); port != 0 {
		led = []Port{{Number: port}}
	}
	if nodePorts, err = d.put(ctx, conn, t, s, led, log, deleted); err != nil {
		if stopping(ctx) {
			return nodePorts, false
		}
		log(runlog.Error, "v%d didn't come back: %s", s.number, reasonOf(err, "Velrod couldn't put it back"))
		if _, ok := errors.AsType[unapplied](err); ok || unmade != nil {
			log(runlog.Warning, "Velrod puts v%d back once the cluster takes it, as a release of its own.", s.number)
			return nodePorts, false
		}
		return nodePorts, true
	}
	if s.stopped {
		log(runlog.Info, "v%d is back, stopped as it was.", s.number)
		return nodePorts, true
	}
	if !s.settings.runsAs().overlaps() {
		log(runlog.Info, "v%d is live again.", s.number)
		return nodePorts, true
	}
	log(runlog.Info, "v%d is live again; the service kept running throughout.", s.number)
	return nodePorts, true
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
	if e, ok := errors.AsType[*volumes.Error](err); ok {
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
