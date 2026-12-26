// Package volumes keeps the data services hold across their releases. A volume is a folder Velrod makes on the disk of
// one of a cluster's nodes, or a disk one of the cluster's StorageClasses makes, and the cluster knows it as a claim that
// one service mounts. Kubernetes never deletes what's in one: Velrod alone does, when someone asks.
package volumes

import (
	"cmp"
	"encoding/json"
	"fmt"
	"path"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/actor"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
)

// Volume is a volume, and where it is.
type Volume struct {
	ID            uuid.UUID
	ProjectID     uuid.UUID
	EnvironmentID uuid.UUID
	ClusterID     uuid.UUID
	Namespace     string
	Name          string
	// Claim is its PersistentVolumeClaim's name in the namespace
	Claim string
	// ServiceID is the service it's of, nil for one kept once its service was deleted
	ServiceID *uuid.UUID
	// NodeID is the node whose disk it's on, nil until a deploy picks one, or with a Class, which has a disk of SizeGiB
	NodeID   *uuid.UUID
	NodeName string
	Class    string
	SizeGiB  int
	// Made is whether a deploy made it, so its data may be there
	Made bool
	// disk is the PersistentVolume a Class's disk came as, nil until it's known
	disk json.RawMessage
	// Used is what it holds, and Capacity what it could, in bytes as last read at ReadAt; nil until then, and Capacity for
	// one on a node's disk, which it shares
	Used, Capacity *int64
	ReadAt         *time.Time
	CreatedBy      actor.Actor
	CreatedAt      time.Time
	// Deleting is whether Velrod is deleting it, and Problem why its latest try failed
	Deleting bool
	Problem  string
}

// Mount is where a service mounts one of its volumes, as its settings and releases have it.
type Mount struct {
	Volume uuid.UUID `json:"volume"`
	Path   string    `json:"path"`
}

// New is a volume to add to a service, as submitted.
type New struct {
	// Path is where the service mounts it
	Path string
	// Kept is the volume to take, one whose service was deleted, in place of a new one
	Kept *uuid.UUID
	// Node is the node whose disk it goes on, nil for a deploy to pick; or Class the StorageClass to have a disk of SizeGiB
	// from
	Node    *uuid.UUID
	Class   string
	SizeGiB int
}

const (
	// MaxMounts is how many volumes a service has at most
	MaxMounts = 5
	maxPath   = 256
	maxClass  = 253
	maxSize   = 65_536
)

// Folders is where volumes' folders are on their nodes, each named by its volume's ID.
const Folders = "/var/lib/velrod/volumes"

// Folder is the volume's folder on its node.
func Folder(id uuid.UUID) string { return Folders + "/" + id.String() }

// persistentVolume is the name of the PersistentVolume of a volume on a node's disk.
func persistentVolume(id uuid.UUID) string { return "velrod-" + id.String() }

// What a container has of its own there, which a volume over it would keep it from starting with
var reserved = []string{"/dev", "/etc", "/proc", "/sys"}

// Normalize trims n and checks it, reporting each problem under prefix, such as "volumes[0].".
func (n New) Normalize(prefix string, errs *validation.Errors) New {
	n.Path, n.Class = cleanPath(n.Path), strings.TrimSpace(n.Class)
	if problem := pathProblem(n.Path); problem != "" {
		errs.Add(prefix+"path", problem)
	}
	switch {
	case n.Kept != nil && (n.Node != nil || n.Class != "" || n.SizeGiB != 0):
		errs.Add(prefix+"volumeId", "is where it is already, so it takes no node, storage class or size")
	case n.Class != "" && n.Node != nil:
		errs.Add(prefix+"storageClass", "picks where its disk is itself, so it takes no node")
	case n.Class == "" && n.SizeGiB != 0:
		errs.Add(prefix+"sizeGiB", "is for a storage class's disks: a folder on a node takes what it needs")
	case n.Class != "" && (n.SizeGiB < 1 || n.SizeGiB > maxSize):
		errs.Add(prefix+"sizeGiB", fmt.Sprintf("must be between 1 and %d GiB", maxSize))
	case len(n.Class) > maxClass:
		errs.Add(prefix+"storageClass", "isn't the name of a storage class")
	}
	return n
}

func cleanPath(p string) string {
	if p = strings.TrimSpace(p); strings.HasPrefix(p, "/") {
		return path.Clean(p)
	}
	return p
}

// pathProblem says why a service can't mount a volume at p, or nothing when it can.
func pathProblem(p string) string {
	switch {
	case !strings.HasPrefix(p, "/") || len(p) > maxPath || strings.ContainsFunc(p, func(r rune) bool { return r == ':' || unicode.IsControl(r) }):
		return "must be a folder's full path, such as /data"
	case p == "/":
		return "can't be /, which holds the image itself"
	}
	for _, r := range reserved {
		if p == r || strings.HasPrefix(p, r+"/") && r != "/etc" {
			return fmt.Sprintf("can't be in %s, which the container needs as it is", r)
		}
	}
	return ""
}

// CheckMounts reports, under prefix, each of the mounts at a path another has.
func CheckMounts(mounts []Mount, prefix string, errs *validation.Errors) {
	if len(mounts) > MaxMounts {
		errs.Add(prefix, fmt.Sprintf("can be at most %d", MaxMounts))
	}
	seen := map[string]bool{}
	for i, m := range mounts {
		if problem := pathProblem(m.Path); problem != "" {
			errs.Add(fmt.Sprintf("%s[%d].path", prefix, i), problem)
		} else if seen[m.Path] {
			errs.Add(fmt.Sprintf("%s[%d].path", prefix, i), "is where another of its volumes is")
		}
		seen[m.Path] = true
	}
}

// claimFor is the claim's name of a volume of the service at hostname: the hostname, cut to leave room, and the last
// digits of the volume's ID.
func claimFor(hostname string, id uuid.UUID) string {
	digits := id.String()
	return strings.TrimRight(hostname[:min(len(hostname), 40)], "-") + "-" + digits[len(digits)-8:]
}

// Where says where the volume is, for a sentence: on a node's disk, or on a storage class's.
func (v Volume) Where() string {
	if v.Class != "" {
		return "on a disk of " + v.Class
	}
	return "on " + cmp.Or(v.NodeName, "a node Velrod picks as it deploys")
}
