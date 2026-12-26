package services

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/cache"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/kube"
	"github.com/velrod-dev/velrod/apps/server/internal/projects"
)

const (
	// watcherLock is the Postgres advisory lock the worker watching services holds, so no two do: "velrodsw" in ASCII
	watcherLock int64 = 0x76656c726f647377
	// lockRetry is how often a worker that doesn't hold it tries for it again
	lockRetry = 30 * time.Second
	// reconcileEvery is how often the watcher looks for clusters that gained or lost their services
	reconcileEvery = 30 * time.Second
	// flushEvery is how often it writes what changed, and freshEvery how often it says what it reads is still so
	flushEvery = time.Second
	freshEvery = time.Minute
	// writeTimeout bounds each write, and readTimeout asking a cluster whether it's there
	writeTimeout = 10 * time.Second
	readTimeout  = 10 * time.Second
	// managed is the label of everything Velrod makes for services
	managed = "app.kubernetes.io/managed-by=velrod"
)

// ClusterLister lists the clusters Velrod knows, as *clusters.Store does.
type ClusterLister interface {
	List(ctx context.Context) ([]clusters.Cluster, error)
}

// Watcher keeps what Velrod reads of services' workloads and Pods, from every cluster with services, as they
// change: informers through the deployer's connection to each, which a write turns into service_status.
type Watcher struct {
	pool     *pgxpool.Pool
	clusters ClusterLister
	connect  Connector
	now      func() time.Time
}

// NewWatcher returns a Watcher of the services in pool, on the clusters lists, connecting as connect does.
func NewWatcher(pool *pgxpool.Pool, clusters ClusterLister, connect Connector) *Watcher {
	return &Watcher{pool: pool, clusters: clusters, connect: connect, now: time.Now}
}

// Run watches until ctx ends. Only one worker watches at a time: the one holding the lock, which the others wait for.
func (w *Watcher) Run(ctx context.Context) {
	for {
		if err := w.lead(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("stopped watching services", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(lockRetry):
		}
	}
}

// lead watches while this worker holds the lock, on a connection of its own, which keeps the lock until it closes.
func (w *Watcher) lead(ctx context.Context) error {
	pooled, err := w.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	conn := pooled.Hijack()
	defer conn.Close(context.Background())
	var held bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, watcherLock).Scan(&held); err != nil || !held {
		return err
	}
	slog.Info("watching services")
	watching := map[uuid.UUID]*clusterWatch{}
	defer func() {
		for _, cw := range watching {
			cw.stop()
		}
	}()
	tick := time.NewTicker(reconcileEvery)
	defer tick.Stop()
	for {
		if err := conn.Ping(ctx); err != nil {
			return err
		}
		w.reconcile(ctx, watching)
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

// reconcile starts watching each cluster that has services and takes projects, and stops watching the rest.
func (w *Watcher) reconcile(ctx context.Context, watching map[uuid.UUID]*clusterWatch) {
	list, err := w.clusters.List(ctx)
	if err != nil {
		slog.Warn("couldn't list the clusters to watch", "err", err)
		return
	}
	rows, _ := w.pool.Query(ctx, `SELECT DISTINCT e.cluster_id FROM services s
		JOIN environments e ON e.project_id = s.project_id AND e.name = '`+projects.Production+`'`)
	withServices, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		slog.Warn("couldn't read which clusters have services", "err", err)
		return
	}
	want := map[uuid.UUID]clusters.Cluster{}
	for _, cl := range list {
		if projects.TakesProjects(cl) && slices.Contains(withServices, cl.ID) {
			want[cl.ID] = cl
		}
	}
	for id, cw := range watching {
		if _, ok := want[id]; !ok || cw.failed() {
			cw.stop()
			delete(watching, id)
		}
	}
	for id, cl := range want {
		if watching[id] == nil {
			watching[id] = w.watch(ctx, cl)
		}
	}
}

// clusterWatch is one cluster's informers, and the services whose status changed since the last write.
type clusterWatch struct {
	w       *Watcher
	cluster uuid.UUID
	cancel  context.CancelFunc
	done    chan struct{}

	mu      sync.Mutex
	pending map[uuid.UUID]uuid.UUID
	err     error
	// lastError is when a watch last failed, which keeps what it read from counting as fresh
	lastError time.Time
}

// watch starts watching the cluster: it connects, then runs informers until stopped.
func (w *Watcher) watch(parent context.Context, cl clusters.Cluster) *clusterWatch {
	ctx, cancel := context.WithCancel(parent)
	cw := &clusterWatch{w: w, cluster: cl.ID, cancel: cancel, done: make(chan struct{}), pending: map[uuid.UUID]uuid.UUID{}}
	go func() {
		defer close(cw.done)
		if err := cw.run(ctx, cl); err != nil && ctx.Err() == nil {
			slog.Warn("stopped watching a cluster's services", "cluster", cl.Name, "err", err)
			cw.mu.Lock()
			cw.err = err
			cw.mu.Unlock()
		}
	}()
	return cw
}

func (cw *clusterWatch) stop() {
	cw.cancel()
	<-cw.done
}

// failed reports whether the watch ended on an error, as when Velrod couldn't log in, so the next reconcile starts it
// again.
func (cw *clusterWatch) failed() bool {
	cw.mu.Lock()
	defer cw.mu.Unlock()
	return cw.err != nil
}

func (cw *clusterWatch) run(ctx context.Context, cl clusters.Cluster) error {
	conn, err := cw.w.connect.Connect(ctx, cl, kube.Deployer)
	if err != nil {
		return err
	}
	defer conn.Close()
	factory := informers.NewSharedInformerFactoryWithOptions(conn.Clients, 0,
		informers.WithTweakListOptions(func(o *metav1.ListOptions) { o.LabelSelector = managed }))
	deployments, statefulSets, pods := factory.Apps().V1().Deployments(), factory.Apps().V1().StatefulSets(), factory.Core().V1().Pods()
	handler := cache.ResourceEventHandlerFuncs{
		AddFunc:    cw.changed,
		UpdateFunc: func(_, obj any) { cw.changed(obj) },
		DeleteFunc: cw.changed,
	}
	for _, inf := range []cache.SharedIndexInformer{deployments.Informer(), statefulSets.Informer(), pods.Informer()} {
		if _, err := inf.AddEventHandler(handler); err != nil {
			return err
		}
		if err := inf.SetWatchErrorHandler(func(_ *cache.Reflector, err error) {
			cw.mu.Lock()
			cw.lastError = cw.w.now()
			cw.mu.Unlock()
			slog.Debug("a watch of services failed", "cluster", cl.Name, "err", err)
		}); err != nil {
			return err
		}
	}
	// Before the informers start, as Shutdown waits for them until ctx ends
	if err := cw.queueAll(ctx); err != nil {
		return err
	}
	factory.Start(ctx.Done())
	defer factory.Shutdown()
	for typ, synced := range factory.WaitForCacheSync(ctx.Done()) {
		if !synced && ctx.Err() == nil {
			slog.Warn("couldn't list a cluster's services", "cluster", cl.Name, "kind", typ)
		}
	}
	flush, fresh := time.NewTicker(flushEvery), time.NewTicker(freshEvery)
	defer flush.Stop()
	defer fresh.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-flush.C:
			cw.flush(ctx, workloadsOf(deployments.Lister().List, statefulSets.Lister().List), pods.Lister().List)
		case <-fresh.C:
			cw.markFresh(ctx, conn.Clients)
		}
	}
}

// queueAll queues every service Velrod has on the cluster for the next flush, as nothing says one's gone that went while
// nobody watched.
func (cw *clusterWatch) queueAll(ctx context.Context) error {
	rows, _ := cw.w.pool.Query(ctx, `SELECT s.service_id, s.environment_id FROM service_settings s
		JOIN environments e ON e.id = s.environment_id WHERE e.cluster_id = $1`, cw.cluster)
	var service, env uuid.UUID
	_, err := pgx.ForEachRow(rows, []any{&service, &env}, func() error {
		cw.queue(service, env)
		return nil
	})
	return err
}

func (cw *clusterWatch) queue(service, env uuid.UUID) {
	cw.mu.Lock()
	defer cw.mu.Unlock()
	cw.pending[service] = env
}

// changed queues the service a workload or Pod belongs to, by its labels, for the next flush.
func (cw *clusterWatch) changed(obj any) {
	if tomb, ok := obj.(cache.DeletedFinalStateUnknown); ok {
		obj = tomb.Obj
	}
	meta, ok := obj.(metav1.Object)
	if !ok {
		return
	}
	service, err1 := uuid.Parse(meta.GetLabels()[serviceLabel])
	env, err2 := uuid.Parse(meta.GetLabels()["velrod.dev/environment"])
	if err1 != nil || err2 != nil {
		return
	}
	cw.queue(service, env)
}

type (
	listWorkloads func(labels.Selector) ([]workload, error)
	listPods      func(labels.Selector) ([]*corev1.Pod, error)
)

// workloadsOf lists the workloads of either kind, that of the newest release first: a service has one of each only while a
// deploy that gave it its first volume, or took its last, goes from one to the other.
func workloadsOf(deployments func(labels.Selector) ([]*appsv1.Deployment, error), statefulSets func(labels.Selector) ([]*appsv1.StatefulSet, error)) listWorkloads {
	return func(sel labels.Selector) ([]workload, error) {
		deps, err := deployments(sel)
		if err != nil {
			return nil, err
		}
		sets, err := statefulSets(sel)
		if err != nil {
			return nil, err
		}
		var list []workload
		for _, d := range deps {
			list = append(list, ofDeployment(d))
		}
		for _, s := range sets {
			list = append(list, ofStatefulSet(s))
		}
		slices.SortStableFunc(list, func(a, b workload) int { return b.release - a.release })
		return list, nil
	}
}

// flush writes the status of each service that changed, from what the informers hold. One that can't be written waits
// for the next.
func (cw *clusterWatch) flush(ctx context.Context, workloads listWorkloads, pods listPods) {
	cw.mu.Lock()
	pending := cw.pending
	cw.pending = map[uuid.UUID]uuid.UUID{}
	cw.mu.Unlock()
	if len(pending) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	for _, service := range slices.SortedFunc(maps.Keys(pending), func(a, b uuid.UUID) int { return slices.Compare(a[:], b[:]) }) {
		sel, env := labels.SelectorFromSet(labels.Set{serviceLabel: service.String()}), pending[service]
		running, err := workloads(sel)
		var replicas []*corev1.Pod
		if err == nil {
			replicas, err = pods(sel)
		}
		switch {
		case err != nil:
		case len(running) == 0:
			err = cw.w.writeMissing(ctx, service, env)
		default:
			err = cw.w.write(ctx, service, env, statusOf(running[0], replicas, cw.w.now()))
		}
		if err != nil {
			slog.Warn("couldn't store a service's status", "service", service, "err", err)
			cw.queue(service, env)
		}
	}
}

// markFresh says what Velrod holds of the cluster's services is still so, but for those still to be written, once the
// cluster answers: unless it does, or when a watch failed lately, nobody knows. A watch that waits on a cluster that's
// gone says nothing of it.
func (cw *clusterWatch) markFresh(ctx context.Context, c kubernetes.Interface) {
	reading, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	if _, err := c.AppsV1().Deployments(metav1.NamespaceAll).List(reading, metav1.ListOptions{LabelSelector: managed, Limit: 1}); err != nil {
		slog.Debug("a cluster with services didn't answer", "cluster", cw.cluster, "err", err)
		return
	}
	cw.mu.Lock()
	stale := cw.w.now().Sub(cw.lastError) < freshEvery
	// Never nil, which SQL would take as unknown, matching nothing
	pending := slices.AppendSeq([]uuid.UUID{}, maps.Keys(cw.pending))
	cw.mu.Unlock()
	if stale {
		return
	}
	// The flush writes what changes; what didn't is as Velrod read it, now too
	ctx, cancel = context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	if _, err := cw.w.pool.Exec(ctx, `UPDATE service_status SET read_at = $1 WHERE read_at < $1
		AND environment_id IN (SELECT id FROM environments WHERE cluster_id = $2) AND service_id <> ALL($3)`,
		cw.w.now(), cw.cluster, pending); err != nil {
		slog.Warn("couldn't mark services' status as read", "err", err)
	}
}

// writeMissing stores the status of a service with no workload on its cluster: none of the replicas its live release
// wants, as when someone deleted it there, or no status when nothing of it's live.
func (w *Watcher) writeMissing(ctx context.Context, service, env uuid.UUID) error {
	var desired int
	err := w.pool.QueryRow(ctx, `SELECT CASE WHEN s.stopped THEN 0 ELSE (r.settings->>'replicas')::integer END
		FROM releases r JOIN service_settings s USING (service_id, environment_id)
		WHERE r.service_id = $1 AND r.environment_id = $2 AND r.status = 'live'`, service, env).Scan(&desired)
	if errors.Is(err, pgx.ErrNoRows) {
		_, err = w.pool.Exec(ctx, `DELETE FROM service_status WHERE service_id = $1 AND environment_id = $2`, service, env)
		return err
	}
	if err != nil {
		return err
	}
	return w.write(ctx, service, env, Status{Desired: desired, Replicas: []Replica{}, ReadAt: w.now()})
}

// write stores the service's status, and adds an event for each replica that stopped since the last.
func (w *Watcher) write(ctx context.Context, service, env uuid.UUID, st Status) error {
	tx, err := w.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var before []Replica
	var raw []byte
	err = tx.QueryRow(ctx, `SELECT replicas FROM service_status WHERE service_id = $1 AND environment_id = $2 FOR UPDATE`, service, env).Scan(&raw)
	switch {
	case err == nil:
		if err := json.Unmarshal(raw, &before); err != nil {
			return err
		}
	case !errors.Is(err, pgx.ErrNoRows):
		return err
	}
	replicas, _ := json.Marshal(st.Replicas)
	if _, err := tx.Exec(ctx, `INSERT INTO service_status (service_id, environment_id, desired, ready, updated, available, replicas, read_at)
		SELECT $1, $2, $3, $4, $5, $6, $7, $8 WHERE EXISTS (SELECT 1 FROM services WHERE id = $1)
		ON CONFLICT (service_id, environment_id) DO UPDATE SET desired = excluded.desired, ready = excluded.ready,
			updated = excluded.updated, available = excluded.available, replicas = excluded.replicas, read_at = excluded.read_at`,
		service, env, st.Desired, st.Ready, st.Updated, st.Available, replicas, st.ReadAt); err != nil {
		return err
	}
	for _, e := range stops(before, st.Replicas) {
		if err := record(ctx, tx, service, env, e); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// stops are the events of the replicas that stopped on their own since the last read: each stop whose time is newer
// than the one read before, as the kubelet can count a restart before it reports the stop that caused it. A replica
// being deleted is left out of the reads, so a stop it's told to make never counts.
func stops(before, now []Replica) []Event {
	last := map[string]time.Time{}
	seen := map[string]bool{}
	for _, r := range before {
		seen[r.Name] = true
		if r.LastStop != nil {
			last[r.Name] = r.LastStop.At
		}
	}
	var events []Event
	for _, r := range now {
		if !seen[r.Name] || r.LastStop == nil || !r.LastStop.At.After(last[r.Name]) {
			continue
		}
		e := Event{At: r.LastStop.At, Release: r.Release, Kind: EventReplicaCrashed}
		switch {
		case r.LastStop.Reason == "OOMKilled":
			e.Kind, e.Message = EventReplicaOutOfMemory, r.Name+" used all its memory, so it was stopped; Kubernetes starts it again."
		case r.LastStop.ExitCode == 0:
			e.Message = r.Name + " stopped on its own, with exit code 0; Kubernetes starts it again."
		default:
			e.Message = fmt.Sprintf("%s stopped with exit code %d; Kubernetes starts it again.", r.Name, r.LastStop.ExitCode)
		}
		events = append(events, e)
	}
	return events
}

// statusOf is a service's status, from its workload and Pods.
func statusOf(w workload, pods []*corev1.Pod, now time.Time) Status {
	st := Status{Desired: w.want, Ready: w.ready, Updated: w.updated, Available: w.available, Replicas: []Replica{}, ReadAt: now}
	for _, p := range pods {
		if p.DeletionTimestamp != nil {
			continue
		}
		state := kube.Explain(kube.ViewOf(p))
		r := Replica{Name: p.Name, Node: p.Spec.NodeName, Ready: podReady(p), Restarts: state.Restarts, Reason: state.Reason, Release: releaseOf(p)}
		if p.Status.StartTime != nil {
			started := p.Status.StartTime.UTC()
			r.StartedAt = &started
		}
		for _, c := range p.Status.ContainerStatuses {
			if t := lastStop(c); t != nil {
				r.LastStop = &Stop{Reason: t.Reason, ExitCode: t.ExitCode, At: t.FinishedAt.UTC()}
			}
		}
		st.Replicas = append(st.Replicas, r)
	}
	slices.SortFunc(st.Replicas, func(a, b Replica) int { return cmp.Or(b.Release-a.Release, cmp.Compare(a.Name, b.Name)) })
	return st
}
