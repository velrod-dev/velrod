package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/velrod-dev/velrod/apps/server/internal/actor"
	"github.com/velrod-dev/velrod/apps/server/internal/certificates"
	"github.com/velrod-dev/velrod/apps/server/internal/domains"
	"github.com/velrod-dev/velrod/apps/server/internal/images"
	"github.com/velrod-dev/velrod/apps/server/internal/projects"
	"github.com/velrod-dev/velrod/apps/server/internal/secrets"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
	"github.com/velrod-dev/velrod/apps/server/internal/volumes"
)

var (
	// ErrNotFound means no service has the ID.
	ErrNotFound = errors.New("the service doesn't exist")
	// ErrProjectNotFound means no project has the ID.
	ErrProjectNotFound = errors.New("the project doesn't exist")
	// ErrNameTaken means another service of the project has the name, or the hostname it makes.
	ErrNameTaken = errors.New("another service of the project has this name")
	// ErrDeleting means the service, or its project, is being deleted, so it can't change.
	ErrDeleting = errors.New("the service or its project is being deleted")
	// ErrNoImage means the service has no image yet, so there's nothing to deploy.
	ErrNoImage = errors.New("the service has no image yet")
)

// Store keeps services in Postgres, with their variables and logins sealed.
type Store struct {
	pool         *pgxpool.Pool
	jobs         *river.Client[pgx.Tx]
	box          *secrets.Box
	volumes      *volumes.Store
	certificates *certificates.Store
}

// NewStore returns a Store backed by pool, which queues deploys and deletions with jobs and seals secrets with box.
func NewStore(pool *pgxpool.Pool, jobs *river.Client[pgx.Tx], box *secrets.Box) *Store {
	return &Store{pool: pool, jobs: jobs, box: box, volumes: volumes.NewStore(pool, jobs), certificates: certificates.NewStore(pool, box)}
}

// The labels secrets are sealed under, so one can't stand in for another
func variableLabel(serviceID uuid.UUID, key string) string {
	return "service-variable:" + serviceID.String() + ":" + key
}
func sharedLabel(environmentID uuid.UUID, key string) string {
	return "project-variable:" + environmentID.String() + ":" + key
}
func loginLabel(serviceID uuid.UUID) string { return "service-login:" + serviceID.String() }
func releaseLabel(releaseID uuid.UUID, what string) string {
	return "release-" + what + ":" + releaseID.String()
}

// serviceColumns read a service with its production environment's draft
const serviceColumns = `SELECT s.id, s.project_id, e.id, e.name, e.cluster_id, c.name, e.namespace, s.name, s.hostname,
		s.canvas_x, s.canvas_y, s.created_by, coalesce(s.created_by_name, ''), s.created_at, s.deleting OR p.deleting,
		coalesce(s.problem, ''), st.settings, st.login, st.stopped, mn.id, mn.name
	FROM services s
	JOIN projects p ON p.id = s.project_id
	JOIN environments e ON e.project_id = s.project_id AND e.name = '` + projects.Production + `'
	JOIN clusters c ON c.id = e.cluster_id
	JOIN service_settings st ON st.service_id = s.id AND st.environment_id = e.id
	LEFT JOIN nodes mn ON mn.id = st.move_to AND EXISTS (SELECT 1 FROM volumes v WHERE v.service_id = s.id AND v.node_id <> mn.id AND NOT v.deleting)`

// draft is a service as its row reads, with its login still sealed.
type draft struct {
	Service
	login []byte
}

func scanService(row pgx.CollectableRow) (draft, error) {
	var d draft
	e := &d.Environment
	var settings []byte
	var to *uuid.UUID
	var toName *string
	err := row.Scan(&d.ID, &d.ProjectID, &e.ID, &e.Name, &e.ClusterID, &e.ClusterName, &e.Namespace, &d.Name, &d.Hostname,
		&d.Position.X, &d.Position.Y, &d.CreatedBy.ID, &d.CreatedBy.Name, &d.CreatedAt, &d.Deleting, &d.Problem, &settings, &d.login, &d.Stopped, &to, &toName)
	d.MoveTo = destination(to, toName)
	if err == nil {
		err = json.Unmarshal(settings, &d.Settings)
	}
	d.Login = d.login != nil
	return d, err
}

// destination is the node as it's read, nil without one.
func destination(node *uuid.UUID, name *string) *Destination {
	if node == nil {
		return nil
	}
	return &Destination{Node: *node, Name: *name}
}

// Create checks n and stores the service in the project's production environment, with its variables and login
// sealed, and queues its first deploy when asked to. Invalid input returns a *validation.Error, a clash ErrNameTaken.
func (s *Store) Create(ctx context.Context, projectID uuid.UUID, n New) (Service, error) {
	list, err := s.create(ctx, projectID, func(*names) ([]New, error) { return []New{n}, nil })
	if err != nil {
		return Service{}, err
	}
	return list[0], nil
}

// create stores the services that pick returns, all or none, as Create does one. The names the project has, which pick is
// told, stay the same until they're stored.
func (s *Store) create(ctx context.Context, projectID uuid.UUID, pick func(has *names) ([]New, error)) ([]Service, error) {
	ids := []uuid.UUID{}
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// Before the project, as whatever changes volumes takes them
		if err := volumes.Hold(ctx, tx, projectID); err != nil {
			return err
		}
		// Creates in a project take turns, so two never pick the same free spot
		envID, clusterID, err := lockProject(ctx, tx, projectID)
		if err != nil {
			return err
		}
		rows, _ := tx.Query(ctx, `SELECT unnest(ARRAY[lower(name), hostname]) FROM services WHERE project_id = $1`, projectID)
		taken, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		list, err := pick(&names{taken})
		if err != nil {
			return err
		}
		for _, n := range list {
			id, err := s.add(ctx, tx, home{projectID, envID, clusterID}, n)
			if err != nil {
				return err
			}
			ids = append(ids, id)
		}
		// Once they're all there, as they can refer to each other
		for i, n := range list {
			if err := s.checkReferences(ctx, tx, ids[i], n.Variables); err != nil {
				return err
			}
			if n.Deploy {
				if _, err := s.queue(ctx, tx, ids[i], nil); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := make([]Service, len(ids))
	for i, id := range ids {
		if out[i], err = s.Get(ctx, id); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// names are those a project's services have, in lower case, and the hostnames they made.
type names struct{ taken []string }

// free is the first name like the one given that nothing has, which is then taken.
func (n *names) free(like string) string {
	name := like
	for i := 2; slices.Contains(n.taken, strings.ToLower(name)) || slices.Contains(n.taken, HostnameFor(name)); i++ {
		name = fmt.Sprintf("%s %d", like, i)
	}
	n.taken = append(n.taken, strings.ToLower(name), HostnameFor(name))
	return name
}

// home is where a new service goes.
type home struct{ project, environment, cluster uuid.UUID }

// add checks n and stores it there in tx, whose project is locked, and returns its ID.
func (s *Store) add(ctx context.Context, tx pgx.Tx, at home, n New) (uuid.UUID, error) {
	n, err := n.checked()
	if err != nil {
		return uuid.Nil, err
	}
	rows, _ := tx.Query(ctx, `SELECT canvas_x, canvas_y FROM services WHERE project_id = $1`, at.project)
	occupied, err := pgx.CollectRows(rows, scanPosition)
	if err != nil {
		return uuid.Nil, err
	}
	position := firstFree(occupied)
	by := actor.From(ctx)
	id := uuid.Must(uuid.NewV7())
	_, err = tx.Exec(ctx, `INSERT INTO services (id, project_id, name, hostname, canvas_x, canvas_y, created_by, created_by_name)
		VALUES ($1, $2, $3, $4, $5, $6, $7, NULLIF($8, ''))`,
		id, at.project, n.Name, HostnameFor(n.Name), position.X, position.Y, by.ID, by.Name)
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok &&
		(pgErr.ConstraintName == "services_project_id_name_key" || pgErr.ConstraintName == "services_project_id_hostname_key") {
		return uuid.Nil, ErrNameTaken
	}
	if err != nil {
		return uuid.Nil, err
	}
	var errs validation.Errors
	taker := volumes.Taker{ID: id, Environment: at.environment, Cluster: at.cluster, Name: n.Name, Hostname: HostnameFor(n.Name)}
	for i, v := range n.Volumes {
		if err := volumes.Add(ctx, tx, taker, v, volumePrefix(i), &errs); err != nil {
			return uuid.Nil, err
		}
	}
	if err := errs.Err(); err != nil {
		return uuid.Nil, err
	}
	settings, _ := json.Marshal(n.Settings)
	if _, err := tx.Exec(ctx, `INSERT INTO service_settings (service_id, environment_id, settings, login) VALUES ($1, $2, $3, $4)`,
		id, at.environment, settings, s.sealLogin(id, n.Login)); err != nil {
		return uuid.Nil, err
	}
	return id, s.replaceVariables(ctx, tx, id, at.environment, n.Variables)
}

func volumePrefix(i int) string { return fmt.Sprintf("volumes[%d].", i) }

// checked is n as it's stored, mounting its volumes, or a *validation.Error with everything wrong with it.
func (n New) checked() (New, error) {
	var errs validation.Errors
	n.Name = strings.TrimSpace(n.Name)
	checkName(n.Name, &errs)
	n.Settings.Mounts, n.Volumes = nil, slices.Clone(n.Volumes)
	for i, v := range n.Volumes {
		v = v.Normalize(volumePrefix(i), &errs)
		mounts, problem := n.Settings.Mounts.With(v.ID, v.Path)
		if problem != "" {
			errs.Add(volumePrefix(i)+"path", problem)
		}
		n.Volumes[i], n.Settings.Mounts = v, mounts
	}
	n.Settings = n.Settings.normalize("settings.", &errs)
	if n.Deploy && n.Settings.Image == "" {
		errs.Add("settings.image", needsImage)
	}
	checkVariables(n.Variables, &errs)
	return n, errs.Err()
}

// List returns the project's services, by name, each with its releases, its status and whether it has changes not
// deployed.
func (s *Store) List(ctx context.Context, projectID uuid.UUID) ([]Service, error) {
	return s.read(ctx, s.pool, ` WHERE s.project_id = $1 ORDER BY lower(s.name), s.id`, projectID)
}

// listOf is List, or ErrProjectNotFound for an unknown project.
func (s *Store) listOf(ctx context.Context, projectID uuid.UUID) ([]Service, error) {
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM projects WHERE id = $1)`, projectID).Scan(&exists); err != nil {
		return nil, err
	} else if !exists {
		return nil, ErrProjectNotFound
	}
	return s.List(ctx, projectID)
}

// All returns every project's services, by project and then by name, as List gives each project's.
func (s *Store) All(ctx context.Context) ([]Service, error) {
	return s.read(ctx, s.pool, ` ORDER BY s.project_id, lower(s.name), s.id`)
}

// Get returns the service, or ErrNotFound.
func (s *Store) Get(ctx context.Context, id uuid.UUID) (Service, error) {
	return s.get(ctx, s.pool, id)
}

func (s *Store) get(ctx context.Context, q querier, id uuid.UUID) (Service, error) {
	list, err := s.read(ctx, q, ` WHERE s.id = $1`, id)
	if err != nil {
		return Service{}, err
	}
	if len(list) == 0 {
		return Service{}, ErrNotFound
	}
	return list[0], nil
}

// querier is the pool or a transaction.
type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// read reads the services the condition picks through q, with their live and latest releases, their status, their domains,
// and whether their draft differs from what's live.
func (s *Store) read(ctx context.Context, q querier, where string, args ...any) ([]Service, error) {
	rows, _ := q.Query(ctx, serviceColumns+where, args...)
	drafts, err := pgx.CollectRows(rows, scanService)
	if err != nil || len(drafts) == 0 {
		return []Service{}, err
	}
	ids := make([]uuid.UUID, len(drafts))
	for i, d := range drafts {
		ids[i] = d.ID
	}
	live, latest, err := s.currentReleases(ctx, q, ids)
	if err != nil {
		return nil, err
	}
	status, err := s.statuses(ctx, q, ids)
	if err != nil {
		return nil, err
	}
	names, err := domains.Of(ctx, q, ids)
	if err != nil {
		return nil, err
	}
	held, err := volumes.Of(ctx, q, ids)
	if err != nil {
		return nil, err
	}
	buckets, err := bucketUsage(ctx, q, ids)
	if err != nil {
		return nil, err
	}
	for i := range drafts {
		d := &drafts[i]
		d.Live, d.Latest, d.Status, d.Domains, d.Volumes, d.Bucket = live[d.ID], latest[d.ID], status[d.ID], names[d.ID], held[d.ID], buckets[d.ID]
	}
	if err := s.assess(ctx, q, drafts); err != nil {
		return nil, err
	}
	out := make([]Service, len(drafts))
	for i, d := range drafts {
		out[i] = d.Service
	}
	return out, nil
}

// assess sets what follows from each draft: which services its variables refer to, why they can't be filled in, and whether
// it differs from what's deployed, its release on the way, or else its live one: what it changes of that in its settings,
// its login, its volumes' node, or its variables as they were written, and else whether what those refer to comes to
// something else. A service with neither has everything to deploy. Of a bucket it finds the old keys too. It reads the
// variables of every draft of their projects, and every such release's secrets, in a query each.
func (s *Store) assess(ctx context.Context, q querier, drafts []draft) error {
	var projectIDs, releaseIDs []uuid.UUID
	for _, d := range drafts {
		if !slices.Contains(projectIDs, d.ProjectID) {
			projectIDs = append(projectIDs, d.ProjectID)
		}
		if r := standing(d.Live, d.Latest); r != nil {
			releaseIDs = append(releaseIDs, r.ID)
		}
	}
	lookups, err := s.lookups(ctx, q, projectIDs)
	if err != nil {
		return err
	}
	deployed, err := s.releaseSecrets(ctx, q, releaseIDs)
	if err != nil {
		return err
	}
	for i := range drafts {
		d := &drafts[i]
		l := lookups[d.ProjectID]
		own := l.services[d.Hostname]
		if own == nil {
			// Deleted since it was read
			continue
		}
		now, errs := l.variablesOf(own)
		d.VariablesProblem = unfilled(errs)
		for _, u := range l.used(own) {
			d.Uses = append(d.Uses, u.id)
		}
		r := standing(d.Live, d.Latest)
		if r == nil {
			d.Staged = true
			if d.Latest == nil {
				d.Changes = []StagedChange{{What: ChangedService, Kind: Added}}
			} else {
				d.StagedReason = "No release of it has gone live, so all of it is still to deploy."
			}
			continue
		}
		login, err := s.openLogin(d.ID, d.login)
		if err != nil {
			return err
		}
		was := deployed[r.ID]
		if err := s.findOldKeys(ctx, q, &d.Service, own.written, was.variables); err != nil {
			return err
		}
		d.Changes = content{d.Settings, own.written, login, d.MoveTo}.since(was.content(*r), d.Volumes)
		d.Staged = len(d.Changes) > 0
		// A release that waits has none filled in to compare
		if !d.Staged && d.VariablesProblem == "" && was.variables != nil {
			d.StagedReason = l.changed(own, now, was)
			d.Staged = d.StagedReason != ""
		}
	}
	return nil
}

// draftVariables reads the variables of the services' drafts, by service, as they were written.
func (s *Store) draftVariables(ctx context.Context, q querier, ids []uuid.UUID) (map[uuid.UUID]map[string]string, error) {
	rows, _ := q.Query(ctx, `SELECT service_id, key, value FROM service_variables WHERE service_id = ANY($1)`, ids)
	out := make(map[uuid.UUID]map[string]string, len(ids))
	for _, id := range ids {
		out[id] = map[string]string{}
	}
	var id uuid.UUID
	var key string
	var sealed []byte
	_, err := pgx.ForEachRow(rows, []any{&id, &key, &sealed}, func() error {
		plain, err := s.box.Open(sealed, variableLabel(id, key))
		out[id][key] = string(plain)
		return err
	})
	return out, err
}

// Update changes the service's draft as c says, but for its volumes; nothing changes in the cluster until a deploy.
// Invalid input returns a *validation.Error, a clash ErrNameTaken, and a service being deleted ErrDeleting.
func (s *Store) Update(ctx context.Context, id uuid.UUID, c Change) (Service, error) {
	var errs validation.Errors
	if c.Name != nil {
		name := strings.TrimSpace(*c.Name)
		checkName(name, &errs)
		c.Name = &name
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Service{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := s.lockService(ctx, tx, id); err != nil {
		return Service{}, err
	}
	var had Settings
	if c.Settings != nil {
		if had, err = draftSettings(ctx, tx, id); err != nil {
			return Service{}, err
		}
		c.Settings.Mounts = had.Mounts
		settings := c.Settings.normalize("settings.", &errs)
		settings.keepOrigin(had, "settings.", &errs)
		if settings.Image == "" && had.Image != "" {
			errs.Add("settings.image", needsImage)
		}
		c.Settings = &settings
	}
	if err := errs.Err(); err != nil {
		return Service{}, err
	}
	if c.Name != nil {
		_, err := tx.Exec(ctx, `UPDATE services SET name = $2 WHERE id = $1`, id, *c.Name)
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.ConstraintName == "services_project_id_name_key" {
			return Service{}, ErrNameTaken
		}
		if err != nil {
			return Service{}, err
		}
	}
	// A login is for one registry, so it doesn't follow the image to another
	movedRegistry := false
	if c.Settings != nil {
		movedRegistry = images.RegistryOf(had.Image) != images.RegistryOf(c.Settings.Image)
		if err := saveSettings(ctx, tx, id, *c.Settings); err != nil {
			return Service{}, err
		}
	}
	if c.Login != nil || c.RemoveLogin || movedRegistry {
		var login *images.Login
		if !c.RemoveLogin {
			login = c.Login
		}
		if err := s.saveLogin(ctx, tx, id, login); err != nil {
			return Service{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return Service{}, err
	}
	return s.Get(ctx, id)
}

// draftSettings reads the settings of the service's draft, whose row is locked in tx.
func draftSettings(ctx context.Context, tx pgx.Tx, id uuid.UUID) (s Settings, err error) {
	err = tx.QueryRow(ctx, `SELECT settings FROM service_settings WHERE service_id = $1`, id).Scan(&s)
	return s, err
}

func saveSettings(ctx context.Context, tx pgx.Tx, id uuid.UUID, s Settings) error {
	settings, _ := json.Marshal(s)
	_, err := tx.Exec(ctx, `UPDATE service_settings SET settings = $2, updated_at = now() WHERE service_id = $1`, id, settings)
	return err
}

func (s *Store) saveLogin(ctx context.Context, tx pgx.Tx, id uuid.UUID, login *images.Login) error {
	_, err := tx.Exec(ctx, `UPDATE service_settings SET login = $2, updated_at = now() WHERE service_id = $1`, id, s.sealLogin(id, login))
	return err
}

// LoginFor returns the login the service's draft has saved, for reading image with, or nil when it has none or image is
// on another registry than the draft's. ErrNotFound is an unknown service.
func (s *Store) LoginFor(ctx context.Context, id uuid.UUID, image string) (*images.Login, error) {
	var saved string
	var sealed []byte
	err := s.pool.QueryRow(ctx, `SELECT settings->>'image', login FROM service_settings WHERE service_id = $1`, id).Scan(&saved, &sealed)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, ErrNotFound
	case err != nil:
		return nil, err
	case images.RegistryOf(saved) != images.RegistryOf(image):
		return nil, nil
	}
	return s.openLogin(id, sealed)
}

// lockProject locks the project's row in tx for a change to what it holds, and returns its production environment and that
// one's cluster, or ErrProjectNotFound or ErrDeleting when it can't change.
func lockProject(ctx context.Context, tx pgx.Tx, id uuid.UUID) (environment, cluster uuid.UUID, err error) {
	var deleting bool
	err = tx.QueryRow(ctx, `SELECT e.id, e.cluster_id, p.deleting FROM projects p JOIN environments e ON e.project_id = p.id AND e.name = $2
		WHERE p.id = $1 FOR NO KEY UPDATE OF p`, id, projects.Production).Scan(&environment, &cluster, &deleting)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		err = ErrProjectNotFound
	case err == nil && deleting:
		err = ErrDeleting
	}
	return environment, cluster, err
}

// lockService locks the service's row in tx for a change, returning ErrNotFound or ErrDeleting when it can't change.
func (s *Store) lockService(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	var deleting bool
	err := tx.QueryRow(ctx, `SELECT s.deleting OR p.deleting FROM services s JOIN projects p ON p.id = s.project_id
		WHERE s.id = $1 FOR UPDATE OF s`, id).Scan(&deleting)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return ErrNotFound
	case err != nil:
		return err
	case deleting:
		return ErrDeleting
	}
	return nil
}

func (s *Store) sealLogin(serviceID uuid.UUID, login *images.Login) []byte {
	if login == nil {
		return nil
	}
	return s.sealAs(login, loginLabel(serviceID))
}

func (s *Store) openLogin(serviceID uuid.UUID, sealed []byte) (login *images.Login, err error) {
	return login, s.openAs(sealed, loginLabel(serviceID), &login)
}

// sealAs seals the value, as JSON, under the label.
func (s *Store) sealAs(v any, label string) []byte {
	plain, _ := json.Marshal(v)
	return s.box.Seal(plain, label)
}

// openAs opens what sealAs sealed under the label into v, which stays as it is when nothing was.
func (s *Store) openAs(sealed []byte, label string, v any) error {
	if sealed == nil {
		return nil
	}
	plain, err := s.box.Open(sealed, label)
	if err != nil {
		return err
	}
	return json.Unmarshal(plain, v)
}
