package clitools

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// CleanResult summarizes what CleanConfig removed or restored for a CLI tool.
type CleanResult struct {
	ToolID      ToolID
	Changed     bool
	Cleaned     []string
	Backups     []string
	EnvWarnings []string
}

// CleanConfig surgically removes MCore-managed gateway/model configuration entries for id
// while preserving unrelated user settings (such as Codex [projects.*]/[mcp_servers.*]/OAuth tokens
// and Claude hooks/plugins/permissions), so users can switch cleanly back to official/native CLIs.
func CleanConfig(id ToolID, userHome string) (CleanResult, error) {
	if strings.TrimSpace(userHome) == "" {
		var err error
		userHome, err = os.UserHomeDir()
		if err != nil {
			return CleanResult{ToolID: id}, err
		}
	}
	res := CleanResult{ToolID: id}
	var err error
	switch id {
	case ToolCodex:
		err = cleanCodexConfig(userHome, &res)
		res.EnvWarnings = detectLingeringEnvVars([]string{
			"OPENAI_API_KEY",
			"OPENAI_BASE_URL",
			"CODEX_HOME",
		})
	case ToolClaude:
		err = cleanClaudeConfig(userHome, &res)
		res.EnvWarnings = detectLingeringEnvVars([]string{
			"ANTHROPIC_BASE_URL",
			"ANTHROPIC_AUTH_TOKEN",
			"ANTHROPIC_API_KEY",
			"ANTHROPIC_MODEL",
			"ANTHROPIC_DEFAULT_SONNET_MODEL",
			"ANTHROPIC_DEFAULT_OPUS_MODEL",
			"ANTHROPIC_DEFAULT_HAIKU_MODEL",
		})
	case ToolAgy:
		err = cleanAgyConfig(userHome, &res)
	case ToolEgo:
		err = cleanEgoConfig(userHome, &res)
	default:
		return res, fmt.Errorf("不支持的工具: %s", id)
	}
	return res, err
}

func ensureRegularIfExists(path string) (bool, error) {
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return false, fmt.Errorf("拒绝修改符号链接文件: %s", path)
	}
	if info.IsDir() {
		return false, fmt.Errorf("目标路径是目录而非文件: %s", path)
	}
	return true, nil
}

func writeCleanBackup(path string, raw []byte) (string, error) {
	stamp := time.Now().Format("20060102-150405")
	backup := fmt.Sprintf("%s.clean-backup.%s", path, stamp)
	if _, err := os.Lstat(backup); err == nil {
		backup = fmt.Sprintf("%s.clean-backup.%s.%d", path, stamp, time.Now().UnixNano()%100000)
	}
	if err := writeFileAtomic(backup, raw, 0o600); err != nil {
		return "", err
	}
	return backup, nil
}

func cleanCodexConfig(userHome string, res *CleanResult) error {
	codexDir := filepath.Join(userHome, ".codex")
	cfgPath := filepath.Join(codexDir, "config.toml")
	if exists, err := ensureRegularIfExists(cfgPath); err != nil {
		return err
	} else if exists {
		raw, err := os.ReadFile(cfgPath)
		if err != nil {
			return err
		}
		cleaned, changed := stripMCoreCodexToml(string(raw))
		if changed {
			bak, err := writeCleanBackup(cfgPath, raw)
			if err != nil {
				return err
			}
			res.Backups = append(res.Backups, bak)
			if strings.TrimSpace(cleaned) == "" {
				if err := os.Remove(cfgPath); err != nil {
					return err
				}
				res.Cleaned = append(res.Cleaned, cfgPath+"（已移除）")
			} else {
				if err := writeFileAtomic(cfgPath, []byte(cleaned), 0o600); err != nil {
					return err
				}
				res.Cleaned = append(res.Cleaned, cfgPath+"（已清理 MCore 中转段并保留其余项目与 MCP 配置）")
			}
			res.Changed = true
		}
	}

	authPath := filepath.Join(codexDir, "auth.json")
	if exists, err := ensureRegularIfExists(authPath); err != nil {
		return err
	} else if exists {
		raw, err := os.ReadFile(authPath)
		if err != nil {
			return err
		}
		trimmed := strings.TrimSpace(string(raw))
		if trimmed != "" {
			var authMap map[string]any
			if err := json.Unmarshal(raw, &authMap); err != nil || authMap == nil {
				return fmt.Errorf("现有 %s JSON 格式损坏或非对象，已中止清理以防覆盖原认证文件", authPath)
			}
			removedKey := false
			for _, k := range []string{"OPENAI_API_KEY", "OPENAI_BASE_URL"} {
				if _, ok := authMap[k]; ok {
					delete(authMap, k)
					removedKey = true
				}
			}
			if removedKey {
				bak, err := writeCleanBackup(authPath, raw)
				if err != nil {
					return err
				}
				res.Backups = append(res.Backups, bak)
				if len(authMap) == 0 {
					if err := os.Remove(authPath); err != nil {
						return err
					}
					res.Cleaned = append(res.Cleaned, authPath+"（已移除）")
				} else {
					out, err := json.MarshalIndent(authMap, "", "  ")
					if err != nil {
						return err
					}
					if err := writeFileAtomic(authPath, append(out, '\n'), 0o600); err != nil {
						return err
					}
					res.Cleaned = append(res.Cleaned, authPath+"（已清除 API Key 并保留原生 ChatGPT OAuth 凭据）")
				}
				res.Changed = true
			}
		}
	}

	return nil
}

// stripMCoreCodexToml removes MCore custom provider declarations and top-level
// model/model_provider keys tied to mcore_custom while keeping all unrelated
// user settings and TOML sections ([projects.*], [profiles.*], [mcp_servers.*], etc.).
func stripMCoreCodexToml(content string) (string, bool) {
	norm := strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(norm, "\n")

	managed := strings.Contains(norm, "# Managed by MCore")
	usesMCoreProvider := false
	for _, line := range lines {
		trim := strings.TrimSpace(line)
		low := strings.ToLower(trim)
		if strings.HasPrefix(low, "model_provider") && strings.Contains(low, `"mcore_custom"`) {
			usesMCoreProvider = true
			break
		}
		if low == "[model_providers.mcore_custom]" {
			usesMCoreProvider = true
			break
		}
	}
	if !managed && !usesMCoreProvider {
		return content, false
	}

	var out []string
	inSection := false
	skipSection := false
	changed := false

	for _, line := range lines {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "[") && strings.HasSuffix(trim, "]") {
			inSection = true
			secName := strings.ToLower(strings.TrimSpace(trim[1 : len(trim)-1]))
			skipSection = secName == "model_providers.mcore_custom"
			if skipSection {
				changed = true
				continue
			}
			out = append(out, line)
			continue
		}
		if inSection {
			if skipSection {
				continue
			}
			out = append(out, line)
			continue
		}
		// Top-level keys/comments before the first [section]
		low := strings.ToLower(trim)
		if strings.HasPrefix(trim, "# Managed by MCore") {
			changed = true
			continue
		}
		if strings.HasPrefix(low, "model_provider") && strings.Contains(low, `"mcore_custom"`) {
			changed = true
			continue
		}
		if (managed || usesMCoreProvider) && isTomlKeyLine(low, "model") {
			changed = true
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

func isTomlKeyLine(trimmedLower, key string) bool {
	if !strings.HasPrefix(trimmedLower, key) {
		return false
	}
	rest := strings.TrimSpace(trimmedLower[len(key):])
	return strings.HasPrefix(rest, "=")
}

func cleanClaudeConfig(userHome string, res *CleanResult) error {
	claudeConfigMu.Lock()
	defer claudeConfigMu.Unlock()

	rootFS, claudeDir, dirExisted, err := openSafeClaudeRoot(userHome, false)
	if err != nil {
		return err
	}
	if rootFS == nil {
		return nil
	}
	defer rootFS.Close()

	snap, err := captureClaudeSnapshot(rootFS, claudeDir, dirExisted)
	if err != nil {
		return err
	}
	cfgPath := filepath.Join(claudeDir, claudeSettingsFile)
	teleState, err := loadTelemetryStateFromRoot(rootFS, claudeDir)
	if err != nil {
		return err
	}

	cleanupBakMarker := func() {
		bakMarker := filepath.Join(claudeDir, ".mcore-claude-env.bak.json")
		if ok, berr := rootEnsureRegularIfExists(rootFS, ".mcore-claude-env.bak.json", bakMarker); berr == nil && ok {
			_ = rootFS.Remove(".mcore-claude-env.bak.json")
		}
	}

	if !snap.SettingsExisted || strings.TrimSpace(string(snap.SettingsBytes)) == "" {
		if snap.StateExisted {
			teleState.Managed = map[string]managedEnvRecord{}
			stateChanged, serr := saveTelemetryStateInRoot(rootFS, claudeDir, snap, teleState)
			if serr != nil {
				return serr
			}
			if stateChanged {
				res.Changed = true
			}
		}
		cleanupBakMarker()
		return nil
	}

	raw := snap.SettingsBytes
	var root map[string]any
	if err := json.Unmarshal(raw, &root); err != nil || root == nil {
		return fmt.Errorf("现有 %s JSON 格式损坏或非对象，已中止清理以防覆盖原配置", cfgPath)
	}

	changed := false
	if _, ok := root["model"]; ok {
		delete(root, "model")
		changed = true
	}
	envMap, err := extractStrictEnvMap(root, cfgPath, false)
	if err != nil {
		return err
	}
	if envMap != nil {
		for _, k := range []string{
			"ANTHROPIC_BASE_URL",
			"ANTHROPIC_AUTH_TOKEN",
			"ANTHROPIC_API_KEY",
			"ANTHROPIC_MODEL",
			"ANTHROPIC_DEFAULT_SONNET_MODEL",
			"ANTHROPIC_DEFAULT_OPUS_MODEL",
			"ANTHROPIC_DEFAULT_HAIKU_MODEL",
		} {
			if _, exists := envMap[k]; exists {
				delete(envMap, k)
				changed = true
			}
		}
		// Revert only unmodified MCore-owned telemetry keys (preserving pre-existing user privacy settings).
		if applyManagedClaudeTelemetry(envMap, &teleState, false, false) {
			changed = true
		}
		if len(envMap) == 0 {
			delete(root, "env")
		} else {
			root["env"] = envMap
		}
	} else if len(teleState.Managed) > 0 {
		applyManagedClaudeTelemetry(nil, &teleState, false, false)
	}

	var settingsOut []byte
	if changed && len(root) > 0 {
		out, err := json.MarshalIndent(root, "", "  ")
		if err != nil {
			return err
		}
		settingsOut = append(out, '\n')
		if len(settingsOut) > maxClaudeConfigBytes {
			return fmt.Errorf("待写入配置文件 %s 超过 4 MiB 安全上限", cfgPath)
		}
	}
	if _, err := encodeTelemetryState(teleState); err != nil {
		return err
	}

	if changed {
		bak, err := writeCleanBackup(cfgPath, raw)
		if err != nil {
			return err
		}
		res.Backups = append(res.Backups, bak)
		if len(root) == 0 {
			if err := rootFS.Remove(claudeSettingsFile); err != nil {
				return err
			}
			res.Cleaned = append(res.Cleaned, cfgPath+"（已移除）")
		} else {
			if err := rootWriteFileAtomic(rootFS, claudeSettingsFile, cfgPath, settingsOut); err != nil {
				return err
			}
			res.Cleaned = append(res.Cleaned, cfgPath+"（已清理网关与模型字段，保留 hooks/plugins/代理等配置）")
		}
	}

	stateChanged, err := saveTelemetryStateInRoot(rootFS, claudeDir, snap, teleState)
	if err != nil {
		if changed {
			if rbErr := restoreSnapshotInRoot(rootFS, claudeDir, snap); rbErr != nil {
				return fmt.Errorf("更新遥测归属状态失败 (%v)，且回滚原配置失败 (%w)", err, rbErr)
			}
			return fmt.Errorf("更新遥测归属状态失败（已回滚 %s）: %w", cfgPath, err)
		}
		return err
	}
	if changed || stateChanged {
		res.Changed = true
	}
	cleanupBakMarker()
	return nil
}

func cleanAgyConfig(userHome string, res *CleanResult) error {
	cfgPath := filepath.Join(userHome, ".gemini", "antigravity-cli", "settings.json")
	exists, err := ensureRegularIfExists(cfgPath)
	if err != nil {
		return err
	}
	if !exists {
		return nil
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(raw)) == "" {
		return nil
	}
	var root map[string]any
	if err := json.Unmarshal(raw, &root); err != nil || root == nil {
		return fmt.Errorf("现有 %s JSON 格式损坏或非对象，已中止清理以防覆盖原配置", cfgPath)
	}
	changed := false
	for _, k := range []string{"configuredBy", "configuredAt"} {
		if _, ok := root[k]; ok {
			delete(root, k)
			changed = true
		}
	}
	if !changed {
		return nil
	}
	bak, err := writeCleanBackup(cfgPath, raw)
	if err != nil {
		return err
	}
	res.Backups = append(res.Backups, bak)
	if len(root) == 0 {
		if err := os.Remove(cfgPath); err != nil {
			return err
		}
		res.Cleaned = append(res.Cleaned, cfgPath+"（已移除）")
	} else {
		out, err := json.MarshalIndent(root, "", "  ")
		if err != nil {
			return err
		}
		if err := writeFileAtomic(cfgPath, append(out, '\n'), 0o600); err != nil {
			return err
		}
		res.Cleaned = append(res.Cleaned, cfgPath+"（已移除 MCore 标记并保留其余设置）")
	}
	res.Changed = true
	return nil
}

func cleanEgoConfig(userHome string, res *CleanResult) error {
	cfgPath := filepath.Join(userHome, ".ego-lite", "mcore-proxy.json")
	exists, err := ensureRegularIfExists(cfgPath)
	if err != nil {
		return err
	}
	if !exists {
		return nil
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		return err
	}
	bak, err := writeCleanBackup(cfgPath, raw)
	if err != nil {
		return err
	}
	res.Backups = append(res.Backups, bak)
	if err := os.Remove(cfgPath); err != nil {
		return err
	}
	res.Cleaned = append(res.Cleaned, cfgPath+"（已移除）")
	res.Changed = true
	return nil
}

func detectLingeringEnvVars(names []string) []string {
	var found []string
	for _, name := range names {
		if strings.TrimSpace(os.Getenv(name)) != "" {
			found = append(found, name)
		}
	}
	return found
}

// isToolConfiguredByMCore inspects a tool's config file to determine whether MCore gateway
// configuration is currently active (so cleaning MCore entries while keeping user sections reflects accurately).
func isToolConfiguredByMCore(id ToolID, cfgPath string) bool {
	raw, err := os.ReadFile(cfgPath)
	if err != nil || len(strings.TrimSpace(string(raw))) == 0 {
		return false
	}
	text := string(raw)
	switch id {
	case ToolCodex:
		low := strings.ToLower(text)
		return strings.Contains(text, "# Managed by MCore") ||
			strings.Contains(low, "[model_providers.mcore_custom]") ||
			strings.Contains(low, `model_provider = "mcore_custom"`)
	case ToolClaude:
		var root map[string]any
		if json.Unmarshal(raw, &root) != nil || root == nil {
			return false
		}
		envMap, _ := root["env"].(map[string]any)
		if envMap == nil {
			return false
		}
		for _, k := range []string{"ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_API_KEY"} {
			if s, ok := envMap[k].(string); ok && strings.TrimSpace(s) != "" {
				return true
			}
		}
		return false
	case ToolAgy:
		var root map[string]any
		if json.Unmarshal(raw, &root) != nil || root == nil {
			return false
		}
		v, _ := root["configuredBy"].(string)
		return strings.EqualFold(strings.TrimSpace(v), "mcore")
	default:
		return true
	}
}
