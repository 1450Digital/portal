//go:build unix

package inject

import (
	"fmt"
	"os/exec"
	"syscall"
)

// Exec replaces the current process with argv, so signals, exit codes and
// the terminal belong to the child exactly as if it had been run directly.
func Exec(argv []string, env map[string]string, base []string) error {
	path, err := exec.LookPath(argv[0])
	if err != nil {
		return fmt.Errorf("%s: command not found", argv[0])
	}
	return syscall.Exec(path, argv, Environ(base, env))
}
