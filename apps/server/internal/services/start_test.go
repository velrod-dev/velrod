package services

import (
	"slices"
	"strings"
	"testing"
)

func TestStartArgs(t *testing.T) {
	for command, want := range map[string][]string{
		"":                   nil,
		"node server.js":     {"node", "server.js"},
		"  node\tserver.js ": {"node", "server.js"},
		`redis-server --requirepass $REDIS_PASSWORD`:      {"redis-server", "--requirepass", "$(REDIS_PASSWORD)"},
		`redis-server --requirepass "${REDIS_PASSWORD}x"`: {"redis-server", "--requirepass", "$(REDIS_PASSWORD)x"},
		`serve --at=":$PORT/" ''`:                         {"serve", "--at=:$(PORT)/", ""},
		// Within single quotes nothing is special, and Kubernetes takes $$ for the $ it was
		`sh -c 'migrate && exec serve "$PORT"'`: {"sh", "-c", `migrate && exec serve "$$PORT"`},
		`sh -c 'echo $(date) $$'`:               {"sh", "-c", "echo $$(date) $$$$"},
		`say \$HOME \"a\ b\" "\$x \\ \n" 5$ $5`: {"say", "$$HOME", `"a b"`, `$$x \ \n`, "5$$", "$$5"},
		"serve \\\n  --port 80":                 {"serve", "--port", "80"},
		`serve 'a|b' "c&d" http://h/?a=1`:       {"serve", "a|b", "c&d", "http://h/?a=1"},
	} {
		if got, err := startArgs(command); err != nil || !slices.Equal(got, want) {
			t.Errorf("startArgs(%q) = %q, %v, want %q", command, got, err, want)
		}
	}
	for command, want := range map[string]string{
		"migrate && serve":           "needs a shell for &",
		"serve > /dev/null":          "needs a shell for >",
		`serve "$(hostname)"`:        "needs a shell for $",
		"serve `hostname`":           "needs a shell for `",
		"serve 'a":                   "has a ' that isn't closed",
		`serve "a`:                   `has a " that isn't closed`,
		"NODE_ENV=production node .": "can't set a variable itself",
	} {
		if got, err := startArgs(command); err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("startArgs(%q) = %q, %v, want %q", command, got, err, want)
		}
	}
}
