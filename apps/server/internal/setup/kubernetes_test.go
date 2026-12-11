package setup

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/apt"
	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
)

func installKubernetesOn(t *testing.T, m *fakeNode) ([]Change, error, []string) {
	t.Helper()
	var log []string
	s := &stageChanges{node: &node{s: m, sudo: true, log: func(l runlog.Level, msg string) { log = append(log, string(l)+" "+msg) }}, suffix: ".velrod-01a24117"}
	err := s.installKubernetes(t.Context(), "1.37")
	return s.changes, err, log
}

func TestInstallPackages(t *testing.T) {
	runID := uuid.MustParse("01a24117-0000-7000-8000-000000000000")
	c := clusters.Cluster{ContainerRuntime: clusters.RuntimeContainerd, KubernetesVersion: "1.37"}
	m := newFakeNode()
	changes, err := installPackages(t.Context(), &node{s: m, sudo: true, log: func(runlog.Level, string) {}}, c, runID, "1.37")
	if err != nil {
		t.Fatal(err)
	}
	// The runtime's changes, then the Kubernetes packages', backups named for the run
	var kinds []string
	for _, c := range changes {
		kinds = append(kinds, c.Name+c.Path)
	}
	if want := []string{"runc", "containerd", "runc", "/usr/local/lib/systemd", "/usr/local/lib/systemd/system", "/etc/containerd", containerdUnit,
		containerdConfig, "containerd", "containerd", kubernetesKey, kubernetesSources}; !slices.Equal(kinds[:len(want)], want) {
		t.Errorf("changes = %v", kinds)
	}
	if last := changes[len(changes)-1]; last.Kind != ChangePackageHeld || last.Name != "kubectl" {
		t.Errorf("the last change = %+v, want kubectl held", last)
	}

	// The runtime failing stops the stage before the Kubernetes packages
	m = newFakeNode()
	m.installed["docker-ce"] = "5:29.1.2-1~debian.13~trixie"
	changes, err = installPackages(t.Context(), &node{s: m, sudo: true, log: func(runlog.Level, string) {}}, c, runID, "1.37")
	if err == nil || len(changes) != 0 || m.installed["kubeadm"] != "" {
		t.Errorf("changes = %+v, err = %v, kubeadm %q", changes, err, m.installed["kubeadm"])
	}
}

func TestInstallKubernetes(t *testing.T) {
	m := newFakeNode()
	changes, err, log := installKubernetesOn(t, m)
	if err != nil {
		t.Fatalf("installKubernetes: %v\n%s", err, strings.Join(log, "\n"))
	}
	want := []Change{
		{Kind: ChangeFile, Path: kubernetesKey},
		{Kind: ChangeFile, Path: kubernetesSources},
		// crictl, and what they need, which comes with them and counts, for undoing
		{Kind: ChangePackage, Name: "cri-tools", Value: "1.37.0-1.1"},
		{Kind: ChangePackage, Name: "kubeadm", Value: "1.37.3-1.1"},
		{Kind: ChangePackage, Name: "kubectl", Value: "1.37.3-1.1"},
		{Kind: ChangePackage, Name: "kubelet", Value: "1.37.3-1.1"},
		// The server's /opt, which no package owned, stays when kubernetes-cni goes
		{Kind: ChangePackage, Name: "kubernetes-cni", Value: "1.9.1-1.1", Files: []string{"/opt"}},
		{Kind: ChangePackageHeld, Name: "kubelet", Value: "1.37.3-1.1"},
		{Kind: ChangePackageHeld, Name: "kubeadm", Value: "1.37.3-1.1"},
		{Kind: ChangePackageHeld, Name: "kubectl", Value: "1.37.3-1.1"},
	}
	if !reflect.DeepEqual(changes, want) {
		t.Errorf("changes = %+v\nwant %+v", changes, want)
	}
	if got := m.files[kubernetesSources]; got != "deb [signed-by=/etc/apt/keyrings/kubernetes-apt-keyring.asc] https://pkgs.k8s.io/core:/stable:/v1.37/deb/ /\n" {
		t.Errorf("sources = %q", got)
	}
	if m.files[kubernetesKey] != kubernetesArmoredKey {
		t.Errorf("key = %q", m.files[kubernetesKey])
	}
	// kubeadm starts the kubelet when it sets the node up; until then it would only restart over and over
	if m.active["kubelet"] {
		t.Error("the kubelet was started")
	}
	if !slices.Contains(log, "info kubelet, kubeadm and kubectl are at v1.37.3, held there.") {
		t.Errorf("log:\n%s", strings.Join(log, "\n"))
	}
	// The minor version's newest patch release, pinned, as a release is
	if !slices.Contains(m.changed, apt.Get+" install --allow-downgrades kubelet=1.37.3-1.1 kubeadm=1.37.3-1.1 kubectl=1.37.3-1.1 cri-tools") {
		t.Errorf("ran %q", m.changed)
	}
	// Held as apt-get installs, once no other package manager holds dpkg's lock
	if !slices.ContainsFunc(m.changed, func(c string) bool { return strings.HasPrefix(c, apt.WaitForLock("apt-mark hold ")) }) {
		t.Errorf("didn't hold the packages once dpkg's lock is free: ran %q", m.changed)
	}

	// Again, on the node as it's left: nothing to change
	m.changed = nil
	changes, err, _ = installKubernetesOn(t, m)
	if err != nil || len(changes) != 0 || slices.ContainsFunc(m.changed, func(c string) bool { return strings.Contains(c, "apt-mark hold") }) {
		t.Errorf("second run: changes %+v, err %v, ran %q", changes, err, m.changed)
	}

	// Once more, after someone turned the kubelet off at boot: it's turned back on
	m.services["kubelet"] = "disabled"
	changes, err, _ = installKubernetesOn(t, m)
	if want := []Change{{Kind: ChangeService, Name: "kubelet", Previous: "disabled"}}; err != nil || !reflect.DeepEqual(changes, want) {
		t.Errorf("third run: changes %+v, err %v; want %+v", changes, err, want)
	}
}

func TestInstallKubernetesReplacesAnotherVersionsRepository(t *testing.T) {
	m := newFakeNode()
	m.files[kubernetesSources] = "deb [signed-by=/etc/apt/keyrings/kubernetes-apt-keyring.gpg] https://pkgs.k8s.io/core:/stable:/v1.36/deb/ /\n"
	changes, err, _ := installKubernetesOn(t, m)
	if err != nil || len(changes) < 2 || !reflect.DeepEqual(changes[1], Change{Kind: ChangeFile, Path: kubernetesSources, Backup: kubernetesSources + ".velrod-01a24117"}) {
		t.Errorf("changes = %+v, %v", changes, err)
	}
	if !strings.Contains(m.files[kubernetesSources+".velrod-01a24117"], "/v1.36/") || !strings.Contains(m.files[kubernetesSources], "/v1.37/") {
		t.Errorf("files = %v", m.files)
	}
}

func TestInstallKubernetesFailures(t *testing.T) {
	t.Run("versions that don't match", func(t *testing.T) {
		m := newFakeNode()
		m.repo["kubectl"] = repoPackage{version: "1.37.2-1.1", needs: kubernetesSources}
		changes, err, _ := installKubernetesOn(t, m)
		// The newest release kubelet has, which kubectl doesn't, so nothing is installed
		if err == nil || err.Error() != "Kubernetes' apt repository has no kubectl 1.37.3" {
			t.Errorf("err = %v", err)
		}
		// What it changed before is kept, for undoing: the key and sources
		if len(changes) != 2 {
			t.Errorf("changes = %+v", changes)
		}
	})
	t.Run("apt fails", func(t *testing.T) {
		m := newFakeNode()
		m.fail[apt.Get+" install --allow-downgrades kubelet=1.37.3-1.1 kubeadm=1.37.3-1.1 kubectl=1.37.3-1.1 cri-tools"] = "E: Unable to locate package kubelet\n"
		changes, err, _ := installKubernetesOn(t, m)
		if err == nil || !strings.Contains(err.Error(), "exited with status 100: E: Unable to locate package kubelet") || len(changes) != 2 {
			t.Errorf("changes = %+v, err = %v", changes, err)
		}
		if len(m.held) != 0 {
			t.Errorf("held %v after apt failed", m.held)
		}
	})
}

func TestInstallKubernetesKeepsOnlyDirectoriesNoOtherPackageShips(t *testing.T) {
	// Another package ships /opt too, so dpkg keeps it when kubernetes-cni goes, and there's nothing to record
	m := newFakeNode()
	m.repo["cni-extras"] = repoPackage{version: "1.0", dirs: []string{"/opt"}}
	m.installed["cni-extras"] = "1.0"
	changes, err, _ := installKubernetesOn(t, m)
	i := slices.IndexFunc(changes, func(c Change) bool { return c.Name == "kubernetes-cni" })
	if err != nil || i < 0 || changes[i].Files != nil {
		t.Errorf("changes = %+v, %v", changes, err)
	}
}

func TestInstallKubernetesAtARelease(t *testing.T) {
	install := func(m *fakeNode, release string) ([]Change, error, []string) {
		t.Helper()
		var log []string
		s := &stageChanges{node: &node{s: m, sudo: true, log: func(l runlog.Level, msg string) { log = append(log, string(l)+" "+msg) }}, suffix: ".velrod-01a24117"}
		err := s.installKubernetes(t.Context(), release)
		return s.changes, err, log
	}

	// The API server's release, older than the repository's latest, is the one installed and held
	m := newFakeNode()
	changes, err, log := install(m, "1.37.2")
	if err != nil {
		t.Fatalf("installKubernetes: %v\n%s", err, strings.Join(log, "\n"))
	}
	if !slices.Contains(m.changed, apt.Get+" install --allow-downgrades kubelet=1.37.2-1.1 kubeadm=1.37.2-1.1 kubectl=1.37.2-1.1 cri-tools") {
		t.Errorf("ran %q", m.changed)
	}
	for _, name := range kubernetesPackages {
		if m.installed[name] != "1.37.2-1.1" || !m.held[name] {
			t.Errorf("%s is %q, held %v; want 1.37.2-1.1, held", name, m.installed[name], m.held[name])
		}
	}
	if last := changes[len(changes)-1]; last.Kind != ChangePackageHeld || last.Value != "1.37.2-1.1" {
		t.Errorf("the last change = %+v, want kubectl held at 1.37.2-1.1", last)
	}
	if !slices.Contains(log, "info Installing kubelet, kubeadm and kubectl 1.37.2, and crictl.") || !slices.Contains(log, "info kubelet, kubeadm and kubectl are at v1.37.2, held there.") {
		t.Errorf("log:\n%s", strings.Join(log, "\n"))
	}

	// A newer patch on the node goes down to the API server's, and undoing it puts the newer one back
	m = newFakeNode()
	m.files[kubernetesSources] = "deb [signed-by=" + kubernetesKey + "] https://pkgs.k8s.io/core:/stable:/v1.37/deb/ /\n"
	m.installed["kubeadm"] = "1.37.3-1.1"
	changes, err, _ = install(m, "1.37.2")
	if err != nil || m.installed["kubeadm"] != "1.37.2-1.1" {
		t.Fatalf("err = %v, kubeadm %q", err, m.installed["kubeadm"])
	}
	if !slices.ContainsFunc(changes, func(c Change) bool {
		return c.Kind == ChangePackage && c.Name == "kubeadm" && c.Value == "1.37.2-1.1" && c.Previous == "1.37.3-1.1"
	}) {
		t.Errorf("changes = %+v, want kubeadm from 1.37.3-1.1 to 1.37.2-1.1", changes)
	}

	// A release the repository doesn't have stops before installing anything
	m = newFakeNode()
	_, err, _ = install(m, "1.37.9")
	if err == nil || err.Error() != "Kubernetes' apt repository has no kubelet 1.37.9" || m.installed["kubelet"] != "" {
		t.Errorf("err = %v, kubelet %q", err, m.installed["kubelet"])
	}
}

func TestCheckHeldAt(t *testing.T) {
	var log []string
	m := newFakeNode()
	m.installed["kubeadm"], m.installed["kubelet"] = "1.37.4-1.1", "1.37.3-1.1"
	s := &stageChanges{node: &node{s: m, sudo: true, log: func(l runlog.Level, msg string) { log = append(log, string(l)+" "+msg) }}}

	// One package, as an upgrade checks kubeadm before the kubelet
	if err := s.checkHeldAt(t.Context(), "1.37.4", "kubeadm"); err != nil || !slices.Contains(log, "info kubeadm is at v1.37.4, held there.") {
		t.Errorf("err = %v, log %q", err, log)
	}
	if err := s.checkHeldAt(t.Context(), "1.37.4", "kubelet"); err == nil || err.Error() != "kubelet should be at Kubernetes 1.37.4, but reports v1.37.3" {
		t.Errorf("err = %v", err)
	}
	if err := s.checkHeldAt(t.Context(), "1.37.4", "kubeadm", "kubelet"); err == nil ||
		err.Error() != "kubeadm and kubelet should all be at Kubernetes 1.37.4, but report v1.37.4 and v1.37.3" {
		t.Errorf("err = %v", err)
	}
}

func TestMinorOf(t *testing.T) {
	for release, want := range map[string]string{"1.37.3": "1.37", "1.36.0": "1.36", "1.37": "1.37", "": ""} {
		if got := minorOf(release); got != want {
			t.Errorf("minorOf(%q) = %q, want %q", release, got, want)
		}
	}
}
