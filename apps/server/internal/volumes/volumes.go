// Package volumes keeps the data services hold across their releases. A volume is a folder Velrod makes on the disk of
// one of a cluster's nodes, or a disk one of the cluster's StorageClasses makes, and the cluster knows it as a claim that
// one service mounts. Kubernetes never deletes what's in one: Velrod alone does, when someone asks.
package volumes

import (
	"cmp"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"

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
	disk *corev1.PersistentVolume
	// Used is what it holds, as last read at ReadAt, and Capacity how large its disk is, a node's being one it shares, both in
	// bytes and nil until Velrod has read them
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

// Mounts are where a service mounts its volumes, each at a path of its own, which With and Without keep so.
type Mounts []Mount

// IDs are the volumes mounted.
func (m Mounts) IDs() []uuid.UUID {
	ids := make([]uuid.UUID, len(m))
	for i, o := range m {
		ids[i] = o.Volume
	}
	return ids
}

// Path is where the volume is mounted, if it is.
func (m Mounts) Path(volume uuid.UUID) (path string, mounted bool) {
	for _, o := range m {
		if o.Volume == volume {
			return o.Path, true
		}
	}
	return "", false
}

// With is m with the volume mounted at path too, which CleanPath cleaned, or there instead of where it was. A problem says
// why it can't be, as the end of a sentence about the path.
func (m Mounts) With(volume uuid.UUID, path string) (_ Mounts, problem string) {
	if slices.ContainsFunc(m, func(o Mount) bool { return o.Path == path && o.Volume != volume }) {
		return m, "is where another of its volumes is"
	}
	out := slices.Clone(m)
	if i := slices.IndexFunc(out, func(o Mount) bool { return o.Volume == volume }); i >= 0 {
		out[i].Path = path
		return out, ""
	}
	if len(out) == maxVolumes {
		return m, tooMany
	}
	return append(out, Mount{Volume: volume, Path: path}), ""
}

// Without is m without the volume, nil once none is left.
func (m Mounts) Without(volume uuid.UUID) Mounts {
	var out Mounts
	for _, o := range m {
		if o.Volume != volume {
			out = append(out, o)
		}
	}
	return out
}

// New is a volume to add to a service, as submitted.
type New struct {
	// ID is the volume it will be, which Normalize gives it: the one Kept names, or a new one
	ID uuid.UUID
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
	// maxVolumes is how many volumes a service has at most, those it doesn't mount now too
	maxVolumes = 5
	maxPath    = 256
	maxClass   = 253
	maxSize    = 65_536
)

// tooMany is what's wrong with one more, as the end of a sentence about its path.
var tooMany = fmt.Sprintf("is one more than the %d volumes a service can have", maxVolumes)

// foldersPath is where volumes' folders are on their nodes, each named by its volume's ID, in a folder of Velrod's.
const (
	velrodFolder = "/var/lib/velrod"
	foldersPath  = velrodFolder + "/volumes"
)

// Wipe is the command that deletes every volume on the disk of a node whose cluster is gone, as root.
const Wipe = "rm -rf --one-file-system " + foldersPath + " && rmdir --ignore-fail-on-non-empty " + velrodFolder

// Folder is the volume's folder on its node.
func Folder(id uuid.UUID) string { return foldersPath + "/" + id.String() }

// persistentVolume is the name of the PersistentVolume of a volume on a node's disk.
func persistentVolume(id uuid.UUID) string { return "velrod-" + id.String() }

// What a container has of its own there, which a volume over it would keep it from starting with
var reserved = []string{"/dev", "/etc", "/proc", "/sys"}

// Normalize trims n, checks it, reporting each problem under prefix, such as "volumes[0].", and gives it its ID.
func (n New) Normalize(prefix string, errs *validation.Errors) New {
	n.ID = uuid.Must(uuid.NewV7())
	if n.Kept != nil {
		n.ID = *n.Kept
	}
	clean, problem := CleanPath(n.Path)
	if problem != "" {
		errs.Add(prefix+"path", problem)
	}
	n.Path, n.Class = clean, strings.TrimSpace(n.Class)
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

// CleanPath is p as a service would mount a volume there, and why it can't, or nothing when it can.
func CleanPath(p string) (clean, problem string) {
	if p = strings.TrimSpace(p); !strings.HasPrefix(p, "/") || len(p) > maxPath || strings.ContainsFunc(p, func(r rune) bool { return r == ':' || unicode.IsControl(r) }) {
		return p, "must be a folder's full path, such as /data"
	}
	if p = path.Clean(p); p == "/" {
		return p, "can't be /, which holds the image itself"
	}
	for _, r := range reserved {
		if p == r || strings.HasPrefix(p, r+"/") && r != "/etc" {
			return p, fmt.Sprintf("can't be in %s, which the container needs as it is", r)
		}
	}
	return p, ""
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
