package clitools

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"mcore/internal/fsutil"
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
	BaseURL              string
	APIKey               string
	Model                string
	ProxyHTTP            string // e.g. "http://127.0.0.1:10809" when proxy should be written
	ForceInject          bool   // when true, explicitly injects relay config even if OAuth exists (always backs up first)
	DisableTelemetry     bool
	DisableTelemetryFunc func() bool // optional live reader evaluated inside claudeConfigMu to prevent stale races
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
		st.Configured = isToolConfiguredByMCore(id, st.ConfigPath)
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
	var hasProviderKey bool
	var hasProviderSection bool
	for _, line := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
		trim := strings.TrimSpace(line)
		if trim == "" || strings.HasPrefix(trim, "#") {
			continue
		}
		// Strip inline comments outside quotes conservatively for key inspection.
		if idx := strings.Index(trim, " #"); idx >= 0 {
			trim = strings.TrimSpace(trim[:idx])
		}
		if strings.HasPrefix(trim, "[model_providers.") && strings.HasSuffix(trim, "]") {
			hasProviderSection = true
		}
		if strings.HasPrefix(trim, "model_provider") {
			if k, v, ok := strings.Cut(trim, "="); ok && strings.TrimSpace(k) == "model_provider" {
				val := strings.Trim(strings.TrimSpace(v), `"'`)
				if val != "" && !strings.EqualFold(val, "openai") {
					hasProviderKey = true
				}
			}
		}
		if strings.HasPrefix(trim, "env_key") && strings.Contains(trim, "OPENAI_API_KEY") {
			hasEnvKey = true
		}
		if baseURL == "" && strings.HasPrefix(trim, "base_url") {
			if k, val, ok := strings.Cut(trim, "="); ok && strings.TrimSpace(k) == "base_url" {
				baseURL = strings.Trim(strings.TrimSpace(val), `"'`)
			}
		}
	}
	isCustom = hasProviderKey && (hasProviderSection || baseURL != "")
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
				filepath.Join(localAppData, "Programs", "Antigravity IDE", "bin"),
				filepath.Join(localAppData, "Programs", "antigravity-cli"),
				filepath.Join(localAppData, "Microsoft", "WinGet", "Links"),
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
		cmd = execCommand(ctx, npmBin, "install", "-g", "@openai/codex")
	case ToolClaude:
		npmBin := findBinary("npm", userHome)
		if npmBin == "" {
			return fmt.Errorf("未检测到 npm / Node.js，请先安装 Node.js（Windows 可运行 winget install OpenJS.NodeJS.LTS）")
		}
		emit("执行: npm install -g @anthropic-ai/claude-code")
		cmd = execCommand(ctx, npmBin, "install", "-g", "@anthropic-ai/claude-code")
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

	if len(proxyEnv) > 0 {
		emit("已自动注入本地代理环境变量进行加速下载")
	}
	cmd.Env = mergeEnv(os.Environ(), proxyEnv)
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

	// Per os/exec contract, finish reading StdoutPipe/StderrPipe before calling Wait.
	wg.Wait()
	waitErr := cmd.Wait()
	if waitErr != nil {
		return fmt.Errorf("安装 %s 失败: %w", id, waitErr)
	}
	if id == ToolAgy || id == ToolClaude || id == ToolCodex {
		bin := findBinary(string(id), userHome)
		if bin == "" {
			return fmt.Errorf("安装命令已结束，但未在本机找到 %s 可执行文件（请检查代理/网络状态或上方安装日志）", id)
		}
		emit(fmt.Sprintf("✓ 已定位 %s 可执行文件: %s", id, bin))
	}
	emit(fmt.Sprintf("✓ %s 安装完成", id))
	return nil
}

func mergeEnv(base, overrides []string) []string {
	if len(overrides) == 0 {
		return append([]string(nil), base...)
	}
	overrideKeys := map[string]struct{}{}
	for _, kv := range overrides {
		if k, _, ok := strings.Cut(kv, "="); ok {
			key := k
			if runtime.GOOS == "windows" {
				key = strings.ToUpper(key)
			}
			overrideKeys[key] = struct{}{}
		}
	}
	out := make([]string, 0, len(base)+len(overrides))
	for _, kv := range base {
		if k, _, ok := strings.Cut(kv, "="); ok {
			key := k
			if runtime.GOOS == "windows" {
				key = strings.ToUpper(key)
			}
			if _, exists := overrideKeys[key]; exists {
				continue
			}
		}
		out = append(out, kv)
	}
	return append(out, overrides...)
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	return fsutil.WriteFileAtomic(path, data, perm)
}

func validateHTTPProxyURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("无效的代理地址: %s", raw)
	}
	if u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "socks5" {
		return "", fmt.Errorf("不支持的代理协议: %s", u.Scheme)
	}
	return u.String(), nil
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
		return configureClaude(userHome, baseURL, apiKey, model, strings.TrimSpace(cfg.ProxyHTTP), cfg.ForceInject, cfg.DisableTelemetry, cfg.DisableTelemetryFunc)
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
		safeProxy, err := validateHTTPProxyURL(proxyHTTP)
		if err != nil {
			return err
		}
		args = append(args, "--proxy-server="+safeProxy)
	}
	cmd := exec.Command(appBin, args...)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

func runStreamedCmd(ctx context.Context, cmd *exec.Cmd, proxyEnv []string, emit func(string)) error {
	cmd.Env = mergeEnv(os.Environ(), proxyEnv)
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
	wg.Wait()
	return cmd.Wait()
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
	if err := writeFileAtomic(cfgPath, out, 0o600); err != nil {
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
	if info, err := os.Stat(filepath.Join(userHome, ".claude", ".credentials.json")); err == nil && !info.IsDir() && info.Size() > 0 {
		return true
	}
	// On macOS / Keychain setups, Claude Code stores oauthAccount metadata in ~/.claude.json.
	if raw, err := os.ReadFile(filepath.Join(userHome, ".claude.json")); err == nil && len(raw) > 0 {
		var m map[string]any
		if json.Unmarshal(raw, &m) == nil {
			if acct, ok := m["oauthAccount"].(map[string]any); ok && len(acct) > 0 {
				return true
			}
		}
	}
	return false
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
	// Require explicit API Key whenever injecting a custom relay endpoint (prevents sending OAuth/old tokens to third-party host).
	if strings.TrimSpace(apiKey) == "" && (forceInject || (baseURL != "" && !strings.EqualFold(baseURL, "https://api.openai.com/v1"))) {
		return "", fmt.Errorf("配置自定义中转端点必须提供独立的 API Key（避免将原生 OAuth 凭据发往中转站）")
	}

	// Backup existing non-MCore config strictly once (O_CREATE|O_EXCL); abort if backup creation fails unexpectedly.
	var existingRaw []byte
	if raw, err := os.ReadFile(cfgPath); err == nil && len(raw) > 0 {
		existingRaw = raw
		if !strings.Contains(string(raw), "# Managed by MCore") {
			f, oerr := os.OpenFile(cfgPath+".bak", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			if oerr == nil {
				_, werr := f.Write(raw)
				cerr := f.Close()
				if werr != nil || cerr != nil {
					_ = os.Remove(cfgPath + ".bak")
					return "", fmt.Errorf("写入 Codex 原始配置备份失败: %v", werr)
				}
			} else if !os.IsExist(oerr) {
				return "", fmt.Errorf("创建 Codex 原始配置备份失败: %w", oerr)
			}
		}
	}

	// Commit auth.json BEFORE switching config.toml so a corrupted/failed auth.json never leaves config.toml pointing at the new relay.
	if apiKey != "" {
		authPath := filepath.Join(dir, "auth.json")
		authMap := map[string]any{}
		if raw, err := os.ReadFile(authPath); err == nil && len(strings.TrimSpace(string(raw))) > 0 {
			if uerr := json.Unmarshal(raw, &authMap); uerr != nil || authMap == nil {
				return "", fmt.Errorf("解析现有 %s 失败，已中止写入以防覆盖凭据: %w", authPath, uerr)
			}
		}
		authMap["OPENAI_API_KEY"] = apiKey
		out, merr := json.MarshalIndent(authMap, "", "  ")
		if merr != nil {
			return "", merr
		}
		if werr := writeFileAtomic(authPath, out, 0o600); werr != nil {
			return "", werr
		}
	}

	// Preserve existing top-level keys (e.g. sandbox_mode, approval_policy) ABOVE tables
	// and preserve all user tables ([projects.*], [profiles.*], [mcp_servers.*], [tui], etc.) BELOW.
	preservedTop, preservedTables := splitCodexPreservedTOML(string(existingRaw))

	if model == "" {
		model = "gpt-5-codex"
	}
	if baseURL == "" {
		baseURL = "https://api.openai.com/v1"
	}
	var b strings.Builder
	b.WriteString("# Managed by MCore (backup saved as config.toml.bak if preexisting)\n")
	fmt.Fprintf(&b, "model = %q\n", model)
	b.WriteString("model_provider = \"mcore_custom\"\n")
	if preservedTop != "" {
		b.WriteString(preservedTop + "\n")
	}
	b.WriteString("\n[model_providers.mcore_custom]\n")
	b.WriteString("name = \"MCore Provider\"\n")
	fmt.Fprintf(&b, "base_url = %q\n", baseURL)
	// Use requires_openai_auth = true so Codex reads OPENAI_API_KEY from ~/.codex/auth.json
	// without failing with "Missing environment variable: OPENAI_API_KEY" in shells.
	b.WriteString("requires_openai_auth = true\n")
	b.WriteString("wire_api = \"responses\"\n")
	if preservedTables != "" {
		b.WriteString("\n" + preservedTables + "\n")
	}

	if err := writeFileAtomic(cfgPath, []byte(b.String()), 0o600); err != nil {
		return "", err
	}
	return cfgPath, nil
}

// splitCodexPreservedTOML separates preexisting top-level key-value lines (keeping sandbox_mode,
// approval_policy, etc. at TOML root scope!) from [table] sections, stripping only MCore's own
// model/model_provider and [model_providers.mcore_custom].
func splitCodexPreservedTOML(content string) (topLevel string, tables string) {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	var topLines, tableLines []string
	inTable := false
	skippingProvider := false
	for _, line := range lines {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "# Managed by MCore") {
			continue
		}
		if strings.HasPrefix(trim, "[") && strings.HasSuffix(trim, "]") {
			inTable = true
			if trim == "[model_providers.mcore_custom]" {
				skippingProvider = true
				continue
			}
			skippingProvider = false
		}
		if skippingProvider {
			continue
		}
		if !inTable {
			if k, _, ok := strings.Cut(trim, "="); ok {
				key := strings.TrimSpace(k)
				if key == "model" || key == "model_provider" {
					continue
				}
			}
			if trim != "" {
				topLines = append(topLines, line)
			}
		} else {
			tableLines = append(tableLines, line)
		}
	}
	return strings.TrimSpace(strings.Join(topLines, "\n")), strings.TrimSpace(strings.Join(tableLines, "\n"))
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

func extractCodexMCoreMeshMCP(content string) string {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	var out []string
	capturing := false
	for _, line := range lines {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "[") && strings.HasSuffix(trim, "]") {
			capturing = trim == "[mcp_servers.mcore-cli-mesh]"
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

func extractCodexTopKey(content, wantKey string) string {
	for _, line := range strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n") {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "[") && strings.HasSuffix(trim, "]") {
			break
		}
		if k, v, ok := strings.Cut(trim, "="); ok && strings.TrimSpace(k) == wantKey {
			return strings.Trim(strings.TrimSpace(v), `"'`)
		}
	}
	return ""
}

func restoreCodexOAuth(userHome string) (string, string, error) {
	dir := filepath.Join(userHome, ".codex")
	cfgPath := filepath.Join(dir, "config.toml")
	bakPath := cfgPath + ".bak"

	var restoredDesc string
	if curRaw, err := os.ReadFile(cfgPath); err == nil {
		// Strip ONLY MCore's provider block from the live config.toml so user edits made after injection
		// (new MCP servers, [projects.*], sandbox settings) are preserved instead of overwritten by an old backup!
		topRest, tablesRest := splitCodexPreservedTOML(string(curRaw))
		origModel := ""
		origProvider := ""
		if bakRaw, berr := os.ReadFile(bakPath); berr == nil && len(bakRaw) > 0 && !strings.Contains(string(bakRaw), "mcore_custom") {
			origModel = extractCodexTopKey(string(bakRaw), "model")
			origProvider = extractCodexTopKey(string(bakRaw), "model_provider")
		}
		var b strings.Builder
		if origModel != "" {
			fmt.Fprintf(&b, "model = %q\n", origModel)
		}
		if origProvider != "" && origProvider != "mcore_custom" {
			fmt.Fprintf(&b, "model_provider = %q\n", origProvider)
		}
		if topRest != "" {
			b.WriteString(topRest + "\n")
		}
		if tablesRest != "" {
			if b.Len() > 0 {
				b.WriteString("\n")
			}
			b.WriteString(tablesRest + "\n")
		}
		if err := writeFileAtomic(cfgPath, []byte(b.String()), 0o600); err != nil {
			return cfgPath, "", err
		}
		restoredDesc = "已清除 Codex 的 mcore_custom 中转配置并保留原有设置，恢复原生 OAuth 登录"
	} else {
		restoredDesc = "Codex 当前无中转覆盖，保持原生 OAuth 登录"
	}

	// If auth.json holds ChatGPT OAuth tokens, remove stale injected OPENAI_API_KEY so OAuth takes precedence cleanly.
	authPath := filepath.Join(dir, "auth.json")
	if raw, err := os.ReadFile(authPath); err == nil && len(raw) > 0 {
		var authMap map[string]any
		if json.Unmarshal(raw, &authMap) == nil && authMap != nil {
			if hasCodexOAuth(userHome) {
				delete(authMap, "OPENAI_API_KEY")
				if out, merr := json.MarshalIndent(authMap, "", "  "); merr == nil {
					_ = writeFileAtomic(authPath, out, 0o600)
				}
			}
		}
	}
	return cfgPath, restoredDesc, nil
}

func configureClaude(userHome, baseURL, apiKey, model, proxyHTTP string, forceInject, disableTelemetry bool, liveDisableFn func() bool) (string, error) {
	claudeConfigMu.Lock()
	defer claudeConfigMu.Unlock()

	if liveDisableFn != nil {
		disableTelemetry = liveDisableFn()
	}

	rootFS, dir, dirExisted, err := openSafeClaudeRoot(userHome, true)
	if err != nil {
		return "", err
	}
	defer rootFS.Close()

	snap, err := captureClaudeSnapshot(rootFS, dir, dirExisted)
	if err != nil {
		return "", err
	}
	cfgPath := filepath.Join(dir, claudeSettingsFile)
	root := map[string]any{}
	if snap.SettingsExisted && len(strings.TrimSpace(string(snap.SettingsBytes))) > 0 {
		if uerr := json.Unmarshal(snap.SettingsBytes, &root); uerr != nil || root == nil {
			return "", fmt.Errorf("解析现有 %s 失败，已中止写入以防覆盖原配置: %w", cfgPath, uerr)
		}
	}
	envMap, err := extractStrictEnvMap(root, cfgPath, true)
	if err != nil {
		return "", err
	}
	// Protect native Claude OAuth unless user explicitly clicks "注入中转".
	if forceInject || !hasClaudeOAuth(userHome) {
		// Prevent sending an old ANTHROPIC_AUTH_TOKEN/ANTHROPIC_API_KEY (either from settings.json or env)
		// to a newly configured ANTHROPIC_BASE_URL on BOTH normal configure AND explicit ForceInject.
		if forceInject && (baseURL == "" || apiKey == "") {
			return "", fmt.Errorf("注入 Claude 中转配置需要同时提供 API Base URL 和 API Key（防止旧令牌泄漏到新中转站）")
		}
		if baseURL != "" && apiKey == "" {
			oldTok, _ := envMap["ANTHROPIC_AUTH_TOKEN"].(string)
			oldKey, _ := envMap["ANTHROPIC_API_KEY"].(string)
			oldURL, _ := envMap["ANTHROPIC_BASE_URL"].(string)
			anthBase := strings.TrimSuffix(baseURL, "/v1")
			hasExistingCred := strings.TrimSpace(oldTok) != "" || strings.TrimSpace(oldKey) != "" ||
				strings.TrimSpace(os.Getenv("ANTHROPIC_AUTH_TOKEN")) != "" || strings.TrimSpace(os.Getenv("ANTHROPIC_API_KEY")) != ""
			if hasExistingCred && !strings.EqualFold(strings.TrimSpace(oldURL), anthBase) {
				return "", fmt.Errorf("更改 Claude API Base URL 时必须同时提供对应 API Key，以防旧令牌发往新地址")
			}
		}
		// Snapshot user's preexisting ANTHROPIC_* env values strictly once before MCore injects overrides
		// so restoreClaudeOAuth can restore user's original non-MCore keys instead of deleting them!
		bakPath := filepath.Join(dir, ".mcore-claude-env.bak.json")
		if _, serr := os.Stat(bakPath); os.IsNotExist(serr) {
			origEnv := map[string]any{}
			for _, k := range []string{"ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_API_KEY", "ANTHROPIC_MODEL"} {
				if v, exists := envMap[k]; exists {
					origEnv[k] = v
				}
			}
			if bData, berr := json.MarshalIndent(origEnv, "", "  "); berr == nil {
				_ = rootWriteFileAtomic(rootFS, ".mcore-claude-env.bak.json", bakPath, bData)
			}
		}
		if baseURL != "" {
			// Anthropic SDK appends /v1/messages automatically; strip trailing /v1 if present.
			anthBase := strings.TrimSuffix(baseURL, "/v1")
			envMap["ANTHROPIC_BASE_URL"] = anthBase
		}
		if apiKey != "" {
			envMap["ANTHROPIC_AUTH_TOKEN"] = apiKey
			delete(envMap, "ANTHROPIC_API_KEY")
		}
		// Never write non-Claude model names (e.g. gpt-6.2-sol / deepseek-chat) into ANTHROPIC_MODEL.
		if isClaudeModelName(model) {
			envMap["ANTHROPIC_MODEL"] = model
		} else {
			delete(envMap, "ANTHROPIC_MODEL")
		}
	}
	if proxyHTTP != "" {
		safeProxy, err := validateHTTPProxyURL(proxyHTTP)
		if err != nil {
			return "", err
		}
		envMap["HTTP_PROXY"] = safeProxy
		envMap["HTTPS_PROXY"] = safeProxy
	}
	var state telemetryOwnershipState
	if disableTelemetry {
		state, err = loadTelemetryStateFromRoot(rootFS, dir)
		if err != nil {
			return "", err
		}
		// During gateway config re-sync, preserve any subsequent manual user override on telemetry keys.
		applyManagedClaudeTelemetry(envMap, &state, true, true)
	}
	root["env"] = envMap
	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return "", err
	}
	out = append(out, '\n')
	if len(out) > maxClaudeConfigBytes {
		return "", fmt.Errorf("待写入配置文件 %s 超过 4 MiB 安全上限", cfgPath)
	}
	if disableTelemetry {
		if _, err := encodeTelemetryState(state); err != nil {
			return "", err
		}
	}
	if err := rootWriteFileAtomic(rootFS, claudeSettingsFile, cfgPath, out); err != nil {
		return "", err
	}
	if disableTelemetry {
		if _, err := saveTelemetryStateInRoot(rootFS, dir, snap, state); err != nil {
			if rbErr := restoreSnapshotInRoot(rootFS, dir, snap); rbErr != nil {
				return "", fmt.Errorf("写入遥测归属状态失败 (%v)，且回滚原配置失败 (%w)", err, rbErr)
			}
			return "", fmt.Errorf("写入遥测归属状态失败（已回滚 %s）: %w", cfgPath, err)
		}
	}
	return cfgPath, nil
}

func restoreClaudeOAuth(userHome string) (string, string, error) {
	claudeConfigMu.Lock()
	defer claudeConfigMu.Unlock()

	rootFS, dir, _, err := openSafeClaudeRoot(userHome, false)
	cfgPath := filepath.Join(userHome, ".claude", claudeSettingsFile)
	if err != nil {
		return cfgPath, "", err
	}
	if rootFS == nil {
		return cfgPath, "Claude 当前无中转覆盖，保持原生 OAuth 登录", nil
	}
	defer rootFS.Close()

	cfgPath = filepath.Join(dir, claudeSettingsFile)
	exists, raw, err := rootReadRegularFile(rootFS, claudeSettingsFile, cfgPath)
	if err != nil {
		return cfgPath, "", err
	}
	if !exists {
		return cfgPath, "Claude 当前无中转覆盖，保持原生 OAuth 登录", nil
	}
	root := map[string]any{}
	if len(strings.TrimSpace(string(raw))) > 0 {
		if uerr := json.Unmarshal(raw, &root); uerr != nil || root == nil {
			return cfgPath, "", fmt.Errorf("解析 %s 失败: %w", cfgPath, uerr)
		}
	}
	envMap, eerr := extractStrictEnvMap(root, cfgPath, false)
	if eerr != nil {
		return cfgPath, "", eerr
	}
	if envMap != nil {
		const bakName = ".mcore-claude-env.bak.json"
		bakPath := filepath.Join(dir, bakName)
		var origEnv map[string]any
		if bakExists, bakRaw, berr := rootReadRegularFile(rootFS, bakName, bakPath); berr == nil && bakExists && len(bakRaw) > 0 {
			_ = json.Unmarshal(bakRaw, &origEnv)
		}
		for _, k := range []string{
			"ANTHROPIC_BASE_URL",
			"ANTHROPIC_AUTH_TOKEN",
			"ANTHROPIC_API_KEY",
			"ANTHROPIC_MODEL",
			"ANTHROPIC_DEFAULT_SONNET_MODEL",
			"ANTHROPIC_DEFAULT_OPUS_MODEL",
			"ANTHROPIC_DEFAULT_HAIKU_MODEL",
		} {
			if origEnv != nil {
				if v, had := origEnv[k]; had {
					envMap[k] = v
					continue
				}
			}
			delete(envMap, k)
		}
		if ok, rerr := rootEnsureRegularIfExists(rootFS, bakName, bakPath); rerr == nil && ok {
			_ = rootFS.Remove(bakName)
		}
		root["env"] = envMap
	}
	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return cfgPath, "", err
	}
	out = append(out, '\n')
	if err := rootWriteFileAtomic(rootFS, claudeSettingsFile, cfgPath, out); err != nil {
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
	if raw, err := os.ReadFile(cfgPath); err == nil && len(strings.TrimSpace(string(raw))) > 0 {
		if uerr := json.Unmarshal(raw, &root); uerr != nil || root == nil {
			return "", fmt.Errorf("解析现有 %s 失败，已中止写入以防覆盖原配置: %w", cfgPath, uerr)
		}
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
	if err := writeFileAtomic(cfgPath, out, 0o600); err != nil {
		return "", err
	}
	return cfgPath, nil
}
