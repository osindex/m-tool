//go:build windows

package devtools

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func hideWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windows.CREATE_NO_WINDOW,
	}
}

// LivePathDirs reads the current User and System PATH entries directly from Windows Registry
// so tools installed after MCore started are immediately visible without restarting MCore.
func LivePathDirs() []string {
	return livePathDirs()
}

func livePathDirs() []string {
	var dirs []string
	readKey := func(root registry.Key, subkey string) {
		k, err := registry.OpenKey(root, subkey, registry.QUERY_VALUE)
		if err != nil {
			return
		}
		defer k.Close()
		val, _, err := k.GetStringValue("Path")
		if err != nil || strings.TrimSpace(val) == "" {
			return
		}
		if exp, err := registry.ExpandString(val); err == nil && exp != "" {
			val = exp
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
	readKey(registry.CURRENT_USER, `Environment`)
	readKey(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Control\Session Manager\Environment`)
	return dirs
}

// AddDirToUserPATH permanently appends dir to the Windows User PATH registry key
// and broadcasts WM_SETTINGCHANGE so new shells see it immediately.
func AddDirToUserPATH(dir string) error {
	dir = filepath.Clean(strings.TrimSpace(dir))
	if dir == "" {
		return fmt.Errorf("无效目录")
	}
	k, err := registry.OpenKey(registry.CURRENT_USER, `Environment`, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return fmt.Errorf("打开用户环境变量注册表失败: %w", err)
	}
	defer k.Close()

	cur, valType, err := k.GetStringValue("Path")
	if err != nil && err != registry.ErrNotExist {
		return err
	}
	var parts []string
	for _, p := range strings.Split(cur, ";") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if strings.EqualFold(filepath.Clean(strings.Trim(p, `"`)), dir) {
			return nil // already present
		}
		parts = append(parts, p)
	}
	parts = append(parts, dir)
	next := strings.Join(parts, ";")
	if valType == registry.EXPAND_SZ {
		err = k.SetExpandStringValue("Path", next)
	} else {
		err = k.SetStringValue("Path", next)
	}
	if err != nil {
		return err
	}

	// Broadcast WM_SETTINGCHANGE so Windows Explorer & new terminals refresh PATH.
	user32 := windows.NewLazySystemDLL("user32.dll")
	sendMsg := user32.NewProc("SendMessageTimeoutW")
	envPtr, _ := windows.UTF16PtrFromString("Environment")
	const (
		hwndBroadcast = 0xffff
		wmSettingChg  = 0x001A
		smtoAbortHung = 0x0002
	)
	var result uintptr
	_, _, _ = sendMsg.Call(hwndBroadcast, wmSettingChg, 0, uintptr(unsafe.Pointer(envPtr)), smtoAbortHung, 2000, uintptr(unsafe.Pointer(&result)))
	return nil
}
