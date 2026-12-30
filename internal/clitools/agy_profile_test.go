package clitools

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestAgy2ProfileSetupAndAccountEnv(t *testing.T) {
	userHome := t.TempDir()
	mcoreHome := t.TempDir()
	for _, k := range []string{"GIT_CONFIG_GLOBAL", "GOPATH", "CARGO_HOME"} {
		t.Setenv(k, "")
	}

	if Agy2Initialized(mcoreHome) || Agy2Initialized("") {
		t.Fatalf("agy2 must not look set up before InitAgy2Profile")
	}
	primarySettings := filepath.Join(userHome, ".gemini", "antigravity-cli", "settings.json")
	if err := os.MkdirAll(filepath.Dir(primarySettings), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(primarySettings, []byte(`{"model":"primary"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(userHome, ".gitconfig"), []byte("[user]\n\tname = dev\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(userHome, "go"), 0o700); err != nil {
		t.Fatal(err)
	}

	profile, err := InitAgy2Profile(mcoreHome, userHome)
	if err != nil {
		t.Fatal(err)
	}
	if profile != Agy2Home(mcoreHome) || !Agy2Initialized(mcoreHome) {
		t.Fatalf("unexpected profile home %q", profile)
	}
	seeded := filepath.Join(profile, ".gemini", "antigravity-cli", "settings.json")
	if raw, _ := os.ReadFile(seeded); string(raw) != `{"model":"primary"}` {
		t.Fatalf("expected primary settings seeded into the profile, got %q", raw)
	}

	// Setting up again keeps whatever the profile has since changed.
	if err := os.WriteFile(seeded, []byte(`{"model":"second"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := InitAgy2Profile(mcoreHome, userHome); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(seeded); string(raw) != `{"model":"second"}` {
		t.Fatalf("re-running setup must not overwrite profile settings, got %q", raw)
	}

	homeVar := "HOME"
	if runtime.GOOS == "windows" {
		homeVar = "USERPROFILE"
	}
	env := AccountEnv(ToolAgy2, mcoreHome, userHome)
	for _, want := range []string{
		homeVar + "=" + profile,
		"GIT_CONFIG_GLOBAL=" + filepath.Join(userHome, ".gitconfig"),
		"GOPATH=" + filepath.Join(userHome, "go"),
	} {
		if !slices.Contains(env, want) {
			t.Fatalf("expected %q in agy2 env, got %v", want, env)
		}
	}
	for _, kv := range env {
		if strings.HasPrefix(kv, "CARGO_HOME=") {
			t.Fatalf("must not point at a directory that does not exist: %v", env)
		}
	}
	t.Setenv("GOPATH", filepath.Join(userHome, "custom-gopath"))
	for _, kv := range AccountEnv(ToolAgy2, mcoreHome, userHome) {
		if strings.HasPrefix(kv, "GOPATH=") {
			t.Fatalf("an explicitly set variable must be left alone: %q", kv)
		}
	}

	if AccountEnv(ToolAgy, mcoreHome, userHome) != nil || AccountEnv(ToolClaude, mcoreHome, userHome) != nil {
		t.Fatalf("only agy2 runs with an overridden environment")
	}
	if BaseTool(ToolAgy2) != ToolAgy || BaseTool(ToolCodex) != ToolCodex {
		t.Fatalf("unexpected BaseTool mapping")
	}
	if OtherAgyAccount(ToolAgy) != ToolAgy2 || OtherAgyAccount(ToolAgy2) != ToolAgy || IsAgyAccount(ToolClaude) {
		t.Fatalf("unexpected account helpers")
	}
}

func TestMultiAccountIsolationAcrossAllThreeCLIs(t *testing.T) {
	userHome := t.TempDir()
	mcoreHome := t.TempDir()

	// Seed primary configs including sensitive OAuth metadata, relay tokens & BOM that MUST NOT leak.
	claudeJSON := filepath.Join(userHome, ".claude.json")
	if err := os.WriteFile(claudeJSON, []byte(`{"oauthAccount":{"emailAddress":"primary@example.com"},"mcpServers":{"demo":{"command":"echo"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(userHome, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(userHome, ".claude", "settings.json"), []byte(`{"theme":"dark","apiKeyHelper":"echo secret","env":{"ANTHROPIC_AUTH_TOKEN":"sk-relay","ANTHROPIC_BASE_URL":"https://relay.example","CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC":"1"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(userHome, ".codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	codexPrimary := "\xef\xbb\xbfcli_auth_credentials_store = \"keyring\"\nmodel_provider = \"mcore_custom\"\n\"openai_base_url\" = \"https://relay.example/openai\"\nchatgpt_base_url = \"https://relay.example/chatgpt\"\nprofiles.inline.openai_base_url = \"https://relay.example/inline\"\nmodel = \"gpt-5\"\n\n[model_providers.mcore_custom]\nbase_url = \"https://relay.example/v1\"\nrequires_openai_auth = true\n\n[profiles.fast]\nmodel_provider = \"mcore_custom\"\n'chatgpt_base_url' = \"https://relay.example/profile-chatgpt\"\nmodel = \"gpt-5-mini\"\n"
	if err := os.WriteFile(filepath.Join(userHome, ".codex", "config.toml"), []byte(codexPrimary), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(userHome, ".codex", "auth.json"), []byte(`{"OPENAI_API_KEY":"secret-primary"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// ParseAccountID validation
	for _, bad := range []ToolID{"", "agy0", "agy1", "agy02", "agy99", "../agy2", "ego2", "claude-2"} {
		if _, _, ok := ParseAccountID(bad); ok {
			t.Fatalf("expected ParseAccountID(%q) to fail", bad)
		}
	}
	if b, slot, ok := ParseAccountID("CLAUDE2"); !ok || b != ToolClaude || slot != 2 {
		t.Fatalf("unexpected ParseAccountID(CLAUDE2): %q %d %v", b, slot, ok)
	}

	// Claude2 isolation: CLAUDE_CONFIG_DIR/.claude.json seeded without oauthAccount; settings.json stripped of relay tokens & apiKeyHelper
	c2Home, err := InitAccountProfile(mcoreHome, userHome, "claude2")
	if err != nil {
		t.Fatalf("InitAccountProfile claude2: %v", err)
	}
	c2JSON, err := os.ReadFile(filepath.Join(c2Home, ".claude", ".claude.json"))
	if err != nil {
		t.Fatalf("expected claude2 .claude/.claude.json seeded: %v", err)
	}
	if strings.Contains(string(c2JSON), "oauthAccount") || !strings.Contains(string(c2JSON), `"demo"`) {
		t.Fatalf("claude2 .claude.json must copy only mcpServers, got: %s", string(c2JSON))
	}
	c2Settings, err := os.ReadFile(filepath.Join(c2Home, ".claude", "settings.json"))
	if err != nil {
		t.Fatalf("expected claude2 settings.json: %v", err)
	}
	s2 := string(c2Settings)
	if strings.Contains(s2, "sk-relay") || strings.Contains(s2, "relay.example") || strings.Contains(s2, "apiKeyHelper") {
		t.Fatalf("claude2 settings.json leaked primary credentials/relay: %s", s2)
	}
	if !strings.Contains(s2, `"theme": "dark"`) || !strings.Contains(s2, "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC") {
		t.Fatalf("claude2 settings.json should preserve non-credential settings, got: %s", s2)
	}
	c2Env := AccountEnv("claude2", mcoreHome, userHome)
	for _, want := range []string{
		"CLAUDE_CONFIG_DIR=" + filepath.Join(c2Home, ".claude"),
		"CODEX_HOME=",
		"ANTHROPIC_AUTH_TOKEN=",
		"ANTHROPIC_BASE_URL=",
	} {
		if !slices.Contains(c2Env, want) {
			t.Fatalf("expected %q in claude2 env, got %v", want, c2Env)
		}
	}

	// PrimaryAccountEnv restores real userHome and clears isolated CLAUDE_CONFIG_DIR/CODEX_HOME
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(c2Home, ".claude"))
	t.Setenv("HOME", c2Home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", c2Home)
	}
	pEnv := PrimaryAccountEnv(ToolClaude, mcoreHome, userHome)
	if !slices.Contains(pEnv, "CLAUDE_CONFIG_DIR=") || !slices.Contains(pEnv, "HOME="+userHome) {
		t.Fatalf("expected PrimaryAccountEnv to restore primary home & clear CLAUDE_CONFIG_DIR, got %v", pEnv)
	}

	// Codex2 isolation: CODEX_HOME + file credential store enforced (BOM & relay stripped), primary auth.json NEVER copied
	x2Home, err := InitAccountProfile(mcoreHome, userHome, "codex2")
	if err != nil {
		t.Fatalf("InitAccountProfile codex2: %v", err)
	}
	x2CfgBytes, err := os.ReadFile(filepath.Join(x2Home, ".codex", "config.toml"))
	x2Cfg := string(x2CfgBytes)
	if err != nil || !strings.HasPrefix(x2Cfg, `cli_auth_credentials_store = "file"`) {
		t.Fatalf("expected file credential store header (no BOM) in codex2 config.toml, got %q err=%v", x2Cfg, err)
	}
	if strings.Contains(x2Cfg, "mcore_custom") || strings.Contains(x2Cfg, "relay.example") || strings.Contains(x2Cfg, "keyring") {
		t.Fatalf("codex2 config.toml leaked relay provider or keyring store: %q", x2Cfg)
	}
	if !strings.Contains(x2Cfg, `model = "gpt-5"`) {
		t.Fatalf("codex2 config.toml should preserve general settings, got %q", x2Cfg)
	}
	if _, err := os.Stat(filepath.Join(x2Home, ".codex", "auth.json")); !os.IsNotExist(err) {
		t.Fatalf("codex2 must NOT copy primary auth.json")
	}
	x2Env := AccountEnv("codex2", mcoreHome, userHome)
	for _, want := range []string{
		"CODEX_HOME=" + filepath.Join(x2Home, ".codex"),
		"CLAUDE_CONFIG_DIR=",
		"OPENAI_API_KEY=",
		"OPENAI_BASE_URL=",
	} {
		if !slices.Contains(x2Env, want) {
			t.Fatalf("expected %q in codex2 env, got %v", want, x2Env)
		}
	}

	// Multi-slot ordering (agy, agy2, agy3, agy10) & NextAccountSlot & RemoveAccountProfile
	for _, id := range []ToolID{"agy10", "agy2", "agy3"} {
		if _, err := InitAccountProfile(mcoreHome, userHome, id); err != nil {
			t.Fatalf("InitAccountProfile %s: %v", id, err)
		}
	}
	gotAgy := ListAccounts(mcoreHome, ToolAgy)
	wantAgy := []ToolID{"agy", "agy2", "agy3", "agy10"}
	if !slices.Equal(gotAgy, wantAgy) {
		t.Fatalf("expected numeric slot order %v, got %v", wantAgy, gotAgy)
	}
	nextAgy, err := NextAccountSlot(mcoreHome, ToolAgy)
	if err != nil || nextAgy != "agy4" {
		t.Fatalf("expected NextAccountSlot=agy4, got %q err=%v", nextAgy, err)
	}
	if err := RemoveAccountProfile(mcoreHome, ToolAgy); err == nil {
		t.Fatal("primary account removal must be rejected")
	}
	if err := RemoveAccountProfile(mcoreHome, "agy3"); err != nil {
		t.Fatalf("RemoveAccountProfile agy3: %v", err)
	}
	if AccountInitialized(mcoreHome, "agy3") {
		t.Fatal("agy3 should no longer be initialized after removal")
	}
	if got := ListAllExtraAccounts(mcoreHome); !slices.Equal(got, []ToolID{"agy2", "agy10", "claude2", "codex2"}) {
		t.Fatalf("unexpected ListAllExtraAccounts: %v", got)
	}
}
