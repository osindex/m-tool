package main

import (
	"log"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"mcore/internal/config"
	"mcore/internal/uiapp"
)

func main() {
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
		app.Window = win
		app.StartBackgroundTasks()
		win.OnClosed(func() {
			app.Close()
		})
	})

	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
