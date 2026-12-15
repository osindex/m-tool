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

func TestConfigurePreservesOAuthAndAvoidsNonClaudeModelAndEnvKey(t *testing.T) {
	// 1. Codex without OAuth uses requires_openai_auth=true (not env_key="OPENAI_API_KEY").
	h1 := t.TempDir()
	cfgPath, err := Configure(ToolCodex, h1, SyncConfig{
		BaseURL: "https://api.example.test/v1",
		APIKey:  "sk-demo",
		Model:   "gpt-6.2-sol",
	})
	if err != nil {
		t.Fatalf("Configure codex: %v", err)
	}
	raw, _ := os.ReadFile(cfgPath)
	txt := string(raw)
	if contains(txt, `env_key = "OPENAI_API_KEY"`) {
		t.Fatalf("codex config.toml must not require OPENAI_API_KEY shell env var: %s", txt)
	}
	if !contains(txt, `requires_openai_auth = true`) {
		t.Fatalf("expected requires_openai_auth = true in codex config.toml: %s", txt)
	}

	// 2. Codex WITH ChatGPT OAuth in auth.json keeps existing config.toml untouched.
	h2 := t.TempDir()
	codexDir := filepath.Join(h2, ".codex")
	_ = os.MkdirAll(codexDir, 0o700)
	_ = os.WriteFile(filepath.Join(codexDir, "auth.json"), []byte(`{"auth_mode":"chatgpt","tokens":{"access_token":"tok"}}`), 0o600)
	origToml := "model = \"gpt-6.2-astra\"\n"
	_ = os.WriteFile(filepath.Join(codexDir, "config.toml"), []byte(origToml), 0o600)
	if _, err := Configure(ToolCodex, h2, SyncConfig{BaseURL: "https://api.example.test/v1", APIKey: "sk-demo", Model: "gpt-6.2-sol"}); err != nil {
		t.Fatalf("Configure codex with OAuth: %v", err)
	}
	afterOAuth, _ := os.ReadFile(filepath.Join(codexDir, "config.toml"))
	if string(afterOAuth) != origToml {
		t.Fatalf("expected existing ChatGPT OAuth codex config.toml preserved, got: %s", string(afterOAuth))
	}

	// 3. Claude without OAuth must NOT write non-Claude model (gpt-6.2-sol) into ANTHROPIC_MODEL.
	claudePath, err := Configure(ToolClaude, h1, SyncConfig{
		BaseURL: "https://api.example.test/v1",
		APIKey:  "sk-demo",
		Model:   "gpt-6.2-sol",
	})
	if err != nil {
		t.Fatalf("Configure claude: %v", err)
	}
	rawClaude, _ := os.ReadFile(claudePath)
	if contains(string(rawClaude), "gpt-6.2-sol") || contains(string(rawClaude), "ANTHROPIC_MODEL") {
		t.Fatalf("claude settings.json must not inject non-Claude model name: %s", string(rawClaude))
	}

	// 4. Claude WITH ~/.claude/.credentials.json OAuth must NOT overwrite ANTHROPIC_BASE_URL / ANTHROPIC_AUTH_TOKEN.
	claudeDir := filepath.Join(h2, ".claude")
	_ = os.MkdirAll(claudeDir, 0o700)
	_ = os.WriteFile(filepath.Join(claudeDir, ".credentials.json"), []byte(`{"claudeAiOauth":{"accessToken":"ok"}}`), 0o600)
	_ = os.WriteFile(filepath.Join(claudeDir, "settings.json"), []byte(`{"model":"opus"}`), 0o600)
	if _, err := Configure(ToolClaude, h2, SyncConfig{
		BaseURL: "https://api.example.test/v1",
		APIKey:  "sk-demo",
		Model:   "claude-opus-5-5",
	}); err != nil {
		t.Fatalf("Configure claude with OAuth: %v", err)
	}
	afterClaude, _ := os.ReadFile(filepath.Join(claudeDir, "settings.json"))
	if contains(string(afterClaude), "ANTHROPIC_BASE_URL") || contains(string(afterClaude), "ANTHROPIC_AUTH_TOKEN") || contains(string(afterClaude), "ANTHROPIC_MODEL") {
		t.Fatalf("expected native Claude OAuth settings preserved without ANTHROPIC_* hijack, got: %s", string(afterClaude))
	}

	// 5. Explicit ForceInject -> detects "oauth+hijacked", then RestoreOAuthConfig -> restores clean "oauth" for both Codex & Claude!
	if _, err := Configure(ToolCodex, h2, SyncConfig{
		BaseURL:     "https://api.relay.test/v1",
		APIKey:      "sk-relay",
		Model:       "gpt-6.2-sol",
		ForceInject: true,
	}); err != nil {
		t.Fatalf("ForceInject codex: %v", err)
	}
	if st := DetectOne(ToolCodex, h2, true); st.AuthMode != "oauth+hijacked" {
		t.Fatalf("expected codex AuthMode=oauth+hijacked after ForceInject, got %q (%q)", st.AuthMode, st.AuthDetail)
	}
	if _, _, err := RestoreOAuthConfig(ToolCodex, h2); err != nil {
		t.Fatalf("RestoreOAuthConfig codex: %v", err)
	}
	if st := DetectOne(ToolCodex, h2, true); st.AuthMode != "oauth" {
		t.Fatalf("expected codex AuthMode=oauth after restore, got %q (%q)", st.AuthMode, st.AuthDetail)
	}
	restoredCodex, _ := os.ReadFile(filepath.Join(codexDir, "config.toml"))
	if !contains(string(restoredCodex), `model = "gpt-6.2-astra"`) || contains(string(restoredCodex), "mcore_custom") {
		t.Fatalf("expected original codex config.toml restored cleanly, got: %s", string(restoredCodex))
	}

	if _, err := Configure(ToolClaude, h2, SyncConfig{
		BaseURL:     "https://api.relay.test/v1",
		APIKey:      "sk-relay",
		Model:       "gpt-6.2-sol",
		ForceInject: true,
	}); err != nil {
		t.Fatalf("ForceInject claude: %v", err)
	}
	if st := DetectOne(ToolClaude, h2, true); st.AuthMode != "oauth+hijacked" {
		t.Fatalf("expected claude AuthMode=oauth+hijacked after ForceInject, got %q (%q)", st.AuthMode, st.AuthDetail)
	}
	if _, _, err := RestoreOAuthConfig(ToolClaude, h2); err != nil {
		t.Fatalf("RestoreOAuthConfig claude: %v", err)
	}
	if st := DetectOne(ToolClaude, h2, true); st.AuthMode != "oauth" {
		t.Fatalf("expected claude AuthMode=oauth after restore, got %q (%q)", st.AuthMode, st.AuthDetail)
	}
	restoredClaude, _ := os.ReadFile(filepath.Join(claudeDir, "settings.json"))
	if contains(string(restoredClaude), "ANTHROPIC_BASE_URL") || contains(string(restoredClaude), "ANTHROPIC_AUTH_TOKEN") || !contains(string(restoredClaude), `"model": "opus"`) {
		t.Fatalf("expected claude OAuth restored while preserving user model key, got: %s", string(restoredClaude))
	}
}

func TestSecurityHardening_OAuthIsolationCorruptJSONAndTOMLPreservation(t *testing.T) {
	// 1. ForceInject with missing APIKey must be rejected when OAuth is present (Codex & Claude)
	h := t.TempDir()
	codexDir := filepath.Join(h, ".codex")
	_ = os.MkdirAll(codexDir, 0o700)
	_ = os.WriteFile(filepath.Join(codexDir, "auth.json"), []byte(`{"auth_mode":"chatgpt","tokens":{"access_token":"tok"}}`), 0o600)
	_ = os.WriteFile(filepath.Join(codexDir, "config.toml"), []byte("model = \"gpt-5\"\n\n[projects.\"/demo\"]\ntrust_level = \"trusted\"\n"), 0o600)

	if _, err := Configure(ToolCodex, h, SyncConfig{BaseURL: "https://relay.test/v1", APIKey: "", ForceInject: true}); err == nil {
		t.Fatalf("expected ForceInject Codex without APIKey to fail when ChatGPT OAuth exists")
	}

	// With explicit APIKey, ForceInject preserves user [projects.*] table and never overwrites original .bak
	if _, err := Configure(ToolCodex, h, SyncConfig{BaseURL: "https://relay.test/v1", APIKey: "sk-1", Model: "gpt-5-codex", ForceInject: true}); err != nil {
		t.Fatalf("ForceInject Codex with APIKey: %v", err)
	}
	rawCfg, _ := os.ReadFile(filepath.Join(codexDir, "config.toml"))
	if !contains(string(rawCfg), `[projects."/demo"]`) || !contains(string(rawCfg), `trust_level = "trusted"`) {
		t.Fatalf("expected user [projects] table preserved in config.toml, got: %s", string(rawCfg))
	}

	// 2. Claude ForceInject requires BOTH BaseURL and APIKey
	claudeDir := filepath.Join(h, ".claude")
	_ = os.MkdirAll(claudeDir, 0o700)
	_ = os.WriteFile(filepath.Join(claudeDir, ".credentials.json"), []byte(`{"claudeAiOauth":{"accessToken":"ok"}}`), 0o600)
	if _, err := Configure(ToolClaude, h, SyncConfig{BaseURL: "https://relay.test/v1", APIKey: "", ForceInject: true}); err == nil {
		t.Fatalf("expected ForceInject Claude without APIKey to fail")
	}

	// 3. Corrupted settings.json must not be silently overwritten
	badHome := t.TempDir()
	_ = os.MkdirAll(filepath.Join(badHome, ".claude"), 0o700)
	_ = os.WriteFile(filepath.Join(badHome, ".claude", "settings.json"), []byte(`{invalid-json`), 0o600)
	if _, err := Configure(ToolClaude, badHome, SyncConfig{BaseURL: "https://relay.test/v1", APIKey: "sk-1"}); err == nil {
		t.Fatalf("expected Configure Claude to refuse corrupted settings.json")
	}

	// 4. Commented lines in config.toml must not trigger false-positive custom provider detection
	commentHome := t.TempDir()
	_ = os.MkdirAll(filepath.Join(commentHome, ".codex"), 0o700)
	_ = os.WriteFile(filepath.Join(commentHome, ".codex", "config.toml"), []byte("# model_provider = \"mcore_custom\"\n# [model_providers.mcore_custom]\n"), 0o600)
	if custom, _, _ := inspectCodexConfig(commentHome); custom {
		t.Fatalf("expected commented-out provider in config.toml not to trigger custom detection")
	}
}

func contains(s, sub string) bool {
	return len(sub) == 0 || (len(s) >= len(sub) && indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
