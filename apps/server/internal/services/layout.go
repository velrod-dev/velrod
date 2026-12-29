package services

import (
	"context"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/velrod-dev/velrod/apps/server/internal/validation"
)

// Position is where a service's card sits on its project's canvas, in pixels from the canvas' origin, snapped to a
// 16 px grid.
type Position struct {
	X int
	Y int
}

// Placement is a move of one service's card on its project's canvas.
type Placement struct {
	ServiceID uuid.UUID
	Position  Position
}

// The canvas' grid and card sizes, which placement and the dashboard share: cards are 18 by 13 rem, with gaps between them that
// the lines show in, and below them, their volumes.
const (
	layoutGrid   = 16
	cardWidth    = 288
	cardHeight   = 208
	columnGap    = 64
	rowGap       = 96
	layoutCols   = 3
	minLayoutPos = -1_000_000
	maxLayoutPos = 1_000_000
	maxLayout    = 500
)

// firstFree returns the first spot in the canvas' grid that keeps clear of every service already placed: row by row,
// three across, from the canvas' origin.
func firstFree(occupied []Position) Position {
	strideX, strideY := cardWidth+columnGap, cardHeight+rowGap
	for cell := 0; ; cell++ {
		p := Position{X: cell % layoutCols * strideX, Y: cell / layoutCols * strideY}
		if !slices.ContainsFunc(occupied, func(o Position) bool {
			return max(p.X-o.X, o.X-p.X) < strideX && max(p.Y-o.Y, o.Y-p.Y) < strideY
		}) {
			return p
		}
	}
}

func checkPosition(prefix string, p Position, errs *validation.Errors) {
	message := fmt.Sprintf("must be a multiple of %d between %d and %d", layoutGrid, minLayoutPos, maxLayoutPos)
	if p.X < minLayoutPos || p.X > maxLayoutPos || p.X%layoutGrid != 0 {
		errs.Add(prefix+"x", message)
	}
	if p.Y < minLayoutPos || p.Y > maxLayoutPos || p.Y%layoutGrid != 0 {
		errs.Add(prefix+"y", message)
	}
}

func scanPosition(row pgx.CollectableRow) (Position, error) {
	var p Position
	err := row.Scan(&p.X, &p.Y)
	return p, err
}

// SetLayout saves where the named services of the project sit on its canvas, all or none. A card being deleted can still
// move, since its position harms nothing. Invalid input returns a *validation.Error naming each bad or unknown service
// by its place in the list; an unknown project ErrProjectNotFound.
func (s *Store) SetLayout(ctx context.Context, projectID uuid.UUID, placements []Placement) error {
	var errs validation.Errors
	if len(placements) > maxLayout {
		errs.Add("items", fmt.Sprintf("can have at most %d positions", maxLayout))
	}
	ids := make([]uuid.UUID, len(placements))
	xs := make([]int32, len(placements))
	ys := make([]int32, len(placements))
	seen := make(map[uuid.UUID]bool, len(placements))
	for i, p := range placements {
		prefix := fmt.Sprintf("items[%d].", i)
		if seen[p.ServiceID] {
			errs.Add(prefix+"serviceId", "is listed already")
		}
		seen[p.ServiceID] = true
		checkPosition(prefix, p.Position, &errs)
		ids[i], xs[i], ys[i] = p.ServiceID, int32(p.Position.X), int32(p.Position.Y)
	}
	if err := errs.Err(); err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM projects WHERE id = $1)`, projectID).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return ErrProjectNotFound
	}
	rows, _ := tx.Query(ctx, `UPDATE services s SET canvas_x = v.x, canvas_y = v.y
		FROM unnest($2::uuid[], $3::integer[], $4::integer[]) AS v(id, x, y)
		WHERE s.id = v.id AND s.project_id = $1
		RETURNING s.id`, projectID, ids, xs, ys)
	moved, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	for i, id := range ids {
		if !slices.Contains(moved, id) {
			errs.Add(fmt.Sprintf("items[%d].serviceId", i), "doesn't match any of the project's services")
		}
	}
	if err := errs.Err(); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
