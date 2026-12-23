package uiapp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"mcore/internal/clientops"
	"mcore/internal/config"
	"mcore/internal/opsagent"
	"mcore/internal/proxy"
)

type opsCmdHistoryItem struct {
	Target    string
	Command   string
	OK        bool
	ExitCode  int
	ElapsedMs int64
	Output    string
	Timestamp string
}

// SetClientOpsHooks overrides OS auto-start, Git global proxy, and exit-IP probe calls for hermetic testing.
func (a *App) SetClientOpsHooks(
	autoStart func(bool) error,
	gitProxy func(bool, string) error,
	exitIPProbe func(context.Context, string) (clientops.ExitIPResult, error),
) {
	a.autoStartHook = autoStart
	a.gitProxyHook = gitProxy
	a.exitIPProbeHook = exitIPProbe
}

// SetAutoStartEnabled toggles OS login auto-start via the same reactive path as the Settings switch.
func (a *App) SetAutoStartEnabled(on bool) {
	a.setAutoStart.Set(on)
}

// SetSyncGitProxyEnabled toggles Git global proxy auto-sync via the same reactive path as the Settings switch.
func (a *App) SetSyncGitProxyEnabled(on bool) {
	a.setSyncGitProxy.Set(on)
}

func (a *App) applyAutoStartChange(on bool) {
	if on == a.autoStartApplied {
		return
	}
	fn := a.autoStartHook
	if fn == nil {
		fn = clientops.SetAutoStart
	}
	if err := fn(on); err != nil {
		a.setAutoStart.Set(a.autoStartApplied)
		a.toast("设置开机自启动失败: " + err.Error())
		return
	}
	a.autoStartApplied = on
	a.cfgMu.Lock()
	a.cfg.AutoStart = on
	_ = config.Save(a.HomeDir, a.cfg)
	a.cfgMu.Unlock()
	if on {
		a.toast("已开启开机自启动")
	} else {
		a.toast("已关闭开机自启动")
	}
}

func (a *App) applySyncGitProxyChange(on bool) {
	a.cfgMu.Lock()
	a.cfg.SyncGitProxy = on
	_ = config.Save(a.HomeDir, a.cfg)
	a.cfgMu.Unlock()

	if on {
		snap := a.proxySnap.Peek()
		if snap.Running && snap.HTTPAddr != "" {
			a.syncGitProxyForSnapshot(snap)
			a.toast("已开启并同步 Git 全局代理: http://" + snap.HTTPAddr)
			return
		}
		a.toast("已开启：启动代理时将自动同步 Git 全局代理，断开或退出时自动还原")
		return
	}
	go a.clearGitProxyIfApplied()
	a.toast("已关闭代理自动同步 Git 全局代理")
}

func (a *App) syncGitProxyForSnapshot(_ proxy.Snapshot) {
	go func() {
		a.gitProxyMu.Lock()
		defer a.gitProxyMu.Unlock()
		if a.gitProxyClosing {
			return
		}
		// Re-evaluate live config & proxy state under gitProxyMu so out-of-order goroutines never overwrite newer state.
		a.cfgMu.Lock()
		want := a.cfg.SyncGitProxy
		a.cfgMu.Unlock()
		var snap proxy.Snapshot
		if a.proxyMgr != nil {
			snap = a.proxyMgr.Snapshot()
		}

		fn := a.gitProxyHook
		if fn == nil {
			fn = clientops.SetGitGlobalProxy
		}
		if snap.Running && snap.HTTPAddr != "" && snap.Mode != proxy.ModeLocal && want {
			target := "http://" + strings.TrimSpace(snap.HTTPAddr)
			if a.gitProxyApplied == target {
				return
			}
			if err := fn(true, target); err == nil {
				a.gitProxyApplied = target
			}
			return
		}
		if a.gitProxyApplied != "" {
			_ = fn(false, "")
			a.gitProxyApplied = ""
		}
	}()
}

func (a *App) clearGitProxyIfApplied() {
	a.gitProxyMu.Lock()
	defer a.gitProxyMu.Unlock()
	if a.gitProxyApplied == "" {
		return
	}
	fn := a.gitProxyHook
	if fn == nil {
		fn = clientops.SetGitGlobalProxy
	}
	_ = fn(false, "")
	a.gitProxyApplied = ""
}

func (a *App) closeGitProxy() {
	a.gitProxyMu.Lock()
	defer a.gitProxyMu.Unlock()
	a.gitProxyClosing = true
	if a.gitProxyApplied == "" {
		return
	}
	fn := a.gitProxyHook
	if fn == nil {
		fn = clientops.SetGitGlobalProxy
	}
	_ = fn(false, "")
	a.gitProxyApplied = ""
}

// OpenConfigFile opens <HomeDir>/config.json in the OS default editor/viewer.
func (a *App) OpenConfigFile() {
	cfgPath := filepath.Join(a.HomeDir, "config.json")
	if _, err := os.Stat(cfgPath); os.IsNotExist(err) {
		a.cfgMu.Lock()
		snap := a.cfg
		a.cfgMu.Unlock()
		_ = config.Save(a.HomeDir, snap)
	}
	if a.openPathHook != nil {
		_ = a.openPathHook(cfgPath)
		return
	}
	if err := mygo.Shell.OpenPath(cfgPath); err != nil {
		a.toast("打开配置文件失败: " + err.Error())
		return
	}
	a.toast("已打开配置文件: " + cfgPath)
}

// ProbeProxyExitIP probes the current real egress IP (via active local proxy or direct).
func (a *App) ProbeProxyExitIP() {
	if a.proxyProbingExitIP.Peek() {
		return
	}
	snap := a.proxySnap.Peek()
	proxyHTTP := ""
	if snap.Running && snap.HTTPAddr != "" {
		proxyHTTP = "http://" + snap.HTTPAddr
	}
	a.proxyProbingExitIP.Set(true)
	a.proxyExitIP.Set("正在探测当前出口 IP…")

	probeFn := a.exitIPProbeHook
	if probeFn == nil {
		probeFn = clientops.ProbeExitIP
	}

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		res, err := probeFn(ctx, proxyHTTP)
		a.post(func() {
			a.proxyProbingExitIP.Set(false)
			if err != nil {
				a.proxyExitIP.Set("出口探测失败: " + err.Error())
				a.toast("检测出口 IP 失败: " + err.Error())
				return
			}
			channel := "直连出口"
			if res.ViaProxy {
				channel = "代理出口"
			}
			msg := fmt.Sprintf("%s: %s", channel, res.IP)
			if res.Location != "" {
				msg += "  ·  " + res.Location
			}
			if res.Millis > 0 {
				msg += fmt.Sprintf("  (%dms)", res.Millis)
			}
			a.proxyExitIP.Set(msg)
			a.toast("当前" + msg)
		})
	}()
}

func (a *App) closeOpsClient() {
	a.opsMu.Lock()
	a.opsClosed = true
	cli := a.opsClient
	a.opsClient = nil
	a.opsMu.Unlock()
	if cli != nil {
		cli.Close()
	}
}

func (a *App) currentOpsClient() *opsagent.Client {
	a.opsMu.Lock()
	defer a.opsMu.Unlock()
	return a.opsClient
}

func (a *App) opsProxyFunc(useProxy bool) func(*http.Request) (*url.URL, error) {
	if !useProxy || a.proxyMgr == nil {
		return nil
	}
	return a.proxyMgr.HTTPProxyFunc(func() bool { return useProxy })
}

func (a *App) parseOpsTimeoutSec() int {
	v, err := strconv.Atoi(strings.TrimSpace(a.opsCmdTimeoutSec.Peek()))
	if err != nil || v <= 0 {
		return 30
	}
	if v > 300 {
		return 300
	}
	return v
}

func (a *App) saveOpsConfigLocked() (panelURL, token string, useProxy bool, timeoutSec int) {
	panelURL = strings.TrimSpace(a.opsPanelURL.Peek())
	token = strings.TrimSpace(a.opsMCPToken.Peek())
	useProxy = a.opsUseProxy.Peek()
	timeoutSec = a.parseOpsTimeoutSec()

	a.cfgMu.Lock()
	a.cfg.OpsPanelURL = panelURL
	a.cfg.OpsMCPToken = token
	a.cfg.OpsUseProxy = config.BoolPtr(useProxy)
	a.cfg.OpsCmdTimeoutSec = timeoutSec
	_ = config.Save(a.HomeDir, a.cfg)
	a.cfgMu.Unlock()
	return panelURL, token, useProxy, timeoutSec
}

// ConnectOpsAgent saves OpsDock/MCP settings, performs initialize + tools/list + list_servers, and updates UI signals.
func (a *App) ConnectOpsAgent() {
	if a.opsConnecting.Peek() {
		return
	}
	panelURL, token, useProxy, _ := a.saveOpsConfigLocked()
	cli, err := opsagent.NewClient(panelURL, token, a.opsProxyFunc(useProxy))
	if err != nil {
		a.opsErr.Set(err.Error())
		a.toast(err.Error())
		return
	}

	a.opsConnecting.Set(true)
	a.opsErr.Set("")

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		info, err := cli.Initialize(ctx)
		if err != nil {
			cli.Close()
			a.post(func() {
				a.opsConnecting.Set(false)
				a.opsConnected.Set(false)
				a.opsErr.Set("连接 MCP 服务失败: " + err.Error())
				a.toast("连接失败: " + err.Error())
			})
			return
		}

		tools, toolErr := cli.ListTools(ctx)
		var servers []opsagent.RemoteServer
		var srvErr error
		hasListServers := false
		for _, t := range tools {
			if t.Name == "list_servers" {
				hasListServers = true
				break
			}
		}
		if hasListServers {
			servers, srvErr = cli.ListServers(ctx)
		}

		a.opsMu.Lock()
		if a.opsClosed {
			a.opsMu.Unlock()
			cli.Close()
			return
		}
		old := a.opsClient
		a.opsClient = cli
		a.opsMu.Unlock()
		if old != nil {
			old.Close()
		}

		a.post(func() {
			a.opsConnecting.Set(false)
			a.opsConnected.Set(true)
			meta := info.Name
			if meta == "" {
				meta = "MCP Server"
			}
			if info.Version != "" {
				meta += " v" + info.Version
			}
			meta += "  ·  " + info.Endpoint
			if len(tools) > 0 {
				meta += fmt.Sprintf("  ·  %d 个工具", len(tools))
			}
			a.opsServerMeta.Set(meta)

			if toolErr != nil {
				a.opsErr.Set("已握手但拉取工具列表失败: " + toolErr.Error())
			} else if srvErr != nil {
				a.opsErr.Set("已连接 MCP，但获取远端实例列表失败: " + srvErr.Error())
			} else {
				a.opsErr.Set("")
			}

			a.opsTools.Set(tools)
			a.opsServers.Set(servers)

			// Auto-select first online server (or first server) if none selected.
			if len(servers) > 0 {
				curTarget := strings.TrimSpace(a.opsSelectedTarget.Peek())
				found := false
				for _, srv := range servers {
					if fmt.Sprintf("%v", srv.TargetKey()) == curTarget {
						found = true
						break
					}
				}
				if !found {
					a.opsSelectedTarget.Set(fmt.Sprintf("%v", servers[0].TargetKey()))
				}
			}
			// Auto-select first tool if none selected.
			if len(tools) > 0 {
				curTool := strings.TrimSpace(a.opsSelectedTool.Peek())
				found := false
				for _, t := range tools {
					if t.Name == curTool {
						found = true
						break
					}
				}
				if !found {
					a.selectOpsTool(tools[0])
				}
			}
			a.toast(fmt.Sprintf("已连接 %s（%d 台实例 / %d 个 MCP 工具）", info.Name, len(servers), len(tools)))
		})
	}()
}

// DisconnectOpsAgent closes the active remote Agent MCP client.
func (a *App) DisconnectOpsAgent() {
	a.opsMu.Lock()
	cli := a.opsClient
	a.opsClient = nil
	a.opsMu.Unlock()
	if cli != nil {
		cli.Close()
	}
	a.opsConnected.Set(false)
	a.opsServerMeta.Set("")
	a.opsErr.Set("")
	a.toast("已断开远端 Agent 连接")
}

// RefreshOpsServersAndTools refreshes remote instances and tool metadata using the active client.
func (a *App) RefreshOpsServersAndTools() {
	cli := a.currentOpsClient()
	if cli == nil {
		a.ConnectOpsAgent()
		return
	}
	if a.opsConnecting.Peek() {
		return
	}
	a.opsConnecting.Set(true)
	a.opsErr.Set("")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		tools, tErr := cli.ListTools(ctx)
		hasListServers := false
		for _, t := range tools {
			if t.Name == "list_servers" {
				hasListServers = true
				break
			}
		}
		var servers []opsagent.RemoteServer
		var sErr error
		if hasListServers {
			servers, sErr = cli.ListServers(ctx)
		}
		a.post(func() {
			a.opsConnecting.Set(false)
			if tErr == nil {
				a.opsTools.Set(tools)
			}
			if hasListServers && sErr == nil {
				a.opsServers.Set(servers)
			}
			if tErr != nil {
				a.opsErr.Set("刷新工具失败: " + tErr.Error())
			} else if sErr != nil {
				a.opsErr.Set("刷新实例失败: " + sErr.Error())
			} else {
				a.toast(fmt.Sprintf("已刷新：%d 台实例，%d 个工具", len(servers), len(tools)))
			}
		})
	}()
}

// ProbeOpsLatency calls OpsDock's probe_latency MCP tool and refreshes server latencies.
func (a *App) ProbeOpsLatency() {
	cli := a.currentOpsClient()
	if cli == nil {
		a.toast("请先连接 OpsDock MCP 服务")
		return
	}
	servers := a.opsServers.Peek()
	var ids []int64
	for _, srv := range servers {
		if srv.ID > 0 {
			ids = append(ids, srv.ID)
		}
	}
	a.opsConnecting.Set(true)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		args := map[string]any{}
		if len(ids) > 0 {
			args["server_ids"] = ids
		}
		_, err := cli.CallTool(ctx, "probe_latency", args)
		refreshed, sErr := cli.ListServers(ctx)
		a.post(func() {
			a.opsConnecting.Set(false)
			if err != nil {
				a.opsErr.Set("延迟探测失败: " + err.Error())
				a.toast("延迟探测失败: " + err.Error())
				return
			}
			if sErr == nil {
				a.opsServers.Set(refreshed)
			}
			a.toast("已完成远端实例延迟探测")
		})
	}()
}

// ExecOpsCommand executes the current command against the selected remote Agent via exec_command.
func (a *App) ExecOpsCommand() {
	if a.opsCmdRunning.Peek() {
		return
	}
	cli := a.currentOpsClient()
	if cli == nil {
		a.opsErr.Set("请先连接 OpsDock MCP 服务")
		a.toast("请先连接 OpsDock MCP 服务")
		return
	}
	targetRaw := strings.TrimSpace(a.opsSelectedTarget.Peek())
	if targetRaw == "" {
		a.toast("请先选择或填写目标 Agent 实例")
		return
	}
	cmdStr := strings.TrimSpace(a.opsCmdInput.Peek())
	if cmdStr == "" {
		a.toast("请输入要执行的调试命令")
		return
	}
	var target any = targetRaw
	if id, err := strconv.ParseInt(targetRaw, 10, 64); err == nil && id > 0 {
		target = id
	}
	timeoutSec := a.parseOpsTimeoutSec()

	a.opsCmdRunning.Set(true)
	a.opsCmdMeta.Set(fmt.Sprintf("正在目标 [%s] 执行命令…", targetRaw))

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeoutSec+10)*time.Second)
		defer cancel()
		res, err := cli.ExecCommand(ctx, target, cmdStr, timeoutSec)
		a.post(func() {
			a.opsCmdRunning.Set(false)
			var out strings.Builder
			if res.Stdout != "" {
				out.WriteString(res.Stdout)
			}
			if res.Stderr != "" {
				if out.Len() > 0 && !strings.HasSuffix(res.Stdout, "\n") {
					out.WriteString("\n")
				}
				out.WriteString("[stderr]\n")
				out.WriteString(res.Stderr)
			}
			if out.Len() == 0 {
				if err != nil {
					out.WriteString("错误: " + err.Error())
				} else {
					out.WriteString("(命令无输出)")
				}
			}
			status := "成功"
			if !res.OK || err != nil {
				status = "失败"
			}
			meta := fmt.Sprintf("目标: %s  ·  状态: %s  ·  退出码: %d  ·  耗时: %dms", targetRaw, status, res.ExitCode, res.ElapsedMs)
			if res.Truncated {
				meta += "  ·  输出已截断"
			}
			outputStr := out.String()
			a.opsCmdMeta.Set(meta)
			a.opsCmdOutput.Set(outputStr)
			a.opsCmdHistSeq.Add(1)
			a.opsCmdHistory.Update(func(cur []opsCmdHistoryItem) []opsCmdHistoryItem {
				item := opsCmdHistoryItem{
					Target:    targetRaw,
					Command:   cmdStr,
					OK:        res.OK && err == nil,
					ExitCode:  res.ExitCode,
					ElapsedMs: res.ElapsedMs,
					Output:    outputStr,
					Timestamp: time.Now().Format("15:04:05"),
				}
				next := append([]opsCmdHistoryItem{item}, cur...)
				if len(next) > 20 {
					next = next[:20]
				}
				return next
			})
		})
	}()
}

func (a *App) selectOpsTool(t opsagent.ToolDef) {
	a.opsSelectedTool.Set(t.Name)
	a.opsToolArgs.Set(opsagent.BuildDefaultArgsJSON(t.InputSchema))
}

// CallSelectedOpsTool invokes the currently selected MCP tool with JSON arguments from opsToolArgs.
func (a *App) CallSelectedOpsTool() {
	if a.opsToolRunning.Peek() {
		return
	}
	cli := a.currentOpsClient()
	if cli == nil {
		a.toast("请先连接 MCP 服务")
		return
	}
	toolName := strings.TrimSpace(a.opsSelectedTool.Peek())
	if toolName == "" {
		a.toast("请先选择要调试的 MCP 工具")
		return
	}
	rawArgs := strings.TrimSpace(a.opsToolArgs.Peek())
	args := map[string]any{}
	if rawArgs != "" {
		if err := json.Unmarshal([]byte(rawArgs), &args); err != nil {
			a.opsToolMeta.Set("参数 JSON 格式错误: " + err.Error())
			a.toast("参数 JSON 格式错误")
			return
		}
	}

	a.opsToolRunning.Set(true)
	a.opsToolMeta.Set("正在调用 " + toolName + "…")

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		res, err := cli.CallTool(ctx, toolName, args)
		a.post(func() {
			a.opsToolRunning.Set(false)
			if err != nil {
				a.opsToolMeta.Set(fmt.Sprintf("%s 调用失败 (%dms): %s", toolName, res.ElapsedMs, err.Error()))
				a.opsToolResult.Set(err.Error())
				return
			}
			flag := "OK"
			if res.IsError {
				flag = "isError=true"
			}
			a.opsToolMeta.Set(fmt.Sprintf("%s  ·  %s  ·  耗时 %dms", toolName, flag, res.ElapsedMs))
			a.opsToolResult.Set(res.Text)
		})
	}()
}

// SyncOpsMCPToCLIs writes the configured OpsDock MCP endpoint into local agy/claude/codex configs.
func (a *App) SyncOpsMCPToCLIs() {
	panelURL, token, _, _ := a.saveOpsConfigLocked()
	home := a.cliUserHome
	go func() {
		updated, err := opsagent.SyncMCPToCLIs(home, opsagent.DefaultMCPServerName, panelURL, token)
		a.post(func() {
			if err != nil {
				a.opsSyncStatus.Set("同步异常: " + err.Error())
				a.toast("同步失败: " + err.Error())
				return
			}
			msg := "已写入本机 CLI MCP 配置（保留现有 mcore-cli-mesh）: " + strings.Join(updated, " · ")
			a.opsSyncStatus.Set(msg)
			a.toast("已将 OpsDock MCP 同步到 agy / claude / codex")
		})
	}()
}

// RemoveOpsMCPFromCLIs removes the opsdock MCP entry from agy/claude/codex without touching other entries.
func (a *App) RemoveOpsMCPFromCLIs() {
	home := a.cliUserHome
	go func() {
		removed, err := opsagent.RemoveMCPFromCLIs(home, opsagent.DefaultMCPServerName)
		a.post(func() {
			if err != nil {
				a.opsSyncStatus.Set("移除异常: " + err.Error())
				a.toast("移除失败: " + err.Error())
				return
			}
			if len(removed) == 0 {
				a.opsSyncStatus.Set("本机 agy / claude / codex 中未发现 opsdock MCP 配置")
				a.toast("未发现已同步的 opsdock MCP 配置")
				return
			}
			msg := "已从以下 CLI 移除 opsdock MCP: " + strings.Join(removed, " / ")
			a.opsSyncStatus.Set(msg)
			a.toast(msg)
		})
	}()
}

func (a *App) opsDebugView() {
	filteredServers := ui.NewMemoFunc(func() []opsagent.RemoteServer {
		all := a.opsServers.Get()
		q := strings.ToLower(strings.TrimSpace(a.opsServerFilter.Get()))
		if q == "" {
			return all
		}
		out := make([]opsagent.RemoteServer, 0, len(all))
		for _, srv := range all {
			hay := strings.ToLower(fmt.Sprintf("%d %s %s %s %s %s %s", srv.ID, srv.Name, srv.AgentID, srv.PublicIP, srv.OS, srv.Group, srv.AgentVersion))
			if strings.Contains(hay, q) {
				out = append(out, srv)
			}
		}
		return out
	}, nil)

	filteredTools := ui.NewMemoFunc(func() []opsagent.ToolDef {
		all := a.opsTools.Get()
		cat := a.opsToolCategory.Get()
		q := strings.ToLower(strings.TrimSpace(a.opsToolSearch.Get()))
		out := make([]opsagent.ToolDef, 0, len(all))
		for _, t := range all {
			if cat != "" && cat != "all" && t.Category != cat {
				continue
			}
			if q != "" {
				hay := strings.ToLower(t.Name + " " + t.Description)
				if !strings.Contains(hay, q) {
					continue
				}
			}
			out = append(out, t)
		}
		return out
	}, nil)

	quickCmds := []struct {
		Label string
		Cmd   string
	}{
		{"系统信息", "uname -a && uptime"},
		{"磁盘空间", "df -h"},
		{"内存占用", "free -m"},
		{"监听端口", "ss -tulpn || netstat -tulpn"},
		{"Agent 状态", "systemctl status opsdock-agent --no-pager -n 20"},
		{"容器列表", "docker ps || podman ps"},
	}

	categories := []string{"all", "server", "file", "container", "website", "domain", "sk5", "monitor", "backup", "other"}

	ui.Column().Style(stPane).Children(func() {
		a.topBar("远端 Agent 调试台（OpsDock / MCP）", func() {
			ui.Badge(func() string {
				if a.opsConnecting.Get() {
					return "◐ 连接中"
				}
				if a.opsConnected.Get() {
					return fmt.Sprintf("● 已连接 (%d 台)", len(a.opsServers.Get()))
				}
				return "○ 未连接"
			}).Style(s.Dynamic(func() s.Attr {
				if a.opsConnected.Get() {
					return stBadgeSuccess
				}
				if a.opsConnecting.Get() {
					return stBadgeWarning
				}
				return stSoftMuted
			}))

			ui.Show(a.opsConnected, func() {
				ui.Button("刷新实例与工具").
					Disabled(a.opsConnecting).
					Style(stGhostBtn).
					OnClick(a.RefreshOpsServersAndTools)
				ui.Button("断开").
					Style(stGhostBtn).
					OnClick(a.DisconnectOpsAgent)
			})

			ui.PrimaryButton(func() string {
				if a.opsConnecting.Get() {
					return "连接中…"
				}
				return "保存并连接"
			}).
				Disabled(a.opsConnecting).
				Style(s.Radius(7), s.Padding(5, 14)).
				OnClick(a.ConnectOpsAgent)
		})

		ui.ScrollView().Style(s.Width(s.Fill), s.Grow(1), s.Padding(14, 18)).Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.Gap(12)).Children(func() {
				// Card 1: Connection & Client Settings Card
				ui.Column().Style(stCard, s.Gap(10)).Children(func() {
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(8)).Children(func() {
						ui.Column().Style(s.Grow(1), s.Gap(2)).Children(func() {
							ui.Text("OpsDock / Streamable HTTP MCP 接入配置").Style(stSectionH)
							ui.Text("填写 OpsDock 面板地址（自动补全 /mcp）与 odmcp_ Token，或任意标准 Streamable HTTP MCP 服务端点").Style(stMuted)
						})
						ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
							ui.Text("走 MCore 本地代理").Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
							ui.Switch(a.opsUseProxy, "").Label("Agent 调试走本地代理")
						})
					})

					ui.Row().Style(s.Width(s.Fill), s.Gap(10), s.Wrap(true), s.Align(s.End)).Children(func() {
						ui.Column().Style(s.Grow(2), s.MinWidth(220), s.Gap(4)).Children(func() {
							ui.Text("OpsDock 面板地址 / MCP 端点").Style(stMuted)
							ui.TextInput(a.opsPanelURL).
								Placeholder("https://ops.example.com 或 https://ops.example.com/mcp").
								Label("OpsDock 面板地址").
								Style(s.Width(s.Fill))
						})
						ui.Column().Style(s.Grow(2), s.MinWidth(220), s.Gap(4)).Children(func() {
							ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
								ui.Text("MCP Bearer Token").Style(stMuted)
								ui.Button(func() string {
									if a.opsShowToken.Get() {
										return "隐藏"
									}
									return "显示"
								}).
									Style(s.Padding(1, 6), s.Radius(6), s.FontSize(10), s.Background(s.Transparent), s.BorderWidth(0), s.TextColor(s.Palette.Accent)).
									OnClick(func() { a.opsShowToken.Set(!a.opsShowToken.Peek()) })
							})
							ui.Show(a.opsShowToken,
								func() {
									ui.TextInput(a.opsMCPToken).
										Placeholder("odmcp_...").
										Label("MCP Token").
										Style(s.Width(s.Fill))
								},
								func() {
									ui.TextInput(a.opsMCPToken).
										Password(true).
										Placeholder("odmcp_...").
										Label("MCP Token").
										Style(s.Width(s.Fill))
								},
							)
						})
						ui.Column().Style(s.Width(96), s.Gap(4)).Children(func() {
							ui.Text("超时(秒)").Style(stMuted)
							ui.TextInput(a.opsCmdTimeoutSec).
								Placeholder("30").
								Label("命令超时秒数").
								Style(s.Width(s.Fill))
						})
					})

					ui.Show(func() bool { return a.opsServerMeta.Get() != "" }, func() {
						ui.Box().Style(stSuccessBanner, s.Padding(8, 12)).Children(func() {
							ui.Text(a.opsServerMeta).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.Success))
						})
					})
					ui.Show(func() bool { return a.opsErr.Get() != "" }, func() {
						ui.Box().Style(stErrorBanner, s.Padding(8, 12)).Children(func() {
							ui.Text(a.opsErr).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
						})
					})
				})

				// Sub-tab switcher
				ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Wrap(true)).Children(func() {
					for _, tab := range []struct {
						Idx   int
						Label string
					}{
						{0, "远端实例与命令调试"},
						{1, "MCP 工具交互调试器"},
						{2, "客户端接入模板与 CLI 同步"},
					} {
						tb := tab
						ui.Button(tb.Label).
							Style(
								stPillBtn,
								s.When(func() bool { return a.opsTab.Get() == tb.Idx },
									s.Background(s.Palette.Accent),
									s.BorderColor(s.Palette.Accent),
									s.TextColor(s.Palette.AccentText),
									s.FontWeight(s.Semibold),
								),
							).
							OnClick(func() { a.opsTab.Set(tb.Idx) })
					}
				})

				// Tab 0: Remote Agent Instances & Command Debugger
				ui.Show(func() bool { return a.opsTab.Get() == 0 }, func() {
					ui.Column().Style(s.Width(s.Fill), s.Gap(12)).Children(func() {
						// Remote Agent Instances Card
						ui.Column().Style(stCard, s.Gap(10)).Children(func() {
							ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(8)).Children(func() {
								ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
									ui.Text("远端 Agent 实例列表").Style(stSectionH)
									ui.Badge(func() string {
										all := a.opsServers.Get()
										online := 0
										for _, srv := range all {
											if srv.Online {
												online++
											}
										}
										return fmt.Sprintf("在线 %d / 总计 %d", online, len(all))
									}).Style(stBadgeAccent)
								})
								ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
									ui.TextInput(a.opsServerFilter).
										Placeholder("筛选主机名 / IP / 分组…").
										Label("筛选远端实例").
										Style(s.Width(190))
									ui.Button("延迟探测").
										Disabled(func() bool { return !a.opsConnected.Get() || a.opsConnecting.Get() }).
										Style(stRowBtn).
										OnClick(a.ProbeOpsLatency)
									ui.Button("刷新").
										Disabled(a.opsConnecting).
										Style(stRowBtn).
										OnClick(a.RefreshOpsServersAndTools)
								})
							})

							ui.DynamicOn(func() string {
								list := filteredServers.Get()
								sel := a.opsSelectedTarget.Get()
								var b strings.Builder
								b.WriteString(sel + "|")
								for _, srv := range list {
									fmt.Fprintf(&b, "%d:%s:%v:%.1f|", srv.ID, srv.Name, srv.Online, srv.LatencyMs)
								}
								return b.String()
							}, func(_ string) {
								list := filteredServers.Peek()
								sel := strings.TrimSpace(a.opsSelectedTarget.Peek())
								if len(list) == 0 {
									ui.Text("暂无远端 Agent 实例。请先填写上方 OpsDock 地址与 Token 并点击「保存并连接」。").Style(stMuted)
									return
								}
								ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
									for _, item := range list {
										srv := item
										targetStr := fmt.Sprintf("%v", srv.TargetKey())
										isSel := sel == targetStr
										rowAttrs := []s.Attr{
											stToolRow,
											s.Align(s.Center),
											s.Justify(s.SpaceBetween),
											s.Wrap(true),
										}
										if isSel {
											rowAttrs = append(rowAttrs, s.BorderColor(s.Palette.Accent), s.Background(s.Palette.Selection))
										}
										btnLabel := "选择调试"
										if isSel {
											btnLabel = "当前目标"
										}
										ui.Row().
											Style(rowAttrs...).
											Children(func() {
												ui.Column().Style(s.Grow(1), s.Gap(3)).Children(func() {
													ui.Row().Style(s.Align(s.Center), s.Gap(6), s.Wrap(true)).Children(func() {
														if srv.Online {
															ui.Badge("● 在线").Style(stBadgeSuccess)
														} else {
															ui.Badge("○ 离线").Style(stSoftMuted)
														}
														ui.Text(srv.Name).Style(s.FontSize(13), s.FontWeight(s.Semibold))
														if srv.Group != "" {
															ui.Badge(srv.Group).Style(stSoftInfo)
														}
														if srv.LatencyMs > 0 {
															ui.Badge(fmt.Sprintf("%.0fms", srv.LatencyMs)).Style(stSoftMuted)
														}
													})
													var metaParts []string
													if srv.ID > 0 {
														metaParts = append(metaParts, fmt.Sprintf("ID:%d", srv.ID))
													}
													if srv.PublicIP != "" {
														metaParts = append(metaParts, srv.PublicIP)
													}
													if srv.OS != "" || srv.Arch != "" {
														metaParts = append(metaParts, strings.TrimSpace(srv.OS+" "+srv.Arch))
													}
													if srv.AgentVersion != "" {
														metaParts = append(metaParts, "Agent "+srv.AgentVersion)
													}
													if len(metaParts) > 0 {
														ui.Text(strings.Join(metaParts, "  ·  ")).Style(stMuted)
													}
												})
												ui.Button(btnLabel).
													Style(stRowBtn).
													OnClick(func() {
														a.opsSelectedTarget.Set(targetStr)
													})
											})
									}
								})
							})
						})

						// Remote Command Debugger Card
						ui.Column().Style(stCard, s.Gap(10)).Children(func() {
							ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(8)).Children(func() {
								ui.Text("远端命令交互调试（exec_command）").Style(stSectionH)
								ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
									ui.Text("目标实例:").Style(stMuted)
									ui.TextInput(a.opsSelectedTarget).
										Placeholder("服务器 ID / AgentID / 名称").
										Label("目标实例标识").
										Style(s.Width(170))
								})
							})

							// Quick diagnostic command pills
							ui.Row().Style(s.Width(s.Fill), s.Gap(6), s.Wrap(true)).Children(func() {
								for _, item := range quickCmds {
									qc := item
									ui.Button(qc.Label).
										Tooltip(qc.Cmd).
										Style(stPillBtn).
										OnClick(func() { a.opsCmdInput.Set(qc.Cmd) })
								}
							})

							ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Align(s.Center)).Children(func() {
								ui.TextInput(a.opsCmdInput).
									Placeholder("输入在远端 Agent 上执行的诊断命令，例如 uname -a && uptime").
									Label("远端调试命令").
									Style(s.Grow(1))
								ui.PrimaryButton(func() string {
									if a.opsCmdRunning.Get() {
										return "执行中…"
									}
									return "执行命令"
								}).
									Disabled(func() bool { return a.opsCmdRunning.Get() || !a.opsConnected.Get() }).
									Style(s.Padding(6, 14), s.Radius(7)).
									OnClick(a.ExecOpsCommand)
								ui.Button("复制输出").
									Style(stRowBtn).
									Disabled(func() bool { return a.opsCmdOutput.Get() == "" }).
									OnClick(func() { a.copyTextToClipboard(a.opsCmdOutput.Peek()) })
								ui.Button("清空").
									Style(stGhostBtn).
									OnClick(func() {
										a.opsCmdOutput.Set("")
										a.opsCmdMeta.Set("")
									})
							})

							ui.Show(func() bool { return a.opsCmdMeta.Get() != "" }, func() {
								ui.Text(a.opsCmdMeta).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.Accent))
							})

							ui.Box().Style(
								s.Width(s.Fill),
								s.MinHeight(140),
								s.Padding(12, 14),
								s.Radius(12),
								s.Background(s.LightDark(s.Hex("#F8FAFC"), s.Hex("#0F172A"))),
								s.BorderWidth(1),
								s.BorderColor(s.Palette.Border),
							).Children(func() {
								ui.Text(func() string {
									if out := a.opsCmdOutput.Get(); out != "" {
										return out
									}
									return "命令输出将在此显示（stdout / stderr / 退出码 / 耗时）。"
								}).Style(s.FontSize(12), s.TextColor(s.Palette.Text))
							})

							// Recent command history
							ui.Show(func() bool { return len(a.opsCmdHistory.Get()) > 0 }, func() {
								ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
									ui.Text("最近执行记录").Style(stMuted)
									ui.DynamicOn(func() string {
										h := a.opsCmdHistory.Get()
										if len(h) == 0 {
											return "0"
										}
										return fmt.Sprintf("%d|%d|%s|%s", len(h), a.opsCmdHistSeq.Load(), h[0].Timestamp, h[0].Command)
									}, func(_ string) {
										hist := a.opsCmdHistory.Peek()
										ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
											for _, hItem := range hist {
												it := hItem
												ui.Row().Style(stToolRow, s.Padding(6, 10), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
													ui.Row().Style(s.Align(s.Center), s.Gap(6), s.Grow(1)).Children(func() {
														if it.OK {
															ui.Badge("OK").Style(stBadgeSuccess)
														} else {
															ui.Badge(fmt.Sprintf("ERR:%d", it.ExitCode)).Style(stSoftDanger)
														}
														ui.Text(fmt.Sprintf("[%s] %s · %s (%dms)", it.Timestamp, it.Target, it.Command, it.ElapsedMs)).
															Style(s.FontSize(12), s.NoWrap(true))
													})
													ui.Button("回看").Style(stGhostBtn).OnClick(func() {
														a.opsSelectedTarget.Set(it.Target)
														a.opsCmdInput.Set(it.Command)
														a.opsCmdOutput.Set(it.Output)
														a.opsCmdMeta.Set(fmt.Sprintf("历史回看 [%s] 目标 %s · 退出码 %d · %dms", it.Timestamp, it.Target, it.ExitCode, it.ElapsedMs))
													})
												})
											}
										})
									})
								})
							})
						})
					})
				})

				// Tab 1: Generic MCP Tool Interactive Debugger
				ui.Show(func() bool { return a.opsTab.Get() == 1 }, func() {
					ui.Column().Style(stCard, s.Gap(10)).Children(func() {
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(8)).Children(func() {
							ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
								ui.Text("MCP 工具目录与交互调用（tools/call）").Style(stSectionH)
								ui.Badge(func() string {
									return fmt.Sprintf("%d 个可用工具", len(a.opsTools.Get()))
								}).Style(stBadgeAccent)
							})
							ui.TextInput(a.opsToolSearch).
								Placeholder("搜索工具名或描述…").
								Label("搜索 MCP 工具").
								Style(s.Width(210))
						})

						// Category pills
						ui.Row().Style(s.Width(s.Fill), s.Gap(6), s.Wrap(true)).Children(func() {
							for _, cat := range categories {
								cKey := cat
								ui.Button(opsagent.ToolCategoryLabel(cKey)).
									Style(
										stPillBtn,
										s.When(func() bool { return a.opsToolCategory.Get() == cKey },
											s.Background(s.Palette.Accent),
											s.BorderColor(s.Palette.Accent),
											s.TextColor(s.Palette.AccentText),
											s.FontWeight(s.Semibold),
										),
									).
									OnClick(func() { a.opsToolCategory.Set(cKey) })
							}
						})

						// Tool selector list
						ui.DynamicOn(func() string {
							list := filteredTools.Get()
							sel := a.opsSelectedTool.Get()
							var b strings.Builder
							b.WriteString(sel)
							b.WriteByte('|')
							for _, t := range list {
								b.WriteString(t.Name)
								b.WriteByte(',')
							}
							return b.String()
						}, func(_ string) {
							list := filteredTools.Peek()
							sel := a.opsSelectedTool.Peek()
							if len(list) == 0 {
								ui.Text("暂无匹配的 MCP 工具。连接 OpsDock 或标准 Streamable HTTP MCP 服务后将自动列出全部工具。").Style(stMuted)
								return
							}
							ui.Row().Style(s.Width(s.Fill), s.Gap(6), s.Wrap(true)).Children(func() {
								for _, tItem := range list {
									tool := tItem
									isSel := tool.Name == sel
									btnAttrs := []s.Attr{stPillBtn}
									if isSel {
										btnAttrs = append(btnAttrs,
											s.Background(s.Palette.Accent),
											s.BorderColor(s.Palette.Accent),
											s.TextColor(s.Palette.AccentText),
											s.FontWeight(s.Semibold),
										)
									}
									ui.Button(tool.Name).
										Tooltip(tool.Description).
										Style(btnAttrs...).
										OnClick(func() { a.selectOpsTool(tool) })
								}
							})
						})

						// Selected tool details + JSON arguments editor
						ui.Column().Style(stCardInset, s.Gap(8)).Children(func() {
							ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(8)).Children(func() {
								ui.Column().Style(s.Grow(1), s.Gap(2)).Children(func() {
									ui.Text(func() string {
										name := a.opsSelectedTool.Get()
										if name == "" {
											return "未选择工具"
										}
										return "当前工具: " + name
									}).Style(s.FontSize(13), s.FontWeight(s.Semibold))
									ui.Text(func() string {
										name := a.opsSelectedTool.Get()
										for _, t := range a.opsTools.Get() {
											if t.Name == name && t.Description != "" {
												return t.Description
											}
										}
										return "选择上方工具后将自动生成 JSON 参数模板"
									}).Style(stMuted)
								})
								ui.Row().Style(s.Gap(6)).Children(func() {
									ui.Button("重置参数模板").
										Style(stRowBtn).
										OnClick(func() {
											name := a.opsSelectedTool.Peek()
											for _, t := range a.opsTools.Peek() {
												if t.Name == name {
													a.opsToolArgs.Set(opsagent.BuildDefaultArgsJSON(t.InputSchema))
													return
												}
											}
										})
									ui.PrimaryButton(func() string {
										if a.opsToolRunning.Get() {
											return "调用中…"
										}
										return "执行工具"
									}).
										Disabled(func() bool { return a.opsToolRunning.Get() || !a.opsConnected.Get() || a.opsSelectedTool.Get() == "" }).
										Style(s.Padding(5, 14), s.Radius(7)).
										OnClick(a.CallSelectedOpsTool)
									ui.Button("复制结果").
										Style(stRowBtn).
										Disabled(func() bool { return a.opsToolResult.Get() == "" }).
										OnClick(func() { a.copyTextToClipboard(a.opsToolResult.Peek()) })
								})
							})

							ui.Text("调用参数（JSON 对象）").Style(stMuted)
							ui.TextArea(a.opsToolArgs).
								Lines(4, 10).
								Label("MCP 工具参数 JSON").
								Style(s.Width(s.Fill), s.MinHeight(92))

							ui.Show(func() bool { return a.opsToolMeta.Get() != "" }, func() {
								ui.Text(a.opsToolMeta).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.Accent))
							})

							ui.Box().Style(
								s.Width(s.Fill),
								s.MinHeight(120),
								s.Padding(12, 14),
								s.Radius(12),
								s.Background(s.LightDark(s.Hex("#F8FAFC"), s.Hex("#0F172A"))),
								s.BorderWidth(1),
								s.BorderColor(s.Palette.Border),
							).Children(func() {
								ui.Text(func() string {
									if r := a.opsToolResult.Get(); r != "" {
										return r
									}
									return "工具调用结果将在此展示。"
								}).Style(s.FontSize(12), s.TextColor(s.Palette.Text))
							})
						})
					})
				})

				// Tab 2: Client MCP Config Templates & One-Click CLI Sync
				ui.Show(func() bool { return a.opsTab.Get() == 2 }, func() {
					ui.Column().Style(stCard, s.Gap(10)).Children(func() {
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(8)).Children(func() {
							ui.Column().Style(s.Grow(1), s.Gap(2)).Children(func() {
								ui.Text("客户端接入模板（参考 OpsDock MCP 配置中心）").Style(stSectionH)
								ui.Text("默认脱敏展示 Token；支持一键写入本机 Antigravity / Claude Code / Codex CLI（保留 mcore-cli-mesh 及其他已有 MCP）").Style(stMuted)
							})
							ui.Row().Style(s.Gap(6), s.Wrap(true)).Children(func() {
								ui.PrimaryButton("一键同步到本机 AI CLI").
									Style(s.Padding(5, 12), s.Radius(7), s.FontSize(12)).
									OnClick(a.SyncOpsMCPToCLIs)
								ui.Button("移除 CLI 同步").
									Style(stRowBtn).
									OnClick(a.RemoveOpsMCPFromCLIs)
							})
						})

						ui.Show(func() bool { return a.opsSyncStatus.Get() != "" }, func() {
							ui.Box().Style(stToolRow).Children(func() {
								ui.Text(a.opsSyncStatus).Style(s.FontSize(12), s.TextColor(s.Palette.Text))
							})
						})

						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(8)).Children(func() {
							ui.Row().Style(s.Gap(6), s.Wrap(true)).Children(func() {
								for _, item := range []struct {
									Key   string
									Label string
								}{
									{"antigravity", "Antigravity"},
									{"cursor", "Cursor"},
									{"claude", "Claude Code"},
									{"curl", "curl 验证命令"},
								} {
									k := item
									ui.Button(k.Label).
										Style(
											stPillBtn,
											s.When(func() bool { return a.opsSnippetClient.Get() == k.Key },
												s.Background(s.Palette.Accent),
												s.BorderColor(s.Palette.Accent),
												s.TextColor(s.Palette.AccentText),
												s.FontWeight(s.Semibold),
											),
										).
										OnClick(func() { a.opsSnippetClient.Set(k.Key) })
								}
							})
							ui.Row().Style(s.Gap(6)).Children(func() {
								ui.Button(func() string {
									if a.opsSnippetReveal.Get() {
										return "隐藏明文 Token"
									}
									return "显示明文 Token"
								}).
									Style(stRowBtn).
									OnClick(func() { a.opsSnippetReveal.Set(!a.opsSnippetReveal.Peek()) })
								ui.Button("复制配置").
									Style(stRowBtn).
									OnClick(func() {
										snippet := opsagent.BuildClientSnippet(
											a.opsSnippetClient.Peek(),
											a.opsPanelURL.Peek(),
											a.opsMCPToken.Peek(),
											true,
										)
										a.copyTextToClipboard(snippet)
									})
							})
						})

						ui.Box().Style(
							s.Width(s.Fill),
							s.Padding(12, 14),
							s.Radius(12),
							s.Background(s.LightDark(s.Hex("#F8FAFC"), s.Hex("#0F172A"))),
							s.BorderWidth(1),
							s.BorderColor(s.Palette.Border),
						).Children(func() {
							ui.Text(func() string {
								return opsagent.BuildClientSnippet(
									a.opsSnippetClient.Get(),
									a.opsPanelURL.Get(),
									a.opsMCPToken.Get(),
									a.opsSnippetReveal.Get(),
								)
							}).Style(s.FontSize(12), s.TextColor(s.Palette.Text))
						})
					})
				})
			})
		})
	})
}
