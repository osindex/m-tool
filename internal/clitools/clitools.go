package clitools

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// ToolID identifies a supported AI CLI agent.
type ToolID string

const (
	ToolCodex  ToolID = "codex"
	ToolAgy    ToolID = "agy"
	ToolClaude ToolID = "claude"
	ToolEgo    ToolID = "ego-browser"
)

// AllTools returns the ordered list of supported CLI/browser agent tool IDs.
func AllTools() []ToolID {
	return []ToolID{ToolCodex, ToolAgy, ToolClaude, ToolEgo}
}

// LaunchArgs returns the CLI arguments to pass when launching id.
// When autoApprove is true, returns each tool's highest-permission / skip-confirmation flag
// so the user is not prompted on every tool call or file edit.
func LaunchArgs(id ToolID, autoApprove bool) []string {
	if !autoApprove {
		return nil
	}
	switch id {
	case ToolCodex:
		return []string{"--dangerously-bypass-approvals-and-sandbox"}
	case ToolAgy:
		return []string{"--dangerously-skip-permissions"}
	case ToolClaude:
		return []string{"--dangerously-skip-permissions"}
	default:
		return nil
	}
}

// ResumeArgs returns the CLI arguments to resume the most recent conversation in the
// current workspace directory (used when reopening a remembered terminal after restart).
func ResumeArgs(id ToolID, autoApprove bool) []string {
	switch id {
	case ToolCodex:
		if autoApprove {
			return []string{"--dangerously-bypass-approvals-and-sandbox", "resume", "--last"}
		}
		return []string{"resume", "--last"}
	case ToolAgy:
		if autoApprove {
			return []string{"--continue", "--dangerously-skip-permissions"}
		}
		return []string{"--continue"}
	case ToolClaude:
		if autoApprove {
			return []string{"--continue", "--dangerously-skip-permissions"}
		}
		return []string{"--continue"}
	default:
		return LaunchArgs(id, autoApprove)
	}
}

// EgoDownloadURL is the official Ego Lite desktop browser download page.
const EgoDownloadURL = "https://lite.ego.app/"

// ToolStatus describes local installation and configuration status for one CLI tool.
type ToolStatus struct {
	ID          ToolID
	Name        string
	Description string
	InstallCmd  string
	Installed   bool
	BinaryPath  string
	Version     string
	ConfigPath  string
	Configured  bool
	AuthMode    string // "" | "oauth" | "custom" | "oauth+hijacked"
	AuthDetail  string
	NeedsNode   bool
	NodeFound   bool
}

// SyncConfig carries user LLM & proxy settings applied during one-click configuration.
type SyncConfig struct {
	BaseURL     string
	APIKey      string
	Model       string
	ProxyHTTP   string // e.g. "http://127.0.0.1:10809" when proxy should be written
	ForceInject bool   // when true, explicitly injects relay config even if OAuth exists (always backs up first)
}

// DetectAll probes local installation & config status for codex, agy, and claude.
func DetectAll(userHome string) []ToolStatus {
	if userHome == "" {
		userHome, _ = os.UserHomeDir()
	}
	npmPath := findBinary("npm", userHome)
	nodeOK := npmPath != ""

	out := make([]ToolStatus, 0, 4)
	for _, id := range AllTools() {
		out = append(out, DetectOne(id, userHome, nodeOK))
	}
	return out
}

// DetectOne checks a single CLI tool's binary and config file.
func DetectOne(id ToolID, userHome string, nodeOK bool) ToolStatus {
	if userHome == "" {
		userHome, _ = os.UserHomeDir()
	}
	st := ToolStatus{
		ID:        id,
		NodeFound: nodeOK,
	}
	switch id {
	case ToolCodex:
		st.Name = "Codex CLI"
		st.Description = "OpenAI 官方终端编程助手 (@openai/codex)"
		st.InstallCmd = "npm install -g @openai/codex"
		st.ConfigPath = filepath.Join(userHome, ".codex", "config.toml")
		st.NeedsNode = true
	case ToolAgy:
		st.Name = "Antigravity CLI (agy)"
		st.Description = "Google Antigravity 终端智能体 (agy)"
		if runtime.GOOS == "windows" {
			st.InstallCmd = "irm https://antigravity.google/cli/install.ps1 | iex"
		} else {
			st.InstallCmd = "curl -fsSL https://antigravity.google/cli/install.sh | bash"
		}
		st.ConfigPath = filepath.Join(userHome, ".gemini", "antigravity-cli", "settings.json")
		st.NeedsNode = false
	case ToolClaude:
		st.Name = "Claude Code"
		st.Description = "Anthropic 官方终端编程助手 (@anthropic-ai/claude-code)"
		st.InstallCmd = "npm install -g @anthropic-ai/claude-code"
		st.ConfigPath = filepath.Join(userHome, ".claude", "settings.json")
		st.NeedsNode = true
	case ToolEgo:
		st.Name = "Ego Lite (ego-browser)"
		st.Description = "citrolabs/ego-lite AI 多空间并行浏览器 + Agent Skill"
		if runtime.GOOS == "windows" {
			st.InstallCmd = "npx -y skills add citrolabs/ego-lite & winget install -e --id CitroLabs.EgoLite"
		} else {
			st.InstallCmd = "npx -y skills add citrolabs/ego-lite"
		}
		st.ConfigPath = filepath.Join(userHome, ".agents", "skills", "ego-browser", "SKILL.md")
		st.NeedsNode = true
	}

	if id == ToolEgo {
		if bin := findBinary("ego-browser", userHome); bin != "" {
			st.Installed = true
			st.BinaryPath = bin
		} else if appBin := FindEgoBrowserApp(userHome); appBin != "" {
			st.Installed = true
			st.BinaryPath = appBin
		}
		for _, skillPath := range []string{
			filepath.Join(userHome, ".agents", "skills", "ego-browser", "SKILL.md"),
			filepath.Join(userHome, ".claude", "skills", "ego-browser", "SKILL.md"),
			filepath.Join(userHome, ".codex", "skills", "ego-browser", "SKILL.md"),
			filepath.Join(userHome, ".ego-lite", "mcore-proxy.json"),
		} {
			if info, err := os.Stat(skillPath); err == nil && !info.IsDir() && info.Size() > 0 {
				st.Configured = true
				st.ConfigPath = skillPath
				break
			}
		}
		return st
	}

	if bin := findBinary(string(id), userHome); bin != "" {
		st.Installed = true
		st.BinaryPath = bin
	}
	if st.ConfigPath != "" {
		if info, err := os.Stat(st.ConfigPath); err == nil && !info.IsDir() && info.Size() > 0 {
			st.Configured = true
		}
	}
	st.AuthMode, st.AuthDetail = detectAuthMode(id, userHome)
	return st
}

func detectAuthMode(id ToolID, userHome string) (mode string, detail string) {
	switch id {
	case ToolCodex:
		oauth := hasCodexOAuth(userHome)
		custom, baseURL, hasBadEnvKey := inspectCodexConfig(userHome)
		switch {
		case oauth && custom:
			extra := ""
			if hasBadEnvKey {
				extra = "（且要求 OPENAI_API_KEY 环境变量）"
			}
			return "oauth+hijacked", fmt.Sprintf("检测到 ChatGPT OAuth，但被中转配置覆盖%s → 点「还原 OAuth」立即恢复", extra)
		case oauth:
			return "oauth", "当前使用原生 ChatGPT OAuth 登录（未被中转覆盖）"
		case custom:
			if baseURL != "" {
				return "custom", "当前使用自定义中转: " + baseURL
			}
			return "custom", "当前使用自定义中转配置"
		default:
			return "", ""
		}
	case ToolClaude:
		oauth := hasClaudeOAuth(userHome)
		custom, baseURL, model := inspectClaudeConfig(userHome)
		switch {
		case oauth && custom:
			desc := "检测到原生 Claude OAuth，但 settings.json 注入了中转"
			if baseURL != "" {
				desc += " (" + baseURL + ")"
			}
			if model != "" {
				desc += " 模型=" + model
			}
			return "oauth+hijacked", desc + " → 点「还原 OAuth」立即恢复"
		case oauth:
			return "oauth", "当前使用原生 Claude OAuth 订阅登录（未被中转覆盖）"
		case custom:
			desc := "当前使用自定义中转"
			if baseURL != "" {
				desc += ": " + baseURL
			}
			if model != "" {
				desc += " · 模型 " + model
			}
			return "custom", desc
		default:
			return "", ""
		}
	default:
		return "", ""
	}
}

func inspectCodexConfig(userHome string) (isCustom bool, baseURL string, hasEnvKey bool) {
	raw, err := os.ReadFile(filepath.Join(userHome, ".codex", "config.toml"))
	if err != nil || len(raw) == 0 {
		return false, "", false
	}
	txt := string(raw)
	if strings.Contains(txt, "model_provider") && (strings.Contains(txt, "mcore_custom") || strings.Contains(txt, "[model_providers.")) {
		isCustom = true
	}
	if strings.Contains(txt, `env_key = "OPENAI_API_KEY"`) {
		hasEnvKey = true
	}
	for _, line := range strings.Split(txt, "\n") {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "base_url") {
			if _, val, ok := strings.Cut(trim, "="); ok {
				baseURL = strings.Trim(strings.TrimSpace(val), `"'`)
				break
			}
		}
	}
	return isCustom, baseURL, hasEnvKey
}

func inspectClaudeConfig(userHome string) (isCustom bool, baseURL string, model string) {
	raw, err := os.ReadFile(filepath.Join(userHome, ".claude", "settings.json"))
	if err != nil || len(raw) == 0 {
		return false, "", ""
	}
	var root map[string]any
	if err := json.Unmarshal(raw, &root); err != nil {
		return false, "", ""
	}
	envMap, _ := root["env"].(map[string]any)
	if envMap == nil {
		return false, "", ""
	}
	baseURL, _ = envMap["ANTHROPIC_BASE_URL"].(string)
	token, _ := envMap["ANTHROPIC_AUTH_TOKEN"].(string)
	apiKey, _ := envMap["ANTHROPIC_API_KEY"].(string)
	model, _ = envMap["ANTHROPIC_MODEL"].(string)
	isCustom = strings.TrimSpace(baseURL) != "" || strings.TrimSpace(token) != "" || strings.TrimSpace(apiKey) != "" || strings.TrimSpace(model) != ""
	return isCustom, strings.TrimSpace(baseURL), strings.TrimSpace(model)
}

// findBinary locates a CLI executable in PATH or well-known install directories.
func findBinary(name, userHome string) string {
	if p, err := exec.LookPath(name); err == nil && p != "" {
		return p
	}
	candidates := candidatePaths(name, userHome)
	for _, p := range candidates {
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p
		}
	}
	return ""
}

func candidatePaths(name, userHome string) []string {
	var dirs []string
	if runtime.GOOS == "windows" {
		appData := os.Getenv("APPDATA")
		localAppData := os.Getenv("LOCALAPPDATA")
		if userHome != "" {
			dirs = append(dirs,
				filepath.Join(userHome, ".gemini", "bin"),
				filepath.Join(userHome, ".gemini", "antigravity-cli", "bin"),
				filepath.Join(userHome, ".local", "bin"),
				filepath.Join(userHome, "scoop", "shims"),
				filepath.Join(userHome, ".bun", "bin"),
				filepath.Join(userHome, ".volta", "bin"),
			)
		}
		if appData != "" {
			dirs = append(dirs, filepath.Join(appData, "npm"))
		}
		if localAppData != "" {
			dirs = append(dirs,
				filepath.Join(localAppData, "Programs", "Antigravity"),
				filepath.Join(localAppData, "Programs", "Antigravity", "bin"),
				filepath.Join(localAppData, "Programs", "ego-lite"),
				filepath.Join(localAppData, "Programs", "ego-lite", "resources", "bin"),
				filepath.Join(localAppData, "Programs", "Ego Lite"),
				filepath.Join(localAppData, "EgoLite"),
				filepath.Join(localAppData, "pnpm"),
			)
		}
		dirs = append(dirs, extraSearchDirs()...)
		exts := []string{".exe", ".cmd", ".ps1", ".bat"}
		var out []string
		seen := map[string]bool{}
		for _, d := range dirs {
			d = strings.TrimSpace(d)
			if d == "" {
				continue
			}
			key := strings.ToLower(filepath.Clean(d))
			if seen[key] {
				continue
			}
			seen[key] = true
			for _, ext := range exts {
				out = append(out, filepath.Join(d, name+ext))
			}
		}
		return out
	}

	if userHome != "" {
		dirs = append(dirs,
			filepath.Join(userHome, ".gemini", "bin"),
			filepath.Join(userHome, ".gemini", "antigravity-cli", "bin"),
			filepath.Join(userHome, ".local", "bin"),
			filepath.Join(userHome, ".npm-global", "bin"),
			filepath.Join(userHome, ".bun", "bin"),
			filepath.Join(userHome, ".volta", "bin"),
		)
	}
	dirs = append(dirs, "/usr/local/bin", "/opt/homebrew/bin")
	var out []string
	for _, d := range dirs {
		out = append(out, filepath.Join(d, name))
	}
	return out
}

// Install runs the official installation command for the requested CLI tool,
// inheriting any active proxy environment variables and streaming log lines.
func Install(ctx context.Context, id ToolID, proxyEnv []string, onLine func(string)) error {
	userHome, _ := os.UserHomeDir()
	emit := func(s string) {
		if onLine != nil {
			onLine(s)
		}
	}

	var cmd *exec.Cmd
	switch id {
	case ToolCodex:
		npmBin := findBinary("npm", userHome)
		if npmBin == "" {
			return fmt.Errorf("未检测到 npm / Node.js，请先安装 Node.js（Windows 可运行 winget install OpenJS.NodeJS.LTS）")
		}
		emit("执行: npm install -g @openai/codex")
		cmd = execCommand(ctx, "npm", "install", "-g", "@openai/codex")
	case ToolClaude:
		npmBin := findBinary("npm", userHome)
		if npmBin == "" {
			return fmt.Errorf("未检测到 npm / Node.js，请先安装 Node.js（Windows 可运行 winget install OpenJS.NodeJS.LTS）")
		}
		emit("执行: npm install -g @anthropic-ai/claude-code")
		cmd = execCommand(ctx, "npm", "install", "-g", "@anthropic-ai/claude-code")
	case ToolAgy:
		if runtime.GOOS == "windows" {
			emit("执行: irm https://antigravity.google/cli/install.ps1 | iex")
			shell := "powershell"
			if _, err := exec.LookPath("pwsh"); err == nil {
				shell = "pwsh"
			}
			cmd = exec.CommandContext(ctx, shell, "-NoProfile", "-ExecutionPolicy", "Bypass", "-Command", "irm https://antigravity.google/cli/install.ps1 | iex")
		} else {
			emit("执行: curl -fsSL https://antigravity.google/cli/install.sh | bash")
			cmd = exec.CommandContext(ctx, "bash", "-lc", "curl -fsSL https://antigravity.google/cli/install.sh | bash")
		}
	case ToolEgo:
		return installEgoLite(ctx, userHome, proxyEnv, emit)
	default:
		return fmt.Errorf("不支持的工具: %s", id)
	}

	env := append([]string(nil), os.Environ()...)
	if len(proxyEnv) > 0 {
		emit("已自动注入本地代理环境变量进行加速下载")
		env = append(env, proxyEnv...)
	}
	cmd.Env = env
	hideWindowIfWindows(cmd)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动安装命令失败: %w", err)
	}

	var wg sync.WaitGroup
	stream := func(r io.Reader) {
		defer wg.Done()
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 0, 16*1024), 512*1024)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line != "" {
				emit(line)
			}
		}
	}
	wg.Add(2)
	go stream(stdout)
	go stream(stderr)

	waitErr := cmd.Wait()
	wg.Wait()
	if waitErr != nil {
		return fmt.Errorf("安装 %s 失败: %w", id, waitErr)
	}
	emit(fmt.Sprintf("✓ %s 安装完成", id))
	return nil
}

func execCommand(ctx context.Context, name string, args ...string) *exec.Cmd {
	if runtime.GOOS == "windows" {
		// npm on Windows is typically npm.cmd / npm.ps1; cmd /C resolves it reliably.
		cmdArgs := append([]string{"/C", name}, args...)
		return exec.CommandContext(ctx, "cmd", cmdArgs...)
	}
	return exec.CommandContext(ctx, name, args...)
}

// Configure writes or merges clean configuration files for codex, claude, or agy
// using the user's LLM settings without overwriting unrelated fields.
func Configure(id ToolID, userHome string, cfg SyncConfig) (string, error) {
	if userHome == "" {
		var err error
		userHome, err = os.UserHomeDir()
		if err != nil {
			return "", err
		}
	}
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	apiKey := strings.TrimSpace(cfg.APIKey)
	model := strings.TrimSpace(cfg.Model)

	switch id {
	case ToolCodex:
		return configureCodex(userHome, baseURL, apiKey, model, cfg.ForceInject)
	case ToolClaude:
		return configureClaude(userHome, baseURL, apiKey, model, strings.TrimSpace(cfg.ProxyHTTP), cfg.ForceInject)
	case ToolAgy:
		return configureAgy(userHome)
	case ToolEgo:
		return configureEgo(userHome, strings.TrimSpace(cfg.ProxyHTTP))
	default:
		return "", fmt.Errorf("不支持的工具: %s", id)
	}
}

// RestoreOAuthConfig removes MCore-injected relay/API overrides from codex or claude
// so the CLI returns cleanly to its native OAuth login (ChatGPT OAuth / Claude Max OAuth).
func RestoreOAuthConfig(id ToolID, userHome string) (string, string, error) {
	if userHome == "" {
		var err error
		userHome, err = os.UserHomeDir()
		if err != nil {
			return "", "", err
		}
	}
	switch id {
	case ToolCodex:
		return restoreCodexOAuth(userHome)
	case ToolClaude:
		return restoreClaudeOAuth(userHome)
	default:
		return "", "", fmt.Errorf("%s 无需还原 OAuth 中转覆盖", id)
	}
}

// FindEgoBrowserApp locates the installed Ego Lite desktop browser executable.
func FindEgoBrowserApp(userHome string) string {
	if runtime.GOOS == "windows" {
		localAppData := os.Getenv("LOCALAPPDATA")
		progFiles := os.Getenv("ProgramFiles")
		var cands []string
		for _, base := range []string{
			filepath.Join(localAppData, "Programs", "ego-lite"),
			filepath.Join(localAppData, "Programs", "Ego Lite"),
			filepath.Join(localAppData, "EgoLite"),
			filepath.Join(progFiles, "Ego Lite"),
			filepath.Join(progFiles, "ego-lite"),
		} {
			if base == "" {
				continue
			}
			cands = append(cands,
				filepath.Join(base, "Ego Lite.exe"),
				filepath.Join(base, "ego-lite.exe"),
				filepath.Join(base, "Ego.exe"),
			)
		}
		for _, p := range cands {
			if info, err := os.Stat(p); err == nil && !info.IsDir() {
				return p
			}
		}
		return ""
	}
	if runtime.GOOS == "darwin" {
		for _, p := range []string{
			"/Applications/Ego Lite.app/Contents/MacOS/Ego Lite",
			filepath.Join(userHome, "Applications", "Ego Lite.app", "Contents", "MacOS", "Ego Lite"),
		} {
			if info, err := os.Stat(p); err == nil && !info.IsDir() {
				return p
			}
		}
	}
	return ""
}

// LaunchEgoBrowser starts Ego Lite desktop browser, optionally routing its traffic via proxyHTTP.
func LaunchEgoBrowser(userHome, proxyHTTP string) error {
	appBin := FindEgoBrowserApp(userHome)
	if appBin == "" {
		return fmt.Errorf("未检测到 Ego Lite 浏览器，请先点击「一键安装」或前往 %s 下载安装", EgoDownloadURL)
	}
	var args []string
	if strings.TrimSpace(proxyHTTP) != "" {
		args = append(args, "--proxy-server="+strings.TrimSpace(proxyHTTP))
	}
	cmd := exec.Command(appBin, args...)
	return cmd.Start()
}

func runStreamedCmd(ctx context.Context, cmd *exec.Cmd, proxyEnv []string, emit func(string)) error {
	env := append([]string(nil), os.Environ()...)
	if len(proxyEnv) > 0 {
		env = append(env, proxyEnv...)
	}
	cmd.Env = env
	hideWindowIfWindows(cmd)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	var wg sync.WaitGroup
	stream := func(r io.Reader) {
		defer wg.Done()
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 0, 16*1024), 512*1024)
		for sc.Scan() {
			if line := strings.TrimSpace(sc.Text()); line != "" {
				emit(line)
			}
		}
	}
	wg.Add(2)
	go stream(stdout)
	go stream(stderr)
	waitErr := cmd.Wait()
	wg.Wait()
	return waitErr
}

func installEgoLite(ctx context.Context, userHome string, proxyEnv []string, emit func(string)) error {
	if len(proxyEnv) > 0 {
		emit("已自动注入 MCore 本地代理环境变量加速下载")
	}
	skillInstalled := false
	if findBinary("npx", userHome) != "" {
		emit("步骤 1/2: 安装 ego-browser Agent Skill (npx -y skills add citrolabs/ego-lite -y)...")
		cmd := execCommand(ctx, "npx", "-y", "skills", "add", "citrolabs/ego-lite", "-y")
		if err := runStreamedCmd(ctx, cmd, proxyEnv, emit); err != nil {
			emit("提示: 自动安装 Skill 返回异常（可在终端手动运行 npx skills add citrolabs/ego-lite）: " + err.Error())
		} else {
			skillInstalled = true
			emit("✓ ego-browser Skill 安装完成")
		}
	} else {
		emit("提示: 未检测到 npx/Node.js，跳过 Skill 安装")
	}

	if findBinary("ego-browser", userHome) != "" || FindEgoBrowserApp(userHome) != "" {
		emit("✓ 已检测到本地 Ego Lite 浏览器")
		return nil
	}

	if runtime.GOOS == "windows" {
		if _, err := exec.LookPath("winget"); err == nil {
			emit("步骤 2/2: 通过 winget 安装 Ego Lite 浏览器 (CitroLabs.EgoLite)...")
			wcmd := exec.CommandContext(ctx, "winget", "install", "-e", "--id", "CitroLabs.EgoLite", "--accept-package-agreements", "--accept-source-agreements")
			if err := runStreamedCmd(ctx, wcmd, proxyEnv, emit); err != nil {
				if skillInstalled {
					emit("提示: winget 未能自动安装浏览器，请前往 " + EgoDownloadURL + " 下载安装并首次启动以注册 ego-browser")
					return nil
				}
				return fmt.Errorf("winget 安装 CitroLabs.EgoLite 失败: %w（可前往 %s 手动下载）", err, EgoDownloadURL)
			}
			emit("✓ Ego Lite 安装完成（首次打开浏览器完成引导后自动注册 ego-browser 命令）")
			return nil
		}
	}

	if skillInstalled {
		emit("Skill 已就绪；请前往 " + EgoDownloadURL + " 下载安装 Ego Lite 浏览器")
		return nil
	}
	return fmt.Errorf("请前往 %s 下载安装 Ego Lite 浏览器，并在安装 Node.js 后运行 npx skills add citrolabs/ego-lite", EgoDownloadURL)
}

func configureEgo(userHome, proxyHTTP string) (string, error) {
	dir := filepath.Join(userHome, ".ego-lite")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	cfgPath := filepath.Join(dir, "mcore-proxy.json")
	payload := map[string]any{
		"configuredBy": "mcore",
		"proxyHTTP":    proxyHTTP,
		"skillRepo":    "https://github.com/citrolabs/ego-lite",
		"downloadURL":  EgoDownloadURL,
		"updatedAt":    time.Now().Format(time.RFC3339),
	}
	out, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(cfgPath, out, 0o600); err != nil {
		return "", err
	}
	return cfgPath, nil
}

func hasCodexOAuth(userHome string) bool {
	raw, err := os.ReadFile(filepath.Join(userHome, ".codex", "auth.json"))
	if err != nil || len(raw) == 0 {
		return false
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return false
	}
	if mode, _ := m["auth_mode"].(string); strings.EqualFold(strings.TrimSpace(mode), "chatgpt") {
		return true
	}
	if toks, ok := m["tokens"].(map[string]any); ok && len(toks) > 0 {
		return true
	}
	return false
}

func hasClaudeOAuth(userHome string) bool {
	info, err := os.Stat(filepath.Join(userHome, ".claude", ".credentials.json"))
	return err == nil && !info.IsDir() && info.Size() > 0
}

func isClaudeModelName(model string) bool {
	return strings.Contains(strings.ToLower(strings.TrimSpace(model)), "claude")
}

func configureCodex(userHome, baseURL, apiKey, model string, forceInject bool) (string, error) {
	dir := filepath.Join(userHome, ".codex")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	cfgPath := filepath.Join(dir, "config.toml")

	// Protect existing ChatGPT OAuth login unless the user explicitly chose "注入中转配置".
	if !forceInject && hasCodexOAuth(userHome) {
		return cfgPath, nil
	}

	// Backup existing non-MCore config once before injecting so "还原 OAuth" can restore it verbatim.
	var existingRaw []byte
	if raw, err := os.ReadFile(cfgPath); err == nil && len(raw) > 0 {
		existingRaw = raw
		if !strings.Contains(string(raw), "# Managed by MCore") {
			_ = os.WriteFile(cfgPath+".bak", raw, 0o600)
		}
	}

	// Preserve existing [mcp_servers.*] sections when switching to relay mode.
	preservedMCP := extractCodexMCPSections(string(existingRaw))

	if model == "" {
		model = "gpt-5-codex"
	}
	if baseURL == "" {
		baseURL = "https://api.openai.com/v1"
	}
	var b strings.Builder
	b.WriteString("# Managed by MCore (backup saved as config.toml.bak if preexisting)\n")
	fmt.Fprintf(&b, "model = %q\n", model)
	b.WriteString("model_provider = \"mcore_custom\"\n\n")
	b.WriteString("[model_providers.mcore_custom]\n")
	b.WriteString("name = \"MCore Provider\"\n")
	fmt.Fprintf(&b, "base_url = %q\n", baseURL)
	// Use requires_openai_auth = true so Codex reads OPENAI_API_KEY from ~/.codex/auth.json
	// without failing with "Missing environment variable: OPENAI_API_KEY" in shells.
	b.WriteString("requires_openai_auth = true\n")
	b.WriteString("wire_api = \"responses\"\n")
	if preservedMCP != "" {
		b.WriteString("\n" + preservedMCP + "\n")
	}

	if err := os.WriteFile(cfgPath, []byte(b.String()), 0o600); err != nil {
		return "", err
	}
	// Also sync auth.json when API key is provided (preserving existing OAuth tokens).
	if apiKey != "" {
		authPath := filepath.Join(dir, "auth.json")
		authMap := map[string]any{}
		if raw, err := os.ReadFile(authPath); err == nil {
			_ = json.Unmarshal(raw, &authMap)
		}
		authMap["OPENAI_API_KEY"] = apiKey
		if out, err := json.MarshalIndent(authMap, "", "  "); err == nil {
			_ = os.WriteFile(authPath, out, 0o600)
		}
	}
	return cfgPath, nil
}

func extractCodexMCPSections(content string) string {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	var out []string
	capturing := false
	for _, line := range lines {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "[") && strings.HasSuffix(trim, "]") {
			capturing = strings.HasPrefix(trim, "[mcp_servers.")
		}
		if capturing {
			out = append(out, line)
		}
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

func stripCodexMCoreProvider(content string) string {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	var out []string
	skippingProvider := false
	for _, line := range lines {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "# Managed by MCore") {
			continue
		}
		if strings.HasPrefix(trim, "[") && strings.HasSuffix(trim, "]") {
			if trim == "[model_providers.mcore_custom]" {
				skippingProvider = true
				continue
			}
			skippingProvider = false
		}
		if skippingProvider {
			continue
		}
		if strings.HasPrefix(trim, "model_provider") && strings.Contains(trim, "mcore_custom") {
			continue
		}
		out = append(out, line)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

func restoreCodexOAuth(userHome string) (string, string, error) {
	dir := filepath.Join(userHome, ".codex")
	cfgPath := filepath.Join(dir, "config.toml")
	bakPath := cfgPath + ".bak"

	var currentMCP string
	if curRaw, err := os.ReadFile(cfgPath); err == nil {
		currentMCP = extractCodexMCPSections(string(curRaw))
	}

	var restoredDesc string
	if bakRaw, err := os.ReadFile(bakPath); err == nil && len(bakRaw) > 0 && !strings.Contains(string(bakRaw), "mcore_custom") {
		content := strings.TrimRight(string(bakRaw), "\r\n")
		if currentMCP != "" && !strings.Contains(content, "[mcp_servers.mcore-cli-mesh]") {
			content += "\n\n" + currentMCP
		}
		if err := os.WriteFile(cfgPath, []byte(content+"\n"), 0o600); err != nil {
			return cfgPath, "", err
		}
		restoredDesc = "已从 config.toml.bak 还原 Codex 原生 OAuth 配置"
	} else if curRaw, err := os.ReadFile(cfgPath); err == nil {
		cleaned := stripCodexMCoreProvider(string(curRaw))
		if cleaned != "" {
			cleaned += "\n"
		}
		if err := os.WriteFile(cfgPath, []byte(cleaned), 0o600); err != nil {
			return cfgPath, "", err
		}
		restoredDesc = "已清除 Codex 的 mcore_custom 中转配置，恢复原生 OAuth 登录"
	} else {
		restoredDesc = "Codex 当前无中转覆盖，保持原生 OAuth 登录"
	}

	// If auth.json holds ChatGPT OAuth tokens, clear stale injected OPENAI_API_KEY so OAuth takes precedence cleanly.
	authPath := filepath.Join(dir, "auth.json")
	if raw, err := os.ReadFile(authPath); err == nil && len(raw) > 0 {
		var authMap map[string]any
		if json.Unmarshal(raw, &authMap) == nil {
			if hasCodexOAuth(userHome) {
				authMap["OPENAI_API_KEY"] = nil
				if out, merr := json.MarshalIndent(authMap, "", "  "); merr == nil {
					_ = os.WriteFile(authPath, out, 0o600)
				}
			}
		}
	}
	return cfgPath, restoredDesc, nil
}

func configureClaude(userHome, baseURL, apiKey, model, proxyHTTP string, forceInject bool) (string, error) {
	dir := filepath.Join(userHome, ".claude")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	cfgPath := filepath.Join(dir, "settings.json")
	root := map[string]any{}
	if raw, err := os.ReadFile(cfgPath); err == nil && len(raw) > 0 {
		_ = json.Unmarshal(raw, &root)
	}
	envMap, ok := root["env"].(map[string]any)
	if !ok || envMap == nil {
		envMap = map[string]any{}
	}
	// Protect native Claude OAuth (~/.claude/.credentials.json) unless user explicitly clicks "注入中转".
	if forceInject || !hasClaudeOAuth(userHome) {
		if baseURL != "" {
			// Anthropic SDK appends /v1/messages automatically; strip trailing /v1 if present.
			anthBase := strings.TrimSuffix(baseURL, "/v1")
			envMap["ANTHROPIC_BASE_URL"] = anthBase
		}
		if apiKey != "" {
			envMap["ANTHROPIC_AUTH_TOKEN"] = apiKey
		}
		// Never write non-Claude model names (e.g. gpt-6.2-sol / deepseek-chat) into ANTHROPIC_MODEL.
		if isClaudeModelName(model) {
			envMap["ANTHROPIC_MODEL"] = model
		} else {
			delete(envMap, "ANTHROPIC_MODEL")
		}
	}
	if proxyHTTP != "" {
		envMap["HTTP_PROXY"] = proxyHTTP
		envMap["HTTPS_PROXY"] = proxyHTTP
	}
	root["env"] = envMap
	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(cfgPath, out, 0o600); err != nil {
		return "", err
	}
	return cfgPath, nil
}

func restoreClaudeOAuth(userHome string) (string, string, error) {
	dir := filepath.Join(userHome, ".claude")
	cfgPath := filepath.Join(dir, "settings.json")
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		if os.IsNotExist(err) {
			return cfgPath, "Claude 当前无中转覆盖，保持原生 OAuth 登录", nil
		}
		return cfgPath, "", err
	}
	root := map[string]any{}
	if len(raw) > 0 {
		if uerr := json.Unmarshal(raw, &root); uerr != nil {
			return cfgPath, "", uerr
		}
	}
	if envMap, ok := root["env"].(map[string]any); ok && envMap != nil {
		delete(envMap, "ANTHROPIC_BASE_URL")
		delete(envMap, "ANTHROPIC_AUTH_TOKEN")
		delete(envMap, "ANTHROPIC_API_KEY")
		delete(envMap, "ANTHROPIC_MODEL")
		root["env"] = envMap
	}
	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return cfgPath, "", err
	}
	if err := os.WriteFile(cfgPath, out, 0o600); err != nil {
		return cfgPath, "", err
	}
	return cfgPath, "已清除 Claude 的 ANTHROPIC_BASE_URL / TOKEN / MODEL 覆盖，恢复原生 OAuth 登录", nil
}

func configureAgy(userHome string) (string, error) {
	dir := filepath.Join(userHome, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	cfgPath := filepath.Join(dir, "settings.json")
	root := map[string]any{}
	if raw, err := os.ReadFile(cfgPath); err == nil && len(raw) > 0 {
		_ = json.Unmarshal(raw, &root)
	}
	if _, exists := root["theme"]; !exists {
		root["theme"] = "auto"
	}
	root["configuredBy"] = "mcore"
	root["configuredAt"] = time.Now().Format(time.RFC3339)
	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(cfgPath, out, 0o600); err != nil {
		return "", err
	}
	return cfgPath, nil
}
