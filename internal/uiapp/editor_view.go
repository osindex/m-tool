package uiapp

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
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

// OpenFileInEditor loads a local file into the syntax-highlighted code editor with soft word-wrap.
func (a *App) OpenFileInEditor(path string) {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return
	}
	if info.Size() > 2*1024*1024 {
		a.toast("文件超过 2MB，暂不支持在内置编辑器打开")
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		a.toast(err.Error())
		return
	}
	text := string(data)
	buf := editor.NewBuffer(text)
	if lang := editor.LanguageFor(filepath.Base(path)); lang != nil {
		buf.SetLanguage(lang)
	}
	a.editorSaved = text
	a.selectedFile.Set(path)
	a.editorState.Set(&editor.State{
		Buffer:     buf,
		SoftWrap:   a.editorSoftWrap.Peek(),
		WrapGuides: []int{100},
	})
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

// syncOpenEditorIfModified reloads the currently open file when the AI agent edits it on disk,
// keeping editorSaved at the pre-edit snapshot so「对比修改」immediately shows the AI diff.
func (a *App) syncOpenEditorIfModified(changedAbsPath, beforeText, afterText string) {
	cur := strings.TrimSpace(a.selectedFile.Peek())
	if cur == "" {
		return
	}
	if !strings.EqualFold(filepath.Clean(cur), filepath.Clean(changedAbsPath)) {
		return
	}
	buf := editor.NewBuffer(afterText)
	if lang := editor.LanguageFor(filepath.Base(cur)); lang != nil {
		buf.SetLanguage(lang)
	}
	a.editorSaved = beforeText
	a.editorState.Set(&editor.State{
		Buffer:     buf,
		SoftWrap:   a.editorSoftWrap.Peek(),
		WrapGuides: []int{100},
	})
}

func (a *App) saveCurrentFile() {
	path := a.selectedFile.Peek()
	st := a.editorState.Peek()
	if path == "" || st == nil || st.Buffer == nil {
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

func (a *App) openCurrentFileDiff() {
	path := a.selectedFile.Peek()
	st := a.editorState.Peek()
	if path == "" || st == nil || st.Buffer == nil {
		a.toast("请先打开一个文件")
		return
	}
	var curBuf bytes.Buffer
	_, _ = st.Buffer.WriteTo(&curBuf)
	lang := editor.LanguageFor(filepath.Base(path))
	before := editor.NewBuffer(a.editorSaved)
	after := editor.NewBuffer(curBuf.String())
	if lang != nil {
		before.SetLanguage(lang)
		after.SetLanguage(lang)
	}
	a.diffState.Set(&editor.DiffState{
		Old:         before,
		New:         after,
		Editable:    true,
		Wrap:        a.editorSoftWrap.Peek(),
		HunkActions: true,
	})
	a.codeTab.Set(1)
}

func (a *App) attachCurrentEditorFileToChat() {
	path := strings.TrimSpace(a.selectedFile.Peek())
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
	path := strings.TrimSpace(a.selectedFile.Peek())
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
			a.OpenFileInEditor(p)
			a.codeTab.Set(0)
			a.toast("已打开 " + filepath.Base(p))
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
						).Select(a.selectedFile).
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
						ui.Row().Style(
							s.Width(s.Fill),
							s.Padding(6, 14),
							s.Gap(8),
							s.Align(s.Center),
							s.Background(s.Palette.Surface),
							s.BorderWidth(0, 0, 1, 0),
							s.BorderColor(s.Palette.Border),
						).Children(func() {
							ui.Text(func() string {
								p := a.selectedFile.Get()
								if p == "" {
									return "未打开文件（双击左侧文件或拖入任意代码文件）"
								}
								return p
							}).Style(s.FontSize(12), s.Grow(1), s.NoWrap(true))

							ui.Show(func() bool { return a.selectedFile.Get() != "" }, func() {
								ui.Button("附加到 AI").
									Tooltip("把当前文件附加到右侧 AI 对话中提问或修改").
									Style(stRowBtn).
									OnClick(a.attachCurrentEditorFileToChat)
							})

							ui.PrimaryButton("保存").
								Style(s.Padding(4, 12), s.Radius(6)).
								Disabled(func() bool { return a.editorState.Get() == nil }).
								OnClick(a.saveCurrentFile)
						})

						ui.Dynamic(func() {
							st := a.editorState.Get()
							if st == nil {
								ui.Column().Style(stFill, s.Align(s.Center), s.Justify(s.Center)).Children(func() {
									ui.Text("双击左侧文件打开，或直接将文件拖入此区域").Style(stMuted)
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
				ui.Show(func() bool { return a.selectedFile.Get() != "" }, func() {
					ui.Badge(func() string { return filepath.Base(a.selectedFile.Get()) }).Style(stBadgeAccent)
				})
			})
			ui.Row().Style(s.Gap(4), s.Align(s.Center)).Children(func() {
				ui.Show(func() bool { return a.selectedFile.Get() != "" }, func() {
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
