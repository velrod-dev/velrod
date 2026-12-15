package metrics

import "testing"

func TestParseQuantity(t *testing.T) {
	for in, want := range map[string]float64{
		"2":         2,
		"1500m":     1.5,
		"250u":      0.00025,
		"3977436Ki": 3977436 * 1024,
		"20Gi":      20 << 30,
		"110":       110,
		"1.5G":      1.5e9,
		"2E":        2e18,
		"1e3":       1000,
		"12E-1":     1.2,
		"-1":        -1,
	} {
		if got, err := parseQuantity(in); err != nil || got != want {
			t.Errorf("parseQuantity(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "Ki", "2KiB", "2x", "two"} {
		if got, err := parseQuantity(in); err == nil {
			t.Errorf("parseQuantity(%q) = %v, want an error", in, got)
		}
	}
}
