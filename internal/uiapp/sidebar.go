package uiapp

import (
	"fmt"
	"slices"
	"strings"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"mcore/internal/config"
	"mcore/internal/proxy"
)

// DefaultNavOrder defines the default primary sidebar ordering ("对话" right after "终端", followed by "Agent 调试").
var DefaultNavOrder = []string{
	NavProxy,
	NavTerminal,
	NavChat,
	NavOpsDebug,
	NavMemory,
	NavLanShare,
	NavDevTools,
	NavStudio,
	NavCode,
	NavMarket,
}

func navDisplayLabel(id string) string {
	switch id {
	case NavProxy:
		return "代理"
	case NavTerminal:
		return "终端"
	case NavChat:
		return "对话"
	case NavOpsDebug:
		return "Agent 调试"
	case NavMemory:
		return "记忆库"
	case NavLanShare:
		return "局域网"
	case NavDevTools:
		return "开发工具"
	case NavStudio:
		return "图片编辑"
	case NavCode:
		return "代码编辑"
	case NavMarket:
		return "插件市场"
	default:
		return id
	}
}

func normalizeNavOrder(saved []string) []string {
	out := make([]string, 0, len(DefaultNavOrder))
	seen := map[string]bool{}
	for _, id := range saved {
		if slices.Contains(DefaultNavOrder, id) && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	for _, id := range DefaultNavOrder {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

func (a *App) activateNavAt(idx int) {
	order := a.navOrder.Peek()
	if idx >= 0 && idx < len(order) {
		a.activeNav.Set(order[idx])
	}
}

// MoveNavItem moves a primary sidebar menu item up (delta=-1) or down (delta=+1) and persists it.
func (a *App) MoveNavItem(id string, delta int) {
	cur := append([]string(nil), a.navOrder.Peek()...)
	idx := slices.Index(cur, id)
	if idx < 0 {
		return
	}
	target := idx + delta
	if target < 0 || target >= len(cur) {
		return
	}
	cur[idx], cur[target] = cur[target], cur[idx]
	a.navOrder.Set(cur)
	a.cfgMu.Lock()
	a.cfg.NavOrder = append([]string(nil), cur...)
	_ = config.Save(a.HomeDir, a.cfg)
	a.cfgMu.Unlock()
}

// ResetNavOrder restores the default sidebar navigation order.
func (a *App) ResetNavOrder() {
	def := append([]string(nil), DefaultNavOrder...)
	a.navOrder.Set(def)
	a.cfgMu.Lock()
	a.cfg.NavOrder = def
	_ = config.Save(a.HomeDir, a.cfg)
	a.cfgMu.Unlock()
	a.toast("已恢复默认菜单顺序")
}

func (a *App) sidebarView() {
	c := ui.Current()
	bar := c.TitleBar()
	vibrant := c.Vibrancy()

	ui.Column().Style(s.Dynamic(func() s.Attr {
		bg := s.Background(s.LightDark(s.Hex("#F7F7F5"), s.Hex("#141417")))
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
		// Draggable brand header with framed MCore mark & quick action pills.
		ui.Row().DragWindow().Style(s.Dynamic(func() s.Attr {
			b := bar.Get()
			topPad := max(b.Bottom, 14)
			return s.Of(
				s.Width(s.Fill),
				s.Padding(topPad, 12, 10, 14),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.Gap(6),
			)
		})).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
				ui.Box().Style(
					s.Width(24),
					s.Height(24),
					s.Radius(7),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Background(s.Palette.Accent),
				).Children(func() {
					ui.Icon(mcoreLogo).Label("MCore").Style(s.Height(16), s.Width(16), s.TextColor(s.Hex("#FFFFFF")))
				})
				ui.Text("MCore").Style(s.FontSize(15), s.FontWeight(s.Bold), s.TextColor(s.Palette.Text))
			})
			ui.Row().Style(s.Align(s.Center), s.Gap(4)).Children(func() {
				ui.Button("📝 速记").
					Tooltip(func() string {
						if hk := FormatHotkeyDisplay(a.setNotesHotkey.Get()); hk != "" {
							return "打开/隐藏纯本地置顶浮窗速记本（支持文字与图片粘贴，全局快捷键: " + hk + "）"
						}
						return "打开/隐藏纯本地置顶浮窗速记本（支持文字与图片粘贴）"
					}).
					Style(s.Padding(3, 8), s.Radius(999), s.FontSize(10), s.Background(s.Palette.Surface), s.BorderWidth(1), s.BorderColor(s.Palette.Border), s.Hover(s.Background(s.Palette.SurfaceHover))).
					OnClick(a.ToggleNotesWindow)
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
					Style(s.Padding(3, 8), s.Radius(999), s.FontSize(10), s.Background(s.Palette.Surface), s.BorderWidth(1), s.BorderColor(s.Palette.Border), s.Hover(s.Background(s.Palette.SurfaceHover))).
					OnClick(a.CycleThemeMode)
				ui.Button("托盘").
					Tooltip(func() string {
						if hk := FormatHotkeyDisplay(a.setToggleHotkey.Get()); hk != "" {
							return "隐藏到右下角系统托盘并在后台继续运行（全局快捷键: " + hk + "）"
						}
						return "隐藏到右下角系统托盘并在后台继续运行"
					}).
					Style(s.Padding(3, 8), s.Radius(999), s.FontSize(10), s.Background(s.Palette.Surface), s.BorderWidth(1), s.BorderColor(s.Palette.Border), s.Hover(s.Background(s.Palette.SurfaceHover))).
					OnClick(a.HideToTray)
			})
		})

		// Primary pill navigation with uniform 16x16 SVG icon family (follows user-customizable order).
		ui.ScrollView().Style(s.Width(s.Fill), s.Grow(1), s.Padding(4, 10, 8, 10), s.Gap(12)).Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.Gap(2)).Children(func() {
				ui.Box().Style(s.Width(s.Fill), s.Padding(2, 10, 4, 10)).Children(func() {
					ui.Text("工具台").Style(stSectionCaps)
				})
				ui.DynamicOn(func() string {
					return strings.Join(a.navOrder.Get(), "|")
				}, func(_ string) {
					for _, navID := range a.navOrder.Peek() {
						id := navID
						label := navDisplayLabel(id)
						icon := navIconFor(id)
						ui.Button("").
							Label(label).
							Style(
								stSessionRow,
								s.When(func() bool { return a.activeNav.Get() == id }, stNavActiveInk),
							).
							OnClick(func() { a.activeNav.Set(id) }).
							Children(func() {
								ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
									ui.Row().Style(s.Align(s.Center), s.Gap(9)).Children(func() {
										if icon != nil {
											ui.Icon(icon).Style(s.Width(15), s.Height(15))
										}
										ui.Text(label).Style(s.FontSize(12))
									})
									switch id {
									case NavProxy:
										ui.Text(func() string {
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
												return stSoftSuccess
											}
											if snap.Connecting {
												return stSoftWarning
											}
											return stSoftMuted
										}))
									case NavTerminal:
										ui.Show(func() bool { return a.missingCLICount() > 0 }, func() {
											ui.Text(func() string { return fmt.Sprintf("缺%d", a.missingCLICount()) }).Style(stSoftWarning)
										})
									case NavChat:
										ui.Show(a.chatStreaming, func() {
											ui.Text("生成中").Style(stSoftInfo)
										})
									case NavOpsDebug:
										ui.Show(a.opsConnected, func() {
											ui.Text(func() string {
												n := len(a.opsServers.Get())
												if n > 0 {
													return fmt.Sprintf("%d台", n)
												}
												return "已连"
											}).Style(stSoftSuccess)
										})
									case NavMemory:
										ui.Show(a.memWebSyncOn, func() {
											ui.Text("同步").Style(stSoftSuccess)
										})
									case NavLanShare:
										ui.Show(func() bool {
											return a.lanUnreadCount.Get() > 0 || len(a.lanOffers.Get()) > 0
										}, func() {
											ui.Text(func() string {
												n := a.lanUnreadCount.Get() + len(a.lanOffers.Get())
												return fmt.Sprintf("%d", n)
											}).Style(stSoftInfo)
										})
									case NavDevTools:
										ui.Show(func() bool { return a.missingDevToolCount() > 0 }, func() {
											ui.Text(func() string { return fmt.Sprintf("缺%d", a.missingDevToolCount()) }).Style(stSoftWarning)
										})
									case NavMarket:
										ui.Show(func() bool { return a.enabledPluginCount() > 0 }, func() {
											ui.Text(func() string { return fmt.Sprintf("%d", a.enabledPluginCount()) }).Style(stSoftInfo)
										})
									}
								})
							})
					}
				})
			})

			// Dynamically mounted sidebar entries for enabled installed plugins (bundle / native workspace).
			ui.Show(func() bool {
				for _, it := range a.pluginInstalled.Get() {
					if it.Enabled && it.Manifest.HasSidebarWorkspace() {
						return true
					}
				}
				return false
			}, func() {
				ui.Column().Style(s.Width(s.Fill), s.Gap(2)).Children(func() {
					ui.Box().Style(s.Width(s.Fill), s.Padding(2, 10, 4, 10)).Children(func() {
						ui.Text("已装插件").Style(stSectionCaps)
					})
					ui.DynamicOn(func() string {
						var b strings.Builder
						for _, it := range a.pluginInstalled.Get() {
							if it.Enabled && it.Manifest.HasSidebarWorkspace() {
								b.WriteString(it.Manifest.ID)
								b.WriteByte(':')
								b.WriteString(it.Manifest.Name)
								b.WriteByte('|')
							}
						}
						return b.String()
					}, func(_ string) {
						for _, item := range a.pluginInstalled.Peek() {
							if !item.Enabled || !item.Manifest.HasSidebarWorkspace() {
								continue
							}
							it := item
							navID := NavPluginPrefix + it.Manifest.ID
							ui.Button("").
								Label("◆ "+it.Manifest.Name).
								Style(
									stSessionRow,
									s.When(func() bool { return a.activeNav.Get() == navID }, stNavActiveInk),
								).
								OnClick(func() {
									a.refreshPluginPanels()
									a.activeNav.Set(navID)
								}).
								Children(func() {
									ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
										ui.Row().Style(s.Align(s.Center), s.Gap(9)).Children(func() {
											ui.Icon(icNavPlugin).Style(s.Width(14), s.Height(14))
											ui.Text(it.Manifest.Name).Style(s.FontSize(12))
										})
										if it.Manifest.Runtime == "bundle" {
											ui.Text("包").Style(stSoftMuted)
										}
									})
								})
						}
					})
				})
			})

			ui.Column().Style(s.Width(s.Fill), s.Gap(2)).Children(func() {
				ui.Box().Style(s.Width(s.Fill), s.Padding(2, 10, 4, 10)).Children(func() {
					ui.Text("配置").Style(stSectionCaps)
				})
				ui.Button("").
					Label("大模型与主题设置").
					Style(
						stSessionRow,
						s.When(func() bool { return a.activeNav.Get() == NavSettings }, stNavActiveInk),
					).
					OnClick(func() { a.activeNav.Set(NavSettings) }).
					Children(func() {
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(9)).Children(func() {
							ui.Icon(icNavSettings).Style(s.Width(15), s.Height(15))
							ui.Text("大模型与主题设置").Style(s.FontSize(12))
						})
					})
			})
		})

		// Update notification strip when a newer GitHub Release is available.
		ui.Show(func() bool { return a.availableRelease.Get() != nil }, func() {
			ui.Box().Style(s.Width(s.Fill), s.Padding(0, 10, 6, 10)).Children(func() {
				ui.Row().Style(
					s.Width(s.Fill),
					s.Padding(8, 11),
					s.Radius(12),
					s.Align(s.Center),
					s.Justify(s.SpaceBetween),
					s.Gap(6),
					s.Background(s.LightDark(s.Hex("#E8F0FE"), s.Hex("#16233B"))),
					s.BorderWidth(1),
					s.BorderColor(s.LightDark(s.Hex("#BFDBFE"), s.Hex("#1E3A8A"))),
				).Children(func() {
					ui.Text(func() string {
						if rel := a.availableRelease.Get(); rel != nil {
							return "新版本 v" + rel.Version
						}
						return ""
					}).Style(s.FontSize(11), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Accent))
					ui.PrimaryButton("升级").
						Style(s.Padding(3, 9), s.Radius(999), s.FontSize(11)).
						OnClick(func() { a.activeNav.Set(NavSettings) })
				})
			})
		})

		// Inset Bento Direct vs Proxy quick-switch card in sidebar footer.
		ui.Box().Style(s.Width(s.Fill), s.Padding(0, 10, 8, 10)).Children(func() {
			ui.Column().Style(s.Dynamic(func() s.Attr {
				snap := a.proxySnap.Get()
				border := s.Palette.Border
				if snap.Running {
					border = s.LightDark(s.Hex("#86EFAC"), s.Hex("#166534"))
				} else if snap.Connecting {
					border = s.LightDark(s.Hex("#FDE68A"), s.Hex("#854D0E"))
				}
				return s.Of(
					s.Width(s.Fill),
					s.Padding(11, 12),
					s.Gap(6),
					s.Radius(14),
					s.BorderWidth(1),
					s.BorderColor(border),
					s.Background(s.Palette.Surface),
					s.Shadow(s.BoxShadow{Y: 2, Blur: 8, Color: s.RGBA(15, 23, 42, 0.045)}),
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

					ui.Button(func() string {
						snap := a.proxySnap.Get()
						if snap.Running {
							return proxy.ModeLabel(snap.Mode) + " ↻"
						}
						return proxy.ModeLabel(proxy.Mode(a.proxyMode.Get())) + " ↻"
					}).
						Tooltip("点击一键切换代理模式：PAC 智能分流 → 全局系统代理 → 仅本地端口（运行中直接热切换，不中断连接）").
						Disabled(a.proxyBusy).
						Style(s.Dynamic(func() s.Attr {
							if a.proxySnap.Get().Running {
								return s.Of(stSoftSuccess, s.BorderWidth(0), s.Padding(2, 7))
							}
							return s.Of(stSoftMuted, s.BorderWidth(0), s.Padding(2, 7))
						})).
						OnClick(a.CycleProxyMode)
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
							s.Radius(999),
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
							s.Radius(999),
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
		})

		// Global Workspace directory footer (inset rounded Bento strip).
		ui.Box().Style(s.Width(s.Fill), s.Padding(0, 10, 6, 10)).Children(func() {
			ui.Row().Style(
				s.Width(s.Fill),
				s.Padding(8, 11),
				s.Radius(12),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.Gap(6),
				s.Background(s.Palette.Surface),
				s.BorderWidth(1),
				s.BorderColor(s.Palette.Border),
			).Children(func() {
				ui.Row().Style(s.Align(s.Center), s.Gap(7), s.Grow(1)).Children(func() {
					ui.Icon(icFolder).Style(s.Width(14), s.Height(14), s.TextColor(s.Palette.TextMuted))
					ui.Column().Style(s.Grow(1), s.Gap(1)).Children(func() {
						ui.Text("当前工作区（全局）").Style(s.FontSize(10), s.TextColor(s.Palette.TextMuted))
						ui.Text(a.workspaceLabel).
							Tooltip(func() string { return a.setWorkspace.Get() }).
							Style(s.FontSize(12), s.FontWeight(s.Semibold), s.NoWrap(true))
					})
				})
				ui.Row().Style(s.Gap(4), s.Align(s.Center)).Children(func() {
					ui.Button("打开").
						Tooltip("在文件管理器中打开当前工作区目录").
						Style(stGhostBtn, s.Padding(3, 7)).
						OnClick(func() {
							if ws := a.activeWorkspaceDir(); ws != "" {
								_ = mygo.Shell.OpenPath(ws)
							}
						})
					ui.Button("切换").
						Tooltip("切换全局工作区目录（终端、代码编辑器、代理发现同步生效）").
						Style(stRowBtn, s.Padding(3, 9)).
						OnClick(a.pickWorkspaceDir)
				})
			})
		})

		// Compact version & 1-click update check footer strip.
		ui.Row().Style(
			s.Width(s.Fill),
			s.Padding(2, 14, 8, 14),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
			s.Gap(6),
		).Children(func() {
			ui.Text(func() string {
				base := "MCore v" + a.effectiveAppVersion()
				if last := a.updateLastChecked.Get(); last != "" {
					return base + " · " + last
				}
				return base
			}).Style(s.FontSize(10), s.TextColor(s.Palette.TextMuted), s.NoWrap(true))
			ui.Button(func() string {
				if a.updateInstalling.Get() {
					return "升级中…"
				}
				if a.updateChecking.Get() {
					return "检查中…"
				}
				if rel := a.availableRelease.Get(); rel != nil {
					return "升级 v" + rel.Version
				}
				return "检查更新"
			}).
				Tooltip("立即检测 GitHub Releases 新版本（自动复用 MCore 本地代理，并每 4 小时后台静默检测）").
				Disabled(func() bool { return a.updateChecking.Get() || a.updateInstalling.Get() }).
				Style(
					stGhostBtn,
					s.Padding(2, 7),
					s.FontSize(10),
					s.When(func() bool { return a.availableRelease.Get() != nil },
						s.TextColor(s.Palette.Accent),
						s.FontWeight(s.Semibold),
					),
				).
				OnClick(func() {
					if a.availableRelease.Peek() != nil {
						a.updateDismissedVer.Set("")
						a.activeNav.Set(NavSettings)
						return
					}
					a.CheckForUpdates(true)
				})
		})
	})
}
