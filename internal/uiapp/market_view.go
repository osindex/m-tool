package uiapp

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"runtime"
	"slices"
	"strings"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"mcore/internal/config"
	"mcore/internal/plugin"
)

func (a *App) pluginProxyFunc() func(*http.Request) (*url.URL, error) {
	if a.proxyMgr == nil {
		return nil
	}
	return a.proxyMgr.HTTPProxyFunc(func() bool {
		return a.proxyMgr != nil && a.proxyMgr.Snapshot().Running
	})
}

func (a *App) enabledPluginCount() int {
	n := 0
	for _, it := range a.pluginInstalled.Get() {
		if it.Enabled {
			n++
		}
	}
	return n
}

// RefreshPluginsUI refreshes reactive catalog, installed list, and native panel signals.
func (a *App) RefreshPluginsUI() {
	if a.plugins == nil {
		return
	}
	a.pluginCatalog.Set(a.plugins.Catalog())
	a.pluginInstalled.Set(a.plugins.ListInstalled())
	a.pluginRevision.Update(func(v int) int { return v + 1 })
	a.refreshPluginPanels()
}

func (a *App) refreshPluginPanels() {
	if a.plugins == nil {
		return
	}
	// In headless/test mode (Window == nil) keep synchronous refresh so ui.NewTester assertions observe immediately;
	// in live windowed UI run git/directory scans off the main UI thread.
	if a.Window != nil {
		a.refreshPluginPanelsAsync()
		return
	}
	a.cfgMu.Lock()
	model := a.cfg.Model
	ws := a.cfg.WorkspaceDir
	a.cfgMu.Unlock()
	panels := a.plugins.RenderPanels(plugin.HostContext{
		WorkspaceDir: ws,
		Model:        model,
	})
	a.pluginPanels.Set(panels)
	a.pluginRevision.Update(func(v int) int { return v + 1 })
}

func (a *App) refreshPluginPanelsAsync() {
	if a.plugins == nil {
		return
	}
	if !a.pluginPanelsBusy.CompareAndSwap(false, true) {
		return
	}
	a.cfgMu.Lock()
	model := a.cfg.Model
	ws := a.cfg.WorkspaceDir
	a.cfgMu.Unlock()
	go func() {
		defer a.pluginPanelsBusy.Store(false)
		panels := a.plugins.RenderPanels(plugin.HostContext{
			WorkspaceDir: ws,
			Model:        model,
		})
		a.post(func() {
			a.pluginPanels.Set(panels)
			a.pluginRevision.Update(func(v int) int { return v + 1 })
		})
	}()
}

func (a *App) saveAndRefreshPluginCatalog() {
	if a.plugins == nil || a.pluginRefreshing.Peek() {
		return
	}
	raw := strings.TrimSpace(a.pluginCatalogURL.Peek())
	if raw != "" {
		if _, err := plugin.ParseCatalogSources(raw); err != nil {
			a.toast("插件仓库地址无效: " + err.Error())
			return
		}
	}
	a.cfgMu.Lock()
	a.cfg.PluginCatalogURL = raw
	_ = config.Save(a.HomeDir, a.cfg)
	a.cfgMu.Unlock()

	a.pluginRefreshing.Set(true)
	a.pluginStatus.Set("正在同步公共插件仓库…")
	go func(sources string) {
		cat, err := a.plugins.RefreshRemoteCatalog(context.Background(), sources)
		a.post(func() {
			a.pluginRefreshing.Set(false)
			a.pluginStatus.Set("")
			if err != nil {
				a.toast("同步插件仓库失败: " + err.Error())
				return
			}
			a.pluginCatalog.Set(cat)
			a.RefreshPluginsUI()
			a.toast(fmt.Sprintf("已同步公共插件仓库（共 %d 个插件）", len(cat.Plugins)))
		})
	}(raw)
}

func (a *App) pickAndImportLocalPluginZip() {
	if a.plugins == nil {
		return
	}
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:      a.Window,
			Title:       "选择 MCore 插件包 (.zip)",
			DefaultPath: a.activeWorkspaceDir(),
			Filters: []mygo.FileFilter{
				{Name: "MCore 插件包", Extensions: []string{"zip"}},
			},
		})
		if err != nil || len(paths) == 0 {
			return
		}
		chosen := paths[0]
		a.post(func() {
			a.ImportLocalPluginZip(chosen)
		})
	}()
}

// ImportLocalPluginZip sideloads a local .zip plugin bundle and refreshes the market UI.
func (a *App) ImportLocalPluginZip(zipPath string) {
	if a.plugins == nil {
		return
	}
	a.pluginStatus.Set("正在校验并导入本地插件包…")
	go func(p string) {
		rec, err := a.plugins.InstallLocalBundleZip(p)
		a.post(func() {
			a.pluginStatus.Set("")
			if err != nil {
				a.toast("导入失败: " + err.Error())
				return
			}
			a.clearBundleState(rec.Manifest.ID)
			a.RefreshPluginsUI()
			a.toast("已导入本地插件: " + rec.Manifest.Name)
		})
	}(zipPath)
}

func (a *App) installOrUpdateManifest(man plugin.Manifest) {
	if a.plugins == nil {
		return
	}
	pkgURL, _ := man.ResolvePackage(runtime.GOOS, runtime.GOARCH)
	if strings.TrimSpace(pkgURL) != "" {
		a.pluginStatus.Set("正在下载并校验 " + man.Name + "…")
		go func(target plugin.Manifest) {
			err := a.plugins.InstallWithContext(context.Background(), target)
			a.post(func() {
				a.pluginStatus.Set("")
				if err != nil {
					a.toast("安装失败: " + err.Error())
					return
				}
				a.clearBundleState(target.ID)
				a.RefreshPluginsUI()
				a.toast("已安装 " + target.Name + " v" + target.Version)
			})
		}(man)
		return
	}
	if err := a.plugins.Install(man); err != nil {
		a.toast("安装失败: " + err.Error())
		return
	}
	a.RefreshPluginsUI()
	a.toast("已安装 " + man.Name)
}

func pluginRuntimeLabel(rt plugin.RuntimeKind) string {
	switch rt {
	case plugin.RuntimeBundle:
		return "动态包"
	case plugin.RuntimeSkill:
		return "AI Skill"
	case plugin.RuntimeUISchema:
		return "UI Schema"
	default:
		return "原生面板"
	}
}

func (a *App) marketView() {
	ui.Column().Style(stPane).Children(func() {
		a.topBar("插件市场 · 公共仓库", func() {
			ui.Button("导入本地 ZIP").Style(stPillBtn).OnClick(a.pickAndImportLocalPluginZip)
			ui.Button(func() string {
				if a.pluginRefreshing.Get() {
					return "同步中…"
				}
				return "同步公共仓库"
			}).Style(stInkPillBtn).OnClick(a.saveAndRefreshPluginCatalog)
		})

		ui.ScrollView().Style(s.Width(s.Fill), s.Grow(1), s.Padding(18, 22), s.Gap(14)).Children(func() {
			// Public Repository Source Configuration Card
			ui.Column().Style(stCard, s.Gap(8)).Children(func() {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
					ui.Text("公共插件仓库源（无需登录，支持多个逗号分隔）").Style(stSectionH)
					ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
						ui.Button("恢复默认官方仓").Style(stGhostBtn).OnClick(func() {
							a.pluginCatalogURL.Set(plugin.DefaultPublicCatalogURL)
							a.saveAndRefreshPluginCatalog()
						})
					})
				})
				ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Align(s.Center)).Children(func() {
					ui.TextInput(a.pluginCatalogURL).
						Placeholder("owner/repo 或 https://raw.githubusercontent.com/osindex/m-tool/main/market-catalog.json").
						Style(s.Grow(1))
					ui.Button("保存并同步").Style(stPillBtn).OnClick(a.saveAndRefreshPluginCatalog)
				})
				ui.Text("支持 GitHub 公共仓库简写（如 osindex/m-tool 或 owner/plugins@main）及任意 HTTPS market-catalog.json；代理开启时自动走本地代理。ZIP 插件包下载均执行 SHA-256 校验与沙箱解压。").Style(stMuted)
			})

			// Status line when downloading/syncing
			ui.Show(func() bool { return strings.TrimSpace(a.pluginStatus.Get()) != "" }, func() {
				ui.Row().Style(stDirectBanner, s.Align(s.Center), s.Gap(8)).Children(func() {
					ui.Text(a.pluginStatus.Get).Style(s.FontSize(12), s.TextColor(s.Palette.Accent))
				})
			})

			// Tab Switcher + Search bar
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(10), s.Wrap(true)).Children(func() {
				ui.Segmented(a.pluginTab, "发现插件", "已安装", "原生面板").Label("插件市场标签页")
				ui.Show(func() bool { return a.pluginTab.Get() == 0 }, func() {
					ui.TextInput(a.pluginSearch).Placeholder("搜索插件名称、作者或描述…").Style(s.Width(260))
				})
			})

			// Tab 0: Discover
			ui.Show(func() bool { return a.pluginTab.Get() == 0 }, func() {
				ui.DynamicOn(func() string {
					cat := a.pluginCatalog.Get()
					inst := a.pluginInstalled.Get()
					return fmt.Sprintf("%d|%d|%d|%s|%s", len(cat.Plugins), len(inst), a.pluginRevision.Get(), a.pluginCatFilter.Get(), a.pluginSearch.Get())
				}, func(_ string) {
					cat := a.pluginCatalog.Peek()
					activeCat := a.pluginCatFilter.Peek()
					q := strings.ToLower(strings.TrimSpace(a.pluginSearch.Peek()))

					// Category filter pills
					cats := []string{"全部"}
					for _, p := range cat.Plugins {
						c := strings.TrimSpace(p.Category)
						if c != "" && !slices.Contains(cats, c) {
							cats = append(cats, c)
						}
					}
					ui.Row().Style(s.Width(s.Fill), s.Gap(6), s.Wrap(true)).Children(func() {
						for _, cName := range cats {
							cn := cName
							selected := cn == activeCat
							btnStyle := stRowBtn
							if selected {
								btnStyle = stInkPillBtn
							}
							ui.Button(cn).Style(btnStyle).OnClick(func() {
								a.pluginCatFilter.Set(cn)
							})
						}
					})

					shown := 0
					for _, p := range cat.Plugins {
						if activeCat != "全部" && strings.TrimSpace(p.Category) != activeCat {
							continue
						}
						if q != "" {
							hay := strings.ToLower(p.ID + " " + p.Name + " " + p.Author + " " + p.Category + " " + p.Description)
							if !strings.Contains(hay, q) {
								continue
							}
						}
						shown++
						a.renderMarketPluginCard(p)
					}
					if shown == 0 {
						ui.Column().Style(stCardInset, s.Align(s.Center), s.Padding(24, 16)).Children(func() {
							ui.Text("没有匹配的插件，可清空筛选词或添加新的公共插件仓库源。").Style(stMuted)
						})
					}
				})
			})

			// Tab 1: Installed
			ui.Show(func() bool { return a.pluginTab.Get() == 1 }, func() {
				ui.DynamicOn(func() string {
					list := a.pluginInstalled.Get()
					var b strings.Builder
					for _, it := range list {
						b.WriteString(it.Manifest.ID)
						b.WriteByte(':')
						b.WriteString(it.Manifest.Version)
						b.WriteByte(':')
						if it.Enabled {
							b.WriteByte('1')
						} else {
							b.WriteByte('0')
						}
						b.WriteByte('|')
					}
					return b.String()
				}, func(_ string) {
					list := a.pluginInstalled.Peek()
					if len(list) == 0 {
						ui.Column().Style(stCardInset, s.Align(s.Center), s.Padding(24, 16), s.Gap(8)).Children(func() {
							ui.Text("尚未安装任何插件").Style(stSectionH)
							ui.Text("可以在「发现插件」一键安装，或点击右上角「导入本地 ZIP」体验社区插件。").Style(stMuted)
						})
						return
					}
					for _, item := range list {
						it := item
						a.renderInstalledPluginCard(it)
					}
				})
			})

			// Tab 2: Native Panels overview
			ui.Show(func() bool { return a.pluginTab.Get() == 2 }, func() {
				ui.Row().Style(s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Align(s.Center)).Children(func() {
					ui.Text("已启用的原生扩展面板").Style(stSectionH)
					ui.Button("刷新面板数据").Style(stRowBtn).OnClick(func() {
						a.refreshPluginPanels()
						a.toast("已刷新原生面板")
					})
				})
				ui.DynamicOn(func() string {
					return fmt.Sprintf("%d|%d|%d", len(a.pluginPanels.Get()), len(a.pluginInstalled.Get()), a.pluginRevision.Get())
				}, func(_ string) {
					panels := a.pluginPanels.Peek()
					if len(panels) == 0 {
						ui.Column().Style(stCardInset, s.Align(s.Center), s.Padding(24, 16)).Children(func() {
							ui.Text("暂无已启用的原生面板插件（可在「发现插件」安装「Git 工作台」或「工作区审计」）。").Style(stMuted)
						})
						return
					}
					for _, spec := range panels {
						a.renderDeclarativePanelSpec(spec)
					}
				})
			})
		})
	})
}

func (a *App) renderMarketPluginCard(man plugin.Manifest) {
	m := man
	installed, enabled := false, false
	hasUpdate := false
	if a.plugins != nil {
		installed, enabled = a.plugins.IsInstalled(m.ID)
		hasUpdate = a.plugins.HasUpdate(m)
	}
	ui.Row().Style(stCard, s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(12)).Children(func() {
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(5)).Children(func() {
			ui.Row().Style(s.Gap(6), s.Align(s.Center), s.Wrap(true)).Children(func() {
				ui.Text(m.Name).Style(stSectionH)
				ui.Text("v" + m.Version).Style(stSoftMuted)
				if m.Category != "" {
					ui.Text(m.Category).Style(stSoftInfo)
				}
				ui.Text(pluginRuntimeLabel(m.Runtime)).Style(stSoftMuted)
				if m.HasSidebarWorkspace() {
					ui.Text("侧栏工作台").Style(stSoftSuccess)
				}
				if m.Author != "" {
					ui.Text("by " + m.Author).Style(stMonoSmall)
				}
			})
			if m.Description != "" {
				ui.Text(m.Description).Style(stMuted)
			}
			if m.Homepage != "" || (m.SourceRepo != "" && m.SourceRepo != "builtin") {
				src := m.Homepage
				if src == "" {
					src = m.SourceRepo
				}
				ui.Text("来源: " + src).Style(stMonoSmall)
			}
		})

		ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
			if installed {
				if enabled {
					ui.Text("已启用").Style(stSoftSuccess)
				} else {
					ui.Text("已停用").Style(stSoftWarning)
				}
				if hasUpdate {
					ui.Button("更新 v"+m.Version).Style(stInkPillBtn).OnClick(func() {
						a.installOrUpdateManifest(m)
					})
				}
				if enabled && m.HasSidebarWorkspace() {
					ui.Button("打开").Style(stRowBtn).OnClick(func() {
						a.refreshPluginPanels()
						a.activeNav.Set(NavPluginPrefix + m.ID)
					})
				}
				ui.Button("卸载").Style(stRowBtn).OnClick(func() {
					if a.plugins != nil {
						_ = a.plugins.Uninstall(m.ID)
						a.clearBundleState(m.ID)
						if a.activeNav.Peek() == NavPluginPrefix+m.ID {
							a.activeNav.Set(NavMarket)
						}
						a.RefreshPluginsUI()
						a.toast("已卸载 " + m.Name)
					}
				})
			} else {
				ui.Button("安装").Style(stInkPillBtn).OnClick(func() {
					a.installOrUpdateManifest(m)
				})
			}
		})
	})
}

func (a *App) renderInstalledPluginCard(it plugin.InstalledPlugin) {
	m := it.Manifest
	ui.Row().Style(stCard, s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(12)).Children(func() {
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(5)).Children(func() {
			ui.Row().Style(s.Gap(6), s.Align(s.Center), s.Wrap(true)).Children(func() {
				ui.Text(m.Name).Style(stSectionH)
				ui.Text("v" + m.Version).Style(stSoftMuted)
				ui.Text(pluginRuntimeLabel(m.Runtime)).Style(stSoftInfo)
				if it.LocalImport {
					ui.Text("本地导入").Style(stSoftWarning)
				}
				if it.Enabled {
					ui.Text("已启用").Style(stSoftSuccess)
				} else {
					ui.Text("已停用").Style(stSoftWarning)
				}
			})
			if m.Description != "" {
				ui.Text(m.Description).Style(stMuted)
			}
			if m.Runtime == plugin.RuntimeSkill && m.SkillPrompt != "" {
				ui.Text("AI 提示词注入: " + m.SkillPrompt).Style(stMonoSmall)
			}
		})

		ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
			if it.Enabled && m.HasSidebarWorkspace() {
				ui.Button("打开").Style(stInkPillBtn).OnClick(func() {
					a.refreshPluginPanels()
					a.activeNav.Set(NavPluginPrefix + m.ID)
				})
			}
			toggleLabel := "停用"
			if !it.Enabled {
				toggleLabel = "启用"
			}
			ui.Button(toggleLabel).Style(stRowBtn).OnClick(func() {
				if a.plugins != nil {
					_ = a.plugins.SetEnabled(m.ID, !it.Enabled)
					if it.Enabled {
						a.clearBundleState(m.ID)
						if a.activeNav.Peek() == NavPluginPrefix+m.ID {
							a.activeNav.Set(NavMarket)
						}
					}
					a.RefreshPluginsUI()
				}
			})
			ui.Button("卸载").Style(stRowBtn).OnClick(func() {
				if a.plugins != nil {
					_ = a.plugins.Uninstall(m.ID)
					a.clearBundleState(m.ID)
					if a.activeNav.Peek() == NavPluginPrefix+m.ID {
						a.activeNav.Set(NavMarket)
					}
					a.RefreshPluginsUI()
					a.toast("已卸载 " + m.Name)
				}
			})
		})
	})
}
