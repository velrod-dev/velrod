// Package prose writes the bits of English that Velrod's messages share: lists, counts and sentences.
package prose

import (
	"fmt"
	"strconv"
	"strings"
)

// JoinAnd lists items as "a, b and c".
func JoinAnd(items []string) string {
	switch len(items) {
	case 0:
		return ""
	case 1:
		return items[0]
	}
	return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
}

// Plural counts n of something, as "1 node" or "3 nodes".
func Plural(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, one)
	}
	return fmt.Sprintf("%d %s", n, many)
}

// Agree is the word that agrees with n things, as "is" for one node and "are" for two.
func Agree(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// Sentence makes err read as a sentence: capitalized, and ending as one.
func Sentence(err error) string {
	s := err.Error()
	if s == "" {
		return s
	}
	return EndSentence(strings.ToUpper(s[:1]) + s[1:])
}

// EndSentence ends s with a full stop, unless it ends a sentence already, as kubectl's can with a question mark.
func EndSentence(s string) string {
	if s == "" || strings.ContainsAny(s[len(s)-1:], ".?!") {
		return s
	}
	return s + "."
}

// Bytes says a size in the unit that suits it, to a tenth, such as 1.5 GiB.
func Bytes(n int64) string {
	units := []string{"bytes", "KiB", "MiB", "GiB", "TiB"}
	size, unit := float64(n), 0
	for ; size >= 1024 && unit < len(units)-1; unit++ {
		size /= 1024
	}
	if unit == 0 {
		return fmt.Sprintf("%d %s", n, Agree(int(n), "byte", "bytes"))
	}
	return strings.TrimSuffix(strconv.FormatFloat(size, 'f', 1, 64), ".0") + " " + units[unit]
}
