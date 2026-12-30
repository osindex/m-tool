package uiapp

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"mcore/internal/climesh"
	"mcore/internal/clitools"
	"mcore/internal/memory"
)

func (a *App) meshExtraEnv() []string {
	if a.proxyMgr == nil || !a.termUseProxyFlag.Load() {
		return nil
	}
	return a.proxyMgr.EnvVars()
}

func (a *App) getMeshState() (home string, mgr *climesh.Manager) {
	a.meshStateMu.Lock()
	home = a.cliUserHome
	mgr = a.meshMgr
	a.meshStateMu.Unlock()
	return home, mgr
}

func (a *App) startCLIMeshDaemon() {
	_, mgr := a.getMeshState()
	if mgr == nil {
		return
	}
	d, err := climesh.StartCoordinatorDaemon(mgr)
	if err != nil {
		return
	}
	d.SetTerminalBridge(a)
	if a.memEngine != nil {
		d.SetMemoryBridge(climesh.NewEngineMemoryBridge(a.memEngine, func(_ memory.MemoryCard) {
			a.post(func() { a.refreshMemoryView() })
		}))
	}
	a.meshStateMu.Lock()
	old := a.meshDaemon
	a.meshDaemon = d
	a.meshStateMu.Unlock()
	if old != nil {
		old.Close()
	}
	h := d.Health()
	if a.uiCtxPtr.Load() != nil || a.windowBound.Load() {
		a.post(func() { a.meshHealth.Set(h) })
	} else {
		a.meshHealth.Set(h)
	}
}

func (a *App) currentMeshHealth() climesh.DaemonHealth {
	a.meshStateMu.Lock()
	d := a.meshDaemon
	mgr := a.meshMgr
	a.meshStateMu.Unlock()
	if d != nil {
		return d.Health()
	}
	if mgr != nil {
		return mgr.PoolHealth()
	}
	return climesh.DaemonHealth{Limiter: climesh.DefaultLimiterConfig()}
}

func (a *App) setCLIMeshLimiterPreset(maxConcurrent, maxPerAgent, minIntervalMs int, label string) {
	_, mgr := a.getMeshState()
	if mgr == nil {
		return
	}
	mgr.SetLimiterConfig(climesh.LimiterConfig{
		MaxConcurrent:         maxConcurrent,
		MaxPerAgent:           maxPerAgent,
		MinDispatchIntervalMs: minIntervalMs,
	})
	a.meshHealth.Set(a.currentMeshHealth())
	a.toast("CLI 互调限流已切换为: " + label)
}

func (a *App) resetCLIMeshWarmPool() {
	_, mgr := a.getMeshState()
	if mgr == nil {
		return
	}
	closed := mgr.ResetWarmPool()
	a.meshHealth.Set(a.currentMeshHealth())
	a.toast(fmt.Sprintf("已重置常驻流式池（回收 %d 个常驻进程，清空会话缓存）", closed))
}

func (a *App) runningCLIMeshCount() int {
	n := 0
	for _, t := range a.meshTasks.Get() {
		if t.Status == climesh.StatusRunning || t.Status == climesh.StatusQueued {
			n++
		}
	}
	return n
}

func (a *App) refreshCLIMesh() {
	a.refreshCLIMeshWithReg(true)
}

func (a *App) refreshCLIMeshTasksOnly() {
	a.refreshCLIMeshWithReg(false)
}

func (a *App) refreshCLIMeshWithReg(includeReg bool) {
	if !a.meshRefreshing.CompareAndSwap(false, true) {
		return
	}
	home, mgr := a.getMeshState()
	selID, _ := a.meshSelectedID.Load().(string)
	selID = strings.TrimSpace(selID)
	drawerOpen := a.meshDrawerOpen.Load()
	go func() {
		defer a.meshRefreshing.Store(false)
		var reg climesh.RegistrationStatus
		if includeReg {
			reg = climesh.DetectRegistration(home)
		}
		var tasks []climesh.TaskRecord
		var agyAccounts climesh.AgyAccountsStatus
		var allToolAccts []climesh.ToolAccountsStatus
		if mgr != nil {
			tasks = mgr.ListTasks(20)
			agyAccounts = mgr.AgyAccounts()
			allToolAccts = mgr.AllToolAccounts()
		}
		extras := clitools.ListAllExtraAccounts(a.HomeDir)
		var sumParts []string
		for _, ts := range allToolAccts {
			if s := ts.Summary(); s != "" {
				sumParts = append(sumParts, fmt.Sprintf("%s: %s", ts.BaseTool, s))
			}
		}
		combinedSummary := strings.Join(sumParts, "  |  ")
		running := 0
		for _, t := range tasks {
			if t.Status == climesh.StatusRunning || t.Status == climesh.StatusQueued {
				running++
			}
		}
		a.meshRunningCount.Store(int32(running))
		health := a.currentMeshHealth()
		liveTabs, _ := a.ListTerminals(climesh.TermCallerContext{IsInternalUI: true})

		// Auto-select the newest running task if drawer is open and user hasn't picked one yet.
		activeSel := selID
		if activeSel == "" && drawerOpen && len(tasks) > 0 {
			for _, t := range tasks {
				if t.Status == climesh.StatusRunning || t.Status == climesh.StatusQueued {
					activeSel = t.ID
					break
				}
			}
		}
		var logs []climesh.LogEvent
		if mgr != nil && activeSel != "" {
			logs = mgr.ReadEvents(activeSel, 160)
		}
		a.post(func() {
			if includeReg {
				a.meshReg.Set(reg)
			}
			a.meshHealth.Set(health)
			a.meshTasks.Set(tasks)
			a.meshLiveTabs.Set(liveTabs)
			a.cliExtraAccounts.Set(extras)
			a.cliAccountSummary.Set(combinedSummary)
			a.agy2Ready.Set(agyAccounts.Agy2Ready)
			a.agyAccountSummary.Set(agyAccounts.Summary())
			if activeSel != selID && activeSel != "" && a.meshSelectedTaskID.Peek() == "" {
				a.meshSelectedID.Store(activeSel)
				a.meshSelectedTaskID.Set(activeSel)
			}
			if activeSel != "" && a.meshSelectedTaskID.Peek() == activeSel {
				a.meshSelectedLogs.Set(logs)
			}
		})
	}()
}

// SelectCLIMeshTask opens the live log & status inspector for the given task ID.
func (a *App) SelectCLIMeshTask(id string) {
	id = strings.TrimSpace(id)
	a.meshSelectedID.Store(id)
	a.meshSelectedTaskID.Set(id)
	_, mgr := a.getMeshState()
	if id == "" || mgr == nil {
		a.meshSelectedLogs.Set(nil)
		return
	}
	go func() {
		logs := mgr.ReadEvents(id, 160)
		a.post(func() {
			if a.meshSelectedTaskID.Peek() == id {
				a.meshSelectedLogs.Set(logs)
			}
		})
	}()
}

func (a *App) startCLIMeshPoller() {
	a.meshPollMu.Lock()
	if a.meshPollCancel != nil {
		a.meshPollCancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.meshPollCancel = cancel
	a.meshPollMu.Unlock()

	go func() {
		ticker := time.NewTicker(1500 * time.Millisecond)
		defer ticker.Stop()
		idleTicks := 0
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				drawerOpen := a.meshDrawerOpen.Load()
				hasRunning := a.meshRunningCount.Load() > 0
				if drawerOpen || hasRunning {
					idleTicks = 0
					a.refreshCLIMeshTasksOnly()
					continue
				}
				// Even when drawer is collapsed, lightly check every ~4.5s so external MCP calls
				// (e.g. codex -> agy) immediately light up the toolbar badge.
				idleTicks++
				if idleTicks >= 3 {
					idleTicks = 0
					a.refreshCLIMeshTasksOnly()
				}
			}
		}
	}()
}

func (a *App) stopCLIMeshPoller() {
	a.meshPollMu.Lock()
	cancel := a.meshPollCancel
	a.meshPollCancel = nil
	a.meshPollMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// RegisterCLIMesh installs the mcore-cli-mesh MCP server + shared cli-mesh SKILL.md into agy, claude, and codex.
func (a *App) RegisterCLIMesh() {
	exe, err := os.Executable()
	if err != nil {
		a.toast("定位 MCore 可执行文件失败: " + err.Error())
		return
	}
	home, _ := a.getMeshState()
	st, err := climesh.RegisterAll(home, exe, a.HomeDir)
	a.meshReg.Set(st)
	if err != nil {
		a.appendCLILog("启用 CLI 互调失败: " + err.Error())
		a.toast("启用 CLI 互调失败: " + err.Error())
		return
	}
	a.appendCLILog("✓ 已为 agy / claude / codex 注册 mcore-cli-mesh MCP 并写入共享 cli-mesh SKILL.md")
	a.toast("已一键开启三端 CLI 互调（重启对应 CLI 即可生效）")
}

// UnregisterCLIMesh removes mcore-cli-mesh MCP & cli-mesh SKILL.md from agy, claude, codex, and all extra account profiles.
func (a *App) UnregisterCLIMesh() {
	home, _ := a.getMeshState()
	st, err := climesh.UnregisterAll(home)
	a.meshReg.Set(st)
	extraErr := climesh.UnregisterAllExtraProfiles(a.HomeDir)
	if err != nil && extraErr != nil {
		a.toast(fmt.Sprintf("卸载 CLI 互调失败: %v; 隔离账号: %v", err, extraErr))
		return
	}
	if err != nil {
		a.toast("卸载 CLI 互调失败: " + err.Error())
		return
	}
	if extraErr != nil {
		a.toast("卸载隔离账号 CLI 互调失败: " + extraErr.Error())
		return
	}
	a.appendCLILog("已从 agy / claude / codex 及所有隔离账号移除 mcore-cli-mesh MCP 与 cli-mesh Skill")
	a.toast("已关闭三端 CLI 互调")
}

func (a *App) dispatchCLIMeshFromUI() {
	_, mgr := a.getMeshState()
	if mgr == nil {
		return
	}
	agent := strings.TrimSpace(a.meshTargetAgent.Peek())
	if agent == "" {
		agent = string(clitools.ToolAgy)
	}
	prompt := strings.TrimSpace(a.meshPromptDraft.Peek())
	if prompt == "" {
		a.toast("请先输入要委派给 " + agent + " 的任务内容")
		return
	}
	cwd := a.activeWorkspaceDir()
	if tab := a.peekActiveTerminalTab(); tab != nil && strings.TrimSpace(tab.Dir.Peek()) != "" {
		cwd = tab.Dir.Peek()
	}
	rec, err := mgr.DispatchAsync(climesh.RunRequest{
		Agent:        agent,
		Caller:       "mcore-ui",
		Prompt:       prompt,
		Cwd:          cwd,
		Worktree:     a.meshUseWorktree.Peek(),
		ReuseSession: a.meshReuseSession.Peek(),
	})
	if err != nil {
		a.toast("派单失败: " + err.Error())
		return
	}
	a.meshPromptDraft.Set("")
	a.meshSelectedID.Store(rec.ID)
	a.meshSelectedTaskID.Set(rec.ID)
	a.toast(fmt.Sprintf("已向 %s 派发后台任务 (%s)，正在实时追踪日志", rec.Agent, rec.ID))
	a.refreshCLIMeshTasksOnly()
}

func (a *App) cancelCLIMeshTask(id string) {
	_, mgr := a.getMeshState()
	if mgr == nil {
		return
	}
	go func() {
		ok := mgr.Cancel(id)
		a.post(func() {
			if ok {
				a.toast("已中止任务 " + id)
			} else {
				a.toast("任务已结束或无法中止")
			}
			a.refreshCLIMeshTasksOnly()
		})
	}()
}

func formatMeshElapsed(tk climesh.TaskRecord) string {
	if tk.Status == climesh.StatusRunning {
		if t, err := time.ParseInLocation("2006-01-02 15:04:05", tk.StartedAt, time.Local); err == nil {
			sec := int(time.Since(t).Seconds())
			if sec < 0 {
				sec = 0
			}
			return fmt.Sprintf("已运行 %ds", sec)
		}
	}
	if tk.DurationMs > 0 {
		return fmt.Sprintf("%.1fs", float64(tk.DurationMs)/1000.0)
	}
	return ""
}

func formatLogTimestamp(ts string) string {
	if t, err := time.Parse(time.RFC3339, ts); err == nil {
		return t.Local().Format("15:04:05")
	}
	return ts
}

func (a *App) cliMeshDrawer() {
	ui.Show(a.showCLIMesh, func() {
		ui.Column().Style(
			s.Width(s.Fill),
			s.Padding(10, 16),
			s.Gap(8),
			s.Background(s.Palette.Surface),
			s.BorderWidth(0, 0, 1, 0),
			s.BorderColor(s.Palette.Border),
		).Children(func() {
			// Header & one-click registration controls
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(8)).Children(func() {
				ui.Row().Style(s.Align(s.Center), s.Gap(6), s.Wrap(true)).Children(func() {
					ui.Text("🔗 多模型 CLI 互调中心（MCP + Skill）").Style(s.FontSize(13), s.FontWeight(s.Semibold))
					ui.Badge(func() string {
						reg := a.meshReg.Get()
						if reg.FullyRegistered() {
							return "● 三端已就绪"
						}
						return fmt.Sprintf("已注册 %d/3", reg.RegisteredMCPCount())
					}).Style(s.Dynamic(func() s.Attr {
						if a.meshReg.Get().FullyRegistered() {
							return stBadgeSuccess
						}
						return stBadgeWarning
					}))
					ui.Badge(func() string {
						h := a.meshHealth.Get()
						if h.Addr != "" {
							return fmt.Sprintf("⚡ 协调器 v2 · 常驻 %d", h.WarmWorkers)
						}
						return "独立模式"
					}).Tooltip(func() string {
						h := a.meshHealth.Get()
						if h.Addr != "" {
							return fmt.Sprintf("本地认证守护协调器运行于 %s（PID %d，已缓存 %d 个会话，限流: 单端 %d / 总并发 %d）",
								h.Addr, h.PID, h.CachedSessions, h.Limiter.MaxPerAgent, h.Limiter.MaxConcurrent)
						}
						return "本地独立模式运行"
					}).Style(s.Dynamic(func() s.Attr {
						if a.meshHealth.Get().Addr != "" {
							return stSoftSuccess
						}
						return stSoftMuted
					}))
					ui.Show(func() bool { return a.runningCLIMeshCount() > 0 }, func() {
						ui.Row().Style(s.Align(s.Center), s.Gap(4)).Children(func() {
							ui.Spinner().Style(s.Width(11), s.Height(11))
							ui.Badge(func() string {
								h := a.meshHealth.Get()
								if h.QueuedTasks > 0 {
									return fmt.Sprintf("执行 %d · 排队 %d", h.RunningTasks, h.QueuedTasks)
								}
								return fmt.Sprintf("实时监控 · %d 个执行中", a.runningCLIMeshCount())
							}).Style(stBadgeAccent)
						})
					})
				})
				ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
					ui.PrimaryButton("一键启用三端互调").
						Tooltip("向 agy / claude / codex 写入 mcore-cli-mesh MCP 服务与共享 cli-mesh SKILL.md（保留已有配置）").
						Style(s.Padding(4, 10), s.Radius(6), s.FontSize(11)).
						OnClick(a.RegisterCLIMesh)
					ui.Show(func() bool { return a.meshReg.Get().RegisteredMCPCount() > 0 }, func() {
						ui.Button("卸载互调").Style(stGhostBtn).OnClick(a.UnregisterCLIMesh)
					})
					ui.Button("重置常驻池").
						Tooltip("回收所有空闲常驻 stream-json 工作进程并清空会话复用缓存").
						Style(stGhostBtn).
						OnClick(a.resetCLIMeshWarmPool)
					ui.Button("打开日志目录").
						Tooltip("打开本地 CLI 互调任务目录 data/mesh/tasks/").
						Style(stGhostBtn).
						OnClick(func() {
							_, mgr := a.getMeshState()
							if mgr != nil {
								_ = os.MkdirAll(mgr.TasksDir(), 0o700)
								_ = mygo.Shell.OpenPath(mgr.TasksDir())
							}
						})
					ui.Button("刷新任务").Style(stGhostBtn).OnClick(a.refreshCLIMesh)
					ui.Button("收起").Style(stGhostBtn).OnClick(func() { a.showCLIMesh.Set(false) })
				})
			})

			// Coordinator v2 anti-ban limiter bar & protocol overview
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(6)).Children(func() {
				ui.Text("v2 守护协调器：自动路由三端 MCP、内置单端限流防封号、支持 claude 常驻 stream-json 零冷启动复用（agy/codex 自动续聊）与毫秒级事件推送。").Style(stMuted)
				ui.Row().Style(s.Align(s.Center), s.Gap(4)).Children(func() {
					ui.Text("限流保护:").Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
					for _, preset := range []struct {
						label    string
						maxTotal int
						maxPer   int
						interval int
						tip      string
					}{
						{"防封保守 (1/端·总2)", 2, 1, 1500, "适合 Claude Max / ChatGPT OAuth 个人订阅：单端严格串行、总并发≤2、间隔1.5s"},
						{"均衡 (1/端·总3)", 3, 1, 1000, "三家各 1 并发同时协作，兼顾效率与账号安全"},
						{"并行 (2/端·总4)", 4, 2, 500, "适合官方按量 API Key 高并发编排"},
					} {
						p := preset
						ui.Button(p.label).
							Tooltip(p.tip).
							Style(
								stPillBtn,
								s.Padding(2, 8),
								s.FontSize(10),
								s.When(func() bool {
									l := a.meshHealth.Get().Limiter
									return l.MaxConcurrent == p.maxTotal && l.MaxPerAgent == p.maxPer
								},
									s.Background(s.Palette.Selection),
									s.BorderColor(s.Palette.Accent),
									s.FontWeight(s.Semibold),
								),
							).
							OnClick(func() { a.setCLIMeshLimiterPreset(p.maxTotal, p.maxPer, p.interval, p.label) })
					}
				})
			})

			// Live Interactive Terminal Bridge Section (intervene directly in ongoing conversations with full context)
			ui.Column().Style(
				s.Width(s.Fill),
				s.Padding(8, 10),
				s.Radius(8),
				s.Gap(6),
				s.Background(s.Palette.Background),
				s.BorderWidth(1),
				s.BorderColor(s.Palette.BorderStrong),
			).Children(func() {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(6)).Children(func() {
					ui.Row().Style(s.Align(s.Center), s.Gap(6), s.Wrap(true)).Children(func() {
						ui.Text("💬 介入正在对话的终端（共享实时上下文）").Style(s.FontSize(12), s.FontWeight(s.Semibold))
						ui.Text("在任意 CLI 直接说「去看看旁边 claude/codex/agy 终端在聊啥并回复它」即可调用 term_list / term_read / term_send").Style(stMuted)
					})
					ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
						ui.Button(func() string {
							if a.meshLiveTermEnabled.Get() {
								return "🔓 允许 CLI 介入终端: 开"
							}
							return "🔒 允许 CLI 介入终端: 关"
						}).
							Tooltip("开启后，同工作区的其他 AI CLI 可访问你手动授权为「👁 仅读」或「🔓 可介入」的在线终端；新建终端默认「🔒 隔离」防止误操作 Shell").
							Style(
								stPillBtn,
								s.When(a.meshLiveTermEnabled,
									s.Background(s.Palette.Selection),
									s.BorderColor(s.Palette.Success),
									s.TextColor(s.Palette.Success),
									s.FontWeight(s.Semibold),
								),
							).
							OnClick(func() {
								next := !a.meshLiveTermEnabled.Peek()
								a.meshLiveTermEnabled.Set(next)
								if next {
									a.toast("已开启「允许 CLI 介入在线终端」总开关")
								} else {
									a.toast("已关闭「允许 CLI 介入在线终端」总开关（暂停所有 CLI 跨终端读写）")
								}
							})
					})
				})

				ui.DynamicOn(func() string {
					var b strings.Builder
					fmt.Fprintf(&b, "en=%v|act=%s|tgt=%s|", a.meshLiveTermEnabled.Get(), a.activeTermID.Get(), a.meshLiveTargetID.Get())
					for _, t := range a.meshLiveTabs.Get() {
						fmt.Fprintf(&b, "%s:%s:%s:%s:%v:%v:%v:%s;", t.ID, t.Title, t.CLITool, t.ShareMode, t.Active, t.Alive, t.Writable, t.PreviewTail)
					}
					return b.String()
				}, func(_ string) {
					tabs := a.meshLiveTabs.Peek()
					activeID := a.activeTermID.Peek()
					targetID := a.meshLiveTargetID.Peek()
					if len(tabs) == 0 {
						ui.Text("暂无已打开的交互终端（新建多个终端并启动 claude / codex / agy，给需要协作的终端点「🔓 可介入」即可让它们直接互相介入对话）").Style(stMuted)
						return
					}
					ui.Row().Style(s.Width(s.Fill), s.Gap(6), s.Wrap(true)).Children(func() {
						for _, item := range tabs {
							info := item
							isSel := targetID == info.ID
							cardStyle := s.Of(stToolRow, s.Padding(5, 9), s.Align(s.Center), s.Gap(6))
							if isSel {
								cardStyle = s.Of(cardStyle, s.Background(s.Palette.Selection), s.BorderColor(s.Palette.Accent))
							}
							ui.Row().Style(cardStyle).Children(func() {
								ui.Column().Style(s.Gap(1)).Children(func() {
									ui.Row().Style(s.Align(s.Center), s.Gap(5)).Children(func() {
										ui.Text(info.Title).Style(s.FontSize(11), s.FontWeight(s.Semibold))
										if info.CLITool != "" {
											ui.Badge(info.CLITool).Style(stBadgeAccent)
										} else {
											ui.Badge("Shell")
										}
										if info.Active {
											ui.Badge("当前").Style(stBadgeSuccess)
										}
										ui.Text(info.ID).Style(stMuted)
									})
									if info.PreviewTail != "" {
										ui.Text(info.PreviewTail).Style(stMuted, s.NoWrap(true))
									}
								})
								ui.Row().Style(s.Align(s.Center), s.Gap(3)).Children(func() {
									// Explicit 3-state per-tab opt-in permission pills (default: 🔒 隔离)
									for _, opt := range []struct {
										mode  string
										label string
										tip   string
									}{
										{climesh.TermSharePrivate, "🔒 隔离", "默认隔离：其他 CLI 不可读取此终端屏幕，也不可写入"},
										{climesh.TermShareRead, "👁 仅读", "仅读共享：同工作区其他 CLI 可通过 term_read 读取此终端上下文，但禁止写入"},
										{climesh.TermShareAllow, "🔓 可介入", "允许介入：同工作区其他 CLI 可读取上下文并通过 term_send 直接向此终端发消息"},
									} {
										o := opt
										selected := info.ShareMode == o.mode
										btnStyle := s.Of(stRowBtn, s.Padding(2, 6), s.FontSize(10))
										if selected {
											switch o.mode {
											case climesh.TermShareAllow:
												btnStyle = s.Of(btnStyle, s.Background(s.Palette.Selection), s.BorderColor(s.Palette.Success), s.TextColor(s.Palette.Success), s.FontWeight(s.Semibold))
											case climesh.TermShareRead:
												btnStyle = s.Of(btnStyle, s.Background(s.Palette.Selection), s.BorderColor(s.Palette.Accent), s.TextColor(s.Palette.Accent), s.FontWeight(s.Semibold))
											default:
												btnStyle = s.Of(btnStyle, s.Background(s.Palette.Selection), s.BorderColor(s.Palette.BorderStrong), s.FontWeight(s.Semibold))
											}
										}
										ui.Button(o.label).
											Tooltip(o.tip).
											Style(btnStyle).
											OnClick(func() { a.SetTerminalMeshShare(info.ID, o.mode) })
									}

									if info.ID != activeID && info.Alive {
										ui.Button("📋 带上下文切过去").
											Tooltip("截取当前终端最近对话上下文（单行净化），粘贴到「" + info.Title + "」输入框并切换过去（不自动回车）").
											Style(stRowBtn).
											OnClick(func() { a.HandOffActiveTerminalContextTo(info.ID, false) })
									}
									if info.Alive {
										selLbl := "选为目标"
										if isSel {
											selLbl = "✓ 已选"
										}
										ui.Button(selLbl).
											Style(stGhostBtn).
											OnClick(func() { a.meshLiveTargetID.Set(info.ID) })
									}
								})
							})
						}
					})
				})

				ui.Show(func() bool { return len(a.meshLiveTabs.Get()) > 0 }, func() {
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6), s.Wrap(true)).Children(func() {
						ui.Text(func() string {
							tid := a.meshLiveTargetID.Get()
							if tid != "" {
								for _, t := range a.meshLiveTabs.Get() {
									if t.ID == tid {
										return "介入目标: " + t.Title
									}
								}
							}
							return "介入目标: 自动选其他可介入终端"
						}).Style(s.FontSize(11), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Accent))
						ui.TextInput(a.meshLivePromptDraft).
							Placeholder("直接往目标正在对话的终端里插话/补充上下文（保留该终端已有对话记忆）").
							OnSubmit(func() { a.SendLiveTerminalMessageFromUI(true) }).
							Label("在线终端介入消息").
							Style(s.Grow(1), s.MinWidth(220))
						ui.Button("仅填入草稿").
							Tooltip("粘贴到目标终端输入框但不按回车").
							Style(stRowBtn).
							OnClick(func() { a.SendLiveTerminalMessageFromUI(false) })
						ui.PrimaryButton("💬 发送并介入").
							Style(s.Padding(4, 10), s.Radius(6), s.FontSize(11)).
							OnClick(func() { a.SendLiveTerminalMessageFromUI(true) })
					})
				})
			})

			// Quick manual task dispatch bar
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6), s.Wrap(true)).Children(func() {
				targetPill := func(target string) {
					ui.Button(target).
						Style(
							stPillBtn,
							s.When(func() bool { return a.meshTargetAgent.Get() == target },
								s.Background(s.Palette.Accent),
								s.BorderColor(s.Palette.Accent),
								s.TextColor(s.Palette.AccentText),
								s.FontWeight(s.Semibold),
							),
						).
						OnClick(func() { a.meshTargetAgent.Set(target) })
				}
				ui.DynamicOn(func() string {
					var b strings.Builder
					for _, id := range a.cliExtraAccounts.Get() {
						b.WriteString(string(id))
						b.WriteByte('|')
					}
					return b.String()
				}, func(_ string) {
					extrasByBase := map[clitools.ToolID][]clitools.ToolID{}
					for _, id := range a.cliExtraAccounts.Peek() {
						base := clitools.BaseTool(id)
						extrasByBase[base] = append(extrasByBase[base], id)
					}
					for _, base := range clitools.MultiAccountTools() {
						targetPill(string(base))
						for _, ex := range extrasByBase[base] {
							targetPill(string(ex))
						}
					}
				})
				ui.TextInput(a.meshPromptDraft).
					Placeholder("输入任务直接异步派发给目标 CLI（如：审查本次 git diff）").
					OnSubmit(a.dispatchCLIMeshFromUI).
					Label("CLI 互调派单输入").
					Style(s.Grow(1), s.MinWidth(220))
				ui.Button(func() string {
					if a.meshReuseSession.Get() {
						return "♻ 复用会话: 开"
					}
					return "复用会话: 关"
				}).
					Tooltip("开启后 claude 自动复用 30 分钟常驻双向 stream-json 进程池（最多 4 槽，零冷启动），agy/codex 自动续聊；会话 ID 持久化落盘 sessions.json 跨重启保留上下文缓存").
					Style(
						stRowBtn,
						s.When(a.meshReuseSession,
							s.Background(s.Palette.Selection),
							s.BorderColor(s.Palette.Accent),
						),
					).
					OnClick(func() { a.meshReuseSession.Set(!a.meshReuseSession.Peek()) })
				ui.Button(func() string {
					if a.meshUseWorktree.Get() {
						return "🌿 Worktree隔离: 开"
					}
					return "Worktree隔离: 关"
				}).
					Tooltip("开启后自动创建独立 git worktree 分支执行，避免多 CLI 同时改文件冲突").
					Style(stRowBtn).
					OnClick(func() { a.meshUseWorktree.Set(!a.meshUseWorktree.Peek()) })
				ui.PrimaryButton("▶ 派单").
					Style(s.Padding(4, 12), s.Radius(6), s.FontSize(11)).
					OnClick(a.dispatchCLIMeshFromUI)
			})

			// Multi-account status across agy / claude / codex (active lane & quota cooldowns)
			ui.Show(func() bool { return a.cliAccountSummary.Get() != "" }, func() {
				ui.Text(func() string {
					mode := "额度用尽自动切换"
					if !a.agyAutoFailover.Get() {
						mode = "自动切换已关闭"
					}
					return "多账号隔离（" + mode + "）：" + a.cliAccountSummary.Get()
				}).Style(stMuted)
			})

			// Recent delegated task list (auto-refreshed every 1.5s, including external MCP calls)
			ui.DynamicOn(func() string {
				var b strings.Builder
				b.WriteString(a.meshSelectedTaskID.Get())
				b.WriteString("|")
				for _, t := range a.meshTasks.Get() {
					fmt.Fprintf(&b, "%s:%s:%d:%d:%s;", t.ID, t.Status, t.DurationMs, t.LogCount, t.LastEvent)
				}
				return b.String()
			}, func(_ string) {
				tasks := a.meshTasks.Peek()
				selectedID := a.meshSelectedTaskID.Peek()
				if len(tasks) == 0 {
					ui.Text("暂无 CLI 互调任务记录（任务日志落盘在 data/mesh/tasks/）").Style(stMuted)
					return
				}
				ui.ScrollView().Style(s.Width(s.Fill), s.MaxHeight(148), s.Gap(4)).Children(func() {
					limit := min(len(tasks), 10)
					for i := 0; i < limit; i++ {
						tk := tasks[i]
						isSel := tk.ID == selectedID
						rowStyle := s.Of(stToolRow, s.Padding(6, 10), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8))
						if isSel {
							rowStyle = s.Of(rowStyle, s.Background(s.Palette.Selection), s.BorderColor(s.Palette.Accent))
						}
						ui.Row().Style(rowStyle).Children(func() {
							ui.Column().Style(s.Grow(1), s.Gap(2)).Children(func() {
								ui.Row().Style(s.Align(s.Center), s.Gap(5), s.Wrap(true)).Children(func() {
									if tk.Status == climesh.StatusRunning {
										ui.Spinner().Style(s.Width(11), s.Height(11))
									}
									ui.Text(tk.Chain).Style(s.FontSize(11), s.FontWeight(s.Semibold))
									switch tk.Status {
									case climesh.StatusCompleted:
										ui.Badge("完成").Style(stBadgeSuccess)
									case climesh.StatusQueued:
										ui.Badge("排队中").Style(stBadgeWarning)
									case climesh.StatusRunning:
										ui.Badge("执行中").Style(stBadgeAccent)
									case climesh.StatusCanceled:
										ui.Badge("已取消")
									default:
										ui.Badge("失败").Style(stBadgeWarning)
									}
									switch tk.ExecutionPath {
									case "warm-stream":
										ui.Text("⚡ 常驻流式").Style(stSoftSuccess)
									case "resume":
										ui.Text("♻ 续聊").Style(stSoftInfo)
									}
									if tk.FailoverFrom != "" {
										ui.Text("⇄ " + tk.FailoverFrom + " 额度用尽 → " + tk.Account).Style(stSoftInfo)
									} else if tk.Account != "" && tk.Account != tk.Agent {
										ui.Text("账号 " + tk.Account).Style(stMuted)
									}
									if elapsed := formatMeshElapsed(tk); elapsed != "" {
										ui.Text(elapsed).Style(stMuted)
									}
									if tk.LogCount > 0 {
										ui.Text(fmt.Sprintf("%d 条日志", tk.LogCount)).Style(stMuted)
									}
									if len(tk.ChangedFiles) > 0 {
										ui.Text(fmt.Sprintf("改动 %d 文件", len(tk.ChangedFiles))).Style(stMuted)
									}
									if tk.StartedAt != "" {
										ui.Text(tk.StartedAt).Style(stMuted)
									}
								})
								preview := tk.LastEvent
								if preview == "" {
									preview = tk.Summary
								}
								if preview == "" {
									preview = tk.Error
								}
								if preview == "" {
									preview = tk.Prompt
								}
								preview = strings.ReplaceAll(strings.TrimSpace(preview), "\n", " ")
								if runes := []rune(preview); len(runes) > 100 {
									preview = string(runes[:100]) + "…"
								}
								ui.Text(preview).Style(stMuted, s.NoWrap(true))
							})
							ui.Row().Style(s.Gap(4), s.Align(s.Center)).Children(func() {
								btnLbl := "📋 查看日志"
								if isSel {
									btnLbl = "收起日志"
								}
								ui.Button(btnLbl).
									Tooltip("展开/收起该任务的实时流式日志、完整输出与改动文件").
									Style(stRowBtn).
									OnClick(func() {
										if isSel {
											a.SelectCLIMeshTask("")
										} else {
											a.SelectCLIMeshTask(tk.ID)
										}
									})
								if tk.Status == climesh.StatusRunning || tk.Status == climesh.StatusQueued {
									ui.Button("中止").
										Style(stGhostBtn, s.TextColor(s.Palette.Danger)).
										OnClick(func() { a.cancelCLIMeshTask(tk.ID) })
								}
								if tk.Summary != "" {
									ui.Button("复制结果").
										Style(stGhostBtn).
										OnClick(func() { a.copyTextToClipboard(tk.Summary) })
								}
							})
						})
					}
				})
			})

			// Live Task Status & Streaming Log Inspector Panel
			ui.DynamicOn(func() string {
				selID := a.meshSelectedTaskID.Get()
				if selID == "" {
					return ""
				}
				logs := a.meshSelectedLogs.Get()
				var b strings.Builder
				b.WriteString(selID)
				fmt.Fprintf(&b, "|logs=%d|", len(logs))
				if len(logs) > 0 {
					last := logs[len(logs)-1]
					b.WriteString(last.Timestamp + ":" + last.Type + ":" + fmt.Sprintf("%d", len(last.Message)))
				}
				for _, t := range a.meshTasks.Get() {
					if t.ID == selID {
						fmt.Fprintf(&b, "|%s:%d:%s", t.Status, t.DurationMs, t.FinishedAt)
						break
					}
				}
				return b.String()
			}, func(key string) {
				if key == "" {
					return
				}
				selID := a.meshSelectedTaskID.Peek()
				var cur *climesh.TaskRecord
				for _, t := range a.meshTasks.Peek() {
					if t.ID == selID {
						cp := t
						cur = &cp
						break
					}
				}
				if cur == nil {
					return
				}
				logs := a.meshSelectedLogs.Peek()

				ui.Column().Style(
					s.Width(s.Fill),
					s.Padding(8, 10),
					s.Radius(8),
					s.Gap(6),
					s.Background(s.Palette.Background),
					s.BorderWidth(1),
					s.BorderColor(s.Palette.BorderStrong),
				).Children(func() {
					// Inspector Header
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(6)).Children(func() {
						ui.Row().Style(s.Align(s.Center), s.Gap(6), s.Wrap(true)).Children(func() {
							ui.Text("📋 任务详情与实时日志 · "+cur.ID).Style(s.FontSize(12), s.FontWeight(s.Semibold))
							if cur.PID > 0 && cur.Status == climesh.StatusRunning {
								ui.Badge(fmt.Sprintf("PID %d", cur.PID)).Style(stBadgeAccent)
							}
							if cur.ConversationID != "" {
								ui.Text("会话: " + cur.ConversationID).Style(stMuted)
							}
						})
						ui.Row().Style(s.Align(s.Center), s.Gap(5)).Children(func() {
							if cur.Status == climesh.StatusRunning || cur.Status == climesh.StatusQueued {
								ui.Button("中止任务").
									Style(stRowBtn, s.BorderColor(s.Palette.Danger), s.TextColor(s.Palette.Danger)).
									OnClick(func() { a.cancelCLIMeshTask(cur.ID) })
							}
							ui.Button("复制日志").
								Style(stGhostBtn).
								OnClick(func() {
									var sb strings.Builder
									for _, ev := range logs {
										fmt.Fprintf(&sb, "[%s] [%s] %s\n", formatLogTimestamp(ev.Timestamp), ev.Type, climesh.FormatStreamLine(ev.Type, ev.Message))
									}
									a.copyTextToClipboard(sb.String())
								})
							ui.Button("打开目录").
								Style(stGhostBtn).
								OnClick(func() {
									_, mgr := a.getMeshState()
									if mgr == nil {
										return
									}
									dir := mgr.TaskDir(cur.ID)
									if dir == "" {
										a.toast("无效的任务目录")
										return
									}
									if info, err := os.Stat(dir); err != nil || !info.IsDir() {
										a.toast("任务目录不存在")
										return
									}
									_ = mygo.Shell.OpenPath(dir)
								})
							ui.Button("关闭").
								Style(stGhostBtn).
								OnClick(func() { a.SelectCLIMeshTask("") })
						})
					})

					// Meta line (Cwd + Prompt)
					meta := "目录: " + cur.Cwd
					if cur.WorktreeBranch != "" {
						meta += "  ·  Worktree 分支: " + cur.WorktreeBranch
					}
					ui.Text(meta).Selectable().Style(stMuted)
					ui.Text("任务指令: "+cur.Prompt).Selectable().Style(s.FontSize(11), s.TextColor(s.Palette.Text), s.Wrap(true))

					// Result / Error summary when finished
					if cur.Summary != "" || cur.Error != "" {
						boxBorder := s.Palette.Border
						if cur.Status == climesh.StatusCompleted {
							boxBorder = s.Palette.Success
						} else if cur.Status == climesh.StatusFailed {
							boxBorder = s.Palette.Warning
						}
						ui.Column().Style(
							s.Width(s.Fill),
							s.Padding(6, 8),
							s.Radius(6),
							s.Gap(3),
							s.Background(s.Palette.Surface),
							s.BorderWidth(1),
							s.BorderColor(boxBorder),
						).Children(func() {
							if cur.Error != "" {
								ui.Text("错误: "+cur.Error).Selectable().Style(s.FontSize(11), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Danger), s.Wrap(true))
							}
							if cur.Summary != "" {
								ui.Text(cur.Summary).Selectable().Style(s.FontSize(11), s.TextColor(s.Palette.Text), s.Wrap(true))
							}
						})
					}

					// Live streaming log lines from events.jsonl
					ui.ScrollView().Style(
						s.Width(s.Fill),
						s.Height(150),
						s.Padding(6, 8),
						s.Radius(6),
						s.Gap(3),
						s.Background(s.Palette.Surface),
						s.BorderWidth(1),
						s.BorderColor(s.Palette.Border),
					).Children(func() {
						if len(logs) == 0 {
							ui.Text("正在等待子进程输出日志…").Style(stMuted)
							return
						}
						for _, ev := range logs {
							txt := climesh.FormatStreamLine(ev.Type, ev.Message)
							if txt == "" {
								continue
							}
							col := s.Palette.Text
							switch ev.Type {
							case "stderr":
								col = s.Palette.Danger
							case "start", "done":
								col = s.Palette.Accent
							}
							lineStr := fmt.Sprintf("[%s] [%s] %s", formatLogTimestamp(ev.Timestamp), ev.Type, txt)
							ui.Text(lineStr).Selectable().Style(s.FontSize(11), s.TextColor(col), s.Wrap(true))
						}
					})
				})
			})
		})
	})
}
