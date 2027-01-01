package services

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/velrod-dev/velrod/apps/server/internal/projects"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
)

// Variable is a variable as submitted for a service's whole set: one with no Value keeps the one it has, so a form
// that shows values masked can send the set back unrevealed.
type Variable struct {
	Key   string
	Value *string
}

// Variables returns the service's variables, as its draft has them, or ErrNotFound.
func (s *Store) Variables(ctx context.Context, id uuid.UUID) (map[string]string, error) {
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM services WHERE id = $1)`, id).Scan(&exists); err != nil {
		return nil, err
	} else if !exists {
		return nil, ErrNotFound
	}
	all, err := s.draftVariables(ctx, s.pool, []uuid.UUID{id})
	return all[id], err
}

// SetVariables makes the service's variables the ones given, in its draft: each without a value keeps the one it has,
// and each not given goes. Invalid input, such as a reference to what isn't there, returns a *validation.Error, a service
// being deleted ErrDeleting, and a bucket ErrBucketVariables.
func (s *Store) SetVariables(ctx context.Context, id uuid.UUID, items []Variable) (map[string]string, error) {
	return s.changeVariables(ctx, id, byHand(func(current map[string]string, errs *validation.Errors) map[string]string {
		return merged(current, items, errs)
	}))
}

// AddVariables gives the service's draft the variables, in place of any of their names, and leaves the rest, as SetVariables
// does, and returns all it then has.
func (s *Store) AddVariables(ctx context.Context, id uuid.UUID, items []Variable) (map[string]string, error) {
	return s.changeVariables(ctx, id, byHand(func(current map[string]string, errs *validation.Errors) map[string]string {
		for key := range current {
			if !slices.ContainsFunc(items, func(v Variable) bool { return v.Key == key }) {
				items = append(items, Variable{Key: key})
			}
		}
		return merged(current, items, errs)
	}))
}

// variablesChange is what becomes of the current variables of a service's draft, which has the settings.
type variablesChange func(settings Settings, current map[string]string, errs *validation.Errors) (map[string]string, error)

// byHand is a change people make, which a bucket takes none of.
func byHand(change func(current map[string]string, errs *validation.Errors) map[string]string) variablesChange {
	return func(settings Settings, current map[string]string, errs *validation.Errors) (map[string]string, error) {
		if settings.Bucket() != nil {
			return nil, ErrBucketVariables
		}
		return change(current, errs), nil
	}
}

// changeVariables makes the variables of the service's draft what change makes of them, checked, and returns them.
func (s *Store) changeVariables(ctx context.Context, id uuid.UUID, change variablesChange) (map[string]string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Locked before they're read, so of two saves at once the second keeps what the first set
	if err := s.lockService(ctx, tx, id); err != nil {
		return nil, err
	}
	all, err := s.draftVariables(ctx, tx, []uuid.UUID{id})
	if err != nil {
		return nil, err
	}
	var envID uuid.UUID
	var settings Settings
	if err := tx.QueryRow(ctx, `SELECT environment_id, settings FROM service_settings WHERE service_id = $1`, id).Scan(&envID, &settings); err != nil {
		return nil, err
	}
	var errs validation.Errors
	next, err := change(settings, all[id], &errs)
	if err != nil {
		return nil, err
	}
	if err := checkDatabase(ctx, tx, id, settings, all[id], next, &errs); err != nil {
		return nil, err
	}
	if err := errs.Err(); err != nil {
		return nil, err
	}
	if err := s.replaceVariables(ctx, tx, id, envID, next); err != nil {
		return nil, err
	}
	if err := s.checkReferences(ctx, tx, id, next); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE service_settings SET updated_at = now() WHERE service_id = $1`, id); err != nil {
		return nil, err
	}
	return next, tx.Commit(ctx)
}

// merged are the variables that items make of the current ones, checked: each without a value keeps the one it has.
func merged(current map[string]string, items []Variable, errs *validation.Errors) map[string]string {
	next := make(map[string]string, len(items))
	for _, v := range items {
		_, twice := next[v.Key]
		switch value, had := current[v.Key]; {
		case twice:
			errs.Add("variables."+v.Key, "is listed twice")
		case v.Value != nil:
			next[v.Key] = *v.Value
		case had:
			next[v.Key] = value
		default:
			errs.Add("variables."+v.Key, "is new, so it needs a value")
		}
	}
	checkVariables(next, errs)
	return next
}

// SharedVariables returns the project's own variables, which its services' refer to, or ErrProjectNotFound.
func (s *Store) SharedVariables(ctx context.Context, projectID uuid.UUID) (map[string]string, error) {
	all, err := s.sharedVariables(ctx, s.pool, []uuid.UUID{projectID})
	if err == nil && all[projectID] == nil {
		err = ErrProjectNotFound
	}
	return all[projectID], err
}

// SetSharedVariables makes the project's own variables the ones given, as SetVariables does a service's. They refer to no
// others, and a service whose variables refer to one gets its new value with its next deploy.
func (s *Store) SetSharedVariables(ctx context.Context, projectID uuid.UUID, items []Variable) (map[string]string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	envID, _, err := lockProject(ctx, tx, projectID)
	if err != nil {
		return nil, err
	}
	current, err := s.sharedVariables(ctx, tx, []uuid.UUID{projectID})
	if err != nil {
		return nil, err
	}
	var errs validation.Errors
	next := merged(current[projectID], items, &errs)
	for _, key := range slices.Sorted(maps.Keys(next)) {
		if strings.Contains(next[key], referenceStart) {
			errs.Add("variables."+key, "can't refer to another variable, as services' variables refer to it")
		}
	}
	if err := errs.Err(); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM project_variables WHERE environment_id = $1`, envID); err != nil {
		return nil, err
	}
	rows := make([][]any, 0, len(next))
	for k, v := range next {
		rows = append(rows, []any{envID, k, s.box.Seal([]byte(v), sharedLabel(envID, k))})
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"project_variables"}, []string{"environment_id", "key", "value"}, pgx.CopyFromRows(rows)); err != nil {
		return nil, fmt.Errorf("store the project's variables: %w", err)
	}
	return next, tx.Commit(ctx)
}

// sharedVariables reads the projects' own variables, by project, with none listed for a project that doesn't exist.
func (s *Store) sharedVariables(ctx context.Context, q querier, projectIDs []uuid.UUID) (map[uuid.UUID]map[string]string, error) {
	rows, _ := q.Query(ctx, `SELECT e.project_id, e.id, v.key, v.value FROM environments e LEFT JOIN project_variables v ON v.environment_id = e.id
		WHERE e.project_id = ANY($1) AND e.name = $2`, projectIDs, projects.Production)
	out := map[uuid.UUID]map[string]string{}
	var project, env uuid.UUID
	var key *string
	var sealed []byte
	_, err := pgx.ForEachRow(rows, []any{&project, &env, &key, &sealed}, func() error {
		if out[project] == nil {
			out[project] = map[string]string{}
		}
		if key == nil {
			return nil
		}
		plain, err := s.box.Open(sealed, sharedLabel(env, *key))
		out[project][*key] = string(plain)
		return err
	})
	return out, err
}

// replaceVariables stores the variables, sealed, as all the service has, in tx.
func (s *Store) replaceVariables(ctx context.Context, tx pgx.Tx, id, envID uuid.UUID, vars map[string]string) error {
	if _, err := tx.Exec(ctx, `DELETE FROM service_variables WHERE service_id = $1`, id); err != nil {
		return err
	}
	rows := make([][]any, 0, len(vars))
	for k, v := range vars {
		rows = append(rows, []any{id, envID, k, s.box.Seal([]byte(v), variableLabel(id, k))})
	}
	_, err := tx.CopyFrom(ctx, pgx.Identifier{"service_variables"}, []string{"service_id", "environment_id", "key", "value"}, pgx.CopyFromRows(rows))
	if err != nil {
		return fmt.Errorf("store the variables: %w", err)
	}
	return nil
}
