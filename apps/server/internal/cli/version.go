package cli

import (
	"fmt"
	"runtime/debug"

	"github.com/spf13/cobra"
)

// version is the release this binary is, set when it's built for one:
// -ldflags "-X github.com/velrod-dev/velrod/apps/server/internal/cli.version=1.2.3"
var version string

// Version is the release this binary is, or for a build that isn't one, "dev" with the commit Go stamped on it.
func Version() string {
	if version != "" {
		return version
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "dev"
	}
	var commit, modified string
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			commit = s.Value
		case "vcs.modified":
			modified = s.Value
		}
	}
	if commit == "" {
		return "dev"
	}
	if len(commit) > 12 {
		commit = commit[:12]
	}
	if modified == "true" {
		commit += ", modified"
	}
	return fmt.Sprintf("dev (%s)", commit)
}

func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the version of velrod",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, _ []string) {
			cmd.Println("velrod " + Version())
		},
	}
}
