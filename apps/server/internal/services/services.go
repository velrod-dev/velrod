// Package services runs projects' services on their clusters: each is one image with its settings, which a deploy
// pins to its digest and copies into a release, renders as Kubernetes objects, applies as Velrod's deployer, and
// follows until every replica is ready, rolling back on its own when one isn't.
package services

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/actor"
	"github.com/velrod-dev/velrod/apps/server/internal/domains"
	"github.com/velrod-dev/velrod/apps/server/internal/images"
	"github.com/velrod-dev/velrod/apps/server/internal/projects"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
	"github.com/velrod-dev/velrod/apps/server/internal/volumes"
)

// Settings are how a service runs, as its draft has them and each of its releases keeps them.
type Settings struct {
	// Image is the image as typed, such as nginx:1.29; a deploy pins it to the digest its tag names then. Only a draft that
	// never had one may be without
	Image string `json:"image"`
	Ports []Port `json:"ports"`
	// Health is the HTTP path its first port answers health checks at, such as /healthz; empty, Velrod checks that
	// the port takes connections
	Health string `json:"health"`
	// CPU is what it's given of a core, in millicores, and Memory what it's given of memory, in MiB, which is also
	// the most it may use
	CPU    int `json:"cpu"`
	Memory int `json:"memory"`
	// Replicas is how many copies run; 0 stops it
	Replicas int `json:"replicas"`
	// PreDeploy is a command each deploy runs once, with the image and variables it deploys, before any replica of
	// it starts, such as a database's migrations; a deploy whose command fails goes no further. Empty runs none
	PreDeploy string `json:"preDeploy,omitempty"`
	// Start is what each replica runs in place of the image's own command, as after the image in docker run, so the image's
	// entrypoint still comes first. Empty runs the image's
	Start string `json:"start,omitempty"`
	// Mounts are where its volumes are in its one replica. They change on their own, never with the rest, so settings saved
	// from before one was added don't take it away
	Mounts volumes.Mounts `json:"mounts,omitempty"`
	// Origin is the template it was made from, nil for one that wasn't, and never changes
	Origin *Origin `json:"origin,omitempty"`
}

// Port is a port the service listens on, which its other services reach at its hostname.
type Port struct {
	Number int `json:"number"`
	// OnNodes is whether it's open on every node's address too, at a port Kubernetes picks
	OnNodes bool `json:"onNodes"`
}

// The settings a service gets unless it's given others
const (
	DefaultCPU      = 250
	DefaultMemory   = 512
	DefaultReplicas = 1
)

// Service is a service with its settings, as its draft has them, and where its releases and replicas are.
type Service struct {
	ID          uuid.UUID
	ProjectID   uuid.UUID
	Environment projects.Environment
	Name        string
	// Hostname is its objects' name in Kubernetes and its private address in its project
	Hostname string
	// Position is where its card sits on its project's canvas
	Position  Position
	CreatedBy actor.Actor
	CreatedAt time.Time
	// Deleting is whether Velrod is deleting its objects, after which it goes, and Problem why its latest try failed
	Deleting bool
	Problem  string
	Settings Settings
	// Login is whether its image is read and pulled with a registry login, which the API never gives out
	Login bool
	// Live is its live release, and Latest its newest on its way, or else its newest of any status; nil until it has one
	Live   *Release
	Latest *Release
	// Stopped is whether someone stopped it, so none of its replicas run until it's started or deployed again
	Stopped bool
	// Staged is whether its draft has something to deploy: Changes to what's deployed, or StagedReason, when nobody changed it
	Staged       bool
	Changes      []StagedChange
	StagedReason string
	// Uses are the services its draft's variables refer to, by hostname, and VariablesProblem why they can't be filled in, so
	// it can't deploy, empty when they can
	Uses             []uuid.UUID
	VariablesProblem string
	// Status is what Velrod last read of its Deployment and Pods, nil until it has
	Status *Status
	// Domains are the names visitors reach it at, in the order they were added
	Domains []domains.Domain
	// Volumes are its volumes, by name, those it doesn't mount any more among them
	Volumes []volumes.Volume
	// MoveTo is the node its next deploy moves those on another's disk to, nil when they stay
	MoveTo *Destination
	// Bucket is what Velrod last read of it, nil until it has, and for one that isn't a bucket
	Bucket *BucketUsage
}

// Destination is a node a service's volumes move to.
type Destination struct {
	Node uuid.UUID
	Name string
}

// New is a service as submitted, before it's checked and stored.
type New struct {
	Name      string
	Settings  Settings
	Login     *images.Login
	Variables map[string]string
	// Volumes are those it gets, new or kept from a service that was deleted
	Volumes []volumes.New
	// Deploy is whether to deploy it at once
	Deploy bool
}

// Change is what a service's draft becomes: each field given is set, and each nil left as it is.
type Change struct {
	Name     *string
	Settings *Settings
	Login    *images.Login
	// RemoveLogin drops the login, for an image that's public now
	RemoveLogin bool
}

// ReleaseStatus is where a release is.
type ReleaseStatus string

const (
	ReleaseQueued    ReleaseStatus = "queued"
	ReleaseDeploying ReleaseStatus = "deploying"
	ReleaseLive      ReleaseStatus = "live"
	ReleaseFailed    ReleaseStatus = "failed"
	// ReleaseCancelled is a release someone cancelled, before it ran or while it deployed
	ReleaseCancelled ReleaseStatus = "cancelled"
	// ReleaseSuperseded is a release a newer one replaced before it ran, and ReleaseReplaced one that was live until
	// a newer one went live
	ReleaseSuperseded ReleaseStatus = "superseded"
	ReleaseReplaced   ReleaseStatus = "replaced"
)

// Release is one deploy of a service: its settings as the draft had them, with what it read of the image.
type Release struct {
	ID        uuid.UUID
	ServiceID uuid.UUID
	Number    int
	Status    ReleaseStatus
	Settings  Settings
	// Image is the image pinned to its digest, Platforms the ones it's built for, and User the user its config runs
	// it as; empty until the deploy reads them
	Image     string
	Platforms []string
	User      string
	// NodePorts are the ports on every node its ports opened on, by its own port
	NodePorts  map[int]int
	Reason     string
	RedeployOf *uuid.UUID
	// RedeployOfNumber is the number of the release it deploys again, 0 for none
	RedeployOfNumber int
	// PutsBack is whether it puts that one back, live but maybe not what the cluster runs, as it was: with no pre-deploy
	// command run again, and stopped if the service is
	PutsBack bool
	// MoveTo is the node it moves the service's volumes on another's disk to before it starts, nil when they stay
	MoveTo      *Destination
	RequestedBy actor.Actor
	// CancelledBy is who cancelled it, once someone has
	CancelledBy actor.Actor
	CreatedAt   time.Time
	StartedAt   *time.Time
	FinishedAt  *time.Time
}

// Status is what Velrod last read of a service's Deployment and Pods.
type Status struct {
	// Desired, Ready, Updated and Available count its Deployment's replicas: wanted, ready, of its latest template,
	// and available
	Desired   int       `json:"desired"`
	Ready     int       `json:"ready"`
	Updated   int       `json:"updated"`
	Available int       `json:"available"`
	Replicas  []Replica `json:"replicas"`
	ReadAt    time.Time `json:"readAt"`
}

// Replica is one of a service's Pods.
type Replica struct {
	Name string `json:"name"`
	// Node is the node it runs on, empty until it's placed on one
	Node     string `json:"node,omitempty"`
	Ready    bool   `json:"ready"`
	Restarts int32  `json:"restarts"`
	// Reason says why it isn't running, as kubectl does, such as CrashLoopBackOff
	Reason string `json:"reason,omitempty"`
	// Release is the release whose settings it runs
	Release   int        `json:"release"`
	StartedAt *time.Time `json:"startedAt,omitempty"`
	// LastStop is how its container last stopped, nil while it never has
	LastStop *Stop `json:"lastStop,omitempty"`
}

// Stop is how a replica's container stopped.
type Stop struct {
	// Reason is the runtime's, such as Error, Completed or OOMKilled
	Reason   string    `json:"reason,omitempty"`
	ExitCode int32     `json:"exitCode"`
	At       time.Time `json:"at"`
}

const (
	maxNameLength  = 63
	maxImageLength = 512
	maxPorts       = 10
	maxHealthPath  = 256
	maxCommand     = 4096
	minCPU         = 10
	maxCPU         = 64_000
	minMemory      = 16
	maxMemory      = 262_144
	maxReplicas    = 20
	maxVariables   = 200
	// A variable's value, and all of them together, which a Secret holds, at most 1 MiB with its keys
	maxValue         = 32 << 10
	maxVariablesSize = 512 << 10
)

// A variable's name, as a process's environment takes it
var variableKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// nodesSuffix ends the name of what opens a service's ports on nodes. No hostname has two hyphens in a row, so it's
// never another service's.
const nodesSuffix = "--nodes"

// maxHostname leaves room for nodesSuffix, as Services' names are DNS labels too, of 63 characters at most, and for the
// hyphen and hash a StatefulSet adds to its name for a label of its Pods
const maxHostname = 63 - max(len(nodesSuffix), 11)

// HostnameFor is the hostname a service named name gets: the name as a DNS label that starts with a letter, and that
// references don't have for the project's own variables.
func HostnameFor(name string) string {
	label := projects.Slug(name)
	if label == "" || label[0] >= '0' && label[0] <= '9' || label == shared {
		label = strings.TrimSuffix("service-"+label, "-")
	}
	return strings.TrimRight(label[:min(len(label), maxHostname)], "-")
}

func checkName(name string, errs *validation.Errors) {
	if n := utf8.RuneCountInString(name); n == 0 || n > maxNameLength || strings.ContainsFunc(name, unicode.IsControl) {
		errs.Add("name", fmt.Sprintf("must be 1 to %d characters, with no line breaks", maxNameLength))
	}
}

// needsImage is what's wrong with settings' image, as the end of a sentence about it.
const needsImage = "must be an image, such as nginx:1.29 or ghcr.io/acme/api:2.1"

// normalize trims and checks the settings, reporting each problem under prefix, such as "settings.". An empty image is the
// caller's to refuse.
func (s Settings) normalize(prefix string, errs *validation.Errors) Settings {
	s.Image, s.Health, s.PreDeploy, s.Start = strings.TrimSpace(s.Image), strings.TrimSpace(s.Health), strings.TrimSpace(s.PreDeploy), strings.TrimSpace(s.Start)
	if len(s.Image) > maxImageLength || strings.ContainsFunc(s.Image, unicode.IsSpace) {
		errs.Add(prefix+"image", needsImage)
	}
	if len(s.Ports) > maxPorts {
		errs.Add(prefix+"ports", fmt.Sprintf("can have at most %d ports", maxPorts))
	}
	seen := map[int]bool{}
	for i, p := range s.Ports {
		switch {
		case p.Number < 1 || p.Number > 65535:
			errs.Add(fmt.Sprintf("%sports[%d].number", prefix, i), "must be between 1 and 65535")
		case seen[p.Number]:
			errs.Add(fmt.Sprintf("%sports[%d].number", prefix, i), "is listed already")
		}
		seen[p.Number] = true
	}
	if s.Health != "" && (!strings.HasPrefix(s.Health, "/") || len(s.Health) > maxHealthPath || strings.ContainsFunc(s.Health, unicode.IsSpace)) {
		errs.Add(prefix+"health", "must be a path, such as /healthz, with no spaces")
	}
	if s.Health != "" && len(s.Ports) == 0 {
		errs.Add(prefix+"health", "needs a port to check it on")
	}
	if len(s.PreDeploy) > maxCommand || strings.ContainsRune(s.PreDeploy, 0) {
		errs.Add(prefix+"preDeploy", fmt.Sprintf("can have at most %d characters", maxCommand))
	}
	if len(s.Start) > maxCommand || strings.ContainsRune(s.Start, 0) {
		errs.Add(prefix+"start", fmt.Sprintf("can have at most %d characters", maxCommand))
	} else if _, err := startArgs(s.Start); err != nil {
		errs.Add(prefix+"start", err.Error())
	}
	if s.CPU < minCPU || s.CPU > maxCPU {
		errs.Add(prefix+"cpu", fmt.Sprintf("must be between %d and %d millicores", minCPU, maxCPU))
	}
	if s.Memory < minMemory || s.Memory > maxMemory {
		errs.Add(prefix+"memory", fmt.Sprintf("must be between %d and %d MiB", minMemory, maxMemory))
	}
	if s.Replicas < 0 || s.Replicas > maxReplicas {
		errs.Add(prefix+"replicas", fmt.Sprintf("must be between 0 and %d", maxReplicas))
	}
	if s.Ports == nil {
		s.Ports = []Port{}
	}
	if len(s.Mounts) > 0 && s.Replicas > 1 {
		errs.Add(prefix+"replicas", "can be 1 at most with a volume, which one replica at a time writes to")
	}
	return s
}

// checkVariables checks every variable's name and value, and all of them together, reporting each problem under
// variables.
func checkVariables(vars map[string]string, errs *validation.Errors) {
	if len(vars) > maxVariables {
		errs.Add("variables", fmt.Sprintf("can have at most %d variables", maxVariables))
	}
	total := 0
	for _, key := range slices.Sorted(maps.Keys(vars)) {
		value := vars[key]
		total += len(key) + len(value)
		switch {
		case !variableKey.MatchString(key):
			errs.Add("variables."+key, "must be letters, digits and underscores, not starting with a digit")
		case len(value) > maxValue:
			errs.Add("variables."+key, fmt.Sprintf("can have at most %d KiB", maxValue>>10))
		}
	}
	if total > maxVariablesSize {
		errs.Add("variables", fmt.Sprintf("can have at most %d KiB together", maxVariablesSize>>10))
	}
}
