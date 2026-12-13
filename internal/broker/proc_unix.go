//go:build unix

package broker

import (
	"os/exec"
	"syscall"
)

// killGroup runs the command in its own process group, and on cancel kills
// the whole group, so a timeout stops what the shell started too.
func killGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
}
