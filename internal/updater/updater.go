package updater

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultGitHubRepo  = "osindex/m-tool"
	FallbackAppVersion = "0.2.7"
)

// ReleaseInfo describes an available remote release from GitHub Releases or a custom JSON manifest.
type ReleaseInfo struct {
	Version        string `json:"version"`
	Tag            string `json:"tag"`
	Notes          string `json:"notes"`
	PageURL        string `json:"page_url"`
	AssetURL       string `json:"asset_url"`
	AssetName      string `json:"asset_name"`
	AssetSize      int64  `json:"asset_size"`
	ExpectedSHA256 string `json:"expected_sha256,omitempty"`
	IsPortableZip  bool   `json:"is_portable_zip"`
}

// ApplyResult describes the outcome of downloading and applying an update.
type ApplyResult struct {
	InPlaceApplied  bool
	RestartRequired bool
	SavedPath       string
}

// CompareSemver compares two semantic version strings (e.g. "0.1.0" vs "0.1.1").
// Returns -1 if a < b, 0 if equal, 1 if a > b.
func CompareSemver(a, b string) int {
	pa := parseSemverParts(a)
	pb := parseSemverParts(b)
	for i := 0; i < 3; i++ {
		if pa[i] < pb[i] {
			return -1
		}
		if pa[i] > pb[i] {
			return 1
		}
	}
	return 0
}

func parseSemverParts(v string) [3]int {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if idx := strings.IndexAny(v, "-+"); idx >= 0 {
		v = v[:idx]
	}
	var out [3]int
	parts := strings.Split(v, ".")
	for i := 0; i < 3 && i < len(parts); i++ {
		if n, err := strconv.Atoi(strings.TrimSpace(parts[i])); err == nil {
			out[i] = n
		}
	}
	return out
}

func newHTTPClient(timeout time.Duration, proxyFn func(*http.Request) (*url.URL, error)) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if proxyFn != nil {
		tr.Proxy = proxyFn
	}
	return &http.Client{Transport: tr, Timeout: timeout}
}

// ReleasesPageURL returns the browser-viewable releases page for source (GitHub repo or custom URL).
func ReleasesPageURL(source string) string {
	s := strings.TrimSpace(source)
	if s == "" {
		s = DefaultGitHubRepo
	}
	if strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") {
		return s
	}
	return "https://github.com/" + strings.Trim(s, "/") + "/releases"
}

// Check queries GitHub Releases (when source is "owner/repo" or empty) or a custom JSON manifest URL
// and returns ReleaseInfo if a newer version than currentVersion exists.
func Check(ctx context.Context, currentVersion, source string, proxyFn func(*http.Request) (*url.URL, error)) (*ReleaseInfo, error) {
	source = strings.TrimSpace(source)
	if source == "" {
		source = DefaultGitHubRepo
	}
	client := newHTTPClient(20*time.Second, proxyFn)

	if strings.HasPrefix(source, "http://") || strings.HasPrefix(source, "https://") {
		return checkCustomManifest(ctx, client, currentVersion, source)
	}
	return checkGitHubRelease(ctx, client, currentVersion, source, runtime.GOOS)
}

func checkCustomManifest(ctx context.Context, client *http.Client, currentVersion, manifestURL string) (*ReleaseInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, manifestURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "MCore-Updater/"+currentVersion)

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("检查更新返回 HTTP %d", resp.StatusCode)
	}
	var man struct {
		Version string `json:"version"`
		Tag     string `json:"tag_name"`
		Notes   string `json:"notes"`
		URL     string `json:"url"`
		SHA256  string `json:"sha256"`
		Assets  []struct {
			Name               string `json:"name"`
			BrowserDownloadURL string `json:"browser_download_url"`
			Size               int64  `json:"size"`
		} `json:"assets"`
		HTMLURL string `json:"html_url"`
		Body    string `json:"body"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 512*1024)).Decode(&man); err != nil {
		return nil, fmt.Errorf("解析更新清单失败: %w", err)
	}
	// Support GitHub Releases JSON shape when pointed at a mirror/test server URL.
	if man.Tag != "" && len(man.Assets) > 0 {
		return parseGitHubPayload(ctx, client, currentVersion, man.Tag, man.Body, man.HTMLURL, man.Assets, runtime.GOOS)
	}

	ver := strings.TrimPrefix(strings.TrimSpace(man.Version), "v")
	if ver == "" {
		return nil, fmt.Errorf("更新清单缺少版本号")
	}
	if CompareSemver(ver, currentVersion) <= 0 {
		return nil, nil
	}
	name := filepath.Base(man.URL)
	return &ReleaseInfo{
		Version:        ver,
		Tag:            "v" + ver,
		Notes:          strings.TrimSpace(man.Notes),
		PageURL:        manifestURL,
		AssetURL:       strings.TrimSpace(man.URL),
		AssetName:      name,
		ExpectedSHA256: strings.ToLower(strings.TrimSpace(man.SHA256)),
		IsPortableZip:  strings.HasSuffix(strings.ToLower(name), ".zip"),
	}, nil
}

type ghAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Size               int64  `json:"size"`
}

func checkGitHubRelease(ctx context.Context, client *http.Client, currentVersion, repo, goos string) (*ReleaseInfo, error) {
	repo = strings.Trim(strings.TrimSpace(repo), "/")
	apiURL := fmt.Sprintf("https://api.github.com/repos/%s/releases/latest", repo)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "MCore-Updater/"+currentVersion)

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("连接 GitHub Releases 失败（可先开启代理后重试）: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, nil // repository has no published releases yet
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub Releases 返回 HTTP %d", resp.StatusCode)
	}
	var payload struct {
		TagName string `json:"tag_name"`
		Body    string `json:"body"`
		HTMLURL string `json:"html_url"`
		Assets  []struct {
			Name               string `json:"name"`
			BrowserDownloadURL string `json:"browser_download_url"`
			Size               int64  `json:"size"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 512*1024)).Decode(&payload); err != nil {
		return nil, fmt.Errorf("解析 GitHub Release 失败: %w", err)
	}
	return parseGitHubPayload(ctx, client, currentVersion, payload.TagName, payload.Body, payload.HTMLURL, payload.Assets, goos)
}

func parseGitHubPayload(
	ctx context.Context,
	client *http.Client,
	currentVersion, tagName, body, htmlURL string,
	assets []struct {
		Name               string `json:"name"`
		BrowserDownloadURL string `json:"browser_download_url"`
		Size               int64  `json:"size"`
	},
	goos string,
) (*ReleaseInfo, error) {
	ver := strings.TrimPrefix(strings.TrimSpace(tagName), "v")
	if ver == "" {
		return nil, nil
	}
	if CompareSemver(ver, currentVersion) <= 0 {
		return nil, nil
	}

	var chosen *ghAsset
	var shaURL string
	for _, a := range assets {
		lower := strings.ToLower(a.Name)
		if strings.Contains(lower, "sha256") {
			shaURL = a.BrowserDownloadURL
			continue
		}
		switch goos {
		case "windows":
			if strings.Contains(lower, "windows") && strings.HasSuffix(lower, ".zip") {
				cp := ghAsset{Name: a.Name, BrowserDownloadURL: a.BrowserDownloadURL, Size: a.Size}
				chosen = &cp
			} else if chosen == nil && strings.Contains(lower, "windows") && strings.HasSuffix(lower, ".exe") {
				cp := ghAsset{Name: a.Name, BrowserDownloadURL: a.BrowserDownloadURL, Size: a.Size}
				chosen = &cp
			}
		case "darwin":
			if strings.Contains(lower, "darwin") && strings.HasSuffix(lower, ".dmg") {
				cp := ghAsset{Name: a.Name, BrowserDownloadURL: a.BrowserDownloadURL, Size: a.Size}
				chosen = &cp
			} else if chosen == nil && strings.Contains(lower, "darwin") && strings.HasSuffix(lower, ".zip") {
				cp := ghAsset{Name: a.Name, BrowserDownloadURL: a.BrowserDownloadURL, Size: a.Size}
				chosen = &cp
			}
		default:
			if strings.Contains(lower, "linux") && (strings.HasSuffix(lower, ".tar.gz") || strings.HasSuffix(lower, ".zip")) {
				cp := ghAsset{Name: a.Name, BrowserDownloadURL: a.BrowserDownloadURL, Size: a.Size}
				chosen = &cp
			}
		}
	}

	info := &ReleaseInfo{
		Version: ver,
		Tag:     tagName,
		Notes:   strings.TrimSpace(body),
		PageURL: htmlURL,
	}
	if chosen != nil {
		info.AssetURL = chosen.BrowserDownloadURL
		info.AssetName = chosen.Name
		info.AssetSize = chosen.Size
		info.IsPortableZip = strings.HasSuffix(strings.ToLower(chosen.Name), ".zip")
		if shaURL != "" {
			if sum := fetchExpectedSHA256(ctx, client, shaURL, chosen.Name); sum != "" {
				info.ExpectedSHA256 = sum
			}
		}
	}
	return info, nil
}

func fetchExpectedSHA256(ctx context.Context, client *http.Client, shaURL, assetName string) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, shaURL, nil)
	if err != nil {
		return ""
	}
	resp, err := client.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		if resp != nil {
			_ = resp.Body.Close()
		}
		return ""
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return ""
	}
	target := strings.ToLower(strings.TrimSpace(assetName))
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) >= 2 {
			fname := strings.ToLower(strings.TrimPrefix(fields[1], "*"))
			if fname == target && len(fields[0]) == 64 {
				return strings.ToLower(fields[0])
			}
		}
	}
	return ""
}

// DownloadAndApply downloads the release asset, verifies SHA-256 (when provided),
// and performs an in-place portable binary swap on Windows (preserving data/ and nodes/).
func DownloadAndApply(
	ctx context.Context,
	info *ReleaseInfo,
	targetExePath string,
	fallbackDownloadDir string,
	proxyFn func(*http.Request) (*url.URL, error),
	onProgress func(downloaded, total int64),
) (ApplyResult, error) {
	if info == nil || strings.TrimSpace(info.AssetURL) == "" {
		return ApplyResult{}, fmt.Errorf("当前版本未找到适用于本系统的安装包，请前往 Releases 页面手动下载")
	}

	tmpDir, err := os.MkdirTemp("", "mcore-update-*")
	if err != nil {
		return ApplyResult{}, err
	}
	defer os.RemoveAll(tmpDir)

	assetName := filepath.Base(strings.TrimSpace(info.AssetName))
	if assetName == "" || assetName == "." || assetName == "/" {
		assetName = fmt.Sprintf("mcore-%s.zip", info.Version)
	}
	tmpFile := filepath.Join(tmpDir, assetName)

	client := newHTTPClient(10*time.Minute, proxyFn)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, info.AssetURL, nil)
	if err != nil {
		return ApplyResult{}, err
	}
	req.Header.Set("User-Agent", "MCore-Updater/"+info.Version)

	resp, err := client.Do(req)
	if err != nil {
		return ApplyResult{}, fmt.Errorf("下载更新包失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ApplyResult{}, fmt.Errorf("下载更新包返回 HTTP %d", resp.StatusCode)
	}

	out, err := os.OpenFile(tmpFile, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return ApplyResult{}, err
	}
	h := sha256.New()
	total := resp.ContentLength
	if total <= 0 {
		total = info.AssetSize
	}
	var downloaded int64
	buf := make([]byte, 64*1024)
	lastReport := time.Time{}
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := out.Write(buf[:n]); werr != nil {
				_ = out.Close()
				return ApplyResult{}, werr
			}
			_, _ = h.Write(buf[:n])
			downloaded += int64(n)
			if onProgress != nil && (lastReport.IsZero() || time.Since(lastReport) >= 120*time.Millisecond) {
				onProgress(downloaded, total)
				lastReport = time.Now()
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			_ = out.Close()
			return ApplyResult{}, rerr
		}
	}
	if err := out.Close(); err != nil {
		return ApplyResult{}, err
	}
	if onProgress != nil {
		onProgress(downloaded, total)
	}

	actualSHA := hex.EncodeToString(h.Sum(nil))
	if info.ExpectedSHA256 != "" && !strings.EqualFold(actualSHA, info.ExpectedSHA256) {
		return ApplyResult{}, fmt.Errorf("更新包 SHA-256 校验失败（期望 %s，实际 %s）", shortPrefix(info.ExpectedSHA256, 12), shortPrefix(actualSHA, 12))
	}

	// Attempt atomic in-place replacement for portable ZIP builds.
	if info.IsPortableZip && strings.TrimSpace(targetExePath) != "" {
		if err := applyPortableZipInPlace(tmpFile, targetExePath); err == nil {
			return ApplyResult{
				InPlaceApplied:  true,
				RestartRequired: true,
			}, nil
		}
	}

	// Fallback: save verified asset to Downloads directory so user can open/install it.
	if strings.TrimSpace(fallbackDownloadDir) == "" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			fallbackDownloadDir = filepath.Join(home, "Downloads")
		} else {
			fallbackDownloadDir = os.TempDir()
		}
	}
	if err := os.MkdirAll(fallbackDownloadDir, 0o755); err != nil {
		return ApplyResult{}, err
	}
	dest := filepath.Join(fallbackDownloadDir, assetName)
	if err := copyFile(tmpFile, dest, 0o644); err != nil {
		return ApplyResult{}, err
	}
	return ApplyResult{
		InPlaceApplied:  false,
		RestartRequired: false,
		SavedPath:       dest,
	}, nil
}

// applyPortableZipInPlace replaces MCore.exe and sibling runtime files beside targetExePath
// while strictly preserving user data/, proxies/, plugins/, and nodes/ directories.
func applyPortableZipInPlace(zipPath, targetExePath string) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer zr.Close()

	appDir := filepath.Dir(targetExePath)
	exeBase := filepath.Base(targetExePath)

	// Verify the zip contains an executable matching our binary (or MCore.exe).
	foundExe := false
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		base := filepath.Base(f.Name)
		if strings.EqualFold(base, exeBase) || strings.EqualFold(base, "MCore.exe") {
			foundExe = true
			break
		}
	}
	if !foundExe {
		return fmt.Errorf("更新包中未找到主程序文件")
	}

	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		// Normalize zip path and strictly preserve user-owned data/, nodes/, proxies/, and custom third-party plugins/.
		// Only the officially bundled plugins/mihomo/ runtime is updated alongside MCore.exe.
		slash := strings.TrimPrefix(strings.ReplaceAll(f.Name, "\\", "/"), "/")
		parts := strings.Split(slash, "/")
		skip := false
		pluginIdx := -1
		for i, p := range parts {
			lp := strings.ToLower(strings.TrimSpace(p))
			if lp == "data" || lp == "nodes" || lp == "proxies" || lp == ".." {
				skip = true
				break
			}
			if lp == "plugins" {
				pluginIdx = i
			}
		}
		if skip {
			continue
		}
		if pluginIdx >= 0 {
			// Only allow updating bundled plugins/mihomo/<file>; preserve all user-installed custom plugins!
			relParts := parts[pluginIdx:]
			if len(relParts) != 3 || !strings.EqualFold(relParts[1], "mihomo") {
				continue
			}
			base := filepath.Base(relParts[2])
			if base == "" || base == "." || base == ".." {
				continue
			}
			mihomoDir := filepath.Join(appDir, "plugins", "mihomo")
			if err := os.MkdirAll(mihomoDir, 0o755); err != nil {
				return err
			}
			if err := extractWithAtomicSwap(f, filepath.Join(mihomoDir, base)); err != nil {
				return err
			}
			continue
		}
		base := filepath.Base(slash)
		if base == "" || base == "." {
			continue
		}
		// Map MCore.exe inside archive to exact targetExePath filename.
		dstPath := filepath.Join(appDir, base)
		if strings.EqualFold(base, "MCore.exe") {
			dstPath = targetExePath
		}
		if err := extractWithAtomicSwap(f, dstPath); err != nil {
			return err
		}
	}
	return nil
}

func extractWithAtomicSwap(zf *zip.File, dstPath string) error {
	rc, err := zf.Open()
	if err != nil {
		return err
	}
	defer rc.Close()

	newPath := dstPath + ".new"
	out, err := os.OpenFile(newPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, zf.Mode()|0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, io.LimitReader(rc, 256*1024*1024)); err != nil {
		_ = out.Close()
		_ = os.Remove(newPath)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(newPath)
		return err
	}

	oldPath := dstPath + ".old"
	_ = os.Remove(oldPath)
	hadOld := false
	if _, err := os.Stat(dstPath); err == nil {
		if err := os.Rename(dstPath, oldPath); err != nil {
			_ = os.Remove(newPath)
			return err
		}
		hadOld = true
	}
	if err := os.Rename(newPath, dstPath); err != nil {
		if hadOld {
			_ = os.Rename(oldPath, dstPath)
		}
		_ = os.Remove(newPath)
		return err
	}
	// Best-effort remove .old immediately; on Windows running exe/dll .old is removed on next launch.
	_ = os.Remove(oldPath)
	return nil
}

// CleanupOldBinaries removes leftover *.old files from a previous in-place update
// (both beside MCore.exe and inside plugins/mihomo/).
func CleanupOldBinaries(exePath string) {
	if strings.TrimSpace(exePath) == "" {
		return
	}
	appDir := filepath.Dir(exePath)
	for _, dir := range []string{appDir, filepath.Join(appDir, "plugins", "mihomo")} {
		ents, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, de := range ents {
			if !de.IsDir() && strings.HasSuffix(strings.ToLower(de.Name()), ".old") {
				_ = os.Remove(filepath.Join(dir, de.Name()))
			}
		}
	}
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func shortPrefix(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
