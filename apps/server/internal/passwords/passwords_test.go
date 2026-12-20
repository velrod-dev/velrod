package passwords_test

import (
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/velrod-dev/velrod/apps/server/internal/passwords"
)

const password = "correct horse battery staple"

func TestHashMatchesOnlyItsPassword(t *testing.T) {
	h, err := passwords.Hash(password)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		password string
		want     bool
	}{
		{password, true},
		{"correct horse battery stapl", false},
		{"Correct horse battery staple", false},
		{password + " ", false},
	} {
		if got, err := passwords.Match(c.password, h); err != nil || got != c.want {
			t.Errorf("Match(%q) = %v, %v, want %v", c.password, got, err, c.want)
		}
	}
}

func TestHashRecordsItsCostWithANewSaltEachTime(t *testing.T) {
	a, err := passwords.Hash(password)
	if err != nil {
		t.Fatal(err)
	}
	b, err := passwords.Hash(password)
	if err != nil {
		t.Fatal(err)
	}
	const prefix = "$argon2id$v=19$m=19456,t=2,p=1$"
	if !strings.HasPrefix(a, prefix) {
		t.Errorf("hash %q doesn't start with %q", a, prefix)
	}
	if a == b {
		t.Error("two hashes of one password are the same, so the salt didn't change")
	}
	// 16 bytes of salt and 32 of key, in base64 without padding
	if fields := strings.Split(a, "$"); len(fields) != 6 || len(fields[4]) != 22 || len(fields[5]) != 43 {
		t.Errorf("hash %q doesn't have a 16-byte salt and a 32-byte key", a)
	}
}

// NIST counts each code point as a character, once the password is normalized to NFC.
func TestHashHoldsPasswordsToTheRules(t *testing.T) {
	for _, c := range []struct {
		name, password string
		want           error
	}{
		{"empty", "", passwords.ErrTooShort},
		{"one short", strings.Repeat("a", passwords.MinLength-1), passwords.ErrTooShort},
		// Eight a's are on the common list, so this alternates letters no list holds
		{"shortest", strings.Repeat("qz", passwords.MinLength)[:passwords.MinLength], nil},
		// Each é typed as e and a combining accent is one character once composed
		{"one short once composed", strings.Repeat("é", passwords.MinLength-1), passwords.ErrTooShort},
		{"code points outside the BMP", strings.Repeat("🔑", passwords.MinLength), nil},
		{"spaces only", strings.Repeat(" ", passwords.MinLength), nil},
		{"longest", strings.Repeat("a", passwords.MaxLength), nil},
		{"one too long", strings.Repeat("a", passwords.MaxLength+1), passwords.ErrTooLong},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := passwords.Hash(c.password); !errors.Is(err, c.want) {
				t.Errorf("Hash = %v, want %v", err, c.want)
			}
		})
	}
}

// The same password typed on another system may compose its accents differently, and still matches.
func TestMatchNormalizesThePassword(t *testing.T) {
	h, err := passwords.Hash("café au lait, s'il vous plaît")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := passwords.Match("café au lait, s'il vous plaît", h); err != nil || !ok {
		t.Errorf("Match with decomposed accents = %v, %v, want true", ok, err)
	}
}

// From the Argon2 reference implementation's tests (github.com/P-H-C/phc-winner-argon2, src/test.c, checked
// 2026-12-12), so Match reads the format other Argon2 implementations write, at each cost they record.
func TestMatchReadsTheReferenceImplementationsHashes(t *testing.T) {
	for _, c := range []struct{ password, hash string }{
		{"password", "$argon2id$v=19$m=65536,t=2,p=1$c29tZXNhbHQ$CTFhFdXPJO1aFaMaO6Mm5c8y7cJHAph8ArZWb2GRPPc"},
		{"password", "$argon2id$v=19$m=256,t=2,p=1$c29tZXNhbHQ$nf65EOgLrQMR/uIPnA4rEsF5h7TKyQwu9U1bMCHGi/4"},
		{"password", "$argon2id$v=19$m=256,t=2,p=2$c29tZXNhbHQ$bQk8UB/VmZZF4Oo79iDXuL5/0ttZwg2f/5U52iv1cDc"},
		{"password", "$argon2id$v=19$m=65536,t=1,p=1$c29tZXNhbHQ$9qWtwbpyPd3vm1rB1GThgPzZ3/ydHL92zKL+15XZypg"},
		{"password", "$argon2id$v=19$m=65536,t=4,p=1$c29tZXNhbHQ$kCXUjmjvc5XMqQedpMTsOv+zyJEf5PhtGiUghW9jFyw"},
		{"differentpassword", "$argon2id$v=19$m=65536,t=2,p=1$c29tZXNhbHQ$C4TWUs9rDEvq7w3+J4umqA32aWKB1+DSiRuBfYxFj94"},
		{"password", "$argon2id$v=19$m=65536,t=2,p=1$ZGlmZnNhbHQ$vfMrBczELrFdWP0ZsfhWsRPaHppYdP3MVEMIVlqoFBw"},
	} {
		if ok, err := passwords.Match(c.password, c.hash); err != nil || !ok {
			t.Errorf("Match(%q, %s) = %v, %v, want true", c.password, c.hash, ok, err)
		}
		if ok, err := passwords.Match(c.password+"!", c.hash); err != nil || ok {
			t.Errorf("Match(%q, %s) = %v, %v, want false", c.password+"!", c.hash, ok, err)
		}
	}
}

func TestMatchRefusesMalformedHashes(t *testing.T) {
	const (
		salt = "c29tZXNhbHQ"
		key  = "nf65EOgLrQMR/uIPnA4rEsF5h7TKyQwu9U1bMCHGi/4"
	)
	for _, c := range []struct{ name, hash string }{
		{"empty", ""},
		{"not a PHC string", "password"},
		{"Argon2i", "$argon2i$v=19$m=256,t=2,p=1$" + salt + "$" + key},
		{"Argon2 1.0", "$argon2id$v=16$m=256,t=2,p=1$" + salt + "$" + key},
		{"no version", "$argon2id$m=256,t=2,p=1$" + salt + "$" + key},
		{"params out of order", "$argon2id$v=19$t=2,m=256,p=1$" + salt + "$" + key},
		{"a leading zero", "$argon2id$v=19$m=0256,t=2,p=1$" + salt + "$" + key},
		{"trailing text", "$argon2id$v=19$m=256,t=2,p=1x$" + salt + "$" + key},
		{"no passes", "$argon2id$v=19$m=256,t=0,p=1$" + salt + "$" + key},
		{"no lanes", "$argon2id$v=19$m=256,t=2,p=0$" + salt + "$" + key},
		{"more lanes than fit", "$argon2id$v=19$m=256,t=2,p=300$" + salt + "$" + key},
		{"a salt too short", "$argon2id$v=19$m=256,t=2,p=1$c29tZQ$" + key},
		{"padded base64", "$argon2id$v=19$m=256,t=2,p=1$" + salt + "=$" + key},
		{"not base64", "$argon2id$v=19$m=256,t=2,p=1$" + salt + "$" + key[:42] + "!"},
		{"an empty key", "$argon2id$v=19$m=256,t=2,p=1$" + salt + "$"},
		{"a short key", "$argon2id$v=19$m=256,t=2,p=1$" + salt + "$" + key[:22]},
		{"an extra field", "$argon2id$v=19$m=256,t=2,p=1$" + salt + "$" + key + "$"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if ok, err := passwords.Match("password", c.hash); ok || !errors.Is(err, passwords.ErrMalformed) {
				t.Errorf("Match = %v, %v, want false, %v", ok, err, passwords.ErrMalformed)
			}
		})
	}
}

// Run with -race: hashes wait their turn rather than share anything.
func TestHashesRunConcurrently(t *testing.T) {
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			h, err := passwords.Hash(password)
			if err != nil {
				t.Error(err)
				return
			}
			if ok, err := passwords.Match(password, h); err != nil || !ok {
				t.Errorf("Match = %v, %v, want true", ok, err)
			}
		})
	}
	wg.Wait()
}

func BenchmarkHash(b *testing.B) {
	for b.Loop() {
		if _, err := passwords.Hash(password); err != nil {
			b.Fatal(err)
		}
	}
}
