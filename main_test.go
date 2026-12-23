package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"

	"mcore/internal/clientops"
	"mcore/internal/climesh"
	"mcore/internal/clitools"
	"mcore/internal/config"
	"mcore/internal/lanshare"
	"mcore/internal/llm"
	"mcore/internal/memory"
	"mcore/internal/notes"
	"mcore/internal/proxy"
	"mcore/internal/studio"
	"mcore/internal/uiapp"
)

func sampleStandardProxyList(name, host string, port int) string {
	return "# Standard proxy subscription list\n" +
		"socks5://" + host + ":" + itoa(port) + "#" + name + "\n"
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits [12]byte
	i := len(digits)
	for n > 0 {
		i--
		digits[i] = byte('0' + n%10)
		n /= 10
	}
	return string(digits[i:])
}

func freeLoopbackAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func makeTinyPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	img.Set(0, 0, color.RGBA{R: 30, G: 144, B: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestNoLoginAndFiveModulesNavigation(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()
	proxiesDir := filepath.Join(ws, "proxies")
	if err := os.MkdirAll(proxiesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proxiesDir, "测试服.txt"), []byte(sampleStandardProxyList("东京测试01", "127.0.0.1", 19001)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "demo.go"), []byte("package main\n\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := config.DefaultConfig()
	cfg.WorkspaceDir = ws
	cfg.ProxyMode = string(proxy.ModeLocal)
	if err := config.Save(home, cfg); err != nil {
		t.Fatal(err)
	}

	app, err := uiapp.New(home)
	if err != nil {
		t.Fatalf("uiapp.New: %v", err)
	}
	defer app.Close()

	tt := ui.NewTester(app.View, 1220, 780)

	// No login screen: lands directly on Proxy workbench with discovered source pill visible.
	if !tt.HasText("代理工作台") {
		t.Fatalf("expected direct landing on proxy view without login, texts=%q", tt.Texts())
	}
	if !tt.HasText("测试服 (1)") {
		t.Fatalf("expected discovered source pill 测试服 (1), texts=%q", tt.Texts())
	}
	if err := tt.Click("测试服 (1)"); err != nil {
		t.Fatalf("click source filter 测试服 (1): %v", err)
	}
	if !tt.HasText("东京测试01") {
		t.Fatalf("expected filtered node 东京测试01 in proxy list, texts=%q", tt.Texts())
	}

	// Switch across all 8 modules cleanly ("对话" sits right after "终端").
	for _, tc := range []struct {
		nav    string
		expect string
	}{
		{"终端", "启动终端"},
		{"对话", "MCore 大模型对话"},
		{"局域网", "局域网传输与聊天"},
		{"开发工具", "开发工具与镜像加速"},
		{"图片编辑", "画面描述 / 改图指令"},
		{"代码编辑", "自动换行: 开"},
		{"大模型与主题设置", "大模型设置（OpenAI 兼容接口）"},
		{"代理", "代理工作台"},
	} {
		if err := tt.Click(tc.nav); err != nil {
			t.Fatalf("click %s: %v", tc.nav, err)
		}
		if !tt.HasText(tc.expect) {
			t.Fatalf("after clicking %s expected %q, got texts=%q", tc.nav, tc.expect, tt.Texts())
		}
	}

	// Verify DevTools mirrors sub-tab renders cleanly.
	if err := tt.Click("开发工具"); err != nil {
		t.Fatalf("click 开发工具: %v", err)
	}
	if err := tt.Click("镜像与 Git 加速"); err != nil {
		t.Fatalf("click 镜像与 Git 加速: %v", err)
	}
	if !tt.HasText("一键全部切国内镜像") {
		t.Fatalf("expected mirror acceleration controls, texts=%q", tt.Texts())
	}

	// Test Code Editor file opening, soft-wrap, inline AI chat & Diff tab.
	if err := tt.Click("代码编辑"); err != nil {
		t.Fatalf("click 代码编辑: %v", err)
	}
	if !tt.HasText("AI 编程助手") {
		t.Fatalf("expected inline AI chat sidebar in code editor, texts=%q", tt.Texts())
	}
	app.OpenFileInEditor(filepath.Join(ws, "demo.go"))
	tt.Advance(20 * time.Millisecond)
	if !tt.HasText("demo.go") || !tt.HasText("● 已联动: demo.go") {
		t.Fatalf("expected demo.go path & live editor-chat link badge, texts=%q", tt.Texts())
	}
	if err := tt.Click("对比修改"); err != nil {
		t.Fatalf("click 对比修改: %v", err)
	}
	if !tt.HasText("变更统计") {
		t.Fatalf("expected diff stats after clicking 对比修改, texts=%q", tt.Texts())
	}

	// Test custom sidebar menu ordering persistence.
	app.MoveNavItem(uiapp.NavChat, -1)
	if ordCfg, err := config.Load(home); err != nil || len(ordCfg.NavOrder) < 2 || ordCfg.NavOrder[1] != uiapp.NavChat {
		t.Fatalf("expected moved nav order persisted with chat at index 1, got %+v err=%v", ordCfg.NavOrder, err)
	}
	app.ResetNavOrder()
	tt.Advance(20 * time.Millisecond)

	// Test LLM Settings preset switch & Dark/Custom Theme customization.
	if err := tt.Click("大模型与主题设置"); err != nil {
		t.Fatalf("click 大模型与主题设置: %v", err)
	}
	if err := tt.Click("DeepSeek"); err != nil {
		t.Fatalf("click DeepSeek preset: %v", err)
	}
	if err := tt.Click("午夜深蓝"); err != nil {
		t.Fatalf("click 午夜深蓝 theme preset: %v", err)
	}
	if err := tt.Click("保存设置"); err != nil {
		t.Fatalf("click 保存设置: %v", err)
	}
	reloadedCfg, err := config.Load(home)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if reloadedCfg.BaseURL != "https://api.deepseek.com/v1" {
		t.Fatalf("expected saved DeepSeek base URL, got %q", reloadedCfg.BaseURL)
	}
	if reloadedCfg.Theme != "dark" || reloadedCfg.ThemePreset != "midnight" {
		t.Fatalf("expected saved dark midnight theme, got theme=%q preset=%q", reloadedCfg.Theme, reloadedCfg.ThemePreset)
	}
	if !tt.HasText("AI 终端与浏览器工具一键安装与配置（codex / agy / claude / ego-lite）") {
		t.Fatalf("expected AI CLI & Ego Lite installer section in settings")
	}
	if !tt.HasText("最小化时托管到右下角托盘") || !tt.HasText("关闭窗口时隐藏到右下角托盘") {
		t.Fatalf("expected system tray toggles in settings")
	}

	// Test Terminal Direct vs Proxy mode switcher & Multi-Workspace Tabs.
	if err := tt.Click("终端"); err != nil {
		t.Fatalf("click 终端: %v", err)
	}
	if !tt.HasText("○ 直连环境") || !tt.HasText("● 代理模式") || !tt.HasText("+ 选目录新开") {
		t.Fatalf("expected Direct/Proxy switcher & multi-workspace terminal controls, texts=%q", tt.Texts())
	}
	if err := tt.Click("○ 直连环境"); err != nil {
		t.Fatalf("click ○ 直连环境: %v", err)
	}
	if !tt.HasText("○ 直连终端") {
		t.Fatalf("expected direct terminal status badge after switching, texts=%q", tt.Texts())
	}

	wsB := filepath.Join(t.TempDir(), "project-beta")
	if err := os.MkdirAll(wsB, 0o755); err != nil {
		t.Fatal(err)
	}
	tab1 := app.CreateTerminalTab(ws)
	tab2 := app.CreateTerminalTab(wsB)
	tt.Advance(20 * time.Millisecond)
	if app.TerminalTabCount() != 2 || tab1.Dir.Peek() != ws || tab2.Dir.Peek() != wsB {
		t.Fatalf("expected 2 independent multi-workspace terminal tabs, count=%d dir1=%q dir2=%q", app.TerminalTabCount(), tab1.Dir.Peek(), tab2.Dir.Peek())
	}
	if !tt.HasText("共 2 个终端会话（支持多工作区并行）") {
		t.Fatalf("expected multi-terminal count indicator, texts=%q", tt.Texts())
	}

	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("untracked signal reads: %v", u)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Errorf("static effects: %v", se)
	}
}

func TestCLIToolsConfigureCodexClaudeAgy(t *testing.T) {
	fakeHome := t.TempDir()
	sc := clitools.SyncConfig{
		BaseURL:   "https://api.example.com/v1",
		APIKey:    "sk-demo-key",
		Model:     "gpt-5-codex",
		ProxyHTTP: "http://127.0.0.1:10809",
	}

	// 1. Codex config.toml + auth.json
	codexCfg, err := clitools.Configure(clitools.ToolCodex, fakeHome, sc)
	if err != nil {
		t.Fatalf("configure codex: %v", err)
	}
	rawCodex, err := os.ReadFile(codexCfg)
	if err != nil || !strings.Contains(string(rawCodex), `base_url = "https://api.example.com/v1"`) {
		t.Fatalf("unexpected codex config.toml: %v %q", err, string(rawCodex))
	}
	rawAuth, err := os.ReadFile(filepath.Join(fakeHome, ".codex", "auth.json"))
	if err != nil || !strings.Contains(string(rawAuth), "sk-demo-key") {
		t.Fatalf("unexpected codex auth.json: %v %q", err, string(rawAuth))
	}

	// 2. Claude settings.json (preserves existing keys and writes env)
	claudeDir := filepath.Join(fakeHome, ".claude")
	_ = os.MkdirAll(claudeDir, 0o700)
	_ = os.WriteFile(filepath.Join(claudeDir, "settings.json"), []byte(`{"existingFlag": true}`), 0o600)
	claudeCfg, err := clitools.Configure(clitools.ToolClaude, fakeHome, sc)
	if err != nil {
		t.Fatalf("configure claude: %v", err)
	}
	rawClaude, err := os.ReadFile(claudeCfg)
	if err != nil || !strings.Contains(string(rawClaude), `"existingFlag": true`) ||
		!strings.Contains(string(rawClaude), `"ANTHROPIC_BASE_URL": "https://api.example.com"`) ||
		!strings.Contains(string(rawClaude), `"HTTP_PROXY": "http://127.0.0.1:10809"`) {
		t.Fatalf("unexpected claude settings.json: %v %q", err, string(rawClaude))
	}

	// 3. Agy settings.json
	agyCfg, err := clitools.Configure(clitools.ToolAgy, fakeHome, sc)
	if err != nil {
		t.Fatalf("configure agy: %v", err)
	}
	rawAgy, err := os.ReadFile(agyCfg)
	if err != nil || !strings.Contains(string(rawAgy), `"configuredBy": "mcore"`) {
		t.Fatalf("unexpected agy settings.json: %v %q", err, string(rawAgy))
	}

	// 4. Ego Lite proxy & skill config
	egoCfg, err := clitools.Configure(clitools.ToolEgo, fakeHome, sc)
	if err != nil {
		t.Fatalf("configure ego-lite: %v", err)
	}
	rawEgo, err := os.ReadFile(egoCfg)
	if err != nil || !strings.Contains(string(rawEgo), `"proxyHTTP": "http://127.0.0.1:10809"`) {
		t.Fatalf("unexpected ego-lite config: %v %q", err, string(rawEgo))
	}

	// DetectAll confirms all 4 config files are detected as Configured.
	statuses := clitools.DetectAll(fakeHome)
	if len(statuses) != 4 {
		t.Fatalf("expected 4 CLI/browser tool statuses, got %d", len(statuses))
	}
	for _, st := range statuses {
		if !st.Configured {
			t.Errorf("expected tool %s to report Configured=true", st.ID)
		}
	}
}

func TestProxyAutoFallbackWhenPortsOccupied(t *testing.T) {
	home := t.TempDir()
	// Deliberately occupy two loopback listeners to simulate port conflicts.
	busySOCKS, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busySOCKS.Close()

	busyHTTP, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busyHTTP.Close()

	proxiesFile := filepath.Join(home, "busy-test.txt")
	if err := os.WriteFile(proxiesFile, []byte(sampleStandardProxyList("端口避让测试01", "127.0.0.1", 19099)), 0o644); err != nil {
		t.Fatal(err)
	}
	_, entry, err := proxy.LoadFromFile(proxiesFile)
	if err != nil {
		t.Fatal(err)
	}

	mgr := proxy.NewManager(home, nil, nil)
	defer mgr.Close()

	err = mgr.Start(entry, proxy.StartOptions{
		Mode:        proxy.ModeLocal,
		SOCKSListen: busySOCKS.Addr().String(),
		HTTPListen:  busyHTTP.Addr().String(),
		PACListen:   "127.0.0.1:0",
	})
	if err != nil {
		t.Fatalf("expected Start to auto-fallback from occupied ports, got error: %v", err)
	}
	snap := mgr.Snapshot()
	if !snap.Running {
		t.Fatalf("expected running snapshot")
	}
	if snap.SOCKSAddr == busySOCKS.Addr().String() || snap.HTTPAddr == busyHTTP.Addr().String() {
		t.Fatalf("expected different fallback ports, got socks=%s http=%s", snap.SOCKSAddr, snap.HTTPAddr)
	}
	if snap.SOCKSAddr == snap.HTTPAddr {
		t.Fatalf("SOCKS and HTTP fallback ports collided: %s", snap.SOCKSAddr)
	}
	if snap.PortNotice == "" {
		t.Fatalf("expected PortNotice describing port fallback")
	}
}

func TestLanShareChatRemarksAndFileTransfer(t *testing.T) {
	homeA := t.TempDir()
	recvA := filepath.Join(homeA, "recvA")
	recvB := t.TempDir()

	// Spin up peer B engine directly.
	engB := lanshare.NewEngine(lanshare.Config{
		DeviceName:    "DESKTOP-BOB",
		Version:       "0.1.0",
		ReceiveDir:    recvB,
		ListenAddr:    "127.0.0.1:0",
		DiscoveryPort: -1,
	})
	if err := engB.Start(); err != nil {
		t.Fatalf("engB.Start: %v", err)
	}
	defer engB.Stop()

	// Spin up App A with UI tester.
	appA, err := uiapp.New(homeA)
	if err != nil {
		t.Fatalf("uiapp.New: %v", err)
	}
	defer appA.Close()
	appA.ConfigureLanShareForTest("127.0.0.1:0", -1, recvA)

	tt := ui.NewTester(appA.View, 1220, 780)
	if err := tt.Click("局域网"); err != nil {
		t.Fatalf("click 局域网: %v", err)
	}
	if !tt.HasText("我的局域网昵称") {
		t.Fatalf("expected custom nickname bar in LAN view")
	}

	// Peer A connects to Peer B manually and sets a custom remark name for Bob.
	peerB, err := appA.LanShareEngine().AddManualPeer(context.Background(), engB.LoopbackAddress())
	if err != nil {
		t.Fatalf("AddManualPeer: %v", err)
	}
	appA.SetLanPeerAlias(peerB.PeerID, "产品-老王")
	tt.Advance(20 * time.Millisecond)
	if !tt.HasText("产品-老王") {
		t.Fatalf("expected custom peer remark 产品-老王 rendered in LAN UI, texts=%q", tt.Texts())
	}

	// Verify remark persisted in config.json.
	savedCfg, err := config.Load(homeA)
	if err != nil || savedCfg.LanPeerAliases[peerB.PeerID] != "产品-老王" {
		t.Fatalf("expected persisted peer alias, got %+v err=%v", savedCfg.LanPeerAliases, err)
	}

	// Test 1v1 Direct Chat A -> B.
	if err := appA.LanShareEngine().SendDirectChat(context.Background(), peerB, "你好老王，发你个文件"); err != nil {
		t.Fatalf("SendDirectChat: %v", err)
	}
	msgsB := engB.ChatMessages()
	if len(msgsB) == 0 || msgsB[len(msgsB)-1].Text != "你好老王，发你个文件" {
		t.Fatalf("expected Bob to receive direct chat message, got %+v", msgsB)
	}

	// Test LAN Broadcast Chat A -> B.
	if err := appA.LanShareEngine().BroadcastChat(context.Background(), "大家好，开会了"); err != nil {
		t.Fatalf("BroadcastChat: %v", err)
	}
	foundBroadcast := false
	for _, m := range engB.ChatMessages() {
		if m.Channel == lanshare.ChannelAll && m.Text == "大家好，开会了" {
			foundBroadcast = true
			break
		}
	}
	if !foundBroadcast {
		t.Fatalf("expected Bob to receive broadcast chat message")
	}

	// Test P2P File Transfer A -> B with approval + SHA-256 verification.
	srcFile := filepath.Join(homeA, "hello-lan.txt")
	if err := os.WriteFile(srcFile, []byte("lan transfer payload 123456"), 0o644); err != nil {
		t.Fatal(err)
	}
	errCh := make(chan error, 1)
	go func() {
		errCh <- appA.LanShareEngine().SendFiles(context.Background(), peerB, []string{srcFile}, nil)
	}()

	deadline := time.Now().Add(5 * time.Second)
	accepted := false
	for time.Now().Before(deadline) {
		offers := engB.PendingOffers()
		if len(offers) > 0 {
			if err := engB.AcceptOffer(offers[0].OfferID); err != nil {
				t.Fatalf("AcceptOffer: %v", err)
			}
			accepted = true
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !accepted {
		t.Fatalf("Bob never received file transfer offer")
	}
	if sendErr := <-errCh; sendErr != nil {
		t.Fatalf("SendFiles failed: %v", sendErr)
	}
	gotBytes, err := os.ReadFile(filepath.Join(recvB, "hello-lan.txt"))
	if err != nil || string(gotBytes) != "lan transfer payload 123456" {
		t.Fatalf("expected received file on Bob, got %q err=%v", string(gotBytes), err)
	}

	// Test Web Share Link with PIN.
	link, err := engB.CreateWebShare(filepath.Join(recvB, "hello-lan.txt"), "4321")
	if err != nil {
		t.Fatalf("CreateWebShare: %v", err)
	}
	if !strings.Contains(link.URL, "/s/") {
		t.Fatalf("unexpected web share URL: %q", link.URL)
	}

	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("untracked signal reads: %v", u)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Errorf("static effects: %v", se)
	}
}

func TestDragDropProxyFileAutoStartsGateway(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()
	dropDir := t.TempDir()
	droppedTxt := filepath.Join(dropDir, "港服自选.txt")
	if err := os.WriteFile(droppedTxt, []byte(sampleStandardProxyList("香港专线01", "127.0.0.1", 19002)), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := config.DefaultConfig()
	cfg.WorkspaceDir = ws
	cfg.ProxyMode = string(proxy.ModeLocal)
	cfg.SOCKSListen = freeLoopbackAddr(t)
	cfg.HTTPListen = freeLoopbackAddr(t)
	cfg.PACListen = freeLoopbackAddr(t)
	cfg.AutoStartOnDrop = true
	if err := config.Save(home, cfg); err != nil {
		t.Fatal(err)
	}

	app, err := uiapp.New(home)
	if err != nil {
		t.Fatalf("uiapp.New: %v", err)
	}
	defer app.Close()

	tt := ui.NewTester(app.View, 1220, 780)
	// Trigger drag-drop import + auto-start.
	app.HandleDroppedProxyFiles([]string{droppedTxt})

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		snap := app.ProxyManager().Snapshot()
		if snap.Running {
			if snap.ActiveEntry == nil || snap.ActiveEntry.Node.Name != "香港专线01" {
				t.Fatalf("unexpected active node: %+v", snap.ActiveEntry)
			}
			env := app.ProxyManager().EnvVars()
			if len(env) == 0 {
				t.Fatalf("expected non-empty proxy env vars while running")
			}
			// Verify copied persistence in <home>/proxies/
			if _, statErr := os.Stat(filepath.Join(home, "proxies", "港服自选.txt")); statErr != nil {
				t.Fatalf("expected dropped txt to be persisted in proxies dir: %v", statErr)
			}
			// Verify RecentNodes & LastConnected persisted for auto-reconnect across restarts!
			saved, loadErr := config.Load(home)
			if loadErr != nil || !saved.LastConnected || len(saved.RecentNodes) == 0 || saved.RecentNodes[0].Name != "香港专线01" {
				t.Fatalf("expected persisted recent node & LastConnected, got cfg=%+v err=%v", saved, loadErr)
			}

			// Simulate app exit (Close preserves LastConnected) and fresh relaunch auto-reconnect.
			app.Close()
			app2, err2 := uiapp.New(home)
			if err2 != nil {
				t.Fatalf("uiapp.New restart: %v", err2)
			}
			defer app2.Close()
			if !app2.ReconnectLastProxy() {
				t.Fatalf("expected ReconnectLastProxy to trigger on relaunch")
			}
			reDeadline := time.Now().Add(5 * time.Second)
			reconnected := false
			for time.Now().Before(reDeadline) {
				s2 := app2.ProxyManager().Snapshot()
				if s2.Running && s2.ActiveEntry != nil && s2.ActiveEntry.Node.Name == "香港专线01" {
					reconnected = true
					break
				}
				time.Sleep(25 * time.Millisecond)
			}
			if !reconnected {
				t.Fatalf("expected app2 to auto-reconnect 香港专线01, snap=%+v", app2.ProxyManager().Snapshot())
			}
			if err := app2.ProxyManager().Stop(); err != nil {
				t.Fatalf("Stop app2: %v", err)
			}
			return
		}
		time.Sleep(25 * time.Millisecond)
		tt.Advance(25 * time.Millisecond)
	}
	t.Fatalf("proxy did not enter running state after file drop, snap=%+v", app.ProxyManager().Snapshot())
}

func TestStandardJSONAndYAMLImport(t *testing.T) {
	dir := t.TempDir()

	// 1. Standard JSON proxies list
	jsonPath := filepath.Join(dir, "standard.json")
	rawJSON := `{
		"proxies": [
			{"name": "新加坡SS", "protocol": "ss", "host": "127.0.0.1", "port": 19003, "method": "aes-256-gcm", "password": "secret"},
			{"name": "日本HTTP", "protocol": "http", "host": "127.0.0.1", "port": 19004}
		]
	}`
	if err := os.WriteFile(jsonPath, []byte(rawJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	entries, pref, err := proxy.LoadFromFile(jsonPath)
	if err != nil {
		t.Fatalf("LoadFromFile json: %v", err)
	}
	if len(entries) != 2 || pref.Node.Name != "新加坡SS" || pref.SourceKind != "json" {
		t.Fatalf("unexpected parsed json entries: len=%d pref=%+v", len(entries), pref)
	}

	// 2. Standard Clash YAML proxies list
	yamlPath := filepath.Join(dir, "clash.yaml")
	rawYAML := "proxies:\n" +
		"  - {name: 香港AEAD, type: ss, server: 127.0.0.1, port: 8388, cipher: chacha20-ietf-poly1305, password: pass}\n" +
		"  - name: 美国SOCKS\n" +
		"    type: socks5\n" +
		"    server: 127.0.0.1\n" +
		"    port: 1080\n"
	if err := os.WriteFile(yamlPath, []byte(rawYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	yEntries, yPref, err := proxy.LoadFromFile(yamlPath)
	if err != nil {
		t.Fatalf("LoadFromFile yaml: %v", err)
	}
	if len(yEntries) != 2 || yPref.Node.Name != "香港AEAD" || yPref.SourceKind != "yaml" {
		t.Fatalf("unexpected parsed yaml entries: len=%d pref=%+v", len(yEntries), yPref)
	}
}

func TestStudioGenerateAndLLMModelsMock(t *testing.T) {
	tinyPNG := makeTinyPNG(t)
	b64PNG := base64.StdEncoding.EncodeToString(tinyPNG)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/models":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"id": "gpt-4.1-mini"},
					{"id": "gpt-image-2.6"},
				},
			})
		case "/v1/images/generations", "/v1/images/edits":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"b64_json": b64PNG},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// Test LLM /v1/models fetch.
	client := llm.NewClient(srv.URL+"/v1", "sk-test", nil)
	ids, err := client.FetchModels(context.Background())
	if err != nil {
		t.Fatalf("FetchModels: %v", err)
	}
	if len(ids) != 2 {
		t.Fatalf("expected 2 models, got %v", ids)
	}

	// Test Studio image generation + local output + history persistence.
	home := t.TempDir()
	outDir := filepath.Join(home, "studio", "outputs")
	res, err := studio.Generate(context.Background(), srv.URL+"/v1", "sk-test", outDir, studio.GenerateRequest{
		Model:          "gpt-image-2.6",
		Prompt:         "a minimal geometric icon",
		SizeMode:       "preset",
		PresetSize:     "1024x1024",
		Quality:        "high",
		BackgroundMode: studio.BackgroundOpaque,
		OutputFormat:   "png",
		Count:          1,
	}, nil)
	if err != nil {
		t.Fatalf("studio.Generate: %v", err)
	}
	if len(res.Images) != 1 {
		t.Fatalf("expected 1 generated image, got %d", len(res.Images))
	}
	if _, err := os.Stat(res.Images[0].Path); err != nil {
		t.Fatalf("expected saved PNG at %s: %v", res.Images[0].Path, err)
	}
	hist, err := studio.AppendHistory(home, studio.HistoryRecord{
		ID:        "h-1",
		Model:     res.Model,
		Prompt:    "a minimal geometric icon",
		Images:    res.Images,
		CreatedAt: time.Now(),
	})
	if err != nil || len(hist) != 1 {
		t.Fatalf("AppendHistory: len=%d err=%v", len(hist), err)
	}
}

func envMap(env []string) map[string]string {
	m := make(map[string]string, len(env))
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			m[k] = v
		}
	}
	return m
}

func TestTerminalEnvNoForcedLLMInjectionAndAgyGuard(t *testing.T) {
	home := t.TempDir()
	fakeUserHome := t.TempDir()

	cfg := config.DefaultConfig()
	cfg.BaseURL = "https://api.example-relay.test/v1"
	cfg.APIKey = "sk-test-relay-key"
	// Default: TerminalInjectLLM == false
	if err := config.Save(home, cfg); err != nil {
		t.Fatal(err)
	}

	app, err := uiapp.New(home)
	if err != nil {
		t.Fatalf("uiapp.New: %v", err)
	}
	defer app.Close()
	app.SetCLIUserHome(fakeUserHome)

	env, _ := app.BuildTerminalEnv(false)
	m := envMap(env)
	if m["AGY_CLI_DISABLE_AUTO_UPDATE"] != "1" {
		t.Fatalf("expected AGY_CLI_DISABLE_AUTO_UPDATE=1 to prevent agy background console stealing focus, got %q", m["AGY_CLI_DISABLE_AUTO_UPDATE"])
	}
	for _, forbidden := range []string{"OPENAI_API_KEY", "OPENAI_BASE_URL", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL"} {
		if _, exists := m[forbidden]; exists {
			t.Fatalf("expected %s NOT to be injected by default, got env=%v", forbidden, env)
		}
	}

	// Enable TerminalInjectLLM while local Claude OAuth credentials exist: OPENAI_* injected, ANTHROPIC_* still skipped.
	claudeDir := filepath.Join(fakeUserHome, ".claude")
	if err := os.MkdirAll(claudeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(claudeDir, ".credentials.json"), []byte(`{"claudeAiOauth":{"accessToken":"max-oauth"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.TerminalInjectLLM = true
	if err := config.Save(home, cfg); err != nil {
		t.Fatal(err)
	}
	app2, err := uiapp.New(home)
	if err != nil {
		t.Fatalf("uiapp.New (inject enabled + oauth): %v", err)
	}
	defer app2.Close()
	app2.SetCLIUserHome(fakeUserHome)
	env2, _ := app2.BuildTerminalEnv(false)
	m2 := envMap(env2)
	if m2["OPENAI_API_KEY"] != "sk-test-relay-key" || m2["OPENAI_BASE_URL"] != "https://api.example-relay.test/v1" {
		t.Fatalf("expected OPENAI_* injected when opt-in enabled, got %v", m2)
	}
	if _, exists := m2["ANTHROPIC_AUTH_TOKEN"]; exists {
		t.Fatalf("expected ANTHROPIC_AUTH_TOKEN skipped when ~/.claude/.credentials.json exists")
	}
	if _, exists := m2["ANTHROPIC_BASE_URL"]; exists {
		t.Fatalf("expected ANTHROPIC_BASE_URL skipped when ~/.claude/.credentials.json exists")
	}

	// Remove .credentials.json: opt-in injects both OPENAI_* and ANTHROPIC_*.
	_ = os.Remove(filepath.Join(claudeDir, ".credentials.json"))
	env3, _ := app2.BuildTerminalEnv(false)
	m3 := envMap(env3)
	if m3["ANTHROPIC_AUTH_TOKEN"] != "sk-test-relay-key" || m3["ANTHROPIC_BASE_URL"] != "https://api.example-relay.test" {
		t.Fatalf("expected ANTHROPIC_* injected when opt-in enabled and no local Claude OAuth, got %v", m3)
	}
}

func TestTerminalFontAndSizeCustomization(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.WorkspaceDir = ws
	if err := config.Save(home, cfg); err != nil {
		t.Fatal(err)
	}

	app, err := uiapp.New(home)
	if err != nil {
		t.Fatalf("uiapp.New: %v", err)
	}
	defer app.Close()

	tt := ui.NewTester(app.View, 1220, 780)
	if err := tt.Click("终端"); err != nil {
		t.Fatalf("click 终端: %v", err)
	}
	if !tt.HasText("A-") || !tt.HasText("13px") || !tt.HasText("A+") || !tt.HasText("字体") {
		t.Fatalf("expected terminal font zoom controls in toolbar, texts=%q", tt.Texts())
	}
	if err := tt.Click("A+"); err != nil {
		t.Fatalf("click A+: %v", err)
	}
	if !tt.HasText("14px") {
		t.Fatalf("expected terminal size updated to 14px after clicking A+, texts=%q", tt.Texts())
	}

	app.SetTerminalFont("JetBrains Mono, Consolas, monospace")
	app.SetTerminalFontSize(16)
	app.AdjustTerminalFontSize(2)
	reloaded, err := config.Load(home)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if reloaded.TerminalFont != "JetBrains Mono, Consolas, monospace" || reloaded.TerminalFontSize != 18 {
		t.Fatalf("expected persisted terminal font & size 18, got font=%q size=%v", reloaded.TerminalFont, reloaded.TerminalFontSize)
	}

	// Verify clamping and reset.
	app.SetTerminalFontSize(99)
	reloaded, _ = config.Load(home)
	if reloaded.TerminalFontSize != 28 {
		t.Fatalf("expected clamped max font size 28, got %v", reloaded.TerminalFontSize)
	}
	app.ResetTerminalFont()
	reloaded, _ = config.Load(home)
	if reloaded.TerminalFont != "" || reloaded.TerminalFontSize != 13 {
		t.Fatalf("expected reset terminal font & 13px, got font=%q size=%v", reloaded.TerminalFont, reloaded.TerminalFontSize)
	}

	// Verify settings page renders terminal font customization section.
	if err := tt.Click("大模型与主题设置"); err != nil {
		t.Fatalf("click 大模型与主题设置: %v", err)
	}
	if !tt.HasText("终端字体与字号") || !tt.HasText("Cascadia Mono") || !tt.HasText("JetBrains Mono") {
		t.Fatalf("expected terminal font settings card in settings view, texts=%q", tt.Texts())
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("untracked signal reads: %v", u)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Errorf("static effects: %v", se)
	}
}

func TestGlobalToggleHotkeySettings(t *testing.T) {
	home := t.TempDir()
	app, err := uiapp.New(home)
	if err != nil {
		t.Fatalf("uiapp.New: %v", err)
	}
	defer app.Close()

	// Default hotkey is Alt+M.
	cfg, err := config.Load(home)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if config.StringOr(cfg.ToggleHotkey, "") != "Alt+M" {
		t.Fatalf("expected default toggle hotkey Alt+M, got %q", config.StringOr(cfg.ToggleHotkey, ""))
	}

	// Applying a custom hotkey persists cleanly.
	if err := app.ApplyToggleHotkey("CmdOrCtrl+Alt+M"); err != nil {
		t.Fatalf("ApplyToggleHotkey: %v", err)
	}
	reloaded, err := config.Load(home)
	if err != nil || config.StringOr(reloaded.ToggleHotkey, "") != "CmdOrCtrl+Alt+M" {
		t.Fatalf("expected persisted hotkey CmdOrCtrl+Alt+M, got %q err=%v", config.StringOr(reloaded.ToggleHotkey, ""), err)
	}

	// Disabling hotkey persists empty string (does NOT revert to default Alt+M on reload).
	if err := app.ApplyToggleHotkey(""); err != nil {
		t.Fatalf("ApplyToggleHotkey disable: %v", err)
	}
	disabledCfg, err := config.Load(home)
	if err != nil || disabledCfg.ToggleHotkey == nil || *disabledCfg.ToggleHotkey != "" {
		t.Fatalf("expected persisted empty hotkey when disabled, got %+v err=%v", disabledCfg.ToggleHotkey, err)
	}

	// Verify UI renders the global hotkey controls cleanly.
	tt := ui.NewTester(app.View, 1220, 780)
	if err := tt.Click("大模型与主题设置"); err != nil {
		t.Fatalf("click 大模型与主题设置: %v", err)
	}
	if !tt.HasText("全局一键打开/最小化面板快捷键") || !tt.HasText("Alt+M（推荐）") || !tt.HasText("应用快捷键") {
		t.Fatalf("expected global hotkey settings UI, texts=%q", tt.Texts())
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("untracked signal reads: %v", u)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Errorf("static effects: %v", se)
	}
}

func TestTerminalSmartClipboardPaste(t *testing.T) {
	home := t.TempDir()
	app, err := uiapp.New(home)
	if err != nil {
		t.Fatalf("uiapp.New: %v", err)
	}
	defer app.Close()

	// 1. Plain text clipboard payload
	kind, payload, err := app.ResolveClipboardPastePayload(transfer.TextData("hello mcore"))
	if err != nil || kind != "text" || payload != "hello mcore" {
		t.Fatalf("expected text payload, got kind=%q payload=%q err=%v", kind, payload, err)
	}

	// 2. Copied files payload (path with spaces gets quoted cleanly)
	fPath := filepath.Join(t.TempDir(), "my file.txt")
	if err := os.WriteFile(fPath, []byte("demo"), 0o600); err != nil {
		t.Fatal(err)
	}
	fileData, err := transfer.FileData(fPath)
	if err != nil {
		t.Fatalf("transfer.FileData: %v", err)
	}
	kind, payload, err = app.ResolveClipboardPastePayload(fileData)
	if err != nil || kind != "files" || !strings.Contains(payload, "my file.txt") {
		t.Fatalf("expected files payload containing path, got kind=%q payload=%q err=%v", kind, payload, err)
	}

	// 3. Screenshot PNG payload -> saved locally under <home>/clipboard/ and returned as path
	pngBytes := makeTinyPNG(t)
	imgData := transfer.New(transfer.NewItem(transfer.Bytes(transfer.PNG, pngBytes)))
	kind, payload, err = app.ResolveClipboardPastePayload(imgData)
	if err != nil || kind != "image" {
		t.Fatalf("expected image payload, got kind=%q payload=%q err=%v", kind, payload, err)
	}
	savedPath := strings.Trim(payload, `'"`)
	rawSaved, err := os.ReadFile(savedPath)
	if err != nil || !bytes.Equal(rawSaved, pngBytes) {
		t.Fatalf("expected saved clipboard PNG at %q to match original bytes, err=%v", savedPath, err)
	}

	// 4. Verify terminal toolbar renders the one-click clipboard button cleanly
	tt := ui.NewTester(app.View, 1220, 780)
	if err := tt.Click("终端"); err != nil {
		t.Fatalf("click 终端: %v", err)
	}
	if !tt.HasText("📋 粘贴剪贴板") {
		t.Fatalf("expected clipboard paste button in terminal toolbar, texts=%q", tt.Texts())
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("untracked signal reads: %v", u)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Errorf("static effects: %v", se)
	}
}

func TestRememberedTerminalsAndResumeArgs(t *testing.T) {
	// 1. Verify ResumeArgs for all 3 AI CLIs
	if got := strings.Join(clitools.ResumeArgs(clitools.ToolAgy, true), " "); got != "--continue --dangerously-skip-permissions" {
		t.Fatalf("unexpected agy resume args: %q", got)
	}
	if got := strings.Join(clitools.ResumeArgs(clitools.ToolClaude, true), " "); got != "--continue --dangerously-skip-permissions" {
		t.Fatalf("unexpected claude resume args: %q", got)
	}
	if got := strings.Join(clitools.ResumeArgs(clitools.ToolCodex, true), " "); got != "--dangerously-bypass-approvals-and-sandbox resume --last" {
		t.Fatalf("unexpected codex resume args: %q", got)
	}

	// 2. Pin/remember a terminal tab, verify persistence across App restart, and reopen it cleanly
	home := t.TempDir()
	ws := filepath.Join(t.TempDir(), "my-project")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	app, err := uiapp.New(home)
	if err != nil {
		t.Fatalf("uiapp.New: %v", err)
	}
	tab := app.CreateTerminalTab(ws)
	rec, ok := app.RememberTerminalTab(tab, "主力项目-AGY", string(clitools.ToolAgy))
	if !ok || rec.ID == "" || rec.Name != "主力项目-AGY" || rec.CLITool != "agy" || !rec.Resume {
		t.Fatalf("RememberTerminalTab failed: ok=%v rec=%+v", ok, rec)
	}
	app.Close()

	// Reload from disk (simulating app/OS reboot)
	reloadedCfg, err := config.Load(home)
	if err != nil || len(reloadedCfg.SavedTerminals) != 1 || reloadedCfg.SavedTerminals[0].Name != "主力项目-AGY" {
		t.Fatalf("expected 1 persisted SavedTerminal after reload, got %+v err=%v", reloadedCfg.SavedTerminals, err)
	}

	app2, err := uiapp.New(home)
	if err != nil {
		t.Fatalf("uiapp.New (restarted): %v", err)
	}
	defer app2.Close()

	tt := ui.NewTester(app2.View, 1220, 780)
	if err := tt.Click("终端"); err != nil {
		t.Fatalf("click 终端: %v", err)
	}
	if !tt.HasText("★ 记忆终端 (1)") || !tt.HasText("★ 主力项目-AGY") || !tt.HasText("▶ 打开并续聊") {
		t.Fatalf("expected remembered terminal picker UI after restart, texts=%q", tt.Texts())
	}

	// Reopen remembered terminal and verify deduplication on second click
	opened := app2.OpenSavedTerminal(reloadedCfg.SavedTerminals[0], true)
	if opened == nil || app2.TerminalTabCount() != 1 {
		t.Fatalf("expected 1 reopened terminal tab, got count=%d", app2.TerminalTabCount())
	}
	openedAgain := app2.OpenSavedTerminal(reloadedCfg.SavedTerminals[0], true)
	if openedAgain == nil || openedAgain.ID != opened.ID || app2.TerminalTabCount() != 1 {
		t.Fatalf("expected reopening already-open remembered terminal to focus existing tab, count=%d", app2.TerminalTabCount())
	}

	// Delete remembered terminal and verify clean persistence
	app2.DeleteSavedTerminal(rec.ID)
	afterDel, _ := config.Load(home)
	if len(afterDel.SavedTerminals) != 0 {
		t.Fatalf("expected 0 saved terminals after delete, got %+v", afterDel.SavedTerminals)
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("untracked signal reads: %v", u)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Errorf("static effects: %v", se)
	}
}

func TestTerminalRenameAndReorder(t *testing.T) {
	home := t.TempDir()
	wsA := filepath.Join(t.TempDir(), "alpha")
	wsB := filepath.Join(t.TempDir(), "beta")
	_ = os.MkdirAll(wsA, 0o755)
	_ = os.MkdirAll(wsB, 0o755)

	app, err := uiapp.New(home)
	if err != nil {
		t.Fatalf("uiapp.New: %v", err)
	}
	defer app.Close()

	tabA := app.CreateTerminalTab(wsA)
	tabB := app.CreateTerminalTab(wsB)

	// Remember both tabs so rename & reorder sync can also be verified
	recA, okA := app.RememberTerminalTab(tabA, "后端A", string(clitools.ToolAgy))
	recB, okB := app.RememberTerminalTab(tabB, "前端B", string(clitools.ToolClaude))
	if !okA || !okB {
		t.Fatalf("expected both tabs remembered")
	}

	// 1. Live tab quick rename -> syncs remembered terminal name too
	app.RenameTerminalTab(tabA.ID, "主力后端A")
	if tabA.Title.Peek() != "主力后端A" {
		t.Fatalf("expected live tab renamed to 主力后端A, got %q", tabA.Title.Peek())
	}
	cfg1, _ := config.Load(home)
	foundRenamed := false
	for _, r := range cfg1.SavedTerminals {
		if r.ID == recA.ID && r.Name == "主力后端A" {
			foundRenamed = true
		}
	}
	if !foundRenamed {
		t.Fatalf("expected linked remembered terminal synced to 主力后端A, got %+v", cfg1.SavedTerminals)
	}

	// 2. Live tab reorder (move tabB left -> [tabB, tabA])
	app.MoveTerminalTab(tabB.ID, -1)
	titles := app.TerminalTabTitles()
	if len(titles) != 2 || titles[0] != "前端B" || titles[1] != "主力后端A" {
		t.Fatalf("expected reordered live tabs [前端B 主力后端A], got %+v", titles)
	}

	// 3. Remembered terminal rename -> syncs open live tab too
	app.RenameSavedTerminal(recB.ID, "主控前端B")
	if tabB.Title.Peek() != "主控前端B" {
		t.Fatalf("expected open tab synced to 主控前端B, got %q", tabB.Title.Peek())
	}

	// 4. Remembered terminal reorder persists to config.json (order was [recB, recA], move recA left -> [recA, recB])
	app.MoveSavedTerminal(recA.ID, -1)
	cfg2, _ := config.Load(home)
	if len(cfg2.SavedTerminals) != 2 || cfg2.SavedTerminals[0].ID != recA.ID || cfg2.SavedTerminals[1].ID != recB.ID {
		t.Fatalf("expected persisted remembered order [recA recB], got %+v", cfg2.SavedTerminals)
	}

	// 5. UI renders inline rename & move controls cleanly with no signal issues
	tt := ui.NewTester(app.View, 1220, 780)
	if err := tt.Click("终端"); err != nil {
		t.Fatalf("click 终端: %v", err)
	}
	if !tt.HasText("✎") || !tt.HasText("←") || !tt.HasText("→") {
		t.Fatalf("expected rename & reorder controls in terminal view, texts=%q", tt.Texts())
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("untracked signal reads: %v", u)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Errorf("static effects: %v", se)
	}
}

func TestQuickNotesFloatingWindowAndClipboardPaste(t *testing.T) {
	home := t.TempDir()
	app, err := uiapp.New(home)
	if err != nil {
		t.Fatalf("uiapp.New: %v", err)
	}
	defer app.Close()

	// 1. Default notes hotkey is Alt+N and custom hotkey persists cleanly.
	cfg, err := config.Load(home)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if config.StringOr(cfg.NotesHotkey, "") != "Alt+N" {
		t.Fatalf("expected default notes hotkey Alt+N, got %q", config.StringOr(cfg.NotesHotkey, ""))
	}
	if err := app.ApplyNotesHotkey("CmdOrCtrl+Alt+N"); err != nil {
		t.Fatalf("ApplyNotesHotkey: %v", err)
	}
	reloaded, err := config.Load(home)
	if err != nil || config.StringOr(reloaded.NotesHotkey, "") != "CmdOrCtrl+Alt+N" {
		t.Fatalf("expected persisted notes hotkey CmdOrCtrl+Alt+N, got %q err=%v", config.StringOr(reloaded.NotesHotkey, ""), err)
	}

	// 2. Paste both text and a screenshot PNG into the draft, then save locally.
	kind, cnt, err := app.PasteClipboardToNotesDraft(transfer.TextData("灵感：支持文字和截图本地速记"))
	if err != nil || kind != "text" || cnt != 1 {
		t.Fatalf("PasteClipboardToNotesDraft(text) failed: kind=%q cnt=%d err=%v", kind, cnt, err)
	}
	pngBytes := makeTinyPNG(t)
	imgData := transfer.New(transfer.NewItem(transfer.Bytes(transfer.PNG, pngBytes)))
	kind, cnt, err = app.PasteClipboardToNotesDraft(imgData)
	if err != nil || kind != "image" || cnt != 1 {
		t.Fatalf("PasteClipboardToNotesDraft(png) failed: kind=%q cnt=%d err=%v", kind, cnt, err)
	}

	note, err := app.SaveQuickNote()
	if err != nil || note.ID == "" || note.Text != "灵感：支持文字和截图本地速记" || len(note.Images) != 1 {
		t.Fatalf("SaveQuickNote failed: err=%v note=%+v", err, note)
	}

	// 3. Verify 100% local disk persistence under <home>/notes/ (notes.json + saved PNG bytes).
	savedImgBytes, err := os.ReadFile(note.Images[0])
	if err != nil || !bytes.Equal(savedImgBytes, pngBytes) {
		t.Fatalf("expected locally saved note PNG at %q to match original bytes, err=%v", note.Images[0], err)
	}
	expectedNotesDir := filepath.Clean(filepath.Join(home, "notes"))
	if realNotesDir, rerr := filepath.EvalSymlinks(expectedNotesDir); rerr == nil {
		expectedNotesDir = filepath.Clean(realNotesDir)
	}
	if !strings.HasPrefix(strings.ToLower(filepath.Clean(note.Images[0])), strings.ToLower(expectedNotesDir)) {
		t.Fatalf("expected note image strictly under local notes dir %q, got %q", expectedNotesDir, note.Images[0])
	}
	diskNotes, err := notes.NewStore(home).Load()
	if err != nil || len(diskNotes) != 1 || diskNotes[0].ID != note.ID {
		t.Fatalf("expected 1 persisted local note, got %+v err=%v", diskNotes, err)
	}

	// 4. Verify the floating notes window view renders cleanly with zero signal issues.
	nt := ui.NewTester(app.NotesWindowView, 430, 590)
	if !nt.HasText("📝 速记浮窗") || !nt.HasText("📋 粘贴图文") || !nt.HasText("保存记忆") || !nt.HasText("灵感：支持文字和截图本地速记") {
		t.Fatalf("expected quick notes floating UI elements and saved note, texts=%q", nt.Texts())
	}
	if u := nt.Untracked(); len(u) > 0 {
		t.Errorf("notes window untracked signal reads: %v", u)
	}
	if se := nt.StaticEffects(); len(se) > 0 {
		t.Errorf("notes window static effects: %v", se)
	}

	// 5. Verify main window sidebar exposes 📝 速记 button and settings exposes notes hotkey section.
	mt := ui.NewTester(app.View, 1220, 780)
	if !mt.HasText("📝 速记") {
		t.Fatalf("expected sidebar quick notes button, texts=%q", mt.Texts())
	}
	if err := mt.Click("大模型与主题设置"); err != nil {
		t.Fatalf("click 大模型与主题设置: %v", err)
	}
	if !mt.HasText("📝 浮窗速记本全局快捷键") || !mt.HasText("打开速记浮窗") {
		t.Fatalf("expected notes hotkey settings block, texts=%q", mt.Texts())
	}
	if u := mt.Untracked(); len(u) > 0 {
		t.Errorf("main window untracked signal reads: %v", u)
	}
	if se := mt.StaticEffects(); len(se) > 0 {
		t.Errorf("main window static effects: %v", se)
	}
}

func TestCLIMeshRegistrationAndTerminalDrawer(t *testing.T) {
	home := t.TempDir()
	fakeUserHome := t.TempDir()
	app, err := uiapp.New(home)
	if err != nil {
		t.Fatalf("uiapp.New: %v", err)
	}
	defer app.Close()

	app.SetCLIUserHome(fakeUserHome)

	// 1. One-click register CLI Mesh (MCP + shared Skill) into agy, claude, codex configs.
	app.RegisterCLIMesh()
	reg := climesh.DetectRegistration(fakeUserHome)
	if !reg.FullyRegistered() {
		t.Fatalf("expected all 3 CLIs registered with MCP + Skill, got %+v", reg)
	}

	// 2. Verify Terminal toolbar shows 🔗 CLI 互调 and opening it renders the orchestration drawer cleanly.
	tt := ui.NewTester(app.View, 1220, 780)
	if err := tt.Click("终端"); err != nil {
		t.Fatalf("click 终端: %v", err)
	}
	if !tt.HasText("🔗 CLI 互调 ✓") {
		t.Fatalf("expected registered CLI Mesh toggle badge in terminal toolbar, texts=%q", tt.Texts())
	}
	if err := tt.Click("🔗 CLI 互调 ✓"); err != nil {
		t.Fatalf("click 🔗 CLI 互调 ✓: %v", err)
	}
	if !tt.HasText("🔗 多模型 CLI 互调中心（MCP + Skill）") || !tt.HasText("一键启用三端互调") || !tt.HasText("▶ 派单") {
		t.Fatalf("expected CLI Mesh drawer UI after clicking toggle, texts=%q", tt.Texts())
	}

	// 3. Unregister cleanly and confirm detection reflects removal.
	app.UnregisterCLIMesh()
	afterUnreg := climesh.DetectRegistration(fakeUserHome)
	if afterUnreg.FullyRegistered() || afterUnreg.AgyMCP || afterUnreg.ClaudeMCP || afterUnreg.CodexMCP {
		t.Fatalf("expected CLI Mesh unregistered across all 3 CLIs, got %+v", afterUnreg)
	}

	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("untracked signal reads: %v", u)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Errorf("static effects: %v", se)
	}
}

func TestBackupProxyAutoFailover(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()
	proxiesDir := filepath.Join(ws, "proxies")
	if err := os.MkdirAll(proxiesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	listText := "# Primary and Backup test nodes\n" +
		"socks5://127.0.0.1:19101#主节点A\n" +
		"socks5://127.0.0.1:19102#备用节点B\n"
	if err := os.WriteFile(filepath.Join(proxiesDir, "failover.txt"), []byte(listText), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := config.DefaultConfig()
	cfg.WorkspaceDir = ws
	cfg.ProxyMode = string(proxy.ModeLocal)
	cfg.SOCKSListen = freeLoopbackAddr(t)
	cfg.HTTPListen = freeLoopbackAddr(t)
	cfg.PACListen = freeLoopbackAddr(t)
	if err := config.Save(home, cfg); err != nil {
		t.Fatal(err)
	}

	app, err := uiapp.New(home)
	if err != nil {
		t.Fatalf("uiapp.New: %v", err)
	}
	defer app.Close()

	entries := app.ProxyEntries()
	var primary, backup proxy.Entry
	for _, e := range entries {
		if e.Node.Name == "主节点A" {
			primary = e
		}
		if e.Node.Name == "备用节点B" {
			backup = e
		}
	}
	if primary.ID == "" || backup.ID == "" {
		t.Fatalf("expected primary & backup entries discovered, got %+v", entries)
	}

	// 1. Set backup proxy node -> auto-enables BackupAutoFailover and persists to config.json.
	app.SetBackupProxyNode(backup)
	app.SetBackupCheckInterval(15)
	savedCfg, err := config.Load(home)
	if err != nil || savedCfg.BackupNodeID != backup.ID || !savedCfg.BackupAutoFailover || savedCfg.BackupCheckIntervalSec != 15 {
		t.Fatalf("expected persisted backup proxy settings, got %+v err=%v", savedCfg, err)
	}

	// 2. Start primary proxy node in local mode.
	app.StartProxyEntry(primary)
	waitForActive := func(wantID string) {
		t.Helper()
		deadline := time.Now().Add(6 * time.Second)
		for time.Now().Before(deadline) {
			snap := app.ProxyManager().Snapshot()
			if snap.Running && snap.ActiveEntry != nil && snap.ActiveEntry.ID == wantID {
				return
			}
			time.Sleep(40 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for active proxy %q, current=%+v", wantID, app.ProxyManager().Snapshot())
	}
	waitForActive(primary.ID)

	// 3. Inject failing probe: 1st failure does NOT flap, 2nd consecutive failure triggers automatic failover to backup!
	app.SetProxyHealthProbe(func(_ context.Context, _ string) (time.Duration, int, error) {
		return 0, 0, errors.New("dial timeout")
	})
	healthy, switched := app.CheckActiveProxyHealthNow()
	if healthy || switched {
		t.Fatalf("expected 1st failed probe not to switch yet (anti-flap), got healthy=%v switched=%v", healthy, switched)
	}
	healthy, switched = app.CheckActiveProxyHealthNow()
	if healthy || !switched {
		t.Fatalf("expected 2nd consecutive failed probe to trigger auto-failover, got healthy=%v switched=%v", healthy, switched)
	}
	waitForActive(backup.ID)

	// 4. Verify UI renders backup proxy controls & active failover banner cleanly.
	tt := ui.NewTester(app.View, 1220, 780)
	if !tt.HasText("备用代理") || !tt.HasText("主代理不可用时自动切换") || !tt.HasText("切回主代理") || !tt.HasText("取消备用") {
		t.Fatalf("expected backup proxy & active failover banner in proxy view, texts=%q", tt.Texts())
	}

	// 5. One-click switch back to primary node works cleanly.
	app.SetProxyHealthProbe(func(_ context.Context, _ string) (time.Duration, int, error) {
		return 42 * time.Millisecond, 204, nil
	})
	app.SwitchBackToPrimaryProxy()
	waitForActive(primary.ID)

	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("untracked signal reads: %v", u)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Errorf("static effects: %v", se)
	}
}

func TestMemoryLibraryViewAndWebSync(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.WorkspaceDir = ws
	if err := config.Save(home, cfg); err != nil {
		t.Fatal(err)
	}

	app, err := uiapp.New(home)
	if err != nil {
		t.Fatalf("uiapp.New: %v", err)
	}
	defer app.Close()

	// Seed a workspace memory card directly through the engine
	_, err = app.MemoryEngine().UpsertCard(memory.MemoryCard{
		Scope:      memory.ScopeWorkspace,
		Workspace:  ws,
		Category:   memory.CategoryRule,
		Title:      "纯 Go 零 CGO 约束",
		Content:    "所有新增模块必须保证 CGO_ENABLED=0 可直接交叉编译。",
		Tags:       []string{"go", "build"},
		Pinned:     true,
		MCPVisible: true,
	})
	if err != nil {
		t.Fatalf("seed memory card failed: %v", err)
	}

	tt := ui.NewTester(app.View, 1280, 820)
	if err := tt.Click("记忆库"); err != nil {
		t.Fatalf("click 记忆库: %v", err)
	}
	if !tt.HasText("↻ 同步本地 CLI") || !tt.HasText("+ 新建记忆") || !tt.HasText("纯 Go 零 CGO 约束") {
		t.Fatalf("expected memory library toolbar & seeded card, texts=%q", tt.Texts())
	}

	// Open Chrome/Edge Web Sync pairing drawer
	if err := tt.Click("🌐 网页同步"); err != nil {
		t.Fatalf("click 🌐 网页同步: %v", err)
	}
	if !tt.HasText("Chrome / Edge 网页对话自动同步（MCore Memo 扩展）") || !tt.HasText("复制 Token") {
		t.Fatalf("expected web sync pairing panel, texts=%q", tt.Texts())
	}

	// Open New Memory Card drawer
	if err := tt.Click("+ 新建记忆"); err != nil {
		t.Fatalf("click + 新建记忆: %v", err)
	}
	if !tt.HasText("新建长期记忆卡片") || !tt.HasText("保存记忆卡片") {
		t.Fatalf("expected new card form, texts=%q", tt.Texts())
	}

	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("untracked signal reads in Memory Library: %v", u)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Errorf("static effects in Memory Library: %v", se)
	}
}

func TestProxyCustomRoutingRulesUIAndPersistence(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.WorkspaceDir = ws
	cfg.ProxyDirectDomains = []string{"example.com"}
	cfg.ProxyForceDomains = []string{"ip.cn"}
	if err := config.Save(home, cfg); err != nil {
		t.Fatal(err)
	}

	app, err := uiapp.New(home)
	if err != nil {
		t.Fatalf("uiapp.New: %v", err)
	}
	defer app.Close()

	tt := ui.NewTester(app.View, 1280, 820)
	if !tt.HasText("分流规则 (2)") {
		t.Fatalf("expected routing rules button with badge (2), texts=%q", tt.Texts())
	}
	if err := tt.Click("分流规则 (2)"); err != nil {
		t.Fatalf("click 分流规则: %v", err)
	}
	if !tt.HasText("自定义直连域名（DIRECT，自动匹配全部子域名）") || !tt.HasText("保存并立即生效") {
		t.Fatalf("expected custom routing rules panel open, texts=%q", tt.Texts())
	}
	if err := tt.Click("保存并立即生效"); err != nil {
		t.Fatalf("click 保存并立即生效: %v", err)
	}

	saved, err := config.Load(home)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if len(saved.ProxyDirectDomains) != 1 || saved.ProxyDirectDomains[0] != "example.com" {
		t.Fatalf("expected persisted ProxyDirectDomains=[example.com], got %v", saved.ProxyDirectDomains)
	}
	if len(saved.ProxyForceDomains) != 1 || saved.ProxyForceDomains[0] != "ip.cn" {
		t.Fatalf("expected persisted ProxyForceDomains=[ip.cn], got %v", saved.ProxyForceDomains)
	}

	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("untracked signal reads in Proxy Routing Rules: %v", u)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Errorf("static effects in Proxy Routing Rules: %v", se)
	}
}

func TestTerminalOpenCurrentDirButton(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.WorkspaceDir = ws
	if err := config.Save(home, cfg); err != nil {
		t.Fatal(err)
	}

	app, err := uiapp.New(home)
	if err != nil {
		t.Fatalf("uiapp.New: %v", err)
	}
	defer app.Close()

	var opened []string
	app.SetOpenPathHook(func(p string) error {
		opened = append(opened, p)
		return nil
	})

	tt := ui.NewTester(app.View, 1280, 820)
	if err := tt.Click("终端"); err != nil {
		t.Fatalf("click 终端: %v", err)
	}
	if !tt.HasText("打开当前目录") {
		t.Fatalf("expected 打开当前目录 button on terminal view, texts=%q", tt.Texts())
	}
	if err := tt.Click("打开当前目录"); err != nil {
		t.Fatalf("click 打开当前目录: %v", err)
	}
	if len(opened) != 1 || filepath.Clean(opened[0]) != filepath.Clean(ws) {
		t.Fatalf("expected opened dir %q, got %v", ws, opened)
	}

	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("untracked signal reads in Terminal Open Current Dir: %v", u)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Errorf("static effects in Terminal Open Current Dir: %v", se)
	}
}

func TestCleanCLIToolConfigAndTerminalEnvIsolation(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()
	fakeUserHome := t.TempDir()

	cfg := config.DefaultConfig()
	cfg.WorkspaceDir = ws
	cfg.BaseURL = "https://relay.example.com/v1"
	cfg.APIKey = "sk-mcore-relay-test"
	cfg.Model = "gpt-5-codex"
	cfg.TerminalInjectLLM = true
	if err := config.Save(home, cfg); err != nil {
		t.Fatal(err)
	}

	// Pre-populate MCore-managed Codex config + native ChatGPT OAuth auth.json.
	codexDir := filepath.Join(fakeUserHome, ".codex")
	if err := os.MkdirAll(codexDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codexDir, "config.toml"), []byte("# Managed by MCore\nmodel = \"gpt-5-codex\"\nmodel_provider = \"mcore_custom\"\n\n[model_providers.mcore_custom]\nbase_url = \"https://relay.example.com/v1\"\n\n[projects.\"/demo\"]\ntrust_level = \"trusted\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codexDir, "auth.json"), []byte(`{"OPENAI_API_KEY":"sk-relay","auth_mode":"chatgpt"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	app, err := uiapp.New(home)
	if err != nil {
		t.Fatalf("uiapp.New: %v", err)
	}
	defer app.Close()
	app.SetCLIUserHome(fakeUserHome)

	// Before clean: TerminalInjectLLM=true injects OPENAI_API_KEY.
	envBefore, _ := app.BuildTerminalEnv(false)
	hasOpenAI := false
	for _, kv := range envBefore {
		if strings.HasPrefix(kv, "OPENAI_API_KEY=") {
			hasOpenAI = true
		}
	}
	if !hasOpenAI {
		t.Fatalf("expected OPENAI_API_KEY injected before CleanCLIToolConfig, env=%v", envBefore)
	}

	// Clean Codex config -> strips MCore section and isolates built-in terminal env for Codex.
	app.CleanCLIToolConfig(clitools.ToolCodex)

	envAfter, _ := app.BuildTerminalEnv(false)
	for _, kv := range envAfter {
		if strings.HasPrefix(kv, "OPENAI_API_KEY=") || strings.HasPrefix(kv, "OPENAI_BASE_URL=") {
			t.Fatalf("expected OPENAI_* skipped after CleanCLIToolConfig(codex), got %q", kv)
		}
	}

	saved, err := config.Load(home)
	if err != nil {
		t.Fatal(err)
	}
	if len(saved.TermSkipCLIEnv) != 1 || saved.TermSkipCLIEnv[0] != "codex" {
		t.Fatalf("expected TermSkipCLIEnv=[codex], got %v", saved.TermSkipCLIEnv)
	}

	tt := ui.NewTester(app.View, 1280, 820)
	if err := tt.Click("大模型与主题设置"); err != nil {
		t.Fatalf("click settings: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("同步最新模型") && tt.HasText("清理配置") && tt.HasText("原生环境") {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if !tt.HasText("同步最新模型") || !tt.HasText("清理配置") || !tt.HasText("原生环境") {
		t.Fatalf("expected 同步最新模型 / 清理配置 / 原生环境 in settings CLI card, texts=%q", tt.Texts())
	}

	// Re-injecting relay clears the skip flag and restores terminal env injection.
	app.InjectCLIRelayConfig(clitools.ToolCodex)
	envRestored, _ := app.BuildTerminalEnv(false)
	hasRestored := false
	for _, kv := range envRestored {
		if kv == "OPENAI_API_KEY=sk-mcore-relay-test" {
			hasRestored = true
		}
	}
	if !hasRestored {
		t.Fatalf("expected OPENAI_API_KEY restored after InjectCLIRelayConfig, env=%v", envRestored)
	}

	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("untracked signal reads in CLI clean settings: %v", u)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Errorf("static effects in CLI clean settings: %v", se)
	}
}

func TestRememberedTerminalDeletedDirFriendlyGuard(t *testing.T) {
	home := t.TempDir()
	validDir := t.TempDir()
	deletedDir := filepath.Join(t.TempDir(), "removed-project")
	if err := os.MkdirAll(deletedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Remove the directory to simulate user deleting/moving a previously remembered project folder.
	if err := os.RemoveAll(deletedDir); err != nil {
		t.Fatal(err)
	}

	cfg := config.DefaultConfig()
	cfg.WorkspaceDir = validDir
	cfg.SavedTerminals = []config.SavedTerminal{
		{ID: "mem-deleted", Name: "已删项目", Dir: deletedDir, CLITool: "codex", Resume: true},
		{ID: "mem-valid", Name: "有效项目", Dir: validDir},
	}
	if err := config.Save(home, cfg); err != nil {
		t.Fatal(err)
	}

	app, err := uiapp.New(home)
	if err != nil {
		t.Fatalf("uiapp.New: %v", err)
	}
	defer app.Close()

	// 1. OpenSavedTerminal on deleted directory must NOT create a broken tab.
	if tab := app.OpenSavedTerminal(cfg.SavedTerminals[0], true); tab != nil {
		t.Fatalf("expected nil tab when opening saved terminal with deleted dir")
	}
	if app.TerminalTabCount() != 0 {
		t.Fatalf("expected 0 tabs after rejected deleted-dir OpenSavedTerminal, got %d", app.TerminalTabCount())
	}

	// 2. RestoreAllSavedTerminals restores only the valid entry and skips the deleted one.
	app.RestoreAllSavedTerminals()
	if app.TerminalTabCount() != 1 {
		t.Fatalf("expected 1 restored tab (valid dir only), got %d", app.TerminalTabCount())
	}

	// 3. Direct CreateTerminalTab on deleted directory renders friendly Chinese error + 3 recovery buttons.
	errTab := app.CreateTerminalTab(deletedDir)
	if errTab == nil || !strings.Contains(errTab.Err.Peek(), "工作目录不存在或已被删除") {
		t.Fatalf("expected friendly Chinese missing-dir error on tab, got %v", errTab)
	}

	tt := ui.NewTester(app.View, 1280, 820)
	if !tt.HasText("目录已删除") {
		t.Fatalf("expected 目录已删除 badge in remembered terminals drawer, texts=%q", tt.Texts())
	}
	if !tt.HasText("终端启动失败") || !tt.HasText("选择其他目录启动") || !tt.HasText("重试启动") || !tt.HasText("关闭此标签") {
		t.Fatalf("expected friendly PTY error panel with 3 action buttons, texts=%q", tt.Texts())
	}

	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("untracked signal reads in Deleted Dir Terminal Guard: %v", u)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Errorf("static effects in Deleted Dir Terminal Guard: %v", se)
	}
}

func TestProxySelectAndRemoveNodesAndSources(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()
	dropDir := t.TempDir()

	// 1. External workspace proxies/ file (must NEVER be deleted from disk when removed in UI).
	wsProxyDir := filepath.Join(ws, "proxies")
	if err := os.MkdirAll(wsProxyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	extFile := filepath.Join(wsProxyDir, "外部节点.txt")
	if err := os.WriteFile(extFile, []byte(sampleStandardProxyList("外部东京01", "127.0.0.1", 19101)), 0o644); err != nil {
		t.Fatal(err)
	}

	// 2. Imported subscription file with 3 nodes (copied into <home>/proxies/ on drop).
	dropFile := filepath.Join(dropDir, "自建订阅.txt")
	subContent := sampleStandardProxyList("日本01", "127.0.0.1", 19102) + "\n" +
		sampleStandardProxyList("日本02", "127.0.0.1", 19103) + "\n" +
		sampleStandardProxyList("新加坡03", "127.0.0.1", 19104)
	if err := os.WriteFile(dropFile, []byte(subContent), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := config.DefaultConfig()
	cfg.WorkspaceDir = ws
	cfg.AutoStartOnDrop = false
	if err := config.Save(home, cfg); err != nil {
		t.Fatal(err)
	}

	app, err := uiapp.New(home)
	if err != nil {
		t.Fatalf("uiapp.New: %v", err)
	}
	defer app.Close()

	app.HandleDroppedProxyFiles([]string{dropFile})
	if len(app.ProxyEntries()) != 4 {
		t.Fatalf("expected 4 total entries (1 external + 3 imported), got %d", len(app.ProxyEntries()))
	}

	// Switch back to "全部" so all 4 nodes are visible.
	tt := ui.NewTester(app.View, 1280, 820)
	if err := tt.Click("全部 (4)"); err != nil {
		t.Fatalf("click 全部 (4): %v", err)
	}

	// Multi-select 2 nodes from 自建订阅 and remove via toolbar "移除所选 (2)".
	for _, e := range app.ProxyEntries() {
		if e.Node.Name == "日本01" || e.Node.Name == "日本02" {
			app.ToggleProxyChecked(e.ID)
		}
	}
	tt.Frame()
	if !tt.HasText("移除所选 (2)") {
		t.Fatalf("expected 移除所选 (2) button after checking 2 nodes, texts=%q", tt.Texts())
	}
	if err := tt.Click("移除所选 (2)"); err != nil {
		t.Fatalf("click 移除所选 (2): %v", err)
	}
	if len(app.ProxyEntries()) != 2 {
		t.Fatalf("expected 2 remaining entries after batch removal, got %d", len(app.ProxyEntries()))
	}

	// Remove the last remaining node from 自建订阅 -> stored copy in <home>/proxies/ should be deleted cleanly.
	var lastSubID string
	for _, e := range app.ProxyEntries() {
		if e.Node.Name == "新加坡03" {
			lastSubID = e.ID
		}
	}
	if app.RemoveProxyNodes([]string{lastSubID}) != 1 {
		t.Fatalf("expected 1 node removed")
	}
	storedCopy := filepath.Join(proxy.ProxiesStoreDir(home), "自建订阅.txt")
	if _, err := os.Stat(storedCopy); !os.IsNotExist(err) {
		t.Fatalf("expected stored proxy copy %s deleted after all its nodes removed, stat err=%v", storedCopy, err)
	}
	if len(app.ProxyEntries()) != 1 {
		t.Fatalf("expected only external node remaining, got %d", len(app.ProxyEntries()))
	}

	// Remove external source group -> hidden in config, external file preserved on disk!
	if app.RemoveProxySource(extFile) != 1 {
		t.Fatalf("expected 1 node removed from external source")
	}
	if _, err := os.Stat(extFile); err != nil {
		t.Fatalf("external workspace file must NOT be deleted from disk: %v", err)
	}
	if len(app.ProxyEntries()) != 0 {
		t.Fatalf("expected 0 entries after removing external source, got %d", len(app.ProxyEntries()))
	}

	// Clicking "恢复隐藏 (1)" restores the external source immediately.
	tt.Frame()
	if !tt.HasText("恢复隐藏 (1)") {
		t.Fatalf("expected 恢复隐藏 (1) button, texts=%q", tt.Texts())
	}
	if err := tt.Click("恢复隐藏 (1)"); err != nil {
		t.Fatalf("click 恢复隐藏 (1): %v", err)
	}
	if len(app.ProxyEntries()) != 1 {
		t.Fatalf("expected external node restored after clicking 恢复隐藏, got %d", len(app.ProxyEntries()))
	}

	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("untracked signal reads in Proxy Select & Remove: %v", u)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Errorf("static effects in Proxy Select & Remove: %v", se)
	}
}

func TestOpsAgentDebugViewAndClientSettings(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()
	fakeUserHome := t.TempDir()

	const wantToken = "odmcp_test_secret_1234567890"
	var probeLatencyCalled bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mcp" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+wantToken {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var req struct {
			ID     any            `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if req.Method == "notifications/initialized" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "sess-ops-test")
		switch req.Method {
		case "initialize":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"protocolVersion": "2025-03-26",
					"serverInfo":      map[string]any{"name": "opsdock-mcp", "version": "1.2.0"},
				},
			})
		case "tools/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"tools": []map[string]any{
						{
							"name":        "list_servers",
							"description": "列出所有纳管远端 Agent 服务器",
							"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
						},
						{
							"name":        "exec_command",
							"description": "在远端 Agent 执行 Shell 诊断命令",
							"inputSchema": map[string]any{
								"type": "object",
								"properties": map[string]any{
									"target":  map[string]any{"type": "integer"},
									"command": map[string]any{"type": "string"},
								},
								"required": []string{"target", "command"},
							},
						},
						{
							"name":        "probe_latency",
							"description": "探测远端实例延迟",
							"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
						},
						{
							"name":        "get_host_overview",
							"description": "查看目标主机 CPU/内存/负载概览",
							"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
						},
					},
				},
			})
		case "tools/call":
			name, _ := req.Params["name"].(string)
			args, _ := req.Params["arguments"].(map[string]any)
			var text string
			switch name {
			case "list_servers":
				text = `[{"id":1,"name":"prod-sg-01","agent_id":"ag-sg01","public_ip":"203.0.113.10","os_name":"Ubuntu 24.04","arch":"amd64","group_name":"prod","online":true,"latency_ms":18,"agent_version":"0.9.3"},{"id":2,"name":"dev-jp-02","agent_id":"ag-jp02","public_ip":"203.0.113.20","os_name":"Debian 12","arch":"arm64","group_name":"dev","online":false,"latency_ms":0,"agent_version":"0.9.3"}]`
			case "exec_command":
				cmdStr, _ := args["command"].(string)
				b, _ := json.Marshal(map[string]any{
					"ok":        true,
					"exit_code": 0,
					"stdout":    "Linux prod-sg-01 6.8.0-generic (" + cmdStr + ")\n",
					"stderr":    "",
				})
				text = string(b)
			case "probe_latency":
				probeLatencyCalled = true
				text = `{"ok":true,"probed":2}`
			case "get_host_overview":
				text = `{"cpu_pct":12.5,"mem_pct":41.2,"load":"0.18 0.22 0.19"}`
			default:
				text = `{"ok":true}`
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"isError": false,
					"content": []map[string]any{{"type": "text", "text": text}},
				},
			})
		}
	}))
	defer srv.Close()

	// Seed existing mcore-cli-mesh in fake ~/.claude.json to verify sync preserves it.
	if err := os.WriteFile(filepath.Join(fakeUserHome, ".claude.json"), []byte(`{"mcpServers":{"mcore-cli-mesh":{"command":"MCore.exe","args":["--mcp-cli-mesh"]}}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := config.DefaultConfig()
	cfg.WorkspaceDir = ws
	cfg.OpsPanelURL = srv.URL
	cfg.OpsMCPToken = wantToken
	cfg.OpsUseProxy = config.BoolPtr(false)
	if err := config.Save(home, cfg); err != nil {
		t.Fatal(err)
	}

	app, err := uiapp.New(home)
	if err != nil {
		t.Fatalf("uiapp.New: %v", err)
	}
	defer app.Close()
	app.SetCLIUserHome(fakeUserHome)

	var autoStartCalls []bool
	var openedPath string
	app.SetOpenPathHook(func(p string) error {
		openedPath = p
		return nil
	})
	app.SetClientOpsHooks(
		func(on bool) error {
			autoStartCalls = append(autoStartCalls, on)
			return nil
		},
		func(enabled bool, addr string) error { return nil },
		func(ctx context.Context, proxyHTTP string) (clientops.ExitIPResult, error) {
			return clientops.ExitIPResult{
				IP:       "203.0.113.7",
				Location: "JP · Tokyo",
				ViaProxy: proxyHTTP != "",
				Millis:   42,
			}, nil
		},
	)

	// Use ample vertical height so all Settings cards stay in-viewport across Windows/macOS font metrics.
	tt := ui.NewTester(app.View, 1280, 4800)

	// 1. Proxy Workbench: Exit IP probe button works cleanly.
	if err := tt.Click("检测出口 IP"); err != nil {
		t.Fatalf("click 检测出口 IP: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("直连出口: 203.0.113.7") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !tt.HasText("直连出口: 203.0.113.7") {
		t.Fatalf("expected mocked exit IP readout, texts=%q", tt.Texts())
	}

	// 2. Settings: Auto-start, Git Global Proxy sync & Open config.json controls exist & work.
	if err := tt.Click("大模型与主题设置"); err != nil {
		t.Fatalf("click settings: %v", err)
	}
	if !tt.HasText("开机自启动（参考 OpsDock 客户端）") || !tt.HasText("代理运行时自动同步 Git 全局代理") {
		t.Fatalf("expected OpsDock-inspired client settings toggles, texts=%q", tt.Texts())
	}
	if err := tt.Click("打开配置文件"); err != nil {
		t.Fatalf("click 打开配置文件: %v", err)
	}
	if !strings.HasSuffix(filepath.ToSlash(openedPath), "/config.json") {
		t.Fatalf("expected config.json opened via hook, got %q", openedPath)
	}
	app.SetAutoStartEnabled(true)
	app.SetSyncGitProxyEnabled(true)
	tt.Frame()
	if len(autoStartCalls) != 1 || !autoStartCalls[0] {
		t.Fatalf("expected autoStartHook called with true, got %v", autoStartCalls)
	}
	reloadedOpsCfg, err := config.Load(home)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if !reloadedOpsCfg.AutoStart || !reloadedOpsCfg.SyncGitProxy {
		t.Fatalf("expected AutoStart and SyncGitProxy persisted, got %+v", reloadedOpsCfg)
	}

	// 3. Agent Debug Workbench: Connect, inspect remote servers, probe latency, exec command.
	if err := tt.Click("Agent 调试"); err != nil {
		t.Fatalf("click Agent 调试: %v", err)
	}
	if !tt.HasText("远端 Agent 调试台（OpsDock / MCP）") {
		t.Fatalf("expected Agent Debug topbar, texts=%q", tt.Texts())
	}
	if err := tt.Click("保存并连接"); err != nil {
		t.Fatalf("click 保存并连接: %v", err)
	}
	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("● 已连接 (2 台)") && tt.HasText("prod-sg-01") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !tt.HasText("● 已连接 (2 台)") || !tt.HasText("prod-sg-01") {
		t.Fatalf("expected connected remote servers list, texts=%q", tt.Texts())
	}

	if err := tt.Click("延迟探测"); err != nil {
		t.Fatalf("click 延迟探测: %v", err)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !probeLatencyCalled {
		tt.Frame()
		time.Sleep(15 * time.Millisecond)
	}
	if !probeLatencyCalled {
		t.Fatalf("expected probe_latency MCP tool to be called")
	}

	if err := tt.Click("执行命令"); err != nil {
		t.Fatalf("click 执行命令: %v", err)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("Linux prod-sg-01 6.8.0-generic") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !tt.HasText("Linux prod-sg-01 6.8.0-generic") {
		t.Fatalf("expected exec_command stdout in output panel, texts=%q", tt.Texts())
	}

	// 4. Generic MCP Tool Interactive Debugger tab.
	if err := tt.Click("MCP 工具交互调试器"); err != nil {
		t.Fatalf("click MCP 工具交互调试器: %v", err)
	}
	if err := tt.Click("get_host_overview"); err != nil {
		t.Fatalf("click get_host_overview tool: %v", err)
	}
	if err := tt.Click("执行工具"); err != nil {
		t.Fatalf("click 执行工具: %v", err)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText(`"cpu_pct":12.5`) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !tt.HasText(`"cpu_pct":12.5`) {
		t.Fatalf("expected get_host_overview result, texts=%q", tt.Texts())
	}

	// 5. Client MCP Snippet & One-Click CLI Sync tab.
	if err := tt.Click("客户端接入模板与 CLI 同步"); err != nil {
		t.Fatalf("click 客户端接入模板与 CLI 同步: %v", err)
	}
	if tt.HasText(wantToken) {
		t.Fatalf("expected MCP token masked by default in client snippet")
	}
	if err := tt.Click("显示明文 Token"); err != nil {
		t.Fatalf("click 显示明文 Token: %v", err)
	}
	if !tt.HasText(wantToken) {
		t.Fatalf("expected raw MCP token revealed after clicking 显示明文 Token")
	}
	if err := tt.Click("一键同步到本机 AI CLI"); err != nil {
		t.Fatalf("click 一键同步到本机 AI CLI: %v", err)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("已写入本机 CLI MCP 配置") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	rawClaude, err := os.ReadFile(filepath.Join(fakeUserHome, ".claude.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawClaude), "mcore-cli-mesh") || !strings.Contains(string(rawClaude), "opsdock") {
		t.Fatalf("expected both mcore-cli-mesh and opsdock in .claude.json, got %s", string(rawClaude))
	}

	if err := tt.Click("移除 CLI 同步"); err != nil {
		t.Fatalf("click 移除 CLI 同步: %v", err)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("已从以下 CLI 移除 opsdock MCP") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	rawClaudeAfter, err := os.ReadFile(filepath.Join(fakeUserHome, ".claude.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawClaudeAfter), "mcore-cli-mesh") || strings.Contains(string(rawClaudeAfter), "opsdock") {
		t.Fatalf("expected opsdock removed while preserving mcore-cli-mesh, got %s", string(rawClaudeAfter))
	}

	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("untracked signal reads in Ops Agent Debug & Client Settings: %v", u)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Errorf("static effects in Ops Agent Debug & Client Settings: %v", se)
	}
}
