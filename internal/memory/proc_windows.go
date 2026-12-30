//go:build windows

package memory

import (
	"os/exec"
	"syscall"
)

func hideMemoryCmdWindow(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
}
