package uiapp

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mcore/internal/climesh"
)

func TestAppLiveTerminalBridge_SecurityInvariants(t *testing.T) {
	home := t.TempDir()
	wsRoot := t.TempDir()
	wsClaudeNamed := filepath.Join(wsRoot, "claude-demo")
	wsOther := t.TempDir()
	_ = os.MkdirAll(wsClaudeNamed, 0o755)

	app, err := New(home)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() {
		// Snapshot live PTY handles before Close so Windows ConPTY releases TempDir CWD locks cleanly before t.TempDir cleanup.
		var terms []<-chan struct{}
		for _, tab := range app.termTabs.Peek() {
			if tab != nil {
				if term := tab.Term.Peek(); term != nil {
					terms = append(terms, term.Done())
				}
			}
		}
		app.Close()
		deadline := time.After(2 * time.Second)
		for _, ch := range terms {
			select {
			case <-ch:
			case <-deadline:
				return
			}
		}
	}()

	// Seed two tabs in wsRoot (one in a folder named "claude-demo"!) and one tab in wsOther.
	tab1 := app.CreateTerminalTab(wsRoot)
	tab2 := app.CreateTerminalTab(wsClaudeNamed)
	tab3 := app.CreateTerminalTab(wsOther)
	if tab1 == nil || tab2 == nil || tab3 == nil {
		t.Fatalf("expected terminal tabs to be created")
	}

	// 1. Default isolation: NO tab is readable or writable by default, even when folder name contains "claude".
	if tab2.MeshShare.Peek() != climesh.TermSharePrivate {
		t.Fatalf("expected default MeshShare to be private, got %q", tab2.MeshShare.Peek())
	}
	caller1 := climesh.TermCallerContext{
		TerminalToken: tab1.Token,
		SessionRoot:   wsRoot,
		Hop:           0,
	}
	tabs, err := app.ListTerminals(caller1)
	if err != nil {
		t.Fatalf("ListTerminals with valid token: %v", err)
	}
	for _, info := range tabs {
		if info.ID == tab3.ID {
			t.Fatalf("workspace isolation breach: tab3 in other workspace %q was exposed to wsRoot caller", wsOther)
		}
		if info.ID == tab2.ID && (info.Readable || info.Writable || info.PreviewTail != "") {
			t.Fatalf("expected default-private tab2 (even in claude-demo dir) to be non-readable/non-writable with empty preview, got %+v", info)
		}
	}

	// 2. Spoofed token rejected & spoofed wide SessionRoot cannot escape caller's own tab directory
	if _, err := app.ListTerminals(climesh.TermCallerContext{TerminalToken: "fake", SessionRoot: wsRoot}); err == nil {
		t.Fatalf("expected spoofed terminal token to be rejected")
	}
	app.SetTerminalMeshShare(tab3.ID, climesh.TermShareAllow)
	spoofedWideCaller := climesh.TermCallerContext{
		TerminalToken: tab1.Token,
		SessionRoot:   filepath.Dir(wsRoot), // attacker tries widening root to parent temp dir containing wsOther
		Hop:           0,
	}
	wideTabs, err := app.ListTerminals(spoofedWideCaller)
	if err != nil {
		t.Fatalf("ListTerminals wide root: %v", err)
	}
	for _, info := range wideTabs {
		if info.ID == tab3.ID {
			t.Fatalf("workspace boundary bypass: widened SessionRoot exposed tab3 in %q", wsOther)
		}
	}
	app.SetTerminalMeshShare(tab3.ID, climesh.TermSharePrivate)

	// 3. Explicit read-only opt-in allows ReadTerminal but still blocks SendToTerminal; revoking immediately blocks mid-flight verification
	app.SetTerminalMeshShare(tab2.ID, climesh.TermShareRead)
	if _, _, err := app.ReadTerminal(caller1, tab2.ID, 20); err != nil {
		t.Fatalf("expected ReadTerminal to succeed after opting into read share: %v", err)
	}
	if _, err := app.SendToTerminal(context.Background(), caller1, climesh.TermSendRequest{
		Target:  tab2.ID,
		Message: "should be blocked on read-only tab",
	}); err == nil {
		t.Fatalf("expected SendToTerminal on read-only tab to fail")
	}
	// Verify post-grant revocation & CLI-exit raw-shell protection
	app.SetTerminalMeshShare(tab2.ID, climesh.TermShareAllow)
	if err := app.verifyLiveWriteAuthorized(caller1, tab2.ID, tab2.Term.Peek()); err != nil {
		t.Fatalf("expected verifyLiveWriteAuthorized to pass when allowed: %v", err)
	}
	app.SetTerminalMeshShare(tab2.ID, climesh.TermSharePrivate)
	if err := app.verifyLiveWriteAuthorized(caller1, tab2.ID, tab2.Term.Peek()); err == nil {
		t.Fatalf("expected verifyLiveWriteAuthorized to fail immediately after revocation")
	}
	if err := app.verifyLiveReadAuthorized(caller1, tab2.ID, tab2.Term.Peek()); err == nil {
		t.Fatalf("expected verifyLiveReadAuthorized to fail immediately after revocation")
	}
	if isEffectiveWritable(true, true, climesh.TermShareAllow, "claude", "pwsh.exe", "PS E:\\work\\vless\\app> ") {
		t.Fatalf("expected AI CLI grant to auto-revoke when tab exits back to raw PowerShell prompt")
	}

	// 4. Explicit allow opt-in + revocation on directory change / restart
	app.SetTerminalMeshShare(tab2.ID, climesh.TermShareAllow)
	app.cdTabToDir(tab2, wsOther)
	if tab2.MeshShare.Peek() != climesh.TermSharePrivate {
		t.Fatalf("expected cdTabToDir to revoke MeshShare back to private, got %q", tab2.MeshShare.Peek())
	}

	// 5. Restart rotates token and revokes sharing & sticky CLI tag
	oldTok := tab2.Token
	app.SetTerminalMeshShare(tab2.ID, climesh.TermShareAllow)
	tab2.CLITool.Set("claude")
	app.activeTermID.Set(tab2.ID)
	app.restartActiveTerminal()
	if tab2.Token == "" || tab2.Token == oldTok {
		t.Fatalf("expected restartActiveTerminal to rotate per-tab token")
	}
	if tab2.MeshShare.Peek() != climesh.TermSharePrivate || tab2.CLITool.Peek() != "" {
		t.Fatalf("expected restartActiveTerminal to revoke sharing & sticky CLI tag, got share=%q cli=%q", tab2.MeshShare.Peek(), tab2.CLITool.Peek())
	}

	// 6. Cross-tab cycle / mutual deadlock & 30s reciprocal ping-pong cooldown guard
	app.termBridgeMu.Lock()
	if err := app.reserveLiveSendLocked("term-1", "term-2", false); err != nil {
		app.termBridgeMu.Unlock()
		t.Fatalf("expected initial term-1 -> term-2 reservation to succeed: %v", err)
	}
	// While term-1 -> term-2 is active, term-2 -> term-1 (deadlock) AND term-2 -> term-3 (nested chain) MUST be rejected!
	if err := app.reserveLiveSendLocked("term-2", "term-1", false); err == nil || !strings.Contains(err.Error(), "禁止") {
		app.termBridgeMu.Unlock()
		t.Fatalf("expected reciprocal active deadlock term-2 -> term-1 to be rejected, got err=%v", err)
	}
	if err := app.reserveLiveSendLocked("term-2", "term-3", false); err == nil {
		app.termBridgeMu.Unlock()
		t.Fatalf("expected nested live chain term-2 -> term-3 while term-2 is active target to be rejected")
	}
	app.termBridgeMu.Unlock()

	// After term-1 -> term-2 finishes, immediate term-2 -> term-1 ping-pong MUST be blocked by 30s cooldown!
	app.releaseLiveSend("term-1", "term-2", false)
	app.termBridgeMu.Lock()
	errPingPong := app.reserveLiveSendLocked("term-2", "term-1", false)
	app.termBridgeMu.Unlock()
	if errPingPong == nil || !strings.Contains(errPingPong.Error(), "乒乓循环") {
		t.Fatalf("expected 30s reciprocal ping-pong cooldown to block term-2 -> term-1, got err=%v", errPingPong)
	}
}
