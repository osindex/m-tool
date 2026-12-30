//go:build windows

package plugin

import (
	"os/exec"
	"syscall"
)

func hidePluginCmdWindow(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
}
