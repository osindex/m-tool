package uiapp

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"mcore/internal/clitools"
	"mcore/internal/config"
	"mcore/internal/llm"
	"mcore/internal/studio"
	"mcore/internal/updater"
)

func (a *App) applyProviderPreset(preset string) {
	a.setProvider.Set(preset)
	if u := config.PresetBaseURL(config.ProviderPreset(preset)); u != "" {
		a.setBaseURL.Set(u)
	}
	switch config.ProviderPreset(preset) {
	case config.ProviderDeepSeek:
		a.setChatModel.Set("deepseek-chat")
	case config.ProviderOpenAI:
		if strings.TrimSpace(a.setChatModel.Peek()) == "" || a.setChatModel.Peek() == "deepseek-chat" {
			a.setChatModel.Set("gpt-4.1-mini")
		}
	case config.ProviderOllama:
		a.setChatModel.Set("qwen2.5:14b")
	}
}

func (a *App) fetchRemoteModels() {
	if a.fetchingModels.Peek() {
		return
	}
	baseURL := strings.TrimSpace(a.setBaseURL.Peek())
	apiKey := strings.TrimSpace(a.setAPIKey.Peek())
	a.fetchingModels.Set(true)
	go func() {
		client := llm.NewClient(baseURL, apiKey, a.llmProxyFunc())
		ids, err := client.FetchModels(context.Background())
		a.post(func() {
			a.fetchingModels.Set(false)
			if err != nil {
				a.toast("拉取模型失败: " + err.Error())
				return
			}
			if len(ids) == 0 {
				a.toast("接口返回了空的模型列表")
				return
			}
			chatIDs, imgIDs := studio.SplitChatAndImageModels(ids)
			if len(chatIDs) > 0 {
				a.chatModels.Set(chatIDs)
				if cur := a.setChatModel.Peek(); cur == "" || !slices.Contains(chatIDs, cur) {
					a.setChatModel.Set(chatIDs[0])
					a.selectedModel.Set(chatIDs[0])
				}
			}
			if len(imgIDs) > 0 {
				a.imageModels.Set(imgIDs)
				if cur := a.setImageModel.Peek(); cur == "" || !slices.Contains(imgIDs, cur) {
					a.setImageModel.Set(imgIDs[0])
					a.studioModel.Set(imgIDs[0])
				}
			}
			a.cfgMu.Lock()
			a.cfg.CachedModels = ids
			_ = config.Save(a.HomeDir, a.cfg)
			a.cfgMu.Unlock()
			a.toast(fmt.Sprintf("已同步 %d 个模型（对话 %d / 绘图 %d）", len(ids), len(chatIDs), len(imgIDs)))
		})
	}()
}

func (a *App) saveSettings() {
	chatModel := strings.TrimSpace(a.setChatModel.Peek())
	imgModel := strings.TrimSpace(a.setImageModel.Peek())
	if imgModel == "" {
		imgModel = studio.DefaultImageModel
	}

	a.cfgMu.Lock()
	a.cfg.Provider = config.ProviderPreset(a.setProvider.Peek())
	a.cfg.BaseURL = strings.TrimSpace(a.setBaseURL.Peek())
	a.cfg.APIKey = strings.TrimSpace(a.setAPIKey.Peek())
	a.cfg.Model = chatModel
	a.cfg.ImageModel = imgModel
	a.cfg.VisionModel = strings.TrimSpace(a.setVisionModel.Peek())
	a.cfg.SystemPrompt = a.setSystemPrompt.Peek()
	a.cfg.LLMUseProxy = a.setLLMUseProxy.Peek()

	a.cfg.ProxyMode = a.proxyMode.Peek()
	a.cfg.SOCKSListen = strings.TrimSpace(a.setSOCKSListen.Peek())
	a.cfg.HTTPListen = strings.TrimSpace(a.setHTTPListen.Peek())
	a.cfg.PACListen = strings.TrimSpace(a.setPACListen.Peek())
	a.cfg.RemoteDNS = strings.TrimSpace(a.setRemoteDNS.Peek())
	a.cfg.AutoStartOnDrop = a.proxyAutoStart.Peek()
	a.cfg.TerminalUseProxy = a.termUseProxy.Peek()
	a.cfg.TerminalInjectLLM = a.setTermInjectLLM.Peek()
	a.cfg.TerminalLargePasteToFile = config.BoolPtr(a.setTermLargePasteToFile.Peek())
	a.cfg.TerminalFont = strings.TrimSpace(a.setTermFont.Peek())
	a.cfg.TerminalFontSize = clampTermFontSize(a.setTermFontSize.Peek())
	a.cfg.ProxyDirs = append([]string(nil), a.setProxyDirs.Peek()...)
	a.cfg.WorkspaceDir = strings.TrimSpace(a.setWorkspace.Peek())
	a.cfg.Theme = a.setTheme.Peek()
	a.cfg.ThemePreset = a.setThemePreset.Peek()
	a.cfg.CustomAccent = strings.TrimSpace(a.setCustomAccent.Peek())
	a.cfg.CustomBg = strings.TrimSpace(a.setCustomBg.Peek())
	a.cfg.CustomSurface = strings.TrimSpace(a.setCustomSurf.Peek())
	a.cfg.ThemeRadius = a.setThemeRadius.Peek()
	a.cfg.ThemeDensity = a.setThemeDensity.Peek()
	a.cfg.MinimizeToTray = config.BoolPtr(a.setMinimizeToTray.Peek())
	a.cfg.CloseToTray = config.BoolPtr(a.setCloseToTray.Peek())
	a.cfg.AutoStart = a.setAutoStart.Peek()
	a.cfg.SyncGitProxy = a.setSyncGitProxy.Peek()
	a.cfg.ToggleHotkey = config.StringPtr(strings.TrimSpace(a.setToggleHotkey.Peek()))
	a.cfg.NotesHotkey = config.StringPtr(strings.TrimSpace(a.setNotesHotkey.Peek()))
	a.cfg.UpdateSource = strings.TrimSpace(a.setUpdateSource.Peek())
	snap := a.cfg
	a.cfgMu.Unlock()

	if err := config.Save(a.HomeDir, snap); err != nil {
		a.toast("保存失败: " + err.Error())
		return
	}

	a.selectedModel.Set(chatModel)
	a.studioModel.Set(imgModel)
	if !slices.Contains(a.imageModels.Peek(), imgModel) {
		a.imageModels.Update(func(cur []string) []string {
			return append([]string{imgModel}, cur...)
		})
	}
	a.applyCurrentTheme()
	a.syncAllTerminalFonts()
	_ = a.ApplyToggleHotkey(a.setToggleHotkey.Peek())
	_ = a.ApplyNotesHotkey(a.setNotesHotkey.Peek())
	if snap.WorkspaceDir != "" {
		a.SetWorkspaceDir(snap.WorkspaceDir)
	} else {
		a.reloadProxyCatalog()
	}
	a.toast("设置已保存")
}

func (a *App) removeProxyDir(dir string) {
	a.setProxyDirs.Update(func(cur []string) []string {
		out := make([]string, 0, len(cur))
		for _, d := range cur {
			if d != dir {
				out = append(out, d)
			}
		}
		return out
	})
	a.cfgMu.Lock()
	a.cfg.ProxyDirs = append([]string(nil), a.setProxyDirs.Peek()...)
	_ = config.Save(a.HomeDir, a.cfg)
	a.cfgMu.Unlock()
	a.reloadProxyCatalog()
}

func (a *App) settingsView() {
	presets := []struct {
		Key   string
		Label string
	}{
		{string(config.ProviderOpenAI), "OpenAI"},
		{string(config.ProviderDeepSeek), "DeepSeek"},
		{string(config.ProviderOpenRouter), "OpenRouter"},
		{string(config.ProviderOllama), "Ollama 本地"},
		{string(config.ProviderCustom), "自定义兼容"},
	}

	ui.Column().Style(stPane).Children(func() {
		a.topBar("大模型与通用设置", func() {
			ui.Button(func() string {
				if a.fetchingModels.Get() {
					return "拉取中…"
				}
				return "拉取模型列表"
			}).Disabled(a.fetchingModels).Style(s.Radius(7), s.Padding(5, 12)).OnClick(a.fetchRemoteModels)
			ui.PrimaryButton("保存设置").Style(s.Radius(7), s.Padding(5, 14)).OnClick(a.saveSettings)
		})

		ui.ScrollView().Style(s.Width(s.Fill), s.Grow(1), s.Padding(18, 24), s.Align(s.Center)).Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.MaxWidth(700), s.Gap(14)).Children(func() {
				// Card 0: Dark Theme & Custom Theme Customization (top-of-page for instant access).
				a.themeSettingsCard()

				// Card 1: LLM Provider & Model Config (No login required).
				ui.Column().Style(stCard, s.Gap(10)).Children(func() {
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
						ui.Text("大模型设置（OpenAI 兼容接口）").Style(stSectionH)
						ui.Text("无需登录，直接填写任意兼容网关").Style(stMuted)
					})

					ui.Row().Style(s.Width(s.Fill), s.Gap(6), s.Wrap(true)).Children(func() {
						for _, item := range presets {
							p := item
							ui.Button(p.Label).
								Style(
									stPillBtn,
									s.When(func() bool { return a.setProvider.Get() == p.Key },
										s.Background(s.Palette.Accent),
										s.BorderColor(s.Palette.Accent),
										s.TextColor(s.Palette.AccentText),
									),
								).
								OnClick(func() { a.applyProviderPreset(p.Key) })
						}
					})

					settingsField("API Base URL", a.setBaseURL, "https://api.openai.com/v1")

					ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
						ui.Text("API Key").Style(stMuted)
						ui.TextInput(a.setAPIKey).
							Password(true).
							Placeholder("sk-...（本地 Ollama 可留空）").
							Label("API Key").
							Style(s.Width(s.Fill))
					})

					ui.Row().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
						ui.Column().Style(s.Grow(1), s.Gap(4)).Children(func() {
							ui.Text("对话 / 提示词模型").Style(stMuted)
							ui.TextInput(a.setChatModel).Placeholder("如 gpt-4.1-mini / deepseek-chat").Label("对话模型").Style(s.Width(s.Fill))
						})
						ui.Column().Style(s.Grow(1), s.Gap(4)).Children(func() {
							ui.Text("图片生成 / 编辑模型").Style(stMuted)
							ui.TextInput(a.setImageModel).Placeholder("如 gpt-image-2.6 / gpt-image-1").Label("图像模型").Style(s.Width(s.Fill))
						})
					})

					ui.Show(func() bool { return len(a.chatModels.Get()) > 1 }, func() {
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
							ui.Text("快速选择已拉取对话模型").Style(stMuted)
							ui.Select(a.setChatModel, a.chatModels).Label("已拉取对话模型")
						})
					})

					settingsField("视觉 / OCR 辅助模型（可选）", a.setVisionModel, "如 gemini-2.5-flash / gpt-4.1-mini")

					ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
						ui.Text("System Prompt").Style(stMuted)
						ui.TextArea(a.setSystemPrompt).
							Lines(2, 5).
							Label("System Prompt").
							Style(s.Width(s.Fill), s.MinHeight(64))
					})

					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
						ui.Column().Style(s.Grow(1), s.Gap(2)).Children(func() {
							ui.Text("大模型与图片编辑请求走本地 MCore 代理").Style(s.FontSize(13))
							ui.Text("开启后，当代理处于运行中时自动经本地 HTTP 代理访问海外大模型（127.0.0.1/localhost 自动直连）").Style(stMuted)
						})
						ui.Switch(a.setLLMUseProxy, "").Label("大模型走本地代理")
					})

					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
						ui.Column().Style(s.Grow(1), s.Gap(2)).Children(func() {
							ui.Text("向内置终端注入 MCore API 环境变量（默认关闭）").Style(s.FontSize(13))
							ui.Text("关闭时不向终端写入 OPENAI_* / ANTHROPIC_*，避免覆盖 Claude Max OAuth 等原生登录态；开启后如检测到 ~/.claude/.credentials.json 仍自动跳过 ANTHROPIC_*").Style(stMuted)
						})
						ui.Switch(a.setTermInjectLLM, "").Label("终端注入 API 变量")
					})

					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
						ui.Column().Style(s.Grow(1), s.Gap(2)).Children(func() {
							ui.Text("内置终端大文本自动存文件粘贴（消除逐字卡顿）").Style(s.FontSize(13))
							ui.Text(fmt.Sprintf("粘贴超过 1500 字或 20 行的文本时自动瞬时保存为本地文件并粘贴路径（PowerShell 自动走原生剪贴板秒贴；按 %s 可强制原文粘贴）", forceRawPasteShortcutLabel())).Style(stMuted)
						})
						ui.Switch(a.setTermLargePasteToFile, "").Label("大文本自动存文件粘贴")
					})
				})

				// Card 1.5: AI CLI & Browser Tools (codex / agy / claude / ego-lite) One-Click Install & Configure
				ui.Column().Style(stCard, s.Gap(10)).Children(func() {
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8), s.Wrap(true)).Children(func() {
						ui.Column().Style(s.Grow(1), s.Gap(2)).Children(func() {
							ui.Text("AI 终端与浏览器工具一键安装与配置（codex / agy / claude / ego-lite）").Style(stSectionH)
							ui.Text("自动检测本地安装状态；安装时如本地代理已开启会自动走代理加速，并同步上方 API 配置与 ego-browser Skill").Style(stMuted)
						})
						ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
							ui.Button(func() string {
								if a.cliAutoApprove.Get() {
									return "⚡ 最高权限启动: 开"
								}
								return "最高权限启动: 关"
							}).
								Tooltip("开启后启动 codex / agy / claude 自动跳过权限确认（codex --dangerously-bypass-approvals-and-sandbox / agy & claude --dangerously-skip-permissions）").
								Style(
									stPillBtn,
									s.When(func() bool { return a.cliAutoApprove.Get() },
										s.Background(s.Palette.Warning),
										s.BorderColor(s.Palette.Warning),
										s.TextColor(s.Palette.InverseText),
										s.FontWeight(s.Semibold),
									),
								).
								OnClick(func() {
									a.cliAutoApprove.Set(!a.cliAutoApprove.Peek())
								})
							ui.Button("重新检测").Style(stGhostBtn).OnClick(func() {
								a.refreshCLITools()
								a.toast("正在重新检测本地 CLI 工具…")
							})
							ui.Button("同步最新模型").
								Tooltip("将已配置 MCore 网关的 Claude Code / Codex CLI 一键更新到当前拉取的最新模型").
								Style(stGhostBtn).
								OnClick(a.SyncCLIToolsLatestModels)
							ui.Show(func() bool { return a.missingCLICount() > 0 }, func() {
								ui.PrimaryButton(func() string {
									if a.cliInstalling.Get() != "" {
										return "安装中…"
									}
									return fmt.Sprintf("一键安装缺失(%d)", a.missingCLICount())
								}).
									Disabled(func() bool { return a.cliInstalling.Get() != "" }).
									Style(s.Padding(4, 10), s.Radius(7), s.FontSize(11)).
									OnClick(a.InstallAllMissingCLITools)
							})
						})
					})

					// One-click CLI telemetry & privacy opt-out strip (atomic rollback + terminal env injection)
					ui.Row().Style(stToolRow, s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(10), s.Wrap(true)).Children(func() {
						ui.Column().Style(s.Grow(1), s.Gap(2)).Children(func() {
							ui.Row().Style(s.Align(s.Center), s.Gap(6), s.Wrap(true)).Children(func() {
								ui.Text("CLI 遥测与隐私保护（屏蔽非必要遥测与错误上报）").Style(s.FontSize(12), s.FontWeight(s.Semibold))
								ui.Show(a.cliTelemetryApplied, func() {
									ui.Badge("配置已生效").Style(stBadgeSuccess)
								})
								ui.Show(func() bool { return !a.cliTelemetryApplied.Get() }, func() {
									ui.Badge("仅内置终端生效").Style(stSoftMuted)
								})
							})
							ui.Text("写入官方遥测关闭变量到 ~/.claude/settings.json（自动记录归属并保留用户原有隐私项，失败按快照无损回滚），同时向内置终端注入 DO_NOT_TRACK / OTEL_SDK_DISABLED。").Style(stMuted)
						})
						ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
							ui.Button(func() string {
								if a.cliDisableTelemetry.Get() {
									return "屏蔽遥测: 开（点击撤销）"
								}
								return "一键开启遥测屏蔽"
							}).
								Style(
									stPillBtn,
									s.When(a.cliDisableTelemetry,
										s.Background(s.Palette.Accent),
										s.BorderColor(s.Palette.Accent),
										s.TextColor(s.Palette.AccentText),
										s.FontWeight(s.Semibold),
									),
								).
								OnClick(func() {
									a.ApplyCLITelemetryOptOut(!a.cliDisableTelemetry.Peek())
								})
						})
					})

					ui.DynamicOn(func() string {
						var b strings.Builder
						for _, st := range a.cliStatuses.Get() {
							fmt.Fprintf(&b, "%s:%v:%v:%s:%s:%s|", st.ID, st.Installed, st.Configured, st.AuthMode, st.AuthDetail, st.BinaryPath)
						}
						b.WriteString(a.cliInstalling.Get())
						b.WriteString("|skip:" + strings.Join(a.termSkipCLIEnv.Get(), ","))
						return b.String()
					}, func(_ string) {
						installing := a.cliInstalling.Peek()
						skipEnv := a.termSkipCLIEnv.Peek()
						isSkipped := func(id clitools.ToolID) bool {
							for _, s := range skipEnv {
								if strings.EqualFold(strings.TrimSpace(s), string(id)) {
									return true
								}
							}
							return false
						}
						ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
							for _, item := range a.cliStatuses.Peek() {
								st := item
								ui.Row().Style(stToolRow, s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(10), s.Wrap(true)).Children(func() {
									ui.Column().Style(s.Grow(1), s.Gap(3)).Children(func() {
										ui.Row().Style(s.Align(s.Center), s.Gap(6), s.Wrap(true)).Children(func() {
											ui.Text(st.Name).Style(s.FontSize(13), s.FontWeight(s.Semibold))
											if st.Installed {
												ui.Badge("已安装").Style(stBadgeSuccess)
											} else {
												ui.Badge("未安装").Style(stBadgeWarning)
											}
											switch st.AuthMode {
											case "oauth":
												ui.Badge("原生 OAuth").Style(stBadgeSuccess)
											case "custom":
												ui.Badge("自定义中转").Style(stBadgeAccent)
											case "oauth+hijacked":
												ui.Badge("⚠ 中转覆盖 OAuth").Style(stBadgeWarning)
											default:
												if st.Configured {
													ui.Badge("已配置").Style(stBadgeAccent)
												}
											}
											if isSkipped(st.ID) {
												ui.Badge("原生环境").Style(stBadgeSuccess)
											}
										})
										if st.Installed {
											ui.Text("路径: "+st.BinaryPath+"  ·  配置: "+st.ConfigPath).Style(stMuted, s.NoWrap(true))
											if st.AuthDetail != "" {
												col := s.Palette.TextMuted
												if st.AuthMode == "oauth+hijacked" {
													col = s.Palette.Warning
												}
												ui.Text(st.AuthDetail).Style(s.FontSize(11), s.TextColor(col))
											}
										} else {
											hint := st.Description + "  ·  命令: " + st.InstallCmd
											if st.NeedsNode && !st.NodeFound {
												hint = "缺少 Node.js/npm · " + hint
											}
											ui.Text(hint).Style(stMuted, s.NoWrap(true))
										}
									})

									ui.Row().Style(s.Gap(6), s.Align(s.Center), s.Wrap(true)).Children(func() {
										if st.ID == clitools.ToolEgo {
											ui.Button("官网下载").
												Tooltip("打开 https://lite.ego.app/ 下载 Ego Lite 安装包").
												Style(stGhostBtn).
												OnClick(func() { _ = mygo.Shell.OpenExternal(clitools.EgoDownloadURL) })
										}
										if !st.Installed {
											ui.Button("清理配置").
												Label("清理 " + st.Name + " 配置").
												Tooltip("自动备份并清理 " + st.Name + " 的 MCore 网关配置残留，同时关闭内置终端对该工具环境变量的自动注入").
												Style(stGhostBtn).
												OnClick(func() { a.CleanCLIToolConfig(st.ID) })
											btnText := "一键安装并配置"
											if installing == string(st.ID) || installing == "all" {
												btnText = "安装中…"
											}
											ui.PrimaryButton(btnText).
												Disabled(func() bool { return a.cliInstalling.Get() != "" }).
												Style(s.Padding(4, 10), s.Radius(6), s.FontSize(11)).
												OnClick(func() { a.InstallAndConfigureCLITool(st.ID) })
										} else {
											if st.ID == clitools.ToolCodex || st.ID == clitools.ToolClaude {
												ui.Button("注入中转").
													Tooltip("显式将上方「大模型设置」的 BaseURL 与 API Key 写入 "+st.ConfigPath+"（自动备份原配置，不会把非 Claude 模型写入 Claude）").
													Style(s.Padding(4, 10), s.Radius(6), s.FontSize(11)).
													OnClick(func() { a.InjectCLIRelayConfig(st.ID) })
												ui.Button("还原 OAuth").
													Tooltip("清除 MCore 注入的中转地址/Key/模型覆盖，恢复 "+st.Name+" 原生 OAuth 订阅登录").
													Style(
														s.Padding(4, 10),
														s.Radius(6),
														s.FontSize(11),
														s.When(st.AuthMode == "oauth+hijacked" || st.AuthMode == "custom",
															s.BorderColor(s.Palette.Warning),
															s.TextColor(s.Palette.Warning),
															s.FontWeight(s.Semibold),
														),
													).
													OnClick(func() { a.RestoreCLIOAuthConfig(st.ID) })
											} else {
												ui.Button("写入配置").
													Tooltip("将当前配置同步到 "+st.ConfigPath).
													Style(s.Padding(4, 10), s.Radius(6), s.FontSize(11)).
													OnClick(func() { a.ConfigureCLITool(st.ID) })
											}
											ui.Button("清理配置").
												Label("清理 " + st.Name + " 配置").
												Tooltip("自动备份并剥离 " + st.Name + " 的 MCore 网关配置（保留 projects/mcp_servers/hooks/plugins/OAuth），同时关闭内置终端环境变量注入，方便切回官方原生版本").
												Style(stGhostBtn).
												OnClick(func() { a.CleanCLIToolConfig(st.ID) })
											ui.Button("重装/更新").
												Disabled(func() bool { return a.cliInstalling.Get() != "" }).
												Style(stGhostBtn).
												OnClick(func() { a.InstallAndConfigureCLITool(st.ID) })
											launchText := "终端启动"
											if st.ID == clitools.ToolEgo {
												launchText = "启动浏览器"
											}
											ui.PrimaryButton(launchText).
												Style(s.Padding(4, 10), s.Radius(6), s.FontSize(11)).
												OnClick(func() { a.LaunchCLIToolInTerminal(st.ID) })
										}
									})
								})
							}
						})
					})

					// Unified Multi-Account Isolation (agy / claude / codex × N isolated profiles)
					ui.Column().Style(stToolRow, s.Width(s.Fill), s.Gap(8)).Children(func() {
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(8)).Children(func() {
							ui.Column().Style(s.Grow(1), s.Gap(3)).Children(func() {
								ui.Row().Style(s.Align(s.Center), s.Gap(6), s.Wrap(true)).Children(func() {
									ui.Text("多账号隔离与额度自动切换（agy / claude / codex）").Style(s.FontSize(13), s.FontWeight(s.Semibold))
									ui.Badge(func() string {
										n := len(a.cliExtraAccounts.Get())
										if n > 0 {
											return fmt.Sprintf("已配置 %d 个隔离账号", n)
										}
										return "仅主账号"
									}).Style(s.Dynamic(func() s.Attr {
										if len(a.cliExtraAccounts.Get()) > 0 {
											return stBadgeSuccess
										}
										return stSoftMuted
									}))
								})
								ui.Text("同一 CLI 程序 + 独立目录隔离（USERPROFILE/HOME + CLAUDE_CONFIG_DIR / CODEX_HOME）：可同时登录多个账号互不串号，CLI 互调在当前账号额度用尽时自动切换到同 CLI 的下一个可用账号；所有账号的聊天记录均自动汇总进 MCore 共享记忆库。").Style(stMuted)
								ui.Show(func() bool { return a.cliAccountSummary.Get() != "" }, func() {
									ui.Text(a.cliAccountSummary.Get).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
								})
							})
							ui.Button(func() string {
								if a.agyAutoFailover.Get() {
									return "额度满自动切换: 开"
								}
								return "额度满自动切换: 关"
							}).
								Tooltip("开启后，CLI 互调派给 agy / claude / codex 的任务在当前账号额度用尽时自动改由同 CLI 的下一个隔离账号接手执行").
								Style(
									stPillBtn,
									s.When(a.agyAutoFailover,
										s.Background(s.Palette.Selection),
										s.BorderColor(s.Palette.Accent),
									),
								).
								OnClick(func() { a.agyAutoFailover.Set(!a.agyAutoFailover.Peek()) })
						})

						ui.DynamicOn(func() string {
							var b strings.Builder
							for _, st := range a.cliStatuses.Get() {
								fmt.Fprintf(&b, "%s:%v|", st.ID, st.Installed)
							}
							for _, ex := range a.cliExtraAccounts.Get() {
								b.WriteString(string(ex))
								b.WriteByte(',')
							}
							b.WriteString("|chk:")
							b.WriteString(a.cliAccountChecking.Get())
							return b.String()
						}, func(_ string) {
							installedMap := map[clitools.ToolID]bool{}
							for _, st := range a.cliStatuses.Peek() {
								installedMap[st.ID] = st.Installed
							}
							extrasByBase := map[clitools.ToolID][]clitools.ToolID{}
							for _, ex := range a.cliExtraAccounts.Peek() {
								base := clitools.BaseTool(ex)
								extrasByBase[base] = append(extrasByBase[base], ex)
							}
							checking := a.cliAccountChecking.Peek()

							ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
								for _, baseTool := range clitools.MultiAccountTools() {
									base := baseTool
									installed := installedMap[base]
									extras := extrasByBase[base]
									ui.Row().Style(
										s.Width(s.Fill),
										s.Align(s.Center),
										s.Justify(s.SpaceBetween),
										s.Wrap(true),
										s.Gap(8),
										s.Padding(6, 10),
										s.Radius(8),
										s.Background(s.Palette.Background),
										s.BorderWidth(1),
										s.BorderColor(s.Palette.Border),
									).Children(func() {
										ui.Row().Style(s.Align(s.Center), s.Gap(6), s.Wrap(true), s.Grow(1)).Children(func() {
											ui.Text(string(base)).Style(s.FontSize(12), s.FontWeight(s.Semibold), s.MinWidth(52))
											ui.Badge("主账号 " + string(base)).Style(stSoftMuted)
											if len(extras) == 0 {
												ui.Text("暂无隔离账号").Style(stMuted)
											}
											for _, exID := range extras {
												acct := exID
												ui.Row().Style(
													s.Align(s.Center),
													s.Gap(3),
													s.Padding(2, 6),
													s.Radius(6),
													s.Background(s.Palette.Surface),
													s.BorderWidth(1),
													s.BorderColor(s.Palette.Border),
												).Children(func() {
													ui.Text(string(acct)).Style(s.FontSize(11), s.FontWeight(s.Semibold))
													ui.Button("▶").
														Tooltip("在终端中以隔离账号 " + string(acct) + " 启动 " + string(base)).
														Style(stRowBtn, s.Padding(1, 5)).
														Disabled(!installed).
														OnClick(func() { a.LaunchCLIToolInTerminal(acct) })
													ui.Button("登录").
														Tooltip("重新在终端执行 " + string(acct) + " 登录流程（可换绑其他账号）").
														Style(stRowBtn, s.Padding(1, 5)).
														Disabled(!installed).
														OnClick(func() { a.LoginExtraAccount(acct) })
													ui.Button("✕").
														Tooltip("移除隔离账号 " + string(acct) + "（仅删除该隔离目录，不影响主账号）").
														Style(stRowBtn, s.Padding(1, 5), s.TextColor(s.Palette.Danger)).
														OnClick(func() { a.RemoveExtraAccount(acct) })
												})
											}
										})
										ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
											if len(extras) > 0 {
												chkLabel := "检测账号"
												if checking == string(base) {
													chkLabel = "检测中…"
												}
												ui.Button(chkLabel).
													Tooltip("检测主账号 " + string(base) + " 与所有隔离账号的登录状态，确认互不串号").
													Disabled(!installed || checking != "").
													Style(stGhostBtn).
													OnClick(func() { a.CheckToolAccounts(base) })
												ui.Button("清除冷却").
													Tooltip("立即清除 " + string(base) + " 各账号的额度冷却状态并切回主账号").
													Style(stGhostBtn).
													OnClick(func() { a.ClearToolAccountCooldowns(base) })
											}
											ui.Button("+ 新增 " + string(base) + " 账号").
												Tooltip("为 " + string(base) + " 创建新的隔离目录并在终端中打开登录流程").
												Disabled(!installed).
												Style(s.Padding(4, 10), s.Radius(6), s.FontSize(11)).
												OnClick(func() { a.AddExtraAccount(base) })
										})
									})
								}
							})
						})
					})

					// Multi-CLI Mesh (MCP + Shared Skill) one-click registration strip
					ui.Row().Style(stToolRow, s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(8)).Children(func() {
						ui.Column().Style(s.Grow(1), s.Gap(2)).Children(func() {
							ui.Row().Style(s.Align(s.Center), s.Gap(6), s.Wrap(true)).Children(func() {
								ui.Text("多模型 CLI 互调（MCP + 共享 Skill）").Style(s.FontSize(13), s.FontWeight(s.Semibold))
								ui.Badge(func() string {
									if a.meshReg.Get().FullyRegistered() {
										return "✓ 三端已就绪"
									}
									return "未完整启用"
								}).Style(s.Dynamic(func() s.Attr {
									if a.meshReg.Get().FullyRegistered() {
										return stBadgeSuccess
									}
									return stBadgeWarning
								}))
							})
							ui.Text("自动把 MCore 内置 stdio MCP（cli_run/cli_dispatch/cli_wait）和共享 cli-mesh Skill 写入 agy / claude / codex 配置，实现跨 CLI 互相调度与防死循环保护").Style(stMuted)
						})
						ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
							ui.PrimaryButton("一键启用三端互调").
								Style(s.Padding(4, 10), s.Radius(6), s.FontSize(11)).
								OnClick(a.RegisterCLIMesh)
							ui.Button("卸载互调").
								Style(stGhostBtn).
								OnClick(a.UnregisterCLIMesh)
							ui.Button("打开任务面板").
								Style(stGhostBtn).
								OnClick(func() {
									a.showCLIMesh.Set(true)
									a.refreshCLIMesh()
									a.activeNav.Set(NavTerminal)
								})
						})
					})

					ui.Show(func() bool { return len(a.cliLogs.Get()) > 0 }, func() {
						ui.Column().Style(stToolRow, s.MaxHeight(120), s.Gap(4)).Children(func() {
							ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
								ui.Text("安装与配置输出").Style(s.FontSize(11), s.FontWeight(s.Semibold))
								ui.Button("清空").Style(stGhostBtn).OnClick(func() { a.cliLogs.Set(nil) })
							})
							ui.ScrollView().Style(s.Width(s.Fill), s.Grow(1), s.Gap(2)).Children(func() {
								ui.Dynamic(func() {
									logs := a.cliLogs.Get()
									for i := len(logs) - 1; i >= 0; i-- {
										ui.Text(logs[i]).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
									}
								})
							})
						})
					})
				})

				// Card 2: Proxy Engine & Listener Ports
				ui.Column().Style(stCard, s.Gap(10)).Children(func() {
					ui.Text("代理端口与节点目录").Style(stSectionH)
					ui.Row().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
						ui.Column().Style(s.Grow(1), s.Gap(4)).Children(func() {
							ui.Text("SOCKS5 监听").Style(stMuted)
							ui.TextInput(a.setSOCKSListen).Placeholder("127.0.0.1:10808").Label("SOCKS5 监听").Style(s.Width(s.Fill))
						})
						ui.Column().Style(s.Grow(1), s.Gap(4)).Children(func() {
							ui.Text("HTTP 监听").Style(stMuted)
							ui.TextInput(a.setHTTPListen).Placeholder("127.0.0.1:10809").Label("HTTP 监听").Style(s.Width(s.Fill))
						})
					})
					ui.Row().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
						ui.Column().Style(s.Grow(1), s.Gap(4)).Children(func() {
							ui.Text("PAC 监听").Style(stMuted)
							ui.TextInput(a.setPACListen).Placeholder("127.0.0.1:10810").Label("PAC 监听").Style(s.Width(s.Fill))
						})
						ui.Column().Style(s.Grow(1), s.Gap(4)).Children(func() {
							ui.Text("Remote DNS（留空交给上游）").Style(stMuted)
							ui.TextInput(a.setRemoteDNS).Placeholder("1.1.1.1:53").Label("Remote DNS").Style(s.Width(s.Fill))
						})
					})

					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
						ui.Text("自定义扫描代理目录（自动包含 proxies/ 与已拖入文件，自定义协议支持放入 plugins/ 插件）").Style(stMuted)
						ui.Button("+ 添加目录").Style(s.Padding(4, 10), s.Radius(7), s.FontSize(12)).OnClick(a.pickProxyFolder)
					})

					ui.DynamicOn(func() string {
						return strings.Join(a.setProxyDirs.Get(), "|")
					}, func(_ string) {
						dirs := a.setProxyDirs.Peek()
						if len(dirs) == 0 {
							ui.Text("当前仅使用默认自动发现目录（proxies/ 及用户导入目录）").Style(stMuted)
							return
						}
						ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
							for _, item := range dirs {
								d := item
								ui.Row().Style(stToolRow, s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
									ui.Text(d).Style(s.FontSize(12), s.Grow(1), s.NoWrap(true))
									ui.Button("移除").Style(stGhostBtn).OnClick(func() { a.removeProxyDir(d) })
								})
							}
						})
					})
				})

				// Card 3: Workspace, Sidebar Menu Order, Global Hotkey & System Tray
				ui.Column().Style(stCard, s.Gap(10)).Children(func() {
					ui.Text("工作区、菜单顺序、全局快捷键与系统托盘").Style(stSectionH)
					ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Align(s.End)).Children(func() {
						ui.Column().Style(s.Grow(1), s.Gap(4)).Children(func() {
							ui.Text("工作区目录（代码编辑器与终端默认目录）").Style(stMuted)
							ui.TextInput(a.setWorkspace).Label("工作区目录").Style(s.Width(s.Fill))
						})
						ui.Button("选择目录").OnClick(a.pickWorkspaceDir)
					})

					// Customizable sidebar navigation order
					ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
							ui.Text("自定义左侧菜单顺序（点击 ↑ / ↓ 实时调整并保存）").Style(stMuted)
							ui.Button("恢复默认顺序").Style(stGhostBtn).OnClick(a.ResetNavOrder)
						})
						ui.DynamicOn(func() string {
							return strings.Join(a.navOrder.Get(), "|")
						}, func(_ string) {
							order := a.navOrder.Peek()
							ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
								for i, item := range order {
									idx := i
									id := item
									ui.Row().Style(stToolRow, s.Padding(5, 10), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
										ui.Text(fmt.Sprintf("%d. %s", idx+1, navDisplayLabel(id))).Style(s.FontSize(12), s.FontWeight(s.Medium))
										ui.Row().Style(s.Gap(4)).Children(func() {
											ui.Button("↑").
												Tooltip("上移一项").
												Style(stRowBtn).
												Disabled(idx == 0).
												OnClick(func() { a.MoveNavItem(id, -1) })
											ui.Button("↓").
												Tooltip("下移一项").
												Style(stRowBtn).
												Disabled(idx == len(order)-1).
												OnClick(func() { a.MoveNavItem(id, 1) })
										})
									})
								}
							})
						})
					})
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
						ui.Column().Style(s.Grow(1), s.Gap(2)).Children(func() {
							ui.Text("最小化时托管到右下角托盘").Style(s.FontSize(13))
							ui.Text("点击最小化按钮时自动隐藏到系统托盘，单击托盘图标可快速恢复窗口").Style(stMuted)
						})
						ui.Switch(a.setMinimizeToTray, "").Label("最小化到托盘")
					})
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
						ui.Column().Style(s.Grow(1), s.Gap(2)).Children(func() {
							ui.Text("关闭窗口时隐藏到右下角托盘").Style(s.FontSize(13))
							ui.Text("点击右上角关闭时不中断代理与局域网服务，右键托盘菜单可彻底退出").Style(stMuted)
						})
						ui.Switch(a.setCloseToTray, "").Label("关闭时隐藏到托盘")
					})
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
						ui.Column().Style(s.Grow(1), s.Gap(2)).Children(func() {
							ui.Text("开机自启动（参考 OpsDock 客户端）").Style(s.FontSize(13))
							ui.Text("登录系统后自动启动 MCore（Windows 注册表 HKCU Run / macOS LaunchAgent / Linux autostart），同时启用单实例互斥防重复启动").Style(stMuted)
						})
						ui.Switch(a.setAutoStart, "").Label("开机自启动")
					})
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
						ui.Column().Style(s.Grow(1), s.Gap(2)).Children(func() {
							ui.Text("代理运行时自动同步 Git 全局代理").Style(s.FontSize(13))
							ui.Text("开启后在代理启动时自动写入 git config --global http(s).proxy，断开代理或退出 MCore 时自动清理还原").Style(stMuted)
						})
						ui.Switch(a.setSyncGitProxy, "").Label("同步 Git 全局代理")
					})
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8), s.Wrap(true)).Children(func() {
						ui.Column().Style(s.Grow(1), s.Gap(2)).Children(func() {
							ui.Text("本地配置文件（config.json）").Style(s.FontSize(13))
							ui.Text(filepath.Join(a.HomeDir, "config.json")).Style(stMuted)
						})
						ui.Button("打开配置文件").
							Style(stGhostBtn).
							OnClick(a.OpenConfigFile)
					})

					// Global Show / Hide Panel Hotkey (Boss Key)
					ui.Column().Style(
						s.Width(s.Fill),
						s.Gap(8),
						s.Padding(10, 0, 0, 0),
						s.BorderWidth(1, 0, 0, 0),
						s.BorderColor(s.Palette.Border),
					).Children(func() {
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(8)).Children(func() {
							ui.Column().Style(s.Grow(1), s.Gap(2)).Children(func() {
								ui.Row().Style(s.Align(s.Center), s.Gap(6), s.Wrap(true)).Children(func() {
									ui.Text("全局一键打开/最小化面板快捷键").Style(s.FontSize(13), s.FontWeight(s.Semibold))
									ui.Badge(func() string {
										if errMsg := a.hotkeyErr.Get(); errMsg != "" {
											return "⚠ 注册冲突"
										}
										if cur := FormatHotkeyDisplay(a.setToggleHotkey.Get()); cur != "" {
											return "● " + cur
										}
										return "已禁用"
									}).Style(s.Dynamic(func() s.Attr {
										if a.hotkeyErr.Get() != "" {
											return stBadgeWarning
										}
										if strings.TrimSpace(a.setToggleHotkey.Get()) != "" {
											return stBadgeSuccess
										}
										return s.Of()
									}))
								})
								ui.Text("在任意软件界面按下即可唤出 MCore 主面板；MCore 在前台时再按一次自动最小化/隐藏到托盘").Style(stMuted)
							})
							ui.Button("禁用快捷键").
								Style(stGhostBtn).
								OnClick(func() { _ = a.ApplyToggleHotkey("") })
						})

						ui.Row().Style(s.Width(s.Fill), s.Gap(6), s.Wrap(true)).Children(func() {
							for _, item := range toggleHotkeyPresets {
								p := item
								ui.Button(p.Label).
									Style(
										stPillBtn,
										s.When(func() bool {
											return strings.EqualFold(strings.TrimSpace(a.setToggleHotkey.Get()), p.Acc)
										},
											s.Background(s.Palette.Accent),
											s.BorderColor(s.Palette.Accent),
											s.TextColor(s.Palette.AccentText),
											s.FontWeight(s.Semibold),
										),
									).
									OnClick(func() { _ = a.ApplyToggleHotkey(p.Acc) })
							}
						})

						ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Align(s.End)).Children(func() {
							ui.Column().Style(s.Grow(1), s.Gap(4)).Children(func() {
								ui.Text("自定义快捷键（如 Alt+M、Ctrl+Alt+M、Ctrl+Shift+K、F12）").Style(stMuted)
								ui.TextInput(a.setToggleHotkey).
									Placeholder("Alt+M（留空禁用）").
									Label("全局面板快捷键").
									Style(s.Width(s.Fill))
							})
							ui.PrimaryButton("应用快捷键").
								Style(s.Padding(5, 12), s.Radius(7), s.FontSize(12)).
								OnClick(func() { _ = a.ApplyToggleHotkey(a.setToggleHotkey.Peek()) })
						})

						ui.Show(func() bool { return a.hotkeyErr.Get() != "" }, func() {
							ui.Text(a.hotkeyErr).Style(s.FontSize(11), s.TextColor(s.Palette.Danger))
						})
					})

					// Floating Quick Notes Global Hotkey (pure local text + image notes)
					ui.Column().Style(stToolRow, s.Gap(8)).Children(func() {
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(6)).Children(func() {
							ui.Column().Style(s.Grow(1), s.Gap(2)).Children(func() {
								ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
									ui.Text("📝 浮窗速记本全局快捷键").Style(s.FontSize(13), s.FontWeight(s.Semibold))
									ui.Badge(func() string {
										if act := FormatHotkeyDisplay(a.notesHotkeyActive.Get()); act != "" {
											return "已生效: " + act
										}
										if strings.TrimSpace(a.setNotesHotkey.Get()) == "" {
											return "已禁用"
										}
										return "未生效"
									}).Style(s.Dynamic(func() s.Attr {
										if a.notesHotkeyActive.Get() != "" {
											return stBadgeSuccess
										}
										if a.notesHotkeyErr.Get() != "" {
											return stBadgeWarning
										}
										return stBadgeAccent
									}))
								})
								ui.Text("随时呼出置顶小浮窗快速记录文字与粘贴截图，数据 100% 仅保存在本地目录 data/notes/").Style(stMuted)
							})
							ui.Row().Style(s.Gap(6)).Children(func() {
								ui.Button("打开速记浮窗").
									Style(stGhostBtn).
									OnClick(a.ShowNotesWindow)
								ui.Button("禁用").
									Style(stGhostBtn).
									OnClick(func() { _ = a.ApplyNotesHotkey("") })
							})
						})

						ui.Row().Style(s.Width(s.Fill), s.Gap(6), s.Wrap(true)).Children(func() {
							for _, preset := range []struct {
								Label string
								Acc   string
							}{
								{"Alt+N（默认）", "Alt+N"},
								{"Ctrl+Alt+N", "CmdOrCtrl+Alt+N"},
								{"Ctrl+Shift+N", "CmdOrCtrl+Shift+N"},
								{"Alt+Q", "Alt+Q"},
							} {
								p := preset
								ui.Button(p.Label).
									Style(
										stPillBtn,
										s.When(func() bool {
											return strings.EqualFold(strings.TrimSpace(a.setNotesHotkey.Get()), p.Acc)
										},
											s.Background(s.Palette.Accent),
											s.BorderColor(s.Palette.Accent),
											s.TextColor(s.Palette.AccentText),
											s.FontWeight(s.Semibold),
										),
									).
									OnClick(func() { _ = a.ApplyNotesHotkey(p.Acc) })
							}
						})

						ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Align(s.End)).Children(func() {
							ui.Column().Style(s.Grow(1), s.Gap(4)).Children(func() {
								ui.Text("自定义速记快捷键（如 Alt+N、Ctrl+Alt+N、Ctrl+Shift+N）").Style(stMuted)
								ui.TextInput(a.setNotesHotkey).
									Placeholder("Alt+N（留空禁用）").
									Label("速记浮窗快捷键").
									Style(s.Width(s.Fill))
							})
							ui.PrimaryButton("应用快捷键").
								Style(s.Padding(5, 12), s.Radius(7), s.FontSize(12)).
								OnClick(func() { _ = a.ApplyNotesHotkey(a.setNotesHotkey.Peek()) })
						})

						ui.Show(func() bool { return a.notesHotkeyErr.Get() != "" }, func() {
							ui.Text(a.notesHotkeyErr).Style(s.FontSize(11), s.TextColor(s.Palette.Danger))
						})
					})
				})

				// Card 4: Version & One-Click Update (GitHub Releases: osindex/m-tool)
				ui.Column().Style(stCard, s.Gap(10)).Children(func() {
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(8)).Children(func() {
						ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
							ui.Text("版本与一键更新").Style(stSectionH)
							ui.Badge("v" + AppVersion()).Style(stBadgeAccent)
						})
						ui.Row().Style(s.Gap(6)).Children(func() {
							ui.Button("打开发布页").Style(stGhostBtn).OnClick(func() {
								_ = mygo.Shell.OpenExternal(updater.ReleasesPageURL(a.effectiveUpdateSource()))
							})
							ui.Button(func() string {
								if a.updateChecking.Get() {
									return "检查中…"
								}
								return "检查更新"
							}).
								Disabled(func() bool { return a.updateChecking.Get() || a.updateInstalling.Get() }).
								Style(s.Padding(4, 10), s.Radius(7), s.FontSize(12)).
								OnClick(func() { a.CheckForUpdates(true) })
						})
					})

					settingsField("更新源（GitHub 仓库 owner/repo 或自定义清单 URL，自动复用 MCore 代理）", a.setUpdateSource, updater.DefaultGitHubRepo)

					ui.Show(func() bool { return a.updateStatus.Get() != "" }, func() {
						ui.Text(a.updateStatus).Style(stMuted)
					})
					ui.Show(func() bool { return a.updateProgress.Get() != "" }, func() {
						ui.Text(a.updateProgress).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.Accent))
					})

					ui.Show(func() bool { return a.availableRelease.Get() != nil }, func() {
						ui.Column().Style(stToolRow, s.Gap(8)).Children(func() {
							ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(8)).Children(func() {
								ui.Text(func() string {
									if rel := a.availableRelease.Get(); rel != nil {
										return fmt.Sprintf("可升级到 v%s（保留 data/、proxies/ 与 plugins/ 数据）", rel.Version)
									}
									return ""
								}).Style(s.FontSize(13), s.FontWeight(s.Semibold))

								ui.PrimaryButton(func() string {
									if a.updateInstalling.Get() {
										return "升级中…"
									}
									return "一键下载并重启升级"
								}).
									Disabled(a.updateInstalling).
									Style(s.Padding(5, 14), s.Radius(7)).
									OnClick(a.InstallAvailableUpdate)
							})
							ui.Show(func() bool {
								rel := a.availableRelease.Get()
								return rel != nil && strings.TrimSpace(rel.Notes) != ""
							}, func() {
								ui.Text(func() string {
									if rel := a.availableRelease.Get(); rel != nil {
										return rel.Notes
									}
									return ""
								}).Style(stMuted)
							})
						})
					})
				})
			})
		})
	})
}

func (a *App) themeSettingsCard() {
	ui.Column().Style(stCard, s.Gap(10)).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(8)).Children(func() {
			ui.Column().Style(s.Grow(1), s.Gap(2)).Children(func() {
				ui.Text("暗色主题与自定义配色").Style(stSectionH)
				ui.Text("点击实时生效并自动保存，同步更新嵌入式终端与界面高亮色").Style(stMuted)
			})
			ui.Button("恢复默认主题").Style(stGhostBtn).OnClick(a.ResetDefaultTheme)
		})

		// 1. Light / Dark / System mode pills
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(8)).Children(func() {
			ui.Text("明暗模式").Style(s.FontSize(13))
			ui.Row().Style(s.Gap(6)).Children(func() {
				for _, item := range []struct {
					Key   string
					Label string
				}{
					{"system", "跟随系统"},
					{"light", "浅色模式"},
					{"dark", "暗色模式"},
				} {
					m := item
					ui.Button(m.Label).
						Style(
							stPillBtn,
							s.When(func() bool { return a.setTheme.Get() == m.Key },
								s.Background(s.Palette.Accent),
								s.BorderColor(s.Palette.Accent),
								s.TextColor(s.Palette.AccentText),
								s.FontWeight(s.Semibold),
							),
						).
						OnClick(func() { a.SelectThemeMode(m.Key) })
				}
			})
		})

		// 2. Curated theme presets (including dark-focused Midnight & Obsidian)
		ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
			ui.Text("精选主题预设").Style(stMuted)
			ui.Row().Style(s.Width(s.Fill), s.Gap(6), s.Wrap(true)).Children(func() {
				for _, item := range themePresets {
					p := item
					ui.Button(p.Name).
						Tooltip(p.Description).
						Style(
							stPillBtn,
							s.When(func() bool { return a.setThemePreset.Get() == p.ID },
								s.Background(s.Palette.Accent),
								s.BorderColor(s.Palette.Accent),
								s.TextColor(s.Palette.AccentText),
								s.FontWeight(s.Semibold),
							),
						).
						OnClick(func() { a.SelectThemePreset(p.ID) })
				}
			})
		})

		// 3. Quick Accent Color Swatches
		ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
			ui.Text("快捷强调色（一键替换主按钮与选中高亮色）").Style(stMuted)
			ui.Row().Style(s.Width(s.Fill), s.Gap(6), s.Wrap(true)).Children(func() {
				for _, sw := range accentSwatches {
					swatch := sw
					col := s.Hex(swatch.Hex)
					ui.Button(swatch.Label).
						Tooltip("应用强调色 "+swatch.Hex).
						Style(
							stPillBtn,
							s.BorderColor(col),
							s.When(func() bool { return strings.EqualFold(strings.TrimSpace(a.setCustomAccent.Get()), swatch.Hex) },
								s.Background(col),
								s.TextColor(s.Hex("#ffffff")),
								s.FontWeight(s.Semibold),
							),
						).
						OnClick(func() { a.ApplyCustomAccent(swatch.Hex) })
				}
			})
		})

		// 4. Custom HEX inputs (Accent / Background / Surface)
		ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Wrap(true), s.Align(s.End)).Children(func() {
			ui.Column().Style(s.Grow(1), s.MinWidth(130), s.Gap(4)).Children(func() {
				ui.Text("自定义主色 HEX").Style(stMuted)
				ui.TextInput(a.setCustomAccent).Placeholder("#6366f1").Label("自定义主色").Style(s.Width(s.Fill))
			})
			ui.Column().Style(s.Grow(1), s.MinWidth(130), s.Gap(4)).Children(func() {
				ui.Text("自定义背景 HEX（可选）").Style(stMuted)
				ui.TextInput(a.setCustomBg).Placeholder("#0f172a").Label("自定义背景色").Style(s.Width(s.Fill))
			})
			ui.Column().Style(s.Grow(1), s.MinWidth(130), s.Gap(4)).Children(func() {
				ui.Text("自定义卡片 HEX（可选）").Style(stMuted)
				ui.TextInput(a.setCustomSurf).Placeholder("#1e293b").Label("自定义卡片色").Style(s.Width(s.Fill))
			})
			ui.PrimaryButton("应用自定义配色").
				Style(s.Padding(5, 12), s.Radius(7), s.FontSize(12)).
				OnClick(func() {
					a.setThemePreset.Set("custom")
					a.applyCurrentTheme()
					a.saveThemeConfig()
					a.toast("已应用自定义主题配色")
				})
		})

		// 5. Corner Radius & Density
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(8)).Children(func() {
			ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
				ui.Text("圆角风格").Style(stMuted)
				for _, rItem := range []struct {
					Val   float32
					Label string
				}{
					{3, "硬朗"},
					{6, "标准"},
					{11, "圆润"},
				} {
					ri := rItem
					ui.Button(ri.Label).
						Style(
							stPillBtn,
							s.When(func() bool { return a.setThemeRadius.Get() == ri.Val },
								s.Background(s.Palette.Selection),
								s.BorderColor(s.Palette.Accent),
								s.FontWeight(s.Semibold),
							),
						).
						OnClick(func() {
							a.setThemeRadius.Set(ri.Val)
							a.applyCurrentTheme()
							a.saveThemeConfig()
						})
				}
			})

			ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
				ui.Text("界面密度").Style(stMuted)
				for _, dItem := range []struct {
					Key   string
					Label string
				}{
					{"compact", "紧凑"},
					{"normal", "标准"},
					{"roomy", "宽松"},
				} {
					di := dItem
					ui.Button(di.Label).
						Style(
							stPillBtn,
							s.When(func() bool { return a.setThemeDensity.Get() == di.Key },
								s.Background(s.Palette.Selection),
								s.BorderColor(s.Palette.Accent),
								s.FontWeight(s.Semibold),
							),
						).
						OnClick(func() {
							a.setThemeDensity.Set(di.Key)
							a.applyCurrentTheme()
							a.saveThemeConfig()
						})
				}
			})
		})

		// 6. Embedded Terminal Font Family & Font Size (live across all open tabs)
		ui.Column().Style(
			s.Width(s.Fill),
			s.Gap(8),
			s.Padding(10, 0, 0, 0),
			s.BorderWidth(1, 0, 0, 0),
			s.BorderColor(s.Palette.Border),
		).Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(8)).Children(func() {
				ui.Column().Style(s.Grow(1), s.Gap(2)).Children(func() {
					ui.Text("终端字体与字号").Style(s.FontSize(13), s.FontWeight(s.Semibold))
					ui.Text("点击即时生效到所有已打开的终端标签页并自动保存（终端内也支持 Ctrl+滚轮 缩放）").Style(stMuted)
				})
				ui.Button("恢复默认字体").Style(stGhostBtn).OnClick(a.ResetTerminalFont)
			})

			// Preset monospace font pills
			ui.Row().Style(s.Width(s.Fill), s.Gap(6), s.Wrap(true)).Children(func() {
				for _, fp := range terminalFontPresets {
					preset := fp
					ui.Button(preset.Label).
						Tooltip(func() string {
							if preset.Family == "" {
								return "使用系统默认等宽字体 (monospace)"
							}
							return preset.Family
						}).
						Style(
							stPillBtn,
							s.When(func() bool {
								return strings.EqualFold(strings.TrimSpace(a.setTermFont.Get()), preset.Family)
							},
								s.Background(s.Palette.Accent),
								s.BorderColor(s.Palette.Accent),
								s.TextColor(s.Palette.AccentText),
								s.FontWeight(s.Semibold),
							),
						).
						OnClick(func() {
							a.SetTerminalFont(preset.Family)
							a.toast("已切换终端字体: " + preset.Label)
						})
				}
			})

			// Custom font family input
			ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Align(s.End)).Children(func() {
				ui.Column().Style(s.Grow(1), s.Gap(4)).Children(func() {
					ui.Text("自定义终端字体名称（支持逗号分隔回退，如 JetBrains Mono, Microsoft YaHei）").Style(stMuted)
					ui.TextInput(a.setTermFont).
						Placeholder("留空使用系统默认等宽字体 (monospace)").
						Label("自定义终端字体").
						Style(s.Width(s.Fill))
				})
				ui.PrimaryButton("应用字体").
					Style(s.Padding(5, 12), s.Radius(7), s.FontSize(12)).
					OnClick(func() {
						a.SetTerminalFont(a.setTermFont.Peek())
						a.toast("已应用终端字体: " + terminalFontLabel(a.setTermFont.Peek()))
					})
			})

			// Font size stepper + quick size pills
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(8)).Children(func() {
				ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
					ui.Text("终端字号").Style(stMuted)
					ui.Button("A-").
						Tooltip("减小 1px").
						Style(stRowBtn).
						OnClick(func() { a.AdjustTerminalFontSize(-1) })
					ui.Badge(func() string {
						return fmt.Sprintf("%.0f px", clampTermFontSize(a.setTermFontSize.Get()))
					}).Style(stBadgeAccent)
					ui.Button("A+").
						Tooltip("增大 1px").
						Style(stRowBtn).
						OnClick(func() { a.AdjustTerminalFontSize(1) })
				})

				ui.Row().Style(s.Gap(5), s.Align(s.Center), s.Wrap(true)).Children(func() {
					for _, sz := range []float32{11, 12, 13, 14, 15, 16, 18, 20} {
						sizeVal := sz
						ui.Button(fmt.Sprintf("%.0f", sizeVal)).
							Style(
								stPillBtn,
								s.When(func() bool { return clampTermFontSize(a.setTermFontSize.Get()) == sizeVal },
									s.Background(s.Palette.Selection),
									s.BorderColor(s.Palette.Accent),
									s.FontWeight(s.Semibold),
								),
							).
							OnClick(func() { a.SetTerminalFontSize(sizeVal) })
					}
				})
			})
		})
	})
}

func settingsField(label string, sig *ui.Signal[string], placeholder string) {
	ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
		ui.Text(label).Style(stMuted)
		ui.TextInput(sig).Placeholder(placeholder).Label(label).Style(s.Width(s.Fill))
	})
}
