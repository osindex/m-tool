package uiapp

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo"

	"mcore/internal/updater"
)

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

// StartBackgroundTasks cleans up leftover update files, restores the previous VPN/proxy
// session if enabled, and silently checks for newer releases.
func (a *App) StartBackgroundTasks() {
	if exe, err := os.Executable(); err == nil && exe != "" {
		updater.CleanupOldBinaries(exe)
	}
	a.ReconnectLastProxy()
	a.CheckForUpdates(false)
	a.refreshCLIMesh()
	a.startCLIMeshPoller()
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

		info, err := updater.Check(ctx, curVer, src, a.llmProxyFunc())
		a.post(func() {
			a.updateChecking.Set(false)
			if err != nil {
				a.updateStatus.Set("检查更新失败: " + err.Error())
				if notify {
					a.toast("检查更新失败: " + err.Error())
				}
				return
			}
			if info == nil {
				a.availableRelease.Set(nil)
				a.updateStatus.Set("当前已是最新版本 v" + curVer)
				if notify {
					a.toast("已是最新版本 v" + curVer)
				}
				return
			}
			a.availableRelease.Set(info)
			a.updateStatus.Set("发现新版本 v" + info.Version + "，支持应用内一键原地升级")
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

		res, err := updater.DownloadAndApply(ctx, info, exePath, "", a.llmProxyFunc(), func(downloaded, total int64) {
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
			a.updateStatus.Set("更新包已保存至 " + filepath.Base(res.SavedPath) + "（解压覆盖即可）")
			mygo.Shell.ShowItemInFolder(res.SavedPath)
			a.toast("更新包已下载至下载目录")
		})
	}()
}
