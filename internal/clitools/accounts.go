package clitools

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
)

// MaxAccountsPerTool caps the number of accounts (slot 1 primary + slots 2..MaxAccountsPerTool)
// per AI CLI tool so directory names stay predictable and bounded.
const MaxAccountsPerTool = 20

// MultiAccountTools returns the AI CLI tools that support MCore multi-account isolation.
func MultiAccountTools() []ToolID {
	return []ToolID{ToolAgy, ToolClaude, ToolCodex}
}

// IsMultiAccountBase reports whether id is a primary AI CLI tool that supports isolated extra accounts.
func IsMultiAccountBase(id ToolID) bool {
	return id == ToolAgy || id == ToolClaude || id == ToolCodex
}

// ParseAccountID splits an account identifier into its base CLI tool and 1-based slot number.
// Slot 1 is the primary user account ("agy", "claude", "codex"); slots 2..MaxAccountsPerTool are
// isolated MCore profiles ("agy2", "agy3", "claude2", "codex2", ...).
func ParseAccountID(id ToolID) (base ToolID, slot int, ok bool) {
	raw := strings.ToLower(strings.TrimSpace(string(id)))
	if raw == "" {
		return "", 0, false
	}
	for _, b := range MultiAccountTools() {
		prefix := string(b)
		if raw == prefix {
			return b, 1, true
		}
		if !strings.HasPrefix(raw, prefix) {
			continue
		}
		rest := raw[len(prefix):]
		if len(rest) == 0 || rest[0] == '0' {
			return "", 0, false
		}
		for i := 0; i < len(rest); i++ {
			if rest[i] < '0' || rest[i] > '9' {
				return "", 0, false
			}
		}
		n, err := strconv.Atoi(rest)
		if err != nil || n < 2 || n > MaxAccountsPerTool {
			return "", 0, false
		}
		return b, n, true
	}
	return "", 0, false
}

// FormatAccountID formats a base tool + slot number into its canonical ToolID.
func FormatAccountID(base ToolID, slot int) ToolID {
	if slot <= 1 {
		return base
	}
	return ToolID(fmt.Sprintf("%s%d", base, slot))
}

// BaseTool returns the CLI whose binary an agent/account identifier runs
// (for example agy2/agy3 -> agy, claude2 -> claude, codex2 -> codex).
func BaseTool(id ToolID) ToolID {
	if base, _, ok := ParseAccountID(id); ok {
		return base
	}
	return id
}

// IsExtraAccount reports whether id names an isolated extra account slot (>= 2).
func IsExtraAccount(id ToolID) bool {
	_, slot, ok := ParseAccountID(id)
	return ok && slot >= 2
}

// AccountHome returns the isolated profile home directory for an extra account under MCore's data directory.
// Returns "" if mcoreHome is empty or id is not a valid extra account.
func AccountHome(mcoreHome string, id ToolID) string {
	if strings.TrimSpace(mcoreHome) == "" {
		return ""
	}
	base, slot, ok := ParseAccountID(id)
	if !ok || slot < 2 {
		return ""
	}
	return filepath.Join(mcoreHome, "cli-profiles", string(FormatAccountID(base, slot)))
}

// AccountMarkerDir returns the CLI-specific subdirectory that marks an extra profile as initialized.
func AccountMarkerDir(mcoreHome string, id ToolID) string {
	home := AccountHome(mcoreHome, id)
	if home == "" {
		return ""
	}
	switch BaseTool(id) {
	case ToolAgy:
		return filepath.Join(home, ".gemini")
	case ToolClaude:
		return filepath.Join(home, ".claude")
	case ToolCodex:
		return filepath.Join(home, ".codex")
	default:
		return ""
	}
}

// AccountInitialized reports whether id is ready to use.
// Primary accounts (slot 1) always report true; extra accounts require their marker directory to exist.
func AccountInitialized(mcoreHome string, id ToolID) bool {
	_, slot, ok := ParseAccountID(id)
	if !ok {
		return false
	}
	if slot == 1 {
		return true
	}
	marker := AccountMarkerDir(mcoreHome, id)
	if marker == "" {
		return false
	}
	info, err := os.Stat(marker)
	return err == nil && info.IsDir()
}

// ListAccounts returns all available accounts for base (always starting with primary slot 1,
// followed by initialized extra accounts sorted by slot number: e.g. agy, agy2, agy3).
func ListAccounts(mcoreHome string, base ToolID) []ToolID {
	base = BaseTool(base)
	if !IsMultiAccountBase(base) {
		return nil
	}
	out := []ToolID{base}
	if strings.TrimSpace(mcoreHome) == "" {
		return out
	}
	entries, err := os.ReadDir(filepath.Join(mcoreHome, "cli-profiles"))
	if err != nil {
		return out
	}
	type item struct {
		id   ToolID
		slot int
	}
	var extras []item
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		b, slot, ok := ParseAccountID(ToolID(ent.Name()))
		if !ok || b != base || slot < 2 {
			continue
		}
		id := FormatAccountID(b, slot)
		if AccountInitialized(mcoreHome, id) {
			extras = append(extras, item{id: id, slot: slot})
		}
	}
	sort.Slice(extras, func(i, j int) bool { return extras[i].slot < extras[j].slot })
	for _, it := range extras {
		out = append(out, it.id)
	}
	return out
}

// ListAllExtraAccounts returns all initialized extra accounts across agy, claude, and codex.
func ListAllExtraAccounts(mcoreHome string) []ToolID {
	var out []ToolID
	for _, base := range MultiAccountTools() {
		accts := ListAccounts(mcoreHome, base)
		if len(accts) > 1 {
			out = append(out, accts[1:]...)
		}
	}
	return out
}

// NextAccountSlot returns the smallest uninitialized extra slot ID for base (e.g. agy2, claude2, codex2).
func NextAccountSlot(mcoreHome string, base ToolID) (ToolID, error) {
	base = BaseTool(base)
	if !IsMultiAccountBase(base) {
		return "", fmt.Errorf("不支持为 %s 创建多账号隔离目录", base)
	}
	for slot := 2; slot <= MaxAccountsPerTool; slot++ {
		cand := FormatAccountID(base, slot)
		if !AccountInitialized(mcoreHome, cand) {
			return cand, nil
		}
	}
	return "", fmt.Errorf("%s 最多支持 %d 个隔离账号", base, MaxAccountsPerTool)
}

// InitAccountProfile creates an isolated profile home for any extra account (agy2..N, claude2..N, codex2..N)
// and seeds non-credential settings & rules from the primary home. Existing files are never overwritten.
func InitAccountProfile(mcoreHome, userHome string, id ToolID) (string, error) {
	if strings.TrimSpace(mcoreHome) == "" {
		return "", fmt.Errorf("未指定 MCore 数据目录")
	}
	base, slot, ok := ParseAccountID(id)
	if !ok || slot < 2 {
		return "", fmt.Errorf("无效的隔离账号标识 %q（支持 agy2..N / claude2..N / codex2..N）", id)
	}
	if userHome == "" {
		var err error
		userHome, err = os.UserHomeDir()
		if err != nil {
			return "", err
		}
	}
	canonID := FormatAccountID(base, slot)
	home := AccountHome(mcoreHome, canonID)

	switch base {
	case ToolAgy:
		if err := os.MkdirAll(filepath.Join(home, ".gemini", "antigravity-cli"), 0o700); err != nil {
			return "", err
		}
		for _, rel := range []string{
			filepath.Join(".gemini", "antigravity-cli", "settings.json"),
			filepath.Join(".gemini", "config", "mcp_config.json"),
			filepath.Join(".gemini", "GEMINI.md"),
		} {
			if err := seedFileIfMissing(filepath.Join(userHome, rel), filepath.Join(home, rel)); err != nil {
				return "", err
			}
		}
	case ToolClaude:
		if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
			return "", err
		}
		if err := seedClaudeSettingsForIsolatedProfile(filepath.Join(userHome, ".claude", "settings.json"), filepath.Join(home, ".claude", "settings.json")); err != nil {
			return "", err
		}
		if err := seedFileIfMissing(filepath.Join(userHome, ".claude", "CLAUDE.md"), filepath.Join(home, ".claude", "CLAUDE.md")); err != nil {
			return "", err
		}
		// Seed only mcpServers from primary ~/.claude.json into $CLAUDE_CONFIG_DIR/.claude.json
		// (where Claude Code reads MCP when CLAUDE_CONFIG_DIR is set) so OAuth account metadata is NEVER copied.
		if err := seedClaudeMCPOnly(filepath.Join(userHome, ".claude.json"), filepath.Join(home, ".claude", ".claude.json")); err != nil {
			return "", err
		}
	case ToolCodex:
		codexDir := filepath.Join(home, ".codex")
		if err := os.MkdirAll(codexDir, 0o700); err != nil {
			return "", err
		}
		if err := seedCodexConfigForIsolatedProfile(filepath.Join(userHome, ".codex", "config.toml"), filepath.Join(codexDir, "config.toml")); err != nil {
			return "", err
		}
		if err := seedFileIfMissing(filepath.Join(userHome, ".codex", "AGENTS.md"), filepath.Join(codexDir, "AGENTS.md")); err != nil {
			return "", err
		}
	default:
		return "", fmt.Errorf("不支持的隔离工具 %s", base)
	}
	return home, nil
}

// RemoveAccountProfile removes an isolated extra account directory under <mcoreHome>/cli-profiles/.
// Primary accounts are always rejected.
func RemoveAccountProfile(mcoreHome string, id ToolID) error {
	if strings.TrimSpace(mcoreHome) == "" {
		return fmt.Errorf("未指定 MCore 数据目录")
	}
	if !IsExtraAccount(id) {
		return fmt.Errorf("不能删除主账号 %s", id)
	}
	profilesRoot, err := filepath.Abs(filepath.Join(mcoreHome, "cli-profiles"))
	if err != nil {
		return err
	}
	target, err := filepath.Abs(AccountHome(mcoreHome, id))
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(profilesRoot, target)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") || strings.ContainsAny(rel, `/\`) {
		return fmt.Errorf("非法隔离账号路径: %s", target)
	}
	return os.RemoveAll(target)
}

// seedClaudeSettingsForIsolatedProfile copies non-credential settings from primary ~/.claude/settings.json
// (stripping relay tokens, base URLs, OAuth token overrides, model overrides, and apiKeyHelper).
// If dst already exists, it sanitizes only those credential/relay fields in-place while preserving user hooks/theme.
func seedClaudeSettingsForIsolatedProfile(src, dst string) error {
	var raw []byte
	var err error
	if info, serr := os.Stat(dst); serr == nil && info.Size() > 0 {
		raw, err = os.ReadFile(dst)
		if err != nil || len(raw) == 0 {
			return nil
		}
	} else {
		raw, err = os.ReadFile(src)
		if err != nil || len(raw) == 0 {
			return nil
		}
	}
	var root map[string]any
	if json.Unmarshal(raw, &root) != nil || root == nil {
		return nil
	}
	delete(root, "apiKeyHelper")
	if envMap, ok := root["env"].(map[string]any); ok && envMap != nil {
		for k := range envMap {
			up := strings.ToUpper(strings.TrimSpace(k))
			if up == "ANTHROPIC_AUTH_TOKEN" || up == "ANTHROPIC_API_KEY" ||
				up == "ANTHROPIC_BASE_URL" || up == "CLAUDE_CODE_OAUTH_TOKEN" ||
				up == "ANTHROPIC_MODEL" || strings.HasPrefix(up, "ANTHROPIC_DEFAULT_") {
				delete(envMap, k)
			}
		}
		if len(envMap) == 0 {
			delete(root, "env")
		} else {
			root["env"] = envMap
		}
	}
	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	return writeFileAtomic(dst, append(out, '\n'), 0o600)
}

// seedClaudeMCPOnly copies only the top-level mcpServers map from primary ~/.claude.json into dst
// when dst does not yet exist, avoiding copying oauthAccount or other primary-account state.
func seedClaudeMCPOnly(src, dst string) error {
	if info, err := os.Stat(dst); err == nil && info.Size() > 0 {
		return nil
	}
	raw, err := os.ReadFile(src)
	if err != nil || len(raw) == 0 {
		return nil
	}
	var root map[string]any
	if json.Unmarshal(raw, &root) != nil {
		return nil
	}
	servers, ok := root["mcpServers"]
	if !ok || servers == nil {
		return nil
	}
	out, err := json.MarshalIndent(map[string]any{"mcpServers": servers}, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(dst, append(out, '\n'), 0o600)
}

// splitTomlKeyPath parses a TOML table header or assignment LHS into normalized lowercase key segments,
// handling bare keys, double-quoted keys, single-quoted literal keys, and dotted paths (e.g. profiles.fast."openai_base_url").
func splitTomlKeyPath(raw string) []string {
	var parts []string
	var cur strings.Builder
	inSingle := false
	inDouble := false
	escaped := false
	flush := func() {
		seg := strings.ToLower(strings.TrimSpace(cur.String()))
		if seg != "" {
			parts = append(parts, seg)
		}
		cur.Reset()
	}
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if escaped {
			cur.WriteByte(c)
			escaped = false
			continue
		}
		if inDouble {
			if c == '\\' {
				escaped = true
				continue
			}
			if c == '"' {
				inDouble = false
				continue
			}
			cur.WriteByte(c)
			continue
		}
		if inSingle {
			if c == '\'' {
				inSingle = false
				continue
			}
			cur.WriteByte(c)
			continue
		}
		switch c {
		case '"':
			inDouble = true
		case '\'':
			inSingle = true
		case '.':
			flush()
		default:
			cur.WriteByte(c)
		}
	}
	flush()
	return parts
}

func isStrippedCodexKeyPath(fullPath []string) bool {
	if len(fullPath) == 0 {
		return false
	}
	if fullPath[0] == "model_providers" {
		return true
	}
	if len(fullPath) == 1 {
		switch fullPath[0] {
		case "model_provider", "cli_auth_credentials_store", "openai_base_url", "chatgpt_base_url":
			return true
		}
	}
	if len(fullPath) >= 3 && fullPath[0] == "profiles" {
		switch fullPath[len(fullPath)-1] {
		case "model_provider", "openai_base_url", "chatgpt_base_url":
			return true
		}
	}
	return false
}

// sanitizeCodexTomlForIsolatedProfile strips third-party relay providers (model_provider, [model_providers.*],
// openai_base_url, chatgpt_base_url — including quoted or dotted TOML keys) and enforces
// cli_auth_credentials_store = "file" so isolated Codex accounts never send OAuth tokens to a relay
// or collide in OS keyrings.
func sanitizeCodexTomlForIsolatedProfile(content string) string {
	// Strip leading UTF-8 BOM so prepending the credential-store header never puts a BOM mid-file.
	content = strings.TrimPrefix(content, "\xef\xbb\xbf")
	norm := strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	var out []string
	var sectionPath []string
	skipSection := false
	for _, line := range lines {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "[") {
			hdr := trim
			if idx := strings.IndexByte(hdr, '#'); idx >= 0 {
				hdr = strings.TrimSpace(hdr[:idx])
			}
			inner := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(strings.TrimSuffix(strings.TrimPrefix(hdr, "[["), "]]"), "["), "]"))
			sectionPath = splitTomlKeyPath(inner)
			skipSection = len(sectionPath) > 0 && sectionPath[0] == "model_providers"
			if skipSection {
				continue
			}
			out = append(out, line)
			continue
		}
		if skipSection {
			continue
		}
		if trim != "" && !strings.HasPrefix(trim, "#") {
			if eq := strings.IndexByte(trim, '='); eq > 0 {
				lhs := splitTomlKeyPath(trim[:eq])
				full := make([]string, 0, len(sectionPath)+len(lhs))
				full = append(full, sectionPath...)
				full = append(full, lhs...)
				if isStrippedCodexKeyPath(full) {
					continue
				}
			}
		}
		out = append(out, line)
	}
	body := strings.TrimLeft(strings.Join(out, "\n"), "\n")
	header := "cli_auth_credentials_store = \"file\"\n"
	if strings.TrimSpace(body) == "" {
		return header
	}
	if !strings.HasSuffix(body, "\n") {
		body += "\n"
	}
	return header + body
}

// seedCodexConfigForIsolatedProfile seeds config.toml from primary ~/.codex/config.toml (if missing)
// or sanitizes an existing isolated config.toml, removing relay providers and enforcing file credential storage.
func seedCodexConfigForIsolatedProfile(src, dst string) error {
	var content string
	if info, err := os.Stat(dst); err == nil && info.Size() > 0 {
		if raw, rerr := os.ReadFile(dst); rerr == nil {
			content = string(raw)
		}
	} else if raw, err := os.ReadFile(src); err == nil && len(raw) > 0 {
		content = string(raw)
	}
	sanitized := sanitizeCodexTomlForIsolatedProfile(content)
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	return writeFileAtomic(dst, []byte(sanitized), 0o600)
}

// AccountEnv returns the environment overrides that isolate an extra account from the primary home
// and neutralize inherited API/OAuth credential variables so isolated slots never reuse primary tokens.
// Primary accounts return nil (use PrimaryAccountEnv when launching a primary account from an isolated parent).
func AccountEnv(id ToolID, mcoreHome, userHome string) []string {
	base, slot, ok := ParseAccountID(id)
	if !ok || slot < 2 || strings.TrimSpace(mcoreHome) == "" {
		return nil
	}
	if userHome == "" {
		userHome, _ = os.UserHomeDir()
	}
	profileDir := AccountHome(mcoreHome, FormatAccountID(base, slot))
	var env []string
	if runtime.GOOS == "windows" {
		// Override BOTH USERPROFILE and HOME on Windows so tools/hooks in Git Bash/MSYS2/Go
		// that inspect HOME cannot leak back into the primary account's home directory.
		env = []string{"USERPROFILE=" + profileDir, "HOME=" + profileDir}
	} else {
		env = []string{"HOME=" + profileDir}
	}
	switch base {
	case ToolClaude:
		env = append(env,
			"CLAUDE_CONFIG_DIR="+filepath.Join(profileDir, ".claude"),
			"CODEX_HOME=",
			"ANTHROPIC_AUTH_TOKEN=",
			"ANTHROPIC_API_KEY=",
			"ANTHROPIC_BASE_URL=",
			"CLAUDE_CODE_OAUTH_TOKEN=",
		)
	case ToolCodex:
		env = append(env,
			"CODEX_HOME="+filepath.Join(profileDir, ".codex"),
			"CLAUDE_CONFIG_DIR=",
			"OPENAI_API_KEY=",
			"OPENAI_BASE_URL=",
		)
	case ToolAgy:
		env = append(env,
			"CLAUDE_CONFIG_DIR=",
			"CODEX_HOME=",
			"GEMINI_API_KEY=",
			"GOOGLE_API_KEY=",
		)
	}
	if userHome == "" {
		return env
	}
	for _, p := range []struct {
		key string
		rel string
		dir bool
	}{
		{"GIT_CONFIG_GLOBAL", ".gitconfig", false},
		{"NPM_CONFIG_USERCONFIG", ".npmrc", false},
		{"GOPATH", "go", true},
		{"CARGO_HOME", ".cargo", true},
		{"RUSTUP_HOME", ".rustup", true},
		{"DOCKER_CONFIG", ".docker", true},
	} {
		if os.Getenv(p.key) != "" {
			continue
		}
		target := filepath.Join(userHome, p.rel)
		if info, err := os.Stat(target); err == nil && info.IsDir() == p.dir {
			env = append(env, p.key+"="+target)
		}
	}
	return env
}

// PrimaryAccountEnv returns environment restoration overrides when launching a primary (slot 1)
// account from a process whose environment was inherited from an isolated extra account (e.g. standalone
// MCP server spawned by claude2/codex2/agy2), preventing the primary account from accidentally running inside
// an extra slot's cli-profiles directory.
func PrimaryAccountEnv(id ToolID, mcoreHome, userHome string) []string {
	base, slot, ok := ParseAccountID(id)
	if !ok || slot != 1 || strings.TrimSpace(mcoreHome) == "" || strings.TrimSpace(userHome) == "" {
		return nil
	}
	profilesPrefix := strings.ToLower(filepath.Clean(filepath.Join(mcoreHome, "cli-profiles"))) + string(filepath.Separator)
	isIsolatedVal := func(v string) bool {
		v = strings.TrimSpace(v)
		if v == "" {
			return false
		}
		clean := strings.ToLower(filepath.Clean(v))
		return strings.HasPrefix(clean+string(filepath.Separator), profilesPrefix)
	}
	var env []string
	if runtime.GOOS == "windows" {
		if isIsolatedVal(os.Getenv("USERPROFILE")) {
			env = append(env, "USERPROFILE="+userHome)
		}
		if isIsolatedVal(os.Getenv("HOME")) {
			env = append(env, "HOME="+userHome)
		}
	} else {
		if isIsolatedVal(os.Getenv("HOME")) {
			env = append(env, "HOME="+userHome)
		}
	}
	// Always clear CLAUDE_CONFIG_DIR / CODEX_HOME on slot-1 primary runs when they point into
	// cli-profiles/ (or belong to another CLI) so isolated ambient vars never hijack primary accounts.
	if isIsolatedVal(os.Getenv("CLAUDE_CONFIG_DIR")) || (base != ToolClaude && os.Getenv("CLAUDE_CONFIG_DIR") != "") {
		env = append(env, "CLAUDE_CONFIG_DIR=")
	}
	if isIsolatedVal(os.Getenv("CODEX_HOME")) || (base != ToolCodex && os.Getenv("CODEX_HOME") != "") {
		env = append(env, "CODEX_HOME=")
	}
	return env
}

// AccountLoginArgs returns the CLI subcommand arguments to initiate interactive sign-in for base.
func AccountLoginArgs(base ToolID) []string {
	switch BaseTool(base) {
	case ToolClaude:
		return []string{"auth", "login"}
	case ToolCodex:
		return []string{"login"}
	case ToolAgy:
		return []string{"login"}
	default:
		return nil
	}
}

// AccountLogin describes the sign-in state reported for one CLI account.
type AccountLogin struct {
	SignedIn bool
	Account  string
	Detail   string
}

var (
	agySignedInRe = regexp.MustCompile(`(?i)signed in as\s+(\S+)`)
)

// AccountLoginStatus probes the sign-in status of any supported AI CLI account (agy*, claude*, codex*).
// Pass active proxy variables in extraEnv when network access is required.
func AccountLoginStatus(ctx context.Context, id ToolID, mcoreHome, userHome string, extraEnv []string) (AccountLogin, error) {
	base, slot, ok := ParseAccountID(id)
	if !ok {
		return AccountLogin{}, fmt.Errorf("不支持的账号标识 %q", id)
	}
	if userHome == "" {
		userHome, _ = os.UserHomeDir()
	}
	canonID := FormatAccountID(base, slot)
	switch base {
	case ToolAgy:
		return probeAgyLoginStatus(ctx, canonID, mcoreHome, userHome, extraEnv)
	case ToolClaude:
		return probeClaudeLoginStatus(ctx, canonID, mcoreHome, userHome, extraEnv)
	case ToolCodex:
		return probeCodexLoginStatus(ctx, canonID, mcoreHome, userHome, extraEnv)
	default:
		return AccountLogin{}, fmt.Errorf("不支持检测 %s 登录状态", base)
	}
}

func probeAccountEnv(id ToolID, mcoreHome, userHome string, extraEnv []string) []string {
	env := mergeEnv(os.Environ(), extraEnv)
	overrides := AccountEnv(id, mcoreHome, userHome)
	if len(overrides) == 0 {
		overrides = PrimaryAccountEnv(id, mcoreHome, userHome)
	}
	return applyProbeEnvOverrides(env, overrides)
}

func applyProbeEnvOverrides(env, overrides []string) []string {
	for _, kv := range overrides {
		key, val, ok := strings.Cut(kv, "=")
		if !ok || key == "" {
			continue
		}
		if val == "" {
			filtered := env[:0]
			for _, cur := range env {
				curKey, _, _ := strings.Cut(cur, "=")
				if curKey == key || (runtime.GOOS == "windows" && strings.EqualFold(curKey, key)) {
					continue
				}
				filtered = append(filtered, cur)
			}
			env = filtered
			continue
		}
		replaced := false
		for i, cur := range env {
			curKey, _, _ := strings.Cut(cur, "=")
			if curKey == key || (runtime.GOOS == "windows" && strings.EqualFold(curKey, key)) {
				env[i] = kv
				replaced = true
				break
			}
		}
		if !replaced {
			env = append(env, kv)
		}
	}
	return env
}

func probeAgyLoginStatus(ctx context.Context, id ToolID, mcoreHome, userHome string, extraEnv []string) (AccountLogin, error) {
	bin := findBinary(string(ToolAgy), userHome)
	if bin == "" {
		return AccountLogin{}, fmt.Errorf("未检测到 agy 可执行文件")
	}
	cmd := exec.CommandContext(ctx, bin, "login", "--status")
	cmd.Env = mergeEnv(probeAccountEnv(id, mcoreHome, userHome, extraEnv), []string{"AGY_CLI_DISABLE_AUTO_UPDATE=1"})
	hideWindowIfWindows(cmd)

	out, runErr := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	detail := firstLineTrimmed(text)
	if runErr == nil {
		login := AccountLogin{SignedIn: true, Detail: detail}
		if m := agySignedInRe.FindStringSubmatch(text); m != nil {
			login.Account = m[1]
		}
		return login, nil
	}
	if strings.Contains(strings.ToLower(text), "not signed in") {
		return AccountLogin{Detail: detail}, nil
	}
	if detail == "" {
		detail = runErr.Error()
	}
	return AccountLogin{Detail: detail}, fmt.Errorf("无法确认 %s 登录状态: %s", id, detail)
}

func probeClaudeLoginStatus(ctx context.Context, id ToolID, mcoreHome, userHome string, extraEnv []string) (AccountLogin, error) {
	bin := findBinary(string(ToolClaude), userHome)
	if bin == "" {
		return AccountLogin{}, fmt.Errorf("未检测到 claude 可执行文件")
	}
	cmd := exec.CommandContext(ctx, bin, "auth", "status")
	cmd.Env = mergeEnv(probeAccountEnv(id, mcoreHome, userHome, extraEnv), []string{"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1"})
	hideWindowIfWindows(cmd)

	out, runErr := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	var parsed struct {
		LoggedIn         bool   `json:"loggedIn"`
		Email            string `json:"email"`
		OrgName          string `json:"orgName"`
		AuthMethod       string `json:"authMethod"`
		SubscriptionType string `json:"subscriptionType"`
	}
	if idx := strings.IndexByte(text, '{'); idx >= 0 {
		if end := strings.LastIndexByte(text, '}'); end > idx {
			if json.Unmarshal([]byte(text[idx:end+1]), &parsed) == nil {
				acct := strings.TrimSpace(parsed.Email)
				if acct == "" {
					acct = strings.TrimSpace(parsed.OrgName)
				}
				detail := strings.TrimSpace(parsed.AuthMethod)
				if parsed.SubscriptionType != "" {
					if detail != "" {
						detail += " · " + parsed.SubscriptionType
					} else {
						detail = parsed.SubscriptionType
					}
				}
				if parsed.LoggedIn {
					return AccountLogin{SignedIn: true, Account: acct, Detail: detail}, nil
				}
				return AccountLogin{SignedIn: false, Detail: "未登录"}, nil
			}
		}
	}
	low := strings.ToLower(text)
	if strings.Contains(low, "not logged in") || strings.Contains(low, "logged in: false") || strings.Contains(low, `"loggedin": false`) {
		return AccountLogin{SignedIn: false, Detail: firstLineTrimmed(text)}, nil
	}
	if runErr != nil {
		detail := firstLineTrimmed(text)
		if detail == "" {
			detail = runErr.Error()
		}
		return AccountLogin{Detail: detail}, fmt.Errorf("无法确认 %s 登录状态: %s", id, detail)
	}
	return AccountLogin{SignedIn: true, Detail: firstLineTrimmed(text)}, nil
}

func probeCodexLoginStatus(ctx context.Context, id ToolID, mcoreHome, userHome string, extraEnv []string) (AccountLogin, error) {
	bin := findBinary(string(ToolCodex), userHome)
	if bin == "" {
		return AccountLogin{}, fmt.Errorf("未检测到 codex 可执行文件")
	}
	cmd := exec.CommandContext(ctx, bin, "login", "status")
	cmd.Env = probeAccountEnv(id, mcoreHome, userHome, extraEnv)
	hideWindowIfWindows(cmd)

	out, runErr := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	detail := firstLineTrimmed(text)
	low := strings.ToLower(text)
	if strings.Contains(low, "not logged in") || strings.Contains(low, "not signed in") {
		return AccountLogin{SignedIn: false, Detail: detail}, nil
	}
	if runErr == nil && (strings.Contains(low, "logged in") || detail != "") {
		codexDir := filepath.Join(userHome, ".codex")
		if IsExtraAccount(id) {
			codexDir = filepath.Join(AccountHome(mcoreHome, id), ".codex")
		}
		acct := readCodexAuthIdentity(filepath.Join(codexDir, "auth.json"))
		return AccountLogin{SignedIn: true, Account: acct, Detail: detail}, nil
	}
	if detail == "" && runErr != nil {
		detail = runErr.Error()
	}
	return AccountLogin{Detail: detail}, fmt.Errorf("无法确认 %s 登录状态: %s", id, detail)
}

// readCodexAuthIdentity extracts non-secret account email or account_id from codex auth.json
// solely for multi-account deduplication checks. Never returns tokens.
func readCodexAuthIdentity(authPath string) string {
	raw, err := os.ReadFile(authPath)
	if err != nil || len(raw) == 0 || len(raw) > 512*1024 {
		return ""
	}
	var doc struct {
		Tokens struct {
			IDToken   string `json:"id_token"`
			AccountID string `json:"account_id"`
		} `json:"tokens"`
		OpenAIAPIKey string `json:"OPENAI_API_KEY"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return ""
	}
	if email := decodeJWTEmailClaim(doc.Tokens.IDToken); email != "" {
		return email
	}
	if id := strings.TrimSpace(doc.Tokens.AccountID); id != "" {
		return id
	}
	if strings.TrimSpace(doc.OpenAIAPIKey) != "" {
		return "API Key"
	}
	return ""
}

func decodeJWTEmailClaim(jwt string) string {
	parts := strings.Split(strings.TrimSpace(jwt), ".")
	if len(parts) < 2 {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims struct {
		Email string `json:"email"`
		Sub   string `json:"sub"`
	}
	if json.Unmarshal(payload, &claims) != nil {
		return ""
	}
	if e := strings.TrimSpace(claims.Email); e != "" {
		return e
	}
	return ""
}

func firstLineTrimmed(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		return strings.TrimSpace(s[:i])
	}
	return s
}
