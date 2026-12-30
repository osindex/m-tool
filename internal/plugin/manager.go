package plugin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// HostContext exposes read-only workspace metadata to built-in native-port and external ui-schema plugins.
type HostContext struct {
	WorkspaceDir string `json:"workspace_dir"`
	Model        string `json:"model,omitempty"`
}

// Manager handles open-source public-repo plugin catalogs, safe installation, persistence,
// skill prompt aggregation, built-in native panels, and dynamic bundle host lifecycle.
// All data is stored under <homeDir>/app-plugins/ to remain isolated from proxy plugins (<homeDir>/plugins/).
type Manager struct {
	mu         sync.Mutex
	homeDir    string
	proxyFunc  func(*http.Request) (*url.URL, error)
	catalog    Catalog
	installed  map[string]InstalledPlugin
	bundleHost *BundleHost
}

// NewManager creates an app plugin Manager rooted at <homeDir>/app-plugins/.
func NewManager(homeDir string) (*Manager, error) {
	m := &Manager{
		homeDir:   homeDir,
		catalog:   BuiltinCatalog(),
		installed: map[string]InstalledPlugin{},
	}
	if err := m.loadState(); err != nil {
		return nil, err
	}
	return m, nil
}

// SetProxyFunc configures the dynamic HTTP proxy function used when refreshing public repo catalogs or downloading bundles.
func (m *Manager) SetProxyFunc(fn func(*http.Request) (*url.URL, error)) {
	m.mu.Lock()
	m.proxyFunc = fn
	m.mu.Unlock()
}

func (m *Manager) getProxyFunc() func(*http.Request) (*url.URL, error) {
	m.mu.Lock()
	fn := m.proxyFunc
	m.mu.Unlock()
	return fn
}

// AttachBundleBridge configures the host bridge used by dynamic RuntimeBundle plugins.
func (m *Manager) AttachBundleBridge(bridge BundleBridge) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.bundleHost != nil {
		m.bundleHost.StopAll()
	}
	m.bundleHost = NewBundleHost(m.homeDir, bridge)
}

// StartBundle ensures a dynamic RuntimeBundle plugin is running and returns its loopback instance.
func (m *Manager) StartBundle(pluginID string) (*BundleInstance, error) {
	m.mu.Lock()
	inst, ok := m.installed[pluginID]
	bh := m.bundleHost
	if bh == nil {
		bh = NewBundleHost(m.homeDir, BundleBridge{})
		m.bundleHost = bh
	}
	m.mu.Unlock()
	if !ok || !inst.Enabled {
		return nil, fmt.Errorf("插件 %s 未安装或未启用", pluginID)
	}
	if inst.Manifest.Runtime != RuntimeBundle {
		return nil, fmt.Errorf("插件 %s 不是动态 bundle 插件", pluginID)
	}
	return bh.EnsureRunning(inst)
}

// StopBundle stops a single running dynamic bundle instance (useful for reload).
func (m *Manager) StopBundle(pluginID string) {
	m.mu.Lock()
	bh := m.bundleHost
	m.mu.Unlock()
	if bh != nil {
		bh.StopPlugin(pluginID)
	}
}

// PluginDataDir returns the isolated persistent data directory for a plugin.
func (m *Manager) PluginDataDir(pluginID string) string {
	return pluginDataDir(m.homeDir, pluginID)
}

func (m *Manager) statePath() string {
	return filepath.Join(appPluginsRoot(m.homeDir), "installed.json")
}

func (m *Manager) loadState() error {
	data, err := os.ReadFile(m.statePath())
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var list []InstalledPlugin
	if err := json.Unmarshal(data, &list); err != nil {
		return err
	}
	builtinByID := make(map[string]Manifest, len(m.catalog.Plugins))
	for _, p := range m.catalog.Plugins {
		builtinByID[p.ID] = p
	}
	synced := false
	for _, it := range list {
		if strings.TrimSpace(it.Manifest.ID) == "" {
			continue
		}
		if latest, ok := builtinByID[it.Manifest.ID]; ok && latest.Runtime == RuntimeNativePort {
			if it.Manifest.Version != latest.Version ||
				it.Manifest.Description != latest.Description ||
				it.Manifest.Name != latest.Name ||
				it.Manifest.WorkspaceEntry != latest.WorkspaceEntry ||
				!slices.Equal(it.Manifest.Capabilities, latest.Capabilities) ||
				!slices.Equal(it.Manifest.Permissions, latest.Permissions) {
				it.Manifest = latest
				synced = true
			}
		}
		m.installed[it.Manifest.ID] = it
	}
	if synced {
		_ = m.saveStateLocked()
	}
	return nil
}

func (m *Manager) saveStateLocked() error {
	if err := os.MkdirAll(appPluginsRoot(m.homeDir), 0o700); err != nil {
		return err
	}
	list := make([]InstalledPlugin, 0, len(m.installed))
	for _, it := range m.installed {
		list = append(list, it)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Manifest.ID < list[j].Manifest.ID })
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	tmp := m.statePath() + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, m.statePath())
}

// Catalog returns the active marketplace catalog.
func (m *Manager) Catalog() Catalog {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.catalog
}

// ComparePluginVersion compares dotted semver strings (e.g. "1.3.0" vs "1.0.0").
func ComparePluginVersion(a, b string) int {
	parse := func(v string) [3]int {
		v = strings.TrimPrefix(strings.TrimSpace(v), "v")
		if idx := strings.IndexAny(v, "-+"); idx >= 0 {
			v = v[:idx]
		}
		var out [3]int
		parts := strings.Split(v, ".")
		for i := 0; i < len(parts) && i < 3; i++ {
			var n int
			for _, ch := range parts[i] {
				if ch >= '0' && ch <= '9' {
					n = n*10 + int(ch-'0')
				} else {
					break
				}
			}
			out[i] = n
		}
		return out
	}
	pa, pb := parse(a), parse(b)
	for i := 0; i < 3; i++ {
		if pa[i] != pb[i] {
			if pa[i] > pb[i] {
				return 1
			}
			return -1
		}
	}
	return 0
}

// RefreshRemoteCatalog fetches one or more comma/newline-separated public repository catalog URLs,
// merges them with BuiltinCatalog(), and updates the active marketplace catalog.
func (m *Manager) RefreshRemoteCatalog(ctx context.Context, rawSources string) (Catalog, error) {
	urls, err := ParseCatalogSources(rawSources)
	if err != nil {
		return Catalog{}, err
	}
	if len(urls) == 0 {
		m.mu.Lock()
		m.catalog = BuiltinCatalog()
		cat := m.catalog
		m.mu.Unlock()
		return cat, nil
	}

	builtin := BuiltinCatalog()
	builtinByID := make(map[string]Manifest, len(builtin.Plugins))
	byID := make(map[string]Manifest, len(builtin.Plugins))
	for _, p := range builtin.Plugins {
		builtinByID[p.ID] = p
		byID[p.ID] = p
	}

	proxyFn := m.getProxyFunc()
	var (
		okCount    int
		lastErr    error
		marketName = builtin.MarketName
		updatedAt  = builtin.UpdatedAt
	)

	for _, u := range urls {
		remote, fetchErr := FetchRemoteCatalog(ctx, u, proxyFn)
		if fetchErr != nil {
			lastErr = fmt.Errorf("%s: %w", u, fetchErr)
			continue
		}
		okCount++
		if okCount == 1 && strings.TrimSpace(remote.MarketName) != "" {
			marketName = remote.MarketName
		}
		if remote.UpdatedAt.After(updatedAt) {
			updatedAt = remote.UpdatedAt
		}
		for _, p := range remote.Plugins {
			id := strings.TrimSpace(p.ID)
			if err := ValidatePluginID(id); err != nil {
				continue
			}
			// Never allow remote public catalogs to inject arbitrary external shell commands (ui-schema).
			if p.Runtime == RuntimeUISchema {
				continue
			}
			// Builtin IDs are reserved so a third-party catalog cannot hijack builtin skills or native panels.
			if _, isBuiltin := builtinByID[id]; isBuiltin {
				continue
			}
			// Do not let a later catalog source silently shadow an earlier source's plugin ID.
			if _, dup := byID[id]; dup {
				continue
			}
			p.ID = id
			byID[id] = p
		}
	}
	if okCount == 0 {
		return Catalog{}, lastErr
	}

	merged := make([]Manifest, 0, len(byID))
	for _, p := range byID {
		merged = append(merged, p)
	}
	sort.Slice(merged, func(i, j int) bool { return merged[i].ID < merged[j].ID })

	result := Catalog{
		SchemaVersion: 1,
		MarketName:    marketName,
		UpdatedAt:     updatedAt,
		Sources:       urls,
		Plugins:       merged,
	}

	// Security boundary: refreshing a remote catalog ONLY updates the browseable catalog index.
	// It NEVER silently mutates already-installed plugin manifests (runtime, skill_prompt, command, etc.);
	// updates must be explicitly triggered by the user via InstallWithContext.
	m.mu.Lock()
	m.catalog = result
	m.mu.Unlock()
	return result, nil
}

// ListInstalled returns all installed plugins sorted by ID.
func (m *Manager) ListInstalled() []InstalledPlugin {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]InstalledPlugin, 0, len(m.installed))
	for _, it := range m.installed {
		out = append(out, it)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Manifest.ID < out[j].Manifest.ID })
	return out
}

// WorkspacePlugins returns enabled plugins that should appear as dedicated sidebar items.
func (m *Manager) WorkspacePlugins() []InstalledPlugin {
	installed := m.ListInstalled()
	var out []InstalledPlugin
	for _, it := range installed {
		if it.Enabled && it.Manifest.HasSidebarWorkspace() {
			out = append(out, it)
		}
	}
	return out
}

// GetInstalled returns a copy of an installed plugin record if present.
func (m *Manager) GetInstalled(pluginID string) (InstalledPlugin, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	it, ok := m.installed[pluginID]
	return it, ok
}

// IsInstalled reports whether pluginID is installed and whether it is enabled.
func (m *Manager) IsInstalled(pluginID string) (installed bool, enabled bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	it, ok := m.installed[pluginID]
	return ok, it.Enabled
}

// HasUpdate reports whether a newer version of an installed plugin exists in the active catalog.
func (m *Manager) HasUpdate(man Manifest) bool {
	inst, ok := m.GetInstalled(man.ID)
	if !ok {
		return false
	}
	return ComparePluginVersion(man.Version, inst.Manifest.Version) > 0
}

// Install installs a manifest from the catalog and activates it.
func (m *Manager) Install(man Manifest) error {
	return m.InstallWithContext(context.Background(), man)
}

// InstallWithContext installs a plugin manifest, downloading and SHA-256 verifying its ZIP archive when needed.
func (m *Manager) InstallWithContext(ctx context.Context, man Manifest) error {
	man.ID = strings.TrimSpace(man.ID)
	if err := ValidatePluginID(man.ID); err != nil {
		return err
	}
	if man.Runtime == RuntimeUISchema {
		return fmt.Errorf("出于安全策略，插件市场禁止直接安装或执行外部 ui-schema 命令")
	}
	if strings.TrimSpace(man.Name) == "" {
		man.Name = man.ID
	}
	if strings.TrimSpace(man.Version) == "" {
		man.Version = "0.1.0"
	}

	// If updating an existing installed plugin, disallow silent runtime changes or cross-source hijacks.
	m.mu.Lock()
	prevInst, hadPrev := m.installed[man.ID]
	bh := m.bundleHost
	m.mu.Unlock()
	if hadPrev {
		if prevInst.Manifest.Runtime != man.Runtime {
			return fmt.Errorf("安全拦截：禁止将已安装插件 %s 的运行时从 %s 变更为 %s", man.ID, prevInst.Manifest.Runtime, man.Runtime)
		}
		if prevInst.Manifest.SourceRepo != "" && man.SourceRepo != "" &&
			prevInst.Manifest.SourceRepo != man.SourceRepo {
			return fmt.Errorf("安全拦截：插件 %s 绑定来源 %s，拒绝来自不同源 %s 的覆盖更新", man.ID, prevInst.Manifest.SourceRepo, man.SourceRepo)
		}
	}

	pkgURL, pkgSHA := man.ResolvePackage(runtime.GOOS, runtime.GOARCH)
	if man.Runtime == RuntimeBundle && strings.TrimSpace(pkgURL) == "" {
		return fmt.Errorf("动态插件 %s 缺少当前平台 (%s-%s) 的公共仓库安装包地址", man.Name, runtime.GOOS, runtime.GOARCH)
	}
	if man.Runtime == RuntimeBundle && len(strings.TrimSpace(pkgSHA)) != 64 {
		return fmt.Errorf("动态插件 %s 缺少合法的 64 位 SHA-256 完整性校验摘要", man.Name)
	}

	var pkgPath string
	if strings.TrimSpace(pkgURL) != "" {
		var err error
		pkgPath, err = m.downloadPluginPackageURL(ctx, man.ID, pkgURL, pkgSHA)
		if err != nil {
			return err
		}
		if man.Runtime == RuntimeBundle {
			bm, rerr := ReadBundleManifest(pkgPath)
			if rerr != nil {
				return rerr
			}
			if strings.TrimSpace(bm.ID) != man.ID {
				return fmt.Errorf("插件包内清单 id (%s) 与市场声明 (%s) 不一致，已拒绝安装", bm.ID, man.ID)
			}
			// Stop any running instance BEFORE replacing unpacked/ so Windows file/directory locks are released first.
			if bh != nil {
				bh.StopPlugin(man.ID)
			}
			if _, err := ExtractBundleZip(pkgPath, unpackedBundleDir(m.homeDir, man.ID)); err != nil {
				return err
			}
		}
	}

	m.mu.Lock()
	m.installed[man.ID] = InstalledPlugin{
		Manifest:    man,
		Enabled:     true,
		PackagePath: pkgPath,
		InstalledAt: time.Now(),
	}
	err := m.saveStateLocked()
	m.mu.Unlock()
	return err
}

// InstallLocalBundleZip sideloads a local .zip plugin bundle directly from disk (no remote catalog required).
func (m *Manager) InstallLocalBundleZip(zipPath string) (InstalledPlugin, error) {
	zipPath = strings.TrimSpace(zipPath)
	if zipPath == "" {
		return InstalledPlugin{}, fmt.Errorf("请选择插件 .zip 文件")
	}
	bm, err := ReadBundleManifest(zipPath)
	if err != nil {
		return InstalledPlugin{}, err
	}
	pluginID := strings.TrimSpace(bm.ID)
	if err := ValidatePluginID(pluginID); err != nil {
		return InstalledPlugin{}, err
	}
	for _, b := range BuiltinCatalog().Plugins {
		if b.ID == pluginID {
			return InstalledPlugin{}, fmt.Errorf("安全拦截：禁止本地导入覆盖内置插件 %s", pluginID)
		}
	}

	m.mu.Lock()
	bh := m.bundleHost
	m.mu.Unlock()
	// Stop any running instance BEFORE replacing unpacked/ so Windows file locks are released cleanly.
	if bh != nil {
		bh.StopPlugin(pluginID)
	}
	if _, err := ExtractBundleZip(zipPath, unpackedBundleDir(m.homeDir, pluginID)); err != nil {
		return InstalledPlugin{}, err
	}

	name := strings.TrimSpace(bm.Name)
	if name == "" {
		name = pluginID
	}
	cat := strings.TrimSpace(bm.Category)
	if cat == "" {
		cat = "社区扩展"
	}
	desc := strings.TrimSpace(bm.Description)
	if desc == "" {
		desc = "本地导入的动态插件包"
	}
	wsEntry := true
	if bm.WorkspaceEntry != nil {
		wsEntry = *bm.WorkspaceEntry
	}

	man := Manifest{
		ID:             pluginID,
		Name:           name,
		Version:        bm.Version,
		Author:         strings.TrimSpace(bm.Author),
		Category:       cat,
		Description:    desc,
		Homepage:       strings.TrimSpace(bm.Homepage),
		Runtime:        RuntimeBundle,
		Capabilities:   []string{"ui_panel"},
		WorkspaceEntry: wsEntry,
		SourceRepo:     "local-zip",
	}
	rec := InstalledPlugin{
		Manifest:    man,
		Enabled:     true,
		LocalImport: true,
		PackagePath: zipPath,
		InstalledAt: time.Now(),
	}

	m.mu.Lock()
	m.installed[pluginID] = rec
	err = m.saveStateLocked()
	m.mu.Unlock()
	return rec, err
}

func sanitizePluginDirName(id string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(id)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), ".")
	if out == "" {
		return "plugin"
	}
	return out
}

func (m *Manager) downloadPluginPackageURL(ctx context.Context, pluginID, rawURL, expectedSHA string) (string, error) {
	rawURL = strings.TrimSpace(rawURL)
	u, err := url.Parse(rawURL)
	if err != nil || u.Hostname() == "" {
		return "", fmt.Errorf("插件包地址无效")
	}
	host := strings.ToLower(u.Hostname())
	isLocal := isLoopbackHost(host)
	if u.Scheme != "https" && !(u.Scheme == "http" && isLocal) {
		return "", fmt.Errorf("出于安全策略，插件包仅允许 HTTPS 下载")
	}
	dlCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(dlCtx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "MCore-PluginMarket/1.0")
	cli := newSafeHTTPClient(2*time.Minute, m.getProxyFunc(), isLocal)
	defer cli.CloseIdleConnections()
	resp, err := cli.Do(req)
	if err != nil {
		return "", fmt.Errorf("下载插件包失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("下载插件包返回 HTTP %d", resp.StatusCode)
	}

	pluginDir := pluginPackageDir(m.homeDir, pluginID)
	if err := os.MkdirAll(pluginDir, 0o700); err != nil {
		return "", err
	}
	// Use a fixed archive filename (never untrusted URL basename) and unique temp part file.
	finalPath := filepath.Join(pluginDir, "bundle.zip")
	partPath := filepath.Join(pluginDir, "bundle-"+randomHexToken(6)+".part")
	f, err := os.OpenFile(partPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", err
	}
	hasher := sha256.New()
	const maxPkgBytes = 64 * 1024 * 1024
	n, copyErr := io.Copy(io.MultiWriter(f, hasher), io.LimitReader(resp.Body, maxPkgBytes+1))
	closeErr := f.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(partPath)
		if copyErr != nil {
			return "", fmt.Errorf("写入插件包失败: %w", copyErr)
		}
		return "", closeErr
	}
	if n > maxPkgBytes {
		_ = os.Remove(partPath)
		return "", fmt.Errorf("插件包体积超过 64 MB 安全限制")
	}
	actualSHA := hex.EncodeToString(hasher.Sum(nil))
	if expected := strings.ToLower(strings.TrimSpace(expectedSHA)); expected != "" && actualSHA != expected {
		_ = os.Remove(partPath)
		return "", fmt.Errorf("插件包 SHA-256 校验失败（期望 %s，实际 %s）", expected, actualSHA)
	}
	if err := os.Rename(partPath, finalPath); err != nil {
		_ = os.Remove(partPath)
		return "", err
	}
	return finalPath, nil
}

// SetEnabled toggles an installed plugin on or off.
func (m *Manager) SetEnabled(pluginID string, enabled bool) error {
	m.mu.Lock()
	it, ok := m.installed[pluginID]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("插件 %s 未安装", pluginID)
	}
	it.Enabled = enabled
	m.installed[pluginID] = it
	bh := m.bundleHost
	err := m.saveStateLocked()
	m.mu.Unlock()
	if !enabled && bh != nil {
		bh.StopPlugin(pluginID)
	}
	return err
}

// Uninstall removes an installed plugin and terminates any active bundle process.
func (m *Manager) Uninstall(pluginID string) error {
	m.mu.Lock()
	bh := m.bundleHost
	delete(m.installed, pluginID)
	err := m.saveStateLocked()
	m.mu.Unlock()
	if bh != nil {
		bh.StopPlugin(pluginID)
	}
	_ = os.RemoveAll(pluginPackageDir(m.homeDir, pluginID))
	return err
}

// SkillPrompts aggregates system prompt augmentations from enabled RuntimeSkill plugins.
func (m *Manager) SkillPrompts() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var parts []string
	for _, it := range m.installed {
		if it.Enabled && it.Manifest.Runtime == RuntimeSkill && strings.TrimSpace(it.Manifest.SkillPrompt) != "" {
			parts = append(parts, strings.TrimSpace(it.Manifest.SkillPrompt))
		}
	}
	sort.Strings(parts)
	return strings.Join(parts, "\n\n")
}

// Close shuts down all running dynamic bundle hosts cleanly.
func (m *Manager) Close() {
	m.mu.Lock()
	bh := m.bundleHost
	m.mu.Unlock()
	if bh != nil {
		bh.StopAll()
	}
}

// RenderPanels builds Declarative Native UI panels for all enabled native-port / ui-schema plugins.
func (m *Manager) RenderPanels(hctx HostContext) []PanelSpec {
	installed := m.ListInstalled()
	var panels []PanelSpec
	for _, it := range installed {
		if !it.Enabled || !slices.Contains(it.Manifest.Capabilities, "ui_panel") {
			continue
		}
		if spec, ok := renderSinglePanel(it.Manifest, hctx); ok {
			panels = append(panels, spec)
		}
	}
	return panels
}

// RenderPanelByID renders a single installed and enabled plugin's declarative UI panel.
func (m *Manager) RenderPanelByID(pluginID string, hctx HostContext) (PanelSpec, bool) {
	it, ok := m.GetInstalled(pluginID)
	if !ok || !it.Enabled {
		return PanelSpec{}, false
	}
	return renderSinglePanel(it.Manifest, hctx)
}

func renderSinglePanel(man Manifest, hctx HostContext) (PanelSpec, bool) {
	switch man.ID {
	case "mcore-git-workbench":
		return buildGitWorkbenchPanel(hctx), true
	case "mcore-workspace-audit":
		return buildWorkspaceAuditPanel(hctx), true
	default:
		return PanelSpec{}, false
	}
}

func findGitBinary() string {
	if p, err := exec.LookPath("git"); err == nil {
		return p
	}
	if runtime.GOOS == "windows" {
		home, _ := os.UserHomeDir()
		cands := []string{
			filepath.Join(home, `AppData\Local\Fork\git\2.56.1\cmd\git.exe`),
			filepath.Join(home, `.workbuddy\vendor\PortableGit\cmd\git.exe`),
			`C:\Program Files\Git\cmd\git.exe`,
		}
		for _, cand := range cands {
			if _, err := os.Stat(cand); err == nil {
				return cand
			}
		}
	}
	return ""
}

func buildGitWorkbenchPanel(hctx HostContext) PanelSpec {
	gitBin := findGitBinary()
	if gitBin == "" {
		return PanelSpec{
			PluginID: "mcore-git-workbench",
			Title:    "Git 工作台",
			Subtitle: "未在本机检测到 git 可执行文件",
		}
	}
	runGit := func(args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		fullArgs := append([]string{"-c", "core.fsmonitor=false"}, args...)
		cmd := exec.CommandContext(ctx, gitBin, fullArgs...)
		hidePluginCmdWindow(cmd)
		cmd.Dir = hctx.WorkspaceDir
		var out bytes.Buffer
		cmd.Stdout = &out
		cmd.Stderr = &out
		err := cmd.Run()
		return strings.TrimSpace(out.String()), err
	}

	branch, err := runGit("rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return PanelSpec{
			PluginID: "mcore-git-workbench",
			Title:    "Git 工作台",
			Subtitle: "当前工作区不是 Git 仓库：" + hctx.WorkspaceDir,
		}
	}
	statusRaw, _ := runGit("status", "--short")
	lastCommit, _ := runGit("log", "-1", "--oneline")

	var rows [][]string
	changeCount := 0
	if statusRaw != "" {
		for _, line := range strings.Split(statusRaw, "\n") {
			if len(line) < 3 {
				continue
			}
			changeCount++
			if len(rows) < 40 {
				code := strings.TrimSpace(line[:2])
				file := strings.TrimSpace(line[2:])
				rows = append(rows, []string{code, file})
			}
		}
	}
	if len(rows) == 0 {
		rows = [][]string{{"CLEAN", "工作区干净，暂无未提交改动"}}
	}

	return PanelSpec{
		PluginID: "mcore-git-workbench",
		Title:    "Git 工作台",
		Subtitle: hctx.WorkspaceDir,
		Sections: []PanelSection{
			{
				Kind: SectionMetrics,
				Metrics: []MetricItem{
					{Label: "当前分支", Value: branch, Tone: "accent"},
					{Label: "未提交变更", Value: fmt.Sprintf("%d", changeCount), Tone: "warning"},
				},
			},
			{
				Kind: SectionKV,
				Items: []KVItem{
					{Key: "工作区路径", Value: hctx.WorkspaceDir},
					{Key: "最新提交", Value: lastCommit},
				},
			},
			{
				Kind: SectionTable,
				Title: "变更列表",
				Table: &TableSpec{
					Columns: []string{"状态", "路径"},
					Rows:    rows,
				},
			},
			{
				Kind: SectionActions,
				Actions: []ActionSpec{
					{ID: "refresh", Label: "刷新状态", Kind: "refresh"},
					{ID: "ai-review", Label: "让 AI 审查当前改动", Kind: "prompt", Prompt: "请检查当前工作区的 git diff，列出潜在风险、边界条件和改进建议。", Primary: true},
				},
			},
		},
	}
}

func buildWorkspaceAuditPanel(hctx HostContext) PanelSpec {
	extCounts := map[string]int{}
	var totalFiles int
	var totalBytes int64
	var sensitive []string

	_ = filepath.WalkDir(hctx.WorkspaceDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			n := d.Name()
			if n == ".git" || n == "node_modules" || n == "build" || n == ".mygo" || n == "vendor" {
				return filepath.SkipDir
			}
			return nil
		}
		totalFiles++
		if totalFiles > 3000 {
			return fs.SkipAll
		}
		if info, err := d.Info(); err == nil {
			totalBytes += info.Size()
		}
		ext := strings.ToLower(filepath.Ext(d.Name()))
		if ext == "" {
			ext = "(无扩展名)"
		}
		extCounts[ext]++
		lower := strings.ToLower(d.Name())
		if lower == ".env" || strings.HasSuffix(lower, ".pem") || strings.HasSuffix(lower, ".key") {
			rel, _ := filepath.Rel(hctx.WorkspaceDir, p)
			sensitive = append(sensitive, filepath.ToSlash(rel))
		}
		return nil
	})

	type kv struct {
		ext string
		cnt int
	}
	pairs := make([]kv, 0, len(extCounts))
	for k, v := range extCounts {
		pairs = append(pairs, kv{k, v})
	}
	sort.Slice(pairs, func(i, j int) bool { return pairs[i].cnt > pairs[j].cnt })
	var rows [][]string
	for i, p := range pairs {
		if i >= 12 {
			break
		}
		rows = append(rows, []string{p.ext, fmt.Sprintf("%d", p.cnt)})
	}
	secNote := "无异常"
	tone := "success"
	if len(sensitive) > 0 {
		secNote = strings.Join(sensitive, ", ")
		tone = "danger"
	}

	return PanelSpec{
		PluginID: "mcore-workspace-audit",
		Title:    "工作区审计",
		Subtitle: hctx.WorkspaceDir,
		Sections: []PanelSection{
			{
				Kind: SectionMetrics,
				Metrics: []MetricItem{
					{Label: "文件数", Value: fmt.Sprintf("%d", totalFiles), Tone: "accent"},
					{Label: "估算体积", Value: fmt.Sprintf("%.1f KB", float64(totalBytes)/1024)},
					{Label: "敏感文件", Value: fmt.Sprintf("%d", len(sensitive)), Detail: secNote, Tone: tone},
				},
			},
			{
				Kind:  SectionTable,
				Title: "文件类型分布 (Top 12)",
				Table: &TableSpec{
					Columns: []string{"扩展名", "文件数"},
					Rows:    rows,
				},
			},
			{
				Kind: SectionActions,
				Actions: []ActionSpec{
					{ID: "refresh", Label: "重新扫描", Kind: "refresh", Primary: true},
				},
			},
		},
	}
}
