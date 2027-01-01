package services

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/velrod-dev/velrod/apps/server/internal/images"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
	"github.com/velrod-dev/velrod/apps/server/internal/volumes"
)

// StagedChange is one thing a service's draft has otherwise than what's deployed.
type StagedChange struct {
	// What is the setting that changed, by its name in JSON, or one of the constants below
	What string
	Kind ChangeKind
	// Name is the variable's, the volume's, or that of the node its volumes move to, and Volume the volume's ID
	Name   string
	Volume uuid.UUID
}

// What changes besides settings, the service itself while it was never deployed
const (
	ChangedService  = "service"
	ChangedLogin    = "login"
	ChangedVariable = "variable"
	// ChangedKey is a bucket's key, its ID and secret together, which are all that changes of its variables
	ChangedKey    = "key"
	ChangedVolume = "volume"
	ChangedNode   = "node"
)

// ChangeKind is how it's otherwise. A setting is always changed, and a volume is where the service mounts it elsewhere.
type ChangeKind string

const (
	Added   ChangeKind = "added"
	Changed ChangeKind = "changed"
	Removed ChangeKind = "removed"
)

func kindOf(had, has bool) ChangeKind {
	switch {
	case !had:
		return Added
	case !has:
		return Removed
	}
	return Changed
}

// ID names the change among its service's.
func (c StagedChange) ID() string {
	switch c.What {
	case ChangedVariable:
		return c.What + "." + c.Name
	case ChangedVolume:
		return c.What + "." + c.Volume.String()
	}
	return c.What
}

// setting is one of a service's settings, by its name in JSON.
type setting struct {
	name  string
	index []int
}

func (f setting) of(s *Settings) reflect.Value {
	return reflect.ValueOf(s).Elem().FieldByIndex(f.index)
}

// eachSetting are the settings that change one by one. Mounts change by the volume, and where it came from never does.
var eachSetting = func() (out []setting) {
	for f := range reflect.TypeFor[Settings]().Fields() {
		if name, _, _ := strings.Cut(f.Tag.Get("json"), ","); name != "mounts" && name != "origin" {
			out = append(out, setting{name, f.Index})
		}
	}
	return out
}()

// content is what of a draft a release copies, with its variables as they were written.
type content struct {
	settings  Settings
	variables map[string]string
	login     *images.Login
	// moveTo is the node its volumes move to, nil when they stay where they are
	moveTo *Destination
}

// since is what c has otherwise than was, whose volumes are among held.
func (c content) since(was content, held []volumes.Volume) (out []StagedChange) {
	for _, f := range eachSetting {
		if !reflect.DeepEqual(f.of(&c.settings).Interface(), f.of(&was.settings).Interface()) {
			out = append(out, StagedChange{What: f.name, Kind: Changed})
		}
	}
	if !c.movedFrom(was) && !reflect.DeepEqual(c.login, was.login) {
		out = append(out, StagedChange{What: ChangedLogin, Kind: kindOf(was.login != nil, c.login != nil)})
	}
	if c.settings.Bucket() != nil {
		if !maps.Equal(c.variables, was.variables) {
			out = append(out, StagedChange{What: ChangedKey, Kind: Changed})
		}
	} else {
		out = append(out, variablesSince(c.variables, was.variables)...)
	}
	for _, v := range held {
		now, has := c.settings.Mounts.Path(v.ID)
		if before, had := was.settings.Mounts.Path(v.ID); had != has || now != before {
			out = append(out, StagedChange{What: ChangedVolume, Name: v.Name, Kind: kindOf(had, has), Volume: v.ID})
		}
	}
	if c.moveTo != nil && (was.moveTo == nil || was.moveTo.Node != c.moveTo.Node) {
		out = append(out, StagedChange{What: ChangedNode, Name: c.moveTo.Name, Kind: Changed})
	}
	return out
}

// variablesSince is what variables now are otherwise than they were, by name.
func variablesSince(now, were map[string]string) (out []StagedChange) {
	keys := maps.Clone(were)
	if keys == nil {
		keys = map[string]string{}
	}
	maps.Copy(keys, now)
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		value, has := now[key]
		if before, had := were[key]; had != has || value != before {
			out = append(out, StagedChange{What: ChangedVariable, Name: key, Kind: kindOf(had, has)})
		}
	}
	return out
}

// movedFrom reports whether c's image is on another registry than was's. A login is for one registry, so it's then part of
// the image's change.
func (c content) movedFrom(was content) bool {
	return images.RegistryOf(c.settings.Image) != images.RegistryOf(was.settings.Image)
}

// back is c with the changes, some of those since was, undone. A *validation.Error says why what's left can't be without them.
func (c content) back(was content, changes []StagedChange) (content, error) {
	moved := c.movedFrom(was)
	c.variables = maps.Clone(c.variables)
	var mounts volumes.Mounts
	for _, ch := range changes {
		switch ch.What {
		case ChangedLogin:
			c.login = was.login
		case ChangedVariable:
			if before, had := was.variables[ch.Name]; had {
				c.variables[ch.Name] = before
			} else {
				delete(c.variables, ch.Name)
			}
		case ChangedKey:
			c.variables = maps.Clone(was.variables)
		case ChangedNode:
			c.moveTo = was.moveTo
		case ChangedVolume:
			// All off first, as two may have changed places
			c.settings.Mounts = c.settings.Mounts.Without(ch.Volume)
			if path, had := was.settings.Mounts.Path(ch.Volume); had {
				mounts = append(mounts, volumes.Mount{Volume: ch.Volume, Path: path})
			}
		default:
			i := slices.IndexFunc(eachSetting, func(f setting) bool { return f.name == ch.What })
			eachSetting[i].of(&c.settings).Set(eachSetting[i].of(&was.settings))
			if ch.What == "image" && moved {
				c.login = was.login
			}
		}
	}
	var errs validation.Errors
	for _, m := range mounts {
		var problem string
		if c.settings.Mounts, problem = c.settings.Mounts.With(m.Volume, m.Path); problem != "" {
			errs.Add("volume", problem)
		}
	}
	c.settings = c.settings.normalize("", &errs)
	checkVariables(c.variables, &errs)
	return c, errs.Err()
}

// Discard is changes of a service's draft to discard, by their IDs, nil for all of them.
type Discard struct {
	Service uuid.UUID
	Changes []string
}

// TiedError means a change can't be discarded while another that goes with it stays.
type TiedError struct{ service, field, problem string }

func (e *TiedError) Error() string {
	field := e.field
	if field == "health" {
		field = "health check"
	}
	return fmt.Sprintf("%s's %s %s. Discard the change that goes with it too.", e.service, field, e.problem)
}

// Discard puts the drafts of the project's services back as they're deployed, in the changes only names, or with nil, in all
// of every one's, all or none. A change that's gone already is skipped. A service that was never deployed goes. It returns
// the project's services as they are then. ErrProjectNotFound is an unknown project, ErrNotFound a service that isn't the
// project's, ErrDeleting one being deleted, and a *TiedError a change that can't go alone.
func (s *Store) Discard(ctx context.Context, projectID uuid.UUID, only []Discard) ([]Service, error) {
	list, err := s.listOf(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if only == nil {
		for _, svc := range list {
			if svc.Staged && !svc.Deleting {
				only = append(only, Discard{Service: svc.ID})
			}
		}
	}
	at := func(d Discard) int {
		return slices.IndexFunc(list, func(svc Service) bool { return svc.ID == d.Service })
	}
	if slices.ContainsFunc(only, func(d Discard) bool { return at(d) < 0 }) {
		return nil, ErrNotFound
	}
	// Locked as deploying them all does, and before anything they lead to, so neither waits for the other
	slices.SortStableFunc(only, func(a, b Discard) int { return at(a) - at(b) })
	if err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := volumes.Hold(ctx, tx, projectID); err != nil {
			return err
		}
		for _, d := range only {
			if err := s.lockService(ctx, tx, d.Service); err != nil {
				return err
			}
		}
		for _, d := range only {
			if err := s.discard(ctx, tx, d); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return s.List(ctx, projectID)
}

// discard undoes the changes of the service's draft, whose row is locked in tx.
func (s *Store) discard(ctx context.Context, tx pgx.Tx, d Discard) error {
	svc, err := s.get(ctx, tx, d.Service)
	if err != nil {
		return err
	}
	changes := slices.DeleteFunc(slices.Clone(svc.Changes), func(c StagedChange) bool {
		return d.Changes != nil && !slices.Contains(d.Changes, c.ID())
	})
	if len(changes) == 0 {
		return nil
	}
	if changes[0].What == ChangedService {
		return s.forgetIn(ctx, tx, svc.Environment.ClusterID, svc.ID)
	}
	deployed := standing(svc.Live, svc.Latest)
	kept, err := s.releaseSecrets(ctx, tx, []uuid.UUID{deployed.ID})
	if err != nil {
		return err
	}
	draft, err := s.draftContent(ctx, tx, svc)
	if err != nil {
		return err
	}
	back, err := draft.back(kept[deployed.ID].content(*deployed), changes)
	if invalid, ok := errors.AsType[*validation.Error](err); ok {
		return &TiedError{svc.Name, invalid.Fields[0].Field, invalid.Fields[0].Message}
	} else if err != nil {
		return err
	}
	if err := saveSettings(ctx, tx, svc.ID, back.settings); err != nil {
		return err
	}
	if err := s.saveLogin(ctx, tx, svc.ID, back.login); err != nil {
		return err
	}
	var to *uuid.UUID
	if back.moveTo != nil {
		to = &back.moveTo.Node
	}
	if err := saveMove(ctx, tx, svc.ID, to); err != nil {
		return err
	}
	// Not checked for what they refer to, as that may be gone since they were deployed, which the service then says
	if err := s.replaceVariables(ctx, tx, svc.ID, svc.Environment.ID, back.variables); err != nil {
		return err
	}
	var added []uuid.UUID
	for _, c := range changes {
		if c.What == ChangedVolume && c.Kind == Added {
			added = append(added, c.Volume)
		}
	}
	return volumes.Return(ctx, tx, svc.ID, added)
}

// draftContent is what the service's draft has.
func (s *Store) draftContent(ctx context.Context, tx pgx.Tx, svc Service) (content, error) {
	vars, err := s.draftVariables(ctx, tx, []uuid.UUID{svc.ID})
	if err != nil {
		return content{}, err
	}
	var sealed []byte
	if err := tx.QueryRow(ctx, `SELECT login FROM service_settings WHERE service_id = $1`, svc.ID).Scan(&sealed); err != nil {
		return content{}, err
	}
	login, err := s.openLogin(svc.ID, sealed)
	return content{settings: svc.Settings, variables: vars[svc.ID], login: login, moveTo: svc.MoveTo}, err
}

// content is what the release, which has these secrets, copied from the draft. Once it's over, whether it moved the volumes
// shows in where they are.
func (r releaseSecrets) content(of Release) content {
	c := content{settings: of.Settings, variables: r.written, login: r.login}
	if !of.Status.Done() {
		c.moveTo = of.MoveTo
	}
	return c
}
