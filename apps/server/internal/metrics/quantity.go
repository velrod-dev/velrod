package metrics

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Kubernetes quantity suffixes (k8s.io/apimachinery/pkg/api/resource, checked 2026-12-14): the decimal ones as powers
// of ten, and the binary ones as what they multiply by
var (
	decimalSuffixes = map[string]int{"n": -9, "u": -6, "m": -3, "": 0, "k": 3, "M": 6, "G": 9, "T": 12, "P": 15, "E": 18}
	binarySuffixes  = map[string]float64{"Ki": 1 << 10, "Mi": 1 << 20, "Gi": 1 << 30, "Ti": 1 << 40, "Pi": 1 << 50, "Ei": 1 << 60}
)

// parseQuantity reads a Kubernetes quantity, such as "2", "1500m" or "3977436Ki", as a number: cores for CPU, bytes
// for memory and storage.
func parseQuantity(s string) (float64, error) {
	end := strings.IndexFunc(s, func(r rune) bool { return !strings.ContainsRune("+-.0123456789", r) })
	if end < 0 {
		end = len(s)
	}
	number, suffix := s[:end], s[end:]
	v, err := strconv.ParseFloat(number, 64)
	if err != nil {
		return 0, fmt.Errorf("%q isn't a quantity", s)
	}
	if scale, ok := binarySuffixes[suffix]; ok {
		return v * scale, nil
	}
	exp, ok := decimalSuffixes[suffix]
	if !ok {
		// A decimal exponent, such as 1e3; "E" alone is exa, above
		var err error
		if exp, err = strconv.Atoi(suffix[1:]); err != nil || (suffix[0] != 'e' && suffix[0] != 'E') {
			return 0, fmt.Errorf("%q isn't a quantity", s)
		}
	}
	// Dividing by a power of ten, rather than multiplying by its inverse, keeps 1500m exactly 1.5
	if exp < 0 {
		return v / math.Pow10(-exp), nil
	}
	return v * math.Pow10(exp), nil
}
