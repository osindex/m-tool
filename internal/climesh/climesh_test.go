package climesh

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mcore/internal/clitools"
)

func TestHopAndCycleGuardrails(t *testing.T) {
	// Hop 0 -> 1 allowed
	hop, chain, err := ValidateHopAndChain("agy", false, 0, 2, "codex")
	if err != nil || hop != 1 || chain != "codex->agy" {
		t.Fatalf("unexpected hop=%d chain=%q err=%v", hop, chain, err)
	}
	// Cycle codex -> agy -> codex blocked
	if _, _, err := ValidateHopAndChain("codex", false, 1, 2, "codex->agy"); err == nil {
		t.Fatalf("expected cycle codex->agy->codex to be rejected")
	}
	// Hop limit reached (2/2) blocked
	if _, _, err := ValidateHopAndChain("claude", false, 2, 2, "codex->agy"); err == nil {
		t.Fatalf("expected max hop 2/2 to be rejected")
	}
}

func TestExtractStructuredOutput(t *testing.T) {
	// 1. Single JSON (claude / agy)
	sum, cid := ExtractStructuredOutput(clitools.ToolClaude, `{"session_id":"sess-42","result":"修复完成"}`, "")
	if sum != "修复完成" || cid != "sess-42" {
		t.Fatalf("unexpected claude parse: sum=%q cid=%q", sum, cid)
	}
	// 2. NDJSON (codex exec --json)
	ndjson := "{\"type\":\"thread.started\",\"thread_id\":\"th-99\"}\n{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"单测全部通过\"}}\n"
	sum, cid = ExtractStructuredOutput(clitools.ToolCodex, ndjson, "")
	if sum != "单测全部通过" || cid != "th-99" {
		t.Fatalf("unexpected codex parse: sum=%q cid=%q", sum, cid)
	}
	// 3. Error JSON (agy error payload extracts clean error message instead of raw JSON)
	errJSON := `{"conversation_id":"c-err","status":"ERROR","response":"","error":"model not specified"}`
	sum, cid = ExtractStructuredOutput(clitools.ToolAgy, errJSON, "")
	if sum != "错误: model not specified" || cid != "c-err" {
		t.Fatalf("unexpected agy error parse: sum=%q cid=%q", sum, cid)
	}
	// 4. Stream-JSON readable formatting & ReadEvents
	if got := FormatStreamLine("stdout", `{"type":"item.completed","item":{"type":"agent_message","text":"构建成功"}}`); !strings.Contains(got, "构建成功") {
		t.Fatalf("unexpected FormatStreamLine: %q", got)
	}
	home := t.TempDir()
	mgr := NewManager(home, home)
	tDir := mgr.TaskDir("mesh-demo-1")
	_ = os.MkdirAll(tDir, 0o700)
	mgr.appendEvent(filepath.Join(tDir, "events.jsonl"), "start", "agy -p test")
	mgr.appendEvent(filepath.Join(tDir, "events.jsonl"), "stdout", `{"type":"assistant","text":"正在分析代码"}`)
	mgr.appendEvent(filepath.Join(tDir, "events.jsonl"), "done", "completed")
	evs := mgr.ReadEvents("mesh-demo-1", 50)
	if len(evs) != 3 || evs[0].Type != "start" || evs[2].Message != "completed" {
		t.Fatalf("unexpected ReadEvents: %+v", evs)
	}
}

func TestRegisterAndUnregisterAllCLIsPreservesExistingConfig(t *testing.T) {
	fakeHome := t.TempDir()
	mcoreHome := filepath.Join(fakeHome, ".mcore")

	// Seed preexisting user settings across all 3 CLIs to verify non-destructive merge.
	_ = os.MkdirAll(filepath.Join(fakeHome, ".gemini", "config"), 0o700)
	_ = os.WriteFile(filepath.Join(fakeHome, ".gemini", "config", "mcp_config.json"), []byte(`{"mcpServers":{"keep-me":{"command":"echo"}}}`), 0o600)
	_ = os.WriteFile(filepath.Join(fakeHome, ".claude.json"), []byte(`{"theme":"dark","mcpServers":{"existing":{"command":"node"}}}`), 0o600)
	_ = os.MkdirAll(filepath.Join(fakeHome, ".codex"), 0o700)
	_ = os.WriteFile(filepath.Join(fakeHome, ".codex", "config.toml"), []byte("model = \"gpt-6.2\"\n"), 0o600)

	st, err := RegisterAll(fakeHome, `C:\MCore\MCore.exe`, mcoreHome)
	if err != nil {
		t.Fatalf("RegisterAll: %v", err)
	}
	if !st.FullyRegistered() {
		t.Fatalf("expected FullyRegistered=true, got %+v", st)
	}

	// Verify existing configs are preserved
	rawAgy, _ := os.ReadFile(agyMCPPath(fakeHome))
	if !strings.Contains(string(rawAgy), `"keep-me"`) || !strings.Contains(string(rawAgy), MCPServerName) {
		t.Fatalf("unexpected agy mcp_config.json: %s", string(rawAgy))
	}
	rawClaude, _ := os.ReadFile(claudeMCPPath(fakeHome))
	if !strings.Contains(string(rawClaude), `"theme": "dark"`) || !strings.Contains(string(rawClaude), `"existing"`) || !strings.Contains(string(rawClaude), MCPServerName) {
		t.Fatalf("unexpected .claude.json: %s", string(rawClaude))
	}
	rawCodex, _ := os.ReadFile(codexConfigPath(fakeHome))
	if !strings.Contains(string(rawCodex), `model = "gpt-6.2"`) ||
		!strings.Contains(string(rawCodex), `[mcp_servers.mcore-cli-mesh]`) ||
		!strings.Contains(string(rawCodex), `env_vars = [`) ||
		!strings.Contains(string(rawCodex), `"MCORE_TERMINAL_TOKEN"`) ||
		!strings.Contains(string(rawCodex), `"MCORE_AGENT_HOP"`) {
		t.Fatalf("unexpected codex config.toml (must preserve model and allowlist MCORE env_vars): %s", string(rawCodex))
	}

	// Unregister removes only MCore entries & keeps user entries intact
	stAfter, err := UnregisterAll(fakeHome)
	if err != nil {
		t.Fatalf("UnregisterAll: %v", err)
	}
	if stAfter.AgyMCP || stAfter.ClaudeMCP || stAfter.CodexMCP || stAfter.AgySkill || stAfter.ClaudeSkill || stAfter.CodexSkill {
		t.Fatalf("expected all cleared after UnregisterAll, got %+v", stAfter)
	}
	rawCodexAfter, _ := os.ReadFile(codexConfigPath(fakeHome))
	if !strings.Contains(string(rawCodexAfter), `model = "gpt-6.2"`) || strings.Contains(string(rawCodexAfter), MCPServerName) {
		t.Fatalf("unexpected codex config.toml after unregister: %s", string(rawCodexAfter))
	}
}

func TestMCPStdioInitializeToolsListAndStatus(t *testing.T) {
	home := t.TempDir()
	mgr := NewManager(home, home)

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"cli_status","arguments":{}}}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	if err := ServeMCPStdio(context.Background(), mgr, strings.NewReader(input), &out); err != nil {
		t.Fatalf("ServeMCPStdio: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 JSON-RPC responses (notification omitted), got %d:\n%s", len(lines), out.String())
	}
	var listResp struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &listResp); err != nil || len(listResp.Result.Tools) != 11 {
		t.Fatalf("expected 11 MCP tools, got %+v err=%v", listResp.Result.Tools, err)
	}
}

func TestSecurityHardening_TaskIDTraversalAllowRepeatWorktreeAndConfigCorruption(t *testing.T) {
	// 1. Task ID path traversal & invalid chars must be rejected
	for _, bad := range []string{"", ".", "..", "../secret", `a\b`, "a/b", "mesh..1", "task with space", "-leading-dash"} {
		if err := ValidateTaskID(bad); err == nil {
			t.Fatalf("expected invalid task ID %q to be rejected", bad)
		}
	}
	if err := ValidateTaskID("mesh-123456-abcdef12"); err != nil {
		t.Fatalf("expected valid task ID to pass, err=%v", err)
	}

	home := t.TempDir()
	mgr := NewManager(home, home)
	defer mgr.Close()

	if dir := mgr.TaskDir("../outside"); dir != "" {
		t.Fatalf("expected empty TaskDir for traversal ID, got %q", dir)
	}
	if _, err := mgr.GetTask("../outside"); err == nil {
		t.Fatalf("expected GetTask to reject traversal ID")
	}
	if mgr.Cancel("../outside") {
		t.Fatalf("expected Cancel to reject traversal ID")
	}

	// 2. MCP tools/call rejects unknown allow_repeat field (cycle-bypass prevention)
	input := `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"cli_run","arguments":{"agent":"agy","prompt":"hi","allow_repeat":true}}}` + "\n"
	var out bytes.Buffer
	if err := ServeMCPStdio(context.Background(), mgr, strings.NewReader(input), &out); err != nil {
		t.Fatalf("ServeMCPStdio: %v", err)
	}
	if !strings.Contains(out.String(), `"isError":true`) {
		t.Fatalf("expected MCP cli_run to reject allow_repeat unknown field, got: %s", out.String())
	}

	// 3. Worktree=true in a non-git directory must fail fast rather than silently mutating main dir
	nonGit := t.TempDir()
	_, err := mgr.DispatchAsync(RunRequest{
		Agent:    "agy",
		Prompt:   "hello",
		Cwd:      nonGit,
		Worktree: true,
	})
	if err == nil || !strings.Contains(err.Error(), "worktree") {
		t.Fatalf("expected DispatchAsync with Worktree=true in non-git dir to fail fast, got err=%v", err)
	}

	// 4. Flag-like model / conversation_id injection must be rejected
	if _, err := mgr.DispatchAsync(RunRequest{Agent: "agy", Prompt: "hi", Model: "--dangerously-skip-permissions"}); err == nil {
		t.Fatalf("expected flag-like model to be rejected")
	}
	if _, err := mgr.DispatchAsync(RunRequest{Agent: "agy", Prompt: "hi", ConversationID: "-bad"}); err == nil {
		t.Fatalf("expected flag-like conversation_id to be rejected")
	}

	// 5. RegisterAll refuses to overwrite corrupted JSON & unclosed TOML marker
	badHome := t.TempDir()
	_ = os.MkdirAll(filepath.Join(badHome, ".gemini", "config"), 0o700)
	_ = os.WriteFile(filepath.Join(badHome, ".gemini", "config", "mcp_config.json"), []byte(`{corrupted`), 0o600)
	if _, err := RegisterAll(badHome, "mcore.exe", home); err == nil {
		t.Fatalf("expected RegisterAll to refuse corrupted mcp_config.json")
	}
	badCodexHome := t.TempDir()
	_ = os.MkdirAll(filepath.Join(badCodexHome, ".codex"), 0o700)
	_ = os.WriteFile(filepath.Join(badCodexHome, ".codex", "config.toml"), []byte("model = \"gpt-5\"\n"+codexBlockStart+"\n[mcp_servers.mcore-cli-mesh]\n"), 0o600)
	if _, err := RegisterAll(badCodexHome, "mcore.exe", home); err == nil {
		t.Fatalf("expected RegisterAll to refuse unclosed marker in config.toml")
	}
}
