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
	// Containers and ReadyContainers count its containers, and Restarts their restarts
	Containers      int   `json:"containers"`
	ReadyContainers int   `json:"readyContainers"`
	Restarts        int32 `json:"restarts"`
	// Reason says why a container isn't running, as the kubelet gives it, such as CrashLoopBackOff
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

// The parts of Kubernetes objects Velrod reads; it keeps no spec but a Pod's Node and a workload's replicas.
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
		} `json:"spec"`
		Status struct {
			Phase      string     `json:"phase"`
			StartTime  *time.Time `json:"startTime"`
			Conditions []struct {
				Type   string `json:"type"`
				Status string `json:"status"`
			} `json:"conditions"`
			ContainerStatuses []struct {
				Ready        bool  `json:"ready"`
				RestartCount int32 `json:"restartCount"`
				State        struct {
					Waiting *struct {
						Reason string `json:"reason"`
					} `json:"waiting"`
					Terminated *struct {
						Reason string `json:"reason"`
					} `json:"terminated"`
				} `json:"state"`
			} `json:"containerStatuses"`
		} `json:"status"`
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

// podKey names a Pod by its namespace and name.
type podKey struct{ namespace, name string }

// podUsage is what a Pod uses now, as its kubelet reported it.
type podUsage struct {
	cpuCores *float64
	memory   *int64
}

// readCluster lists the cluster's Pods, workloads and warnings, and asks the API server whether it's ready.
func (a *access) readCluster(ctx context.Context, nodes []kubeNode) (clusterObjects, error) {
	o := clusterObjects{nodes: nodes}
	var err error
	if o.pods, err = listAll[kubePod](ctx, a, "/api/v1/pods", nil); err != nil {
		return o, err
	}
	for path, list := range map[string]*[]kubeWorkload{"/apis/apps/v1/deployments": &o.deployments, "/apis/apps/v1/statefulsets": &o.statefulSets,
		"/apis/apps/v1/daemonsets": &o.daemonSets, "/apis/apps/v1/replicasets": &o.replicaSets} {
		if *list, err = listAll[kubeWorkload](ctx, a, path, nil); err != nil {
			return o, err
		}
	}
	if o.events, err = listAll[kubeEvent](ctx, a, "/api/v1/events", url.Values{"fieldSelector": {"type=Warning"}}); err != nil {
		return o, err
	}
	o.ready, o.failedChecks, err = a.readyz(ctx)
	return o, err
}

// listAll lists every object at path, a page at a time.
func listAll[T any](ctx context.Context, a *access, path string, query url.Values) ([]T, error) {
	var all []T
	q := url.Values{"limit": {strconv.Itoa(listPage)}}
	for k, v := range query {
		q[k] = v
	}
	for {
		u := a.server.JoinPath(path)
		u.RawQuery = q.Encode()
		var page struct {
			Metadata struct {
				Continue string `json:"continue"`
			} `json:"metadata"`
			Items []T `json:"items"`
		}
		if err := getJSON(ctx, a.api, u.String(), a.token, &page); err != nil {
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
func (a *access) readyz(ctx context.Context) (bool, []string, error) {
	u := a.server.JoinPath("/readyz")
	u.RawQuery = "verbose"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return false, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	res, err := a.api.Do(req)
	if err != nil {
		return false, nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusInternalServerError {
		text, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
		return false, nil, &statusError{code: res.StatusCode, message: strings.TrimSpace(string(text))}
	}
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
func (o clusterObjects) snapshot(usage map[podKey]podUsage, now time.Time) *Snapshot {
	s := &Snapshot{Nodes: len(o.nodes), ControlPlane: ControlPlane{Ready: o.ready, FailedChecks: o.failedChecks, Components: []Component{}},
		Workloads: []Workload{}, Pods: []Pod{}, Events: []Event{}}
	if s.ControlPlane.FailedChecks == nil {
		s.ControlPlane.FailedChecks = []string{}
	}
	for _, n := range o.nodes {
		if n.ready() {
			s.NodesReady++
		}
	}

	// A ReplicaSet's Pods belong to the Deployment that made it
	deploymentOf := map[podKey]string{}
	for _, rs := range o.replicaSets {
		if kind, name := controller(rs.Metadata); kind == "Deployment" {
			deploymentOf[podKey{rs.Metadata.Namespace, rs.Metadata.Name}] = name
		}
	}
	workloads := map[string]*Workload{}
	add := func(kind string, list []kubeWorkload, desired, ready func(kubeWorkload) int32) {
		for _, w := range list {
			s.Workloads = append(s.Workloads, Workload{Kind: kind, Namespace: w.Metadata.Namespace, Name: w.Metadata.Name, Desired: desired(w), Ready: ready(w)})
		}
	}
	replicas := func(w kubeWorkload) int32 {
		if w.Spec.Replicas == nil {
			return 1
		}
		return *w.Spec.Replicas
	}
	readyReplicas := func(w kubeWorkload) int32 { return w.Status.ReadyReplicas }
	add("Deployment", o.deployments, replicas, readyReplicas)
	add("StatefulSet", o.statefulSets, replicas, readyReplicas)
	add("DaemonSet", o.daemonSets, func(w kubeWorkload) int32 { return w.Status.DesiredNumberScheduled }, func(w kubeWorkload) int32 { return w.Status.NumberReady })
	for i := range s.Workloads {
		w := &s.Workloads[i]
		workloads[w.Kind+"/"+w.Namespace+"/"+w.Name] = w
	}

	for _, kp := range o.pods {
		p := Pod{Namespace: kp.Metadata.Namespace, Name: kp.Metadata.Name, Node: kp.Spec.NodeName, Phase: kp.Status.Phase,
			Containers: len(kp.Status.ContainerStatuses)}
		if kp.Status.StartTime != nil {
			p.StartedAt = *kp.Status.StartTime
		}
		for _, c := range kp.Status.Conditions {
			if c.Type == "Ready" {
				p.Ready = c.Status == "True"
			}
		}
		for _, c := range kp.Status.ContainerStatuses {
			p.Restarts += c.RestartCount
			if c.Ready {
				p.ReadyContainers++
			}
			if w := c.State.Waiting; w != nil && w.Reason != "" && p.Reason == "" {
				p.Reason = w.Reason
			} else if t := c.State.Terminated; t != nil && t.Reason != "" && p.Reason == "" && kp.Status.Phase == "Running" {
				p.Reason = t.Reason
			}
		}
		p.WorkloadKind, p.WorkloadName = controller(kp.Metadata)
		if p.WorkloadKind == "ReplicaSet" {
			if d, ok := deploymentOf[podKey{p.Namespace, p.WorkloadName}]; ok {
				p.WorkloadKind, p.WorkloadName = "Deployment", d
			}
		}
		if u, ok := usage[podKey{p.Namespace, p.Name}]; ok {
			p.CPUCores, p.Memory = u.cpuCores, u.memory
		}
		if w := workloads[p.WorkloadKind+"/"+p.Namespace+"/"+p.WorkloadName]; w != nil {
			w.Pods++
			w.Restarts += p.Restarts
			w.CPUCores, w.Memory = sum(w.CPUCores, p.CPUCores), sum(w.Memory, p.Memory)
		}
		if component := kp.Metadata.Labels["component"]; p.Namespace == "kube-system" && kp.Metadata.Labels["tier"] == "control-plane" && component != "" {
			s.ControlPlane.Components = append(s.ControlPlane.Components, Component{Name: component, Node: p.Node, Ready: p.Ready})
		}
		s.Pods = append(s.Pods, p)
	}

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
			s.Events = append(s.Events, e)
		}
	}
	slices.SortFunc(s.Events, func(a, b Event) int { return b.At.Compare(a.At) })
	s.Events = s.Events[:min(len(s.Events), maxEvents)]

	slices.SortFunc(s.Workloads, func(a, b Workload) int {
		return cmp.Or(cmp.Compare(a.Namespace, b.Namespace), cmp.Compare(a.Name, b.Name), cmp.Compare(a.Kind, b.Kind))
	})
	slices.SortFunc(s.Pods, func(a, b Pod) int { return cmp.Or(cmp.Compare(a.Namespace, b.Namespace), cmp.Compare(a.Name, b.Name)) })
	slices.SortFunc(s.ControlPlane.Components, func(a, b Component) int { return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Node, b.Node)) })
	return s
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
		return ptrTo(*v)
	}
	return ptrTo(*total + *v)
}
