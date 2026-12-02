package machines

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	// ErrNameTaken means another machine already has the submitted name.
	ErrNameTaken = errors.New("a machine with this name already exists")
	// ErrAddressTaken means another machine already uses the submitted address and port.
	ErrAddressTaken = errors.New("a machine at this address and SSH port already exists")
)

// Store keeps machines in Postgres.
type Store struct {
	pool *pgxpool.Pool
}

// NewStore returns a Store backed by pool.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

const machineColumns = "id, name, address, ssh_port, ssh_user, created_at"

func scanMachine(row pgx.CollectableRow) (Machine, error) {
	var m Machine
	err := row.Scan(&m.ID, &m.Name, &m.Address, &m.SSHPort, &m.SSHUser, &m.CreatedAt)
	return m, err
}

// Create validates n and stores it. Invalid input returns a *ValidationError, and a clash
// with an existing machine returns ErrNameTaken or ErrAddressTaken.
func (s *Store) Create(ctx context.Context, n New) (Machine, error) {
	n, err := n.normalize()
	if err != nil {
		return Machine{}, err
	}

	rows, _ := s.pool.Query(ctx,
		`INSERT INTO machines (name, address, ssh_port, ssh_user) VALUES ($1, $2, $3, $4)
		 RETURNING `+machineColumns,
		n.Name, n.Address, n.SSHPort, n.SSHUser)
	m, err := pgx.CollectExactlyOneRow(rows, scanMachine)
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == "23505" {
		switch pgErr.ConstraintName {
		case "machines_name_key":
			return Machine{}, ErrNameTaken
		case "machines_address_ssh_port_key":
			return Machine{}, ErrAddressTaken
		}
	}
	return m, err
}

// List returns every machine, oldest first.
func (s *Store) List(ctx context.Context) ([]Machine, error) {
	rows, _ := s.pool.Query(ctx, `SELECT `+machineColumns+` FROM machines ORDER BY created_at, id`)
	return pgx.CollectRows(rows, scanMachine)
}
