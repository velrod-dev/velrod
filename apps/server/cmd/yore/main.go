// Command yore runs the Yore API server and background worker.
package main

import (
	"os"

	"github.com/darseen/yore/apps/server/internal/cli"
)

func main() {
	os.Exit(cli.Execute())
}
