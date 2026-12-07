package cli

import (
	"slices"
	"testing"

	"github.com/velrod-dev/velrod/apps/server/internal/api"
)

func TestAllowedHosts(t *testing.T) {
	// Unset, the flag holds one empty name, which goes
	t.Setenv(api.HostsEnv, "")
	if got := hostnames(flagValue(t)); len(got) != 0 {
		t.Errorf("unset: %q", got)
	}
	t.Setenv(api.HostsEnv, " Velrod.Tailnet.Example. ,,velrod.internal")
	if got := hostnames(flagValue(t)); !slices.Equal(got, []string{"velrod.tailnet.example", "velrod.internal"}) {
		t.Errorf("from %s: %q", api.HostsEnv, got)
	}
}

// flagValue is what the api command's --allowed-hosts holds when it isn't given.
func flagValue(t *testing.T) []string {
	t.Helper()
	hosts, err := newAPICmd().Flags().GetStringSlice("allowed-hosts")
	if err != nil {
		t.Fatal(err)
	}
	return hosts
}
