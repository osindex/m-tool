package uiapp

import (
	"fmt"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"mcore/internal/proxy"
)

func (a *App) sidebarView() {
	c := ui.Current()
	bar := c.TitleBar()
	vibrant := c.Vibrancy()

	ui.Column().Style(s.Dynamic(func() s.Attr {
		bg := s.Background(s.Palette.Surface)
		if vibrant.Get() {
			bg = s.Background(s.Transparent)
		}
		return s.Of(
			s.Width(s.Fill),
			s.Height(s.Fill),
			bg,
			s.BorderWidth(0, 1, 0, 0),
			s.BorderColor(s.Palette.Border),
		)
	})).Children(func() {
		// Draggable brand header.
		ui.Row().DragWindow().Style(s.Dynamic(func() s.Attr {
			b := bar.Get()
			topPad := max(b.Bottom, 12)
			return s.Of(
				s.Width(s.Fill),
				s.Padding(topPad, 12, 10, 14),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.Gap(6),
			)
		})).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
				ui.Icon(mcoreLogo).Label("MCore").Style(s.Height(22), s.Width(22), s.TextColor(s.Palette.Accent))
				ui.Text("MCore").Style(s.FontSize(15), s.FontWeight(s.Bold), s.TextColor(s.Palette.Text))
			})
			ui.Row().Style(s.Align(s.Center), s.Gap(4)).Children(func() {
				ui.Button(func() string {
					switch a.setTheme.Get() {
					case "dark":
						return "暗色"
					case "light":
						return "浅色"
					default:
						return "自动"
					}
				}).
					Tooltip("一键切换 暗色 / 浅色 / 跟随系统 主题（更多自定义配色请前往设置）").
					Style(s.Padding(2, 6), s.Radius(5), s.FontSize(10)).
					OnClick(a.CycleThemeMode)
				ui.Button("托盘").
					Tooltip("隐藏到右下角系统托盘并在后台继续运行").
					Style(s.Padding(2, 6), s.Radius(5), s.FontSize(10)).
					OnClick(a.HideToTray)
			})
		})

		// Primary 5-module navigation.
		ui.Sidebar(a.activeNav, func() {
			ui.SidebarSection("工具台", nil, func() {
				ui.SidebarItem(NavProxy, nil, "代理").Children(func() {
					ui.Badge(func() string {
						snap := a.proxySnap.Get()
						if snap.Running {
							return "代理中"
						}
						if snap.Connecting {
							return "连接中"
						}
						return "直连"
					}).Style(s.Dynamic(func() s.Attr {
						snap := a.proxySnap.Get()
						if snap.Running {
							return stBadgeSuccess
						}
						if snap.Connecting {
							return stBadgeWarning
						}
						return s.Of()
					}))
				})
				ui.SidebarItem(NavChat, nil, "对话编辑").Children(func() {
					ui.Show(a.chatStreaming, func() {
						ui.Badge("生成中").Style(stBadgeAccent)
					})
				})
				ui.SidebarItem(NavTerminal, nil, "终端").Children(func() {
					ui.Show(func() bool { return a.missingCLICount() > 0 }, func() {
						ui.Badge(func() string { return fmt.Sprintf("缺%d", a.missingCLICount()) }).Style(stBadgeWarning)
					})
				})
				ui.SidebarItem(NavLanShare, nil, "局域网").Children(func() {
					ui.Show(func() bool {
						return a.lanUnreadCount.Get() > 0 || len(a.lanOffers.Get()) > 0
					}, func() {
						ui.Badge(func() string {
							n := a.lanUnreadCount.Get() + len(a.lanOffers.Get())
							return fmt.Sprintf("%d", n)
						}).Style(stBadgeAccent)
					})
				})
				ui.SidebarItem(NavDevTools, nil, "开发工具").Children(func() {
					ui.Show(func() bool { return a.missingDevToolCount() > 0 }, func() {
						ui.Badge(func() string { return fmt.Sprintf("缺%d", a.missingDevToolCount()) }).Style(stBadgeWarning)
					})
				})
				ui.SidebarItem(NavStudio, nil, "图片编辑")
				ui.SidebarItem(NavCode, nil, "代码编辑")
			})
			ui.SidebarSection("配置", nil, func() {
				ui.SidebarItem(NavSettings, nil, "大模型与主题设置")
			})
		}).Label("导航").Style(s.Width(s.Fill), s.Grow(1))

		// Update notification strip when a newer GitHub Release is available.
		ui.Show(func() bool { return a.availableRelease.Get() != nil }, func() {
			ui.Row().Style(
				s.Width(s.Fill),
				s.Padding(7, 12),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.Gap(6),
				s.Background(s.Palette.Selection),
				s.BorderWidth(1, 0, 0, 0),
				s.BorderColor(s.Palette.Border),
			).Children(func() {
				ui.Text(func() string {
					if rel := a.availableRelease.Get(); rel != nil {
						return "新版本 v" + rel.Version
					}
					return ""
				}).Style(s.FontSize(11), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Accent))
				ui.PrimaryButton("升级").
					Style(s.Padding(3, 8), s.Radius(6), s.FontSize(11)).
					OnClick(func() { a.activeNav.Set(NavSettings) })
			})
		})

		// High-contrast Direct vs Proxy quick-switch card in sidebar.
		ui.Column().Style(s.Dynamic(func() s.Attr {
			snap := a.proxySnap.Get()
			accent := s.Palette.BorderStrong
			if snap.Running {
				accent = s.Palette.Success
			} else if snap.Connecting {
				accent = s.Palette.Warning
			}
			return s.Of(
				s.Width(s.Fill),
				s.Padding(10, 12),
				s.Gap(6),
				s.BorderWidth(1, 0, 0, 4),
				s.BorderColor(accent),
				s.Background(s.Palette.Background),
			)
		})).Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(6)).Children(func() {
				ui.Text(func() string {
					snap := a.proxySnap.Get()
					if snap.Running {
						return "● 代理模式"
					}
					if snap.Connecting {
						return "◐ 正在切换…"
					}
					return "○ 直连环境"
				}).Style(s.Dynamic(func() s.Attr {
					snap := a.proxySnap.Get()
					if snap.Running {
						return s.Of(s.FontSize(12), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Success))
					}
					if snap.Connecting {
						return s.Of(s.FontSize(12), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Warning))
					}
					return s.Of(s.FontSize(12), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
				}))

				ui.Badge(func() string {
					snap := a.proxySnap.Get()
					if snap.Running {
						return proxy.ModeLabel(snap.Mode)
					}
					return "未代理"
				}).Style(s.Dynamic(func() s.Attr {
					if a.proxySnap.Get().Running {
						return stBadgeSuccess
					}
					return s.Of()
				}))
			})

			ui.Text(func() string {
				snap := a.proxySnap.Get()
				if snap.ActiveEntry != nil && (snap.Running || snap.Connecting) {
					return snap.ActiveEntry.Node.Name
				}
				if ent, ok := a.selectedEntry(); ok {
					return "待连: " + ent.Node.Name
				}
				cat := a.proxyCatalog.Get()
				return fmt.Sprintf("共 %d 个可用节点", len(cat.Entries))
			}).Style(s.FontSize(12), s.FontWeight(s.Medium), s.NoWrap(true))

			ui.Text(func() string {
				snap := a.proxySnap.Get()
				if snap.Running {
					return fmt.Sprintf("HTTP %s", snap.HTTPAddr)
				}
				return "所有请求当前直接联网"
			}).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted), s.NoWrap(true))

			// Two-button explicit Direct vs Proxy switch right inside sidebar!
			ui.Row().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
				ui.Button("直连").
					Style(
						s.Grow(1),
						s.Padding(5, 8),
						s.Radius(7),
						s.FontSize(11),
						s.When(func() bool { return !a.proxySnap.Get().Running && !a.proxySnap.Get().Connecting },
							s.Background(s.Palette.Selection),
							s.BorderColor(s.Palette.BorderStrong),
							s.FontWeight(s.Semibold),
						),
					).
					Disabled(func() bool {
						return a.proxyBusy.Get() || (!a.proxySnap.Get().Running && !a.proxySnap.Get().Connecting)
					}).
					OnClick(a.stopProxy)

				ui.PrimaryButton(func() string {
					if a.proxySnap.Get().Running {
						return "代理中"
					}
					return "开启代理"
				}).
					Style(
						s.Grow(1),
						s.Padding(5, 8),
						s.Radius(7),
						s.FontSize(11),
						s.When(func() bool { return a.proxySnap.Get().Running },
							s.Background(s.Palette.Success),
							s.BorderColor(s.Palette.Success),
						),
					).
					Disabled(func() bool {
						if a.proxyBusy.Get() || a.proxySnap.Get().Running {
							return true
						}
						_, ok := a.selectedEntry()
						return !ok
					}).
					OnClick(a.startSelectedProxy)
			})
		})

		// Global Workspace directory footer (switchable from ANY module).
		ui.Row().Style(
			s.Width(s.Fill),
			s.Padding(8, 12),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
			s.Gap(6),
			s.Background(s.Palette.Background),
			s.BorderWidth(1, 0, 0, 0),
			s.BorderColor(s.Palette.Border),
		).Children(func() {
			ui.Column().Style(s.Grow(1), s.Gap(1)).Children(func() {
				ui.Text("当前工作区（全局）").Style(s.FontSize(10), s.TextColor(s.Palette.TextMuted))
				ui.Text(a.workspaceLabel).
					Tooltip(func() string { return a.setWorkspace.Get() }).
					Style(s.FontSize(12), s.FontWeight(s.Semibold), s.NoWrap(true))
			})
			ui.Row().Style(s.Gap(4), s.Align(s.Center)).Children(func() {
				ui.Button("打开").
					Tooltip("在文件管理器中打开当前工作区目录").
					Style(stGhostBtn).
					OnClick(func() {
						if ws := a.activeWorkspaceDir(); ws != "" {
							_ = mygo.Shell.OpenPath(ws)
						}
					})
				ui.Button("切换").
					Tooltip("切换全局工作区目录（终端、代码编辑器、代理发现同步生效）").
					Style(stRowBtn).
					OnClick(a.pickWorkspaceDir)
			})
		})
	})
}
