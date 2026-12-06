// Package setup sets a cluster's nodes up for Kubernetes over SSH, in stages. It records each stage's status on each
// node and what the stage changed there, with what was there before, so a failed setup can be reported, undone or
// picked up again.
package setup

import (
	"fmt"
	"path"
	"time"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
)

// RunStatus is where a run of setup is.
type RunStatus string

const (
	RunQueued  RunStatus = "queued"
	RunRunning RunStatus = "running"
	RunDone    RunStatus = "done"
	// RunFailed means a stage failed on a node, or the run couldn't start on any
	RunFailed RunStatus = "failed"
)

// StageStatus is where a stage is on a node.
type StageStatus string

const (
	StagePending StageStatus = "pending"
	StageRunning StageStatus = "running"
	StageDone    StageStatus = "done"
	StageFailed  StageStatus = "failed"
)

// Stages, in the order each node goes through them.
const (
	StagePackages     = "packages"
	StageControlPlane = "control-plane"
	StagePodNetwork   = "pod-network"
	StageJoin         = "join"
)

var stageTitles = map[string]string{StagePackages: "Packages", StageControlPlane: "Control plane", StagePodNetwork: "Pod network", StageJoin: "Join"}

// stages is every stage a node goes through, in order, by its role: the control plane creates the cluster and installs
// its Pod network, and the workers join it once it has.
var stages = map[nodes.Role][]string{
	nodes.RoleControlPlane: {StagePackages, StageControlPlane, StagePodNetwork},
	nodes.RoleWorker:       {StagePackages, StageJoin},
}

// Run is one pass of setup over a cluster's nodes.
type Run struct {
	ID        uuid.UUID
	ClusterID uuid.UUID
	Status    RunStatus
	// Error says why a failed run failed
	Error string
	// StartedAt and FinishedAt are zero until the run gets that far
	CreatedAt, StartedAt, FinishedAt time.Time
	// Nodes holds each node's stages, control planes first
	Nodes []NodeStages
}

// NodeStages are one node's stages, in the order it goes through them.
type NodeStages struct {
	NodeID uuid.UUID
	Stages []Stage
}

// Stage is how a stage went on a node.
type Stage struct {
	ID, Title string
	Status    StageStatus
	// Error says why the stage failed
	Error string
	// StartedAt and FinishedAt are zero until the stage gets that far
	StartedAt, FinishedAt time.Time
	// Changes are what the stage changed on the node, in order, including those it made before it failed
	Changes []Change
}

// Change is one thing a stage changed on a node, with enough of what was there before to undo it.
type Change struct {
	Kind ChangeKind `json:"kind"`
	// Path is the file a file change wrote, the directory a directory change made, the kubeconfig a kubeconfig change
	// gave a user, or the socket of the runtime a control plane was created on
	Path string `json:"path,omitempty"`
	// Backup is where a file change kept the file it replaced, empty when it created the file; for a release, what's
	// after the names of the files it replaced, where it kept them
	Backup string `json:"backup,omitempty"`
	// Files are the files a release installed, the directories a runtime made for its data, those creating a control
	// plane made, which kubeadm reset leaves, those an installed package shares with the node from before it, which
	// purging it must keep, or the ~/.kube a kubeconfig change made
	Files []string `json:"files,omitempty"`
	// Images are the images the runtime held before a control plane was created, which undoing it keeps
	Images []string `json:"images,omitempty"`
	// Settings are the kernel settings the kubelet and kube-proxy change, as they were before a control plane was created
	Settings map[string]string `json:"settings,omitempty"`
	// Links are the node's virtual network links, never none since lo is one, and CNI the files in its CNI config and
	// plugin directories, before a control plane was created, which undoing it keeps
	Links []string `json:"links,omitempty"`
	CNI   []string `json:"cni,omitempty"`
	// Rules are the node's routing rules before a control plane was created, as ip -4 rule and ip -6 rule list them,
	// each after its family's flag, such as "-4 0:\tfrom all lookup local"
	Rules []string `json:"rules,omitempty"`
	// Manifest is what a Pod network change applied to the cluster
	Manifest string `json:"manifest,omitempty"`
	// Partial is a control plane that stopped before kubeadm init finished creating it
	Partial bool `json:"partial,omitempty"`
	// Name is the package or service changed, or the user given a kubeconfig
	Name string `json:"name,omitempty"`
	// Value is the version a package change installed, and Previous the version before, or a service's state before
	Value    string `json:"value,omitempty"`
	Previous string `json:"previous,omitempty"`
}

// ChangeKind says what a Change did.
type ChangeKind string

const (
	// ChangeFile created or replaced a file; undoing it removes the file, or puts the backup back
	ChangeFile ChangeKind = "file"
	// ChangePackage installed a package, or upgraded it from Previous; undoing it removes it, or installs Previous
	ChangePackage ChangeKind = "package"
	// ChangePackageRemoved removed a package, at version Previous; undoing it installs that version again
	ChangePackageRemoved ChangeKind = "package-removed"
	// ChangePackageHeld held a package at version Value, so upgrades leave it; undoing it releases the hold
	ChangePackageHeld ChangeKind = "package-held"
	// ChangeRelease installed Name's release Value from its project, as Files, replacing Previous if there was one;
	// undoing it removes them, or puts back the ones kept with Backup after their names
	ChangeRelease ChangeKind = "release"
	// ChangeService enabled a service at boot, which was Previous before, as systemctl is-enabled says; undoing it disables it
	ChangeService ChangeKind = "service"
	// ChangeDirectory made the directory at Path, for files setup writes; undoing it removes it, once it's empty again
	ChangeDirectory ChangeKind = "directory"
	// ChangeRuntimeData started the runtime Name for the first time, which made Files, the directories it keeps its data
	// in; undoing it stops Name and removes them, with everything in them
	ChangeRuntimeData ChangeKind = "runtime-data"
	// ChangeControlPlane created the cluster's control plane, at Kubernetes version Value, with kubeadm init; undoing it
	// resets the node with kubeadm reset, and cleans up what that leaves
	ChangeControlPlane ChangeKind = "control-plane"
	// ChangeJoin joined the node to the cluster whose API server is at Name, at Kubernetes version Value, with kubeadm
	// join; undoing it resets the node, as undoing a control plane does
	ChangeJoin ChangeKind = "join"
	// ChangePodNetwork installed Name's release Value as the cluster's Pod network, applying Manifest; undoing it deletes
	// that from the cluster, and undoing the control plane after it removes what the network left on the node
	ChangePodNetwork ChangeKind = "pod-network"
	// ChangeKubeconfig gave the user Name a copy of the cluster's admin kubeconfig at Path, keeping the one it replaced
	// as Backup, and made Files, its ~/.kube, if it had none; undoing it removes the copy, or puts the backup back, and
	// removes a ~/.kube it made, with what kubectl cached there, unless something else has been put in it
	ChangeKubeconfig ChangeKind = "kubeconfig"
)

// Summary says what the change did, in a sentence.
func (c Change) Summary() string {
	switch c.Kind {
	case ChangeFile:
		if c.Backup != "" {
			return fmt.Sprintf("Changed %s, keeping the one before as %s.", c.Path, c.Backup)
		}
		return fmt.Sprintf("Created %s.", c.Path)
	case ChangePackage:
		if c.Previous != "" {
			return fmt.Sprintf("Upgraded %s to %s, from %s.", c.Name, c.Value, c.Previous)
		}
		return fmt.Sprintf("Installed %s %s.", c.Name, c.Value)
	case ChangePackageRemoved:
		return fmt.Sprintf("Removed %s %s.", c.Name, c.Previous)
	case ChangePackageHeld:
		return fmt.Sprintf("Held %s at %s, so upgrades leave it.", c.Name, c.Value)
	case ChangeRelease:
		what := fmt.Sprintf("Installed %s %s", c.Name, c.Value)
		if c.Previous != "" {
			what = fmt.Sprintf("Upgraded %s to %s, from %s,", c.Name, c.Value, c.Previous)
		}
		summary := fmt.Sprintf("%s from its release on GitHub, as %s.", what, filesList(c.Files))
		if c.Backup != "" {
			summary += fmt.Sprintf(" The files it replaced are kept with %s after their names.", c.Backup)
		}
		return summary
	case ChangeService:
		return fmt.Sprintf("Turned %s on at boot.", c.Name)
	case ChangeDirectory:
		return fmt.Sprintf("Created the directory %s.", c.Path)
	case ChangeRuntimeData:
		return fmt.Sprintf("Started %s for the first time, which made %s for its data.", c.Name, joinAnd(c.Files))
	case ChangeControlPlane:
		if c.Partial {
			return fmt.Sprintf("Began creating the cluster's control plane, at Kubernetes %s, and stopped part way.", c.Value)
		}
		return fmt.Sprintf("Created the cluster's control plane with kubeadm init, at Kubernetes %s.", c.Value)
	case ChangePodNetwork:
		return fmt.Sprintf("Installed %s %s as the cluster's Pod network.", c.Name, c.Value)
	case ChangeJoin:
		if c.Partial {
			return fmt.Sprintf("Began joining the cluster at %s, at Kubernetes %s, and stopped part way.", c.Name, c.Value)
		}
		return fmt.Sprintf("Joined the cluster at %s with kubeadm join, at Kubernetes %s.", c.Name, c.Value)
	case ChangeKubeconfig:
		summary := fmt.Sprintf("Gave %s a copy of the cluster's admin kubeconfig, as %s, so it can run kubectl.", c.Name, c.Path)
		if c.Backup != "" {
			summary += fmt.Sprintf(" The one it had there is kept as %s.", c.Backup)
		}
		return summary
	}
	return string(c.Kind)
}

// filesList names files, as "/usr/local/bin/a, b and c" when they share a directory.
func filesList(files []string) string {
	if len(files) < 2 {
		return joinAnd(files)
	}
	dir := path.Dir(files[0])
	names := make([]string, len(files))
	for i, f := range files {
		if path.Dir(f) != dir {
			return joinAnd(files)
		}
		names[i] = path.Base(f)
	}
	return dir + "/" + joinAnd(names)
}
