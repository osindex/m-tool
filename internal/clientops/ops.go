package clientops

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

func validateLoopbackHTTPProxy(proxyHTTP string) (string, error) {
	u, perr := url.Parse(strings.TrimSpace(proxyHTTP))
	if perr != nil || u.Scheme != "http" || u.Host == "" {
		return "", fmt.Errorf("无效的本地 HTTP 代理地址: %s", proxyHTTP)
	}
	if u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("代理地址不允许包含凭据、路径或查询参数: %s", proxyHTTP)
	}
	host := u.Hostname()
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		if !strings.EqualFold(host, "localhost") {
			return "", fmt.Errorf("仅允许向 Git 同步本机回环代理地址: %s", proxyHTTP)
		}
	}
	portStr := u.Port()
	if portStr == "" {
		return "", fmt.Errorf("本地 HTTP 代理地址缺少端口: %s", proxyHTTP)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return "", fmt.Errorf("本地 HTTP 代理端口无效: %s", proxyHTTP)
	}
	return u.String(), nil
}

// SetGitGlobalProxy configures or clears Git's global http.proxy & https.proxy.
// When enabled is true, proxyHTTP must be a loopback HTTP proxy address (e.g. "http://127.0.0.1:10809").
func SetGitGlobalProxy(enabled bool, proxyHTTP string) error {
	var clean string
	if enabled {
		var err error
		clean, err = validateLoopbackHTTPProxy(proxyHTTP)
		if err != nil {
			return err
		}
	}

	gitPath, err := exec.LookPath("git")
	if err != nil || gitPath == "" {
		if enabled {
			return fmt.Errorf("未检测到 git 命令，无法同步 Git 全局代理")
		}
		return nil
	}

	var cmds [][]string
	if enabled {
		cmds = [][]string{
			{"config", "--global", "http.proxy", clean},
			{"config", "--global", "https.proxy", clean},
		}
	} else {
		cmds = [][]string{
			{"config", "--global", "--unset-all", "http.proxy"},
			{"config", "--global", "--unset-all", "https.proxy"},
		}
	}

	for _, args := range cmds {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		cmd := exec.CommandContext(ctx, gitPath, args...)
		if attr := hideWindowSysProcAttr(); attr != nil {
			cmd.SysProcAttr = attr
		}
		out, rerr := cmd.CombinedOutput()
		cancel()
		if rerr != nil && enabled {
			return fmt.Errorf("设置 Git 代理失败: %s (%w)", strings.TrimSpace(string(out)), rerr)
		}
	}
	return nil
}

// ExitIPResult holds the observed public egress IP, optional geo summary, and RTT.
type ExitIPResult struct {
	IP       string
	Location string
	ViaProxy bool
	Millis   int64
}

// ProbeExitIP queries the current outbound public IP (through proxyHTTP when non-empty, or direct).
func ProbeExitIP(ctx context.Context, proxyHTTP string) (ExitIPResult, error) {
	tr := &http.Transport{
		DialContext: (&net.Dialer{
			Timeout: 5 * time.Second,
		}).DialContext,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: 6 * time.Second,
		DisableKeepAlives:     true,
	}
	viaProxy := false
	if p := strings.TrimSpace(proxyHTTP); p != "" {
		u, err := url.Parse(p)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "socks5") {
			return ExitIPResult{}, fmt.Errorf("无效代理地址: %s", p)
		}
		tr.Proxy = http.ProxyURL(u)
		viaProxy = true
	}
	defer tr.CloseIdleConnections()

	client := &http.Client{
		Transport: tr,
		Timeout:   7 * time.Second,
	}

	type endpoint struct {
		url    string
		isJSON bool
	}
	endpoints := []endpoint{
		{url: "https://ipinfo.io/json", isJSON: true},
		{url: "https://api.ipify.org?format=json", isJSON: true},
		{url: "https://ifconfig.me/ip", isJSON: false},
	}

	var lastErr error
	for _, ep := range endpoints {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, ep.url, nil)
		if err != nil {
			lastErr = err
			continue
		}
		req.Header.Set("User-Agent", "MCore-ExitProbe/1.0")
		start := time.Now()
		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		body, rerr := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		if rerr != nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
			lastErr = fmt.Errorf("HTTP %d", resp.StatusCode)
			continue
		}
		ms := time.Since(start).Milliseconds()
		if ep.isJSON {
			var m map[string]any
			if json.Unmarshal(body, &m) == nil {
				ip, _ := m["ip"].(string)
				ip = strings.TrimSpace(ip)
				if net.ParseIP(ip) != nil {
					var locParts []string
					for _, k := range []string{"country", "region", "city", "org"} {
						if s, _ := m[k].(string); strings.TrimSpace(s) != "" {
							locParts = append(locParts, strings.TrimSpace(s))
						}
					}
					return ExitIPResult{
						IP:       ip,
						Location: strings.Join(locParts, " · "),
						ViaProxy: viaProxy,
						Millis:   ms,
					}, nil
				}
			}
		} else {
			ip := strings.TrimSpace(string(body))
			if net.ParseIP(ip) != nil {
				return ExitIPResult{
					IP:       ip,
					ViaProxy: viaProxy,
					Millis:   ms,
				}, nil
			}
		}
	}
	if lastErr != nil {
		return ExitIPResult{}, fmt.Errorf("检测出口 IP 失败: %w", lastErr)
	}
	return ExitIPResult{}, fmt.Errorf("未能获取有效出口 IP")
}
