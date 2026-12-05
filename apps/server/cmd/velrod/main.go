// Command velrod runs the Velrod API server and background worker.
package main

import (
	"os"

	"github.com/velrod-dev/velrod/apps/server/internal/cli"
)

func main() {
	os.Exit(cli.Execute())
}
