//go:build darwin

package clientops

import (
	"encoding/xml"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"mcore/internal/fsutil"
)

const macLaunchAgentLabel = "com.mcore.app"

// SingleInstanceGuard holds an exclusive flock on a per-user lock file.
type SingleInstanceGuard struct {
	file *os.File
}

// AcquireSingleInstance acquires a non-blocking exclusive lock preventing duplicate GUI instances.
func AcquireSingleInstance() (*SingleInstanceGuard, bool, error) {
	lockPath := filepath.Join(os.TempDir(), "mcore-single-instance.lock")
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

func macPlistPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Library", "LaunchAgents", macLaunchAgentLabel+".plist"), nil
}

// SetAutoStart registers or removes ~/Library/LaunchAgents/com.mcore.app.plist on macOS.
func SetAutoStart(enabled bool) error {
	p, err := macPlistPath()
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
	var esc strings.Builder
	if err := xml.EscapeText(&esc, []byte(exe)); err != nil {
		return err
	}
	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>%s</string>
  <key>ProgramArguments</key><array><string>%s</string></array>
  <key>RunAtLoad</key><true/>
</dict>
</plist>
`, macLaunchAgentLabel, esc.String())
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(p, []byte(plist), 0o644)
}

// IsAutoStartEnabled reports whether the macOS LaunchAgent plist exists.
func IsAutoStartEnabled() bool {
	p, err := macPlistPath()
	if err != nil {
		return false
	}
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

func hideWindowSysProcAttr() *syscall.SysProcAttr { return nil }
