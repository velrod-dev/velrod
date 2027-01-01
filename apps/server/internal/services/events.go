package services

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/velrod-dev/velrod/apps/server/internal/actor"
)

// EventKind is what happened to a service.
type EventKind string

const (
	EventDeployed        EventKind = "deployed"
	EventDeployFailed    EventKind = "deploy_failed"
	EventDeployCancelled EventKind = "deploy_cancelled"
	EventRestarted       EventKind = "restarted"
	EventStopped         EventKind = "stopped"
	EventStarted         EventKind = "started"
	// EventReplicaCrashed is a replica that stopped on its own and was started again, and EventReplicaOutOfMemory one
	// that used all its memory and was stopped for it
	EventReplicaCrashed     EventKind = "replica_crashed"
	EventReplicaOutOfMemory EventKind = "replica_out_of_memory"
	// EventKeysRevoked is a bucket's old keys revoked
	EventKeysRevoked EventKind = "keys_revoked"
)

// Event is something that happened to a service: what someone did, how a deploy ended, or what a replica did.
type Event struct {
	ID      uuid.UUID
	At      time.Time
	Kind    EventKind
	Message string
	// Release is the number of the release it's about, 0 for none
	Release int
	// Actor is who did it, the zero Actor for what Velrod or the cluster did on its own
	Actor actor.Actor
}

// eventsKept is how long a service's events are kept.
const eventsKept = 30 * 24 * time.Hour

type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// record adds the event to the service's feed, and lets go of its events older than eventsKept.
func record(ctx context.Context, db execer, serviceID, envID uuid.UUID, e Event) error {
	var release *int
	if e.Release > 0 {
		release = &e.Release
	}
	at := e.At
	if at.IsZero() {
		at = time.Now()
	}
	if _, err := db.Exec(ctx, `INSERT INTO service_events (service_id, environment_id, at, kind, message, release_number, actor_id, actor_name)
		SELECT $1, $2, $3, $4, $5, $6, $7, NULLIF($8, '') WHERE EXISTS (SELECT 1 FROM services WHERE id = $1)`,
		serviceID, envID, at, e.Kind, e.Message, release, e.Actor.ID, e.Actor.Name); err != nil {
		return err
	}
	_, err := db.Exec(ctx, `DELETE FROM service_events WHERE service_id = $1 AND at < $2`, serviceID, at.Add(-eventsKept))
	return err
}

// ErrEventNotFound means the service has no event with the ID.
var ErrEventNotFound = errors.New("the event doesn't exist")

// DeleteEvent deletes one of the service's events, or returns ErrEventNotFound.
func (s *Store) DeleteEvent(ctx context.Context, serviceID, id uuid.UUID) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM service_events WHERE id = $1 AND service_id = $2`, id, serviceID)
	if err == nil && tag.RowsAffected() == 0 {
		err = ErrEventNotFound
	}
	return err
}

// ClearEvents deletes every event of the service, or returns ErrNotFound for an unknown one.
func (s *Store) ClearEvents(ctx context.Context, serviceID uuid.UUID) error {
	if _, err := s.Get(ctx, serviceID); err != nil {
		return err
	}
	_, err := s.pool.Exec(ctx, `DELETE FROM service_events WHERE service_id = $1`, serviceID)
	return err
}

// Events returns the service's events of the last eventsKept, newest first, at most limit.
func (s *Store) Events(ctx context.Context, serviceID uuid.UUID, limit int) ([]Event, error) {
	svc, err := s.Get(ctx, serviceID)
	if err != nil {
		return nil, err
	}
	rows, _ := s.pool.Query(ctx, `SELECT id, at, kind, message, coalesce(release_number, 0), actor_id, coalesce(actor_name, '')
		FROM service_events WHERE service_id = $1 AND environment_id = $2 AND at >= $3 ORDER BY at DESC, id DESC LIMIT $4`,
		serviceID, svc.Environment.ID, time.Now().Add(-eventsKept), limit)
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Event, error) {
		var e Event
		err := row.Scan(&e.ID, &e.At, &e.Kind, &e.Message, &e.Release, &e.Actor.ID, &e.Actor.Name)
		return e, err
	})
}
