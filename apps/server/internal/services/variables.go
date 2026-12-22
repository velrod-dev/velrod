package services

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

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
	if err != nil {
		return nil, err
	}
	if all[id] == nil {
		return map[string]string{}, nil
	}
	return all[id], nil
}

// SetVariables makes the service's variables the ones given, in its draft: each without a value keeps the one it has,
// and each not given goes. Invalid input returns a *validation.Error, and a service being deleted ErrDeleting.
func (s *Store) SetVariables(ctx context.Context, id uuid.UUID, items []Variable) (map[string]string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Locked before they're read, so of two saves at once the second keeps what the first set
	if err := s.lockService(ctx, tx, id); err != nil {
		return nil, err
	}
	current, err := s.variablesIn(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	next := make(map[string]string, len(items))
	var errs validation.Errors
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
	checkVariables(next, &errs)
	if err := errs.Err(); err != nil {
		return nil, err
	}
	var envID uuid.UUID
	if err := tx.QueryRow(ctx, `SELECT environment_id FROM service_settings WHERE service_id = $1`, id).Scan(&envID); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM service_variables WHERE service_id = $1`, id); err != nil {
		return nil, err
	}
	if err := s.writeVariables(ctx, tx, id, envID, next); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE service_settings SET updated_at = now() WHERE service_id = $1`, id); err != nil {
		return nil, err
	}
	return next, tx.Commit(ctx)
}

// writeVariables stores the variables, sealed, in tx.
func (s *Store) writeVariables(ctx context.Context, tx pgx.Tx, id, envID uuid.UUID, vars map[string]string) error {
	if len(vars) == 0 {
		return nil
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
