package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/velrod-dev/velrod/apps/server/internal/actor"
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
)

// Store keeps services in Postgres, with their variables and logins sealed.
type Store struct {
	pool    *pgxpool.Pool
	jobs    *river.Client[pgx.Tx]
	box     *secrets.Box
	volumes *volumes.Store
}

// NewStore returns a Store backed by pool, which queues deploys and deletions with jobs and seals secrets with box.
func NewStore(pool *pgxpool.Pool, jobs *river.Client[pgx.Tx], box *secrets.Box) *Store {
	return &Store{pool: pool, jobs: jobs, box: box, volumes: volumes.NewStore(pool, jobs)}
}

// The labels secrets are sealed under, so one can't stand in for another
func variableLabel(serviceID uuid.UUID, key string) string {
	return "service-variable:" + serviceID.String() + ":" + key
}
func loginLabel(serviceID uuid.UUID) string { return "service-login:" + serviceID.String() }
func releaseLabel(releaseID uuid.UUID, what string) string {
	return "release-" + what + ":" + releaseID.String()
}

// serviceColumns read a service with its production environment's draft
const serviceColumns = `SELECT s.id, s.project_id, e.id, e.name, e.cluster_id, c.name, e.namespace, s.name, s.hostname,
		s.canvas_x, s.canvas_y, s.created_by, coalesce(s.created_by_name, ''), s.created_at, s.deleting OR p.deleting,
		coalesce(s.problem, ''), st.settings, st.login, st.stopped
	FROM services s
	JOIN projects p ON p.id = s.project_id
	JOIN environments e ON e.project_id = s.project_id AND e.name = '` + projects.Production + `'
	JOIN clusters c ON c.id = e.cluster_id
	JOIN service_settings st ON st.service_id = s.id AND st.environment_id = e.id`

// draft is a service as its row reads, with its login still sealed.
type draft struct {
	Service
	login []byte
}

func scanService(row pgx.CollectableRow) (draft, error) {
	var d draft
	e := &d.Environment
	var settings []byte
	err := row.Scan(&d.ID, &d.ProjectID, &e.ID, &e.Name, &e.ClusterID, &e.ClusterName, &e.Namespace, &d.Name, &d.Hostname,
		&d.Position.X, &d.Position.Y, &d.CreatedBy.ID, &d.CreatedBy.Name, &d.CreatedAt, &d.Deleting, &d.Problem, &settings, &d.login, &d.Stopped)
	if err == nil {
		err = json.Unmarshal(settings, &d.Settings)
	}
	d.Login = d.login != nil
	return d, err
}

// Create checks n and stores the service in the project's production environment, with its variables and login
// sealed, and with n.Deploy, queues its first release. Invalid input returns a *validation.Error, and a clash
// ErrNameTaken.
func (s *Store) Create(ctx context.Context, projectID uuid.UUID, n New) (Service, error) {
	var errs validation.Errors
	n.Name = strings.TrimSpace(n.Name)
	checkName(n.Name, &errs)
	n.Settings.Mounts = nil
	n.Settings = n.Settings.normalize("settings.", &errs)
	checkVariables(n.Variables, &errs)
	if len(n.Volumes) > volumes.MaxMounts {
		errs.Add("volumes", fmt.Sprintf("can be at most %d", volumes.MaxMounts))
	}
	for i := range n.Volumes {
		n.Volumes[i] = n.Volumes[i].Normalize(fmt.Sprintf("volumes[%d].", i), &errs)
	}
	if err := errs.Err(); err != nil {
		return Service{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Service{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if len(n.Volumes) > 0 {
		if err := volumes.Hold(ctx, tx, projectID); err != nil {
			return Service{}, err
		}
	}
	var envID, clusterID uuid.UUID
	var deleting bool
	// Creates in a project take turns, so two never pick the same free spot
	err = tx.QueryRow(ctx, `SELECT e.id, e.cluster_id, p.deleting FROM projects p JOIN environments e ON e.project_id = p.id AND e.name = $2
		WHERE p.id = $1 FOR NO KEY UPDATE OF p`, projectID, projects.Production).Scan(&envID, &clusterID, &deleting)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return Service{}, ErrProjectNotFound
	case err != nil:
		return Service{}, err
	case deleting:
		return Service{}, ErrDeleting
	}
	rows, _ := tx.Query(ctx, `SELECT canvas_x, canvas_y FROM services WHERE project_id = $1`, projectID)
	occupied, err := pgx.CollectRows(rows, scanPosition)
	if err != nil {
		return Service{}, err
	}
	position := firstFree(occupied)
	by := actor.From(ctx)
	id := uuid.Must(uuid.NewV7())
	_, err = tx.Exec(ctx, `INSERT INTO services (id, project_id, name, hostname, canvas_x, canvas_y, created_by, created_by_name)
		VALUES ($1, $2, $3, $4, $5, $6, $7, NULLIF($8, ''))`,
		id, projectID, n.Name, HostnameFor(n.Name), position.X, position.Y, by.ID, by.Name)
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok &&
		(pgErr.ConstraintName == "services_project_id_name_key" || pgErr.ConstraintName == "services_project_id_hostname_key") {
		return Service{}, ErrNameTaken
	}
	if err != nil {
		return Service{}, err
	}
	taker := volumes.Taker{ID: id, Environment: envID, Cluster: clusterID, Name: n.Name, Hostname: HostnameFor(n.Name)}
	for i, v := range n.Volumes {
		m, err := volumes.Add(ctx, tx, taker, v, fmt.Sprintf("volumes[%d].", i), &errs)
		if err != nil {
			return Service{}, err
		}
		n.Settings.Mounts = append(n.Settings.Mounts, m)
	}
	if err := errs.Err(); err != nil {
		return Service{}, err
	}
	// Checked again, with its volumes
	if n.Settings = n.Settings.normalize("settings.", &errs); errs.Err() != nil {
		return Service{}, errs.Err()
	}
	settings, _ := json.Marshal(n.Settings)
	if _, err := tx.Exec(ctx, `INSERT INTO service_settings (service_id, environment_id, settings, login) VALUES ($1, $2, $3, $4)`,
		id, envID, settings, s.sealLogin(id, n.Login)); err != nil {
		return Service{}, err
	}
	if err := s.writeVariables(ctx, tx, id, envID, n.Variables); err != nil {
		return Service{}, err
	}
	if n.Deploy {
		if _, err := s.queue(ctx, tx, id, nil); err != nil {
			return Service{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return Service{}, err
	}
	return s.Get(ctx, id)
}

// List returns the project's services, by name, each with its releases, its status and whether it has changes not
// deployed.
func (s *Store) List(ctx context.Context, projectID uuid.UUID) ([]Service, error) {
	return s.read(ctx, s.pool, ` WHERE s.project_id = $1 ORDER BY lower(s.name), s.id`, projectID)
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
	for i := range drafts {
		d := &drafts[i]
		d.Live, d.Latest, d.Status, d.Domains, d.Volumes = live[d.ID], latest[d.ID], status[d.ID], names[d.ID], held[d.ID]
	}
	if err := s.markStaged(ctx, q, drafts); err != nil {
		return nil, err
	}
	out := make([]Service, len(drafts))
	for i, d := range drafts {
		out[i] = d.Service
	}
	return out, nil
}

// markStaged sets whether each draft differs from what's deployed: its release on the way, or else its live one, in
// its settings, its variables or its login. A service with neither has everything to deploy. It reads every draft's
// variables, and every such release's secrets, in a query each.
func (s *Store) markStaged(ctx context.Context, q querier, drafts []draft) error {
	base := map[uuid.UUID]*Release{}
	var ids, releaseIDs []uuid.UUID
	for i := range drafts {
		d := &drafts[i]
		b := d.Live
		if d.Latest != nil && !d.Latest.Status.Done() {
			b = d.Latest
		}
		switch {
		case b == nil:
			d.Staged = true
		case !reflect.DeepEqual(d.Settings, b.Settings):
			d.Staged = true
		default:
			base[d.ID] = b
			ids, releaseIDs = append(ids, d.ID), append(releaseIDs, b.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	vars, err := s.draftVariables(ctx, q, ids)
	if err != nil {
		return err
	}
	type secrets struct {
		vars  map[string]string
		login *images.Login
	}
	deployed := map[uuid.UUID]secrets{}
	rows, _ := q.Query(ctx, `SELECT id, variables, login FROM releases WHERE id = ANY($1)`, releaseIDs)
	var id uuid.UUID
	var sealedVars, sealedLogin []byte
	if _, err := pgx.ForEachRow(rows, []any{&id, &sealedVars, &sealedLogin}, func() error {
		v, l, err := s.openRelease(id, sealedVars, sealedLogin)
		deployed[id] = secrets{v, l}
		return err
	}); err != nil {
		return err
	}
	for i := range drafts {
		d := &drafts[i]
		b, ok := base[d.ID]
		if !ok {
			continue
		}
		login, err := s.openLogin(d.ID, d.login)
		if err != nil {
			return err
		}
		was := deployed[b.ID]
		d.Staged = !maps.Equal(vars[d.ID], was.vars) || !reflect.DeepEqual(login, was.login)
	}
	return nil
}

// draftVariables reads the services' draft variables, by service; one without any has none listed.
func (s *Store) draftVariables(ctx context.Context, q querier, ids []uuid.UUID) (map[uuid.UUID]map[string]string, error) {
	rows, _ := q.Query(ctx, `SELECT service_id, key, value FROM service_variables WHERE service_id = ANY($1)`, ids)
	out := map[uuid.UUID]map[string]string{}
	var id uuid.UUID
	var key string
	var sealed []byte
	_, err := pgx.ForEachRow(rows, []any{&id, &key, &sealed}, func() error {
		plain, err := s.box.Open(sealed, variableLabel(id, key))
		if out[id] == nil {
			out[id] = map[string]string{}
		}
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
		if _, err := tx.Exec(ctx, `UPDATE service_settings SET login = $2, updated_at = now() WHERE service_id = $1`, id, s.sealLogin(id, login)); err != nil {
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
	plain, _ := json.Marshal(login)
	return s.box.Seal(plain, loginLabel(serviceID))
}

func (s *Store) openLogin(serviceID uuid.UUID, sealed []byte) (*images.Login, error) {
	return openLoginAs(s.box, sealed, loginLabel(serviceID))
}

func openLoginAs(box *secrets.Box, sealed []byte, label string) (*images.Login, error) {
	if sealed == nil {
		return nil, nil
	}
	plain, err := box.Open(sealed, label)
	if err != nil {
		return nil, err
	}
	var login images.Login
	return &login, json.Unmarshal(plain, &login)
}
