package clitools

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// LatestCLIModelSet holds the selected target models for syncing configured AI CLI tools.
type LatestCLIModelSet struct {
	ClaudeDefault string
	ClaudeSonnet  string
	ClaudeOpus    string
	ClaudeHaiku   string
	Codex         string
}

// SyncCLIResult summarizes which configured CLI tools were updated or skipped.
type SyncCLIResult struct {
	Selected       LatestCLIModelSet
	UpdatedClients []string
	SkippedClients []string
}

// PickLatestCLIModels chooses appropriate Claude and Codex models from the available model list.
func PickLatestCLIModels(available []string, fallbackChatModel string) LatestCLIModelSet {
	var out LatestCLIModelSet
	var claudeAll, codexAll []string
	for _, raw := range available {
		m := strings.TrimSpace(raw)
		if m == "" {
			continue
		}
		low := strings.ToLower(m)
		if strings.Contains(low, "image") || strings.Contains(low, "embed") || strings.Contains(low, "tts") || strings.Contains(low, "whisper") {
			continue
		}
		if strings.Contains(low, "claude") {
			claudeAll = append(claudeAll, m)
			switch {
			case strings.Contains(low, "sonnet") && out.ClaudeSonnet == "":
				out.ClaudeSonnet = m
			case strings.Contains(low, "opus") && out.ClaudeOpus == "":
				out.ClaudeOpus = m
			case strings.Contains(low, "haiku") && out.ClaudeHaiku == "":
				out.ClaudeHaiku = m
			}
		}
		if strings.Contains(low, "codex") || strings.HasPrefix(low, "gpt-5") || strings.HasPrefix(low, "gpt-6") || strings.HasPrefix(low, "o3") || strings.HasPrefix(low, "o4") {
			codexAll = append(codexAll, m)
		}
	}
	if out.ClaudeSonnet != "" {
		out.ClaudeDefault = out.ClaudeSonnet
	} else if out.ClaudeOpus != "" {
		out.ClaudeDefault = out.ClaudeOpus
	} else if len(claudeAll) > 0 {
		out.ClaudeDefault = claudeAll[0]
	} else if isClaudeModelName(fallbackChatModel) {
		out.ClaudeDefault = strings.TrimSpace(fallbackChatModel)
	}

	// Prefer explicit codex-named model first, then latest gpt-5/6/o-series, then fallbackChatModel.
	for _, m := range codexAll {
		if strings.Contains(strings.ToLower(m), "codex") {
			out.Codex = m
			break
		}
	}
	if out.Codex == "" && len(codexAll) > 0 {
		out.Codex = codexAll[0]
	}
	if out.Codex == "" && strings.TrimSpace(fallbackChatModel) != "" && !isClaudeModelName(fallbackChatModel) {
		out.Codex = strings.TrimSpace(fallbackChatModel)
	}
	return out
}

// SyncInstalledCLIModels refreshes already-configured local Claude Code and
// MCore-managed Codex configurations to the latest models from available.
func SyncInstalledCLIModels(userHome, baseURL, apiKey, proxyHTTP, fallbackModel string, available []string) (SyncCLIResult, error) {
	if strings.TrimSpace(userHome) == "" {
		var err error
		userHome, err = os.UserHomeDir()
		if err != nil {
			return SyncCLIResult{}, err
		}
	}
	selected := PickLatestCLIModels(available, fallbackModel)
	res := SyncCLIResult{Selected: selected}

	// 1. Refresh ~/.claude/settings.json only when already configured with gateway env.
	claudePath := filepath.Join(userHome, ".claude", "settings.json")
	if exists, err := ensureRegularIfExists(claudePath); err != nil {
		return res, err
	} else if exists && selected.ClaudeDefault != "" && isToolConfiguredByMCore(ToolClaude, claudePath) {
		raw, err := os.ReadFile(claudePath)
		if err != nil {
			return res, err
		}
		var root map[string]any
		if uerr := json.Unmarshal(raw, &root); uerr != nil || root == nil {
			return res, fmt.Errorf("现有 %s JSON 格式损坏，已中止同步", claudePath)
		}
		envMap, _ := root["env"].(map[string]any)
		if envMap == nil {
			envMap = map[string]any{}
		}
		cur, _ := root["model"].(string)
		if cur == "" {
			cur, _ = envMap["ANTHROPIC_MODEL"].(string)
		}
		next := promoteClaudeModelFamily(cur, selected)
		root["model"] = next
		envMap["ANTHROPIC_MODEL"] = next
		if selected.ClaudeSonnet != "" {
			envMap["ANTHROPIC_DEFAULT_SONNET_MODEL"] = selected.ClaudeSonnet
		}
		if selected.ClaudeOpus != "" {
			envMap["ANTHROPIC_DEFAULT_OPUS_MODEL"] = selected.ClaudeOpus
		}
		if selected.ClaudeHaiku != "" {
			envMap["ANTHROPIC_DEFAULT_HAIKU_MODEL"] = selected.ClaudeHaiku
		}
		if proxyHTTP != "" {
			if safeProxy, perr := validateHTTPProxyURL(proxyHTTP); perr == nil {
				envMap["HTTP_PROXY"] = safeProxy
				envMap["HTTPS_PROXY"] = safeProxy
			}
		}
		root["env"] = envMap
		out, merr := json.MarshalIndent(root, "", "  ")
		if merr != nil {
			return res, merr
		}
		if werr := writeFileAtomic(claudePath, append(out, '\n'), 0o600); werr != nil {
			return res, werr
		}
		res.UpdatedClients = append(res.UpdatedClients, "claude ("+next+")")
	} else {
		res.SkippedClients = append(res.SkippedClients, "claude")
	}

	// 2. Refresh ~/.codex/config.toml only when already managed by MCore.
	codexPath := filepath.Join(userHome, ".codex", "config.toml")
	if exists, err := ensureRegularIfExists(codexPath); err != nil {
		return res, err
	} else if exists && selected.Codex != "" && isToolConfiguredByMCore(ToolCodex, codexPath) {
		raw, err := os.ReadFile(codexPath)
		if err != nil {
			return res, err
		}
		updated := updateCodexTopLevelModel(string(raw), selected.Codex)
		if werr := writeFileAtomic(codexPath, []byte(updated), 0o600); werr != nil {
			return res, werr
		}
		res.UpdatedClients = append(res.UpdatedClients, "codex ("+selected.Codex+")")
	} else {
		res.SkippedClients = append(res.SkippedClients, "codex")
	}

	return res, nil
}

func updateCodexTopLevelModel(content, newModel string) string {
	norm := strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	replaced := false
	inSection := false
	var out []string
	for _, line := range lines {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "[") && strings.HasSuffix(trim, "]") {
			if !inSection && !replaced {
				out = append(out, fmt.Sprintf("model = %q", newModel))
				replaced = true
			}
			inSection = true
		}
		if !inSection && isTomlKeyLine(strings.ToLower(trim), "model") {
			if !replaced {
				out = append(out, fmt.Sprintf("model = %q", newModel))
				replaced = true
			}
			continue
		}
		out = append(out, line)
	}
	if !replaced {
		out = append([]string{fmt.Sprintf("model = %q", newModel)}, out...)
	}
	return strings.TrimRight(strings.Join(out, "\n"), "\n") + "\n"
}

func promoteClaudeModelFamily(cur string, set LatestCLIModelSet) string {
	low := strings.ToLower(strings.TrimSpace(cur))
	switch {
	case strings.Contains(low, "opus") && set.ClaudeOpus != "":
		return set.ClaudeOpus
	case strings.Contains(low, "haiku") && set.ClaudeHaiku != "":
		return set.ClaudeHaiku
	case strings.Contains(low, "sonnet") && set.ClaudeSonnet != "":
		return set.ClaudeSonnet
	default:
		return set.ClaudeDefault
	}
}
