package setup

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
)

// Certificates says when the certificates kubeadm made for clusters' control planes expire, and renews them. They last a
// year unless kubeadm's config says otherwise, and once they expire, nothing reaches the API server any more. An upgrade
// renews them too. The kubelets renew their own.
type Certificates struct {
	store *Store
}

// NewCertificates returns Certificates that record runs in store.
func NewCertificates(store *Store) *Certificates { return &Certificates{store: store} }

// ClusterCertificates are the certificates of a cluster's control plane, as Velrod last read them.
type ClusterCertificates struct {
	CertificateReading
	// ReadAt is when Velrod last read them, zero if it never has, and Problem why its last try failed, empty when it didn't
	ReadAt  time.Time
	Problem string
	// Run is the latest run that renewed them, nil before the first
	Run *Run
}

// CertificateReading is what kubeadm says of a control plane's certificates.
type CertificateReading struct {
	Certificates []Certificate
	// Authorities sign the certificates, and last ten years. kubeadm doesn't renew them
	Authorities []Certificate
}

// Certificate is one certificate on a control plane.
type Certificate struct {
	// Name is kubeadm's, like apiserver, or the kubeconfig it's in, like admin.conf
	Name      string    `json:"name"`
	ExpiresAt time.Time `json:"expiresAt"`
	// External is whether its authority's key is kept elsewhere, so kubeadm can't renew it
	External bool `json:"external,omitempty"`
}

// byRenewal parts the certificates into those kubeadm can renew and those it can't.
func (r CertificateReading) byRenewal() (renewable, external []Certificate) {
	for _, c := range r.Certificates {
		if c.External {
			external = append(external, c)
		} else {
			renewable = append(renewable, c)
		}
	}
	return renewable, external
}

// firstExpiry writes the day the first of the certificates expires as a log does, like 7 December 2027.
func firstExpiry(list []Certificate) string {
	first := slices.MinFunc(list, func(a, b Certificate) int { return a.ExpiresAt.Compare(b.ExpiresAt) })
	return first.ExpiresAt.UTC().Format("2 January 2006")
}

// ErrNoneRenewable means every certificate of the cluster is signed by an authority whose key is kept elsewhere.
var ErrNoneRenewable = errors.New("the keys that sign the cluster's certificates are kept elsewhere")

// Get returns the cluster's certificates, or ErrClusterNotFound.
func (c *Certificates) Get(ctx context.Context, clusterID uuid.UUID) (ClusterCertificates, error) {
	var out ClusterCertificates
	var readAt *time.Time
	err := c.store.pool.QueryRow(ctx, `SELECT r.read_at, coalesce(r.problem, ''), coalesce(r.certificates, '[]'), coalesce(r.authorities, '[]')
		FROM clusters c LEFT JOIN cluster_certificates r ON r.cluster_id = c.id WHERE c.id = $1`, clusterID).
		Scan(&readAt, &out.Problem, &out.Certificates, &out.Authorities)
	if errors.Is(err, pgx.ErrNoRows) {
		return ClusterCertificates{}, ErrClusterNotFound
	}
	if err != nil {
		return ClusterCertificates{}, err
	}
	out.ReadAt = deref(readAt)
	if run, err := c.store.latest(ctx, clusterID, "certificates"); err == nil {
		out.Run = &run
	} else if !errors.Is(err, ErrNoRun) {
		return ClusterCertificates{}, err
	}
	return out, nil
}

// FirstExpiry is when the first of each cluster's certificates and authorities expires, for those Velrod has read.
func (c *Certificates) FirstExpiry(ctx context.Context, clusterIDs []uuid.UUID) (map[uuid.UUID]time.Time, error) {
	rows, _ := c.store.pool.Query(ctx, `SELECT cluster_id, min((e->>'expiresAt')::timestamptz)
		FROM cluster_certificates, jsonb_array_elements(certificates || authorities) e WHERE cluster_id = ANY ($1) GROUP BY cluster_id`, clusterIDs)
	first := map[uuid.UUID]time.Time{}
	var id uuid.UUID
	var at time.Time
	_, err := pgx.ForEachRow(rows, []any{&id, &at}, func() error {
		first[id] = at
		return nil
	})
	return first, err
}

// Renew queues a run that renews the cluster's certificates, however long they have left. It returns ErrClusterNotFound
// for an unknown cluster, ErrClusterNotSetUp for one that isn't set up, ErrNoneRenewable when kubeadm can't renew any,
// and scope's busy errors while anything of the cluster's waits or runs, or a service on it is being deployed.
func (c *Certificates) Renew(ctx context.Context, clusterID uuid.UUID) error {
	return pgx.BeginFunc(ctx, c.store.pool, func(tx pgx.Tx) error {
		_, busy, err := scope.LockCluster(ctx, tx, clusterID)
		if err != nil {
			return err
		}
		if err := cmp.Or(busy.Err(), scope.Deploying(ctx, tx, clusterID)); err != nil {
			return err
		}
		var setUp bool
		var read CertificateReading
		if err := tx.QueryRow(ctx, `SELECT `+nodes.ClusterSetUp("$1")+`, coalesce((SELECT certificates FROM cluster_certificates WHERE cluster_id = $1), '[]')`,
			clusterID).Scan(&setUp, &read.Certificates); err != nil {
			return err
		}
		if !setUp {
			return ErrClusterNotSetUp
		}
		// Before Velrod has read them, the run finds out
		if renewable, external := read.byRenewal(); len(renewable) == 0 && len(external) > 0 {
			return ErrNoneRenewable
		}
		runID, err := insertRun(ctx, tx, clusterID, "certificates")
		if err != nil {
			return err
		}
		if err := insertStages(ctx, tx, runID, clusterID, renewalStages); err != nil {
			return err
		}
		_, err = c.store.jobs.InsertTx(ctx, tx, RenewalArgs{RunID: runID}, nil)
		return err
	})
}

// now is the time by the database's clock, which every reading is recorded by.
func (s *Store) now(ctx context.Context) (now time.Time, err error) {
	err = s.pool.QueryRow(ctx, `SELECT now()`).Scan(&now)
	return now, err
}

// recordCertificates records what a try to read the cluster's certificates found, or when it failed, the problem, keeping
// what the one before found. The try began at the time at, as now gives it; one that began before the one recorded says
// nothing new.
func (s *Store) recordCertificates(ctx context.Context, clusterID uuid.UUID, at time.Time, r CertificateReading, problem string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO cluster_certificates AS r (cluster_id, tried_at, read_at, problem, certificates, authorities)
		SELECT id, $2, CASE WHEN $3 = '' THEN $2::timestamptz END, NULLIF($3, ''), $4, $5 FROM clusters WHERE id = $1
		ON CONFLICT (cluster_id) DO UPDATE SET tried_at = EXCLUDED.tried_at, problem = EXCLUDED.problem, read_at = coalesce(EXCLUDED.read_at, r.read_at),
			certificates = CASE WHEN EXCLUDED.problem IS NULL THEN EXCLUDED.certificates ELSE r.certificates END,
			authorities = CASE WHEN EXCLUDED.problem IS NULL THEN EXCLUDED.authorities ELSE r.authorities END
		WHERE r.tried_at <= EXCLUDED.tried_at`, clusterID, at, problem, orEmpty(r.Certificates), orEmpty(r.Authorities))
	return err
}

func orEmpty(list []Certificate) []Certificate { return append([]Certificate{}, list...) }

// certificatesRead lists a control plane's certificates. kubeadm goes by its own config in the cluster, or while the API
// server doesn't answer, by its defaults (kubernetes.io/docs/tasks/administer-cluster/kubeadm/kubeadm-certs, checked
// 2026-12-25).
const certificatesRead = "kubeadm certs check-expiration -o json"

// readCertificates reads the certificates on the node, a control plane.
func (n *node) readCertificates(ctx context.Context) (CertificateReading, error) {
	out, ok, err := n.read(ctx, certificatesRead)
	if err != nil {
		return CertificateReading{}, err
	}
	if !ok {
		why, _, err := n.read(ctx, certificatesRead+" 2>&1 | sed -n 's/^error: //p'")
		if err != nil {
			return CertificateReading{}, err
		}
		return CertificateReading{}, fmt.Errorf("kubeadm couldn't read the certificates: %s", cmp.Or(strings.TrimSpace(why), "it gave no reason"))
	}
	return parseCertificates(out)
}

// parseCertificates reads what certificatesRead printed, kubeadm's CertificateExpirationInfo. One that's missing is left
// out: a control plane from before super-admin.conf has none, and one without another doesn't run.
func parseCertificates(out string) (CertificateReading, error) {
	type item struct {
		Name              string     `json:"name"`
		ExpirationDate    *time.Time `json:"expirationDate"`
		ExternallyManaged bool       `json:"externallyManaged"`
		Missing           bool       `json:"missing"`
	}
	var info struct {
		Certificates           []item `json:"certificates"`
		CertificateAuthorities []item `json:"certificateAuthorities"`
	}
	if err := json.Unmarshal([]byte(out), &info); err != nil {
		return CertificateReading{}, fmt.Errorf("couldn't read what kubeadm says of the certificates: %w", err)
	}
	present := func(items []item) []Certificate {
		var list []Certificate
		for _, i := range items {
			if !i.Missing && i.ExpirationDate != nil {
				list = append(list, Certificate{Name: i.Name, ExpiresAt: *i.ExpirationDate, External: i.ExternallyManaged})
			}
		}
		return list
	}
	r := CertificateReading{Certificates: present(info.Certificates), Authorities: present(info.CertificateAuthorities)}
	if len(r.Certificates) == 0 {
		return CertificateReading{}, errors.New("kubeadm lists no certificates on the control plane")
	}
	return r, nil
}

// externalNote says that kubeadm left the external certificates as they were, and until when they last.
func externalNote(external []Certificate) string {
	names := make([]string, len(external))
	for i, c := range external {
		names[i] = c.Name
	}
	them := prose.Agree(len(names), "it", "them")
	return fmt.Sprintf("kubeadm can't renew %s, as the key of the authority that signs %s isn't on the control plane. Renew %s where that's kept, before %s.",
		prose.JoinAnd(names), them, them, firstExpiry(external))
}
