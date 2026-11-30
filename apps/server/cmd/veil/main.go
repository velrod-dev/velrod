// Command veil runs the Veil API server and background worker.
package main

import (
	"os"

	"github.com/darseen/veil/apps/server/internal/cli"
)

func main() {
	os.Exit(cli.Execute())
}
