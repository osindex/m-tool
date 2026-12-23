//go:build windows

package clientops

import (
	"fmt"
	"os"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	winRunSubkey  = `Software\Microsoft\Windows\CurrentVersion\Run`
	winRunValName = "MCore"
	winMutexName  = `Local\MCoreSingleInstance_v1`
)

// SingleInstanceGuard holds the OS mutex preventing duplicate GUI instances from clashing on ports/tray.
type SingleInstanceGuard struct {
	handle windows.Handle
}

// AcquireSingleInstance acquires a per-user named mutex. Returns (guard, true, nil) on first instance,
// or (nil, false, nil) if another instance is already running.
func AcquireSingleInstance() (*SingleInstanceGuard, bool, error) {
	namePtr, err := syscall.UTF16PtrFromString(winMutexName)
	if err != nil {
		return nil, false, err
	}
	h, err := windows.CreateMutex(nil, true, namePtr)
	if err == windows.ERROR_ALREADY_EXISTS {
		if h != 0 {
			_ = windows.CloseHandle(h)
		}
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return &SingleInstanceGuard{handle: h}, true, nil
}

// Release frees the single-instance mutex handle.
func (g *SingleInstanceGuard) Release() {
	if g == nil || g.handle == 0 {
		return
	}
	_ = windows.CloseHandle(g.handle)
	g.handle = 0
}

// SetAutoStart enables or disables starting MCore automatically on Windows user login via HKCU Run.
func SetAutoStart(enabled bool) error {
	key, _, err := registry.CreateKey(registry.CURRENT_USER, winRunSubkey, registry.SET_VALUE|registry.QUERY_VALUE)
	if err != nil {
		return fmt.Errorf("打开开机自启注册表失败: %w", err)
	}
	defer key.Close()

	if !enabled {
		if err := key.DeleteValue(winRunValName); err != nil && err != registry.ErrNotExist {
			return fmt.Errorf("清除开机自启项失败: %w", err)
		}
		return nil
	}
	exe, err := os.Executable()
	if err != nil || strings.TrimSpace(exe) == "" {
		return fmt.Errorf("获取当前程序路径失败: %w", err)
	}
	cmdVal := fmt.Sprintf(`"%s"`, exe)
	if err := key.SetStringValue(winRunValName, cmdVal); err != nil {
		return fmt.Errorf("写入开机自启项失败: %w", err)
	}
	return nil
}

// IsAutoStartEnabled checks whether MCore's HKCU Run entry is currently registered.
func IsAutoStartEnabled() bool {
	key, err := registry.OpenKey(registry.CURRENT_USER, winRunSubkey, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer key.Close()
	val, _, err := key.GetStringValue(winRunValName)
	return err == nil && strings.TrimSpace(val) != ""
}

// hideWindowFlag ensures child git commands do not flash a console window on Windows.
func hideWindowSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{HideWindow: true}
}

var _ = unsafe.Pointer(nil)
