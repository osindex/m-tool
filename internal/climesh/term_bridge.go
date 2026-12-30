package climesh

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"unicode"

	"mcore/internal/clitools"
)

const (
	EnvTerminalID      = "MCORE_TERMINAL_ID"
	EnvTerminalToken   = "MCORE_TERMINAL_TOKEN"
	hdrTerminalID      = "X-MCore-Terminal-Id"
	hdrTerminalToken   = "X-MCore-Terminal-Token"
	TermSharePrivate   = ""      // default: isolated (no MCP read/write)
	TermShareRead      = "read"  // opt-in: same-workspace MCP read-only
	TermShareAllow     = "allow" // opt-in: same-workspace MCP read + live intervention
	maxTermReadLines   = 400
	defaultTermRead    = 120
	maxTermTextRunes   = 12000
	maxTermMsgRunes    = 8000
	defaultTermIdleSec = 4
	maxTermIdleSec     = 20
	defaultTermWaitSec = 120
	maxTermWaitSec     = 600
)

// TermCallerContext carries daemon-trusted caller metadata extracted from HTTP headers /
// MCP process environment (never from untrusted LLM JSON tool arguments).
type TermCallerContext struct {
	TerminalToken string // Daemon-issued 256-bit per-tab token from MCORE_TERMINAL_TOKEN
	SessionRoot   string // Trusted MCP process working directory for workspace isolation
	Hop           int    // Trusted MCORE_AGENT_HOP depth (background sub-workers have Hop >= 1)
	IsInternalUI  bool   // True ONLY for direct in-process GUI calls on *App, never set over HTTP
}

// LiveTerminalInfo describes one open interactive MCore PTY terminal tab available for live collaboration.
type LiveTerminalInfo struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Dir         string `json:"dir"`
	CLITool     string `json:"cli_tool,omitempty"`   // display metadata only: agy | claude | codex | ""
	ShareMode   string `json:"share_mode,omitempty"` // "" (private) | "read" | "allow"
	Active      bool   `json:"active"`
	Alive       bool   `json:"alive"`
	Readable    bool   `json:"readable"`
	Writable    bool   `json:"writable"` // true ONLY when globally enabled + tab explicitly set to "allow" + alive
	IsSelf      bool   `json:"is_self,omitempty"`
	LiveTitle   string `json:"live_title,omitempty"`
	PreviewTail string `json:"preview_tail,omitempty"`
}

// TermSendRequest describes an intervention message sent into an already-running interactive terminal tab.
type TermSendRequest struct {
	Target     string `json:"target"`                // terminal ID (e.g. term-1), CLI name (claude/agy/codex), or title substring
	Message    string `json:"message"`               // clean single-line text pasted into the live terminal prompt
	Submit     *bool  `json:"submit,omitempty"`      // default true: press Enter after paste
	WaitReply  *bool  `json:"wait_reply,omitempty"`  // default true: wait for incremental reply delta to settle
	IdleSec    int    `json:"idle_sec,omitempty"`    // quiescent seconds to treat reply as settled (default 4, range 2..20)
	TimeoutSec int    `json:"timeout_sec,omitempty"` // max seconds to wait for reply (default 120, range 5..600)
}

// TermSendResult is the structured result returned after intervening in a live terminal conversation.
type TermSendResult struct {
	TargetID    string `json:"target_id"`
	TargetTitle string `json:"target_title"`
	TargetCLI   string `json:"target_cli,omitempty"`
	Submitted   bool   `json:"submitted"`
	Waited      bool   `json:"waited"`
	Settled     bool   `json:"settled"`
	Reply       string `json:"reply,omitempty"`
	DurationMs  int64  `json:"duration_ms"`
}

// TerminalBridge connects the CoordinatorDaemon to live in-process MCore PTY terminal tabs.
type TerminalBridge interface {
	ListTerminals(caller TermCallerContext) ([]LiveTerminalInfo, error)
	ReadTerminal(caller TermCallerContext, target string, tailLines int) (LiveTerminalInfo, string, error)
	SendToTerminal(ctx context.Context, caller TermCallerContext, req TermSendRequest) (TermSendResult, error)
}

// SanitizeTerminalMessage produces a guaranteed single-line, control-free UTF-8 string.
// All raw control bytes (Ctrl+C, ESC, NUL, DEL, C1) are stripped AND all newlines/CR/tabs are
// collapsed into single spaces so unbracketed PTY paste can NEVER execute premature commands
// (even when Mode 2004 bracketed paste is disabled or submit=false).
func SanitizeTerminalMessage(raw string) string {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	raw = strings.ReplaceAll(raw, "\r", "\n")
	var b strings.Builder
	b.Grow(len(raw))
	prevSpace := false
	for _, r := range raw {
		if r == '\n' || r == '\t' {
			if !prevSpace && b.Len() > 0 {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || !unicode.IsPrint(r) {
			continue
		}
		if r == ' ' {
			if !prevSpace && b.Len() > 0 {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		b.WriteRune(r)
		prevSpace = false
	}
	out := strings.TrimSpace(b.String())
	if runes := []rune(out); len(runes) > maxTermMsgRunes {
		out = string(runes[:maxTermMsgRunes])
	}
	return out
}

// IsPathWithinRoot reports whether targetPath resolves inside rootDir (symlink-safe, cross-platform).
func IsPathWithinRoot(targetPath, rootDir string) bool {
	targetPath = strings.TrimSpace(targetPath)
	rootDir = strings.TrimSpace(rootDir)
	if targetPath == "" || rootDir == "" {
		return false
	}
	absTarget, err := filepath.Abs(targetPath)
	if err != nil {
		return false
	}
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return false
	}
	if realT, err := filepath.EvalSymlinks(absTarget); err == nil {
		absTarget = realT
	}
	if realR, err := filepath.EvalSymlinks(absRoot); err == nil {
		absRoot = realR
	}
	cleanT := filepath.Clean(absTarget)
	cleanR := filepath.Clean(absRoot)
	if runtime.GOOS == "windows" {
		lowT := strings.ToLower(cleanT)
		lowR := strings.ToLower(cleanR)
		if lowT == lowR {
			return true
		}
		if !strings.HasSuffix(lowR, string(filepath.Separator)) {
			lowR += string(filepath.Separator)
		}
		return strings.HasPrefix(lowT, lowR)
	}
	rel, err := filepath.Rel(cleanR, cleanT)
	if err != nil {
		return false
	}
	return rel == "." || (!strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel))
}

// TailTerminalText returns the last tailLines non-empty/trimmed lines capped at maxTermTextRunes.
func TailTerminalText(full string, tailLines int) string {
	if tailLines <= 0 {
		tailLines = defaultTermRead
	}
	if tailLines > maxTermReadLines {
		tailLines = maxTermReadLines
	}
	lines := normalizeNonEmptyTailLines(full)
	if len(lines) > tailLines {
		lines = lines[len(lines)-tailLines:]
	}
	out := strings.TrimSpace(strings.Join(lines, "\n"))
	if runes := []rune(out); len(runes) > maxTermTextRunes {
		out = "...(前文已截断)\n" + string(runes[len(runes)-maxTermTextRunes:])
	}
	return out
}

// ExtractTerminalDelta extracts the incremental new output produced between before and after terminal snapshots.
// Returns "" immediately if before and after are identical (never fabricates stale history as a new reply).
func ExtractTerminalDelta(before, after string) string {
	bLines := normalizeNonEmptyTailLines(before)
	aLines := normalizeNonEmptyTailLines(after)
	if len(aLines) == 0 {
		return ""
	}
	if len(bLines) == 0 {
		return TailTerminalText(strings.Join(aLines, "\n"), maxTermReadLines)
	}
	if slicesEqualStrings(bLines, aLines) {
		return ""
	}

	// 1. Common prefix match (only accept fast path when nearly the entire before snapshot stayed intact,
	// preventing a shared blank line 0 or header from dumping old scrollback).
	prefix := 0
	for prefix < len(bLines) && prefix < len(aLines) && bLines[prefix] == aLines[prefix] {
		prefix++
	}
	minReliablePrefix := len(bLines) - 4
	if minReliablePrefix < 1 {
		minReliablePrefix = 1
	}
	if prefix >= minReliablePrefix && prefix < len(aLines) {
		delta := strings.TrimSpace(strings.Join(aLines[prefix:], "\n"))
		if delta != "" {
			return TailTerminalText(delta, maxTermReadLines)
		}
		return ""
	}

	// 2. Anchor match: locate the last meaningful multi-line block of before inside after
	// (handles scrollback eviction & TUI bottom status-bar redraws).
	maxAnchor := min(4, len(bLines))
	for anchorLen := maxAnchor; anchorLen >= 1; anchorLen-- {
		maxSkip := min(4, len(bLines)-anchorLen)
		for skip := 0; skip <= maxSkip; skip++ {
			endIdx := len(bLines) - skip
			anchor := bLines[endIdx-anchorLen : endIdx]
			if isTrivialAnchor(anchor) {
				continue
			}
			for pos := len(aLines) - anchorLen; pos >= 0; pos-- {
				matched := true
				for k := 0; k < anchorLen; k++ {
					if aLines[pos+k] != anchor[k] {
						matched = false
						break
					}
				}
				if matched {
					start := pos + anchorLen
					if start < len(aLines) {
						delta := strings.TrimSpace(strings.Join(aLines[start:], "\n"))
						if delta != "" {
							return TailTerminalText(delta, maxTermReadLines)
						}
					}
					return ""
				}
			}
		}
	}

	// Fallback when the entire screen was replaced (e.g. TUI full redraw / clear screen).
	return TailTerminalText(strings.Join(aLines, "\n"), 100)
}

func slicesEqualStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func normalizeNonEmptyTailLines(s string) []string {
	norm := strings.ReplaceAll(s, "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	end := len(lines)
	for end > 0 && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	return lines[:end]
}

// isTrivialAnchor rejects anchors made solely of whitespace, box-drawing borders,
// punctuation, spinners, or short fragments that recur on every TUI frame.
func isTrivialAnchor(lines []string) bool {
	letters := 0
	for _, l := range lines {
		for _, r := range l {
			if unicode.IsLetter(r) {
				letters++
				if letters >= 4 {
					return false
				}
			}
		}
	}
	return true
}

// ResolveTerminalTarget finds the matching open terminal tab by exact ID, unique CLI tool name,
// or unique case-insensitive title substring. Refuses ambiguous matches instead of guessing.
func ResolveTerminalTarget(tabs []LiveTerminalInfo, callerTermID, target string) (LiveTerminalInfo, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return LiveTerminalInfo{}, fmt.Errorf("必须指定目标终端 target（终端 ID 如 term-1，或 CLI 名称 claude/agy/codex，或标题关键字）")
	}
	low := strings.ToLower(target)

	// 1. Exact ID match
	for _, t := range tabs {
		if strings.EqualFold(t.ID, target) {
			return t, nil
		}
	}
	// If the caller explicitly passed a terminal ID like "term-9", never silently fall back to title matching.
	if strings.HasPrefix(low, "term-") {
		return LiveTerminalInfo{}, fmt.Errorf("未找到终端 ID %q（请先用 term_list 查看当前工作区可见的终端）", target)
	}

	isSelf := func(t LiveTerminalInfo) bool {
		return callerTermID != "" && strings.EqualFold(t.ID, callerTermID)
	}

	// 2. Exact CLI tool match (claude / agy / codex), skipping self
	var cliMatches []LiveTerminalInfo
	for _, t := range tabs {
		if isSelf(t) || !t.Alive {
			continue
		}
		if strings.EqualFold(t.CLITool, low) {
			cliMatches = append(cliMatches, t)
		}
	}
	if len(cliMatches) == 1 {
		return cliMatches[0], nil
	}
	if len(cliMatches) > 1 {
		return LiveTerminalInfo{}, ambiguousTargetErr(target, cliMatches)
	}

	// 3. Title or live OSC title substring match (skipping self)
	var titleMatches []LiveTerminalInfo
	for _, t := range tabs {
		if isSelf(t) || !t.Alive {
			continue
		}
		if strings.Contains(strings.ToLower(t.Title), low) || strings.Contains(strings.ToLower(t.LiveTitle), low) {
			titleMatches = append(titleMatches, t)
		}
	}
	if len(titleMatches) == 1 {
		return titleMatches[0], nil
	}
	if len(titleMatches) > 1 {
		return LiveTerminalInfo{}, ambiguousTargetErr(target, titleMatches)
	}

	return LiveTerminalInfo{}, fmt.Errorf("未找到匹配的在线终端 %q（请先用 term_list 查看当前已共享的终端标签）", target)
}

func ambiguousTargetErr(target string, cands []LiveTerminalInfo) error {
	ids := make([]string, 0, len(cands))
	for _, c := range cands {
		ids = append(ids, fmt.Sprintf("%s(%s)", c.ID, c.Title))
	}
	return fmt.Errorf("匹配到多个终端 %q：%s，请改用精确终端 ID（如 %s）以避免发错窗口", target, strings.Join(ids, ", "), cands[0].ID)
}

// DetectCLIHintFromTerminal infers display-only CLI badge metadata from explicit launch tag or OSC title.
// IMPORTANT: Never used to grant write/read permissions (authorization is strictly explicit opt-in).
func DetectCLIHintFromTerminal(explicitCLI, tabTitle, liveTitle, screenTail string) string {
	lowExplicit := strings.ToLower(strings.TrimSpace(explicitCLI))
	if base, slot, ok := clitools.ParseAccountID(clitools.ToolID(lowExplicit)); ok {
		return string(clitools.FormatAccountID(base, slot))
	}
	lowLive := strings.ToLower(strings.TrimSpace(liveTitle))
	switch {
	case strings.Contains(lowLive, "claude"):
		return "claude"
	case strings.Contains(lowLive, "codex"):
		return "codex"
	case strings.Contains(lowLive, "antigravity") || strings.Contains(lowLive, " agy") || strings.HasPrefix(lowLive, "agy"):
		return "agy"
	}
	return ""
}

// LooksLikeRawShellPrompt reports whether the final non-empty screen line looks like a plain OS
// shell prompt (PowerShell / cmd / bash / zsh), even if an exited CLI left a stale OSC window title behind.
func LooksLikeRawShellPrompt(liveTitle, screenTail string) bool {
	lines := normalizeNonEmptyTailLines(screenTail)
	lastLine := ""
	for i := len(lines) - 1; i >= 0; i-- {
		if s := strings.TrimSpace(lines[i]); s != "" {
			lastLine = s
			break
		}
	}
	if lastLine == "" {
		return false
	}
	// Windows PowerShell: "PS C:\Users\...>" or "PS E:\work\vless\app>"
	if strings.HasPrefix(lastLine, "PS ") && strings.HasSuffix(lastLine, ">") {
		return true
	}
	// Windows cmd.exe: "C:\path>" or "E:\work>"
	if len(lastLine) >= 4 && ((lastLine[0] >= 'A' && lastLine[0] <= 'Z') || (lastLine[0] >= 'a' && lastLine[0] <= 'z')) &&
		lastLine[1] == ':' && (lastLine[2] == '\\' || lastLine[2] == '/') && strings.HasSuffix(lastLine, ">") {
		return true
	}
	// POSIX shell prompt: "user@host:~/dir$" or explicit shell title ending in $ / # / %
	if idx := strings.IndexByte(lastLine, '@'); idx > 0 && strings.Contains(lastLine[idx:], ":") &&
		(strings.HasSuffix(lastLine, "$") || strings.HasSuffix(lastLine, "#") || strings.HasSuffix(lastLine, "%")) {
		return true
	}
	lowTitle := strings.ToLower(strings.TrimSpace(liveTitle))
	titleIsShell := strings.Contains(lowTitle, "bash") || strings.Contains(lowTitle, "zsh") ||
		strings.Contains(lowTitle, "fish") || strings.Contains(lowTitle, "powershell") ||
		strings.Contains(lowTitle, "pwsh") || strings.Contains(lowTitle, "cmd.exe")
	if titleIsShell && (strings.HasSuffix(lastLine, "$") || strings.HasSuffix(lastLine, "#") || strings.HasSuffix(lastLine, "%")) {
		return true
	}
	return false
}

// IsOnlyPromptEcho reports whether delta contains nothing beyond an echo of cleanMsg
// (including path/shell-prefixed echoes like "PS E:\work> hello" or "> hello").
func IsOnlyPromptEcho(delta, cleanMsg string) bool {
	normDelta := SanitizeTerminalMessage(delta)
	normMsg := SanitizeTerminalMessage(cleanMsg)
	if normDelta == "" {
		return true
	}
	if normMsg == "" {
		return false
	}
	lowDelta := strings.ToLower(normDelta)
	lowMsg := strings.ToLower(normMsg)
	if lowDelta == lowMsg || strings.Contains(lowMsg, lowDelta) {
		return true
	}
	// Check if cleanMsg appears inside delta with only a prompt prefix (e.g. "PS E:\work> ", "user@host:~$ ", "> ")
	// and negligible trailing noise (<= 6 runes, e.g. cursor/hint).
	if idx := strings.Index(lowDelta, lowMsg); idx >= 0 {
		prefix := strings.TrimSpace(lowDelta[:idx])
		suffix := strings.TrimSpace(lowDelta[idx+len(lowMsg):])
		prefixIsPrompt := prefix == "" ||
			strings.Trim(prefix, ">❯›$#·• ") == "" ||
			strings.HasSuffix(prefix, ">") ||
			strings.HasSuffix(prefix, "$") ||
			strings.HasSuffix(prefix, "#") ||
			strings.HasSuffix(prefix, "%") ||
			strings.HasSuffix(prefix, "❯") ||
			strings.HasSuffix(prefix, "›")
		if prefixIsPrompt && len([]rune(suffix)) <= 6 {
			return true
		}
	}
	return false
}
