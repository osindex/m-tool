package uiapp

import (
	"context"
	"fmt"
	"strings"
	"time"

	"mcore/internal/climesh"
	"mcore/internal/clitools"
	"mcore/internal/memory"
)

func (a *App) refreshExtraAccountsState() {
	extras := clitools.ListAllExtraAccounts(a.HomeDir)
	a.cliExtraAccounts.Set(extras)
	a.agy2Ready.Set(clitools.Agy2Initialized(a.HomeDir) || len(clitools.ListAccounts(a.HomeDir, clitools.ToolAgy)) > 1)
}

// AddExtraAccount allocates the next unused isolated account slot for base (e.g. agy2, agy3, claude2, codex2)
// and launches its interactive sign-in flow in the embedded terminal.
func (a *App) AddExtraAccount(base clitools.ToolID) {
	base = clitools.BaseTool(base)
	if !clitools.IsMultiAccountBase(base) {
		a.toast("该工具暂不支持多账号隔离")
		return
	}
	if a.resolveCLIBinary(base) == "" {
		a.toast(fmt.Sprintf("未检测到 %s 可执行文件，请先安装后再新增隔离账号", base))
		return
	}
	nextID, err := clitools.NextAccountSlot(a.HomeDir, base)
	if err != nil {
		a.toast(err.Error())
		return
	}
	a.LoginExtraAccount(nextID)
}

// LoginExtraAccount initializes (if needed) an isolated extra account profile (agy2..N / claude2..N / codex2..N),
// mirrors active CLI Mesh MCP & Memory Hooks into it, and starts interactive sign-in in the terminal.
func (a *App) LoginExtraAccount(id clitools.ToolID) {
	base, slot, ok := clitools.ParseAccountID(id)
	if !ok || slot < 2 {
		a.toast("无效的隔离账号标识: " + string(id))
		return
	}
	canonID := clitools.FormatAccountID(base, slot)
	if a.resolveCLIBinary(base) == "" {
		a.toast(fmt.Sprintf("未检测到 %s 可执行文件，请先安装 %s 再启用 %s", base, base, canonID))
		return
	}
	userHome, _ := a.getMeshState()
	profile, err := clitools.InitAccountProfile(a.HomeDir, userHome, canonID)
	if err != nil {
		msg := fmt.Sprintf("创建 %s 隔离账号目录失败: %v", canonID, err)
		a.toast(msg)
		a.appendCLILog(msg)
		return
	}

	reg := climesh.DetectRegistration(userHome)
	needMCP := (base == clitools.ToolAgy && reg.AgyMCP) ||
		(base == clitools.ToolClaude && reg.ClaudeMCP) ||
		(base == clitools.ToolCodex && reg.CodexMCP)
	if needMCP {
		if rerr := climesh.RegisterAccountProfile(a.HomeDir, "", canonID); rerr != nil {
			a.appendCLILog(fmt.Sprintf("为 %s 注册 CLI 互调失败: %v", canonID, rerr))
		}
	}
	hooks := memory.DetectMemoryHooks(userHome)
	if hooks.Claude && hooks.Codex && hooks.Agy {
		if _, herr := memory.SyncMemoryHooksWithProfiles(userHome, a.HomeDir); herr != nil {
			a.appendCLILog(fmt.Sprintf("为 %s 同步记忆规则失败: %v", canonID, herr))
		}
	}

	a.refreshExtraAccountsState()
	a.appendCLILog(fmt.Sprintf("%s 独立隔离目录: %s", canonID, profile))

	a.activeNav.Set(NavTerminal)
	// Always open a fresh terminal tab for interactive account login so we never send `login\r`
	// into an existing tab that may already be running an active AI CLI session.
	tab := a.CreateTerminalTab(a.activeWorkspaceDir())
	if tab == nil {
		return
	}
	tab.Title.Set(string(canonID) + " 登录")
	t := tab.Term.Peek()
	if t == nil {
		return
	}
	loginArgs := clitools.AccountLoginArgs(base)
	t.Send([]byte(a.buildCLIInvocation(canonID, loginArgs) + "\r"))
	a.focusActiveTerminal()
	a.toast(fmt.Sprintf("已在新终端标签启动 %s 登录流程，请用另一个账号完成授权，然后回到设置页点「检测账号」确认隔离生效", canonID))
}

// RemoveExtraAccount evicts warm workers/cached sessions and removes an isolated extra account directory.
func (a *App) RemoveExtraAccount(id clitools.ToolID) {
	if !clitools.IsExtraAccount(id) {
		a.toast("不能移除主账号")
		return
	}
	_, mgr := a.getMeshState()
	if mgr != nil {
		mgr.EvictAccountRuntime(id)
	}
	if err := clitools.RemoveAccountProfile(a.HomeDir, id); err != nil {
		a.toast(fmt.Sprintf("移除 %s 失败: %v", id, err))
		return
	}
	if a.meshTargetAgent.Peek() == string(id) {
		a.meshTargetAgent.Set(string(clitools.BaseTool(id)))
	}
	a.refreshExtraAccountsState()
	a.refreshCLIMeshTasksOnly()
	a.appendCLILog(fmt.Sprintf("已移除隔离账号 %s（主账号配置不受影响）", id))
	a.toast(fmt.Sprintf("已移除隔离账号 %s", id))
}

// LoginAgy2 sets up the second Antigravity account's isolated profile on first use and starts its
// sign-in in the active terminal tab. Kept for backward compatibility.
func (a *App) LoginAgy2() {
	a.LoginExtraAccount(clitools.ToolAgy2)
}

// CheckAgyAccounts probes all Antigravity accounts (backward-compatible wrapper around CheckToolAccounts).
func (a *App) CheckAgyAccounts() {
	a.CheckToolAccounts(clitools.ToolAgy)
}

// CheckToolAccounts probes the sign-in status of the primary account and every initialized extra
// account for base (agy / claude / codex), confirming they are signed in and distinct.
func (a *App) CheckToolAccounts(base clitools.ToolID) {
	base = clitools.BaseTool(base)
	if !clitools.IsMultiAccountBase(base) {
		return
	}
	if a.agyChecking.Peek() || a.cliAccountChecking.Peek() != "" {
		a.toast("正在检测账号，请稍候…")
		return
	}
	accounts := clitools.ListAccounts(a.HomeDir, base)
	if len(accounts) <= 1 {
		a.toast(fmt.Sprintf("请先为 %s 新增并登录至少一个隔离账号", base))
		return
	}
	a.agyChecking.Set(true)
	a.cliAccountChecking.Set(string(base))
	userHome, mgr := a.getMeshState()
	var proxyEnv []string
	if a.proxyMgr != nil {
		proxyEnv = a.proxyMgr.EnvVars()
	}
	go func() {
		results := make([]accountProbeResult, len(accounts))
		for i, id := range accounts {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			login, err := clitools.AccountLoginStatus(ctx, id, a.HomeDir, userHome, proxyEnv)
			cancel()
			results[i] = accountProbeResult{ID: id, Login: login, Err: err}
			if mgr != nil && err == nil && login.SignedIn {
				mgr.MarkAccountSignedIn(id)
			}
		}
		var msg string
		var ok bool
		if base == clitools.ToolAgy && len(results) == 2 && results[0].ID == clitools.ToolAgy && results[1].ID == clitools.ToolAgy2 {
			msg, ok = summarizeAgyLogins(results[0].Login, results[0].Err, results[1].Login, results[1].Err)
		} else {
			msg, ok = summarizeMultiAccountLogins(base, results)
		}
		a.post(func() {
			a.agyChecking.Set(false)
			a.cliAccountChecking.Set("")
			if ok {
				a.appendCLILog("✓ " + msg)
			} else {
				a.appendCLILog("⚠ " + msg)
			}
			a.toast(msg)
			a.refreshCLIMeshTasksOnly()
		})
	}()
}

// ClearToolAccountCooldowns resets quota cooldown records for base and hands routing back to primary.
func (a *App) ClearToolAccountCooldowns(base clitools.ToolID) {
	_, mgr := a.getMeshState()
	if mgr == nil {
		return
	}
	mgr.ClearToolCooldowns(base)
	a.refreshCLIMeshTasksOnly()
	a.toast(fmt.Sprintf("已清除 %s 的账号冷却状态", base))
}

type accountProbeResult struct {
	ID    clitools.ToolID
	Login clitools.AccountLogin
	Err   error
}

// summarizeMultiAccountLogins summarizes N >= 2 probed accounts for any CLI tool, verifying all are
// signed in and no two accounts share the same identity.
func summarizeMultiAccountLogins(base clitools.ToolID, results []accountProbeResult) (msg string, ok bool) {
	if len(results) == 0 {
		return fmt.Sprintf("未找到 %s 账号配置", base), false
	}
	for _, r := range results {
		if r.Err != nil {
			return r.Err.Error() + "（请确认网络/代理已开启后重试）", false
		}
	}
	for _, r := range results[1:] {
		if !r.Login.SignedIn {
			return fmt.Sprintf("%s 尚未登录：点「登录」在终端里完成登录", r.ID), false
		}
	}
	if !results[0].Login.SignedIn {
		return fmt.Sprintf("主账号 %s 当前未登录：请在终端重新登录。如果是登录隔离账号之后才掉线，说明该 CLI 底层共用了系统凭据库，无法同时保持多号登录", results[0].ID), false
	}
	seen := map[string]clitools.ToolID{}
	var labels []string
	for _, r := range results {
		acct := strings.TrimSpace(r.Login.Account)
		if acct != "" {
			key := strings.ToLower(acct)
			if prev, dup := seen[key]; dup {
				return fmt.Sprintf("%s 与 %s 登录的是同一个账号（%s），额度不会增加：请重新登录 %s 换成另一个账号", prev, r.ID, acct, r.ID), false
			}
			seen[key] = r.ID
		}
		labels = append(labels, fmt.Sprintf("%s（%s）", r.ID, agyAccountLabel(r.Login)))
	}
	return fmt.Sprintf("%s 已分别登录（共 %d 个独立账号），额度用尽时会自动切换", strings.Join(labels, " / "), len(results)), true
}

// summarizeAgyLogins turns the two sign-in probes into a user-facing verdict; ok is true only when
// both accounts are signed in and are not the same account.
func summarizeAgyLogins(first clitools.AgyLogin, firstErr error, second clitools.AgyLogin, secondErr error) (msg string, ok bool) {
	switch {
	case firstErr != nil:
		return firstErr.Error() + "（请确认网络/代理已开启后重试）", false
	case secondErr != nil:
		return secondErr.Error() + "（请确认网络/代理已开启后重试）", false
	case !second.SignedIn:
		return "agy2 尚未登录：点「登录 agy2」在终端里完成登录", false
	case !first.SignedIn:
		return "主账号 agy 当前未登录：请在终端运行 agy login 重新登录。如果是登录 agy2 之后才掉线，说明两个账号共用了系统凭据，无法同时保持登录", false
	case first.Account != "" && strings.EqualFold(first.Account, second.Account):
		return fmt.Sprintf("agy 与 agy2 登录的是同一个账号（%s），额度不会增加：请点「登录 agy2」换成另一个账号", first.Account), false
	}
	return fmt.Sprintf("agy（%s）与 agy2（%s）已分别登录，额度用尽时会自动切换", agyAccountLabel(first), agyAccountLabel(second)), true
}

func agyAccountLabel(login clitools.AccountLogin) string {
	if login.Account != "" {
		return login.Account
	}
	return "已登录"
}
