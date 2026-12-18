package metrics

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

// labCluster is what Velrod lists of the lab's cluster, as its API server answered on 2026-12-15, with specs and
// managed fields left out: CoreDNS's Deployment, Flannel's and kube-proxy's DaemonSets, the control plane's static
// Pods, and four warnings.
func labCluster(t *testing.T) clusterObjects {
	t.Helper()
	raw, err := os.ReadFile("testdata/cluster-lab.json")
	if err != nil {
		t.Fatal(err)
	}
	var lists struct {
		Pods                                               struct{ Items []kubePod }
		Deployments, Statefulsets, Daemonsets, Replicasets struct{ Items []kubeWorkload }
		Events                                             struct{ Items []kubeEvent }
	}
	if err := json.Unmarshal(raw, &lists); err != nil {
		t.Fatal(err)
	}
	readyz, err := os.ReadFile("testdata/readyz-lab.txt")
	if err != nil {
		t.Fatal(err)
	}
	var cp, worker kubeNode
	cp.Metadata.Name, worker.Metadata.Name = "cp-1", "worker-1"
	for _, n := range []*kubeNode{&cp, &worker} {
		n.Status.Conditions = []struct {
			Type               string    `json:"type"`
			Status             string    `json:"status"`
			Reason             string    `json:"reason"`
			Message            string    `json:"message"`
			LastTransitionTime time.Time `json:"lastTransitionTime"`
		}{{Type: "Ready", Status: "True"}}
	}
	worker.Status.Conditions[0].Status = "Unknown"
	return clusterObjects{nodes: []kubeNode{cp, worker}, pods: lists.Pods.Items, deployments: lists.Deployments.Items,
		statefulSets: lists.Statefulsets.Items, daemonSets: lists.Daemonsets.Items, replicaSets: lists.Replicasets.Items,
		events: lists.Events.Items, ready: true, failedChecks: failedChecks(strings.NewReader(string(readyz)))}
}

// labUsage is what the lab's kubelets reported of their Pods.
func labUsage(t *testing.T) map[PodKey]podUsage {
	t.Helper()
	usage := map[PodKey]podUsage{}
	for _, name := range []string{"cp-1", "worker-1"} {
		for k, u := range readSummary(t, "summary-pods-"+name+".json").pods() {
			usage[k] = u
		}
	}
	return usage
}

func TestSnapshotOfTheLab(t *testing.T) {
	// An hour after the second oldest warning, which still counts
	now := time.Date(2026, 12, 15, 13, 44, 46, 0, time.UTC)
	s := labCluster(t).snapshot(labUsage(t), now)

	if s.Nodes != 2 || s.NodesReady != 1 {
		t.Errorf("%d nodes, %d ready", s.Nodes, s.NodesReady)
	}
	want := ControlPlane{Ready: true, FailedChecks: []string{}, Components: []Component{
		{"etcd", "cp-1", true}, {"kube-apiserver", "cp-1", true}, {"kube-controller-manager", "cp-1", true}, {"kube-scheduler", "cp-1", true},
	}}
	if !reflect.DeepEqual(s.ControlPlane, want) {
		t.Errorf("control plane %+v", s.ControlPlane)
	}

	// Each workload with its Pods' restarts and usage; CoreDNS's through its ReplicaSet
	if len(s.Workloads) != 3 {
		t.Fatalf("workloads %+v", s.Workloads)
	}
	flannel, coredns, proxy := s.Workloads[0], s.Workloads[1], s.Workloads[2]
	if flannel.Kind != "DaemonSet" || flannel.Name != "kube-flannel-ds" || flannel.Desired != 2 || flannel.Ready != 2 || flannel.Pods != 2 ||
		flannel.Restarts != 13 || !near(flannel.CPUCores, (6080191+4675591)/1e9) || *flannel.Memory != 64929792+62976000 {
		t.Errorf("flannel %+v", flannel)
	}
	if coredns.Kind != "Deployment" || coredns.Name != "coredns" || coredns.Desired != 2 || coredns.Ready != 2 || coredns.Pods != 2 ||
		coredns.Restarts != 0 || !near(coredns.CPUCores, (845816+944100)/1e9) {
		t.Errorf("coredns %+v", coredns)
	}
	if proxy.Name != "kube-proxy" || proxy.Restarts != 6 {
		t.Errorf("kube-proxy %+v", proxy)
	}

	// Pods by namespace and name; the control plane's are static, run by no workload
	if len(s.Pods) != 10 {
		t.Fatalf("%d pods", len(s.Pods))
	}
	var etcd, dns Pod
	for _, p := range s.Pods {
		switch p.Name {
		case "etcd-cp-1":
			etcd = p
		case "coredns-559f6c778d-7wqz8":
			dns = p
		}
	}
	if etcd.WorkloadKind != "" || etcd.Node != "cp-1" || !etcd.Ready || etcd.Restarts != 4 || *etcd.Memory != 80912384 || etcd.StartedAt.IsZero() {
		t.Errorf("etcd %+v", etcd)
	}
	if dns.WorkloadKind != "Deployment" || dns.WorkloadName != "coredns" || dns.Phase != "Running" || dns.Containers != 1 || dns.ReadyContainers != 1 {
		t.Errorf("coredns pod %+v", dns)
	}

	// The warnings of the last hour, newest first: the one from 12:44:45 is older
	if len(s.Events) != 3 || s.Events[0].At != time.Date(2026, 12, 15, 13, 1, 45, 0, time.UTC) || s.Events[0].Count != 3 ||
		s.Events[0].Kind != "Pod" || s.Events[0].Name != "kube-apiserver-cp-1" || s.Events[0].Reason != "Unhealthy" ||
		s.Events[2].Name != "kube-controller-manager-cp-1" {
		t.Errorf("events %+v", s.Events)
	}
}

func TestSnapshotOfAPodThatCantRun(t *testing.T) {
	o := labCluster(t)
	p := &o.pods[2]
	p.Status.Conditions[2].Status = "False"
	p.Status.ContainerStatuses[0].Ready = false
	p.Status.ContainerStatuses[0].State.Waiting = &struct {
		Reason string `json:"reason"`
	}{"CrashLoopBackOff"}
	s := o.snapshot(nil, time.Now())
	for _, got := range s.Pods {
		if got.Name == p.Metadata.Name && (got.Ready || got.ReadyContainers != 0 || got.Reason != "CrashLoopBackOff" || got.CPUCores != nil) {
			t.Errorf("pod %+v", got)
		}
	}
}

func TestSnapshotOfAPodStuckInInit(t *testing.T) {
	statuses := func(t *testing.T, js string) []kubeContainerStatus {
		var list []kubeContainerStatus
		if err := json.Unmarshal([]byte(js), &list); err != nil {
			t.Fatal(err)
		}
		return list
	}
	for _, tt := range []struct {
		name, init, want string
		restarts         int32
	}{
		{"pulling", `[{"restartCount": 0, "state": {"terminated": {"reason": "Completed", "exitCode": 0}}},
			{"restartCount": 2, "state": {"waiting": {"reason": "ImagePullBackOff"}}}]`, "Init:ImagePullBackOff", 2},
		{"failing", `[{"restartCount": 3, "state": {"terminated": {"exitCode": 1}}}]`, "Init:Error", 3},
		{"running", `[{"restartCount": 0, "state": {"running": {}}}]`, "PodInitializing", 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			o := labCluster(t)
			p := &o.pods[2]
			p.Status.Phase = "Pending"
			p.Status.InitContainerStatuses = statuses(t, tt.init)
			p.Status.ContainerStatuses = statuses(t, `[{"restartCount": 0, "state": {"waiting": {"reason": "PodInitializing"}}}]`)
			for _, got := range o.snapshot(nil, time.Now()).Pods {
				if got.Name == p.Metadata.Name && (got.Reason != tt.want || got.Restarts != tt.restarts) {
					t.Errorf("pod %+v, want reason %s and %d restarts", got, tt.want, tt.restarts)
				}
			}
		})
	}
}

func TestFailedChecks(t *testing.T) {
	body := "[+]ping ok\n[-]etcd failed: reason withheld\n[+]log ok\n[-]informer-sync failed: reason withheld\nreadyz check failed\n"
	if got := failedChecks(strings.NewReader(body)); !reflect.DeepEqual(got, []string{"etcd", "informer-sync"}) {
		t.Errorf("failed %q", got)
	}
}
