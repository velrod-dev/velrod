package volumes

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/kube"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
)

var (
	//go:embed disks.sh
	disksScript string
	//go:embed stats.sh
	statsScript string
	//go:embed usage.sh
	usageScript string
)

// lookTimeout bounds reading what volumes hold
const lookTimeout = 5 * time.Minute

// Look reads what each of the cluster's volumes holds, and remembers the disks StorageClasses made. What it can't read keeps
// what it last read.
func (k *Keeper) Look(ctx context.Context, cl clusters.Cluster) error {
	return k.look(ctx, cl, `e.cluster_id = $1`, cl.ID)
}

// LookAt is Look at only the volumes with the IDs, all of the cluster's.
func (k *Keeper) LookAt(ctx context.Context, cl clusters.Cluster, ids []uuid.UUID) error {
	return k.look(ctx, cl, `v.id = ANY($1)`, ids)
}

func (k *Keeper) look(ctx context.Context, cl clusters.Cluster, where string, arg any) error {
	ctx, cancel := context.WithTimeout(ctx, lookTimeout)
	defer cancel()
	list, err := read(ctx, k.store.pool, where+` AND v.made_at IS NOT NULL AND NOT v.deleting`, arg)
	if err != nil {
		return err
	}
	folders := map[uuid.UUID][]Volume{}
	var disks []Volume
	for _, v := range list {
		if v.NodeID != nil {
			folders[*v.NodeID] = append(folders[*v.NodeID], v)
		} else {
			disks = append(disks, v)
		}
	}
	// All at once, so a server that's down holds up none of the others
	var each jobs.Group
	errs := make(chan error, len(folders)+1)
	for node, held := range folders {
		each.Go(func() { errs <- k.lookAt(ctx, cl, node, held) })
	}
	if len(disks) > 0 {
		each.Go(func() { errs <- k.lookAtDisks(ctx, cl, disks) })
	}
	err = each.Wait()
	close(errs)
	for one := range errs {
		err = errors.Join(err, one)
	}
	return err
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

// Keep has the disks StorageClasses made for the volumes outlive their claims, and remembers what they are, for Velrod to write
// them again should the cluster lose them. It reports whether it has them all: a class may make one only as a node is found
// for the replica that mounts it.
func (k *Keeper) Keep(ctx context.Context, root Root, ids []uuid.UUID) (bool, error) {
	unknown, err := read(ctx, k.store.pool, `v.id = ANY($1) AND v.storage_class IS NOT NULL AND v.disk IS NULL`, ids)
	if err != nil || len(unknown) == 0 {
		return err == nil, err
	}
	login, err := root.Root(ctx)
	if err != nil {
		return false, err
	}
	// Each on its own, so what's kept stays known when time runs out, and the next try goes on from there
	kept := 0
	for _, v := range unknown {
		_, one, err := k.keep(ctx, login, []Volume{v}, "")
		if err != nil && kept == 0 {
			return false, err
		}
		if err != nil {
			return false, nil
		}
		kept += one
	}
	return kept == len(unknown), nil
}

// keep is Keep through the login, with what the script more, run after, prints too. It returns how many it has.
func (k *Keeper) keep(ctx context.Context, root *remote.RootLogin, disks []Volume, more string) (said map[string]string, kept int, err error) {
	ids := make([]string, len(disks))
	for i, v := range disks {
		ids[i] = v.ID.String()
	}
	out, err := asRoot(ctx, root, kube.Prelude+"ids="+strings.Join(ids, ",")+"\n"+disksScript+more, "")
	if err != nil {
		return nil, 0, err
	}
	said = remote.Sections(out)
	for _, v := range disks {
		raw, there := said["disk "+v.ID.String()]
		if !there {
			continue
		}
		disk, diskErr := diskOf([]byte(raw))
		if diskErr == nil {
			diskErr = k.store.cameAs(ctx, v.ID, disk)
		}
		if diskErr == nil {
			kept++
		}
		err = errors.Join(err, diskErr)
	}
	return said, kept, err
}

// lookAtDisks reads what the disks StorageClasses made hold, as their Pods' kubelets see them, and keeps them.
func (k *Keeper) lookAtDisks(ctx context.Context, cl clusters.Cluster, disks []Volume) error {
	root, err := k.planes.LogIn(ctx, cl)
	if err != nil {
		return err
	}
	defer root.Close()
	said, _, err := k.keep(ctx, root, disks, statsScript)
	for name, stats := range said {
		if !strings.HasPrefix(name, "node ") {
			continue
		}
		// A kubelet that didn't answer said nothing
		var s summary
		if json.Unmarshal([]byte(stats), &s) != nil {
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

// diskOf is a PersistentVolume a StorageClass made, as Velrod writes it again: bound to its claim by name, without what's of
// that one time in one cluster.
func diskOf(raw []byte) (*corev1.PersistentVolume, error) {
	var pv corev1.PersistentVolume
	if err := json.Unmarshal(raw, &pv); err != nil {
		return nil, fmt.Errorf("read a volume's PersistentVolume: %w", err)
	}
	again := &corev1.PersistentVolume{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "PersistentVolume"},
		ObjectMeta: metav1.ObjectMeta{Name: pv.Name, Labels: pv.Labels, Annotations: pv.Annotations}, Spec: pv.Spec}
	if ref := again.Spec.ClaimRef; ref != nil {
		again.Spec.ClaimRef = &corev1.ObjectReference{APIVersion: "v1", Kind: "PersistentVolumeClaim", Namespace: ref.Namespace, Name: ref.Name}
	}
	return again, nil
}

// lookEvery is how often Velrod reads what volumes hold
const lookEvery = 10 * time.Minute

// LookArgs is the periodic job that reads what every cluster's volumes hold, and deletes what moving them left behind.
type LookArgs struct{}

func (LookArgs) Kind() string { return "look_at_volumes" }

// InsertOpts tries once, since the next comes soon, and has no two wait at once.
func (LookArgs) InsertOpts() river.InsertOpts { return river.InsertOpts{MaxAttempts: 1} }

// Periodic reads what volumes hold every few minutes, and when the worker starts.
func Periodic() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(lookEvery), func() (river.JobArgs, *river.InsertOpts) { return LookArgs{}, nil },
		&river.PeriodicJobOpts{ID: LookArgs{}.Kind(), RunOnStart: true})
}

// ClusterLister lists the clusters Velrod knows, as *clusters.Store does.
type ClusterLister interface {
	List(ctx context.Context) ([]clusters.Cluster, error)
}

// LookWorker reads what volumes hold, and deletes what moving them left behind.
type LookWorker struct {
	river.WorkerDefaults[LookArgs]
	keeper   *Keeper
	clusters ClusterLister
}

// NewLookWorker returns a LookWorker that reads as k does.
func NewLookWorker(k *Keeper, clusters ClusterLister) *LookWorker {
	return &LookWorker{keeper: k, clusters: clusters}
}

func (w *LookWorker) Timeout(*river.Job[LookArgs]) time.Duration {
	return lookTimeout + sweepTimeout + time.Minute
}

func (w *LookWorker) Work(ctx context.Context, _ *river.Job[LookArgs]) (err error) {
	defer jobs.Recover(&err)
	list, err := w.clusters.List(ctx)
	if err != nil {
		return err
	}
	var each jobs.Group
	for _, cl := range list {
		if !cl.SetUp || cl.Deleting {
			continue
		}
		each.Go(func() {
			if err := w.keeper.Look(ctx, cl); err != nil {
				slog.Debug("couldn't read what a cluster's volumes hold", "cluster", cl.Name, "err", err)
			}
			if err := w.keeper.Sweep(ctx, cl); err != nil {
				slog.Warn("couldn't delete what moving volumes left on a cluster's nodes", "cluster", cl.Name, "err", err)
			}
		})
	}
	return each.Wait()
}
