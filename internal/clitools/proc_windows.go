//go:build windows

package clitools

import (
	"os"
	"os/exec"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func hideWindowIfWindows(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windows.CREATE_NO_WINDOW,
	}
}

// extraSearchDirs reads live User & Machine PATH entries from the Windows Registry
// so tools added to PATH after parent process launch are still discovered.
func extraSearchDirs() []string {
	var dirs []string
	readRegPath := func(root registry.Key, subkey string) {
		k, err := registry.OpenKey(root, subkey, registry.QUERY_VALUE)
		if err != nil {
			return
		}
		defer k.Close()
		val, _, err := k.GetStringValue("Path")
		if err != nil || strings.TrimSpace(val) == "" {
			return
		}
		expanded, err := registry.ExpandString(val)
		if err == nil && expanded != "" {
			val = expanded
		} else {
			val = os.ExpandEnv(val)
		}
		for _, p := range strings.Split(val, ";") {
			p = strings.TrimSpace(strings.Trim(p, `"`))
			if p != "" {
				dirs = append(dirs, p)
			}
		}
	}
	readRegPath(registry.CURRENT_USER, `Environment`)
	readRegPath(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Control\Session Manager\Environment`)
	return dirs
}
