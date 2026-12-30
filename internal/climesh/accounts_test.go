package climesh

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"mcore/internal/clitools"
)

const quotaErrorText = "generating and executing: transport error (ResourceExhausted, HTTP 429): Individual quota reached. " +
	"Please upgrade your subscription to increase your limits. Resets in 27m12s.: RESOURCE_EXHAUSTED (code 429)"

// TestMain lets the test binary stand in for the agy CLI: when it is started under the name "agy"
// it prints Antigravity-style stream-json frames instead of running tests.
func TestMain(m *testing.M) {
	name := strings.ToLower(filepath.Base(os.Args[0]))
	if strings.TrimSuffix(name, ".exe") == "agy" {
		os.Exit(fakeAgyMain())
	}
	os.Exit(m.Run())
}

func fakeAgyMain() int {
	home := os.Getenv("HOME")
	if runtime.GOOS == "windows" {
		home = os.Getenv("USERPROFILE")
	}
	account := "agy"
	if strings.HasSuffix(filepath.ToSlash(home), "cli-profiles/agy2") {
		account = "agy2"
	}
	ctl := os.Getenv("FAKE_AGY_DIR")
	var prompt, resumed string
	for i, arg := range os.Args {
		if i+1 >= len(os.Args) {
			break
		}
		switch arg {
		case "-p":
			prompt = os.Args[i+1]
		case "--conversation":
			resumed = os.Args[i+1]
		}
	}
	_ = os.WriteFile(filepath.Join(ctl, "prompt-"+account+".txt"), []byte(prompt), 0o600)
	_ = os.WriteFile(filepath.Join(ctl, "resumed-"+account+".txt"), []byte(resumed), 0o600)

	convID := "conv-" + account
	emit := func(v any) {
		raw, _ := json.Marshal(v)
		fmt.Println(string(raw))
	}
	emit(map[string]any{"event": "init", "conversation_id": convID, "init": map[string]any{"cwd": ".", "tools": []string{"run_command"}}})
	if _, err := os.Stat(filepath.Join(ctl, "exhausted-"+account)); err == nil {
		fmt.Fprintln(os.Stderr, "error: "+quotaErrorText)
		emit(map[string]any{"event": "result", "result": map[string]any{"conversation_id": convID, "status": "ERROR", "response": "", "error": quotaErrorText}})
		return 1
	}
	emit(map[string]any{"event": "step_update", "step_update": map[string]any{"conversation_id": convID, "step_type": "agent_response", "state": "ACTIVE", "text_delta": "working"}})
	emit(map[string]any{"event": "result", "result": map[string]any{"conversation_id": convID, "status": "SUCCESS", "response": "done by " + account}})
	return 0
}

// installFakeAgy puts a copy of the test binary named agy first on PATH and returns its control directory.
func installFakeAgy(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	name := "agy"
	if runtime.GOOS == "windows" {
		name = "agy.exe"
	}
	dst := filepath.Join(binDir, name)
	if os.Link(exe, dst) != nil {
		src, err := os.Open(exe)
		if err != nil {
			t.Fatal(err)
		}
		defer src.Close()
		out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o755)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(out, src); err != nil {
			t.Fatal(err)
		}
		if err := out.Close(); err != nil {
			t.Fatal(err)
		}
	}
	ctl := t.TempDir()
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_AGY_DIR", ctl)
	for _, k := range []string{EnvHop, EnvMaxHop, EnvChain, EnvCaller} {
		t.Setenv(k, "")
	}
	return ctl
}

func TestDetectQuotaExhausted(t *testing.T) {
	exhausted, resetIn := detectQuotaExhausted(quotaErrorText)
	if !exhausted || resetIn != 27*time.Minute+12*time.Second {
		t.Fatalf("individual quota: exhausted=%v resetIn=%v", exhausted, resetIn)
	}
	exhausted, resetIn = detectQuotaExhausted("transport error (ResourceExhausted, HTTP 429): 5-hour third-party usage limit reached. Switch to Gemini models or wait for your limit to reset. Resets in 4h45m25s.")
	if !exhausted || resetIn != 4*time.Hour+45*time.Minute+25*time.Second {
		t.Fatalf("5-hour limit: exhausted=%v resetIn=%v", exhausted, resetIn)
	}
	exhausted, resetIn = detectQuotaExhausted("Weekly quota exceeded. Resets in 2d3h.")
	if !exhausted || resetIn != 51*time.Hour {
		t.Fatalf("day-based reset: exhausted=%v resetIn=%v", exhausted, resetIn)
	}
	if exhausted, resetIn = detectQuotaExhausted("RESOURCE_EXHAUSTED (code 429)"); !exhausted || resetIn != 0 {
		t.Fatalf("no reset hint: exhausted=%v resetIn=%v", exhausted, resetIn)
	}
	for _, other := range []string{"model not specified", "step limit reached", "authentication failed or timed out", ""} {
		if exhausted, _ := detectQuotaExhausted(other); exhausted {
			t.Fatalf("%q must not count as quota exhaustion", other)
		}
	}
	if !detectSignedOut("Error: not signed in; run 'agy.exe login' to sign in") || detectSignedOut(quotaErrorText) {
		t.Fatalf("unexpected signed-out detection")
	}
}

func TestAntigravityEventEnvelopeParsing(t *testing.T) {
	out := strings.Join([]string{
		`{"event":"init","conversation_id":"13ecc232","init":{"cwd":"E:\\work","tools":["ask_permission"]}}`,
		`{"event":"step_update","step_update":{"conversation_id":"13ecc232","step_index":2,"state":"ACTIVE","step_type":"agent_response","text_delta":"ok"}}`,
		`{"event":"result","result":{"conversation_id":"13ecc232","status":"SUCCESS","response":"ok\n","num_turns":1}}`,
	}, "\n")
	sum, cid := ExtractStructuredOutput(clitools.ToolAgy, out, "")
	if sum != "ok" || cid != "13ecc232" {
		t.Fatalf("success envelope: sum=%q cid=%q", sum, cid)
	}
	if streamReportsError(out) {
		t.Fatalf("success envelope must not report an error")
	}

	failed := strings.Join([]string{
		`{"event":"init","conversation_id":"c-9","init":{"cwd":"."}}`,
		`{"event":"step_update","step_update":{"conversation_id":"c-9","step_type":"agent_response","text_delta":"partial answer"}}`,
		`{"event":"result","result":{"conversation_id":"c-9","status":"ERROR","response":"","error":"` + quotaErrorText + `"}}`,
	}, "\n")
	sum, cid = ExtractStructuredOutput(clitools.ToolAgy, failed, "")
	if !strings.HasPrefix(sum, "错误: ") || !strings.Contains(sum, "quota reached") || cid != "c-9" {
		t.Fatalf("error envelope: sum=%q cid=%q", sum, cid)
	}
	if !streamReportsError(failed) {
		t.Fatalf("error envelope must report an error")
	}
	term, isErr, txt, _ := isTerminalStreamJSONResult(`{"event":"result","result":{"conversation_id":"c-1","status":"SUCCESS","response":"done"}}`)
	if !term || isErr || txt != "done" {
		t.Fatalf("terminal envelope: term=%v isErr=%v txt=%q", term, isErr, txt)
	}
	if got := FormatStreamLine("stdout", `{"event":"step_update","step_update":{"step_type":"agent_response","text_delta":"正在分析"}}`); got != "正在分析" {
		t.Fatalf("unexpected step text: %q", got)
	}
	if supportsWarmStreamJSON(clitools.ToolAgy) || !supportsWarmStreamJSON(clitools.ToolClaude) {
		t.Fatalf("only claude runs on the warm stream-json pool")
	}
}

func TestResolveAgyAccountRouting(t *testing.T) {
	home := t.TempDir()
	mgr := NewManager(home, home)

	// Without an agy2 profile nothing changes for agy, and agy2 is refused with a setup hint.
	if got, err := mgr.resolveAgyAccount(clitools.ToolAgy, true); err != nil || got != clitools.ToolAgy {
		t.Fatalf("single account: got=%q err=%v", got, err)
	}
	if _, err := mgr.resolveAgyAccount(clitools.ToolAgy2, true); err == nil {
		t.Fatalf("expected agy2 to be refused before it is set up")
	}
	if tool, err := NormalizeAgent("AGY2"); err != nil || tool != clitools.ToolAgy2 || clitools.BaseTool(tool) != clitools.ToolAgy {
		t.Fatalf("unexpected agy2 normalization: tool=%q err=%v", tool, err)
	}

	if _, err := clitools.InitAgy2Profile(home, home); err != nil {
		t.Fatal(err)
	}
	if got, _ := mgr.resolveAgyAccount(clitools.ToolAgy, true); got != clitools.ToolAgy {
		t.Fatalf("fresh dual setup should start on agy, got %q", got)
	}
	if got, _ := mgr.resolveAgyAccount(clitools.ToolAgy2, true); got != clitools.ToolAgy2 {
		t.Fatalf("explicit agy2 should be honored, got %q", got)
	}

	// agy runs out: automatic routing moves to agy2 and stays there after agy recovers.
	mgr.markAgyCooldown(clitools.ToolAgy, 30*time.Minute, cooldownQuota)
	if got, _ := mgr.resolveAgyAccount(clitools.ToolAgy, false); got != clitools.ToolAgy {
		t.Fatalf("failover disabled must keep the requested account, got %q", got)
	}
	if got, _ := mgr.resolveAgyAccount(clitools.ToolAgy, true); got != clitools.ToolAgy2 {
		t.Fatalf("expected failover to agy2, got %q", got)
	}
	status := mgr.AgyAccounts()
	if !status.Agy2Ready || status.Active != "agy2" || !strings.Contains(status.Summary(), "agy "+cooldownQuota) {
		t.Fatalf("unexpected status: %+v summary=%q", status, status.Summary())
	}
	mgr.agyMu.Lock()
	st := mgr.loadAgyStateLocked()
	delete(st.Cooldowns, "agy")
	mgr.saveAgyStateLocked(st)
	mgr.agyMu.Unlock()
	if got, _ := NewManager(home, home).resolveAgyAccount(clitools.ToolAgy, true); got != clitools.ToolAgy2 {
		t.Fatalf("active account should persist across managers, got %q", got)
	}

	// agy2 runs out next: routing returns to agy. With both exhausted, the earlier recovery wins.
	mgr.markAgyCooldown(clitools.ToolAgy2, time.Hour, cooldownQuota)
	if got, _ := mgr.resolveAgyAccount(clitools.ToolAgy, true); got != clitools.ToolAgy {
		t.Fatalf("expected routing back to agy, got %q", got)
	}
	if got, _ := mgr.resolveAgyAccount(clitools.ToolAgy2, true); got != clitools.ToolAgy {
		t.Fatalf("explicit agy2 should yield while it is cooling, got %q", got)
	}
	mgr.markAgyCooldown(clitools.ToolAgy, 3*time.Hour, cooldownQuota)
	if got, _ := mgr.resolveAgyAccount(clitools.ToolAgy, true); got != clitools.ToolAgy2 {
		t.Fatalf("both exhausted: expected the sooner-recovering agy2, got %q", got)
	}

	// A signed-out hold is lifted once the user signs in again; quota holds are not.
	mgr.ClearAgyCooldowns()
	mgr.markAgyCooldown(clitools.ToolAgy2, signedOutCooldown, cooldownSignedOut)
	mgr.markAgyCooldown(clitools.ToolAgy, time.Hour, cooldownQuota)
	mgr.MarkAgySignedIn(clitools.ToolAgy2)
	mgr.MarkAgySignedIn(clitools.ToolAgy)
	status = mgr.AgyAccounts()
	if !status.Accounts[1].CoolingUntil.IsZero() || status.Accounts[0].CoolingUntil.IsZero() {
		t.Fatalf("unexpected cooldowns after sign-in: %+v", status.Accounts)
	}
}

func TestAgyQuotaFailoverEndToEnd(t *testing.T) {
	ctl := installFakeAgy(t)
	home := t.TempDir()
	work := t.TempDir()
	if _, err := clitools.InitAgy2Profile(home, home); err != nil {
		t.Fatal(err)
	}
	// What agy was doing before it ran out, as recorded in its own transcript.
	logDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", "conv-agy", ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		t.Fatal(err)
	}
	transcript := `{"type":"USER_INPUT","content":"把构建脚本改成增量编译","created_at":"2026-12-29T16:00:00Z"}` + "\n" +
		`{"type":"PLANNER_RESPONSE","content":"已改完 build.ps1 的前半部分","created_at":"2026-12-29T16:01:00Z"}` + "\n"
	if err := os.WriteFile(filepath.Join(logDir, "transcript.jsonl"), []byte(transcript), 0o600); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(home, home)
	defer mgr.Close()
	mgr.SetLimiterConfig(LimiterConfig{MaxConcurrent: 2, MaxPerAgent: 1, MinDispatchIntervalMs: 0})
	run := func(agent string) TaskRecord {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		rec, err := mgr.RunSync(ctx, RunRequest{Agent: agent, Prompt: "继续完成增量编译", Cwd: work, ReuseSession: true})
		if err != nil {
			t.Fatalf("RunSync(%s): %v", agent, err)
		}
		return rec
	}
	readCtl := func(name string) string {
		raw, _ := os.ReadFile(filepath.Join(ctl, name))
		return string(raw)
	}

	// 1. Both accounts healthy: agy runs the task itself.
	rec := run("agy")
	if rec.Status != StatusCompleted || rec.Account != "agy" || rec.FailoverFrom != "" || rec.Summary != "done by agy" || rec.ExecutionPath != "cold" {
		t.Fatalf("healthy run: %+v", rec)
	}

	// 2. agy hits its quota mid-task: agy2 takes over in a fresh conversation with a handoff note.
	if err := os.WriteFile(filepath.Join(ctl, "exhausted-agy"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	rec = run("agy")
	if rec.Status != StatusCompleted || rec.Account != "agy2" || rec.FailoverFrom != "agy" || rec.Summary != "done by agy2" || rec.ConversationID != "conv-agy2" {
		t.Fatalf("failover run: %+v", rec)
	}
	handoff := readCtl("prompt-agy2.txt")
	for _, want := range []string{"账号交接", "已改完 build.ps1 的前半部分", "继续完成增量编译"} {
		if !strings.Contains(handoff, want) {
			t.Fatalf("handoff prompt misses %q:\n%s", want, handoff)
		}
	}
	if got := readCtl("resumed-agy2.txt"); got != "" {
		t.Fatalf("agy2 must not resume agy's conversation, got %q", got)
	}
	if got := readCtl("resumed-agy.txt"); got != "conv-agy" {
		t.Fatalf("agy should have resumed its own cached conversation, got %q", got)
	}
	status := mgr.AgyAccounts()
	if status.Active != "agy2" || time.Until(status.Accounts[0].CoolingUntil) < 26*time.Minute {
		t.Fatalf("unexpected account status after failover: %+v", status)
	}
	events := mgr.ReadEvents(rec.ID, 50)
	sawSwitch := false
	for _, ev := range events {
		if strings.Contains(ev.Message, "自动切换到 agy2") {
			sawSwitch = true
		}
	}
	if !sawSwitch {
		t.Fatalf("expected a failover event in the task log: %+v", events)
	}

	// 3. While agy cools down, new agy tasks go straight to agy2 and continue its conversation.
	_ = os.Remove(filepath.Join(ctl, "prompt-agy.txt"))
	rec = run("agy")
	if rec.Status != StatusCompleted || rec.Account != "agy2" || rec.FailoverFrom != "" || rec.ExecutionPath != "resume" {
		t.Fatalf("routed run: %+v", rec)
	}
	if got := readCtl("prompt-agy.txt"); got != "" {
		t.Fatalf("agy must not be launched while it is cooling down")
	}
	if got := readCtl("prompt-agy2.txt"); got != "继续完成增量编译" {
		t.Fatalf("a directly routed task keeps its original prompt, got %q", got)
	}

	// 4. Both exhausted: the task fails once with the quota error instead of bouncing between accounts.
	if err := os.WriteFile(filepath.Join(ctl, "exhausted-agy2"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	rec = run("agy")
	if rec.Status != StatusFailed || rec.Account != "agy2" || !strings.Contains(rec.Summary, "quota reached") {
		t.Fatalf("both exhausted: %+v", rec)
	}
	if got := readCtl("prompt-agy.txt"); got != "" {
		t.Fatalf("a cooling account must not be retried")
	}
	// Running out of quota says nothing about a session, so both accounts keep theirs for later.
	if n := mgr.PoolHealth().CachedSessions; n != 2 {
		t.Fatalf("expected both accounts' sessions to stay cached after quota failures, got %d", n)
	}
}

func TestRegisterMirrorsIntoAgy2Profile(t *testing.T) {
	userHome := t.TempDir()
	mcoreHome := filepath.Join(userHome, ".mcore")
	if _, err := clitools.InitAgy2Profile(mcoreHome, userHome); err != nil {
		t.Fatal(err)
	}
	if _, err := RegisterAll(userHome, `C:\MCore\MCore.exe`, mcoreHome); err != nil {
		t.Fatal(err)
	}
	profile := clitools.Agy2Home(mcoreHome)
	skill, _, _ := skillPaths(profile)
	if !jsonHasMCPServer(agyMCPPath(profile), MCPServerName) || !fileNonEmpty(skill) {
		t.Fatalf("expected mesh MCP & skill inside the agy2 profile")
	}
	if err := UnregisterAgy2Profile(mcoreHome); err != nil {
		t.Fatal(err)
	}
	if jsonHasMCPServer(agyMCPPath(profile), MCPServerName) || fileNonEmpty(skill) {
		t.Fatalf("expected mesh MCP & skill removed from the agy2 profile")
	}
}

func TestMultiAccountRoutingAndRegistrationAcrossAllCLIs(t *testing.T) {
	userHome := t.TempDir()
	mcoreHome := filepath.Join(userHome, ".mcore")

	for _, id := range []clitools.ToolID{"agy2", "agy3", "claude2", "codex2"} {
		if _, err := clitools.InitAccountProfile(mcoreHome, userHome, id); err != nil {
			t.Fatalf("InitAccountProfile %s: %v", id, err)
		}
	}

	// NormalizeAgent supports numbered slots & aliases
	for _, tc := range []struct {
		in   string
		want clitools.ToolID
	}{
		{"agy3", "agy3"},
		{"antigravity3", "agy3"},
		{"claude2", "claude2"},
		{"claude-code2", "claude2"},
		{"codex2", "codex2"},
	} {
		got, err := NormalizeAgent(tc.in)
		if err != nil || got != tc.want {
			t.Fatalf("NormalizeAgent(%q): got=%q err=%v want=%q", tc.in, got, err, tc.want)
		}
	}

	// 3-account ring failover for agy (agy -> agy2 -> agy3 -> earliest recovery)
	mgr := NewManager(mcoreHome, userHome)
	mgr.markAccountCooldown("agy", 40*time.Minute, cooldownQuota)
	if got, err := mgr.resolveAccount("agy", true); err != nil || got != "agy2" {
		t.Fatalf("expected failover to agy2, got %q err=%v", got, err)
	}
	mgr.markAccountCooldown("agy2", 20*time.Minute, cooldownQuota)
	if got, err := mgr.resolveAccount("agy", true); err != nil || got != "agy3" {
		t.Fatalf("expected failover to agy3, got %q err=%v", got, err)
	}
	mgr.markAccountCooldown("agy3", 60*time.Minute, cooldownQuota)
	if got, err := mgr.resolveAccount("agy", true); err != nil || got != "agy2" {
		t.Fatalf("all 3 cooling: expected earliest recovery agy2, got %q err=%v", got, err)
	}

	// Independent routing for claude & codex
	mgr.markAccountCooldown("claude", 30*time.Minute, cooldownQuota)
	if got, err := mgr.resolveAccount("claude", true); err != nil || got != "claude2" {
		t.Fatalf("expected claude failover to claude2, got %q err=%v", got, err)
	}
	mgr.markAccountCooldown("codex", 30*time.Minute, cooldownQuota)
	if got, err := mgr.resolveAccount("codex", true); err != nil || got != "codex2" {
		t.Fatalf("expected codex failover to codex2, got %q err=%v", got, err)
	}
	if got := mgr.AllToolAccounts(); len(got) != 3 || got[0].ExtraCount != 2 || got[1].ExtraCount != 1 || got[2].ExtraCount != 1 {
		t.Fatalf("unexpected AllToolAccounts: %+v", got)
	}

	// RegisterAll mirrors MCP + Skill into agy2, agy3, claude2, codex2; UnregisterAllExtraProfiles removes all
	if _, err := RegisterAll(userHome, `C:\MCore\MCore.exe`, mcoreHome); err != nil {
		t.Fatalf("RegisterAll: %v", err)
	}
	c2Home := clitools.AccountHome(mcoreHome, "claude2")
	x2Home := clitools.AccountHome(mcoreHome, "codex2")
	a3Home := clitools.AccountHome(mcoreHome, "agy3")
	_, c2Skill, _ := skillPaths(c2Home)
	_, _, x2Skill := skillPaths(x2Home)
	a3Skill, _, _ := skillPaths(a3Home)
	if !jsonHasMCPServer(filepath.Join(c2Home, ".claude", ".claude.json"), MCPServerName) || !fileNonEmpty(c2Skill) {
		t.Fatalf("expected mesh MCP & skill in claude2 ($CLAUDE_CONFIG_DIR/.claude.json)")
	}
	if !tomlHasMCPServer(codexConfigPath(x2Home), MCPServerName) || !fileNonEmpty(x2Skill) {
		t.Fatalf("expected mesh MCP & skill in codex2")
	}
	if !jsonHasMCPServer(agyMCPPath(a3Home), MCPServerName) || !fileNonEmpty(a3Skill) {
		t.Fatalf("expected mesh MCP & skill in agy3")
	}

	// EvictAccountRuntime purges cached sessions and cooldowns for the evicted account
	k := makeSessionBucketKey("claude2", mcoreHome, "default", "", true, 1, 2, "claude2")
	mgr.storeSessionCache(k, "old-claude2-sess")
	mgr.markAccountCooldown("claude2", time.Hour, cooldownQuota)
	mgr.EvictAccountRuntime("claude2")
	if got := mgr.lookupSessionCache(k); got != "" {
		t.Fatalf("expected claude2 cached session evicted, got %q", got)
	}
	if st := mgr.ToolAccounts(clitools.ToolClaude); !st.Accounts[1].CoolingUntil.IsZero() {
		t.Fatalf("expected claude2 cooldown cleared after eviction, got %+v", st.Accounts[1])
	}

	if err := UnregisterAllExtraProfiles(mcoreHome); err != nil {
		t.Fatalf("UnregisterAllExtraProfiles: %v", err)
	}
	if jsonHasMCPServer(filepath.Join(c2Home, ".claude", ".claude.json"), MCPServerName) || fileNonEmpty(c2Skill) {
		t.Fatalf("expected claude2 mesh MCP & skill removed")
	}
	if tomlHasMCPServer(codexConfigPath(x2Home), MCPServerName) || fileNonEmpty(x2Skill) {
		t.Fatalf("expected codex2 mesh MCP & skill removed")
	}
	if jsonHasMCPServer(agyMCPPath(a3Home), MCPServerName) || fileNonEmpty(a3Skill) {
		t.Fatalf("expected agy3 mesh MCP & skill removed")
	}
}
