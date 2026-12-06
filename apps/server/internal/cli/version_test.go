package cli

import (
	"bytes"
	"strings"
	"testing"
)

func TestVersion(t *testing.T) {
	// A build that isn't a release says so, with the commit when Go stamped one
	if got := Version(); !strings.HasPrefix(got, "dev") {
		t.Errorf("Version() = %q", got)
	}

	version = "1.2.3"
	t.Cleanup(func() { version = "" })
	var out bytes.Buffer
	cmd := newRootCmd()
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"version"})
	if err := cmd.Execute(); err != nil || out.String() != "velrod 1.2.3\n" {
		t.Errorf("err %v, printed %q", err, out.String())
	}
}
