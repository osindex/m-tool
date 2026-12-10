package clitools

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestDetectAgyInGeminiBin(t *testing.T) {
	fakeHome := t.TempDir()
	binDir := filepath.Join(fakeHome, ".gemini", "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	binName := "agy"
	if runtime.GOOS == "windows" {
		binName = "agy.exe"
	}
	expected := filepath.Join(binDir, binName)
	if err := os.WriteFile(expected, []byte("stub"), 0o755); err != nil {
		t.Fatal(err)
	}

	st := DetectOne(ToolAgy, fakeHome, true)
	if !st.Installed {
		t.Fatalf("expected agy detected in ~/.gemini/bin")
	}
	if st.BinaryPath == "" {
		t.Fatalf("expected non-empty BinaryPath")
	}

	// Verify Ego Lite skill detection under ~/.agents/skills/ego-browser/SKILL.md.
	skillDir := filepath.Join(fakeHome, ".agents", "skills", "ego-browser")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("# ego-browser\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	egoSt := DetectOne(ToolEgo, fakeHome, true)
	if !egoSt.Configured {
		t.Fatalf("expected ego-browser skill detected as Configured=true")
	}

	// Also log live detection on host for verification.
	for _, live := range DetectAll("") {
		t.Logf("host detect %s: installed=%v path=%q configured=%v", live.ID, live.Installed, live.BinaryPath, live.Configured)
	}
}

func TestLaunchArgsAutoApprove(t *testing.T) {
	if got := LaunchArgs(ToolCodex, false); len(got) != 0 {
		t.Fatalf("expected no args when autoApprove=false, got %v", got)
	}
	if got := LaunchArgs(ToolCodex, true); len(got) != 1 || got[0] != "--dangerously-bypass-approvals-and-sandbox" {
		t.Fatalf("unexpected codex auto-approve args: %v", got)
	}
	if got := LaunchArgs(ToolAgy, true); len(got) != 1 || got[0] != "--dangerously-skip-permissions" {
		t.Fatalf("unexpected agy auto-approve args: %v", got)
	}
	if got := LaunchArgs(ToolClaude, true); len(got) != 1 || got[0] != "--dangerously-skip-permissions" {
		t.Fatalf("unexpected claude auto-approve args: %v", got)
	}
}
