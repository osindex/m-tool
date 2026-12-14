package uiapp

import (
	"fmt"
	"os"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"mcore/internal/climesh"
	"mcore/internal/clitools"
)

func (a *App) refreshCLIMesh() {
	home := a.cliUserHome
	mgr := a.meshMgr
	go func() {
		reg := climesh.DetectRegistration(home)
		var tasks []climesh.TaskRecord
		if mgr != nil {
			tasks = mgr.ListTasks(15)
		}
		a.post(func() {
			a.meshReg.Set(reg)
			a.meshTasks.Set(tasks)
		})
	}()
}

// RegisterCLIMesh installs the mcore-cli-mesh MCP server + shared cli-mesh SKILL.md into agy, claude, and codex.
func (a *App) RegisterCLIMesh() {
	exe, err := os.Executable()
	if err != nil {
		a.toast("定位 MCore 可执行文件失败: " + err.Error())
		return
	}
	st, err := climesh.RegisterAll(a.cliUserHome, exe, a.HomeDir)
	a.meshReg.Set(st)
	if err != nil {
		a.appendCLILog("启用 CLI 互调失败: " + err.Error())
		a.toast("启用 CLI 互调失败: " + err.Error())
		return
	}
	a.appendCLILog("✓ 已为 agy / claude / codex 注册 mcore-cli-mesh MCP 并写入共享 cli-mesh SKILL.md")
	a.toast("已一键开启三端 CLI 互调（重启对应 CLI 即可生效）")
}

// UnregisterCLIMesh removes mcore-cli-mesh MCP & cli-mesh SKILL.md from agy, claude, and codex.
func (a *App) UnregisterCLIMesh() {
	st, err := climesh.UnregisterAll(a.cliUserHome)
	a.meshReg.Set(st)
	if err != nil {
		a.toast("卸载 CLI 互调失败: " + err.Error())
		return
	}
	a.appendCLILog("已从 agy / claude / codex 移除 mcore-cli-mesh MCP 与 cli-mesh Skill")
	a.toast("已关闭三端 CLI 互调")
}

func (a *App) dispatchCLIMeshFromUI() {
	if a.meshMgr == nil {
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
	rec, err := a.meshMgr.DispatchAsync(climesh.RunRequest{
		Agent:    agent,
		Caller:   "mcore-ui",
		Prompt:   prompt,
		Cwd:      cwd,
		Worktree: a.meshUseWorktree.Peek(),
	})
	if err != nil {
		a.toast("派单失败: " + err.Error())
		return
	}
	a.meshPromptDraft.Set("")
	a.toast(fmt.Sprintf("已向 %s 派发后台任务 (%s)", rec.Agent, rec.ID))
	a.refreshCLIMesh()
}

func (a *App) cancelCLIMeshTask(id string) {
	if a.meshMgr != nil && a.meshMgr.Cancel(id) {
		a.toast("已中止任务 " + id)
	}
	a.refreshCLIMesh()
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
				})
				ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
					ui.PrimaryButton("一键启用三端互调").
						Tooltip("向 agy / claude / codex 写入 mcore-cli-mesh MCP 服务与共享 cli-mesh SKILL.md（保留已有配置）").
						Style(s.Padding(4, 10), s.Radius(6), s.FontSize(11)).
						OnClick(a.RegisterCLIMesh)
					ui.Show(func() bool { return a.meshReg.Get().RegisteredMCPCount() > 0 }, func() {
						ui.Button("卸载互调").Style(stGhostBtn).OnClick(a.UnregisterCLIMesh)
					})
					ui.Button("刷新任务").Style(stGhostBtn).OnClick(a.refreshCLIMesh)
					ui.Button("收起").Style(stGhostBtn).OnClick(func() { a.showCLIMesh.Set(false) })
				})
			})

			ui.Text("开启后，任意一个 CLI（如 codex）都能通过 cli_run（同步）或 cli_dispatch/cli_wait（并行+worktree隔离）指挥 agy / claude 执行并返回精简结果，内置防死循环护栏。").Style(stMuted)

			// Quick manual task dispatch bar
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6), s.Wrap(true)).Children(func() {
				for _, ag := range []string{string(clitools.ToolAgy), string(clitools.ToolClaude), string(clitools.ToolCodex)} {
					target := ag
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
				ui.TextInput(a.meshPromptDraft).
					Placeholder("输入任务直接异步派发给目标 CLI（如：审查本次 git diff）").
					OnSubmit(a.dispatchCLIMeshFromUI).
					Label("CLI 互调派单输入").
					Style(s.Grow(1), s.MinWidth(220))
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

			// Recent delegated task flow
			ui.DynamicOn(func() string {
				var b strings.Builder
				for _, t := range a.meshTasks.Get() {
					fmt.Fprintf(&b, "%s:%s:%d;", t.ID, t.Status, t.DurationMs)
				}
				return b.String()
			}, func(_ string) {
				tasks := a.meshTasks.Peek()
				if len(tasks) == 0 {
					ui.Text("暂无 CLI 互调任务记录（任务日志落盘在 data/mesh/tasks/）").Style(stMuted)
					return
				}
				ui.Column().Style(s.Width(s.Fill), s.MaxHeight(130), s.Gap(4)).Children(func() {
					limit := min(len(tasks), 5)
					for i := 0; i < limit; i++ {
						tk := tasks[i]
						ui.Row().Style(stToolRow, s.Padding(5, 9), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
							ui.Column().Style(s.Grow(1), s.Gap(2)).Children(func() {
								ui.Row().Style(s.Align(s.Center), s.Gap(5), s.Wrap(true)).Children(func() {
									ui.Text(tk.Chain).Style(s.FontSize(11), s.FontWeight(s.Semibold))
									switch tk.Status {
									case climesh.StatusCompleted:
										ui.Badge("完成").Style(stBadgeSuccess)
									case climesh.StatusRunning:
										ui.Badge("执行中").Style(stBadgeAccent)
									case climesh.StatusCanceled:
										ui.Badge("已取消")
									default:
										ui.Badge("失败").Style(stBadgeWarning)
									}
									if tk.DurationMs > 0 {
										ui.Text(fmt.Sprintf("%.1fs", float64(tk.DurationMs)/1000.0)).Style(stMuted)
									}
									if len(tk.ChangedFiles) > 0 {
										ui.Text(fmt.Sprintf("改动 %d 文件", len(tk.ChangedFiles))).Style(stMuted)
									}
								})
								preview := tk.Summary
								if preview == "" {
									preview = tk.Error
								}
								if preview == "" {
									preview = tk.Prompt
								}
								preview = strings.ReplaceAll(strings.TrimSpace(preview), "\n", " ")
								if len(preview) > 120 {
									preview = preview[:120] + "…"
								}
								ui.Text(preview).Style(stMuted, s.NoWrap(true))
							})
							ui.Row().Style(s.Gap(4), s.Align(s.Center)).Children(func() {
								if tk.Status == climesh.StatusRunning {
									ui.Button("中止").Style(stGhostBtn, s.TextColor(s.Palette.Danger)).OnClick(func() { a.cancelCLIMeshTask(tk.ID) })
								}
								if tk.Summary != "" {
									ui.Button("复制结果").Style(stGhostBtn).OnClick(func() { a.copyTextToClipboard(tk.Summary) })
								}
							})
						})
					}
				})
			})
		})
	})
}
