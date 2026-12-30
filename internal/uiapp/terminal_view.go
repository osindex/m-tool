package uiapp

import (
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/terminal"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"

	"mcore/internal/climesh"
	"mcore/internal/clitools"
	"mcore/internal/config"
	"mcore/internal/devtools"
	"mcore/internal/proxy"
)

// TerminalFontPreset defines a curated monospace font stack option for the embedded terminal.
type TerminalFontPreset struct {
	Label  string
	Family string // empty means system default monospace
}

var terminalFontPresets = []TerminalFontPreset{
	{Label: "系统默认等宽", Family: ""},
	{Label: "Cascadia Mono", Family: "Cascadia Mono, Cascadia Code, Consolas, monospace"},
	{Label: "JetBrains Mono", Family: "JetBrains Mono, Consolas, monospace"},
	{Label: "Consolas", Family: "Consolas, monospace"},
	{Label: "Fira Code", Family: "Fira Code, Consolas, monospace"},
	{Label: "Sarasa Mono SC", Family: "Sarasa Mono SC, Microsoft YaHei, Consolas, monospace"},
	{Label: "SF Mono / Menlo", Family: "SF Mono, Menlo, Monaco, monospace"},
}

const (
	minTerminalFontSize     float32 = 10
	maxTerminalFontSize     float32 = 28
	defaultTerminalFontSize float32 = 13
)

func clampTermFontSize(sz float32) float32 {
	if sz <= 0 || math.IsNaN(float64(sz)) {
		return defaultTerminalFontSize
	}
	sz = float32(math.Round(float64(sz)))
	if sz < minTerminalFontSize {
		return minTerminalFontSize
	}
	if sz > maxTerminalFontSize {
		return maxTerminalFontSize
	}
	return sz
}

func terminalFontLabel(family string) string {
	family = strings.TrimSpace(family)
	if family == "" {
		return "系统默认等宽"
	}
	for _, p := range terminalFontPresets {
		if strings.EqualFold(p.Family, family) {
			return p.Label
		}
	}
	first, _, _ := strings.Cut(family, ",")
	return strings.TrimSpace(first)
}

func hasLocalClaudeOAuth(userHome string) bool {
	if strings.TrimSpace(userHome) == "" {
		var err error
		userHome, err = os.UserHomeDir()
		if err != nil || userHome == "" {
			return false
		}
	}
	info, err := os.Stat(filepath.Join(userHome, ".claude", ".credentials.json"))
	return err == nil && !info.IsDir() && info.Size() > 0
}

// TerminalTab represents one independent embedded PTY terminal session bound to its own
// workspace directory and Direct/Proxy network mode.
type TerminalTab struct {
	ID        string
	Token     string // Daemon-issued 256-bit random caller identity token (rotated on restart)
	Title     *ui.Signal[string]
	Dir       *ui.Signal[string]
	UseProxy  *ui.Signal[bool]
	HasProxy  *ui.Signal[bool]
	CLITool   *ui.Signal[string]
	MeshShare *ui.Signal[string] // "" (private/isolated) | "read" | "allow"
	MemoryID  *ui.Signal[string]
	Term               *ui.Signal[*terminal.Terminal]
	Err                *ui.Signal[string]
	viewEl             ui.Element
	forceRawPasteUntil time.Time
}

func (a *App) currentTerminalFont() terminal.Font {
	return terminal.Font{
		Family: strings.TrimSpace(a.setTermFont.Peek()),
		Size:   clampTermFontSize(a.setTermFontSize.Peek()),
	}
}

func (a *App) syncAllTerminalFonts() {
	f := a.currentTerminalFont()
	for _, tab := range a.termTabs.Peek() {
		if tab == nil {
			continue
		}
		if t := tab.Term.Peek(); t != nil {
			t.SetFont(f)
		}
	}
}

func (a *App) saveTerminalFontConfig() {
	a.cfgMu.Lock()
	a.cfg.TerminalFont = strings.TrimSpace(a.setTermFont.Peek())
	a.cfg.TerminalFontSize = clampTermFontSize(a.setTermFontSize.Peek())
	_ = config.Save(a.HomeDir, a.cfg)
	a.cfgMu.Unlock()
}

// SetTerminalFont updates the embedded terminal font family live across all open tabs and persists it.
func (a *App) SetTerminalFont(family string) {
	a.setTermFont.Set(strings.TrimSpace(family))
	a.syncAllTerminalFonts()
	a.saveTerminalFontConfig()
}

// SetTerminalFontSize updates the embedded terminal font size live across all open tabs and persists it.
func (a *App) SetTerminalFontSize(size float32) {
	clamped := clampTermFontSize(size)
	a.setTermFontSize.Set(clamped)
	a.syncAllTerminalFonts()
	a.saveTerminalFontConfig()
}

// AdjustTerminalFontSize steps the embedded terminal font size up or down and persists it.
func (a *App) AdjustTerminalFontSize(delta float32) {
	cur := clampTermFontSize(a.setTermFontSize.Peek())
	a.SetTerminalFontSize(cur + delta)
}

// ResetTerminalFont restores the default monospace font family and 13px size.
func (a *App) ResetTerminalFont() {
	a.setTermFont.Set("")
	a.setTermFontSize.Set(defaultTerminalFontSize)
	a.syncAllTerminalFonts()
	a.saveTerminalFontConfig()
	a.toast("已恢复终端默认字体与 13px 字号")
}

func (a *App) handleTerminalZoom(z terminal.Zoom) bool {
	if z.Reset {
		a.SetTerminalFontSize(defaultTerminalFontSize)
		return true
	}
	if z.Steps != 0 {
		a.AdjustTerminalFontSize(float32(z.Steps))
		return true
	}
	return false
}

func (a *App) focusActiveTerminal() {
	tab := a.peekActiveTerminalTab()
	if tab != nil && tab.viewEl.Valid() {
		tab.viewEl.Focus()
	}
}

func isSafeUnquotedTerminalPath(p string) bool {
	if p == "" {
		return false
	}
	for i := 0; i < len(p); i++ {
		c := p[i]
		isAlpha := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		isDigit := c >= '0' && c <= '9'
		switch {
		case isAlpha, isDigit, c == '/', c == ':', c == '.', c == '_', c == '-', c == '+':
		case c == '\\' && runtime.GOOS == "windows":
		default:
			return false
		}
	}
	return true
}

func quotePathForTerminal(p string) string {
	// Always strip ALL C0 (< 0x20), DEL (0x7f), and C1 (0x80..0x9f) control characters unconditionally
	// so dropped or pasted filenames can never inject newlines, ^U/^O, or terminal escape sequences.
	p = strings.Map(func(c rune) rune {
		if c < 0x20 || c == 0x7f || (c >= 0x80 && c <= 0x9f) {
			return -1
		}
		return c
	}, p)
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if isSafeUnquotedTerminalPath(p) {
		return p
	}
	if runtime.GOOS == "windows" {
		// PowerShell treats ASCII ' and Unicode smart single quotes (‘ ’ ‚ ‛) as string delimiters;
		// double every variant inside a single-quoted literal so no crafted filename can escape.
		repl := strings.NewReplacer(
			"'", "''",
			"\u2018", "\u2018\u2018",
			"\u2019", "\u2019\u2019",
			"\u201a", "\u201a\u201a",
			"\u201b", "\u201b\u201b",
		)
		return "'" + repl.Replace(p) + "'"
	}
	return "'" + strings.ReplaceAll(p, "'", `'\''`) + "'"
}

// FormatDroppedPathsForTerminal formats one or more OS file/folder paths into a safe, space-separated
// shell-quoted string suitable for pasting into the embedded terminal without executing a newline.
func FormatDroppedPathsForTerminal(paths []string) string {
	if len(paths) == 0 {
		return ""
	}
	parts := make([]string, 0, len(paths))
	for _, p := range paths {
		if q := quotePathForTerminal(p); q != "" {
			parts = append(parts, q)
		}
	}
	return strings.Join(parts, " ")
}

// HandleDroppedTerminalFiles pastes dragged file or folder paths directly into the active terminal tab
// (creating a terminal tab first if none is open yet). Uses bracketed paste without pressing Enter.
func (a *App) HandleDroppedTerminalFiles(paths []string) {
	a.termDragOver.Set(false)
	payload := FormatDroppedPathsForTerminal(paths)
	if payload == "" {
		return
	}
	tab := a.ensureActiveTerminal()
	if tab == nil {
		return
	}
	t := tab.Term.Peek()
	if t == nil {
		a.toast("当前终端尚未就绪，请先启动终端后再拖入文件")
		return
	}
	t.Paste(payload)
	a.focusActiveTerminal()
	if len(paths) == 1 {
		a.toast("已拖入路径到终端: " + filepath.Base(strings.TrimSpace(paths[0])))
		return
	}
	a.toast(fmt.Sprintf("已拖入 %d 个文件/目录路径到终端", len(paths)))
}

const (
	largePasteCharThreshold = 1500
	largePasteLineThreshold = 20
	psNativePasteMinChars   = 120
)

func pruneClipboardDir(dir string) {
	// Prune old clipboard captures beyond 60 files so disk stays tidy.
	ents, err := os.ReadDir(dir)
	if err != nil || len(ents) <= 60 {
		return
	}
	type fi struct {
		name string
		mod  time.Time
	}
	var list []fi
	for _, e := range ents {
		if e.IsDir() {
			continue
		}
		if info, ierr := e.Info(); ierr == nil {
			list = append(list, fi{name: e.Name(), mod: info.ModTime()})
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].mod.Before(list[j].mod) })
	for i := 0; i < len(list)-60; i++ {
		_ = os.Remove(filepath.Join(dir, list[i].name))
	}
}

func (a *App) saveClipboardPNG(pngBytes []byte) (string, error) {
	dir := filepath.Join(a.HomeDir, "clipboard")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	seq := a.clipFileSeq.Add(1)
	name := fmt.Sprintf("clip-%s-%d.png", strings.ReplaceAll(time.Now().Format("20060102-150405.000"), ".", "-"), seq)
	outPath := filepath.Join(dir, name)
	if err := os.WriteFile(outPath, pngBytes, 0o600); err != nil {
		return "", err
	}
	pruneClipboardDir(dir)
	return outPath, nil
}

func (a *App) saveClipboardText(text string) (string, error) {
	dir := filepath.Join(a.HomeDir, "clipboard")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	seq := a.clipFileSeq.Add(1)
	name := fmt.Sprintf("paste-%s-%d.txt", strings.ReplaceAll(time.Now().Format("20060102-150405.000"), ".", "-"), seq)
	outPath := filepath.Join(dir, name)
	if err := os.WriteFile(outPath, []byte(text), 0o600); err != nil {
		return "", err
	}
	pruneClipboardDir(dir)
	return outPath, nil
}

func forceRawPasteShortcutLabel() string {
	switch runtime.GOOS {
	case "darwin":
		return "Cmd+Shift+V"
	case "windows":
		return "Ctrl+Shift+V"
	default:
		return "Ctrl+Alt+V"
	}
}

// IsLargePasteText reports whether text exceeds the threshold where ConPTY char-by-char replay becomes slow.
func IsLargePasteText(text string) bool {
	if text == "" {
		return false
	}
	if strings.Count(text, "\n") >= largePasteLineThreshold {
		return true
	}
	return utf8.RuneCountInString(text) >= largePasteCharThreshold
}

// isAtPowerShellPrompt heuristically detects whether the terminal is currently sitting at a plain
// Windows PowerShell prompt (where PSReadLine binds Ctrl+V / 0x16 to instant native Win32 clipboard paste).
func isAtPowerShellPrompt(screenText, title string) bool {
	lowTitle := strings.ToLower(strings.TrimSpace(title))
	for _, tui := range []string{"claude", "codex", "agy", "antigravity", "vim", "nvim", "nano", "less", "ssh", "wsl", "bash", "zsh"} {
		if strings.Contains(lowTitle, tui) {
			return false
		}
	}
	// Scan backwards from the end without copying or splitting the entire scrollback buffer.
	end := len(screenText)
	for end > 0 {
		nl := strings.LastIndexByte(screenText[:end], '\n')
		line := strings.TrimSpace(screenText[nl+1 : end])
		if line != "" {
			if !strings.HasPrefix(line, "PS ") {
				return false
			}
			gt := strings.IndexByte(line, '>')
			if gt < 0 {
				return false
			}
			after := strings.TrimSpace(line[gt+1:])
			if after != "" {
				// Avoid firing 0x16 when a foreground interactive command was just typed on the prompt line.
				firstTok := strings.ToLower(strings.Fields(after)[0])
				for _, interactive := range []string{"ssh", "wsl", "bash", "zsh", "python", "python3", "node", "claude", "codex", "agy", "vim", "nvim", "nano", "cat", "more", "less"} {
					if firstTok == interactive || firstTok == interactive+".exe" {
						return false
					}
				}
			}
			return true
		}
		if nl < 0 {
			break
		}
		end = nl
	}
	return false
}

// PrepareTerminalTextPaste decides the fastest safe strategy for pasting plain text into tab:
//   - "ps_native": on Windows at a plain PowerShell prompt, send Ctrl+V (0x16) so PSReadLine reads the
//     OS clipboard directly in 0ms without ConPTY char-by-char translation.
//   - "file": for large text (>= 1500 runes or >= 20 lines) when enabled and not forceRaw, persist to
//     <HomeDir>/clipboard/paste-*.txt and paste the quoted file path in < 5ms.
//   - "raw": let MyGo's native bracketed paste send text directly.
func (a *App) PrepareTerminalTextPaste(tab *TerminalTab, text string, forceRaw bool) (mode string, payload string, err error) {
	if text == "" {
		return "raw", "", nil
	}
	if !forceRaw && runtime.GOOS == "windows" && tab != nil && strings.TrimSpace(tab.CLITool.Peek()) == "" {
		if len(text) >= psNativePasteMinChars || strings.ContainsAny(text, "\r\n") {
			if t := tab.Term.Peek(); t != nil && isAtPowerShellPrompt(t.Text(), t.Title()) {
				return "ps_native", "", nil
			}
		}
	}
	if !forceRaw && a.setTermLargePasteToFile.Peek() && IsLargePasteText(text) {
		savedPath, serr := a.saveClipboardText(text)
		if serr != nil {
			return "", "", fmt.Errorf("保存大文本粘贴文件失败: %w", serr)
		}
		return "file", quotePathForTerminal(savedPath), nil
	}
	return "raw", text, nil
}

// ResolveClipboardPastePayload inspects clipboard transfer.Data (copied files, text, screenshot PNG, or URLs)
// using a Formats() fast-path so plain-text pastes never trigger redundant HTML/RTF/image conversions.
func (a *App) ResolveClipboardPastePayload(d transfer.Data) (kind string, payload string, err error) {
	formats := d.Formats()
	hasFormats := len(formats) > 0

	// 1. Copied files from Explorer / Finder (CF_HDROP / FileList, or file:// URIList fallback)
	if !hasFormats || slices.Contains(formats, transfer.FileList) || slices.Contains(formats, transfer.URIList) {
		if files, ferr := d.Files(); ferr == nil && len(files) > 0 {
			parts := make([]string, 0, len(files))
			for _, f := range files {
				if q := quotePathForTerminal(f); q != "" {
					parts = append(parts, q)
				}
			}
			if len(parts) > 0 {
				return "files", strings.Join(parts, " "), nil
			}
		}
	}

	// 2. Plain text (short-circuit immediately before touching image/HTML/RTF formats)
	if !hasFormats || slices.Contains(formats, transfer.Text) {
		if rawText, terr := d.Read(transfer.Text); terr == nil && len(rawText) > 0 {
			return "text", string(rawText), nil
		}
	}

	// 3. Screenshot / copied image (PNG / DIB converted to PNG by MyGo) -> save locally and paste path
	if !hasFormats || slices.Contains(formats, transfer.PNG) {
		if pngBytes, perr := d.Read(transfer.PNG); perr == nil && len(pngBytes) > 0 {
			savedPath, serr := a.saveClipboardPNG(pngBytes)
			if serr != nil {
				return "", "", fmt.Errorf("保存剪贴板截图失败: %w", serr)
			}
			return "image", quotePathForTerminal(savedPath), nil
		}
	}

	// 4. URLs fallback
	if !hasFormats || slices.Contains(formats, transfer.URIList) {
		if urls, uerr := d.URLs(); uerr == nil && len(urls) > 0 {
			return "urls", strings.Join(urls, " "), nil
		}
	}
	return "", "", nil
}

func (a *App) handleTerminalKey(tab *TerminalTab, mods ui.Modifiers, key ui.Key) bool {
	if tab == nil || key != ui.KeyV {
		return false
	}
	// Force-raw paste shortcut (distinct from the platform's default paste chord):
	//   - Windows: Ctrl+Shift+V (default paste is Ctrl+V)
	//   - macOS:   Cmd+Shift+V  (bound to ActionPaste in spawnTerminalPTY; default paste is Cmd+V)
	//   - Linux:   Ctrl+Alt+V   (bound to ActionPaste in spawnTerminalPTY; default paste is Ctrl+Shift+V)
	// OnKey fires immediately before terminal's ActionPaste invokes OnPaste in the same keyDown event;
	// 400ms window safely bridges the two callbacks on the UI thread.
	var isForceRaw bool
	switch runtime.GOOS {
	case "darwin":
		isForceRaw = mods == ui.Super|ui.Shift
	case "windows":
		isForceRaw = mods == ui.Ctrl|ui.Shift
	default:
		isForceRaw = mods == ui.Ctrl|ui.Alt
	}
	if isForceRaw {
		tab.forceRawPasteUntil = time.Now().Add(400 * time.Millisecond)
	}
	return false
}

// handleTerminalPaste intercepts Ctrl+V / Ctrl+Shift+V / Right-click Paste so:
//   - copied files and screenshots are automatically pasted as paths;
//   - PowerShell plain-text pastes use native Ctrl+V (0x16) bypassing ConPTY char-by-char lag;
//   - large text pastes in AI CLI / TUI sessions save to a local file & paste its path in <5ms
//     (Ctrl+Shift+V forces verbatim raw text paste).
func (a *App) handleTerminalPaste(tab *TerminalTab, d transfer.Data) bool {
	forceRaw := false
	if tab != nil && !tab.forceRawPasteUntil.IsZero() {
		forceRaw = time.Now().Before(tab.forceRawPasteUntil)
		tab.forceRawPasteUntil = time.Time{}
	}
	kind, payload, err := a.ResolveClipboardPastePayload(d)
	if err != nil {
		a.toast(err.Error())
		return true
	}
	if kind == "" {
		return false
	}
	t := tab.Term.Peek()
	if t == nil {
		return false
	}
	if kind == "text" {
		mode, out, perr := a.PrepareTerminalTextPaste(tab, payload, forceRaw)
		if perr != nil {
			a.toast(perr.Error())
			return true
		}
		switch mode {
		case "ps_native":
			t.Send([]byte{0x16}) // Ctrl+V -> PSReadLine native instant clipboard paste
			return true
		case "file":
			t.Paste(out)
			lines := strings.Count(payload, "\n") + 1
			a.toast(fmt.Sprintf("已将大文本 (%.1f KB / %d 行) 存为临时文件并粘贴路径（%s 可强制原文粘贴）", float64(len(payload))/1024.0, lines, forceRawPasteShortcutLabel()))
			return true
		default:
			// Let MyGo's built-in paste handle short or forced-raw plain text (with bracketed paste mode 2004).
			return false
		}
	}
	t.Paste(payload)
	switch kind {
	case "image":
		a.toast("已识别剪贴板截图并粘贴路径: " + filepath.Base(strings.Trim(payload, `'"`)))
	case "files":
		a.toast("已识别剪贴板文件并粘贴路径到终端")
	case "urls":
		a.toast("已粘贴剪贴板链接到终端")
	}
	return true
}

// PasteClipboardToActiveTerminal reads the OS clipboard (text / screenshot / copied files)
// and pastes it directly into the currently active embedded terminal.
func (a *App) PasteClipboardToActiveTerminal() {
	tab := a.ensureActiveTerminal()
	if tab == nil {
		return
	}
	t := tab.Term.Peek()
	if t == nil {
		return
	}
	ctx := a.uiCtxPtr.Load()
	if ctx == nil {
		return
	}
	cb := ctx.Clipboard()
	held := cb.Formats()
	var d transfer.Data
	switch {
	case slices.Contains(held, transfer.FileList):
		d = cb.Data(transfer.FileList)
	case slices.Contains(held, transfer.URIList):
		d = cb.Data(transfer.URIList, transfer.Text)
	case slices.Contains(held, transfer.Text):
		d = cb.Data(transfer.Text)
	case slices.Contains(held, transfer.PNG):
		d = cb.Data(transfer.PNG)
	default:
		d = cb.Data()
	}
	kind, payload, err := a.ResolveClipboardPastePayload(d)
	if err != nil {
		a.toast(err.Error())
		return
	}
	if kind == "" || payload == "" {
		a.toast("当前剪贴板为空（支持文本、截图图片与文件）")
		return
	}
	if kind == "text" {
		mode, out, perr := a.PrepareTerminalTextPaste(tab, payload, false)
		if perr != nil {
			a.toast(perr.Error())
			return
		}
		switch mode {
		case "ps_native":
			t.Send([]byte{0x16})
			a.focusActiveTerminal()
			a.toast("已通过 PowerShell 原生剪贴板秒贴文本")
			return
		case "file":
			t.Paste(out)
			a.focusActiveTerminal()
			lines := strings.Count(payload, "\n") + 1
			a.toast(fmt.Sprintf("已将大文本 (%.1f KB / %d 行) 存为临时文件并粘贴路径", float64(len(payload))/1024.0, lines))
			return
		}
	}
	t.Paste(payload)
	a.focusActiveTerminal()
	switch kind {
	case "image":
		a.toast("已识别剪贴板截图并粘贴路径: " + filepath.Base(strings.Trim(payload, `'"`)))
	case "files":
		a.toast("已识别剪贴板文件并粘贴路径到终端")
	default:
		a.toast("已粘贴剪贴板内容到终端")
	}
}

// BuildTerminalEnv constructs the environment variables injected into a new embedded terminal tab.
// By default LLM API env vars (OPENAI_* / ANTHROPIC_*) are NOT injected so native CLI auth
// such as Claude Max OAuth (~/.claude/.credentials.json) is never silently overridden.
func (a *App) BuildTerminalEnv(useProxy bool) (env []string, proxyActive bool) {
	if useProxy && a.proxyMgr != nil {
		if pEnv := a.proxyMgr.EnvVars(); len(pEnv) > 0 {
			env = append(env, pEnv...)
			proxyActive = true
		}
	}
	if !proxyActive {
		// Explicitly clear inherited proxy vars so Direct mode is genuinely direct.
		env = append(env,
			"HTTP_PROXY=",
			"HTTPS_PROXY=",
			"ALL_PROXY=",
			"http_proxy=",
			"https_proxy=",
			"all_proxy=",
		)
	}

	// Prevent agy.exe from spawning a detached background auto-updater console process on startup
	// inside MCore's headless ConPTY, which on Windows flashes a conhost window and switches foreground focus.
	env = append(env, "AGY_CLI_DISABLE_AUTO_UPDATE=1")

	// Only inject MCore's configured LLM API credentials when explicitly enabled by the user.
	// Even when enabled, skip tools isolated in TermSkipCLIEnv (e.g. after clicking "清理配置" / "还原 OAuth")
	// and skip ANTHROPIC_* when local Claude OAuth credentials (~/.claude/.credentials.json) exist.
	a.cfgMu.Lock()
	injectLLM := a.cfg.TerminalInjectLLM
	disableTelemetry := config.BoolOr(a.cfg.CLIDisableTelemetry, true)
	apiKey := strings.TrimSpace(a.cfg.APIKey)
	baseURL := strings.TrimRight(strings.TrimSpace(a.cfg.BaseURL), "/")
	skipList := append([]string(nil), a.cfg.TermSkipCLIEnv...)
	a.cfgMu.Unlock()
	if disableTelemetry {
		env = append(env, clitools.TerminalTelemetryOptOutEnv()...)
	}
	if injectLLM {
		skipCodex := false
		cliHome, _ := a.getMeshState()
		skipClaude := hasLocalClaudeOAuth(cliHome)
		for _, item := range skipList {
			switch strings.ToLower(strings.TrimSpace(item)) {
			case string(clitools.ToolCodex):
				skipCodex = true
			case string(clitools.ToolClaude):
				skipClaude = true
			}
		}
		if apiKey != "" {
			if !skipCodex {
				env = append(env, "OPENAI_API_KEY="+apiKey)
			}
			if !skipClaude {
				env = append(env, "ANTHROPIC_AUTH_TOKEN="+apiKey)
			}
		}
		if baseURL != "" {
			if !skipCodex {
				env = append(env, "OPENAI_BASE_URL="+baseURL)
			}
			if !skipClaude {
				env = append(env, "ANTHROPIC_BASE_URL="+strings.TrimSuffix(baseURL, "/v1"))
			}
		}
	}

	// Ensure live OS Registry PATH additions (installed after MCore started), detected CLI & DevTools
	// directories (e.g. ~/.gemini/bin for agy, %APPDATA%\npm for claude/codex), and manual bindings
	// are immediately present on PATH inside every newly spawned terminal without restarting MCore.
	pathKey, curPath := currentProcessPathKV()
	var extraDirs []string
	seenDirs := map[string]bool{}
	for _, existing := range filepath.SplitList(curPath) {
		existing = strings.TrimSpace(strings.Trim(existing, `"`))
		if existing != "" {
			seenDirs[pathEntryKey(existing)] = true
		}
	}
	addExtraDir := func(dir string) {
		dir = strings.TrimSpace(strings.Trim(dir, `"`))
		if dir == "" {
			return
		}
		key := pathEntryKey(dir)
		if seenDirs[key] {
			return
		}
		seenDirs[key] = true
		extraDirs = append(extraDirs, dir)
	}
	for _, st := range a.cliStatuses.Peek() {
		if st.Installed && st.BinaryPath != "" && st.ID != clitools.ToolEgo {
			addExtraDir(filepath.Dir(st.BinaryPath))
		}
	}
	for _, st := range a.devTools.Peek() {
		if st.Installed && st.BinaryPath != "" {
			addExtraDir(filepath.Dir(st.BinaryPath))
		}
	}
	for _, boundPath := range a.devToolOverrides() {
		if boundPath == "" {
			continue
		}
		if info, err := os.Stat(boundPath); err == nil {
			if info.IsDir() {
				addExtraDir(boundPath)
			} else {
				addExtraDir(filepath.Dir(boundPath))
			}
		}
	}
	for _, liveDir := range devtools.LivePathDirs() {
		addExtraDir(liveDir)
	}
	userHome, _ := a.getMeshState()
	if userHome == "" {
		userHome, _ = os.UserHomeDir()
	}
	if userHome != "" {
		for _, cand := range []string{
			filepath.Join(userHome, ".gemini", "bin"),
			filepath.Join(userHome, ".local", "bin"),
			filepath.Join(userHome, "scoop", "shims"),
		} {
			if info, err := os.Stat(cand); err == nil && info.IsDir() {
				addExtraDir(cand)
			}
		}
	}
	if appData := strings.TrimSpace(os.Getenv("APPDATA")); appData != "" {
		npmDir := filepath.Join(appData, "npm")
		if info, err := os.Stat(npmDir); err == nil && info.IsDir() {
			addExtraDir(npmDir)
		}
	}
	if len(extraDirs) > 0 {
		// Use exact env key casing from os.Environ() (e.g. "Path" on Windows) so MyGo's
		// case-sensitive terminal.environment() replaces the existing PATH in-place instead of duplicating it.
		env = append(env, pathKey+"="+strings.Join(extraDirs, string(os.PathListSeparator))+string(os.PathListSeparator)+curPath)
	}
	return env, proxyActive
}

func pathEntryKey(dir string) string {
	clean := filepath.Clean(strings.TrimSpace(strings.Trim(dir, `"`)))
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.ToLower(clean)
	}
	return clean
}

// currentProcessPathKV returns the exact PATH key name (e.g. "Path" on Windows, "PATH" on Unix)
// and value from os.Environ() so child env merges replace it cleanly without shadowing duplicates.
func currentProcessPathKV() (key, val string) {
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok && strings.EqualFold(k, "PATH") {
			return k, v
		}
	}
	return "PATH", os.Getenv("PATH")
}

// isStandardSystemPathDir prevents persisting standard OS directories (/usr/bin, System32, etc.)
// into user shell profiles where prepending them ahead of $PATH would shadow Homebrew/nvm/pyenv.
func isStandardSystemPathDir(dir string) bool {
	clean := filepath.Clean(strings.TrimSpace(strings.Trim(dir, `"`)))
	if clean == "" || clean == "." {
		return true
	}
	if runtime.GOOS == "windows" {
		low := strings.ToLower(clean)
		winDir := strings.ToLower(filepath.Clean(os.Getenv("SystemRoot")))
		if winDir != "" && (low == winDir || strings.HasPrefix(low, winDir+`\`)) {
			return true
		}
		return false
	}
	switch clean {
	case "/usr/bin", "/bin", "/usr/sbin", "/sbin", "/usr/local/bin", "/usr/local/sbin":
		return true
	}
	return false
}

// syncInstalledDirsToPATH refreshes MCore's own process PATH with live OS PATH entries plus dirs
// (and persists non-system dirs to User PATH when missing) so newly installed CLIs/DevTools work
// immediately without restarting MCore. Serialized by pathSyncMu against concurrent installs.
func (a *App) syncInstalledDirsToPATH(dirs []string) {
	a.pathSyncMu.Lock()
	defer a.pathSyncMu.Unlock()

	pathKey, curPath := currentProcessPathKV()
	existingSet := map[string]bool{}
	for _, existing := range filepath.SplitList(curPath) {
		if clean := strings.TrimSpace(strings.Trim(existing, `"`)); clean != "" {
			existingSet[pathEntryKey(clean)] = true
		}
	}
	liveSet := map[string]bool{}
	for k := range existingSet {
		liveSet[k] = true
	}
	for _, d := range devtools.LivePathDirs() {
		if clean := strings.TrimSpace(strings.Trim(d, `"`)); clean != "" {
			liveSet[pathEntryKey(clean)] = true
		}
	}

	for _, dir := range dirs {
		dir = strings.TrimSpace(strings.Trim(dir, `"`))
		if dir == "" || isStandardSystemPathDir(dir) {
			continue
		}
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			continue
		}
		key := pathEntryKey(dir)
		if !liveSet[key] {
			if err := devtools.AddDirToUserPATH(dir); err != nil {
				a.post(func() { a.appendCLILog("提示：写入用户 PATH 跳过 (" + dir + "): " + err.Error()) })
			} else {
				liveSet[key] = true
			}
		}
	}

	var prepend []string
	add := func(d string) {
		d = strings.TrimSpace(strings.Trim(d, `"`))
		if d == "" {
			return
		}
		key := pathEntryKey(d)
		if existingSet[key] {
			return
		}
		existingSet[key] = true
		prepend = append(prepend, d)
	}
	for _, d := range dirs {
		add(d)
	}
	for _, d := range devtools.LivePathDirs() {
		add(d)
	}
	if len(prepend) > 0 {
		_ = os.Setenv(pathKey, strings.Join(prepend, string(os.PathListSeparator))+string(os.PathListSeparator)+curPath)
	}
}

func (a *App) activeTerminalTab() *TerminalTab {
	id := a.activeTermID.Get()
	for _, tab := range a.termTabs.Get() {
		if tab.ID == id {
			return tab
		}
	}
	tabs := a.termTabs.Get()
	if len(tabs) > 0 {
		return tabs[0]
	}
	return nil
}

func (a *App) peekActiveTerminalTab() *TerminalTab {
	id := a.activeTermID.Peek()
	tabs := a.termTabs.Peek()
	for _, tab := range tabs {
		if tab.ID == id {
			return tab
		}
	}
	if len(tabs) > 0 {
		return tabs[0]
	}
	return nil
}

func (a *App) makeTerminalTitle(dir string) string {
	base := strings.TrimSpace(filepath.Base(strings.TrimSpace(dir)))
	if base == "" || base == "." || base == string(filepath.Separator) {
		base = "终端"
	}
	existing := a.termTabs.Peek()
	count := 0
	for _, t := range existing {
		if t.Title.Peek() == base || strings.HasPrefix(t.Title.Peek(), base+" #") {
			count++
		}
	}
	if count == 0 {
		return base
	}
	return fmt.Sprintf("%s #%d", base, count+1)
}

// CreateTerminalTab spawns a new independent terminal tab in dir (defaults to global workspace).
func (a *App) CreateTerminalTab(dir string) *TerminalTab {
	return a.createTerminalTabWithOpts(dir, a.termUseProxy.Peek(), "", "", "")
}

func extraTerminalKeybinds() []terminal.Keybind {
	// Enable intuitive scrollback navigation across all platforms while keeping Performable=true
	// so full-screen alternate-screen TUIs (vim, less, htop, etc.) still receive these keys directly.
	// Bare Home/End are intentionally left to the PTY so PowerShell/bash/CLI line-editing cursor jumps keep working.
	binds := []terminal.Keybind{
		{Mods: 0, Key: ui.KeyPageUp, Action: terminal.ActionScrollPageUp, Performable: true},
		{Mods: 0, Key: ui.KeyPageDown, Action: terminal.ActionScrollPageDown, Performable: true},
		{Mods: ui.Shift, Key: ui.KeyHome, Action: terminal.ActionScrollToTop, Performable: true},
		{Mods: ui.Shift, Key: ui.KeyEnd, Action: terminal.ActionScrollToBottom, Performable: true},
		{Mods: ui.Ctrl, Key: ui.KeyHome, Action: terminal.ActionScrollToTop, Performable: true},
		{Mods: ui.Ctrl, Key: ui.KeyEnd, Action: terminal.ActionScrollToBottom, Performable: true},
	}
	switch runtime.GOOS {
	case "darwin":
		binds = append(binds, terminal.Keybind{Mods: ui.Super | ui.Shift, Key: ui.KeyV, Action: terminal.ActionPaste})
	case "windows":
		// Ctrl+V and Ctrl+Shift+V are already bound to ActionPaste in DefaultKeybinds.
	default:
		binds = append(binds, terminal.Keybind{Mods: ui.Ctrl | ui.Alt, Key: ui.KeyV, Action: terminal.ActionPaste})
	}
	return binds
}

func (a *App) spawnTerminalPTY(tab *TerminalTab, dir string, env []string) (*terminal.Terminal, error) {
	if err := validateTerminalDir(dir); err != nil {
		return nil, err
	}
	t, err := terminal.New(terminal.Options{
		Dir:           dir,
		Env:           env,
		Font:          a.currentTerminalFont(),
		ClipboardRead: terminal.ClipboardAllow,
		Keybinds:      extraTerminalKeybinds(),
		OnZoom:        a.handleTerminalZoom,
		OnKey: func(mods ui.Modifiers, key ui.Key) bool {
			return a.handleTerminalKey(tab, mods, key)
		},
		OnPaste: func(d transfer.Data) bool {
			return a.handleTerminalPaste(tab, d)
		},
	})
	if err != nil {
		return nil, errors.New(formatFriendlyPTYError(dir, err))
	}
	return t, nil
}

func (a *App) createTerminalTabWithOpts(dir string, useProxy bool, customTitle, cliTool, memoryID string) *TerminalTab {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		dir = a.activeWorkspaceDir()
	}

	env, injected := a.BuildTerminalEnv(useProxy)

	a.termMu.Lock()
	a.termCounter++
	id := fmt.Sprintf("term-%d", a.termCounter)
	a.termMu.Unlock()

	tok := newTerminalToken()
	env = append(env,
		climesh.EnvTerminalID+"="+id,
		climesh.EnvTerminalToken+"="+tok,
	)

	title := strings.TrimSpace(customTitle)
	if title == "" {
		title = a.makeTerminalTitle(dir)
	}
	tab := &TerminalTab{
		ID:        id,
		Token:     tok,
		Title:     ui.NewSignal(title),
		Dir:       ui.NewSignal(dir),
		UseProxy:  ui.NewSignal(useProxy),
		HasProxy:  ui.NewSignal(injected),
		CLITool:   ui.NewSignal(strings.TrimSpace(cliTool)),
		MeshShare: ui.NewSignal(climesh.TermSharePrivate),
		MemoryID:  ui.NewSignal(strings.TrimSpace(memoryID)),
		Term:      ui.NewSignal[*terminal.Terminal](nil),
		Err:       ui.NewSignal(""),
	}

	t, err := a.spawnTerminalPTY(tab, dir, env)
	if err != nil {
		tab.Err.Set(err.Error())
	} else {
		a.syncTerminalTheme(t)
		tab.Term.Set(t)
	}

	a.termTabs.Update(func(cur []*TerminalTab) []*TerminalTab {
		return append(append([]*TerminalTab(nil), cur...), tab)
	})
	a.activeTermID.Set(tab.ID)
	a.syncTerminalShadow()
	return tab
}

// TerminalTabCount returns the number of currently open terminal tabs (exported for tests).
func (a *App) TerminalTabCount() int {
	return len(a.termTabs.Peek())
}

// TerminalTabTitles returns the ordered list of open terminal tab titles (exported for tests).
func (a *App) TerminalTabTitles() []string {
	tabs := a.termTabs.Peek()
	out := make([]string, 0, len(tabs))
	for _, t := range tabs {
		if t != nil {
			out = append(out, t.Title.Peek())
		}
	}
	return out
}

// RenameTerminalTab renames an open terminal tab and syncs its linked remembered entry if pinned.
func (a *App) RenameTerminalTab(id, newName string) {
	newName = strings.TrimSpace(newName)
	a.editingTermID.Set("")
	a.editingTermName.Set("")
	if id == "" || newName == "" {
		return
	}
	for _, tab := range a.termTabs.Peek() {
		if tab != nil && tab.ID == id {
			tab.Title.Set(newName)
			if memID := strings.TrimSpace(tab.MemoryID.Peek()); memID != "" {
				a.RenameSavedTerminal(memID, newName)
			}
			a.syncTerminalShadow()
			a.toast("已重命名终端: " + newName)
			if tab.viewEl.Valid() {
				tab.viewEl.Focus()
			}
			return
		}
	}
}

// MoveTerminalTab moves an open terminal tab left (delta=-1) or right (delta=+1) without interrupting its PTY.
func (a *App) MoveTerminalTab(id string, delta int) {
	if id == "" || delta == 0 {
		return
	}
	cur := a.termTabs.Peek()
	idx := -1
	for i, t := range cur {
		if t != nil && t.ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return
	}
	target := idx + delta
	if target < 0 || target >= len(cur) {
		return
	}
	next := append([]*TerminalTab(nil), cur...)
	next[idx], next[target] = next[target], next[idx]
	a.termTabs.Set(next)
	a.syncTerminalShadow()
}

func (a *App) terminalTabIndex(id string) (idx, total int) {
	tabs := a.termTabs.Get()
	total = len(tabs)
	for i, t := range tabs {
		if t != nil && t.ID == id {
			return i, total
		}
	}
	return -1, total
}

// ensureActiveTerminal returns the currently active tab, creating one if none exist yet.
func (a *App) ensureActiveTerminal() *TerminalTab {
	if tab := a.peekActiveTerminalTab(); tab != nil {
		return tab
	}
	return a.CreateTerminalTab(a.activeWorkspaceDir())
}

func isLocalOSC7Host(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "" || h == "localhost" || h == "127.0.0.1" || h == "::1" {
		return true
	}
	if hn, err := os.Hostname(); err == nil {
		hnLow := strings.ToLower(strings.TrimSpace(hn))
		if hnLow != "" && (h == hnLow || strings.TrimSuffix(h, ".local") == strings.TrimSuffix(hnLow, ".local")) {
			return true
		}
	}
	return false
}

func normalizeTerminalReportedDir(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(s), "file://") {
		u, err := url.Parse(s)
		if err != nil || !isLocalOSC7Host(u.Host) {
			return ""
		}
		p := u.Path
		if runtime.GOOS == "windows" && len(p) >= 3 && p[0] == '/' && p[2] == ':' {
			p = p[1:]
		}
		s = filepath.FromSlash(p)
	}
	return filepath.Clean(s)
}

func isExistingDir(dir string) bool {
	if strings.TrimSpace(dir) == "" {
		return false
	}
	info, err := os.Stat(dir)
	return err == nil && info.IsDir()
}

// SetOpenPathHook overrides the OS file-manager opener (used by tests to avoid spawning Finder/Explorer).
func (a *App) SetOpenPathHook(fn func(string) error) {
	a.termMu.Lock()
	a.openPathHook = fn
	a.termMu.Unlock()
}

// ActiveTerminalCurrentDir resolves the best-known working directory for the active terminal tab:
// live shell-reported OSC 7 directory (if local and existing) -> tab directory -> active workspace -> home dir.
func (a *App) ActiveTerminalCurrentDir() string {
	if tab := a.peekActiveTerminalTab(); tab != nil {
		if t := tab.Term.Peek(); t != nil {
			if live := normalizeTerminalReportedDir(t.Dir()); isExistingDir(live) {
				return live
			}
		}
		if d := strings.TrimSpace(tab.Dir.Peek()); d != "" {
			return filepath.Clean(d)
		}
	}
	if ws := strings.TrimSpace(a.activeWorkspaceDir()); ws != "" {
		return filepath.Clean(ws)
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		return filepath.Clean(home)
	}
	return "."
}

// OpenActiveTerminalDir opens the active terminal's current directory in the OS file manager
// (Windows File Explorer, macOS Finder, or Linux default file manager).
func (a *App) OpenActiveTerminalDir() {
	dir := a.ActiveTerminalCurrentDir()
	if !isExistingDir(dir) {
		a.toast("当前目录不存在: " + dir)
		return
	}
	a.termMu.Lock()
	opener := a.openPathHook
	a.termMu.Unlock()
	if opener == nil {
		opener = mygo.Shell.OpenPath
	}
	if err := opener(dir); err != nil {
		a.toast("打开目录失败: " + err.Error())
		return
	}
	switch runtime.GOOS {
	case "darwin":
		a.toast("已在 Finder 中打开: " + dir)
	case "windows":
		a.toast("已在文件资源管理器中打开: " + dir)
	default:
		a.toast("已在文件管理器中打开: " + dir)
	}
}

func (a *App) pickDirAndCreateTerminalTab() {
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:      a.Window,
			Title:       "选择新终端的工作区目录",
			DefaultPath: a.activeWorkspaceDir(),
			Directory:   true,
		})
		if err != nil || len(paths) == 0 {
			return
		}
		chosen := strings.TrimSpace(paths[0])
		if info, serr := os.Stat(chosen); serr != nil || !info.IsDir() {
			return
		}
		a.post(func() {
			tab := a.CreateTerminalTab(chosen)
			a.toast("已在新目录启动终端: " + tab.Title.Peek())
		})
	}()
}

func (a *App) pickDirForActiveTab() {
	tab := a.peekActiveTerminalTab()
	if tab == nil {
		a.pickDirAndCreateTerminalTab()
		return
	}
	startDir := tab.Dir.Peek()
	if !isExistingDir(startDir) {
		startDir = a.activeWorkspaceDir()
	}
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:      a.Window,
			Title:       "切换当前终端工作目录",
			DefaultPath: startDir,
			Directory:   true,
		})
		if err != nil || len(paths) == 0 {
			return
		}
		chosen := strings.TrimSpace(paths[0])
		if info, serr := os.Stat(chosen); serr != nil || !info.IsDir() {
			return
		}
		a.post(func() {
			a.cdTabToDir(tab, chosen)
		})
	}()
}

func (a *App) cdTabToDir(tab *TerminalTab, dir string) {
	if tab == nil || strings.TrimSpace(dir) == "" {
		return
	}
	tab.Dir.Set(dir)
	// Revoke live mesh sharing when a tab switches to a different directory (prevents cross-workspace leakage).
	tab.MeshShare.Set(climesh.TermSharePrivate)
	if base := filepath.Base(dir); base != "" && base != "." {
		tab.Title.Set(base)
	}
	if t := tab.Term.Peek(); t != nil && tab.Err.Peek() == "" {
		if runtime.GOOS == "windows" {
			t.Send([]byte(fmt.Sprintf("Set-Location -LiteralPath \"%s\"\r", dir)))
		} else {
			t.Send([]byte(fmt.Sprintf("cd %q\r", dir)))
		}
	} else {
		// Tab previously failed to spawn (e.g. deleted directory): spawn a fresh PTY in the newly chosen directory.
		useProxy := tab.UseProxy.Peek()
		env, injected := a.BuildTerminalEnv(useProxy)
		tab.Token = newTerminalToken()
		env = append(env,
			climesh.EnvTerminalID+"="+tab.ID,
			climesh.EnvTerminalToken+"="+tab.Token,
		)
		nt, err := a.spawnTerminalPTY(tab, dir, env)
		if err != nil {
			tab.Err.Set(err.Error())
		} else {
			a.syncTerminalTheme(nt)
			tab.Err.Set("")
			tab.HasProxy.Set(injected)
			tab.Term.Set(nt)
		}
	}
	a.syncRememberedTab(tab)
	a.syncTerminalShadow()
	if tab.Err.Peek() != "" {
		a.toast("切换目录启动失败: " + tab.Err.Peek())
		return
	}
	a.toast("当前终端已切换到目录: " + filepath.Base(dir))
}

func (a *App) closeTerminalTab(id string) {
	tabs := a.termTabs.Peek()
	idx := -1
	var target *TerminalTab
	for i, tab := range tabs {
		if tab.ID == id {
			idx = i
			target = tab
			break
		}
	}
	if target == nil {
		return
	}
	if t := target.Term.Peek(); t != nil {
		_ = t.Close()
		target.Term.Set(nil)
	}

	next := make([]*TerminalTab, 0, len(tabs)-1)
	next = append(next, tabs[:idx]...)
	next = append(next, tabs[idx+1:]...)
	a.termTabs.Set(next)

	if a.activeTermID.Peek() == id {
		if len(next) == 0 {
			a.activeTermID.Set("")
		} else {
			newIdx := idx
			if newIdx >= len(next) {
				newIdx = len(next) - 1
			}
			a.activeTermID.Set(next[newIdx].ID)
		}
	}
	a.syncTerminalShadow()
}

func (a *App) closeAllTerminals() {
	for _, tab := range a.termTabs.Peek() {
		if t := tab.Term.Peek(); t != nil {
			_ = t.Close()
			tab.Term.Set(nil)
		}
	}
	a.termTabs.Set(nil)
	a.activeTermID.Set("")
	a.syncTerminalShadow()
}

func (a *App) restartActiveTerminal() {
	tab := a.peekActiveTerminalTab()
	if tab == nil {
		a.CreateTerminalTab(a.activeWorkspaceDir())
		return
	}
	if old := tab.Term.Peek(); old != nil {
		_ = old.Close()
		tab.Term.Set(nil)
	}
	// Revoke prior sharing & CLI tag and rotate per-tab token on every terminal restart.
	tab.MeshShare.Set(climesh.TermSharePrivate)
	tab.CLITool.Set("")
	tab.Token = newTerminalToken()

	useProxy := tab.UseProxy.Peek()
	env, injected := a.BuildTerminalEnv(useProxy)
	env = append(env,
		climesh.EnvTerminalID+"="+tab.ID,
		climesh.EnvTerminalToken+"="+tab.Token,
	)
	dir := tab.Dir.Peek()
	if dir == "" {
		dir = a.activeWorkspaceDir()
	}
	t, err := a.spawnTerminalPTY(tab, dir, env)
	if err != nil {
		tab.Err.Set(err.Error())
		a.syncTerminalShadow()
		return
	}
	a.syncTerminalTheme(t)
	tab.Err.Set("")
	tab.HasProxy.Set(injected)
	tab.Term.Set(t)
	a.syncTerminalShadow()
	a.toast("已重启终端: " + tab.Title.Peek())
}

// applyEnvInCurrentTerminal injects shell commands to update proxy env vars in-place
// inside the active terminal tab without killing it or losing directory/history.
func (a *App) applyEnvInCurrentTerminal() {
	tab := a.peekActiveTerminalTab()
	if tab == nil {
		a.ensureActiveTerminal()
		return
	}
	t := tab.Term.Peek()
	if t == nil {
		a.restartActiveTerminal()
		return
	}

	useProxy := tab.UseProxy.Peek()
	snap := a.proxySnap.Peek()
	wantProxy := useProxy && snap.Running && snap.HTTPAddr != ""

	var cmd string
	if wantProxy {
		httpURL := "http://" + snap.HTTPAddr
		socksURL := "socks5h://" + snap.SOCKSAddr
		noProxy := proxy.BuildNOProxy(a.currentProxyRules().DirectDomains)
		if runtime.GOOS == "windows" {
			cmd = fmt.Sprintf(`$env:HTTP_PROXY="%s"; $env:HTTPS_PROXY="%s"; $env:ALL_PROXY="%s"; $env:NO_PROXY="%s"; $env:no_proxy="%s"`, httpURL, httpURL, socksURL, noProxy, noProxy)
		} else {
			cmd = fmt.Sprintf(`export HTTP_PROXY="%s" HTTPS_PROXY="%s" ALL_PROXY="%s" http_proxy="%s" https_proxy="%s" all_proxy="%s" NO_PROXY="%s" no_proxy="%s"`, httpURL, httpURL, socksURL, httpURL, httpURL, socksURL, noProxy, noProxy)
		}
		t.Send([]byte(cmd + "\r"))
		tab.HasProxy.Set(true)
		a.toast("已在当前终端原地注入代理变量（会话未退出）")
		return
	}

	if runtime.GOOS == "windows" {
		cmd = `Remove-Item Env:HTTP_PROXY,Env:HTTPS_PROXY,Env:ALL_PROXY,Env:http_proxy,Env:https_proxy,Env:all_proxy -ErrorAction SilentlyContinue`
	} else {
		cmd = `unset HTTP_PROXY HTTPS_PROXY ALL_PROXY http_proxy https_proxy all_proxy`
	}
	t.Send([]byte(cmd + "\r"))
	tab.HasProxy.Set(false)
	a.toast("已在当前终端原地清除代理变量（会话未退出）")
}

func (a *App) setTerminalProxyMode(useProxy bool) {
	a.termUseProxy.Set(useProxy)
	tab := a.peekActiveTerminalTab()
	if tab != nil {
		tab.UseProxy.Set(useProxy)
		a.syncRememberedTab(tab)
	}
	hasRunningTerm := tab != nil && tab.Term.Peek() != nil
	if useProxy {
		if a.proxySnap.Peek().Running {
			if hasRunningTerm {
				a.toast("当前终端已切到代理模式（会话保留不退出，可点「原地生效」写入变量）")
			} else {
				a.toast("已切换为代理模式，新建终端将自动注入代理")
			}
		} else {
			a.toast("已选择代理模式（请先启动本地代理，当前终端保持不退出）")
		}
		return
	}
	if hasRunningTerm {
		a.toast("当前终端已切到直连模式（会话保留不退出，可点「原地生效」清除变量）")
	} else {
		a.toast("已切换为直连环境")
	}
}

func (a *App) activeTermUsesProxy() bool {
	if tab := a.activeTerminalTab(); tab != nil {
		return tab.UseProxy.Get()
	}
	return a.termUseProxy.Get()
}

func (a *App) terminalView() {
	ui.Column().
		Style(stPane).
		OnFileDragOver(func(over bool) { a.termDragOver.Set(over) }).
		OnFileDrop(a.HandleDroppedTerminalFiles).
		Children(func() {
			ui.Show(a.termDragOver, func() {
				ui.Row().Style(
					s.Width(s.Fill),
					s.Padding(6, 16),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Background(s.Palette.Selection),
					s.BorderWidth(0, 0, 2, 0),
					s.BorderColor(s.Palette.Accent),
				).Children(func() {
					ui.Text("📂 松开鼠标即可将文件或文件夹路径直接粘贴到当前终端").
						Style(s.FontSize(12), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Accent))
				})
			})
			a.topBar("终端", func() {
			// Per-Tab Direct vs Proxy Terminal Mode Switcher (never restarts active session).
			ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
				ui.Button("○ 直连环境").
					Tooltip("为当前终端选择直连模式（保留会话不退出）").
					Style(
						stPillBtn,
						s.When(func() bool { return !a.activeTermUsesProxy() },
							s.Background(s.Palette.Selection),
							s.BorderColor(s.Palette.BorderStrong),
							s.FontWeight(s.Semibold),
						),
					).
					OnClick(func() { a.setTerminalProxyMode(false) })

				ui.Button("● 代理模式").
					Tooltip("为当前终端启用 MCore 代理（保留会话不退出）").
					Style(
						stPillBtn,
						s.When(func() bool { return a.activeTermUsesProxy() && a.proxySnap.Get().Running },
							s.Background(s.Palette.Success),
							s.BorderColor(s.Palette.Success),
							s.TextColor(s.Palette.AccentText),
							s.FontWeight(s.Semibold),
						),
						s.When(func() bool { return a.activeTermUsesProxy() && !a.proxySnap.Get().Running },
							s.Background(s.Palette.Warning),
							s.BorderColor(s.Palette.Warning),
							s.TextColor(s.Palette.InverseText),
							s.FontWeight(s.Semibold),
						),
					).
					OnClick(func() { a.setTerminalProxyMode(true) })
			})

			ui.Button(func() string {
				if tab := a.activeTerminalTab(); tab != nil {
					if d := strings.TrimSpace(tab.Dir.Get()); d != "" {
						return "📁 " + filepath.Base(d) + " · 换目录"
					}
				}
				return "📁 " + a.workspaceLabel() + " · 切换"
			}).
				Tooltip("切换当前终端所在工作区目录（不影响其他终端标签页）").
				Style(stRowBtn).
				OnClick(a.pickDirForActiveTab)

			ui.Button("打开当前目录").
				Tooltip(func() string {
					dir := strings.TrimSpace(a.setWorkspace.Get())
					if dir == "" {
						dir = a.activeWorkspaceDir()
					}
					if tab := a.activeTerminalTab(); tab != nil {
						if d := strings.TrimSpace(tab.Dir.Get()); d != "" {
							dir = d
						}
					}
					switch runtime.GOOS {
					case "darwin":
						return "在 Finder 中打开当前终端目录: " + dir
					case "windows":
						return "在文件资源管理器中打开当前终端目录: " + dir
					default:
						return "在文件管理器中打开当前终端目录: " + dir
					}
				}).
				Style(stRowBtn).
				OnClick(a.OpenActiveTerminalDir)

			ui.Button("+ 选目录新开").
				Tooltip("选择任意项目目录并新建一个独立终端标签页").
				Style(stRowBtn).
				OnClick(a.pickDirAndCreateTerminalTab)

			ui.Button("重启当前").
				Tooltip("仅重启当前选中的终端标签页").
				Style(stRowBtn).
				OnClick(a.restartActiveTerminal)

			ui.Button("📋 粘贴剪贴板").
				Tooltip("自动识别系统剪贴板中的文本、截图图片或复制的文件并粘贴到当前终端（也支持直接按 Ctrl+V / Ctrl+Shift+V）").
				Style(stRowBtn).
				OnClick(a.PasteClipboardToActiveTerminal)

			// Live terminal font size zoom & font settings quick controls.
			ui.Row().Style(s.Gap(3), s.Align(s.Center)).Children(func() {
				ui.Button("A-").
					Tooltip("减小终端字号（也支持 Ctrl+滚轮 或 Ctrl+-）").
					Style(stRowBtn, s.Padding(3, 7)).
					OnClick(func() { a.AdjustTerminalFontSize(-1) })
				ui.Button(func() string {
					return fmt.Sprintf("%.0fpx", clampTermFontSize(a.setTermFontSize.Get()))
				}).
					Tooltip(func() string {
						return fmt.Sprintf("当前字体: %s（点击恢复默认 13px）", terminalFontLabel(a.setTermFont.Get()))
					}).
					Style(stRowBtn, s.Padding(3, 7)).
					OnClick(func() { a.SetTerminalFontSize(defaultTerminalFontSize) })
				ui.Button("A+").
					Tooltip("增大终端字号（也支持 Ctrl+滚轮 或 Ctrl++）").
					Style(stRowBtn, s.Padding(3, 7)).
					OnClick(func() { a.AdjustTerminalFontSize(1) })
				ui.Button("字体").
					Tooltip("前往设置切换终端字体与字号").
					Style(stGhostBtn).
					OnClick(func() { a.activeNav.Set(NavSettings) })
			})
		})

		// Multi-Terminal Tab Strip (each tab owns an independent workspace dir & proxy state).
		ui.Row().Style(
			s.Width(s.Fill),
			s.Padding(6, 14),
			s.Align(s.Center),
			s.Gap(6),
			s.Wrap(true),
			s.Background(s.Palette.Background),
			s.BorderWidth(0, 0, 1, 0),
			s.BorderColor(s.Palette.Border),
		).Children(func() {
			ui.For(a.termTabs, func(tab *TerminalTab) string { return tab.ID }, func(tab *TerminalTab) {
				t := tab
				ui.Row().Style(
					s.Align(s.Center),
					s.Gap(4),
					s.Padding(3, 6, 3, 9),
					s.Radius(8),
					s.BorderWidth(1),
					s.Dynamic(func() s.Attr {
						if a.activeTermID.Get() == t.ID {
							return s.Of(
								s.Background(s.Palette.Selection),
								s.BorderColor(s.Palette.Accent),
							)
						}
						return s.Of(
							s.Background(s.Palette.Surface),
							s.BorderColor(s.Palette.Border),
						)
					}),
				).Children(func() {
					ui.Show(func() bool { return a.editingTermID.Get() == t.ID }, func() {
						ui.Row().Style(s.Align(s.Center), s.Gap(4)).Children(func() {
							ui.TextInput(a.editingTermName).
								Placeholder("终端名称").
								OnSubmit(func() { a.RenameTerminalTab(t.ID, a.editingTermName.Peek()) }).
								Label("重命名终端").
								Style(s.Width(120))
							ui.Button("✓").
								Tooltip("确认重命名").
								Style(stRowBtn, s.Padding(1, 5)).
								OnClick(func() { a.RenameTerminalTab(t.ID, a.editingTermName.Peek()) })
							ui.Button("×").
								Tooltip("取消重命名").
								Style(stGhostBtn, s.Padding(1, 4)).
								OnClick(func() {
									a.editingTermID.Set("")
									a.editingTermName.Set("")
								})
						})
					}, func() {
						ui.Button(func() string {
							dot := "○"
							if t.UseProxy.Get() {
								if a.proxySnap.Get().Running && t.HasProxy.Get() {
									dot = "●"
								} else {
									dot = "◐"
								}
							}
							return dot + " " + t.Title.Get()
						}).
							Tooltip(func() string {
								mode := "直连"
								if t.UseProxy.Get() {
									mode = "代理"
								}
								return fmt.Sprintf("目录: %s  |  模式: %s", t.Dir.Get(), mode)
							}).
							Style(
								s.Padding(1, 4),
								s.Background(s.Transparent),
								s.BorderWidth(0),
								s.FontSize(12),
								s.TextColor(s.Palette.Text),
								s.When(func() bool { return a.activeTermID.Get() == t.ID }, s.FontWeight(s.Semibold)),
							).
							OnClick(func() {
								a.activeTermID.Set(t.ID)
								if t.viewEl.Valid() {
									t.viewEl.Focus()
								}
							})

						ui.Show(func() bool { return a.activeTermID.Get() == t.ID }, func() {
							ui.Row().Style(s.Align(s.Center), s.Gap(1)).Children(func() {
								ui.Show(func() bool { return len(a.termTabs.Get()) > 1 }, func() {
									ui.Button("←").
										Tooltip("将当前终端标签左移一位").
										Disabled(func() bool {
											idx, _ := a.terminalTabIndex(t.ID)
											return idx <= 0
										}).
										Style(
											s.Padding(0, 3),
											s.Radius(4),
											s.FontSize(11),
											s.Background(s.Transparent),
											s.BorderWidth(0),
											s.TextColor(s.Palette.TextMuted),
											s.Hover(s.Background(s.Palette.SurfaceHover), s.TextColor(s.Palette.Text)),
										).
										OnClick(func() { a.MoveTerminalTab(t.ID, -1) })
									ui.Button("→").
										Tooltip("将当前终端标签右移一位").
										Disabled(func() bool {
											idx, total := a.terminalTabIndex(t.ID)
											return idx < 0 || idx >= total-1
										}).
										Style(
											s.Padding(0, 3),
											s.Radius(4),
											s.FontSize(11),
											s.Background(s.Transparent),
											s.BorderWidth(0),
											s.TextColor(s.Palette.TextMuted),
											s.Hover(s.Background(s.Palette.SurfaceHover), s.TextColor(s.Palette.Text)),
										).
										OnClick(func() { a.MoveTerminalTab(t.ID, 1) })
								})

								ui.Button("✎").
									Tooltip("快速重命名此终端标签页").
									Style(
										s.Padding(0, 3),
										s.Radius(4),
										s.FontSize(11),
										s.Background(s.Transparent),
										s.BorderWidth(0),
										s.TextColor(s.Palette.TextMuted),
										s.Hover(s.Background(s.Palette.SurfaceHover), s.TextColor(s.Palette.Accent)),
									).
									OnClick(func() {
										a.editingTermName.Set(t.Title.Peek())
										a.editingTermID.Set(t.ID)
									})
							})
						})

						ui.Button(func() string {
							if a.isTabRemembered(t) {
								return "★"
							}
							return "☆"
						}).
							Tooltip(func() string {
								if a.isTabRemembered(t) {
									return "已标记记忆（点击取消记忆）"
								}
								return "标记记忆此终端（重启后可在记忆框一键恢复目录与对话）"
							}).
							Style(
								s.Padding(0, 3),
								s.Radius(4),
								s.FontSize(12),
								s.Background(s.Transparent),
								s.BorderWidth(0),
								s.Dynamic(func() s.Attr {
									if a.isTabRemembered(t) {
										return s.TextColor(s.Palette.Warning)
									}
									return s.TextColor(s.Palette.TextMuted)
								}),
							).
							OnClick(func() { a.ToggleRememberTerminalTab(t) })

						ui.Button("×").
							Tooltip("关闭此终端标签页").
							Style(
								s.Padding(0, 4),
								s.Radius(4),
								s.FontSize(11),
								s.Background(s.Transparent),
								s.BorderWidth(0),
								s.TextColor(s.Palette.TextMuted),
								s.Hover(s.Background(s.Palette.SurfaceHover), s.TextColor(s.Palette.Danger)),
							).
							OnClick(func() { a.closeTerminalTab(t.ID) })
					})
				})
			})

			ui.Button("+ 新建终端").
				Tooltip("在当前全局工作区新建一个终端标签页").
				Style(stRowBtn).
				OnClick(func() {
					a.CreateTerminalTab(a.activeWorkspaceDir())
				})

			ui.Button(func() string {
				n := len(a.savedTerminals.Get())
				if n > 0 {
					return fmt.Sprintf("★ 记忆终端 (%d)", n)
				}
				return "★ 记忆终端"
			}).
				Tooltip("打开/收起记忆终端选择框（重启后可一键回到标记保存的终端与 AI 对话）").
				Style(
					stRowBtn,
					s.When(func() bool { return a.showTermMemory.Get() },
						s.Background(s.Palette.Selection),
						s.BorderColor(s.Palette.Accent),
						s.FontWeight(s.Semibold),
					),
				).
				OnClick(func() {
					a.showTermMemory.Set(!a.showTermMemory.Peek())
				})

			ui.Show(func() bool { return len(a.termTabs.Get()) > 0 }, func() {
				ui.Text(func() string {
					return fmt.Sprintf("共 %d 个终端会话（支持多工作区并行）", len(a.termTabs.Get()))
				}).Style(stMuted)
			})
		})

		// Remembered Terminals Picker Box (pin, rename, reopen & auto-resume agy / claude / codex)
		a.terminalMemoryDrawer()

		// High-Visibility Direct / Proxy Environment Status Strip for the Active Tab.
		ui.Row().Style(s.Dynamic(func() s.Attr {
			useProxy := a.activeTermUsesProxy()
			running := a.proxySnap.Get().Running
			borderCol := s.Palette.BorderStrong
			if useProxy && running {
				borderCol = s.Palette.Success
			} else if useProxy && !running {
				borderCol = s.Palette.Warning
			}
			return s.Of(
				s.Width(s.Fill),
				s.Padding(7, 16),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.Gap(10),
				s.Background(s.Palette.Surface),
				s.BorderWidth(0, 0, 1, 4),
				s.BorderColor(borderCol),
			)
		})).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(8), s.Grow(1)).Children(func() {
				ui.Badge(func() string {
					if !a.activeTermUsesProxy() {
						return "○ 直连终端"
					}
					if a.proxySnap.Get().Running {
						return "● 代理已注入"
					}
					return "⚠ 代理未启动"
				}).Style(s.Dynamic(func() s.Attr {
					if !a.activeTermUsesProxy() {
						return s.Of(s.Background(s.Palette.Selection), s.TextColor(s.Palette.Text))
					}
					if a.proxySnap.Get().Running {
						return stBadgeSuccess
					}
					return stBadgeWarning
				}))

				ui.Text(func() string {
					snap := a.proxySnap.Get()
					tab := a.activeTerminalTab()
					useProxy := a.activeTermUsesProxy()
					termRunning := tab != nil && tab.Term.Get() != nil
					termHas := tab != nil && tab.HasProxy.Get()
					dirPrefix := ""
					if tab != nil && tab.Dir.Get() != "" {
						dirPrefix = "[" + tab.Title.Get() + "] "
					}
					if !useProxy {
						if termRunning && termHas {
							return dirPrefix + "已切到直连模式（保留会话不退出，点右侧「原地生效」清除代理变量）"
						}
						return dirPrefix + "当前为直连环境（已清空 HTTP_PROXY / ALL_PROXY，命令直接联网）"
					}
					if snap.Running {
						if termRunning && !termHas {
							return fmt.Sprintf("%s代理已就绪（%s），保留会话不退出，点右侧「原地生效」立即写入变量", dirPrefix, snap.HTTPAddr)
						}
						return fmt.Sprintf("%s代理模式已生效 · HTTP_PROXY=http://%s · ALL_PROXY=socks5h://%s", dirPrefix, snap.HTTPAddr, snap.SOCKSAddr)
					}
					return dirPrefix + "已选择代理模式，但本地 MCore 代理尚未运行（当前终端保持不退出）"
				}).Style(s.FontSize(12), s.TextColor(s.Palette.Text), s.NoWrap(true))
			})

			ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
				ui.Show(func() bool { return a.activeTermUsesProxy() && !a.proxySnap.Get().Running }, func() {
					ui.PrimaryButton("一键启动代理").
						Style(s.Padding(4, 10), s.Radius(6), s.FontSize(11)).
						OnClick(func() {
							if _, ok := a.peekSelectedEntry(); ok {
								a.startSelectedProxy()
							} else {
								a.activeNav.Set(NavProxy)
								a.toast("请先选择或拖入代理节点")
							}
						})
				})
				ui.Show(func() bool {
					tab := a.activeTerminalTab()
					if tab == nil || tab.Term.Get() == nil {
						return false
					}
					wantProxy := tab.UseProxy.Get() && a.proxySnap.Get().Running
					return wantProxy != tab.HasProxy.Get()
				}, func() {
					ui.PrimaryButton("原地生效").
						Tooltip("在当前终端原地写入/清除代理环境变量，不退出会话、不丢目录和历史").
						Style(s.Padding(4, 10), s.Radius(6), s.FontSize(11)).
						OnClick(a.applyEnvInCurrentTerminal)
				})
			})
		})

		// Quick AI CLI Toolchain Bar (codex / agy / claude / ego-lite — launches in active terminal tab).
		ui.Row().Style(
			s.Width(s.Fill),
			s.Padding(6, 16),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
			s.Gap(8),
			s.Wrap(true),
			s.Background(s.Palette.Background),
			s.BorderWidth(0, 0, 1, 0),
			s.BorderColor(s.Palette.Border),
		).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(6), s.Wrap(true)).Children(func() {
				ui.Text("AI 终端工具").Style(stMuted)
				ui.DynamicOn(func() string {
					var b strings.Builder
					for _, st := range a.cliStatuses.Get() {
						fmt.Fprintf(&b, "%s:%v:%v|", st.ID, st.Installed, st.Configured)
					}
					b.WriteString(a.cliInstalling.Get())
					b.WriteString("|extra:")
					for _, ex := range a.cliExtraAccounts.Get() {
						b.WriteString(string(ex))
						b.WriteByte(',')
					}
					return b.String()
				}, func(_ string) {
					installing := a.cliInstalling.Peek()
					extrasByBase := map[clitools.ToolID][]clitools.ToolID{}
					for _, ex := range a.cliExtraAccounts.Peek() {
						base := clitools.BaseTool(ex)
						extrasByBase[base] = append(extrasByBase[base], ex)
					}
					for _, item := range a.cliStatuses.Peek() {
						st := item
						if st.Installed {
							ui.Button("▶ "+string(st.ID)).
								Tooltip("在当前激活的终端标签页中启动 "+st.Name+" ("+st.BinaryPath+")").
								Style(stPillBtn, s.BorderColor(s.Palette.Success)).
								OnClick(func() { a.LaunchCLIToolInTerminal(st.ID) })
							for _, exID := range extrasByBase[st.ID] {
								acct := exID
								ui.Button("▶ "+string(acct)).
									Tooltip("以隔离账号 "+string(acct)+" 在当前终端标签页中启动 "+st.Name+"（独立登录与额度）").
									Style(stPillBtn, s.BorderColor(s.Palette.Success)).
									OnClick(func() { a.LaunchCLIToolInTerminal(acct) })
							}
						} else {
							label := "+ 一键安装 " + string(st.ID)
							if installing == string(st.ID) || installing == "all" {
								label = "安装中 " + string(st.ID) + "…"
							}
							ui.Button(label).
								Tooltip(st.InstallCmd+"（安装后自动写入配置）").
								Disabled(func() bool { return a.cliInstalling.Get() != "" }).
								Style(stPillBtn, s.BorderColor(s.Palette.Warning), s.TextColor(s.Palette.Warning)).
								OnClick(func() { a.InstallAndConfigureCLITool(st.ID) })
						}
					}
				})
			})

			ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
				ui.Button(func() string {
					if a.cliAutoApprove.Get() {
						return "⚡ 最高权限已开"
					}
					return "标准权限启动"
				}).
					Tooltip("开启后，启动 codex / agy / claude 时自动附加免确认最高权限参数（不再每次弹窗询问）").
					Style(
						stPillBtn,
						s.When(func() bool { return a.cliAutoApprove.Get() },
							s.Background(s.Palette.Warning),
							s.BorderColor(s.Palette.Warning),
							s.TextColor(s.Palette.InverseText),
							s.FontWeight(s.Semibold),
						),
					).
					OnClick(func() {
						next := !a.cliAutoApprove.Peek()
						a.cliAutoApprove.Set(next)
						if next {
							a.toast("已开启 CLI 最高权限启动（codex / agy / claude 免确认）")
						} else {
							a.toast("已切回 CLI 标准权限启动")
						}
					})
				ui.Show(func() bool { return a.missingCLICount() > 0 }, func() {
					ui.PrimaryButton(func() string {
						if a.cliInstalling.Get() != "" {
							return "正在安装…"
						}
						return fmt.Sprintf("一键安装全部缺失(%d)", a.missingCLICount())
					}).
						Disabled(func() bool { return a.cliInstalling.Get() != "" }).
						Style(s.Padding(4, 10), s.Radius(6), s.FontSize(11)).
						OnClick(a.InstallAllMissingCLITools)
				})
				ui.Button(func() string {
					running := a.runningCLIMeshCount()
					if running > 0 {
						return fmt.Sprintf("🔗 CLI 互调 · %d 执行中", running)
					}
					reg := a.meshReg.Get()
					if reg.FullyRegistered() {
						return "🔗 CLI 互调 ✓"
					}
					return "🔗 CLI 互调"
				}).
					Tooltip("多模型 CLI 互调中心：一键注册 MCP + 共享 Skill，实时查看跨 CLI 执行状态与流式日志").
					Style(
						stPillBtn,
						s.When(func() bool { return a.showCLIMesh.Get() },
							s.Background(s.Palette.Accent),
							s.BorderColor(s.Palette.Accent),
							s.TextColor(s.Palette.AccentText),
							s.FontWeight(s.Semibold),
						),
						s.When(func() bool { return !a.showCLIMesh.Get() && a.runningCLIMeshCount() > 0 },
							s.Background(s.Palette.Warning),
							s.BorderColor(s.Palette.Warning),
							s.TextColor(s.Palette.InverseText),
							s.FontWeight(s.Semibold),
						),
						s.When(func() bool {
							return !a.showCLIMesh.Get() && a.runningCLIMeshCount() == 0 && a.meshReg.Get().FullyRegistered()
						},
							s.BorderColor(s.Palette.Success),
							s.TextColor(s.Palette.Success),
						),
					).
					OnClick(func() {
						next := !a.showCLIMesh.Peek()
						a.showCLIMesh.Set(next)
						if next {
							a.refreshCLIMesh()
						}
					})
				ui.Button("🌐 Ego Lite").
					Tooltip("按当前直连/代理模式启动 Ego Lite 浏览器（未安装则打开官网下载页）").
					Style(stGhostBtn).
					OnClick(a.LaunchEgoLite)
				ui.Button("CLI 配置管理").
					Style(stGhostBtn).
					OnClick(func() { a.activeNav.Set(NavSettings) })
			})
		})

		// Collapsible Multi-CLI Mesh Orchestration Drawer (MCP + Skill + Task Monitor).
		a.cliMeshDrawer()

		// Live CLI installation log strip when installing or when logs exist.
		ui.Show(func() bool { return a.cliInstalling.Get() != "" || len(a.cliLogs.Get()) > 0 }, func() {
			ui.Column().Style(
				s.Width(s.Fill),
				s.MaxHeight(110),
				s.Padding(8, 16),
				s.Gap(4),
				s.Background(s.Palette.Surface),
				s.BorderWidth(0, 0, 1, 0),
				s.BorderColor(s.Palette.Border),
			).Children(func() {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
					ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
						ui.Show(func() bool { return a.cliInstalling.Get() != "" }, func() {
							ui.Spinner().Style(s.Width(12), s.Height(12))
						})
						ui.Text(func() string {
							if cur := a.cliInstalling.Get(); cur != "" {
								return "正在安装配置 CLI 工具：" + cur
							}
							return "CLI 安装配置日志"
						}).Style(s.FontSize(11), s.FontWeight(s.Semibold))
					})
					ui.Show(func() bool { return a.cliInstalling.Get() == "" }, func() {
						ui.Button("关闭日志").Style(stGhostBtn).OnClick(func() { a.cliLogs.Set(nil) })
					})
				})
				ui.ScrollView().Style(s.Width(s.Fill), s.Grow(1), s.Gap(2)).Children(func() {
					ui.Dynamic(func() {
						logs := a.cliLogs.Get()
						start := max(0, len(logs)-12)
						for i := len(logs) - 1; i >= start; i-- {
							ui.Text(logs[i]).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
						}
					})
				})
			})
		})

		// Embedded Multi-Tab PTY Terminal Canvas (every open tab stays mounted & live when switching!).
		ui.Box().Style(s.Width(s.Fill), s.Grow(1)).Children(func() {
			ui.Show(func() bool { return len(a.termTabs.Get()) == 0 }, func() {
				ui.Column().Style(stFill, s.Align(s.Center), s.Justify(s.Center), s.Gap(12)).Children(func() {
					ui.Text("多标签嵌入式终端（支持同时开启多个不同工作区目录、各自独立切换直连/代理）").Style(stMuted)
					ui.Row().Style(s.Gap(10), s.Align(s.Center)).Children(func() {
						ui.PrimaryButton("启动终端").
							Style(s.Radius(8), s.Padding(8, 18)).
							OnClick(func() { a.CreateTerminalTab(a.activeWorkspaceDir()) })
						ui.Button("+ 选择工作区目录启动").
							Style(s.Radius(8), s.Padding(8, 16), s.TextColor(s.Palette.Text)).
							OnClick(a.pickDirAndCreateTerminalTab)
					})
				})
			})

			ui.For(a.termTabs, func(tab *TerminalTab) string { return tab.ID }, func(tab *TerminalTab) {
				t := tab
				ui.Box().Style(stFill).Hidden(func() bool {
					return a.activeTermID.Get() != t.ID
				}).Children(func() {
					ui.Dynamic(func() {
						if errMsg := t.Err.Get(); errMsg != "" {
							ui.Column().Style(stFill, s.Align(s.Center), s.Justify(s.Center), s.Padding(24), s.Gap(10)).Children(func() {
								ui.Text("终端启动失败").Style(s.FontSize(15), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Danger))
								ui.Text(errMsg).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.MaxWidth(560))
								ui.Row().Style(s.Gap(8), s.Wrap(true)).Children(func() {
									ui.PrimaryButton("选择其他目录启动").
										Style(s.Padding(5, 12), s.Radius(7)).
										OnClick(a.pickDirForActiveTab)
									ui.Button("重试启动").
										Style(stRowBtn).
										OnClick(a.restartActiveTerminal)
									ui.Button("关闭此标签").
										Style(stGhostBtn).
										OnClick(func() { a.closeTerminalTab(t.ID) })
								})
							})
							return
						}
						term := t.Term.Get()
						if term == nil {
							return
						}
						el := terminal.View(term).Style(s.Width(s.Fill), s.Grow(1))
						t.viewEl = el
						if a.activeTermID.Peek() == t.ID {
							el.Focus()
						}
					})
				})
			})
		})
	})
}

// Compile-time check that clitools is used for strongly-typed tool IDs.
var _ = clitools.ToolCodex
