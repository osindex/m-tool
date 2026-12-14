package proxy

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"mcore/internal/sysproxy"
)

// Mode selects how local traffic is routed into the active proxy session.
type Mode string

const (
	ModePAC    Mode = "pac"    // Local SOCKS5/HTTP + System PAC (mainland China bypass)
	ModeGlobal Mode = "global" // Local SOCKS5/HTTP + System global HTTP proxy
	ModeLocal  Mode = "local"  // Local SOCKS5/HTTP only (do not touch system proxy)
)

// ModeLabel returns a human-readable Chinese label for a proxy mode.
func ModeLabel(m Mode) string {
	switch m {
	case ModeGlobal:
		return "全局系统代理"
	case ModeLocal:
		return "仅本地端口"
	default:
		return "PAC 智能分流"
	}
}

// StartOptions configures listeners and behavior when starting a proxy session.
type StartOptions struct {
	Mode        Mode
	SOCKSListen string
	HTTPListen  string
	PACListen   string
	RemoteDNS   string
}

// Snapshot is an immutable point-in-time status of the proxy engine for UI binding.
type Snapshot struct {
	Running        bool
	Connecting     bool
	State          string
	LastError      string
	PortNotice     string
	Mode           Mode
	ActiveEntry    *Entry
	SOCKSAddr      string
	HTTPAddr       string
	PACAddr          string
	PACURL           string
	SysProxyActive   bool
	BackupProxyLabel string
	StartedAt        time.Time
}

// Manager owns the running standard-protocol gateway or external plugin subprocess,
// local PAC server, and OS system proxy restoration.
type Manager struct {
	mu         sync.Mutex
	homeDir    string
	sysProxy   *sysproxy.Manager
	pacSrv     *PACServer
	pacListen  string
	cancel     context.CancelFunc
	done       chan struct{}
	generation int
	snap       Snapshot
	onChange   func(Snapshot)
	onLog      func(string)
}

// NewManager creates a proxy lifecycle manager with durable system-proxy snapshot storage.
func NewManager(homeDir string, onChange func(Snapshot), onLog func(string)) *Manager {
	return &Manager{
		homeDir:  homeDir,
		sysProxy: sysproxy.New(filepath.Join(homeDir, "system-proxy.json")),
		snap: Snapshot{
			State: "未连接",
			Mode:  ModePAC,
		},
		onChange: onChange,
		onLog:    onLog,
	}
}

// Snapshot returns the current proxy state snapshot.
func (m *Manager) Snapshot() Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.copySnapLocked()
}

// Start launches (or seamlessly switches to) the specified proxy entry.
func (m *Manager) Start(entry Entry, opts StartOptions) error {
	switch opts.Mode {
	case ModePAC, ModeGlobal, ModeLocal:
	default:
		opts.Mode = ModePAC
	}
	if opts.SOCKSListen == "" {
		opts.SOCKSListen = "127.0.0.1:10808"
	}
	if opts.HTTPListen == "" {
		opts.HTTPListen = "127.0.0.1:10809"
	}
	if opts.PACListen == "" {
		opts.PACListen = "127.0.0.1:10810"
	}

	var activePlugin *Plugin
	if entry.PluginID != "" {
		for _, p := range DiscoverPlugins(m.homeDir) {
			if strings.EqualFold(p.Manifest.ID, entry.PluginID) {
				cp := p
				activePlugin = &cp
				break
			}
		}
		if activePlugin == nil {
			return fmt.Errorf("未找到所需代理插件 %q（请将其放入 plugins/ 目录）", entry.PluginID)
		}
	} else {
		proto := NormalizeStandardProtocol(entry.Node.Protocol)
		if !IsStandardProtocol(proto) {
			return fmt.Errorf("内置引擎不支持协议 %q，请安装对应扩展插件", entry.Node.Protocol)
		}
		if proto == "ss" && !IsSupportedStandardCipher(entry.Node.Method) {
			return fmt.Errorf("不支持的 Shadowsocks 加密方式 %q", entry.Node.Method)
		}
	}

	// Stop any running session cleanly so previous listeners release their ports first.
	_ = m.Stop()

	// Automatically resolve occupied ports to nearby free ports so startup never fails on conflicts.
	var notices []string
	reserved := map[string]bool{}
	socksAddr := opts.SOCKSListen
	httpAddr := opts.HTTPListen

	if socksAddr != "" {
		orig := socksAddr
		actual, fb, rerr := ResolveAvailableAddr(orig, reserved)
		if rerr != nil {
			return fmt.Errorf("SOCKS5 端口不可用: %w", rerr)
		}
		socksAddr = actual
		if fb {
			notices = append(notices, fmt.Sprintf("SOCKS5 %s 已占用→改用 %s", orig, actual))
		}
	}
	if httpAddr != "" {
		orig := httpAddr
		actual, fb, rerr := ResolveAvailableAddr(orig, reserved)
		if rerr != nil {
			return fmt.Errorf("HTTP 端口不可用: %w", rerr)
		}
		httpAddr = actual
		if fb {
			notices = append(notices, fmt.Sprintf("HTTP %s 已占用→改用 %s", orig, actual))
		}
	}

	m.mu.Lock()
	var pacURL, pacActual string
	if opts.Mode == ModePAC {
		if m.pacSrv != nil && m.pacListen != opts.PACListen {
			m.pacSrv.Close()
			m.pacSrv = nil
		}
		if m.pacSrv == nil {
			origPAC := opts.PACListen
			actualPAC, fb, rerr := ResolveAvailableAddr(origPAC, reserved)
			if rerr != nil {
				m.mu.Unlock()
				return fmt.Errorf("PAC 端口不可用: %w", rerr)
			}
			ps, err := StartPACServer(actualPAC, httpAddr)
			if err != nil {
				m.mu.Unlock()
				return err
			}
			m.pacSrv = ps
			m.pacListen = opts.PACListen
			pacActual = ps.addr
			if fb || ps.addr != origPAC {
				notices = append(notices, fmt.Sprintf("PAC %s 已占用→改用 %s", origPAC, ps.addr))
			}
		} else {
			m.pacSrv.UpdateProxy(httpAddr)
			pacActual = m.pacSrv.addr
		}
		pacURL = m.pacSrv.URL()
	}

	portNotice := strings.Join(notices, "；")
	m.generation++
	gen := m.generation
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	m.cancel = cancel
	m.done = done

	entCopy := entry
	m.snap = Snapshot{
		Running:     false,
		Connecting:  true,
		State:       "正在启动 " + entry.Node.Name + "…",
		PortNotice:  portNotice,
		Mode:        opts.Mode,
		ActiveEntry: &entCopy,
		SOCKSAddr:   socksAddr,
		HTTPAddr:    httpAddr,
		PACAddr:     pacActual,
		PACURL:      pacURL,
	}
	snapNow := m.copySnapLocked()
	m.mu.Unlock()

	m.emitChange(snapNow)
	if portNotice != "" {
		m.logf("端口自动避让: %s", portNotice)
	}
	if activePlugin != nil {
		m.logf("正在通过插件 [%s] 启动代理 [%s]（%s）模式: %s", activePlugin.Manifest.Name, entry.Node.Name, entry.Node.Addr(), ModeLabel(opts.Mode))
	} else {
		m.logf("正在启动标准代理 [%s]（%s · %s）模式: %s", entry.Node.Name, entry.Node.Addr(), entry.Node.ProtocolBadge(), ModeLabel(opts.Mode))
	}

	readyCh := make(chan struct{}, 1)
	earlyErrCh := make(chan error, 1)
	markReady := func() {
		select {
		case readyCh <- struct{}{}:
		default:
		}
	}

	logger := slog.New(newCallbackLogHandler(func(msg string) {
		m.logf("%s", msg)
	}))

	go func() {
		defer close(done)
		var runErr error
		if activePlugin != nil {
			runErr = activePlugin.RunGateway(ctx, entry.SourcePath, entry.Node.Name, socksAddr, httpAddr, opts.RemoteDNS, markReady, func(line string) {
				m.logf("%s", line)
			})
		} else {
			srv := &StandardGateway{
				SOCKSListen: socksAddr,
				HTTPListen:  httpAddr,
				Node:        entry.Node,
				DialTimeout: 10 * time.Second,
				IdleTimeout: 120 * time.Second,
				Logger:      logger,
				Ready:       markReady,
			}
			runErr = srv.Run(ctx)
		}

		select {
		case earlyErrCh <- runErr:
		default:
		}

		m.mu.Lock()
		if m.generation == gen {
			m.cancel = nil
			m.done = nil
			m.snap.Running = false
			m.snap.Connecting = false
			if runErr != nil && ctx.Err() == nil {
				m.snap.State = "连接异常退出"
				m.snap.LastError = runErr.Error()
			} else {
				m.snap.State = "未连接"
				m.snap.LastError = ""
			}
			_ = m.sysProxy.Restore()
			m.snap.SysProxyActive = m.sysProxy.Active()
			m.snap.BackupProxyLabel = m.sysProxy.BackupSummary()
			snapEnd := m.copySnapLocked()
			m.mu.Unlock()
			m.emitChange(snapEnd)
			if runErr != nil && ctx.Err() == nil {
				m.logf("代理已停止（错误: %v）", runErr)
			} else {
				m.logf("代理已断开")
			}
			return
		}
		m.mu.Unlock()
	}()

	select {
	case <-readyCh:
	case err := <-earlyErrCh:
		if err != nil {
			return err
		}
	case <-time.After(6 * time.Second):
		cancel()
		<-done
		return fmt.Errorf("启动代理超时，请检查监听端口或插件状态")
	}

	var sysErr error
	switch opts.Mode {
	case ModeGlobal:
		sysErr = m.sysProxy.Enable(httpAddr)
	case ModePAC:
		sysErr = m.sysProxy.EnablePAC(pacURL)
	case ModeLocal:
		_ = m.sysProxy.Restore()
	}

	m.mu.Lock()
	if m.generation == gen {
		m.snap.Running = true
		m.snap.Connecting = false
		m.snap.StartedAt = time.Now()
		m.snap.SysProxyActive = m.sysProxy.Active()
		m.snap.BackupProxyLabel = m.sysProxy.BackupSummary()
		if sysErr != nil {
			m.snap.State = "本地端口已就绪（系统代理设置失败）"
			m.snap.LastError = sysErr.Error()
		} else {
			m.snap.State = "已连接 · " + entry.Node.Name
			m.snap.LastError = ""
		}
		snapReady := m.copySnapLocked()
		m.mu.Unlock()
		m.emitChange(snapReady)
	} else {
		m.mu.Unlock()
	}

	if sysErr != nil {
		m.logf("警告: 本地代理已运行，但设置系统代理失败: %v", sysErr)
		return sysErr
	}
	m.logf("代理就绪: SOCKS5=%s  HTTP=%s  模式=%s", socksAddr, httpAddr, ModeLabel(opts.Mode))
	return nil
}

// Stop terminates the active proxy session and restores system proxy settings.
func (m *Manager) Stop() error {
	m.mu.Lock()
	m.generation++
	cancel := m.cancel
	done := m.done
	m.cancel = nil
	m.done = nil
	wasRunning := m.snap.Running || m.snap.Connecting
	m.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}

	restoreErr := m.sysProxy.Restore()

	m.mu.Lock()
	m.snap.Running = false
	m.snap.Connecting = false
	m.snap.State = "未连接"
	m.snap.LastError = ""
	m.snap.SysProxyActive = m.sysProxy.Active()
	m.snap.BackupProxyLabel = m.sysProxy.BackupSummary()
	m.snap.StartedAt = time.Time{}
	snapNow := m.copySnapLocked()
	m.mu.Unlock()

	if wasRunning {
		m.logf("代理已停止并恢复系统代理")
	}
	m.emitChange(snapNow)
	return restoreErr
}

// RestoreSystemProxy explicitly restores any persisted system proxy snapshot.
func (m *Manager) RestoreSystemProxy() error {
	err := m.sysProxy.Restore()
	m.mu.Lock()
	m.snap.SysProxyActive = m.sysProxy.Active()
	m.snap.BackupProxyLabel = m.sysProxy.BackupSummary()
	snapNow := m.copySnapLocked()
	m.mu.Unlock()
	m.emitChange(snapNow)
	if err == nil {
		m.logf("已恢复系统代理设置")
	}
	return err
}

// Close shuts down the active session, PAC server, and restores system proxy settings.
func (m *Manager) Close() {
	_ = m.Stop()
	m.mu.Lock()
	if m.pacSrv != nil {
		m.pacSrv.Close()
		m.pacSrv = nil
	}
	m.mu.Unlock()
}

// EnvVars returns proxy environment variables for the embedded terminal when running.
func (m *Manager) EnvVars() []string {
	snap := m.Snapshot()
	if !snap.Running {
		return nil
	}
	var env []string
	if snap.HTTPAddr != "" {
		httpURL := "http://" + snap.HTTPAddr
		env = append(env,
			"HTTP_PROXY="+httpURL,
			"HTTPS_PROXY="+httpURL,
			"http_proxy="+httpURL,
			"https_proxy="+httpURL,
		)
	}
	if snap.SOCKSAddr != "" {
		socksURL := "socks5h://" + snap.SOCKSAddr
		env = append(env,
			"ALL_PROXY="+socksURL,
			"all_proxy="+socksURL,
		)
	}
	env = append(env,
		"NO_PROXY=localhost,127.0.0.1,::1",
		"no_proxy=localhost,127.0.0.1,::1",
	)
	return env
}

// HTTPProxyFunc returns a dynamic proxy selector for Go http.Transport.
func (m *Manager) HTTPProxyFunc(enabled func() bool) func(*http.Request) (*url.URL, error) {
	return func(req *http.Request) (*url.URL, error) {
		if enabled != nil && enabled() {
			snap := m.Snapshot()
			if snap.Running && snap.HTTPAddr != "" {
				host := req.URL.Hostname()
				if host != "localhost" && host != "127.0.0.1" && host != "::1" {
					return url.Parse("http://" + snap.HTTPAddr)
				}
			}
		}
		return http.ProxyFromEnvironment(req)
	}
}

// ProbeLatency sends a real HTTP probe through either a standard node or its external plugin
// and returns elapsed RTT and HTTP status code.
func ProbeLatency(ctx context.Context, homeDir string, entry Entry, probeURL string) (time.Duration, int, error) {
	if strings.TrimSpace(probeURL) == "" {
		probeURL = "https://www.gstatic.com/generate_204"
	}
	if entry.PluginID != "" {
		for _, p := range DiscoverPlugins(homeDir) {
			if strings.EqualFold(p.Manifest.ID, entry.PluginID) {
				return p.ProbeNode(ctx, entry.SourcePath, entry.Node.Name, probeURL)
			}
		}
		return 0, 0, fmt.Errorf("未找到测速插件 %q", entry.PluginID)
	}

	timeout := 6 * time.Second
	tr := &http.Transport{
		DialContext: func(dctx context.Context, network, address string) (net.Conn, error) {
			return DialStandard(dctx, entry.Node, address, timeout)
		},
		TLSHandshakeTimeout:   timeout,
		ResponseHeaderTimeout: timeout,
		DisableKeepAlives:     true,
	}
	defer tr.CloseIdleConnections()

	client := &http.Client{
		Transport: tr,
		Timeout:   timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, probeURL, nil)
	if err != nil {
		return 0, 0, err
	}
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return 0, 0, err
	}
	_ = resp.Body.Close()
	elapsed := time.Since(start)
	if resp.StatusCode < 200 || resp.StatusCode >= 400 {
		return elapsed, resp.StatusCode, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return elapsed, resp.StatusCode, nil
}

// ProbeActiveHTTPProxy checks end-to-end health through an already-running local HTTP proxy
// (works identically for built-in standard gateways and external plugins without spawning new processes).
func ProbeActiveHTTPProxy(ctx context.Context, httpAddr string, probeURL string) (time.Duration, int, error) {
	httpAddr = strings.TrimSpace(httpAddr)
	if httpAddr == "" {
		return 0, 0, fmt.Errorf("本地 HTTP 代理地址为空")
	}
	if strings.TrimSpace(probeURL) == "" {
		probeURL = "https://www.gstatic.com/generate_204"
	}
	proxyURL, err := url.Parse("http://" + httpAddr)
	if err != nil {
		return 0, 0, err
	}
	timeout := 5 * time.Second
	tr := &http.Transport{
		Proxy:                 http.ProxyURL(proxyURL),
		DialContext:           (&net.Dialer{Timeout: timeout}).DialContext,
		TLSHandshakeTimeout:   timeout,
		ResponseHeaderTimeout: timeout,
		DisableKeepAlives:     true,
	}
	defer tr.CloseIdleConnections()

	client := &http.Client{
		Transport: tr,
		Timeout:   timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, probeURL, nil)
	if err != nil {
		return 0, 0, err
	}
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return 0, 0, err
	}
	_ = resp.Body.Close()
	elapsed := time.Since(start)
	if resp.StatusCode < 200 || resp.StatusCode >= 400 {
		return elapsed, resp.StatusCode, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return elapsed, resp.StatusCode, nil
}

func (m *Manager) copySnapLocked() Snapshot {
	cp := m.snap
	if m.snap.ActiveEntry != nil {
		e := *m.snap.ActiveEntry
		cp.ActiveEntry = &e
	}
	return cp
}

func (m *Manager) emitChange(s Snapshot) {
	if m.onChange != nil {
		m.onChange(s)
	}
}

func (m *Manager) logf(format string, args ...any) {
	if m.onLog != nil {
		stamp := time.Now().Format("15:04:05")
		m.onLog(fmt.Sprintf("[%s] %s", stamp, fmt.Sprintf(format, args...)))
	}
}

type callbackLogHandler struct {
	emit func(string)
}

func newCallbackLogHandler(emit func(string)) slog.Handler {
	return &callbackLogHandler{emit: emit}
}

func (h *callbackLogHandler) Enabled(_ context.Context, level slog.Level) bool {
	return level >= slog.LevelInfo
}

func (h *callbackLogHandler) Handle(_ context.Context, r slog.Record) error {
	if h.emit == nil {
		return nil
	}
	var parts []string
	parts = append(parts, r.Message)
	r.Attrs(func(a slog.Attr) bool {
		k := strings.ToLower(a.Key)
		if strings.Contains(k, "pass") || strings.Contains(k, "secret") || strings.Contains(k, "token") {
			return true
		}
		parts = append(parts, fmt.Sprintf("%s=%v", a.Key, a.Value.Any()))
		return true
	})
	h.emit(strings.Join(parts, " "))
	return nil
}

func (h *callbackLogHandler) WithAttrs(_ []slog.Attr) slog.Handler { return h }
func (h *callbackLogHandler) WithGroup(_ string) slog.Handler      { return h }
