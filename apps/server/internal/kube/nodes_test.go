package kube

import "testing"

func TestLinuxAtLeast(t *testing.T) {
	for release, want := range map[string]bool{
		"6.12.118+deb13-cloud-amd64": true,
		"6.3.0":                      true,
		"6.2.16-arch1-1":             false,
		"5.15.0-130-generic":         false,
		"7.0":                        true,
		"6.3-rc1":                    true,
		"":                           false,
		"linux":                      false,
	} {
		if got := linuxAtLeast(release, 6, 3); got != want {
			t.Errorf("linuxAtLeast(%q, 6, 3) = %v, want %v", release, got, want)
		}
	}
}
