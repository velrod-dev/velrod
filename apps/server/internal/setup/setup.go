// Package setup sets a cluster's nodes up for Kubernetes over SSH, in stages. It records each stage's status on each
// node and what the stage changed there, with what was there before, so a failed setup can be reported, undone or
// picked up again.
package setup

import (
	"fmt"
	"time"

	"github.com/google/uuid"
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
const StageRuntime = "runtime"

var stageTitles = map[string]string{StageRuntime: "Container runtime"}

// stages is every stage a node goes through, in order.
var stages = []string{StageRuntime}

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
	// Path is the file a file change wrote
	Path string `json:"path,omitempty"`
	// Backup is where a file change kept the file it replaced; empty when it created the file
	Backup string `json:"backup,omitempty"`
	// Name is the package or service changed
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
	// ChangeService enabled a service at boot, which was Previous before, as systemctl is-enabled says; undoing it disables it
	ChangeService ChangeKind = "service"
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
	case ChangeService:
		return fmt.Sprintf("Turned %s on, now and at boot.", c.Name)
	}
	return string(c.Kind)
}
