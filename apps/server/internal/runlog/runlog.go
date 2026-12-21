// Package runlog keeps the logs of runs, such as the node checks and setup: the lines a worker writes as it goes,
// for people to follow live.
package runlog

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Level is how a line reads: progress, or how something came out.
type Level string

const (
	Info    Level = "info"
	Success Level = "success"
	Warning Level = "warning"
	Error   Level = "error"
)

// Line is one line of a run's log.
type Line struct {
	ID int64
	// NodeID is uuid.Nil for lines about the whole run
	NodeID  uuid.UUID
	Time    time.Time
	Level   Level
	Message string
}

// Logger records what a run does as it goes. nodeID is uuid.Nil for lines about the whole run. It's safe to call
// from one goroutine per node at once.
type Logger func(nodeID uuid.UUID, level Level, message string)

// Table is a run log's table, with id, run_id, node_id, created_at, level and message columns.
type Table string

func (t Table) ident() string { return pgx.Identifier{string(t)}.Sanitize() }

// Writer returns a Logger that appends to the run's log. It writes one line at a time, so each line commits before
// the next gets its ID, and a reader following the IDs can't skip one. A line that can't be written is dropped, since
// what the run records elsewhere still says what happened.
func (t Table) Writer(ctx context.Context, pool *pgxpool.Pool, runID uuid.UUID) Logger {
	var mu sync.Mutex
	return func(nodeID uuid.UUID, level Level, message string) {
		mu.Lock()
		defer mu.Unlock()
		var node *uuid.UUID
		if nodeID != uuid.Nil {
			node = &nodeID
		}
		// Commands print any bytes, and Postgres takes neither a NUL nor what isn't UTF-8
		message = strings.ToValidUTF8(strings.ReplaceAll(message, "\x00", "\uFFFD"), "\uFFFD")
		if _, err := pool.Exec(ctx, `INSERT INTO `+t.ident()+` (run_id, node_id, level, message) VALUES ($1, $2, $3, $4)`,
			runID, node, level, message); err != nil {
			slog.Warn("couldn't write a log line", "table", string(t), "run", runID, "err", err)
		}
	}
}

// Read returns up to limit lines of the run's log, oldest first, starting after the line with ID after.
func (t Table) Read(ctx context.Context, pool *pgxpool.Pool, runID uuid.UUID, after int64, limit int) ([]Line, error) {
	rows, _ := pool.Query(ctx, `SELECT id, coalesce(node_id, '00000000-0000-0000-0000-000000000000'), created_at, level, message
		FROM `+t.ident()+` WHERE run_id = $1 AND id > $2 ORDER BY id LIMIT $3`, runID, after, limit)
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Line, error) {
		var l Line
		err := row.Scan(&l.ID, &l.NodeID, &l.Time, &l.Level, &l.Message)
		return l, err
	})
}
