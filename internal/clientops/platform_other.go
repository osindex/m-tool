//go:build !windows && !darwin

package clientops

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"mcore/internal/fsutil"
)

// SingleInstanceGuard holds a per-user exclusive flock on Linux/Unix.
type SingleInstanceGuard struct {
	file *os.File
}

// AcquireSingleInstance acquires a non-blocking per-user lock preventing duplicate GUI instances.
func AcquireSingleInstance() (*SingleInstanceGuard, bool, error) {
	lockDir, err := os.UserCacheDir()
	if err != nil || strings.TrimSpace(lockDir) == "" {
		lockDir = os.TempDir()
	} else {
		lockDir = filepath.Join(lockDir, "mcore")
		_ = os.MkdirAll(lockDir, 0o700)
	}
	lockPath := filepath.Join(lockDir, fmt.Sprintf("mcore-single-instance-%d.lock", os.Getuid()))
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, false, nil
	}
	return &SingleInstanceGuard{file: f}, true, nil
}

// Release unlocks and closes the lock file.
func (g *SingleInstanceGuard) Release() {
	if g == nil || g.file == nil {
		return
	}
	_ = syscall.Flock(int(g.file.Fd()), syscall.LOCK_UN)
	_ = g.file.Close()
	g.file = nil
}

func desktopEntryPath() (string, error) {
	cfgDir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(cfgDir, "autostart", "mcore.desktop"), nil
}

// SetAutoStart creates or removes ~/.config/autostart/mcore.desktop on Linux desktops.
func SetAutoStart(enabled bool) error {
	p, err := desktopEntryPath()
	if err != nil {
		return err
	}
	if !enabled {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	exe, err := os.Executable()
	if err != nil || strings.TrimSpace(exe) == "" {
		return fmt.Errorf("获取当前程序路径失败: %w", err)
	}
	entry := fmt.Sprintf("[Desktop Entry]\nType=Application\nName=MCore\nExec=%q\nX-GNOME-Autostart-enabled=true\n", exe)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(p, []byte(entry), 0o644)
}

// IsAutoStartEnabled reports whether the XDG autostart desktop entry exists.
func IsAutoStartEnabled() bool {
	p, err := desktopEntryPath()
	if err != nil {
		return false
	}
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

func hideWindowSysProcAttr() *syscall.SysProcAttr { return nil }
