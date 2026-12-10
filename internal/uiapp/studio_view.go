package uiapp

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"mcore/internal/llm"
	"mcore/internal/studio"
)

func (a *App) studioOutputDir() string {
	return filepath.Join(a.HomeDir, "studio", "outputs")
}

func (a *App) openStudioOutputDir() {
	dir := a.studioOutputDir()
	_ = os.MkdirAll(dir, 0o755)
	if err := mygo.Shell.OpenPath(dir); err != nil {
		a.toast("打开目录失败: " + err.Error())
	}
}

func (a *App) revealFileInFolder(path string) {
	path = strings.TrimSpace(path)
	if path == "" {
		return
	}
	if _, err := os.Stat(path); err != nil {
		a.toast("图片文件不存在或已被移动")
		return
	}
	mygo.Shell.ShowItemInFolder(path)
}

func (a *App) saveImageFileAs(path string) {
	path = strings.TrimSpace(path)
	if path == "" {
		return
	}
	if _, err := os.Stat(path); err != nil {
		a.toast("图片文件不存在或已被移动")
		return
	}
	name := filepath.Base(path)
	go func() {
		dest, err := mygo.Dialog.SaveCopy(path, name)
		a.post(func() {
			if err != nil {
				a.toast("另存为失败: " + err.Error())
				return
			}
			if strings.TrimSpace(dest) == "" {
				return
			}
			a.toast("已另存为 " + filepath.Base(dest))
		})
	}()
}

// AddStudioLayerFile adds a local image to the studio reference layer stack with SHA-256 deduplication.
func (a *App) AddStudioLayerFile(path, role, desc string) {
	path = strings.TrimSpace(path)
	if path == "" || !studio.IsImageFile(path) {
		return
	}
	if role == "" {
		role = studio.LayerRoleReference
		if len(a.studioLayers.Peek()) == 0 {
			role = studio.LayerRoleBase
		}
	}
	hash, _ := studio.HashFileSHA256(path)
	cur := a.studioLayers.Peek()
	if len(cur) >= 12 {
		a.toast("参考图层最多支持 12 张")
		return
	}
	for _, existing := range cur {
		if (hash != "" && existing.SHA256 == hash) || existing.Path == path {
			a.toast("已跳过重复图片: " + filepath.Base(path))
			return
		}
	}
	next := append(append([]studio.LayerItem(nil), cur...), studio.LayerItem{
		ID:          fmt.Sprintf("lyr-%d", time.Now().UnixNano()),
		Path:        path,
		Name:        filepath.Base(path),
		Role:        role,
		Description: desc,
		Enabled:     true,
		SHA256:      hash,
	})
	a.studioLayers.Set(next)
}

func (a *App) handleDroppedStudioFiles(paths []string) {
	a.studioDragOver.Set(false)
	added := 0
	for _, p := range paths {
		if studio.IsImageFile(p) {
			a.AddStudioLayerFile(p, "", "")
			added++
		}
	}
	if added > 0 {
		a.toast(fmt.Sprintf("已添加 %d 张参考图", added))
	} else if len(paths) > 0 {
		a.toast("图片编辑工作台仅支持 PNG / JPG / WebP 图片")
	}
}

func (a *App) pickStudioLayerFiles() {
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:   a.Window,
			Title:    "选择参考图（可多选）",
			Multiple: true,
		})
		if err != nil || len(paths) == 0 {
			return
		}
		a.post(func() { a.handleDroppedStudioFiles(paths) })
	}()
}

func (a *App) toggleStudioLayer(id string) {
	a.studioLayers.Update(func(cur []studio.LayerItem) []studio.LayerItem {
		out := append([]studio.LayerItem(nil), cur...)
		for i := range out {
			if out[i].ID == id {
				out[i].Enabled = !out[i].Enabled
				break
			}
		}
		return out
	})
}

func (a *App) cycleStudioLayerRole(id string) {
	roles := []string{studio.LayerRoleBase, studio.LayerRoleProp, studio.LayerRoleElement, studio.LayerRoleReference}
	a.studioLayers.Update(func(cur []studio.LayerItem) []studio.LayerItem {
		out := append([]studio.LayerItem(nil), cur...)
		for i := range out {
			if out[i].ID == id {
				idx := slices.Index(roles, out[i].Role)
				out[i].Role = roles[(idx+1)%len(roles)]
				break
			}
		}
		return out
	})
}

func (a *App) removeStudioLayer(id string) {
	a.studioLayers.Update(func(cur []studio.LayerItem) []studio.LayerItem {
		out := make([]studio.LayerItem, 0, len(cur))
		for _, l := range cur {
			if l.ID != id {
				out = append(out, l)
			}
		}
		return out
	})
}

func (a *App) triggerStudioGenerate() {
	if a.studioGenerating.Peek() {
		return
	}
	customW, _ := strconv.Atoi(strings.TrimSpace(a.studioCustomW.Peek()))
	customH, _ := strconv.Atoi(strings.TrimSpace(a.studioCustomH.Peek()))
	count, _ := strconv.Atoi(strings.TrimSpace(a.studioCount.Peek()))
	if count < 1 || count > 4 {
		count = 1
	}

	req := studio.GenerateRequest{
		Model:          a.studioModel.Peek(),
		Prompt:         a.studioPrompt.Peek(),
		Scene:          a.studioScene.Peek(),
		FinalOverride:  a.studioFinalPrompt.Peek(),
		SizeMode:       a.studioSizeMode.Peek(),
		PresetSize:     a.studioPresetSize.Peek(),
		CustomWidth:    customW,
		CustomHeight:   customH,
		Quality:        a.studioQuality.Peek(),
		BackgroundMode: a.studioBgMode.Peek(),
		OutputFormat:   a.studioFormat.Peek(),
		Count:          count,
		Layers:         append([]studio.LayerItem(nil), a.studioLayers.Peek()...),
	}

	a.cfgMu.Lock()
	baseURL := a.cfg.BaseURL
	apiKey := a.cfg.APIKey
	a.cfgMu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	a.studioMu.Lock()
	a.studioCancel = cancel
	a.studioMu.Unlock()

	a.studioGenerating.Set(true)
	a.studioErr.Set("")

	go func() {
		defer func() {
			a.studioMu.Lock()
			a.studioCancel = nil
			a.studioMu.Unlock()
			a.post(func() { a.studioGenerating.Set(false) })
		}()
		res, err := studio.Generate(ctx, baseURL, apiKey, a.studioOutputDir(), req, a.llmProxyFunc())
		if err != nil {
			a.post(func() {
				if ctx.Err() == nil {
					a.studioErr.Set(err.Error())
				} else {
					a.toast("已取消生成")
				}
			})
			return
		}
		rec := studio.HistoryRecord{
			ID:             fmt.Sprintf("img-%d", time.Now().UnixNano()),
			Model:          res.Model,
			Mode:           res.Mode,
			Prompt:         req.Prompt,
			Scene:          req.Scene,
			FinalPrompt:    res.FinalPrompt,
			Size:           res.ResolvedSize,
			SizeMode:       req.SizeMode,
			Quality:        req.Quality,
			BackgroundMode: req.BackgroundMode,
			OutputFormat:   req.OutputFormat,
			Layers:         req.Layers,
			Images:         res.Images,
			CreatedAt:      time.Now(),
		}
		history, _ := studio.AppendHistory(a.HomeDir, rec)
		a.post(func() {
			a.studioHistory.Set(history)
			a.studioErr.Set("")
			a.toast(fmt.Sprintf("已生成 %d 张图片", len(res.Images)))
		})
	}()
}

func (a *App) cancelStudioGenerate() {
	a.studioMu.Lock()
	cancel := a.studioCancel
	a.studioMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (a *App) restoreStudioHistory(hr studio.HistoryRecord) {
	a.studioPrompt.Set(hr.Prompt)
	a.studioScene.Set(hr.Scene)
	a.studioFinalPrompt.Set("")
	if hr.SizeMode != "" {
		a.studioSizeMode.Set(hr.SizeMode)
	}
	if hr.Quality != "" {
		a.studioQuality.Set(hr.Quality)
	}
	if hr.BackgroundMode != "" {
		a.studioBgMode.Set(hr.BackgroundMode)
	}
	if hr.OutputFormat != "" {
		a.studioFormat.Set(hr.OutputFormat)
	}
	a.studioLayers.Set(append([]studio.LayerItem(nil), hr.Layers...))
	a.toast("已恢复该次生成参数")
}

func (a *App) sendStudioPromptChat() {
	text := strings.TrimSpace(a.studioChatInput.Peek())
	if text == "" || a.studioChatBusy.Peek() {
		return
	}
	a.studioChatInput.Set("")
	a.studioChatBusy.Set(true)

	userTurn := StudioChatTurn{ID: fmt.Sprintf("scu-%d", time.Now().UnixNano()), Role: "user", Content: text}
	a.studioChatTurns.Update(func(cur []StudioChatTurn) []StudioChatTurn {
		return append(append([]StudioChatTurn(nil), cur...), userTurn)
	})

	a.cfgMu.Lock()
	chatModel := a.cfg.Model
	sysBase := a.cfg.SystemPrompt
	a.cfgMu.Unlock()
	if m := strings.TrimSpace(a.selectedModel.Peek()); m != "" {
		chatModel = m
	}

	curComposed := studio.ComposeFinalPrompt(
		a.studioPrompt.Peek(),
		a.studioScene.Peek(),
		a.studioLayers.Peek(),
		a.studioSizeMode.Peek(),
		a.studioBgMode.Peek(),
	)
	sys := "你是资深视觉提示词导演。请根据当前工作台上下文和用户要求，直接给出可直接用于图像生成/编辑模型的高质量提示词（包含主体、构图、光线、材质、风格、版式细节）。回复简洁清晰，不要输出多余寒暄或 Markdown 代码块。"
	if strings.TrimSpace(sysBase) != "" {
		sys = sysBase + "\n\n" + sys
	}
	if curComposed != "" {
		sys += "\n\n当前工作台参数：\n" + curComposed
	}

	msgs := []llm.Message{{Role: "system", Content: sys}}
	for _, t := range a.studioChatTurns.Peek() {
		msgs = append(msgs, llm.Message{Role: t.Role, Content: t.Content})
	}

	go func() {
		client := a.newLLMClient()
		reply, err := client.Complete(context.Background(), chatModel, msgs, nil)
		a.post(func() {
			a.studioChatBusy.Set(false)
			content := strings.TrimSpace(reply)
			if err != nil {
				content = "润色失败：" + err.Error()
			}
			a.studioChatTurns.Update(func(cur []StudioChatTurn) []StudioChatTurn {
				return append(append([]StudioChatTurn(nil), cur...), StudioChatTurn{
					ID:      fmt.Sprintf("sca-%d", time.Now().UnixNano()),
					Role:    "assistant",
					Content: content,
				})
			})
		})
	}()
}

func (a *App) studioView() {
	ui.Column().
		Style(stPane).
		OnFileDragOver(func(over bool) { a.studioDragOver.Set(over) }).
		OnFileDrop(a.handleDroppedStudioFiles).
		Children(func() {
			a.topBar("图片编辑", func() {
				ui.Show(func() bool { return len(a.imageModels.Get()) > 0 }, func() {
					ui.Select(a.studioModel, a.imageModels).Label("图像模型").Style(s.MinWidth(148), s.Radius(8))
				})
				ui.Button(func() string {
					if a.studioShowChat.Get() {
						return "收起提示词助手"
					}
					return "提示词助手"
				}).Style(stGhostBtn).OnClick(func() {
					a.studioShowChat.Set(!a.studioShowChat.Peek())
				})
				ui.Button("输出目录").Style(stGhostBtn).OnClick(a.openStudioOutputDir)
				ui.Button("清空").Style(stGhostBtn).OnClick(func() {
					a.studioPrompt.Set("")
					a.studioScene.Set("")
					a.studioFinalPrompt.Set("")
					a.studioLayers.Set(nil)
					a.studioErr.Set("")
				})
			})

			ui.Box().Style(s.Width(s.Fill), s.Grow(1)).Children(func() {
				ui.Show(a.studioShowChat,
					func() {
						ui.Split(a.studioSplitPos, a.studioMainPane, a.studioPromptChatPane).
							Reset(620).
							Style(stFill)
					},
					a.studioMainPane,
				)
			})
		})
}

func (a *App) studioMainPane() {
	ui.ScrollView().Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(16, 22), s.Align(s.Center)).Children(func() {
		ui.Column().Style(s.Width(s.Fill), s.MaxWidth(780), s.Gap(14)).Children(func() {
			ui.Show(a.studioDragOver, func() {
				ui.Box().Style(stDropOverlay).Children(func() {
					ui.Text("松开鼠标将图片加入参考图层（自动 SHA-256 去重）").
						Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(s.Palette.Accent))
				})
			})

			ui.Show(func() bool { return strings.TrimSpace(a.setAPIKey.Get()) == "" && !strings.Contains(a.setBaseURL.Get(), "127.0.0.1") && !strings.Contains(a.setBaseURL.Get(), "localhost") }, func() {
				ui.Row().Style(stCard, s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(10)).Children(func() {
					ui.Text("尚未配置大模型 API Key，请前往「大模型设置」填写接口地址与密钥后即可生图/改图。").Style(stMuted, s.Grow(1))
					ui.Button("去设置").Style(s.Padding(4, 12), s.Radius(7), s.FontSize(12)).OnClick(func() {
						a.activeNav.Set(NavSettings)
					})
				})
			})

			ui.Show(func() bool { return a.studioErr.Get() != "" }, func() {
				ui.Box().Style(stErrorBanner).Children(func() {
					ui.Text(a.studioErr).Style(s.FontSize(13), s.TextColor(s.Palette.Danger))
				})
			})

			// Card 1: Prompt, Scene & Final Override
			ui.Column().Style(stCard, s.Gap(10)).Children(func() {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
					ui.Text("画面描述 / 改图指令").Style(stSectionH)
					ui.Text(func() string {
						if len(a.studioLayers.Get()) > 0 {
							return fmt.Sprintf("图生图 / 编辑模式（%d 个参考层）", len(a.studioLayers.Get()))
						}
						return "文生图模式"
					}).Style(stMuted)
				})
				ui.TextArea(a.studioPrompt).
					Lines(3, 6).
					Placeholder("描述主体、构图、风格、光线、材质、或针对底图的局部修改要求…").
					Label("绘图提示词").
					Style(s.Width(s.Fill), s.MinHeight(72))

				ui.TextInput(a.studioScene).
					Placeholder("可选使用场景（如：电商主图、发布会海报、App 图标）").
					Label("使用场景").
					Style(s.Width(s.Fill))

				ui.Show(func() bool { return strings.TrimSpace(a.studioFinalPrompt.Get()) != "" }, func() {
					ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
							ui.Badge("已应用最终 Prompt").Style(stBadgeSuccess)
							ui.Button("清除覆盖").Style(stGhostBtn).OnClick(func() { a.studioFinalPrompt.Set("") })
						})
						ui.TextArea(a.studioFinalPrompt).
							Lines(2, 5).
							Label("最终 Prompt").
							Style(s.Width(s.Fill), s.MinHeight(54))
					})
				})
			})

			// Card 2: Reference Layers (drag-drop or file picker, SHA-256 dedup)
			ui.Column().Style(stCard, s.Gap(8)).Children(func() {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
					ui.Text("参考图层（可直接拖入图片）").Style(stSectionH)
					ui.Button("+ 添加图片").Style(s.Padding(4, 10), s.Radius(7), s.FontSize(12)).OnClick(a.pickStudioLayerFiles)
				})

				ui.DynamicOn(func() string {
					ls := a.studioLayers.Get()
					var b strings.Builder
					for _, l := range ls {
						fmt.Fprintf(&b, "%s:%s:%v|", l.ID, l.Role, l.Enabled)
					}
					return b.String()
				}, func(_ string) {
					ls := a.studioLayers.Peek()
					if len(ls) == 0 {
						ui.Text("未添加参考图时走文生图；拖入底图/道具/风格参考图自动切换为多图层改图。").Style(stMuted)
						return
					}
					ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
						for _, item := range ls {
							l := item
							ui.Row().Style(stToolRow, s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
								ui.Row().Style(s.Align(s.Center), s.Gap(8), s.Grow(1)).Children(func() {
									if src := a.loadImageSourceCached(l.Path); src != nil {
										imgSrc := src
										ui.Image(func() ui.ImageSource { return imgSrc }).Style(s.Width(36), s.Height(36), s.Radius(6))
									}
									ui.Column().Style(s.Grow(1), s.Gap(2)).Children(func() {
										ui.Text(l.Name).Style(s.FontSize(12), s.FontWeight(s.Medium), s.NoWrap(true))
										status := "已启用"
										if !l.Enabled {
											status = "已禁用"
										}
										ui.Text(studio.LayerRoleLabel(l.Role) + " · " + status).Style(stMuted)
									})
								})
								ui.Row().Style(s.Gap(4)).Children(func() {
									ui.Button("类型: "+studio.LayerRoleLabel(l.Role)).Style(stGhostBtn).OnClick(func() { a.cycleStudioLayerRole(l.ID) })
									enText := "禁用"
									if !l.Enabled {
										enText = "启用"
									}
									ui.Button(enText).Style(stGhostBtn).OnClick(func() { a.toggleStudioLayer(l.ID) })
									ui.Button("移除").Style(stGhostBtn).OnClick(func() { a.removeStudioLayer(l.ID) })
								})
							})
						}
					})
				})
			})

			// Card 3: Parameters & Generate button
			ui.Column().Style(stCard, s.Gap(10)).Children(func() {
				ui.Row().Style(s.Width(s.Fill), s.Gap(10), s.Wrap(true), s.Align(s.Center)).Children(func() {
					ui.Select(a.studioSizeMode, []string{"auto", "preset", "custom", "carousel-390", "carousel-750", "carousel-1920", "carousel"}).Label("尺寸模式")
					ui.Show(func() bool { return a.studioSizeMode.Get() == "preset" }, func() {
						ui.Select(a.studioPresetSize, []string{"1024x1024", "1536x1024", "1024x1536"}).Label("预设尺寸")
					})
					ui.Show(func() bool { return a.studioSizeMode.Get() == "custom" }, func() {
						ui.TextInput(a.studioCustomW).Placeholder("宽(16倍数)").Label("自定义宽").Style(s.Width(96))
						ui.TextInput(a.studioCustomH).Placeholder("高(16倍数)").Label("自定义高").Style(s.Width(96))
					})
					ui.Select(a.studioQuality, func() []string {
						if studio.IsFlexibleGptImageModel(a.studioModel.Get()) {
							return []string{"auto", "low", "medium", "high", "xhigh", "max"}
						}
						return []string{"auto", "low", "medium", "high"}
					}).Label("画质")
					ui.Select(a.studioBgMode, []string{studio.BackgroundOpaque, studio.BackgroundTransparent}).Label("背景")
					ui.Select(a.studioFormat, []string{"png", "webp", "jpeg"}).Label("格式")
					ui.Select(a.studioCount, []string{"1", "2", "3", "4"}).Label("张数")
				})

				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
					ui.Text(func() string {
						if a.studioBgMode.Get() == studio.BackgroundTransparent {
							return "透明背景模式将自动使用 PNG 输出"
						}
						if strings.HasPrefix(a.studioSizeMode.Get(), "carousel") {
							return "轮播模式已自动附加四周 3% 安全区约束"
						}
						if studio.IsFlexibleGptImageModel(a.studioModel.Get()) {
							return "当前模型支持 2.5+ 灵活尺寸与 xhigh / max 扩展画质"
						}
						return ""
					}).Style(stMuted)

					ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
						ui.Show(a.studioGenerating,
							func() {
								ui.Spinner().Style(s.Width(14), s.Height(14))
								ui.Button("取消生成").Style(s.Radius(8), s.Padding(6, 14)).OnClick(a.cancelStudioGenerate)
							},
							func() {
								ui.PrimaryButton("生成图片").
									Style(s.Radius(8), s.Padding(6, 18)).
									OnClick(a.triggerStudioGenerate)
							},
						)
					})
				})
			})

			// Card 4: Results & Local History Gallery
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Padding(4, 2, 0, 2)).Children(func() {
				ui.Text("生成结果与历史").Style(stSectionH)
				ui.Text(func() string { return fmt.Sprintf("%d 条记录", len(a.studioHistory.Get())) }).Style(stMuted)
			})

			ui.DynamicOn(func() string {
				hs := a.studioHistory.Get()
				var b strings.Builder
				for _, h := range hs {
					b.WriteString(h.ID)
					b.WriteByte('|')
				}
				return b.String()
			}, func(_ string) {
				hs := a.studioHistory.Peek()
				if len(hs) == 0 {
					ui.Column().Style(stCard, s.Align(s.Center), s.Padding(24, 16)).Children(func() {
						ui.Text("暂无生图记录，输入画面描述或拖入参考图后点击「生成图片」。").Style(stMuted)
					})
					return
				}
				ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
					for _, item := range hs {
						hr := item
						ui.Column().Style(stCard, s.Gap(8)).Children(func() {
							ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
								ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
									ui.Badge(hr.Model).Style(stBadgeAccent)
									ui.Badge(hr.Size)
									ui.Badge(hr.Quality)
									ui.Text(hr.CreatedAt.Local().Format("01-02 15:04")).Style(stMuted)
								})
								ui.Button("恢复参数").Style(stGhostBtn).OnClick(func() { a.restoreStudioHistory(hr) })
							})
							if hr.Prompt != "" {
								ui.Text(hr.Prompt).Style(s.FontSize(12), s.TextColor(s.Palette.Text))
							}
							ui.Row().Style(s.Width(s.Fill), s.Gap(10), s.Wrap(true)).Children(func() {
								for _, img := range hr.Images {
									im := img
									ui.Column().Style(
										s.Padding(6),
										s.Gap(6),
										s.Radius(10),
										s.Background(s.Palette.Background),
										s.BorderWidth(1),
										s.BorderColor(s.Palette.Border),
									).Children(func() {
										if src := a.loadImageSourceCached(im.Path); src != nil {
											imgSrc := src
											ui.Image(func() ui.ImageSource { return imgSrc }).Style(s.Width(200), s.Height(200), s.Radius(8))
										}
										ui.Row().Style(s.Gap(4), s.Wrap(true)).Children(func() {
											ui.Button("打开").Style(stGhostBtn).OnClick(func() { _ = mygo.Shell.OpenPath(im.Path) })
											ui.Button("所在目录").Style(stGhostBtn).OnClick(func() { a.revealFileInFolder(im.Path) })
											ui.Button("另存为").Style(stGhostBtn).OnClick(func() { a.saveImageFileAs(im.Path) })
											ui.Button("设为底图").Style(stGhostBtn).OnClick(func() {
												a.AddStudioLayerFile(im.Path, studio.LayerRoleBase, "")
											})
										})
									})
								}
							})
						})
					}
				})
			})
		})
	})
}

func (a *App) studioPromptChatPane() {
	ui.Column().Style(
		stPane,
		s.BorderWidth(0, 0, 0, 1),
		s.BorderColor(s.Palette.Border),
	).Children(func() {
		ui.Row().Style(
			s.Width(s.Fill),
			s.Padding(10, 14),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
			s.BorderWidth(0, 0, 1, 0),
			s.BorderColor(s.Palette.Border),
		).Children(func() {
			ui.Column().Style(s.Gap(2)).Children(func() {
				ui.Text("提示词对话助手").Style(stSectionH)
				ui.Text(func() string {
					m := a.selectedModel.Get()
					if m == "" {
						return "使用「大模型设置」中的对话模型"
					}
					return "模型 · " + m
				}).Style(stMuted)
			})
			ui.Button("清空").Style(stGhostBtn).OnClick(func() { a.studioChatTurns.Set(nil) })
		})

		ui.ScrollView().Style(s.Width(s.Fill), s.Grow(1), s.Padding(12, 14), s.Gap(10)).Children(func() {
			ui.Show(func() bool { return len(a.studioChatTurns.Get()) == 0 }, func() {
				ui.Text("用配置的文字大模型打磨画面方案，满意后一键「应用为最终 Prompt」直接生图或改图。").Style(stMuted)
			})
			ui.For(a.studioChatTurns, func(t StudioChatTurn) string { return t.ID }, func(t StudioChatTurn) {
				turn := t
				if turn.Role == "user" {
					ui.Row().Style(s.Width(s.Fill), s.Justify(s.End)).Children(func() {
						ui.Box().Style(stUserBubble, s.MaxWidth(280)).Children(func() {
							ui.Text(turn.Content).Style(s.FontSize(12))
						})
					})
					return
				}
				ui.Column().Style(stCard, s.Gap(6), s.Padding(10, 12)).Children(func() {
					ui.Text(turn.Content).Style(s.FontSize(12), s.TextColor(s.Palette.Text))
					ui.Row().Style(s.Gap(6)).Children(func() {
						ui.PrimaryButton("应用为最终 Prompt").
							Style(s.Padding(3, 10), s.Radius(6), s.FontSize(11)).
							OnClick(func() {
								a.studioFinalPrompt.Set(turn.Content)
								a.toast("已应用为最终 Prompt")
							})
						ui.Button("复制").Style(stGhostBtn).OnClick(func() { a.copyTextToClipboard(turn.Content) })
					})
				})
			})
		})

		ui.Row().Style(
			s.Width(s.Fill),
			s.Padding(10, 12),
			s.Gap(6),
			s.BorderWidth(1, 0, 0, 0),
			s.BorderColor(s.Palette.Border),
		).Children(func() {
			ui.TextInput(a.studioChatInput).
				Placeholder("说说想怎么改画面/光线/构图…").
				OnSubmit(a.sendStudioPromptChat).
				Label("提示词助手输入").
				Style(s.Grow(1))
			ui.PrimaryButton(func() string {
				if a.studioChatBusy.Get() {
					return "…"
				}
				return "发送"
			}).Disabled(a.studioChatBusy).Style(s.Padding(5, 12), s.Radius(7)).OnClick(a.sendStudioPromptChat)
		})
	})
}
