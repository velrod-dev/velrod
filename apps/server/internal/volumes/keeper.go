package volumes

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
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
	//go:embed disks.sh
	disksScript string
	//go:embed usage.sh
	usageScript string
	//go:embed remove.sh
	removeScript string
	//go:embed drop.sh
	dropScript string
)

const (
	// ensureTimeout bounds making a service's volumes, logging in to their node included
	ensureTimeout = 2 * time.Minute
	// removeTimeout bounds deleting a volume, whose claim the script waits a minute for, and whose folder may be large
	removeTimeout = 15 * time.Minute
	// lookTimeout bounds reading what a cluster's volumes hold
	lookTimeout = 5 * time.Minute
	// growTimeout and optionsTimeout bound what someone waits for
	growTimeout    = 30 * time.Second
	optionsTimeout = 30 * time.Second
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
		i := slices.IndexFunc(list, func(s Spot) bool { return s.Node.ID == *v.NodeID })
		if i < 0 {
			return "", &Error{fmt.Sprintf("Its volume %s is on %s, which the cluster has no Node of now.", v.Name, v.NodeName)}
		}
		at = &list[i]
	}
	// The replica that runs now would stop, and none start in its place
	if at != nil && at.away != "" {
		return "", &Error{fmt.Sprintf("%s, which holds its data, %s.", at.Node.Name, at.away)}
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
	if err := k.store.place(ctx, cl.ID, unplaced, at.Node.ID, at.Node.Name); err != nil {
		return "", err
	}
	for _, v := range folders {
		v.NodeID, v.NodeName = &at.Node.ID, at.Node.Name
	}
	return at.label, nil
}

// spots are the cluster's nodes, as somewhere for a service that needs so much.
func (k *Keeper) spots(ctx context.Context, clients kubernetes.Interface, cl clusters.Cluster, need Need) ([]Spot, error) {
	have, err := clients.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	pods, err := clients.CoreV1().Pods(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	health, err := k.health(ctx, cl.ID)
	if err != nil {
		return nil, err
	}
	return spots(cl, have.Items, pods.Items, health, need), nil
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
					"Put the folder back, or take the volume off the service.", v.Name, name, Folder(v.ID))}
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
	if claim, leaving := remote.Sections(out)["leaving"]; leaving {
		return &Error{fmt.Sprintf("Someone deleted its volume's claim, %s, which goes once nothing uses it. Its data stays. Stop the service, then deploy it again.",
			strings.TrimSpace(claim))}
	}
	return nil
}

// onNode runs the script, which has Folders as $folders, as root on the cluster's node.
func (k *Keeper) onNode(ctx context.Context, cl clusters.Cluster, node uuid.UUID, script, stdin string) (string, error) {
	i := slices.IndexFunc(cl.Nodes, func(n nodes.Node) bool { return n.ID == node })
	if i < 0 {
		return "", errors.New("the node isn't in the cluster any more")
	}
	root, err := k.planes.LogInTo(ctx, cl, cl.Nodes[i])
	if err != nil {
		return "", err
	}
	defer root.Close()
	return asRoot(ctx, root, "folders="+Folders+"\n"+script, stdin)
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
	if _, ok := errors.AsType[*kube.LoginError](err); ok || errors.Is(err, context.Canceled) {
		return err
	}
	return &Error{failed + ": " + prose.EndSentence(err.Error())}
}

// Remove deletes the volume from its cluster, with everything in it. It returns an *Error saying why it couldn't.
func (k *Keeper) Remove(ctx context.Context, cl clusters.Cluster, v Volume) error {
	ctx, cancel := context.WithTimeout(ctx, removeTimeout)
	defer cancel()
	if err := k.unclaim(ctx, cl, v); err != nil {
		return err
	}
	if v.NodeID == nil {
		return nil
	}
	if _, err := k.onNode(ctx, cl, *v.NodeID, "id="+v.ID.String()+"\n"+dropScript, ""); err != nil {
		return explain(err, "Velrod couldn't delete its folder on "+v.NodeName)
	}
	return nil
}

// unclaim deletes the volume's claim, and what it's bound to, which a disk of a StorageClass goes with.
func (k *Keeper) unclaim(ctx context.Context, cl clusters.Cluster, v Volume) error {
	root, err := k.planes.LogIn(ctx, cl)
	if err != nil {
		return err
	}
	defer root.Close()
	script := kube.Prelude + "id=" + v.ID.String() + "\nnamespace=" + remote.Quote(v.Namespace) + "\nclaim=" + remote.Quote(v.Claim) + "\n" + removeScript
	if _, err := asRoot(ctx, root, script, ""); err != nil {
		return explain(err, "Velrod couldn't delete its claim in the cluster")
	}
	return nil
}

// RemoveOf deletes every volume of the environment from its cluster, with everything in them, once its namespace is gone. An
// *Error says which it couldn't, and why.
func (k *Keeper) RemoveOf(ctx context.Context, cl clusters.Cluster, environment uuid.UUID) error {
	list, err := read(ctx, k.store.pool, `v.environment_id = $1 AND v.made_at IS NOT NULL`, environment)
	if err != nil {
		return err
	}
	for _, v := range list {
		if err := k.Remove(ctx, cl, v); err != nil {
			return &Error{fmt.Sprintf("Velrod couldn't delete the volume %s: %s", v.Name, prose.EndSentence(err.Error()))}
		}
		if err := forget(ctx, k.store.pool, v); err != nil {
			return err
		}
	}
	return nil
}

// Undone deletes from the cluster the volumes that were deleted since then, which rolling its upgrade back brought back
// there, without what was in them. Those made since are written again as their services are.
func (k *Keeper) Undone(ctx context.Context, cl clusters.Cluster, since time.Time) error {
	gone, err := k.store.removedSince(ctx, cl.ID, since)
	if err != nil {
		return err
	}
	for _, v := range gone {
		err = errors.Join(err, k.unclaim(ctx, cl, v))
	}
	return err
}

// Look reads what each of the cluster's volumes holds, and remembers the disks StorageClasses made. What it can't read keeps
// what it last read.
func (k *Keeper) Look(ctx context.Context, cl clusters.Cluster) error {
	ctx, cancel := context.WithTimeout(ctx, lookTimeout)
	defer cancel()
	onNodes, err := OnNodes(ctx, k.store.pool, cl.ID)
	if err != nil {
		return err
	}
	for node, list := range onNodes {
		err = errors.Join(err, k.lookAt(ctx, cl, node, list))
	}
	disks, readErr := read(ctx, k.store.pool, `e.cluster_id = $1 AND v.storage_class IS NOT NULL AND v.made_at IS NOT NULL AND NOT v.deleting`, cl.ID)
	if readErr != nil || len(disks) == 0 {
		return errors.Join(err, readErr)
	}
	return errors.Join(err, k.lookAtDisks(ctx, cl, disks))
}

// lookAt reads what the volumes' folders on the node hold.
func (k *Keeper) lookAt(ctx context.Context, cl clusters.Cluster, node uuid.UUID, list []Volume) error {
	var ids strings.Builder
	for _, v := range list {
		fmt.Fprintln(&ids, v.ID)
	}
	out, err := k.onNode(ctx, cl, node, usageScript, ids.String())
	if err != nil {
		return err
	}
	for line := range strings.Lines(out) {
		id, held, _ := strings.Cut(strings.TrimSpace(line), " ")
		used, numErr := strconv.ParseInt(held, 10, 64)
		if i := slices.IndexFunc(list, func(v Volume) bool { return v.ID.String() == id }); i >= 0 && numErr == nil {
			err = errors.Join(err, k.store.holds(ctx, list[i].ID, used, nil, k.now()))
		}
	}
	return err
}

// summary is the part of a kubelet's Summary API that says what its Pods' volumes hold.
type summary struct {
	Pods []struct {
		Volumes []struct {
			Claim *struct {
				Name      string `json:"name"`
				Namespace string `json:"namespace"`
			} `json:"pvcRef"`
			Used     *int64 `json:"usedBytes"`
			Capacity *int64 `json:"capacityBytes"`
		} `json:"volume"`
	} `json:"pods"`
}

// lookAtDisks reads what the disks StorageClasses made hold, as their Pods' kubelets see them, and what each is, for Velrod to
// write it again should the cluster lose it.
func (k *Keeper) lookAtDisks(ctx context.Context, cl clusters.Cluster, disks []Volume) error {
	root, err := k.planes.LogIn(ctx, cl)
	if err != nil {
		return err
	}
	defer root.Close()
	out, err := asRoot(ctx, root, kube.Prelude+disksScript, "")
	if err != nil {
		return err
	}
	said := remote.Sections(out)
	for _, name := range slices.Sorted(maps.Keys(said)) {
		if id, ok := strings.CutPrefix(name, "disk "); ok {
			if i := slices.IndexFunc(disks, func(v Volume) bool { return v.ID.String() == id }); i >= 0 {
				disk, diskErr := diskOf([]byte(said[name]))
				if diskErr == nil {
					diskErr = k.store.cameAs(ctx, disks[i].ID, disk)
				}
				err = errors.Join(err, diskErr)
			}
			continue
		}
		// A kubelet that didn't answer said nothing
		var s summary
		if json.Unmarshal([]byte(said[name]), &s) != nil {
			continue
		}
		for _, p := range s.Pods {
			for _, held := range p.Volumes {
				if held.Claim == nil || held.Used == nil {
					continue
				}
				if i := slices.IndexFunc(disks, func(v Volume) bool { return v.Namespace == held.Claim.Namespace && v.Claim == held.Claim.Name }); i >= 0 {
					err = errors.Join(err, k.store.holds(ctx, disks[i].ID, *held.Used, held.Capacity, k.now()))
				}
			}
		}
	}
	return err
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

// Class is one of a cluster's StorageClasses.
type Class struct {
	Name string
	// Default is whether the cluster gives its disks to claims that name none, and Grows whether they can grow
	Default, Grows bool
}

// Options are where volumes could go in a cluster.
type Options struct {
	Spots   []Spot
	Classes []Class
}

// Options reads where volumes could go in the cluster now. An *Error, or a *kube.LoginError, says why it couldn't.
func (k *Keeper) Options(ctx context.Context, cl clusters.Cluster) (Options, error) {
	ctx, cancel := context.WithTimeout(ctx, optionsTimeout)
	defer cancel()
	conn, err := k.planes.Connect(ctx, cl, kube.Deployer)
	if err != nil {
		return Options{}, explain(err, "Velrod couldn't read the cluster")
	}
	defer conn.Close()
	var o Options
	if o.Spots, err = k.spots(ctx, conn.Clients, cl, Need{}); err != nil {
		return Options{}, explain(err, "Velrod couldn't read the cluster's nodes")
	}
	classes, err := conn.Clients.StorageV1().StorageClasses().List(ctx, metav1.ListOptions{})
	if err != nil {
		return Options{}, explain(err, "Velrod couldn't read the cluster's storage classes")
	}
	for _, c := range classes.Items {
		o.Classes = append(o.Classes, Class{Name: c.Name, Default: c.Annotations["storageclass.kubernetes.io/is-default-class"] == "true",
			Grows: c.AllowVolumeExpansion != nil && *c.AllowVolumeExpansion})
	}
	slices.SortFunc(o.Classes, func(a, b Class) int { return cmp.Compare(a.Name, b.Name) })
	return o, nil
}

// diskOf is a PersistentVolume a StorageClass made, as Velrod writes it again: bound to its claim by name, without what's of
// that one time in one cluster.
func diskOf(raw []byte) (json.RawMessage, error) {
	var pv corev1.PersistentVolume
	if err := json.Unmarshal(raw, &pv); err != nil {
		return nil, fmt.Errorf("read a volume's PersistentVolume: %w", err)
	}
	again := corev1.PersistentVolume{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "PersistentVolume"},
		ObjectMeta: metav1.ObjectMeta{Name: pv.Name, Labels: pv.Labels, Annotations: pv.Annotations}, Spec: pv.Spec}
	if ref := again.Spec.ClaimRef; ref != nil {
		again.Spec.ClaimRef = &corev1.ObjectReference{APIVersion: "v1", Kind: "PersistentVolumeClaim", Namespace: ref.Namespace, Name: ref.Name}
	}
	return json.Marshal(again)
}
