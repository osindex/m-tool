package uiapp

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"mcore/internal/config"
	"mcore/internal/devtools"
)

func (a *App) devToolOverrides() map[string]string {
	a.cfgMu.Lock()
	defer a.cfgMu.Unlock()
	return copyStringMap(a.cfg.DevToolPaths)
}

// BindDevToolPath binds a custom executable file (or directory) for id, persists it to config.json, and refreshes detection.
func (a *App) BindDevToolPath(id devtools.ToolID, path string) {
	path = strings.TrimSpace(strings.Trim(path, `"`))
	if path == "" {
		return
	}
	a.cfgMu.Lock()
	if a.cfg.DevToolPaths == nil {
		a.cfg.DevToolPaths = map[string]string{}
	}
	a.cfg.DevToolPaths[string(id)] = path
	_ = config.Save(a.HomeDir, a.cfg)
	a.cfgMu.Unlock()

	a.appendDevToolLog(fmt.Sprintf("已绑定 %s 路径: %s", id, path))
	a.toast(fmt.Sprintf("已绑定 %s 路径", id))
	a.refreshDevTools()
}

// ClearDevToolPath removes the manual path binding for id and falls back to auto-detection.
func (a *App) ClearDevToolPath(id devtools.ToolID) {
	a.cfgMu.Lock()
	if a.cfg.DevToolPaths != nil {
		delete(a.cfg.DevToolPaths, string(id))
	}
	_ = config.Save(a.HomeDir, a.cfg)
	a.cfgMu.Unlock()

	a.appendDevToolLog(fmt.Sprintf("已取消 %s 的手动绑定，恢复自动检测", id))
	a.toast(fmt.Sprintf("已恢复 %s 自动检测", id))
	a.refreshDevTools()
}

func (a *App) pickAndBindDevTool(st devtools.ToolStatus) {
	defaultPath := ""
	if st.BinaryPath != "" {
		defaultPath = filepath.Dir(st.BinaryPath)
	}
	var filters []mygo.FileFilter
	if runtime.GOOS == "windows" {
		filters = []mygo.FileFilter{
			{Name: "可执行文件", Extensions: []string{"exe", "cmd", "bat", "ps1"}},
			{Name: "所有文件", Extensions: []string{"*"}},
		}
	}
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:      a.Window,
			Title:       "选择本机 " + st.Name + " 可执行文件",
			DefaultPath: defaultPath,
			Filters:     filters,
		})
		if err != nil || len(paths) == 0 {
			return
		}
		chosen := strings.TrimSpace(paths[0])
		if chosen == "" {
			return
		}
		a.post(func() {
			a.BindDevToolPath(st.ID, chosen)
		})
	}()
}

func (a *App) appendDevToolLog(line string) {
	stamp := time.Now().Format("15:04:05")
	a.devLogs.Update(func(cur []string) []string {
		next := append(append([]string(nil), cur...), fmt.Sprintf("[%s] %s", stamp, line))
		if len(next) > 200 {
			next = next[len(next)-200:]
		}
		return next
	})
}

func (a *App) refreshDevTools() {
	if a.devScanning.Peek() {
		return
	}
	a.devScanning.Set(true)
	home := a.cliUserHome
	overrides := a.devToolOverrides()
	go func() {
		tools := devtools.DetectAllWithOverrides(home, overrides)
		mirrors := devtools.DetectMirrors(home)
		a.post(func() {
			a.devTools.Set(tools)
			a.devMirrors.Set(mirrors)
			a.devScanning.Set(false)
		})
	}()
}

func (a *App) missingDevToolCount() int {
	n := 0
	for _, st := range a.devTools.Get() {
		if !st.Installed && !st.PlatformNA {
			n++
		}
	}
	return n
}

func (a *App) installDevTool(id devtools.ToolID) {
	if a.devInstalling.Peek() != "" {
		a.toast("已有安装任务进行中，请稍候…")
		return
	}
	a.devInstalling.Set(string(id))
	a.appendDevToolLog(fmt.Sprintf("开始安装 %s…", id))

	var proxyEnv []string
	if a.proxyMgr != nil {
		proxyEnv = a.proxyMgr.EnvVars()
	}
	home := a.cliUserHome

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
		defer cancel()
		err := devtools.Install(ctx, id, proxyEnv, func(line string) {
			a.post(func() { a.appendDevToolLog(line) })
		})
		tools := devtools.DetectAllWithOverrides(home, a.devToolOverrides())
		mirrors := devtools.DetectMirrors(home)
		if err == nil {
			var newDirs []string
			for _, st := range tools {
				if st.ID == id && st.Installed && st.BinaryPath != "" && !st.CustomBound {
					newDirs = append(newDirs, filepath.Dir(st.BinaryPath))
				}
			}
			a.syncInstalledDirsToPATH(newDirs)
		}
		a.post(func() {
			a.devInstalling.Set("")
			a.devTools.Set(tools)
			a.devMirrors.Set(mirrors)
			if err != nil {
				a.appendDevToolLog("错误: " + err.Error())
				a.toast(fmt.Sprintf("安装 %s 失败: %v", id, err))
				return
			}
			a.toast(fmt.Sprintf("%s 安装完成（已同步环境 PATH，无需重启即可使用）", id))
		})
	}()
}

func (a *App) fixDevToolPATH(st devtools.ToolStatus) {
	if st.BinaryPath == "" {
		return
	}
	dir := filepath.Dir(st.BinaryPath)
	name := st.Name
	go func() {
		if err := devtools.AddDirToUserPATH(dir); err != nil {
			a.post(func() { a.toast("写入 PATH 失败: " + err.Error()) })
			return
		}
		a.syncInstalledDirsToPATH([]string{dir})
		a.post(func() {
			a.appendDevToolLog("已将目录写入用户 PATH 并刷新当前环境: " + dir)
			a.toast("已将 " + name + " 写入用户 PATH 并即时生效（无需重启 MCore）")
			a.refreshDevTools()
		})
	}()
}

func (a *App) activeProxyHTTPURL() string {
	if a.proxyMgr != nil {
		snap := a.proxyMgr.Snapshot()
		if snap.Running && snap.HTTPAddr != "" {
			return "http://" + snap.HTTPAddr
		}
	}
	// Fallback to configured HTTP listen addr so user can pre-bind if desired.
	if addr := strings.TrimSpace(a.setHTTPListen.Peek()); addr != "" {
		return "http://" + addr
	}
	return ""
}

func (a *App) applyDevMirror(id devtools.MirrorID, enableCN bool) {
	home := a.cliUserHome
	proxyHTTP := a.activeProxyHTTPURL()
	go func() {
		err := devtools.ApplyMirror(id, home, enableCN, proxyHTTP)
		mirrors := devtools.DetectMirrors(home)
		a.post(func() {
			a.devMirrors.Set(mirrors)
			if err != nil {
				a.toast(err.Error())
				a.appendDevToolLog("镜像配置失败: " + err.Error())
				return
			}
			action := "已切换国内加速镜像"
			if !enableCN {
				action = "已还原官方源/直连"
			}
			a.appendDevToolLog(fmt.Sprintf("[%s] %s", id, action))
			a.toast(action)
		})
	}()
}

func (a *App) applyAllPackageMirrors(enableCN bool) {
	home := a.cliUserHome
	targets := []devtools.MirrorID{
		devtools.MirrorNPM,
		devtools.MirrorGo,
		devtools.MirrorPip,
		devtools.MirrorHomebrew,
	}
	go func() {
		var errs []string
		for _, id := range targets {
			if err := devtools.ApplyMirror(id, home, enableCN, ""); err != nil {
				errs = append(errs, fmt.Sprintf("%s: %v", id, err))
			}
		}
		mirrors := devtools.DetectMirrors(home)
		a.post(func() {
			a.devMirrors.Set(mirrors)
			if len(errs) > 0 {
				a.appendDevToolLog("部分镜像配置跳过: " + strings.Join(errs, "；"))
			}
			if enableCN {
				a.toast("已一键切换国内加速镜像（npm / Go / pip / Homebrew）")
			} else {
				a.toast("已一键还原官方源")
			}
		})
	}()
}

func (a *App) devToolsView() {
	ui.Column().Style(stPane).Children(func() {
		a.topBar("开发工具与镜像加速", func() {
			ui.Segmented(a.devTab, "工具包检测与安装", "镜像与 Git 加速").Label("开发工具页签")
			ui.Button(func() string {
				if a.devScanning.Get() {
					return "检测中…"
				}
				return "重新检测"
			}).Disabled(a.devScanning).Style(stGhostBtn).OnClick(a.refreshDevTools)
		})

		ui.TabPanels(a.devTab,
			a.devPackagesPane,
			a.devMirrorsPane,
		)
	})
}

func (a *App) devPackagesPane() {
	ui.ScrollView().Style(s.Width(s.Fill), s.Grow(1), s.Padding(16, 24), s.Align(s.Center)).Children(func() {
		ui.Column().Style(s.Width(s.Fill), s.MaxWidth(820), s.Gap(12)).Children(func() {
			// Summary Banner
			ui.Row().Style(stCard, s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true)).Children(func() {
				ui.Column().Style(s.Grow(1), s.Gap(3)).Children(func() {
					ui.Text("常用开发工具链检测（Node / Git / Brew / Go / Python / Scoop）").Style(stSectionH)
					ui.Text(func() string {
						list := a.devTools.Get()
						installed := 0
						applicable := 0
						for _, st := range list {
							if st.PlatformNA {
								continue
							}
							applicable++
							if st.Installed {
								installed++
							}
						}
						return fmt.Sprintf("本机已就绪 %d / %d 项核心工具；安装时若 MCore 代理已开启会自动走代理加速", installed, applicable)
					}).Style(stMuted)
				})
				ui.Row().Style(s.Gap(8)).Children(func() {
					ui.Button("切到镜像加速").Style(s.Padding(5, 12), s.Radius(7), s.FontSize(12)).OnClick(func() {
						a.devTab.Set(1)
					})
				})
			})

			// Tool Cards List
			ui.DynamicOn(func() string {
				var b strings.Builder
				for _, st := range a.devTools.Get() {
					fmt.Fprintf(&b, "%s:%v:%v:%v:%s:%s|", st.ID, st.Installed, st.InPATH, st.CustomBound, st.BinaryPath, st.Version)
				}
				b.WriteString(a.devInstalling.Get())
				return b.String()
			}, func(_ string) {
				installing := a.devInstalling.Peek()
				ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
					for _, item := range a.devTools.Peek() {
						st := item
						ui.Row().Style(stCard, s.Padding(12, 16), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(10), s.Wrap(true)).Children(func() {
							ui.Column().Style(s.Grow(1), s.Gap(3)).Children(func() {
								ui.Row().Style(s.Align(s.Center), s.Gap(6), s.Wrap(true)).Children(func() {
									ui.Text(st.Name).Style(s.FontSize(13), s.FontWeight(s.Semibold))
									switch {
									case st.Installed && st.InPATH:
										ui.Badge("已安装").Style(stBadgeSuccess)
									case st.Installed && !st.InPATH:
										ui.Badge("已找到 · 未在 PATH").Style(stBadgeWarning)
									case st.PlatformNA:
										ui.Badge("macOS / Linux")
									default:
										ui.Badge("未安装").Style(stBadgeWarning)
									}
									if st.CustomBound {
										ui.Badge("手动绑定").Style(stBadgeAccent)
									}
									if st.Version != "" {
										ui.Badge(st.Version)
									}
								})

								if st.Installed {
									ui.Text("路径: "+st.BinaryPath).Style(stMuted, s.NoWrap(true))
								} else if st.Note != "" {
									ui.Text(st.Note).Style(stMuted)
								} else {
									ui.Text(st.Description+"  ·  命令: "+st.InstallCmd).Style(stMuted, s.NoWrap(true))
								}
							})

							ui.Row().Style(s.Gap(6), s.Align(s.Center), s.Wrap(true)).Children(func() {
								if st.Installed && !st.InPATH {
									ui.PrimaryButton("一键写入 PATH").
										Tooltip("将该工具目录永久添加到用户 PATH 环境变量").
										Style(s.Padding(4, 10), s.Radius(6), s.FontSize(11)).
										OnClick(func() { a.fixDevToolPATH(st) })
								}
								if !st.PlatformNA {
									bindLabel := "绑定路径"
									if st.CustomBound {
										bindLabel = "更换路径"
									}
									ui.Button(bindLabel).
										Tooltip("手动选择本机已安装的 " + st.Name + " 可执行文件（支持 Conda / 虚拟环境 / 自定义目录）").
										Style(stRowBtn).
										OnClick(func() { a.pickAndBindDevTool(st) })
									if st.CustomBound {
										ui.Button("解绑").
											Tooltip("取消手动绑定并恢复自动检测").
											Style(stGhostBtn).
											OnClick(func() { a.ClearDevToolPath(st.ID) })
									}
								}
								if !st.Installed && !st.PlatformNA {
									btnText := "一键安装"
									if installing == string(st.ID) {
										btnText = "安装中…"
									}
									ui.PrimaryButton(btnText).
										Disabled(func() bool { return a.devInstalling.Get() != "" }).
										Style(s.Padding(4, 12), s.Radius(6), s.FontSize(11)).
										OnClick(func() { a.installDevTool(st.ID) })
								}
								if st.InstallCmd != "" {
									ui.Button("复制命令").
										Style(stGhostBtn).
										OnClick(func() { a.copyTextToClipboard(st.InstallCmd) })
								}
							})
						})
					}
				})
			})

			// Live Installation Output Drawer
			ui.Show(func() bool { return a.devInstalling.Get() != "" || len(a.devLogs.Get()) > 0 }, func() {
				ui.Column().Style(stCard, s.MaxHeight(160), s.Gap(6)).Children(func() {
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
						ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
							ui.Show(func() bool { return a.devInstalling.Get() != "" }, func() {
								ui.Spinner().Style(s.Width(12), s.Height(12))
							})
							ui.Text(func() string {
								if cur := a.devInstalling.Get(); cur != "" {
									return "正在安装: " + cur
								}
								return "操作与安装日志"
							}).Style(s.FontSize(12), s.FontWeight(s.Semibold))
						})
						ui.Show(func() bool { return a.devInstalling.Get() == "" }, func() {
							ui.Button("清空日志").Style(stGhostBtn).OnClick(func() { a.devLogs.Set(nil) })
						})
					})
					ui.ScrollView().Style(s.Width(s.Fill), s.Grow(1), s.Gap(2)).Children(func() {
						ui.Dynamic(func() {
							logs := a.devLogs.Get()
							for i := len(logs) - 1; i >= 0; i-- {
								ui.Text(logs[i]).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
							}
						})
					})
				})
			})
		})
	})
}

func (a *App) devMirrorsPane() {
	ui.ScrollView().Style(s.Width(s.Fill), s.Grow(1), s.Padding(16, 24), s.Align(s.Center)).Children(func() {
		ui.Column().Style(s.Width(s.Fill), s.MaxWidth(820), s.Gap(12)).Children(func() {
			// Global One-Click Mirror Control Bar
			ui.Row().Style(stCard, s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(10), s.Wrap(true)).Children(func() {
				ui.Column().Style(s.Grow(1), s.Gap(3)).Children(func() {
					ui.Text("国内镜像加速与 Git 代理一键配置").Style(stSectionH)
					ui.Text("一键切换 npm/pnpm（淘宝镜像）、Go（goproxy.cn）、pip（清华 TUNA）、Homebrew（清华 TUNA），并支持 Git 仅加速 GitHub").Style(stMuted)
				})
				ui.Row().Style(s.Gap(8)).Children(func() {
					ui.PrimaryButton("一键全部切国内镜像").
						Style(s.Padding(5, 12), s.Radius(7), s.FontSize(12)).
						OnClick(func() { a.applyAllPackageMirrors(true) })
					ui.Button("全部还原官方源").
						Style(s.Padding(5, 12), s.Radius(7), s.FontSize(12)).
						OnClick(func() { a.applyAllPackageMirrors(false) })
				})
			})

			// Individual Mirror Cards
			ui.DynamicOn(func() string {
				var b strings.Builder
				for _, m := range a.devMirrors.Get() {
					fmt.Fprintf(&b, "%s:%v:%s|", m.ID, m.Accelerated, m.Current)
				}
				return b.String()
			}, func(_ string) {
				ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
					for _, item := range a.devMirrors.Peek() {
						m := item
						isGit := m.ID == devtools.MirrorGitGitHub || m.ID == devtools.MirrorGitGlobal
						ui.Row().Style(stCard, s.Padding(12, 16), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(10), s.Wrap(true)).Children(func() {
							ui.Column().Style(s.Grow(1), s.Gap(3)).Children(func() {
								ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
									ui.Text(m.Name).Style(s.FontSize(13), s.FontWeight(s.Semibold))
									if m.Accelerated {
										badgeText := "已启用国内镜像"
										if isGit {
											badgeText = "已启用代理加速"
										}
										ui.Badge(badgeText).Style(stBadgeSuccess)
									} else {
										ui.Badge("默认 / 直连")
									}
								})
								ui.Text("当前: "+m.Current).Style(s.FontSize(12), s.TextColor(s.Palette.Text), s.NoWrap(true))
								ui.Text(m.Description).Style(stMuted)
							})

							ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
								enableLabel := "切国内镜像"
								disableLabel := "还原官方源"
								if isGit {
									enableLabel = "绑定 MCore 代理"
									disableLabel = "恢复直连"
								}
								ui.PrimaryButton(enableLabel).
									Style(s.Padding(4, 10), s.Radius(6), s.FontSize(11)).
									OnClick(func() { a.applyDevMirror(m.ID, true) })
								ui.Button(disableLabel).
									Style(s.Padding(4, 10), s.Radius(6), s.FontSize(11)).
									OnClick(func() { a.applyDevMirror(m.ID, false) })
							})
						})
					}
				})
			})
		})
	})
}
