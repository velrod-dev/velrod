package prose

import (
	"errors"
	"testing"
)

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

func TestSentence(t *testing.T) {
	for in, want := range map[string]string{
		"":                       "",
		"the node refused":       "The node refused.",
		"it's done.":             "It's done.",
		"did you specify it?":    "Did you specify it?",
		"Velrod couldn't log in": "Velrod couldn't log in.",
	} {
		if got := Sentence(errors.New(in)); got != want {
			t.Errorf("Sentence(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAgree(t *testing.T) {
	if Agree(1, "is", "are") != "is" || Agree(2, "is", "are") != "are" || Agree(0, "is", "are") != "are" {
		t.Error("Agree picks the wrong word")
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
