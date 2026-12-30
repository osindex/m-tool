//go:build unix

package clitools

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTelemetryRejectsSymlinksOnUnix(t *testing.T) {
	home := t.TempDir()
	claudeDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(claudeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "real.json")
	if err := os.WriteFile(target, []byte(`{"env":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(claudeDir, claudeSettingsFile)); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if _, err := ApplyTelemetryOptOut(home, true); err == nil {
		t.Fatal("expected symlink settings.json to be rejected")
	}
}
