package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// DefaultPublicCatalogURL is the official open-source MCore plugin catalog hosted on GitHub.
// Any user or organization can fork or host their own public repository with a market-catalog.json.
const DefaultPublicCatalogURL = "https://raw.githubusercontent.com/osindex/m-tool/main/market-catalog.json"

// BuiltinCatalog provides the offline fallback open-source MCore plugin catalog.
func BuiltinCatalog() Catalog {
	return Catalog{
		SchemaVersion: 1,
		MarketName:    "MCore 公共插件市场",
		UpdatedAt:     time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC),
		Plugins: []Manifest{
			{
				ID:             "mcore-git-workbench",
				Name:           "Git 工作台",
				Version:        "1.0.0",
				Author:         "MCore",
				Category:       "开发工具",
				Description:    "查看当前工作区 Git 分支、未提交文件改动、最新提交记录并一键让 AI 审查改动。",
				Runtime:        RuntimeNativePort,
				Capabilities:   []string{"ui_panel"},
				Permissions:    []string{"fs:read", "exec:cmd"},
				WorkspaceEntry: true,
				Homepage:       "https://github.com/osindex/m-tool",
				SourceRepo:     "builtin",
			},
			{
				ID:             "mcore-workspace-audit",
				Name:           "工作区审计",
				Version:        "1.0.0",
				Author:         "MCore",
				Category:       "开发工具",
				Description:    "扫描当前工作区文件类型分布、体积统计并自动检测潜在的 .env / .pem / .key 敏感密钥文件。",
				Runtime:        RuntimeNativePort,
				Capabilities:   []string{"ui_panel"},
				Permissions:    []string{"fs:read"},
				WorkspaceEntry: true,
				Homepage:       "https://github.com/osindex/m-tool",
				SourceRepo:     "builtin",
			},
			{
				ID:           "skill-code-review",
				Name:         "代码审查 Skill",
				Version:      "1.0.0",
				Author:       "MCore",
				Category:     "工作流",
				Description:  "启用后自动向 AI 对话注入边界条件、安全风险与单测验证规范。",
				Runtime:      RuntimeSkill,
				Capabilities: []string{"skill_prompt"},
				Permissions:  []string{"ai:chat"},
				SkillPrompt:  "【代码审查 Skill】在修改或审查代码时，先核查边界条件、空值处理、路径安全与并发竞争，改动后运行对应单元测试验证并通过后再汇报。",
				Homepage:     "https://github.com/osindex/m-tool",
				SourceRepo:   "builtin",
			},
			{
				ID:           "skill-concise-ops",
				Name:         "排障速查 Skill",
				Version:      "1.0.0",
				Author:       "MCore",
				Category:     "工作流",
				Description:  "启用后让 AI 在排障时优先给出根因定位、最小复现命令与可回滚修复方案。",
				Runtime:      RuntimeSkill,
				Capabilities: []string{"skill_prompt"},
				Permissions:  []string{"ai:chat"},
				SkillPrompt:  "【排障速查 Skill】分析报错或线上故障时，按「现象 → 根因 → 最小验证命令 → 可回滚修复方案」的结构简洁输出，不输出冗长背景。",
				Homepage:     "https://github.com/osindex/m-tool",
				SourceRepo:   "builtin",
			},
		},
	}
}

// CatalogHTTPError reports a non-200 HTTP response while fetching a remote public plugin catalog.
type CatalogHTTPError struct {
	StatusCode int
}

func (e *CatalogHTTPError) Error() string {
	return fmt.Sprintf("HTTP %d", e.StatusCode)
}

// ParseCatalogSources splits a comma/semicolon/newline separated source list into normalized HTTPS/localhost URLs.
// Supports shorthand GitHub repository formats:
//   - "owner/repo" -> https://raw.githubusercontent.com/owner/repo/main/market-catalog.json
//   - "owner/repo@branch" -> https://raw.githubusercontent.com/owner/repo/branch/market-catalog.json
//   - "https://github.com/owner/repo" -> https://raw.githubusercontent.com/owner/repo/main/market-catalog.json
//   - Direct HTTPS JSON URLs (raw.githubusercontent.com, GitHub Pages, Gitee, GitLab, Cloudflare R2, etc.)
func ParseCatalogSources(raw string) ([]string, error) {
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';' || r == '\n' || r == '\r'
	})
	var out []string
	seen := map[string]bool{}
	for _, f := range fields {
		norm, err := NormalizeCatalogURL(f)
		if err != nil {
			return nil, err
		}
		if norm == "" || seen[norm] {
			continue
		}
		seen[norm] = true
		out = append(out, norm)
	}
	return out, nil
}

// NormalizeCatalogURL normalizes a public repo shorthand or HTTPS URL into a fetchable catalog JSON URL.
func NormalizeCatalogURL(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	if !strings.Contains(s, "://") {
		// Accept "owner/repo" or "owner/repo@branch"
		branch := "main"
		repoPart := s
		if idx := strings.IndexByte(s, '@'); idx > 0 {
			repoPart = strings.TrimSpace(s[:idx])
			if b := strings.TrimSpace(s[idx+1:]); b != "" {
				branch = b
			}
		}
		parts := strings.Split(strings.Trim(repoPart, "/"), "/")
		if len(parts) == 2 && parts[0] != "" && parts[1] != "" {
			return fmt.Sprintf("https://raw.githubusercontent.com/%s/%s/%s/market-catalog.json", parts[0], parts[1], branch), nil
		}
		return "", fmt.Errorf("无效的插件仓库地址 %q（支持 owner/repo、owner/repo@branch 或 https://.../market-catalog.json）", raw)
	}

	u, err := url.Parse(s)
	if err != nil || u.Hostname() == "" {
		return "", fmt.Errorf("无效的市场 URL: %s", raw)
	}
	host := strings.ToLower(u.Hostname())
	isLocal := host == "127.0.0.1" || host == "localhost"
	if u.Scheme != "https" && !(u.Scheme == "http" && isLocal) {
		return "", fmt.Errorf("插件仓库仅允许 HTTPS（本地开发允许 127.0.0.1/localhost）")
	}

	// Convenience: convert https://github.com/owner/repo[/tree/<branch>] to raw market-catalog.json.
	if host == "github.com" {
		segs := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(segs) == 2 {
			return fmt.Sprintf("https://raw.githubusercontent.com/%s/%s/main/market-catalog.json", segs[0], strings.TrimSuffix(segs[1], ".git")), nil
		}
		if len(segs) >= 4 && segs[2] == "tree" {
			branch := strings.Join(segs[3:], "/")
			return fmt.Sprintf("https://raw.githubusercontent.com/%s/%s/%s/market-catalog.json", segs[0], segs[1], branch), nil
		}
		if len(segs) >= 5 && segs[2] == "blob" {
			return fmt.Sprintf("https://raw.githubusercontent.com/%s/%s/%s", segs[0], segs[1], strings.Join(segs[3:], "/")), nil
		}
	}
	return u.String(), nil
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "localhost" || h == "127.0.0.1" || h == "::1" {
		return true
	}
	if ip := net.ParseIP(h); ip != nil && ip.IsLoopback() {
		return true
	}
	return false
}

func isPrivateOrRestrictedHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "" || h == "localhost" || strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".internal") {
		return true
	}
	if ip := net.ParseIP(h); ip != nil {
		return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified()
	}
	return false
}

func newHTTPClient(timeout time.Duration, proxyFunc func(*http.Request) (*url.URL, error)) *http.Client {
	return newSafeHTTPClient(timeout, proxyFunc, false)
}

func newSafeHTTPClient(timeout time.Duration, proxyFunc func(*http.Request) (*url.URL, error), allowLocal bool) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if proxyFunc != nil {
		tr.Proxy = proxyFunc
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("重定向次数超过限制")
			}
			host := strings.ToLower(req.URL.Hostname())
			isLocal := isLoopbackHost(host)
			if req.URL.Scheme != "https" && !(allowLocal && req.URL.Scheme == "http" && isLocal) {
				return fmt.Errorf("安全拦截：重定向目标仅允许 HTTPS (%s)", req.URL.Scheme)
			}
			if !allowLocal && isPrivateOrRestrictedHost(host) {
				return fmt.Errorf("安全拦截：公网请求禁止重定向到内网或本机地址 (%s)", host)
			}
			return nil
		},
	}
}

// FetchRemoteCatalog loads a public JSON marketplace catalog from HTTPS or localhost.
func FetchRemoteCatalog(ctx context.Context, rawURL string, proxyFunc func(*http.Request) (*url.URL, error)) (Catalog, error) {
	normURL, err := NormalizeCatalogURL(rawURL)
	if err != nil {
		return Catalog{}, err
	}
	u, _ := url.Parse(normURL)
	allowLocal := u != nil && isLoopbackHost(u.Hostname())
	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, normURL, nil)
	if err != nil {
		return Catalog{}, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "MCore-PluginMarket/1.0")
	cli := newSafeHTTPClient(15*time.Second, proxyFunc, allowLocal)
	defer cli.CloseIdleConnections()
	resp, err := cli.Do(req)
	if err != nil {
		return Catalog{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Catalog{}, &CatalogHTTPError{StatusCode: resp.StatusCode}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if err != nil {
		return Catalog{}, err
	}
	var cat Catalog
	if err := json.Unmarshal(body, &cat); err != nil {
		return Catalog{}, fmt.Errorf("插件仓库 JSON 格式错误: %w", err)
	}
	if cat.SchemaVersion <= 0 {
		cat.SchemaVersion = 1
	}
	for i := range cat.Plugins {
		// Always pin provenance to the fetched catalog URL; never trust catalog-supplied source_repo.
		cat.Plugins[i].SourceRepo = normURL
	}
	return cat, nil
}
