package uiapp

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/egoist/mygo/transfer"

	"mcore/internal/clitools"
	"mcore/internal/config"
)

func TestIsLargePasteTextAndPowerShellPromptDetection(t *testing.T) {
	if IsLargePasteText("short text") {
		t.Fatalf("short text should not trigger large paste")
	}
	if !IsLargePasteText(strings.Repeat("中", 1500)) {
		t.Fatalf("1500 CJK runes should trigger large paste")
	}
	if !IsLargePasteText(strings.Repeat("line\n", 20)) {
		t.Fatalf("20+ lines should trigger large paste")
	}

	if !isAtPowerShellPrompt("Windows PowerShell\nPS C:\\Users\\demo> ", "Windows PowerShell") {
		t.Fatalf("expected standard PS prompt recognized")
	}
	if isAtPowerShellPrompt("C:\\Users\\demo>", "Command Prompt") {
		t.Fatalf("cmd.exe prompt must NOT trigger PSReadLine Ctrl+V bypass")
	}
	if isAtPowerShellPrompt("PS C:\\Users\\demo> ", "claude") {
		t.Fatalf("claude TUI title must NOT trigger PSReadLine Ctrl+V bypass")
	}
	if isAtPowerShellPrompt("╭─ Claude Code ─╮\n> ", "Windows PowerShell") {
		t.Fatalf("AI CLI TUI prompt must NOT trigger PSReadLine Ctrl+V bypass")
	}
	if isAtPowerShellPrompt("PS C:\\Users\\demo> ssh prod-host", "Windows PowerShell") {
		t.Fatalf("foreground interactive ssh command must NOT trigger PSReadLine Ctrl+V bypass")
	}
	if !isAtPowerShellPrompt("PS C:\\Users\\demo> echo ", "Windows PowerShell") {
		t.Fatalf("normal PowerShell echo command prompt should allow PSReadLine Ctrl+V bypass")
	}
}

func TestPrepareTerminalTextPasteLargeFileAndForceRaw(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.WorkspaceDir = ws
	if err := config.Save(home, cfg); err != nil {
		t.Fatal(err)
	}
	app, err := New(home)
	if err != nil {
		t.Fatalf("uiapp.New: %v", err)
	}
	defer app.Close()

	// 1. Short text stays raw.
	mode, out, err := app.PrepareTerminalTextPaste(nil, "echo hello", false)
	if err != nil || mode != "raw" || out != "echo hello" {
		t.Fatalf("short text expected raw, got mode=%q out=%q err=%v", mode, out, err)
	}

	// 2. Large text (> 1500 chars) auto-saves to <HomeDir>/clipboard/paste-*.txt and returns path.
	big := strings.Repeat("这是一段用于测试大文本粘贴落盘优化的日志内容\n", 60)
	mode, out, err = app.PrepareTerminalTextPaste(nil, big, false)
	if err != nil || mode != "file" {
		t.Fatalf("large text expected file mode, got mode=%q out=%q err=%v", mode, out, err)
	}
	cleanPath := strings.Trim(out, `'"`)
	raw, rerr := os.ReadFile(cleanPath)
	if rerr != nil {
		t.Fatalf("expected saved paste file at %q: %v", cleanPath, rerr)
	}
	if string(raw) != big {
		t.Fatalf("saved paste content mismatch: got %d bytes, want %d bytes", len(raw), len(big))
	}
	if !strings.HasPrefix(filepath.Base(cleanPath), "paste-") || !strings.HasSuffix(cleanPath, ".txt") {
		t.Fatalf("unexpected paste file name: %q", cleanPath)
	}
	// Back-to-back pastes within the same millisecond must get unique filenames (never overwrite each other).
	mode2, out2, err2 := app.PrepareTerminalTextPaste(nil, big+"second", false)
	if err2 != nil || mode2 != "file" || strings.Trim(out2, `'"`) == cleanPath {
		t.Fatalf("expected unique filename for back-to-back paste, got first=%q second=%q err=%v", cleanPath, out2, err2)
	}

	// 3. forceRaw=true (Ctrl+Shift+V) forces raw text even when text is large.
	mode, out, err = app.PrepareTerminalTextPaste(nil, big, true)
	if err != nil || mode != "raw" || out != big {
		t.Fatalf("forceRaw expected raw mode, got mode=%q len=%d err=%v", mode, len(out), err)
	}

	// 4. Disabling TerminalLargePasteToFile keeps large text raw.
	app.setTermLargePasteToFile.Set(false)
	mode, out, err = app.PrepareTerminalTextPaste(nil, big, false)
	if err != nil || mode != "raw" || out != big {
		t.Fatalf("disabled auto-file expected raw mode, got mode=%q err=%v", mode, err)
	}
}

func TestResolveClipboardPastePayloadTextShortCircuitsImage(t *testing.T) {
	home := t.TempDir()
	app, err := New(home)
	if err != nil {
		t.Fatalf("uiapp.New: %v", err)
	}
	defer app.Close()

	// Clipboard containing BOTH plain text and PNG (common when copying from browser/Slack/Word).
	// Fast-path must return plain text immediately without saving a PNG file.
	d := transfer.New(transfer.NewItem(
		transfer.Bytes(transfer.Text, []byte("plain text wins")),
		transfer.Bytes(transfer.PNG, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}),
	))
	kind, payload, err := app.ResolveClipboardPastePayload(d)
	if err != nil || kind != "text" || payload != "plain text wins" {
		t.Fatalf("expected text fast-path, got kind=%q payload=%q err=%v", kind, payload, err)
	}
	if ents, _ := os.ReadDir(filepath.Join(home, "clipboard")); len(ents) > 0 {
		t.Fatalf("expected no PNG written when plain text present, got %d files", len(ents))
	}
}

func TestPostInstallBinaryDetectedAndInjectedIntoTerminalWithoutRestart(t *testing.T) {
	// Isolate from host PATH so DetectOne resolves the fake newly-installed binary under fakeUserHome/.gemini/bin.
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
	// Clear cached cliStatuses to simulate a tool installed AFTER MCore started.
	app.cliStatuses.Set(nil)

	// 1. BuildTerminalEnv must include ~/.gemini/bin using the exact PATH key casing from os.Environ()
	//    (so Windows Path=... is replaced in-place rather than shadowed by a duplicate PATH=...).
	wantKey, _ := currentProcessPathKV()
	env, _ := app.BuildTerminalEnv(false)
	var pathVal string
	var gotKey string
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && strings.EqualFold(k, "PATH") {
			gotKey = k
			pathVal = v
			break
		}
	}
	if gotKey != wantKey {
		t.Fatalf("expected BuildTerminalEnv to emit exact PATH key casing %q, got %q", wantKey, gotKey)
	}
	if !strings.Contains(strings.ToLower(pathVal), strings.ToLower(binDir)) {
		t.Fatalf("expected BuildTerminalEnv PATH to contain %q, got %q", binDir, pathVal)
	}
	if runtime.GOOS != "windows" && !isStandardSystemPathDir("/usr/bin") {
		t.Fatalf("expected /usr/bin recognized as standard system path dir on Unix")
	}

	// 2. buildCLICommand must dynamically locate fakeAgy even with stale empty cliStatuses,
	//    and emit an in-place PATH update + direct binary invocation (works in already-open tabs too).
	cmd := app.buildCLICommand(clitools.ToolAgy, false)
	if !strings.Contains(cmd, fakeAgy) {
		t.Fatalf("expected buildCLICommand to invoke resolved binary %q, got %q", fakeAgy, cmd)
	}
	if !strings.Contains(cmd, binDir) {
		t.Fatalf("expected buildCLICommand to inject %q into PATH in-place, got %q", binDir, cmd)
	}
	if !strings.Contains(cmd, "--dangerously-skip-permissions") {
		t.Fatalf("expected auto-approve flag preserved, got %q", cmd)
	}
}
