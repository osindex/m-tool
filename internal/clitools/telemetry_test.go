package clitools

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func strPtr(s string) *string { return &s }

func TestApplyTelemetryOptOutOwnershipSnapshotAndSafety(t *testing.T) {
	home := t.TempDir()

	// 1. Fresh home reports telemetry opt-out false; snapshot rollback restores absence cleanly.
	if DetectTelemetryOptOut(home) {
		t.Fatal("expected DetectTelemetryOptOut=false on empty home")
	}
	freshRes, err := ApplyTelemetryOptOut(home, true)
	if err != nil || !freshRes.Changed || freshRes.Snapshot == nil || freshRes.Snapshot.SettingsExisted {
		t.Fatalf("expected fresh ApplyTelemetryOptOut(true) with non-existent snapshot, got res=%+v err=%v", freshRes, err)
	}
	if err := RestoreClaudeConfigSnapshot(home, freshRes.Snapshot); err != nil {
		t.Fatalf("RestoreClaudeConfigSnapshot on fresh home: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".claude", claudeSettingsFile)); !os.IsNotExist(err) {
		t.Fatalf("expected settings.json removed after fresh snapshot rollback, stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".claude", telemetryStateFile)); !os.IsNotExist(err) {
		t.Fatalf("expected state file removed after fresh snapshot rollback, stat err=%v", err)
	}

	// 2. Pre-existing user privacy setting (DO_NOT_TRACK="1", DISABLE_TELEMETRY="custom") must be preserved on revert.
	claudeDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(claudeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(claudeDir, claudeSettingsFile)
	if err := os.WriteFile(cfgPath, []byte(`{"hooks":{"PreToolUse":[]},"env":{"CUSTOM_FLAG":"keep","DO_NOT_TRACK":"1","DISABLE_TELEMETRY":"custom"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := ApplyTelemetryOptOut(home, true)
	if err != nil {
		t.Fatalf("ApplyTelemetryOptOut(true): %v", err)
	}
	if !res.Changed || !DetectTelemetryOptOut(home) {
		t.Fatalf("expected telemetry opt-out enabled and detected, got res=%+v", res)
	}

	// 3. Simulate user manually editing DISABLE_ERROR_REPORTING="0" after MCore applied it.
	raw, _ := os.ReadFile(cfgPath)
	var root map[string]any
	_ = json.Unmarshal(raw, &root)
	envMap := root["env"].(map[string]any)
	envMap["DISABLE_ERROR_REPORTING"] = "0"
	edited, _ := json.MarshalIndent(root, "", "  ")
	_ = os.WriteFile(cfgPath, edited, 0o600)

	// Re-running Configure(ToolClaude) TWICE must persistently preserve user's manual edit ("0") via UserOverride.
	for i := 0; i < 2; i++ {
		if _, err := Configure(ToolClaude, home, SyncConfig{
			BaseURL:          "https://api.example.com/v1",
			APIKey:           "sk-test-key",
			Model:            "claude-sonnet-4-5",
			DisableTelemetry: true,
		}); err != nil {
			t.Fatalf("Configure(ToolClaude) round %d: %v", i+1, err)
		}
		raw, _ = os.ReadFile(cfgPath)
		root = nil
		_ = json.Unmarshal(raw, &root)
		envMap = root["env"].(map[string]any)
		if envMap["DISABLE_ERROR_REPORTING"] != "0" {
			t.Fatalf("round %d: expected Configure re-sync to preserve manual user edit DISABLE_ERROR_REPORTING=0, got %+v", i+1, envMap)
		}
	}

	// Commit failure inside ApplyTelemetryOptOutWithCommit must roll back BOTH files atomically.
	beforeSettings, _ := os.ReadFile(cfgPath)
	beforeState, _ := os.ReadFile(filepath.Join(claudeDir, telemetryStateFile))
	if _, err := ApplyTelemetryOptOutWithCommit(home, false, func() error {
		return os.ErrPermission
	}); err == nil {
		t.Fatal("expected error when commitFn fails")
	}
	afterSettings, _ := os.ReadFile(cfgPath)
	afterState, _ := os.ReadFile(filepath.Join(claudeDir, telemetryStateFile))
	if string(beforeSettings) != string(afterSettings) || string(beforeState) != string(afterState) {
		t.Fatal("expected byte-exact rollback of both settings.json and state file on commitFn failure")
	}

	// Explicit re-enable sets "1" while recording user's latest "0" as Prev so subsequent disable restores "0".
	if _, err := ApplyTelemetryOptOut(home, true); err != nil {
		t.Fatalf("re-ApplyTelemetryOptOut(true): %v", err)
	}
	resOff, err := ApplyTelemetryOptOut(home, false)
	if err != nil {
		t.Fatalf("ApplyTelemetryOptOut(false): %v", err)
	}
	if !resOff.Changed || DetectTelemetryOptOut(home) {
		t.Fatalf("expected telemetry opt-out reverted, got res=%+v", resOff)
	}
	raw, _ = os.ReadFile(cfgPath)
	root = nil
	_ = json.Unmarshal(raw, &root)
	envMap = root["env"].(map[string]any)
	if envMap["CUSTOM_FLAG"] != "keep" || envMap["DO_NOT_TRACK"] != "1" || envMap["DISABLE_TELEMETRY"] != "custom" || envMap["DISABLE_ERROR_REPORTING"] != "0" {
		t.Fatalf("expected exact user values restored, got %+v", envMap)
	}
	if _, exists := envMap["CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC"]; exists {
		t.Fatalf("expected MCore-added CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC deleted, got %+v", envMap)
	}

	// 4. Explicit env: null and non-object env MUST be rejected without overwriting.
	for _, bad := range []string{`{"env":null}`, `{"env":["not","an","object"]}`, `{corrupt`} {
		if err := os.WriteFile(cfgPath, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ApplyTelemetryOptOut(home, true); err == nil {
			t.Fatalf("expected error for settings.json=%s", bad)
		}
	}

	// 5. Corrupt or unauthorized-key telemetry state file MUST abort safely.
	if err := os.WriteFile(cfgPath, []byte(`{"env":{"ANTHROPIC_AUTH_TOKEN":"keep-secret"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(claudeDir, telemetryStateFile)
	for _, badState := range []string{
		"   \n",
		`{"managed":{"ANTHROPIC_AUTH_TOKEN":{"had_prev":false,"applied":"keep-secret"}}}`,
		`{"managed":{"DISABLE_TELEMETRY":{"had_prev":false,"prev":"stale","applied":"1"}}}`,
		`{"managed":{"DISABLE_TELEMETRY":{"had_prev":false,"applied":"wrong"}}}`,
		"{corrupt",
	} {
		if err := os.WriteFile(statePath, []byte(badState), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ApplyTelemetryOptOut(home, false); err == nil {
			t.Fatalf("expected error for malformed state=%s", badState)
		}
		if _, err := CleanConfig(ToolClaude, home); err == nil {
			t.Fatalf("expected CleanConfig error for malformed state=%s", badState)
		}
	}

	// 6. CleanConfig removes stale state file even when settings.json has no env, is whitespace-only, or is absent.
	for _, tc := range []struct {
		name      string
		content   *string
		stateJSON string
	}{
		{"no_env", strPtr(`{"hooks":{}}`), `{"managed":{"DISABLE_TELEMETRY":{"user_override":true}}}`},
		{"whitespace", strPtr("   \n\t "), `{"managed":{"DISABLE_TELEMETRY":{"user_override":true}}}`},
		{"absent_empty_managed", nil, `{"managed":{}}`},
	} {
		if tc.content == nil {
			_ = os.Remove(cfgPath)
		} else if err := os.WriteFile(cfgPath, []byte(*tc.content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(statePath, []byte(tc.stateJSON), 0o600); err != nil {
			t.Fatal(err)
		}
		cleanRes, err := CleanConfig(ToolClaude, home)
		if err != nil {
			t.Fatalf("%s: CleanConfig failed: %v", tc.name, err)
		}
		if !cleanRes.Changed {
			t.Fatalf("%s: expected CleanConfig.Changed=true", tc.name)
		}
		if _, statErr := os.Stat(statePath); !os.IsNotExist(statErr) {
			t.Fatalf("%s: expected state file removed, stat err=%v", tc.name, statErr)
		}
	}
}
