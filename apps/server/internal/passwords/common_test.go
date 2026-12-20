package passwords

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

func TestHashRefusesCommonPasswords(t *testing.T) {
	for _, p := range []string{"password1", "12345678", "Sunshine", "passwordpassword", "PasswordPassword", "password password",
		" PASSWORD\tPASSWORD ", "1q2w3e4r5t6y7u8i9o0p"} {
		if _, err := Hash(p); !errors.Is(err, ErrCommon) {
			t.Errorf("Hash(%q) = %v, want ErrCommon", p, err)
		}
	}
	// A passphrase no list holds goes through, spaces and all
	if _, err := Hash("quietly orbiting tangerine lighthouse"); err != nil {
		t.Errorf("an uncommon passphrase: %v", err)
	}
}

// The list is as its rebuild makes it, which the binary search needs: long enough to pass the length rule, printable
// ASCII, lowercase, without spaces, sorted bytewise and without repeats.
func TestCommonListIsWellFormed(t *testing.T) {
	list := common()
	if len(list) < 480000 {
		t.Fatalf("the list has %d passwords, want the 488,000 or so it's built with", len(list))
	}
	for _, p := range list {
		if utf8.RuneCountInString(p) < MinLength || p != strings.ToLower(p) || strings.ContainsFunc(p, unicode.IsSpace) ||
			strings.ContainsFunc(p, func(r rune) bool { return r < '!' || r > '~' }) {
			t.Fatalf("%q isn't as the rebuild makes them", p)
		}
	}
	if !slices.IsSorted(list) || len(slices.Compact(slices.Clone(list))) != len(list) {
		t.Fatal("the list isn't sorted bytewise without repeats")
	}
}
