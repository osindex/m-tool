package uiapp

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"mcore/internal/clitools"
	"mcore/internal/config"
)

func (a *App) persistSavedTerminals(list []config.SavedTerminal) {
	copied := append([]config.SavedTerminal(nil), list...)
	a.savedTerminals.Set(copied)
	a.cfgMu.Lock()
	a.cfg.SavedTerminals = copied
	_ = config.Save(a.HomeDir, a.cfg)
	a.cfgMu.Unlock()
}

func (a *App) resolveCLIBinary(id clitools.ToolID) string {
	for _, st := range a.cliStatuses.Peek() {
		if st.ID == id && st.BinaryPath != "" {
			if info, err := os.Stat(st.BinaryPath); err == nil && !info.IsDir() {
				return st.BinaryPath
			}
		}
	}
	// Live fallback: re-probe on disk + live Registry PATH in case the tool was just installed.
	home, _ := a.getMeshState()
	st := clitools.DetectOne(id, home, true)
	if st.Installed && st.BinaryPath != "" {
		detected := st
		a.post(func() {
			a.cliStatuses.Update(func(cur []clitools.ToolStatus) []clitools.ToolStatus {
				out := append([]clitools.ToolStatus(nil), cur...)
				updated := false
				for i := range out {
					if out[i].ID == id {
						out[i] = detected
						updated = true
						break
					}
				}
				if !updated {
					out = append(out, detected)
				}
				return out
			})
		})
		return st.BinaryPath
	}
	return ""
}

func quotePowerShellSingle(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func quotePOSIXSingle(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func (a *App) buildCLICommand(id clitools.ToolID, resume bool) string {
	base := clitools.BaseTool(id)
	autoApprove := a.cliAutoApprove.Peek()
	if resume {
		return a.buildCLIInvocation(id, clitools.ResumeArgs(base, autoApprove))
	}
	return a.buildCLIInvocation(id, clitools.LaunchArgs(base, autoApprove))
}

// buildCLIInvocation renders the shell line that runs id's binary with args in an embedded terminal.
// For agy2 the account's environment applies to that one command only, so the tab's shell is unchanged.
func (a *App) buildCLIInvocation(id clitools.ToolID, args []string) string {
	base := clitools.BaseTool(id)
	binPath := a.resolveCLIBinary(base)
	argSuffix := ""
	if len(args) > 0 {
		argSuffix = " " + strings.Join(args, " ")
	}
	userHome, _ := a.getMeshState()
	acctEnv := clitools.AccountEnv(id, a.HomeDir, userHome)
	if binPath == "" {
		// Even if binary resolution misses (e.g. saved terminal restored before PATH detection),
		// ALWAYS wrap extra accounts in their isolated AccountEnv so they never fall back to primary credentials.
		if len(acctEnv) == 0 {
			return string(base) + argSuffix
		}
		if runtime.GOOS == "windows" {
			return powerShellWithEnv(acctEnv, string(base)+argSuffix)
		}
		return formatPOSIXEnvInvocation(acctEnv, string(base), argSuffix)
	}
	binDir := filepath.Dir(binPath)
	if runtime.GOOS == "windows" {
		// Refresh $env:PATH in-place inside even already-open PowerShell tabs and invoke the exact binary,
		// so newly installed tools (agy/claude/codex) work immediately without restarting MCore or the tab.
		dirQ := quotePowerShellSingle(binDir)
		invoke := "& " + quotePowerShellSingle(binPath) + argSuffix
		if len(acctEnv) > 0 {
			invoke = powerShellWithEnv(acctEnv, invoke)
		}
		return fmt.Sprintf("if (($env:PATH -split ';') -notcontains %s) { $env:PATH = %s + ';' + $env:PATH }; %s", dirQ, dirQ, invoke)
	}
	dirQ := quotePOSIXSingle(binDir)
	invoke := formatPOSIXEnvInvocation(acctEnv, binPath, argSuffix)
	return fmt.Sprintf(`case ":$PATH:" in *:%s:*) ;; *) export PATH=%s:"$PATH" ;; esac; %s`, dirQ, dirQ, invoke)
}

// formatPOSIXEnvInvocation builds a POSIX/BSD/GNU-compatible `env` command line where every `-u KEY`
// option strictly precedes all `KEY=VALUE` assignments (BSD/GNU env stops parsing options at the first
// NAME=VALUE argument).
func formatPOSIXEnvInvocation(acctEnv []string, binPath, argSuffix string) string {
	var unsetArgs, setArgs []string
	for _, kv := range acctEnv {
		if k, v, ok := strings.Cut(kv, "="); ok && k != "" {
			if v == "" {
				unsetArgs = append(unsetArgs, "-u", quotePOSIXSingle(k))
			} else {
				setArgs = append(setArgs, k+"="+quotePOSIXSingle(v))
			}
		}
	}
	invoke := quotePOSIXSingle(binPath) + argSuffix
	if len(unsetArgs) == 0 && len(setArgs) == 0 {
		return invoke
	}
	all := make([]string, 0, len(unsetArgs)+len(setArgs))
	all = append(all, unsetArgs...)
	all = append(all, setArgs...)
	return "env " + strings.Join(all, " ") + " " + invoke
}

// powerShellWithEnv wraps invoke so the KEY=VALUE pairs in env are set (or removed when VALUE is "")
// only while it runs, and previous values (or absence) are restored afterwards even if interrupted.
func powerShellWithEnv(env []string, invoke string) string {
	pairs := make([]string, 0, len(env))
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			pairs = append(pairs, quotePowerShellSingle(k)+" = "+quotePowerShellSingle(v))
		}
	}
	return "& { $n = @{ " + strings.Join(pairs, "; ") + " }; $o = @{}; " +
		"foreach ($k in $n.Keys) { $o[$k] = [Environment]::GetEnvironmentVariable($k); " +
		"if ($n[$k] -eq '') { Remove-Item \"Env:$k\" -ErrorAction SilentlyContinue } else { Set-Item \"Env:$k\" $n[$k] } }; " +
		"try { " + invoke + " } finally { foreach ($k in $o.Keys) { " +
		"if ($null -eq $o[$k]) { Remove-Item \"Env:$k\" -ErrorAction SilentlyContinue } else { Set-Item \"Env:$k\" $o[$k] } } } }"
}

// isAICLITool reports whether id is one of the AI CLIs (or an isolated account slot) MCore launches inside a terminal tab.
func isAICLITool(id clitools.ToolID) bool {
	_, _, ok := clitools.ParseAccountID(id)
	return ok
}

func cliToolBadgeLabel(cli string, resume bool) string {
	if base, slot, ok := clitools.ParseAccountID(clitools.ToolID(cli)); ok {
		label := string(clitools.FormatAccountID(base, slot))
		if resume {
			return label + " 续聊"
		}
		return label
	}
	switch strings.ToLower(strings.TrimSpace(cli)) {
	default:
		return "纯终端"
	}
}

func defaultMemoryName(dir, cli string) string {
	base := strings.TrimSpace(filepath.Base(strings.TrimSpace(dir)))
	if base == "" || base == "." || base == string(filepath.Separator) {
		base = "终端"
	}
	if cli = strings.TrimSpace(cli); cli != "" {
		return base + " · " + cli
	}
	return base
}

func (a *App) isTabRemembered(tab *TerminalTab) bool {
	if tab == nil {
		return false
	}
	memID := strings.TrimSpace(tab.MemoryID.Get())
	if memID == "" {
		return false
	}
	for _, rec := range a.savedTerminals.Get() {
		if rec.ID == memID {
			return true
		}
	}
	return false
}

// RememberTerminalTab pins (or updates) tab into the persisted remembered-terminals list.
func (a *App) RememberTerminalTab(tab *TerminalTab, customName, overrideCLI string) (config.SavedTerminal, bool) {
	dir := a.activeWorkspaceDir()
	useProxy := a.termUseProxy.Peek()
	cli := strings.TrimSpace(overrideCLI)
	memID := ""
	if tab != nil {
		if d := strings.TrimSpace(tab.Dir.Peek()); d != "" {
			dir = d
		}
		useProxy = tab.UseProxy.Peek()
		if cli == "" {
			cli = strings.TrimSpace(tab.CLITool.Peek())
		}
		memID = strings.TrimSpace(tab.MemoryID.Peek())
	}
	if dir == "" {
		a.toast("请先选择工作区目录或打开一个终端")
		return config.SavedTerminal{}, false
	}
	name := strings.TrimSpace(customName)
	if name == "" {
		if tab != nil && strings.TrimSpace(tab.Title.Peek()) != "" {
			name = strings.TrimSpace(tab.Title.Peek())
			if cli != "" && !strings.Contains(strings.ToLower(name), strings.ToLower(cli)) {
				name = name + " · " + cli
			}
		} else {
			name = defaultMemoryName(dir, cli)
		}
	}

	list := append([]config.SavedTerminal(nil), a.savedTerminals.Peek()...)
	now := time.Now().Format("01-02 15:04")

	// Update existing linked record or same dir+cli entry in place.
	idx := -1
	if memID != "" {
		for i, r := range list {
			if r.ID == memID {
				idx = i
				break
			}
		}
	}
	if idx < 0 {
		for i, r := range list {
			if strings.EqualFold(filepath.Clean(r.Dir), filepath.Clean(dir)) &&
				strings.EqualFold(strings.TrimSpace(r.CLITool), cli) {
				idx = i
				memID = r.ID
				break
			}
		}
	}

	if memID == "" {
		memID = fmt.Sprintf("mem-%d", time.Now().UnixNano())
	}
	rec := config.SavedTerminal{
		ID:       memID,
		Name:     name,
		Dir:      dir,
		UseProxy: useProxy,
		CLITool:  cli,
		Resume:   cli != "",
		SavedAt:  now,
	}
	if idx >= 0 {
		list[idx] = rec
	} else {
		list = append([]config.SavedTerminal{rec}, list...)
	}

	if tab != nil {
		tab.MemoryID.Set(rec.ID)
		if cli != "" {
			tab.CLITool.Set(cli)
		}
		if strings.TrimSpace(customName) != "" {
			tab.Title.Set(name)
		}
		a.syncTerminalShadow()
	}
	a.persistSavedTerminals(list)
	a.termMemoryNote.Set("")
	a.toast("已标记记忆终端: " + rec.Name)
	return rec, true
}

// ToggleRememberTerminalTab pins an unpinned terminal tab or unpins a remembered one.
func (a *App) ToggleRememberTerminalTab(tab *TerminalTab) {
	if tab == nil {
		return
	}
	if memID := strings.TrimSpace(tab.MemoryID.Peek()); memID != "" {
		a.DeleteSavedTerminal(memID)
		return
	}
	a.RememberTerminalTab(tab, "", "")
}

// syncRememberedTab keeps a linked SavedTerminal entry aligned when its tab updates dir/proxy/CLI.
func (a *App) syncRememberedTab(tab *TerminalTab) {
	if tab == nil {
		return
	}
	memID := strings.TrimSpace(tab.MemoryID.Peek())
	if memID == "" {
		return
	}
	list := append([]config.SavedTerminal(nil), a.savedTerminals.Peek()...)
	changed := false
	for i := range list {
		if list[i].ID == memID {
			if d := strings.TrimSpace(tab.Dir.Peek()); d != "" {
				list[i].Dir = d
			}
			list[i].UseProxy = tab.UseProxy.Peek()
			if c := strings.TrimSpace(tab.CLITool.Peek()); c != "" {
				list[i].CLITool = c
				list[i].Resume = true
			}
			list[i].SavedAt = time.Now().Format("01-02 15:04")
			changed = true
			break
		}
	}
	if changed {
		a.persistSavedTerminals(list)
	}
}

// RenameSavedTerminal renames a remembered terminal, persists it, and syncs any open tab linked to it.
func (a *App) RenameSavedTerminal(id, newName string) {
	id = strings.TrimSpace(id)
	newName = strings.TrimSpace(newName)
	a.editingMemID.Set("")
	a.editingMemName.Set("")
	if id == "" || newName == "" {
		return
	}
	list := append([]config.SavedTerminal(nil), a.savedTerminals.Peek()...)
	changed := false
	for i := range list {
		if list[i].ID == id {
			list[i].Name = newName
			changed = true
			break
		}
	}
	if !changed {
		return
	}
	for _, tab := range a.termTabs.Peek() {
		if tab != nil && tab.MemoryID.Peek() == id {
			tab.Title.Set(newName)
		}
	}
	a.syncTerminalShadow()
	a.persistSavedTerminals(list)
	a.toast("已重命名记忆终端: " + newName)
}

// MoveSavedTerminal moves a remembered terminal left (delta=-1) or right (delta=+1) and persists the new order.
func (a *App) MoveSavedTerminal(id string, delta int) {
	id = strings.TrimSpace(id)
	if id == "" || delta == 0 {
		return
	}
	list := append([]config.SavedTerminal(nil), a.savedTerminals.Peek()...)
	idx := -1
	for i, r := range list {
		if r.ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return
	}
	target := idx + delta
	if target < 0 || target >= len(list) {
		return
	}
	list[idx], list[target] = list[target], list[idx]
	a.persistSavedTerminals(list)
}

// DeleteSavedTerminal removes a remembered terminal by ID and unlinks any live tab pointing to it.
func (a *App) DeleteSavedTerminal(id string) {
	id = strings.TrimSpace(id)
	if id == "" {
		return
	}
	cur := a.savedTerminals.Peek()
	next := make([]config.SavedTerminal, 0, len(cur))
	removedName := ""
	for _, r := range cur {
		if r.ID == id {
			removedName = r.Name
			continue
		}
		next = append(next, r)
	}
	for _, tab := range a.termTabs.Peek() {
		if tab != nil && tab.MemoryID.Peek() == id {
			tab.MemoryID.Set("")
		}
	}
	a.persistSavedTerminals(next)
	if removedName != "" {
		a.toast("已取消记忆终端: " + removedName)
	}
}

// validateTerminalDir verifies that dir (when non-empty) exists and is a readable directory,
// returning a clear user-facing Chinese error instead of raw OS/ConPTY errors.
func validateTerminalDir(dir string) error {
	clean := strings.TrimSpace(dir)
	if clean == "" {
		return nil
	}
	info, err := os.Stat(clean)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("工作目录不存在或已被删除：%s（可能已被移动或移除，请重新创建文件夹、切换工作区，或删除失效的记忆终端）", clean)
		}
		return fmt.Errorf("无法访问工作目录 %s：%v", clean, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("工作路径不是有效文件夹：%s（请重新选择目录或删除该记忆终端）", clean)
	}
	return nil
}

// formatFriendlyPTYError translates opaque OS/ConPTY startup failures (such as Windows
// "The directory name is invalid.") into actionable Chinese guidance.
func formatFriendlyPTYError(dir string, err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	low := strings.ToLower(msg)
	if strings.Contains(low, "the directory name is invalid") ||
		strings.Contains(low, "cannot find the path specified") ||
		strings.Contains(low, "no such file or directory") ||
		strings.Contains(low, "not a directory") {
		if strings.TrimSpace(dir) != "" {
			return fmt.Sprintf("工作目录不存在或已失效：%s（可能已被删除、移动或所在磁盘未挂载，请重新创建目录、切换其他工作区，或删除该记忆终端）", dir)
		}
		return "工作目录不存在或已失效（可能已被删除或移动），请切换其他有效目录后重试。"
	}
	return msg
}

// OpenSavedTerminal reopens a remembered terminal tab (or focuses it if already open)
// and automatically runs the resume command for agy / claude / codex when resume is true.
func (a *App) OpenSavedTerminal(rec config.SavedTerminal, resume bool) *TerminalTab {
	a.activeNav.Set(NavTerminal)

	// If already open, switch straight to it instead of spawning a duplicate.
	for _, existing := range a.termTabs.Peek() {
		if existing != nil && existing.MemoryID.Peek() == rec.ID && existing.Term.Peek() != nil {
			a.activeTermID.Set(existing.ID)
			if existing.viewEl.Valid() {
				existing.viewEl.Focus()
			}
			a.toast("已切换到已打开的记忆终端: " + rec.Name)
			return existing
		}
	}

	if err := validateTerminalDir(rec.Dir); err != nil {
		a.termMemRevision.Update(func(v int) int { return v + 1 })
		a.toast(fmt.Sprintf("记忆终端「%s」无法打开：%v", rec.Name, err))
		return nil
	}

	tab := a.createTerminalTabWithOpts(rec.Dir, rec.UseProxy, rec.Name, rec.CLITool, rec.ID)
	if tab == nil {
		return nil
	}
	if errMsg := tab.Err.Peek(); errMsg != "" {
		a.toast(fmt.Sprintf("记忆终端「%s」打开失败：%s", rec.Name, errMsg))
		return tab
	}

	cliID := clitools.ToolID(strings.TrimSpace(rec.CLITool))
	if isAICLITool(cliID) {
		cmd := a.buildCLICommand(cliID, resume)
		go func(target *TerminalTab, launchCmd string) {
			// Give the freshly spawned shell a brief moment to initialize before sending the resume command.
			time.Sleep(900 * time.Millisecond)
			a.post(func() {
				if t := target.Term.Peek(); t != nil {
					t.Send([]byte(launchCmd + "\r"))
					if a.activeTermID.Peek() == target.ID && target.viewEl.Valid() {
						target.viewEl.Focus()
					}
				}
			})
		}(tab, cmd)
		if resume {
			a.toast("已打开记忆终端并自动续聊 " + string(cliID) + ": " + rec.Name)
		} else {
			a.toast("已打开记忆终端并新建 " + string(cliID) + " 会话: " + rec.Name)
		}
		return tab
	}

	a.toast("已打开记忆终端: " + rec.Name)
	return tab
}

// RestoreAllSavedTerminals opens every saved terminal that is not already running.
func (a *App) RestoreAllSavedTerminals() {
	list := a.savedTerminals.Peek()
	if len(list) == 0 {
		a.toast("暂无已保存的记忆终端")
		return
	}
	opened := 0
	var missingNames []string
	for _, rec := range list {
		already := false
		for _, existing := range a.termTabs.Peek() {
			if existing != nil && existing.MemoryID.Peek() == rec.ID && existing.Term.Peek() != nil {
				already = true
				break
			}
		}
		if already {
			continue
		}
		if err := validateTerminalDir(rec.Dir); err != nil {
			missingNames = append(missingNames, rec.Name)
			continue
		}
		if tab := a.OpenSavedTerminal(rec, rec.Resume || rec.CLITool != ""); tab != nil && tab.Term.Peek() != nil {
			opened++
		}
	}
	if len(missingNames) > 0 {
		a.termMemRevision.Update(func(v int) int { return v + 1 })
	}
	switch {
	case len(missingNames) > 0 && opened > 0:
		a.toast(fmt.Sprintf("已恢复 %d 个记忆终端；另有 %d 个因目录已删除跳过：%s（可在记忆列表中点击 × 清理）", opened, len(missingNames), strings.Join(missingNames, "、")))
	case len(missingNames) > 0 && opened == 0:
		a.toast(fmt.Sprintf("记忆终端目录已被删除，无法恢复：%s（请重建目录或在记忆列表中点击 × 清理）", strings.Join(missingNames, "、")))
	case opened == 0:
		a.toast("所有记忆终端均已处于打开状态")
	default:
		a.toast(fmt.Sprintf("已一键恢复 %d 个记忆终端", opened))
	}
}

func (a *App) terminalMemoryDrawer() {
	ui.Show(a.showTermMemory, func() {
		ui.Column().Style(
			s.Width(s.Fill),
			s.Padding(10, 16),
			s.Gap(8),
			s.Background(s.Palette.Surface),
			s.BorderWidth(0, 0, 1, 0),
			s.BorderColor(s.Palette.Border),
		).Children(func() {
			// Header row
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(8)).Children(func() {
				ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
					ui.Text("★ 记忆终端").Style(s.FontSize(13), s.FontWeight(s.Semibold))
					ui.Text("标记保存目录、代理模式与 AI 工具，重启后一键回到原对话框").Style(stMuted)
				})
				ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
					ui.Show(func() bool { return len(a.savedTerminals.Get()) > 0 }, func() {
						ui.PrimaryButton("▶ 一键全部恢复").
							Tooltip("打开所有已记忆的终端，并自动恢复各自目录与 AI 续聊会话").
							Style(s.Padding(4, 10), s.Radius(6), s.FontSize(11)).
							OnClick(a.RestoreAllSavedTerminals)
					})
					ui.Button("收起").
						Style(stGhostBtn).
						OnClick(func() { a.showTermMemory.Set(false) })
				})
			})

			// Quick save bar: remark name + resume CLI selector + save active terminal
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6), s.Wrap(true)).Children(func() {
				ui.TextInput(a.termMemoryNote).
					Placeholder("输入记忆备注名（留空自动用目录名）").
					Label("记忆终端备注").
					Style(s.Width(220))

				ui.Row().Style(s.Align(s.Center), s.Gap(4), s.Wrap(true)).Children(func() {
					ui.Text("恢复后自动:").Style(stMuted)
					for _, opt := range []struct {
						ID    string
						Label string
					}{
						{"", "自动/纯终端"},
						{string(clitools.ToolAgy), "agy 续聊"},
						{string(clitools.ToolClaude), "claude 续聊"},
						{string(clitools.ToolCodex), "codex 续聊"},
					} {
						o := opt
						ui.Button(o.Label).
							Style(
								stPillBtn,
								s.When(func() bool { return a.termMemoryCLI.Get() == o.ID },
									s.Background(s.Palette.Accent),
									s.BorderColor(s.Palette.Accent),
									s.TextColor(s.Palette.AccentText),
									s.FontWeight(s.Semibold),
								),
							).
							OnClick(func() { a.termMemoryCLI.Set(o.ID) })
					}
				})

				ui.PrimaryButton("★ 标记记住当前终端").
					Tooltip("保存当前激活终端的目录、直连/代理模式及 AI 对话工具到记忆框").
					Style(s.Padding(4, 12), s.Radius(6), s.FontSize(11)).
					OnClick(func() {
						a.RememberTerminalTab(a.peekActiveTerminalTab(), a.termMemoryNote.Peek(), a.termMemoryCLI.Peek())
					})
			})

			// Saved terminals selector list
			ui.DynamicOn(func() string {
				var b strings.Builder
				fmt.Fprintf(&b, "rev:%d|", a.termMemRevision.Get())
				for _, r := range a.savedTerminals.Get() {
					fmt.Fprintf(&b, "%s|%s|%s|%v|%s|%v;", r.ID, r.Name, r.Dir, r.UseProxy, r.CLITool, r.Resume)
				}
				b.WriteString("#edit:" + a.editingMemID.Get())
				return b.String()
			}, func(_ string) {
				list := a.savedTerminals.Peek()
				if len(list) == 0 {
					ui.Text("还没有已记忆的终端：点上方「★ 标记记住当前终端」或点击任意标签页上的 ☆ 即可保存").Style(stMuted)
					return
				}
				editingID := a.editingMemID.Peek()
				ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Wrap(true)).Children(func() {
					for i, item := range list {
						idx := i
						rec := item
						dirMissing := validateTerminalDir(rec.Dir) != nil
						rowBorder := s.Palette.Border
						if dirMissing {
							rowBorder = s.Palette.Danger
						}
						ui.Row().Style(
							stToolRow,
							s.Padding(6, 10),
							s.Align(s.Center),
							s.Gap(8),
							s.BorderColor(rowBorder),
						).Children(func() {
							ui.Column().Style(s.Gap(2)).Children(func() {
								if editingID == rec.ID {
									ui.Row().Style(s.Align(s.Center), s.Gap(4)).Children(func() {
										ui.TextInput(a.editingMemName).
											Placeholder("记忆终端名称").
											OnSubmit(func() { a.RenameSavedTerminal(rec.ID, a.editingMemName.Peek()) }).
											Label("重命名记忆终端").
											Style(s.Width(160))
										ui.PrimaryButton("保存").
											Style(s.Padding(2, 8), s.Radius(5), s.FontSize(11)).
											OnClick(func() { a.RenameSavedTerminal(rec.ID, a.editingMemName.Peek()) })
										ui.Button("取消").
											Style(stGhostBtn).
											OnClick(func() {
												a.editingMemID.Set("")
												a.editingMemName.Set("")
											})
									})
								} else {
									ui.Row().Style(s.Align(s.Center), s.Gap(5), s.Wrap(true)).Children(func() {
										ui.Text("★ "+rec.Name).Style(s.FontSize(12), s.FontWeight(s.Semibold))
										ui.Badge(cliToolBadgeLabel(rec.CLITool, rec.Resume || rec.CLITool != "")).Style(stBadgeAccent)
										if rec.UseProxy {
											ui.Badge("代理").Style(stBadgeSuccess)
										} else {
											ui.Badge("直连")
										}
										if dirMissing {
											ui.Badge("目录已删除").Style(stBadgeDanger)
										}
									})
								}
								if dirMissing {
									ui.Text(rec.Dir+"（原目录不存在或已被移动，可点击 × 删除此记忆）").Style(s.FontSize(11), s.TextColor(s.Palette.Danger))
								} else {
									ui.Text(rec.Dir).Style(stMuted, s.NoWrap(true))
								}
							})

							ui.Row().Style(s.Align(s.Center), s.Gap(4)).Children(func() {
								if len(list) > 1 {
									ui.Button("←").
										Tooltip("前移一位").
										Disabled(idx == 0).
										Style(stRowBtn, s.Padding(2, 6)).
										OnClick(func() { a.MoveSavedTerminal(rec.ID, -1) })
									ui.Button("→").
										Tooltip("后移一位").
										Disabled(idx == len(list)-1).
										Style(stRowBtn, s.Padding(2, 6)).
										OnClick(func() { a.MoveSavedTerminal(rec.ID, 1) })
								}

								ui.Button("✎").
									Tooltip("快速重命名此记忆终端").
									Style(stRowBtn, s.Padding(2, 6)).
									OnClick(func() {
										a.editingMemName.Set(rec.Name)
										a.editingMemID.Set(rec.ID)
									})

								openLabel := "▶ 打开"
								if rec.CLITool != "" {
									openLabel = "▶ 打开并续聊"
								}
								ui.PrimaryButton(openLabel).
									Tooltip("打开此记忆终端；若绑定了 agy / claude / codex 将自动续接上次对话").
									Style(s.Padding(3, 9), s.Radius(6), s.FontSize(11)).
									OnClick(func() { a.OpenSavedTerminal(rec, true) })

								if rec.CLITool != "" {
									ui.Button("新对话").
										Tooltip("以全新的 " + rec.CLITool + " 对话启动（不续聊）").
										Style(stRowBtn).
										OnClick(func() { a.OpenSavedTerminal(rec, false) })
								}

								ui.Button("×").
									Tooltip("从记忆框中删除此终端").
									Style(stGhostBtn).
									OnClick(func() { a.DeleteSavedTerminal(rec.ID) })
							})
						})
					}
				})
			})
		})
	})
}
