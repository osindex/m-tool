package uiapp

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"mcore/internal/updater"
)

const updatePollInterval = 4 * time.Hour

// AppVersion returns the compiled MyGo version or fallback version in dev/tests.
func AppVersion() string {
	if v := strings.TrimSpace(mygo.App.Version()); v != "" {
		return v
	}
	return updater.FallbackAppVersion
}

func (a *App) effectiveAppVersion() string {
	if strings.TrimSpace(a.appVersionOverride) != "" {
		return strings.TrimSpace(a.appVersionOverride)
	}
	return AppVersion()
}

func (a *App) effectiveUpdateSource() string {
	if s := strings.TrimSpace(a.setUpdateSource.Peek()); s != "" {
		return s
	}
	a.cfgMu.Lock()
	s := strings.TrimSpace(a.cfg.UpdateSource)
	a.cfgMu.Unlock()
	if s == "" {
		return updater.DefaultGitHubRepo
	}
	return s
}

// updaterProxyFunc routes GitHub Release checks & downloads through MCore's running local proxy
// automatically (even when LLMUseProxy is off), and seamlessly falls back to direct when proxy is stopped.
func (a *App) updaterProxyFunc() func(*http.Request) (*url.URL, error) {
	if a.proxyMgr == nil {
		return nil
	}
	return a.proxyMgr.HTTPProxyFunc(func() bool { return true })
}

// StartBackgroundTasks cleans up leftover update files, restores the previous VPN/proxy
// session if enabled, starts periodic update checking, and activates CLI Mesh polling.
func (a *App) StartBackgroundTasks() {
	if exe, err := os.Executable(); err == nil && exe != "" {
		updater.CleanupOldBinaries(exe)
	}
	a.ReconnectLastProxy()
	a.startUpdatePoller()
	a.refreshCLIMesh()
	a.startCLIMeshPoller()
	a.startMemoryBackground()
}

func (a *App) startUpdatePoller() {
	a.updatePollMu.Lock()
	if a.updatePollCancel != nil {
		a.updatePollCancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.updatePollCancel = cancel
	a.updatePollMu.Unlock()

	go func() {
		// Wait briefly so auto-reconnected local proxy is ready before the first silent check.
		initTimer := time.NewTimer(3 * time.Second)
		defer initTimer.Stop()
		select {
		case <-ctx.Done():
			return
		case <-initTimer.C:
			a.post(func() { a.CheckForUpdates(false) })
		}

		ticker := time.NewTicker(updatePollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				a.post(func() { a.CheckForUpdates(false) })
			}
		}
	}()
}

func (a *App) stopUpdatePoller() {
	a.updatePollMu.Lock()
	cancel := a.updatePollCancel
	a.updatePollCancel = nil
	a.updatePollMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// CheckForUpdates queries GitHub Releases (osindex/m-tool) or custom manifest URL.
func (a *App) CheckForUpdates(notify bool) {
	if a.updateChecking.Peek() || a.updateInstalling.Peek() {
		return
	}
	a.updateChecking.Set(true)
	a.updateStatus.Set("正在检查更新…")

	src := a.effectiveUpdateSource()
	curVer := a.effectiveAppVersion()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		info, err := updater.Check(ctx, curVer, src, a.updaterProxyFunc())
		checkedAt := time.Now().Format("15:04")
		a.post(func() {
			a.updateChecking.Set(false)
			a.updateLastChecked.Set(checkedAt)
			if err != nil {
				a.updateStatus.Set("检查更新失败: " + err.Error())
				if notify {
					a.toast("检查更新失败: " + err.Error())
				}
				return
			}
			a.updateCheckSucceeded.Store(true)
			if info == nil {
				a.availableRelease.Set(nil)
				a.updateStatus.Set(fmt.Sprintf("当前已是最新版本 v%s（上次检查 %s）", curVer, checkedAt))
				if notify {
					a.toast("已是最新版本 v" + curVer)
				}
				return
			}
			a.availableRelease.Set(info)
			a.updateStatus.Set(fmt.Sprintf("发现新版本 v%s，支持应用内一键原地升级（检查时间 %s）", info.Version, checkedAt))
			if notify {
				a.toast("发现新版本 v" + info.Version)
			}
		})
	}()
}

// InstallAvailableUpdate downloads, verifies SHA-256, replaces MCore in-place, and relaunches.
func (a *App) InstallAvailableUpdate() {
	info := a.availableRelease.Peek()
	if info == nil || a.updateInstalling.Peek() {
		return
	}
	if strings.TrimSpace(info.AssetURL) == "" {
		_ = mygo.Shell.OpenExternal(updater.ReleasesPageURL(a.effectiveUpdateSource()))
		return
	}

	a.updateInstalling.Set(true)
	a.updateProgress.Set("准备下载更新包…")

	exePath, _ := os.Executable()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()

		res, err := updater.DownloadAndApply(ctx, info, exePath, "", a.updaterProxyFunc(), func(downloaded, total int64) {
			var msg string
			if total > 0 {
				pct := int(float64(downloaded) * 100 / float64(total))
				msg = fmt.Sprintf("正在下载更新 %d%% (%.1f / %.1f MB)", pct, float64(downloaded)/(1024*1024), float64(total)/(1024*1024))
			} else {
				msg = fmt.Sprintf("正在下载更新 %.1f MB…", float64(downloaded)/(1024*1024))
			}
			a.post(func() { a.updateProgress.Set(msg) })
		})

		a.post(func() {
			a.updateInstalling.Set(false)
			if err != nil {
				a.updateProgress.Set("")
				a.updateStatus.Set("升级失败: " + err.Error())
				a.toast("升级失败: " + err.Error())
				return
			}
			if res.InPlaceApplied && res.RestartRequired {
				a.updateProgress.Set("校验通过，正在重启 MCore…")
				a.toast("升级完成，正在重启…")
				a.Close()
				mygo.App.Relaunch()
				return
			}
			a.updateProgress.Set("已下载至 " + res.SavedPath)
			a.updateStatus.Set("更新包已保存至 " + filepath.Base(res.SavedPath) + "（打开安装或解压覆盖即可）")
			mygo.Shell.ShowItemInFolder(res.SavedPath)
			a.toast("更新包已下载至下载目录")
		})
	}()
}

// availableUpdateBanner renders a sleek, dismissible global banner whenever a newer MCore release is detected.
func (a *App) availableUpdateBanner() {
	ui.Show(func() bool {
		rel := a.availableRelease.Get()
		if rel == nil {
			return false
		}
		return a.updateDismissedVer.Get() != rel.Version
	}, func() {
		ui.Row().Style(
			s.Width(s.Fill),
			s.Padding(7, 16),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
			s.Gap(10),
			s.Background(s.LightDark(s.Hex("#EFF6FF"), s.Hex("#172554"))),
			s.BorderWidth(0, 0, 1, 0),
			s.BorderColor(s.LightDark(s.Hex("#BFDBFE"), s.Hex("#1E3A8A"))),
		).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(8), s.Grow(1)).Children(func() {
				ui.Badge(func() string {
					if rel := a.availableRelease.Get(); rel != nil {
						return "新版本 v" + rel.Version
					}
					return "新版本"
				}).Style(stBadgeAccent)
				ui.Text(func() string {
					if prog := a.updateProgress.Get(); prog != "" {
						return prog
					}
					if rel := a.availableRelease.Get(); rel != nil {
						return fmt.Sprintf("检测到 MCore v%s 可用（当前 v%s），支持 SHA-256 校验与原地升级（保留本地数据）", rel.Version, a.effectiveAppVersion())
					}
					return ""
				}).Style(s.FontSize(12), s.TextColor(s.Palette.Text), s.NoWrap(true))
			})
			ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
				ui.PrimaryButton(func() string {
					if a.updateInstalling.Get() {
						return "升级中…"
					}
					return "立即升级"
				}).
					Disabled(a.updateInstalling).
					Style(s.Padding(3, 10), s.Radius(6), s.FontSize(11)).
					OnClick(a.InstallAvailableUpdate)
				ui.Button("更新说明").
					Style(stRowBtn).
					OnClick(func() { a.activeNav.Set(NavSettings) })
				ui.Button("稍后").
					Style(stGhostBtn).
					OnClick(func() {
						if rel := a.availableRelease.Peek(); rel != nil {
							a.updateDismissedVer.Set(rel.Version)
						}
					})
			})
		})
	})
}
