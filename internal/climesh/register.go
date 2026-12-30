package climesh

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"mcore/internal/clitools"
	"mcore/internal/fsutil"
)

const (
	codexBlockStart = "# >>> MCore CLI Mesh MCP >>>"
	codexBlockEnd   = "# <<< MCore CLI Mesh MCP <<<"
	skillOwnerTag   = "<!-- managed-by: mcore-cli-mesh -->"
)

// SharedSkillMarkdown returns the thin coordination skill installed into agy, claude, and codex
// so each CLI knows when and how to delegate work via the mcore-cli-mesh MCP tools.
func SharedSkillMarkdown() string {
	return `---
name: cli-mesh
description: Cross-CLI agent collaboration powered by MCore CLI Mesh MCP (mcore-cli-mesh). Use whenever the user asks you to delegate a subtask to agy, claude, or codex, run parallel multi-agent work, or get a second opinion from another local AI CLI.
---
` + skillOwnerTag + `

# MCore CLI Mesh — 多模型 CLI 互调协作规范

你已接入本地 MCP 工具 **mcore-cli-mesh**，可以直接指挥本机其他已安装的 AI CLI（` + "`agy`" + ` / ` + "`claude`" + ` / ` + "`codex`" + `）并回收结构化结果。

## 推荐分工
- **agy (Antigravity CLI)**：超长上下文分析、前端/UI 工程、多模态与跨仓调研。
- **claude (Claude Code)**：架构设计、复杂根因排查、严谨代码审查与重构。
- **codex (Codex CLI)**：规格明确后的快速批量改码、补单元测试、自动化验证。

## 优先模式：直接介入正在对话的在线终端（保留 100% 现有上下文）
当用户在 MCore 窗口里已经打开了另一个正在对话的 CLI 标签页（例如旁边开着 ` + "`claude`" + ` / ` + "`codex`" + ` / ` + "`agy`" + `），**优先使用在线终端桥接工具**，而不是冷启一个毫无上下文的独立子进程：
1. ` + "`term_list`" + `：查看当前工作区内所有 MCore 交互终端标签（` + "`id`" + `、` + "`title`" + `、` + "`cli_tool`" + `、` + "`share_mode`" + `、` + "`readable`" + `、` + "`writable`" + `、` + "`is_self`" + `）。默认新建终端为 ` + "`🔒 隔离`" + `，仅用户手动点选 ` + "`👁 仅读`" + ` 或 ` + "`🔓 可介入`" + ` 的同工作区终端才会开放上下文读取/写入。
2. ` + "`term_read`" + `：读取已开放共享的目标终端最近 120~400 行干净对话记录（已去 ANSI），先看懂对方与用户正在讨论的上下文，再发言。
3. ` + "`term_send`" + `：向已授权 ` + "`🔓 可介入`" + ` 的目标正在对话终端发送单行净化跟进消息并提交（` + "`submit: true`" + `），等待增量回复稳定后返回 ` + "`reply`" + `！
   - 若只想把草稿填进对方输入框让用户人工确认，可设 ` + "`submit: false`" + `（底层已强制单行去控制符，绝不会误触发回车执行）。
   - 若目标终端未授权，先提醒用户在 MCore「CLI 互调」面板点击该终端的 ` + "`🔓 可介入`" + ` 按钮，再重试。
   - 底层强制校验不可伪造终端令牌、同工作区隔离、禁止自发、禁止 A↔B 乒乓死锁循环（30 秒回发冷却）与禁止后台子任务（` + "`HOP>=1`" + `）越权写入。

## 后台派单模式：独立无界面子任务 / Worktree 并行（v2 守护协调器 + 常驻流式池）
当目标 CLI 尚未在终端打开，或需要并行隔离改码时，使用后台派单工具：
1. **短任务同步直调（10 秒 ~ 3 分钟）**：调用 ` + "`cli_run`" + `
   - 参数：` + "`agent` (agy|claude|codex 或多账号槽位如 agy2/agy3/claude2/codex2)" + `、` + "`prompt`" + `、` + "`cwd`" + `、可选 ` + "`reuse_session`" + `（**非 worktree 模式默认 ` + "`true`" + `**：claude 自动复用 30 分钟常驻双向 stream-json 进程池（最多 4 槽），agy/codex 自动续聊，且会话 ID 持久化落盘 ` + "`sessions.json`" + ` 跨重启保留上下文缓存；需全新无缓存会话时显式传 ` + "`reuse_session: false`" + `）、` + "`session_key`" + `（逻辑会话桶，如 ` + "`review`" + `）、` + "`conversation_id`" + ` 与 ` + "`worktree: true`" + `（独立 git 分支隔离改动）。
   - 返回精简 JSON：` + "`{id, status, execution_path, summary, conversation_id, changed_files, duration_ms}`" + `。
   - **多账号隔离与额度自动切换（agy / claude / codex）**：用户为某个 CLI 新增隔离账号（如 ` + "`agy2`/`agy3`/`claude2`/`codex2`" + `）后，传主名（如 ` + "`agent: \"agy\"`" + ` / ` + "`\"claude\"`" + ` / ` + "`\"codex\"`" + `）表示自动选号——当前账号额度用尽时由同 CLI 的下一个可用账号带着交接摘要继续执行，返回的 ` + "`account`" + ` 为实际执行账号、` + "`failover_from`" + ` 为耗尽账号；传具体槽位名（如 ` + "`\"agy2\"`" + ` / ` + "`\"claude2\"`" + `）可显式指定该账号。换号后是全新会话，需要更早上下文时用 ` + "`memory_search`" + ` 检索。
2. **长任务 / 多 Agent 并行编排（3 ~ 30 分钟）**：
   - 先用 ` + "`cli_dispatch`" + ` 派单（MCore 协调器自动按「单端限流 + 全局并发上限」排队调度，并行改码请传 ` + "`worktree: true`" + `）；
   - 用 ` + "`cli_status`" + ` 查看实时状态与协调器常驻池健康度；
   - 用 ` + "`cli_wait`" + ` 等待结果汇总；失控或超时用 ` + "`cli_cancel`" + ` 秒级中止（走协调器进程内取消，杜绝 PID 误杀）。

## 跨工具共享记忆库（MCore Unified Memory · Markdown 真相源）
所有本地 CLI（` + "`claude`" + ` / ` + "`codex`" + ` / ` + "`agy`" + `）与 MCore 桌面端共享同一套纯本地 Markdown 记忆库（严格按当前工作区自动隔离）：
1. ` + "`memory_timeline`" + `：新开会话或接手其他工具的进度时，先查看当前工作区的置顶规则卡片与最近跨工具对话摘要。
2. ` + "`memory_search`" + `：按中文或英文符号检索项目记忆卡片（自动按 ` + "`active`" + ` 状态与相关度门槛降噪，支持 ` + "`include_inactive`" + ` / ` + "`cross_project`" + `）及历史对话。
3. ` + "`memory_get`" + `：两段式渐进读取长篇记忆卡片（先 ` + "`view=\"outline\"`" + ` 取标题树与 ` + "`content_sha256`" + `，再按 ` + "`view=\"section\"`" + ` + ` + "`section_id`" + ` 按需读取原文并校验新鲜度）。
4. ` + "`memory_save`" + `：把高价值结论沉淀为长期 Markdown 卡片（支持 ` + "`status`" + ` 生命周期、写入前 ` + "`similar_cards`" + ` 查重提示与更新时 ` + "`expected_sha256`" + ` 乐观锁防并发覆盖）。

## 协作与账号安全纪律
- 委派 prompt 必须写清：**目标、涉及文件路径、约束条件、期望输出格式**。
- 严禁 A → B → A 循环互调（底层已强制 ` + "`MCORE_AGENT_HOP <= 2`" + ` 与环路拦截）。
- 消费级 OAuth 订阅请避免高频无人值守死循环或大并发扇出；连续多轮追问同一个助手时优先传 ` + "`reuse_session: true`" + ` 减少冷启动与重复上下文消耗。
- 收到子 CLI 返回的 ` + "`summary`" + ` 与 ` + "`changed_files`" + ` 后，由你负责复核并在主对话中向用户交付最终结论。
`
}

func agyMCPPath(userHome string) string {
	return filepath.Join(userHome, ".gemini", "config", "mcp_config.json")
}

func claudeMCPPath(userHome string) string {
	return filepath.Join(userHome, ".claude.json")
}

func codexConfigPath(userHome string) string {
	return filepath.Join(userHome, ".codex", "config.toml")
}

func skillPaths(userHome string) (agyPath, claudePath, codexPath string) {
	return filepath.Join(userHome, ".agents", "skills", SkillName, "SKILL.md"),
		filepath.Join(userHome, ".claude", "skills", SkillName, "SKILL.md"),
		filepath.Join(userHome, ".codex", "skills", SkillName, "SKILL.md")
}

// DetectRegistration checks whether mcore-cli-mesh MCP & cli-mesh SKILL.md are installed in all 3 CLIs.
func DetectRegistration(userHome string) RegistrationStatus {
	if strings.TrimSpace(userHome) == "" {
		userHome, _ = os.UserHomeDir()
	}
	var st RegistrationStatus
	if exe, err := os.Executable(); err == nil {
		st.Executable = exe
	}
	st.AgyMCP = jsonHasMCPServer(agyMCPPath(userHome), MCPServerName)
	st.ClaudeMCP = jsonHasMCPServer(claudeMCPPath(userHome), MCPServerName)
	st.CodexMCP = tomlHasMCPServer(codexConfigPath(userHome), MCPServerName)

	ap, cp, xp := skillPaths(userHome)
	st.AgySkill = fileNonEmpty(ap)
	st.ClaudeSkill = fileNonEmpty(cp)
	st.CodexSkill = fileNonEmpty(xp)
	return st
}

// RegisterAll registers the stdio MCP server (mcoreExe --mcp-cli-mesh --home homeDir) and writes
// the shared cli-mesh SKILL.md into agy, claude, and codex without overwriting unrelated settings.
func RegisterAll(userHome, mcoreExe, homeDir string) (RegistrationStatus, error) {
	if strings.TrimSpace(userHome) == "" {
		var err error
		userHome, err = os.UserHomeDir()
		if err != nil {
			return RegistrationStatus{}, err
		}
	}
	if strings.TrimSpace(mcoreExe) == "" {
		exe, err := os.Executable()
		if err != nil {
			return RegistrationStatus{}, fmt.Errorf("无法定位 MCore 可执行文件: %w", err)
		}
		mcoreExe = exe
	}
	args := []string{"--mcp-cli-mesh"}
	if strings.TrimSpace(homeDir) != "" {
		args = append(args, "--home", homeDir)
	}
	if strings.TrimSpace(userHome) != "" {
		args = append(args, "--user-home", userHome)
	}

	serverObj := map[string]any{
		"command": mcoreExe,
		"args":    args,
	}

	if err := upsertJSONMCPServer(agyMCPPath(userHome), MCPServerName, serverObj); err != nil {
		return DetectRegistration(userHome), fmt.Errorf("注册 agy MCP 失败: %w", err)
	}
	if err := upsertJSONMCPServer(claudeMCPPath(userHome), MCPServerName, serverObj); err != nil {
		return DetectRegistration(userHome), fmt.Errorf("注册 claude MCP 失败: %w", err)
	}
	if err := upsertCodexTOMLMCPServer(codexConfigPath(userHome), MCPServerName, mcoreExe, args); err != nil {
		return DetectRegistration(userHome), fmt.Errorf("注册 codex MCP 失败: %w", err)
	}

	skillContent := []byte(SharedSkillMarkdown())
	ap, cp, xp := skillPaths(userHome)
	for _, p := range []string{ap, cp, xp} {
		if raw, rerr := os.ReadFile(p); rerr == nil && len(strings.TrimSpace(string(raw))) > 0 && !isManagedSkillBytes(raw) {
			return DetectRegistration(userHome), fmt.Errorf("检测到用户自定义 %s（非 MCore 托管），已中止覆盖", p)
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return DetectRegistration(userHome), err
		}
		if err := writeFileAtomic(p, skillContent, 0o600); err != nil {
			return DetectRegistration(userHome), err
		}
	}
	if err := registerAllExtraAccountProfiles(homeDir, mcoreExe, args, serverObj, skillContent); err != nil {
		return DetectRegistration(userHome), fmt.Errorf("注册隔离账号 MCP 失败: %w", err)
	}
	return DetectRegistration(userHome), nil
}

func registerSingleExtraProfile(mcoreHome string, id clitools.ToolID, mcoreExe string, args []string, serverObj map[string]any, skillContent []byte) error {
	if !clitools.IsExtraAccount(id) || !clitools.AccountInitialized(mcoreHome, id) {
		return nil
	}
	profileHome := clitools.AccountHome(mcoreHome, id)
	base := clitools.BaseTool(id)
	var skillPath string
	switch base {
	case clitools.ToolAgy:
		if err := upsertJSONMCPServer(agyMCPPath(profileHome), MCPServerName, serverObj); err != nil {
			return err
		}
		skillPath, _, _ = skillPaths(profileHome)
	case clitools.ToolClaude:
		// When CLAUDE_CONFIG_DIR is set, Claude Code reads MCP servers from $CLAUDE_CONFIG_DIR/.claude.json.
		if err := upsertJSONMCPServer(filepath.Join(profileHome, ".claude", ".claude.json"), MCPServerName, serverObj); err != nil {
			return err
		}
		_, skillPath, _ = skillPaths(profileHome)
	case clitools.ToolCodex:
		if err := upsertCodexTOMLMCPServer(codexConfigPath(profileHome), MCPServerName, mcoreExe, args); err != nil {
			return err
		}
		_, _, skillPath = skillPaths(profileHome)
	default:
		return nil
	}
	if raw, rerr := os.ReadFile(skillPath); rerr == nil && len(strings.TrimSpace(string(raw))) > 0 && !isManagedSkillBytes(raw) {
		return fmt.Errorf("检测到用户自定义 %s（非 MCore 托管），已中止覆盖", skillPath)
	}
	if err := os.MkdirAll(filepath.Dir(skillPath), 0o700); err != nil {
		return err
	}
	return writeFileAtomic(skillPath, skillContent, 0o600)
}

func registerAllExtraAccountProfiles(mcoreHome, mcoreExe string, args []string, serverObj map[string]any, skillContent []byte) error {
	if strings.TrimSpace(mcoreHome) == "" {
		return nil
	}
	var errs []string
	for _, id := range clitools.ListAllExtraAccounts(mcoreHome) {
		if err := registerSingleExtraProfile(mcoreHome, id, mcoreExe, args, serverObj, skillContent); err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", id, err))
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return nil
}

// RegisterAccountProfile registers the mesh MCP server and shared skill in one isolated account profile
// (works for agy2..N, claude2..N, codex2..N).
func RegisterAccountProfile(mcoreHome, mcoreExe string, id clitools.ToolID) error {
	if strings.TrimSpace(mcoreExe) == "" {
		exe, err := os.Executable()
		if err != nil {
			return fmt.Errorf("无法定位 MCore 可执行文件: %w", err)
		}
		mcoreExe = exe
	}
	args := []string{"--mcp-cli-mesh"}
	if strings.TrimSpace(mcoreHome) != "" {
		args = append(args, "--home", mcoreHome)
	}
	if primaryHome, err := os.UserHomeDir(); err == nil && strings.TrimSpace(primaryHome) != "" {
		args = append(args, "--user-home", primaryHome)
	}
	serverObj := map[string]any{
		"command": mcoreExe,
		"args":    args,
	}
	return registerSingleExtraProfile(mcoreHome, id, mcoreExe, args, serverObj, []byte(SharedSkillMarkdown()))
}

// RegisterAgy2Profile registers the mesh MCP server and shared skill in the agy2 profile home.
func RegisterAgy2Profile(mcoreHome, mcoreExe string) error {
	return RegisterAccountProfile(mcoreHome, mcoreExe, clitools.ToolAgy2)
}

func unregisterSingleExtraProfile(mcoreHome string, id clitools.ToolID) error {
	if !clitools.IsExtraAccount(id) || !clitools.AccountInitialized(mcoreHome, id) {
		return nil
	}
	profileHome := clitools.AccountHome(mcoreHome, id)
	base := clitools.BaseTool(id)
	var skillPath string
	switch base {
	case clitools.ToolAgy:
		if err := removeJSONMCPServer(agyMCPPath(profileHome), MCPServerName); err != nil {
			return err
		}
		skillPath, _, _ = skillPaths(profileHome)
	case clitools.ToolClaude:
		if err := removeJSONMCPServer(filepath.Join(profileHome, ".claude", ".claude.json"), MCPServerName); err != nil {
			return err
		}
		_ = removeJSONMCPServer(claudeMCPPath(profileHome), MCPServerName)
		_, skillPath, _ = skillPaths(profileHome)
	case clitools.ToolCodex:
		if err := removeCodexTOMLMCPServer(codexConfigPath(profileHome)); err != nil {
			return err
		}
		_, _, skillPath = skillPaths(profileHome)
	default:
		return nil
	}
	raw, err := os.ReadFile(skillPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if !isManagedSkillBytes(raw) {
		return nil
	}
	if err := os.Remove(skillPath); err != nil && !os.IsNotExist(err) {
		return err
	}
	_ = os.Remove(filepath.Dir(skillPath))
	return nil
}

// UnregisterAllExtraProfiles removes the mesh MCP server and MCore-managed skill from all isolated extra account profiles.
func UnregisterAllExtraProfiles(mcoreHome string) error {
	if strings.TrimSpace(mcoreHome) == "" {
		return nil
	}
	var errs []string
	for _, id := range clitools.ListAllExtraAccounts(mcoreHome) {
		if err := unregisterSingleExtraProfile(mcoreHome, id); err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", id, err))
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return nil
}

// UnregisterAgy2Profile removes the mesh MCP server and the MCore-managed skill from the agy2 profile home.
func UnregisterAgy2Profile(mcoreHome string) error {
	return unregisterSingleExtraProfile(mcoreHome, clitools.ToolAgy2)
}

func isManagedSkillBytes(raw []byte) bool {
	return strings.Contains(string(raw), skillOwnerTag)
}

// UnregisterAll cleanly removes mcore-cli-mesh MCP entries and MCore-managed cli-mesh SKILL.md from all 3 CLIs
// without deleting unrelated user files inside skill directories.
func UnregisterAll(userHome string) (RegistrationStatus, error) {
	if strings.TrimSpace(userHome) == "" {
		userHome, _ = os.UserHomeDir()
	}
	var errs []string
	if err := removeJSONMCPServer(agyMCPPath(userHome), MCPServerName); err != nil {
		errs = append(errs, "agy: "+err.Error())
	}
	if err := removeJSONMCPServer(claudeMCPPath(userHome), MCPServerName); err != nil {
		errs = append(errs, "claude: "+err.Error())
	}
	if err := removeCodexTOMLMCPServer(codexConfigPath(userHome)); err != nil {
		errs = append(errs, "codex: "+err.Error())
	}

	ap, cp, xp := skillPaths(userHome)
	for _, p := range []string{ap, cp, xp} {
		if raw, rerr := os.ReadFile(p); rerr == nil {
			if !isManagedSkillBytes(raw) {
				continue
			}
			if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
				errs = append(errs, p+": "+err.Error())
			}
		} else if !os.IsNotExist(rerr) {
			errs = append(errs, p+": "+rerr.Error())
		}
		// Only remove the directory if it is now empty (never os.RemoveAll user files).
		_ = os.Remove(filepath.Dir(p))
	}
	if len(errs) > 0 {
		return DetectRegistration(userHome), fmt.Errorf("卸载部分失败: %s", strings.Join(errs, "; "))
	}
	return DetectRegistration(userHome), nil
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	return fsutil.WriteFileAtomic(path, data, perm)
}

func jsonHasMCPServer(path, name string) bool {
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 {
		return false
	}
	var root map[string]any
	if err := json.Unmarshal(raw, &root); err != nil || root == nil {
		return false
	}
	servers, ok := root["mcpServers"].(map[string]any)
	if !ok {
		return false
	}
	_, exists := servers[name]
	return exists
}

func upsertJSONMCPServer(path, name string, entry map[string]any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	root := map[string]any{}
	if raw, err := os.ReadFile(path); err == nil && len(strings.TrimSpace(string(raw))) > 0 {
		if uerr := json.Unmarshal(raw, &root); uerr != nil {
			return fmt.Errorf("配置文件 %s JSON 格式损坏，已拒绝覆盖以防丢失原配置: %w", path, uerr)
		}
		if root == nil {
			root = map[string]any{}
		}
	}
	servers, ok := root["mcpServers"].(map[string]any)
	if !ok || servers == nil {
		servers = map[string]any{}
	}
	servers[name] = entry
	root["mcpServers"] = servers
	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, out, 0o600)
}

func removeJSONMCPServer(path, name string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil
	}
	var root map[string]any
	if err := json.Unmarshal(raw, &root); err != nil {
		return fmt.Errorf("配置文件 %s JSON 解析失败，已保留原文件: %w", path, err)
	}
	if root == nil {
		return nil
	}
	servers, ok := root["mcpServers"].(map[string]any)
	if !ok {
		return nil
	}
	delete(servers, name)
	root["mcpServers"] = servers
	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, out, 0o600)
}

func tomlHasMCPServer(path, name string) bool {
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	s := string(raw)
	return strings.Contains(s, "[mcp_servers."+name+"]") || strings.Contains(s, `[mcp_servers."`+name+`"]`)
}

func upsertCodexTOMLMCPServer(path, name, command string, args []string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	var existing string
	if raw, err := os.ReadFile(path); err == nil {
		cleaned, serr := stripManagedBlock(string(raw), codexBlockStart, codexBlockEnd)
		if serr != nil {
			return serr
		}
		existing = cleaned
		// Also avoid duplicating an unmanaged [mcp_servers.<name>] section.
		if strings.Contains(existing, "[mcp_servers."+name+"]") || strings.Contains(existing, `[mcp_servers."`+name+`"]`) {
			return fmt.Errorf("config.toml 已存在手动配置的 [mcp_servers.%s]，请先移除或保留手动配置", name)
		}
	}
	quotedArgs := make([]string, len(args))
	for i, a := range args {
		b, _ := json.Marshal(a)
		quotedArgs[i] = string(b)
	}
	cmdQuoted, _ := json.Marshal(command)
	// Codex CLI strips unlisted env vars from stdio MCP servers by default; explicitly allowlist
	// MCore's terminal identity token & hop-guardrail env vars so live terminal intervention works in Codex.
	envVars := []string{
		EnvTerminalID,
		EnvTerminalToken,
		EnvHop,
		EnvMaxHop,
		EnvChain,
		EnvCaller,
	}
	quotedEnvVars := make([]string, len(envVars))
	for i, k := range envVars {
		b, _ := json.Marshal(k)
		quotedEnvVars[i] = string(b)
	}
	block := fmt.Sprintf("\n%s\n[mcp_servers.%s]\ncommand = %s\nargs = [%s]\nenv_vars = [%s]\n%s\n",
		codexBlockStart, name, string(cmdQuoted), strings.Join(quotedArgs, ", "), strings.Join(quotedEnvVars, ", "), codexBlockEnd)

	content := strings.TrimRight(existing, "\r\n")
	if content != "" {
		content += "\n"
	}
	content += block
	return writeFileAtomic(path, []byte(content), 0o600)
}

func removeCodexTOMLMCPServer(path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	cleaned, serr := stripManagedBlock(string(raw), codexBlockStart, codexBlockEnd)
	if serr != nil {
		return serr
	}
	cleaned = strings.TrimRight(cleaned, "\r\n")
	if cleaned != "" {
		cleaned += "\n"
	}
	return writeFileAtomic(path, []byte(cleaned), 0o600)
}

func stripManagedBlock(content, startMarker, endMarker string) (string, error) {
	for {
		sIdx := strings.Index(content, startMarker)
		if sIdx < 0 {
			break
		}
		eIdx := strings.Index(content[sIdx:], endMarker)
		if eIdx < 0 {
			return "", fmt.Errorf("检测到未闭合的 MCore 托管标记 %q，已中止修改以防截断 config.toml", startMarker)
		}
		after := sIdx + eIdx + len(endMarker)
		if after < len(content) && content[after] == '\r' {
			after++
		}
		if after < len(content) && content[after] == '\n' {
			after++
		}
		content = content[:sIdx] + content[after:]
	}
	return content, nil
}

func fileNonEmpty(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir() && info.Size() > 0
}
