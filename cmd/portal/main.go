// Command portal is the Portal CLI, daemon and relay in one binary.
package main

import (
	"errors"
	"fmt"
	"os"

	"github.com/mohamed-aalabou/portal/internal/cli"
)

func main() {
	if err := cli.NewRootCommand().Execute(); err != nil {
		if !errors.Is(err, cli.ErrSilent) {
			fmt.Fprintln(os.Stderr, "portal:", err)
		}
		os.Exit(1)
	}
}
