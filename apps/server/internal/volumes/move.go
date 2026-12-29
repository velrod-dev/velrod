package volumes

import (
	"bufio"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"k8s.io/client-go/kubernetes"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
)

var (
	//go:embed room.sh
	roomScript string
	//go:embed have.sh
	haveScript string
	//go:embed send.sh
	sendScript string
	//go:embed receive.sh
	receiveScript string
	//go:embed digest.sh
	digestScript string
)

const (
	// measureTimeout bounds adding up what volumes hold before they move, which reads every file's size
	measureTimeout = 10 * time.Minute
	// progressEvery is how often copying says how far it is
	progressEvery = 30 * time.Second
	// sweepTimeout bounds deleting what moves left, which the next look goes on with
	sweepTimeout = 5 * time.Minute
	// stuckAfter is how long a try at copying lasts that finishes not one file, for the next to give up: a little less than
	// the longest a deploy's try goes on
	stuckAfter = 40 * time.Minute
)

// ErrNotOnNode means none of the service's volumes is on a node's disk, so there's none to move.
var ErrNotOnNode = errors.New("none of the service's volumes is on a node's disk")

// Move is a service's volumes on one node's disk going to another's, as a release has them.
type Move struct{ Service, Release, Node uuid.UUID }

// Home is one of the volumes that's on a node's disk, where all of a service's that are on one are, or nil when none is.
func Home(list []Volume) *Volume {
	i := slices.IndexFunc(list, func(v Volume) bool { return v.NodeID != nil && !v.Deleting })
	if i < 0 {
		return nil
	}
	return &list[i]
}

// Direct has the service's volumes on a node's disk go to another node of the cluster, and returns it for the next deploy to
// move them to: nil when they're there, or when none was made, which has nothing to move. What's wrong with the node it
// reports as nodeId's. It returns ErrNotOnNode when there are none.
func Direct(ctx context.Context, tx pgx.Tx, service, cluster, node uuid.UUID, errs *validation.Errors) (*uuid.UUID, error) {
	list, err := onDisk(ctx, tx, service)
	switch {
	case err != nil:
		return nil, err
	case len(list) == 0:
		return nil, ErrNotOnNode
	case *list[0].NodeID == node:
		return nil, nil
	}
	if staying, err := stays(ctx, tx, cluster, node); err != nil {
		return nil, err
	} else if !staying {
		errs.Add("nodeId", "must be a node of the project's cluster that isn't being removed")
		return nil, nil
	}
	if slices.ContainsFunc(list, func(v Volume) bool { return v.Made }) {
		return &node, nil
	}
	_, err = tx.Exec(ctx, `UPDATE volumes SET node_id = $2 WHERE id = ANY($1)`, idsOf(list), node)
	return nil, err
}

// onDisk reads the service's volumes on a node's disk, which are all on one.
func onDisk(ctx context.Context, q reader, service uuid.UUID) ([]Volume, error) {
	return read(ctx, q, `v.service_id = $1 AND v.node_id IS NOT NULL AND NOT v.deleting`, service)
}

func idsOf(list []Volume) []uuid.UUID {
	ids := make([]uuid.UUID, len(list))
	for i, v := range list {
		ids[i] = v.ID
	}
	return ids
}

// CanMove checks that the volumes can move, before anything stops for it: that a replica that needs so much can run on the
// node, that both nodes can be reached and have what copying takes, and that there's room. An *Error says why not.
func (k *Keeper) CanMove(ctx context.Context, clients kubernetes.Interface, cl clusters.Cluster, m Move, need Need) error {
	ctx, cancel := context.WithTimeout(ctx, measureTimeout)
	defer cancel()
	list, err := onDisk(ctx, k.store.pool, m.Service)
	if err != nil || len(list) == 0 || *list[0].NodeID == m.Node {
		return err
	}
	to, err := nodeOf(cl, m.Node)
	if err != nil {
		return err
	}
	// What doesn't move has to be in reach from there, for this release and for the one a failure goes back to
	if need.disks, err = read(ctx, k.store.pool, `v.service_id = $1 AND v.storage_class IS NOT NULL AND NOT v.deleting AND `+mounted, m.Service); err != nil {
		return err
	}
	spots, err := k.spots(ctx, clients, cl, need)
	if err != nil {
		return explain(err, "Velrod couldn't read the cluster's nodes")
	}
	i := slices.IndexFunc(spots, func(s Spot) bool { return s.Node.ID == m.Node })
	if i < 0 {
		return &Error{fmt.Sprintf("Its data can't move to %s, which the cluster has no Node of now.", to.Name)}
	}
	if spots[i].Problem != "" {
		return &Error{fmt.Sprintf("Its data can't move to %s, which %s.", to.Name, spots[i].Problem)}
	}
	source, err := k.measure(ctx, cl, *list[0].NodeID, list)
	if err != nil {
		return err
	}
	target, err := k.measure(ctx, cl, m.Node, list)
	if err != nil {
		return err
	}
	var takes int64
	for _, v := range list {
		held, there := source.held[v.ID]
		if v.Made && !there {
			return &Error{fmt.Sprintf("The folder of %s is gone from %s: %s. Put it back, or detach the volume from the service.", v.Name, v.NodeName, Folder(v.ID))}
		}
		// An earlier try may have copied some of it
		takes += max(held-target.held[v.ID], 0)
	}
	if target.free-takes < target.size/10 {
		return &Error{fmt.Sprintf("%s has %s free, and its data takes %s. Velrod leaves a tenth of the disk free, as Kubernetes stops what runs on a node that has less.",
			to.Name, prose.Bytes(target.free), prose.Bytes(takes))}
	}
	return nil
}

// measured is a node's disk, and what volumes hold on it, by their IDs, those that are there.
type measured struct {
	size, free int64
	held       map[uuid.UUID]int64
}

func (k *Keeper) measure(ctx context.Context, cl clusters.Cluster, node uuid.UUID, list []Volume) (measured, error) {
	on, err := nodeOf(cl, node)
	if err != nil {
		return measured{}, err
	}
	var ids strings.Builder
	for _, v := range list {
		fmt.Fprintln(&ids, v.ID)
	}
	out, err := k.onNode(ctx, cl, node, roomScript, ids.String())
	if err != nil {
		return measured{}, explain(err, "Velrod couldn't read the disk of "+on.Name)
	}
	said := remote.Sections(out)
	if program, missing := said["missing"]; missing {
		return measured{}, &Error{fmt.Sprintf("%s has no %s, which Velrod copies volumes with. Install it there, then deploy again.", on.Name, strings.TrimSpace(program))}
	}
	m := measured{held: map[uuid.UUID]int64{}}
	if _, err := fmt.Sscan(said["disk"], &m.size, &m.free); err != nil {
		return measured{}, &Error{fmt.Sprintf("Velrod couldn't tell how much is free on %s.", on.Name)}
	}
	for line := range strings.Lines(said["held"]) {
		id, held, _ := strings.Cut(strings.TrimSpace(line), " ")
		if parsed, err := uuid.Parse(id); err == nil {
			m.held[parsed], _ = strconv.ParseInt(held, 10, 64)
		}
	}
	return m, nil
}

// Move copies the volumes to their node, and has them be there from then on. Nothing may use them meanwhile, nor until
// Ensure has made what the cluster knows them by anew, and Add gives the service none that would be left behind. It goes on
// from where an earlier try of the same release stopped, and until it's done, they are where they were. An *Error says why it
// couldn't.
func (k *Keeper) Move(ctx context.Context, cl clusters.Cluster, m Move, log func(string)) error {
	list, err := onDisk(ctx, k.store.pool, m.Service)
	if err != nil || len(list) == 0 || *list[0].NodeID == m.Node {
		return err
	}
	ids := idsOf(list)
	// What an earlier release left there isn't part of this copy
	if err := k.sweep(ctx, cl, `c.volume_id = ANY($1) AND c.node_id = $2 AND c.release_id <> $3`, ids, m.Node, m.Release); err != nil {
		return err
	}
	if err := k.store.copying(ctx, m, ids); err != nil {
		return err
	}
	from, err := k.side(ctx, cl, *list[0].NodeID)
	if err != nil {
		return err
	}
	defer from.root.Close()
	to, err := k.side(ctx, cl, m.Node)
	if err != nil {
		return err
	}
	defer to.root.Close()
	for _, v := range list {
		if !v.Made {
			continue
		}
		if err := k.copy(ctx, from, to, m, v, log); err != nil {
			return explain(err, fmt.Sprintf("Velrod couldn't copy %s from %s to %s", v.Name, from.name, to.name))
		}
	}
	if err := k.store.moved(ctx, cl.ID, m, *list[0].NodeID, ids, to.name); err != nil {
		return err
	}
	log(fmt.Sprintf("Its data is on %s now.", to.name))
	return nil
}

// side is a node volumes are copied from or to, logged in to as root.
type side struct {
	name string
	root *remote.RootLogin
}

func (k *Keeper) side(ctx context.Context, cl clusters.Cluster, node uuid.UUID) (side, error) {
	n, err := nodeOf(cl, node)
	if err != nil {
		return side{}, err
	}
	root, err := k.planes.LogInTo(ctx, cl, n)
	return side{name: n.Name, root: root}, err
}

func nodeOf(cl clusters.Cluster, id uuid.UUID) (nodes.Node, error) {
	i := slices.IndexFunc(cl.Nodes, func(n nodes.Node) bool { return n.ID == id })
	if i < 0 {
		return nodes.Node{}, errors.New("the node isn't in the cluster any more")
	}
	return cl.Nodes[i], nil
}

// run runs the script for the volume there, writing what it prints to stdout.
func (s side) run(ctx context.Context, script string, id uuid.UUID, stdin io.Reader, stdout io.Writer) error {
	out, err := s.root.StreamAsRoot(ctx, "folders="+foldersPath+"\nid="+id.String()+"\n"+script, stdin, stdout)
	if err != nil || out.ExitCode == 0 {
		return err
	}
	// tar says what went wrong first, and then that something did
	first, _, _ := strings.Cut(strings.TrimSpace(string(out.Stderr)), "\n")
	if first == "" {
		return fmt.Errorf("exit status %d", out.ExitCode)
	}
	return errors.New(first)
}

// copy copies what the volume's folder on to lacks from the one on from, then makes sure that they're the same.
func (k *Keeper) copy(ctx context.Context, from, to side, m Move, v Volume, log func(string)) error {
	have, haveTo := io.Pipe()
	files, filesTo := io.Pipe()
	err := jobs.Together(ctx, func(ctx context.Context) error {
		err := to.run(ctx, haveScript, v.ID, nil, haveTo)
		haveTo.CloseWithError(err)
		return err
	}, func(ctx context.Context) error {
		defer have.Close()
		err := from.run(ctx, sendScript, v.ID, have, filesTo)
		filesTo.CloseWithError(err)
		return err
	}, func(ctx context.Context) error {
		// What's still being sent has nowhere to go once this is over
		defer files.Close()
		sent := bufio.NewReaderSize(files, 1<<20)
		line, err := sent.ReadString('\n')
		if err != nil {
			return err
		}
		left, err := strconv.ParseInt(strings.TrimSpace(line), 10, 64)
		if err == nil {
			err = k.store.tried(ctx, m, v, left, k.now())
		}
		if err != nil {
			return err
		}
		log(fmt.Sprintf("Copying %s from %s to %s, with %s to go.", v.Name, from.name, to.name, prose.Bytes(left)))
		return to.run(ctx, receiveScript, v.ID, &progress{Reader: sent, total: left, said: k.now(), now: k.now, log: log}, io.Discard)
	})
	if err != nil {
		return err
	}
	var there, here strings.Builder
	if err := jobs.Together(ctx,
		func(ctx context.Context) error { return from.run(ctx, digestScript, v.ID, nil, &there) },
		func(ctx context.Context) error { return to.run(ctx, digestScript, v.ID, nil, &here) },
	); err != nil {
		return err
	}
	if there.String() != here.String() {
		return &Error{fmt.Sprintf("What reached %s isn't all that %s holds, so it stays on %s. Deploy again to try once more.", to.name, v.Name, from.name)}
	}
	return nil
}

// progress says now and then how much of total came through it.
type progress struct {
	io.Reader
	total, done int64
	said        time.Time
	now         func() time.Time
	log         func(string)
}

func (p *progress) Read(b []byte) (int, error) {
	n, err := p.Reader.Read(b)
	p.done += int64(n)
	if now := p.now(); now.Sub(p.said) >= progressEvery {
		p.said = now
		p.log(fmt.Sprintf("Copied %s of %s.", prose.Bytes(min(p.done, p.total)), prose.Bytes(p.total)))
	}
	return n, err
}

// copying records that the release copies the volumes to its node, so what it leaves there goes, however it ends.
func (s *Store) copying(ctx context.Context, m Move, ids []uuid.UUID) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO volume_copies (volume_id, node_id, release_id) SELECT unnest($1::uuid[]), $2, $3
		ON CONFLICT (volume_id, node_id) DO NOTHING`, ids, m.Node, m.Release)
	return err
}

// tried records how many bytes a try at copying the volume begins with left. It's an *Error when the last had time enough,
// and finished no file.
func (s *Store) tried(ctx context.Context, m Move, v Volume, left int64, now time.Time) error {
	var stuck bool
	if err := s.pool.QueryRow(ctx, `UPDATE volume_copies n SET bytes_left = $3, tried_at = $4 FROM volume_copies o
		WHERE n.volume_id = $1 AND n.node_id = $2 AND o.volume_id = n.volume_id AND o.node_id = n.node_id
		RETURNING coalesce(o.bytes_left = $3 AND o.tried_at <= $5, false)`, v.ID, m.Node, left, now, now.Add(-stuckAfter)).Scan(&stuck); err != nil {
		return err
	}
	if stuck && left > 0 {
		return &Error{fmt.Sprintf("Copying %s got no further in %d minutes: a file in it is too large for how fast the copy goes. "+
			"A faster connection between Velrod and the nodes helps.", v.Name, int(stuckAfter.Minutes()))}
	}
	return nil
}

// moved records that those of the volumes that are the service's still are on the release's node, named name, in place of from,
// where a copy is left to delete.
func (s *Store) moved(ctx context.Context, cluster uuid.UUID, m Move, from uuid.UUID, ids []uuid.UUID, name string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := mustStay(ctx, tx, cluster, m.Node, name); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `SELECT 1 FROM services WHERE id = $1 FOR UPDATE`, m.Service); err != nil {
			return err
		}
		// One that's being deleted since goes from where it was, and one the service gave back stays there, as another may write
		// to it by now. Their copies go
		rows, _ := tx.Query(ctx, `UPDATE volumes SET node_id = $2 WHERE id = ANY($1) AND service_id = $3 AND NOT deleting RETURNING id`, ids, m.Node, m.Service)
		there, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `WITH arrived AS (DELETE FROM volume_copies WHERE volume_id = ANY($1) AND node_id = $2)
			INSERT INTO volume_copies (volume_id, node_id, release_id) SELECT unnest($1::uuid[]), $3, $4
			ON CONFLICT (volume_id, node_id) DO UPDATE SET release_id = EXCLUDED.release_id`, there, m.Node, from, m.Release); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE service_settings SET moved_at = now(), move_to = CASE WHEN move_to <> $2 THEN move_to END WHERE service_id = $1`, m.Service, m.Node)
		return err
	})
}

// leaving is the name of the node that a release on its way moves the service's volumes to from home, the node they're on, empty
// when none does. With the service's row locked, none begins to until that's let go.
func leaving(ctx context.Context, tx pgx.Tx, service, home uuid.UUID) (to string, err error) {
	err = tx.QueryRow(ctx, `SELECT n.name FROM releases r JOIN nodes n ON n.id = r.move_to
		WHERE r.service_id = $1 AND r.status = 'deploying' AND r.move_to <> $2`, service, home).Scan(&to)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return to, err
}

// Sweep deletes what moving volumes left on the cluster's nodes: where they were, or a copy that was never finished. What a
// release on its way still copies stays.
func (k *Keeper) Sweep(ctx context.Context, cl clusters.Cluster) error {
	ctx, cancel := context.WithTimeout(ctx, sweepTimeout)
	defer cancel()
	return k.sweep(ctx, cl, `n.cluster_id = $1`, cl.ID)
}

// leftover is SQL that's true of volume copy c when no release on its way copies it, and its volume isn't there now.
const leftover = `NOT EXISTS (SELECT 1 FROM releases r WHERE r.id = c.release_id AND r.status IN ('queued', 'deploying'))
	AND NOT EXISTS (SELECT 1 FROM volumes v WHERE v.id = c.volume_id AND v.node_id = c.node_id)`

// sweep is Sweep of the copies c on nodes n that the condition picks. An *Error says which it couldn't, and why.
func (k *Keeper) sweep(ctx context.Context, cl clusters.Cluster, where string, args ...any) error {
	type one struct{ Volume, Node uuid.UUID }
	rows, _ := k.store.pool.Query(ctx, `SELECT c.volume_id, c.node_id FROM volume_copies c JOIN nodes n ON n.id = c.node_id WHERE `+where+` AND `+leftover, args...)
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[one])
	for _, c := range list {
		// Its row stays locked until the folder is gone, so nothing copies the volume there meanwhile
		err = errors.Join(err, pgx.BeginFunc(ctx, k.store.pool, func(tx pgx.Tx) error {
			var node string
			err := tx.QueryRow(ctx, `SELECT (SELECT name FROM nodes WHERE id = c.node_id) FROM volume_copies c
				WHERE c.volume_id = $1 AND c.node_id = $2 AND `+leftover+` FOR UPDATE OF c`, c.Volume, c.Node).Scan(&node)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			if _, err := k.onNode(ctx, cl, c.Node, "id="+c.Volume.String()+"\n"+dropScript, ""); err != nil {
				return explain(err, "Velrod couldn't delete the copy of a volume that a move left on "+node)
			}
			_, err = tx.Exec(ctx, `DELETE FROM volume_copies WHERE volume_id = $1 AND node_id = $2`, c.Volume, c.Node)
			return err
		}))
	}
	return err
}
