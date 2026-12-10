//go:build !windows

package agent

import "os/exec"

func hideWindowIfWindows(_ *exec.Cmd) {}
