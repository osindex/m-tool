package uiapp

import (
	"context"
	"fmt"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"mcore/internal/config"
	"mcore/internal/proxy"
)

const proxyFailoverThreshold = 2

func normalizeBackupInterval(sec int) int {
	switch {
	case sec <= 0:
		return 30
	case sec < 5:
		return 5
	case sec > 300:
		return 300
	default:
		return sec
	}
}

// SetProxyHealthProbe overrides the active-proxy health probe function (for deterministic tests).
func (a *App) SetProxyHealthProbe(fn func(ctx context.Context, httpAddr string) (time.Duration, int, error)) {
	a.failoverMu.Lock()
	a.proxyHealthProbe = fn
	a.failoverMu.Unlock()
}

func (a *App) probeActiveProxyHealth(ctx context.Context, httpAddr string) (time.Duration, int, error) {
	a.failoverMu.Lock()
	custom := a.proxyHealthProbe
	a.failoverMu.Unlock()
	if custom != nil {
		return custom(ctx, httpAddr)
	}
	return proxy.ProbeActiveHTTPProxy(ctx, httpAddr, "")
}

func (a *App) backupProxyEntry() (proxy.Entry, bool) {
	id := strings.TrimSpace(a.proxyBackupNodeID.Get())
	if id == "" {
		return proxy.Entry{}, false
	}
	for _, e := range a.proxyCatalog.Get().Entries {
		if e.ID == id {
			return e, true
		}
	}
	return proxy.Entry{}, false
}

func (a *App) peekBackupProxyEntry() (proxy.Entry, bool) {
	id := strings.TrimSpace(a.proxyBackupNodeID.Peek())
	if id == "" {
		return proxy.Entry{}, false
	}
	return a.findEntryByID(id)
}

// SetBackupProxyNode designates ent as the fallback/backup proxy node and persists it.
// If auto-failover was not yet enabled, it enables auto-failover automatically for zero-friction setup.
func (a *App) SetBackupProxyNode(ent proxy.Entry) {
	a.proxyBackupNodeID.Set(ent.ID)
	enabledNow := false
	if !a.proxyBackupAutoFailover.Peek() {
		a.proxyBackupAutoFailover.Set(true)
		enabledNow = true
	}

	a.cfgMu.Lock()
	a.cfg.BackupNodeID = ent.ID
	a.cfg.BackupAutoFailover = a.proxyBackupAutoFailover.Peek()
	_ = config.Save(a.HomeDir, a.cfg)
	a.cfgMu.Unlock()

	a.syncFailoverStateLocked()
	a.resetFailoverCounters()
	a.RefreshTray()
	if enabledNow {
		a.toast("已将「" + ent.Node.Name + "」设为备用代理，并开启自动故障切换")
	} else {
		a.toast("已将「" + ent.Node.Name + "」设为备用代理")
	}
}

// ClearBackupProxyNode removes the configured backup proxy node and persists the change.
func (a *App) ClearBackupProxyNode() {
	a.proxyBackupNodeID.Set("")
	a.proxyFailoverActive.Set(false)
	a.proxyFailoverPrimaryID.Set("")
	a.proxyFailoverPrimaryName.Set("")
	a.proxyHealthStatus.Set("")

	a.cfgMu.Lock()
	a.cfg.BackupNodeID = ""
	_ = config.Save(a.HomeDir, a.cfg)
	a.cfgMu.Unlock()

	a.syncFailoverStateLocked()
	a.resetFailoverCounters()
	a.RefreshTray()
	a.toast("已清除备用代理设置")
}

// SetBackupAutoFailover enables or disables automatic primary-to-backup proxy failover.
func (a *App) SetBackupAutoFailover(on bool) {
	a.proxyBackupAutoFailover.Set(on)
	a.cfgMu.Lock()
	a.cfg.BackupAutoFailover = on
	_ = config.Save(a.HomeDir, a.cfg)
	a.cfgMu.Unlock()
	a.syncFailoverStateLocked()
	a.resetFailoverCounters()
	if !on {
		a.proxyHealthStatus.Set("")
	}
	a.RefreshTray()
}

// SetBackupCheckInterval updates the active-proxy health check interval in seconds.
func (a *App) SetBackupCheckInterval(sec int) {
	sec = normalizeBackupInterval(sec)
	a.proxyBackupIntervalSec.Set(sec)
	a.cfgMu.Lock()
	a.cfg.BackupCheckIntervalSec = sec
	_ = config.Save(a.HomeDir, a.cfg)
	a.cfgMu.Unlock()
	a.syncFailoverStateLocked()
	a.startProxyHealthWatchdog()
	a.toast(fmt.Sprintf("主代理健康检测间隔已设为 %d 秒", sec))
}

func (a *App) syncFailoverStateLocked() {
	backup, hasBackup := a.peekBackupProxyEntry()
	a.failoverMu.Lock()
	a.failoverEnabled = a.proxyBackupAutoFailover.Peek()
	a.failoverIntervalSec = normalizeBackupInterval(a.proxyBackupIntervalSec.Peek())
	if hasBackup {
		cp := backup
		a.failoverBackupEntry = &cp
	} else {
		a.failoverBackupEntry = nil
	}
	a.failoverMu.Unlock()
}

func (a *App) resetFailoverCounters() {
	a.failoverMu.Lock()
	a.failoverFails = 0
	a.failoverMu.Unlock()
}

// SwitchToBackupProxy manually switches the active proxy to the configured backup node.
func (a *App) SwitchToBackupProxy() {
	if a.proxyBusy.Peek() {
		return
	}
	backup, ok := a.peekBackupProxyEntry()
	if !ok {
		a.toast("尚未设置可用的备用代理节点")
		return
	}
	if snap := a.proxySnap.Peek(); snap.Running && snap.ActiveEntry != nil && snap.ActiveEntry.ID != backup.ID {
		a.proxyFailoverPrimaryID.Set(snap.ActiveEntry.ID)
		a.proxyFailoverPrimaryName.Set(snap.ActiveEntry.Node.Name)
	}
	a.startProxyEntryInternal(backup, true, "手动切换至备用代理")
}

// SwitchBackToPrimaryProxy switches from the backup proxy back to the previously failing primary node.
func (a *App) SwitchBackToPrimaryProxy() {
	primaryID := strings.TrimSpace(a.proxyFailoverPrimaryID.Peek())
	ent, ok := a.findEntryByID(primaryID)
	if !ok {
		a.proxyFailoverActive.Set(false)
		a.toast("原主代理节点已不在当前列表中")
		return
	}
	a.proxyFailoverActive.Set(false)
	a.proxyHealthStatus.Set("")
	a.startProxyEntry(ent)
}

func (a *App) shouldAutoFailoverFrom(failedEntry *proxy.Entry) (proxy.Entry, bool) {
	a.failoverMu.Lock()
	enabled := a.failoverEnabled
	stopped := a.userStoppedProxy
	inFlight := a.failoverInFlight
	backupPtr := a.failoverBackupEntry
	a.failoverMu.Unlock()
	if !enabled || stopped || inFlight || backupPtr == nil {
		return proxy.Entry{}, false
	}
	backup := *backupPtr
	if failedEntry != nil && failedEntry.ID == backup.ID {
		return proxy.Entry{}, false
	}
	return backup, true
}

func (a *App) triggerFailoverToBackup(primary *proxy.Entry, expectedStartedAt time.Time, reason string) bool {
	a.failoverMu.Lock()
	if !a.failoverEnabled || a.userStoppedProxy || a.failoverInFlight || a.failoverBackupEntry == nil {
		a.failoverMu.Unlock()
		return false
	}
	if primary != nil && primary.ID == a.failoverBackupEntry.ID {
		a.failoverMu.Unlock()
		return false
	}
	a.failoverInFlight = true
	a.failoverFails = 0
	a.failoverMu.Unlock()

	primaryName := "主代理"
	primaryID := ""
	if primary != nil {
		primaryName = primary.Node.Name
		primaryID = primary.ID
	}

	a.post(func() {
		// Re-verify user intent, current backup entry, and active session identity on the UI thread
		// so a stale queued probe callback can NEVER override a manual node/backup switch or Stop!
		a.failoverMu.Lock()
		stopped := a.userStoppedProxy
		enabled := a.failoverEnabled
		backupPtr := a.failoverBackupEntry
		if stopped || !enabled || backupPtr == nil || (primaryID != "" && backupPtr.ID == primaryID) {
			a.failoverInFlight = false
			a.failoverMu.Unlock()
			return
		}
		backup := *backupPtr
		a.failoverMu.Unlock()

		if a.proxyBusyFlag.Load() {
			a.failoverMu.Lock()
			a.failoverInFlight = false
			a.failoverMu.Unlock()
			return
		}
		if !expectedStartedAt.IsZero() && a.proxyMgr != nil {
			live := a.proxyMgr.Snapshot()
			if !live.Running || live.ActiveEntry == nil || live.ActiveEntry.ID != primaryID || !live.StartedAt.Equal(expectedStartedAt) {
				a.failoverMu.Lock()
				a.failoverInFlight = false
				a.failoverMu.Unlock()
				return
			}
		}

		a.proxyFailoverPrimaryID.Set(primaryID)
		a.proxyFailoverPrimaryName.Set(primaryName)
		a.appendProxyLog(fmt.Sprintf("[%s] ⚡ 主代理 [%s] 不可用（%s），正在自动切换至备用代理 [%s]…",
			time.Now().Format("15:04:05"), primaryName, reason, backup.Node.Name))
		a.startProxyEntryInternal(backup, true, fmt.Sprintf("主代理 [%s] 不可用（%s）", primaryName, reason))
	})
	return true
}

// CheckActiveProxyHealthNow runs a single-flight health check against the currently running primary proxy.
// Re-verifies active session identity after the probe finishes so stale probes never trigger failover.
// Returns (healthy, failoverTriggered).
func (a *App) CheckActiveProxyHealthNow() (bool, bool) {
	a.failoverMu.Lock()
	if a.failoverProbing {
		a.failoverMu.Unlock()
		return false, false
	}
	a.failoverProbing = true
	enabled := a.failoverEnabled
	backupPtr := a.failoverBackupEntry
	a.failoverMu.Unlock()
	defer func() {
		a.failoverMu.Lock()
		a.failoverProbing = false
		a.failoverMu.Unlock()
	}()

	snap := a.proxyMgr.Snapshot()
	if !snap.Running || snap.ActiveEntry == nil || snap.HTTPAddr == "" {
		return false, false
	}
	probedID := snap.ActiveEntry.ID
	probedStartedAt := snap.StartedAt
	hasBackup := backupPtr != nil
	isBackupActive := hasBackup && probedID == backupPtr.ID

	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	rtt, _, err := a.probeActiveProxyHealth(ctx, snap.HTTPAddr)

	// Re-verify session hasn't been stopped or switched while the probe was in flight.
	curSnap := a.proxyMgr.Snapshot()
	if !curSnap.Running || curSnap.ActiveEntry == nil || curSnap.ActiveEntry.ID != probedID || !curSnap.StartedAt.Equal(probedStartedAt) {
		return false, false
	}

	if err == nil {
		a.resetFailoverCounters()
		ms := max(rtt.Milliseconds(), int64(1))
		a.post(func() {
			a.proxyHealthStatus.Set(fmt.Sprintf("健康 %d ms（%s）", ms, time.Now().Format("15:04:05")))
		})
		return true, false
	}

	if isBackupActive || !enabled || !hasBackup {
		a.post(func() {
			a.proxyHealthStatus.Set("探测失败: " + err.Error())
		})
		return false, false
	}

	a.failoverMu.Lock()
	if a.userStoppedProxy || !a.failoverEnabled {
		a.failoverMu.Unlock()
		return false, false
	}
	a.failoverFails++
	fails := a.failoverFails
	a.failoverMu.Unlock()

	a.post(func() {
		a.proxyHealthStatus.Set(fmt.Sprintf("主代理异常 (%d/%d): %s", fails, proxyFailoverThreshold, err.Error()))
		a.appendProxyLog(fmt.Sprintf("[%s] [健康检测] 主代理 [%s] 探测失败 (%d/%d): %v",
			time.Now().Format("15:04:05"), curSnap.ActiveEntry.Node.Name, fails, proxyFailoverThreshold, err))
	})

	if fails >= proxyFailoverThreshold {
		triggered := a.triggerFailoverToBackup(curSnap.ActiveEntry, probedStartedAt, err.Error())
		return false, triggered
	}
	return false, false
}

func (a *App) startProxyHealthWatchdog() {
	a.failoverMu.Lock()
	if a.failoverCancel != nil {
		a.failoverCancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.failoverCancel = cancel
	intervalSec := normalizeBackupInterval(a.failoverIntervalSec)
	a.failoverMu.Unlock()

	go func() {
		ticker := time.NewTicker(time.Duration(intervalSec) * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				a.failoverMu.Lock()
				enabled := a.failoverEnabled
				stopped := a.userStoppedProxy
				inFlight := a.failoverInFlight
				backupPtr := a.failoverBackupEntry
				a.failoverMu.Unlock()
				if !enabled || stopped || inFlight || backupPtr == nil || a.proxyBusyFlag.Load() {
					continue
				}
				snap := a.proxyMgr.Snapshot()
				if !snap.Running || snap.ActiveEntry == nil || snap.ActiveEntry.ID == backupPtr.ID {
					continue
				}
				_, _ = a.CheckActiveProxyHealthNow()
			}
		}
	}()
}

func (a *App) stopProxyHealthWatchdog() {
	a.failoverMu.Lock()
	cancel := a.failoverCancel
	a.failoverCancel = nil
	a.failoverMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (a *App) handleUnexpectedProxyExit(snap proxy.Snapshot) {
	if snap.Running || snap.Connecting || snap.State != "连接异常退出" || snap.ActiveEntry == nil {
		return
	}
	reason := strings.TrimSpace(snap.LastError)
	if reason == "" {
		reason = "连接异常退出"
	}
	_ = a.triggerFailoverToBackup(snap.ActiveEntry, time.Time{}, reason)
}

func (a *App) proxyFailoverBar() {
	ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
		ui.Row().Style(
			s.Width(s.Fill),
			s.Padding(6, 10),
			s.Radius(8),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
			s.Gap(8),
			s.Wrap(true),
			s.Background(s.Palette.Background),
			s.BorderWidth(1),
			s.BorderColor(s.Palette.Border),
		).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(8), s.Wrap(true)).Children(func() {
				ui.Badge("备用代理").Style(stBadgeAccent)
				ui.Text(func() string {
					if ent, ok := a.backupProxyEntry(); ok {
						return ent.Node.Name + " (" + ent.SourceName + ")"
					}
					if strings.TrimSpace(a.proxyBackupNodeID.Get()) != "" {
						return "原备用节点已失效（请重新指定）"
					}
					return "未设置（在下方列表点击「设为备用」即可指定）"
				}).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))

				ui.Show(func() bool { return a.proxyHealthStatus.Get() != "" }, func() {
					ui.Text(func() string { return "· " + a.proxyHealthStatus.Get() }).Style(stMuted)
				})
			})

			ui.Row().Style(s.Align(s.Center), s.Gap(6), s.Wrap(true)).Children(func() {
				ui.Row().Style(s.Align(s.Center), s.Gap(5)).Children(func() {
					ui.Text("主代理不可用时自动切换").Style(stMuted)
					ui.Switch(a.proxyBackupAutoFailover, "").Label("主代理不可用时自动切换")
				})

				ui.Show(func() bool {
					_, hasBackup := a.backupProxyEntry()
					return hasBackup && a.proxyBackupAutoFailover.Get()
				}, func() {
					for _, sec := range []int{15, 30, 60} {
						secVal := sec
						ui.Button(fmt.Sprintf("%ds", secVal)).
							Tooltip(fmt.Sprintf("每 %d 秒检测一次主代理连通性（连续失败 %d 次自动切换备用代理）", secVal, proxyFailoverThreshold)).
							Style(
								stPillBtn,
								s.When(func() bool { return a.proxyBackupIntervalSec.Get() == secVal },
									s.Background(s.Palette.Accent),
									s.BorderColor(s.Palette.Accent),
									s.TextColor(s.Palette.AccentText),
									s.FontWeight(s.Semibold),
								),
							).
							OnClick(func() { a.SetBackupCheckInterval(secVal) })
					}
				})

				ui.Show(func() bool { return a.proxySnap.Get().Running }, func() {
					ui.Button("立即检测").
						Tooltip("立刻通过当前运行中的代理发送一次真实连通检测").
						Style(stRowBtn).
						OnClick(func() {
							go func() {
								ok, switched := a.CheckActiveProxyHealthNow()
								a.post(func() {
									if switched {
										return
									}
									if ok {
										a.toast("当前代理健康检测正常")
									} else {
										a.toast("当前代理探测失败，请查看状态或运行日志")
									}
								})
							}()
						})
				})

				ui.Show(func() bool {
					ent, hasBackup := a.backupProxyEntry()
					if !hasBackup {
						return false
					}
					snap := a.proxySnap.Get()
					return !(snap.Running && snap.ActiveEntry != nil && snap.ActiveEntry.ID == ent.ID)
				}, func() {
					ui.Button("切至备用").
						Tooltip("立即切换到备用代理节点").
						Style(stRowBtn).
						Disabled(a.proxyBusy).
						OnClick(a.SwitchToBackupProxy)
				})

				ui.Show(func() bool { return strings.TrimSpace(a.proxyBackupNodeID.Get()) != "" }, func() {
					ui.Button("清除").
						Style(stGhostBtn).
						OnClick(a.ClearBackupProxyNode)
				})
			})
		})

		// Active Failover Banner: visible when MCore has automatically failed over to the backup proxy
		ui.Show(a.proxyFailoverActive, func() {
			ui.Row().Style(
				s.Width(s.Fill),
				s.Padding(6, 10),
				s.Radius(8),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.Gap(8),
				s.Wrap(true),
				s.Background(s.Palette.Selection),
				s.BorderWidth(1),
				s.BorderColor(s.Palette.Warning),
			).Children(func() {
				ui.Text(func() string {
					pName := a.proxyFailoverPrimaryName.Get()
					if pName == "" {
						pName = "原主代理"
					}
					bName := "备用代理"
					if b, ok := a.backupProxyEntry(); ok {
						bName = b.Node.Name
					}
					return fmt.Sprintf("⚡ 主代理「%s」不可用，当前已自动切换至备用代理「%s」运行", pName, bName)
				}).Style(s.FontSize(12), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))

				ui.Show(func() bool { return strings.TrimSpace(a.proxyFailoverPrimaryID.Get()) != "" }, func() {
					ui.Button("切回主代理").
						Tooltip("重新尝试连接原主代理节点").
						Style(stRowBtn, s.BorderColor(s.Palette.Accent), s.TextColor(s.Palette.Accent)).
						Disabled(a.proxyBusy).
						OnClick(a.SwitchBackToPrimaryProxy)
				})
			})
		})
	})
}
