// Package sshkeys manages Velrod's own SSH key pair, which it logs in to machines with.
// The public half goes into each machine's authorized_keys; the private half is stored
// encrypted and never leaves the server.
package sshkeys

import (
	"crypto/ed25519"
	"encoding/pem"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
)

// comment ends the authorized_keys line, so people can tell Velrod's key apart from theirs.
const comment = "velrod"

// Key is Velrod's SSH key, without its private half.
type Key struct {
	ID uuid.UUID
	// PublicKey is one authorized_keys line, for example "ssh-ed25519 AAAA... velrod".
	PublicKey string
	// Fingerprint is the SHA256 fingerprint, as ssh-keygen -l prints it.
	Fingerprint string
	CreatedAt   time.Time
}

// generate creates an Ed25519 key pair. It returns the public key as an authorized_keys
// line and the private key in OpenSSH PEM format.
func generate() (string, []byte, error) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		return "", nil, err
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		return "", nil, err
	}
	block, err := ssh.MarshalPrivateKey(priv, comment)
	if err != nil {
		return "", nil, err
	}
	line := strings.TrimSuffix(string(ssh.MarshalAuthorizedKey(sshPub)), "\n") + " " + comment
	return line, pem.EncodeToMemory(block), nil
}
