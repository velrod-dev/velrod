// Package setup sets a cluster's nodes up for Kubernetes over SSH, in stages. It records each stage's status on each
// node and what the stage changed there, with what was there before, so a failed setup can be reported, undone or
// picked up again.
package setup

import (
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/actor"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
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

// Stages, in the order each node goes through them: a setup's, then an upgrade's.
const (
	StagePackages     = "packages"
	StageControlPlane = "control-plane"
	StagePodNetwork   = "pod-network"
	StageJoin         = "join"

	StageBackup              = "backup"
	StageUpgradeControlPlane = "upgrade-control-plane"
	StageUpgradeNode         = "upgrade-node"
	StageKubelet             = "kubelet"
)

var stageTitles = map[string]string{StagePackages: "Packages", StageControlPlane: "Control plane", StagePodNetwork: "Pod network", StageJoin: "Join",
	StagePorts: "Ports", StageGatewayAPI: "Gateway API", StageCertManager: "cert-manager", StageEnvoyGateway: "Envoy Gateway", StageGateway: "Gateway", StageGatewayRemoval: "Removal",
	StageBackup: "Backup", StageUpgradeControlPlane: "Control plane", StageUpgradeNode: "Node config", StageKubelet: "Kubelet",
	StageRenewal: "Renewal", StageRestart: "Restart"}

// stages is every stage a node goes through, in order, by its role: the control plane creates the cluster and installs
// its Pod network, and the workers join it once it has.
var stages = map[nodes.Role][]string{
	nodes.RoleControlPlane: {StagePackages, StageControlPlane, StagePodNetwork},
	nodes.RoleWorker:       {StagePackages, StageJoin},
}

// Run is one pass of setup over a cluster's nodes, or over one node joining it once it's set up.
type Run struct {
	ID        uuid.UUID
	ClusterID uuid.UUID
	// NodeID is the node a run sets up on its own, as it joins a cluster that's set up; nil for the whole cluster
	NodeID *uuid.UUID
	Status RunStatus
	// Error says why a failed run failed
	Error string
	// StartedAt and FinishedAt are zero until the run gets that far
	CreatedAt, StartedAt, FinishedAt time.Time
	// Nodes holds each node's stages, control planes first
	Nodes []NodeStages
	// RequestedBy is who asked for it, or no one for a run from before Velrod recorded it
	RequestedBy actor.Actor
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
	// Path is the file, directory or kubeconfig a change wrote, made or gave, or the runtime socket a control plane was created on
	Path string `json:"path,omitempty"`
	// Backup is where a file change kept the file it replaced, empty if it created it; for a release, the suffix of those it replaced
	Backup string `json:"backup,omitempty"`
	// Files are a release's files, a runtime's or control plane's directories, a package's shared ones purging keeps, or a ~/.kube made
	Files []string `json:"files,omitempty"`
	// Images are the images the runtime held before a control plane was created, which undoing it keeps
	Images []string `json:"images,omitempty"`
	// Settings are the kernel settings the kubelet and kube-proxy change, as they were before a control plane was created
	Settings map[string]string `json:"settings,omitempty"`
	// Links are the node's virtual network links, lo at least, and CNI its CNI config and plugin files, before a control plane; undoing keeps them
	Links []string `json:"links,omitempty"`
	CNI   []string `json:"cni,omitempty"`
	// Rules are the node's routing rules before a control plane, each after its family's flag, such as "-4 0:\tfrom all lookup local"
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
	// MachineID and SystemUUID are the server behind the Node a join made, as its kubelet reported it once Ready, which
	// tells that Node from another server's that takes the node's name
	MachineID  string `json:"machineId,omitempty"`
	SystemUUID string `json:"systemUuid,omitempty"`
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
	// ChangeRelease installed Name's release Value as Files, replacing Previous; undoing removes them, or puts back those kept with Backup
	ChangeRelease ChangeKind = "release"
	// ChangeService enabled a service at boot, which was Previous before, as systemctl is-enabled says; undoing it disables it
	ChangeService ChangeKind = "service"
	// ChangeDirectory made the directory at Path, for files setup writes; undoing it removes it, once it's empty again
	ChangeDirectory ChangeKind = "directory"
	// ChangeRuntimeData started runtime Name for the first time, making Files, its data directories; undoing stops it and removes them
	ChangeRuntimeData ChangeKind = "runtime-data"
	// ChangeControlPlane created the control plane at Kubernetes Value with kubeadm init; undoing runs kubeadm reset and cleans up after it
	ChangeControlPlane ChangeKind = "control-plane"
	// ChangeJoin joined the cluster at API server Name, at Kubernetes Value, with kubeadm join; undoing resets the node, as for a control plane
	ChangeJoin ChangeKind = "join"
	// ChangePodNetwork applied Manifest, Name's release Value; undoing deletes it, and undoing the control plane removes what it left on the node
	ChangePodNetwork ChangeKind = "pod-network"
	// ChangeKubeconfig gave user Name the admin kubeconfig at Path, keeping one it replaced as Backup and any ~/.kube made as Files; undoing reverses it
	ChangeKubeconfig ChangeKind = "kubeconfig"
	// ChangeObserver gave Velrod's read-only account, Name, its access in the cluster; undoing the control plane deletes it with the cluster's data
	ChangeObserver ChangeKind = "observer"
	// ChangeAddOn put Name's release Value in the cluster, in place of Previous if it had one, and ChangeAddOnRemoved
	// deleted it; what's there is deleted with the cluster's data by undoing the control plane
	ChangeAddOn        ChangeKind = "add-on"
	ChangeAddOnRemoved ChangeKind = "add-on-removed"
	// ChangeBackup kept what an upgrade changes on the node in the directory at Path, making the directories Files for
	// it; rolling the upgrade back restores it, and undoing it removes them
	ChangeBackup ChangeKind = "backup"
	// ChangeUpgrade upgraded the node with kubeadm, Name's command, from Kubernetes Previous to Value; resetting the node
	// with kubeadm, as undoing its control plane or its join does, takes what it changed with it
	ChangeUpgrade ChangeKind = "upgrade"
	// ChangeCertificates renewed the control plane's certificates, the first of which expires on Value, when Velrod could
	// read it; resetting the node deletes them
	ChangeCertificates ChangeKind = "certificates"
	// ChangeRestart restarted Files, the control plane's components, so they use certificates renewed before
	ChangeRestart ChangeKind = "restart"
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
		return fmt.Sprintf("Started %s for the first time, which made %s for its data.", c.Name, prose.JoinAnd(c.Files))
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
	case ChangeBackup:
		return fmt.Sprintf("Backed up what the upgrade changes on the node to %s.", c.Path)
	case ChangeUpgrade:
		return fmt.Sprintf("Upgraded the node with %s, from Kubernetes %s to %s.", c.Name, c.Previous, c.Value)
	case ChangeCertificates:
		if c.Value == "" {
			return "Renewed the control plane's certificates."
		}
		return fmt.Sprintf("Renewed the control plane's certificates, which now last until %s.", c.Value)
	case ChangeRestart:
		return fmt.Sprintf("Restarted %s with the new certificates.", prose.JoinAnd(c.Files))
	case ChangeAddOn:
		if c.Previous != "" {
			return fmt.Sprintf("Updated %s in the cluster to %s, from %s.", c.Name, c.Value, c.Previous)
		}
		return fmt.Sprintf("Put %s in the cluster.", strings.TrimSpace(c.Name+" "+c.Value))
	case ChangeAddOnRemoved:
		return fmt.Sprintf("Deleted %s from the cluster.", strings.TrimSpace(c.Name+" "+c.Value))
	case ChangeObserver:
		return fmt.Sprintf("Gave Velrod's read-only account, %s, access to read the cluster's Nodes and their usage.", c.Name)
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
		return prose.JoinAnd(files)
	}
	dir := path.Dir(files[0])
	names := make([]string, len(files))
	for i, f := range files {
		if path.Dir(f) != dir {
			return prose.JoinAnd(files)
		}
		names[i] = path.Base(f)
	}
	return dir + "/" + prose.JoinAnd(names)
}
