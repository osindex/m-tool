package memory

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"mcore/internal/clitools"
	"mcore/internal/fsutil"
)

const (
	memoryRulesStart = "<!-- mcore-memory-rules:start -->"
	memoryRulesEnd   = "<!-- mcore-memory-rules:end -->"
)

// SharedMemoryHookMarkdown returns the concise, marker-bounded memory collaboration workflow block
// synced into Claude Code (~/.claude/CLAUDE.md), Codex (~/.codex/AGENTS.md), and Antigravity (~/.gemini/GEMINI.md).
func SharedMemoryHookMarkdown() string {
	return strings.TrimSpace(`
`+memoryRulesStart+`
## MCore 跨工具共享记忆协议（Claude / Codex / Antigravity）

你已接入 MCore 本地共享记忆库（Markdown 真相源 + 严格工作区隔离）：
1. **开会话先对齐上下文**：接手任务或跨工具切换时，先调用 `+"`memory_timeline`"+` 查看当前项目的置顶规则卡片与最近跨工具进展，或用 `+"`memory_search`"+` 检索关键决策与踩坑记录。
2. **大卡片两段式按需读取**：命中长篇记忆卡片时，先用 `+"`memory_get(id, view=\"outline\")`"+` 获取标题大纲与 `+"`content_sha256`"+`，再按 `+"`section_id`"+` 精确读取所需章节，节省上下文 Token。
3. **只信有效授权记忆**：状态为 `+"`pending_verification`"+` 或跨项目类比（`+"`analogy_only=true`"+`）的命中仅作参考（`+"`can_authorize_action=false`"+`），执行前需先验证当前代码。
4. **收尾沉淀与防冲突写入**：任务结束产生可复用规则、架构决策、根因修复或阶段交接时，调用 `+"`memory_save`"+` 落盘；若返回相似卡片（`+"`similar_cards`"+`）或更新既有卡片，请传入 `+"`id`"+` 与 `+"`expected_sha256`"+` 执行乐观锁更新，避免重复卡片与并发覆盖。
`+memoryRulesEnd+`
`) + "\n"
}

func memoryHookTargets(userHome string) (claudePath, codexPath, agyPath string) {
	return filepath.Join(userHome, ".claude", "CLAUDE.md"),
		filepath.Join(userHome, ".codex", "AGENTS.md"),
		filepath.Join(userHome, ".gemini", "GEMINI.md")
}

func hasManagedMemoryBlock(path string) bool {
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	s := string(raw)
	return strings.Contains(s, memoryRulesStart) && strings.Contains(s, memoryRulesEnd)
}

func upsertManagedBlock(path, block string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("拒绝修改符号链接文件: %s", path)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("目标路径不是普通文件: %s", path)
		}
	}
	var (
		cur     string
		useCRLF bool
	)
	if raw, err := os.ReadFile(path); err == nil {
		useCRLF = strings.Contains(string(raw), "\r\n")
		cur = strings.ReplaceAll(string(raw), "\r\n", "\n")
	} else if !os.IsNotExist(err) {
		return err
	}

	startIdx := strings.Index(cur, memoryRulesStart)
	endIdx := strings.Index(cur, memoryRulesEnd)
	var next string
	if startIdx >= 0 && endIdx > startIdx {
		before := strings.TrimRight(cur[:startIdx], "\n")
		after := strings.TrimLeft(cur[endIdx+len(memoryRulesEnd):], "\n")
		var parts []string
		if before != "" {
			parts = append(parts, before)
		}
		parts = append(parts, strings.TrimSpace(block))
		if after != "" {
			parts = append(parts, after)
		}
		next = strings.Join(parts, "\n\n") + "\n"
	} else if strings.TrimSpace(cur) == "" {
		next = block
	} else {
		next = strings.TrimRight(cur, "\n") + "\n\n" + block
	}
	if useCRLF {
		next = strings.ReplaceAll(next, "\n", "\r\n")
	}
	return fsutil.WriteFileAtomic(path, []byte(next), 0o600)
}

func removeManagedBlock(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("拒绝修改符号链接文件: %s", path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	useCRLF := strings.Contains(string(raw), "\r\n")
	cur := strings.ReplaceAll(string(raw), "\r\n", "\n")
	startIdx := strings.Index(cur, memoryRulesStart)
	endIdx := strings.Index(cur, memoryRulesEnd)
	if startIdx < 0 || endIdx <= startIdx {
		return nil
	}
	before := strings.TrimRight(cur[:startIdx], "\n")
	after := strings.TrimLeft(cur[endIdx+len(memoryRulesEnd):], "\n")
	var next string
	switch {
	case before != "" && after != "":
		next = before + "\n\n" + after + "\n"
	case before != "":
		next = before + "\n"
	case after != "":
		next = after + "\n"
	default:
		return os.Remove(path)
	}
	if useCRLF {
		next = strings.ReplaceAll(next, "\n", "\r\n")
	}
	return fsutil.WriteFileAtomic(path, []byte(next), 0o600)
}

// DetectMemoryHooks checks whether the MCore memory rules block is active in Claude, Codex, and AGY.
func DetectMemoryHooks(userHome string) MemoryHooksStatus {
	if strings.TrimSpace(userHome) == "" {
		userHome, _ = os.UserHomeDir()
	}
	cp, xp, ap := memoryHookTargets(userHome)
	return MemoryHooksStatus{
		Claude:     hasManagedMemoryBlock(cp),
		Codex:      hasManagedMemoryBlock(xp),
		Agy:        hasManagedMemoryBlock(ap),
		ClaudePath: cp,
		CodexPath:  xp,
		AgyPath:    ap,
	}
}

// SyncMemoryHooks idempotently installs the MCore memory rules block into Claude, Codex, and AGY
// (and optional extra AGY profile homes such as agy2) without disturbing user-authored instructions.
func SyncMemoryHooks(userHome string, extraAgyHomes ...string) (MemoryHooksStatus, error) {
	if strings.TrimSpace(userHome) == "" {
		var err error
		userHome, err = os.UserHomeDir()
		if err != nil {
			return MemoryHooksStatus{}, err
		}
	}
	block := SharedMemoryHookMarkdown()
	cp, xp, ap := memoryHookTargets(userHome)
	targets := []string{cp, xp, ap}
	for _, eh := range extraAgyHomes {
		if eh = strings.TrimSpace(eh); eh != "" {
			targets = append(targets, filepath.Join(eh, ".gemini", "GEMINI.md"))
		}
	}
	for _, p := range targets {
		if err := upsertManagedBlock(p, block); err != nil {
			return DetectMemoryHooks(userHome), err
		}
	}
	return DetectMemoryHooks(userHome), nil
}

// extraProfileHookTargets returns the memory-rules markdown file paths for all initialized isolated
// extra account profiles across agy, claude, and codex.
func extraProfileHookTargets(mcoreHome string) []string {
	if strings.TrimSpace(mcoreHome) == "" {
		return nil
	}
	var targets []string
	for _, id := range clitools.ListAllExtraAccounts(mcoreHome) {
		home := clitools.AccountHome(mcoreHome, id)
		switch clitools.BaseTool(id) {
		case clitools.ToolAgy:
			targets = append(targets, filepath.Join(home, ".gemini", "GEMINI.md"))
		case clitools.ToolClaude:
			targets = append(targets, filepath.Join(home, ".claude", "CLAUDE.md"))
		case clitools.ToolCodex:
			targets = append(targets, filepath.Join(home, ".codex", "AGENTS.md"))
		}
	}
	return targets
}

// SyncMemoryHooksWithProfiles installs the MCore memory rules block into primary Claude/Codex/AGY
// as well as every initialized isolated extra account profile under mcoreHome.
func SyncMemoryHooksWithProfiles(userHome, mcoreHome string) (MemoryHooksStatus, error) {
	if strings.TrimSpace(userHome) == "" {
		var err error
		userHome, err = os.UserHomeDir()
		if err != nil {
			return MemoryHooksStatus{}, err
		}
	}
	block := SharedMemoryHookMarkdown()
	cp, xp, ap := memoryHookTargets(userHome)
	targets := append([]string{cp, xp, ap}, extraProfileHookTargets(mcoreHome)...)
	for _, p := range targets {
		if err := upsertManagedBlock(p, block); err != nil {
			return DetectMemoryHooks(userHome), err
		}
	}
	return DetectMemoryHooks(userHome), nil
}

// RemoveMemoryHooksWithProfiles cleanly strips the MCore memory rules block from primary CLIs
// and every initialized isolated extra account profile under mcoreHome.
func RemoveMemoryHooksWithProfiles(userHome, mcoreHome string) (MemoryHooksStatus, error) {
	if strings.TrimSpace(userHome) == "" {
		var err error
		userHome, err = os.UserHomeDir()
		if err != nil {
			return MemoryHooksStatus{}, err
		}
	}
	cp, xp, ap := memoryHookTargets(userHome)
	targets := append([]string{cp, xp, ap}, extraProfileHookTargets(mcoreHome)...)
	for _, p := range targets {
		if err := removeManagedBlock(p); err != nil {
			return DetectMemoryHooks(userHome), err
		}
	}
	return DetectMemoryHooks(userHome), nil
}

// RemoveMemoryHooks cleanly strips only the MCore-managed memory rules block from all three CLIs
// (and optional extra AGY profile homes such as agy2).
func RemoveMemoryHooks(userHome string, extraAgyHomes ...string) (MemoryHooksStatus, error) {
	if strings.TrimSpace(userHome) == "" {
		var err error
		userHome, err = os.UserHomeDir()
		if err != nil {
			return MemoryHooksStatus{}, err
		}
	}
	cp, xp, ap := memoryHookTargets(userHome)
	targets := []string{cp, xp, ap}
	for _, eh := range extraAgyHomes {
		if eh = strings.TrimSpace(eh); eh != "" {
			targets = append(targets, filepath.Join(eh, ".gemini", "GEMINI.md"))
		}
	}
	for _, p := range targets {
		if err := removeManagedBlock(p); err != nil {
			return DetectMemoryHooks(userHome), err
		}
	}
	return DetectMemoryHooks(userHome), nil
}
