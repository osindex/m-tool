//go:build !windows

package plugin

import "os/exec"

func hidePluginCmdWindow(_ *exec.Cmd) {}
