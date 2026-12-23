package opsagent

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"mcore/internal/fsutil"
)

const DefaultMCPServerName = "opsdock"

func isValidMCPServerName(name string) bool {
	if name == "" || len(name) > 64 {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func ensureRegularOrMissing(path string) (bool, error) {
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return false, fmt.Errorf("拒绝修改符号链接: %s", path)
	}
	if info.IsDir() {
		return false, fmt.Errorf("路径是目录而非文件: %s", path)
	}
	return true, nil
}

// SyncMCPToCLIs registers a remote Streamable HTTP MCP server (such as OpsDock) into
// local Antigravity (agy), Claude Code, and Codex CLI configurations while preserving all existing entries.
func SyncMCPToCLIs(userHome, serverName, panelOrEndpoint, token string) ([]string, error) {
	if strings.TrimSpace(userHome) == "" {
		var err error
		userHome, err = os.UserHomeDir()
		if err != nil {
			return nil, err
		}
	}
	name := strings.TrimSpace(serverName)
	if name == "" {
		name = DefaultMCPServerName
	}
	if !isValidMCPServerName(name) {
		return nil, fmt.Errorf("无效的 MCP 服务名称: %q（仅允许字母、数字、下划线和连字符）", name)
	}
	ep, err := NormalizeEndpoint(panelOrEndpoint)
	if err != nil {
		return nil, err
	}
	tok := strings.TrimSpace(token)

	var updated []string
	var errs []string

	// 1. Antigravity CLI (~/.gemini/antigravity-cli/mcp_config.json)
	agyPath := filepath.Join(userHome, ".gemini", "antigravity-cli", "mcp_config.json")
	agyEntry := map[string]any{"url": ep}
	if tok != "" {
		agyEntry["headers"] = map[string]string{"Authorization": "Bearer " + tok}
	}
	if err := upsertJSONMCPServer(agyPath, name, agyEntry); err != nil {
		errs = append(errs, "agy: "+err.Error())
	} else {
		updated = append(updated, "agy ("+agyPath+")")
	}

	// 2. Claude Code (~/.claude.json -> mcpServers.<name>)
	claudePath := filepath.Join(userHome, ".claude.json")
	claudeEntry := map[string]any{"type": "http", "url": ep}
	if tok != "" {
		claudeEntry["headers"] = map[string]string{"Authorization": "Bearer " + tok}
	}
	if err := upsertJSONMCPServer(claudePath, name, claudeEntry); err != nil {
		errs = append(errs, "claude: "+err.Error())
	} else {
		updated = append(updated, "claude ("+claudePath+")")
	}

	// 3. Codex CLI (~/.codex/config.toml -> [mcp_servers.<name>])
	codexPath := filepath.Join(userHome, ".codex", "config.toml")
	if err := upsertCodexHTTPMCP(codexPath, name, ep, tok); err != nil {
		errs = append(errs, "codex: "+err.Error())
	} else {
		updated = append(updated, "codex ("+codexPath+")")
	}

	if len(errs) > 0 {
		return updated, fmt.Errorf("部分同步失败: %s", strings.Join(errs, "; "))
	}
	return updated, nil
}

// RemoveMCPFromCLIs removes serverName from agy, claude, and codex MCP configs without affecting other servers.
func RemoveMCPFromCLIs(userHome, serverName string) ([]string, error) {
	if strings.TrimSpace(userHome) == "" {
		var err error
		userHome, err = os.UserHomeDir()
		if err != nil {
			return nil, err
		}
	}
	name := strings.TrimSpace(serverName)
	if name == "" {
		name = DefaultMCPServerName
	}
	if !isValidMCPServerName(name) {
		return nil, fmt.Errorf("无效的 MCP 服务名称: %q（仅允许字母、数字、下划线和连字符）", name)
	}
	var removed []string
	var errs []string

	for _, item := range []struct {
		label string
		path  string
	}{
		{"agy", filepath.Join(userHome, ".gemini", "antigravity-cli", "mcp_config.json")},
		{"claude", filepath.Join(userHome, ".claude.json")},
	} {
		changed, err := removeJSONMCPServer(item.path, name)
		if err != nil {
			errs = append(errs, item.label+": "+err.Error())
		} else if changed {
			removed = append(removed, item.label)
		}
	}

	codexPath := filepath.Join(userHome, ".codex", "config.toml")
	if changed, err := removeCodexMCPSection(codexPath, name); err != nil {
		errs = append(errs, "codex: "+err.Error())
	} else if changed {
		removed = append(removed, "codex")
	}

	if len(errs) > 0 {
		return removed, fmt.Errorf("部分移除失败: %s", strings.Join(errs, "; "))
	}
	return removed, nil
}

func upsertJSONMCPServer(path, name string, entry map[string]any) error {
	exists, err := ensureRegularOrMissing(path)
	if err != nil {
		return err
	}
	root := map[string]any{}
	if exists {
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if len(strings.TrimSpace(string(raw))) > 0 {
			if uerr := json.Unmarshal(raw, &root); uerr != nil || root == nil {
				return fmt.Errorf("现有 %s JSON 格式损坏，已中止写入", path)
			}
		}
	}
	servers, ok := root["mcpServers"].(map[string]any)
	if !ok || servers == nil {
		servers = map[string]any{}
	}
	servers[name] = entry
	root["mcpServers"] = servers

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WriteSecretFileAtomic(path, append(out, '\n'), 0o600)
}

func removeJSONMCPServer(path, name string) (bool, error) {
	exists, err := ensureRegularOrMissing(path)
	if err != nil || !exists {
		return false, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return false, nil
	}
	var root map[string]any
	if uerr := json.Unmarshal(raw, &root); uerr != nil || root == nil {
		return false, fmt.Errorf("现有 %s JSON 格式损坏，已中止修改", path)
	}
	servers, ok := root["mcpServers"].(map[string]any)
	if !ok || servers == nil {
		return false, nil
	}
	if _, has := servers[name]; !has {
		return false, nil
	}
	delete(servers, name)
	root["mcpServers"] = servers
	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return false, err
	}
	return true, fsutil.WriteSecretFileAtomic(path, append(out, '\n'), 0o600)
}

func upsertCodexHTTPMCP(path, name, endpoint, token string) error {
	exists, err := ensureRegularOrMissing(path)
	if err != nil {
		return err
	}
	var existing string
	if exists {
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		existing = string(raw)
	}
	cleaned, _ := stripCodexMCPSectionText(existing, name)
	var b strings.Builder
	if strings.TrimSpace(cleaned) != "" {
		b.WriteString(strings.TrimRight(cleaned, "\n"))
		b.WriteString("\n\n")
	}
	fmt.Fprintf(&b, "[mcp_servers.%s]\n", name)
	fmt.Fprintf(&b, "url = %q\n", endpoint)
	if token != "" {
		fmt.Fprintf(&b, "http_headers = { Authorization = %q }\n", "Bearer "+token)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return fsutil.WriteSecretFileAtomic(path, []byte(b.String()), 0o600)
}

func removeCodexMCPSection(path, name string) (bool, error) {
	exists, err := ensureRegularOrMissing(path)
	if err != nil || !exists {
		return false, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	cleaned, changed := stripCodexMCPSectionText(string(raw), name)
	if !changed {
		return false, nil
	}
	return true, fsutil.WriteSecretFileAtomic(path, []byte(cleaned), 0o600)
}

func stripCodexMCPSectionText(content, name string) (string, bool) {
	header := fmt.Sprintf("[mcp_servers.%s]", strings.ToLower(strings.TrimSpace(name)))
	subPrefix := fmt.Sprintf("[mcp_servers.%s.", strings.ToLower(strings.TrimSpace(name)))
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	var out []string
	skipping := false
	changed := false
	for _, line := range lines {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "[") && strings.HasSuffix(trim, "]") {
			low := strings.ToLower(trim)
			if low == header || strings.HasPrefix(low, subPrefix) {
				skipping = true
				changed = true
				continue
			}
			skipping = false
		}
		if skipping {
			continue
		}
		out = append(out, line)
	}
	if !changed {
		return content, false
	}
	joined := strings.Trim(strings.Join(out, "\n"), "\n")
	if strings.TrimSpace(joined) == "" {
		return "", true
	}
	return joined + "\n", true
}
