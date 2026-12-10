package devtools

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// MirrorID identifies a package manager mirror or Git acceleration target.
type MirrorID string

const (
	MirrorNPM       MirrorID = "npm"
	MirrorGo        MirrorID = "go"
	MirrorPip       MirrorID = "pip"
	MirrorHomebrew  MirrorID = "homebrew"
	MirrorGitGitHub MirrorID = "git_github"
	MirrorGitGlobal MirrorID = "git_global"
)

// MirrorStatus describes the current registry/mirror configuration for one ecosystem.
type MirrorStatus struct {
	ID           MirrorID
	Name         string
	Current      string
	Accelerated  bool
	CNTarget     string
	OfficialURL  string
	Description  string
}

const (
	NPMMirrorCN       = "https://registry.npmmirror.com"
	NPMOfficial       = "https://registry.npmjs.org/"
	GoProxyCN         = "https://goproxy.cn,direct"
	GoProxyOfficial   = "https://proxy.golang.org,direct"
	PipMirrorCN       = "https://pypi.tuna.tsinghua.edu.cn/simple"
	PipOfficial       = "https://pypi.org/simple"
	BrewAPICN         = "https://mirrors.tuna.tsinghua.edu.cn/homebrew-bottles/api"
	BrewBottleCN      = "https://mirrors.tuna.tsinghua.edu.cn/homebrew-bottles"
	BrewGitRemoteCN   = "https://mirrors.tuna.tsinghua.edu.cn/git/homebrew/brew.git"
	BrewCoreRemoteCN  = "https://mirrors.tuna.tsinghua.edu.cn/git/homebrew/homebrew-core.git"
	brewMarkerBegin   = "# >>> MCore Homebrew Mirror >>>"
	brewMarkerEnd     = "# <<< MCore Homebrew Mirror <<<"
)

// DetectMirrors inspects current registry/mirror settings across npm, Go, pip, Homebrew, and Git.
func DetectMirrors(userHome string) []MirrorStatus {
	if userHome == "" {
		userHome, _ = os.UserHomeDir()
	}
	npmCur := readNPMRegistry(userHome)
	goCur := readGoProxy()
	pipCur := readPipIndexURL(userHome)
	brewCur := readHomebrewMirror(userHome)
	gitGHPxy := readGitConfig(userHome, "http.https://github.com.proxy")
	gitAllPxy := readGitConfig(userHome, "http.proxy")

	return []MirrorStatus{
		{
			ID:          MirrorNPM,
			Name:        "npm / pnpm 镜像源",
			Current:     emptyOr(npmCur, "默认官方源 ("+NPMOfficial+")"),
			Accelerated: strings.Contains(strings.ToLower(npmCur), "npmmirror") || strings.Contains(strings.ToLower(npmCur), "taobao") || strings.Contains(strings.ToLower(npmCur), "tuna") || strings.Contains(strings.ToLower(npmCur), "tencent"),
			CNTarget:    NPMMirrorCN,
			OfficialURL: NPMOfficial,
			Description: "阿里云 npmmirror 国内加速镜像，自动同步 ~/.npmrc（同时对 npm / npx / pnpm 生效）",
		},
		{
			ID:          MirrorGo,
			Name:        "Go 模块代理 (GOPROXY)",
			Current:     emptyOr(goCur, "未检测到 go 命令"),
			Accelerated: strings.Contains(strings.ToLower(goCur), "goproxy.cn") || strings.Contains(strings.ToLower(goCur), "aliyun") || strings.Contains(strings.ToLower(goCur), "goproxy.io"),
			CNTarget:    GoProxyCN,
			OfficialURL: GoProxyOfficial,
			Description: "七牛云 goproxy.cn 加速 `go get` / `go mod tidy` 依赖拉取",
		},
		{
			ID:          MirrorPip,
			Name:        "Python pip 镜像源",
			Current:     emptyOr(pipCur, "默认官方源 ("+PipOfficial+")"),
			Accelerated: strings.Contains(strings.ToLower(pipCur), "tuna.tsinghua") || strings.Contains(strings.ToLower(pipCur), "aliyun") || strings.Contains(strings.ToLower(pipCur), "ustc") || strings.Contains(strings.ToLower(pipCur), "douban"),
			CNTarget:    PipMirrorCN,
			OfficialURL: PipOfficial,
			Description: "清华大学 TUNA PyPI 镜像，写入用户 pip 配置文件",
		},
		{
			ID:          MirrorHomebrew,
			Name:        "Homebrew 国内镜像（清华 TUNA）",
			Current:     emptyOr(brewCur, "默认官方源"),
			Accelerated: strings.Contains(strings.ToLower(brewCur), "tuna.tsinghua") || strings.Contains(strings.ToLower(brewCur), "ustc"),
			CNTarget:    BrewBottleCN,
			OfficialURL: "https://formulae.brew.sh",
			Description: "配置 HOMEBREW_API_DOMAIN / HOMEBREW_BOTTLE_DOMAIN 加速 brew update 与 bottles 下载",
		},
		{
			ID:          MirrorGitGitHub,
			Name:        "Git 仅加速 GitHub（推荐）",
			Current:     emptyOr(gitGHPxy, "直连（未配置代理）"),
			Accelerated: strings.TrimSpace(gitGHPxy) != "",
			CNTarget:    "MCore 本地 HTTP 代理",
			OfficialURL: "直连",
			Description: "仅对 https://github.com 走本地代理，不影响公司内网 GitLab / Gitee",
		},
		{
			ID:          MirrorGitGlobal,
			Name:        "Git 全局 HTTP/HTTPS 代理",
			Current:     emptyOr(gitAllPxy, "直连（未配置代理）"),
			Accelerated: strings.TrimSpace(gitAllPxy) != "",
			CNTarget:    "MCore 本地 HTTP 代理",
			OfficialURL: "直连",
			Description: "将 Git 全局 http.proxy 与 https.proxy 绑定到 MCore 本地代理",
		},
	}
}

// ApplyMirror switches a mirror target to domestic CN acceleration (enableCN=true) or official defaults (enableCN=false).
// For Git targets, proxyHTTP specifies the active MCore HTTP proxy URL (e.g. "http://127.0.0.1:10809").
func ApplyMirror(id MirrorID, userHome string, enableCN bool, proxyHTTP string) error {
	if userHome == "" {
		var err error
		userHome, err = os.UserHomeDir()
		if err != nil {
			return err
		}
	}
	switch id {
	case MirrorNPM:
		reg := NPMOfficial
		if enableCN {
			reg = NPMMirrorCN
		}
		return writeNPMRegistry(userHome, reg)
	case MirrorGo:
		target := GoProxyOfficial
		if enableCN {
			target = GoProxyCN
		}
		return writeGoProxy(userHome, target)
	case MirrorPip:
		if enableCN {
			return writePipMirror(userHome, PipMirrorCN)
		}
		return clearPipMirror(userHome)
	case MirrorHomebrew:
		return writeHomebrewMirror(userHome, enableCN)
	case MirrorGitGitHub:
		if enableCN {
			if strings.TrimSpace(proxyHTTP) == "" {
				return fmt.Errorf("请先在「代理」页启动本地代理，或填写有效 HTTP 代理地址")
			}
			return setGitConfig(userHome, "http.https://github.com.proxy", proxyHTTP)
		}
		return unsetGitConfig(userHome, "http.https://github.com.proxy")
	case MirrorGitGlobal:
		if enableCN {
			if strings.TrimSpace(proxyHTTP) == "" {
				return fmt.Errorf("请先在「代理」页启动本地代理，或填写有效 HTTP 代理地址")
			}
			if err := setGitConfig(userHome, "http.proxy", proxyHTTP); err != nil {
				return err
			}
			return setGitConfig(userHome, "https.proxy", proxyHTTP)
		}
		_ = unsetGitConfig(userHome, "http.proxy")
		_ = unsetGitConfig(userHome, "https.proxy")
		return nil
	default:
		return fmt.Errorf("未知镜像配置项: %s", id)
	}
}

func emptyOr(v, fallback string) string {
	if strings.TrimSpace(v) == "" {
		return fallback
	}
	return strings.TrimSpace(v)
}

// --- npm / pnpm (~/.npmrc) ---

func readNPMRegistry(userHome string) string {
	raw, err := os.ReadFile(filepath.Join(userHome, ".npmrc"))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "registry=") {
			return strings.TrimSpace(strings.TrimPrefix(line, "registry="))
		}
	}
	return ""
}

func writeNPMRegistry(userHome, registry string) error {
	path := filepath.Join(userHome, ".npmrc")
	raw, _ := os.ReadFile(path)
	var lines []string
	replaced := false
	for _, line := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "registry=") {
			if !replaced {
				lines = append(lines, "registry="+registry)
				replaced = true
			}
			continue
		}
		if trimmed != "" {
			lines = append(lines, line)
		}
	}
	if !replaced {
		lines = append(lines, "registry="+registry)
	}
	return os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644)
}

// --- Go GOPROXY ---

func readGoProxy() string {
	bin, _ := findToolBinary("go", "", nil)
	if bin == "" {
		return ""
	}
	return quickVersion(bin, "env", "GOPROXY")
}

func writeGoProxy(userHome, proxyVal string) error {
	bin, _ := findToolBinary("go", userHome, goExtraDirs(userHome))
	if bin == "" {
		return fmt.Errorf("未检测到 Go 工具链，无法设置 GOPROXY")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "env", "-w", "GOPROXY="+proxyVal)
	hideWindow(cmd)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("设置 GOPROXY 失败: %s (%w)", strings.TrimSpace(string(out)), err)
	}
	return nil
}

// --- Python pip ---

func pipConfigPath(userHome string) string {
	if runtime.GOOS == "windows" {
		if appData := os.Getenv("APPDATA"); appData != "" && userHome == "" {
			return filepath.Join(appData, "pip", "pip.ini")
		}
		return filepath.Join(userHome, "pip", "pip.ini")
	}
	return filepath.Join(userHome, ".config", "pip", "pip.conf")
}

func readPipIndexURL(userHome string) string {
	paths := []string{pipConfigPath(userHome)}
	if runtime.GOOS == "windows" {
		if appData := os.Getenv("APPDATA"); appData != "" {
			paths = append([]string{filepath.Join(appData, "pip", "pip.ini")}, paths...)
		}
	}
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(raw), "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(strings.ToLower(trimmed), "index-url") {
				if idx := strings.Index(trimmed, "="); idx >= 0 {
					return strings.TrimSpace(trimmed[idx+1:])
				}
			}
		}
	}
	return ""
}

func writePipMirror(userHome, indexURL string) error {
	p := pipConfigPath(userHome)
	if runtime.GOOS == "windows" {
		if defHome, err := os.UserHomeDir(); err == nil && strings.EqualFold(filepath.Clean(userHome), filepath.Clean(defHome)) {
			if appData := os.Getenv("APPDATA"); appData != "" {
				p = filepath.Join(appData, "pip", "pip.ini")
			}
		}
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	host := strings.TrimPrefix(strings.TrimPrefix(indexURL, "https://"), "http://")
	if slash := strings.IndexByte(host, '/'); slash >= 0 {
		host = host[:slash]
	}
	content := fmt.Sprintf("[global]\nindex-url = %s\ntrusted-host = %s\n", indexURL, host)
	return os.WriteFile(p, []byte(content), 0o644)
}

func clearPipMirror(userHome string) error {
	for _, p := range []string{pipConfigPath(userHome), filepath.Join(os.Getenv("APPDATA"), "pip", "pip.ini")} {
		if p == "" {
			continue
		}
		if _, err := os.Stat(p); err == nil {
			_ = os.Remove(p)
		}
	}
	return nil
}

// --- Homebrew mirror ---

func brewProfileFile(userHome string) string {
	if runtime.GOOS == "darwin" {
		return filepath.Join(userHome, ".zprofile")
	}
	if runtime.GOOS == "linux" {
		return filepath.Join(userHome, ".bashrc")
	}
	return filepath.Join(userHome, ".mcore-homebrew-mirror.sh")
}

func readHomebrewMirror(userHome string) string {
	if v := strings.TrimSpace(os.Getenv("HOMEBREW_BOTTLE_DOMAIN")); v != "" {
		return v
	}
	raw, err := os.ReadFile(brewProfileFile(userHome))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if strings.Contains(line, "HOMEBREW_BOTTLE_DOMAIN=") {
			if idx := strings.Index(line, "="); idx >= 0 {
				return strings.Trim(strings.TrimSpace(line[idx+1:]), `"'`)
			}
		}
	}
	return ""
}

func writeHomebrewMirror(userHome string, enableCN bool) error {
	p := brewProfileFile(userHome)
	raw, _ := os.ReadFile(p)
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")

	// Strip existing managed block if present.
	if start := strings.Index(text, brewMarkerBegin); start >= 0 {
		if end := strings.Index(text[start:], brewMarkerEnd); end >= 0 {
			after := start + end + len(brewMarkerEnd)
			text = strings.TrimSpace(text[:start]) + "\n" + strings.TrimSpace(text[after:])
			text = strings.TrimSpace(text)
		}
	}
	if enableCN {
		block := strings.Join([]string{
			brewMarkerBegin,
			fmt.Sprintf(`export HOMEBREW_API_DOMAIN="%s"`, BrewAPICN),
			fmt.Sprintf(`export HOMEBREW_BOTTLE_DOMAIN="%s"`, BrewBottleCN),
			fmt.Sprintf(`export HOMEBREW_BREW_GIT_REMOTE="%s"`, BrewGitRemoteCN),
			fmt.Sprintf(`export HOMEBREW_CORE_GIT_REMOTE="%s"`, BrewCoreRemoteCN),
			brewMarkerEnd,
		}, "\n")
		if text != "" {
			text += "\n\n" + block + "\n"
		} else {
			text = block + "\n"
		}
	} else if text != "" {
		text += "\n"
	}
	return os.WriteFile(p, []byte(text), 0o644)
}

// --- Git proxy helpers ---

func readGitConfig(userHome, key string) string {
	bin, _ := findToolBinary("git", userHome, gitExtraDirs(userHome))
	if bin == "" {
		return ""
	}
	return quickVersion(bin, "config", "--global", "--get", key)
}

func setGitConfig(userHome, key, val string) error {
	bin, _ := findToolBinary("git", userHome, gitExtraDirs(userHome))
	if bin == "" {
		return fmt.Errorf("未检测到 Git，请先安装 Git 或将其加入 PATH")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "config", "--global", key, val)
	hideWindow(cmd)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("写入 git config 失败: %s (%w)", strings.TrimSpace(string(out)), err)
	}
	return nil
}

func unsetGitConfig(userHome, key string) error {
	bin, _ := findToolBinary("git", userHome, gitExtraDirs(userHome))
	if bin == "" {
		return fmt.Errorf("未检测到 Git")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "config", "--global", "--unset-all", key)
	hideWindow(cmd)
	_ = cmd.Run() // exit code 5 when key not set is harmless
	return nil
}
