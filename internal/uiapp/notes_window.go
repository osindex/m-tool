package uiapp

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"

	"mcore/internal/notes"
)

func (a *App) reloadNotes() {
	if a.notesStore == nil {
		return
	}
	list, err := a.notesStore.Load()
	if err != nil {
		return
	}
	a.notesItems.Set(list)
}

func (a *App) postNotes(fn func()) {
	if ctx := a.notesCtxPtr.Load(); ctx != nil {
		ctx.Post(fn)
		return
	}
	a.post(fn)
}

func (a *App) toastNotes(msg string) {
	if ctx := a.notesCtxPtr.Load(); ctx != nil {
		ctx.Toast(msg)
		return
	}
	a.toast(msg)
}

// ShowNotesWindow creates (once) and brings the always-on-top floating Quick Notes window to front.
func (a *App) ShowNotesWindow() {
	if a.Window == nil {
		return
	}
	a.notesWinMu.Lock()
	win := a.notesWin
	a.notesWinMu.Unlock()

	if win == nil {
		pinned := a.notesPinnedTop.Peek()
		win = mygo.NewWindow(mygo.WindowOptions{
			Title:          "MCore 速记浮窗",
			Width:          430,
			Height:         590,
			MinWidth:       340,
			MinHeight:      400,
			StateKey:       "quick-notes",
			TitleBarStyle:  mygo.TitleBarHidden,
			TitleBarHeight: 40,
			AlwaysOnTop:    pinned,
			Transparent:    true,
			Vibrancy:       mygo.VibrancySidebar,
			Content:        ui.View(a.NotesWindowView),
		})
		win.OnClose(func(e *mygo.CloseEvent) {
			if !a.quitting.Load() {
				e.PreventDefault()
				win.Hide()
			}
		})
		a.notesWinMu.Lock()
		a.notesWin = win
		a.notesWinMu.Unlock()
	}

	if win.IsMinimized() {
		win.Restore()
	}
	win.Show()
	win.Focus()
}

// HideNotesWindow hides the floating Quick Notes window without destroying its state.
func (a *App) HideNotesWindow() {
	a.notesWinMu.Lock()
	win := a.notesWin
	a.notesWinMu.Unlock()
	if win != nil {
		win.Hide()
	}
}

// ToggleNotesWindow shows/focuses the floating Quick Notes window, or hides it when already visible & focused.
func (a *App) ToggleNotesWindow() {
	if a.Window == nil {
		return
	}
	a.notesWinMu.Lock()
	win := a.notesWin
	a.notesWinMu.Unlock()

	if win != nil && win.IsVisible() && !win.IsMinimized() && win.IsFocused() {
		win.Hide()
		return
	}
	a.ShowNotesWindow()
}

func (a *App) closeNotesWindow() {
	a.notesWinMu.Lock()
	win := a.notesWin
	a.notesWin = nil
	a.notesWinMu.Unlock()
	if win != nil {
		win.Close()
	}
}

func (a *App) toggleNotesAlwaysOnTop() {
	next := !a.notesPinnedTop.Peek()
	a.notesPinnedTop.Set(next)
	a.notesWinMu.Lock()
	win := a.notesWin
	a.notesWinMu.Unlock()
	if win != nil {
		win.SetAlwaysOnTop(next)
	}
	if next {
		a.toastNotes("速记浮窗已置顶")
	} else {
		a.toastNotes("已取消浮窗置顶")
	}
}

// PasteClipboardToNotesDraft inspects clipboard transfer.Data (screenshot PNG, copied image files, or text)
// and appends it into the floating quick-notes draft (storing pasted images locally under <HomeDir>/notes/images/).
func (a *App) PasteClipboardToNotesDraft(d transfer.Data) (kind string, count int, err error) {
	if a.notesStore == nil {
		return "", 0, fmt.Errorf("本地记事存储未初始化")
	}

	// 1. Copied image files from Explorer / Finder
	if files, ferr := d.Files(); ferr == nil && len(files) > 0 {
		var added []string
		for _, f := range files {
			if !notes.IsImagePath(f) {
				continue
			}
			saved, ierr := a.notesStore.ImportImageFile(f)
			if ierr == nil {
				added = append(added, saved)
			}
		}
		if len(added) > 0 {
			a.notesDraftImgs.Update(func(cur []string) []string {
				return append(append([]string(nil), cur...), added...)
			})
			return "images", len(added), nil
		}
	}

	// 2. Screenshot / copied image bytes (transfer.PNG)
	if pngBytes, perr := d.Read(transfer.PNG); perr == nil && len(pngBytes) > 0 {
		saved, serr := a.notesStore.SaveImageBytes(pngBytes)
		if serr != nil {
			return "", 0, serr
		}
		a.notesDraftImgs.Update(func(cur []string) []string {
			return append(append([]string(nil), cur...), saved)
		})
		return "image", 1, nil
	}

	// 3. Plain text
	if rawText, terr := d.Read(transfer.Text); terr == nil && len(rawText) > 0 {
		txt := strings.TrimSpace(string(rawText))
		if txt != "" {
			cur := a.notesDraft.Peek()
			if strings.TrimSpace(cur) == "" {
				a.notesDraft.Set(txt)
			} else {
				a.notesDraft.Set(cur + "\n" + txt)
			}
			return "text", 1, nil
		}
	}
	return "", 0, nil
}

func (a *App) pasteOSClipboardIntoNotes() {
	ctx := a.notesCtxPtr.Load()
	if ctx == nil {
		ctx = a.uiCtxPtr.Load()
	}
	if ctx == nil {
		return
	}
	d := ctx.Clipboard().Data()
	kind, n, err := a.PasteClipboardToNotesDraft(d)
	if err != nil {
		a.toastNotes("粘贴失败: " + err.Error())
		return
	}
	switch kind {
	case "image", "images":
		a.toastNotes(fmt.Sprintf("已从剪贴板粘贴 %d 张图片到本地", n))
	case "text":
		a.toastNotes("已粘贴剪贴板文字")
	default:
		a.toastNotes("剪贴板中没有可识别的文字或图片")
	}
}

func (a *App) pickImagesForQuickNote() {
	a.notesWinMu.Lock()
	parent := a.notesWin
	a.notesWinMu.Unlock()
	if parent == nil {
		parent = a.Window
	}
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:   parent,
			Title:    "选择要添加到速记的本地图片",
			Multiple: true,
			Filters: []mygo.FileFilter{
				{Name: "图片文件", Extensions: []string{"png", "jpg", "jpeg", "webp", "gif", "bmp"}},
			},
		})
		if err != nil || len(paths) == 0 {
			return
		}
		var saved []string
		for _, p := range paths {
			if dst, ierr := a.notesStore.ImportImageFile(p); ierr == nil {
				saved = append(saved, dst)
			}
		}
		if len(saved) == 0 {
			return
		}
		a.postNotes(func() {
			a.notesDraftImgs.Update(func(cur []string) []string {
				return append(append([]string(nil), cur...), saved...)
			})
			a.toastNotes(fmt.Sprintf("已添加 %d 张本地图片", len(saved)))
		})
	}()
}

func (a *App) handleDroppedNoteFiles(paths []string) {
	a.notesDragOver.Set(false)
	if a.notesStore == nil || len(paths) == 0 {
		return
	}
	var added []string
	for _, p := range paths {
		if notes.IsImagePath(p) {
			if dst, err := a.notesStore.ImportImageFile(p); err == nil {
				added = append(added, dst)
			}
		}
	}
	if len(added) > 0 {
		a.notesDraftImgs.Update(func(cur []string) []string {
			return append(append([]string(nil), cur...), added...)
		})
		a.toastNotes(fmt.Sprintf("已拖入 %d 张图片", len(added)))
	}
}

// SaveQuickNote persists the current draft (text and/or images) locally under <HomeDir>/notes/.
func (a *App) SaveQuickNote() (notes.Note, error) {
	if a.notesStore == nil {
		return notes.Note{}, fmt.Errorf("记事存储未初始化")
	}
	n, list, err := a.notesStore.Add(a.notesDraft.Peek(), a.notesDraftImgs.Peek())
	if err != nil {
		a.toastNotes(err.Error())
		return notes.Note{}, err
	}
	a.notesDraft.Set("")
	a.notesDraftImgs.Set(nil)
	a.notesItems.Set(list)
	a.toastNotes("已保存到本地速记")
	return n, nil
}

func (a *App) toggleQuickNotePin(id string) {
	if a.notesStore == nil {
		return
	}
	if list, err := a.notesStore.TogglePin(id); err == nil {
		a.notesItems.Set(list)
	}
}

func (a *App) saveEditedQuickNote(id string) {
	if a.notesStore == nil {
		return
	}
	text := a.notesEditDraft.Peek()
	a.notesEditingID.Set("")
	a.notesEditDraft.Set("")
	if list, err := a.notesStore.UpdateText(id, text); err == nil {
		a.notesItems.Set(list)
		a.toastNotes("已更新记事内容")
	}
}

func (a *App) deleteQuickNote(id string) {
	if a.notesStore == nil {
		return
	}
	if list, err := a.notesStore.Delete(id); err == nil {
		a.notesItems.Set(list)
		a.toastNotes("已删除记事")
	}
}

func (a *App) removeDraftNoteImage(path string) {
	a.notesDraftImgs.Update(func(cur []string) []string {
		out := make([]string, 0, len(cur))
		for _, p := range cur {
			if p != path {
				out = append(out, p)
			}
		}
		return out
	})
	if a.notesStore != nil {
		a.notesStore.RemoveDraftImage(path)
	}
}

func (a *App) applyNotesTheme() {
	ctx := a.notesCtxPtr.Load()
	if ctx == nil {
		return
	}
	mode, light, dark := a.currentThemePair()
	switch mode {
	case "light":
		ctx.SetTheme(light)
	case "dark":
		ctx.SetTheme(dark)
	default:
		ctx.SetThemes(light, dark)
	}
}

// NotesWindowView renders the compact Always-On-Top Floating Quick Notes UI.
func (a *App) NotesWindowView() {
	c := ui.Current()
	a.notesCtxPtr.Store(c)
	a.applyNotesTheme()

	c.Root().Style(s.Background(s.Palette.Background))

	// Keyboard shortcuts inside floating notes window: Ctrl+Enter saves note, Ctrl+Shift+V pastes image/text.
	ui.Shortcut(ui.Cmd, ui.KeyEnter, func() { _, _ = a.SaveQuickNote() })
	ui.Shortcut(ui.Cmd|ui.Shift, ui.KeyV, a.pasteOSClipboardIntoNotes)
	ui.Shortcut(0, ui.KeyEscape, func() {
		if a.notesEditingID.Peek() != "" {
			a.notesEditingID.Set("")
			a.notesEditDraft.Set("")
			return
		}
		a.HideNotesWindow()
	})

	bar := c.TitleBar()
	ui.Column().
		Style(stFill, s.Background(s.Palette.Background)).
		OnFileDragOver(func(over bool) { a.notesDragOver.Set(over) }).
		OnFileDrop(a.handleDroppedNoteFiles).
		Children(func() {
			// Draggable Floating Header
			ui.Row().DragWindow().Style(s.Dynamic(func() s.Attr {
				b := bar.Get()
				h := max(b.Height, 40)
				return s.Of(
					s.Width(s.Fill),
					s.Height(h),
					s.Padding(0, b.Right+10, 0, 14),
					s.Gap(6),
					s.Align(s.Center),
					s.Background(s.Palette.Surface),
					s.BorderWidth(0, 0, 1, 0),
					s.BorderColor(s.Palette.Border),
				)
			})).Children(func() {
				ui.Text("📝 速记浮窗").Style(s.FontSize(13), s.FontWeight(s.Bold), s.Grow(1), s.NoWrap(true))

				ui.Button(func() string {
					if a.notesPinnedTop.Get() {
						return "📌 已置顶"
					}
					return "置顶"
				}).
					Tooltip("切换浮窗是否始终置顶显示").
					Style(
						stRowBtn,
						s.When(a.notesPinnedTop,
							s.Background(s.Palette.Selection),
							s.BorderColor(s.Palette.Accent),
							s.FontWeight(s.Semibold),
						),
					).
					OnClick(a.toggleNotesAlwaysOnTop)

				ui.Button("打开目录").
					Tooltip("查看本地存储的记事与图片文件夹（纯本地不上传）").
					Style(stGhostBtn).
					OnClick(func() {
						if a.notesStore != nil {
							_ = mygo.Shell.OpenPath(a.notesStore.Dir())
						}
					})
			})

			// Quick Composer Card
			ui.Column().Style(
				s.Width(s.Fill),
				s.Padding(10, 12),
				s.Gap(8),
				s.Background(s.Palette.Surface),
				s.BorderWidth(0, 0, 1, 0),
				s.BorderColor(s.Palette.Border),
			).Children(func() {
				ui.Show(a.notesDragOver, func() {
					ui.Text("松开鼠标将图片添加到当前速记…").Style(s.FontSize(11), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Accent))
				})

				ui.TextArea(a.notesDraft).
					Placeholder("快速记下想法、命令或待办… 支持粘贴截图/拖入图片，Ctrl+Enter 立刻保存（仅存本地）").
					Lines(3, 6).
					Label("速记输入框").
					Style(s.Width(s.Fill), s.MinHeight(72))

				// Draft image preview strip
				ui.DynamicOn(func() string {
					return strings.Join(a.notesDraftImgs.Get(), "|")
				}, func(_ string) {
					imgs := a.notesDraftImgs.Peek()
					if len(imgs) == 0 {
						return
					}
					ui.Row().Style(s.Width(s.Fill), s.Gap(6), s.Wrap(true), s.Align(s.Center)).Children(func() {
						for _, p := range imgs {
							imgPath := p
							ui.Row().Style(
								s.Padding(3, 5),
								s.Radius(6),
								s.Gap(4),
								s.Align(s.Center),
								s.Background(s.Palette.Background),
								s.BorderWidth(1),
								s.BorderColor(s.Palette.Border),
							).Children(func() {
								if src := a.loadImageSourceCached(imgPath); src != nil {
									imgSrc := src
									ui.Image(func() ui.ImageSource { return imgSrc }).Style(s.Width(42), s.Height(42), s.Radius(4))
								} else {
									ui.Text(filepath.Base(imgPath)).Style(stMuted)
								}
								ui.Button("×").
									Tooltip("移除此图片").
									Style(stGhostBtn, s.Padding(0, 4)).
									OnClick(func() { a.removeDraftNoteImage(imgPath) })
							})
						}
					})
				})

				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(6), s.Wrap(true)).Children(func() {
					ui.Row().Style(s.Gap(5), s.Align(s.Center)).Children(func() {
						ui.Button("📋 粘贴图文").
							Tooltip("自动识别剪贴板中的截图图片、复制的图片文件或文字（快捷键 Ctrl+Shift+V）").
							Style(stRowBtn).
							OnClick(a.pasteOSClipboardIntoNotes)
						ui.Button("🖼 选图").
							Tooltip("从本地选择图片添加到速记").
							Style(stRowBtn).
							OnClick(a.pickImagesForQuickNote)
					})
					ui.PrimaryButton("保存记忆").
						Tooltip("保存到本地 data/notes/（快捷键 Ctrl+Enter）").
						Style(s.Padding(4, 14), s.Radius(7), s.FontSize(12)).
						OnClick(func() { _, _ = a.SaveQuickNote() })
				})
			})

			// Search & Local Storage Indicator
			ui.Row().Style(
				s.Width(s.Fill),
				s.Padding(8, 12),
				s.Gap(8),
				s.Align(s.Center),
				s.BorderWidth(0, 0, 1, 0),
				s.BorderColor(s.Palette.Border),
			).Children(func() {
				ui.TextInput(a.notesSearch).
					Placeholder("搜索已保存的文字记忆…").
					Label("搜索速记").
					Style(s.Grow(1))
				ui.Text(func() string {
					return fmt.Sprintf("本地 %d 条", len(a.notesItems.Get()))
				}).Style(stMuted, s.NoWrap(true))
			})

			// Saved Notes Feed
			ui.ScrollView().Style(s.Width(s.Fill), s.Grow(1), s.Padding(10, 12), s.Gap(8)).Children(func() {
				ui.DynamicOn(func() string {
					var b strings.Builder
					b.WriteString(a.notesSearch.Get())
					b.WriteString("|edit:" + a.notesEditingID.Get() + "|")
					for _, n := range a.notesItems.Get() {
						fmt.Fprintf(&b, "%s:%v:%s:%d;", n.ID, n.Pinned, n.UpdatedAt, len(n.Images))
					}
					return b.String()
				}, func(_ string) {
					filtered := notes.Filter(a.notesItems.Peek(), a.notesSearch.Peek())
					if len(filtered) == 0 {
						ui.Column().Style(s.Width(s.Fill), s.Padding(24, 10), s.Align(s.Center), s.Gap(6)).Children(func() {
							ui.Text("暂无本地速记").Style(s.FontSize(13), s.FontWeight(s.Medium))
							ui.Text("截完图点「📋 粘贴图文」或输入想法按 Ctrl+Enter，所有文字与图片仅保存在本机。").Style(stMuted)
						})
						return
					}
					editID := a.notesEditingID.Peek()
					for _, item := range filtered {
						n := item
						ui.Column().Style(
							stCard,
							s.Padding(10, 12),
							s.Gap(6),
							s.When(func() bool { return n.Pinned }, s.BorderColor(s.Palette.Accent)),
						).Children(func() {
							// Top meta + actions
							ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(6)).Children(func() {
								ui.Row().Style(s.Align(s.Center), s.Gap(5)).Children(func() {
									if n.Pinned {
										ui.Badge("★ 置顶").Style(stBadgeAccent)
									}
									ui.Text(n.CreatedAt).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
								})
								ui.Row().Style(s.Align(s.Center), s.Gap(3)).Children(func() {
									pinLbl := "☆"
									if n.Pinned {
										pinLbl = "★"
									}
									ui.Button(pinLbl).
										Tooltip("置顶/取消置顶").
										Style(stGhostBtn, s.Padding(1, 5)).
										OnClick(func() { a.toggleQuickNotePin(n.ID) })
									if n.Text != "" {
										ui.Button("复制").
											Style(stGhostBtn, s.Padding(1, 5)).
											OnClick(func() {
												if ctx := a.notesCtxPtr.Load(); ctx != nil {
													ctx.Clipboard().SetText(n.Text)
												} else {
													mygo.Clipboard.WriteText(n.Text)
												}
												a.toastNotes("已复制文字")
											})
									}
									ui.Button("编辑").
										Style(stGhostBtn, s.Padding(1, 5)).
										OnClick(func() {
											a.notesEditDraft.Set(n.Text)
											a.notesEditingID.Set(n.ID)
										})
									ui.Button("删除").
										Style(stGhostBtn, s.Padding(1, 5), s.TextColor(s.Palette.Danger)).
										OnClick(func() { a.deleteQuickNote(n.ID) })
								})
							})

							if editID == n.ID {
								ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
									ui.TextArea(a.notesEditDraft).Lines(2, 6).Label("编辑速记").Style(s.Width(s.Fill))
									ui.Row().Style(s.Gap(6)).Children(func() {
										ui.PrimaryButton("保存修改").
											Style(s.Padding(3, 10), s.Radius(6), s.FontSize(11)).
											OnClick(func() { a.saveEditedQuickNote(n.ID) })
										ui.Button("取消").
											Style(stGhostBtn).
											OnClick(func() {
												a.notesEditingID.Set("")
												a.notesEditDraft.Set("")
											})
									})
								})
							} else if n.Text != "" {
								ui.Text(n.Text).Selectable().Style(s.FontSize(13), s.TextColor(s.Palette.Text), s.Wrap(true))
							}

							if len(n.Images) > 0 {
								ui.Row().Style(s.Width(s.Fill), s.Gap(6), s.Wrap(true)).Children(func() {
									for _, ip := range n.Images {
										imgPath := ip
										ui.Column().Style(
											s.Padding(4),
											s.Radius(6),
											s.Gap(4),
											s.Background(s.Palette.Background),
											s.BorderWidth(1),
											s.BorderColor(s.Palette.Border),
										).Children(func() {
											safeImg, safeOK := "", false
											if a.notesStore != nil {
												safeImg, safeOK = a.notesStore.ResolveSafeImagePath(imgPath)
											}
											if safeOK {
												if src := a.loadImageSourceCached(safeImg); src != nil {
													imgSrc := src
													ui.Image(func() ui.ImageSource { return imgSrc }).Style(s.Width(104), s.Height(78), s.Radius(4))
												} else {
													ui.Text(filepath.Base(safeImg)).Style(stMuted)
												}
											} else {
												ui.Text("图片不可用或超出本地速记目录").Style(stMuted)
											}
											ui.Row().Style(s.Gap(4), s.Align(s.Center)).Children(func() {
												ui.Button("查看").
													Tooltip("使用系统看图器打开原图").
													Style(stGhostBtn, s.Padding(1, 5)).
													OnClick(func() {
														if a.notesStore == nil {
															return
														}
														safe, ok := a.notesStore.ResolveSafeImagePath(imgPath)
														if !ok {
															a.toastNotes("拒绝打开非本地速记目录内的图片路径")
															return
														}
														_ = mygo.Shell.OpenPath(safe)
													})
												ui.Button("路径").
													Tooltip("复制本地图片路径").
													Style(stGhostBtn, s.Padding(1, 5)).
													OnClick(func() {
														if ctx := a.notesCtxPtr.Load(); ctx != nil {
															ctx.Clipboard().SetText(imgPath)
														} else {
															mygo.Clipboard.WriteText(imgPath)
														}
														a.toastNotes("已复制图片路径")
													})
											})
										})
									}
								})
							}
						})
					}
				})
			})
		})
}

var _ = slices.Contains[[]string, string]
