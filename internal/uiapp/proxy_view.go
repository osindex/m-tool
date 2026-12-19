package uiapp

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"mcore/internal/config"
	"mcore/internal/proxy"
)

func (a *App) appendProxyLog(line string) {
	a.proxyLogs.Update(func(cur []string) []string {
		next := append(append([]string(nil), cur...), line)
		if len(next) > 200 {
			next = next[len(next)-200:]
		}
		return next
	})
}

func (a *App) reloadProxyCatalog() {
	a.cfgMu.Lock()
	ws := a.cfg.WorkspaceDir
	extraDirs := append([]string(nil), a.cfg.ProxyDirs...)
	imported := append([]string(nil), a.cfg.ImportedFiles...)
	a.cfgMu.Unlock()

	cat := proxy.LoadCatalog(a.HomeDir, ws, extraDirs, imported)
	a.proxyCatalog.Set(cat)

	// Keep current source filter valid.
	if sf := a.proxySourceFilter.Peek(); sf != "" {
		found := false
		for _, src := range cat.Sources {
			if src.Path == sf {
				found = true
				break
			}
		}
		if !found {
			a.proxySourceFilter.Set("")
		}
	}

	// Ensure a valid default selection if nodes exist.
	sel := a.selectedNodeID.Peek()
	foundSel := false
	for _, e := range cat.Entries {
		if e.ID == sel {
			foundSel = true
			break
		}
	}
	if !foundSel {
		if len(cat.Entries) > 0 {
			a.selectedNodeID.Set(cat.Entries[0].ID)
		} else {
			a.selectedNodeID.Set("")
		}
	}
	a.syncFailoverStateLocked()
}

func (a *App) selectedEntry() (proxy.Entry, bool) {
	id := a.selectedNodeID.Get()
	cat := a.proxyCatalog.Get()
	for _, e := range cat.Entries {
		if e.ID == id {
			return e, true
		}
	}
	return proxy.Entry{}, false
}

func (a *App) peekSelectedEntry() (proxy.Entry, bool) {
	id := a.selectedNodeID.Peek()
	cat := a.proxyCatalog.Peek()
	for _, e := range cat.Entries {
		if e.ID == id {
			return e, true
		}
	}
	return proxy.Entry{}, false
}

func (a *App) startSelectedProxy() {
	ent, ok := a.peekSelectedEntry()
	if !ok {
		a.toast("请先选择一个代理节点或拖入节点文件")
		return
	}
	a.startProxyEntry(ent)
}

func (a *App) startProxyEntry(ent proxy.Entry) {
	a.startProxyEntryInternal(ent, false, "")
}

// StartProxyEntry starts or switches the proxy engine to the specified entry.
func (a *App) StartProxyEntry(ent proxy.Entry) {
	a.startProxyEntry(ent)
}

// ProxyEntries returns a snapshot of the currently loaded proxy catalog entries.
func (a *App) ProxyEntries() []proxy.Entry {
	return append([]proxy.Entry(nil), a.proxyCatalog.Peek().Entries...)
}

func (a *App) startProxyEntryInternal(ent proxy.Entry, isFailover bool, failoverReason string) {
	if !isFailover && !a.proxyBusyFlag.CompareAndSwap(false, true) {
		return
	}
	if isFailover {
		a.proxyBusyFlag.Store(true)
	}
	a.failoverMu.Lock()
	a.userStoppedProxy = false
	a.failoverFails = 0
	a.failoverMu.Unlock()

	a.selectedNodeID.Set(ent.ID)
	a.proxyBusy.Set(true)

	a.cfgMu.Lock()
	socksAddr := strings.TrimSpace(a.setSOCKSListen.Peek())
	if socksAddr == "" {
		socksAddr = a.cfg.SOCKSListen
	}
	httpAddr := strings.TrimSpace(a.setHTTPListen.Peek())
	if httpAddr == "" {
		httpAddr = a.cfg.HTTPListen
	}
	pacAddr := strings.TrimSpace(a.setPACListen.Peek())
	if pacAddr == "" {
		pacAddr = a.cfg.PACListen
	}
	opts := proxy.StartOptions{
		Mode:        proxy.Mode(a.proxyMode.Peek()),
		SOCKSListen: socksAddr,
		HTTPListen:  httpAddr,
		PACListen:   pacAddr,
		RemoteDNS:   a.cfg.RemoteDNS,
		Rules: proxy.RoutingRules{
			DirectDomains: append([]string(nil), a.cfg.ProxyDirectDomains...),
			ProxyDomains:  append([]string(nil), a.cfg.ProxyForceDomains...),
		},
	}
	a.cfgMu.Unlock()

	go func() {
		err := a.proxyMgr.Start(ent, opts)
		snap := a.proxyMgr.Snapshot()
		if isFailover {
			a.failoverMu.Lock()
			a.failoverInFlight = false
			a.failoverMu.Unlock()
		}
		a.post(func() {
			a.proxyBusyFlag.Store(false)
			a.proxyBusy.Set(false)
			if err != nil {
				if !isFailover {
					entCopy := ent
					if a.triggerFailoverToBackup(&entCopy, time.Time{}, "启动失败: "+err.Error()) {
						return
					}
				}
				a.toast("启动代理失败: " + err.Error())
				return
			}
			a.proxyFailoverActive.Set(isFailover)
			if !isFailover {
				a.proxyHealthStatus.Set("")
				a.proxyFailoverPrimaryID.Set("")
				a.proxyFailoverPrimaryName.Set("")
			} else {
				a.proxyHealthStatus.Set("备用代理接管中")
			}
			a.recordConnectedProxy(ent, opts.Mode)
			if isFailover {
				if failoverReason != "" {
					a.toast(fmt.Sprintf("⚡ %s，已切换至备用代理: %s", failoverReason, ent.Node.Name))
				} else {
					a.toast("⚡ 已切换至备用代理: " + ent.Node.Name)
				}
				return
			}
			if snap.PortNotice != "" {
				a.toast("代理已启动（" + snap.PortNotice + "）")
				return
			}
			a.toast("代理已启动: " + ent.Node.Name)
		})
	}()
}

func (a *App) recordConnectedProxy(ent proxy.Entry, mode proxy.Mode) {
	item := config.RecentNode{
		ID:         ent.ID,
		Name:       ent.Node.Name,
		SourceName: ent.SourceName,
		Mode:       string(mode),
		UsedAt:     time.Now().Format("01-02 15:04"),
	}
	a.cfgMu.Lock()
	a.cfg.LastNodeID = ent.ID
	a.cfg.LastConnected = true
	a.cfg.ProxyMode = string(mode)
	next := []config.RecentNode{item}
	for _, r := range a.cfg.RecentNodes {
		if r.ID == item.ID {
			continue
		}
		next = append(next, r)
		if len(next) >= 8 {
			break
		}
	}
	a.cfg.RecentNodes = next
	_ = config.Save(a.HomeDir, a.cfg)
	a.cfgMu.Unlock()

	a.proxyRecentNodes.Set(append([]config.RecentNode(nil), next...))
	a.RefreshTray()
}

func (a *App) clearRecentProxyNodes() {
	a.cfgMu.Lock()
	a.cfg.RecentNodes = nil
	_ = config.Save(a.HomeDir, a.cfg)
	a.cfgMu.Unlock()
	a.proxyRecentNodes.Set(nil)
	a.RefreshTray()
	a.toast("已清空最近连接记录")
}

func (a *App) findEntryByID(id string) (proxy.Entry, bool) {
	if id == "" {
		return proxy.Entry{}, false
	}
	for _, e := range a.proxyCatalog.Peek().Entries {
		if e.ID == id {
			return e, true
		}
	}
	return proxy.Entry{}, false
}

// ReconnectLastProxy automatically restores the last connected VPN/proxy node on app startup
// when AutoReconnect is enabled and the proxy was running before last exit.
func (a *App) ReconnectLastProxy() bool {
	a.cfgMu.Lock()
	auto := config.BoolOr(a.cfg.AutoReconnect, true)
	wasConn := a.cfg.LastConnected
	lastID := a.cfg.LastNodeID
	recents := append([]config.RecentNode(nil), a.cfg.RecentNodes...)
	a.cfgMu.Unlock()
	if !auto || !wasConn {
		return false
	}
	if ent, ok := a.findEntryByID(lastID); ok {
		a.startProxyEntry(ent)
		return true
	}
	for _, r := range recents {
		if ent, ok := a.findEntryByID(r.ID); ok {
			a.startProxyEntry(ent)
			return true
		}
	}
	return false
}

func (a *App) connectRecentNode(r config.RecentNode) {
	ent, ok := a.findEntryByID(r.ID)
	if !ok {
		a.toast("节点 " + r.Name + " 已不在当前列表中（源文件可能被移走）")
		return
	}
	// Preserve user's currently selected ProxyMode instead of reverting to an older mode from history.
	a.startProxyEntry(ent)
}

// SwitchProxyMode updates the active proxy routing mode (PAC / Global / Local).
// When the proxy is already running, it hot-switches OS system proxy settings in-place without restarting the core!
func (a *App) SwitchProxyMode(mode string) {
	m := proxy.Mode(strings.TrimSpace(mode))
	switch m {
	case proxy.ModePAC, proxy.ModeGlobal, proxy.ModeLocal:
	default:
		m = proxy.ModePAC
	}

	snap := a.proxySnap.Peek()
	if snap.Connecting {
		return
	}
	if !snap.Running {
		if !a.proxyBusyFlag.CompareAndSwap(false, true) {
			return
		}
		defer a.proxyBusyFlag.Store(false)
		a.proxyMode.Set(string(m))
		a.cfgMu.Lock()
		a.cfg.ProxyMode = string(m)
		_ = config.Save(a.HomeDir, a.cfg)
		a.cfgMu.Unlock()
		a.RefreshTray()
		a.toast("已切换代理模式为: " + proxy.ModeLabel(m) + "（开启代理后生效）")
		return
	}
	if snap.Mode == m && a.proxyMode.Peek() == string(m) {
		a.toast("当前已是: " + proxy.ModeLabel(m))
		return
	}
	// Acquire busy gate BEFORE mutating/persisting mode so concurrent tray/UI clicks never desync config vs live OS state!
	if !a.proxyBusyFlag.CompareAndSwap(false, true) {
		return
	}
	prevMode := snap.Mode
	a.proxyBusy.Set(true)
	a.cfgMu.Lock()
	pacListen := strings.TrimSpace(a.setPACListen.Peek())
	if pacListen == "" {
		pacListen = a.cfg.PACListen
	}
	a.cfgMu.Unlock()

	go func() {
		err := a.proxyMgr.SwitchMode(m, pacListen)
		a.post(func() {
			defer func() {
				a.proxyBusy.Set(false)
				a.proxyBusyFlag.Store(false)
			}()
			if err != nil {
				a.proxyMode.Set(string(prevMode))
				a.RefreshTray()
				a.toast("切换代理模式失败: " + err.Error())
				return
			}
			a.proxyMode.Set(string(m))
			a.cfgMu.Lock()
			a.cfg.ProxyMode = string(m)
			_ = config.Save(a.HomeDir, a.cfg)
			a.cfgMu.Unlock()
			a.RefreshTray()
			a.toast("已热切换为: " + proxy.ModeLabel(m))
		})
	}()
}

// CycleProxyMode cycles PAC 智能分流 -> 全局系统代理 -> 仅本地端口 -> PAC 智能分流.
func (a *App) CycleProxyMode() {
	cur := proxy.Mode(a.proxyMode.Peek())
	if snap := a.proxySnap.Peek(); snap.Running {
		cur = snap.Mode
	}
	switch cur {
	case proxy.ModePAC:
		a.SwitchProxyMode(string(proxy.ModeGlobal))
	case proxy.ModeGlobal:
		a.SwitchProxyMode(string(proxy.ModeLocal))
	default:
		a.SwitchProxyMode(string(proxy.ModePAC))
	}
}

func (a *App) currentProxyRules() proxy.RoutingRules {
	a.cfgMu.Lock()
	rules := proxy.RoutingRules{
		DirectDomains: append([]string(nil), a.cfg.ProxyDirectDomains...),
		ProxyDomains:  append([]string(nil), a.cfg.ProxyForceDomains...),
	}
	a.cfgMu.Unlock()
	return rules.Normalize()
}

// applyProxyRules saves user-configured direct/proxy domain rules and hot-applies them
// across PAC (?v=N reload), Global system proxy bypass list, and terminal NO_PROXY without restarting the core.
func (a *App) applyProxyRules() {
	a.saveProxyRulesInternal(a.proxyDirectInput.Peek(), a.proxyForceInput.Peek())
}

func (a *App) clearProxyRules() {
	a.saveProxyRulesInternal("", "")
}

func (a *App) saveProxyRulesInternal(directRaw, forceRaw string) {
	if !a.proxyBusyFlag.CompareAndSwap(false, true) {
		return
	}
	direct := proxy.ParseDomainRules(directRaw)
	force := proxy.ParseDomainRules(forceRaw)
	rules := proxy.RoutingRules{
		DirectDomains: direct,
		ProxyDomains:  force,
	}

	a.cfgMu.Lock()
	nextCfg := a.cfg
	nextCfg.ProxyDirectDomains = append([]string(nil), direct...)
	nextCfg.ProxyForceDomains = append([]string(nil), force...)
	saveErr := config.Save(a.HomeDir, nextCfg)
	if saveErr == nil {
		a.cfg = nextCfg
	}
	a.cfgMu.Unlock()

	if saveErr != nil {
		a.proxyBusyFlag.Store(false)
		a.toast("保存分流规则失败: " + saveErr.Error())
		return
	}

	a.proxyDirectInput.Set(proxy.FormatDomainRules(direct))
	a.proxyForceInput.Set(proxy.FormatDomainRules(force))
	a.proxyRuleCount.Set(len(direct) + len(force))

	snap := a.proxySnap.Peek()
	if !snap.Running {
		a.proxyMgr.SetRules(rules)
		a.proxyBusyFlag.Store(false)
		a.toast(fmt.Sprintf("已保存分流规则（直连 %d / 强制代理 %d），开启代理后生效", len(direct), len(force)))
		return
	}
	a.proxyBusy.Set(true)
	go func() {
		err := a.proxyMgr.UpdateRules(rules)
		a.post(func() {
			defer func() {
				a.proxyBusy.Set(false)
				a.proxyBusyFlag.Store(false)
			}()
			if err != nil {
				a.toast("分流规则已保存，但热更新系统代理失败: " + err.Error())
				return
			}
			a.toast(fmt.Sprintf("分流规则已热生效（直连 %d / 强制代理 %d，无需重启内核）", len(direct), len(force)))
		})
	}()
}

func (a *App) applyProxyPorts() {
	socks := strings.TrimSpace(a.setSOCKSListen.Peek())
	httpAddr := strings.TrimSpace(a.setHTTPListen.Peek())
	pac := strings.TrimSpace(a.setPACListen.Peek())
	if socks == "" || httpAddr == "" || pac == "" {
		a.toast("SOCKS5 / HTTP / PAC 监听地址不能为空")
		return
	}
	a.cfgMu.Lock()
	a.cfg.SOCKSListen = socks
	a.cfg.HTTPListen = httpAddr
	a.cfg.PACListen = pac
	_ = config.Save(a.HomeDir, a.cfg)
	a.cfgMu.Unlock()

	snap := a.proxySnap.Peek()
	if snap.Running && snap.ActiveEntry != nil {
		a.toast("端口已更新，正在热重启代理…")
		a.startProxyEntry(*snap.ActiveEntry)
		return
	}
	a.toast("监听端口已保存，下次启动生效")
}

func (a *App) pickFreeProxyPorts() {
	socks, httpAddr, pac, err := proxy.PickFreePorts(
		a.setSOCKSListen.Peek(),
		a.setHTTPListen.Peek(),
		a.setPACListen.Peek(),
	)
	if err != nil {
		a.toast("自动分配空闲端口失败: " + err.Error())
		return
	}
	a.setSOCKSListen.Set(socks)
	a.setHTTPListen.Set(httpAddr)
	a.setPACListen.Set(pac)
	a.applyProxyPorts()
}

func (a *App) stopProxy() {
	if !a.proxyBusyFlag.CompareAndSwap(false, true) {
		return
	}
	a.failoverMu.Lock()
	a.userStoppedProxy = true
	a.failoverFails = 0
	a.failoverInFlight = false
	a.failoverMu.Unlock()
	a.proxyFailoverActive.Set(false)
	a.proxyHealthStatus.Set("")

	// Explicit user disconnect: clear LastConnected so next launch stays in Direct mode.
	a.cfgMu.Lock()
	a.cfg.LastConnected = false
	_ = config.Save(a.HomeDir, a.cfg)
	a.cfgMu.Unlock()

	a.proxyBusy.Set(true)
	go func() {
		err := a.proxyMgr.Stop()
		a.post(func() {
			a.proxyBusyFlag.Store(false)
			a.proxyBusy.Set(false)
			if err != nil {
				a.toast("恢复系统代理警告: " + err.Error())
				return
			}
			a.toast("代理已断开")
		})
	}()
}

func (a *App) restoreSystemProxy() {
	go func() {
		err := a.proxyMgr.RestoreSystemProxy()
		a.post(func() {
			if err != nil {
				a.toast("恢复失败: " + err.Error())
				return
			}
			a.toast("已恢复系统代理")
		})
	}()
}

func (a *App) pickProxyFiles() {
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:   a.Window,
			Title:    "选择代理文件（vless:// / ss:// / socks5:// / http:// / JSON / YAML 或插件格式）",
			Multiple: true,
		})
		if err != nil || len(paths) == 0 {
			return
		}
		a.post(func() {
			a.HandleDroppedProxyFiles(paths)
		})
	}()
}

func (a *App) pickProxyFolder() {
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:    a.Window,
			Title:     "添加代理节点目录",
			Directory: true,
		})
		if err != nil || len(paths) == 0 {
			return
		}
		dir := paths[0]
		a.post(func() {
			a.cfgMu.Lock()
			if !slices.Contains(a.cfg.ProxyDirs, dir) {
				a.cfg.ProxyDirs = append(a.cfg.ProxyDirs, dir)
				_ = config.Save(a.HomeDir, a.cfg)
			}
			dirsCopy := append([]string(nil), a.cfg.ProxyDirs...)
			a.cfgMu.Unlock()
			a.setProxyDirs.Set(dirsCopy)
			a.reloadProxyCatalog()
			a.toast("已添加节点目录: " + filepath.Base(dir))
		})
	}()
}

func (a *App) setNodeProbeResult(id string, res ProbeResult) {
	a.proxyLatencies.Update(func(cur map[string]ProbeResult) map[string]ProbeResult {
		next := make(map[string]ProbeResult, len(cur)+1)
		for k, v := range cur {
			next[k] = v
		}
		next[id] = res
		return next
	})
}

func (a *App) openPluginsDir() {
	dir := proxy.PrimaryPluginsDir(a.HomeDir)
	_ = os.MkdirAll(dir, 0o755)
	_ = mygo.Shell.OpenPath(dir)
}

func (a *App) probeEntry(ent proxy.Entry) {
	a.setNodeProbeResult(ent.ID, ProbeResult{Testing: true})
	go func() {
		dur, status, err := proxy.ProbeLatency(context.Background(), a.HomeDir, ent, "")
		a.post(func() {
			if err != nil {
				a.setNodeProbeResult(ent.ID, ProbeResult{OK: false, ErrText: "超时/不可达"})
				a.appendProxyLog(fmt.Sprintf("测速失败 [%s]: %v", ent.Node.Name, err))
				return
			}
			ms := dur.Milliseconds()
			a.setNodeProbeResult(ent.ID, ProbeResult{OK: true, Millis: ms})
			a.appendProxyLog(fmt.Sprintf("测速成功 [%s]: %dms (HTTP %d)", ent.Node.Name, ms, status))
		})
	}()
}

func (a *App) probeBatchVisible(entries []proxy.Entry) {
	if len(entries) == 0 {
		a.toast("当前列表没有可测速节点")
		return
	}
	limit := min(len(entries), 10)
	targets := append([]proxy.Entry(nil), entries[:limit]...)
	for _, ent := range targets {
		a.setNodeProbeResult(ent.ID, ProbeResult{Testing: true})
	}
	a.toast(fmt.Sprintf("正在测速前 %d 个节点…", len(targets)))
	go func() {
		var wg sync.WaitGroup
		sem := make(chan struct{}, 4)
		for _, item := range targets {
			ent := item
			wg.Add(1)
			go func() {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				dur, _, err := proxy.ProbeLatency(context.Background(), a.HomeDir, ent, "")
				a.post(func() {
					if err != nil {
						a.setNodeProbeResult(ent.ID, ProbeResult{OK: false, ErrText: "超时"})
					} else {
						a.setNodeProbeResult(ent.ID, ProbeResult{OK: true, Millis: dur.Milliseconds()})
					}
				})
			}()
		}
		wg.Wait()
	}()
}

func (a *App) copyProxyEnvSnippet() {
	snap := a.proxySnap.Peek()
	httpAddr := snap.HTTPAddr
	socksAddr := snap.SOCKSAddr
	if httpAddr == "" {
		a.cfgMu.Lock()
		httpAddr = a.cfg.HTTPListen
		socksAddr = a.cfg.SOCKSListen
		a.cfgMu.Unlock()
	}
	noProxy := proxy.BuildNOProxy(a.currentProxyRules().DirectDomains)
	var snippet string
	if runtime.GOOS == "windows" {
		snippet = fmt.Sprintf("$env:HTTP_PROXY=\"http://%s\"; $env:HTTPS_PROXY=\"http://%s\"; $env:ALL_PROXY=\"socks5h://%s\"; $env:NO_PROXY=\"%s\"", httpAddr, httpAddr, socksAddr, noProxy)
	} else {
		snippet = fmt.Sprintf("export HTTP_PROXY=http://%s HTTPS_PROXY=http://%s ALL_PROXY=socks5h://%s NO_PROXY=%q", httpAddr, httpAddr, socksAddr, noProxy)
	}
	a.copyTextToClipboard(snippet)
}

func (a *App) proxyView() {
	filteredNodes := ui.NewMemoFunc(func() []proxy.Entry {
		cat := a.proxyCatalog.Get()
		srcFilter := a.proxySourceFilter.Get()
		query := strings.ToLower(strings.TrimSpace(a.proxySearch.Get()))
		out := make([]proxy.Entry, 0, len(cat.Entries))
		for _, e := range cat.Entries {
			if srcFilter != "" && e.SourcePath != srcFilter {
				continue
			}
			if query != "" {
				hay := strings.ToLower(e.Node.Name + " " + e.SourceName + " " + e.Node.ISP + " " + e.Node.Addr() + " " + e.Node.Method)
				if !strings.Contains(hay, query) {
					continue
				}
			}
			out = append(out, e)
		}
		return out
	}, nil)

	modeItems := []struct {
		Key   string
		Label string
		Tip   string
	}{
		{string(proxy.ModePAC), "PAC 分流", "国内域名直连，海外走代理（自动设置系统 PAC）"},
		{string(proxy.ModeGlobal), "全局代理", "系统 HTTP 代理全局走当前节点"},
		{string(proxy.ModeLocal), "仅本地端口", "仅开放本机 SOCKS5 / HTTP，不修改系统代理"},
	}

	ui.Column().
		Style(stPane).
		OnFileDragOver(func(over bool) { a.proxyDragOver.Set(over) }).
		OnFileDrop(a.HandleDroppedProxyFiles).
		Children(func() {
			a.topBar("代理工作台", func() {
				ui.Button("+ 导入文件").
					Tooltip("导入标准 vless:// / ss:// / socks5:// / http:// 列表、JSON、YAML 或插件支持格式（也可直接拖入窗口）").
					Style(s.Padding(4, 10), s.Radius(7), s.FontSize(12)).
					OnClick(a.pickProxyFiles)
				ui.Button("+ 添加目录").
					Style(stGhostBtn).
					OnClick(a.pickProxyFolder)
				ui.Button(func() string {
					n := len(a.proxyCatalog.Get().Plugins)
					if n > 0 {
						return fmt.Sprintf("插件 (%d)", n)
					}
					return "插件目录"
				}).
					Tooltip("打开外部协议插件目录（plugins/*/plugin.json），放入自定义协议插件后点击刷新生效").
					Style(stGhostBtn).
					OnClick(a.openPluginsDir)
				ui.Button(func() string {
					if a.proxyShowPorts.Get() {
						return "收起端口设置"
					}
					return "动态改端口"
				}).
					Tooltip("修改 SOCKS5 / HTTP / PAC 监听 IP 与端口，端口被占用时也会自动切换空闲端口").
					Style(stGhostBtn).
					OnClick(func() {
						a.proxyShowPorts.Set(!a.proxyShowPorts.Peek())
					})
				ui.Button(func() string {
					if a.proxyShowRules.Get() {
						return "收起分流规则"
					}
					if n := a.proxyRuleCount.Get(); n > 0 {
						return fmt.Sprintf("分流规则 (%d)", n)
					}
					return "分流规则"
				}).
					Tooltip("配置自定义直连域名（如 example.com）和强制走代理域名；PAC/全局代理立即热生效，内置终端新开标签自动生效").
					Style(stGhostBtn).
					OnClick(func() {
						a.proxyShowRules.Set(!a.proxyShowRules.Peek())
					})
				ui.Button("刷新").
					Style(stGhostBtn).
					OnClick(func() {
						a.reloadProxyCatalog()
						a.toast("已刷新代理节点列表")
					})
				ui.Button("恢复系统代理").
					Style(stGhostBtn).
					OnClick(a.restoreSystemProxy)
			})

			ui.Column().Style(s.Width(s.Fill), s.Grow(1), s.Padding(14, 18), s.Gap(10)).Children(func() {
				// Drag-and-drop highlight overlay.
				ui.Show(a.proxyDragOver, func() {
					ui.Box().Style(stDropOverlay).Children(func() {
						ui.Text(func() string {
							if a.proxyAutoStart.Get() {
								return "松开鼠标导入代理文件（vless:// / ss:// / socks5:// / http:// / JSON / YAML / 插件格式）并立即启动代理"
							}
							return "松开鼠标导入代理文件（vless:// / ss:// / socks5:// / http:// / JSON / YAML / 插件格式）"
						}).Style(s.FontSize(13), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Accent))
					})
				})

				// Card 1: Prominent Direct vs Proxy Status Banner + Live Mode Switcher.
				ui.Column().Style(s.Dynamic(func() s.Attr {
					snap := a.proxySnap.Get()
					if snap.Running {
						return stSuccessBanner
					}
					if snap.Connecting {
						return stWarningBanner
					}
					return stDirectBanner
				}), s.Gap(10), s.Padding(14, 16)).Children(func() {
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(12), s.Wrap(true)).Children(func() {
						ui.Column().Style(s.Grow(1), s.Gap(4)).Children(func() {
							ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
								ui.Badge(func() string {
									snap := a.proxySnap.Get()
									if snap.Connecting {
										return "◐ 正在连接"
									}
									if snap.Running {
										return "● 代理模式已开启"
									}
									return "○ 当前：直连环境"
								}).Style(s.Dynamic(func() s.Attr {
									snap := a.proxySnap.Get()
									if snap.Running {
										return stBadgeSuccess
									}
									if snap.Connecting {
										return stBadgeWarning
									}
									return s.Of(s.Background(s.Palette.Selection), s.TextColor(s.Palette.Text))
								}))
								ui.Text(func() string {
									snap := a.proxySnap.Get()
									if snap.Running && snap.ActiveEntry != nil {
										return snap.ActiveEntry.Node.Name + "  ·  " + proxy.ModeLabel(snap.Mode)
									}
									if snap.Connecting {
										return snap.State
									}
									if ent, ok := a.selectedEntry(); ok {
										return "已选待连节点: " + ent.Node.Name + " (" + ent.SourceName + ")"
									}
									return "所有流量直连网络，请选择下方节点或拖入代理文件（vless:// / ss:// / socks5:// / http:// / JSON / YAML）"
								}).Style(stSectionH, s.NoWrap(true))
							})

							ui.Text(func() string {
								snap := a.proxySnap.Get()
								ruleCnt := a.proxyRuleCount.Get()
								if snap.Running {
									info := fmt.Sprintf("SOCKS5: %s  ·  HTTP: %s  ·  系统路由: %s", snap.SOCKSAddr, snap.HTTPAddr, proxy.ModeLabel(snap.Mode))
									if snap.PACURL != "" && snap.Mode == proxy.ModePAC {
										info += "（PAC 已生效）"
									}
									if ruleCnt > 0 {
										info += fmt.Sprintf("  ·  自定义规则 %d 条", ruleCnt)
									}
									if snap.BackupProxyLabel != "" {
										info += "  ·  已备份原系统代理: " + snap.BackupProxyLabel
									}
									return info
								}
								if ent, ok := a.selectedEntry(); ok {
									base := "当前直连未代理  ·  目标节点: " + ent.DisplaySubtitle()
									if ruleCnt > 0 {
										base += fmt.Sprintf("  ·  已配分流规则 %d 条", ruleCnt)
									}
									return base
								}
								return "内置标准协议（VLESS / Shadowsocks / SOCKS5 / HTTP / Clash YAML），自定义协议可放入 plugins/ 目录扩展"
							}).Style(stMuted)
						})

						ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
							ui.Button("复制代理变量").
								Style(s.Padding(5, 10), s.Radius(7), s.FontSize(12), s.TextColor(s.Palette.Text)).
								OnClick(a.copyProxyEnvSnippet)

							ui.Button("测速当前").
								Style(s.Padding(5, 10), s.Radius(7), s.FontSize(12), s.TextColor(s.Palette.Text)).
								Disabled(func() bool {
									_, ok := a.selectedEntry()
									return !ok
								}).
								OnClick(func() {
									if ent, ok := a.peekSelectedEntry(); ok {
										a.probeEntry(ent)
									}
								})

							ui.Show(func() bool { return a.proxySnap.Get().Running || a.proxySnap.Get().Connecting },
								func() {
									ui.PrimaryButton("切换到所选").
										Style(s.Padding(6, 14), s.Radius(8)).
										Disabled(func() bool {
											if a.proxyBusy.Get() {
												return true
											}
											ent, ok := a.selectedEntry()
											if !ok {
												return true
											}
											snap := a.proxySnap.Get()
											return snap.ActiveEntry != nil && snap.ActiveEntry.ID == ent.ID && string(snap.Mode) == a.proxyMode.Get()
										}).
										OnClick(a.startSelectedProxy)
									ui.Button("切回直连").
										Style(s.Padding(6, 14), s.Radius(8), s.BorderColor(s.Palette.Danger), s.TextColor(s.Palette.Danger)).
										Disabled(a.proxyBusy).
										OnClick(a.stopProxy)
								},
								func() {
									ui.PrimaryButton("开启代理").
										Style(s.Padding(6, 18), s.Radius(8)).
										Disabled(func() bool {
											if a.proxyBusy.Get() {
												return true
											}
											_, ok := a.selectedEntry()
											return !ok
										}).
										OnClick(a.startSelectedProxy)
								},
							)
						})
					})

					// Error banner if startup or system proxy reported an issue.
					ui.Show(func() bool { return a.proxySnap.Get().LastError != "" }, func() {
						ui.Box().Style(stErrorBanner).Children(func() {
							ui.Text(func() string { return a.proxySnap.Get().LastError }).
								Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
						})
					})

					// Notice banner when occupied ports were automatically shifted to free ports.
					ui.Show(func() bool { return a.proxySnap.Get().PortNotice != "" }, func() {
						ui.Row().Style(stToolRow, s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
							ui.Text(func() string { return "端口自动避让: " + a.proxySnap.Get().PortNotice }).
								Style(s.FontSize(12), s.TextColor(s.Palette.Warning))
							ui.Button("调整端口").Style(stGhostBtn).OnClick(func() { a.proxyShowPorts.Set(true) })
						})
					})

					// Inline dynamic IP & port editor (apply live even while running).
					ui.Show(a.proxyShowPorts, func() {
						ui.Row().Style(stToolRow, s.Gap(8), s.Align(s.End), s.Wrap(true)).Children(func() {
							ui.Column().Style(s.Grow(1), s.MinWidth(140), s.Gap(3)).Children(func() {
								ui.Text("SOCKS5 IP:端口").Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
								ui.TextInput(a.setSOCKSListen).Placeholder("127.0.0.1:10808").Label("SOCKS5监听地址").Style(s.Width(s.Fill))
							})
							ui.Column().Style(s.Grow(1), s.MinWidth(140), s.Gap(3)).Children(func() {
								ui.Text("HTTP IP:端口").Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
								ui.TextInput(a.setHTTPListen).Placeholder("127.0.0.1:10809").Label("HTTP监听地址").Style(s.Width(s.Fill))
							})
							ui.Column().Style(s.Grow(1), s.MinWidth(140), s.Gap(3)).Children(func() {
								ui.Text("PAC IP:端口").Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
								ui.TextInput(a.setPACListen).Placeholder("127.0.0.1:10810").Label("PAC监听地址").Style(s.Width(s.Fill))
							})
							ui.Button("自动空闲端口").
								Tooltip("自动检测并填充 3 个空闲回环端口").
								Style(s.Padding(5, 10), s.Radius(7), s.FontSize(12)).
								Disabled(a.proxyBusy).
								OnClick(a.pickFreeProxyPorts)
							ui.PrimaryButton("应用端口").
								Tooltip("保存监听地址；代理运行中会自动热重启生效").
								Style(s.Padding(5, 12), s.Radius(7), s.FontSize(12)).
								Disabled(a.proxyBusy).
								OnClick(a.applyProxyPorts)
						})
					})

					// Inline custom routing rules editor (hot-applies across PAC, Global ProxyOverride & terminal NO_PROXY).
					ui.Show(a.proxyShowRules, func() {
						ui.Column().Style(stToolRow, s.Gap(8), s.Width(s.Fill)).Children(func() {
							ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(8)).Children(func() {
								ui.Text("自定义分流规则（PAC / 全局绕过实时生效；内置终端新开标签自动注入 NO_PROXY）").
									Style(s.FontSize(12), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
								ui.Text("支持域名、*.子域名、IP 或粘贴 URL，每行/逗号分隔").
									Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
							})
							ui.Row().Style(s.Width(s.Fill), s.Gap(10), s.Wrap(true)).Children(func() {
								ui.Column().Style(s.Grow(1), s.MinWidth(220), s.Gap(4)).Children(func() {
									ui.Text("自定义直连域名（DIRECT，自动匹配全部子域名）").
										Style(s.FontSize(11), s.FontWeight(s.Medium), s.TextColor(s.Palette.Success))
									ui.TextArea(a.proxyDirectInput).
										Placeholder("例如：\nexample.com\ninternal.corp\n203.0.113.10").
										Label("自定义直连域名").
										Style(s.Width(s.Fill), s.Height(84), s.FontSize(12))
								})
								ui.Column().Style(s.Grow(1), s.MinWidth(220), s.Gap(4)).Children(func() {
									ui.Text("自定义强制走代理域名（PROXY，覆盖内置国内直连）").
										Style(s.FontSize(11), s.FontWeight(s.Medium), s.TextColor(s.Palette.Accent))
									ui.TextArea(a.proxyForceInput).
										Placeholder("例如：\nip.cn\nexample.cn").
										Label("自定义强制代理域名").
										Style(s.Width(s.Fill), s.Height(84), s.FontSize(12))
								})
							})
							ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(8)).Children(func() {
								ui.Text("匹配顺序：本机/局域网 → 自定义直连 → 自定义强制代理 → 内置国内直连 → 其余走代理").
									Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
								ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
									ui.Button("清空规则").
										Style(stGhostBtn).
										Disabled(a.proxyBusy).
										OnClick(a.clearProxyRules)
									ui.PrimaryButton("保存并立即生效").
										Tooltip("写入 config.json；PAC 模式下自动递增 ?v=N 令浏览器立即刷新，全局模式下立即更新系统绕过列表").
										Style(s.Padding(5, 14), s.Radius(7), s.FontSize(12)).
										Disabled(a.proxyBusy).
										OnClick(a.applyProxyRules)
								})
							})
						})
					})

					// Explicit Direct vs Proxy Mode Switcher (clicking applies live when running!).
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8), s.Wrap(true)).Children(func() {
						ui.Row().Style(s.Gap(6), s.Align(s.Center), s.Wrap(true)).Children(func() {
							ui.Text("运行模式").Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.TextMuted))

							// Explicit Direct Mode pill
							ui.Button("○ 直连模式").
								Tooltip("断开代理并恢复系统代理，所有流量直连").
								Style(
									stPillBtn,
									s.When(func() bool { return !a.proxySnap.Get().Running && !a.proxySnap.Get().Connecting },
										s.Background(s.Palette.Selection),
										s.BorderColor(s.Palette.BorderStrong),
										s.FontWeight(s.Semibold),
									),
								).
								Disabled(a.proxyBusy).
								OnClick(func() {
									if a.proxySnap.Peek().Running || a.proxySnap.Peek().Connecting {
										a.stopProxy()
									} else {
										a.toast("当前已处于直连环境")
									}
								})

							for _, item := range modeItems {
								m := item
								ui.Button("● "+m.Label).
									Tooltip(m.Tip).
									Style(
										stPillBtn,
										s.When(func() bool {
											snap := a.proxySnap.Get()
											return snap.Running && string(snap.Mode) == m.Key
										},
											s.Background(s.Palette.Success),
											s.BorderColor(s.Palette.Success),
											s.TextColor(s.Palette.AccentText),
											s.FontWeight(s.Semibold),
										),
										s.When(func() bool {
											snap := a.proxySnap.Get()
											return !snap.Running && a.proxyMode.Get() == m.Key
										},
											s.Background(s.Palette.Accent),
											s.BorderColor(s.Palette.Accent),
											s.TextColor(s.Palette.AccentText),
										),
									).
									Disabled(a.proxyBusy).
									OnClick(func() {
										a.SwitchProxyMode(m.Key)
									})
							}
						})

						ui.Row().Style(s.Gap(12), s.Align(s.Center), s.Wrap(true)).Children(func() {
							ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
								ui.Text("启动自动重连上次").Style(stMuted)
								ui.Switch(a.proxyAutoReconnect, "").Label("启动自动重连上次")
							})
							ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
								ui.Text("拖入文件自动启动").Style(stMuted)
								ui.Switch(a.proxyAutoStart, "").Label("拖入文件自动启动")
							})
						})
					})

					// Backup Proxy & Auto-Failover bar.
					a.proxyFailoverBar()

					// Recent connected VPN/proxy nodes quick-reconnect bar.
					ui.Show(func() bool { return len(a.proxyRecentNodes.Get()) > 0 }, func() {
						ui.Row().Style(s.Width(s.Fill), s.Gap(6), s.Wrap(true), s.Align(s.Center)).Children(func() {
							ui.Text("最近连接").Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.TextMuted))
							ui.DynamicOn(func() string {
								var b strings.Builder
								for _, r := range a.proxyRecentNodes.Get() {
									fmt.Fprintf(&b, "%s:%s|", r.ID, r.UsedAt)
								}
								snap := a.proxySnap.Get()
								if snap.Running && snap.ActiveEntry != nil {
									b.WriteString("run:" + snap.ActiveEntry.ID)
								}
								return b.String()
							}, func(_ string) {
								snap := a.proxySnap.Peek()
								for _, item := range a.proxyRecentNodes.Peek() {
									rec := item
									isActive := snap.Running && snap.ActiveEntry != nil && snap.ActiveEntry.ID == rec.ID
									label := rec.Name
									if isActive {
										label = "● " + label
									}
									tip := fmt.Sprintf("一键重连 %s（%s · 上次使用 %s）", rec.Name, rec.SourceName, rec.UsedAt)
									ui.Button(label).
										Tooltip(tip).
										Disabled(a.proxyBusy).
										Style(
											stPillBtn,
											s.When(isActive,
												s.Background(s.Palette.Success),
												s.BorderColor(s.Palette.Success),
												s.TextColor(s.Palette.AccentText),
												s.FontWeight(s.Semibold),
											),
										).
										OnClick(func() { a.connectRecentNode(rec) })
								}
							})
							ui.Button("清空记录").
								Style(stGhostBtn).
								OnClick(a.clearRecentProxyNodes)
						})
					})
				})

				// Source Group Filter Pills (discovered & imported files).
				ui.Row().Style(s.Width(s.Fill), s.Gap(6), s.Wrap(true), s.Align(s.Center)).Children(func() {
					ui.Button(func() string {
						return fmt.Sprintf("全部 (%d)", len(a.proxyCatalog.Get().Entries))
					}).
						Style(
							stPillBtn,
							s.When(func() bool { return a.proxySourceFilter.Get() == "" },
								s.Background(s.Palette.Selection),
								s.BorderColor(s.Palette.Accent),
							),
						).
						OnClick(func() { a.proxySourceFilter.Set("") })

					ui.DynamicOn(func() string {
						srcs := a.proxyCatalog.Get().Sources
						var b strings.Builder
						for _, src := range srcs {
							fmt.Fprintf(&b, "%s:%d|", src.Path, src.Count)
						}
						return b.String()
					}, func(_ string) {
						for _, item := range a.proxyCatalog.Peek().Sources {
							src := item
							label := fmt.Sprintf("%s (%d)", src.Name, src.Count)
							ui.Button(label).
								Tooltip(src.Path).
								Style(
									stPillBtn,
									s.When(func() bool { return a.proxySourceFilter.Get() == src.Path },
										s.Background(s.Palette.Selection),
										s.BorderColor(s.Palette.Accent),
									),
								).
								OnClick(func() { a.proxySourceFilter.Set(src.Path) })
						}
					})
				})

				// Search & Batch Probe Toolbar.
				ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Align(s.Center)).Children(func() {
					ui.TextInput(a.proxySearch).
						Placeholder("搜索节点名称、地区、运营商、IP 或加密方式…").
						Label("搜索代理节点").
						Style(s.Grow(1))
					ui.Show(func() bool { return strings.TrimSpace(a.proxySearch.Get()) != "" }, func() {
						ui.Button("清空").Style(stGhostBtn).OnClick(func() { a.proxySearch.Set("") })
					})
					ui.Button("批量测速(前10)").
						Style(s.Padding(5, 10), s.Radius(7), s.FontSize(12), s.TextColor(s.Palette.Text)).
						OnClick(func() { a.probeBatchVisible(filteredNodes.Peek()) })
					ui.Button(func() string {
						n := len(a.proxyLogs.Get())
						if a.proxyShowLogs.Get() {
							return fmt.Sprintf("收起日志 (%d)", n)
						}
						return fmt.Sprintf("运行日志 (%d)", n)
					}).Style(stGhostBtn).OnClick(func() {
						a.proxyShowLogs.Set(!a.proxyShowLogs.Peek())
					})
				})

				// Virtualized Proxy Node List (smooth even with thousands of nodes).
				ui.Column().Style(
					s.Width(s.Fill),
					s.Grow(1),
					s.Radius(10),
					s.Background(s.Palette.Surface),
					s.BorderWidth(1),
					s.BorderColor(s.Palette.Border),
					s.Padding(6),
				).Children(func() {
					ui.Show(func() bool { return len(filteredNodes.Get()) == 0 },
						func() {
							ui.Column().Style(stFill, s.Align(s.Center), s.Justify(s.Center), s.Gap(10), s.Padding(24)).Children(func() {
								ui.Text("暂无匹配的代理节点").Style(stSectionH)
								ui.Text("可拖入 vless:// / ss:// / socks5:// / http:// 订阅文本、标准 JSON / Clash YAML，或在 plugins/ 安装外部协议插件").Style(stMuted)
								ui.PrimaryButton("导入代理文件").Style(s.Radius(8), s.Padding(6, 16)).OnClick(a.pickProxyFiles)
							})
						},
						func() {
							ui.List(filteredNodes,
								func(e proxy.Entry) string { return e.ID },
								func(e proxy.Entry, r ui.ListRow) {
									ent := e
									ui.Row().Style(
										s.Width(s.Fill),
										s.Padding(8, 12),
										s.Align(s.Center),
										s.Justify(s.SpaceBetween),
										s.Gap(10),
									).Children(func() {
										ui.Column().Style(s.Grow(1), s.Gap(2)).Children(func() {
											ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
												ui.Text(ent.Node.Name).Style(s.FontSize(13), s.FontWeight(s.Medium), s.NoWrap(true))
												ui.Show(func() bool {
													snap := a.proxySnap.Get()
													return snap.Running && snap.ActiveEntry != nil && snap.ActiveEntry.ID == ent.ID
												}, func() {
													ui.Badge("当前运行").Style(stBadgeSuccess)
												})
												ui.Show(func() bool {
													return a.proxyBackupNodeID.Get() == ent.ID
												}, func() {
													ui.Badge("备用").Style(stBadgeWarning)
												})
											})
											ui.Text(ent.DisplaySubtitle()).Style(stMuted, s.NoWrap(true))
										})

										ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
											ui.Text(func() string {
												res, ok := a.proxyLatencies.Get()[ent.ID]
												if !ok {
													return ""
												}
												if res.Testing {
													return "测速中…"
												}
												if res.OK {
													return fmt.Sprintf("%d ms", res.Millis)
												}
												return res.ErrText
											}).Style(s.Dynamic(func() s.Attr {
												res, ok := a.proxyLatencies.Get()[ent.ID]
												if !ok {
													return s.FontSize(11)
												}
												if res.OK {
													if res.Millis < 250 {
														return s.Of(s.FontSize(11), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Success))
													}
													return s.Of(s.FontSize(11), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Warning))
												}
												if !res.Testing {
													return s.Of(s.FontSize(11), s.TextColor(s.Palette.Danger))
												}
												return stMuted
											}))

											ui.Button(func() string {
												if a.proxyBackupNodeID.Get() == ent.ID {
													return "取消备用"
												}
												return "设为备用"
											}).
												Tooltip("将该节点设为备用代理，当主代理不可用时自动切换").
												Style(
													stRowBtn,
													s.When(func() bool { return a.proxyBackupNodeID.Get() == ent.ID },
														s.BorderColor(s.Palette.Warning),
														s.TextColor(s.Palette.Warning),
													),
												).
												OnClick(func() {
													if a.proxyBackupNodeID.Peek() == ent.ID {
														a.ClearBackupProxyNode()
													} else {
														a.SetBackupProxyNode(ent)
													}
												})

											ui.Button("测速").
												Tooltip("测试该节点真实连通延迟").
												Style(stRowBtn).
												OnClick(func() { a.probeEntry(ent) })

											ui.Button(func() string {
												snap := a.proxySnap.Get()
												if snap.Running && snap.ActiveEntry != nil && snap.ActiveEntry.ID == ent.ID {
													return "断开"
												}
												return "连接"
											}).
												Style(
													stRowBtn,
													s.When(func() bool {
														snap := a.proxySnap.Get()
														return snap.Running && snap.ActiveEntry != nil && snap.ActiveEntry.ID == ent.ID
													},
														s.BorderColor(s.Palette.Danger),
														s.TextColor(s.Palette.Danger),
													),
												).
												Disabled(a.proxyBusy).
												OnClick(func() {
													snap := a.proxySnap.Peek()
													if snap.Running && snap.ActiveEntry != nil && snap.ActiveEntry.ID == ent.ID {
														a.stopProxy()
													} else {
														a.startProxyEntry(ent)
													}
												})
										})
									})
								},
							).Select(a.selectedNodeID).
								SelectionColor(s.Palette.Selection).
								SelectionTextColor(s.Palette.Text).
								RowHeight(54).
								RowLabel(func(e proxy.Entry) string { return e.Node.Name }).
								OnActivate(func(e proxy.Entry) {
									a.startProxyEntry(e)
								}).
								Label("代理节点列表").
								Style(s.Width(s.Fill), s.Grow(1))
						},
					)
				})

				// Collapsible Live Log Drawer.
				ui.Show(a.proxyShowLogs, func() {
					ui.Column().Style(stCard, s.Height(140), s.Padding(10, 12), s.Gap(6)).Children(func() {
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
							ui.Text("代理运行日志").Style(s.FontSize(12), s.FontWeight(s.Semibold))
							ui.Button("清空日志").Style(stGhostBtn).OnClick(func() { a.proxyLogs.Set(nil) })
						})
						ui.ScrollView().Style(s.Width(s.Fill), s.Grow(1), s.Gap(2)).Children(func() {
							ui.Dynamic(func() {
								logs := a.proxyLogs.Get()
								if len(logs) == 0 {
									ui.Text("暂无日志").Style(stMuted)
									return
								}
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
