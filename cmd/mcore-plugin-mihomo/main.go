package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: mcore-plugin-mihomo <parse|start|probe> [flags]")
		os.Exit(2)
	}
	switch os.Args[1] {
	case "parse":
		os.Exit(cmdParse(os.Args[2:]))
	case "start":
		os.Exit(cmdStart(os.Args[2:]))
	case "probe":
		os.Exit(cmdProbe(os.Args[2:]))
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n", os.Args[1])
		os.Exit(2)
	}
}

func cmdParse(args []string) int {
	fs := flag.NewFlagSet("parse", flag.ContinueOnError)
	filePath := fs.String("file", "", "proxy file path")
	if err := fs.Parse(args); err != nil || strings.TrimSpace(*filePath) == "" {
		fmt.Fprintln(os.Stderr, "missing --file")
		return 2
	}
	items, kind, err := parseSourceFile(*filePath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		return 1
	}
	nodes := make([]MCoreNode, 0, len(items))
	for _, it := range items {
		nodes = append(nodes, it.Node)
	}
	out := struct {
		Preferred  string      `json:"preferred"`
		SourceKind string      `json:"source_kind"`
		Nodes      []MCoreNode `json:"nodes"`
	}{
		Preferred:  nodes[0].Name,
		SourceKind: kind,
		Nodes:      nodes,
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(out)
	return 0
}

func cmdStart(args []string) int {
	fs := flag.NewFlagSet("start", flag.ContinueOnError)
	filePath := fs.String("file", "", "proxy file path")
	nodeName := fs.String("node", "", "target node name")
	socksAddr := fs.String("socks", "127.0.0.1:10808", "local SOCKS5 listen address")
	httpAddr := fs.String("http", "127.0.0.1:10809", "local HTTP listen address")
	remoteDNS := fs.String("remote-dns", "", "optional remote DNS")
	if err := fs.Parse(args); err != nil || strings.TrimSpace(*filePath) == "" {
		fmt.Fprintln(os.Stderr, "missing --file")
		return 2
	}

	selected, err := selectProxy(*filePath, *nodeName)
	if err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		return 1
	}
	mihomoBin, err := findMihomoBinary()
	if err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		return 1
	}

	tmpDir, cfgPath, err := writeRuntimeConfig(selected, *socksAddr, *httpAddr, *remoteDNS)
	if err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		return 1
	}
	defer os.RemoveAll(tmpDir)

	cmd := exec.Command(mihomoBin, "-d", tmpDir, "-f", cfgPath)
	hideSubprocess(cmd)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		return 1
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		return 1
	}
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "启动 mihomo 失败: %v\n", err)
		return 1
	}

	go forwardLogs(stdout, os.Stdout)
	go forwardLogs(stderr, os.Stderr)

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	doneCh := make(chan error, 1)
	go func() {
		doneCh <- cmd.Wait()
	}()

	// Wait for local listeners to accept connections before signalling READY to MCore.
	readyCtx, readyCancel := context.WithTimeout(context.Background(), 8*time.Second)
	errReady := waitListenersReady(readyCtx, *socksAddr, *httpAddr, doneCh)
	readyCancel()
	if errReady != nil {
		killProcessTree(cmd)
		fmt.Fprintln(os.Stderr, errReady.Error())
		return 1
	}
	fmt.Println("READY")

	select {
	case <-sigCh:
		killProcessTree(cmd)
		return 0
	case err := <-doneCh:
		if err != nil {
			fmt.Fprintf(os.Stderr, "mihomo 异常退出: %v\n", err)
			return 1
		}
		return 0
	}
}

func cmdProbe(args []string) int {
	fs := flag.NewFlagSet("probe", flag.ContinueOnError)
	filePath := fs.String("file", "", "proxy file path")
	nodeName := fs.String("node", "", "target node name")
	probeURL := fs.String("url", "https://www.gstatic.com/generate_204", "probe URL")
	if err := fs.Parse(args); err != nil || strings.TrimSpace(*filePath) == "" {
		writeProbeResult(false, 0, 0, "missing --file")
		return 0
	}

	selected, err := selectProxy(*filePath, *nodeName)
	if err != nil {
		writeProbeResult(false, 0, 0, err.Error())
		return 0
	}
	mihomoBin, err := findMihomoBinary()
	if err != nil {
		writeProbeResult(false, 0, 0, err.Error())
		return 0
	}

	httpAddr, err := allocFreeLoopbackAddr()
	if err != nil {
		writeProbeResult(false, 0, 0, err.Error())
		return 0
	}
	socksAddr, err := allocFreeLoopbackAddr()
	if err != nil {
		writeProbeResult(false, 0, 0, err.Error())
		return 0
	}

	tmpDir, cfgPath, err := writeRuntimeConfig(selected, socksAddr, httpAddr, "")
	if err != nil {
		writeProbeResult(false, 0, 0, err.Error())
		return 0
	}
	defer os.RemoveAll(tmpDir)

	cmd := exec.Command(mihomoBin, "-d", tmpDir, "-f", cfgPath)
	hideSubprocess(cmd)
	var logBuf strings.Builder
	cmd.Stdout = &logBuf
	cmd.Stderr = &logBuf
	if err := cmd.Start(); err != nil {
		writeProbeResult(false, 0, 0, "启动 mihomo 失败: "+err.Error())
		return 0
	}
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	stopSig := make(chan struct{})
	go func() {
		select {
		case <-sigCh:
			killProcessTree(cmd)
		case <-stopSig:
		}
	}()
	defer func() {
		signal.Stop(sigCh)
		close(stopSig)
		killProcessTree(cmd)
	}()

	doneCh := make(chan error, 1)
	go func() { doneCh <- cmd.Wait() }()

	waitCtx, waitCancel := context.WithTimeout(context.Background(), 5*time.Second)
	errReady := waitListenersReady(waitCtx, socksAddr, httpAddr, doneCh)
	waitCancel()
	if errReady != nil {
		detail := strings.TrimSpace(logBuf.String())
		if detail != "" {
			writeProbeResult(false, 0, 0, errReady.Error()+": "+detail)
		} else {
			writeProbeResult(false, 0, 0, errReady.Error())
		}
		return 0
	}

	proxyURL, _ := url.Parse("http://" + httpAddr)
	tr := &http.Transport{
		Proxy:               http.ProxyURL(proxyURL),
		DisableKeepAlives:   true,
		TLSHandshakeTimeout: 6 * time.Second,
	}
	client := &http.Client{
		Transport: tr,
		Timeout:   7 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	target := strings.TrimSpace(*probeURL)
	if target == "" {
		target = "https://www.gstatic.com/generate_204"
	}

	start := time.Now()
	resp, err := client.Get(target)
	elapsed := time.Since(start).Milliseconds()
	if err != nil {
		writeProbeResult(false, elapsed, 0, err.Error())
		return 0
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
	_ = resp.Body.Close()
	if elapsed < 1 {
		elapsed = 1
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		writeProbeResult(false, elapsed, resp.StatusCode, fmt.Sprintf("HTTP %d", resp.StatusCode))
		return 0
	}
	writeProbeResult(true, elapsed, resp.StatusCode, "")
	return 0
}

func writeProbeResult(ok bool, millis int64, status int, errMsg string) {
	_ = json.NewEncoder(os.Stdout).Encode(struct {
		OK     bool   `json:"ok"`
		Millis int64  `json:"millis"`
		Status int    `json:"status"`
		Error  string `json:"error"`
	}{
		OK:     ok,
		Millis: millis,
		Status: status,
		Error:  errMsg,
	})
}

func selectProxy(filePath, nodeName string) (ParsedProxy, error) {
	items, _, err := parseSourceFile(filePath)
	if err != nil {
		return ParsedProxy{}, err
	}
	nodeName = strings.TrimSpace(nodeName)
	if nodeName == "" {
		return items[0], nil
	}
	for _, it := range items {
		if it.Node.Name == nodeName {
			return it, nil
		}
	}
	for _, it := range items {
		if strings.EqualFold(it.Node.Name, nodeName) {
			return it, nil
		}
	}
	return ParsedProxy{}, fmt.Errorf("未找到节点 %q", nodeName)
}

func findMihomoBinary() (string, error) {
	if envBin := strings.TrimSpace(os.Getenv("MCORE_MIHOMO_BIN")); envBin != "" {
		if info, err := os.Stat(envBin); err == nil && !info.IsDir() {
			return envBin, nil
		}
	}
	exeName := "mihomo"
	if runtime.GOOS == "windows" {
		exeName = "mihomo.exe"
	}
	if exe, err := os.Executable(); err == nil && exe != "" {
		near := filepath.Join(filepath.Dir(exe), exeName)
		if info, err := os.Stat(near); err == nil && !info.IsDir() {
			return near, nil
		}
	}
	for _, name := range []string{"mihomo", "clash-meta", "clash"} {
		if p, err := exec.LookPath(name); err == nil && p != "" {
			return p, nil
		}
	}
	home, homeErr := os.UserHomeDir()
	var cands []string
	if homeErr == nil && home != "" && filepath.IsAbs(home) {
		if runtime.GOOS == "windows" {
			cands = append(cands,
				filepath.Join(home, ".mcore", "bin", "mihomo.exe"),
				filepath.Join(home, ".mcore", "plugins", "mihomo", "mihomo.exe"),
			)
		} else {
			cands = append(cands,
				filepath.Join(home, ".mcore", "bin", "mihomo"),
				filepath.Join(home, ".mcore", "plugins", "mihomo", "mihomo"),
				filepath.Join(home, "Library", "Application Support", "MCore", "plugins", "mihomo", "mihomo"),
			)
		}
	}
	if runtime.GOOS != "windows" {
		cands = append(cands, "/opt/homebrew/bin/mihomo", "/usr/local/bin/mihomo")
	}
	for _, c := range cands {
		if c == "" {
			continue
		}
		if info, err := os.Stat(c); err == nil && !info.IsDir() {
			return c, nil
		}
	}
	if runtime.GOOS == "darwin" {
		return "", fmt.Errorf("未找到 mihomo 内核（请执行 brew install mihomo，或将 mihomo 放入 MCore 插件目录 plugins/mihomo/）")
	}
	return "", fmt.Errorf("未找到 mihomo 可执行文件（请将 %s 放到 plugins/mihomo/ 目录或加入 PATH）", exeName)
}

func writeRuntimeConfig(selected ParsedProxy, socksAddr, httpAddr, remoteDNS string) (string, string, error) {
	tmpDir, err := os.MkdirTemp("", "mcore-mihomo-*")
	if err != nil {
		return "", "", err
	}

	socksHost, socksPort, err := splitListenAddr(socksAddr)
	if err != nil {
		_ = os.RemoveAll(tmpDir)
		return "", "", fmt.Errorf("无效 SOCKS 监听地址 %q: %w", socksAddr, err)
	}
	httpHost, httpPort, err := splitListenAddr(httpAddr)
	if err != nil {
		_ = os.RemoveAll(tmpDir)
		return "", "", fmt.Errorf("无效 HTTP 监听地址 %q: %w", httpAddr, err)
	}

	dnsServers := []string{"223.5.5.5", "119.29.29.29", "1.1.1.1"}
	if rd := strings.TrimSpace(remoteDNS); rd != "" {
		if host, _, serr := net.SplitHostPort(rd); serr == nil && host != "" {
			dnsServers = append([]string{host}, dnsServers...)
		} else {
			dnsServers = append([]string{rd}, dnsServers...)
		}
	}

	// For YAML sources, write a clean YAML config preserving the exact proxy block verbatim.
	if selected.RawYAML != "" {
		cfgPath := filepath.Join(tmpDir, "config.yaml")
		var sb strings.Builder
		sb.WriteString("mode: global\n")
		sb.WriteString("log-level: warning\n")
		sb.WriteString("ipv6: false\n")
		sb.WriteString("allow-lan: false\n")
		sb.WriteString("listeners:\n")
		fmt.Fprintf(&sb, "  - name: mcore-socks\n    type: socks\n    port: %d\n    listen: %s\n    proxy: %s\n", socksPort, yamlQuote(socksHost), yamlQuote(selected.Node.Name))
		fmt.Fprintf(&sb, "  - name: mcore-http\n    type: http\n    port: %d\n    listen: %s\n    proxy: %s\n", httpPort, yamlQuote(httpHost), yamlQuote(selected.Node.Name))
		sb.WriteString("dns:\n  enable: true\n  ipv6: false\n  enhanced-mode: fake-ip\n  nameserver:\n")
		for _, ns := range dnsServers {
			fmt.Fprintf(&sb, "    - %s\n", yamlQuote(ns))
		}
		sb.WriteString("proxies:\n")
		sb.WriteString(selected.RawYAML)
		sb.WriteString("proxy-groups:\n")
		sb.WriteString("  - name: GLOBAL\n    type: select\n    proxies:\n")
		fmt.Fprintf(&sb, "      - %s\n", yamlQuote(selected.Node.Name))
		if err := os.WriteFile(cfgPath, []byte(sb.String()), 0o600); err != nil {
			_ = os.RemoveAll(tmpDir)
			return "", "", err
		}
		return tmpDir, cfgPath, nil
	}

	// For JSON and URI sources, Mihomo natively accepts JSON config via `-f config.json`.
	cfgPath := filepath.Join(tmpDir, "config.json")
	cfg := map[string]any{
		"mode":      "global",
		"log-level": "warning",
		"ipv6":      false,
		"allow-lan": false,
		"listeners": []map[string]any{
			{
				"name":   "mcore-socks",
				"type":   "socks",
				"port":   socksPort,
				"listen": socksHost,
				"proxy":  selected.Node.Name,
			},
			{
				"name":   "mcore-http",
				"type":   "http",
				"port":   httpPort,
				"listen": httpHost,
				"proxy":  selected.Node.Name,
			},
		},
		"dns": map[string]any{
			"enable":        true,
			"ipv6":          false,
			"enhanced-mode": "fake-ip",
			"nameserver":    dnsServers,
		},
		"proxies": []map[string]any{selected.MihomoObj},
		"proxy-groups": []map[string]any{
			{
				"name":    "GLOBAL",
				"type":    "select",
				"proxies": []string{selected.Node.Name},
			},
		},
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		_ = os.RemoveAll(tmpDir)
		return "", "", err
	}
	if err := os.WriteFile(cfgPath, data, 0o600); err != nil {
		_ = os.RemoveAll(tmpDir)
		return "", "", err
	}
	return tmpDir, cfgPath, nil
}

func yamlQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func splitListenAddr(addr string) (string, int, error) {
	host, portStr, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil {
		return "", 0, err
	}
	if host == "" {
		host = "127.0.0.1"
	}
	p, err := strconv.Atoi(portStr)
	if err != nil || p <= 0 || p > 65535 {
		return "", 0, fmt.Errorf("无效端口 %q", portStr)
	}
	return host, p, nil
}

func waitListenersReady(ctx context.Context, socksAddr, httpAddr string, doneCh <-chan error) error {
	targets := []string{}
	if strings.TrimSpace(socksAddr) != "" {
		targets = append(targets, socksAddr)
	}
	if strings.TrimSpace(httpAddr) != "" {
		targets = append(targets, httpAddr)
	}
	ticker := time.NewTicker(40 * time.Millisecond)
	defer ticker.Stop()

	for {
		allReady := true
		for _, addr := range targets {
			c, err := net.DialTimeout("tcp", addr, 120*time.Millisecond)
			if err != nil {
				allReady = false
				break
			}
			_ = c.Close()
		}
		if allReady {
			return nil
		}
		select {
		case err := <-doneCh:
			if err != nil {
				return fmt.Errorf("mihomo 启动失败提前退出: %w", err)
			}
			return fmt.Errorf("mihomo 提前退出")
		case <-ctx.Done():
			return fmt.Errorf("等待 mihomo 本地端口就绪超时")
		case <-ticker.C:
		}
	}
}

func allocFreeLoopbackAddr() (string, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr, nil
}

func forwardLogs(r io.Reader, dst *os.File) {
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line != "" && !strings.HasPrefix(line, "READY") {
			fmt.Fprintln(dst, line)
		}
	}
}
