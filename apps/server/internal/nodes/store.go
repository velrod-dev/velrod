package nodes

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	// ErrNameTaken means another node already has the submitted name.
	ErrNameTaken = errors.New("a node with this name already exists")
	// ErrAddressTaken means another node already uses the submitted address and port.
	ErrAddressTaken = errors.New("a node at this address and SSH port already exists")
)

// Store keeps nodes in Postgres.
type Store struct {
	pool *pgxpool.Pool
}

// NewStore returns a Store backed by pool.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

const nodeColumns = "id, name, address, ssh_port, ssh_user, created_at"

func scanNode(row pgx.CollectableRow) (Node, error) {
	var m Node
	err := row.Scan(&m.ID, &m.Name, &m.Address, &m.SSHPort, &m.SSHUser, &m.CreatedAt)
	return m, err
}

// Create validates n and stores it. Invalid input returns a *ValidationError, and a clash
// with an existing node returns ErrNameTaken or ErrAddressTaken.
func (s *Store) Create(ctx context.Context, n New) (Node, error) {
	n, err := n.normalize()
	if err != nil {
		return Node{}, err
	}

	rows, _ := s.pool.Query(ctx,
		`INSERT INTO nodes (name, address, ssh_port, ssh_user) VALUES ($1, $2, $3, $4)
		 RETURNING `+nodeColumns,
		n.Name, n.Address, n.SSHPort, n.SSHUser)
	m, err := pgx.CollectExactlyOneRow(rows, scanNode)
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == "23505" {
		switch pgErr.ConstraintName {
		case "nodes_name_key":
			return Node{}, ErrNameTaken
		case "nodes_address_ssh_port_key":
			return Node{}, ErrAddressTaken
		}
	}
	return m, err
}

// List returns every node, oldest first.
func (s *Store) List(ctx context.Context) ([]Node, error) {
	rows, _ := s.pool.Query(ctx, `SELECT `+nodeColumns+` FROM nodes ORDER BY created_at, id`)
	return pgx.CollectRows(rows, scanNode)
}
