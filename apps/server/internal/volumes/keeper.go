package volumes

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"k8s.io/client-go/kubernetes"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/kube"
	"github.com/velrod-dev/velrod/apps/server/internal/metrics"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
)

var (
	//go:embed folders.sh
	foldersScript string
	//go:embed claims.sh
	claimsScript string
)

const (
	// ensureTimeout bounds making a service's volumes, logging in to their node included
	ensureTimeout = 2 * time.Minute
	// growTimeout bounds what someone waits for
	growTimeout = 30 * time.Second
)

// Error says why Velrod couldn't do something with a volume, in a sentence or two for the person to act on.
type Error struct{ Reason string }

func (e *Error) Error() string { return e.Reason }

// Planes logs in to clusters' control planes and nodes as root, and connects to their API servers, as *kube.ControlPlanes
// does.
type Planes interface {
	LogIn(ctx context.Context, cl clusters.Cluster) (*remote.RootLogin, error)
	LogInTo(ctx context.Context, cl clusters.Cluster, n nodes.Node) (*remote.RootLogin, error)
	Connect(ctx context.Context, cl clusters.Cluster, a kube.Account) (*kube.Conn, error)
}

// Root is a connection to a cluster that logs in to its control plane as root too, as *kube.Conn does.
type Root interface {
	Root(ctx context.Context) (*remote.RootLogin, error)
}

// Keeper makes volumes on their clusters, reads what they hold, and deletes them.
type Keeper struct {
	store  *Store
	planes Planes
	// health is what Velrod last read of the cluster's nodes, their filesystems among it
	health func(ctx context.Context, cluster uuid.UUID) (map[uuid.UUID]metrics.Health, error)
	now    func() time.Time
}

// NewKeeper returns a Keeper of the volumes in store.
func NewKeeper(store *Store, planes Planes) *Keeper {
	read := metrics.NewStore(store.pool)
	return &Keeper{store: store, planes: planes, now: time.Now, health: func(ctx context.Context, cluster uuid.UUID) (map[uuid.UUID]metrics.Health, error) {
		return read.NodesHealth(ctx, []uuid.UUID{cluster})
	}}
}

// Ensure makes the volumes with the IDs, one service's, ready for a replica of it to mount, through their cluster's clients
// and root's login to its control plane, and returns them. Those with no node yet go on one: the one the service's others are
// on, or else the one that fits need with the most room on its disk. What's there already stays as it is, and what the
// cluster lost of a volume that was made is written again, its data where it was. An *Error says why it couldn't.
func (k *Keeper) Ensure(ctx context.Context, clients kubernetes.Interface, root Root, cl clusters.Cluster, ids []uuid.UUID, need Need, log func(string)) ([]Volume, error) {
	ctx, cancel := context.WithTimeout(ctx, ensureTimeout)
	defer cancel()
	list, err := k.store.of(ctx, ids)
	if err != nil {
		return nil, err
	}
	var folders []*Volume
	for i := range list {
		if list[i].Class == "" {
			folders = append(folders, &list[i])
		} else {
			need.disks = append(need.disks, list[i])
		}
	}
	label := ""
	if len(folders) > 0 {
		if label, err = k.settle(ctx, clients, cl, folders, need, log); err != nil {
			return nil, err
		}
		if err := k.makeFolders(ctx, cl, folders); err != nil {
			return nil, err
		}
	}
	if err := k.makeClaims(ctx, root, list, label); err != nil {
		return nil, err
	}
	for i := range list {
		if v := &list[i]; !v.Made {
			log(fmt.Sprintf("Made the volume %s %s.", v.Name, v.Where()))
			v.Made = true
		}
	}
	return list, k.store.made(ctx, ids)
}

// settle has all the folders on one node, those with none on the one it picks, and returns its Node's hostname label.
func (k *Keeper) settle(ctx context.Context, clients kubernetes.Interface, cl clusters.Cluster, folders []*Volume, need Need, log func(string)) (string, error) {
	list, err := k.spots(ctx, clients, cl, need)
	if err != nil {
		return "", err
	}
	where := func(v Volume) (*Spot, error) {
		i := slices.IndexFunc(list, func(s Spot) bool { return s.Node.ID == *v.NodeID })
		if i < 0 {
			return nil, &Error{fmt.Sprintf("Its volume %s is on %s, which the cluster has no Node of now.", v.Name, v.NodeName)}
		}
		return &list[i], nil
	}
	var at *Spot
	var unplaced []uuid.UUID
	for _, v := range folders {
		if v.NodeID == nil {
			unplaced = append(unplaced, v.ID)
			continue
		}
		if at != nil && at.Node.ID != *v.NodeID {
			return "", &Error{fmt.Sprintf("Its volumes are on %s and %s, so no node has them all.", at.Node.Name, v.NodeName)}
		}
		if at, err = where(*v); err != nil {
			return "", err
		}
	}
	if at == nil {
		// Where one it doesn't mount now is, or it could never mount them all
		others, err := onDisk(ctx, k.store.pool, *folders[0].ServiceID)
		if err == nil && len(others) > 0 {
			at, err = where(others[0])
		}
		if err != nil {
			return "", err
		}
	}
	// The replica that runs now would stop, and none start in its place
	if at != nil && at.away != "" {
		return "", &Error{fmt.Sprintf("%s, which holds its data, %s.", at.Node.Name, at.away)}
	}
	// One someone picked, or its data was moved to
	if at != nil && at.lacks != "" {
		return "", &Error{fmt.Sprintf("It can't run on %s, which %s.", at.Node.Name, at.lacks)}
	}
	if len(unplaced) == 0 {
		return at.label, nil
	}
	if at == nil {
		spot, ok := best(list)
		if !ok {
			return "", noSpot(list)
		}
		at = &spot
		log(fmt.Sprintf("Its data goes on %s, which has room for it and the most free disk of the nodes that do.", at.Node.Name))
	}
	// What a move left there of a volume that was lost since would pass for what's in the new one
	if err := k.sweep(ctx, cl, `c.volume_id = ANY($1) AND c.node_id = $2`, unplaced, at.Node.ID); err != nil {
		return "", err
	}
	if err := k.store.place(ctx, cl.ID, unplaced, at.Node.ID, at.Node.Name); err != nil {
		return "", err
	}
	for _, v := range folders {
		v.NodeID, v.NodeName = &at.Node.ID, at.Node.Name
	}
	return at.label, nil
}

// makeFolders makes the volumes' folders on the node they're all on.
func (k *Keeper) makeFolders(ctx context.Context, cl clusters.Cluster, folders []*Volume) error {
	var lines strings.Builder
	for _, v := range folders {
		was := "new"
		if v.Made {
			was = "made"
		}
		fmt.Fprintln(&lines, v.ID, was)
	}
	name := folders[0].NodeName
	out, err := k.onNode(ctx, cl, *folders[0].NodeID, foldersScript, lines.String())
	if err != nil {
		return explain(err, "Velrod couldn't make its volume's folder on "+name)
	}
	said := remote.Sections(out)
	if id, missing := said["missing"]; missing {
		for _, v := range folders {
			if v.ID.String() == strings.TrimSpace(id) {
				return &Error{fmt.Sprintf("The folder of %s is gone from %s: %s. Velrod won't start the service on an empty one in its place. "+
					"Put the folder back, or detach the volume from the service.", v.Name, name, Folder(v.ID))}
			}
		}
	}
	if _, ready := said["ready"]; !ready {
		return &Error{fmt.Sprintf("Velrod couldn't tell whether it made its volume's folder on %s.", name)}
	}
	return nil
}

// makeClaims makes the volumes' claims, and what they're bound to, those of folders on the node whose hostname label is
// label.
func (k *Keeper) makeClaims(ctx context.Context, plane Root, list []Volume, label string) error {
	root, err := plane.Root(ctx)
	if err != nil {
		return err
	}
	script := kube.Prelude + "namespace=" + remote.Quote(list[0].Namespace) + "\n" + claimsScript
	for _, v := range list {
		call, err := v.claimCall(label)
		if err != nil {
			return err
		}
		script += call
	}
	out, err := asRoot(ctx, root, script, "")
	if err != nil {
		return explain(err, "Velrod couldn't make its volume in the cluster")
	}
	said := remote.Sections(out)
	if claim, lost := said["lost"]; lost {
		for _, v := range list {
			if v.Claim == strings.TrimSpace(claim) {
				return &Error{fmt.Sprintf("The cluster lost the disk of %s before Velrod knew which it was. Velrod won't start the service on an empty one "+
					"in its place. Detach the volume from the service, and add another.", v.Name)}
			}
		}
	}
	if claim, leaving := said["leaving"]; leaving {
		return &Error{fmt.Sprintf("Someone deleted its volume's claim, %s, which goes once nothing uses it. Its data stays. Stop the service, then deploy it again.",
			strings.TrimSpace(claim))}
	}
	return nil
}

// onNode runs the script, which has foldersPath as $folders, as root on the cluster's node.
func (k *Keeper) onNode(ctx context.Context, cl clusters.Cluster, node uuid.UUID, script, stdin string) (string, error) {
	n, err := nodeOf(cl, node)
	if err != nil {
		return "", err
	}
	root, err := k.planes.LogInTo(ctx, cl, n)
	if err != nil {
		return "", err
	}
	defer root.Close()
	return asRoot(ctx, root, "folders="+foldersPath+"\n"+script, stdin)
}

// asRoot runs the script as root through the login, and returns what it printed.
func asRoot(ctx context.Context, root *remote.RootLogin, script, stdin string) (string, error) {
	out, err := root.AsRoot(ctx, script, strings.NewReader(stdin))
	if err != nil || out.ExitCode != 0 {
		return "", remote.Err(err, out)
	}
	return string(out.Stdout), nil
}

// explain is err as an *Error that starts with failed, unless it says why already.
func explain(err error, failed string) error {
	_, refused := errors.AsType[*kube.LoginError](err)
	if _, told := errors.AsType[*Error](err); told || refused || errors.Is(err, context.Canceled) {
		return err
	}
	return &Error{failed + ": " + prose.EndSentence(err.Error())}
}

// Grow makes the volume's disk larger, where its StorageClass can, as it's used. It returns ErrNotFound, ErrDeleting, ErrNoSize
// for a folder, and an *Error saying why the cluster didn't.
func (k *Keeper) Grow(ctx context.Context, clusters ClusterGetter, id uuid.UUID, size int) (Volume, error) {
	v, err := k.store.Get(ctx, id)
	switch {
	case err != nil:
		return Volume{}, err
	case v.Deleting:
		return Volume{}, ErrDeleting
	case v.Class == "":
		return Volume{}, ErrNoSize
	case size <= v.SizeGiB || size > maxSize:
		return Volume{}, &Error{fmt.Sprintf("It has %d GiB. A disk can only grow, to %d GiB at most.", v.SizeGiB, maxSize)}
	}
	if v.Made {
		ctx, cancel := context.WithTimeout(ctx, growTimeout)
		defer cancel()
		cl, err := clusters.Get(ctx, v.ClusterID)
		if err != nil {
			return Volume{}, err
		}
		root, err := k.planes.LogIn(ctx, cl)
		if err != nil {
			return Volume{}, err
		}
		defer root.Close()
		patch := fmt.Sprintf(`{"spec":{"resources":{"requests":{"storage":"%dGi"}}}}`, size)
		if _, err := asRoot(ctx, root, kube.Prelude+"k -n "+remote.Quote(v.Namespace)+" patch pvc "+remote.Quote(v.Claim)+" --type merge -p "+remote.Quote(patch), ""); err != nil {
			return Volume{}, explain(err, "The cluster didn't make it larger")
		}
	}
	if err := k.store.grown(ctx, id, size); err != nil {
		return Volume{}, err
	}
	return k.store.Get(ctx, id)
}
