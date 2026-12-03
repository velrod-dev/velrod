// Package secrets encrypts values Velrod stores in the database, such as its SSH private key.
// The key lives outside the database, in VELROD_ENCRYPTION_KEY, so a leaked database dump or
// backup doesn't expose them.
package secrets

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"
)

// KeyEnv names the environment variable that holds the encryption key.
const KeyEnv = "VELROD_ENCRYPTION_KEY"

// KeySize is the length of the encryption key in bytes, which selects AES-256.
const KeySize = 32

// version is the first byte of every sealed value, so the format can change later.
const version byte = 1

// ErrDecrypt means a sealed value can't be opened: it was sealed with another key or for
// another purpose, or it was altered.
var ErrDecrypt = errors.New("can't decrypt: the encryption key is different or the data was changed")

// Box seals and opens values with one key, using AES-256-GCM with random nonces.
type Box struct {
	aead cipher.AEAD
}

// New returns a Box that uses key, which must be KeySize bytes.
func New(key []byte) (*Box, error) {
	if len(key) != KeySize {
		return nil, fmt.Errorf("encryption key must be %d bytes, got %d", KeySize, len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	return &Box{aead: aead}, nil
}

// FromEnv returns a Box using the base64 key in VELROD_ENCRYPTION_KEY. Errors never include
// the key itself.
func FromEnv() (*Box, error) {
	const howTo = "generate one with: openssl rand -base64 32"
	raw := strings.TrimSpace(os.Getenv(KeyEnv))
	if raw == "" {
		return nil, fmt.Errorf("%s is not set; %s", KeyEnv, howTo)
	}
	key, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		return nil, fmt.Errorf("%s is not valid base64; %s", KeyEnv, howTo)
	}
	if len(key) != KeySize {
		return nil, fmt.Errorf("%s must be %d bytes once decoded, got %d; %s", KeyEnv, KeySize, len(key), howTo)
	}
	return New(key)
}

// Seal encrypts plaintext. label says what the value is, such as "ssh_keys.private_key",
// and Open must be given the same label, so a value sealed for one purpose can't be passed
// off as another.
func (b *Box) Seal(plaintext []byte, label string) []byte {
	return b.aead.Seal([]byte{version}, nil, plaintext, additionalData(label))
}

// Open decrypts a value from Seal. It returns ErrDecrypt if the key or label differ, or the
// value was altered.
func (b *Box) Open(sealed []byte, label string) ([]byte, error) {
	if len(sealed) == 0 || sealed[0] != version {
		return nil, ErrDecrypt
	}
	plaintext, err := b.aead.Open(nil, nil, sealed[1:], additionalData(label))
	if err != nil {
		return nil, ErrDecrypt
	}
	return plaintext, nil
}

// additionalData authenticates the format version and the label alongside the ciphertext.
func additionalData(label string) []byte {
	return append([]byte{version}, label...)
}
