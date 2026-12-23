package domains

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/velrod-dev/velrod/apps/server/internal/actor"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
)

var (
	// ErrNotFound means no domain has the ID, and ErrServiceNotFound that no service does.
	ErrNotFound        = errors.New("the domain doesn't exist")
	ErrServiceNotFound = errors.New("the service doesn't exist")
	ErrClusterNotFound = errors.New("the cluster doesn't exist")
	// ErrDeleting means the service, or its project, is being deleted, so it takes no domains.
	ErrDeleting = errors.New("the service or its project is being deleted")
	// ErrNoPublicTraffic means the cluster takes no public traffic, which domains need.
	ErrNoPublicTraffic = errors.New("the cluster takes no public traffic")
	// ErrNoBaseDomain means the cluster has no base domain for a name to be generated under.
	ErrNoBaseDomain = errors.New("the cluster has no base domain")
)

// TakenError means the hostname leads to a service already.
type TakenError struct{ Hostname, Service, Project string }

func (e *TakenError) Error() string {
	return fmt.Sprintf("%s leads to %s in %s already", e.Hostname, e.Service, e.Project)
}

// maxDomains is the most a service has
const maxDomains = 50

// Store keeps services' domains in Postgres.
type Store struct{ pool *pgxpool.Pool }

// NewStore returns a Store backed by pool.
func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// reader is the pool or a transaction, to read with, and querier to change with too.
type reader interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}
type querier interface {
	reader
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// SoonFor starts SQL that has the Keeper bring clusters in step with their domains at once: the clusters' IDs follow it.
const SoonFor = `UPDATE gateways SET domains_due_at = now(), domains_problem = NULL WHERE cluster_id IN `

// Soon has the Keeper bring the cluster in step with its domains at once.
func Soon(ctx context.Context, q querier, clusterID uuid.UUID) error {
	_, err := q.Exec(ctx, SoonFor+`($1)`, clusterID)
	return err
}

// Lost forgets how the cluster's domains were there, once it lost what Velrod had put in it for them, and has the Keeper bring
// it in step with them at once.
func Lost(ctx context.Context, q querier, clusterID uuid.UUID) error {
	if _, err := q.Exec(ctx, `UPDATE domains SET state = NULL WHERE environment_id IN (SELECT id FROM environments WHERE cluster_id = $1)`, clusterID); err != nil {
		return err
	}
	return Soon(ctx, q, clusterID)
}

// New is a domain as submitted, before it's checked and stored.
type New struct {
	// Hostname is empty for one generated under the cluster's base domain, whose certificates it has
	Hostname    string
	Port        int
	Certificate Certificate
}

// Add checks n and gives the service the domain, which the Keeper then puts in its cluster. Invalid input returns a
// *validation.Error, and a hostname that leads somewhere already a *TakenError.
func (s *Store) Add(ctx context.Context, serviceID uuid.UUID, n New) (Domain, error) {
	var id uuid.UUID
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		svc, err := lockService(ctx, tx, serviceID)
		if err != nil {
			return err
		}
		if !svc.on {
			return ErrNoPublicTraffic
		}
		var errs validation.Errors
		var label *string
		if n.Hostname == "" {
			if svc.base == "" {
				return ErrNoBaseDomain
			}
			name := labelFor(svc.hostname, svc.namespace, svc.environmentName, serviceID, false)
			var taken bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM domains WHERE hostname = $1)`, name+"."+svc.base).Scan(&taken); err != nil {
				return err
			}
			if taken {
				name = labelFor(svc.hostname, svc.namespace, svc.environmentName, serviceID, true)
			}
			label, n.Hostname, n.Certificate = &name, name+"."+svc.base, svc.baseCertificate
		} else if hostname, ok := canonical(n.Hostname); ok {
			n.Hostname = hostname
		} else {
			errs.Add("hostname", notADomain)
		}
		checkCertificate(n.Certificate, &errs)
		checkPort(n.Port, svc.ports, &errs)
		if svc.domains >= maxDomains {
			errs.Add("hostname", fmt.Sprintf("can't be added, as the service has %d domains already", maxDomains))
		}
		if err := errs.Err(); err != nil {
			return err
		}
		by := actor.From(ctx)
		err = tx.QueryRow(ctx, `INSERT INTO domains (service_id, environment_id, hostname, label, port, certificate, created_by, created_by_name)
			VALUES ($1, $2, $3, $4, NULLIF($5, 0), $6, $7, NULLIF($8, '')) ON CONFLICT ON CONSTRAINT domains_hostname_key DO NOTHING RETURNING id`,
			serviceID, svc.environment, n.Hostname, label, n.Port, n.Certificate, by.ID, by.Name).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return taken(ctx, tx, n.Hostname)
		}
		if err != nil {
			return err
		}
		return Soon(ctx, tx, svc.cluster)
	})
	if err != nil {
		return Domain{}, err
	}
	return s.Get(ctx, id)
}

// taken is a *TakenError that says where the hostname leads.
func taken(ctx context.Context, q querier, hostname string) error {
	e := &TakenError{Hostname: hostname}
	if err := q.QueryRow(ctx, `SELECT s.name, p.name FROM domains d JOIN services s ON s.id = d.service_id
		JOIN projects p ON p.id = s.project_id WHERE d.hostname = $1`, hostname).Scan(&e.Service, &e.Project); err != nil {
		return err
	}
	return e
}

// checkPort checks that port is one of the service's, or 0 for its first.
func checkPort(port int, ports []int, errs *validation.Errors) {
	if port != 0 && !slices.Contains(ports, port) {
		errs.Add("port", "must be one the service listens on")
	}
}

// owner is a service a domain is of, with what bears on it.
type owner struct {
	environment, cluster                 uuid.UUID
	environmentName, namespace, hostname string
	// ports are those its draft listens on, and domains how many it has
	ports   []int
	domains int
	// on is whether the cluster takes public traffic, and base the domain generated names are under there, if any
	on              bool
	base            string
	baseCertificate Certificate
}

// lockService locks the service's row in tx for a change of its domains, and its cluster's gateway, whose base domain
// they go by.
func lockService(ctx context.Context, tx pgx.Tx, id uuid.UUID) (owner, error) {
	var o owner
	var deleting bool
	err := tx.QueryRow(ctx, `SELECT s.deleting OR p.deleting, s.hostname, e.id, e.name, e.namespace, e.cluster_id,
			ARRAY(SELECT (x ->> 'number')::integer FROM jsonb_array_elements(st.settings -> 'ports') x),
			(SELECT count(*) FROM domains d WHERE d.service_id = s.id)
		FROM services s JOIN projects p ON p.id = s.project_id JOIN service_settings st ON st.service_id = s.id
			JOIN environments e ON e.id = st.environment_id
		WHERE s.id = $1 FOR UPDATE OF s`, id).
		Scan(&deleting, &o.hostname, &o.environment, &o.environmentName, &o.namespace, &o.cluster, &o.ports, &o.domains)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return o, ErrServiceNotFound
	case err != nil:
		return o, err
	case deleting:
		return o, ErrDeleting
	}
	err = tx.QueryRow(ctx, `SELECT revision IS NOT NULL, coalesce(base_domain, ''), base_certificate FROM gateways WHERE cluster_id = $1 FOR UPDATE`, o.cluster).
		Scan(&o.on, &o.base, &o.baseCertificate)
	if errors.Is(err, pgx.ErrNoRows) {
		return o, nil
	}
	return o, err
}

// SetPort has the domain lead to another port of its service, 0 for its first.
func (s *Store) SetPort(ctx context.Context, id uuid.UUID, port int) (Domain, error) {
	err := s.change(ctx, id, func(tx pgx.Tx, svc owner) error {
		var errs validation.Errors
		checkPort(port, svc.ports, &errs)
		if err := errs.Err(); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE domains SET port = NULLIF($2, 0), changed_at = now() WHERE id = $1`, id, port)
		return err
	})
	if err != nil {
		return Domain{}, err
	}
	return s.Get(ctx, id)
}

// Check has the Keeper look the domain's DNS up again at once.
func (s *Store) Check(ctx context.Context, id uuid.UUID) (Domain, error) {
	err := s.change(ctx, id, func(tx pgx.Tx, _ owner) error {
		_, err := tx.Exec(ctx, `UPDATE domains SET dns = dns - 'checkedAt', changed_at = now() WHERE id = $1`, id)
		return err
	})
	if err != nil {
		return Domain{}, err
	}
	return s.Get(ctx, id)
}

// Remove takes the domain from its service. The Keeper then takes it out of the cluster.
func (s *Store) Remove(ctx context.Context, id uuid.UUID) error {
	return s.change(ctx, id, func(tx pgx.Tx, _ owner) error {
		_, err := tx.Exec(ctx, `DELETE FROM domains WHERE id = $1`, id)
		return err
	})
}

// change makes a change to the domain, with its service locked, which the Keeper brings its cluster in step with.
func (s *Store) change(ctx context.Context, id uuid.UUID, do func(pgx.Tx, owner) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var service uuid.UUID
		err := tx.QueryRow(ctx, `SELECT service_id FROM domains WHERE id = $1`, id).Scan(&service)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		svc, err := lockService(ctx, tx, service)
		if err != nil {
			return err
		}
		if err := do(tx, svc); err != nil {
			return err
		}
		return Soon(ctx, tx, svc.cluster)
	})
}

// Get returns the domain, or ErrNotFound.
func (s *Store) Get(ctx context.Context, id uuid.UUID) (Domain, error) {
	list, err := read(ctx, s.pool, `d.id = $1`, id)
	if err != nil {
		return Domain{}, err
	}
	for _, l := range list {
		return l[0], nil
	}
	return Domain{}, ErrNotFound
}

// Of returns the services' domains, each service's in the order they were added.
func Of(ctx context.Context, q reader, services []uuid.UUID) (map[uuid.UUID][]Domain, error) {
	return read(ctx, q, `d.service_id = ANY($1)`, services)
}

// read reads the domains the condition picks, by service.
func read(ctx context.Context, q reader, where string, args ...any) (map[uuid.UUID][]Domain, error) {
	rows, _ := q.Query(ctx, `SELECT d.id, d.service_id, d.hostname, d.label IS NOT NULL, coalesce(d.port, 0), d.certificate,
			d.created_by, coalesce(d.created_by_name, ''), d.created_at, d.dns, d.state,
			e.cluster_id, c.name, g.revision IS NOT NULL, coalesce(g.domains_problem, ''), coalesce(st.main_port, 0),
			r.id IS NOT NULL, ARRAY(SELECT (x ->> 'number')::integer FROM jsonb_array_elements(r.settings -> 'ports') x)
		FROM domains d JOIN service_settings st ON st.service_id = d.service_id AND st.environment_id = d.environment_id
			JOIN environments e ON e.id = d.environment_id JOIN clusters c ON c.id = e.cluster_id
			LEFT JOIN gateways g ON g.cluster_id = c.id
			LEFT JOIN releases r ON r.service_id = d.service_id AND r.environment_id = d.environment_id AND r.status = 'live'
		WHERE `+where+` ORDER BY d.created_at, d.id`, args...)
	type one struct {
		Domain
		serving serving
		state   *State
		cluster uuid.UUID
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (one, error) {
		var o one
		d, s := &o.Domain, &o.serving
		err := row.Scan(&d.ID, &d.ServiceID, &d.Hostname, &d.Generated, &d.Port, &d.Certificate, &d.CreatedBy.ID, &d.CreatedBy.Name, &d.CreatedAt,
			&d.DNS, &o.state, &o.cluster, &s.cluster, &s.on, &s.problem, &s.mainPort, &s.live, &s.ports)
		return o, err
	})
	if err != nil || len(list) == 0 {
		return nil, err
	}
	var ids []uuid.UUID
	for _, o := range list {
		if !slices.Contains(ids, o.cluster) {
			ids = append(ids, o.cluster)
		}
	}
	entries, err := entriesOf(ctx, q, ids)
	if err != nil {
		return nil, err
	}
	out := map[uuid.UUID][]Domain{}
	for _, o := range list {
		o.serving.entry = entries[o.cluster]
		o.explain(o.serving, o.state)
		out[o.ServiceID] = append(out[o.ServiceID], o.Domain)
	}
	return out, nil
}

// entriesOf are where public traffic comes in to each of the clusters.
func entriesOf(ctx context.Context, q reader, clusters []uuid.UUID) (map[uuid.UUID]entry, error) {
	rows, _ := q.Query(ctx, `SELECT g.cluster_id, jsonb_agg(jsonb_build_object('Addresses', ARRAY(SELECT host(a) FROM unnest(g.addresses) a), 'LogIn', n.address)
			ORDER BY n.role = 'worker', n.created_at, n.id)
		FROM gateway_nodes g JOIN nodes n ON n.id = g.node_id WHERE g.serving AND g.cluster_id = ANY($1) GROUP BY g.cluster_id`, clusters)
	out := map[uuid.UUID]entry{}
	var id uuid.UUID
	var e entry
	_, err := pgx.ForEachRow(rows, []any{&id, &e}, func() error {
		out[id], e = e, nil
		return nil
	})
	return out, err
}

// Base is what a cluster has for services' generated names.
type Base struct {
	// Domain is what they're under, empty for none, and Certificate whose certificates they have
	Domain      string
	Certificate Certificate
	// Records are the DNS records that lead every name under it to the cluster, and DNS where one led when Velrod last
	// looked, nil before that
	Records []Record
	DNS     *DNS
	// Authority is the certificate of the cluster's own authority, in PEM, empty before public traffic came in
	Authority string
	// Domains is how many the cluster's services have, and Generated how many of those are under Domain
	Domains, Generated int
}

// Base returns what the cluster has for generated names, all of it empty when public traffic never came in.
func (s *Store) Base(ctx context.Context, clusterID uuid.UUID) (Base, error) {
	var b Base
	err := s.pool.QueryRow(ctx, `SELECT coalesce(base_domain, ''), base_certificate, base_dns, coalesce(authority, ''), count(d.id), count(d.label)
		FROM gateways g LEFT JOIN environments e ON e.cluster_id = g.cluster_id LEFT JOIN domains d ON d.environment_id = e.id
		WHERE g.cluster_id = $1 GROUP BY g.cluster_id`, clusterID).
		Scan(&b.Domain, &b.Certificate, &b.DNS, &b.Authority, &b.Domains, &b.Generated)
	if errors.Is(err, pgx.ErrNoRows) {
		return Base{}, nil
	}
	if err != nil || b.Domain == "" {
		return b, err
	}
	entries, err := entriesOf(ctx, s.pool, []uuid.UUID{clusterID})
	b.Records = entries[clusterID].records("*."+b.Domain, b.Certificate)
	return b, err
}

// SetBase has the cluster's generated names go under domain, with certificates of that kind, those it has already
// included; an empty domain takes it away, and them with it. Invalid input returns a *validation.Error, a name that
// leads somewhere already a *TakenError, and a cluster public traffic never came into ErrNoPublicTraffic.
func (s *Store) SetBase(ctx context.Context, clusterID uuid.UUID, domain string, c Certificate) error {
	if domain != "" {
		var errs validation.Errors
		checkCertificate(c, &errs)
		hostname, ok := canonical(domain)
		switch {
		case !ok:
			errs.Add("domain", "must be a domain, such as apps.example.com, without https:// or a *")
		case len(hostname) > 253-maxLabel-1:
			errs.Add("domain", "is too long for names under it")
		}
		if err := errs.Err(); err != nil {
			return err
		}
		domain = hostname
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var there, on bool
		err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM clusters WHERE id = $1)`, clusterID).Scan(&there)
		if err == nil && !there {
			return ErrClusterNotFound
		}
		if err == nil {
			// Before the domains, as every change of them locks it
			err = tx.QueryRow(ctx, `SELECT revision IS NOT NULL FROM gateways WHERE cluster_id = $1 FOR UPDATE`, clusterID).Scan(&on)
		}
		switch {
		case errors.Is(err, pgx.ErrNoRows), err == nil && !on:
			return ErrNoPublicTraffic
		case err != nil:
			return err
		}
		const generated = ` WHERE label IS NOT NULL AND environment_id IN (SELECT id FROM environments WHERE cluster_id = $1)`
		if domain == "" {
			if _, err := tx.Exec(ctx, `DELETE FROM domains`+generated, clusterID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE gateways SET base_domain = NULL, base_dns = NULL WHERE cluster_id = $1`, clusterID); err != nil {
				return err
			}
			return Soon(ctx, tx, clusterID)
		}
		var other string
		err = tx.QueryRow(ctx, `SELECT o.hostname FROM domains o JOIN domains d ON o.hostname = d.label || '.' || $2 AND o.id <> d.id
			JOIN environments e ON e.id = d.environment_id WHERE e.cluster_id = $1 LIMIT 1`, clusterID, domain).Scan(&other)
		if err == nil {
			return taken(ctx, tx, other)
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		// What Velrod read is of the names before
		if _, err := tx.Exec(ctx, `UPDATE domains SET hostname = label || '.' || $2, certificate = $3, dns = NULL, state = NULL, changed_at = now()`+generated+
			` AND (hostname <> label || '.' || $2 OR certificate <> $3)`, clusterID, domain, c); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE gateways SET base_domain = $2, base_certificate = $3, base_changed_at = now(),
			base_dns = CASE WHEN base_domain = $2 THEN base_dns - 'checkedAt' END WHERE cluster_id = $1`, clusterID, domain, c); err != nil {
			return err
		}
		return Soon(ctx, tx, clusterID)
	})
}

// RecordAuthority records the certificate of the cluster's own authority, in PEM.
func RecordAuthority(ctx context.Context, q querier, clusterID uuid.UUID, certificate string) error {
	_, err := q.Exec(ctx, `UPDATE gateways SET authority = $2 WHERE cluster_id = $1`, clusterID, certificate)
	return err
}
