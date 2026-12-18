package metrics

import (
	"bufio"
	"cmp"
	"context"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"
)

// StateInterval is how often Velrod reads each cluster as a whole.
const StateInterval = time.Minute

const (
	// eventWindow is how far back the warnings Velrod keeps go, and maxEvents the most it keeps, newest first
	eventWindow = time.Hour
	maxEvents   = 50
	// listPage is how many objects Velrod lists at once, which keeps each answer under maxResponse
	listPage = 500
)

// ClusterState is what Velrod last read of a cluster as a whole.
type ClusterState struct {
	// ReadAt is when Velrod last read it, zero if it never has
	ReadAt time.Time
	// Problem says why the latest read failed, since ProblemSince, and is empty once one works
	Problem      string
	ProblemSince time.Time
	// Snapshot is what the latest read that worked found, nil until one has
	Snapshot *Snapshot
}

// Snapshot is a cluster at one read: its Nodes' readiness, its control plane's health, its workloads and Pods, and its
// latest warnings.
type Snapshot struct {
	Nodes        int          `json:"nodes"`
	NodesReady   int          `json:"nodesReady"`
	ControlPlane ControlPlane `json:"controlPlane"`
	Workloads    []Workload   `json:"workloads"`
	Pods         []Pod        `json:"pods"`
	Events       []Event      `json:"events"`
}

// ControlPlane is how the cluster's control plane is.
type ControlPlane struct {
	// Ready is whether the API server says it's ready, and FailedChecks are its readiness checks that failed
	Ready        bool     `json:"ready"`
	FailedChecks []string `json:"failedChecks"`
	// Components are the control plane's static Pods, as kubeadm runs them on each control plane node
	Components []Component `json:"components"`
}

// Component is one of the control plane's Pods: etcd, kube-apiserver, kube-controller-manager or kube-scheduler.
type Component struct {
	Name  string `json:"name"`
	Node  string `json:"node"`
	Ready bool   `json:"ready"`
}

// Workload is a Deployment, StatefulSet or DaemonSet.
type Workload struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	// Desired is how many Pods it wants, and Ready how many of them are ready
	Desired int32 `json:"desired"`
	Ready   int32 `json:"ready"`
	// Pods is how many Pods it has, Restarts their containers' restarts together, and CPUCores and Memory what they use
	// now, as their kubelets report it, nil when none reported it
	Pods     int      `json:"pods"`
	Restarts int32    `json:"restarts"`
	CPUCores *float64 `json:"cpuCores,omitempty"`
	Memory   *int64   `json:"memory,omitempty"`
}

// Pod is one of the cluster's Pods.
type Pod struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	// Node is the Node it was scheduled to, empty until it is
	Node string `json:"node"`
	// WorkloadKind and WorkloadName are what runs it: a Deployment rather than its ReplicaSet; empty for a Pod of its own
	WorkloadKind string `json:"workloadKind,omitempty"`
	WorkloadName string `json:"workloadName,omitempty"`
	Phase        string `json:"phase"`
	Ready        bool   `json:"ready"`
	// Containers and ReadyContainers count its containers, and Restarts their restarts and its sidecars', or its init
	// containers' while they haven't all run
	Containers      int   `json:"containers"`
	ReadyContainers int   `json:"readyContainers"`
	Restarts        int32 `json:"restarts"`
	// Reason says why a container isn't running, as the kubelet gives it, such as CrashLoopBackOff, or Init:ImagePullBackOff
	// for an init container
	Reason    string    `json:"reason,omitempty"`
	StartedAt time.Time `json:"startedAt"`
	// CPUCores and Memory are what it uses now, its working set, as its kubelet reports it
	CPUCores *float64 `json:"cpuCores,omitempty"`
	Memory   *int64   `json:"memory,omitempty"`
}

// Event is a warning Kubernetes recorded about one of the cluster's objects.
type Event struct {
	// At is when it last happened, and Count how many times it has
	At        time.Time `json:"at"`
	Count     int32     `json:"count"`
	Namespace string    `json:"namespace"`
	Kind      string    `json:"kind"`
	Name      string    `json:"name"`
	Reason    string    `json:"reason"`
	Message   string    `json:"message"`
}

// The parts of Kubernetes objects Velrod reads; it keeps no spec but a Pod's Node and a workload's replicas, and reads
// only which of a Pod's init containers are sidecars.
type (
	kubeMeta struct {
		Name            string            `json:"name"`
		Namespace       string            `json:"namespace"`
		Labels          map[string]string `json:"labels"`
		OwnerReferences []struct {
			Kind       string `json:"kind"`
			Name       string `json:"name"`
			Controller bool   `json:"controller"`
		} `json:"ownerReferences"`
		CreationTimestamp time.Time `json:"creationTimestamp"`
	}

	kubePod struct {
		Metadata kubeMeta `json:"metadata"`
		Spec     struct {
			NodeName string `json:"nodeName"`
			// An init container whose restartPolicy is Always is a sidecar, which keeps running beside the others
			InitContainers []struct {
				Name          string `json:"name"`
				RestartPolicy string `json:"restartPolicy"`
			} `json:"initContainers"`
		} `json:"spec"`
		Status struct {
			Phase      string     `json:"phase"`
			StartTime  *time.Time `json:"startTime"`
			Conditions []struct {
				Type   string `json:"type"`
				Status string `json:"status"`
			} `json:"conditions"`
			InitContainerStatuses []kubeContainerStatus `json:"initContainerStatuses"`
			ContainerStatuses     []kubeContainerStatus `json:"containerStatuses"`
		} `json:"status"`
	}

	kubeContainerStatus struct {
		Name         string `json:"name"`
		Ready        bool   `json:"ready"`
		Started      *bool  `json:"started"`
		RestartCount int32  `json:"restartCount"`
		State        struct {
			Waiting *struct {
				Reason string `json:"reason"`
			} `json:"waiting"`
			Terminated *struct {
				Reason   string `json:"reason"`
				ExitCode int32  `json:"exitCode"`
			} `json:"terminated"`
		} `json:"state"`
	}

	// kubeWorkload is a Deployment, StatefulSet, DaemonSet or ReplicaSet, which say how many Pods they want and have
	// ready in fields of their own
	kubeWorkload struct {
		Metadata kubeMeta `json:"metadata"`
		Spec     struct {
			Replicas *int32 `json:"replicas"`
		} `json:"spec"`
		Status struct {
			ReadyReplicas          int32 `json:"readyReplicas"`
			DesiredNumberScheduled int32 `json:"desiredNumberScheduled"`
			NumberReady            int32 `json:"numberReady"`
		} `json:"status"`
	}

	kubeEvent struct {
		Metadata       kubeMeta `json:"metadata"`
		InvolvedObject struct {
			Kind      string `json:"kind"`
			Name      string `json:"name"`
			Namespace string `json:"namespace"`
		} `json:"involvedObject"`
		Reason        string     `json:"reason"`
		Message       string     `json:"message"`
		Count         int32      `json:"count"`
		LastTimestamp *time.Time `json:"lastTimestamp"`
		EventTime     *time.Time `json:"eventTime"`
		// An event recorded through events.k8s.io counts its repeats here
		Series *struct {
			Count            int32      `json:"count"`
			LastObservedTime *time.Time `json:"lastObservedTime"`
		} `json:"series"`
	}
)

// clusterObjects are what Velrod lists of a cluster each minute.
type clusterObjects struct {
	nodes                                 []kubeNode
	pods                                  []kubePod
	deployments, statefulSets, daemonSets []kubeWorkload
	replicaSets                           []kubeWorkload
	events                                []kubeEvent
	ready                                 bool
	failedChecks                          []string
}

// podUsage is what a Pod uses now, as its kubelet reported it.
type podUsage struct {
	cpuCores *float64
	memory   *int64
}

// readCluster lists the cluster's Pods, workloads and warnings, and asks the API server whether it's ready, all at once.
func (api kubeAPI) readCluster(ctx context.Context, nodes []kubeNode) (clusterObjects, error) {
	o := clusterObjects{nodes: nodes}
	g, ctx := errgroup.WithContext(ctx)
	g.Go(func() (err error) { o.pods, err = listAll[kubePod](ctx, api, "/api/v1/pods", nil); return err })
	g.Go(func() (err error) {
		o.deployments, err = listAll[kubeWorkload](ctx, api, "/apis/apps/v1/deployments", nil)
		return err
	})
	g.Go(func() (err error) {
		o.statefulSets, err = listAll[kubeWorkload](ctx, api, "/apis/apps/v1/statefulsets", nil)
		return err
	})
	g.Go(func() (err error) {
		o.daemonSets, err = listAll[kubeWorkload](ctx, api, "/apis/apps/v1/daemonsets", nil)
		return err
	})
	g.Go(func() (err error) {
		o.replicaSets, err = listAll[kubeWorkload](ctx, api, "/apis/apps/v1/replicasets", nil)
		return err
	})
	g.Go(func() (err error) {
		o.events, err = listAll[kubeEvent](ctx, api, "/api/v1/events", url.Values{"fieldSelector": {"type=Warning"}})
		return err
	})
	g.Go(func() (err error) { o.ready, o.failedChecks, err = api.readyz(ctx); return err })
	return o, g.Wait()
}

// listAll lists every object at path, a page at a time.
func listAll[T any](ctx context.Context, api kubeAPI, path string, query url.Values) ([]T, error) {
	var all []T
	q := url.Values{"limit": {strconv.Itoa(listPage)}}
	for k, v := range query {
		q[k] = v
	}
	for {
		u := api.server.JoinPath(path)
		u.RawQuery = q.Encode()
		var page struct {
			Metadata struct {
				Continue string `json:"continue"`
			} `json:"metadata"`
			Items []T `json:"items"`
		}
		if err := getJSON(ctx, api.client, u.String(), api.token, &page); err != nil {
			return nil, err
		}
		all = append(all, page.Items...)
		if page.Metadata.Continue == "" {
			return all, nil
		}
		q.Set("continue", page.Metadata.Continue)
	}
}

// readyz asks the API server whether it's ready, and which of its readiness checks failed. It answers 500 when one has.
func (api kubeAPI) readyz(ctx context.Context) (bool, []string, error) {
	u := api.server.JoinPath("/readyz")
	u.RawQuery = "verbose"
	res, err := get(ctx, api.client, u.String(), api.token, http.StatusOK, http.StatusInternalServerError)
	if err != nil {
		return false, nil, err
	}
	defer res.Body.Close()
	return res.StatusCode == http.StatusOK, failedChecks(io.LimitReader(res.Body, 1<<20)), nil
}

// failedChecks reads /readyz?verbose's lines, as "[+]etcd ok" or "[-]etcd failed: reason withheld", for those failed.
func failedChecks(body io.Reader) []string {
	failed := []string{}
	sc := bufio.NewScanner(body)
	for sc.Scan() {
		if rest, ok := strings.CutPrefix(sc.Text(), "[-]"); ok {
			if name, _, _ := strings.Cut(rest, " "); name != "" {
				failed = append(failed, name)
			}
		}
	}
	return failed
}

// snapshot puts together what Velrod read of the cluster at now, with what each Pod uses from its kubelet.
func (o clusterObjects) snapshot(usage map[PodKey]podUsage, now time.Time) *Snapshot {
	s := &Snapshot{Nodes: len(o.nodes), ControlPlane: ControlPlane{Ready: o.ready, FailedChecks: o.failedChecks, Components: []Component{}},
		Workloads: o.workloads(), Pods: []Pod{}, Events: o.warnings(now)}
	if s.ControlPlane.FailedChecks == nil {
		s.ControlPlane.FailedChecks = []string{}
	}
	for _, n := range o.nodes {
		if n.kubernetes().Ready() {
			s.NodesReady++
		}
	}
	workloads := make(map[WorkloadKey]*Workload, len(s.Workloads))
	for i := range s.Workloads {
		workloads[s.Workloads[i].key()] = &s.Workloads[i]
	}
	// A ReplicaSet's Pods belong to the Deployment that made it
	deploymentOf := map[PodKey]string{}
	for _, rs := range o.replicaSets {
		if kind, name := controller(rs.Metadata); kind == "Deployment" {
			deploymentOf[PodKey{rs.Metadata.Namespace, rs.Metadata.Name}] = name
		}
	}
	for _, kp := range o.pods {
		p := kp.pod(deploymentOf, usage)
		if w := workloads[p.workload()]; w != nil {
			w.Pods++
			w.Restarts += p.Restarts
			w.CPUCores, w.Memory = sum(w.CPUCores, p.CPUCores), sum(w.Memory, p.Memory)
		}
		if component := kp.Metadata.Labels["component"]; p.Namespace == "kube-system" && kp.Metadata.Labels["tier"] == "control-plane" && component != "" {
			s.ControlPlane.Components = append(s.ControlPlane.Components, Component{Name: component, Node: p.Node, Ready: p.Ready})
		}
		s.Pods = append(s.Pods, p)
	}
	slices.SortFunc(s.Pods, func(a, b Pod) int { return cmp.Or(cmp.Compare(a.Namespace, b.Namespace), cmp.Compare(a.Name, b.Name)) })
	slices.SortFunc(s.ControlPlane.Components, func(a, b Component) int { return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Node, b.Node)) })
	return s
}

// workloads are the cluster's Deployments, StatefulSets and DaemonSets, each with how many Pods it wants and has ready,
// sorted by namespace and name.
func (o clusterObjects) workloads() []Workload {
	list := []Workload{}
	add := func(kind string, w kubeWorkload, desired, ready int32) {
		list = append(list, Workload{Kind: kind, Namespace: w.Metadata.Namespace, Name: w.Metadata.Name, Desired: desired, Ready: ready})
	}
	for _, w := range o.deployments {
		add("Deployment", w, w.replicas(), w.Status.ReadyReplicas)
	}
	for _, w := range o.statefulSets {
		add("StatefulSet", w, w.replicas(), w.Status.ReadyReplicas)
	}
	for _, w := range o.daemonSets {
		add("DaemonSet", w, w.Status.DesiredNumberScheduled, w.Status.NumberReady)
	}
	slices.SortFunc(list, func(a, b Workload) int {
		return cmp.Or(cmp.Compare(a.Namespace, b.Namespace), cmp.Compare(a.Name, b.Name), cmp.Compare(a.Kind, b.Kind))
	})
	return list
}

// replicas is how many Pods a Deployment or StatefulSet wants, 1 unless it says.
func (w kubeWorkload) replicas() int32 {
	if w.Spec.Replicas == nil {
		return 1
	}
	return *w.Spec.Replicas
}

func (w Workload) key() WorkloadKey { return WorkloadKey{w.Kind, w.Namespace, w.Name} }

// workload names what runs the Pod, a workload or not.
func (p Pod) workload() WorkloadKey { return WorkloadKey{p.WorkloadKind, p.Namespace, p.WorkloadName} }

// pod is what Velrod keeps of the Pod: run by the Deployment that made its ReplicaSet, as deploymentOf names them, with
// what it uses now.
func (kp kubePod) pod(deploymentOf map[PodKey]string, usage map[PodKey]podUsage) Pod {
	p := Pod{Namespace: kp.Metadata.Namespace, Name: kp.Metadata.Name, Node: kp.Spec.NodeName, Phase: kp.Status.Phase,
		Containers: len(kp.Status.ContainerStatuses)}
	if kp.Status.StartTime != nil {
		p.StartedAt = *kp.Status.StartTime
	}
	initialized := false
	for _, c := range kp.Status.Conditions {
		switch c.Type {
		case "Ready":
			p.Ready = c.Status == "True"
		case "Initialized":
			initialized = c.Status == "True"
		}
	}
	// As kubectl has it, a Pod is initializing until each init container has run, or, for a sidecar, has started. The
	// first that hasn't says why, as Init:ImagePullBackOff, Init:CrashLoopBackOff or Init:Error: while the Pod
	// initializes, and after, for a sidecar that crashed, unless a container says more. While it initializes, its
	// restarts are its init containers'; after, they're its containers' and its sidecars'.
	sidecars := map[string]bool{}
	for _, c := range kp.Spec.InitContainers {
		sidecars[c.Name] = c.RestartPolicy == "Always"
	}
	initializing, initReason := false, ""
	var initRestarts, sidecarRestarts, restarts int32
	for _, c := range kp.Status.InitContainerStatuses {
		initRestarts += c.RestartCount
		if sidecars[c.Name] {
			sidecarRestarts += c.RestartCount
		}
		if t := c.State.Terminated; (t != nil && t.ExitCode == 0) || (sidecars[c.Name] && c.Started != nil && *c.Started) {
			continue
		}
		if w := c.State.Waiting; w != nil && w.Reason != "" && w.Reason != "PodInitializing" {
			initReason = "Init:" + w.Reason
		} else if t := c.State.Terminated; t != nil {
			initReason = "Init:" + cmp.Or(t.Reason, "Error")
		}
		initializing = !initialized
		break
	}
	for _, c := range kp.Status.ContainerStatuses {
		restarts += c.RestartCount
		if c.Ready {
			p.ReadyContainers++
		}
		if w := c.State.Waiting; w != nil && w.Reason != "" && p.Reason == "" {
			p.Reason = w.Reason
		} else if t := c.State.Terminated; t != nil && t.Reason != "" && p.Reason == "" && kp.Status.Phase == "Running" {
			p.Reason = t.Reason
		}
	}
	p.Restarts = sidecarRestarts + restarts
	if initializing {
		p.Restarts, p.Reason = initRestarts, cmp.Or(initReason, p.Reason)
	} else if p.Reason == "" {
		p.Reason = initReason
	}
	p.WorkloadKind, p.WorkloadName = controller(kp.Metadata)
	if p.WorkloadKind == "ReplicaSet" {
		if d, ok := deploymentOf[PodKey{p.Namespace, p.WorkloadName}]; ok {
			p.WorkloadKind, p.WorkloadName = "Deployment", d
		}
	}
	if u, ok := usage[PodKey{p.Namespace, p.Name}]; ok {
		p.CPUCores, p.Memory = u.cpuCores, u.memory
	}
	return p
}

// warnings are the cluster's warnings of the last eventWindow, newest first, at most maxEvents.
func (o clusterObjects) warnings(now time.Time) []Event {
	events := []Event{}
	for _, ke := range o.events {
		e := Event{At: ke.Metadata.CreationTimestamp, Count: max(ke.Count, 1), Namespace: ke.InvolvedObject.Namespace,
			Kind: ke.InvolvedObject.Kind, Name: ke.InvolvedObject.Name, Reason: ke.Reason, Message: strings.TrimSpace(ke.Message)}
		switch {
		case ke.Series != nil && ke.Series.LastObservedTime != nil:
			e.At, e.Count = *ke.Series.LastObservedTime, max(ke.Series.Count, 1)
		case ke.LastTimestamp != nil:
			e.At = *ke.LastTimestamp
		case ke.EventTime != nil:
			e.At = *ke.EventTime
		}
		if now.Sub(e.At) <= eventWindow {
			events = append(events, e)
		}
	}
	slices.SortFunc(events, func(a, b Event) int { return b.At.Compare(a.At) })
	return events[:min(len(events), maxEvents)]
}

// controller is the kind and name of the object that controls one, empty when none does, or when it's a static Pod,
// which its Node's kubelet runs from a file.
func controller(m kubeMeta) (string, string) {
	for _, o := range m.OwnerReferences {
		if o.Controller && o.Kind != "Node" {
			return o.Kind, o.Name
		}
	}
	return "", ""
}

// sum adds v to total, which stays nil until something is added.
func sum[T int64 | float64](total, v *T) *T {
	if v == nil {
		return total
	}
	if total == nil {
		return new(*v)
	}
	return new(*total + *v)
}
