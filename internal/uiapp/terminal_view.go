package uiapp

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/egoist/mygo/plugins/terminal"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"mcore/internal/clitools"
)

func (a *App) buildTerminalEnv() (env []string, proxyActive bool) {
	if a.termUseProxy.Peek() && a.proxyMgr != nil {
		if pEnv := a.proxyMgr.EnvVars(); len(pEnv) > 0 {
			env = append(env, pEnv...)
			proxyActive = true
		}
	}
	if !proxyActive {
		// Explicitly clear inherited proxy vars so Direct mode is genuinely direct.
		env = append(env,
			"HTTP_PROXY=",
			"HTTPS_PROXY=",
			"ALL_PROXY=",
			"http_proxy=",
			"https_proxy=",
			"all_proxy=",
		)
	}

	// Inject configured LLM credentials for codex / claude convenience.
	a.cfgMu.Lock()
	apiKey := strings.TrimSpace(a.cfg.APIKey)
	baseURL := strings.TrimRight(strings.TrimSpace(a.cfg.BaseURL), "/")
	a.cfgMu.Unlock()
	if apiKey != "" {
		env = append(env,
			"OPENAI_API_KEY="+apiKey,
			"ANTHROPIC_AUTH_TOKEN="+apiKey,
		)
	}
	if baseURL != "" {
		env = append(env,
			"OPENAI_BASE_URL="+baseURL,
			"ANTHROPIC_BASE_URL="+strings.TrimSuffix(baseURL, "/v1"),
		)
	}

	// Ensure detected CLI tool directories (e.g. ~/.gemini/bin for agy) are on PATH inside the terminal.
	curPath := os.Getenv("PATH")
	var extraDirs []string
	lowerPath := strings.ToLower(curPath)
	for _, st := range a.cliStatuses.Peek() {
		if st.Installed && st.BinaryPath != "" {
			dir := filepath.Dir(st.BinaryPath)
			if dir != "" && !strings.Contains(lowerPath, strings.ToLower(dir)) {
				extraDirs = append(extraDirs, dir)
				lowerPath += string(os.PathListSeparator) + strings.ToLower(dir)
			}
		}
	}
	if len(extraDirs) > 0 {
		env = append(env, "PATH="+strings.Join(extraDirs, string(os.PathListSeparator))+string(os.PathListSeparator)+curPath)
	}
	return env, proxyActive
}

func (a *App) ensureTerminal() {
	a.termMu.Lock()
	defer a.termMu.Unlock()
	if a.term != nil {
		return
	}
	env, injected := a.buildTerminalEnv()
	t, err := terminal.New(terminal.Options{
		Dir: a.activeWorkspaceDir(),
		Env: env,
	})
	if err != nil {
		a.termErr.Set(err.Error())
		return
	}
	a.term = t
	a.syncTerminalTheme(t)
	a.termErr.Set("")
	a.termHasProxy.Set(injected)
	a.termSig.Set(t)
}

func (a *App) restartTerminal() {
	a.termMu.Lock()
	if a.term != nil {
		_ = a.term.Close()
		a.term = nil
	}
	a.termMu.Unlock()
	a.termSig.Set(nil)
	a.ensureTerminal()
}

// applyEnvInCurrentTerminal injects shell commands to update proxy env vars in-place
// without terminating the active terminal session or losing working directory/history.
func (a *App) applyEnvInCurrentTerminal() {
	a.termMu.Lock()
	t := a.term
	a.termMu.Unlock()
	if t == nil {
		a.ensureTerminal()
		return
	}

	useProxy := a.termUseProxy.Peek()
	snap := a.proxySnap.Peek()
	wantProxy := useProxy && snap.Running && snap.HTTPAddr != ""

	var cmd string
	if wantProxy {
		httpURL := "http://" + snap.HTTPAddr
		socksURL := "socks5h://" + snap.SOCKSAddr
		if runtime.GOOS == "windows" {
			cmd = fmt.Sprintf(`$env:HTTP_PROXY="%s"; $env:HTTPS_PROXY="%s"; $env:ALL_PROXY="%s"; $env:NO_PROXY="localhost,127.0.0.1,::1"`, httpURL, httpURL, socksURL)
		} else {
			cmd = fmt.Sprintf(`export HTTP_PROXY="%s" HTTPS_PROXY="%s" ALL_PROXY="%s" http_proxy="%s" https_proxy="%s" all_proxy="%s" NO_PROXY="localhost,127.0.0.1,::1"`, httpURL, httpURL, socksURL, httpURL, httpURL, socksURL)
		}
		t.Send([]byte(cmd + "\r"))
		a.termHasProxy.Set(true)
		a.toast("已原地注入代理环境变量（当前会话未退出）")
		return
	}

	if runtime.GOOS == "windows" {
		cmd = `Remove-Item Env:HTTP_PROXY,Env:HTTPS_PROXY,Env:ALL_PROXY,Env:http_proxy,Env:https_proxy,Env:all_proxy -ErrorAction SilentlyContinue`
	} else {
		cmd = `unset HTTP_PROXY HTTPS_PROXY ALL_PROXY http_proxy https_proxy all_proxy`
	}
	t.Send([]byte(cmd + "\r"))
	a.termHasProxy.Set(false)
	a.toast("已原地清除代理环境变量，切换为直连（当前会话未退出）")
}

func (a *App) setTerminalProxyMode(useProxy bool) {
	a.termUseProxy.Set(useProxy)
	hasRunningTerm := a.termSig.Peek() != nil
	if useProxy {
		if a.proxySnap.Peek().Running {
			if hasRunningTerm {
				a.toast("已切换为代理模式（保留当前终端不退出，可点「原地生效」写入变量）")
			} else {
				a.toast("已切换为代理模式，启动终端时自动注入代理")
			}
		} else {
			a.toast("已选择代理模式（请先启动本地代理，当前终端保持不退出）")
		}
		return
	}
	if hasRunningTerm {
		a.toast("已切换为直连模式（保留当前终端不退出，可点「原地生效」清除变量）")
	} else {
		a.toast("已切换为直连环境")
	}
}

func (a *App) terminalView() {
	ui.Column().Style(stPane).Children(func() {
		a.topBar("终端", func() {
			// Explicit Direct vs Proxy Terminal Mode Switcher.
			ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
				ui.Button("○ 直连环境").
					Tooltip("清除代理环境变量，终端内所有命令直连网络").
					Style(
						stPillBtn,
						s.When(func() bool { return !a.termUseProxy.Get() },
							s.Background(s.Palette.Selection),
							s.BorderColor(s.Palette.BorderStrong),
							s.FontWeight(s.Semibold),
						),
					).
					OnClick(func() { a.setTerminalProxyMode(false) })

				ui.Button("● 代理模式").
					Tooltip("自动向终端注入 HTTP_PROXY / HTTPS_PROXY / ALL_PROXY").
					Style(
						stPillBtn,
						s.When(func() bool { return a.termUseProxy.Get() && a.proxySnap.Get().Running },
							s.Background(s.Palette.Success),
							s.BorderColor(s.Palette.Success),
							s.TextColor(s.Palette.AccentText),
							s.FontWeight(s.Semibold),
						),
						s.When(func() bool { return a.termUseProxy.Get() && !a.proxySnap.Get().Running },
							s.Background(s.Palette.Warning),
							s.BorderColor(s.Palette.Warning),
							s.TextColor(s.Palette.InverseText),
							s.FontWeight(s.Semibold),
						),
					).
					OnClick(func() { a.setTerminalProxyMode(true) })
			})

			ui.Text(a.workspaceLabel).Style(stMuted)
			ui.Button("重启终端").Style(s.Padding(4, 10), s.Radius(7), s.FontSize(12)).OnClick(a.restartTerminal)
		})

		// High-Visibility Direct / Proxy Environment Status Strip.
		ui.Row().Style(s.Dynamic(func() s.Attr {
			useProxy := a.termUseProxy.Get()
			running := a.proxySnap.Get().Running
			borderCol := s.Palette.BorderStrong
			if useProxy && running {
				borderCol = s.Palette.Success
			} else if useProxy && !running {
				borderCol = s.Palette.Warning
			}
			return s.Of(
				s.Width(s.Fill),
				s.Padding(8, 16),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.Gap(10),
				s.Background(s.Palette.Surface),
				s.BorderWidth(0, 0, 1, 4),
				s.BorderColor(borderCol),
			)
		})).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(8), s.Grow(1)).Children(func() {
				ui.Badge(func() string {
					if !a.termUseProxy.Get() {
						return "○ 直连终端"
					}
					if a.proxySnap.Get().Running {
						return "● 代理已注入"
					}
					return "⚠ 代理未启动"
				}).Style(s.Dynamic(func() s.Attr {
					if !a.termUseProxy.Get() {
						return s.Of(s.Background(s.Palette.Selection), s.TextColor(s.Palette.Text))
					}
					if a.proxySnap.Get().Running {
						return stBadgeSuccess
					}
					return stBadgeWarning
				}))

				ui.Text(func() string {
					snap := a.proxySnap.Get()
					termRunning := a.termSig.Get() != nil
					termHas := a.termHasProxy.Get()
					if !a.termUseProxy.Get() {
						if termRunning && termHas {
							return "已切到直连模式（当前终端保留不退出，点右侧「原地生效」清除当前会话代理变量）"
						}
						return "当前为直连环境（已清空 HTTP_PROXY / ALL_PROXY，命令直接联网）"
					}
					if snap.Running {
						if termRunning && !termHas {
							return fmt.Sprintf("代理已就绪（%s），当前终端保留不退出，点右侧「原地生效」立即写入变量", snap.HTTPAddr)
						}
						return fmt.Sprintf("代理模式已生效 · HTTP_PROXY=http://%s · ALL_PROXY=socks5h://%s", snap.HTTPAddr, snap.SOCKSAddr)
					}
					return "已选择代理模式，但本地 MCore 代理尚未运行（当前终端保持不退出）"
				}).Style(s.FontSize(12), s.TextColor(s.Palette.Text), s.NoWrap(true))
			})

			ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
				ui.Show(func() bool { return a.termUseProxy.Get() && !a.proxySnap.Get().Running }, func() {
					ui.PrimaryButton("一键启动代理").
						Style(s.Padding(4, 10), s.Radius(6), s.FontSize(11)).
						OnClick(func() {
							if _, ok := a.peekSelectedEntry(); ok {
								a.startSelectedProxy()
							} else {
								a.activeNav.Set(NavProxy)
								a.toast("请先选择或拖入代理节点")
							}
						})
				})
				ui.Show(func() bool {
					if a.termSig.Get() == nil {
						return false
					}
					wantProxy := a.termUseProxy.Get() && a.proxySnap.Get().Running
					return wantProxy != a.termHasProxy.Get()
				}, func() {
					ui.PrimaryButton("原地生效").
						Tooltip("在当前终端原地写入/清除代理环境变量，不退出会话、不丢目录和历史").
						Style(s.Padding(4, 10), s.Radius(6), s.FontSize(11)).
						OnClick(a.applyEnvInCurrentTerminal)
				})
			})
		})

		// Quick AI CLI Toolchain Bar (codex / agy / claude — one-click launch or install & configure).
		ui.Row().Style(
			s.Width(s.Fill),
			s.Padding(6, 16),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
			s.Gap(8),
			s.Wrap(true),
			s.Background(s.Palette.Background),
			s.BorderWidth(0, 0, 1, 0),
			s.BorderColor(s.Palette.Border),
		).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(6), s.Wrap(true)).Children(func() {
				ui.Text("AI 终端工具").Style(stMuted)
				ui.DynamicOn(func() string {
					var b strings.Builder
					for _, st := range a.cliStatuses.Get() {
						fmt.Fprintf(&b, "%s:%v:%v|", st.ID, st.Installed, st.Configured)
					}
					b.WriteString(a.cliInstalling.Get())
					return b.String()
				}, func(_ string) {
					installing := a.cliInstalling.Peek()
					for _, item := range a.cliStatuses.Peek() {
						st := item
						if st.Installed {
							ui.Button("▶ " + string(st.ID)).
								Tooltip("在当前终端中启动 " + st.Name + " (" + st.BinaryPath + ")").
								Style(stPillBtn, s.BorderColor(s.Palette.Success)).
								OnClick(func() { a.LaunchCLIToolInTerminal(st.ID) })
						} else {
							label := "+ 一键安装 " + string(st.ID)
							if installing == string(st.ID) || installing == "all" {
								label = "安装中 " + string(st.ID) + "…"
							}
							ui.Button(label).
								Tooltip(st.InstallCmd + "（安装后自动写入配置）").
								Disabled(func() bool { return a.cliInstalling.Get() != "" }).
								Style(stPillBtn, s.BorderColor(s.Palette.Warning), s.TextColor(s.Palette.Warning)).
								OnClick(func() { a.InstallAndConfigureCLITool(st.ID) })
						}
					}
				})
			})

			ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
				ui.Show(func() bool { return a.missingCLICount() > 0 }, func() {
					ui.PrimaryButton(func() string {
						if a.cliInstalling.Get() != "" {
							return "正在安装…"
						}
						return fmt.Sprintf("一键安装全部缺失(%d)", a.missingCLICount())
					}).
						Disabled(func() bool { return a.cliInstalling.Get() != "" }).
						Style(s.Padding(4, 10), s.Radius(6), s.FontSize(11)).
						OnClick(a.InstallAllMissingCLITools)
				})
				ui.Button("🌐 Ego Lite").
					Tooltip("按当前直连/代理模式启动 Ego Lite 浏览器（未安装则打开官网下载页）").
					Style(stGhostBtn).
					OnClick(a.LaunchEgoLite)
				ui.Button("CLI 配置管理").
					Style(stGhostBtn).
					OnClick(func() { a.activeNav.Set(NavSettings) })
			})
		})

		// Live CLI installation log strip when installing or when logs exist.
		ui.Show(func() bool { return a.cliInstalling.Get() != "" || len(a.cliLogs.Get()) > 0 }, func() {
			ui.Column().Style(
				s.Width(s.Fill),
				s.MaxHeight(110),
				s.Padding(8, 16),
				s.Gap(4),
				s.Background(s.Palette.Surface),
				s.BorderWidth(0, 0, 1, 0),
				s.BorderColor(s.Palette.Border),
			).Children(func() {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
					ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
						ui.Show(func() bool { return a.cliInstalling.Get() != "" }, func() {
							ui.Spinner().Style(s.Width(12), s.Height(12))
						})
						ui.Text(func() string {
							if cur := a.cliInstalling.Get(); cur != "" {
								return "正在安装配置 CLI 工具：" + cur
							}
							return "CLI 安装配置日志"
						}).Style(s.FontSize(11), s.FontWeight(s.Semibold))
					})
					ui.Show(func() bool { return a.cliInstalling.Get() == "" }, func() {
						ui.Button("关闭日志").Style(stGhostBtn).OnClick(func() { a.cliLogs.Set(nil) })
					})
				})
				ui.ScrollView().Style(s.Width(s.Fill), s.Grow(1), s.Gap(2)).Children(func() {
					ui.Dynamic(func() {
						logs := a.cliLogs.Get()
						start := max(0, len(logs)-12)
						for i := len(logs) - 1; i >= start; i-- {
							ui.Text(logs[i]).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
						}
					})
				})
			})
		})

		// Embedded PTY Terminal canvas.
		ui.Dynamic(func() {
			if errMsg := a.termErr.Get(); errMsg != "" {
				ui.Column().Style(stFill, s.Align(s.Center), s.Justify(s.Center), s.Gap(10)).Children(func() {
					ui.Text(errMsg).Style(s.TextColor(s.Palette.Danger))
					ui.Button("重试").OnClick(a.restartTerminal)
				})
				return
			}
			t := a.termSig.Get()
			if t == nil {
				ui.Column().Style(stFill, s.Align(s.Center), s.Justify(s.Center), s.Gap(10)).Children(func() {
					ui.Text("嵌入式本地终端（支持直连环境与代理模式一键切换，内置 codex / agy / claude 快捷启动）").Style(stMuted)
					ui.PrimaryButton("启动终端").Style(s.Radius(8), s.Padding(8, 18)).OnClick(a.ensureTerminal)
				})
				return
			}
			terminal.View(t).Style(s.Width(s.Fill), s.Grow(1)).Focus()
		})
	})
}

// Compile-time check that clitools is used for strongly-typed tool IDs.
var _ = clitools.ToolCodex
