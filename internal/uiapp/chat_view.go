package uiapp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/egoist/mygo/ui/markdown"

	"mcore/internal/agent"
)

// ChatItem represents one UI message item rendered in the AI Chat & Code Editing view.
type ChatItem struct {
	ID             string
	Role           string // user | assistant | tool | error
	Content        *ui.Signal[string]
	Reasoning      *ui.Signal[string]
	HasReasoning   *ui.Signal[bool]
	ThinkingActive *ui.Signal[bool]
	ShowReason     *ui.Signal[bool]
	Done           *ui.Signal[bool]
	ToolName       string
	ToolArgs       string
	IsError        *ui.Signal[bool]
	ShowToolOut    *ui.Signal[bool]
	ChangedRelPath *ui.Signal[string]
	AttachedNames  []string
	ImagePaths     []string
}

type pendingChatApproval struct {
	Req   agent.ApprovalRequest
	Reply chan bool
}

func (a *App) initChatSessions() {
	list := agent.LoadSessions(a.HomeDir)
	a.chatSessions.Set(list)
	if len(list) > 0 {
		a.loadChatSession(list[0].ID)
	}
}

func (a *App) activeChatSessionTitle() string {
	id := a.chatActiveID.Get()
	for _, sess := range a.chatSessions.Get() {
		if sess.ID == id && strings.TrimSpace(sess.Title) != "" {
			return "对话 · " + sess.Title
		}
	}
	return "对话"
}

func (a *App) newChatSession() {
	a.StopChatRun()
	a.chatActiveID.Set("")
	a.chatHistory = nil
	a.chatItems.Set(nil)
	a.chatChanges.Set(nil)
	a.chatDiffState.Set(nil)
	a.chatSelectedChange.Set(-1)
	a.chatSplitDiff.Set(false)
	a.chatAttachedFiles.Set(nil)
	a.chatDraft.Set("")
	a.toast("已新建空白对话")
}

func (a *App) loadChatSession(id string) {
	a.StopChatRun()
	for _, sess := range a.chatSessions.Peek() {
		if sess.ID != id {
			continue
		}
		a.chatActiveID.Set(sess.ID)
		a.chatHistory = append([]agent.Message(nil), sess.Messages...)
		items := make([]*ChatItem, 0, len(sess.Messages))
		for idx, m := range sess.Messages {
			if m.Role == "system" {
				continue
			}
			itemID := fmt.Sprintf("hist-%s-%d", sess.ID, idx)
			switch m.Role {
			case "user":
				var imgPaths []string
				for _, im := range m.Images {
					if im.Path != "" {
						imgPaths = append(imgPaths, im.Path)
					}
				}
				items = append(items, &ChatItem{
					ID:         itemID,
					Role:       "user",
					Content:    ui.NewSignal(m.Content),
					Done:       ui.NewSignal(true),
					ImagePaths: imgPaths,
				})
			case "tool":
				items = append(items, &ChatItem{
					ID:             itemID,
					Role:           "tool",
					ToolName:       m.ToolName,
					Content:        ui.NewSignal(m.Content),
					Done:           ui.NewSignal(true),
					IsError:        ui.NewSignal(false),
					ShowToolOut:    ui.NewSignal(false),
					ChangedRelPath: ui.NewSignal(""),
				})
			case "assistant":
				if strings.TrimSpace(m.Content) == "" && strings.TrimSpace(m.Reasoning) == "" {
					continue
				}
				items = append(items, &ChatItem{
					ID:             itemID,
					Role:           "assistant",
					Content:        ui.NewSignal(m.Content),
					Reasoning:      ui.NewSignal(m.Reasoning),
					HasReasoning:   ui.NewSignal(strings.TrimSpace(m.Reasoning) != ""),
					ThinkingActive: ui.NewSignal(false),
					ShowReason:     ui.NewSignal(false),
					Done:           ui.NewSignal(true),
				})
			}
		}
		a.chatItems.Set(items)
		a.chatChanges.Set(nil)
		a.chatDiffState.Set(nil)
		a.chatSelectedChange.Set(-1)
		a.chatSplitDiff.Set(false)
		return
	}
}

func (a *App) deleteChatSession(id string) {
	if id == "" {
		a.newChatSession()
		return
	}
	list := a.chatSessions.Peek()
	next := make([]agent.Session, 0, len(list))
	for _, s := range list {
		if s.ID != id {
			next = append(next, s)
		}
	}
	a.chatSessions.Set(next)
	_ = agent.SaveSessions(a.HomeDir, next)
	if a.chatActiveID.Peek() == id {
		if len(next) > 0 {
			a.loadChatSession(next[0].ID)
		} else {
			a.newChatSession()
		}
	}
	a.toast("已删除对话会话")
}

func (a *App) persistActiveChatSession(firstUserPrompt string) {
	id := a.chatActiveID.Peek()
	if id == "" {
		id = fmt.Sprintf("sess-%d", time.Now().UnixNano())
		a.chatActiveID.Set(id)
	}
	title := strings.TrimSpace(firstUserPrompt)
	if r := []rune(title); len(r) > 22 {
		title = string(r[:22]) + "…"
	}
	list := append([]agent.Session(nil), a.chatSessions.Peek()...)
	updated := false
	for i := range list {
		if list[i].ID == id {
			if list[i].Title == "" && title != "" {
				list[i].Title = title
			}
			list[i].Messages = append([]agent.Message(nil), a.chatHistory...)
			list[i].UpdatedAt = time.Now()
			// Move active session to front.
			cur := list[i]
			list = append([]agent.Session{cur}, append(list[:i], list[i+1:]...)...)
			updated = true
			break
		}
	}
	if !updated {
		if title == "" {
			title = "新对话"
		}
		list = append([]agent.Session{{
			ID:        id,
			Title:     title,
			Messages:  append([]agent.Message(nil), a.chatHistory...),
			UpdatedAt: time.Now(),
		}}, list...)
	}
	a.chatSessions.Set(list)
	_ = agent.SaveSessions(a.HomeDir, list)
}

// StopChatRun cancels any active streaming AI chat/agent run.
func (a *App) StopChatRun() {
	a.chatMu.Lock()
	cancel := a.chatCancel
	a.chatCancel = nil
	a.chatMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if pending := a.chatPendingApproval.Peek(); pending != nil {
		a.resolveChatApproval(false, false)
	}
	a.chatStreaming.Set(false)
	a.chatStatusLine.Set("")
}

func (a *App) resolveChatApproval(allow, enableAuto bool) {
	if enableAuto {
		a.chatAutoApprove.Set(true)
	}
	pending := a.chatPendingApproval.Peek()
	a.chatPendingApproval.Set(nil)
	if pending != nil && pending.Reply != nil {
		select {
		case pending.Reply <- allow:
		default:
		}
	}
}

func (a *App) handleDroppedChatFiles(paths []string) {
	a.chatDragOver.Set(false)
	if len(paths) == 0 {
		return
	}
	cur := append([]string(nil), a.chatAttachedFiles.Peek()...)
	added := 0
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if info, err := os.Stat(p); err != nil || info.IsDir() {
			continue
		}
		if !slices.Contains(cur, p) {
			cur = append(cur, p)
			added++
		}
	}
	if added > 0 {
		a.chatAttachedFiles.Set(cur)
		a.toast(fmt.Sprintf("已附加 %d 个文件到对话", added))
	}
}

func (a *App) pickChatFiles() {
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:      a.Window,
			Title:       "选择附加到对话的文件（代码 / 文本 / 图片）",
			DefaultPath: a.activeWorkspaceDir(),
			Multiple:    true,
		})
		if err != nil || len(paths) == 0 {
			return
		}
		a.post(func() { a.handleDroppedChatFiles(paths) })
	}()
}

func (a *App) detachFileFromChat(path string) {
	cur := a.chatAttachedFiles.Peek()
	next := make([]string, 0, len(cur))
	for _, p := range cur {
		if p != path {
			next = append(next, p)
		}
	}
	a.chatAttachedFiles.Set(next)
}

func isChatImageFile(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png", ".jpg", ".jpeg", ".webp", ".gif":
		return true
	default:
		return false
	}
}

func encodeImageDataURL(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if len(raw) > 8*1024*1024 {
		return "", fmt.Errorf("图片超过 8MB 限制")
	}
	mime := http.DetectContentType(raw)
	if !strings.HasPrefix(mime, "image/") {
		mime = "image/png"
	}
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(raw), nil
}

// SendChatDraft submits the current composer text (and any attached files) to the streaming agent.
func (a *App) SendChatDraft() {
	prompt := strings.TrimSpace(a.chatDraft.Peek())
	attached := append([]string(nil), a.chatAttachedFiles.Peek()...)
	if prompt == "" && len(attached) == 0 {
		return
	}
	if prompt == "" {
		prompt = "请帮我分析这些附加文件。"
	}
	a.chatDraft.Set("")
	a.chatAttachedFiles.Set(nil)
	a.SendChatPrompt(prompt, attached)
}

// SendChatPrompt sends prompt (with optional attached file paths) into the multi-turn agent loop.
func (a *App) SendChatPrompt(prompt string, attachedPaths []string) {
	if a.chatStreaming.Peek() {
		a.toast("正在生成回复，请等待完成或先点击停止")
		return
	}

	var (
		attachedNames []string
		imagePaths    []string
		imgAtts       []agent.ImageAttachment
		textContext   strings.Builder
	)
	for _, p := range attachedPaths {
		name := filepath.Base(p)
		attachedNames = append(attachedNames, name)
		if isChatImageFile(p) {
			if du, err := encodeImageDataURL(p); err == nil {
				imagePaths = append(imagePaths, p)
				imgAtts = append(imgAtts, agent.ImageAttachment{Path: p, Name: name, DataURL: du})
			}
			continue
		}
		if raw, err := os.ReadFile(p); err == nil {
			if len(raw) > 64*1024 {
				raw = raw[:64*1024]
			}
			fmt.Fprintf(&textContext, "<attached_file path=%q>\n%s\n</attached_file>\n\n", p, string(raw))
		}
	}

	userItem := &ChatItem{
		ID:            fmt.Sprintf("u-%d", time.Now().UnixNano()),
		Role:          "user",
		Content:       ui.NewSignal(prompt),
		Done:          ui.NewSignal(true),
		AttachedNames: attachedNames,
		ImagePaths:    imagePaths,
	}
	a.chatItems.Update(func(cur []*ChatItem) []*ChatItem {
		return append(append([]*ChatItem(nil), cur...), userItem)
	})

	modelContent := textContext.String() + prompt
	a.chatHistory = append(a.chatHistory, agent.Message{
		Role:    "user",
		Content: modelContent,
		Images:  imgAtts,
	})
	a.persistActiveChatSession(prompt)

	a.cfgMu.Lock()
	baseURL := a.cfg.BaseURL
	apiKey := a.cfg.APIKey
	sysPrompt := strings.TrimSpace(a.cfg.SystemPrompt)
	model := strings.TrimSpace(a.selectedModel.Peek())
	if model == "" {
		model = strings.TrimSpace(a.cfg.Model)
	}
	wsDir := a.cfg.WorkspaceDir
	a.cfgMu.Unlock()

	if sysPrompt == "" {
		sysPrompt = "你是 MCore 的专业 AI 编程与对话助手。你可以直接读取、搜索和编辑当前工作区的文件并运行命令验证。回答简洁清晰，修改代码前先确认上下文。"
	}
	fullSys := fmt.Sprintf("%s\n\n当前工作区目录: %s", sysPrompt, wsDir)
	if a.plugins != nil {
		if skills := strings.TrimSpace(a.plugins.SkillPrompts()); skills != "" {
			fullSys += "\n\n" + skills
		}
	}
	if editorCtx := a.buildActiveEditorContext(); editorCtx != "" {
		fullSys += "\n\n" + editorCtx
	}
	reqMsgs := make([]agent.Message, 0, len(a.chatHistory)+1)
	reqMsgs = append(reqMsgs, agent.Message{Role: "system", Content: fullSys})
	reqMsgs = append(reqMsgs, a.chatHistory...)

	ctx, cancel := context.WithCancel(context.Background())
	a.chatMu.Lock()
	a.chatCancel = cancel
	a.chatMu.Unlock()

	a.chatStreaming.Set(true)
	a.chatStatusLine.Set("连接大模型")
	a.scrollChatToBottom()

	prov := agent.NewOpenAIProvider(baseURL, apiKey, a.llmProxyFunc())
	runner := &agent.Runner{
		Provider:   prov,
		Model:      model,
		Tools:      agent.BuiltinTools(a.activeWorkspaceDir),
		RequireAsk: !a.chatAutoApprove.Peek(),
		MaxTurns:   12,
		Approve: func(actx context.Context, req agent.ApprovalRequest) (bool, error) {
			if a.chatAutoApprove.Peek() {
				return true, nil
			}
			ch := make(chan bool, 1)
			a.post(func() {
				a.chatPendingApproval.Set(&pendingChatApproval{Req: req, Reply: ch})
				a.scrollChatToBottom()
			})
			select {
			case ok := <-ch:
				return ok, nil
			case <-actx.Done():
				a.post(func() { a.chatPendingApproval.Set(nil) })
				return false, actx.Err()
			}
		},
	}

	go func() {
		var curAsst *ChatItem
		toolItems := map[string]*ChatItem{}

		produced, runErr := runner.Run(ctx, reqMsgs, func(ev agent.StreamEvent) {
			a.post(func() {
				switch ev.Kind {
				case agent.EventAssistantStart:
					if curAsst != nil {
						curAsst.ThinkingActive.Set(false)
						curAsst.Done.Set(true)
					}
					curAsst = &ChatItem{
						ID:             fmt.Sprintf("a-%d", time.Now().UnixNano()),
						Role:           "assistant",
						Content:        ui.NewSignal(""),
						Reasoning:      ui.NewSignal(""),
						HasReasoning:   ui.NewSignal(false),
						ThinkingActive: ui.NewSignal(false),
						ShowReason:     ui.NewSignal(true),
						Done:           ui.NewSignal(false),
					}
					a.chatItems.Update(func(cur []*ChatItem) []*ChatItem {
						return append(append([]*ChatItem(nil), cur...), curAsst)
					})
					a.chatStatusLine.Set("思考中")
					a.scrollChatToBottom()

				case agent.EventReasoningDelta:
					if curAsst != nil {
						curAsst.HasReasoning.Set(true)
						curAsst.ThinkingActive.Set(true)
						curAsst.Reasoning.Set(curAsst.Reasoning.Peek() + ev.Text)
						a.scrollChatToBottom()
					}

				case agent.EventTextDelta:
					if curAsst != nil {
						if curAsst.ThinkingActive.Peek() {
							curAsst.ThinkingActive.Set(false)
							curAsst.ShowReason.Set(false)
						}
						curAsst.Content.Set(curAsst.Content.Peek() + ev.Text)
						a.scrollChatToBottom()
					}

				case agent.EventToolStart:
					if curAsst != nil {
						curAsst.ThinkingActive.Set(false)
						curAsst.Done.Set(true)
					}
					if ev.ToolCall != nil {
						ti := &ChatItem{
							ID:             fmt.Sprintf("t-%s-%d", ev.ToolCall.ID, time.Now().UnixNano()),
							Role:           "tool",
							ToolName:       ev.ToolCall.Function.Name,
							ToolArgs:       ev.ToolCall.Function.Arguments,
							Content:        ui.NewSignal(""),
							Done:           ui.NewSignal(false),
							IsError:        ui.NewSignal(false),
							ShowToolOut:    ui.NewSignal(false),
							ChangedRelPath: ui.NewSignal(""),
						}
						toolItems[ev.ToolCall.ID] = ti
						a.chatItems.Update(func(cur []*ChatItem) []*ChatItem {
							return append(append([]*ChatItem(nil), cur...), ti)
						})
						a.chatStatusLine.Set(humanizeChatTool(ev.ToolCall.Function.Name, ev.ToolCall.Function.Arguments))
						a.scrollChatToBottom()
					}

				case agent.EventToolDone:
					if ev.ToolCall != nil {
						if ti, ok := toolItems[ev.ToolCall.ID]; ok && ev.ToolOutput != nil {
							ti.Content.Set(ev.ToolOutput.Content)
							ti.IsError.Set(ev.ToolOutput.IsError)
							if ev.ToolOutput.FileChange != nil {
								ti.ChangedRelPath.Set(ev.ToolOutput.FileChange.RelPath)
							}
							ti.Done.Set(true)
						}
					}

				case agent.EventFileChanged:
					if ev.FileChange != nil {
						fc := *ev.FileChange
						a.chatChanges.Update(func(cur []agent.FileChange) []agent.FileChange {
							next := append([]agent.FileChange(nil), cur...)
							for i := range next {
								if next[i].Path == fc.Path {
									fc.Before = next[i].Before
									next[i] = fc
									return next
								}
							}
							return append(next, fc)
						})
						// Auto-select latest change & refresh workspace file tree for Code Editor.
						changes := a.chatChanges.Peek()
						for i, c := range changes {
							if c.Path == fc.Path {
								a.openChatDiffIndex(i)
								break
							}
						}
						a.chatSplitDiff.Set(true)
						a.reloadWorkspaceTree()
						a.syncEditorFromAIChange(fc)
					}

				case agent.EventTurnComplete:
					if curAsst != nil {
						curAsst.ThinkingActive.Set(false)
						curAsst.Done.Set(true)
					}

				case agent.EventError:
					if curAsst != nil {
						curAsst.ThinkingActive.Set(false)
						curAsst.Done.Set(true)
					}
					if ev.Err != nil && ctx.Err() == nil {
						errItem := &ChatItem{
							ID:      fmt.Sprintf("e-%d", time.Now().UnixNano()),
							Role:    "error",
							Content: ui.NewSignal(ev.Err.Error()),
							Done:    ui.NewSignal(true),
						}
						a.chatItems.Update(func(cur []*ChatItem) []*ChatItem {
							return append(append([]*ChatItem(nil), cur...), errItem)
						})
					}
				}
			})
		})

		a.post(func() {
			if curAsst != nil {
				curAsst.ThinkingActive.Set(false)
				curAsst.Done.Set(true)
			}
			a.chatMu.Lock()
			a.chatCancel = nil
			a.chatMu.Unlock()
			a.chatStreaming.Set(false)
			a.chatStatusLine.Set("")
			if len(produced) > 0 {
				a.chatHistory = append(a.chatHistory, produced...)
				a.persistActiveChatSession(prompt)
			}
			if runErr != nil && ctx.Err() != nil {
				a.toast("已停止生成")
			}
			a.scrollChatToBottom()
		})
	}()
}

func (a *App) retryLastChatTurn() {
	if a.chatStreaming.Peek() {
		return
	}
	var lastPrompt string
	for i := len(a.chatItems.Peek()) - 1; i >= 0; i-- {
		it := a.chatItems.Peek()[i]
		if it.Role == "user" {
			lastPrompt = it.Content.Peek()
			break
		}
	}
	if lastPrompt == "" {
		return
	}
	a.SendChatPrompt(lastPrompt, nil)
}

func (a *App) openChatDiffIndex(idx int) {
	ch := a.chatChanges.Peek()
	if idx < 0 || idx >= len(ch) {
		return
	}
	fc := ch[idx]
	a.chatSelectedChange.Set(idx)
	lang := editor.LanguageFor(filepath.Base(fc.RelPath))
	before := editor.NewBuffer(fc.Before)
	after := editor.NewBuffer(fc.After)
	if lang != nil {
		before.SetLanguage(lang)
		after.SetLanguage(lang)
	}
	a.chatDiffState.Set(&editor.DiffState{
		Old:         before,
		New:         after,
		Wrap:        a.editorSoftWrap.Peek(),
		HunkActions: true,
	})
}

func (a *App) openChatDiffByRelPath(rel string) {
	for i, fc := range a.chatChanges.Peek() {
		if fc.RelPath == rel {
			a.openChatDiffIndex(i)
			a.chatSplitDiff.Set(true)
			return
		}
	}
}

func (a *App) sendChatDiffFeedback() {
	note := strings.TrimSpace(a.chatDiffNoteInput.Peek())
	ch := a.chatChanges.Peek()
	idx := a.chatSelectedChange.Peek()
	if idx < 0 || idx >= len(ch) {
		return
	}
	fc := ch[idx]
	if note == "" {
		note = "请审查并进一步优化这处改动"
	}
	msg := fmt.Sprintf("针对文件 `%s` 的修改意见：\n%s", fc.RelPath, note)
	a.chatDiffNoteInput.Set("")
	cur := strings.TrimSpace(a.chatDraft.Peek())
	if cur != "" {
		a.chatDraft.Set(cur + "\n\n" + msg)
	} else {
		a.chatDraft.Set(msg)
	}
	a.toast("已将 Diff 批注填入对话输入框")
}

func (a *App) scrollChatToBottom() {
	if a.chatScroll == nil {
		return
	}
	maxY := a.chatScroll.MaxY()
	if maxY <= 0 {
		return
	}
	if maxY-a.chatScroll.Y() < 160 || a.chatScroll.Y() == 0 {
		a.chatScroll.ScrollTo(0, maxY)
	}
}

func (a *App) chatView() {
	ui.Column().
		Style(stPane).
		OnFileDragOver(func(over bool) { a.chatDragOver.Set(over) }).
		OnFileDrop(a.handleDroppedChatFiles).
		Children(func() {
			a.topBar(a.activeChatSessionTitle, func() {
				ui.Button("+ 新建对话").
					Style(stInkPillBtn).
					OnClick(a.newChatSession)

				ui.Show(func() bool { return len(a.chatChanges.Get()) > 0 || a.chatSplitDiff.Get() }, func() {
					ui.Button(func() string {
						if a.chatSplitDiff.Get() {
							return "收起 Diff"
						}
						return fmt.Sprintf("分屏 Diff (%d)", len(a.chatChanges.Get()))
					}).
						Style(stRowBtn).
						OnClick(func() { a.chatSplitDiff.Set(!a.chatSplitDiff.Peek()) })
				})

				ui.Show(func() bool { return a.chatActiveID.Get() != "" }, func() {
					ui.Button("删除会话").
						Style(stGhostBtn).
						OnClick(func() { a.deleteChatSession(a.chatActiveID.Peek()) })
				})

				ui.Button("配置大模型").
					Style(stGhostBtn).
					OnClick(func() { a.activeNav.Set(NavSettings) })
			})

			// Session History Pill Strip (when multiple sessions exist).
			ui.Show(func() bool { return len(a.chatSessions.Get()) > 0 }, func() {
				ui.Row().Style(
					s.Width(s.Fill),
					s.Padding(6, 16),
					s.Gap(6),
					s.Wrap(true),
					s.Align(s.Center),
					s.Background(s.Palette.Background),
					s.BorderWidth(0, 0, 1, 0),
					s.BorderColor(s.Palette.Border),
				).Children(func() {
					ui.Text("历史会话").Style(stMuted)
					ui.DynamicOn(func() string {
						var b strings.Builder
						for _, sess := range a.chatSessions.Get() {
							fmt.Fprintf(&b, "%s:%s|", sess.ID, sess.Title)
						}
						b.WriteString(a.chatActiveID.Get())
						return b.String()
					}, func(_ string) {
						activeID := a.chatActiveID.Peek()
						sessions := a.chatSessions.Peek()
						limit := min(len(sessions), 8)
						for i := 0; i < limit; i++ {
							sess := sessions[i]
							ui.Button(sess.Title).
								Style(
									stPillBtn,
									s.When(func() bool { return activeID == sess.ID },
										s.Background(s.Palette.Selection),
										s.BorderColor(s.Palette.Accent),
										s.FontWeight(s.Semibold),
									),
								).
								OnClick(func() { a.loadChatSession(sess.ID) })
						}
					})
				})
			})

			// Main body: Full-width chat OR Split(chat | live Diff review)
			ui.Box().Style(s.Width(s.Fill), s.Grow(1)).Children(func() {
				ui.Show(a.chatSplitDiff,
					func() {
						ui.Split(a.chatDiffSplitPos, a.chatColumnBody, a.chatDiffReviewPane).
							Reset(540).
							Style(stFill)
					},
					a.chatColumnBody,
				)
			})
		})
}

func (a *App) chatColumnBody() {
	ui.Column().Style(stFill).Children(func() {
		ui.ScrollView().
			TrackScroll(a.chatScroll).
			Style(s.Width(s.Fill), s.Grow(1), s.Padding(20, 24), s.Align(s.Center)).
			Children(func() {
				ui.Column().Style(s.Width(s.Fill), s.MaxWidth(820), s.Gap(18)).Children(func() {
					// Clean welcoming empty state.
					ui.Show(func() bool { return len(a.chatItems.Get()) == 0 }, func() {
						ui.Column().Style(s.Width(s.Fill), s.Padding(64, 0, 20, 0), s.Align(s.Center), s.Gap(16)).Children(func() {
							ui.Row().Style(s.Align(s.Center), s.Gap(10)).Children(func() {
								ui.Icon(mcoreLogo).Label("MCore").Style(s.Height(28), s.Width(28), s.TextColor(s.Palette.Accent))
								ui.Text("MCore 大模型对话").Style(s.FontSize(18), s.FontWeight(s.Bold))
							})
							ui.Text("免登录直连你的 OpenAI / DeepSeek / Ollama 网关，支持直接读写工作区代码、运行命令并分屏审查 Diff").Style(stMuted)
							ui.Row().Style(s.Gap(8), s.Wrap(true), s.Justify(s.Center)).Children(func() {
								ui.Button("分析当前项目结构").Style(stRowBtn).OnClick(func() {
									a.SendChatPrompt("帮我浏览并梳理当前工作区的项目目录结构与核心模块。", nil)
								})
								ui.Button("代码审查与优化建议").Style(stRowBtn).OnClick(func() {
									a.SendChatPrompt("请检查当前工作区主要代码文件，给出关键优化与潜在 Bug 建议。", nil)
								})
								ui.Button("去代码编辑器查看").Style(stRowBtn).OnClick(func() {
									a.activeNav.Set(NavCode)
								})
							})
						})
					})

					ui.For(a.chatItems, func(it *ChatItem) string { return it.ID }, func(it *ChatItem) {
						item := it
						switch item.Role {
						case "user":
							ui.Row().Style(s.Width(s.Fill), s.Justify(s.End)).Children(func() {
								ui.Column().Style(stUserBubble).Children(func() {
									if len(item.AttachedNames) > 0 {
										ui.Row().Style(s.Gap(6), s.Wrap(true)).Children(func() {
											for _, name := range item.AttachedNames {
												ui.Badge("📎 " + name)
											}
										})
									}
									if len(item.ImagePaths) > 0 {
										ui.Row().Style(s.Gap(8), s.Wrap(true)).Children(func() {
											for _, p := range item.ImagePaths {
												if src := a.loadImageSourceCached(p); src != nil {
													imgSrc := src
													ui.Image(func() ui.ImageSource { return imgSrc }).Style(s.Width(160), s.Height(160), s.Radius(8))
												}
											}
										})
									}
									ui.Text(item.Content).Style(s.FontSize(14), s.TextColor(s.Palette.Text))
								})
							})

						case "tool":
							ui.Column().Style(stToolRow).Children(func() {
								ui.Row().Style(s.Gap(8), s.Align(s.Center), s.Width(s.Fill), s.Justify(s.SpaceBetween)).Children(func() {
									ui.Row().Style(s.Gap(8), s.Align(s.Center), s.Grow(1)).Children(func() {
										ui.Show(func() bool { return !item.Done.Get() }, func() {
											ui.Spinner().Style(s.Width(13), s.Height(13))
										})
										ui.Text(humanizeChatTool(item.ToolName, item.ToolArgs)).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text), s.NoWrap(true))
									})
									ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
										ui.Show(func() bool { return item.ChangedRelPath.Get() != "" }, func() {
											ui.Button("查看 Diff").
												Style(stGhostBtn).
												OnClick(func() {
													if a.activeNav.Peek() == NavCode {
														a.openCodeDiffByRelPath(item.ChangedRelPath.Peek())
													} else {
														a.openChatDiffByRelPath(item.ChangedRelPath.Peek())
													}
												})
										})
										ui.Text(func() string {
											if !item.Done.Get() {
												return "执行中"
											}
											if item.IsError.Get() {
												return "失败"
											}
											return "完成"
										}).Style(stMuted)
									})
								})
								ui.Collapsible("查看输出详情", item.ShowToolOut, func() {
									ui.Text(item.Content).Style(stMonoSmall)
								})
							})

						case "error":
							ui.Column().Style(stErrorBanner).Children(func() {
								ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
									ui.Text(item.Content).Style(s.FontSize(13), s.TextColor(s.Palette.Danger), s.Grow(1))
									ui.Button("重试").Style(stRowBtn).OnClick(a.retryLastChatTurn)
								})
							})

						default: // assistant
							ui.Column().Style(stAsstBlock).Children(func() {
								ui.Show(item.HasReasoning, func() {
									ui.Show(item.ThinkingActive,
										func() {
											ui.Column().Style(stToolRow, s.Gap(6)).Children(func() {
												ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
													ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
														ui.Spinner().Style(s.Width(13), s.Height(13))
														ui.Text("正在深度思考…").Style(s.FontSize(12), s.FontWeight(s.Medium))
													})
													ui.Button(func() string {
														if item.ShowReason.Get() {
															return "收起"
														}
														return "展开"
													}).Style(stGhostBtn).OnClick(func() {
														item.ShowReason.Set(!item.ShowReason.Peek())
													})
												})
												ui.Show(item.ShowReason, func() {
													ui.Text(item.Reasoning).Style(stMuted)
												})
											})
										},
										func() {
											ui.Collapsible("思考过程", item.ShowReason, func() {
												ui.Box().Style(stToolRow).Children(func() {
													ui.Text(item.Reasoning).Style(stMuted)
												})
											})
										},
									)
								})

								ui.Show(func() bool { return !item.Done.Get() && item.Content.Get() == "" && !item.HasReasoning.Get() }, func() {
									ui.Row().Style(s.Gap(8), s.Align(s.Center), s.Padding(4, 0)).Children(func() {
										ui.Spinner().Style(s.Width(14), s.Height(14))
										ui.Text(func() string {
											if st := a.chatStatusLine.Get(); st != "" {
												return st + "…"
											}
											return "思考中…"
										}).Style(stMuted)
									})
								})

								ui.Show(func() bool { return item.Content.Get() != "" }, func() {
									markdown.Stream(item.Content, item.Done, &a.chatMDOpts)
								})

								ui.Show(func() bool { return item.Done.Get() && item.Content.Get() != "" }, func() {
									ui.Row().Style(s.Gap(4), s.Padding(2, 0, 0, 0)).Children(func() {
										ui.Button("复制").Style(stGhostBtn).OnClick(func() {
											a.copyTextToClipboard(item.Content.Peek())
										})
										ui.Button("重试").Style(stGhostBtn).OnClick(a.retryLastChatTurn)
									})
								})
							})
						}
					})
				})
			})

		// Inline Tool Approval Prompt when "需确认" mode is active.
		ui.Show(func() bool { return a.chatPendingApproval.Get() != nil }, func() {
			ui.Box().Style(s.Width(s.Fill), s.Padding(0, 22, 6, 22), s.Align(s.Center)).Children(func() {
				ui.Row().Style(stWarningBanner, s.MaxWidth(780), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(8)).Children(func() {
					ui.Column().Style(s.Grow(1), s.Gap(2)).Children(func() {
						ui.Text(func() string {
							if p := a.chatPendingApproval.Get(); p != nil {
								return "等待确认执行: " + p.Req.Summary
							}
							return ""
						}).Style(s.FontSize(12), s.FontWeight(s.Semibold))
						ui.Text("修改工作区文件或执行本地命令前需要你的许可").Style(stMuted)
					})
					ui.Row().Style(s.Gap(6)).Children(func() {
						ui.Button("拒绝").Style(stRowBtn).OnClick(func() { a.resolveChatApproval(false, false) })
						ui.Button("本次全自动").Style(stRowBtn).OnClick(func() { a.resolveChatApproval(true, true) })
						ui.PrimaryButton("允许执行").Style(s.Padding(4, 12), s.Radius(6), s.FontSize(11)).OnClick(func() { a.resolveChatApproval(true, false) })
					})
				})
			})
		})

		// Drag-over visual drop zone feedback.
		ui.Show(a.chatDragOver, func() {
			ui.Box().Style(s.Width(s.Fill), s.Padding(0, 22, 6, 22), s.Align(s.Center)).Children(func() {
				ui.Box().Style(stDropOverlay, s.MaxWidth(780)).Children(func() {
					ui.Text("松开鼠标即可将代码 / 文本 / 图片文件附加到对话").
						Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(s.Palette.Accent))
				})
			})
		})

		// Floating Composer Card.
		ui.Column().Style(s.Width(s.Fill), s.Padding(6, 22, 16, 22), s.Align(s.Center), s.Gap(6)).Children(func() {
			ui.Show(func() bool { return len(a.chatAttachedFiles.Get()) > 0 }, func() {
				ui.Row().Style(s.Width(s.Fill), s.MaxWidth(780), s.Gap(6), s.Wrap(true), s.Align(s.Center)).Children(func() {
					ui.DynamicOn(func() string {
						return strings.Join(a.chatAttachedFiles.Get(), "|")
					}, func(_ string) {
						for _, p := range a.chatAttachedFiles.Peek() {
							fp := p
							icon := "📄"
							if isChatImageFile(fp) {
								icon = "🖼"
							}
							ui.Button(icon+" "+filepath.Base(fp)+" ×").
								Tooltip(fp).
								Style(stPillBtn).
								OnClick(func() { a.detachFileFromChat(fp) })
						}
					})
				})
			})

			ui.Column().Style(stComposerCard, s.MaxWidth(780)).Children(func() {
				ui.TextArea(a.chatDraft).
					Lines(2, 6).
					Placeholder("输入编程或对话指令（如：帮我重构某个文件、查 Bug、写测试），或直接拖入代码/图片…").
					OnSubmit(a.SendChatDraft).
					Label("对话输入框").
					Style(s.Width(s.Fill), s.MinHeight(46), s.Background(s.Transparent), s.BorderWidth(0))

				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8), s.Wrap(true)).Children(func() {
					ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
						ui.Button("+ 附件").
							Tooltip("附加代码、文本或图片文件到本轮对话（也可直接拖入窗口）").
							Style(stRowBtn).
							OnClick(a.pickChatFiles)

						ui.Button(func() string {
							if a.chatAutoApprove.Get() {
								return "⚡ 自动执行"
							}
							return "需确认修改"
						}).
							Tooltip("切换文件读写/命令执行是否自动放行，还是每次询问确认").
							Style(
								stPillBtn,
								s.When(func() bool { return a.chatAutoApprove.Get() },
									s.Background(s.Palette.Selection),
									s.BorderColor(s.Palette.Accent),
									s.FontWeight(s.Semibold),
								),
							).
							OnClick(func() {
								next := !a.chatAutoApprove.Peek()
								a.chatAutoApprove.Set(next)
								if next {
									a.toast("对话编辑已切换为自动执行模式")
								} else {
									a.toast("对话编辑已切换为需确认模式")
								}
							})
					})

					ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
						ui.Show(func() bool { return len(a.chatModels.Get()) > 0 }, func() {
							ui.Select(a.selectedModel, a.chatModels).
								Label("选择对话模型").
								Style(s.MinWidth(160), s.MaxWidth(240), s.Radius(8))
						})
						ui.Show(a.chatStreaming,
							func() {
								ui.Button("停止").Style(s.Radius(8), s.Padding(5, 14), s.TextColor(s.Palette.Danger), s.BorderColor(s.Palette.Danger)).OnClick(a.StopChatRun)
							},
							func() {
								ui.PrimaryButton("发送").
									Style(s.Radius(8), s.Padding(5, 16)).
									OnClick(a.SendChatDraft)
							},
						)
					})
				})
			})
		})
	})
}

func (a *App) chatDiffReviewPane() {
	ui.Column().Style(
		stPane,
		s.BorderWidth(0, 0, 0, 1),
		s.BorderColor(s.Palette.Border),
	).Children(func() {
		ui.Row().Style(
			s.Width(s.Fill),
			s.Padding(10, 12),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
			s.BorderWidth(0, 0, 1, 0),
			s.BorderColor(s.Palette.Border),
		).Children(func() {
			ui.Text("代码改动 Diff 审查").Style(stSectionH)
			ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
				ui.Badge(func() string { return fmt.Sprintf("%d 个文件", len(a.chatChanges.Get())) })
				ui.Button("在编辑器打开").
					Style(stGhostBtn).
					Disabled(func() bool {
						idx := a.chatSelectedChange.Get()
						ch := a.chatChanges.Get()
						return idx < 0 || idx >= len(ch)
					}).
					OnClick(func() {
						idx := a.chatSelectedChange.Peek()
						ch := a.chatChanges.Peek()
						if idx >= 0 && idx < len(ch) {
							a.OpenFileInEditor(ch[idx].Path)
							a.activeNav.Set(NavCode)
						}
					})
			})
		})

		ui.Show(func() bool { return len(a.chatChanges.Get()) == 0 }, func() {
			ui.Column().Style(s.Width(s.Fill), s.Grow(1), s.Align(s.Center), s.Justify(s.Center), s.Padding(20)).Children(func() {
				ui.Text("本轮对话暂无文件修改").Style(stMuted)
			})
		}, func() {
			ui.Row().Style(s.Width(s.Fill), s.Padding(8, 10), s.Gap(6), s.Wrap(true)).Children(func() {
				ui.DynamicOn(func() string {
					ch := a.chatChanges.Get()
					return fmt.Sprintf("%d:%d", len(ch), a.chatSelectedChange.Get())
				}, func(_ string) {
					sel := a.chatSelectedChange.Peek()
					for idx, fc := range a.chatChanges.Peek() {
						i := idx
						name := fc.RelPath
						if i == sel {
							ui.PrimaryButton(name).Style(s.Padding(3, 9), s.Radius(6), s.FontSize(11)).OnClick(func() { a.openChatDiffIndex(i) })
						} else {
							ui.Button(name).Style(stRowBtn).OnClick(func() { a.openChatDiffIndex(i) })
						}
					}
				})
			})

			ui.Box().Style(s.Width(s.Fill), s.Grow(1)).Children(func() {
				ui.Show(func() bool { return a.chatDiffState.Get() != nil }, func() {
					ui.DynamicOn(func() *editor.DiffState { return a.chatDiffState.Get() }, func(ds *editor.DiffState) {
						if ds != nil {
							editor.DiffView(ds).Style(stFill)
						}
					})
				})
			})

			ui.Row().Style(
				s.Width(s.Fill),
				s.Padding(8, 10),
				s.Gap(6),
				s.BorderWidth(1, 0, 0, 0),
				s.BorderColor(s.Palette.Border),
			).Children(func() {
				ui.TextInput(a.chatDiffNoteInput).
					Placeholder("针对这处改动写下修改意见，直接发回对话…").
					OnSubmit(a.sendChatDiffFeedback).
					Label("Diff 批注").
					Style(s.Grow(1))
				ui.PrimaryButton("发回修改").Style(s.Padding(5, 12), s.Radius(7), s.FontSize(12)).OnClick(a.sendChatDiffFeedback)
			})
		})
	})
}

func humanizeChatTool(name, rawArgs string) string {
	var m map[string]any
	_ = json.Unmarshal([]byte(rawArgs), &m)
	str := func(k string) string {
		if v, ok := m[k].(string); ok {
			return strings.TrimSpace(v)
		}
		return ""
	}
	switch name {
	case "list_dir":
		p := str("path")
		if p == "" {
			p = "."
		}
		return "浏览目录 " + p
	case "read_file":
		return "读取 " + str("path")
	case "grep_search":
		return "搜索代码 “" + str("query") + "”"
	case "write_file":
		return "写入文件 " + str("path")
	case "edit_file":
		return "修改文件 " + str("path")
	case "run_command":
		cmd := str("command")
		if r := []rune(cmd); len(r) > 42 {
			cmd = string(r[:42]) + "…"
		}
		return "运行命令 " + cmd
	default:
		return name
	}
}
