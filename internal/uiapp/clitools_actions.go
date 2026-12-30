package uiapp

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo"

	"mcore/internal/climesh"
	"mcore/internal/clitools"
	"mcore/internal/config"
	"mcore/internal/memory"
)

// SetCLIUserHome overrides the home directory used for CLI detection/configuration (for tests).
func (a *App) SetCLIUserHome(dir string) {
	mgr := climesh.NewManager(a.HomeDir, dir)
	mgr.SetExtraEnvFunc(a.meshExtraEnv)
	mgr.SetOnChange(a.refreshCLIMeshTasksOnly)
	a.meshStateMu.Lock()
	oldDaemon := a.meshDaemon
	a.meshDaemon = nil
	old := a.meshMgr
	a.cliUserHome = dir
	a.meshMgr = mgr
	a.meshStateMu.Unlock()
	if oldDaemon != nil {
		oldDaemon.Close()
	}
	if old != nil {
		old.Close()
	}
	a.startCLIMeshDaemon()
	a.memHooksStatus.Set(memory.DetectMemoryHooks(dir))
	a.refreshCLITools()
	a.refreshCLIMesh()
}

func (a *App) appendCLILog(line string) {
	stamp := time.Now().Format("15:04:05")
	a.cliLogs.Update(func(cur []string) []string {
		next := append(append([]string(nil), cur...), fmt.Sprintf("[%s] %s", stamp, line))
		if len(next) > 200 {
			next = next[len(next)-200:]
		}
		return next
	})
}

func (a *App) refreshCLITools() {
	home, _ := a.getMeshState()
	go func() {
		statuses := clitools.DetectAll(home)
		teleOn := clitools.DetectTelemetryOptOut(home)
		a.post(func() {
			a.cliStatuses.Set(statuses)
			a.cliTelemetryApplied.Set(teleOn)
		})
	}()
}

func (a *App) cliDisableTelemetryEnabled() bool {
	a.cfgMu.Lock()
	defer a.cfgMu.Unlock()
	return config.BoolOr(a.cfg.CLIDisableTelemetry, true)
}

// ApplyCLITelemetryOptOut updates ~/.claude/settings.json, its ownership state file, and MCore config
// inside a single serialized transaction; any failure rolls back memory, UI, and both disk files atomically.
func (a *App) ApplyCLITelemetryOptOut(enabled bool) {
	home, _ := a.getMeshState()
	res, err := clitools.ApplyTelemetryOptOutWithCommit(home, enabled, func() error {
		a.cfgMu.Lock()
		defer a.cfgMu.Unlock()
		prevPtr := a.cfg.CLIDisableTelemetry
		a.cfg.CLIDisableTelemetry = config.BoolPtr(enabled)
		if saveErr := config.Save(a.HomeDir, a.cfg); saveErr != nil {
			a.cfg.CLIDisableTelemetry = prevPtr
			return saveErr
		}
		return nil
	})
	if err != nil {
		a.cliDisableTelemetry.Set(a.cliDisableTelemetryEnabled())
		a.cliTelemetryApplied.Set(clitools.DetectTelemetryOptOut(home))
		a.toast("更新 CLI 遥测配置失败: " + err.Error())
		a.appendCLILog("更新 CLI 遥测配置失败: " + err.Error())
		return
	}

	a.cliDisableTelemetry.Set(a.cliDisableTelemetryEnabled())
	a.cliTelemetryApplied.Set(clitools.DetectTelemetryOptOut(home))
	if enabled {
		for _, p := range res.FilePaths {
			a.appendCLILog("已写入遥测屏蔽配置到 " + p + "（CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC / DISABLE_TELEMETRY / DISABLE_ERROR_REPORTING / DO_NOT_TRACK）")
		}
		a.toast("已一键写入 CLI 遥测屏蔽配置（配置文件与新开内置终端立即生效）")
	} else {
		for _, p := range res.FilePaths {
			a.appendCLILog("已从 " + p + " 撤销 MCore 写入的遥测屏蔽变量（保留用户原有隐私配置）")
		}
		a.toast("已撤销 MCore 写入的遥测配置（新开内置终端生效）")
	}
	a.refreshCLITools()
}

func (a *App) missingCLICount() int {
	n := 0
	for _, st := range a.cliStatuses.Get() {
		if !st.Installed {
			n++
		}
	}
	return n
}

func (a *App) buildCLISyncConfig() clitools.SyncConfig {
	a.cfgMu.Lock()
	sc := clitools.SyncConfig{
		BaseURL:              a.cfg.BaseURL,
		APIKey:               a.cfg.APIKey,
		Model:                a.cfg.Model,
		DisableTelemetry:     config.BoolOr(a.cfg.CLIDisableTelemetry, true),
		DisableTelemetryFunc: a.cliDisableTelemetryEnabled,
	}
	useProxy := a.cfg.LLMUseProxy
	a.cfgMu.Unlock()

	if useProxy && a.proxyMgr != nil {
		snap := a.proxyMgr.Snapshot()
		if snap.Running && snap.HTTPAddr != "" {
			sc.ProxyHTTP = "http://" + snap.HTTPAddr
		}
	}
	return sc
}

func (a *App) setCLIToolEnvSkipped(id clitools.ToolID, skip bool) {
	target := strings.ToLower(strings.TrimSpace(string(id)))
	if target == "" {
		return
	}
	a.cfgMu.Lock()
	var next []string
	found := false
	for _, item := range a.cfg.TermSkipCLIEnv {
		clean := strings.ToLower(strings.TrimSpace(item))
		if clean == "" {
			continue
		}
		if clean == target {
			found = true
			if !skip {
				continue
			}
		}
		next = append(next, clean)
	}
	if skip && !found {
		next = append(next, target)
	}
	a.cfg.TermSkipCLIEnv = next
	_ = config.Save(a.HomeDir, a.cfg)
	a.cfgMu.Unlock()
	a.post(func() {
		a.termSkipCLIEnv.Set(append([]string(nil), next...))
	})
}

// ConfigureCLITool writes the current LLM & proxy config into the tool's native config file
// (preserving existing native OAuth unless InjectCLIRelayConfig is explicitly called).
func (a *App) ConfigureCLITool(id clitools.ToolID) {
	sc := a.buildCLISyncConfig()
	home, _ := a.getMeshState()
	path, err := clitools.Configure(id, home, sc)
	if err != nil {
		a.toast(fmt.Sprintf("配置 %s 失败: %v", id, err))
		a.appendCLILog(fmt.Sprintf("配置 %s 失败: %v", id, err))
		return
	}
	a.setCLIToolEnvSkipped(id, false)
	a.appendCLILog(fmt.Sprintf("已写入 %s 配置: %s", id, path))
	a.toast(fmt.Sprintf("已一键配置 %s", id))
	a.refreshCLITools()
}

// InjectCLIRelayConfig explicitly injects MCore's custom API BaseURL & Key into codex or claude
// (backing up any existing native OAuth config first so the user can switch back with one click).
func (a *App) InjectCLIRelayConfig(id clitools.ToolID) {
	sc := a.buildCLISyncConfig()
	sc.ForceInject = true
	if strings.TrimSpace(sc.BaseURL) == "" || strings.TrimSpace(sc.APIKey) == "" {
		a.toast("注入中转配置需要同时填写 API Base URL 与 API Key（防止旧令牌泄漏到新中转站）")
		return
	}
	home, _ := a.getMeshState()
	path, err := clitools.Configure(id, home, sc)
	if err != nil {
		a.toast(fmt.Sprintf("注入 %s 中转配置失败: %v", id, err))
		a.appendCLILog(fmt.Sprintf("注入 %s 中转配置失败: %v", id, err))
		return
	}
	a.setCLIToolEnvSkipped(id, false)
	a.appendCLILog(fmt.Sprintf("已为 %s 注入自定义中转配置: %s（随时可点「清理配置」或「还原 OAuth」切回原生环境）", id, path))
	a.toast(fmt.Sprintf("已注入 %s 中转配置（可随时点击「清理配置」恢复原生环境）", id))
	a.refreshCLITools()
}

// RestoreCLIOAuthConfig removes MCore relay/API overrides from codex or claude so native OAuth login works cleanly.
func (a *App) RestoreCLIOAuthConfig(id clitools.ToolID) {
	home, _ := a.getMeshState()
	path, summary, err := clitools.RestoreOAuthConfig(id, home)
	if err != nil {
		a.toast(fmt.Sprintf("还原 %s OAuth 配置失败: %v", id, err))
		a.appendCLILog(fmt.Sprintf("还原 %s OAuth 配置失败: %v", id, err))
		return
	}
	if id == clitools.ToolCodex || id == clitools.ToolClaude {
		a.setCLIToolEnvSkipped(id, true)
	}
	a.appendCLILog(fmt.Sprintf("✓ %s（%s）", summary, path))
	a.toast(summary)
	a.refreshCLITools()
}

// CleanCLIToolConfig surgically backs up and removes MCore-managed gateway/model configuration for id,
// preserving unrelated user settings (projects, mcp_servers, OAuth, hooks, plugins) and isolating
// built-in terminal env injection for Codex/Claude so native official CLIs run without conflicts.
func (a *App) CleanCLIToolConfig(id clitools.ToolID) {
	home, _ := a.getMeshState()
	res, err := clitools.CleanConfig(id, home)
	if err != nil {
		a.toast(fmt.Sprintf("清理 %s 配置失败: %v", id, err))
		a.appendCLILog(fmt.Sprintf("清理 %s 配置失败: %v", id, err))
		return
	}
	envDisabled := false
	if id == clitools.ToolCodex || id == clitools.ToolClaude {
		a.setCLIToolEnvSkipped(id, true)
		envDisabled = true
	}
	for _, bak := range res.Backups {
		a.appendCLILog(fmt.Sprintf("已备份 %s 原配置: %s", id, bak))
	}
	for _, item := range res.Cleaned {
		a.appendCLILog(fmt.Sprintf("已清理 %s: %s", id, item))
	}
	if envDisabled {
		if id == clitools.ToolCodex {
			a.appendCLILog("已关闭内置终端自动注入 OPENAI_API_KEY / OPENAI_BASE_URL（新开终端生效，可使用官方自带 Codex）")
		} else {
			a.appendCLILog("已关闭内置终端自动注入 ANTHROPIC_* 环境变量（新开终端生效，可使用官方自带 Claude）")
		}
	}
	if len(res.EnvWarnings) > 0 {
		a.appendCLILog(fmt.Sprintf("注意：检测到系统/Shell 环境变量仍设置了 %s，如需完全使用官方自带工具请一并取消", strings.Join(res.EnvWarnings, ", ")))
	}
	switch {
	case res.Changed && envDisabled:
		a.toast(fmt.Sprintf("已清理 %s 的 MCore 配置并切换为原生环境（重启已开终端标签生效）", id))
	case res.Changed:
		a.toast(fmt.Sprintf("已清理 %s 的 MCore 配置", id))
	case envDisabled:
		a.toast(fmt.Sprintf("未发现 %s 配置文件残留，已切换为内置终端原生环境", id))
	default:
		a.toast(fmt.Sprintf("未发现 %s 的 MCore 配置残留", id))
	}
	a.refreshCLITools()
}

// SyncCLIToolsLatestModels updates already-configured CLI tools to the latest available models.
func (a *App) SyncCLIToolsLatestModels() {
	a.cfgMu.Lock()
	models := append([]string(nil), a.cfg.CachedModels...)
	baseURL := a.cfg.BaseURL
	apiKey := a.cfg.APIKey
	chatModel := a.cfg.Model
	useProxy := a.cfg.LLMUseProxy
	a.cfgMu.Unlock()

	if len(models) == 0 && strings.TrimSpace(chatModel) == "" {
		a.toast("当前暂无已同步的模型列表，请先点击顶部「拉取模型列表」")
		return
	}
	proxyHTTP := ""
	if useProxy && a.proxyMgr != nil {
		if snap := a.proxyMgr.Snapshot(); snap.Running && snap.HTTPAddr != "" {
			proxyHTTP = "http://" + snap.HTTPAddr
		}
	}
	home, _ := a.getMeshState()
	res, err := clitools.SyncInstalledCLIModels(home, baseURL, apiKey, proxyHTTP, chatModel, models)
	if err != nil {
		a.appendCLILog("同步最新模型失败: " + err.Error())
		a.toast("同步最新模型失败: " + err.Error())
		return
	}
	if len(res.UpdatedClients) == 0 {
		a.toast("未检测到已配置 MCore 网关的 CLI 工具，无需更新")
		return
	}
	for _, u := range res.UpdatedClients {
		a.appendCLILog("已同步最新模型: " + u)
	}
	a.toast(fmt.Sprintf("已更新 %d 个 CLI 工具到最新模型", len(res.UpdatedClients)))
	a.refreshCLITools()
}

// InstallAndConfigureCLITool runs one-click install (inheriting active proxy if running) and writes config.
func (a *App) InstallAndConfigureCLITool(id clitools.ToolID) {
	if a.cliInstalling.Peek() != "" {
		a.toast("已有安装任务进行中，请稍候…")
		return
	}
	a.cliInstalling.Set(string(id))
	a.appendCLILog(fmt.Sprintf("开始一键安装并配置 %s…", id))

	var proxyEnv []string
	if a.proxyMgr != nil {
		proxyEnv = a.proxyMgr.EnvVars()
	}
	sc := a.buildCLISyncConfig()
	userHome, _ := a.getMeshState()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
		defer cancel()

		err := clitools.Install(ctx, id, proxyEnv, func(line string) {
			a.post(func() { a.appendCLILog(line) })
		})
		if err != nil {
			a.post(func() {
				a.cliInstalling.Set("")
				a.appendCLILog("错误: " + err.Error())
				a.toast(fmt.Sprintf("安装 %s 失败: %v", id, err))
			})
			return
		}

		cfgPath, cerr := clitools.Configure(id, userHome, sc)
		if cerr == nil {
			a.setCLIToolEnvSkipped(id, false)
		}
		statuses := clitools.DetectAll(userHome)
		var newDirs []string
		if id != clitools.ToolEgo {
			for _, st := range statuses {
				if st.ID == id && st.Installed && st.BinaryPath != "" {
					newDirs = append(newDirs, filepath.Dir(st.BinaryPath))
				}
			}
		}
		a.syncInstalledDirsToPATH(newDirs)
		a.post(func() {
			a.cliInstalling.Set("")
			a.cliStatuses.Set(statuses)
			if cerr != nil {
				a.appendCLILog(fmt.Sprintf("安装完成，但写入配置失败: %v", cerr))
				a.toast(fmt.Sprintf("%s 已安装（配置写入失败）", id))
				return
			}
			a.appendCLILog(fmt.Sprintf("已完成 %s 配置并同步终端 PATH: %s", id, cfgPath))
			a.toast(fmt.Sprintf("%s 一键安装并配置完成（无需重启即可直接启动）", id))
		})
	}()
}

// InstallAllMissingCLITools installs and configures every missing CLI tool (codex / agy / claude).
func (a *App) InstallAllMissingCLITools() {
	if a.cliInstalling.Peek() != "" {
		a.toast("已有安装任务进行中，请稍候…")
		return
	}
	var missing []clitools.ToolID
	for _, st := range a.cliStatuses.Peek() {
		if !st.Installed {
			missing = append(missing, st.ID)
		}
	}
	if len(missing) == 0 {
		a.toast("codex / agy / claude / ego-lite 均已安装")
		return
	}

	a.cliInstalling.Set("all")
	a.appendCLILog(fmt.Sprintf("开始一键安装 %d 个缺失工具…", len(missing)))

	var proxyEnv []string
	if a.proxyMgr != nil {
		proxyEnv = a.proxyMgr.EnvVars()
	}
	sc := a.buildCLISyncConfig()
	userHome, _ := a.getMeshState()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
		defer cancel()

		var failed []string
		for _, id := range missing {
			a.post(func() { a.appendCLILog(fmt.Sprintf("--- 正在安装 %s ---", id)) })
			if err := clitools.Install(ctx, id, proxyEnv, func(line string) {
				a.post(func() { a.appendCLILog(line) })
			}); err != nil {
				failed = append(failed, string(id))
				a.post(func() { a.appendCLILog(fmt.Sprintf("安装 %s 失败: %v", id, err)) })
				continue
			}
			if cfgPath, cerr := clitools.Configure(id, userHome, sc); cerr == nil {
				a.setCLIToolEnvSkipped(id, false)
				a.post(func() { a.appendCLILog(fmt.Sprintf("已写入 %s 配置: %s", id, cfgPath)) })
			}
		}

		statuses := clitools.DetectAll(userHome)
		var newDirs []string
		installedSet := map[clitools.ToolID]bool{}
		for _, id := range missing {
			if id != clitools.ToolEgo {
				installedSet[id] = true
			}
		}
		for _, st := range statuses {
			if installedSet[st.ID] && st.Installed && st.BinaryPath != "" {
				newDirs = append(newDirs, filepath.Dir(st.BinaryPath))
			}
		}
		a.syncInstalledDirsToPATH(newDirs)
		a.post(func() {
			a.cliInstalling.Set("")
			a.cliStatuses.Set(statuses)
			if len(failed) > 0 {
				a.toast("部分安装失败: " + strings.Join(failed, ", "))
			} else {
				a.toast("所有缺失 CLI 工具已安装并配置完成（无需重启即可使用）")
			}
		})
	}()
}

// LaunchEgoLite launches the Ego Lite browser linked with MCore's active proxy (or direct mode),
// or opens lite.ego.app if not installed yet.
func (a *App) LaunchEgoLite() {
	var proxyHTTP string
	if a.termUseProxy.Peek() && a.proxyMgr != nil {
		snap := a.proxyMgr.Snapshot()
		if snap.Running && snap.HTTPAddr != "" {
			proxyHTTP = "http://" + snap.HTTPAddr
		}
	}
	userHome, _ := a.getMeshState()
	if err := clitools.LaunchEgoBrowser(userHome, proxyHTTP); err != nil {
		a.toast("未找到 Ego Lite，正在打开官方下载页…")
		_ = mygo.Shell.OpenExternal(clitools.EgoDownloadURL)
		return
	}
	if proxyHTTP != "" {
		a.toast("已通过本地代理启动 Ego Lite (" + proxyHTTP + ")")
	} else {
		a.toast("已直连启动 Ego Lite 浏览器")
	}
}

// LaunchCLIToolInTerminal opens the Terminal tab and executes the requested CLI command
// inside the active terminal session (creating one in the current workspace if needed).
func (a *App) LaunchCLIToolInTerminal(id clitools.ToolID) {
	userHome, _ := a.getMeshState()
	if id == clitools.ToolEgo && clitools.FindEgoBrowserApp(userHome) != "" {
		a.LaunchEgoLite()
		return
	}
	if isAICLITool(id) && a.resolveCLIBinary(clitools.BaseTool(id)) == "" {
		a.toast(fmt.Sprintf("未检测到 %s 可执行文件，请先在设置页安装或点击重新检测", clitools.BaseTool(id)))
		return
	}
	if clitools.IsExtraAccount(id) && !clitools.AccountInitialized(a.HomeDir, id) {
		a.LoginExtraAccount(id)
		return
	}
	a.activeNav.Set(NavTerminal)
	tab := a.ensureActiveTerminal()
	if tab == nil {
		return
	}
	t := tab.Term.Peek()
	if t == nil {
		return
	}
	cmd := a.buildCLICommand(id, false)
	if isAICLITool(id) {
		tab.CLITool.Set(string(id))
		a.syncRememberedTab(tab)
		a.syncTerminalShadow()
	}
	t.Send([]byte(cmd + "\r"))
	a.focusActiveTerminal()
	autoApprove := a.cliAutoApprove.Peek()
	if autoApprove && len(clitools.LaunchArgs(clitools.BaseTool(id), true)) > 0 {
		a.toast("已以最高权限（免确认）在终端 [" + tab.Title.Peek() + "] 启动 " + string(id))
		return
	}
	a.toast("已在终端 [" + tab.Title.Peek() + "] 启动 " + string(id))
}
