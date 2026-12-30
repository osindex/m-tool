//go:build !windows

package memory

import "os/exec"

func hideMemoryCmdWindow(_ *exec.Cmd) {}
