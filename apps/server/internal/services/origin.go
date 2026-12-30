package services

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"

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

// database is how to connect to a service with the settings, nil when it isn't a database Velrod made.
func (s Settings) database() *templates.Database {
	if s.Origin == nil {
		return nil
	}
	return templates.DatabaseOf(s.Origin.Template, s.Origin.Service)
}

// Database is what a database is, for those who connect to it.
type Database struct {
	// Template is its template's ID, Kind its name, such as PostgreSQL, and Series its version
	Template, Kind, Series string
	// URLVariable is the variable to refer to for connecting to it, and SecurePort the port that takes TLS, the only one
	// that can open to nodes
	URLVariable string
	SecurePort  int
	// PasswordVariable is the one with its password, and FixedVariables those that can't change once it was deployed
	PasswordVariable string
	FixedVariables   []string
}

// Database is what the service is when it's a database Velrod made, nil otherwise.
func (s Service) Database() *Database {
	d := s.Settings.database()
	if d == nil {
		return nil
	}
	o := s.Settings.Origin
	t, _ := templates.Get(o.Template)
	return &Database{Template: t.ID, Kind: t.Name, Series: o.Series, URLVariable: d.URL, SecurePort: d.Outside.Port,
		PasswordVariable: d.Password, FixedVariables: d.Fixed}
}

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
	return s.create(ctx, projectID, func(taken func(name string) bool) []New {
		out := make([]New, len(t.Services))
		hostnames := map[string]string{}
		for i, svc := range t.Services {
			name := strings.TrimSpace(f.Name)
			if i > 0 || name == "" {
				name = svc.Name
				for n := 2; taken(name) || slices.ContainsFunc(out[:i], func(o New) bool { return HostnameFor(o.Name) == HostnameFor(name) }); n++ {
					name = fmt.Sprintf("%s %d", svc.Name, n)
				}
			}
			hostnames[svc.Key] = HostnameFor(name)
			out[i] = made(t, svc, version, name, f.Volume)
		}
		for _, n := range out {
			for key, v := range n.Variables {
				n.Variables[key] = renamed(v, hostnames)
			}
		}
		return out
	})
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
func renamed(value string, hostnames map[string]string) string {
	out, err := replaceReferences(value, func(r reference) (string, error) {
		if hostname, ok := hostnames[r.from]; ok {
			r.from = hostname
		}
		return referenceStart + r.String() + referenceEnd, nil
	})
	if err != nil {
		// Which the catalog's tests keep from being so
		return value
	}
	return out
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
	if d := had.database(); d != nil {
		for i, p := range s.Ports {
			if p.OnNodes && p.Number != d.Outside.Port {
				errs.Add(fmt.Sprintf("%sports[%d].number", prefix, i), fmt.Sprintf("isn't encrypted, so only %d can open to nodes", d.Outside.Port))
			}
		}
	}
}

// checkFixed reports the changes from had to vars that a database wouldn't follow: to those it reads only as it first starts,
// once its volume was made, and at any time, to be without its password.
func checkFixed(d *templates.Database, made bool, had, vars map[string]string, errs *validation.Errors) {
	if d == nil {
		return
	}
	for _, key := range d.Fixed {
		if made && vars[key] != had[key] {
			errs.Add("variables."+key, "was set in the database as it first started, so changing it here wouldn't change it there")
		}
	}
	if vars[d.Password] == "" && !(made && slices.Contains(d.Fixed, d.Password)) {
		errs.Add("variables."+d.Password, "is the database's password, so it needs a value")
	}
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
	// NodePort is the port of every node it's reached at from outside, over TLS, 0 when it's not open there
	NodePort int
	// outside is its URL there, but for the address
	outside string
}

// OutsideURL is its URL at the address of a node.
func (c Connection) OutsideURL(address string) string {
	return strings.ReplaceAll(c.outside, referenceStart+addressVariable+referenceEnd, net.JoinHostPort(address, strconv.Itoa(c.NodePort)))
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
	d := svc.Settings.database()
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
	if svc.Live != nil {
		c.NodePort = svc.Live.NodePorts[d.Outside.Port]
	}
	if c.NodePort != 0 {
		c.outside, err = replaceReferences(d.Outside.URL, func(r reference) (string, error) {
			if r.key == addressVariable {
				return referenceStart + r.key + referenceEnd, nil
			}
			return vars[r.key], nil
		})
	}
	return c, err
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
