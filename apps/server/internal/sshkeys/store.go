package sshkeys

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/secrets"
)

// privateKeyLabel ties sealed private keys to their column, so no other secret can stand in.
const privateKeyLabel = "ssh_keys.private_key"

// ErrNoKey means Velrod's SSH key hasn't been created yet.
var ErrNoKey = errors.New("velrod has no SSH key yet")

// Store keeps Velrod's SSH key in Postgres, with the private key encrypted by box.
type Store struct {
	pool *pgxpool.Pool
	box  *secrets.Box
}

// NewStore returns a Store backed by pool.
func NewStore(pool *pgxpool.Pool, box *secrets.Box) *Store {
	return &Store{pool: pool, box: box}
}

// Get returns the public half of Velrod's key, or ErrNoKey if it hasn't been created.
func (s *Store) Get(ctx context.Context) (Key, error) {
	var k Key
	err := s.pool.QueryRow(ctx, `SELECT id, public_key, created_at FROM ssh_keys`).
		Scan(&k.ID, &k.PublicKey, &k.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Key{}, ErrNoKey
	}
	if err != nil {
		return Key{}, err
	}
	pub, err := parsePublicKey(k.PublicKey)
	if err != nil {
		return Key{}, err
	}
	k.Fingerprint = ssh.FingerprintSHA256(pub)
	return k, nil
}

// Signer returns Velrod's key for SSH logins. It fails if the private key can't be decrypted
// with the current encryption key, or doesn't match the stored public key.
func (s *Store) Signer(ctx context.Context) (ssh.Signer, error) {
	var line string
	var sealed []byte
	err := s.pool.QueryRow(ctx, `SELECT public_key, private_key FROM ssh_keys`).Scan(&line, &sealed)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNoKey
	}
	if err != nil {
		return nil, err
	}

	pemBytes, err := s.box.Open(sealed, privateKeyLabel)
	if err != nil {
		return nil, fmt.Errorf("open Velrod's SSH private key: %s must be the key that was set when the SSH key was created: %w", secrets.KeyEnv, err)
	}
	signer, err := ssh.ParsePrivateKey(pemBytes)
	if err != nil {
		return nil, fmt.Errorf("parse Velrod's SSH private key: %w", err)
	}
	pub, err := parsePublicKey(line)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(signer.PublicKey().Marshal(), pub.Marshal()) {
		return nil, errors.New("velrod's SSH private key doesn't match its public key")
	}
	return signer, nil
}

// Ensure returns Velrod's key, creating it the first time, and reports whether it did.
// It also opens the private key, so a changed encryption key stops the server at startup
// rather than at the first SSH login.
func (s *Store) Ensure(ctx context.Context) (Key, bool, error) {
	created := false
	k, err := s.Get(ctx)
	if errors.Is(err, ErrNoKey) {
		if created, err = s.create(ctx); err != nil {
			return Key{}, false, err
		}
		k, err = s.Get(ctx)
	}
	if err != nil {
		return Key{}, false, err
	}
	if _, err := s.Signer(ctx); err != nil {
		return Key{}, false, err
	}
	return k, created, nil
}

// create stores a new key unless one exists. When two processes race, the single-key index
// keeps the first and the other insert does nothing.
func (s *Store) create(ctx context.Context) (bool, error) {
	line, pemBytes, err := generate()
	if err != nil {
		return false, err
	}
	tag, err := s.pool.Exec(ctx,
		`INSERT INTO ssh_keys (public_key, private_key) VALUES ($1, $2) ON CONFLICT DO NOTHING`,
		line, s.box.Seal(pemBytes, privateKeyLabel))
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

func parsePublicKey(line string) (ssh.PublicKey, error) {
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil {
		return nil, fmt.Errorf("parse Velrod's SSH public key: %w", err)
	}
	return pub, nil
}
