package climesh

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestSanitizeTerminalMessage(t *testing.T) {
	// Must strip Ctrl+C (0x03), ESC (0x1b), NUL, DEL (0x7f), C1 controls AND collapse \r/\n/\t to single space
	// so unbracketed PTY paste can NEVER trigger premature Enter even when submit=false.
	raw := "你好\x03\x1b[31m世界\x00\x7f\r\n第二行\t缩进\u009b测试\n第三行"
	got := SanitizeTerminalMessage(raw)
	want := "你好[31m世界 第二行 缩进测试 第三行"
	if got != want {
		t.Fatalf("SanitizeTerminalMessage mismatch:\n got: %q\nwant: %q", got, want)
	}
	if strings.ContainsAny(got, "\r\n\t\x00\x03\x1b\x7f") {
		t.Fatalf("expected sanitized output to contain zero newlines/control chars, got %q", got)
	}
	if onlyCtrl := SanitizeTerminalMessage("\x03\x04\x1b\x00\r\n"); onlyCtrl != "" {
		t.Fatalf("expected control-only input to sanitize empty, got %q", onlyCtrl)
	}
	huge := strings.Repeat("字", maxTermMsgRunes+200)
	if len([]rune(SanitizeTerminalMessage(huge))) != maxTermMsgRunes {
		t.Fatalf("expected sanitized message capped at %d runes", maxTermMsgRunes)
	}
}

func TestIsPathWithinRoot(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "backend", "api")
	outside := t.TempDir()
	_ = os.MkdirAll(sub, 0o755)

	if !IsPathWithinRoot(root, root) {
		t.Fatalf("expected root to be within itself")
	}
	if !IsPathWithinRoot(sub, root) {
		t.Fatalf("expected sub %q to be within root %q", sub, root)
	}
	if IsPathWithinRoot(outside, root) {
		t.Fatalf("expected outside %q NOT to be within root %q", outside, root)
	}
	if IsPathWithinRoot("", root) || IsPathWithinRoot(root, "") {
		t.Fatalf("expected empty path/root to return false")
	}
}

func TestExtractTerminalDelta(t *testing.T) {
	// 0. Identical snapshots MUST return "" (never fabricate stale history on timeout).
	if got := ExtractTerminalDelta("ready\n\n", "ready\n"); got != "" {
		t.Fatalf("expected empty delta for identical snapshots, got %q", got)
	}

	// 1. Common prefix fast path
	before := "User: 分析登录接口\nAssistant: 正在检查 auth.go\n\n\n"
	after := "User: 分析登录接口\nAssistant: 正在检查 auth.go\nUser: 补充检查 JWT 过期\nAssistant: 已确认 exp 校验存在缺口\n\n"
	delta := ExtractTerminalDelta(before, after)
	if !strings.Contains(delta, "已确认 exp 校验存在缺口") || strings.Contains(delta, "正在检查 auth.go") {
		t.Fatalf("unexpected common-prefix delta: %q", delta)
	}

	// 2. Scrollback eviction + TUI bottom status bar + box-drawing separator redraw
	beforeTUI := strings.Join([]string{
		"",
		"old-line-1",
		"old-line-2",
		"old-line-3",
		"old-line-4",
		"old-line-5",
		"User: 检查缓存逻辑",
		"Assistant: Redis 键前缀是 cf:",
		"────────────────────────",
		"status: idle · 12% ctx",
	}, "\n")
	afterTUI := strings.Join([]string{
		"",
		"User: 检查缓存逻辑",
		"Assistant: Redis 键前缀是 cf:",
		"User: 确认下 TTL 是多少",
		"Assistant: 默认 TTL 是 300 秒",
		"────────────────────────",
		"status: idle · 15% ctx",
	}, "\n")
	deltaTUI := ExtractTerminalDelta(beforeTUI, afterTUI)
	if !strings.Contains(deltaTUI, "默认 TTL 是 300 秒") || strings.Contains(deltaTUI, "Redis 键前缀是 cf:") {
		t.Fatalf("expected TUI anchor delta to contain only new reply (skipping separator line), got: %q", deltaTUI)
	}
}

func TestResolveTerminalTargetAndDetectCLI(t *testing.T) {
	// DetectCLIHintFromTerminal is display-only and MUST ignore tab titles/directory names & screen output.
	if cli := DetectCLIHintFromTerminal("", "claude-demo", "pwsh.exe", "echo anthropic claude code"); cli != "" {
		t.Fatalf("expected dir/tab/screen text NOT to trigger CLI hint, got %q", cli)
	}
	if cli := DetectCLIHintFromTerminal("", "backend", "Claude Code", ""); cli != "claude" {
		t.Fatalf("expected claude from live OSC title, got %q", cli)
	}
	if cli := DetectCLIHintFromTerminal("codex", "shell", "", ""); cli != "codex" {
		t.Fatalf("expected codex from explicit launch tag, got %q", cli)
	}

	tabs := []LiveTerminalInfo{
		{ID: "term-1", Title: "codex-main", CLITool: "codex", Active: true, Alive: true, Writable: true, IsSelf: true},
		{ID: "term-2", Title: "backend-review", CLITool: "claude", Active: false, Alive: true, Writable: true, LiveTitle: "Claude Code"},
		{ID: "term-3", Title: "frontend-review", CLITool: "claude", Active: false, Alive: true, Writable: true},
		{ID: "term-4", Title: "term-99-notes", CLITool: "", Active: false, Alive: true, Writable: false},
	}

	// Case-insensitive self-skip
	if _, err := ResolveTerminalTarget(tabs, "TERM-1", "codex"); err == nil {
		t.Fatalf("expected codex lookup from TERM-1 to skip self")
	}
	// Ambiguous CLI match MUST error rather than guess
	if _, err := ResolveTerminalTarget(tabs, "term-1", "claude"); err == nil || !strings.Contains(err.Error(), "匹配到多个终端") {
		t.Fatalf("expected ambiguous claude lookup to error, got err=%v", err)
	}
	// Missing explicit term-ID MUST NOT fall back to substring title matching ("term-99-notes")
	if _, err := ResolveTerminalTarget(tabs, "term-1", "term-99"); err == nil {
		t.Fatalf("expected missing term-99 NOT to match title term-99-notes")
	}
	// Exact ID succeeds
	got, err := ResolveTerminalTarget(tabs, "term-1", "term-2")
	if err != nil || got.ID != "term-2" {
		t.Fatalf("expected exact term-2 match, got %+v err=%v", got, err)
	}
	// Unique substring match succeeds
	gotSub, err := ResolveTerminalTarget(tabs, "term-1", "backend")
	if err != nil || gotSub.ID != "term-2" {
		t.Fatalf("expected unique substring match term-2, got %+v err=%v", gotSub, err)
	}
}

func TestLooksLikeRawShellPromptAndPromptEcho(t *testing.T) {
	if !LooksLikeRawShellPrompt("pwsh.exe", "output\nPS E:\\work\\vless\\app> ") {
		t.Fatalf("expected PowerShell prompt to be detected as raw shell")
	}
	if !LooksLikeRawShellPrompt("Command Prompt", "done\nC:\\Users\\os>") {
		t.Fatalf("expected cmd.exe prompt to be detected as raw shell")
	}
	// Even if exited CLI left a stale "Claude Code" OSC window title, a PowerShell prompt MUST be detected!
	if !LooksLikeRawShellPrompt("Claude Code", "PS E:\\work\\vless\\app>") {
		t.Fatalf("expected PowerShell prompt with stale Claude Code OSC title to STILL be detected as raw shell")
	}
	if !IsOnlyPromptEcho("> 检查 auth.go 的逻辑", "检查 auth.go 的逻辑") {
		t.Fatalf("expected echoed prompt to be identified as echo-only")
	}
	if !IsOnlyPromptEcho("PS E:\\work> hello", "hello") {
		t.Fatalf("expected path-prefixed shell echo to be identified as echo-only")
	}
	if IsOnlyPromptEcho("> 检查 auth.go 的逻辑\n已检查完毕，发现两处空指针隐患并给出修复建议。", "检查 auth.go 的逻辑") {
		t.Fatalf("expected substantial reply NOT to be treated as echo-only")
	}
}

type mockTerminalBridge struct {
	mu      sync.Mutex
	tokens  map[string]string // token -> termID
	tabs    []LiveTerminalInfo
	screens map[string]string
	sent    []string
}

func (m *mockTerminalBridge) authCaller(caller TermCallerContext) (string, error) {
	if caller.IsInternalUI {
		return "mcore-ui", nil
	}
	id, ok := m.tokens[caller.TerminalToken]
	if !ok || id == "" {
		return "", fmt.Errorf("无效终端令牌")
	}
	return id, nil
}

func (m *mockTerminalBridge) ListTerminals(caller TermCallerContext) ([]LiveTerminalInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	callerID, err := m.authCaller(caller)
	if err != nil {
		return nil, err
	}
	out := make([]LiveTerminalInfo, 0, len(m.tabs))
	for _, t := range m.tabs {
		if !caller.IsInternalUI && !IsPathWithinRoot(t.Dir, caller.SessionRoot) {
			continue
		}
		cp := t
		cp.IsSelf = callerID != "" && strings.EqualFold(cp.ID, callerID)
		out = append(out, cp)
	}
	return out, nil
}

func (m *mockTerminalBridge) ReadTerminal(caller TermCallerContext, target string, tailLines int) (LiveTerminalInfo, string, error) {
	callerID, err := m.authCaller(caller)
	if err != nil {
		return LiveTerminalInfo{}, "", err
	}
	tabs, err := m.ListTerminals(caller)
	if err != nil {
		return LiveTerminalInfo{}, "", err
	}
	info, err := ResolveTerminalTarget(tabs, callerID, target)
	if err != nil {
		return LiveTerminalInfo{}, "", err
	}
	if !info.Readable {
		return info, "", fmt.Errorf("终端 %s 为隔离状态，禁止读取", info.ID)
	}
	m.mu.Lock()
	txt := m.screens[info.ID]
	m.mu.Unlock()
	return info, TailTerminalText(txt, tailLines), nil
}

func (m *mockTerminalBridge) SendToTerminal(ctx context.Context, caller TermCallerContext, req TermSendRequest) (TermSendResult, error) {
	callerID, err := m.authCaller(caller)
	if err != nil {
		return TermSendResult{}, err
	}
	clean := SanitizeTerminalMessage(req.Message)
	if clean == "" {
		return TermSendResult{}, fmt.Errorf("消息为空")
	}
	tabs, err := m.ListTerminals(caller)
	if err != nil {
		return TermSendResult{}, err
	}
	info, err := ResolveTerminalTarget(tabs, callerID, req.Target)
	if err != nil {
		return TermSendResult{}, err
	}
	if strings.EqualFold(info.ID, callerID) {
		return TermSendResult{}, fmt.Errorf("禁止向自身终端 %s 发送介入消息", info.ID)
	}
	if !info.Writable {
		return TermSendResult{}, fmt.Errorf("终端 %s 未授权写入", info.ID)
	}
	m.mu.Lock()
	m.sent = append(m.sent, info.ID+":"+clean)
	m.screens[info.ID] += "\nUser: " + clean + "\nClaude: 收到，已基于当前上下文更新方案。"
	m.mu.Unlock()
	return TermSendResult{
		TargetID:    info.ID,
		TargetTitle: info.Title,
		TargetCLI:   info.CLITool,
		Submitted:   true,
		Waited:      true,
		Settled:     true,
		Reply:       "Claude: 收到，已基于当前上下文更新方案。",
		DurationMs:  42,
	}, nil
}

func TestDaemonAndMCPLiveTerminalBridge(t *testing.T) {
	home := t.TempDir()
	ws, _ := os.Getwd()
	otherWS := t.TempDir()
	mgr := NewManager(home, home)
	defer mgr.Close()

	daemon, err := StartCoordinatorDaemon(mgr)
	if err != nil {
		t.Fatalf("StartCoordinatorDaemon: %v", err)
	}
	defer daemon.Close()

	const tok1 = "secret-term-1-token-hex"
	mock := &mockTerminalBridge{
		tokens: map[string]string{tok1: "term-1"},
		tabs: []LiveTerminalInfo{
			{ID: "term-1", Title: "codex-tab", Dir: ws, CLITool: "codex", ShareMode: TermShareAllow, Active: true, Alive: true, Readable: true, Writable: true},
			{ID: "term-2", Title: "claude-tab", Dir: ws, CLITool: "claude", ShareMode: TermShareAllow, Active: false, Alive: true, Readable: true, Writable: true},
			{ID: "term-3", Title: "raw-pwsh", Dir: ws, CLITool: "", ShareMode: TermSharePrivate, Active: false, Alive: true, Readable: false, Writable: false},
			{ID: "term-4", Title: "secret-other-repo", Dir: otherWS, CLITool: "agy", ShareMode: TermShareAllow, Active: false, Alive: true, Readable: true, Writable: true},
		},
		screens: map[string]string{
			"term-2": "User: 正在设计支付幂等表\nClaude: 建议用 (tenant_id, idempotency_key) 唯一索引",
			"term-4": "SECRET_KEY=top-secret",
		},
	}
	daemon.SetTerminalBridge(mock)

	// 1. Unauthenticated direct HTTP request to /v1/terminals must be rejected (401)
	resp, err := http.Get("http://" + daemon.Addr() + "/v1/terminals")
	if err != nil {
		t.Fatalf("http.Get: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated /v1/terminals, got %d", resp.StatusCode)
	}

	// 2. Spoofed / missing MCORE_TERMINAL_TOKEN must be rejected
	t.Setenv(EnvTerminalToken, "forged-token")
	var badTokOut bytes.Buffer
	if err := ServeMCPStdio(context.Background(), mgr, strings.NewReader(`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"term_list","arguments":{}}}`+"\n"), &badTokOut); err != nil {
		t.Fatalf("ServeMCPStdio forged token: %v", err)
	}
	if !strings.Contains(badTokOut.String(), `"isError":true`) {
		t.Fatalf("expected forged terminal token to be rejected, got: %s", badTokOut.String())
	}

	// 3. Background sub-worker (MCORE_AGENT_HOP=1) MUST be rejected from term_send
	t.Setenv(EnvTerminalToken, tok1)
	t.Setenv(EnvHop, "1")
	var hopOut bytes.Buffer
	if err := ServeMCPStdio(context.Background(), mgr, strings.NewReader(`{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"term_send","arguments":{"target":"claude","message":"hop escape"}}}`+"\n"), &hopOut); err != nil {
		t.Fatalf("ServeMCPStdio hop=1: %v", err)
	}
	if !strings.Contains(hopOut.String(), `"isError":true`) {
		t.Fatalf("expected MCORE_AGENT_HOP=1 term_send to be rejected, got: %s", hopOut.String())
	}

	// 4. Valid top-level interactive terminal (HOP=0, valid token)
	t.Setenv(EnvHop, "0")
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"term_list","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"term_read","arguments":{"target":"claude","tail_lines":50}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"term_send","arguments":{"target":"claude","message":"同时记得给退款单加状态机约束"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"term_send","arguments":{"target":"term-1","message":"self loop"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"term_send","arguments":{"target":"term-3","message":"rm -rf /"}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"term_read","arguments":{"target":"term-4"}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"term_send","arguments":{"target":"claude","message":"hi","evil_field":true}}}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	if err := ServeMCPStdio(context.Background(), mgr, strings.NewReader(input), &out); err != nil {
		t.Fatalf("ServeMCPStdio: %v", err)
	}

	byID := map[int]struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
	}{}
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var env struct {
			ID     int `json:"id"`
			Result struct {
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
				IsError bool `json:"isError"`
			} `json:"result"`
		}
		if err := json.Unmarshal([]byte(line), &env); err != nil {
			t.Fatalf("unmarshal response %q: %v", line, err)
		}
		byID[env.ID] = struct {
			Result struct {
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
				IsError bool `json:"isError"`
			} `json:"result"`
		}{Result: env.Result}
	}

	if len(byID) != 7 {
		t.Fatalf("expected 7 MCP responses, got %d:\n%s", len(byID), out.String())
	}
	if byID[1].Result.IsError || !strings.Contains(byID[1].Result.Content[0].Text, `"is_self": true`) || strings.Contains(byID[1].Result.Content[0].Text, "term-4") {
		t.Fatalf("unexpected term_list response (must include self & hide other-workspace term-4): %+v", byID[1])
	}
	if byID[2].Result.IsError || !strings.Contains(byID[2].Result.Content[0].Text, "支付幂等表") {
		t.Fatalf("unexpected term_read response: %+v", byID[2])
	}
	if byID[3].Result.IsError || !strings.Contains(byID[3].Result.Content[0].Text, "已基于当前上下文更新方案") {
		t.Fatalf("unexpected term_send response: %+v", byID[3])
	}
	if !byID[4].Result.IsError {
		t.Fatalf("expected self-send term-1 -> term-1 to fail, got: %+v", byID[4])
	}
	if !byID[5].Result.IsError {
		t.Fatalf("expected send to isolated shell term-3 to fail, got: %+v", byID[5])
	}
	if !byID[6].Result.IsError {
		t.Fatalf("expected cross-workspace read on term-4 to fail, got: %+v", byID[6])
	}
	if !byID[7].Result.IsError {
		t.Fatalf("expected unknown field evil_field to be rejected, got: %+v", byID[7])
	}
}
