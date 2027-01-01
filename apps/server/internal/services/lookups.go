package services

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/velrod-dev/velrod/apps/server/internal/projects"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
)

// lookups are what the projects' variables can refer to, by project, as their services' drafts have them.
func (s *Store) lookups(ctx context.Context, q querier, projectIDs []uuid.UUID) (map[uuid.UUID]*lookup, error) {
	rows, _ := q.Query(ctx, `SELECT s.project_id, s.id, s.name, s.hostname, s.deleting, st.settings,
			coalesce((SELECT d.hostname FROM domains d WHERE d.service_id = s.id AND d.environment_id = e.id ORDER BY d.created_at, d.id LIMIT 1), '')
		FROM services s JOIN environments e ON e.project_id = s.project_id AND e.name = $2
			JOIN service_settings st ON st.service_id = s.id AND st.environment_id = e.id
		WHERE s.project_id = ANY($1)`, projectIDs, projects.Production)
	sources, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*source, error) {
		var src source
		var settings Settings
		err := row.Scan(&src.project, &src.id, &src.name, &src.hostname, &src.deleting, &settings, &src.domain)
		src.port = mainPort(settings.Ports)
		src.bucket = settings.Bucket() != nil
		return &src, err
	})
	if err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, len(sources))
	for i, src := range sources {
		ids[i] = src.id
	}
	written, err := s.draftVariables(ctx, q, ids)
	if err != nil {
		return nil, err
	}
	shared, err := s.sharedVariables(ctx, q, projectIDs)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]*lookup, len(projectIDs))
	for _, id := range projectIDs {
		out[id] = &lookup{services: map[string]*source{}, shared: shared[id], known: map[reference]string{}}
	}
	for _, src := range sources {
		src.written = written[src.id]
		out[src.project].services[src.hostname] = src
	}
	return out, nil
}

// deployedLookup is what the variables of the release that begins can refer to: what each service's release on its way has,
// or else its live one, or its draft until it has either. own is the release's service, which has what that release does,
// whichever others there are of it.
func (s *Store) deployedLookup(ctx context.Context, tx pgx.Tx, project uuid.UUID, begins Release) (l *lookup, own *source, err error) {
	all, err := s.lookups(ctx, tx, []uuid.UUID{project})
	if err != nil {
		return nil, nil, err
	}
	l = all[project]
	var ids, releaseIDs []uuid.UUID
	for _, src := range l.services {
		ids = append(ids, src.id)
	}
	live, latest, err := s.currentReleases(ctx, tx, ids)
	if err != nil {
		return nil, nil, err
	}
	for _, src := range l.services {
		src.release = standing(live[src.id], latest[src.id])
		if src.id == begins.ServiceID {
			own, src.release = src, &begins
		}
		if src.release != nil {
			releaseIDs = append(releaseIDs, src.release.ID)
		}
	}
	kept, err := s.releaseSecrets(ctx, tx, releaseIDs)
	if err != nil {
		return nil, nil, err
	}
	for _, src := range l.services {
		if r := src.release; r != nil {
			src.port, src.written, src.variables = mainPort(r.Settings.Ports), kept[r.ID].written, kept[r.ID].variables
		}
	}
	return l, own, nil
}

// checkReferences checks that every reference of the service's draft, whose variables these are, leads to a value, as it's
// saved in tx. A *validation.Error names each that doesn't.
func (s *Store) checkReferences(ctx context.Context, tx pgx.Tx, id uuid.UUID, vars map[string]string) error {
	if !refer(vars) {
		return nil
	}
	var project uuid.UUID
	var hostname string
	if err := tx.QueryRow(ctx, `SELECT project_id, hostname FROM services WHERE id = $1`, id).Scan(&project, &hostname); err != nil {
		return err
	}
	// Checks in a project take turns, so two saves at once can't each lead to what the other had before
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('references:' || $1::text, 0))`, project); err != nil {
		return err
	}
	all, err := s.lookups(ctx, tx, []uuid.UUID{project})
	if err != nil {
		return err
	}
	l := all[project]
	_, errs := l.variablesOf(l.services[hostname])
	return errs.Err()
}

// awaiting is why a release doesn't begin yet: these services, which its variables refer to, are on their way.
type awaiting struct{ services []string }

func (a *awaiting) Error() string { return prose.JoinAnd(a.services) + " must deploy first" }

// fillIn fills in the references in the variables of the release r is of, as its deploy begins in tx, with what the services
// they name have by now. It returns an *awaiting while one of them is on its way. What it can't fill in is r's problem, for
// its deploy to end with. A release of an earlier one's variables has them filled in already.
func (s *Store) fillIn(ctx context.Context, tx pgx.Tx, r *run, project, id uuid.UUID) error {
	kept, err := s.releaseSecrets(ctx, tx, []uuid.UUID{id})
	if err != nil || kept[id].variables != nil {
		return err
	}
	begins, err := release(ctx, tx, id)
	if err != nil {
		return err
	}
	l, own, err := s.deployedLookup(ctx, tx, project, begins)
	if err != nil {
		return err
	}
	if names := l.awaited(own); len(names) > 0 {
		return &awaiting{names}
	}
	filled, errs := l.variablesOf(own)
	if why := unfilled(errs); why != "" {
		r.problem = &failure{why}
		return nil
	}
	for _, u := range l.used(own) {
		if u.release == nil {
			r.absent = append(r.absent, u.name)
		}
	}
	_, err = tx.Exec(ctx, `UPDATE releases SET variables = $2, draft_variables = $3 WHERE id = $1`, id,
		s.sealAs(filled, releaseLabel(id, "variables")), s.sealAs(sealedDraft{own.written, l.taken(own)}, releaseLabel(id, "draft-variables")))
	return err
}
