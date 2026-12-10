package devtools

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// ToolID identifies a developer toolchain package.
type ToolID string

const (
	ToolGit    ToolID = "git"
	ToolNode   ToolID = "node"
	ToolPnpm   ToolID = "pnpm"
	ToolBrew   ToolID = "brew"
	ToolGo     ToolID = "go"
	ToolPython ToolID = "python"
	ToolScoop  ToolID = "scoop"
)

// AllTools returns the ordered list of developer tools monitored by MCore.
func AllTools() []ToolID {
	if runtime.GOOS == "windows" {
		return []ToolID{ToolGit, ToolNode, ToolPnpm, ToolGo, ToolPython, ToolScoop, ToolBrew}
	}
	return []ToolID{ToolGit, ToolNode, ToolPnpm, ToolBrew, ToolGo, ToolPython}
}

// ToolStatus describes detection state for a developer tool.
type ToolStatus struct {
	ID          ToolID
	Name        string
	Description string
	Installed   bool
	InPATH      bool
	BinaryPath  string
	Version     string
	InstallCmd  string
	PlatformNA  bool // true when tool is native to another OS (e.g. brew on Windows)
	Note        string
}

// DetectAll probes all supported developer tools and returns their status snapshot.
func DetectAll(userHome string) []ToolStatus {
	if userHome == "" {
		userHome, _ = os.UserHomeDir()
	}
	ids := AllTools()
	results := make([]ToolStatus, len(ids))
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Add(1)
		go func(idx int, tid ToolID) {
			defer wg.Done()
			results[idx] = DetectOne(tid, userHome)
		}(i, id)
	}
	wg.Wait()
	return results
}

// DetectOne checks binary presence, PATH registration, and version for a single dev tool.
func DetectOne(id ToolID, userHome string) ToolStatus {
	if userHome == "" {
		userHome, _ = os.UserHomeDir()
	}
	st := ToolStatus{ID: id}
	switch id {
	case ToolGit:
		st.Name = "Git"
		st.Description = "分布式版本控制系统"
		if runtime.GOOS == "windows" {
			st.InstallCmd = "winget install -e --id Git.Git"
		} else if runtime.GOOS == "darwin" {
			st.InstallCmd = "brew install git"
		} else {
			st.InstallCmd = "sudo apt install -y git"
		}
		bin, inPath := findToolBinary("git", userHome, gitExtraDirs(userHome))
		if bin != "" {
			st.Installed = true
			st.InPATH = inPath
			st.BinaryPath = bin
			st.Version = quickVersion(bin, "--version")
		}
	case ToolNode:
		st.Name = "Node.js / npm"
		st.Description = "JavaScript 运行时与包管理器（codex / claude / ego-lite 依赖）"
		if runtime.GOOS == "windows" {
			st.InstallCmd = "winget install -e --id OpenJS.NodeJS.LTS"
		} else if runtime.GOOS == "darwin" {
			st.InstallCmd = "brew install node"
		} else {
			st.InstallCmd = "curl -fsSL https://fnm.vercel.app/install | bash && fnm install --lts"
		}
		bin, inPath := findToolBinary("node", userHome, nodeExtraDirs(userHome))
		if bin != "" {
			st.Installed = true
			st.InPATH = inPath
			st.BinaryPath = bin
			st.Version = quickVersion(bin, "-v")
		}
	case ToolPnpm:
		st.Name = "pnpm"
		st.Description = "高速磁盘友好 Node 包管理器"
		st.InstallCmd = "npm install -g pnpm"
		bin, inPath := findToolBinary("pnpm", userHome, nodeExtraDirs(userHome))
		if bin != "" {
			st.Installed = true
			st.InPATH = inPath
			st.BinaryPath = bin
			st.Version = quickVersion(bin, "-v")
		}
	case ToolBrew:
		st.Name = "Homebrew (brew)"
		st.Description = "macOS / Linux 开发者包管理器（支持清华/中科大镜像一键安装）"
		if runtime.GOOS == "windows" {
			st.PlatformNA = true
			st.Note = "Homebrew 原生仅支持 macOS / Linux / WSL；Windows 推荐使用内置 Winget 或 Scoop"
			st.InstallCmd = "wsl bash -c \"export HOMEBREW_BREW_GIT_REMOTE=https://mirrors.tuna.tsinghua.edu.cn/git/homebrew/brew.git && /bin/bash -c \\\"$(curl -fsSL https://mirrors.tuna.tsinghua.edu.cn/git/homebrew/install.git/raw/HEAD/install.sh)\\\"\""
		} else {
			st.InstallCmd = "HOMEBREW_BREW_GIT_REMOTE=https://mirrors.tuna.tsinghua.edu.cn/git/homebrew/brew.git /bin/bash -c \"$(curl -fsSL https://raw.githubusercontent.com/Homebrew/install/HEAD/install.sh)\""
		}
		bin, inPath := findToolBinary("brew", userHome, []string{"/opt/homebrew/bin", "/usr/local/bin", "/home/linuxbrew/.linuxbrew/bin"})
		if bin != "" {
			st.Installed = true
			st.InPATH = inPath
			st.BinaryPath = bin
			st.Version = quickVersion(bin, "--version")
			st.PlatformNA = false
		}
	case ToolGo:
		st.Name = "Go"
		st.Description = "Go 语言工具链"
		if runtime.GOOS == "windows" {
			st.InstallCmd = "winget install -e --id GoLang.Go"
		} else if runtime.GOOS == "darwin" {
			st.InstallCmd = "brew install go"
		} else {
			st.InstallCmd = "sudo apt install -y golang-go"
		}
		bin, inPath := findToolBinary("go", userHome, goExtraDirs(userHome))
		if bin != "" {
			st.Installed = true
			st.InPATH = inPath
			st.BinaryPath = bin
			st.Version = quickVersion(bin, "version")
		}
	case ToolPython:
		st.Name = "Python"
		st.Description = "Python 运行环境与 pip"
		if runtime.GOOS == "windows" {
			st.InstallCmd = "winget install -e --id Python.Python.3.12"
		} else if runtime.GOOS == "darwin" {
			st.InstallCmd = "brew install python"
		} else {
			st.InstallCmd = "sudo apt install -y python3 python3-pip"
		}
		bin, inPath := findToolBinary("python3", userHome, nil)
		if bin == "" {
			bin, inPath = findToolBinary("python", userHome, nil)
		}
		if bin != "" {
			// Skip Windows Store alias stub if --version fails.
			if ver := quickVersion(bin, "--version"); ver != "" && strings.Contains(strings.ToLower(ver), "python") {
				st.Installed = true
				st.InPATH = inPath
				st.BinaryPath = bin
				st.Version = ver
			}
		}
	case ToolScoop:
		st.Name = "Scoop (Windows)"
		st.Description = "Windows 绿色命令行包管理器（Windows 版 Homebrew）"
		st.InstallCmd = "irm get.scoop.sh | iex"
		bin, inPath := findToolBinary("scoop", userHome, []string{filepath.Join(userHome, "scoop", "shims")})
		if bin != "" {
			st.Installed = true
			st.InPATH = inPath
			st.BinaryPath = bin
			st.Version = "已就绪"
		}
	}
	return st
}

// Install runs one-click installation for the requested dev tool, optionally using proxyEnv.
func Install(ctx context.Context, id ToolID, proxyEnv []string, onLine func(string)) error {
	emit := func(s string) {
		if onLine != nil {
			onLine(s)
		}
	}
	var cmd *exec.Cmd
	switch id {
	case ToolGit:
		if runtime.GOOS == "windows" {
			if _, err := exec.LookPath("winget"); err != nil {
				return fmt.Errorf("未检测到 winget，请前往 https://git-scm.com/download/win 下载安装")
			}
			emit("执行: winget install -e --id Git.Git")
			cmd = exec.CommandContext(ctx, "winget", "install", "-e", "--id", "Git.Git", "--accept-package-agreements", "--accept-source-agreements")
		} else if runtime.GOOS == "darwin" {
			emit("执行: brew install git")
			cmd = exec.CommandContext(ctx, "brew", "install", "git")
		} else {
			return fmt.Errorf("请在终端执行: sudo apt install -y git")
		}
	case ToolNode:
		if runtime.GOOS == "windows" {
			if _, err := exec.LookPath("winget"); err != nil {
				return fmt.Errorf("未检测到 winget，请前往 https://nodejs.org/ 下载 LTS 安装包")
			}
			emit("执行: winget install -e --id OpenJS.NodeJS.LTS")
			cmd = exec.CommandContext(ctx, "winget", "install", "-e", "--id", "OpenJS.NodeJS.LTS", "--accept-package-agreements", "--accept-source-agreements")
		} else if runtime.GOOS == "darwin" {
			emit("执行: brew install node")
			cmd = exec.CommandContext(ctx, "brew", "install", "node")
		} else {
			return fmt.Errorf("请在终端安装 Node.js LTS（如 fnm / nvm）")
		}
	case ToolPnpm:
		emit("执行: npm install -g pnpm")
		cmd = shellCmd(ctx, "npm", "install", "-g", "pnpm")
	case ToolGo:
		if runtime.GOOS == "windows" {
			if _, err := exec.LookPath("winget"); err != nil {
				return fmt.Errorf("未检测到 winget，请前往 https://go.dev/dl/ 下载安装")
			}
			emit("执行: winget install -e --id GoLang.Go")
			cmd = exec.CommandContext(ctx, "winget", "install", "-e", "--id", "GoLang.Go", "--accept-package-agreements", "--accept-source-agreements")
		} else if runtime.GOOS == "darwin" {
			emit("执行: brew install go")
			cmd = exec.CommandContext(ctx, "brew", "install", "go")
		} else {
			return fmt.Errorf("请前往 https://go.dev/dl/ 安装 Go")
		}
	case ToolPython:
		if runtime.GOOS == "windows" {
			if _, err := exec.LookPath("winget"); err != nil {
				return fmt.Errorf("未检测到 winget，请前往 https://www.python.org/downloads/ 下载安装")
			}
			emit("执行: winget install -e --id Python.Python.3.12")
			cmd = exec.CommandContext(ctx, "winget", "install", "-e", "--id", "Python.Python.3.12", "--accept-package-agreements", "--accept-source-agreements")
		} else if runtime.GOOS == "darwin" {
			emit("执行: brew install python")
			cmd = exec.CommandContext(ctx, "brew", "install", "python")
		} else {
			return fmt.Errorf("请在终端执行: sudo apt install -y python3 python3-pip")
		}
	case ToolScoop:
		if runtime.GOOS != "windows" {
			return fmt.Errorf("Scoop 仅适用于 Windows")
		}
		emit("执行: irm get.scoop.sh | iex")
		shell := "powershell"
		if _, err := exec.LookPath("pwsh"); err == nil {
			shell = "pwsh"
		}
		cmd = exec.CommandContext(ctx, shell, "-NoProfile", "-ExecutionPolicy", "Bypass", "-Command", "Set-ExecutionPolicy -ExecutionPolicy RemoteSigned -Scope CurrentUser -Force; irm get.scoop.sh | iex")
	case ToolBrew:
		if runtime.GOOS == "windows" {
			return fmt.Errorf("Windows 原生不支持 Homebrew；请改用「Scoop」或 Winget，或在 WSL 中安装 Homebrew")
		}
		emit("执行 Homebrew 清华镜像加速安装脚本…")
		script := `export HOMEBREW_BREW_GIT_REMOTE="https://mirrors.tuna.tsinghua.edu.cn/git/homebrew/brew.git"
export HOMEBREW_CORE_GIT_REMOTE="https://mirrors.tuna.tsinghua.edu.cn/git/homebrew/homebrew-core.git"
export HOMEBREW_API_DOMAIN="https://mirrors.tuna.tsinghua.edu.cn/homebrew-bottles/api"
export HOMEBREW_BOTTLE_DOMAIN="https://mirrors.tuna.tsinghua.edu.cn/homebrew-bottles"
NONINTERACTIVE=1 /bin/bash -c "$(curl -fsSL https://raw.githubusercontent.com/Homebrew/install/HEAD/install.sh)"`
		cmd = exec.CommandContext(ctx, "bash", "-lc", script)
	default:
		return fmt.Errorf("不支持的工具: %s", id)
	}

	env := append([]string(nil), os.Environ()...)
	if len(proxyEnv) > 0 {
		emit("已自动注入 MCore 本地代理环境变量加速下载")
		env = append(env, proxyEnv...)
	}
	cmd.Env = env
	hideWindow(cmd)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动安装命令失败: %w", err)
	}

	var wg sync.WaitGroup
	stream := func(r io.Reader) {
		defer wg.Done()
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 0, 16*1024), 512*1024)
		for sc.Scan() {
			if line := strings.TrimSpace(sc.Text()); line != "" {
				emit(line)
			}
		}
	}
	wg.Add(2)
	go stream(stdout)
	go stream(stderr)
	waitErr := cmd.Wait()
	wg.Wait()
	if waitErr != nil {
		return fmt.Errorf("安装 %s 失败: %w", id, waitErr)
	}
	emit(fmt.Sprintf("✓ %s 安装完成", id))
	return nil
}

func shellCmd(ctx context.Context, name string, args ...string) *exec.Cmd {
	if runtime.GOOS == "windows" {
		return exec.CommandContext(ctx, "cmd", append([]string{"/C", name}, args...)...)
	}
	return exec.CommandContext(ctx, name, args...)
}

func quickVersion(bin string, args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" && (strings.HasSuffix(strings.ToLower(bin), ".cmd") || strings.HasSuffix(strings.ToLower(bin), ".bat")) {
		cmd = exec.CommandContext(ctx, "cmd", append([]string{"/C", bin}, args...)...)
	} else {
		cmd = exec.CommandContext(ctx, bin, args...)
	}
	hideWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(strings.Split(strings.TrimSpace(string(out)), "\n")[0])
	if len(line) > 48 {
		line = line[:48]
	}
	return line
}

func findToolBinary(name, userHome string, extra []string) (bin string, inPATH bool) {
	if p, err := exec.LookPath(name); err == nil && p != "" {
		return p, true
	}
	// Check live User/Machine PATH on Windows (may have been added after app started).
	regDirs := livePathDirs()
	if p := searchInDirs(name, regDirs); p != "" {
		return p, true
	}
	if p := searchInDirs(name, extra); p != "" {
		return p, false
	}
	return "", false
}

func searchInDirs(name string, dirs []string) string {
	exts := []string{""}
	if runtime.GOOS == "windows" {
		exts = []string{".exe", ".cmd", ".ps1", ".bat"}
	}
	seen := map[string]bool{}
	for _, d := range dirs {
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		key := strings.ToLower(filepath.Clean(d))
		if seen[key] {
			continue
		}
		seen[key] = true
		for _, ext := range exts {
			cand := filepath.Join(d, name+ext)
			if info, err := os.Stat(cand); err == nil && !info.IsDir() {
				return cand
			}
		}
	}
	return ""
}

func gitExtraDirs(userHome string) []string {
	if runtime.GOOS != "windows" {
		return []string{"/opt/homebrew/bin", "/usr/local/bin", "/usr/bin"}
	}
	dirs := []string{
		`C:\Program Files\Git\cmd`,
		`C:\Program Files (x86)\Git\cmd`,
		filepath.Join(userHome, "scoop", "shims"),
		filepath.Join(userHome, ".workbuddy", "vendor", "PortableGit", "cmd"),
	}
	// Scan Fork's bundled git versions dynamically if present.
	forkRoot := filepath.Join(userHome, "AppData", "Local", "Fork", "git")
	if ents, err := os.ReadDir(forkRoot); err == nil {
		for i := len(ents) - 1; i >= 0; i-- {
			if ents[i].IsDir() {
				dirs = append(dirs, filepath.Join(forkRoot, ents[i].Name(), "cmd"))
			}
		}
	}
	return dirs
}

func nodeExtraDirs(userHome string) []string {
	if runtime.GOOS != "windows" {
		return []string{"/opt/homebrew/bin", "/usr/local/bin", filepath.Join(userHome, ".volta", "bin"), filepath.Join(userHome, ".nvm")}
	}
	return []string{
		`C:\Program Files\nodejs`,
		filepath.Join(userHome, "AppData", "Roaming", "npm"),
		filepath.Join(userHome, "AppData", "Local", "pnpm"),
		filepath.Join(userHome, "scoop", "shims"),
		filepath.Join(userHome, ".volta", "bin"),
	}
}

func goExtraDirs(userHome string) []string {
	if runtime.GOOS != "windows" {
		return []string{"/usr/local/go/bin", "/opt/homebrew/bin", filepath.Join(userHome, "go", "bin")}
	}
	dirs := []string{`C:\Program Files\Go\bin`}
	sdkRoot := filepath.Join(userHome, "sdk")
	if ents, err := os.ReadDir(sdkRoot); err == nil {
		for i := len(ents) - 1; i >= 0; i-- {
			if ents[i].IsDir() && strings.HasPrefix(ents[i].Name(), "go") {
				dirs = append(dirs, filepath.Join(sdkRoot, ents[i].Name(), "bin"))
			}
		}
	}
	return dirs
}
