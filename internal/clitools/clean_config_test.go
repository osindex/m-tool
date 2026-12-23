package clitools

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCleanConfigCodexPreservesProjectsMCPAndOAuth(t *testing.T) {
	home := t.TempDir()
	codexDir := filepath.Join(home, ".codex")
	if err := os.MkdirAll(codexDir, 0o700); err != nil {
		t.Fatal(err)
	}

	tomlContent := `# Managed by MCore (backup saved as config.toml.bak if preexisting)
model = "gpt-5-codex"
model_provider = "mcore_custom"
sandbox_mode = "workspace-write"

[model_providers.mcore_custom]
name = "MCore Provider"
base_url = "https://relay.example.com/v1"
requires_openai_auth = true
wire_api = "responses"

[projects."/work/demo"]
trust_level = "trusted"

[mcp_servers.mcore-cli-mesh]
command = "MCore.exe"
`
	cfgPath := filepath.Join(codexDir, "config.toml")
	if err := os.WriteFile(cfgPath, []byte(tomlContent), 0o600); err != nil {
		t.Fatal(err)
	}

	authPath := filepath.Join(codexDir, "auth.json")
	authJSON := `{
  "OPENAI_API_KEY": "sk-relay-secret",
  "OPENAI_BASE_URL": "https://relay.example.com/v1",
  "auth_mode": "chatgpt",
  "tokens": {"access_token": "oauth-tok"}
}`
	if err := os.WriteFile(authPath, []byte(authJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	if !DetectOne(ToolCodex, home, true).Configured {
		t.Fatalf("expected Codex Configured=true before clean")
	}

	res, err := CleanConfig(ToolCodex, home)
	if err != nil {
		t.Fatalf("CleanConfig(codex): %v", err)
	}
	if !res.Changed || len(res.Backups) != 2 || len(res.Cleaned) != 2 {
		t.Fatalf("unexpected clean result: %+v", res)
	}

	afterTomlBytes, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read cleaned config.toml: %v", err)
	}
	afterToml := string(afterTomlBytes)
	for _, forbidden := range []string{"# Managed by MCore", "mcore_custom", "gpt-5-codex"} {
		if strings.Contains(afterToml, forbidden) {
			t.Fatalf("cleaned config.toml still contains %q:\n%s", forbidden, afterToml)
		}
	}
	for _, kept := range []string{`sandbox_mode = "workspace-write"`, `[projects."/work/demo"]`, `[mcp_servers.mcore-cli-mesh]`} {
		if !strings.Contains(afterToml, kept) {
			t.Fatalf("cleaned config.toml lost %q:\n%s", kept, afterToml)
		}
	}

	afterAuthBytes, err := os.ReadFile(authPath)
	if err != nil {
		t.Fatalf("read cleaned auth.json: %v", err)
	}
	var authMap map[string]any
	if err := json.Unmarshal(afterAuthBytes, &authMap); err != nil {
		t.Fatalf("parse cleaned auth.json: %v", err)
	}
	if _, has := authMap["OPENAI_API_KEY"]; has {
		t.Fatalf("OPENAI_API_KEY should be stripped")
	}
	if authMap["auth_mode"] != "chatgpt" {
		t.Fatalf("native OAuth auth_mode lost: %+v", authMap)
	}

	st := DetectOne(ToolCodex, home, true)
	if st.Configured {
		t.Fatalf("expected Codex Configured=false after cleaning MCore entries")
	}
	if st.AuthMode != "oauth" {
		t.Fatalf("expected Codex AuthMode=oauth after clean, got %q", st.AuthMode)
	}
}

func TestCleanConfigCodexRemovesEmptyFiles(t *testing.T) {
	home := t.TempDir()
	codexDir := filepath.Join(home, ".codex")
	if err := os.MkdirAll(codexDir, 0o700); err != nil {
		t.Fatal(err)
	}
	onlyMCore := "# Managed by MCore\nmodel = \"gpt-5-codex\"\nmodel_provider = \"mcore_custom\"\n\n[model_providers.mcore_custom]\nbase_url = \"https://relay.example.com/v1\"\n"
	cfgPath := filepath.Join(codexDir, "config.toml")
	authPath := filepath.Join(codexDir, "auth.json")
	if err := os.WriteFile(cfgPath, []byte(onlyMCore), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(authPath, []byte(`{"OPENAI_API_KEY":"sk-only"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := CleanConfig(ToolCodex, home)
	if err != nil {
		t.Fatalf("CleanConfig(codex): %v", err)
	}
	if !res.Changed || len(res.Backups) != 2 {
		t.Fatalf("unexpected clean result: %+v", res)
	}
	if _, err := os.Stat(cfgPath); !os.IsNotExist(err) {
		t.Fatalf("expected empty config.toml to be removed, stat err=%v", err)
	}
	if _, err := os.Stat(authPath); !os.IsNotExist(err) {
		t.Fatalf("expected empty auth.json to be removed, stat err=%v", err)
	}
}

func TestCleanConfigClaudePreservesHooksPluginsAndRejectsCorruptJSON(t *testing.T) {
	home := t.TempDir()
	claudeDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(claudeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(claudeDir, "settings.json")
	orig := `{
  "model": "claude-sonnet-4-5",
  "hooks": {"PreToolUse": [{"matcher": "*"}]},
  "enabledPlugins": ["demo"],
  "env": {
    "ANTHROPIC_BASE_URL": "https://relay.example.com",
    "ANTHROPIC_AUTH_TOKEN": "sk-test",
    "ANTHROPIC_MODEL": "claude-sonnet-4-5",
    "HTTP_PROXY": "http://127.0.0.1:10809"
  }
}`
	if err := os.WriteFile(cfgPath, []byte(orig), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := CleanConfig(ToolClaude, home)
	if err != nil {
		t.Fatalf("CleanConfig(claude): %v", err)
	}
	if !res.Changed || len(res.Backups) != 1 {
		t.Fatalf("unexpected clean result: %+v", res)
	}

	afterBytes, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err := json.Unmarshal(afterBytes, &root); err != nil {
		t.Fatal(err)
	}
	if _, hasModel := root["model"]; hasModel {
		t.Fatalf("top-level model should be removed")
	}
	if root["hooks"] == nil || root["enabledPlugins"] == nil {
		t.Fatalf("hooks/enabledPlugins should be preserved: %+v", root)
	}
	envMap, _ := root["env"].(map[string]any)
	if envMap == nil || envMap["HTTP_PROXY"] != "http://127.0.0.1:10809" {
		t.Fatalf("HTTP_PROXY should be preserved: %+v", envMap)
	}
	if _, has := envMap["ANTHROPIC_BASE_URL"]; has {
		t.Fatalf("ANTHROPIC_BASE_URL should be removed")
	}

	// Corrupt JSON must be rejected without touching the file.
	if err := os.WriteFile(cfgPath, []byte("{broken json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := CleanConfig(ToolClaude, home); err == nil {
		t.Fatalf("expected error on corrupt JSON")
	}
}

func TestCleanConfigAgyAndEgoAndModelSync(t *testing.T) {
	home := t.TempDir()
	if _, err := configureAgy(home); err != nil {
		t.Fatal(err)
	}
	if _, err := configureEgo(home, "http://127.0.0.1:10809"); err != nil {
		t.Fatal(err)
	}

	resAgy, err := CleanConfig(ToolAgy, home)
	if err != nil || !resAgy.Changed {
		t.Fatalf("CleanConfig(agy) failed: res=%+v err=%v", resAgy, err)
	}
	if DetectOne(ToolAgy, home, true).Configured {
		t.Fatalf("expected agy Configured=false after clean")
	}

	resEgo, err := CleanConfig(ToolEgo, home)
	if err != nil || !resEgo.Changed {
		t.Fatalf("CleanConfig(ego) failed: res=%+v err=%v", resEgo, err)
	}
	if _, err := os.Stat(filepath.Join(home, ".ego-lite", "mcore-proxy.json")); !os.IsNotExist(err) {
		t.Fatalf("expected mcore-proxy.json removed")
	}

	// Verify SyncInstalledCLIModels updates configured Codex & Claude cleanly without requiring API key rewrite.
	if _, err := Configure(ToolCodex, home, SyncConfig{
		BaseURL:     "https://relay.example.com/v1",
		APIKey:      "sk-test",
		Model:       "gpt-5-codex",
		ForceInject: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := Configure(ToolClaude, home, SyncConfig{
		BaseURL:     "https://relay.example.com/v1",
		APIKey:      "sk-test",
		Model:       "claude-sonnet-4-20250514",
		ForceInject: true,
	}); err != nil {
		t.Fatal(err)
	}
	syncRes, err := SyncInstalledCLIModels(home, "https://relay.example.com/v1", "", "", "", []string{
		"claude-sonnet-4-6",
		"claude-opus-4-6",
		"gpt-5.3-codex",
	})
	if err != nil {
		t.Fatalf("SyncInstalledCLIModels: %v", err)
	}
	if len(syncRes.UpdatedClients) != 2 {
		t.Fatalf("expected 2 updated clients, got %+v", syncRes)
	}
	codexRaw, _ := os.ReadFile(filepath.Join(home, ".codex", "config.toml"))
	if !strings.Contains(string(codexRaw), `model = "gpt-5.3-codex"`) {
		t.Fatalf("expected updated codex model, got:\n%s", string(codexRaw))
	}
}
