package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// ProviderPreset defines supported OpenAI-compatible LLM provider presets.
type ProviderPreset string

const (
	ProviderOpenAI     ProviderPreset = "openai"
	ProviderDeepSeek   ProviderPreset = "deepseek"
	ProviderOpenRouter ProviderPreset = "openrouter"
	ProviderOllama     ProviderPreset = "ollama"
	ProviderCustom     ProviderPreset = "custom"
)

// RecentNode records one recently connected proxy entry for quick reconnect across restarts.
type RecentNode struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	SourceName string `json:"source_name,omitempty"`
	Mode       string `json:"mode,omitempty"`
	UsedAt     string `json:"used_at,omitempty"`
}

// SavedTerminal stores a user-pinned terminal workspace, network mode, and AI CLI tool
// so the user can reopen it and resume the previous CLI conversation after restarting.
type SavedTerminal struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Dir      string `json:"dir"`
	UseProxy bool   `json:"use_proxy"`
	CLITool  string `json:"cli_tool,omitempty"` // "" | "agy" | "claude" | "codex"
	Resume   bool   `json:"resume,omitempty"`
	SavedAt  string `json:"saved_at,omitempty"`
}

// Config holds persisted MCore configuration (no account login required).
type Config struct {
	// LLM & Image Studio settings.
	Provider     ProviderPreset `json:"provider"`
	BaseURL      string         `json:"base_url"`
	APIKey       string         `json:"api_key"`
	Model        string         `json:"model"`
	ImageModel   string         `json:"image_model"`
	VisionModel  string         `json:"vision_model,omitempty"`
	CachedModels []string       `json:"cached_models,omitempty"`
	SystemPrompt string         `json:"system_prompt"`
	LLMUseProxy  bool           `json:"llm_use_proxy"`

	// Proxy runtime & catalog settings.
	ProxyMode              string          `json:"proxy_mode"` // pac | global | local | tun | tun-global
	SOCKSListen            string          `json:"socks_listen"`
	HTTPListen             string          `json:"http_listen"`
	PACListen              string          `json:"pac_listen"`
	RemoteDNS              string          `json:"remote_dns"`
	ProxyDirectDomains     []string        `json:"proxy_direct_domains,omitempty"`
	ProxyForceDomains      []string        `json:"proxy_force_domains,omitempty"`
	AutoStartOnDrop        bool            `json:"auto_start_on_drop"`
	TerminalUseProxy       bool            `json:"terminal_use_proxy"`
	TerminalInjectLLM        bool            `json:"terminal_inject_llm,omitempty"`
	TerminalLargePasteToFile *bool           `json:"terminal_large_paste_to_file,omitempty"`
	TermSkipCLIEnv           []string        `json:"term_skip_cli_env,omitempty"`
	TerminalFont           string          `json:"terminal_font,omitempty"`
	TerminalFontSize       float32         `json:"terminal_font_size,omitempty"`
	SavedTerminals         []SavedTerminal `json:"saved_terminals,omitempty"`
	CLIAutoApprove         *bool           `json:"cli_auto_approve,omitempty"`
	CLIDisableTelemetry    *bool           `json:"cli_disable_telemetry,omitempty"`
	AgyAutoFailover        *bool           `json:"agy_auto_failover,omitempty"` // switch between agy and agy2 when one runs out of quota (default on)
	ProxyDirs              []string        `json:"proxy_dirs,omitempty"`
	ImportedFiles          []string        `json:"imported_files,omitempty"`
	HiddenProxyNodeIDs     []string        `json:"hidden_proxy_node_ids,omitempty"`
	HiddenProxySources     []string        `json:"hidden_proxy_sources,omitempty"`
	LastNodeID             string          `json:"last_node_id,omitempty"`
	LastConnected          bool            `json:"last_connected,omitempty"`
	AutoReconnect          *bool           `json:"auto_reconnect,omitempty"`
	BackupNodeID           string          `json:"backup_node_id,omitempty"`
	BackupAutoFailover     bool            `json:"backup_auto_failover,omitempty"`
	BackupCheckIntervalSec int             `json:"backup_check_interval_sec,omitempty"`
	RecentNodes            []RecentNode    `json:"recent_nodes,omitempty"`

	// LAN Share & Chat settings.
	LanDeviceName  string            `json:"lan_device_name,omitempty"`
	LanReceiveDir  string            `json:"lan_receive_dir,omitempty"`
	LanPeerAliases map[string]string `json:"lan_peer_aliases,omitempty"`

	// Update source (GitHub "owner/repo" or custom manifest URL).
	UpdateSource string `json:"update_source,omitempty"`

	// Open-source Public Repository Plugin Catalog source(s) (comma/newline-separated: "owner/repo", "owner/repo@branch", or https://.../market-catalog.json).
	PluginCatalogURL string `json:"plugin_catalog_url,omitempty"`

	// Unified Local Memory Library & isolated Chrome/Edge extension Web Sync bridge.
	MemoryWebSyncEnabled bool `json:"memory_web_sync_enabled,omitempty"`
	MemoryWebSyncPort    int  `json:"memory_web_sync_port,omitempty"`

	// Manual DevTools executable path bindings (e.g. {"python": "D:\\ProgramData\\miniconda3\\python.exe"}).
	DevToolPaths map[string]string `json:"dev_tool_paths,omitempty"`

	// Workspace, Navigation Order, Tray, Client Lifecycle & Theme customization.
	WorkspaceDir   string   `json:"workspace_dir"`
	NavOrder       []string `json:"nav_order,omitempty"`
	Theme          string   `json:"theme"` // system | light | dark
	ThemePreset    string   `json:"theme_preset,omitempty"`
	CustomAccent   string   `json:"custom_accent,omitempty"`
	CustomBg       string   `json:"custom_bg,omitempty"`
	CustomSurface  string   `json:"custom_surface,omitempty"`
	ThemeRadius    float32  `json:"theme_radius,omitempty"`
	ThemeDensity   string   `json:"theme_density,omitempty"` // compact | normal | roomy
	AutoStart      bool     `json:"auto_start,omitempty"`
	SyncGitProxy   bool     `json:"sync_git_proxy,omitempty"`
	MinimizeToTray *bool    `json:"minimize_to_tray,omitempty"`
	CloseToTray    *bool    `json:"close_to_tray,omitempty"`
	ToggleHotkey   *string  `json:"toggle_hotkey,omitempty"`
	NotesHotkey    *string  `json:"notes_hotkey,omitempty"`

	// Remote Agent Debugging & OpsDock MCP Workbench settings.
	OpsPanelURL      string `json:"ops_panel_url,omitempty"`
	OpsMCPToken      string `json:"ops_mcp_token,omitempty"`
	OpsUseProxy      *bool  `json:"ops_use_proxy,omitempty"`
	OpsCmdTimeoutSec int    `json:"ops_cmd_timeout_sec,omitempty"`
}

// StringPtr returns a pointer to s.
func StringPtr(s string) *string { return &s }

// StringOr dereferences p, returning def when p is nil.
func StringOr(p *string, def string) string {
	if p == nil {
		return def
	}
	return *p
}

// BoolPtr returns a pointer to v.
func BoolPtr(v bool) *bool { return &v }

// BoolOr dereferences p, returning def when p is nil.
func BoolOr(p *bool, def bool) bool {
	if p == nil {
		return def
	}
	return *p
}

// DefaultHomeDir returns the data directory:
// 1. MCORE_HOME env if set;
// 2. <exeDir>/data if that directory already exists (portable green edition);
// 3. ~/.mcore otherwise.
func DefaultHomeDir() string {
	if v := strings.TrimSpace(os.Getenv("MCORE_HOME")); v != "" {
		if abs, err := filepath.Abs(v); err == nil {
			return abs
		}
		return v
	}
	if exe, err := os.Executable(); err == nil && exe != "" {
		portableData := filepath.Join(filepath.Dir(exe), "data")
		if info, serr := os.Stat(portableData); serr == nil && info.IsDir() {
			return portableData
		}
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		// Never fall back to a relative path (which could load plugins from untrusted CWD).
		if exe, eerr := os.Executable(); eerr == nil && exe != "" {
			return filepath.Join(filepath.Dir(exe), "data")
		}
		return filepath.Join(os.TempDir(), "mcore-data")
	}
	return filepath.Join(home, ".mcore")
}

// PresetBaseURL returns the default OpenAI-compatible API endpoint for a provider preset.
func PresetBaseURL(p ProviderPreset) string {
	switch p {
	case ProviderDeepSeek:
		return "https://api.deepseek.com/v1"
	case ProviderOpenRouter:
		return "https://openrouter.ai/api/v1"
	case ProviderOllama:
		return "http://127.0.0.1:11434/v1"
	case ProviderOpenAI:
		return "https://api.openai.com/v1"
	default:
		return ""
	}
}

// DefaultConfig returns sensible standalone defaults.
func DefaultConfig() Config {
	cwd, _ := os.Getwd()
	// If launched from <repo>/app, default workspace to <repo> when it contains core/ or nodes/.
	if filepath.Base(cwd) == "app" {
		parent := filepath.Dir(cwd)
		if _, err := os.Stat(filepath.Join(parent, "core")); err == nil {
			cwd = parent
		}
	}
	return Config{
		Provider:               ProviderOpenAI,
		BaseURL:                PresetBaseURL(ProviderOpenAI),
		APIKey:                 strings.TrimSpace(os.Getenv("OPENAI_API_KEY")),
		Model:                  "gpt-4.1-mini",
		ImageModel:             "gpt-image-2.6",
		SystemPrompt:           "你是专业高效的视觉提示词与工程助手。回答简洁直接，不输出多余寒暄。",
		LLMUseProxy:            true,
		ProxyMode:              "pac",
		SOCKSListen:            "127.0.0.1:10808",
		HTTPListen:             "127.0.0.1:10809",
		PACListen:              "127.0.0.1:10810",
		RemoteDNS:              "1.1.1.1:53",
		AutoStartOnDrop:        true,
		AutoReconnect:          BoolPtr(true),
		BackupCheckIntervalSec: 30,
		TerminalUseProxy:         true,
		TerminalInjectLLM:        false,
		TerminalLargePasteToFile: BoolPtr(true),
		TerminalFont:             "",
		TerminalFontSize:       13,
		CLIAutoApprove:         BoolPtr(true),
		CLIDisableTelemetry:    BoolPtr(true),
		UpdateSource:           "osindex/m-tool",
		PluginCatalogURL:       "https://raw.githubusercontent.com/osindex/m-tool/main/market-catalog.json",
		MemoryWebSyncPort:      19477,
		WorkspaceDir:           cwd,
		Theme:                  "system",
		ThemePreset:            "default",
		ThemeRadius:            6,
		ThemeDensity:           "normal",
		MinimizeToTray:         BoolPtr(true),
		CloseToTray:            BoolPtr(true),
		ToggleHotkey:           StringPtr("Alt+M"),
		NotesHotkey:            StringPtr("Alt+N"),
		OpsUseProxy:            BoolPtr(true),
		OpsCmdTimeoutSec:       30,
	}
}

// Load reads <homeDir>/config.json and fills defaults for missing fields.
func Load(homeDir string) (Config, error) {
	cfg := DefaultConfig()
	path := filepath.Join(homeDir, "config.json")
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil
		}
		return cfg, err
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, err
	}
	def := DefaultConfig()
	if cfg.Provider == "" {
		cfg.Provider = def.Provider
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = def.BaseURL
	}
	if cfg.Model == "" {
		cfg.Model = def.Model
	}
	if cfg.ImageModel == "" {
		cfg.ImageModel = def.ImageModel
	}
	if cfg.SystemPrompt == "" {
		cfg.SystemPrompt = def.SystemPrompt
	}
	if cfg.ProxyMode == "" {
		cfg.ProxyMode = def.ProxyMode
	}
	if cfg.SOCKSListen == "" {
		cfg.SOCKSListen = def.SOCKSListen
	}
	if cfg.HTTPListen == "" {
		cfg.HTTPListen = def.HTTPListen
	}
	if cfg.BackupCheckIntervalSec <= 0 {
		cfg.BackupCheckIntervalSec = def.BackupCheckIntervalSec
	}
	if cfg.PACListen == "" {
		cfg.PACListen = def.PACListen
	}
	if cfg.WorkspaceDir == "" {
		cfg.WorkspaceDir = def.WorkspaceDir
	}
	if cfg.UpdateSource == "" {
		cfg.UpdateSource = def.UpdateSource
	}
	if cfg.PluginCatalogURL == "" {
		cfg.PluginCatalogURL = def.PluginCatalogURL
	}
	if cfg.MemoryWebSyncPort < 1024 || cfg.MemoryWebSyncPort > 65535 {
		cfg.MemoryWebSyncPort = def.MemoryWebSyncPort
	}
	if cfg.Theme == "" {
		cfg.Theme = def.Theme
	}
	if cfg.ThemePreset == "" {
		cfg.ThemePreset = def.ThemePreset
	}
	if cfg.ThemeRadius <= 0 {
		cfg.ThemeRadius = def.ThemeRadius
	}
	if cfg.ThemeDensity == "" {
		cfg.ThemeDensity = def.ThemeDensity
	}
	if cfg.MinimizeToTray == nil {
		cfg.MinimizeToTray = BoolPtr(true)
	}
	if cfg.CloseToTray == nil {
		cfg.CloseToTray = BoolPtr(true)
	}
	if cfg.ToggleHotkey == nil {
		cfg.ToggleHotkey = StringPtr("Alt+M")
	}
	if cfg.NotesHotkey == nil {
		cfg.NotesHotkey = StringPtr("Alt+N")
	}
	if cfg.AutoReconnect == nil {
		cfg.AutoReconnect = BoolPtr(true)
	}
	if cfg.CLIAutoApprove == nil {
		cfg.CLIAutoApprove = BoolPtr(true)
	}
	if cfg.CLIDisableTelemetry == nil {
		cfg.CLIDisableTelemetry = BoolPtr(true)
	}
	if cfg.TerminalLargePasteToFile == nil {
		cfg.TerminalLargePasteToFile = BoolPtr(true)
	}
	if cfg.OpsUseProxy == nil {
		cfg.OpsUseProxy = BoolPtr(true)
	}
	if cfg.OpsCmdTimeoutSec <= 0 {
		cfg.OpsCmdTimeoutSec = def.OpsCmdTimeoutSec
	} else if cfg.OpsCmdTimeoutSec > 300 {
		cfg.OpsCmdTimeoutSec = 300
	}
	if cfg.TerminalFontSize <= 0 {
		cfg.TerminalFontSize = def.TerminalFontSize
	} else if cfg.TerminalFontSize < 10 {
		cfg.TerminalFontSize = 10
	} else if cfg.TerminalFontSize > 28 {
		cfg.TerminalFontSize = 28
	}
	return cfg, nil
}

// Save atomically persists config to <homeDir>/config.json.
func Save(homeDir string, cfg Config) error {
	if err := os.MkdirAll(homeDir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(homeDir, "config.json")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
