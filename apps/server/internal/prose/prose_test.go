package prose

import "testing"

func TestJoinAnd(t *testing.T) {
	for _, tc := range []struct {
		items []string
		want  string
	}{
		{nil, ""},
		{[]string{"cp-1"}, "cp-1"},
		{[]string{"cp-1", "worker-1"}, "cp-1 and worker-1"},
		{[]string{"cp-1", "worker-1", "worker-2"}, "cp-1, worker-1 and worker-2"},
	} {
		if got := JoinAnd(tc.items); got != tc.want {
			t.Errorf("JoinAnd(%q) = %q, want %q", tc.items, got, tc.want)
		}
	}
}

func TestPlural(t *testing.T) {
	if got := Plural(1, "node", "nodes"); got != "1 node" {
		t.Errorf("one: %q", got)
	}
	if got := Plural(3, "node", "nodes"); got != "3 nodes" {
		t.Errorf("three: %q", got)
	}
}
