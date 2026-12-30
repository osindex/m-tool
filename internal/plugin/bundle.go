package plugin

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	bundleManifestFilename = "plugin-bundle.json"
	bundleMaxFiles         = 2000
	bundleMaxSingleBytes   = 128 * 1024 * 1024 // 128 MiB
	bundleMaxTotalBytes    = 256 * 1024 * 1024 // 256 MiB
)

// BundleManifest is stored as plugin-bundle.json inside a dynamic RuntimeBundle ZIP archive.
type BundleManifest struct {
	SchemaVersion  int               `json:"schema_version"`
	ID             string            `json:"id"`
	Name           string            `json:"name,omitempty"`
	Version        string            `json:"version"`
	Author         string            `json:"author,omitempty"`
	Category       string            `json:"category,omitempty"`
	Description    string            `json:"description,omitempty"`
	Homepage       string            `json:"homepage,omitempty"`
	WorkspaceEntry *bool             `json:"workspace_entry,omitempty"`
	EntryHTML      string            `json:"entry_html,omitempty"` // default: web/index.html
	Sidecar        map[string]string `json:"sidecar,omitempty"`    // e.g. "windows-amd64": "bin/plugin.exe", "darwin-arm64": "bin/plugin"
	Args           []string          `json:"args,omitempty"`
}

// BundleBridge provides safe host capabilities to dynamic bundle plugins without exposing raw secrets.
type BundleBridge struct {
	WorkspaceDir func() string
	ThemeMode    func() string
	AICreds      func() (baseURL, apiKey, defaultModel string)
	ProxyFunc    func(*http.Request) (*url.URL, error)
	OpenDialog   func(title string, multiple bool) ([]string, error)
	OpenPath     func(path string) error
	StoreFor     func(pluginID string) KVStore
}

// BundleInstance represents one running dynamic plugin's loopback host gateway and optional sidecar process.
type BundleInstance struct {
	PluginID    string
	Version     string
	UnpackedDir string
	DataDir     string
	URL         string // http://127.0.0.1:<port>/<entry>#mcore_token=<token>
	Origin      string // http://127.0.0.1:<port>
	Token       string
	HasSidecar  bool

	srv              *http.Server
	ln               net.Listener
	webRoot          *os.Root
	sidecarCmd       *exec.Cmd
	sidecarDone      chan struct{}
	sidecarOrigin    string
	sidecarToken     string
	sidecarTransport *http.Transport
	cancel           context.CancelFunc
	reqCancel        context.CancelFunc
	revoked          atomic.Bool
	execMu           sync.Mutex // held briefly to linearize revoked flag vs execWG.Add
	execWG           sync.WaitGroup
	drainedCh        chan struct{} // closed ONLY after both execWG and sidecarDone have fully completed
	stopOnce         sync.Once
}

// revokeNow atomically marks the instance revoked (linearized under execMu so no new sensitive
// operation can enter) and cancels all in-flight HTTP request contexts without blocking.
func (b *BundleInstance) revokeNow() {
	if b == nil {
		return
	}
	b.execMu.Lock()
	b.revoked.Store(true)
	b.execMu.Unlock()
	if b.reqCancel != nil {
		b.reqCancel()
	}
}

// withSensitiveGuard linearizes non-context host side effects against revokeNow():
// once revokeNow() returns, no guarded operation can start, and Stop() waits boundedly for in-flight ones.
func (b *BundleInstance) withSensitiveGuard(fn func()) bool {
	if b == nil {
		return false
	}
	b.execMu.Lock()
	if !b.alive() {
		b.execMu.Unlock()
		return false
	}
	b.execWG.Add(1)
	b.execMu.Unlock()
	defer b.execWG.Done()
	fn()
	return true
}

// sidecarRunning reports whether the optional sidecar subprocess has not yet exited.
func (b *BundleInstance) sidecarRunning() bool {
	if b == nil || !b.HasSidecar || b.sidecarDone == nil {
		return false
	}
	select {
	case <-b.sidecarDone:
		return false
	default:
		return true
	}
}

// alive reports whether the instance has not been revoked and its optional sidecar is still running.
func (b *BundleInstance) alive() bool {
	if b == nil || b.revoked.Load() {
		return false
	}
	if b.HasSidecar {
		return b.sidecarRunning()
	}
	return true
}

// Stop atomically revokes all plugin host/API authorization immediately, gracefully terminates any
// running sidecar process over its pinned TLS channel, closes the confined web root, and shuts down the gateway.
func (b *BundleInstance) Stop() {
	if b == nil {
		return
	}
	b.revokeNow()
	b.stopOnce.Do(func() {
		execDrained := make(chan struct{})
		go func() {
			b.execWG.Wait()
			close(execDrained)
		}()
		if b.drainedCh != nil {
			go func() {
				<-execDrained
				if b.sidecarDone != nil {
					<-b.sidecarDone
				}
				close(b.drainedCh)
			}()
		}
		select {
		case <-execDrained:
		case <-time.After(1500 * time.Millisecond):
		}
		if b.sidecarRunning() && b.sidecarOrigin != "" && b.sidecarToken != "" && b.sidecarTransport != nil {
			if req, err := http.NewRequest(http.MethodPost, b.sidecarOrigin+"/shutdown", nil); err == nil {
				req.Header.Set("X-MCORE-Sidecar-Token", b.sidecarToken)
				if resp, derr := noRedirectHTTPClient(800*time.Millisecond, b.sidecarTransport).Do(req); derr == nil {
					_ = resp.Body.Close()
				}
			}
		}
		if b.sidecarDone != nil {
			select {
			case <-b.sidecarDone:
			case <-time.After(1500 * time.Millisecond):
				if b.cancel != nil {
					b.cancel()
				}
				if b.sidecarCmd != nil && b.sidecarCmd.Process != nil {
					_ = b.sidecarCmd.Process.Kill()
				}
				select {
				case <-b.sidecarDone:
				case <-time.After(1500 * time.Millisecond):
				}
			}
		} else if b.cancel != nil {
			b.cancel()
		}
		if b.sidecarTransport != nil {
			b.sidecarTransport.CloseIdleConnections()
		}
		if b.srv != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			if err := b.srv.Shutdown(ctx); err != nil {
				_ = b.srv.Close()
			}
			cancel()
		}
		if b.ln != nil {
			_ = b.ln.Close()
		}
		if b.webRoot != nil {
			_ = b.webRoot.Close()
		}
		if b.drainedCh != nil {
			select {
			case <-b.drainedCh:
			case <-time.After(100 * time.Millisecond):
			}
		}
	})
}

// BundleHost manages dynamic bundle plugin instances and serializes lifecycle transitions.
type BundleHost struct {
	opMu         sync.Mutex // guards instances, stopping, starting, startCancels, and closed (never held during blocking I/O)
	kvMu         sync.Mutex
	closed       bool
	homeDir      string
	bridge       BundleBridge
	instances    map[string]*BundleInstance
	stopping     map[string]chan struct{}
	starting     map[string]chan struct{}
	startCancels map[string]context.CancelFunc
	kvStores     map[string]*fileKVStore
}

// NewBundleHost creates a dynamic bundle host rooted at homeDir.
func NewBundleHost(homeDir string, bridge BundleBridge) *BundleHost {
	return &BundleHost{
		homeDir:      homeDir,
		bridge:       bridge,
		instances:    map[string]*BundleInstance{},
		stopping:     map[string]chan struct{}{},
		starting:     map[string]chan struct{}{},
		startCancels: map[string]context.CancelFunc{},
		kvStores:     map[string]*fileKVStore{},
	}
}

func (h *BundleHost) kvStoreFor(pluginID, dataDir string) KVStore {
	if h.bridge.StoreFor != nil {
		if custom := h.bridge.StoreFor(pluginID); custom != nil {
			return custom
		}
	}
	h.kvMu.Lock()
	defer h.kvMu.Unlock()
	if st, ok := h.kvStores[pluginID]; ok {
		return st
	}
	st := newFileKVStore(dataDir)
	h.kvStores[pluginID] = st
	return st
}

func (h *BundleHost) waitStoppingLocked(pluginID string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		ch, ok := h.stopping[pluginID]
		if !ok {
			return nil
		}
		rem := time.Until(deadline)
		if rem <= 0 {
			return fmt.Errorf("插件 %s 旧实例仍在清理中，请稍后重试", pluginID)
		}
		h.opMu.Unlock()
		timer := time.NewTimer(rem)
		select {
		case <-ch:
			timer.Stop()
		case <-timer.C:
			h.opMu.Lock()
			return fmt.Errorf("插件 %s 旧实例仍在清理中，请稍后重试", pluginID)
		}
		h.opMu.Lock()
	}
}

func (h *BundleHost) waitStartingLocked(pluginID string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		ch, ok := h.starting[pluginID]
		if !ok {
			return nil
		}
		rem := time.Until(deadline)
		if rem <= 0 {
			return fmt.Errorf("插件 %s 正在启动中，请稍后重试", pluginID)
		}
		h.opMu.Unlock()
		timer := time.NewTimer(rem)
		select {
		case <-ch:
			timer.Stop()
		case <-timer.C:
			h.opMu.Lock()
			return fmt.Errorf("插件 %s 正在启动中，请稍后重试", pluginID)
		}
		h.opMu.Lock()
	}
}

func (h *BundleHost) finishStarting(pluginID string, ch chan struct{}) {
	h.opMu.Lock()
	if h.starting[pluginID] == ch {
		delete(h.starting, pluginID)
		delete(h.startCancels, pluginID)
	}
	h.opMu.Unlock()
	close(ch)
}

func (h *BundleHost) finishStopping(pluginID string, ch chan struct{}) {
	h.opMu.Lock()
	if h.stopping[pluginID] == ch {
		delete(h.stopping, pluginID)
	}
	h.opMu.Unlock()
	close(ch)
}

func (h *BundleHost) releaseStoppingWhenDrained(pluginID string, ch chan struct{}, inst *BundleInstance) {
	if inst == nil || inst.drainedCh == nil {
		h.finishStopping(pluginID, ch)
		return
	}
	select {
	case <-inst.drainedCh:
		h.finishStopping(pluginID, ch)
	default:
		go func() {
			<-inst.drainedCh
			h.finishStopping(pluginID, ch)
		}()
	}
}

func recoverBundleBackup(dstDir string) error {
	backupDir := dstDir + ".bak"
	_, dstStatErr := os.Stat(dstDir)
	if dstStatErr != nil && !os.IsNotExist(dstStatErr) {
		return fmt.Errorf("检查插件目录失败: %w", dstStatErr)
	}
	_, bakStatErr := os.Stat(backupDir)
	if bakStatErr != nil && !os.IsNotExist(bakStatErr) {
		return fmt.Errorf("检查插件备份目录失败: %w", bakStatErr)
	}
	if os.IsNotExist(dstStatErr) && bakStatErr == nil {
		if err := os.Rename(backupDir, dstDir); err != nil {
			return fmt.Errorf("恢复遗留插件备份失败: %w", err)
		}
	}
	return nil
}

// ReadBundleManifest peeks plugin-bundle.json inside a ZIP archive without extracting all files.
func ReadBundleManifest(zipPath string) (BundleManifest, error) {
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return BundleManifest{}, fmt.Errorf("打开插件 ZIP 包失败: %w", err)
	}
	defer r.Close()

	for _, f := range r.File {
		rel, err := sanitizeZipRelPath(f.Name)
		if err != nil {
			continue
		}
		if filepath.ToSlash(rel) == bundleManifestFilename {
			rc, err := f.Open()
			if err != nil {
				return BundleManifest{}, err
			}
			raw, readErr := io.ReadAll(io.LimitReader(rc, 512*1024))
			_ = rc.Close()
			if readErr != nil {
				return BundleManifest{}, readErr
			}
			var bm BundleManifest
			if err := json.Unmarshal(raw, &bm); err != nil {
				return BundleManifest{}, fmt.Errorf("解析 %s 失败: %w", bundleManifestFilename, err)
			}
			if strings.TrimSpace(bm.ID) == "" {
				return BundleManifest{}, fmt.Errorf("%s 缺少 id 字段", bundleManifestFilename)
			}
			if strings.TrimSpace(bm.Version) == "" {
				bm.Version = "0.1.0"
			}
			if strings.TrimSpace(bm.EntryHTML) == "" {
				bm.EntryHTML = "web/index.html"
			}
			return bm, nil
		}
	}
	return BundleManifest{}, fmt.Errorf("插件 ZIP 包缺少 %s", bundleManifestFilename)
}

// ExtractBundleZip safely unpacks zipPath into dstDir with strict Zip-Slip, symlink, size, and atomic rollback defenses.
func ExtractBundleZip(zipPath, dstDir string) (BundleManifest, error) {
	if err := recoverBundleBackup(dstDir); err != nil {
		return BundleManifest{}, err
	}
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return BundleManifest{}, fmt.Errorf("打开插件 ZIP 包失败: %w", err)
	}
	defer r.Close()

	if len(r.File) == 0 || len(r.File) > bundleMaxFiles {
		return BundleManifest{}, fmt.Errorf("插件 ZIP 文件数异常 (%d)", len(r.File))
	}

	if err := os.MkdirAll(filepath.Dir(dstDir), 0o700); err != nil {
		return BundleManifest{}, err
	}
	tmpDir, err := os.MkdirTemp(filepath.Dir(dstDir), filepath.Base(dstDir)+".unpacking-*")
	if err != nil {
		return BundleManifest{}, fmt.Errorf("创建临时解压目录失败: %w", err)
	}
	if err := os.Chmod(tmpDir, 0o700); err != nil && runtime.GOOS != "windows" {
		_ = os.RemoveAll(tmpDir)
		return BundleManifest{}, err
	}
	cleanBase, err := filepath.Abs(tmpDir)
	if err != nil {
		_ = os.RemoveAll(tmpDir)
		return BundleManifest{}, err
	}
	var totalBytes int64
	cleanupTmp := func() { _ = os.RemoveAll(tmpDir) }

	for _, f := range r.File {
		if f.Mode()&os.ModeSymlink != 0 {
			cleanupTmp()
			return BundleManifest{}, fmt.Errorf("插件包安全拦截：禁止包含符号链接 (%s)", f.Name)
		}
		rel, err := sanitizeZipRelPath(f.Name)
		if err != nil {
			cleanupTmp()
			return BundleManifest{}, err
		}
		if rel == "" {
			continue
		}
		target := filepath.Join(cleanBase, rel)
		if !isLexicallyWithinDir(target, cleanBase) {
			cleanupTmp()
			return BundleManifest{}, fmt.Errorf("插件包安全拦截：检测到路径穿越 (%s)", f.Name)
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o700); err != nil {
				cleanupTmp()
				return BundleManifest{}, err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			cleanupTmp()
			return BundleManifest{}, err
		}
		rc, err := f.Open()
		if err != nil {
			cleanupTmp()
			return BundleManifest{}, err
		}
		outFile, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			_ = rc.Close()
			cleanupTmp()
			return BundleManifest{}, err
		}
		written, copyErr := io.Copy(outFile, io.LimitReader(rc, bundleMaxSingleBytes+1))
		closeErr := outFile.Close()
		_ = rc.Close()
		if copyErr != nil || closeErr != nil {
			cleanupTmp()
			if copyErr != nil {
				return BundleManifest{}, copyErr
			}
			return BundleManifest{}, closeErr
		}
		if written > bundleMaxSingleBytes {
			cleanupTmp()
			return BundleManifest{}, fmt.Errorf("插件包内单文件超过 128 MB 安全上限 (%s)", f.Name)
		}
		totalBytes += written
		if totalBytes > bundleMaxTotalBytes {
			cleanupTmp()
			return BundleManifest{}, fmt.Errorf("插件包解压总体积超过 256 MB 安全上限")
		}
	}

	rawMan, err := os.ReadFile(filepath.Join(cleanBase, bundleManifestFilename))
	if err != nil {
		cleanupTmp()
		return BundleManifest{}, fmt.Errorf("插件包缺少 %s: %w", bundleManifestFilename, err)
	}
	var bm BundleManifest
	if err := json.Unmarshal(rawMan, &bm); err != nil {
		cleanupTmp()
		return BundleManifest{}, fmt.Errorf("解析 %s 失败: %w", bundleManifestFilename, err)
	}
	if strings.TrimSpace(bm.EntryHTML) == "" {
		bm.EntryHTML = "web/index.html"
	}
	entryRel, err := sanitizeZipRelPath(bm.EntryHTML)
	if err != nil || entryRel == "" {
		cleanupTmp()
		return BundleManifest{}, fmt.Errorf("插件 entry_html 路径非法: %q", bm.EntryHTML)
	}
	entryFull := filepath.Join(cleanBase, entryRel)
	if !isLexicallyWithinDir(entryFull, cleanBase) {
		cleanupTmp()
		return BundleManifest{}, fmt.Errorf("插件 entry_html 路径越界")
	}
	if st, statErr := os.Lstat(entryFull); statErr != nil || !st.Mode().IsRegular() {
		cleanupTmp()
		return BundleManifest{}, fmt.Errorf("插件入口文件不存在或不是普通文件 (%s)", entryRel)
	}
	if len(bm.Sidecar) > 0 {
		for plat, relBin := range bm.Sidecar {
			cleanRel, err := sanitizeZipRelPath(relBin)
			if err != nil || cleanRel == "" {
				cleanupTmp()
				return BundleManifest{}, fmt.Errorf("插件 sidecar[%s] 路径非法", plat)
			}
			fullBin := filepath.Join(cleanBase, cleanRel)
			if !isLexicallyWithinDir(fullBin, cleanBase) {
				cleanupTmp()
				return BundleManifest{}, fmt.Errorf("插件 sidecar[%s] 路径越界", plat)
			}
			if st, statErr := os.Lstat(fullBin); statErr == nil {
				if !st.Mode().IsRegular() {
					cleanupTmp()
					return BundleManifest{}, fmt.Errorf("插件 sidecar[%s] 必须为普通文件", plat)
				}
				if runtime.GOOS != "windows" {
					_ = os.Chmod(fullBin, 0o700)
				}
			}
		}
		platKey := runtime.GOOS + "-" + runtime.GOARCH
		activeSidecar := strings.TrimSpace(bm.Sidecar[platKey])
		if activeSidecar == "" {
			activeSidecar = strings.TrimSpace(bm.Sidecar["any"])
		}
		if activeSidecar == "" {
			cleanupTmp()
			return BundleManifest{}, fmt.Errorf("插件包缺少当前平台 (%s) 的 sidecar 声明", platKey)
		}
		cleanActive, _ := sanitizeZipRelPath(activeSidecar)
		activeFull := filepath.Join(cleanBase, cleanActive)
		if st, statErr := os.Lstat(activeFull); statErr != nil || !st.Mode().IsRegular() {
			cleanupTmp()
			return BundleManifest{}, fmt.Errorf("插件包缺少当前平台 (%s) 的可执行组件 (%s)", platKey, cleanActive)
		}
	}

	backupDir := dstDir + ".bak"
	_, dstStatErr := os.Stat(dstDir)
	if dstStatErr != nil && !os.IsNotExist(dstStatErr) {
		cleanupTmp()
		return BundleManifest{}, fmt.Errorf("检查插件目录失败: %w", dstStatErr)
	}
	_, bakStatErr := os.Stat(backupDir)
	if bakStatErr != nil && !os.IsNotExist(bakStatErr) {
		cleanupTmp()
		return BundleManifest{}, fmt.Errorf("检查插件备份目录失败: %w", bakStatErr)
	}
	if dstStatErr == nil && bakStatErr == nil {
		if err := os.RemoveAll(backupDir); err != nil {
			cleanupTmp()
			return BundleManifest{}, fmt.Errorf("清理过期插件备份失败: %w", err)
		}
	}
	hadPrev := false
	if dstStatErr == nil {
		if err := os.Rename(dstDir, backupDir); err != nil {
			cleanupTmp()
			return BundleManifest{}, fmt.Errorf("备份旧插件版本失败: %w", err)
		}
		hadPrev = true
	}
	if err := os.Rename(tmpDir, dstDir); err != nil {
		cleanupTmp()
		if hadPrev {
			if restoreErr := os.Rename(backupDir, dstDir); restoreErr != nil {
				return BundleManifest{}, fmt.Errorf("切换新插件版本失败 (%v)，且回滚旧版本失败 (%w)", err, restoreErr)
			}
		}
		return BundleManifest{}, fmt.Errorf("切换新插件版本失败: %w", err)
	}
	if hadPrev {
		_ = os.RemoveAll(backupDir)
	}
	return bm, nil
}

func sanitizeZipRelPath(raw string) (string, error) {
	s := strings.ReplaceAll(strings.TrimSpace(raw), `\`, "/")
	if s == "" || s == "/" || s == "." {
		return "", nil
	}
	if strings.HasPrefix(s, "/") || strings.Contains(s, ":") {
		return "", fmt.Errorf("非法绝对路径: %s", raw)
	}
	cleaned := filepath.Clean(filepath.FromSlash(s))
	if cleaned == "." {
		return "", nil
	}
	if cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) || filepath.IsAbs(cleaned) {
		return "", fmt.Errorf("非法相对路径: %s", raw)
	}
	return cleaned, nil
}

func isLexicallyWithinDir(path, baseDir string) bool {
	absPath, err1 := filepath.Abs(path)
	absBase, err2 := filepath.Abs(baseDir)
	if err1 != nil || err2 != nil {
		return false
	}
	rel, err := filepath.Rel(absBase, absPath)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// isExistingPathStrictlyWithinDir resolves symlinks fail-closed (errors always deny).
func isExistingPathStrictlyWithinDir(path, baseDir string) bool {
	realPath, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	realBase, err := filepath.EvalSymlinks(baseDir)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(realBase, realPath)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func isBlockedShellOpenExt(path string) bool {
	// Strip NTFS trailing dots/spaces (e.g. "evil.bat.") before checking extension.
	base := strings.TrimRight(filepath.Base(strings.TrimSpace(path)), ". ")
	switch strings.ToLower(filepath.Ext(base)) {
	case ".exe", ".bat", ".cmd", ".ps1", ".ps2", ".psm1", ".psd1", ".vbs", ".vbe", ".js", ".jse", ".wsf", ".wsh",
		".hta", ".msi", ".msp", ".scr", ".com", ".pif", ".lnk", ".url", ".reg", ".jar", ".py", ".pyw", ".chm",
		".msc", ".cpl", ".inf", ".scf", ".gadget", ".settingcontent-ms", ".library-ms", ".website", ".appref-ms",
		".sh", ".command", ".app", ".dmg", ".pkg", ".desktop", ".action", ".workflow":
		return true
	default:
		return false
	}
}

func safeSidecarEnv(extra ...string) []string {
	allow := []string{
		"PATH", "SYSTEMROOT", "COMSPEC", "WINDIR", "PATHEXT",
		"TEMP", "TMP", "TMPDIR", "HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA",
		"LANG", "LC_ALL", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy",
	}
	out := make([]string, 0, len(allow)+len(extra))
	for _, k := range allow {
		if v, ok := os.LookupEnv(k); ok && v != "" {
			out = append(out, k+"="+v)
		}
	}
	return append(out, extra...)
}

func randomHexToken(bytesLen int) string {
	b := make([]byte, bytesLen)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// EnsureRunning returns an already-running BundleInstance or starts the plugin's loopback host + sidecar.
func (h *BundleHost) EnsureRunning(inst InstalledPlugin) (*BundleInstance, error) {
	id := strings.TrimSpace(inst.Manifest.ID)
	if id == "" {
		return nil, fmt.Errorf("plugin id 不能为空")
	}

	h.opMu.Lock()
	for {
		if err := h.waitStoppingLocked(id, 5*time.Second); err != nil {
			h.opMu.Unlock()
			return nil, err
		}
		if err := h.waitStartingLocked(id, 10*time.Second); err != nil {
			h.opMu.Unlock()
			return nil, err
		}
		if h.closed {
			h.opMu.Unlock()
			return nil, fmt.Errorf("插件宿主已关闭")
		}
		cur, ok := h.instances[id]
		if !ok {
			break
		}
		if cur.alive() && cur.Version == inst.Manifest.Version && cur.UnpackedDir == unpackedBundleDir(h.homeDir, id) {
			h.opMu.Unlock()
			return cur, nil
		}
		delete(h.instances, id)
		cur.revokeNow()
		stopCh := make(chan struct{})
		h.stopping[id] = stopCh
		h.opMu.Unlock()
		cur.Stop()
		h.releaseStoppingWhenDrained(id, stopCh, cur)
		h.opMu.Lock()
	}
	runCtx, cancel := context.WithCancel(context.Background())
	startCh := make(chan struct{})
	h.starting[id] = startCh
	h.startCancels[id] = cancel
	h.opMu.Unlock()
	defer h.finishStarting(id, startCh)

	unpackedDir := unpackedBundleDir(h.homeDir, id)
	if err := recoverBundleBackup(unpackedDir); err != nil {
		cancel()
		return nil, err
	}
	rawMan, err := os.ReadFile(filepath.Join(unpackedDir, bundleManifestFilename))
	if err != nil {
		cancel()
		return nil, fmt.Errorf("动态插件尚未解压或已损坏（请重新安装）: %w", err)
	}
	var bm BundleManifest
	if err := json.Unmarshal(rawMan, &bm); err != nil {
		cancel()
		return nil, fmt.Errorf("读取插件包清单失败: %w", err)
	}
	if strings.TrimSpace(bm.EntryHTML) == "" {
		bm.EntryHTML = "web/index.html"
	}
	entryRel, err := sanitizeZipRelPath(bm.EntryHTML)
	if err != nil || entryRel == "" {
		cancel()
		return nil, fmt.Errorf("插件 entry_html 路径非法")
	}
	entryFull := filepath.Join(unpackedDir, entryRel)
	if !isExistingPathStrictlyWithinDir(entryFull, unpackedDir) {
		cancel()
		return nil, fmt.Errorf("插件入口路径越界或不存在")
	}
	if st, statErr := os.Lstat(entryFull); statErr != nil || !st.Mode().IsRegular() {
		cancel()
		return nil, fmt.Errorf("插件入口必须是普通文件")
	}
	webRootPath := filepath.Dir(entryFull)
	if !isExistingPathStrictlyWithinDir(webRootPath, unpackedDir) {
		cancel()
		return nil, fmt.Errorf("插件静态目录越界")
	}
	webRoot, err := os.OpenRoot(webRootPath)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("打开受限插件静态根目录失败: %w", err)
	}
	entryBase := filepath.Base(entryFull)

	dataDir := pluginDataDir(h.homeDir, id)
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		_ = webRoot.Close()
		cancel()
		return nil, err
	}

	hostLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = webRoot.Close()
		cancel()
		return nil, fmt.Errorf("启动插件本地网关失败: %w", err)
	}
	hostAddr := hostLn.Addr().String()
	hostOrigin := "http://" + hostAddr
	hostToken := randomHexToken(24)

	reqCtx, reqCancel := context.WithCancel(context.Background())
	bi := &BundleInstance{
		PluginID:    id,
		Version:     inst.Manifest.Version,
		UnpackedDir: unpackedDir,
		DataDir:     dataDir,
		Origin:      hostOrigin,
		Token:       hostToken,
		URL:         fmt.Sprintf("%s/%s#mcore_token=%s", hostOrigin, entryBase, url.QueryEscape(hostToken)),
		ln:          hostLn,
		webRoot:     webRoot,
		cancel:      cancel,
		reqCancel:   reqCancel,
		drainedCh:   make(chan struct{}),
	}

	// Start optional platform sidecar binary with minimal allowlisted environment (no host API secrets).
	var sidecarProxy *httputil.ReverseProxy
	platKey := runtime.GOOS + "-" + runtime.GOARCH
	relSidecar := strings.TrimSpace(bm.Sidecar[platKey])
	if relSidecar == "" {
		relSidecar = strings.TrimSpace(bm.Sidecar["any"])
	}
	if relSidecar != "" {
		cleanSidecar, serr := sanitizeZipRelPath(relSidecar)
		if serr != nil || cleanSidecar == "" {
			bi.Stop()
			return nil, fmt.Errorf("插件 sidecar 路径非法")
		}
		binPath := filepath.Join(unpackedDir, cleanSidecar)
		if !isExistingPathStrictlyWithinDir(binPath, unpackedDir) {
			bi.Stop()
			return nil, fmt.Errorf("插件 sidecar 路径越界")
		}
		if st, stErr := os.Lstat(binPath); stErr != nil || !st.Mode().IsRegular() {
			bi.Stop()
			return nil, fmt.Errorf("当前平台 (%s) 缺少插件执行组件 %s", platKey, cleanSidecar)
		}
		sidecarToken := randomHexToken(24)
		cmd := exec.CommandContext(runCtx, binPath, bm.Args...)
		hidePluginCmdWindow(cmd)
		cmd.Dir = dataDir
		cmd.Env = safeSidecarEnv(
			"MCORE_LISTEN=127.0.0.1:0",
			"MCORE_TOKEN="+sidecarToken,
			"MCORE_DATA_DIR="+dataDir,
			"MCORE_PLUGIN_ID="+id,
			"MCORE_HOST_URL="+hostOrigin,
			"MCORE_HOST_TOKEN="+hostToken,
		)
		stdoutPipe, err := cmd.StdoutPipe()
		if err != nil {
			bi.Stop()
			return nil, fmt.Errorf("创建插件服务管道失败: %w", err)
		}
		if err := cmd.Start(); err != nil {
			bi.Stop()
			return nil, fmt.Errorf("启动插件服务失败: %w", err)
		}
		doneCh := make(chan struct{})
		go func() {
			_ = cmd.Wait()
			close(doneCh)
		}()
		bi.sidecarCmd = cmd
		bi.sidecarDone = doneCh
		bi.HasSidecar = true

		abortStartedSidecar := func(cause error) (*BundleInstance, error) {
			bi.revokeNow()
			h.opMu.Lock()
			stopCh := make(chan struct{})
			h.stopping[id] = stopCh
			h.opMu.Unlock()
			bi.Stop()
			h.releaseStoppingWhenDrained(id, stopCh, bi)
			return nil, cause
		}

		// Authenticated startup handshake: sidecar atomically binds 127.0.0.1:0 with an ephemeral TLS 1.3 cert
		// and proves possession of sidecarToken + leaf cert SHA-256 over its private stdout pipe before any HTTP call.
		hs, err := readSidecarHandshake(runCtx, stdoutPipe, doneCh, sidecarToken, 8*time.Second)
		if err != nil {
			return abortStartedSidecar(fmt.Errorf("插件服务握手校验失败: %w", err))
		}
		go func() { _, _ = io.Copy(io.Discard, stdoutPipe) }()

		sidecarTransport := pinnedSidecarTransport(hs.certSHA256)
		sidecarOrigin := "https://" + hs.addr
		if err := waitForSidecarHealth(runCtx, sidecarOrigin+"/healthz", sidecarToken, sidecarTransport, 8*time.Second); err != nil {
			sidecarTransport.CloseIdleConnections()
			return abortStartedSidecar(fmt.Errorf("插件服务启动超时: %w", err))
		}
		bi.sidecarOrigin = sidecarOrigin
		bi.sidecarToken = sidecarToken
		bi.sidecarTransport = sidecarTransport

		sidecarTarget, _ := url.Parse(bi.sidecarOrigin)
		rp := httputil.NewSingleHostReverseProxy(sidecarTarget)
		rp.Transport = sidecarTransport
		origDir := rp.Director
		rp.Director = func(req *http.Request) {
			origDir(req)
			req.Header.Del("Cookie")
			req.Header.Del("Authorization")
			req.Header.Del("X-MCORE-Plugin-Token")
			if req.URL != nil && req.URL.RawQuery != "" {
				q := req.URL.Query()
				q.Del("mcore_token")
				req.URL.RawQuery = q.Encode()
			}
			req.Header.Set("X-MCORE-Sidecar-Token", sidecarToken)
		}
		sidecarProxy = rp
	}

	mux := http.NewServeMux()
	fileSrv := http.FileServer(http.FS(webRoot.FS()))
	kvStore := h.kvStoreFor(id, dataDir)

	// Privileged host/sidecar APIs require the instance to be alive/unrevoked AND carry the explicit
	// per-instance X-MCORE-Plugin-Token header (zero cookies, zero URL query tokens).
	authorize := func(w http.ResponseWriter, r *http.Request) bool {
		if !bi.alive() {
			http.Error(w, "plugin instance stopped or revoked", http.StatusServiceUnavailable)
			return false
		}
		if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" && !strings.EqualFold(origin, hostOrigin) {
			http.Error(w, "cross-origin plugin request forbidden", http.StatusForbidden)
			return false
		}
		if hdr := strings.TrimSpace(r.Header.Get("X-MCORE-Plugin-Token")); hdr != "" && subtle.ConstantTimeCompare([]byte(hdr), []byte(hostToken)) == 1 {
			return true
		}
		http.Error(w, "unauthorized plugin request", http.StatusUnauthorized)
		return false
	}

	mux.HandleFunc("/host/info", func(w http.ResponseWriter, r *http.Request) {
		if !authorize(w, r) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		var ws, theme, model string
		hasAI := false
		if h.bridge.WorkspaceDir != nil {
			ws = h.bridge.WorkspaceDir()
		}
		if h.bridge.ThemeMode != nil {
			theme = h.bridge.ThemeMode()
		}
		if h.bridge.AICreds != nil {
			baseURL, apiKey, defaultModel := h.bridge.AICreds()
			model = defaultModel
			hasAI = strings.TrimSpace(baseURL) != "" && strings.TrimSpace(apiKey) != ""
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"plugin_id":       id,
			"version":         inst.Manifest.Version,
			"default_model":   model,
			"workspace_dir":   ws,
			"data_dir":        dataDir,
			"theme":           theme,
			"has_ai":          hasAI,
			"sidecar_running": bi.HasSidecar,
		})
	})

	mux.HandleFunc("/host/dialog/open", func(w http.ResponseWriter, r *http.Request) {
		if !authorize(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			Title    string `json:"title"`
			Multiple bool   `json:"multiple"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 8*1024)).Decode(&req)
		if h.bridge.OpenDialog == nil {
			http.Error(w, "dialog unavailable", http.StatusServiceUnavailable)
			return
		}
		bi.execMu.Lock()
		if !bi.alive() {
			bi.execMu.Unlock()
			http.Error(w, "plugin instance stopped or revoked", http.StatusServiceUnavailable)
			return
		}
		bi.execWG.Add(1)
		bi.execMu.Unlock()
		type dialogResult struct {
			paths []string
			err   error
		}
		resCh := make(chan dialogResult, 1)
		go func() {
			defer bi.execWG.Done()
			p, derr := h.bridge.OpenDialog(req.Title, req.Multiple)
			resCh <- dialogResult{paths: p, err: derr}
		}()
		var (
			paths []string
			err   error
		)
		select {
		case <-r.Context().Done():
			http.Error(w, "plugin instance stopped or revoked", http.StatusServiceUnavailable)
			return
		case res := <-resCh:
			if !bi.alive() {
				http.Error(w, "plugin instance stopped or revoked", http.StatusServiceUnavailable)
				return
			}
			paths, err = res.paths, res.err
		}
		if err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": err.Error()})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"paths": paths})
	})

	mux.HandleFunc("/host/shell/open", func(w http.ResponseWriter, r *http.Request) {
		if !authorize(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			Path string `json:"path"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 8*1024)).Decode(&req); err != nil || strings.TrimSpace(req.Path) == "" {
			http.Error(w, "invalid path", http.StatusBadRequest)
			return
		}
		realPath, rerr := filepath.EvalSymlinks(strings.TrimSpace(req.Path))
		if rerr != nil {
			http.Error(w, "path does not exist or cannot be resolved", http.StatusForbidden)
			return
		}
		if isBlockedShellOpenExt(realPath) {
			http.Error(w, "opening executable or script files is forbidden", http.StatusForbidden)
			return
		}
		allowed := isExistingPathStrictlyWithinDir(realPath, dataDir)
		if !allowed && h.bridge.WorkspaceDir != nil {
			if ws := strings.TrimSpace(h.bridge.WorkspaceDir()); ws != "" {
				allowed = isExistingPathStrictlyWithinDir(realPath, ws)
			}
		}
		if !allowed {
			http.Error(w, "path outside plugin data/workspace directory", http.StatusForbidden)
			return
		}
		if h.bridge.OpenPath == nil {
			http.Error(w, "shell open unavailable", http.StatusServiceUnavailable)
			return
		}
		var openErr error
		if !bi.withSensitiveGuard(func() {
			openErr = h.bridge.OpenPath(realPath)
		}) {
			http.Error(w, "plugin instance stopped or revoked", http.StatusServiceUnavailable)
			return
		}
		if openErr != nil {
			http.Error(w, openErr.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	})

	mux.HandleFunc("/host/ai/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		if !authorize(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if h.bridge.AICreds == nil {
			http.Error(w, "ai proxy unavailable", http.StatusServiceUnavailable)
			return
		}
		baseURL, apiKey, defaultModel := h.bridge.AICreds()
		if strings.TrimSpace(baseURL) == "" || strings.TrimSpace(apiKey) == "" {
			http.Error(w, "llm api key not configured", http.StatusUnauthorized)
			return
		}
		rawBody, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1*1024*1024))
		if err != nil {
			http.Error(w, "invalid or oversized body", http.StatusRequestEntityTooLarge)
			return
		}
		var payload map[string]any
		if err := json.Unmarshal(rawBody, &payload); err != nil || payload == nil {
			http.Error(w, "invalid json object", http.StatusBadRequest)
			return
		}
		if m, _ := payload["model"].(string); strings.TrimSpace(m) == "" && defaultModel != "" {
			payload["model"] = defaultModel
		}
		payload["stream"] = false
		encoded, _ := json.Marshal(payload)

		if !bi.alive() {
			http.Error(w, "plugin instance stopped or revoked", http.StatusServiceUnavailable)
			return
		}
		endpoint := strings.TrimRight(strings.TrimSpace(baseURL), "/") + "/chat/completions"
		upReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, endpoint, bytes.NewReader(encoded))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		upReq.Header.Set("Content-Type", "application/json")
		upReq.Header.Set("Authorization", "Bearer "+strings.TrimSpace(apiKey))
		aiCli := newHTTPClient(60*time.Second, h.bridge.ProxyFunc)
		defer aiCli.CloseIdleConnections()
		resp, err := aiCli.Do(upReq)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		const maxAIRespBytes = 2 * 1024 * 1024
		respBytes, readErr := io.ReadAll(io.LimitReader(resp.Body, maxAIRespBytes+1))
		if readErr != nil {
			http.Error(w, readErr.Error(), http.StatusBadGateway)
			return
		}
		if len(respBytes) > maxAIRespBytes {
			http.Error(w, "upstream AI response exceeds 2 MiB limit", http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(respBytes)
	})

	mux.HandleFunc("/host/kv/", func(w http.ResponseWriter, r *http.Request) {
		if !authorize(w, r) {
			return
		}
		key := strings.TrimPrefix(r.URL.Path, "/host/kv/")
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodGet:
			if key == "" {
				list, err := kvStore.ListKV("bundle")
				if err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
				_ = json.NewEncoder(w).Encode(list)
				return
			}
			var val json.RawMessage
			found, err := kvStore.GetKV("bundle", key, &val)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			if !found {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(val)
		case http.MethodPut:
			var val json.RawMessage
			if err := json.NewDecoder(io.LimitReader(r.Body, 256*1024)).Decode(&val); err != nil {
				http.Error(w, "invalid json", http.StatusBadRequest)
				return
			}
			var setErr error
			if !bi.withSensitiveGuard(func() {
				setErr = kvStore.SetKV("bundle", key, val)
			}) {
				http.Error(w, "plugin instance stopped or revoked", http.StatusServiceUnavailable)
				return
			}
			if setErr != nil {
				http.Error(w, setErr.Error(), http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case http.MethodDelete:
			var delErr error
			if !bi.withSensitiveGuard(func() {
				delErr = kvStore.DeleteKV("bundle", key)
			}) {
				http.Error(w, "plugin instance stopped or revoked", http.StatusServiceUnavailable)
				return
			}
			if delErr != nil {
				http.Error(w, delErr.Error(), http.StatusInternalServerError)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	})

	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		if !authorize(w, r) {
			return
		}
		if sidecarProxy == nil {
			http.Error(w, "plugin has no local sidecar", http.StatusNotFound)
			return
		}
		if !bi.alive() {
			http.Error(w, "plugin sidecar exited", http.StatusServiceUnavailable)
			return
		}
		sidecarProxy.ServeHTTP(w, r)
	})

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" && !strings.EqualFold(origin, hostOrigin) {
			http.Error(w, "cross-origin plugin request forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self' 'unsafe-inline' data: blob:; connect-src 'self'; img-src 'self' data: blob:; media-src 'self' blob:; frame-ancestors 'none'")
		fileSrv.ServeHTTP(w, r)
	})

	bi.srv = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return reqCtx },
	}
	go func() { _ = bi.srv.Serve(hostLn) }()

	h.opMu.Lock()
	if h.closed || runCtx.Err() != nil {
		h.opMu.Unlock()
		bi.Stop()
		return nil, fmt.Errorf("插件宿主已关闭或启动已取消")
	}
	h.instances[id] = bi
	h.opMu.Unlock()

	if bi.HasSidecar && bi.sidecarDone != nil {
		go func(pid string, inst *BundleInstance) {
			<-inst.sidecarDone
			inst.revokeNow()
			h.revokeInstance(pid, inst)
		}(id, bi)
	}
	return bi, nil
}

func (h *BundleHost) revokeInstance(pluginID string, inst *BundleInstance) {
	if h == nil || inst == nil {
		return
	}
	inst.revokeNow()
	h.opMu.Lock()
	if cur, ok := h.instances[pluginID]; ok && cur == inst {
		delete(h.instances, pluginID)
		stopCh := make(chan struct{})
		h.stopping[pluginID] = stopCh
		h.opMu.Unlock()
		inst.Stop()
		h.releaseStoppingWhenDrained(pluginID, stopCh, inst)
		return
	}
	h.opMu.Unlock()
	inst.Stop()
}

// StopPlugin revokes and terminates one dynamic plugin instance outside opMu while preventing
// same-ID restarts until teardown and actual process/operation draining complete.
func (h *BundleHost) StopPlugin(pluginID string) {
	if h == nil {
		return
	}
	h.opMu.Lock()
	if startCancel, ok := h.startCancels[pluginID]; ok && startCancel != nil {
		startCancel()
	}
	_ = h.waitStartingLocked(pluginID, 3*time.Second)
	if inst, ok := h.instances[pluginID]; ok {
		delete(h.instances, pluginID)
		inst.revokeNow()
		stopCh := make(chan struct{})
		h.stopping[pluginID] = stopCh
		h.opMu.Unlock()
		inst.Stop()
		h.releaseStoppingWhenDrained(pluginID, stopCh, inst)
		return
	}
	_ = h.waitStoppingLocked(pluginID, 3*time.Second)
	h.opMu.Unlock()
}

// StopAll revokes every running dynamic bundle plugin atomically before releasing opMu,
// cancels any in-flight sidecar startups immediately, and stops all instances concurrently.
func (h *BundleHost) StopAll() {
	if h == nil {
		return
	}
	type stopItem struct {
		id   string
		inst *BundleInstance
		ch   chan struct{}
	}
	h.opMu.Lock()
	h.closed = true
	for _, cancelFn := range h.startCancels {
		if cancelFn != nil {
			cancelFn()
		}
	}
	startingWait := make([]chan struct{}, 0, len(h.starting))
	for _, ch := range h.starting {
		startingWait = append(startingWait, ch)
	}
	existingWait := make([]chan struct{}, 0, len(h.stopping))
	for _, ch := range h.stopping {
		existingWait = append(existingWait, ch)
	}
	list := make([]stopItem, 0, len(h.instances))
	for k, v := range h.instances {
		delete(h.instances, k)
		v.revokeNow()
		stopCh := make(chan struct{})
		h.stopping[k] = stopCh
		list = append(list, stopItem{id: k, inst: v, ch: stopCh})
	}
	h.opMu.Unlock()

	var wg sync.WaitGroup
	for _, item := range list {
		wg.Add(1)
		go func(it stopItem) {
			defer wg.Done()
			it.inst.Stop()
			h.releaseStoppingWhenDrained(it.id, it.ch, it.inst)
		}(item)
	}
	for _, ch := range append(existingWait, startingWait...) {
		wg.Add(1)
		go func(c chan struct{}) {
			defer wg.Done()
			timer := time.NewTimer(3 * time.Second)
			select {
			case <-c:
				timer.Stop()
			case <-timer.C:
			}
		}(ch)
	}
	wg.Wait()
}

func appPluginsRoot(homeDir string) string {
	return filepath.Join(homeDir, "app-plugins")
}

func pluginPackageDir(homeDir, pluginID string) string {
	return filepath.Join(appPluginsRoot(homeDir), "packages", sanitizePluginDirName(pluginID))
}

func unpackedBundleDir(homeDir, pluginID string) string {
	return filepath.Join(pluginPackageDir(homeDir, pluginID), "unpacked")
}

func pluginDataDir(homeDir, pluginID string) string {
	return filepath.Join(pluginPackageDir(homeDir, pluginID), "data")
}

func noRedirectHTTPClient(timeout time.Duration, transport http.RoundTripper) *http.Client {
	return &http.Client{
		Timeout:   timeout,
		Transport: transport,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// pinnedSidecarTransport returns an HTTPS transport that cryptographically verifies the sidecar's
// ephemeral TLS 1.3 leaf certificate SHA-256 fingerprint on every connection before sending any bytes.
func pinnedSidecarTransport(expectedSHA256 []byte) *http.Transport {
	pin := append([]byte(nil), expectedSHA256...)
	return &http.Transport{
		Proxy: nil,
		DialContext: (&net.Dialer{
			Timeout:   3 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSHandshakeTimeout: 3 * time.Second,
		IdleConnTimeout:     60 * time.Second,
		TLSClientConfig: &tls.Config{
			MinVersion:         tls.VersionTLS13,
			InsecureSkipVerify: true, // Leaf certificate is strictly pinned by SHA-256 in VerifyPeerCertificate.
			VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
				if len(rawCerts) == 0 {
					return fmt.Errorf("missing sidecar TLS certificate")
				}
				sum := sha256.Sum256(rawCerts[0])
				if subtle.ConstantTimeCompare(sum[:], pin) != 1 {
					return fmt.Errorf("sidecar TLS certificate fingerprint mismatch")
				}
				return nil
			},
		},
	}
}

func computeSidecarProof(token, message string) string {
	mac := hmac.New(sha256.New, []byte(token))
	_, _ = mac.Write([]byte(message))
	return hex.EncodeToString(mac.Sum(nil))
}

func validateLoopbackAddr(raw string) (string, error) {
	host, portStr, err := net.SplitHostPort(strings.TrimSpace(raw))
	if err != nil {
		return "", fmt.Errorf("sidecar 监听地址格式非法")
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return "", fmt.Errorf("sidecar 监听地址必须为本机回环地址")
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return "", fmt.Errorf("sidecar 监听端口非法")
	}
	return net.JoinHostPort(ip.String(), portStr), nil
}

type sidecarHandshake struct {
	addr       string
	certSHA256 []byte
}

func readSidecarHandshake(ctx context.Context, r io.Reader, doneCh <-chan struct{}, token string, timeout time.Duration) (sidecarHandshake, error) {
	type result struct {
		hs  sidecarHandshake
		err error
	}
	ch := make(chan result, 1)
	go func() {
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 4096), 16*1024)
		for lines := 0; lines < 64 && sc.Scan(); lines++ {
			line := strings.TrimSpace(sc.Text())
			if line == "" || !strings.HasPrefix(line, "{") {
				continue
			}
			var raw struct {
				Listen     string `json:"listen"`
				CertSHA256 string `json:"cert_sha256"`
				Proof      string `json:"proof"`
			}
			if err := json.Unmarshal([]byte(line), &raw); err != nil {
				continue
			}
			addr, err := validateLoopbackAddr(raw.Listen)
			if err != nil {
				ch <- result{err: err}
				return
			}
			certHex := strings.ToLower(strings.TrimSpace(raw.CertSHA256))
			certBytes, err := hex.DecodeString(certHex)
			if err != nil || len(certBytes) != sha256.Size {
				ch <- result{err: fmt.Errorf("sidecar 证书指纹格式非法")}
				return
			}
			want := computeSidecarProof(token, "mcore-sidecar-ready:"+addr+":"+certHex)
			if subtle.ConstantTimeCompare([]byte(strings.ToLower(strings.TrimSpace(raw.Proof))), []byte(want)) != 1 {
				ch <- result{err: fmt.Errorf("sidecar 启动握手签名无效")}
				return
			}
			ch <- result{hs: sidecarHandshake{addr: addr, certSHA256: certBytes}}
			return
		}
		if err := sc.Err(); err != nil {
			ch <- result{err: err}
			return
		}
		ch <- result{err: fmt.Errorf("sidecar 未输出启动握手信息")}
	}()

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case res := <-ch:
		return res.hs, res.err
	case <-doneCh:
		select {
		case res := <-ch:
			return res.hs, res.err
		default:
			return sidecarHandshake{}, fmt.Errorf("sidecar 进程提前退出")
		}
	case <-ctx.Done():
		return sidecarHandshake{}, ctx.Err()
	case <-timer.C:
		return sidecarHandshake{}, fmt.Errorf("等待 sidecar 启动握手超时 (%s)", timeout)
	}
}

// waitForSidecarHealth verifies the TLS-pinned sidecar endpoint via challenge-response HMAC without sending
// sidecarToken in the request and with HTTP redirects strictly disabled.
func waitForSidecarHealth(ctx context.Context, healthURL, token string, transport http.RoundTripper, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	cli := noRedirectHTTPClient(800*time.Millisecond, transport)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		nonce := randomHexToken(16)
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, healthURL+"?nonce="+nonce, nil)
		resp, err := cli.Do(req)
		if err == nil {
			gotProof := strings.ToLower(strings.TrimSpace(resp.Header.Get("X-MCORE-Sidecar-Proof")))
			status := resp.StatusCode
			_ = resp.Body.Close()
			wantProof := computeSidecarProof(token, "mcore-sidecar-health:"+nonce)
			if status == http.StatusOK && subtle.ConstantTimeCompare([]byte(gotProof), []byte(wantProof)) == 1 {
				return nil
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("sidecar healthz not ready within %s", timeout)
}
