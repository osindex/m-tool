package uiapp

import (
	_ "embed"
	"fmt"
	"strings"

	"github.com/egoist/mygo"

	"mcore/internal/config"
	"mcore/internal/proxy"
)

//go:embed tray_icon.png
var mcoreTrayIconPNG []byte

// InitTray registers MCore's system tray icon (notification area on Windows,
// menu bar on macOS, StatusNotifierItem on Linux) with left-click show/hide
// toggle and a live right-click control menu.
func (a *App) InitTray() error {
	a.trayMu.Lock()
	if a.tray != nil {
		a.trayMu.Unlock()
		return nil
	}
	a.trayMu.Unlock()

	t, err := mygo.NewTray(mygo.TrayOptions{
		ID:      "mcore-main",
		Icon:    mcoreTrayIconPNG,
		ToolTip: "MCore · 直连环境",
	})
	if err != nil {
		return err
	}

	t.OnClick(func() {
		a.ToggleWindowFromTray()
	})

	a.trayMu.Lock()
	a.tray = t
	a.trayMu.Unlock()

	a.RefreshTray()
	return nil
}

// HasTray reports whether the native system tray icon is currently active.
func (a *App) HasTray() bool {
	a.trayMu.Lock()
	defer a.trayMu.Unlock()
	return a.tray != nil
}

// MarkQuitting marks the app as intentionally quitting so CloseToTray does not
// block OS shutdown or explicit exit requests.
func (a *App) MarkQuitting() {
	a.quitting.Store(true)
}

// ShouldHideOnMinimize reports whether minimizing the window should hide it to the tray.
func (a *App) ShouldHideOnMinimize() bool {
	if !a.HasTray() || a.quitting.Load() {
		return false
	}
	a.cfgMu.Lock()
	v := config.BoolOr(a.cfg.MinimizeToTray, true)
	a.cfgMu.Unlock()
	return v
}

// ShouldInterceptClose reports whether clicking the window close button should hide
// to the system tray instead of terminating the application.
func (a *App) ShouldInterceptClose() bool {
	if !a.HasTray() || a.quitting.Load() {
		return false
	}
	a.cfgMu.Lock()
	v := config.BoolOr(a.cfg.CloseToTray, true)
	a.cfgMu.Unlock()
	return v
}

// HideToTray hides the main window into the system tray while keeping proxy & LAN services running.
func (a *App) HideToTray() {
	if a.Window == nil {
		return
	}
	a.Window.Hide()
	a.RefreshTray()
}

// ShowFromTray restores, shows, and focuses the main window from the system tray.
func (a *App) ShowFromTray() {
	if a.Window == nil {
		return
	}
	if a.Window.IsMinimized() {
		a.Window.Restore()
	}
	a.Window.Show()
	a.Window.Focus()
	a.RefreshTray()
}

// ToggleWindowFromTray restores the window when hidden/minimized, or hides it back to tray when visible.
func (a *App) ToggleWindowFromTray() {
	if a.Window == nil {
		return
	}
	if a.Window.IsVisible() && !a.Window.IsMinimized() {
		a.HideToTray()
		return
	}
	a.ShowFromTray()
}

// QuitApp cleanly disconnects proxy/LAN services, removes the tray icon, and exits MCore.
func (a *App) QuitApp() {
	a.MarkQuitting()
	a.Close()
	mygo.App.Quit()
}

// RefreshTray syncs the system tray tooltip and context menu with the latest proxy state.
func (a *App) RefreshTray() {
	a.trayMu.Lock()
	t := a.tray
	a.trayMu.Unlock()
	if t == nil {
		return
	}

	snap := a.proxySnap.Peek()
	tip := "MCore · 直连环境"
	statusLabel := "○ 当前：直连环境"
	if snap.Running && snap.ActiveEntry != nil {
		name := strings.TrimSpace(snap.ActiveEntry.Node.Name)
		modeLbl := proxy.ModeLabel(snap.Mode)
		tip = fmt.Sprintf("MCore · 代理中: %s (%s)", name, modeLbl)
		statusLabel = fmt.Sprintf("● 代理中：%s（%s）", name, modeLbl)
	} else if snap.Connecting {
		tip = "MCore · " + snap.State
		statusLabel = "◐ " + snap.State
	}
	t.SetToolTip(tip)

	curMode := a.proxyMode.Peek()
	if snap.Running {
		curMode = string(snap.Mode)
	}

	showLabel := "显示主界面"
	if a.Window != nil && a.Window.IsVisible() && !a.Window.IsMinimized() {
		showLabel = "隐藏到托盘"
	}
	if hk := FormatHotkeyDisplay(a.hotkeyActive.Peek()); hk != "" {
		showLabel += " (" + hk + ")"
	}

	var toggleProxyItem *mygo.MenuItem
	if snap.Running || snap.Connecting {
		toggleProxyItem = &mygo.MenuItem{
			ID:    "proxy-stop",
			Label: "切回直连模式",
			Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
				a.stopProxy()
			},
		}
	} else {
		_, hasNode := a.peekSelectedEntry()
		toggleProxyItem = &mygo.MenuItem{
			ID:       "proxy-start",
			Label:    "开启代理",
			Disabled: !hasNode,
			Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
				a.startSelectedProxy()
			},
		}
	}

	modeItem := func(mode proxy.Mode, label string) *mygo.MenuItem {
		m := mode
		return &mygo.MenuItem{
			ID:      "mode-" + string(m),
			Label:   label,
			Type:    mygo.MenuItemRadio,
			Checked: curMode == string(m),
			Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
				a.post(func() {
					a.SwitchProxyMode(string(m))
				})
			},
		}
	}

	var recentSub []*mygo.MenuItem
	for _, item := range a.proxyRecentNodes.Peek() {
		rec := item
		isCur := snap.Running && snap.ActiveEntry != nil && snap.ActiveEntry.ID == rec.ID
		recentSub = append(recentSub, &mygo.MenuItem{
			ID:      "recent-" + rec.ID,
			Label:   rec.Name,
			Type:    mygo.MenuItemRadio,
			Checked: isCur,
			Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
				a.post(func() { a.connectRecentNode(rec) })
			},
		})
	}

	notesLabel := "📝 速记浮窗"
	if hk := FormatHotkeyDisplay(a.notesHotkeyActive.Peek()); hk != "" {
		notesLabel += " (" + hk + ")"
	}

	items := []*mygo.MenuItem{
		{
			ID:    "toggle-window",
			Label: showLabel,
			Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
				a.ToggleWindowFromTray()
			},
		},
		{
			ID:    "toggle-notes",
			Label: notesLabel,
			Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
				a.ToggleNotesWindow()
			},
		},
		{Type: mygo.MenuItemSeparator},
		{
			ID:       "proxy-status",
			Label:    statusLabel,
			Disabled: true,
		},
		toggleProxyItem,
	}
	if backup, ok := a.peekBackupProxyEntry(); ok {
		isBackupActive := snap.Running && snap.ActiveEntry != nil && snap.ActiveEntry.ID == backup.ID
		if !isBackupActive {
			b := backup
			items = append(items, &mygo.MenuItem{
				ID:    "proxy-switch-backup",
				Label: "⚡ 切换至备用: " + b.Node.Name,
				Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
					a.post(func() { a.SwitchToBackupProxy() })
				},
			})
		}
	}
	items = append(items,
		&mygo.MenuItem{
			ID:    "proxy-mode",
			Label: "代理模式",
			Submenu: []*mygo.MenuItem{
				modeItem(proxy.ModePAC, "PAC 智能分流"),
				modeItem(proxy.ModeGlobal, "全局系统代理"),
				modeItem(proxy.ModeLocal, "仅本地端口"),
			},
		},
	)
	if len(recentSub) > 0 {
		items = append(items, &mygo.MenuItem{
			ID:      "recent-nodes",
			Label:   "最近连接",
			Submenu: recentSub,
		})
	}
	items = append(items,
		&mygo.MenuItem{Type: mygo.MenuItemSeparator},
		&mygo.MenuItem{
			ID:    "open-config",
			Label: "打开配置文件 (config.json)",
			Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
				a.post(func() { a.OpenConfigFile() })
			},
		},
		&mygo.MenuItem{Type: mygo.MenuItemSeparator},
		&mygo.MenuItem{
			ID:    "quit-mcore",
			Label: "彻底退出 MCore",
			Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
				a.QuitApp()
			},
		},
	)

	menu := mygo.NewMenu(items)
	t.SetMenu(menu)
}

func (a *App) destroyTray() {
	a.trayMu.Lock()
	t := a.tray
	a.tray = nil
	a.trayMu.Unlock()
	if t != nil {
		t.Destroy()
	}
}
