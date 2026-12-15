package uiapp

import (
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/terminal"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"mcore/internal/config"
)

// ThemePresetSpec defines a built-in curated color theme preset.
type ThemePresetSpec struct {
	ID          string
	Name        string
	Description string
	ForceDark   bool
	Accent      string
	DarkBg      string
	DarkSurface string
	LightBg     string
	LightSurf   string
}

var themePresets = []ThemePresetSpec{
	{
		ID:          "default",
		Name:        "默认蔚蓝",
		Description: "暖石画布 + 纯白圆角 Bento 卡片 + 墨黑胶囊激活态",
		Accent:      "#2563EB",
		LightBg:     "#F4F4F2",
		LightSurf:   "#FFFFFF",
		DarkBg:      "#111113",
		DarkSurface: "#1A1A1E",
	},
	{
		ID:          "pactwatch",
		Name:        "澄雾蓝紫",
		Description: "澄雾蓝紫画布 + 纯白轻盈浮岛卡片",
		Accent:      "#1D4ED8",
		LightBg:     "#EEF2FA",
		LightSurf:   "#FFFFFF",
		DarkBg:      "#0F1424",
		DarkSurface: "#171F34",
	},
	{
		ID:          "midnight",
		Name:        "午夜深蓝",
		Description: "深海高对比暗色，久看护眼",
		ForceDark:   true,
		Accent:      "#60a5fa",
		DarkBg:      "#0b1120",
		DarkSurface: "#131c31",
	},
	{
		ID:          "obsidian",
		Name:        "黑曜纯黑",
		Description: "OLED 极客纯黑暗色",
		ForceDark:   true,
		Accent:      "#818cf8",
		DarkBg:      "#09090b",
		DarkSurface: "#141418",
	},
	{
		ID:          "emerald",
		Name:        "翡翠森绿",
		Description: "清爽绿调，支持浅/暗双模式",
		Accent:      "#10b981",
		DarkBg:      "#0a1412",
		DarkSurface: "#11211e",
	},
	{
		ID:          "violet",
		Name:        "星云霓紫",
		Description: "现代靛紫强调色，契合 MCore 标识",
		Accent:      "#8b5cf6",
		DarkBg:      "#110e1b",
		DarkSurface: "#1b162a",
	},
	{
		ID:          "amber",
		Name:        "琥珀暖橙",
		Description: "温暖柔和，高可读对比度",
		Accent:      "#f59e0b",
		DarkBg:      "#171310",
		DarkSurface: "#221c17",
	},
	{
		ID:          "rose",
		Name:        "绯红玫瑰",
		Description: "鲜明活力点缀",
		Accent:      "#f43f5e",
		DarkBg:      "#181014",
		DarkSurface: "#24171d",
	},
	{
		ID:          "custom",
		Name:        "自定义配色",
		Description: "自由输入 HEX 主色、背景色与卡片色",
		Accent:      "#6366f1",
	},
}

// AccentSwatch lists quick-pick accent colors for custom theme editing.
type AccentSwatch struct {
	Label string
	Hex   string
}

var accentSwatches = []AccentSwatch{
	{"蔚蓝", "#3b82f6"},
	{"靛紫", "#6366f1"},
	{"霓紫", "#8b5cf6"},
	{"翡翠", "#10b981"},
	{"青碧", "#06b6d4"},
	{"琥珀", "#f59e0b"},
	{"玫瑰", "#f43f5e"},
	{"珊瑚", "#f97316"},
}

func findThemePreset(id string) ThemePresetSpec {
	id = strings.ToLower(strings.TrimSpace(id))
	for _, p := range themePresets {
		if p.ID == id {
			return p
		}
	}
	return themePresets[0]
}

func parseOptionalHex(raw string) (s.Color, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return s.Color{}, false
	}
	if !strings.HasPrefix(raw, "#") {
		raw = "#" + raw
	}
	c, err := s.ParseHex(raw)
	if err != nil {
		return s.Color{}, false
	}
	return c, true
}

func isColorDark(c s.Color) bool {
	luma := (299*int(c.R) + 587*int(c.G) + 114*int(c.B)) / 1000
	return luma < 128
}

func buildStyledTheme(dark bool, preset ThemePresetSpec, customAccent, customBg, customSurface string, radius float32, density string) *ui.Theme {
	var t *ui.Theme
	if dark {
		t = ui.DarkTheme()
	} else {
		t = ui.LightTheme()
	}

	// Apply preset surface/background palette with warm-stone / deep-charcoal calibrated neutrals.
	if dark {
		if bg, ok := parseOptionalHex(preset.DarkBg); ok {
			t.Background = bg
		} else {
			t.Background = s.Hex("#111113")
		}
		if surf, ok := parseOptionalHex(preset.DarkSurface); ok {
			t.Surface = surf
		} else {
			t.Surface = s.Hex("#1A1A1E")
		}
		t.SurfaceHover = t.Surface.Mix(s.RGB(255, 255, 255), 0.06)
		t.SurfacePressed = t.Surface.Mix(s.RGB(255, 255, 255), 0.12)
		t.Border = t.Surface.Mix(s.RGB(255, 255, 255), 0.13)
		t.BorderStrong = t.Surface.Mix(s.RGB(255, 255, 255), 0.24)
	} else {
		if bg, ok := parseOptionalHex(preset.LightBg); ok {
			t.Background = bg
		} else {
			t.Background = s.Hex("#F4F4F2")
		}
		if surf, ok := parseOptionalHex(preset.LightSurf); ok {
			t.Surface = surf
		} else {
			t.Surface = s.Hex("#FFFFFF")
		}
		t.Text = s.Hex("#18181B")
		t.TextMuted = s.Hex("#71717A")
		t.SurfaceHover = s.Hex("#F5F5F3")
		t.SurfacePressed = s.Hex("#ECECE8")
		t.Border = s.Hex("#E6E6E1")
		t.BorderStrong = s.Hex("#D4D4CE")
		t.Selection = s.Hex("#ECECE8")
	}

	// Apply custom background / surface overrides when present.
	if bg, ok := parseOptionalHex(customBg); ok {
		t.Background = bg
		t.Dark = isColorDark(bg)
		if t.Dark {
			t.Text = s.Hex("#f4f4f5")
			t.TextMuted = s.Hex("#a1a1aa")
			t.Surface = bg.Mix(s.RGB(255, 255, 255), 0.06)
			t.SurfaceHover = bg.Mix(s.RGB(255, 255, 255), 0.11)
			t.SurfacePressed = bg.Mix(s.RGB(255, 255, 255), 0.16)
			t.Border = bg.Mix(s.RGB(255, 255, 255), 0.16)
			t.Scrollbar = s.RGBA(255, 255, 255, 0.35)
		} else {
			t.Text = s.Hex("#18181b")
			t.TextMuted = s.Hex("#71717a")
			t.Surface = bg.Mix(s.RGB(0, 0, 0), 0.04)
			t.SurfaceHover = bg.Mix(s.RGB(0, 0, 0), 0.08)
			t.SurfacePressed = bg.Mix(s.RGB(0, 0, 0), 0.12)
			t.Border = bg.Mix(s.RGB(0, 0, 0), 0.13)
			t.Scrollbar = s.RGBA(0, 0, 0, 0.32)
		}
	}
	if surf, ok := parseOptionalHex(customSurface); ok {
		t.Surface = surf
		if t.Dark {
			t.SurfaceHover = surf.Mix(s.RGB(255, 255, 255), 0.06)
			t.SurfacePressed = surf.Mix(s.RGB(255, 255, 255), 0.12)
			t.Border = surf.Mix(s.RGB(255, 255, 255), 0.15)
		} else {
			t.SurfaceHover = surf.Mix(s.RGB(0, 0, 0), 0.05)
			t.SurfacePressed = surf.Mix(s.RGB(0, 0, 0), 0.10)
			t.Border = surf.Mix(s.RGB(0, 0, 0), 0.13)
		}
	}

	// Apply accent color (custom accent overrides preset accent).
	if acc, ok := parseOptionalHex(customAccent); ok {
		t = t.WithAccent(acc)
	} else if acc, ok := parseOptionalHex(preset.Accent); ok {
		t = t.WithAccent(acc)
	}

	if radius >= 0 && radius <= 16 {
		t.Radius = radius
	}
	switch strings.ToLower(strings.TrimSpace(density)) {
	case "compact":
		t.Spacing = 3
	case "roomy":
		t.Spacing = 5
	default:
		t.Spacing = 4
	}
	return t
}

func (a *App) currentThemePair() (mode string, light, dark *ui.Theme) {
	mode = strings.ToLower(strings.TrimSpace(a.setTheme.Peek()))
	preset := findThemePreset(a.setThemePreset.Peek())
	customAccent := strings.TrimSpace(a.setCustomAccent.Peek())
	customBg := strings.TrimSpace(a.setCustomBg.Peek())
	customSurf := strings.TrimSpace(a.setCustomSurf.Peek())
	radius := a.setThemeRadius.Peek()
	density := a.setThemeDensity.Peek()

	// If user selected a dark-only curated preset (e.g. midnight/obsidian) and mode wasn't explicitly light, keep it dark.
	if preset.ForceDark && mode == "system" {
		mode = "dark"
	}
	if bg, ok := parseOptionalHex(customBg); ok && preset.ID == "custom" {
		if isColorDark(bg) {
			mode = "dark"
		} else {
			mode = "light"
		}
	}

	light = buildStyledTheme(false, preset, customAccent, customBg, customSurf, radius, density)
	dark = buildStyledTheme(true, preset, customAccent, customBg, customSurf, radius, density)
	return mode, light, dark
}

// applyCurrentTheme updates OS window chrome theme, MyGo UI palette, and embedded terminal colors live.
func (a *App) applyCurrentTheme() {
	mode, light, dark := a.currentThemePair()

	if a.Window != nil {
		switch mode {
		case "light":
			mygo.Theme.SetSource(mygo.ThemeLight)
		case "dark":
			mygo.Theme.SetSource(mygo.ThemeDark)
		default:
			mygo.Theme.SetSource(mygo.ThemeSystem)
		}
	}

	if ctx := a.uiCtxPtr.Load(); ctx != nil {
		switch mode {
		case "light":
			ctx.SetTheme(light)
		case "dark":
			ctx.SetTheme(dark)
		default:
			ctx.SetThemes(light, dark)
		}
	}

	a.applyNotesTheme()

	for _, tab := range a.termTabs.Peek() {
		if tab != nil {
			if t := tab.Term.Peek(); t != nil {
				a.syncTerminalTheme(t)
			}
		}
	}
}

func (a *App) syncTerminalTheme(t *terminal.Terminal) {
	if t == nil {
		return
	}
	mode, light, dark := a.currentThemePair()
	lt := terminal.LightTheme()
	lt.Background = light.Background
	lt.Foreground = light.Text
	lt.Cursor = light.Accent

	dt := terminal.DarkTheme()
	dt.Background = dark.Background
	dt.Foreground = dark.Text
	dt.Cursor = dark.Accent

	switch mode {
	case "light":
		t.SetTheme(lt, lt)
	case "dark":
		t.SetTheme(dt, dt)
	default:
		t.SetTheme(lt, dt)
	}
}

func (a *App) saveThemeConfig() {
	a.cfgMu.Lock()
	a.cfg.Theme = a.setTheme.Peek()
	a.cfg.ThemePreset = a.setThemePreset.Peek()
	a.cfg.CustomAccent = strings.TrimSpace(a.setCustomAccent.Peek())
	a.cfg.CustomBg = strings.TrimSpace(a.setCustomBg.Peek())
	a.cfg.CustomSurface = strings.TrimSpace(a.setCustomSurf.Peek())
	a.cfg.ThemeRadius = a.setThemeRadius.Peek()
	a.cfg.ThemeDensity = a.setThemeDensity.Peek()
	_ = config.Save(a.HomeDir, a.cfg)
	a.cfgMu.Unlock()
}

// SelectThemeMode switches between "light", "dark", and "system" immediately and persists it.
func (a *App) SelectThemeMode(mode string) {
	a.setTheme.Set(mode)
	a.applyCurrentTheme()
	a.saveThemeConfig()
}

// CycleThemeMode cycles system -> dark -> light -> system for one-click sidebar toggling.
func (a *App) CycleThemeMode() {
	switch a.setTheme.Peek() {
	case "dark":
		a.SelectThemeMode("light")
		a.toast("已切换为浅色主题")
	case "light":
		a.SelectThemeMode("system")
		a.toast("已切换为跟随系统主题")
	default:
		a.SelectThemeMode("dark")
		a.toast("已切换为暗色主题")
	}
}

// SelectThemePreset applies a curated preset live and persists it.
func (a *App) SelectThemePreset(presetID string) {
	p := findThemePreset(presetID)
	a.setThemePreset.Set(p.ID)
	if p.ID != "custom" {
		a.setCustomAccent.Set("")
		a.setCustomBg.Set("")
		a.setCustomSurf.Set("")
		if p.ForceDark {
			a.setTheme.Set("dark")
		}
	} else if strings.TrimSpace(a.setCustomAccent.Peek()) == "" {
		a.setCustomAccent.Set(p.Accent)
	}
	a.applyCurrentTheme()
	a.saveThemeConfig()
	a.toast("已应用主题: " + p.Name)
}

// ApplyCustomAccent applies a custom HEX accent color live.
func (a *App) ApplyCustomAccent(hex string) {
	a.setCustomAccent.Set(hex)
	a.applyCurrentTheme()
	a.saveThemeConfig()
}

// ResetDefaultTheme restores MCore's default theme settings.
func (a *App) ResetDefaultTheme() {
	a.setTheme.Set("system")
	a.setThemePreset.Set("default")
	a.setCustomAccent.Set("")
	a.setCustomBg.Set("")
	a.setCustomSurf.Set("")
	a.setThemeRadius.Set(6)
	a.setThemeDensity.Set("normal")
	a.applyCurrentTheme()
	a.saveThemeConfig()
	a.toast("已恢复默认主题")
}
