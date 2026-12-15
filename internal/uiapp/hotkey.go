package uiapp

import (
	"fmt"
	"runtime"
	"strings"

	"github.com/egoist/mygo"

	"mcore/internal/config"
)

// HotkeyPreset defines a curated global toggle shortcut option.
type HotkeyPreset struct {
	Label string
	Acc   string
}

var toggleHotkeyPresets = []HotkeyPreset{
	{Label: "Alt+M（推荐）", Acc: "Alt+M"},
	{Label: "Ctrl+Alt+M", Acc: "CmdOrCtrl+Alt+M"},
	{Label: "Ctrl+Shift+M", Acc: "CmdOrCtrl+Shift+M"},
	{Label: "Alt+Space", Acc: "Alt+Space"},
	{Label: "Ctrl+Shift+Space", Acc: "CmdOrCtrl+Shift+Space"},
	{Label: "F12", Acc: "F12"},
}

// FormatHotkeyDisplay formats a MyGo accelerator string for the current OS.
func FormatHotkeyDisplay(acc string) string {
	acc = strings.TrimSpace(acc)
	if acc == "" {
		return ""
	}
	repl := "Ctrl"
	if runtime.GOOS == "darwin" {
		repl = "Cmd"
	}
	parts := strings.Split(acc, "+")
	for i, p := range parts {
		p = strings.TrimSpace(p)
		switch strings.ToLower(p) {
		case "cmdorctrl", "commandorcontrol":
			parts[i] = repl
		default:
			parts[i] = p
		}
	}
	return strings.Join(parts, "+")
}

// ToggleWindowByHotkey is triggered by the global boss/toggle shortcut:
// - If MCore is hidden, minimized, or behind another app -> bring MCore to the front & focus.
// - If MCore is already visible and focused -> hide to tray (or minimize when tray is disabled).
func (a *App) ToggleWindowByHotkey() {
	if a.Window == nil {
		return
	}
	if a.Window.IsVisible() && !a.Window.IsMinimized() && a.Window.IsFocused() {
		if a.HasTray() && a.ShouldHideOnMinimize() {
			a.HideToTray()
			return
		}
		a.Window.Minimize()
		a.RefreshTray()
		return
	}
	a.ShowFromTray()
}

// InitToggleHotkey registers the configured global show/hide hotkey once the native app window is ready.
func (a *App) InitToggleHotkey() error {
	acc := strings.TrimSpace(a.setToggleHotkey.Peek())
	if acc == "" {
		a.hotkeyActive.Set("")
		a.hotkeyErr.Set("")
		return nil
	}
	return a.registerToggleHotkeyOnly(acc)
}

// ApplyToggleHotkey updates, persists, and live-rebinds the global show/hide hotkey.
// Passing an empty string disables the global hotkey.
func (a *App) ApplyToggleHotkey(acc string) error {
	acc = strings.TrimSpace(acc)
	a.setToggleHotkey.Set(acc)

	a.cfgMu.Lock()
	a.cfg.ToggleHotkey = config.StringPtr(acc)
	_ = config.Save(a.HomeDir, a.cfg)
	a.cfgMu.Unlock()

	if a.Window == nil {
		// Headless unit test mode: persist config & mirror display state without invoking OS hotkey daemon.
		a.hotkeyErr.Set("")
		a.hotkeyActive.Set(acc)
		return nil
	}

	if acc == "" {
		a.UnregisterToggleHotkey()
		a.hotkeyActive.Set("")
		a.hotkeyErr.Set("")
		a.RefreshTray()
		a.toast("已禁用全局打开/隐藏快捷键")
		return nil
	}

	if err := a.registerToggleHotkeyOnly(acc); err != nil {
		a.RefreshTray()
		a.toast("快捷键注册失败: " + err.Error())
		return err
	}
	a.RefreshTray()
	a.toast("全局快捷键已生效: " + FormatHotkeyDisplay(acc))
	return nil
}

func (a *App) registerToggleHotkeyOnly(acc string) error {
	a.hotkeyMu.Lock()
	prev := a.registeredKey
	a.registeredKey = ""
	a.hotkeyMu.Unlock()

	if prev != "" {
		mygo.GlobalShortcut.Unregister(prev)
	}

	opts := mygo.GlobalShortcutOptions{
		Description: "显示或最小化 MCore 主面板",
		OnKeys: func(keys string) {
			a.post(func() {
				a.hotkeyActive.Set(strings.TrimSpace(keys))
				a.RefreshTray()
			})
		},
	}
	err := mygo.GlobalShortcut.RegisterWith(acc, opts, func() {
		a.post(func() { a.ToggleWindowByHotkey() })
	})
	if err != nil {
		a.hotkeyActive.Set("")
		a.hotkeyErr.Set(fmt.Sprintf("%s 注册失败（可能被其他软件占用）: %v", FormatHotkeyDisplay(acc), err))
		return err
	}

	a.hotkeyMu.Lock()
	a.registeredKey = acc
	a.hotkeyMu.Unlock()

	a.hotkeyErr.Set("")
	a.hotkeyActive.Set(acc)
	return nil
}

// UnregisterToggleHotkey cleanly releases the OS global shortcut registration.
func (a *App) UnregisterToggleHotkey() {
	a.hotkeyMu.Lock()
	prev := a.registeredKey
	a.registeredKey = ""
	a.hotkeyMu.Unlock()

	if prev != "" && a.Window != nil {
		mygo.GlobalShortcut.Unregister(prev)
	}
}

// InitNotesHotkey registers the global floating Quick Notes window toggle shortcut (default Alt+N).
func (a *App) InitNotesHotkey() error {
	acc := strings.TrimSpace(a.setNotesHotkey.Peek())
	if acc == "" {
		a.notesHotkeyActive.Set("")
		a.notesHotkeyErr.Set("")
		return nil
	}
	return a.registerNotesHotkeyOnly(acc)
}

// ApplyNotesHotkey updates, persists, and live-rebinds the global Quick Notes floating window hotkey.
func (a *App) ApplyNotesHotkey(acc string) error {
	acc = strings.TrimSpace(acc)
	a.setNotesHotkey.Set(acc)

	a.cfgMu.Lock()
	a.cfg.NotesHotkey = config.StringPtr(acc)
	_ = config.Save(a.HomeDir, a.cfg)
	a.cfgMu.Unlock()

	if a.Window == nil {
		a.notesHotkeyErr.Set("")
		a.notesHotkeyActive.Set(acc)
		return nil
	}

	if acc == "" {
		a.UnregisterNotesHotkey()
		a.notesHotkeyActive.Set("")
		a.notesHotkeyErr.Set("")
		a.RefreshTray()
		a.toast("已禁用浮窗速记快捷键")
		return nil
	}

	if err := a.registerNotesHotkeyOnly(acc); err != nil {
		a.RefreshTray()
		a.toast("浮窗速记快捷键注册失败: " + err.Error())
		return err
	}
	a.RefreshTray()
	a.toast("浮窗速记快捷键已生效: " + FormatHotkeyDisplay(acc))
	return nil
}

func (a *App) registerNotesHotkeyOnly(acc string) error {
	a.hotkeyMu.Lock()
	prev := a.registeredNotesKey
	a.registeredNotesKey = ""
	a.hotkeyMu.Unlock()

	if prev != "" {
		mygo.GlobalShortcut.Unregister(prev)
	}

	opts := mygo.GlobalShortcutOptions{
		Description: "显示或隐藏 MCore 速记浮窗",
		OnKeys: func(keys string) {
			a.post(func() {
				a.notesHotkeyActive.Set(strings.TrimSpace(keys))
				a.RefreshTray()
			})
		},
	}
	err := mygo.GlobalShortcut.RegisterWith(acc, opts, func() {
		a.post(func() { a.ToggleNotesWindow() })
	})
	if err != nil {
		a.notesHotkeyActive.Set("")
		a.notesHotkeyErr.Set(fmt.Sprintf("%s 注册失败（可能被占用）: %v", FormatHotkeyDisplay(acc), err))
		return err
	}

	a.hotkeyMu.Lock()
	a.registeredNotesKey = acc
	a.hotkeyMu.Unlock()

	a.notesHotkeyErr.Set("")
	a.notesHotkeyActive.Set(acc)
	return nil
}

// UnregisterNotesHotkey releases the floating Quick Notes global shortcut.
func (a *App) UnregisterNotesHotkey() {
	a.hotkeyMu.Lock()
	prev := a.registeredNotesKey
	a.registeredNotesKey = ""
	a.hotkeyMu.Unlock()

	if prev != "" && a.Window != nil {
		mygo.GlobalShortcut.Unregister(prev)
	}
}
