package uiapp

import (
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"mcore/internal/plugin"
)

// initPluginBundleBridge wires safe host capabilities (workspace, theme, AI proxy, file picker,
// sandboxed shell open, isolated JSON KV store) into dynamic RuntimeBundle plugins.
func (a *App) initPluginBundleBridge() {
	if a.plugins == nil {
		return
	}
	a.plugins.AttachBundleBridge(plugin.BundleBridge{
		WorkspaceDir: a.activeWorkspaceDir,
		ThemeMode: func() string {
			mode, _, _ := a.currentThemePair()
			return mode
		},
		AICreds: func() (baseURL, apiKey, defaultModel string) {
			a.cfgMu.Lock()
			defer a.cfgMu.Unlock()
			return a.cfg.BaseURL, a.cfg.APIKey, a.cfg.Model
		},
		ProxyFunc: a.llmProxyFunc(),
		OpenDialog: func(title string, multiple bool) ([]string, error) {
			if a.Window == nil {
				return nil, fmt.Errorf("无图形窗口，无法打开文件选择器")
			}
			if strings.TrimSpace(title) == "" {
				title = "选择文件"
			}
			return mygo.Dialog.Open(mygo.OpenDialogOptions{
				Parent:      a.Window,
				Title:       title,
				DefaultPath: a.activeWorkspaceDir(),
				Multiple:    multiple,
			})
		},
		OpenPath: func(p string) error {
			a.termMu.Lock()
			opener := a.openPathHook
			a.termMu.Unlock()
			if opener == nil {
				opener = mygo.Shell.OpenPath
			}
			return opener(p)
		},
	})
}

func (a *App) clearBundleState(pluginID string) {
	a.bundleMu.Lock()
	delete(a.bundleInstances, pluginID)
	delete(a.bundleStarting, pluginID)
	delete(a.bundleErrors, pluginID)
	a.bundleMu.Unlock()
	a.bundleRevision.Update(func(v int) int { return v + 1 })
}

func (a *App) ensureBundleStarted(pluginID string) {
	a.startOrReloadBundle(pluginID, false)
}

func (a *App) reloadBundle(pluginID string) {
	a.startOrReloadBundle(pluginID, true)
}

func (a *App) startOrReloadBundle(pluginID string, stopFirst bool) {
	if a.plugins == nil {
		return
	}
	a.bundleMu.Lock()
	if !stopFirst {
		if _, ok := a.bundleInstances[pluginID]; ok || a.bundleStarting[pluginID] {
			a.bundleMu.Unlock()
			return
		}
	} else {
		delete(a.bundleInstances, pluginID)
	}
	reqEpoch := a.bundleEpochs[pluginID] + 1
	a.bundleEpochs[pluginID] = reqEpoch
	a.bundleStarting[pluginID] = true
	delete(a.bundleErrors, pluginID)
	a.bundleMu.Unlock()
	a.bundleRevision.Update(func(v int) int { return v + 1 })

	go func(id string, ep uint64, doStop bool) {
		isStale := func() bool {
			a.bundleMu.Lock()
			defer a.bundleMu.Unlock()
			return a.bundleEpochs[id] != ep
		}
		a.bundleOpMu.Lock()
		if isStale() {
			a.bundleOpMu.Unlock()
			a.post(func() {
				a.bundleMu.Lock()
				if a.bundleEpochs[id] == ep {
					delete(a.bundleStarting, id)
				}
				a.bundleMu.Unlock()
				a.bundleRevision.Update(func(v int) int { return v + 1 })
			})
			return
		}
		if doStop {
			a.plugins.StopBundle(id)
		}
		if isStale() {
			a.bundleOpMu.Unlock()
			a.post(func() {
				a.bundleMu.Lock()
				if a.bundleEpochs[id] == ep {
					delete(a.bundleStarting, id)
				}
				a.bundleMu.Unlock()
				a.bundleRevision.Update(func(v int) int { return v + 1 })
			})
			return
		}
		inst, err := a.plugins.StartBundle(id)
		a.bundleOpMu.Unlock()
		a.post(func() {
			a.bundleMu.Lock()
			if a.bundleEpochs[id] == ep {
				delete(a.bundleStarting, id)
				if err != nil {
					a.bundleErrors[id] = err.Error()
				} else {
					a.bundleInstances[id] = inst
					delete(a.bundleErrors, id)
				}
			}
			a.bundleMu.Unlock()
			a.bundleRevision.Update(func(v int) int { return v + 1 })
		})
	}(pluginID, reqEpoch, stopFirst)
}

func (a *App) openBundleExternalURLRateLimited(rawURL string) {
	if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(rawURL)), "https://") {
		return
	}
	a.bundleMu.Lock()
	now := time.Now()
	if !a.bundleLastExtOpen.IsZero() && now.Sub(a.bundleLastExtOpen) < 1500*time.Millisecond {
		a.bundleMu.Unlock()
		return
	}
	a.bundleLastExtOpen = now
	a.bundleMu.Unlock()
	go func(u string) { _ = mygo.Shell.OpenExternal(u) }(rawURL)
}

func isAllowedBundleNavigation(rawURL, allowedOrigin string) bool {
	s := strings.TrimSpace(rawURL)
	if s == "" || s == "about:blank" {
		return true
	}
	u, err := url.Parse(s)
	if err != nil {
		return false
	}
	if strings.EqualFold(u.Scheme, "http") {
		origin := strings.ToLower(u.Scheme + "://" + u.Host)
		return origin == strings.ToLower(strings.TrimSpace(allowedOrigin))
	}
	return false
}

// pluginWorkspaceView mounts either a dynamic RuntimeBundle plugin (in a sandboxed WebView)
// or a built-in native-port / ui-schema Declarative UI workspace plugin.
func (a *App) pluginWorkspaceView(pluginID string) {
	if a.plugins == nil {
		return
	}
	inst, ok := a.plugins.GetInstalled(pluginID)
	if !ok || !inst.Enabled {
		ui.Column().Style(stPane, s.Align(s.Center), s.Justify(s.Center), s.Gap(10)).Children(func() {
			ui.Text("插件未安装或已停用").Style(stTitle)
			ui.Button("返回插件市场").Style(stInkPillBtn).OnClick(func() {
				a.activeNav.Set(NavMarket)
			})
		})
		return
	}
	if inst.Manifest.Runtime == plugin.RuntimeBundle {
		a.bundlePluginView(inst)
		return
	}
	a.nativePluginWorkspaceView(inst)
}

func (a *App) bundlePluginView(rec plugin.InstalledPlugin) {
	pluginID := rec.Manifest.ID
	title := rec.Manifest.Name
	if strings.TrimSpace(title) == "" {
		title = pluginID
	}

	ui.Column().Style(stPane).Children(func() {
		a.topBar(title+" · v"+rec.Manifest.Version, func() {
			ui.Button("数据目录").Style(stRowBtn).OnClick(func() {
				dir := a.plugins.PluginDataDir(pluginID)
				a.termMu.Lock()
				opener := a.openPathHook
				a.termMu.Unlock()
				if opener == nil {
					opener = mygo.Shell.OpenPath
				}
				if err := opener(dir); err != nil {
					a.toast("打开数据目录失败: " + err.Error())
				}
			})
			ui.Button("重启插件").Style(stRowBtn).OnClick(func() {
				a.reloadBundle(pluginID)
			})
			ui.Button("返回市场").Style(stGhostBtn).OnClick(func() {
				a.activeNav.Set(NavMarket)
			})
		})

		ui.DynamicOn(func() string {
			return fmt.Sprintf("%s|%d", pluginID, a.bundleRevision.Get())
		}, func(_ string) {
			a.bundleMu.Lock()
			inst := a.bundleInstances[pluginID]
			starting := a.bundleStarting[pluginID]
			errMsg := a.bundleErrors[pluginID]
			a.bundleMu.Unlock()

			if inst == nil && !starting && errMsg == "" {
				a.post(func() {
					if a.activeNav.Peek() != NavPluginPrefix+pluginID {
						return
					}
					a.ensureBundleStarted(pluginID)
				})
				ui.Column().Style(s.Width(s.Fill), s.Grow(1), s.Align(s.Center), s.Justify(s.Center), s.Gap(8)).Children(func() {
					ui.Text("正在启动动态插件 " + title + "…").Style(stSectionH)
				})
				return
			}
			if starting {
				ui.Column().Style(s.Width(s.Fill), s.Grow(1), s.Align(s.Center), s.Justify(s.Center), s.Gap(8)).Children(func() {
					ui.Text("正在初始化本地沙箱网关与插件运行环境…").Style(stSectionH)
				})
				return
			}
			if errMsg != "" {
				ui.Column().Style(s.Width(s.Fill), s.Grow(1), s.Padding(24), s.Gap(12), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
					ui.Column().Style(stErrorBanner, s.MaxWidth(560), s.Gap(8)).Children(func() {
						ui.Text("动态插件启动失败").Style(stSectionH)
						ui.Text(errMsg).Style(stMuted)
						ui.Row().Style(s.Gap(8)).Children(func() {
							ui.Button("重试启动").Style(stInkPillBtn).OnClick(func() {
								a.clearBundleState(pluginID)
								a.ensureBundleStarted(pluginID)
							})
							ui.Button("前往插件市场").Style(stRowBtn).OnClick(func() {
								a.activeNav.Set(NavMarket)
							})
						})
					})
				})
				return
			}

			// Headless / test fallback when OS window is not attached.
			var wv *mygo.WebView
			var wvErr error
			if a.Window != nil {
				wv, wvErr = a.Window.NewWebView(mygo.WebViewOptions{
					URL:             inst.URL,
					BackgroundColor: "#ffffff",
					Page: mygo.PageOptions{
						Untrusted: true,
					},
				})
			}
			if wv == nil {
				ui.Column().Style(s.Width(s.Fill), s.Grow(1), s.Padding(24), s.Gap(12), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
					ui.Column().Style(stCard, s.MaxWidth(560), s.Gap(8)).Children(func() {
						ui.Text(title + " · 动态插件已就绪").Style(stTitle)
						if wvErr != nil {
							ui.Text("当前系统未能初始化内置 WebView 组件，可点击下方按钮在默认浏览器打开。").Style(stMuted)
						} else {
							ui.Text("本地沙箱服务已运行，支持从公共仓库免发版热安装与升级。").Style(stMuted)
						}
						ui.Text("本地沙箱地址：" + inst.Origin).Style(stMonoSmall)
						ui.Text("数据目录：" + inst.DataDir).Style(stMonoSmall)
						ui.Row().Style(s.Gap(8)).Children(func() {
							ui.Button("在浏览器中打开").Style(stInkPillBtn).OnClick(func() {
								_ = mygo.Shell.OpenExternal(inst.URL)
							})
						})
					})
				})
				return
			}

			view := wv
			allowedOrigin := inst.Origin
			offWill := view.Page().OnWillNavigate(func(e *mygo.NavigateEvent) {
				if isAllowedBundleNavigation(e.URL, allowedOrigin) {
					return
				}
				e.PreventDefault()
				a.openBundleExternalURLRateLimited(e.URL)
			})
			view.Page().SetWindowOpenHandler(func(req mygo.WindowOpenRequest) *mygo.WindowOptions {
				a.openBundleExternalURLRateLimited(req.URL)
				return nil
			})
			ui.OnCleanup(func() {
				offWill()
				view.Page().SetWindowOpenHandler(nil)
				view.Destroy()
			})

			ui.Box().Style(s.Width(s.Fill), s.Grow(1)).Children(func() {
				ui.WebView(view).Style(s.Width(s.Fill), s.Height(s.Fill))
			})
		})
	})
}

func (a *App) nativePluginWorkspaceView(rec plugin.InstalledPlugin) {
	pluginID := rec.Manifest.ID
	ui.Column().Style(stPane).Children(func() {
		a.topBar(rec.Manifest.Name+" · v"+rec.Manifest.Version, func() {
			ui.Button("刷新").Style(stRowBtn).OnClick(func() {
				a.refreshPluginPanels()
				a.toast("已刷新 " + rec.Manifest.Name)
			})
			ui.Button("返回市场").Style(stGhostBtn).OnClick(func() {
				a.activeNav.Set(NavMarket)
			})
		})

		ui.ScrollView().Style(s.Width(s.Fill), s.Grow(1), s.Padding(18, 22), s.Gap(14)).Children(func() {
			ui.DynamicOn(func() string {
				return fmt.Sprintf("%s|%d|%d", pluginID, len(a.pluginPanels.Get()), a.pluginRevision.Get())
			}, func(_ string) {
				var found *plugin.PanelSpec
				for _, p := range a.pluginPanels.Peek() {
					if p.PluginID == pluginID {
						cp := p
						found = &cp
						break
					}
				}
				if found == nil {
					a.post(func() { a.refreshPluginPanelsAsync() })
					ui.Column().Style(stCard, s.Align(s.Center), s.Padding(24)).Children(func() {
						ui.Text("正在加载插件面板数据…").Style(stMuted)
					})
					return
				}
				a.renderDeclarativePanelSpec(*found)
			})
		})
	})
}

func (a *App) renderDeclarativePanelSpec(spec plugin.PanelSpec) {
	ui.Column().Style(stCard, s.Gap(12)).Children(func() {
		ui.Column().Style(s.Gap(2)).Children(func() {
			ui.Text(spec.Title).Style(stSectionH)
			if strings.TrimSpace(spec.Subtitle) != "" {
				ui.Text(spec.Subtitle).Style(stMonoSmall)
			}
		})

		for _, sec := range spec.Sections {
			if strings.TrimSpace(sec.Title) != "" {
				ui.Text(sec.Title).Style(stSectionCaps)
			}
			switch sec.Kind {
			case plugin.SectionMetrics:
				ui.Row().Style(s.Width(s.Fill), s.Gap(10), s.Wrap(true)).Children(func() {
					for _, m := range sec.Metrics {
						valStyle := stTitle
						switch m.Tone {
						case "accent":
							valStyle = s.Of(stTitle, s.TextColor(s.Palette.Accent))
						case "success":
							valStyle = s.Of(stTitle, s.TextColor(s.LightDark(s.Hex("#15803D"), s.Hex("#4ADE80"))))
						case "warning":
							valStyle = s.Of(stTitle, s.TextColor(s.LightDark(s.Hex("#A16207"), s.Hex("#FBBF24"))))
						case "danger":
							valStyle = s.Of(stTitle, s.TextColor(s.LightDark(s.Hex("#BE123C"), s.Hex("#FB7185"))))
						}
						ui.Column().Style(stCardInset, s.Width(190), s.Gap(4)).Children(func() {
							ui.Text(m.Label).Style(stMuted)
							ui.Text(m.Value).Style(valStyle)
							if m.Detail != "" {
								ui.Text(m.Detail).Style(stMonoSmall)
							}
						})
					}
				})

			case plugin.SectionKV:
				ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
					for _, kv := range sec.Items {
						ui.Row().Style(stToolRow, s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
							ui.Text(kv.Key).Style(stMuted)
							ui.Text(kv.Value).Style(s.FontSize(12), s.TextColor(s.Palette.Text))
						})
					}
				})

			case plugin.SectionTable:
				if sec.Table != nil {
					ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
						if len(sec.Table.Columns) > 0 {
							ui.Row().Style(s.Width(s.Fill), s.Padding(4, 10), s.Gap(12)).Children(func() {
								for idx, col := range sec.Table.Columns {
									colStyle := stSectionCaps
									if idx == len(sec.Table.Columns)-1 {
										colStyle = s.Of(stSectionCaps, s.Grow(1))
									} else {
										colStyle = s.Of(stSectionCaps, s.Width(96))
									}
									ui.Text(col).Style(colStyle)
								}
							})
						}
						for _, row := range sec.Table.Rows {
							ui.Row().Style(stToolRow, s.Gap(12), s.Align(s.Center)).Children(func() {
								for idx, cell := range row {
									cellStyle := s.Of(s.FontSize(12), s.TextColor(s.Palette.Text))
									if idx == len(row)-1 {
										cellStyle = s.Of(cellStyle, s.Grow(1))
									} else {
										cellStyle = s.Of(cellStyle, s.Width(96))
									}
									ui.Text(cell).Style(cellStyle)
								}
							})
						}
					})
				}

			case plugin.SectionMarkdown:
				if strings.TrimSpace(sec.Markdown) != "" {
					ui.Text(sec.Markdown).Style(stMuted)
				}

			case plugin.SectionActions:
				ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Wrap(true)).Children(func() {
					for _, act := range sec.Actions {
						ac := act
						btnStyle := stRowBtn
						if ac.Primary {
							btnStyle = stInkPillBtn
						}
						ui.Button(ac.Label).Style(btnStyle).OnClick(func() {
							switch ac.Kind {
							case "refresh":
								a.refreshPluginPanels()
								a.toast("已刷新面板")
							case "url":
								if strings.HasPrefix(strings.ToLower(strings.TrimSpace(ac.URL)), "https://") {
									_ = mygo.Shell.OpenExternal(ac.URL)
								}
							case "prompt":
								if strings.TrimSpace(ac.Prompt) != "" {
									a.chatDraft.Set(ac.Prompt)
									a.activeNav.Set(NavChat)
									a.toast("已将提示词填入 AI 对话输入框")
								}
							}
						})
					}
				})
			}
		}
	})
}
