// Package passwords holds passwords to Velrod's rules, and hashes them for storage with Argon2id. The rules are OWASP
// ASVS 5.0's (requirements 6.2.1 and 6.2.4, checked 2026-12-20): at least 8 characters, no composition rules, and none
// of the passwords people use most. NIST asks for 15 when a password is the only factor (SP 800-63B-4 section 3.1.1.2).
package passwords

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
	"golang.org/x/text/unicode/norm"
)

const (
	// MinLength is the fewest characters a password can have, ASVS's minimum.
	MinLength = 8
	// MaxLength is the most characters a password can have; NIST asks for at least 64.
	MaxLength = 256
)

var (
	ErrTooShort = fmt.Errorf("a password needs at least %d characters", MinLength)
	ErrTooLong  = fmt.Errorf("a password can't have more than %d characters", MaxLength)
	// ErrCommon means the password is among those breaches show people use most, which attackers guess first.
	ErrCommon = errors.New("the password is among the most common")
	// ErrMalformed means a stored hash isn't one Hash writes, so no password matches it.
	ErrMalformed = errors.New("the stored password hash is malformed")
)

// Argon2id's cost, OWASP's minimum (Password Storage Cheat Sheet, checked 2026-12-12). Each hash records the cost it
// was made with, so raising it later still matches the older ones.
const (
	memoryKiB = 19 * 1024
	passes    = 2
	lanes     = 1
)

const (
	saltSize = 16
	keySize  = 32
	// The shortest salt Argon2 takes (RFC 9106 section 3.1)
	minSaltSize = 8
)

// The PHC string format's base64: the standard alphabet without padding
var b64 = base64.RawStdEncoding.Strict()

// hashing bounds how many hashes run at once, as each holds its memory until it's done, so a burst of sign-ins can't
// run the server out of memory. Hashes with one lane each use one CPU, so more at once wouldn't finish sooner.
var hashing = make(chan struct{}, runtime.GOMAXPROCS(0))

// Hash checks password against the rules, its length and that it isn't one of the most common, then returns its Argon2id hash with a new random salt, in the PHC string
// format: $argon2id$v=19$m=<memory in KiB>,t=<passes>,p=<lanes>$<salt>$<key>.
func Hash(password string) (string, error) {
	password = norm.NFC.String(password)
	switch n := utf8.RuneCountInString(password); {
	case n < MinLength:
		return "", ErrTooShort
	case n > MaxLength:
		return "", ErrTooLong
	case isCommon(password):
		return "", ErrCommon
	}
	salt := make([]byte, saltSize)
	rand.Read(salt)
	h := hash{memory: memoryKiB, passes: passes, lanes: lanes, salt: salt}
	h.key = h.derive(password, keySize)
	return h.String(), nil
}

// Match reports whether password is the one hash was made from, at the cost hash records. The rules aren't checked
// again, so a password set under earlier rules still matches.
func Match(password, encoded string) (bool, error) {
	h, err := parse(encoded)
	if err != nil {
		return false, err
	}
	key := h.derive(norm.NFC.String(password), uint32(len(h.key)))
	return subtle.ConstantTimeCompare(key, h.key) == 1, nil
}

// hash is an Argon2id hash with the cost and salt it was made with.
type hash struct {
	memory, passes uint32
	lanes          uint8
	salt, key      []byte
}

// derive hashes password at h's cost with h's salt, after waiting for its turn.
func (h hash) derive(password string, size uint32) []byte {
	hashing <- struct{}{}
	defer func() { <-hashing }()
	return argon2.IDKey([]byte(password), h.salt, h.passes, h.memory, h.lanes, size)
}

func (h hash) params() string {
	return fmt.Sprintf("m=%d,t=%d,p=%d", h.memory, h.passes, h.lanes)
}

func (h hash) String() string {
	return fmt.Sprintf("$argon2id$v=%d$%s$%s$%s", argon2.Version, h.params(), b64.EncodeToString(h.salt), b64.EncodeToString(h.key))
}

// parse reads a hash Hash wrote. It takes only the form Hash writes, so a hash that would read the same with different
// text, or that no password could match, is malformed.
func parse(encoded string) (hash, error) {
	var h hash
	fields := strings.Split(encoded, "$")
	if len(fields) != 6 || fields[0] != "" || fields[1] != "argon2id" || fields[2] != "v="+strconv.Itoa(argon2.Version) {
		return h, ErrMalformed
	}
	if _, err := fmt.Sscanf(fields[3], "m=%d,t=%d,p=%d", &h.memory, &h.passes, &h.lanes); err != nil ||
		h.params() != fields[3] || h.passes == 0 || h.lanes == 0 {
		return h, ErrMalformed
	}
	var err error
	if h.salt, err = b64.DecodeString(fields[4]); err != nil || len(h.salt) < minSaltSize {
		return h, ErrMalformed
	}
	// An empty key would match every password
	if h.key, err = b64.DecodeString(fields[5]); err != nil || len(h.key) != keySize {
		return h, ErrMalformed
	}
	return h, nil
}
