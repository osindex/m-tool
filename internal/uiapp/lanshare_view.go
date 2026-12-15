package uiapp

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"mcore/internal/config"
	"mcore/internal/lanshare"
)

// LanShareEngine exposes the active LAN engine for tests and integrations.
func (a *App) LanShareEngine() *lanshare.Engine {
	a.lanMu.Lock()
	defer a.lanMu.Unlock()
	return a.lanEngine
}

// ConfigureLanShareForTest restarts the LAN engine with deterministic ports/dirs for tests.
func (a *App) ConfigureLanShareForTest(listenAddr string, discoveryPort int, receiveDir string) {
	a.lanMu.Lock()
	a.lanTestListenAddr = listenAddr
	a.lanTestDiscPort = discoveryPort
	a.lanTestRecvDir = receiveDir
	old := a.lanEngine
	a.lanEngine = nil
	a.lanMu.Unlock()
	if old != nil {
		old.Stop()
	}
	a.startLanShareEngine()
}

func (a *App) startLanShareEngine() {
	a.lanMu.Lock()
	if a.lanEngine != nil && a.lanEngine.Running() {
		a.lanMu.Unlock()
		return
	}
	recvDir := a.lanTestRecvDir
	if recvDir == "" {
		a.cfgMu.Lock()
		recvDir = a.cfg.LanReceiveDir
		a.cfgMu.Unlock()
	}
	cfg := lanshare.Config{
		DeviceName:    a.lanOwnName(),
		Version:       "0.1.0",
		ReceiveDir:    recvDir,
		ListenAddr:    a.lanTestListenAddr,
		DiscoveryPort: a.lanTestDiscPort,
		OnStateChange: func() {
			a.post(a.refreshLanShareSignals)
		},
		OnOffer: func(off lanshare.PendingOffer) {
			a.post(func() {
				a.refreshLanShareSignals()
				sender := a.lanPeerDisplayName(off.FromPeer, off.FromName)
				a.toast(fmt.Sprintf("%s 发来 %d 个文件，请确认接收", sender, len(off.Files)))
			})
		},
		OnChat: func(msg lanshare.ChatMessage) {
			a.post(func() {
				a.refreshLanShareSignals()
				if a.activeNav.Peek() != NavLanShare || a.lanActiveChannel.Peek() != msg.Channel {
					a.lanUnreadCount.Update(func(v int) int { return v + 1 })
				}
				if a.activeNav.Peek() != NavLanShare {
					sender := a.lanPeerDisplayName(msg.FromPeer, msg.FromName)
					a.toast(fmt.Sprintf("局域网消息 · %s: %s", sender, msg.Text))
				}
			})
		},
	}
	eng := lanshare.NewEngine(cfg)
	a.lanEngine = eng
	a.lanMu.Unlock()

	if err := eng.Start(); err != nil {
		a.post(func() { a.lanErr.Set(err.Error()) })
		return
	}
	a.post(func() {
		a.lanErr.Set("")
		a.refreshLanShareSignals()
	})
}

func (a *App) stopLanShareEngine() {
	a.lanMu.Lock()
	eng := a.lanEngine
	a.lanEngine = nil
	a.lanMu.Unlock()
	if eng != nil {
		eng.Stop()
	}
}

func (a *App) lanOwnName() string {
	a.cfgMu.Lock()
	custom := strings.TrimSpace(a.cfg.LanDeviceName)
	a.cfgMu.Unlock()
	if custom != "" {
		return custom
	}
	if h, err := os.Hostname(); err == nil && strings.TrimSpace(h) != "" {
		return h
	}
	return "MCore 设备"
}

// SaveLanDeviceName updates this device's broadcast nickname for LAN chat & transfer.
func (a *App) SaveLanDeviceName() {
	name := strings.TrimSpace(a.lanMyName.Peek())
	if name == "" {
		a.toast("请输入本机显示名称")
		return
	}
	a.cfgMu.Lock()
	a.cfg.LanDeviceName = name
	_ = config.Save(a.HomeDir, a.cfg)
	a.cfgMu.Unlock()
	if eng := a.LanShareEngine(); eng != nil {
		eng.SetDeviceName(name)
	}
	a.toast("本机局域网名称已更新为：" + name)
}

// SetLanPeerAlias saves or clears a custom remark/nickname for a specific LAN peer.
func (a *App) SetLanPeerAlias(peerID, alias string) {
	peerID = strings.TrimSpace(peerID)
	alias = strings.TrimSpace(alias)
	if peerID == "" {
		return
	}
	a.lanPeerAliases.Update(func(cur map[string]string) map[string]string {
		next := make(map[string]string, len(cur)+1)
		for k, v := range cur {
			next[k] = v
		}
		if alias == "" {
			delete(next, peerID)
		} else {
			next[peerID] = alias
		}
		return next
	})
	a.cfgMu.Lock()
	if a.cfg.LanPeerAliases == nil {
		a.cfg.LanPeerAliases = map[string]string{}
	}
	if alias == "" {
		delete(a.cfg.LanPeerAliases, peerID)
	} else {
		a.cfg.LanPeerAliases[peerID] = alias
	}
	_ = config.Save(a.HomeDir, a.cfg)
	a.cfgMu.Unlock()

	a.lanEditingAliasID.Set("")
	a.lanAliasInput.Set("")
	if alias == "" {
		a.toast("已清除设备备注")
	} else {
		a.toast("已备注为：" + alias)
	}
}

func (a *App) lanPeerDisplayName(peerID, fallbackName string) string {
	if peerID != "" {
		if alias := strings.TrimSpace(a.lanPeerAliases.Peek()[peerID]); alias != "" {
			return alias
		}
	}
	if strings.TrimSpace(fallbackName) != "" {
		return fallbackName
	}
	return "局域网设备"
}

func (a *App) lanPeerDisplayNameReactive(peerID, fallbackName string) string {
	aliases := a.lanPeerAliases.Get()
	if peerID != "" {
		if alias := strings.TrimSpace(aliases[peerID]); alias != "" {
			return alias
		}
	}
	if strings.TrimSpace(fallbackName) != "" {
		return fallbackName
	}
	return "局域网设备"
}

func (a *App) refreshLanShareSignals() {
	eng := a.LanShareEngine()
	if eng == nil {
		a.lanRunning.Set(false)
		return
	}
	a.lanRunning.Set(eng.Running())
	a.lanAddress.Set(eng.Address())
	a.lanReceiveDir.Set(eng.ReceiveDir())
	a.lanPeers.Set(eng.Peers())
	a.lanOffers.Set(eng.PendingOffers())
	a.lanShares.Set(eng.WebShares())
	a.lanHistory.Set(eng.History())
	a.lanChats.Set(eng.ChatMessages())
}

func (a *App) stageLanShareFiles(paths []string) {
	a.lanDragOver.Set(false)
	added := 0
	a.lanStagedFiles.Update(func(cur []string) []string {
		next := append([]string(nil), cur...)
		for _, p := range paths {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			info, err := os.Stat(p)
			if err != nil || info.IsDir() {
				continue
			}
			if !slices.Contains(next, p) {
				next = append(next, p)
				added++
			}
		}
		return next
	})
	if added > 0 {
		a.toast(fmt.Sprintf("已加入 %d 个待发文件", added))
	}
}

func (a *App) pickLanShareFiles() {
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:   a.Window,
			Title:    "选择要通过局域网共享的文件",
			Multiple: true,
		})
		if err != nil || len(paths) == 0 {
			return
		}
		a.post(func() { a.stageLanShareFiles(paths) })
	}()
}

func (a *App) pickLanReceiveDir() {
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:      a.Window,
			Title:       "选择局域网文件接收目录",
			DefaultPath: a.lanReceiveDir.Peek(),
			Directory:   true,
		})
		if err != nil || len(paths) == 0 {
			return
		}
		chosen := paths[0]
		a.post(func() {
			a.cfgMu.Lock()
			a.cfg.LanReceiveDir = chosen
			_ = config.Save(a.HomeDir, a.cfg)
			a.cfgMu.Unlock()
			if eng := a.LanShareEngine(); eng != nil {
				eng.SetReceiveDir(chosen)
			}
			a.toast("接收目录已更新")
		})
	}()
}

func (a *App) addManualLanPeer() {
	addr := strings.TrimSpace(a.lanManualAddr.Peek())
	if addr == "" {
		return
	}
	eng := a.LanShareEngine()
	if eng == nil {
		return
	}
	a.lanErr.Set("")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		p, err := eng.AddManualPeer(ctx, addr)
		a.post(func() {
			if err != nil {
				a.lanErr.Set(err.Error())
				a.toast(err.Error())
				return
			}
			a.lanManualAddr.Set("")
			a.lanActiveChannel.Set(p.PeerID)
			a.toast("已连接设备: " + a.lanPeerDisplayName(p.PeerID, p.Name))
		})
	}()
}

func (a *App) findLanPeerByID(peerID string) (lanshare.Peer, bool) {
	for _, p := range a.lanPeers.Peek() {
		if p.PeerID == peerID {
			return p, true
		}
	}
	return lanshare.Peer{}, false
}

func (a *App) sendLanChatMessage() {
	text := strings.TrimSpace(a.lanChatInput.Peek())
	if text == "" {
		return
	}
	eng := a.LanShareEngine()
	if eng == nil {
		return
	}
	ch := a.lanActiveChannel.Peek()
	var targetPeer lanshare.Peer
	var peerFound bool
	if ch != "" && ch != lanshare.ChannelAll {
		targetPeer, peerFound = a.findLanPeerByID(ch)
	}
	a.lanChatInput.Set("")
	a.lanErr.Set("")

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var err error
		if ch == "" || ch == lanshare.ChannelAll {
			err = eng.BroadcastChat(ctx, text)
		} else if peerFound {
			err = eng.SendDirectChat(ctx, targetPeer, text)
		} else {
			err = fmt.Errorf("目标设备当前不在线")
		}
		if err != nil {
			a.post(func() {
				a.lanErr.Set(err.Error())
				a.toast(err.Error())
			})
		}
	}()
}

func (a *App) sendStagedFilesToPeer(peer lanshare.Peer) {
	if a.lanSending.Peek() {
		return
	}
	files := append([]string(nil), a.lanStagedFiles.Peek()...)
	if len(files) == 0 {
		a.toast("请先拖拽或选择要发送的文件")
		return
	}
	eng := a.LanShareEngine()
	if eng == nil {
		return
	}
	targetName := a.lanPeerDisplayName(peer.PeerID, peer.Name)
	a.lanSending.Set(true)
	a.lanErr.Set("")
	a.lanProgress.Set("准备发送到 " + targetName + "…")

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()
		err := eng.SendFiles(ctx, peer, files, func(stage string, sent, total int64) {
			msg := stage
			if total > 0 && sent > 0 {
				pct := int(float64(sent) * 100 / float64(total))
				msg = fmt.Sprintf("%s %d%% (%s / %s)", stage, pct, lanshare.FormatBytes(sent), lanshare.FormatBytes(total))
			}
			a.post(func() { a.lanProgress.Set(msg) })
		})
		a.post(func() {
			a.lanSending.Set(false)
			if err != nil {
				a.lanProgress.Set("")
				a.lanErr.Set(err.Error())
				a.toast("发送失败: " + err.Error())
				return
			}
			sentSet := make(map[string]struct{}, len(files))
			for _, f := range files {
				sentSet[f] = struct{}{}
			}
			a.lanStagedFiles.Update(func(cur []string) []string {
				out := make([]string, 0, len(cur))
				for _, p := range cur {
					if _, done := sentSet[p]; !done {
						out = append(out, p)
					}
				}
				return out
			})
			a.lanProgress.Set("传输完成（SHA-256 校验通过）")
			a.toast("已发送给 " + targetName)
		})
	}()
}

func (a *App) createWebSharesFromStaged() {
	files := append([]string(nil), a.lanStagedFiles.Peek()...)
	if len(files) == 0 {
		a.toast("请先拖拽或选择要共享的文件")
		return
	}
	eng := a.LanShareEngine()
	if eng == nil {
		return
	}
	pin := strings.TrimSpace(a.lanSharePIN.Peek())
	var lastURL string
	for _, f := range files {
		if link, err := eng.CreateWebShare(f, pin); err == nil {
			lastURL = link.URL
		}
	}
	if lastURL != "" {
		a.lanStagedFiles.Set(nil)
		a.copyTextToClipboard(lastURL)
		a.toast("已生成局域网下载链接并复制到剪贴板")
	}
}

// incomingLanOfferBanner surfaces pending file transfers on ANY tab so the user can accept/reject immediately.
func (a *App) incomingLanOfferBanner() {
	ui.Show(func() bool { return len(a.lanOffers.Get()) > 0 }, func() {
		ui.Dynamic(func() {
			offers := a.lanOffers.Get()
			if len(offers) == 0 {
				return
			}
			off := offers[0]
			sender := a.lanPeerDisplayNameReactive(off.FromPeer, off.FromName)
			var total int64
			for _, f := range off.Files {
				total += f.Size
			}
			summary := fmt.Sprintf("%s 请求发送 %d 个文件（共 %s）", sender, len(off.Files), lanshare.FormatBytes(total))
			if len(off.Files) == 1 {
				summary = fmt.Sprintf("%s 请求发送 %s（%s）", sender, off.Files[0].Name, lanshare.FormatBytes(total))
			}
			ui.Row().Style(
				s.Width(s.Fill),
				s.Padding(9, 16),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.Gap(10),
				s.Background(s.Palette.Surface),
				s.BorderWidth(0, 0, 1, 4),
				s.BorderColor(s.Palette.Success),
			).Children(func() {
				ui.Row().Style(s.Gap(8), s.Align(s.Center), s.Grow(1), s.Wrap(true)).Children(func() {
					ui.Badge("局域网快传").Style(stBadgeSuccess)
					ui.Text(summary).Style(s.FontSize(13), s.FontWeight(s.Medium))
				})
				ui.Row().Style(s.Gap(8)).Children(func() {
					ui.Button("拒绝").Style(s.Padding(4, 10), s.Radius(7)).OnClick(func() {
						if eng := a.LanShareEngine(); eng != nil {
							_ = eng.RejectOffer(off.OfferID)
						}
					})
					ui.PrimaryButton("接收文件").Style(s.Padding(4, 12), s.Radius(7)).OnClick(func() {
						if eng := a.LanShareEngine(); eng != nil {
							_ = eng.AcceptOffer(off.OfferID)
							a.activeNav.Set(NavLanShare)
							a.toast("已同意接收，正在传输…")
						}
					})
				})
			})
		})
	})
}

func (a *App) lanShareView() {
	leftWidth := ui.NewSignal[float32](286)

	ui.Column().
		Style(stPane).
		OnFileDragOver(func(over bool) { a.lanDragOver.Set(over) }).
		OnFileDrop(func(paths []string) { a.stageLanShareFiles(paths) }).
		Children(func() {
			a.topBar("局域网传输与聊天", func() {
				ui.Show(a.lanRunning, func() {
					ui.Badge(func() string { return "在线 · " + a.lanAddress.Get() }).Style(stBadgeSuccess)
				})
				ui.Segmented(a.lanTab, "聊天与快传", "链接与记录").Label("视图")
				ui.Button("复制地址").Style(stGhostBtn).OnClick(func() {
					if addr := a.lanAddress.Peek(); addr != "" {
						a.copyTextToClipboard(addr)
					}
				})
				ui.Button("接收目录").Style(stGhostBtn).OnClick(func() {
					dir := a.lanReceiveDir.Peek()
					if dir != "" {
						_ = os.MkdirAll(dir, 0o755)
						_ = mygo.Shell.OpenPath(dir)
					}
				})
			})

			// My LAN Nickname Bar (so colleagues immediately recognize who I am in LAN chat).
			ui.Row().Style(
				s.Width(s.Fill),
				s.Padding(8, 16),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.Gap(10),
				s.Wrap(true),
				s.Background(s.Palette.Surface),
				s.BorderWidth(0, 0, 1, 0),
				s.BorderColor(s.Palette.Border),
			).Children(func() {
				ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
					ui.Text("我的局域网昵称").Style(s.FontSize(12), s.FontWeight(s.Medium))
					ui.TextInput(a.lanMyName).
						Placeholder("输入我的名称（如：张三-主开发机）").
						OnSubmit(a.SaveLanDeviceName).
						Label("我的局域网名称").
						Style(s.Width(210))
					ui.PrimaryButton("保存昵称").
						Style(s.Padding(4, 10), s.Radius(6), s.FontSize(11)).
						OnClick(a.SaveLanDeviceName)
				})
				ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
					ui.Button("+ 选择文件").Style(s.Padding(4, 10), s.Radius(6), s.FontSize(11)).OnClick(a.pickLanShareFiles)
					ui.Button("更改接收目录").Style(stGhostBtn).OnClick(a.pickLanReceiveDir)
				})
			})

			ui.Show(a.lanDragOver, func() {
				ui.Box().Style(stDropOverlay, s.Margin(8, 16, 0, 16)).Children(func() {
					ui.Text("松开鼠标将文件加入待发列表，可直发给同事或生成局域网下载链接").
						Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(s.Palette.Accent))
				})
			})

			ui.TabPanels(a.lanTab,
				func() {
					ui.Split(leftWidth, a.lanPeersPane, a.lanChatAndTransferPane).
						Reset(286).
						Style(s.Width(s.Fill), s.Grow(1))
				},
				a.lanSharesAndHistoryPane,
			)
		})
}

func (a *App) lanPeersPane() {
	ui.Column().Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Background(s.Palette.Surface),
		s.BorderWidth(0, 1, 0, 0),
		s.BorderColor(s.Palette.Border),
		s.Padding(10),
		s.Gap(8),
	).Children(func() {
		ui.Text("在线设备与聊天室").Style(s.FontSize(12), s.FontWeight(s.Semibold), s.TextColor(s.Palette.TextMuted))

		// Group broadcast channel item
		ui.Button("📢 局域网群聊（所有人）").
			Style(
				s.Width(s.Fill),
				s.Justify(s.Start),
				s.Padding(8, 10),
				s.Radius(8),
				s.FontSize(12),
				s.FontWeight(s.Medium),
				s.When(func() bool {
					ch := a.lanActiveChannel.Get()
					return ch == "" || ch == lanshare.ChannelAll
				},
					s.Background(s.Palette.Selection),
					s.BorderColor(s.Palette.Accent),
				),
			).
			OnClick(func() {
				a.lanActiveChannel.Set(lanshare.ChannelAll)
				a.lanUnreadCount.Set(0)
			})

		// Manual IP:Port connect
		ui.Row().Style(s.Width(s.Fill), s.Gap(6), s.Align(s.Center)).Children(func() {
			ui.TextInput(a.lanManualAddr).
				Placeholder("直连 IP:端口 (如 192.168.1.25:42778)").
				OnSubmit(a.addManualLanPeer).
				Label("手动直连设备地址").
				Style(s.Grow(1))
			ui.Button("直连").Style(s.Padding(4, 9), s.Radius(6), s.FontSize(11)).OnClick(a.addManualLanPeer)
		})

		ui.ScrollView().Style(s.Width(s.Fill), s.Grow(1), s.Gap(6)).Children(func() {
			ui.Dynamic(func() {
				peers := a.lanPeers.Get()
				aliases := a.lanPeerAliases.Get()
				editingID := a.lanEditingAliasID.Get()
				if len(peers) == 0 {
					ui.Column().Style(s.Padding(12, 6), s.Gap(4)).Children(func() {
						ui.Text("暂未发现其他在线设备").Style(stMuted)
						ui.Text("同一局域网打开本程序会自动出现；若 Wi-Fi 隔离广播，可在上方输入对方 IP:端口直连。").Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
					})
					return
				}
				for _, item := range peers {
					p := item
					alias := strings.TrimSpace(aliases[p.PeerID])
					displayName := p.Name
					subName := p.Address
					if alias != "" {
						displayName = alias
						subName = p.Name + " · " + p.Address
					}
					isActive := a.lanActiveChannel.Get() == p.PeerID
					isEditing := editingID == p.PeerID

					ui.Column().Style(
						s.Width(s.Fill),
						s.Padding(8, 10),
						s.Gap(6),
						s.Radius(8),
						s.Background(s.Palette.Background),
						s.BorderWidth(1),
						s.BorderColor(s.Palette.Border),
						s.When(func() bool { return isActive },
							s.Background(s.Palette.Selection),
							s.BorderColor(s.Palette.Accent),
						),
					).Children(func() {
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(6)).Children(func() {
							ui.Button(displayName).
								Style(
									s.Grow(1),
									s.Justify(s.Start),
									s.Padding(2, 4),
									s.Background(s.Transparent),
									s.BorderWidth(0),
									s.FontSize(13),
									s.FontWeight(s.Semibold),
								).
								OnClick(func() {
									a.lanActiveChannel.Set(p.PeerID)
									a.lanUnreadCount.Set(0)
								})
							ui.Button("备注").
								Tooltip("为该设备设置自定义备注名，方便局域网聊天识别").
								Style(stGhostBtn).
								OnClick(func() {
									if a.lanEditingAliasID.Peek() == p.PeerID {
										a.lanEditingAliasID.Set("")
									} else {
										a.lanAliasInput.Set(alias)
										a.lanEditingAliasID.Set(p.PeerID)
									}
								})
						})

						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(6)).Children(func() {
							ui.Text(subName).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted), s.Grow(1), s.NoWrap(true))
							if p.OS != "" {
								ui.Badge(p.OS).Style(s.FontSize(10))
							}
						})

						if isEditing {
							ui.Row().Style(s.Width(s.Fill), s.Gap(4), s.Align(s.Center)).Children(func() {
								ui.TextInput(a.lanAliasInput).
									Placeholder("输入备注名（留空清除）").
									OnSubmit(func() { a.SetLanPeerAlias(p.PeerID, a.lanAliasInput.Peek()) }).
									Label("设备备注名").
									Style(s.Grow(1))
								ui.PrimaryButton("保存").
									Style(s.Padding(3, 8), s.Radius(6), s.FontSize(11)).
									OnClick(func() { a.SetLanPeerAlias(p.PeerID, a.lanAliasInput.Peek()) })
							})
						}

						ui.Show(func() bool { return len(a.lanStagedFiles.Get()) > 0 }, func() {
							ui.PrimaryButton(func() string {
								if a.lanSending.Get() {
									return "发送中…"
								}
								return fmt.Sprintf("发 %d 个文件给TA", len(a.lanStagedFiles.Get()))
							}).
								Disabled(a.lanSending).
								Style(s.Width(s.Fill), s.Padding(4, 8), s.Radius(6), s.FontSize(11)).
								OnClick(func() { a.sendStagedFilesToPeer(p) })
						})
					})
				}
			})
		})
	})
}

func (a *App) lanChatAndTransferPane() {
	ui.Column().Style(stPane).Children(func() {
		// Active Chat Channel Header
		ui.Row().Style(
			s.Width(s.Fill),
			s.Padding(10, 16),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
			s.Gap(8),
			s.Background(s.Palette.Surface),
			s.BorderWidth(0, 0, 1, 0),
			s.BorderColor(s.Palette.Border),
		).Children(func() {
			ui.Column().Style(s.Grow(1), s.Gap(2)).Children(func() {
				ui.Text(func() string {
					ch := a.lanActiveChannel.Get()
					if ch == "" || ch == lanshare.ChannelAll {
						return fmt.Sprintf("📢 局域网群聊（当前 %d 台在线设备）", len(a.lanPeers.Get()))
					}
					for _, p := range a.lanPeers.Get() {
						if p.PeerID == ch {
							return "💬 私聊 · " + a.lanPeerDisplayNameReactive(p.PeerID, p.Name)
						}
					}
					return "💬 私聊（对方已离线）"
				}).Style(stSectionH)
				ui.Text(func() string {
					ch := a.lanActiveChannel.Get()
					if ch == "" || ch == lanshare.ChannelAll {
						return "发送的消息将实时广播给所有在线设备；直接把文件拖入窗口可快速互传"
					}
					for _, p := range a.lanPeers.Get() {
						if p.PeerID == ch {
							return fmt.Sprintf("设备原名: %s  ·  地址: %s（支持 1v1 局域网直连聊天与文件互传）", p.Name, p.Address)
						}
					}
					return ""
				}).Style(stMuted, s.NoWrap(true))
			})

			ui.Show(func() bool {
				ch := a.lanActiveChannel.Get()
				return ch != "" && ch != lanshare.ChannelAll
			}, func() {
				ui.Button("备注对方").Style(s.Padding(4, 10), s.Radius(6), s.FontSize(11)).OnClick(func() {
					ch := a.lanActiveChannel.Peek()
					a.lanAliasInput.Set(a.lanPeerAliases.Peek()[ch])
					a.lanEditingAliasID.Set(ch)
				})
			})
		})

		// Staged files bar (appears when user drags/picks files)
		ui.Show(func() bool { return len(a.lanStagedFiles.Get()) > 0 || a.lanProgress.Get() != "" || a.lanErr.Get() != "" }, func() {
			ui.Column().Style(
				s.Width(s.Fill),
				s.Padding(10, 16),
				s.Gap(8),
				s.Background(s.Palette.Surface),
				s.BorderWidth(0, 0, 1, 0),
				s.BorderColor(s.Palette.Border),
			).Children(func() {
				ui.Show(func() bool { return len(a.lanStagedFiles.Get()) > 0 }, func() {
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8), s.Wrap(true)).Children(func() {
						ui.Text(func() string {
							files := a.lanStagedFiles.Get()
							names := make([]string, 0, len(files))
							for _, f := range files {
								names = append(names, filepath.Base(f))
							}
							return fmt.Sprintf("待发文件 (%d): %s", len(files), strings.Join(names, "、"))
						}).Style(s.FontSize(12), s.FontWeight(s.Medium), s.Grow(1))
						ui.Button("清空").Style(stGhostBtn).OnClick(func() { a.lanStagedFiles.Set(nil) })
					})
					ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Align(s.Center), s.Wrap(true)).Children(func() {
						ui.Show(func() bool {
							ch := a.lanActiveChannel.Get()
							if ch == "" || ch == lanshare.ChannelAll {
								return false
							}
							for _, p := range a.lanPeers.Get() {
								if p.PeerID == ch {
									return true
								}
							}
							return false
						}, func() {
							ui.PrimaryButton(func() string {
								if a.lanSending.Get() {
									return "发送中…"
								}
								return "发送给当前私聊对象"
							}).
								Disabled(a.lanSending).
								Style(s.Padding(5, 12), s.Radius(7), s.FontSize(12)).
								OnClick(func() {
									if p, ok := a.findLanPeerByID(a.lanActiveChannel.Peek()); ok {
										a.sendStagedFilesToPeer(p)
									}
								})
						})
						ui.TextInput(a.lanSharePIN).
							Placeholder("可选4位取件码").
							Label("取件码").
							Style(s.Width(130))
						ui.Button("生成浏览器下载链接").
							Style(s.Padding(5, 10), s.Radius(7), s.FontSize(12)).
							OnClick(a.createWebSharesFromStaged)
					})
				})
				ui.Show(func() bool { return a.lanProgress.Get() != "" }, func() {
					ui.Text(a.lanProgress).Style(s.FontSize(12), s.TextColor(s.Palette.Accent))
				})
				ui.Show(func() bool { return a.lanErr.Get() != "" }, func() {
					ui.Text(a.lanErr).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
				})
			})
		})

		// Real-time LAN Chat Stream
		ui.ScrollView().Style(s.Width(s.Fill), s.Grow(1), s.Padding(14, 18), s.Gap(10)).Children(func() {
			ui.Dynamic(func() {
				ch := a.lanActiveChannel.Get()
				if ch == "" {
					ch = lanshare.ChannelAll
				}
				allMsgs := a.lanChats.Get()
				var filtered []lanshare.ChatMessage
				for _, m := range allMsgs {
					if m.Channel == ch {
						filtered = append(filtered, m)
					}
				}
				if len(filtered) == 0 {
					ui.Column().Style(stFill, s.Align(s.Center), s.Justify(s.Center), s.Padding(28)).Children(func() {
						ui.Text("暂无聊天消息").Style(stSectionH)
						ui.Text("在下方输入文字即可局域网实时聊天，或直接拖拽文件到窗口进行局域网高速传输。").Style(stMuted)
					})
					return
				}
				for _, item := range filtered {
					m := item
					msgText := m.Text
					timeStr := m.At.Local().Format("15:04:05")
					if m.Self {
						ui.Row().Style(s.Width(s.Fill), s.Justify(s.End)).Children(func() {
							ui.Column().Style(
								s.MaxWidth(480),
								s.Padding(9, 13),
								s.Gap(4),
								s.Radius(12),
								s.Background(s.Palette.Selection),
								s.BorderWidth(1),
								s.BorderColor(s.Palette.Accent),
							).Children(func() {
								ui.Row().Style(s.Gap(6), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
									ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
										if m.Kind == "file" {
											ui.Badge("文件").Style(stBadgeSuccess)
										}
										ui.Text("我 ("+m.FromName+") · "+timeStr).Style(s.FontSize(10), s.TextColor(s.Palette.TextMuted))
									})
									ui.Button("复制").
										Tooltip("复制这条消息内容").
										Style(stGhostBtn, s.Padding(1, 5), s.FontSize(10)).
										OnClick(func() { a.copyTextToClipboard(msgText) })
								})
								ui.Text(msgText).Selectable().Style(s.FontSize(13), s.TextColor(s.Palette.Text))
							})
						})
						continue
					}
					sender := a.lanPeerDisplayNameReactive(m.FromPeer, m.FromName)
					ui.Row().Style(s.Width(s.Fill), s.Justify(s.Start)).Children(func() {
						ui.Column().Style(stUserBubble, s.MaxWidth(480)).Children(func() {
							ui.Row().Style(s.Gap(6), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
								ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
									if m.Kind == "file" {
										ui.Badge("文件").Style(stBadgeSuccess)
									}
									ui.Text(sender+" · "+timeStr).Style(s.FontSize(11), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Accent))
								})
								ui.Button("复制").
									Tooltip("复制这条消息内容").
									Style(stGhostBtn, s.Padding(1, 5), s.FontSize(10)).
									OnClick(func() { a.copyTextToClipboard(msgText) })
							})
							ui.Text(msgText).Selectable().Style(s.FontSize(13), s.TextColor(s.Palette.Text))
						})
					})
				}
			})
		})

		// Chat Composer Bar
		ui.Row().Style(
			s.Width(s.Fill),
			s.Padding(10, 14),
			s.Gap(8),
			s.Align(s.Center),
			s.Background(s.Palette.Surface),
			s.BorderWidth(1, 0, 0, 0),
			s.BorderColor(s.Palette.Border),
		).Children(func() {
			ui.Button("+ 文件").
				Tooltip("选择文件发送或生成下载链接").
				Style(s.Padding(6, 10), s.Radius(7), s.FontSize(12)).
				OnClick(a.pickLanShareFiles)
			ui.TextInput(a.lanChatInput).
				Placeholder("输入局域网聊天消息，回车发送…").
				OnSubmit(a.sendLanChatMessage).
				Label("局域网聊天输入框").
				Style(s.Grow(1))
			ui.PrimaryButton("发送消息").
				Style(s.Padding(6, 16), s.Radius(7)).
				OnClick(a.sendLanChatMessage)
		})
	})
}

func (a *App) lanSharesAndHistoryPane() {
	ui.ScrollView().Style(s.Width(s.Fill), s.Grow(1), s.Padding(16, 24), s.Align(s.Center)).Children(func() {
		ui.Column().Style(s.Width(s.Fill), s.MaxWidth(820), s.Gap(14)).Children(func() {
			// Active Browser Share Links
			ui.Column().Style(stCard, s.Gap(8)).Children(func() {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
					ui.Text("局域网浏览器下载链接（手机/同事免装客户端）").Style(stSectionH)
					ui.Button("+ 选择文件生成链接").Style(s.Padding(4, 10), s.Radius(6), s.FontSize(11)).OnClick(a.pickLanShareFiles)
				})
				ui.Dynamic(func() {
					shares := a.lanShares.Get()
					if len(shares) == 0 {
						ui.Text("暂无共享链接，拖入或选择文件后点「生成浏览器下载链接」即可分享给同局域网浏览器下载。").Style(stMuted)
						return
					}
					for _, item := range shares {
						sh := item
						ui.Row().Style(stToolRow, s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true)).Children(func() {
							ui.Column().Style(s.Grow(1), s.Gap(2)).Children(func() {
								ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
									ui.Text(sh.FileName).Style(s.FontSize(13), s.FontWeight(s.Medium))
									ui.Badge(lanshare.FormatBytes(sh.Size))
									if sh.PIN != "" {
										ui.Badge("取件码 " + sh.PIN).Style(stBadgeAccent)
									}
									ui.Badge(fmt.Sprintf("已下载 %d 次", sh.Downloads))
								})
								ui.Text(sh.URL).Style(stMuted)
							})
							ui.Row().Style(s.Gap(6)).Children(func() {
								ui.Button("复制链接").OnClick(func() { a.copyTextToClipboard(sh.URL) })
								ui.Button("停止共享").OnClick(func() {
									if eng := a.LanShareEngine(); eng != nil {
										eng.RevokeWebShare(sh.Token)
									}
								})
							})
						})
					}
				})
			})

			// Transfer History
			ui.Column().Style(stCard, s.Gap(8)).Children(func() {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
					ui.Text("最近互传记录").Style(stSectionH)
					ui.Text(func() string { return "接收目录: " + a.lanReceiveDir.Get() }).Style(stMuted)
				})
				ui.Dynamic(func() {
					hist := a.lanHistory.Get()
					if len(hist) == 0 {
						ui.Text("暂无文件互传记录").Style(stMuted)
						return
					}
					for _, item := range hist {
						rec := item
						dirBadge := "接收"
						badgeStyle := stBadgeSuccess
						if rec.Direction == "send" {
							dirBadge = "发送"
							badgeStyle = stBadgeAccent
						}
						peerLabel := a.lanPeerDisplayNameReactive(rec.PeerID, rec.PeerName)
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
							ui.Row().Style(s.Gap(8), s.Align(s.Center), s.Grow(1), s.Wrap(true)).Children(func() {
								ui.Badge(dirBadge).Style(badgeStyle)
								ui.Text(rec.FileName).Style(s.FontSize(12), s.FontWeight(s.Medium))
								ui.Text(fmt.Sprintf("%s · %s · %s", peerLabel, lanshare.FormatBytes(rec.Size), rec.At.Format("15:04:05"))).Style(stMuted)
							})
							if rec.LocalPath != "" {
								ui.Button("所在目录").Style(stGhostBtn).OnClick(func() {
									mygo.Shell.ShowItemInFolder(rec.LocalPath)
								})
							}
						})
					}
				})
			})
		})
	})
}
