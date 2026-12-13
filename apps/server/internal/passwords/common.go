package passwords

import (
	_ "embed"
	"slices"
	"strings"
	"sync"
	"unicode"
)

// common.txt holds the passwords of 15 characters or more among those breaches show people use most, in printable
// ASCII, lowercase, without spaces, one a line, sorted bytewise, which NIST SP 800-63B asks a verifier to refuse. Shorter ones fail the
// length rule anyway. They come from two lists, read 2026-12-13, which COMMON.md credits:
//
//   - xato-net-10-million-passwords-1000000.txt, from SecLists' Passwords/Common-Credentials
//   - 100k-most-used-passwords-NCSC.txt, the UK NCSC's, from the same folder
//
// To rebuild it from those files:
//
//	cat xato-net-10-million-passwords-1000000.txt 100k-most-used-passwords-NCSC.txt | tr -d '\r' | LC_ALL=C grep -v '[^ -~]' |
//	  tr 'A-Z' 'a-z' | tr -d ' ' | awk 'length($0) >= 15' | LC_ALL=C sort -u > common.txt
//
//go:embed common.txt
var commonList string

// common is the list as a sorted slice, made the first time it's needed.
var common = sync.OnceValue(func() []string {
	return strings.Split(strings.TrimSuffix(commonList, "\n"), "\n")
})

// isCommon reports whether password is one on the list, whatever its case and spaces, so "Password Password" is
// refused as "passwordpassword" is.
func isCommon(password string) bool {
	key := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return unicode.ToLower(r)
	}, password)
	_, found := slices.BinarySearch(common(), key)
	return found
}
