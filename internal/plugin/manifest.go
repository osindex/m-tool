package plugin

import (
	"fmt"
	"strings"
	"time"
)

// ValidatePluginID enforces a strict, case-normalized, filesystem-safe plugin identifier
// preventing directory/namespace collisions (e.g. "foo/bar" vs "foo_bar" or "Foo" vs "foo").
func ValidatePluginID(id string) error {
	s := strings.TrimSpace(id)
	if len(s) < 2 || len(s) > 64 {
		return fmt.Errorf("插件 id 长度须为 2~64 字符")
	}
	if strings.Contains(s, "..") {
		return fmt.Errorf("插件 id 不能包含 '..'")
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isLower := c >= 'a' && c <= 'z'
		isDigit := c >= '0' && c <= '9'
		isSep := c == '-' || c == '_' || c == '.'
		if (i == 0 || i == len(s)-1) && !isLower && !isDigit {
			return fmt.Errorf("插件 id %q 必须以小写字母或数字开头和结尾", id)
		}
		if !isLower && !isDigit && !isSep {
			return fmt.Errorf("插件 id %q 仅允许小写字母、数字及 - _ .", id)
		}
	}
	return nil
}

// RuntimeKind identifies how a plugin executes inside the MCore pure-Go host.
type RuntimeKind string

const (
	RuntimeNativePort RuntimeKind = "native-port" // Built-in native MyGo UI panel
	RuntimeSkill      RuntimeKind = "skill"       // Declarative prompt/rules skill injected into AI Chat
	RuntimeUISchema   RuntimeKind = "ui-schema"   // External command emitting Declarative UI JSON
	RuntimeBundle     RuntimeKind = "bundle"      // Dynamic hot-installable ZIP plugin bundle (web UI + optional local sidecar)
)

// PlatformPackage defines a platform-specific downloadable plugin archive hosted in a public repo / GitHub Release.
type PlatformPackage struct {
	PackageURL string `json:"package_url"`
	SHA256     string `json:"sha256,omitempty"`
}

// Manifest is the static, inspectable plugin contract stored in a public market-catalog.json.
// MCore's Plugin Market reads this without executing any plugin code.
type Manifest struct {
	ID             string                     `json:"id"`
	Name           string                     `json:"name"`
	Version        string                     `json:"version"`
	Author         string                     `json:"author,omitempty"`
	Category       string                     `json:"category,omitempty"` // 效率 | 开发工具 | 工作流 | 洞察 | 社区扩展
	Description    string                     `json:"description,omitempty"`
	Runtime        RuntimeKind                `json:"runtime"`
	Capabilities   []string                   `json:"capabilities,omitempty"` // ui_panel | skill_prompt
	Permissions    []string                   `json:"permissions,omitempty"`  // fs:read | fs:write | exec:cmd | net:http | ai:chat
	Command        string                     `json:"command,omitempty"`
	Args           []string                   `json:"args,omitempty"`
	PackageURL     string                     `json:"package_url,omitempty"`     // Direct HTTPS ZIP archive URL
	Packages       map[string]PlatformPackage `json:"packages,omitempty"`        // Per-platform ZIP archives ("windows-amd64", "darwin-arm64", "darwin-amd64", "linux-amd64", "any")
	WorkspaceEntry bool                       `json:"workspace_entry,omitempty"` // Mounts directly as a sidebar workspace item when enabled
	SkillPrompt    string                     `json:"skill_prompt,omitempty"`
	SHA256         string                     `json:"sha256,omitempty"`
	Homepage       string                     `json:"homepage,omitempty"`
	SourceRepo     string                     `json:"source_repo,omitempty"` // Public repository URL or catalog source label
}

// ResolvePackage returns the best matching package URL and expected SHA-256 for goos/goarch.
func (m Manifest) ResolvePackage(goos, goarch string) (pkgURL, sha256Hex string) {
	if len(m.Packages) > 0 {
		key := goos + "-" + goarch
		if p, ok := m.Packages[key]; ok && p.PackageURL != "" {
			return p.PackageURL, p.SHA256
		}
		if p, ok := m.Packages["any"]; ok && p.PackageURL != "" {
			return p.PackageURL, p.SHA256
		}
	}
	return m.PackageURL, m.SHA256
}

// HasSidebarWorkspace reports whether this plugin should appear as a dedicated sidebar workspace item when enabled.
func (m Manifest) HasSidebarWorkspace() bool {
	return m.WorkspaceEntry || m.Runtime == RuntimeBundle
}

// Catalog is the static JSON index served from a public Git repository (e.g. GitHub raw / GitHub Pages / static HTTPS).
type Catalog struct {
	SchemaVersion int        `json:"schema_version"`
	MarketName    string     `json:"market_name"`
	UpdatedAt     time.Time  `json:"updated_at,omitempty"`
	Sources       []string   `json:"sources,omitempty"`
	Plugins       []Manifest `json:"plugins"`
}

// InstalledPlugin tracks persisted installation state for one plugin under <homeDir>/app-plugins/installed.json.
type InstalledPlugin struct {
	Manifest    Manifest  `json:"manifest"`
	Enabled     bool      `json:"enabled"`
	LocalImport bool      `json:"local_import,omitempty"`
	PackagePath string    `json:"package_path,omitempty"`
	InstalledAt time.Time `json:"installed_at"`
}
