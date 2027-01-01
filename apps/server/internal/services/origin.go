package services

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/velrod-dev/velrod/apps/server/internal/templates"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
	"github.com/velrod-dev/velrod/apps/server/internal/volumes"
)

var (
	// ErrTemplateNotFound means the catalog has no template of the ID.
	ErrTemplateNotFound = errors.New("the template doesn't exist")
	// ErrTemplateVolume means the volume is where a service made from a template keeps its data, so it stays there.
	ErrTemplateVolume = errors.New("the service keeps its data in its volume, so it can't change")
	// ErrNotDatabase means the service isn't a database Velrod made, so it can't say how to connect to it.
	ErrNotDatabase = errors.New("the service isn't a database")
)

// Origin is the template a service was made from, and what that says of how it runs.
type Origin struct {
	Template string `json:"template"`
	// Service is the service's key in it
	Service string `json:"service"`
	Series  string `json:"series"`
	templates.Runtime
}

// runtime is what only a template says of how a service with the settings runs, nothing for one that isn't from any.
func (s Settings) runtime() templates.Runtime {
	if s.Origin == nil {
		return templates.Runtime{}
	}
	return s.Origin.Runtime
}

// made is what the catalog says of a service with the settings, nothing for one that isn't from any template.
func (s Settings) made() templates.Service {
	if s.Origin == nil {
		return templates.Service{}
	}
	return templates.ServiceOf(s.Origin.Template, s.Origin.Service)
}

// Database is how to connect to a service with the settings, nil when it isn't a database Velrod made, and Bucket when it
// isn't a bucket.
func (s Settings) Database() *templates.Database { return s.made().Database }

func (s Settings) Bucket() *templates.Bucket { return s.made().Bucket }

// FromTemplate is what to make of a template, as submitted.
type FromTemplate struct {
	Template string
	// Series is the version to make, empty for the default
	Series string
	// Name is its first service's, empty for the template's, or for the first free one like it
	Name string
	// Volume is where the volumes its services get go; their paths are the template's
	Volume volumes.New
}

// CreateFrom stores the services of the template in the project's production environment, staged, all or none. Invalid input
// returns a *validation.Error, a clash ErrNameTaken, and an unknown template ErrTemplateNotFound.
func (s *Store) CreateFrom(ctx context.Context, projectID uuid.UUID, f FromTemplate) ([]Service, error) {
	t, ok := templates.Get(f.Template)
	if !ok {
		return nil, ErrTemplateNotFound
	}
	var errs validation.Errors
	version, ok := t.Version(f.Series)
	if !ok {
		errs.Add("version", "isn't one the template comes in")
	}
	if f.Volume.Kept != nil {
		errs.Add("volume.volumeId", "can't be one that was kept, as what's in it has another password")
	}
	if err := errs.Err(); err != nil {
		return nil, err
	}
	list, err := s.create(ctx, projectID, func(has *names) ([]New, error) {
		out := make([]New, len(t.Services))
		hostnames := map[string]string{}
		for i, svc := range t.Services {
			name := strings.TrimSpace(f.Name)
			if i > 0 || name == "" {
				name = has.free(svc.Name)
			}
			hostnames[svc.Key] = HostnameFor(name)
			if svc.Bucket != nil {
				if err := checkBucketName(hostnames[svc.Key]); err != nil {
					return nil, err
				}
			}
			out[i] = made(t, svc, version, name, f.Volume)
		}
		for _, n := range out {
			for key, v := range n.Variables {
				var err error
				if n.Variables[key], err = renamed(v, hostnames); err != nil {
					return nil, fmt.Errorf("template %s: %s %w", t.ID, key, err)
				}
			}
		}
		return out, nil
	})
	// One place was given for all of their volumes
	if invalid, ok := errors.AsType[*validation.Error](err); ok {
		for i, f := range invalid.Fields {
			if part, ok := strings.CutPrefix(f.Field, volumePrefix(0)); ok {
				invalid.Fields[i].Field = "volume." + part
			}
		}
	}
	return list, err
}

// made is a new service as the template has it.
func made(t templates.Template, svc templates.Service, v templates.Version, name string, at volumes.New) New {
	n := New{Name: name, Variables: svc.NewVariables(), Settings: Settings{Image: svc.Image, CPU: svc.CPU, Memory: svc.Memory, Replicas: DefaultReplicas,
		Start: svc.Start, Origin: &Origin{Template: t.ID, Service: svc.Key, Series: v.Series, Runtime: svc.Runtime}}}
	if n.Settings.Image == "" {
		n.Settings.Image = v.Image
	}
	for _, port := range svc.Ports {
		n.Settings.Ports = append(n.Settings.Ports, Port{Number: port})
	}
	if svc.Volume != "" {
		at.Path = svc.Volume
		n.Volumes = []volumes.New{at}
	}
	return n
}

// renamed is the variable's value with its references to a template's services, by key, leading to their hostnames.
func renamed(value string, hostnames map[string]string) (string, error) {
	return replaceReferences(value, func(r reference) (string, error) {
		if hostname, ok := hostnames[r.from]; ok {
			r.from = hostname
		}
		return referenceStart + r.String() + referenceEnd, nil
	})
}

// keepOrigin has s, the settings of a service that had others, stay as its template made it, but for its size, whether it
// runs, and which of its ports are open on nodes, reporting what else they'd change.
func (s *Settings) keepOrigin(had Settings, prefix string, errs *validation.Errors) {
	s.Origin = had.Origin
	if had.Origin == nil {
		return
	}
	const fixed = "is its template's, so it can't change"
	for _, f := range []struct {
		name     string
		now, was string
	}{{"image", s.Image, had.Image}, {"start", s.Start, had.Start}, {"health", s.Health, had.Health}, {"preDeploy", s.PreDeploy, had.PreDeploy}} {
		if f.now != f.was {
			errs.Add(prefix+f.name, fixed)
		}
	}
	if !slices.EqualFunc(s.Ports, had.Ports, func(a, b Port) bool { return a.Number == b.Number }) {
		errs.Add(prefix+"ports", "are its template's, so they can't change")
	}
	database, bucket := had.Database(), had.Bucket()
	for i, p := range s.Ports {
		field := fmt.Sprintf("%sports[%d].number", prefix, i)
		switch {
		case !p.OnNodes:
		case database != nil && p.Number != database.Outside.Port:
			errs.Add(field, fmt.Sprintf("isn't encrypted, so only %d can open to nodes", database.Outside.Port))
		case bucket != nil:
			errs.Add(field, "isn't encrypted, so it can't open to nodes. Give the bucket a domain instead")
		}
	}
}

// What a URL takes as it is, wherever in it
var urlSafe = regexp.MustCompile(`^[A-Za-z0-9._~-]+$`)

// checkDatabase reports what in vars, which were had, the service couldn't go by when it's a database with the settings: a
// login its URL can't have as it is, and what it reads only as it first starts, when that would change, or could without it.
// Those stay as they are from its first release on, as that has them whenever it runs.
func checkDatabase(ctx context.Context, tx pgx.Tx, id uuid.UUID, s Settings, had, vars map[string]string, errs *validation.Errors) error {
	d := s.Database()
	if d == nil {
		return nil
	}
	login := []string{d.User, d.Password}
	if d.Name != "" {
		login = append(login, d.Name)
	}
	var released bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM releases WHERE service_id = $1)`, id).Scan(&released); err != nil {
		return err
	}
	made, err := volumes.Made(ctx, tx, id)
	if err != nil {
		return err
	}
	for _, key := range slices.Compact(slices.Sorted(slices.Values(slices.Concat(login, d.Fixed)))) {
		switch value := vars[key]; {
		case slices.Contains(d.Fixed, key) && (released || made) && value != had[key]:
			errs.Add("variables."+key, "is set in the database by its first deploy, so it can't change after that")
		case strings.Contains(value, referenceStart):
			errs.Add("variables."+key, "can't refer to another variable, as the database wouldn't follow it")
		case slices.Contains(login, key) && !urlSafe.MatchString(value):
			errs.Add("variables."+key, "needs a value of letters, digits and . _ ~ - only, as the database's URL has it")
		}
	}
	return nil
}

// Connection is how to connect to a database.
type Connection struct {
	Host string
	Port int
	// Name is empty for one that has no databases by name
	User, Password, Name string
	URL                  string
	// Authority is what its certificate is signed by, as PEM, empty until its first deploy
	Authority string
	// Outside are its URLs from outside the project, over TLS, one for each node its certificate names, none while it isn't
	// open there
	Outside []string
}

// addressVariable is what stands for a node's address, with the port, in a template's URL for outside.
const addressVariable = "ADDRESS"

// Connection returns how to connect to the database, as its live release has it, or its draft until it has one. ErrNotFound is
// an unknown service, and ErrNotDatabase one that isn't a database Velrod made.
func (s *Store) Connection(ctx context.Context, id uuid.UUID) (Connection, error) {
	svc, err := s.Get(ctx, id)
	if err != nil {
		return Connection{}, err
	}
	d := svc.Settings.Database()
	if d == nil {
		return Connection{}, ErrNotDatabase
	}
	vars, err := s.runningVariables(ctx, svc)
	if err != nil {
		return Connection{}, err
	}
	c := Connection{Host: svc.Hostname, Port: mainPort(svc.Settings.Ports), User: vars[d.User], Password: vars[d.Password], Name: vars[d.Name], URL: vars[d.URL]}
	if c.Authority, err = s.certificates.Authority(ctx, svc.Environment.ID); err != nil {
		return Connection{}, err
	}
	if svc.Live == nil || svc.Live.NodePorts[d.Outside.Port] == 0 {
		return c, nil
	}
	certificate, err := s.certificates.Current(ctx, id)
	if err != nil || certificate == nil {
		return c, err
	}
	rows, _ := s.pool.Query(ctx, `SELECT address FROM nodes WHERE cluster_id = $1 ORDER BY role, name`, svc.Environment.ClusterID)
	addresses, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return Connection{}, err
	}
	for _, address := range addresses {
		// A node that joined since the last deploy
		if !certificate.Names(address) {
			continue
		}
		vars[addressVariable] = net.JoinHostPort(address, strconv.Itoa(svc.Live.NodePorts[d.Outside.Port]))
		url, err := replaceReferences(d.Outside.URL, func(r reference) (string, error) { return vars[r.key], nil })
		if err != nil {
			return Connection{}, err
		}
		c.Outside = append(c.Outside, url)
	}
	return c, nil
}

// runningVariables are the variables of the service's live release, or its draft's, as far as they can be filled in, until it
// has one.
func (s *Store) runningVariables(ctx context.Context, svc Service) (map[string]string, error) {
	if svc.Live != nil {
		kept, err := s.releaseSecrets(ctx, s.pool, []uuid.UUID{svc.Live.ID})
		return maps.Clone(kept[svc.Live.ID].variables), err
	}
	all, err := s.lookups(ctx, s.pool, []uuid.UUID{svc.ProjectID})
	if err != nil {
		return nil, err
	}
	l := all[svc.ProjectID]
	own := l.services[svc.Hostname]
	if own == nil {
		return nil, ErrNotFound
	}
	vars, _ := l.variablesOf(own)
	return vars, nil
}
