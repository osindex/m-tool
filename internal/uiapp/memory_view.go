package uiapp

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"mcore/internal/climesh"
	"mcore/internal/config"
	"mcore/internal/memory"
)

const (
	memorySyncInterval = 60 * time.Second
	maxMemoryImportSz  = 32 * 1024 * 1024
)

// MemoryEngine exposes the unified local memory engine for tests and integrations.
func (a *App) MemoryEngine() *memory.Engine { return a.memEngine }

// MemoryWebSyncServer exposes the isolated Chrome/Edge extension sync bridge for tests.
func (a *App) MemoryWebSyncServer() *memory.WebSyncServer { return a.memWebSync }

func (a *App) startMemoryBackground() {
	if a.memEngine == nil || a.memAppCtx.Err() != nil {
		return
	}
	a.cfgMu.Lock()
	webOn := a.cfg.MemoryWebSyncEnabled
	webPort := a.cfg.MemoryWebSyncPort
	a.cfgMu.Unlock()
	if webOn && a.memWebSync != nil {
		if err := a.memWebSync.Start(webPort); err == nil {
			addr := a.memWebSync.Addr()
			tok := a.memWebSync.Token()
			a.post(func() {
				a.memWebSyncOn.Set(true)
				a.memWebSyncAddr.Set(addr)
				a.memWebSyncToken.Set(tok)
			})
		} else {
			errMsg := err.Error()
			a.post(func() {
				a.memWebSyncOn.Set(false)
				a.memWebSyncAddr.Set("")
				a.toast("启动网页同步服务失败: " + errMsg)
			})
		}
	}

	a.memPollMu.Lock()
	if a.memPollCancel != nil {
		a.memPollCancel()
	}
	ctx, cancel := context.WithCancel(a.memAppCtx)
	a.memPollCancel = cancel
	a.memPollMu.Unlock()

	a.memWG.Add(1)
	go func() {
		defer a.memWG.Done()
		initTimer := time.NewTimer(1500 * time.Millisecond)
		defer initTimer.Stop()
		select {
		case <-ctx.Done():
			return
		case <-initTimer.C:
			a.syncLocalMemoriesAsync(false)
		}

		ticker := time.NewTicker(memorySyncInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				a.syncLocalMemoriesAsync(false)
			}
		}
	}()
}

func (a *App) stopMemoryBackground() {
	a.memPollMu.Lock()
	cancel := a.memPollCancel
	a.memPollCancel = nil
	a.memPollMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if a.memAppCancel != nil {
		a.memAppCancel()
	}
	if a.memWebSync != nil {
		_ = a.memWebSync.Stop()
	}
	done := make(chan struct{})
	go func() {
		a.memWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
	}
}

// syncLocalMemoriesAsync is safe to call from BOTH UI and background goroutines (zero off-UI Signal reads).
func (a *App) syncLocalMemoriesAsync(notify bool) {
	if a.memEngine == nil || a.memAppCtx.Err() != nil {
		return
	}
	if !a.memSyncingFlag.CompareAndSwap(false, true) {
		return
	}
	a.post(func() { a.memSyncing.Set(true) })

	a.memWG.Add(1)
	go func() {
		defer a.memWG.Done()
		defer a.memSyncingFlag.Store(false)

		ctx, cancel := context.WithTimeout(a.memAppCtx, 30*time.Second)
		defer cancel()
		st := a.memEngine.SyncAllLocal(ctx)
		if a.memAppCtx.Err() != nil {
			return
		}
		a.post(func() {
			a.memSyncing.Set(false)
			a.memStats.Set(st)
			a.refreshMemoryView()
			if notify {
				if st.FailedFiles > 0 {
					a.toast(fmt.Sprintf("同步完成（更新 %d 条，%d 个文件读取失败将在下次重试）", st.UpdatedConvs, st.FailedFiles))
				} else if st.UpdatedConvs > 0 {
					a.toast(fmt.Sprintf("已同步 %d 条本地对话（共 %d 卡片 / %d 对话）", st.UpdatedConvs, st.TotalCards, st.TotalConvs))
				} else {
					a.toast(fmt.Sprintf("记忆库已是最新（共 %d 卡片 / %d 对话）", st.TotalCards, st.TotalConvs))
				}
			}
		})
	}()
}

func (a *App) refreshMemoryView() {
	if a.memEngine == nil {
		return
	}
	q := strings.TrimSpace(a.memSearch.Peek())
	src := a.memSourceFilter.Peek()
	scope := a.memScopeFilter.Peek()
	ws := ""
	if scope == memory.ScopeWorkspace {
		ws = a.activeWorkspaceDir()
	}
	var sources []string
	switch src {
	case "", "all":
	case "mcore":
		sources = []string{memory.SourceMCoreChat, memory.SourceMCoreNote, memory.SourceMCoreMesh}
	default:
		sources = []string{src}
	}
	hits := a.memEngine.Search(memory.SearchOptions{
		Query:           q,
		Scope:           scope,
		Workspace:       ws,
		Sources:         sources,
		IncludeInactive: a.memIncludeInactive.Peek(),
		Limit:           50,
		ForMCP:          false,
	})
	a.memHits.Set(hits)
	a.memStats.Set(a.memEngine.Stats())

	// Refresh selected detail item if still present.
	selKind := a.memSelectedKind.Peek()
	selID := a.memSelectedID.Peek()
	if selKind == "card" && selID != "" {
		found := false
		for _, c := range a.memEngine.ListCards("all", "") {
			if c.ID == selID {
				cp := c
				a.memSelectedCard.Set(&cp)
				a.memSelectedConv.Set(nil)
				found = true
				break
			}
		}
		if !found {
			a.memSelectedKind.Set("")
			a.memSelectedID.Set("")
			a.memSelectedCard.Set(nil)
		}
	} else if selKind == "conversation" && selID != "" {
		if conv, ok := a.memEngine.GetConversation(selID); ok {
			cp := conv
			a.memSelectedConv.Set(&cp)
			a.memSelectedCard.Set(nil)
		} else {
			a.memSelectedKind.Set("")
			a.memSelectedID.Set("")
			a.memSelectedConv.Set(nil)
		}
	}
}

func (a *App) selectMemoryHit(hit memory.SearchHit) {
	if a.memEngine == nil {
		return
	}
	a.memSelectedKind.Set(hit.Kind)
	a.memSelectedID.Set(hit.ID)
	if hit.Kind == "card" {
		for _, c := range a.memEngine.ListCards("all", "") {
			if c.ID == hit.ID {
				cp := c
				a.memSelectedCard.Set(&cp)
				a.memSelectedConv.Set(nil)
				return
			}
		}
	} else if conv, ok := a.memEngine.GetConversation(hit.ID); ok {
		cp := conv
		a.memSelectedConv.Set(&cp)
		a.memSelectedCard.Set(nil)
	}
}

func (a *App) saveNewMemoryCard() {
	if a.memEngine == nil {
		return
	}
	title := strings.TrimSpace(a.memCardTitle.Peek())
	content := strings.TrimSpace(a.memCardContent.Peek())
	if title == "" && content == "" {
		a.toast("请填写记忆标题或内容")
		return
	}
	scope := a.memCardScope.Peek()
	ws := ""
	if scope != memory.ScopeGlobal {
		ws = a.activeWorkspaceDir()
	}
	var tags []string
	for _, part := range strings.FieldsFunc(a.memCardTags.Peek(), func(r rune) bool {
		return r == ',' || r == '，' || r == ';' || r == ' '
	}) {
		if t := strings.TrimSpace(part); t != "" {
			tags = append(tags, t)
		}
	}
	out, err := a.memEngine.SaveCardChecked(memory.MemoryCard{
		Scope:      scope,
		Workspace:  ws,
		Category:   a.memCardCategory.Peek(),
		Status:     memory.StatusActive,
		Title:      title,
		Content:    content,
		Tags:       tags,
		CreatedBy:  "user",
		MCPVisible: true,
	}, memory.SaveCardOptions{CheckDuplicates: true})
	if err != nil {
		a.toast("保存记忆失败: " + err.Error())
		return
	}
	card := out.Card
	a.memCardTitle.Set("")
	a.memCardContent.Set("")
	a.memCardTags.Set("")
	a.memShowNewCard.Set(false)
	cp := card
	a.memSelectedKind.Set("card")
	a.memSelectedID.Set(card.ID)
	a.memSelectedCard.Set(&cp)
	a.memSelectedConv.Set(nil)
	a.refreshMemoryView()
	if len(out.SimilarCards) > 0 {
		a.toast(fmt.Sprintf("已保存（检测到相似卡片「%s」，可按需合并或标为已过时）", out.SimilarCards[0].Title))
	} else {
		a.toast("已保存记忆卡片并同步至 Markdown 记忆库: " + card.Title)
	}
}

func (a *App) openMemoryVaultDir() {
	if a.memEngine == nil || a.memAppCtx.Err() != nil {
		return
	}
	a.memWG.Add(1)
	go func() {
		defer a.memWG.Done()
		_, _ = a.memEngine.ExportAllCardsToVault()
		dir := a.memEngine.VaultDir()
		_ = os.MkdirAll(dir, 0o700)
		a.termMu.Lock()
		opener := a.openPathHook
		a.termMu.Unlock()
		if opener == nil {
			opener = mygo.Shell.OpenPath
		}
		err := opener(dir)
		if a.memAppCtx.Err() != nil {
			return
		}
		a.post(func() {
			if err != nil {
				a.toast("打开 Markdown 记忆库失败: " + err.Error())
				return
			}
			a.refreshMemoryView()
			a.toast("已打开 Markdown 记忆库（可直接用 Obsidian / 编辑器编辑）")
		})
	}()
}

func (a *App) reloadMemoryVaultFromDisk() {
	if a.memEngine == nil || a.memAppCtx.Err() != nil {
		return
	}
	a.memWG.Add(1)
	go func() {
		defer a.memWG.Done()
		st, err := a.memEngine.SyncVaultFromDisk()
		if a.memAppCtx.Err() != nil {
			return
		}
		a.post(func() {
			if err != nil {
				a.toast("重载 Markdown 记忆库失败: " + err.Error())
				return
			}
			a.refreshMemoryView()
			a.toast(fmt.Sprintf("Markdown 同步完成：扫描 %d 篇，新增 %d，更新 %d", st.TotalFiles, st.Imported, st.Updated))
		})
	}()
}

func (a *App) commitMemoryVaultSnapshot() {
	if a.memEngine == nil || a.memAppCtx.Err() != nil {
		return
	}
	a.memWG.Add(1)
	go func() {
		defer a.memWG.Done()
		hash, err := a.memEngine.CommitVaultSnapshot("")
		if a.memAppCtx.Err() != nil {
			return
		}
		a.post(func() {
			if err != nil {
				a.toast("Git 快照失败: " + err.Error())
				return
			}
			a.refreshMemoryView()
			if hash == "clean" {
				a.toast("Markdown 记忆库无新改动，Git 历史已是最新")
				return
			}
			a.toast("已创建记忆库 Git 快照: " + hash)
		})
	}()
}

func (a *App) toggleMemoryHooks() {
	home, _ := a.getMeshState()
	cur := memory.DetectMemoryHooks(home)
	allOn := cur.Claude && cur.Codex && cur.Agy
	var (
		next memory.MemoryHooksStatus
		err  error
	)
	if allOn {
		next, err = memory.RemoveMemoryHooksWithProfiles(home, a.HomeDir)
	} else {
		next, err = memory.SyncMemoryHooksWithProfiles(home, a.HomeDir)
	}
	a.memHooksStatus.Set(next)
	if err != nil {
		a.toast("更新三端记忆规则失败: " + err.Error())
		return
	}
	if allOn {
		a.toast("已从 Claude / Codex / AGY 及所有隔离账号移除 MCore 记忆规则段（保留原有配置）")
	} else {
		a.toast("已将共享记忆规则写入 Claude / Codex / AGY 及所有隔离账号（开会话对齐 + 收尾沉淀）")
	}
}

func readBoundedImportFile(p string) ([]byte, error) {
	info, err := os.Lstat(p)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("仅支持导入普通本地文件")
	}
	if info.Size() > maxMemoryImportSz {
		return nil, fmt.Errorf("导入文件超过 32MB 大小限制")
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxMemoryImportSz+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxMemoryImportSz {
		return nil, fmt.Errorf("导入文件超过 32MB 大小限制")
	}
	return raw, nil
}

func (a *App) pickImportMemoryFile() {
	if a.memAppCtx.Err() != nil {
		return
	}
	a.memWG.Add(1)
	go func() {
		defer a.memWG.Done()
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent: a.Window,
			Title:  "导入对话记录（ChatGPT / Claude / Chat Memo JSON 或 Markdown）",
		})
		if err != nil || len(paths) == 0 || a.memAppCtx.Err() != nil {
			return
		}
		raw, rerr := readBoundedImportFile(paths[0])
		if rerr != nil {
			if a.memAppCtx.Err() == nil {
				a.post(func() { a.toast("读取导入文件失败: " + rerr.Error()) })
			}
			return
		}
		n, ierr := a.memEngine.ImportFromBytes(filepath.Base(paths[0]), raw, "")
		if a.memAppCtx.Err() != nil {
			return
		}
		a.post(func() {
			a.refreshMemoryView()
			if ierr != nil && n > 0 {
				a.toast(fmt.Sprintf("已导入 %d 条对话，但部分条目失败: %s", n, ierr.Error()))
				return
			}
			if ierr != nil {
				a.toast("导入失败: " + ierr.Error())
				return
			}
			a.toast(fmt.Sprintf("已导入 %d 条对话（默认仅本地可见，可按需开启 MCP 共享）", n))
		})
	}()
}

func (a *App) toggleMemoryWebSync() {
	if a.memWebSync == nil {
		return
	}
	if a.memWebSync.Running() {
		a.memWebSyncOn.Set(false)
		a.memWebSyncAddr.Set("")
		a.cfgMu.Lock()
		a.cfg.MemoryWebSyncEnabled = false
		_ = config.Save(a.HomeDir, a.cfg)
		a.cfgMu.Unlock()
		// Stop asynchronously so UI thread never stalls waiting on HTTP graceful shutdown.
		a.memWG.Add(1)
		go func() {
			defer a.memWG.Done()
			_ = a.memWebSync.Stop()
			if a.memAppCtx.Err() == nil {
				a.post(func() { a.toast("已关闭浏览器扩展同步服务") })
			}
		}()
		return
	}
	port, err := strconv.Atoi(strings.TrimSpace(a.memWebSyncPort.Peek()))
	if err != nil || port < 1024 || port > 65535 {
		port = memory.DefaultWebSyncPort
		a.memWebSyncPort.Set(strconv.Itoa(port))
	}
	if err := a.memWebSync.Start(port); err != nil {
		a.memWebSyncOn.Set(false)
		a.memWebSyncAddr.Set("")
		a.toast("启动同步失败: " + err.Error())
		return
	}
	a.memWebSyncOn.Set(true)
	a.memWebSyncAddr.Set(a.memWebSync.Addr())
	a.memWebSyncToken.Set(a.memWebSync.Token())
	a.cfgMu.Lock()
	a.cfg.MemoryWebSyncEnabled = true
	a.cfg.MemoryWebSyncPort = port
	_ = config.Save(a.HomeDir, a.cfg)
	a.cfgMu.Unlock()
	a.toast("浏览器同步已启动: http://" + a.memWebSync.Addr())
}

func (a *App) rotateMemoryWebSyncToken() {
	if a.memWebSync == nil {
		return
	}
	tok, err := a.memWebSync.RotateToken()
	if err != nil {
		a.toast("重置 Token 失败: " + err.Error())
		return
	}
	a.memWebSyncToken.Set(tok)
	a.toast("已重置配对 Token，请在浏览器扩展中更新")
}

func (a *App) openChromeExtensionDir() {
	candidates := []string{}
	if exe, err := os.Executable(); err == nil && exe != "" {
		candidates = append(candidates,
			filepath.Join(filepath.Dir(exe), "extensions", "mcore-memo-chrome"),
			filepath.Join(filepath.Dir(exe), "..", "Resources", "extensions", "mcore-memo-chrome"),
			filepath.Join(filepath.Dir(exe), "..", "extensions", "mcore-memo-chrome"),
		)
	}
	if cwd, err := os.Getwd(); err == nil && cwd != "" {
		candidates = append(candidates,
			filepath.Join(cwd, "extensions", "mcore-memo-chrome"),
			filepath.Join(cwd, "app", "extensions", "mcore-memo-chrome"),
		)
	}
	for _, dir := range candidates {
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			if abs, err := filepath.Abs(dir); err == nil {
				dir = abs
			}
			_ = mygo.Shell.OpenPath(dir)
			return
		}
	}
	a.toast("未找到 extensions/mcore-memo-chrome 目录")
}

func (a *App) extractCardsFromSelectedConv() {
	conv := a.memSelectedConv.Peek()
	if conv == nil || a.memEngine == nil || a.memAppCtx.Err() != nil {
		return
	}
	if !a.memExtractingFlag.CompareAndSwap(false, true) {
		return
	}
	client := a.newLLMClient()
	a.cfgMu.Lock()
	model := strings.TrimSpace(a.cfg.Model)
	a.cfgMu.Unlock()
	if model == "" {
		a.memExtractingFlag.Store(false)
		a.toast("请先在「设置」中配置大模型 API Key 与模型")
		return
	}
	a.memExtracting.Set(true)
	convID := conv.ID
	a.memWG.Add(1)
	go func() {
		defer a.memWG.Done()
		defer a.memExtractingFlag.Store(false)
		cards, err := a.memEngine.ExtractAndSaveCards(a.memAppCtx, client, model, convID)
		if a.memAppCtx.Err() != nil {
			return
		}
		a.post(func() {
			a.memExtracting.Set(false)
			if err != nil {
				a.toast("AI 提炼失败: " + err.Error())
				return
			}
			a.refreshMemoryView()
			if len(cards) > 0 {
				cp := cards[0]
				a.memSelectedKind.Set("card")
				a.memSelectedID.Set(cp.ID)
				a.memSelectedCard.Set(&cp)
				a.memSelectedConv.Set(nil)
			}
			a.toast(fmt.Sprintf("已提炼并保存 %d 条长期记忆卡片", len(cards)))
		})
	}()
}

func (a *App) pasteMemoryDraftToActiveTerminal(text string) {
	clean := strings.TrimSpace(climesh.SanitizeTerminalMessage(text))
	if clean == "" {
		a.toast("无可粘贴文本")
		return
	}
	tab := a.ensureActiveTerminal()
	if tab == nil {
		a.toast("请先打开一个终端标签页")
		return
	}
	t := tab.Term.Peek()
	if t == nil {
		a.toast("当前终端未就绪")
		return
	}
	t.Paste(clean)
	a.activeNav.Set(NavTerminal)
	a.focusActiveTerminal()
	a.toast("已将单行记忆草稿填到终端输入框（未自动回车）")
}

func (a *App) sendMemoryToMCoreChat(text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	cur := strings.TrimSpace(a.chatDraft.Peek())
	if cur != "" {
		a.chatDraft.Set(cur + "\n\n" + text)
	} else {
		a.chatDraft.Set(text)
	}
	a.activeNav.Set(NavChat)
	a.toast("已将记忆内容填入「对话」输入框")
}

func formatCardMarkdown(c *memory.MemoryCard) string {
	if c == nil {
		return ""
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "## [%s] %s\n\n%s\n", memory.CategoryDisplayName(c.Category), c.Title, c.Content)
	if len(c.Tags) > 0 {
		fmt.Fprintf(&sb, "\n标签: %s\n", strings.Join(c.Tags, ", "))
	}
	return sb.String()
}

func formatConvMarkdown(c *memory.ConversationRecord) string {
	if c == nil {
		return ""
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "# %s\n\n来源: %s\n", c.Title, memory.SourceDisplayName(c.Source))
	if c.SourceURL != "" {
		fmt.Fprintf(&sb, "链接: %s\n", c.SourceURL)
	}
	sb.WriteString("\n")
	for _, t := range c.Turns {
		role := "User"
		if t.Role == "assistant" {
			role = "Assistant"
		}
		fmt.Fprintf(&sb, "## %s\n%s\n\n", role, t.Text)
	}
	return sb.String()
}

func formatUnixShort(ts int64) string {
	if ts <= 0 {
		return ""
	}
	t := time.Unix(ts, 0)
	if time.Since(t) < 24*time.Hour {
		return t.Format("15:04")
	}
	return t.Format("01-02 15:04")
}

func (a *App) memoryView() {
	// Live refresh whenever search query or filter changes.
	ui.Watch(func() string {
		inc := "0"
		if a.memIncludeInactive.Get() {
			inc = "1"
		}
		return a.memSearch.Get() + "\x00" + a.memSourceFilter.Get() + "\x00" + a.memScopeFilter.Get() + "\x00" + inc
	}, func(_, _ string) {
		a.refreshMemoryView()
	})

	ui.Column().Style(stPane).Children(func() {
		a.topBar("记忆库", func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
				ui.Button(func() string {
					if a.memSyncing.Get() {
						return "同步中…"
					}
					return "↻ 同步本地 CLI"
				}).
					Tooltip("增量扫描本机 Claude Code / Codex / AGY / MCore 对话与速记").
					Style(stPillBtn).
					OnClick(func() { a.syncLocalMemoriesAsync(true) })

				ui.Button("📂 MD 库").
					Tooltip("导出并打开本地 Markdown 记忆库（memory-vault），可直接用 Obsidian/VS Code 编辑").
					Style(stPillBtn).
					OnClick(a.openMemoryVaultDir)

				ui.Button("重载 MD").
					Tooltip("从本地 memory-vault/*.md 重新载入外部编辑的 Markdown 记忆并重建索引").
					Style(stPillBtn).
					OnClick(a.reloadMemoryVaultFromDisk)

				ui.Button("Git 快照").
					Tooltip("为本地 Markdown 记忆库提交一次 Git 快照，支持 diff 与版本回滚").
					Style(stPillBtn).
					OnClick(a.commitMemoryVaultSnapshot)

				ui.Button(func() string {
					st := a.memHooksStatus.Get()
					if st.Claude && st.Codex && st.Agy {
						return "三端规则: 已接入"
					}
					return "接入三端规则"
				}).
					Tooltip("一键将 MCore 共享记忆协议写入 Claude (~/.claude/CLAUDE.md)、Codex (~/.codex/AGENTS.md) 与 AGY (~/.gemini/GEMINI.md)").
					Style(
						stPillBtn,
						s.When(func() bool {
							st := a.memHooksStatus.Get()
							return st.Claude && st.Codex && st.Agy
						}, s.BorderColor(s.Palette.Success), s.TextColor(s.Palette.Success)),
					).
					OnClick(a.toggleMemoryHooks)

				ui.Button("导入").
					Tooltip("导入 ChatGPT / Claude / Chat Memo JSON 或 Markdown 对话归档").
					Style(stPillBtn).
					OnClick(a.pickImportMemoryFile)

				ui.Button(func() string {
					if a.memWebSyncOn.Get() {
						return "🌐 网页同步: 开"
					}
					return "🌐 网页同步"
				}).
					Tooltip("配置 MCore Memo Chrome/Edge 扩展实时同步 ChatGPT / Claude / DeepSeek / Gemini 网页对话").
					Style(
						stPillBtn,
						s.When(func() bool { return a.memWebSyncOn.Get() },
							s.BorderColor(s.Palette.Success),
							s.TextColor(s.Palette.Success),
						),
					).
					OnClick(func() { a.memShowWebSync.Set(!a.memShowWebSync.Peek()) })

				ui.Button("+ 新建记忆").
					Style(stInkPillBtn).
					OnClick(func() { a.memShowNewCard.Set(!a.memShowNewCard.Peek()) })
			})
		})

		// Collapsible Chrome/Edge Extension Web Sync pairing panel (Phase 2).
		ui.Show(a.memShowWebSync, func() {
			ui.Box().Style(s.Width(s.Fill), s.Padding(12, 20, 4, 20)).Children(func() {
				ui.Column().Style(stCard).Children(func() {
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(8)).Children(func() {
						ui.Column().Style(s.Gap(2)).Children(func() {
							ui.Text("Chrome / Edge 网页对话自动同步（MCore Memo 扩展）").Style(s.FontSize(13), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
							ui.Text("仅监听 127.0.0.1 本地回环、使用独立 256-bit 配对 Token 并拒绝所有网页 Origin；网页同步默认「仅本地可见」，不自动喂给 CLI。").Style(stMonoSmall)
						})
						ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
							ui.Button(func() string {
								if a.memWebSyncOn.Get() {
									return "停止同步服务"
								}
								return "开启本地同步"
							}).
								Style(
									stPillBtn,
									s.When(func() bool { return a.memWebSyncOn.Get() }, s.BorderColor(s.Palette.Danger), s.TextColor(s.Palette.Danger)),
									s.When(func() bool { return !a.memWebSyncOn.Get() }, stInkPillBtn),
								).
								OnClick(a.toggleMemoryWebSync)
							ui.Button("打开扩展目录").
								Tooltip("在文件管理器打开 extensions/mcore-memo-chrome，拖入 Chrome/Edge 扩展页即可加载").
								Style(stRowBtn).
								OnClick(a.openChromeExtensionDir)
						})
					})

					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Wrap(true), s.Gap(10)).Children(func() {
						ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
							ui.Text("本地端口").Style(stMonoSmall)
							ui.TextInput(a.memWebSyncPort).
								Placeholder("19477").
								Style(s.Width(86))
						})
						ui.Text(func() string {
							if addr := a.memWebSyncAddr.Get(); addr != "" {
								return "监听中: http://" + addr
							}
							return "当前未监听"
						}).Style(s.Dynamic(func() s.Attr {
							if a.memWebSyncAddr.Get() != "" {
								return stSoftSuccess
							}
							return stSoftMuted
						}))
						ui.Row().Style(s.Align(s.Center), s.Gap(6), s.Grow(1)).Children(func() {
							ui.Text("配对 Token:").Style(stMonoSmall)
							ui.Text(func() string {
								tok := a.memWebSyncToken.Get()
								if len(tok) > 16 {
									return tok[:8] + "••••••••" + tok[len(tok)-8:]
								}
								return tok
							}).Style(s.FontSize(11), s.TextColor(s.Palette.Text))
							ui.Button("复制 Token").Style(stRowBtn).OnClick(func() {
								a.copyTextToClipboard(a.memWebSyncToken.Peek())
							})
							ui.Button("重置 Token").Style(stGhostBtn).OnClick(a.rotateMemoryWebSyncToken)
						})
					})
				})
			})
		})

		// Collapsible New Memory Card form.
		ui.Show(a.memShowNewCard, func() {
			ui.Box().Style(s.Width(s.Fill), s.Padding(12, 20, 4, 20)).Children(func() {
				ui.Column().Style(stCard).Children(func() {
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(8)).Children(func() {
						ui.Text("新建长期记忆卡片").Style(s.FontSize(13), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
						ui.Row().Style(s.Gap(4), s.Wrap(true)).Children(func() {
							cats := []struct{ id, label string }{
								{memory.CategoryRule, "项目规则"},
								{memory.CategoryDecision, "架构决策"},
								{memory.CategoryPreference, "全局偏好"},
								{memory.CategoryBugfix, "踩坑记录"},
								{memory.CategoryCheckpoint, "阶段交接"},
							}
							for _, c := range cats {
								cid := c.id
								ui.Button(c.label).
									Style(
										stPillBtn,
										s.When(func() bool { return a.memCardCategory.Get() == cid }, stNavActiveInk),
									).
									OnClick(func() { a.memCardCategory.Set(cid) })
							}
						})
					})

					ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Align(s.Center), s.Wrap(true)).Children(func() {
						ui.TextInput(a.memCardTitle).
							Placeholder("标题（例如：禁用 CGO 保持静态纯 Go 构建）").
							Style(s.Grow(1), s.MinWidth(220))
						ui.TextInput(a.memCardTags).
							Placeholder("标签（逗号分隔，可选）").
							Style(s.Width(180))
						ui.Button("当前工作区").
							Style(
								stPillBtn,
								s.When(func() bool { return a.memCardScope.Get() == memory.ScopeWorkspace }, stNavActiveInk),
							).
							OnClick(func() { a.memCardScope.Set(memory.ScopeWorkspace) })
						ui.Button("全局生效").
							Style(
								stPillBtn,
								s.When(func() bool { return a.memCardScope.Get() == memory.ScopeGlobal }, stNavActiveInk),
							).
							OnClick(func() { a.memCardScope.Set(memory.ScopeGlobal) })
					})

					ui.TextArea(a.memCardContent).
						Lines(3, 6).
						Placeholder("记录清晰可复用的规则、原因、修复结论或交接要点…").
						Style(s.Width(s.Fill), s.MinHeight(64))

					ui.Row().Style(s.Width(s.Fill), s.Justify(s.End), s.Gap(8)).Children(func() {
						ui.Button("取消").Style(stGhostBtn).OnClick(func() { a.memShowNewCard.Set(false) })
						ui.Button("保存记忆卡片").Style(stInkPillBtn).OnClick(a.saveNewMemoryCard)
					})
				})
			})
		})

		// Main Split: Left Search & Feed | Right Detail & Actions
		ui.Box().Style(s.Width(s.Fill), s.Grow(1), s.Padding(10, 20, 16, 20)).Children(func() {
			ui.Split(a.memSplitPos, a.memoryListPane, a.memoryDetailPane).
				Reset(360).
				Style(stFill)
		})
	})
}

func (a *App) memoryListPane() {
	ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(0, 12, 0, 0), s.Gap(8)).Children(func() {
		ui.TextInput(a.memSearch).
			Placeholder("搜索记忆卡片、Claude / Codex / AGY / 网页对话（支持中文与代码符号）…").
			Style(s.Width(s.Fill))

		// Source filter pills
		ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Gap(4)).Children(func() {
			sources := []struct{ id, label string }{
				{"all", "全部"},
				{"card", "卡片"},
				{memory.SourceClaude, "Claude"},
				{memory.SourceCodex, "Codex"},
				{memory.SourceAgy, "AGY"},
				{"mcore", "MCore"},
				{"web", "网页"},
			}
			for _, src := range sources {
				sid := src.id
				ui.Button(src.label).
					Style(
						stPillBtn,
						s.Padding(3, 9),
						s.When(func() bool { return a.memSourceFilter.Get() == sid }, stNavActiveInk),
					).
					OnClick(func() { a.memSourceFilter.Set(sid) })
			}
		})

		// Scope filter + Stats bar
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(6)).Children(func() {
			ui.Row().Style(s.Gap(4)).Children(func() {
				scopes := []struct{ id, label string }{
					{"all", "全部范围"},
					{memory.ScopeWorkspace, "当前工作区"},
					{memory.ScopeGlobal, "全局"},
				}
				for _, sc := range scopes {
					scID := sc.id
					ui.Button(sc.label).
						Style(
							stGhostBtn,
							s.Padding(2, 8),
							s.When(func() bool { return a.memScopeFilter.Get() == scID },
								s.Background(s.Palette.Surface),
								s.TextColor(s.Palette.Text),
								s.FontWeight(s.Semibold),
							),
						).
						OnClick(func() { a.memScopeFilter.Set(scID) })
				}
				ui.Button("含过时/归档").
					Style(
						stGhostBtn,
						s.Padding(2, 8),
						s.When(a.memIncludeInactive,
							s.Background(s.Palette.Surface),
							s.TextColor(s.Palette.Warning),
							s.FontWeight(s.Semibold),
						),
					).
					OnClick(func() { a.memIncludeInactive.Set(!a.memIncludeInactive.Peek()) })
			})
			ui.Text(func() string {
				st := a.memStats.Get()
				return fmt.Sprintf("%d 卡片 · %d 对话", st.TotalCards, st.TotalConvs)
			}).Style(stMonoSmall)
		})

		// Results scroll list (single DynamicOn keyed by query + full hit digest so snippets & titles never go stale)
		ui.ScrollView().Style(s.Width(s.Fill), s.Grow(1), s.Gap(6)).Children(func() {
			ui.DynamicOn(func() string {
				hits := a.memHits.Get()
				var sb strings.Builder
				sb.WriteString(a.memSearch.Get())
				sb.WriteByte('#')
				for _, h := range hits {
					sb.WriteString(h.Kind)
					sb.WriteByte(':')
					sb.WriteString(h.ID)
					sb.WriteByte(':')
					if h.Pinned {
						sb.WriteByte('P')
					}
					if h.MCPVisible {
						sb.WriteByte('M')
					}
					sb.WriteString(h.Status)
					sb.WriteByte(':')
					sb.WriteString(strconv.FormatInt(h.UpdatedAt, 10))
					sb.WriteByte(':')
					sb.WriteString(h.Title)
					sb.WriteByte(':')
					sb.WriteString(h.Snippet)
					sb.WriteByte('|')
				}
				return sb.String()
			}, func(_ string) {
				hits := a.memHits.Peek()
				if len(hits) == 0 {
					ui.Column().Style(stCardInset, s.Align(s.Center), s.Padding(24, 14), s.Gap(6)).Children(func() {
						ui.Text("暂无匹配的记忆或对话").Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
						ui.Text("点击右上角「↻ 同步本地 CLI」索引 Claude/Codex/AGY 历史，或「+ 新建记忆」沉淀项目规则。").Style(stMonoSmall)
					})
					return
				}
				for _, item := range hits {
					hit := item
					badge := memory.SourceDisplayName(hit.Source)
					if hit.Kind == "card" {
						badge = memory.CategoryDisplayName(hit.Category)
					}
					ui.Button("").
						Style(
							stCardInset,
							s.Justify(s.Start),
							s.Align(s.Stretch),
							s.Hover(s.BorderColor(s.Palette.BorderStrong)),
							s.When(func() bool {
								return a.memSelectedID.Get() == hit.ID && a.memSelectedKind.Get() == hit.Kind
							}, s.BorderColor(s.Palette.Accent), s.Background(s.Palette.Selection)),
						).
						OnClick(func() { a.selectMemoryHit(hit) }).
						Children(func() {
							ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
								ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(6)).Children(func() {
									ui.Row().Style(s.Align(s.Center), s.Gap(4)).Children(func() {
										if hit.Pinned {
											ui.Text("📌").Style(s.FontSize(10))
										}
										ui.Text(badge).Style(stSoftInfo)
										if hit.Kind == "card" && hit.Status != "" && hit.Status != memory.StatusActive {
											ui.Text(memory.StatusDisplayName(hit.Status)).Style(stSoftWarning)
										}
										if !hit.MCPVisible {
											ui.Text("仅本地").Style(stSoftMuted)
										}
									})
									ui.Text(formatUnixShort(hit.UpdatedAt)).Style(stMonoSmall)
								})
								ui.Text(hit.Title).Style(s.FontSize(12), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
								if hit.Snippet != "" {
									ui.Text(hit.Snippet).Style(stMonoSmall)
								}
							})
						})
				}
			})
		})
	})
}

func (a *App) memoryDetailPane() {
	ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(0, 0, 0, 12)).Children(func() {
		ui.DynamicOn(func() string {
			k := a.memSelectedKind.Get()
			id := a.memSelectedID.Get()
			c := a.memSelectedCard.Get()
			conv := a.memSelectedConv.Get()
			var flags string
			if c != nil {
				flags = fmt.Sprintf("%v-%v-%s-%d-%d-%s-%d", c.Pinned, c.MCPVisible, c.Status, c.Revision, c.UpdatedAt, c.Title, len(c.Content))
			} else if conv != nil {
				flags = fmt.Sprintf("%v-%s-%d-%s-%d", conv.MCPVisible, conv.Workspace, conv.UpdatedAt, conv.ContentHash, len(conv.Turns))
			}
			return k + ":" + id + ":" + flags
		}, func(_ string) {
			card := a.memSelectedCard.Peek()
			conv := a.memSelectedConv.Peek()
			if card != nil {
				a.renderCardDetail(card)
				return
			}
			if conv != nil {
				a.renderConvDetail(conv)
				return
			}
			ui.Column().Style(stCard, s.Height(s.Fill), s.Align(s.Center), s.Justify(s.Center), s.Gap(8)).Children(func() {
				ui.Text("统一本地记忆中心").Style(s.FontSize(15), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
				ui.Text("从左侧选择一条记忆卡片或跨工具对话查看详情，支持 AI 提炼卡片、一键发送到终端或 MCore 对话。").Style(stMonoSmall)
				ui.Text("Claude / Codex / AGY 均已通过 mcore-cli-mesh MCP 共享当前工作区的 memory_search / memory_save / memory_timeline。").Style(stMonoSmall)
			})
		})
	})
}

func (a *App) renderCardDetail(card *memory.MemoryCard) {
	c := *card
	ui.Column().Style(stCard, s.Height(s.Fill), s.Gap(12)).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(8)).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(6), s.Wrap(true)).Children(func() {
				ui.Text(memory.CategoryDisplayName(c.Category)).Style(stSoftInfo)
				statusStyle := stSoftSuccess
				if memory.NormalizeCardStatus(c.Status) == memory.StatusPendingVerification {
					statusStyle = stSoftWarning
				} else if memory.IsInactiveStatus(c.Status) {
					statusStyle = stSoftMuted
				}
				ui.Text(memory.StatusDisplayName(c.Status)).Style(statusStyle)
				if c.Scope == memory.ScopeGlobal {
					ui.Text("全局").Style(stSoftSuccess)
				} else if c.Workspace != "" {
					ui.Text(filepath.Base(c.Workspace)).Style(stSoftMuted)
				}
				if c.MCPVisible {
					ui.Text("MCP 可召回").Style(stSoftSuccess)
				} else {
					ui.Text("仅本地可见").Style(stSoftMuted)
				}
			})
			meta := fmt.Sprintf("来源: %s · r%d · %s", c.CreatedBy, max(c.Revision, 1), formatUnixShort(c.UpdatedAt))
			if len(c.ContentSHA256) >= 8 {
				meta += " · #" + c.ContentSHA256[:8]
			}
			ui.Text(meta).Style(stMonoSmall)
		})

		ui.Text(c.Title).Style(s.FontSize(16), s.FontWeight(s.Bold), s.TextColor(s.Palette.Text))
		if c.VaultPath != "" {
			ui.Text("Markdown: memory-vault/" + c.VaultPath).Style(stMonoSmall)
		}

		// Lifecycle status quick switcher
		ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Align(s.Center), s.Gap(4)).Children(func() {
			ui.Text("状态:").Style(stMonoSmall)
			for _, stItem := range []struct{ id, label string }{
				{memory.StatusActive, "生效中"},
				{memory.StatusPendingVerification, "待验证"},
				{memory.StatusOutdated, "已过时"},
				{memory.StatusArchived, "已归档"},
			} {
				sid := stItem.id
				isCur := memory.NormalizeCardStatus(c.Status) == sid
				btnStyle := stGhostBtn
				if isCur {
					btnStyle = stNavActiveInk
				}
				ui.Button(stItem.label).
					Style(btnStyle, s.Padding(2, 8)).
					OnClick(func() {
						if updated, err := a.memEngine.SetCardStatus(c.ID, sid); err == nil {
							cp := updated
							a.memSelectedCard.Set(&cp)
							a.refreshMemoryView()
							a.toast("状态已切换为: " + memory.StatusDisplayName(sid))
						} else {
							a.toast("更新状态失败: " + err.Error())
						}
					})
			}
		})

		// Action toolbar
		ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Gap(6)).Children(func() {
			pinLabel := "📌 置顶"
			if c.Pinned {
				pinLabel = "取消置顶"
			}
			ui.Button(pinLabel).Style(stRowBtn).OnClick(func() {
				if updated, err := a.memEngine.ToggleCardPin(c.ID); err == nil {
					cp := updated
					a.memSelectedCard.Set(&cp)
					a.refreshMemoryView()
				} else {
					a.toast("操作失败: " + err.Error())
				}
			})
			mcpLabel := "开放给 MCP"
			if c.MCPVisible {
				mcpLabel = "对 MCP 隐藏"
			}
			ui.Button(mcpLabel).Style(stRowBtn).OnClick(func() {
				if updated, err := a.memEngine.SetCardMCPVisible(c.ID, !c.MCPVisible); err == nil {
					cp := updated
					a.memSelectedCard.Set(&cp)
					a.refreshMemoryView()
				} else {
					a.toast("更新 MCP 可见性失败: " + err.Error())
				}
			})
			ui.Button("⚡ 贴到终端").Style(stRowBtn).OnClick(func() {
				a.pasteMemoryDraftToActiveTerminal(c.Title + ": " + c.Content)
			})
			ui.Button("💬 发到对话").Style(stRowBtn).OnClick(func() {
				a.sendMemoryToMCoreChat(formatCardMarkdown(&c))
			})
			ui.Button("复制 MD").Style(stRowBtn).OnClick(func() {
				a.copyTextToClipboard(formatCardMarkdown(&c))
			})
			ui.Button("删除").Style(stGhostBtn, s.TextColor(s.Palette.Danger)).OnClick(func() {
				if err := a.memEngine.DeleteCard(c.ID); err != nil {
					a.toast("删除失败: " + err.Error())
					return
				}
				a.memSelectedKind.Set("")
				a.memSelectedID.Set("")
				a.memSelectedCard.Set(nil)
				a.refreshMemoryView()
				a.toast("已删除记忆卡片")
			})
		})

		if len(c.Tags) > 0 {
			ui.Row().Style(s.Wrap(true), s.Gap(4)).Children(func() {
				for _, tag := range c.Tags {
					ui.Text("#" + tag).Style(stSoftMuted)
				}
			})
		}

		ui.ScrollView().Style(s.Width(s.Fill), s.Grow(1)).Children(func() {
			ui.Box().Style(stCardInset).Children(func() {
				ui.Text(c.Content).Style(s.FontSize(13), s.TextColor(s.Palette.Text))
			})
		})
	})
}

func (a *App) renderConvDetail(conv *memory.ConversationRecord) {
	c := *conv
	ui.Column().Style(stCard, s.Height(s.Fill), s.Gap(10)).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(8)).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(6), s.Wrap(true)).Children(func() {
				ui.Text(memory.SourceDisplayName(c.Source)).Style(stSoftInfo)
				if c.Workspace != "" {
					ui.Text(filepath.Base(c.Workspace)).Style(stSoftMuted)
				}
				if c.MCPVisible {
					ui.Text("MCP 可召回").Style(stSoftSuccess)
				} else {
					ui.Text("仅本地可见").Style(stSoftMuted)
				}
			})
			ui.Text(fmt.Sprintf("%d 轮 · %s", len(c.Turns), formatUnixShort(c.UpdatedAt))).Style(stMonoSmall)
		})

		ui.Text(c.Title).Style(s.FontSize(15), s.FontWeight(s.Bold), s.TextColor(s.Palette.Text))
		if c.SourceURL != "" {
			ui.Text(c.SourceURL).Style(stMonoSmall)
		}

		// Action toolbar
		ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Gap(6)).Children(func() {
			ui.Button(func() string {
				if a.memExtracting.Get() {
					return "✨ 提炼中…"
				}
				return "✨ AI 提炼卡片"
			}).
				Tooltip("使用当前配置的大模型将此对话提炼为 1~5 条长期记忆卡片（继承源对话的 MCP 可见权限）").
				Style(stInkPillBtn, s.Padding(5, 11), s.FontSize(11)).
				OnClick(a.extractCardsFromSelectedConv)

			mcpLabel := "开放给 MCP（绑定当前工作区）"
			if c.MCPVisible {
				mcpLabel = "对 MCP 隐藏"
			}
			ui.Button(mcpLabel).Style(stRowBtn).OnClick(func() {
				bindWS := ""
				if !c.MCPVisible && c.Workspace == "" {
					bindWS = a.activeWorkspaceDir()
				}
				if updated, err := a.memEngine.SetConversationMCPVisible(c.ID, !c.MCPVisible, bindWS); err == nil {
					cp := updated
					a.memSelectedConv.Set(&cp)
					a.refreshMemoryView()
				} else {
					a.toast("更新 MCP 可见性失败: " + err.Error())
				}
			})
			ui.Button("⚡ 贴到终端").Style(stRowBtn).OnClick(func() {
				lastText := c.Title
				if len(c.Turns) > 0 {
					lastText = c.Title + " — " + c.Turns[len(c.Turns)-1].Text
				}
				a.pasteMemoryDraftToActiveTerminal(lastText)
			})
			ui.Button("💬 发到对话").Style(stRowBtn).OnClick(func() {
				a.sendMemoryToMCoreChat(formatConvMarkdown(&c))
			})
			ui.Button("复制 MD").Style(stRowBtn).OnClick(func() {
				a.copyTextToClipboard(formatConvMarkdown(&c))
			})
			ui.Button("删除").Style(stGhostBtn, s.TextColor(s.Palette.Danger)).OnClick(func() {
				if err := a.memEngine.DeleteConversation(c.ID); err != nil {
					a.toast("删除失败: " + err.Error())
					return
				}
				a.memSelectedKind.Set("")
				a.memSelectedID.Set("")
				a.memSelectedConv.Set(nil)
				a.refreshMemoryView()
				a.toast("已删除对话记录")
			})
		})

		// Conversation transcript
		ui.ScrollView().Style(s.Width(s.Fill), s.Grow(1), s.Gap(8)).Children(func() {
			for _, t := range c.Turns {
				roleLabel := "用户"
				if t.Role == "assistant" {
					roleLabel = "助手"
				}
				ui.Column().Style(stCardInset, s.Gap(4)).Children(func() {
					ui.Text(roleLabel).Style(s.FontSize(11), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Accent))
					ui.Text(t.Text).Style(s.FontSize(12), s.TextColor(s.Palette.Text))
				})
			}
		})
	})
}
