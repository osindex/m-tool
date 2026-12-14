package proxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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

// PluginManifest describes an external proxy engine plugin placed in <plugins>/<name>/plugin.json.
//
// Plugin CLI contract:
//  1. <binary> parse --file <path>
//     Writes JSON to stdout: {"preferred":"optional-node-name","source_kind":"optional","nodes":[{name,region,isp,protocol,host,port,method}]}
//     (A raw JSON array of nodes is also accepted.)
//  2. <binary> start --file <path> --node <name> --socks <addr> --http <addr> [--remote-dns <dns>]
//     Starts local SOCKS5/HTTP listeners and prints a line starting with "READY" to stdout once listening.
//     MCore terminates the process when stopping or switching nodes.
//  3. <binary> probe --file <path> --node <name> [--url <probeURL>]
//     Writes JSON to stdout: {"ok":true,"millis":120,"status":204,"error":""}
type PluginManifest struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Version       string   `json:"version,omitempty"`
	Description   string   `json:"description,omitempty"`
	Binary        string   `json:"binary"`
	BinaryWindows string   `json:"binary_windows,omitempty"`
	BinaryDarwin  string   `json:"binary_darwin,omitempty"`
	BinaryLinux   string   `json:"binary_linux,omitempty"`
	Extensions    []string `json:"extensions,omitempty"`
}

// Plugin represents a discovered, runnable external proxy protocol plugin.
type Plugin struct {
	Manifest   PluginManifest
	Dir        string
	BinaryPath string
}

// PluginDirs returns the ordered directories scanned for external proxy plugins.
func PluginDirs(homeDir string) []string {
	exe, _ := os.Executable()
	cwd, _ := os.Getwd()
	return pluginDirsFor(homeDir, exe, cwd)
}

func pluginDirsFor(homeDir, exePath, cwd string) []string {
	var candidates []string
	if strings.TrimSpace(homeDir) != "" {
		candidates = append(candidates, filepath.Join(homeDir, "plugins"))
	}
	if strings.TrimSpace(exePath) != "" {
		exeDir := filepath.Dir(exePath)
		candidates = append(candidates, filepath.Join(exeDir, "plugins"))
		// macOS .app bundle stores bundled binaries/assets in Contents/Resources/plugins
		// while the executable lives in Contents/MacOS/<name>.
		if strings.EqualFold(filepath.Base(exeDir), "MacOS") {
			candidates = append(candidates, filepath.Join(exeDir, "..", "Resources", "plugins"))
		}
	}
	if strings.TrimSpace(cwd) != "" {
		candidates = append(candidates, filepath.Join(cwd, "plugins"))
	}

	seen := map[string]bool{}
	var out []string
	for _, c := range candidates {
		abs, err := filepath.Abs(c)
		if err != nil {
			continue
		}
		key := strings.ToLower(filepath.Clean(abs))
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, abs)
	}
	return out
}

// PrimaryPluginsDir returns the preferred directory where users can drop plugin folders.
func PrimaryPluginsDir(homeDir string) string {
	if exe, err := os.Executable(); err == nil && exe != "" {
		exeDir := filepath.Dir(exe)
		// Portable mode: if <exeDir>/plugins exists or <exeDir>/data exists, prefer <exeDir>/plugins.
		if info, err := os.Stat(filepath.Join(exeDir, "plugins")); err == nil && info.IsDir() {
			return filepath.Join(exeDir, "plugins")
		}
		if info, err := os.Stat(filepath.Join(exeDir, "data")); err == nil && info.IsDir() {
			return filepath.Join(exeDir, "plugins")
		}
	}
	if strings.TrimSpace(homeDir) != "" {
		return filepath.Join(homeDir, "plugins")
	}
	return "plugins"
}

// DiscoverPlugins loads all valid plugin.json manifests from PluginDirs(homeDir).
func DiscoverPlugins(homeDir string) []Plugin {
	dirs := PluginDirs(homeDir)
	seenID := map[string]bool{}
	var plugins []Plugin

	for _, root := range dirs {
		ents, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, de := range ents {
			if !de.IsDir() {
				continue
			}
			pDir := filepath.Join(root, de.Name())
			manifestPath := filepath.Join(pDir, "plugin.json")
			raw, err := os.ReadFile(manifestPath)
			if err != nil {
				continue
			}
			var m PluginManifest
			if err := json.Unmarshal(raw, &m); err != nil {
				continue
			}
			m.ID = strings.TrimSpace(m.ID)
			if m.ID == "" {
				m.ID = de.Name()
			}
			if seenID[strings.ToLower(m.ID)] {
				continue
			}
			binPath := resolvePluginBinary(pDir, m)
			if binPath == "" {
				continue
			}
			if m.Name == "" {
				m.Name = m.ID
			}
			for i, ext := range m.Extensions {
				ext = strings.ToLower(strings.TrimSpace(ext))
				if ext != "" && !strings.HasPrefix(ext, ".") {
					ext = "." + ext
				}
				m.Extensions[i] = ext
			}
			seenID[strings.ToLower(m.ID)] = true
			plugins = append(plugins, Plugin{
				Manifest:   m,
				Dir:        pDir,
				BinaryPath: binPath,
			})
		}
	}

	sort.Slice(plugins, func(i, j int) bool {
		return strings.ToLower(plugins[i].Manifest.Name) < strings.ToLower(plugins[j].Manifest.Name)
	})
	return plugins
}

func resolvePluginBinary(dir string, m PluginManifest) string {
	var names []string
	switch runtime.GOOS {
	case "windows":
		if m.BinaryWindows != "" {
			names = append(names, m.BinaryWindows)
		}
		if m.Binary != "" {
			names = append(names, m.Binary)
			if !strings.HasSuffix(strings.ToLower(m.Binary), ".exe") {
				names = append(names, m.Binary+".exe")
			}
		}
	case "darwin":
		if m.BinaryDarwin != "" {
			names = append(names, m.BinaryDarwin)
		}
		if m.Binary != "" {
			names = append(names, m.Binary)
			names = append(names, strings.TrimSuffix(m.Binary, ".exe"))
		}
	default:
		if m.BinaryLinux != "" {
			names = append(names, m.BinaryLinux)
		}
		if m.Binary != "" {
			names = append(names, m.Binary)
			names = append(names, strings.TrimSuffix(m.Binary, ".exe"))
		}
	}

	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		candidate := name
		if !filepath.IsAbs(candidate) {
			candidate = filepath.Join(dir, name)
		}
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate
		}
	}
	return ""
}

// MatchesExtension reports whether a plugin handles the given file extension.
func (p Plugin) MatchesExtension(ext string) bool {
	if len(p.Manifest.Extensions) == 0 {
		return true
	}
	ext = strings.ToLower(strings.TrimSpace(ext))
	return slices.Contains(p.Manifest.Extensions, ext)
}

type pluginParseOutput struct {
	Preferred  string `json:"preferred"`
	SourceKind string `json:"source_kind"`
	Nodes      []Node `json:"nodes"`
}

// ParseFile invokes `<plugin> parse --file <path>` with a bounded timeout.
func (p Plugin) ParseFile(ctx context.Context, path string) ([]Node, string, string, error) {
	pctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	cmd := exec.CommandContext(pctx, p.BinaryPath, "parse", "--file", path)
	hideSubprocessWindow(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, "", "", fmt.Errorf("插件 %s 解析失败: %s", p.Manifest.Name, msg)
	}

	raw := bytes.TrimSpace(stdout.Bytes())
	if len(raw) == 0 {
		return nil, "", "", fmt.Errorf("插件 %s 返回空节点列表", p.Manifest.Name)
	}

	var out pluginParseOutput
	if raw[0] == '[' {
		if err := json.Unmarshal(raw, &out.Nodes); err != nil {
			return nil, "", "", fmt.Errorf("插件 %s 输出 JSON 无效: %w", p.Manifest.Name, err)
		}
	} else {
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, "", "", fmt.Errorf("插件 %s 输出 JSON 无效: %w", p.Manifest.Name, err)
		}
	}
	if len(out.Nodes) == 0 {
		return nil, "", "", fmt.Errorf("插件 %s 未解析出可用节点", p.Manifest.Name)
	}
	kind := strings.TrimSpace(out.SourceKind)
	if kind == "" {
		kind = "plugin:" + p.Manifest.ID
	}
	return out.Nodes, strings.TrimSpace(out.Preferred), kind, nil
}

type pluginProbeOutput struct {
	OK     bool   `json:"ok"`
	Millis int64  `json:"millis"`
	Status int    `json:"status"`
	Error  string `json:"error"`
}

// ProbeNode invokes `<plugin> probe --file <path> --node <name> [--url <url>]`.
func (p Plugin) ProbeNode(ctx context.Context, filePath, nodeName, probeURL string) (time.Duration, int, error) {
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	args := []string{"probe", "--file", filePath, "--node", nodeName}
	if strings.TrimSpace(probeURL) != "" {
		args = append(args, "--url", probeURL)
	}
	cmd := exec.CommandContext(pctx, p.BinaryPath, args...)
	hideSubprocessWindow(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return 0, 0, fmt.Errorf("插件测速失败: %s", msg)
	}
	var out pluginProbeOutput
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &out); err != nil {
		return 0, 0, fmt.Errorf("插件测速输出无效: %w", err)
	}
	dur := time.Duration(out.Millis) * time.Millisecond
	if !out.OK {
		if strings.TrimSpace(out.Error) != "" {
			return dur, out.Status, fmt.Errorf("%s", out.Error)
		}
		return dur, out.Status, fmt.Errorf("节点不可达")
	}
	return dur, out.Status, nil
}

// RunGateway spawns `<plugin> start ...`, waits for the READY signal, streams logs,
// and cleanly kills the subprocess when ctx is cancelled.
func (p Plugin) RunGateway(
	ctx context.Context,
	filePath, nodeName, socksAddr, httpAddr, remoteDNS string,
	onReady func(),
	onLog func(string),
) error {
	args := []string{
		"start",
		"--file", filePath,
		"--node", nodeName,
		"--socks", socksAddr,
		"--http", httpAddr,
	}
	if strings.TrimSpace(remoteDNS) != "" {
		args = append(args, "--remote-dns", strings.TrimSpace(remoteDNS))
	}

	cmd := exec.Command(p.BinaryPath, args...)
	hideSubprocessWindow(cmd)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动代理插件 %s 失败: %w", p.Manifest.Name, err)
	}

	var readyOnce sync.Once
	signalReady := func() {
		readyOnce.Do(func() {
			if onReady != nil {
				onReady()
			}
		})
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			if strings.HasPrefix(line, "READY") {
				signalReady()
				continue
			}
			if onLog != nil {
				onLog("[" + p.Manifest.ID + "] " + line)
			}
		}
	}()
	go func() {
		defer wg.Done()
		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line != "" && onLog != nil {
				onLog("[" + p.Manifest.ID + "] " + line)
			}
		}
	}()

	doneWatch := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			killSubprocess(cmd)
		case <-doneWatch:
		}
	}()

	waitErr := cmd.Wait()
	close(doneWatch)
	wg.Wait()
	if ctx.Err() != nil {
		return nil
	}
	return waitErr
}
