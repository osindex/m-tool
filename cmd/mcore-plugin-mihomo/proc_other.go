//go:build !windows

package main

import (
	"os/exec"
	"syscall"
)

// Keep child mihomo in the wrapper's process group so host killSubprocess(-pgid)
// terminates both the wrapper and mihomo cleanly with zero orphaned processes.
func hideSubprocess(_ *exec.Cmd) {}

func killProcessTree(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Signal(syscall.SIGTERM)
	_ = cmd.Process.Kill()
}
