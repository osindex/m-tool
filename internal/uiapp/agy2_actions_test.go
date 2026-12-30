package uiapp

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"mcore/internal/clitools"
)

func TestAgy2TerminalCommandScopesAccountEnv(t *testing.T) {
	t.Setenv("PATH", "")
	home := t.TempDir()
	fakeUserHome := t.TempDir()
	binDir := filepath.Join(fakeUserHome, ".gemini", "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	binName := "agy"
	if runtime.GOOS == "windows" {
		binName = "agy.exe"
	}
	fakeAgy := filepath.Join(binDir, binName)
	if err := os.WriteFile(fakeAgy, []byte("stub"), 0o700); err != nil {
		t.Fatal(err)
	}

	app, err := New(home)
	if err != nil {
		t.Fatalf("uiapp.New: %v", err)
	}
	defer app.Close()
	app.SetCLIUserHome(fakeUserHome)
	app.cliStatuses.Set(nil)

	profile := clitools.Agy2Home(home)
	primary := app.buildCLICommand(clitools.ToolAgy, false)
	second := app.buildCLICommand(clitools.ToolAgy2, false)
	if strings.Contains(primary, profile) {
		t.Fatalf("the primary account must run with the unmodified environment, got %q", primary)
	}
	for _, want := range []string{fakeAgy, profile, "--dangerously-skip-permissions"} {
		if !strings.Contains(second, want) {
			t.Fatalf("expected %q in the agy2 command, got %q", want, second)
		}
	}
	if runtime.GOOS == "windows" {
		if !strings.Contains(second, "'USERPROFILE' = ") || !strings.Contains(second, "finally {") {
			t.Fatalf("expected a scoped, self-restoring USERPROFILE override, got %q", second)
		}
	} else if !strings.Contains(second, "HOME='"+profile+"' ") {
		t.Fatalf("expected a per-command HOME override, got %q", second)
	}
	if login := app.buildCLIInvocation(clitools.ToolAgy2, []string{"login"}); !strings.Contains(login, profile) || !strings.Contains(login, " login") {
		t.Fatalf("unexpected agy2 login command: %q", login)
	}
	if cliToolBadgeLabel("agy2", true) != "agy2 续聊" || !isAICLITool(clitools.ToolAgy2) || isAICLITool(clitools.ToolEgo) {
		t.Fatalf("agy2 should be treated as a terminal AI CLI")
	}
}

func TestSummarizeAgyLogins(t *testing.T) {
	in := func(account string) clitools.AgyLogin { return clitools.AgyLogin{SignedIn: true, Account: account} }
	cases := []struct {
		name      string
		first     clitools.AgyLogin
		firstErr  error
		second    clitools.AgyLogin
		secondErr error
		wantOK    bool
		wantText  string
	}{
		{name: "two accounts", first: in("a@example.com"), second: in("b@example.com"), wantOK: true, wantText: "已分别登录"},
		{name: "same account", first: in("a@example.com"), second: in("A@Example.com"), wantText: "同一个账号"},
		{name: "second signed out", first: in("a@example.com"), wantText: "agy2 尚未登录"},
		{name: "primary signed out", second: in("b@example.com"), wantText: "主账号 agy 当前未登录"},
		{name: "probe failed", firstErr: errors.New("无法确认 agy 登录状态: timeout"), second: in("b@example.com"), wantText: "无法确认"},
	}
	for _, tc := range cases {
		msg, ok := summarizeAgyLogins(tc.first, tc.firstErr, tc.second, tc.secondErr)
		if ok != tc.wantOK || !strings.Contains(msg, tc.wantText) {
			t.Fatalf("%s: ok=%v msg=%q", tc.name, ok, msg)
		}
	}
}

func TestMultiAccountTerminalCommandsAndSummary(t *testing.T) {
	t.Setenv("PATH", "")
	home := t.TempDir()
	fakeUserHome := t.TempDir()
	binDir := filepath.Join(fakeUserHome, ".local", "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	for _, name := range []string{"claude", "codex"} {
		if err := os.WriteFile(filepath.Join(binDir, name+ext), []byte("stub"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", binDir)

	app, err := New(home)
	if err != nil {
		t.Fatalf("uiapp.New: %v", err)
	}
	defer app.Close()
	app.SetCLIUserHome(fakeUserHome)
	app.cliStatuses.Set(nil)

	c2Cmd := app.buildCLICommand("claude2", false)
	if !strings.Contains(c2Cmd, "CLAUDE_CONFIG_DIR") || !strings.Contains(c2Cmd, clitools.AccountHome(home, "claude2")) {
		t.Fatalf("expected isolated CLAUDE_CONFIG_DIR in claude2 command, got %q", c2Cmd)
	}
	x2Cmd := app.buildCLICommand("codex2", false)
	if !strings.Contains(x2Cmd, "CODEX_HOME") || !strings.Contains(x2Cmd, clitools.AccountHome(home, "codex2")) {
		t.Fatalf("expected isolated CODEX_HOME in codex2 command, got %q", x2Cmd)
	}
	if !isAICLITool("claude2") || !isAICLITool("codex3") || !isAICLITool("agy3") {
		t.Fatal("expected numbered extra slots recognized as AI CLI tools")
	}
	if cliToolBadgeLabel("claude2", true) != "claude2 续聊" || cliToolBadgeLabel("codex2", false) != "codex2" {
		t.Fatalf("unexpected badge labels")
	}

	msg, ok := summarizeMultiAccountLogins(clitools.ToolClaude, []accountProbeResult{
		{ID: "claude", Login: clitools.AccountLogin{SignedIn: true, Account: "a@example.com"}},
		{ID: "claude2", Login: clitools.AccountLogin{SignedIn: true, Account: "b@example.com"}},
		{ID: "claude3", Login: clitools.AccountLogin{SignedIn: true, Account: "c@example.com"}},
	})
	if !ok || !strings.Contains(msg, "共 3 个独立账号") {
		t.Fatalf("expected 3 distinct accounts OK, got ok=%v msg=%q", ok, msg)
	}
	msgDup, okDup := summarizeMultiAccountLogins(clitools.ToolClaude, []accountProbeResult{
		{ID: "claude", Login: clitools.AccountLogin{SignedIn: true, Account: "a@example.com"}},
		{ID: "claude2", Login: clitools.AccountLogin{SignedIn: true, Account: "b@example.com"}},
		{ID: "claude3", Login: clitools.AccountLogin{SignedIn: true, Account: "B@example.com"}},
	})
	if okDup || !strings.Contains(msgDup, "同一个账号") {
		t.Fatalf("expected duplicate detection across claude2 & claude3, got ok=%v msg=%q", okDup, msgDup)
	}

	// Verify POSIX env builder always emits all `-u KEY` flags BEFORE any `KEY=VALUE` assignment
	// (BSD/GNU env stops parsing options at the first NAME=VALUE argument).
	posixLine := formatPOSIXEnvInvocation([]string{
		"HOME=/tmp/p/claude2",
		"CLAUDE_CONFIG_DIR=/tmp/p/claude2/.claude",
		"CODEX_HOME=",
		"ANTHROPIC_AUTH_TOKEN=",
		"GOPATH=/Users/dev/go",
	}, "/usr/local/bin/claude", " auth login")
	idxSet := strings.Index(posixLine, "HOME=")
	idxUnset := strings.LastIndex(posixLine, "-u ")
	if idxSet < 0 || idxUnset < 0 || idxUnset > idxSet {
		t.Fatalf("all -u flags must precede every KEY=VALUE in POSIX env command, got: %q", posixLine)
	}
}
