// Command portal is the Portal CLI, daemon and relay in one binary.
package main

import (
	"fmt"
	"os"

	"github.com/mohamed-aalabou/portal/internal/cli"
)

func main() {
	if err := cli.NewRootCommand().Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "portal:", err)
		os.Exit(1)
	}
}
