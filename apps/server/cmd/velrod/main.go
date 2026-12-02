// Command velrod runs the Velrod API server and background worker.
package main

import (
	"os"

	"github.com/darseen/velrod/apps/server/internal/cli"
)

func main() {
	os.Exit(cli.Execute())
}
