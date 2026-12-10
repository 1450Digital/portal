//go:build !unix

package inject

import (
	"errors"
	"os"
	"os/exec"
)

// Exec runs argv as a child and exits with its status.
func Exec(argv []string, env map[string]string, base []string) error {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = Environ(base, env)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		os.Exit(exit.ExitCode())
	}
	if err != nil {
		return err
	}
	os.Exit(0)
	return nil
}
