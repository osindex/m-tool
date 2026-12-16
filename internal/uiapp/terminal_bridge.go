package uiapp

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/plugins/terminal"

	"mcore/internal/climesh"
)

const (
	termPingPongCooldown = 30 * time.Second
	termBurstCooldown    = 3 * time.Second
)

type termShadowEntry struct {
	ID        string
	Token     string // 256-bit random per-tab caller identity token (rotated on restart)
	Title     string
	Dir       string
	CLITool   string // display metadata only; never grants write/read permissions
	ShareMode string // "" (private) | "read" | "allow"
	GrantCLI  string // AI CLI present when user granted "allow" (if non-empty, exiting to a raw shell revokes write!)
	Term      *terminal.Terminal
	sendSem   chan struct{} // cap 1: context-cancellable per-tab send serialization
}

func newTerminalToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("tok-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

// syncTerminalShadow mirrors UI-thread terminal tab metadata & goroutine-safe *terminal.Terminal
// pointers into a mutex-protected shadow table so CoordinatorDaemon HTTP handlers NEVER touch ui.Signal.
// Never invokes heavy t.Text() on the UI thread; live previews are refreshed asynchronously off-UI.
func (a *App) syncTerminalShadow() {
	tabs := a.termTabs.Peek()
	activeID := a.activeTermID.Peek()
	globalEnabled := a.meshLiveTermEnabledFlag.Load()

	a.termBridgeMu.Lock()
	if a.termShadows == nil {
		a.termShadows = make(map[string]*termShadowEntry, len(tabs))
	}
	seen := make(map[string]struct{}, len(tabs))
	order := make([]string, 0, len(tabs))
	fastUI := make([]climesh.LiveTerminalInfo, 0, len(tabs))
	validTargets := make(map[string]bool, len(tabs))

	for _, tab := range tabs {
		if tab == nil || tab.ID == "" {
			continue
		}
		seen[tab.ID] = struct{}{}
		order = append(order, tab.ID)
		ent, ok := a.termShadows[tab.ID]
		if !ok || ent == nil {
			ent = &termShadowEntry{
				ID:      tab.ID,
				sendSem: make(chan struct{}, 1),
			}
			a.termShadows[tab.ID] = ent
		}
		prevShare := ent.ShareMode
		prevTerm := ent.Term
		ent.Token = tab.Token
		ent.Title = tab.Title.Peek()
		ent.Dir = tab.Dir.Peek()
		ent.CLITool = tab.CLITool.Peek()
		if tab.MeshShare != nil {
			ent.ShareMode = tab.MeshShare.Peek()
		} else {
			ent.ShareMode = climesh.TermSharePrivate
		}
		ent.Term = tab.Term.Peek()

		// Capture which AI CLI was active at the moment the user granted "allow" so exiting back to a raw shell auto-revokes write.
		if ent.ShareMode != climesh.TermShareAllow || ent.Term != prevTerm {
			ent.GrantCLI = ""
		} else if prevShare != climesh.TermShareAllow {
			liveTitle := ""
			if ent.Term != nil {
				liveTitle = ent.Term.Title()
			}
			ent.GrantCLI = climesh.DetectCLIHintFromTerminal(ent.CLITool, ent.Title, liveTitle, "")
		}

		alive := isTerminalAlive(ent.Term)
		readable := globalEnabled && alive && (ent.ShareMode == climesh.TermShareRead || ent.ShareMode == climesh.TermShareAllow)
		writable := globalEnabled && alive && ent.ShareMode == climesh.TermShareAllow
		if alive {
			validTargets[ent.ID] = true
		}
		fastUI = append(fastUI, climesh.LiveTerminalInfo{
			ID:        ent.ID,
			Title:     ent.Title,
			Dir:       ent.Dir,
			CLITool:   climesh.DetectCLIHintFromTerminal(ent.CLITool, ent.Title, "", ""),
			ShareMode: ent.ShareMode,
			Active:    ent.ID == activeID,
			Alive:     alive,
			Readable:  readable,
			Writable:  writable,
		})
	}
	for id := range a.termShadows {
		if _, ok := seen[id]; !ok {
			delete(a.termShadows, id)
		}
	}
	a.termShadowOrder = order
	a.termShadowActiveID = activeID
	a.termBridgeMu.Unlock()

	if a.meshLiveTargetID != nil {
		if curTarget := strings.TrimSpace(a.meshLiveTargetID.Peek()); curTarget != "" && !validTargets[curTarget] {
			a.meshLiveTargetID.Set("")
		}
	}
	if a.meshLiveTabs != nil {
		a.meshLiveTabs.Set(fastUI)
	}
}

func isTerminalAlive(t *terminal.Terminal) bool {
	if t == nil {
		return false
	}
	select {
	case <-t.Done():
		return false
	default:
		return true
	}
}

func previewOneLine(tail string) string {
	lines := strings.Split(strings.ReplaceAll(tail, "\r\n", "\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		s := strings.TrimSpace(lines[i])
		if s != "" {
			if r := []rune(s); len(r) > 72 {
				return string(r[:72]) + "…"
			}
			return s
		}
	}
	return ""
}

type resolvedCaller struct {
	ID            string
	EffectiveRoot string
	IsUI          bool
}

// resolveCallerLocked authenticates caller via daemon-issued 256-bit MCORE_TERMINAL_TOKEN and binds
// the workspace root directly to the authenticated caller terminal's own directory (preventing header spoofing).
func (a *App) resolveCallerLocked(caller climesh.TermCallerContext) (resolvedCaller, error) {
	if caller.IsInternalUI {
		return resolvedCaller{ID: "mcore-ui", IsUI: true}, nil
	}
	tok := strings.TrimSpace(caller.TerminalToken)
	if tok == "" {
		return resolvedCaller{}, fmt.Errorf("缺少 MCore 终端身份令牌（%s），仅允许在 MCore 内置终端运行的 CLI 访问在线终端桥接", climesh.EnvTerminalToken)
	}
	var matched *termShadowEntry
	for _, ent := range a.termShadows {
		if ent == nil || ent.Token == "" {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(tok), []byte(ent.Token)) == 1 {
			matched = ent
			break
		}
	}
	if matched == nil || !isTerminalAlive(matched.Term) {
		return resolvedCaller{}, fmt.Errorf("无效或已过期的 MCore 终端身份令牌（终端重启后请重启其中的 CLI）")
	}

	// Bind workspace boundary strictly to the authenticated caller terminal's directory.
	// If the MCP process also reported a deeper subdirectory inside callerDir, tighten to it;
	// never allow an HTTP header to widen the boundary outside callerDir.
	callerDir := strings.TrimSpace(matched.Dir)
	if matched.Term != nil {
		if liveDir := strings.TrimSpace(matched.Term.Dir()); liveDir != "" {
			callerDir = liveDir
		}
	}
	effectiveRoot := callerDir
	if reqRoot := strings.TrimSpace(caller.SessionRoot); reqRoot != "" && callerDir != "" {
		if climesh.IsPathWithinRoot(reqRoot, callerDir) {
			effectiveRoot = reqRoot
		}
	}
	if effectiveRoot == "" {
		return resolvedCaller{}, fmt.Errorf("无法确定调用终端 %s 的工作区根目录，已拒绝访问", matched.ID)
	}
	return resolvedCaller{
		ID:            matched.ID,
		EffectiveRoot: effectiveRoot,
		IsUI:          false,
	}, nil
}

type termLiveSnap struct {
	id        string
	title     string
	dir       string
	cliTool   string
	shareMode string
	grantCLI  string
	term      *terminal.Terminal
}

func (a *App) snapshotAllTermsLocked() (string, []termLiveSnap) {
	snaps := make([]termLiveSnap, 0, len(a.termShadowOrder))
	for _, id := range a.termShadowOrder {
		ent := a.termShadows[id]
		if ent == nil {
			continue
		}
		snaps = append(snaps, termLiveSnap{
			id:        ent.ID,
			title:     ent.Title,
			dir:       ent.Dir,
			cliTool:   ent.CLITool,
			shareMode: ent.ShareMode,
			grantCLI:  ent.GrantCLI,
			term:      ent.Term,
		})
	}
	return a.termShadowActiveID, snaps
}

func isEffectiveWritable(globalEnabled, alive bool, shareMode, grantCLI, liveTitle, screenTail string) bool {
	if !globalEnabled || !alive || shareMode != climesh.TermShareAllow {
		return false
	}
	// If user granted "allow" while an AI CLI was running and the tab has exited back to a raw OS shell prompt, auto-revoke write!
	if grantCLI != "" && climesh.LooksLikeRawShellPrompt(liveTitle, screenTail) {
		return false
	}
	return true
}

// ListTerminals implements climesh.TerminalBridge (safe to call from any goroutine).
func (a *App) ListTerminals(caller climesh.TermCallerContext) ([]climesh.LiveTerminalInfo, error) {
	a.termBridgeMu.Lock()
	rc, err := a.resolveCallerLocked(caller)
	if err != nil {
		a.termBridgeMu.Unlock()
		return nil, err
	}
	activeID, snaps := a.snapshotAllTermsLocked()
	a.termBridgeMu.Unlock()

	globalEnabled := a.meshLiveTermEnabledFlag.Load()
	out := make([]climesh.LiveTerminalInfo, 0, len(snaps))
	for _, sn := range snaps {
		alive := isTerminalAlive(sn.term)
		liveTitle := ""
		liveDir := sn.dir
		if sn.term != nil {
			liveTitle = strings.TrimSpace(sn.term.Title())
			if d := strings.TrimSpace(sn.term.Dir()); d != "" {
				liveDir = d
			}
		}

		// Strict daemon-bound workspace isolation for external MCP callers.
		if !rc.IsUI {
			if !climesh.IsPathWithinRoot(liveDir, rc.EffectiveRoot) {
				continue
			}
		}

		isSelf := !rc.IsUI && strings.EqualFold(sn.id, rc.ID)
		shareMode := sn.shareMode
		readable := globalEnabled && alive && (shareMode == climesh.TermShareRead || shareMode == climesh.TermShareAllow)

		tail := ""
		preview := ""
		if sn.term != nil && (rc.IsUI || readable) {
			tail = climesh.TailTerminalText(sn.term.Text(), 12)
			preview = previewOneLine(tail)
		}
		if alive && shareMode == climesh.TermShareAllow && sn.grantCLI != "" && climesh.LooksLikeRawShellPrompt(liveTitle, tail) {
			a.revokeTabShareOnShellExit(sn.id, sn.term)
			shareMode = climesh.TermSharePrivate
			readable = false
			preview = ""
		}
		writable := isEffectiveWritable(globalEnabled, alive, shareMode, sn.grantCLI, liveTitle, tail)

		detectedCLI := climesh.DetectCLIHintFromTerminal(sn.cliTool, sn.title, liveTitle, "")
		out = append(out, climesh.LiveTerminalInfo{
			ID:          sn.id,
			Title:       sn.title,
			Dir:         liveDir,
			CLITool:     detectedCLI,
			ShareMode:   shareMode,
			Active:      sn.id == activeID,
			Alive:       alive,
			Readable:    readable,
			Writable:    writable,
			IsSelf:      isSelf,
			LiveTitle:   liveTitle,
			PreviewTail: preview,
		})
	}
	return out, nil
}

// ReadTerminal implements climesh.TerminalBridge (safe to call from any goroutine).
// Resolves target and terminal handle consistently and re-validates authorization after reading (eliminates read TOCTOU).
func (a *App) ReadTerminal(caller climesh.TermCallerContext, target string, tailLines int) (climesh.LiveTerminalInfo, string, error) {
	a.termBridgeMu.Lock()
	rc, err := a.resolveCallerLocked(caller)
	if err != nil {
		a.termBridgeMu.Unlock()
		return climesh.LiveTerminalInfo{}, "", err
	}
	activeID, snaps := a.snapshotAllTermsLocked()
	a.termBridgeMu.Unlock()

	globalEnabled := a.meshLiveTermEnabledFlag.Load()
	infos := make([]climesh.LiveTerminalInfo, 0, len(snaps))
	snapByID := make(map[string]termLiveSnap, len(snaps))
	for _, sn := range snaps {
		alive := isTerminalAlive(sn.term)
		liveTitle := ""
		liveDir := sn.dir
		if sn.term != nil {
			liveTitle = strings.TrimSpace(sn.term.Title())
			if d := strings.TrimSpace(sn.term.Dir()); d != "" {
				liveDir = d
			}
		}
		if !rc.IsUI && !climesh.IsPathWithinRoot(liveDir, rc.EffectiveRoot) {
			continue
		}
		readable := globalEnabled && alive && (sn.shareMode == climesh.TermShareRead || sn.shareMode == climesh.TermShareAllow)
		infos = append(infos, climesh.LiveTerminalInfo{
			ID:        sn.id,
			Title:     sn.title,
			Dir:       liveDir,
			CLITool:   climesh.DetectCLIHintFromTerminal(sn.cliTool, sn.title, liveTitle, ""),
			ShareMode: sn.shareMode,
			Active:    sn.id == activeID,
			Alive:     alive,
			Readable:  readable,
			Writable:  globalEnabled && alive && sn.shareMode == climesh.TermShareAllow,
			IsSelf:    !rc.IsUI && strings.EqualFold(sn.id, rc.ID),
			LiveTitle: liveTitle,
		})
		snapByID[sn.id] = sn
	}

	info, err := climesh.ResolveTerminalTarget(infos, rc.ID, target)
	if err != nil {
		return climesh.LiveTerminalInfo{}, "", err
	}
	if !rc.IsUI && !info.Readable {
		return info, "", fmt.Errorf("目标终端 %s（%s）当前为「🔒 隔离」或总开关已关闭，禁止读取上下文；请先在 MCore CLI 互调面板点击「👁 仅读」或「🔓 可介入」授权", info.ID, info.Title)
	}
	sn := snapByID[info.ID]
	if sn.term == nil || !isTerminalAlive(sn.term) {
		return info, "", fmt.Errorf("终端 %s 尚未初始化或已关闭", info.ID)
	}

	content := climesh.TailTerminalText(sn.term.Text(), tailLines)

	// Re-verify authorization & terminal identity after reading so concurrent restart/revocation never leaks output.
	if !rc.IsUI {
		if err := a.verifyLiveReadAuthorized(caller, info.ID, sn.term); err != nil {
			return info, "", err
		}
	}
	return info, content, nil
}

func (a *App) verifyLiveReadAuthorized(caller climesh.TermCallerContext, targetID string, expectedTerm *terminal.Terminal) error {
	if caller.IsInternalUI {
		return nil
	}
	if !a.meshLiveTermEnabledFlag.Load() {
		return fmt.Errorf("用户已关闭「允许 CLI 介入终端」总开关，已中止读取")
	}
	a.termBridgeMu.Lock()
	rc, err := a.resolveCallerLocked(caller)
	if err != nil {
		a.termBridgeMu.Unlock()
		return err
	}
	ent := a.termShadows[targetID]
	var curTerm *terminal.Terminal
	var curShare, curDir string
	if ent != nil {
		curTerm = ent.Term
		curShare = ent.ShareMode
		curDir = ent.Dir
	}
	a.termBridgeMu.Unlock()

	if curTerm == nil || curTerm != expectedTerm || !isTerminalAlive(expectedTerm) {
		return fmt.Errorf("目标终端 %s 已重启或退出，操作已中止", targetID)
	}
	if curShare != climesh.TermShareRead && curShare != climesh.TermShareAllow {
		return fmt.Errorf("目标终端 %s 的共享授权已被用户撤销，操作已中止", targetID)
	}
	if d := strings.TrimSpace(expectedTerm.Dir()); d != "" {
		curDir = d
	}
	if !climesh.IsPathWithinRoot(curDir, rc.EffectiveRoot) {
		return fmt.Errorf("目标终端 %s 已切换至当前工作区之外，操作已中止", targetID)
	}
	return nil
}

func (a *App) verifyLiveWriteAuthorized(caller climesh.TermCallerContext, targetID string, expectedTerm *terminal.Terminal) error {
	a.termBridgeMu.Lock()
	rc, err := a.resolveCallerLocked(caller)
	if err != nil {
		a.termBridgeMu.Unlock()
		return err
	}
	ent := a.termShadows[targetID]
	var curTerm *terminal.Terminal
	var curShare, curDir, curGrantCLI string
	if ent != nil {
		curTerm = ent.Term
		curShare = ent.ShareMode
		curDir = ent.Dir
		curGrantCLI = ent.GrantCLI
	}
	a.termBridgeMu.Unlock()

	if curTerm == nil || curTerm != expectedTerm || !isTerminalAlive(expectedTerm) {
		return fmt.Errorf("目标终端 %s 已重启或退出，本次介入已中止", targetID)
	}
	if rc.IsUI {
		return nil
	}
	if !a.meshLiveTermEnabledFlag.Load() || curShare != climesh.TermShareAllow {
		return fmt.Errorf("目标终端 %s 的介入授权已被用户撤销，本次写入已中止", targetID)
	}
	if d := strings.TrimSpace(expectedTerm.Dir()); d != "" {
		curDir = d
	}
	if !climesh.IsPathWithinRoot(curDir, rc.EffectiveRoot) {
		return fmt.Errorf("目标终端 %s 已切换至当前工作区之外，本次介入已中止", targetID)
	}
	if curGrantCLI != "" {
		tail := climesh.TailTerminalText(expectedTerm.Text(), 8)
		if climesh.LooksLikeRawShellPrompt(expectedTerm.Title(), tail) {
			// Persistently revoke authorization both in shadow table and UI state when CLI exits back to OS shell.
			a.revokeTabShareOnShellExit(targetID, expectedTerm)
			return fmt.Errorf("检测到目标终端 %s 中的 %s 已退出回到系统 Shell，已自动撤销授权以防误执行命令", targetID, curGrantCLI)
		}
	}
	return nil
}

func (a *App) revokeTabShareOnShellExit(targetID string, expectedTerm *terminal.Terminal) {
	a.termBridgeMu.Lock()
	if ent := a.termShadows[targetID]; ent != nil && ent.Term == expectedTerm {
		ent.ShareMode = climesh.TermSharePrivate
		ent.GrantCLI = ""
	}
	a.termBridgeMu.Unlock()
	if a.uiCtxPtr.Load() != nil || a.windowBound.Load() {
		a.post(func() {
			for _, tab := range a.termTabs.Peek() {
				if tab != nil && tab.ID == targetID && tab.Term.Peek() == expectedTerm {
					tab.MeshShare.Set(climesh.TermSharePrivate)
					a.syncTerminalShadow()
					break
				}
			}
		})
	}
}

func (a *App) reserveLiveSendLocked(callerID, targetID string, isUI bool) error {
	if isUI {
		return nil
	}
	if a.activeTermSends == nil {
		a.activeTermSends = make(map[string]string)
	}
	if a.recentTermSends == nil {
		a.recentTermSends = make(map[string]time.Time)
	}
	now := time.Now()
	for k, ts := range a.recentTermSends {
		if now.Sub(ts) > 5*time.Minute {
			delete(a.recentTermSends, k)
		}
	}
	// 1. Block concurrent sends from the same caller tab
	if curTgt, busy := a.activeTermSends[callerID]; busy {
		return fmt.Errorf("当前终端 %s 已有进行中的介入调用（目标 %s），请等待完成后再发", callerID, curTgt)
	}
	// 2. Block nested live-terminal chaining (if callerID is currently the active target of another tab's send)
	for otherCaller, activeTgt := range a.activeTermSends {
		if strings.EqualFold(activeTgt, callerID) {
			return fmt.Errorf("当前终端 %s 正在响应 %s 的介入请求，禁止嵌套转发或 A↔B 互调死锁", callerID, otherCaller)
		}
	}
	// 3. Block transitive cycle: targetID -> ... -> callerID
	cur := targetID
	for depth := 0; depth < 8; depth++ {
		next, ok := a.activeTermSends[cur]
		if !ok {
			break
		}
		if strings.EqualFold(next, callerID) {
			return fmt.Errorf("检测到跨终端循环介入（%s ↔ %s），已拦截以防死锁与额度消耗", callerID, targetID)
		}
		cur = next
	}
	// 4. Reciprocal ping-pong cooldown (targetID -> callerID recently finished)
	revKey := strings.ToLower(targetID) + "->" + strings.ToLower(callerID)
	if lastRev, ok := a.recentTermSends[revKey]; ok && now.Sub(lastRev) < termPingPongCooldown {
		remain := int((termPingPongCooldown - now.Sub(lastRev)).Seconds()) + 1
		return fmt.Errorf("刚收到来自 %s 的介入消息，为防止 A↔B 乒乓循环，%d 秒内禁止自动回发（请直接在当前对话回复即可）", targetID, remain)
	}
	// 5. Same-pair burst cooldown
	sameKey := strings.ToLower(callerID) + "->" + strings.ToLower(targetID)
	if lastSame, ok := a.recentTermSends[sameKey]; ok && now.Sub(lastSame) < termBurstCooldown {
		return fmt.Errorf("对终端 %s 发送过于频繁，请间隔 %d 秒后再试", targetID, int(termBurstCooldown.Seconds()))
	}

	a.activeTermSends[callerID] = targetID
	return nil
}

func (a *App) releaseLiveSend(callerID, targetID string, isUI bool) {
	if isUI {
		return
	}
	a.termBridgeMu.Lock()
	delete(a.activeTermSends, callerID)
	if a.recentTermSends == nil {
		a.recentTermSends = make(map[string]time.Time)
	}
	a.recentTermSends[strings.ToLower(callerID)+"->"+strings.ToLower(targetID)] = time.Now()
	a.termBridgeMu.Unlock()
}

// SendToTerminal implements climesh.TerminalBridge (safe to call from any goroutine).
func (a *App) SendToTerminal(ctx context.Context, caller climesh.TermCallerContext, req climesh.TermSendRequest) (climesh.TermSendResult, error) {
	if !caller.IsInternalUI {
		if caller.Hop >= 1 {
			return climesh.TermSendResult{}, fmt.Errorf("禁止后台子任务（MCORE_AGENT_HOP>=1）直接向在线交互终端写入介入消息")
		}
		if !a.meshLiveTermEnabledFlag.Load() {
			return climesh.TermSendResult{}, fmt.Errorf("用户已在 MCore 互调面板关闭「允许 CLI 介入终端」总开关")
		}
	}

	cleanMsg := climesh.SanitizeTerminalMessage(req.Message)
	if cleanMsg == "" {
		return climesh.TermSendResult{}, fmt.Errorf("消息内容为空或仅包含非法控制字符")
	}

	a.termBridgeMu.Lock()
	rc, err := a.resolveCallerLocked(caller)
	a.termBridgeMu.Unlock()
	if err != nil {
		return climesh.TermSendResult{}, err
	}

	tabs, err := a.ListTerminals(caller)
	if err != nil {
		return climesh.TermSendResult{}, err
	}
	info, err := climesh.ResolveTerminalTarget(tabs, rc.ID, req.Target)
	if err != nil {
		return climesh.TermSendResult{}, err
	}
	if !rc.IsUI && strings.EqualFold(info.ID, rc.ID) {
		return climesh.TermSendResult{}, fmt.Errorf("禁止向当前自身终端 %s 发送介入消息（避免自循环）", info.ID)
	}
	if !info.Alive {
		return climesh.TermSendResult{}, fmt.Errorf("目标终端 %s（%s）进程已退出，无法介入", info.ID, info.Title)
	}
	if !rc.IsUI && !info.Writable {
		return climesh.TermSendResult{}, fmt.Errorf("目标终端 %s（%s）未授权写入（当前为 %q 或 AI CLI 已退出回落 Shell）；请先在 MCore CLI 互调面板确认并点选「🔓 可介入」", info.ID, info.Title, shareModeLabel(info.ShareMode))
	}

	timeoutSec := req.TimeoutSec
	if timeoutSec <= 0 {
		timeoutSec = 120
	}
	if timeoutSec < 5 {
		timeoutSec = 5
	}
	if timeoutSec > 600 {
		timeoutSec = 600
	}
	start := time.Now()
	deadline := start.Add(time.Duration(timeoutSec) * time.Second)
	waitCtx, waitCancel := context.WithDeadline(ctx, deadline)
	defer waitCancel()

	// Reserve active cross-tab send edge + check cycle/ping-pong guard before waiting on semaphore.
	a.termBridgeMu.Lock()
	if rerr := a.reserveLiveSendLocked(rc.ID, info.ID, rc.IsUI); rerr != nil {
		a.termBridgeMu.Unlock()
		return climesh.TermSendResult{}, rerr
	}
	ent := a.termShadows[info.ID]
	var t *terminal.Terminal
	var sem chan struct{}
	if ent != nil {
		t = ent.Term
		sem = ent.sendSem
	}
	a.termBridgeMu.Unlock()
	defer a.releaseLiveSend(rc.ID, info.ID, rc.IsUI)

	if t == nil || sem == nil {
		return climesh.TermSendResult{}, fmt.Errorf("目标终端 %s 已关闭", info.ID)
	}

	select {
	case sem <- struct{}{}:
		defer func() { <-sem }()
	case <-waitCtx.Done():
		return climesh.TermSendResult{}, fmt.Errorf("等待目标终端 %s 发送队列超时或已取消: %w", info.ID, waitCtx.Err())
	}

	// Re-verify authorization, caller token, terminal identity, workspace boundary & CLI liveness AFTER acquiring semaphore.
	if verr := a.verifyLiveWriteAuthorized(caller, info.ID, t); verr != nil {
		return climesh.TermSendResult{}, verr
	}

	submit := true
	if req.Submit != nil {
		submit = *req.Submit
	}
	waitReply := true
	if req.WaitReply != nil {
		waitReply = *req.WaitReply
	}
	if !submit {
		waitReply = false
	}

	before := t.Text()
	// cleanMsg is guaranteed single-line with zero \r/\n/control bytes, so t.Paste can never trigger premature Enter.
	t.Paste(cleanMsg)

	res := climesh.TermSendResult{
		TargetID:    info.ID,
		TargetTitle: info.Title,
		TargetCLI:   info.CLITool,
		Submitted:   false,
		Waited:      waitReply,
	}

	if submit {
		select {
		case <-time.After(180 * time.Millisecond):
		case <-t.Done():
			res.DurationMs = time.Since(start).Milliseconds()
			return res, fmt.Errorf("目标终端 %s 在提交前已退出", info.ID)
		case <-waitCtx.Done():
			res.DurationMs = time.Since(start).Milliseconds()
			return res, waitCtx.Err()
		}
		// Re-verify authorization immediately BEFORE pressing Enter (catches revocation during the 180ms paste window).
		if verr := a.verifyLiveWriteAuthorized(caller, info.ID, t); verr != nil {
			res.DurationMs = time.Since(start).Milliseconds()
			return res, verr
		}
		t.Send([]byte("\r"))
		res.Submitted = true
	}

	if !waitReply {
		res.DurationMs = time.Since(start).Milliseconds()
		return res, nil
	}

	idleSec := req.IdleSec
	if idleSec <= 0 {
		idleSec = 4
	}
	if idleSec < 2 {
		idleSec = 2
	}
	if idleSec > 20 {
		idleSec = 20
	}

	submittedAt := time.Now()
	idleDur := time.Duration(idleSec) * time.Second
	ticker := time.NewTicker(350 * time.Millisecond)
	defer ticker.Stop()

	lastText := before
	lastChange := submittedAt

	for {
		select {
		case <-waitCtx.Done():
			delta := climesh.ExtractTerminalDelta(before, t.Text())
			if verr := a.verifyLiveReadAuthorized(caller, info.ID, t); verr != nil {
				res.Reply = ""
				res.DurationMs = time.Since(start).Milliseconds()
				return res, verr
			}
			res.Settled = false
			res.Reply = delta
			res.DurationMs = time.Since(start).Milliseconds()
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			return res, nil
		case <-t.Done():
			delta := climesh.ExtractTerminalDelta(before, t.Text())
			if verr := a.verifyLiveReadAuthorized(caller, info.ID, t); verr != nil {
				res.Reply = ""
				res.DurationMs = time.Since(start).Milliseconds()
				return res, verr
			}
			res.Settled = true
			res.Reply = delta
			res.DurationMs = time.Since(start).Milliseconds()
			return res, nil
		case now := <-ticker.C:
			cur := t.Text()
			if verr := a.verifyLiveReadAuthorized(caller, info.ID, t); verr != nil {
				res.Reply = ""
				res.DurationMs = time.Since(start).Milliseconds()
				return res, verr
			}
			if cur != lastText {
				lastText = cur
				lastChange = now
			}
			delta := climesh.ExtractTerminalDelta(before, cur)
			// Never treat an echoed prompt alone (even with shell path prefix) as a completed reply.
			hasRealReply := delta != "" && !climesh.IsOnlyPromptEcho(delta, cleanMsg)
			if hasRealReply && now.Sub(submittedAt) >= 1500*time.Millisecond && now.Sub(lastChange) >= idleDur {
				if verr := a.verifyLiveReadAuthorized(caller, info.ID, t); verr != nil {
					res.Reply = ""
					res.DurationMs = time.Since(start).Milliseconds()
					return res, verr
				}
				res.Settled = true
				res.Reply = delta
				res.DurationMs = time.Since(start).Milliseconds()
				return res, nil
			}
		}
	}
}

func shareModeLabel(mode string) string {
	switch mode {
	case climesh.TermShareAllow:
		return "🔓 可介入"
	case climesh.TermShareRead:
		return "👁 仅读"
	default:
		return "🔒 隔离"
	}
}

// SetTerminalMeshShare explicitly sets a terminal tab's collaboration mode ("" | "read" | "allow").
func (a *App) SetTerminalMeshShare(tabID, mode string) {
	switch mode {
	case climesh.TermShareRead, climesh.TermShareAllow:
	default:
		mode = climesh.TermSharePrivate
	}
	for _, tab := range a.termTabs.Peek() {
		if tab != nil && tab.ID == tabID {
			tab.MeshShare.Set(mode)
			a.syncTerminalShadow()
			switch mode {
			case climesh.TermShareAllow:
				a.toast("已授权终端 [" + tab.Title.Peek() + "] 为「🔓 可介入」（同工作区其他 CLI 可读取上下文并发送跟进消息）")
			case climesh.TermShareRead:
				a.toast("已设置终端 [" + tab.Title.Peek() + "] 为「👁 仅读」（同工作区其他 CLI 仅可读取上下文，不可写入）")
			default:
				a.toast("已将终端 [" + tab.Title.Peek() + "] 设为「🔒 隔离」（其他 CLI 不可读也不可写）")
			}
			return
		}
	}
}

// HandOffActiveTerminalContextTo copies the latest conversation context from the active terminal tab
// and pastes a single-line sanitized handoff draft into targetID (switching focus so the user can review or hit Enter).
func (a *App) HandOffActiveTerminalContextTo(targetID string, autoSubmit bool) {
	srcTab := a.peekActiveTerminalTab()
	if srcTab == nil {
		a.toast("当前没有打开的源终端")
		return
	}
	if srcTab.ID == targetID {
		a.toast("源终端与目标终端相同，请选择另一个终端标签")
		return
	}
	uiCaller := climesh.TermCallerContext{IsInternalUI: true}
	srcInfo, content, err := a.ReadTerminal(uiCaller, srcTab.ID, 60)
	if err != nil {
		a.toast("读取当前终端上下文失败: " + err.Error())
		return
	}
	content = strings.TrimSpace(content)
	if content == "" {
		a.toast("当前终端暂无可同步的对话内容")
		return
	}
	if runes := []rune(content); len(runes) > 3000 {
		content = "...(前文已精简) " + string(runes[len(runes)-3000:])
	}
	srcLabel := srcInfo.Title
	if srcInfo.CLITool != "" {
		srcLabel += " (" + srcInfo.CLITool + ")"
	}
	handoff := fmt.Sprintf("【来自 MCore 终端「%s」的实时对话上下文】 %s 【请先确认理解上述进展并给出你的建议】", srcLabel, content)

	for _, tab := range a.termTabs.Peek() {
		if tab != nil && tab.ID == targetID {
			a.activeTermID.Set(tab.ID)
			if tab.viewEl.Valid() {
				tab.viewEl.Focus()
			}
			break
		}
	}

	submitFlag := autoSubmit
	waitFlag := false
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		res, serr := a.SendToTerminal(ctx, uiCaller, climesh.TermSendRequest{
			Target:    targetID,
			Message:   handoff,
			Submit:    &submitFlag,
			WaitReply: &waitFlag,
		})
		a.post(func() {
			if serr != nil {
				a.toast("同步上下文失败: " + serr.Error())
				return
			}
			if autoSubmit {
				a.toast("已将上下文直接发送至 [" + res.TargetTitle + "]")
			} else {
				a.toast("已将单行净化上下文粘贴至 [" + res.TargetTitle + "] 输入框（可补充一句话后按回车发送）")
			}
		})
	}()
}

// SendLiveTerminalMessageFromUI sends the draft message from the CLI Mesh drawer directly into a live terminal tab.
func (a *App) SendLiveTerminalMessageFromUI(submit bool) {
	uiCaller := climesh.TermCallerContext{IsInternalUI: true}
	targetID := strings.TrimSpace(a.meshLiveTargetID.Peek())
	if targetID == "" {
		// Only auto-pick tabs explicitly marked "🔓 可介入" (never silently auto-target an isolated shell).
		activeID := a.activeTermID.Peek()
		tabs := a.meshLiveTabs.Peek()
		for _, info := range tabs {
			if info.Alive && info.ShareMode == climesh.TermShareAllow && info.ID != activeID {
				targetID = info.ID
				break
			}
		}
		if targetID == "" {
			for _, info := range tabs {
				if info.Alive && info.ShareMode == climesh.TermShareAllow {
					targetID = info.ID
					break
				}
			}
		}
	}
	if targetID == "" {
		a.toast("请先点击目标终端的「选为目标」或授权「🔓 可介入」后再发送")
		return
	}
	msg := strings.TrimSpace(a.meshLivePromptDraft.Peek())
	if msg == "" {
		a.toast("请先输入要发送到目标终端的介入消息")
		return
	}
	a.meshLiveTargetID.Set(targetID)

	submitFlag := submit
	waitFlag := false
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		res, err := a.SendToTerminal(ctx, uiCaller, climesh.TermSendRequest{
			Target:    targetID,
			Message:   msg,
			Submit:    &submitFlag,
			WaitReply: &waitFlag,
		})
		a.post(func() {
			if err != nil {
				a.toast("介入发送失败: " + err.Error())
				return
			}
			if strings.TrimSpace(a.meshLivePromptDraft.Peek()) == msg {
				a.meshLivePromptDraft.Set("")
			}
			if submit {
				a.toast("已实时介入并发送至终端 [" + res.TargetTitle + "]")
			} else {
				a.toast("已将单行净化草稿填入终端 [" + res.TargetTitle + "] 输入框")
			}
		})
	}()
}
