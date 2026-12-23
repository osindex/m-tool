package main

import (
	"log"
	"os"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"mcore/internal/clientops"
	"mcore/internal/climesh"
	"mcore/internal/config"
	"mcore/internal/uiapp"
)

func main() {
	// Headless stdio MCP mode (`MCore.exe --mcp-cli-mesh --home <dir>`) for cross-CLI orchestration.
	if climesh.ShouldRunMCPMode(os.Args[1:]) {
		os.Exit(climesh.RunMCPStdioFromArgs(os.Args[1:]))
	}

	// Single-instance guard (GUI mode only) prevents duplicate MCore windows clashing on ports & tray.
	singleGuard, acquired, guardErr := clientops.AcquireSingleInstance()
	if guardErr != nil {
		log.Printf("单实例检测跳过: %v", guardErr)
	} else if !acquired {
		log.Printf("MCore 已在运行中（可从系统托盘或全局快捷键唤出）")
		os.Exit(0)
	} else if singleGuard != nil {
		defer singleGuard.Release()
	}

	home := config.DefaultHomeDir()
	app, err := uiapp.New(home)
	if err != nil {
		log.Fatalf("初始化 MCore 失败: %v", err)
	}

	mygo.App.SetName("MCore")
	switch app.InitialTheme() {
	case "light":
		mygo.Theme.SetSource(mygo.ThemeLight)
	case "dark":
		mygo.Theme.SetSource(mygo.ThemeDark)
	default:
		mygo.Theme.SetSource(mygo.ThemeSystem)
	}

	mygo.App.OnBeforeQuit(func(_ *mygo.QuitEvent) {
		app.MarkQuitting()
	})
	mygo.App.OnQuit(func() {
		app.Close()
	})

	mygo.App.WhenReady(func() {
		win := mygo.NewWindow(mygo.WindowOptions{
			Title:          "MCore",
			Width:          1220,
			Height:         780,
			MinWidth:       860,
			MinHeight:      560,
			StateKey:       "main",
			TitleBarStyle:  mygo.TitleBarHidden,
			TitleBarHeight: 44,
			Transparent:    true,
			Vibrancy:       mygo.VibrancySidebar,
			Content:        ui.View(app.View),
		})
		app.SetWindow(win)

		if err := app.InitTray(); err != nil {
			log.Printf("初始化系统托盘失败（将按普通窗口运行）: %v", err)
		}
		if err := app.InitToggleHotkey(); err != nil {
			log.Printf("注册全局打开/隐藏快捷键失败: %v", err)
		}
		if err := app.InitNotesHotkey(); err != nil {
			log.Printf("注册全局速记浮窗快捷键失败: %v", err)
		}

		win.OnMinimize(func() {
			if app.ShouldHideOnMinimize() {
				app.HideToTray()
			}
		})
		win.OnClose(func(e *mygo.CloseEvent) {
			if app.ShouldInterceptClose() {
				e.PreventDefault()
				app.HideToTray()
			}
		})
		win.OnClosed(func() {
			app.Close()
		})

		app.StartBackgroundTasks()
	})

	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
