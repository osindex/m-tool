package devtools

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestMirrorConfigApplyAndRestore(t *testing.T) {
	fakeHome := t.TempDir()

	// 1. npm mirror CN -> official
	if err := ApplyMirror(MirrorNPM, fakeHome, true, ""); err != nil {
		t.Fatalf("ApplyMirror npm CN: %v", err)
	}
	rawNPM, err := os.ReadFile(filepath.Join(fakeHome, ".npmrc"))
	if err != nil || !strings.Contains(string(rawNPM), NPMMirrorCN) {
		t.Fatalf("expected npmmirror in .npmrc, got %q err=%v", string(rawNPM), err)
	}
	if err := ApplyMirror(MirrorNPM, fakeHome, false, ""); err != nil {
		t.Fatalf("ApplyMirror npm official: %v", err)
	}
	rawNPM, _ = os.ReadFile(filepath.Join(fakeHome, ".npmrc"))
	if !strings.Contains(string(rawNPM), NPMOfficial) {
		t.Fatalf("expected official npm registry, got %q", string(rawNPM))
	}

	// 2. pip mirror CN -> clear
	if err := ApplyMirror(MirrorPip, fakeHome, true, ""); err != nil {
		t.Fatalf("ApplyMirror pip CN: %v", err)
	}
	if got := readPipIndexURL(fakeHome); !strings.Contains(got, "tuna.tsinghua") {
		t.Fatalf("expected TUNA pip mirror, got %q", got)
	}
	if err := ApplyMirror(MirrorPip, fakeHome, false, ""); err != nil {
		t.Fatalf("ApplyMirror pip clear: %v", err)
	}

	// 3. Homebrew mirror block add & clean removal
	if err := ApplyMirror(MirrorHomebrew, fakeHome, true, ""); err != nil {
		t.Fatalf("ApplyMirror brew CN: %v", err)
	}
	if got := readHomebrewMirror(fakeHome); !strings.Contains(got, "tuna.tsinghua") {
		t.Fatalf("expected TUNA homebrew bottle domain, got %q", got)
	}
	if err := ApplyMirror(MirrorHomebrew, fakeHome, false, ""); err != nil {
		t.Fatalf("ApplyMirror brew restore: %v", err)
	}
	if got := readHomebrewMirror(fakeHome); got != "" {
		t.Fatalf("expected cleared homebrew mirror, got %q", got)
	}
}

func TestDetectAllHostTools(t *testing.T) {
	tools := DetectAll("")
	if len(tools) < 6 {
		t.Fatalf("expected at least 6 tools, got %d", len(tools))
	}
	for _, st := range tools {
		t.Logf("devtool %-6s installed=%-5v inPATH=%-5v ver=%q path=%q", st.ID, st.Installed, st.InPATH, st.Version, st.BinaryPath)
	}
}

func TestCustomBindingAndWindowsAliasSkip(t *testing.T) {
	dir := t.TempDir()
	binName := "python"
	if runtime.GOOS == "windows" {
		binName = "python.exe"
	}
	fakePy := filepath.Join(dir, binName)
	if err := os.WriteFile(fakePy, []byte("stub"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Binding by file path works.
	st := DetectOneWithOverride(ToolPython, "", fakePy)
	if !st.Installed || !st.CustomBound || st.BinaryPath != fakePy {
		t.Fatalf("expected custom-bound python file, got %+v", st)
	}

	// Binding by directory also resolves python inside it.
	if got := ResolveBoundBinary(dir, []string{"python", "python3"}); got != fakePy {
		t.Fatalf("expected directory binding to resolve %q, got %q", fakePy, got)
	}
}
