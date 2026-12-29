package volumes

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// historyKept is how long Velrod keeps what volumes held, the longest Range.
const historyKept = 7 * 24 * time.Hour

// Range is how far back a volume's history goes.
type Range string

// ranges are how long each Range is, and the step it has one reading of at most, no shorter than Velrod reads them by.
var ranges = map[Range]struct{ span, step time.Duration }{
	"1h":  {time.Hour, lookEvery},
	"6h":  {6 * time.Hour, lookEvery},
	"24h": {24 * time.Hour, lookEvery},
	"7d":  {historyKept, time.Hour},
}

// ErrUnknownRange means a volume's history was asked for over a range Velrod doesn't offer.
var ErrUnknownRange = errors.New("unknown range")

// History is what a volume held from From to To, the latest reading of each Step, oldest first.
type History struct {
	Range    Range
	Step     time.Duration
	From, To time.Time
	Readings []Reading
}

// Reading is how many bytes a volume held at a time.
type Reading struct {
	At   time.Time
	Used int64
}

// History returns what the volume held over the range that ends now. ErrNotFound is an unknown volume.
func (s *Store) History(ctx context.Context, id uuid.UUID, r Range, now time.Time) (History, error) {
	of, ok := ranges[r]
	if !ok {
		return History{}, ErrUnknownRange
	}
	if _, err := s.Get(ctx, id); err != nil {
		return History{}, err
	}
	h := History{Range: r, Step: of.step, From: now.Add(-of.span), To: now}
	rows, _ := s.pool.Query(ctx, `SELECT at, used FROM (
			SELECT DISTINCT ON (step) date_bin($4, at, 'epoch') step, at, used FROM volume_samples WHERE volume_id = $1 AND at >= $2 AND at <= $3 ORDER BY step, at DESC
		) latest ORDER BY at`, id, h.From, h.To, h.Step)
	var err error
	h.Readings, err = pgx.CollectRows(rows, pgx.RowToStructByPos[Reading])
	return h, err
}
