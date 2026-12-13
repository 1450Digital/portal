//go:build !unix

package broker

import "os/exec"

func killGroup(*exec.Cmd) {}
