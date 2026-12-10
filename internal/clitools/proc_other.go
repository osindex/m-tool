//go:build !windows

package clitools

import "os/exec"

func hideWindowIfWindows(cmd *exec.Cmd) {}

func extraSearchDirs() []string { return nil }
