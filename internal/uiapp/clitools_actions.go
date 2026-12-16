package uiapp

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo"

	"mcore/internal/climesh"
	"mcore/internal/clitools"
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
		a.post(func() {
			a.cliStatuses.Set(statuses)
		})
	}()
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
		BaseURL: a.cfg.BaseURL,
		APIKey:  a.cfg.APIKey,
		Model:   a.cfg.Model,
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

// ConfigureCLITool writes the current LLM & proxy config into the tool's native config file
// (preserving existing native OAuth unless InjectCLIRelayConfig is explicitly called).
func (a *App) ConfigureCLITool(id clitools.ToolID) {
	sc := a.buildCLISyncConfig()
	path, err := clitools.Configure(id, a.cliUserHome, sc)
	if err != nil {
		a.toast(fmt.Sprintf("配置 %s 失败: %v", id, err))
		a.appendCLILog(fmt.Sprintf("配置 %s 失败: %v", id, err))
		return
	}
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
	a.appendCLILog(fmt.Sprintf("已为 %s 注入自定义中转配置: %s（随时可点「还原 OAuth」切回原生登录）", id, path))
	a.toast(fmt.Sprintf("已注入 %s 中转配置（可随时点击「还原 OAuth」恢复）", id))
	a.refreshCLITools()
}

// RestoreCLIOAuthConfig removes MCore relay/API overrides from codex or claude so native OAuth login works cleanly.
func (a *App) RestoreCLIOAuthConfig(id clitools.ToolID) {
	path, summary, err := clitools.RestoreOAuthConfig(id, a.cliUserHome)
	if err != nil {
		a.toast(fmt.Sprintf("还原 %s OAuth 配置失败: %v", id, err))
		a.appendCLILog(fmt.Sprintf("还原 %s OAuth 配置失败: %v", id, err))
		return
	}
	a.appendCLILog(fmt.Sprintf("✓ %s（%s）", summary, path))
	a.toast(summary)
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
	userHome := a.cliUserHome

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
		statuses := clitools.DetectAll(userHome)
		a.post(func() {
			a.cliInstalling.Set("")
			a.cliStatuses.Set(statuses)
			if cerr != nil {
				a.appendCLILog(fmt.Sprintf("安装完成，但写入配置失败: %v", cerr))
				a.toast(fmt.Sprintf("%s 已安装（配置写入失败）", id))
				return
			}
			a.appendCLILog(fmt.Sprintf("已完成 %s 配置: %s", id, cfgPath))
			a.toast(fmt.Sprintf("%s 一键安装并配置完成", id))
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
	userHome := a.cliUserHome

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
				a.post(func() { a.appendCLILog(fmt.Sprintf("已写入 %s 配置: %s", id, cfgPath)) })
			}
		}

		statuses := clitools.DetectAll(userHome)
		a.post(func() {
			a.cliInstalling.Set("")
			a.cliStatuses.Set(statuses)
			if len(failed) > 0 {
				a.toast("部分安装失败: " + strings.Join(failed, ", "))
			} else {
				a.toast("所有缺失 CLI 工具已安装并配置完成")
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
	if err := clitools.LaunchEgoBrowser(a.cliUserHome, proxyHTTP); err != nil {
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
	if id == clitools.ToolEgo && clitools.FindEgoBrowserApp(a.cliUserHome) != "" {
		a.LaunchEgoLite()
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
	if id == clitools.ToolAgy || id == clitools.ToolClaude || id == clitools.ToolCodex {
		tab.CLITool.Set(string(id))
		a.syncRememberedTab(tab)
		a.syncTerminalShadow()
	}
	t.Send([]byte(cmd + "\r"))
	a.focusActiveTerminal()
	autoApprove := a.cliAutoApprove.Peek()
	if autoApprove && len(clitools.LaunchArgs(id, true)) > 0 {
		a.toast("已以最高权限（免确认）在终端 [" + tab.Title.Peek() + "] 启动 " + string(id))
		return
	}
	a.toast("已在终端 [" + tab.Title.Peek() + "] 启动 " + string(id))
}
