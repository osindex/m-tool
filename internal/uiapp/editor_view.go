package uiapp

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"mcore/internal/agent"
)

// FileNode represents a file or folder in the workspace tree.
type FileNode struct {
	Path  string
	Name  string
	IsDir bool
	Kids  []*FileNode
}

func (a *App) reloadWorkspaceTree() {
	root := a.activeWorkspaceDir()
	if root == "" {
		a.fileTreeRoots.Set(nil)
		return
	}
	a.fileTreeRoots.Set(buildFileTree(root, 0, 3))
}

func buildFileTree(dir string, depth, maxDepth int) []*FileNode {
	if depth > maxDepth {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var dirs, files []*FileNode
	for _, e := range entries {
		name := e.Name()
		if name == ".git" || name == "node_modules" || name == ".mygo" || name == "build" || name == "dist" || name == "vendor" {
			continue
		}
		full := filepath.Join(dir, name)
		n := &FileNode{
			Path:  full,
			Name:  name,
			IsDir: e.IsDir(),
		}
		if e.IsDir() {
			n.Kids = buildFileTree(full, depth+1, maxDepth)
			dirs = append(dirs, n)
		} else {
			files = append(files, n)
		}
		if len(dirs)+len(files) >= 120 {
			break
		}
	}
	sort.Slice(dirs, func(i, j int) bool { return strings.ToLower(dirs[i].Name) < strings.ToLower(dirs[j].Name) })
	sort.Slice(files, func(i, j int) bool { return strings.ToLower(files[i].Name) < strings.ToLower(files[j].Name) })
	return append(dirs, files...)
}

// confirmDiscardDirtyEditor guards against silently discarding unsaved edits in either a scratch
// document or an open file. When the current buffer is modified, the first attempt warns the user
// and sets a 4-second confirmation window for the same actionKey; repeating the same action confirms.
func (a *App) confirmDiscardDirtyEditor(actionKey, actionLabel string) bool {
	cur := a.editorState.Peek()
	if cur == nil || cur.Buffer == nil || !cur.Buffer.Modified() {
		a.editorDiscardConfirm = time.Time{}
		a.editorDiscardKey = ""
		return true
	}
	if time.Now().After(a.editorDiscardConfirm) || a.editorDiscardKey != actionKey {
		a.editorDiscardConfirm = time.Now().Add(4 * time.Second)
		a.editorDiscardKey = actionKey
		a.toast("当前文档有未保存修改：请先按 Ctrl+S 保存，或在 4 秒内再次" + actionLabel + "确认丢弃")
		return false
	}
	a.editorDiscardConfirm = time.Time{}
	a.editorDiscardKey = ""
	return true
}

// OpenFileInEditor loads a local file into the syntax-highlighted code editor with soft word-wrap.
// Returns true if the file was opened, or false if blocked (e.g. unsaved edits confirmation or error).
func (a *App) OpenFileInEditor(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	if info.Size() > 2*1024*1024 {
		a.toast("文件超过 2MB，暂不支持在内置编辑器打开")
		return false
	}
	if !a.confirmDiscardDirtyEditor("open:"+path, "打开 "+filepath.Base(path)) {
		return false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		a.toast(err.Error())
		return false
	}
	text := string(data)
	buf := editor.NewBuffer(text)
	if lang := editor.LanguageFor(filepath.Base(path)); lang != nil {
		buf.SetLanguage(lang)
	}
	a.editorSaved = text
	a.editorScratchName.Set("")
	a.editorScratchLang.Set("")
	a.selectedFile.Set(path)
	a.treeSelectedFile.Set(path)
	a.diffState.Set(nil)
	a.editorState.Set(&editor.State{
		Buffer:     buf,
		SoftWrap:   a.editorSoftWrap.Peek(),
		WrapGuides: []int{100},
	})
	return true
}

type scratchLangOption struct {
	Ext   string
	Label string
}

var scratchLangOptions = []scratchLangOption{
	{Ext: "", Label: "纯文本"},
	{Ext: "json", Label: "JSON"},
	{Ext: "md", Label: "Markdown"},
	{Ext: "go", Label: "Go"},
	{Ext: "py", Label: "Python"},
	{Ext: "js", Label: "JS/TS"},
	{Ext: "sql", Label: "SQL"},
	{Ext: "yaml", Label: "YAML"},
}

// NewScratchDocument opens a fresh untitled temporary buffer in the code editor so users can
// draft, format, search/replace, or diff text without creating a file on disk first.
// If the current buffer (scratch or file-backed) has unsaved edits, requires a second click within 4s.
func (a *App) NewScratchDocument() {
	if !a.confirmDiscardDirtyEditor("new-scratch", "点击「+ 新建空白文档」") {
		return
	}
	a.editorScratchSeq++
	name := fmt.Sprintf("未命名-%d", a.editorScratchSeq)
	buf := editor.NewBuffer("")
	a.editorSaved = ""
	a.selectedFile.Set("")
	a.editorScratchName.Set(name)
	a.editorScratchLang.Set("")
	a.diffState.Set(nil)
	a.editorState.Set(&editor.State{
		Buffer:     buf,
		SoftWrap:   a.editorSoftWrap.Peek(),
		WrapGuides: []int{100},
	})
	a.codeTab.Set(0)
	a.toast("已新建临时空白文档: " + name + "（支持直接编辑、查找替换，按 Ctrl+S 可另存为文件）")
}

// SetScratchLanguage switches syntax highlighting on the current untitled scratch document.
func (a *App) SetScratchLanguage(ext string) {
	ext = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(ext)), ".")
	st := a.editorState.Peek()
	if st == nil || st.Buffer == nil {
		return
	}
	if ext == "" {
		st.Buffer.SetLanguage(nil)
	} else {
		st.Buffer.SetLanguage(editor.LanguageFor("scratch." + ext))
	}
	a.editorScratchLang.Set(ext)
	st.Refresh()
}

// OpenEditorFind opens the editor's native inline Find (or Find & Replace) bar for either the
// code editor or active Diff view.
func (a *App) OpenEditorFind(replace bool) {
	cmd := editor.Find
	if replace {
		cmd = editor.FindReplace
	}
	if a.codeTab.Peek() == 1 {
		if ds := a.diffState.Peek(); ds != nil {
			ds.Run(cmd)
			return
		}
	}
	st := a.editorState.Peek()
	if st == nil {
		a.NewScratchDocument()
		st = a.editorState.Peek()
	}
	if st == nil {
		return
	}
	a.codeTab.Set(0)
	st.Run(cmd)
}

// toggleEditorSoftWrap switches line wrapping live for both the code editor and Diff view.
func (a *App) toggleEditorSoftWrap() {
	next := !a.editorSoftWrap.Peek()
	a.editorSoftWrap.Set(next)
	if st := a.editorState.Peek(); st != nil {
		cp := *st
		cp.SoftWrap = next
		a.editorState.Set(&cp)
	}
	if ds := a.diffState.Peek(); ds != nil {
		cp := *ds
		cp.Wrap = next
		a.diffState.Set(&cp)
	}
	if next {
		a.toast("已开启自动换行")
	} else {
		a.toast("已关闭自动换行（允许横向滚动）")
	}
}

// buildActiveEditorContext returns live context (file path, unsaved buffer contents, and
// current selection) for the file open in the Code Editor when editor↔chat linkage is active.
func (a *App) buildActiveEditorContext() string {
	if !a.codeLinkChat.Peek() {
		return ""
	}
	// Auto-link whenever user is on the Code Editor view (or explicitly opened a file & kept linkage on).
	if a.activeNav.Peek() != NavCode {
		return ""
	}
	path := a.selectedFile.Peek()
	st := a.editorState.Peek()
	if st == nil || st.Buffer == nil {
		return ""
	}
	if path == "" && strings.TrimSpace(a.editorScratchName.Peek()) == "" {
		return ""
	}

	rel := path
	if path == "" {
		rel = a.editorScratchName.Peek() + " (未保存临时文档)"
	} else if ws := a.activeWorkspaceDir(); ws != "" {
		if r, err := filepath.Rel(ws, path); err == nil && !strings.HasPrefix(r, "..") {
			rel = filepath.ToSlash(r)
		}
	}

	var curBuf bytes.Buffer
	_, _ = st.Buffer.WriteTo(&curBuf)
	content := curBuf.String()
	truncated := false
	if len(content) > 48*1024 {
		content = content[:48*1024]
		truncated = true
	}

	var b strings.Builder
	if path == "" {
		fmt.Fprintf(&b, "【代码编辑器实时联动上下文】\n用户当前正在左侧代码编辑器中编辑临时空白文档 `%s`（尚未保存到磁盘，请直接在回复中给出修改建议或完整文本，不要直接调用 edit_file 修改该虚拟名称）。\n", rel)
	} else {
		fmt.Fprintf(&b, "【代码编辑器实时联动上下文】\n用户当前正在左侧代码编辑器中打开文件 `%s`（修改该文件时请直接调用 edit_file 或 write_file，编辑器会自动热更新并展示 Diff）。\n", rel)
		if content != a.editorSaved {
			b.WriteString("注意：编辑器中有尚未保存到磁盘的本地改动，下方内容为编辑器当前最新内容。\n")
		}
	}
	if sel := strings.TrimSpace(st.SelectedText()); sel != "" {
		if len(sel) > 8*1024 {
			sel = sel[:8*1024]
		}
		fmt.Fprintf(&b, "<selected_code file=%q>\n%s\n</selected_code>\n", rel, sel)
	}
	fmt.Fprintf(&b, "<active_editor_file path=%q truncated=%v>\n%s\n</active_editor_file>", rel, truncated, content)
	return b.String()
}

// syncEditorFromAIChange synchronizes the Code Editor & its Diff view whenever the AI agent
// creates or modifies a file via write_file / edit_file.
func (a *App) syncEditorFromAIChange(fc agent.FileChange) {
	cur := a.selectedFile.Peek()
	sameFile := cur != "" && strings.EqualFold(filepath.Clean(cur), filepath.Clean(fc.Path))
	inCodeView := a.activeNav.Peek() == NavCode

	if sameFile || inCodeView {
		// Never discard an unsaved dirty scratch buffer when an AI turn touches an unrelated workspace file.
		dirtyScratch := cur == "" && func() bool {
			st := a.editorState.Peek()
			return st != nil && st.Buffer != nil && st.Buffer.Modified() && st.Buffer.Len() > 0
		}()
		lang := editor.LanguageFor(filepath.Base(fc.Path))
		beforeBuf := editor.NewBuffer(fc.Before)
		afterBuf := editor.NewBuffer(fc.After)
		if lang != nil {
			beforeBuf.SetLanguage(lang)
			afterBuf.SetLanguage(lang)
		}
		a.diffState.Set(&editor.DiffState{
			Old:         beforeBuf,
			New:         afterBuf,
			Editable:    !dirtyScratch,
			Wrap:        a.editorSoftWrap.Peek(),
			HunkActions: !dirtyScratch,
		})
		if dirtyScratch {
			if inCodeView {
				a.toast("AI 已更新 " + fc.RelPath + "（已保留当前未保存的临时文档，可在 Diff 页查看 AI 改动）")
			}
			return
		}
		a.editorSaved = fc.Before
		a.editorScratchName.Set("")
		a.editorScratchLang.Set("")
		a.selectedFile.Set(fc.Path)
		a.treeSelectedFile.Set(fc.Path)
		a.editorState.Set(&editor.State{
			Buffer:     afterBuf,
			SoftWrap:   a.editorSoftWrap.Peek(),
			WrapGuides: []int{100},
		})
		if inCodeView {
			a.toast("AI 已更新并同步到编辑器: " + fc.RelPath + "（可点「Diff」审查改动）")
		}
	}
}

func (a *App) openCodeDiffByRelPath(rel string) {
	for _, fc := range a.chatChanges.Peek() {
		if fc.RelPath == rel {
			a.syncEditorFromAIChange(fc)
			a.codeTab.Set(1)
			return
		}
	}
}

func (a *App) quoteEditorSelectionToChat() {
	st := a.editorState.Peek()
	path := a.selectedFile.Peek()
	if st == nil || path == "" {
		a.toast("请先打开代码文件并选中一段代码")
		return
	}
	sel := strings.TrimSpace(st.SelectedText())
	if sel == "" {
		a.attachCurrentEditorFileToChat()
		return
	}
	snippet := fmt.Sprintf("针对 `%s` 中选中的代码：\n```\n%s\n```\n", filepath.Base(path), sel)
	cur := strings.TrimSpace(a.chatDraft.Peek())
	if cur != "" {
		a.chatDraft.Set(cur + "\n\n" + snippet)
	} else {
		a.chatDraft.Set(snippet)
	}
	a.codeShowChat.Set(true)
	a.toast("已将选中代码填入右侧对话框")
}

func (a *App) saveCurrentFile() {
	path := a.selectedFile.Peek()
	st := a.editorState.Peek()
	if st == nil || st.Buffer == nil {
		return
	}
	if path == "" {
		a.saveAsCurrentFile()
		return
	}
	var contentBuf bytes.Buffer
	if _, err := st.Buffer.WriteTo(&contentBuf); err != nil {
		a.toast("保存失败: " + err.Error())
		return
	}
	if err := os.WriteFile(path, contentBuf.Bytes(), 0o644); err != nil {
		a.toast("保存失败: " + err.Error())
		return
	}
	st.Buffer.MarkSaved()
	a.editorSaved = contentBuf.String()
	a.toast("已保存 " + filepath.Base(path))
}

// saveAsCurrentFile prompts for a destination file path and writes the current editor buffer to disk.
func (a *App) saveAsCurrentFile() {
	st := a.editorState.Peek()
	if st == nil || st.Buffer == nil {
		return
	}
	if !a.editorSavingAs.CompareAndSwap(false, true) {
		return
	}
	origBuf := st.Buffer
	origVer := origBuf.Version()
	var contentBuf bytes.Buffer
	if _, err := origBuf.WriteTo(&contentBuf); err != nil {
		a.editorSavingAs.Store(false)
		a.toast("读取编辑内容失败: " + err.Error())
		return
	}
	content := contentBuf.Bytes()
	defaultName := strings.TrimSpace(a.editorScratchName.Peek())
	if curPath := a.selectedFile.Peek(); curPath != "" {
		defaultName = filepath.Base(curPath)
	} else {
		if defaultName == "" {
			defaultName = "untitled"
		}
		ext := strings.TrimSpace(a.editorScratchLang.Peek())
		if ext == "" {
			ext = "txt"
		}
		defaultName = defaultName + "." + ext
	}
	defaultPath := defaultName
	if ws := a.activeWorkspaceDir(); ws != "" {
		defaultPath = filepath.Join(ws, defaultName)
	}
	go func() {
		defer a.editorSavingAs.Store(false)
		chosen, err := mygo.Dialog.Save(mygo.SaveDialogOptions{
			Parent:      a.Window,
			Title:       "另存为文件",
			DefaultPath: defaultPath,
		})
		if err != nil || chosen == "" {
			return
		}
		if werr := os.WriteFile(chosen, content, 0o644); werr != nil {
			a.post(func() { a.toast("保存失败: " + werr.Error()) })
			return
		}
		a.post(func() {
			a.finishSaveAsOnUI(origBuf, origVer, chosen, content)
		})
	}()
}

// finishSaveAsOnUI reconciles editor state on the UI thread after a Save As dialog completes,
// ensuring a concurrent document switch or post-snapshot edit can never bind the wrong buffer
// or falsely mark unsaved edits clean.
func (a *App) finishSaveAsOnUI(origBuf *editor.Buffer, origVer uint64, chosen string, savedContent []byte) {
	a.reloadWorkspaceTree()
	a.toast("已保存至 " + filepath.Base(chosen))
	cur := a.editorState.Peek()
	if cur == nil || cur.Buffer != origBuf {
		return
	}
	if lang := editor.LanguageFor(filepath.Base(chosen)); lang != nil {
		origBuf.SetLanguage(lang)
	}
	if origBuf.Version() == origVer {
		origBuf.MarkSaved()
	}
	cur.Refresh()
	a.editorSaved = string(savedContent)
	a.selectedFile.Set(chosen)
	a.treeSelectedFile.Set(chosen)
	a.editorScratchName.Set("")
	a.editorScratchLang.Set("")
}

func (a *App) openCurrentFileDiff() {
	path := a.selectedFile.Peek()
	st := a.editorState.Peek()
	if st == nil || st.Buffer == nil {
		a.toast("请先打开文件或新建空白文档")
		return
	}
	var lang *editor.Language
	if path != "" {
		lang = editor.LanguageFor(filepath.Base(path))
	} else if ext := strings.TrimSpace(a.editorScratchLang.Peek()); ext != "" {
		lang = editor.LanguageFor("scratch." + ext)
	}
	before := editor.NewBuffer(a.editorSaved)
	if lang != nil {
		before.SetLanguage(lang)
	}
	// Share the live editor buffer with the editable Diff view so edits / Find & Replace in Diff
	// stay 100% synchronized with the Code Editor and Ctrl+S.
	a.diffState.Set(&editor.DiffState{
		Old:         before,
		New:         st.Buffer,
		Editable:    true,
		Wrap:        a.editorSoftWrap.Peek(),
		HunkActions: true,
	})
	a.codeTab.Set(1)
}

func (a *App) attachCurrentEditorFileToChat() {
	path := a.selectedFile.Peek()
	if path == "" {
		a.toast("请先打开一个代码文件")
		return
	}
	cur := append([]string(nil), a.chatAttachedFiles.Peek()...)
	if !slices.Contains(cur, path) {
		cur = append(cur, path)
		a.chatAttachedFiles.Set(cur)
	}
	a.codeShowChat.Set(true)
	a.toast("已将当前文件附加到对话: " + filepath.Base(path))
}

func (a *App) askAIAboutCurrentFile(instruction string) {
	path := a.selectedFile.Peek()
	if path == "" {
		a.toast("请先在左侧打开一个文件")
		return
	}
	a.codeShowChat.Set(true)
	rel := path
	if ws := a.activeWorkspaceDir(); ws != "" {
		if r, err := filepath.Rel(ws, path); err == nil && !strings.HasPrefix(r, "..") {
			rel = filepath.ToSlash(r)
		}
	}
	prompt := fmt.Sprintf("针对当前正在编辑的文件 `%s`：%s", rel, instruction)
	a.SendChatPrompt(prompt, []string{path})
}

func (a *App) handleDroppedCodeFiles(paths []string) {
	a.codeDragOver.Set(false)
	for _, p := range paths {
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			if a.OpenFileInEditor(p) {
				a.codeTab.Set(0)
				a.toast("已打开 " + filepath.Base(p))
			}
			return
		}
	}
}

func (a *App) codeAndDiffView() {
	treeWidth := ui.NewSignal[float32](210)

	ui.Column().
		Style(stPane).
		OnFileDragOver(func(over bool) { a.codeDragOver.Set(over) }).
		OnFileDrop(a.handleDroppedCodeFiles).
		Children(func() {
			a.topBar("代码编辑", func() {
				ui.Segmented(a.codeTab, "编辑", "Diff").Label("模式")
				ui.PrimaryButton("+ 新建空白文档").
					Tooltip("立即新建临时空白文档用于编辑、格式化、查找替换（Ctrl+N，保存时可另存为文件）").
					Style(s.Padding(4, 10), s.Radius(6), s.FontSize(11)).
					OnClick(a.NewScratchDocument)
				ui.Button("查找").
					Tooltip("在当前文档中查找（Ctrl+F / Cmd+F，支持正则、区分大小写、全字匹配）").
					Style(stRowBtn).
					Disabled(func() bool { return a.editorState.Get() == nil && a.diffState.Get() == nil }).
					OnClick(func() { a.OpenEditorFind(false) })
				ui.Button("替换").
					Tooltip("打开查找与替换栏（Ctrl+H / Cmd+Alt+F，支持逐个替换与全部替换）").
					Style(stRowBtn).
					Disabled(func() bool { return a.editorState.Get() == nil && a.diffState.Get() == nil }).
					OnClick(func() { a.OpenEditorFind(true) })
				ui.Button(func() string {
					if a.editorSoftWrap.Get() {
						return "自动换行: 开"
					}
					return "自动换行: 关"
				}).
					Tooltip("切换代码与 Diff 视图是否自动换行（开启后无需左右滑动）").
					Style(
						stPillBtn,
						s.When(a.editorSoftWrap,
							s.Background(s.Palette.Selection),
							s.BorderColor(s.Palette.Accent),
						),
					).
					OnClick(a.toggleEditorSoftWrap)

				ui.Button(func() string {
					if a.codeShowChat.Get() {
						return "收起 AI 对话"
					}
					return "AI 对话助手"
				}).
					Tooltip("在代码编辑器右侧打开或收起 AI 编程对话侧栏").
					Style(
						stPillBtn,
						s.When(a.codeShowChat,
							s.Background(s.Palette.Selection),
							s.BorderColor(s.Palette.Accent),
							s.FontWeight(s.Semibold),
						),
					).
					OnClick(func() { a.codeShowChat.Set(!a.codeShowChat.Peek()) })

				ui.Button("对比修改").
					Style(stGhostBtn).
					Disabled(func() bool { return a.editorState.Get() == nil }).
					OnClick(a.openCurrentFileDiff)
				ui.Button("切换目录").Style(stGhostBtn).OnClick(a.pickWorkspaceDir)
				ui.Button("刷新").Style(stGhostBtn).OnClick(a.reloadWorkspaceTree)
			})

			ui.Show(a.codeDragOver, func() {
				ui.Box().Style(stDropOverlay, s.Margin(8, 14, 0, 14)).Children(func() {
					ui.Text("松开鼠标在代码编辑器中打开该文件").
						Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(s.Palette.Accent))
				})
			})

			// Split: Left (File Tree + Editor/Diff) | Right (Inline AI Chat & Code Editor Agent)
			ui.Box().Style(s.Width(s.Fill), s.Grow(1)).Children(func() {
				ui.Show(a.codeShowChat,
					func() {
						ui.Split(a.codeChatSplitPos, func() { a.codeEditorMainArea(treeWidth) }, a.codeInlineChatSidebar).
							Reset(560).
							Style(stFill)
					},
					func() {
						a.codeEditorMainArea(treeWidth)
					},
				)
			})
		})
}

func (a *App) codeEditorMainArea(treeWidth *ui.Signal[float32]) {
	ui.TabPanels(a.codeTab,
		func() {
			ui.Split(treeWidth,
				func() {
					ui.Column().Style(
						s.Width(s.Fill),
						s.Height(s.Fill),
						s.Background(s.Palette.Surface),
						s.BorderWidth(0, 1, 0, 0),
						s.BorderColor(s.Palette.Border),
						s.Padding(8),
					).Children(func() {
						ui.Text(a.workspaceLabel).Style(stMuted, s.Padding(4, 6))
						ui.Tree(a.fileTreeRoots,
							func(n *FileNode) string { return n.Path },
							func(n *FileNode) []*FileNode { return n.Kids },
							func(n *FileNode, _ ui.TreeRow) {
								label := n.Name
								if n.IsDir {
									label += "/"
								}
								ui.Text(label).Style(s.FontSize(12), s.NoWrap(true))
							},
						).Select(a.treeSelectedFile).
							Expanded(a.expandedDirs).
							RowLabel(func(n *FileNode) string { return n.Name }).
							OnActivate(func(n *FileNode) {
								if !n.IsDir {
									a.OpenFileInEditor(n.Path)
								}
							}).
							Label("文件树").
							Style(s.Width(s.Fill), s.Grow(1))
					})
				},
				func() {
					ui.Column().Style(stPane).Children(func() {
						ui.Shortcut(ui.Cmd, ui.KeyS, a.saveCurrentFile)
						ui.Shortcut(ui.Cmd, ui.KeyN, a.NewScratchDocument)
						ui.Row().Style(
							s.Width(s.Fill),
							s.Padding(6, 14),
							s.Gap(8),
							s.Align(s.Center),
							s.Wrap(true),
							s.Background(s.Palette.Surface),
							s.BorderWidth(0, 0, 1, 0),
							s.BorderColor(s.Palette.Border),
						).Children(func() {
							ui.Text(func() string {
								if p := a.selectedFile.Get(); p != "" {
									return p
								}
								if name := a.editorScratchName.Get(); name != "" {
									return name + "（临时空白文档 · 未保存）"
								}
								return "未打开文件（双击左侧文件、拖入文件，或点击「+ 新建空白文档」）"
							}).Style(s.FontSize(12), s.Grow(1), s.NoWrap(true))

							// Syntax highlighting selector for untitled scratch documents
							ui.Show(func() bool { return a.selectedFile.Get() == "" && a.editorState.Get() != nil }, func() {
								ui.Row().Style(s.Gap(4), s.Align(s.Center)).Children(func() {
									for _, opt := range scratchLangOptions {
										o := opt
										ui.Button(o.Label).
											Tooltip("将临时文档语法高亮切换为 " + o.Label).
											Style(
												stRowBtn,
												s.Padding(2, 6),
												s.When(func() bool { return a.editorScratchLang.Get() == o.Ext },
													s.Background(s.Palette.Selection),
													s.BorderColor(s.Palette.Accent),
													s.FontWeight(s.Semibold),
												),
											).
											OnClick(func() { a.SetScratchLanguage(o.Ext) })
									}
								})
							})

							ui.Show(func() bool { return a.selectedFile.Get() != "" }, func() {
								ui.Button("附加到 AI").
									Tooltip("把当前文件附加到右侧 AI 对话中提问或修改").
									Style(stRowBtn).
									OnClick(a.attachCurrentEditorFileToChat)
							})

							ui.Show(func() bool { return a.editorState.Get() != nil }, func() {
								ui.Button("另存为").
									Tooltip("将当前文档另存为本地新文件").
									Style(stGhostBtn).
									OnClick(a.saveAsCurrentFile)
							})

							ui.PrimaryButton(func() string {
								if a.selectedFile.Get() == "" && a.editorState.Get() != nil {
									return "保存…"
								}
								return "保存"
							}).
								Style(s.Padding(4, 12), s.Radius(6)).
								Disabled(func() bool { return a.editorState.Get() == nil }).
								OnClick(a.saveCurrentFile)
						})

						ui.Dynamic(func() {
							st := a.editorState.Get()
							if st == nil {
								ui.Column().Style(stFill, s.Align(s.Center), s.Justify(s.Center), s.Gap(12)).Children(func() {
									ui.Text("双击左侧文件打开、拖入本地文件，或直接新建临时空白文档").Style(stMuted)
									ui.PrimaryButton("+ 新建空白文档").
										Style(s.Padding(7, 16), s.Radius(8)).
										OnClick(a.NewScratchDocument)
								})
								return
							}
							editor.View(st).Style(s.Width(s.Fill), s.Grow(1))
						})
					})
				},
			).Reset(210).Style(s.Width(s.Fill), s.Grow(1))
		},
		func() {
			ui.Column().Style(stPane, s.Padding(12), s.Gap(10)).Children(func() {
				ui.Dynamic(func() {
					ds := a.diffState.Get()
					if ds == nil {
						ui.Column().Style(stFill, s.Align(s.Center), s.Justify(s.Center), s.Gap(12)).Children(func() {
							ui.Text("在编辑页修改文件后点击「对比修改」可查看差异").Style(stMuted)
							ui.Button("查看示例 Diff").Style(stRowBtn).OnClick(func() {
								before := editor.NewBuffer("package main\n\nimport \"fmt\"\n\nfunc main() {\n\tfmt.Println(\"Hello\")\n}\n")
								after := editor.NewBuffer("package main\n\nimport \"fmt\"\n\nfunc main() {\n\tfmt.Println(\"Hello MCore\")\n}\n")
								lang := editor.LanguageFor("main.go")
								before.SetLanguage(lang)
								after.SetLanguage(lang)
								a.diffState.Set(&editor.DiffState{
									Old:         before,
									New:         after,
									Editable:    true,
									Wrap:        a.editorSoftWrap.Peek(),
									HunkActions: true,
								})
							})
						})
						return
					}
					ui.Text(func() string {
						add, del := ds.Stats()
						return fmt.Sprintf("变更统计: +%d / -%d", add, del)
					}).Style(stMuted)
					editor.DiffView(ds).Style(s.Width(s.Fill), s.Grow(1))
				})
			})
		},
	)
}

func (a *App) codeInlineChatSidebar() {
	ui.Column().Style(
		stPane,
		s.BorderWidth(0, 0, 0, 1),
		s.BorderColor(s.Palette.Border),
	).Children(func() {
		// Context header linking the open file with AI chat actions.
		ui.Row().Style(
			s.Width(s.Fill),
			s.Padding(7, 12),
			s.Gap(6),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
			s.Wrap(true),
			s.Background(s.Palette.Surface),
			s.BorderWidth(0, 0, 1, 0),
			s.BorderColor(s.Palette.Border),
		).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
				ui.Text("AI 编程助手").Style(s.FontSize(12), s.FontWeight(s.Semibold))
				ui.Button(func() string {
					if !a.codeLinkChat.Get() {
						return "○ 未联动文件"
					}
					if p := a.selectedFile.Get(); p != "" {
						return "● 已联动: " + filepath.Base(p)
					}
					return "● 自动联动文件"
				}).
					Tooltip("开启后，在右侧直接打字提问就会自动带上左侧当前打开文件（含未保存修改与选中代码），AI 改动后也会自动同步回左侧编辑器").
					Style(
						stPillBtn,
						s.When(func() bool { return a.codeLinkChat.Get() && a.selectedFile.Get() != "" },
							s.Background(s.Palette.Success),
							s.BorderColor(s.Palette.Success),
							s.TextColor(s.Palette.AccentText),
							s.FontWeight(s.Semibold),
						),
						s.When(func() bool { return a.codeLinkChat.Get() && a.selectedFile.Get() == "" },
							s.Background(s.Palette.Selection),
							s.BorderColor(s.Palette.Accent),
						),
					).
					OnClick(func() {
						next := !a.codeLinkChat.Peek()
						a.codeLinkChat.Set(next)
						if next {
							a.toast("已开启代码编辑器与右侧 AI 对话双向联动")
						} else {
							a.toast("已暂停自动注入当前打开文件")
						}
					})
			})
			ui.Row().Style(s.Gap(4), s.Align(s.Center)).Children(func() {
				ui.Show(func() bool { return a.selectedFile.Get() != "" }, func() {
					ui.Button("引用选中").
						Tooltip("把左侧编辑器中当前选中的代码片段直接引用到对话框").
						Style(stGhostBtn).
						OnClick(a.quoteEditorSelectionToChat)
					ui.Button("解释").
						Tooltip("让 AI 解释当前打开文件的核心逻辑").
						Style(stGhostBtn).
						OnClick(func() { a.askAIAboutCurrentFile("请帮我简明解释这个文件的核心结构与逻辑。") })
					ui.Button("优化").
						Tooltip("让 AI 检查 Bug 并直接帮我修改优化当前文件").
						Style(stGhostBtn).
						OnClick(func() { a.askAIAboutCurrentFile("请审查潜在 Bug 并直接帮我修改优化代码。") })
				})
				ui.Button("新对话").Style(stGhostBtn).OnClick(a.newChatSession)
			})
		})

		// Reuse full streaming AI chat + tool-calling body right inside the editor!
		ui.Box().Style(s.Width(s.Fill), s.Grow(1)).Children(func() {
			a.chatColumnBody()
		})
	})
}
