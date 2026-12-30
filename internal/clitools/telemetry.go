package clitools

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

const (
	claudeDirName      = ".claude"
	claudeSettingsFile = "settings.json"
	telemetryStateFile = ".mcore-telemetry-state.json"

	maxClaudeConfigBytes = 4 * 1024 * 1024
)

// claudeConfigMu serializes all read-modify-write transactions on ~/.claude/settings.json
// and its companion ownership state file so concurrent UI/background calls cannot interleave.
var claudeConfigMu sync.Mutex

// ClaudeTelemetryOptOutEnv returns the official environment variables written into
// ~/.claude/settings.json ("env") to suppress non-essential telemetry, error reporting,
// surveys, and feedback traffic in Claude Code CLI.
func ClaudeTelemetryOptOutEnv() map[string]string {
	return map[string]string{
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1",
		"DISABLE_TELEMETRY":                        "1",
		"DISABLE_ERROR_REPORTING":                  "1",
		"DISABLE_FEEDBACK_COMMAND":                 "1",
		"CLAUDE_CODE_DISABLE_FEEDBACK_SURVEY":      "1",
		"DO_NOT_TRACK":                             "1",
	}
}

// TerminalTelemetryOptOutEnv returns KEY=VALUE environment entries injected into
// MCore's embedded terminal sessions when CLI telemetry suppression is enabled.
func TerminalTelemetryOptOutEnv() []string {
	return []string{
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
		"DISABLE_TELEMETRY=1",
		"DISABLE_ERROR_REPORTING=1",
		"DISABLE_FEEDBACK_COMMAND=1",
		"CLAUDE_CODE_DISABLE_FEEDBACK_SURVEY=1",
		"DO_NOT_TRACK=1",
		"OTEL_SDK_DISABLED=true",
	}
}

// ClaudeConfigSnapshot captures the exact pre-operation bytes of ~/.claude/settings.json
// and its ownership state file for lossless byte-exact rollback.
type ClaudeConfigSnapshot struct {
	DirExisted      bool
	SettingsExisted bool
	SettingsBytes   []byte
	StateExisted    bool
	StateBytes      []byte
}

// TelemetryApplyResult summarizes what ApplyTelemetryOptOut changed on disk.
type TelemetryApplyResult struct {
	Enabled         bool
	Changed         bool
	SettingsChanged bool
	StateChanged    bool
	FilePaths       []string
	Snapshot        *ClaudeConfigSnapshot
}

type managedEnvRecord struct {
	HadPrev      bool   `json:"had_prev,omitempty"`
	Prev         any    `json:"prev,omitempty"`
	Applied      string `json:"applied,omitempty"`
	UserOverride bool   `json:"user_override,omitempty"`
}

type telemetryOwnershipState struct {
	Managed map[string]managedEnvRecord `json:"managed"`
}

// openSafeClaudeRoot opens userHome/.claude safely via homeRoot.OpenRoot(".claude") and proves via
// Lstat + os.SameFile(postInfo, claudeRoot.Stat(".")) that the opened directory fd is the exact
// non-symlink ".claude" directory (blocking internal relative symlinks as well as swap races).
func openSafeClaudeRoot(userHome string, createIfMissing bool) (*os.Root, string, bool, error) {
	dir := filepath.Join(userHome, claudeDirName)
	homeRoot, err := os.OpenRoot(userHome)
	if err != nil {
		return nil, dir, false, err
	}
	defer homeRoot.Close()

	dirExisted := false
	lstatInfo, lerr := homeRoot.Lstat(claudeDirName)
	if lerr == nil {
		if lstatInfo.Mode()&os.ModeSymlink != 0 {
			return nil, dir, false, fmt.Errorf("拒绝修改符号链接目录: %s", dir)
		}
		if !lstatInfo.IsDir() {
			return nil, dir, false, fmt.Errorf("目标路径不是目录: %s", dir)
		}
		dirExisted = true
	} else if os.IsNotExist(lerr) {
		if !createIfMissing {
			return nil, dir, false, nil
		}
		if mkErr := homeRoot.Mkdir(claudeDirName, 0o700); mkErr != nil && !os.IsExist(mkErr) {
			return nil, dir, false, mkErr
		}
	} else {
		return nil, dir, false, lerr
	}

	claudeRoot, err := homeRoot.OpenRoot(claudeDirName)
	if err != nil {
		return nil, dir, false, fmt.Errorf("安全打开配置目录 %s 失败: %w", dir, err)
	}
	postInfo, perr := homeRoot.Lstat(claudeDirName)
	if perr != nil || postInfo.Mode()&os.ModeSymlink != 0 || !postInfo.IsDir() {
		_ = claudeRoot.Close()
		return nil, dir, false, fmt.Errorf("配置目录安全校验失败（检测到符号链接或非目录）: %s", dir)
	}
	dotInfo, derr := claudeRoot.Stat(".")
	if derr != nil || !os.SameFile(postInfo, dotInfo) {
		_ = claudeRoot.Close()
		return nil, dir, false, fmt.Errorf("配置目录身份校验失败（可能存在符号链接重定向）: %s", dir)
	}
	return claudeRoot, dir, dirExisted, nil
}

func rootEnsureRegularIfExists(root *os.Root, name, fullPath string) (bool, error) {
	info, err := root.Lstat(name)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return false, fmt.Errorf("拒绝修改符号链接文件: %s", fullPath)
	}
	if !info.Mode().IsRegular() {
		return false, fmt.Errorf("目标路径不是普通文件: %s", fullPath)
	}
	return true, nil
}

func randomTempSuffix() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// rootWriteFileAtomic enforces maxClaudeConfigBytes, creates an exclusive 0600 temp file inside
// root, writes + fsyncs it, re-checks the target entry is a regular file, and atomically renames it.
func rootWriteFileAtomic(root *os.Root, name, fullPath string, data []byte) error {
	if len(data) > maxClaudeConfigBytes {
		return fmt.Errorf("待写入配置文件 %s 超过 4 MiB 安全上限", fullPath)
	}
	if _, err := rootEnsureRegularIfExists(root, name, fullPath); err != nil {
		return err
	}
	tmpName := ".mcore-" + randomTempSuffix() + ".tmp"
	f, err := root.OpenFile(tmpName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	cleanup := func() { _ = root.Remove(tmpName) }
	if runtime.GOOS != "windows" {
		if err := f.Chmod(0o600); err != nil {
			_ = f.Close()
			cleanup()
			return err
		}
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		cleanup()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		cleanup()
		return err
	}
	if err := f.Close(); err != nil {
		cleanup()
		return err
	}
	if _, err := rootEnsureRegularIfExists(root, name, fullPath); err != nil {
		cleanup()
		return err
	}
	if err := root.Rename(tmpName, name); err != nil {
		cleanup()
		return err
	}
	return nil
}

// rootReadRegularFile opens name inside root safely (O_NOFOLLOW|O_NONBLOCK on Unix), verifies the
// actual opened file descriptor is a regular file matching the non-symlink directory entry via
// os.SameFile, and reads up to maxClaudeConfigBytes without blocking on FIFOs or following symlinks.
func rootReadRegularFile(root *os.Root, name, fullPath string) (bool, []byte, error) {
	preInfo, err := root.Lstat(name)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil, nil
		}
		return false, nil, err
	}
	if preInfo.Mode()&os.ModeSymlink != 0 {
		return false, nil, fmt.Errorf("拒绝读取符号链接文件: %s", fullPath)
	}
	if !preInfo.Mode().IsRegular() {
		return false, nil, fmt.Errorf("拒绝读取非普通文件: %s", fullPath)
	}

	f, err := openRegularFileInRoot(root, name)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil, nil
		}
		return false, nil, fmt.Errorf("安全打开文件 %s 失败: %w", fullPath, err)
	}
	defer f.Close()

	fStat, err := f.Stat()
	if err != nil {
		return false, nil, err
	}
	if !fStat.Mode().IsRegular() {
		return false, nil, fmt.Errorf("文件句柄非普通文件: %s", fullPath)
	}
	postInfo, err := root.Lstat(name)
	if err != nil {
		return false, nil, err
	}
	if postInfo.Mode()&os.ModeSymlink != 0 || !postInfo.Mode().IsRegular() || !os.SameFile(preInfo, fStat) || !os.SameFile(postInfo, fStat) {
		return false, nil, fmt.Errorf("文件身份校验失败（检测到并发替换或符号链接）: %s", fullPath)
	}

	raw, err := io.ReadAll(io.LimitReader(f, maxClaudeConfigBytes+1))
	if err != nil {
		return false, nil, err
	}
	if len(raw) > maxClaudeConfigBytes {
		return false, nil, fmt.Errorf("配置文件 %s 超过 4 MiB 安全上限", fullPath)
	}
	return true, raw, nil
}

func captureClaudeSnapshot(root *os.Root, dir string, dirExisted bool) (*ClaudeConfigSnapshot, error) {
	snap := &ClaudeConfigSnapshot{DirExisted: dirExisted}
	settingsPath := filepath.Join(dir, claudeSettingsFile)
	if exists, raw, err := rootReadRegularFile(root, claudeSettingsFile, settingsPath); err != nil {
		return nil, err
	} else if exists {
		snap.SettingsExisted = true
		snap.SettingsBytes = raw
	}
	statePath := filepath.Join(dir, telemetryStateFile)
	if exists, raw, err := rootReadRegularFile(root, telemetryStateFile, statePath); err != nil {
		return nil, err
	} else if exists {
		snap.StateExisted = true
		snap.StateBytes = raw
	}
	return snap, nil
}

func restoreSnapshotInRoot(root *os.Root, dir string, snap *ClaudeConfigSnapshot) error {
	if snap == nil {
		return nil
	}
	var errs []string
	settingsPath := filepath.Join(dir, claudeSettingsFile)
	if snap.SettingsExisted {
		if err := rootWriteFileAtomic(root, claudeSettingsFile, settingsPath, snap.SettingsBytes); err != nil {
			errs = append(errs, fmt.Sprintf("恢复 %s 失败: %v", settingsPath, err))
		}
	} else {
		if exists, err := rootEnsureRegularIfExists(root, claudeSettingsFile, settingsPath); err != nil {
			errs = append(errs, err.Error())
		} else if exists {
			if err := root.Remove(claudeSettingsFile); err != nil {
				errs = append(errs, fmt.Sprintf("删除新增 %s 失败: %v", settingsPath, err))
			}
		}
	}
	statePath := filepath.Join(dir, telemetryStateFile)
	if snap.StateExisted {
		if err := rootWriteFileAtomic(root, telemetryStateFile, statePath, snap.StateBytes); err != nil {
			errs = append(errs, fmt.Sprintf("恢复 %s 失败: %v", statePath, err))
		}
	} else {
		if exists, err := rootEnsureRegularIfExists(root, telemetryStateFile, statePath); err != nil {
			errs = append(errs, err.Error())
		} else if exists {
			if err := root.Remove(telemetryStateFile); err != nil {
				errs = append(errs, fmt.Sprintf("删除新增 %s 失败: %v", statePath, err))
			}
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return nil
}

// RestoreClaudeConfigSnapshot restores ~/.claude/settings.json and its telemetry ownership file
// byte-for-byte from a pre-operation snapshot.
func RestoreClaudeConfigSnapshot(userHome string, snap *ClaudeConfigSnapshot) error {
	if snap == nil {
		return nil
	}
	if strings.TrimSpace(userHome) == "" {
		var err error
		userHome, err = os.UserHomeDir()
		if err != nil {
			return err
		}
	}
	claudeConfigMu.Lock()
	defer claudeConfigMu.Unlock()

	root, dir, _, err := openSafeClaudeRoot(userHome, snap.SettingsExisted || snap.StateExisted)
	if err != nil {
		return err
	}
	if root == nil {
		return nil
	}
	defer root.Close()
	return restoreSnapshotInRoot(root, dir, snap)
}

// extractStrictEnvMap returns root["env"] as a map, rejecting explicit null or non-object env fields
// so malformed or incompatible user settings are never silently overwritten.
func extractStrictEnvMap(root map[string]any, cfgPath string, createIfMissing bool) (map[string]any, error) {
	raw, exists := root["env"]
	if !exists {
		if !createIfMissing {
			return nil, nil
		}
		return map[string]any{}, nil
	}
	if raw == nil {
		return nil, fmt.Errorf("现有 %s 中 env 字段为 null 而非 JSON 对象，已中止写入以防丢失配置", cfgPath)
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("现有 %s 中 env 字段不是 JSON 对象，已中止写入以防丢失配置", cfgPath)
	}
	return m, nil
}

func loadTelemetryStateFromRoot(root *os.Root, dir string) (telemetryOwnershipState, error) {
	st := telemetryOwnershipState{Managed: map[string]managedEnvRecord{}}
	statePath := filepath.Join(dir, telemetryStateFile)
	exists, raw, err := rootReadRegularFile(root, telemetryStateFile, statePath)
	if err != nil || !exists {
		return st, err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return st, fmt.Errorf("现有 %s 为空白文件，已中止操作以防丢失归属记录", statePath)
	}
	var parsed telemetryOwnershipState
	if err := json.Unmarshal(raw, &parsed); err != nil || parsed.Managed == nil {
		return st, fmt.Errorf("现有 %s JSON 格式损坏或缺少 managed 对象，已中止操作以防误改环境变量", statePath)
	}
	allowed := ClaudeTelemetryOptOutEnv()
	for k, rec := range parsed.Managed {
		wantVal, ok := allowed[k]
		if !ok {
			return st, fmt.Errorf("现有 %s 包含非法托管键 %q，已中止操作以防误改无关环境变量", statePath, k)
		}
		if rec.UserOverride {
			if rec.Applied != "" || rec.HadPrev || rec.Prev != nil {
				return st, fmt.Errorf("现有 %s 中托管键 %q 的 user_override 记录字段不一致，已中止操作", statePath, k)
			}
			continue
		}
		if rec.Applied != wantVal {
			return st, fmt.Errorf("现有 %s 中托管键 %q 的 applied 值异常，已中止操作", statePath, k)
		}
		if !rec.HadPrev && rec.Prev != nil {
			return st, fmt.Errorf("现有 %s 中托管键 %q 的 had_prev 与 prev 不一致，已中止操作", statePath, k)
		}
	}
	return parsed, nil
}

func encodeTelemetryState(st telemetryOwnershipState) ([]byte, error) {
	if len(st.Managed) == 0 {
		return nil, nil
	}
	out, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return nil, err
	}
	out = append(out, '\n')
	if len(out) > maxClaudeConfigBytes {
		return nil, fmt.Errorf("遥测归属状态文件超过 4 MiB 安全上限")
	}
	return out, nil
}

func saveTelemetryStateInRoot(root *os.Root, dir string, snap *ClaudeConfigSnapshot, st telemetryOwnershipState) (bool, error) {
	statePath := filepath.Join(dir, telemetryStateFile)
	desiredBytes, err := encodeTelemetryState(st)
	if err != nil {
		return false, err
	}
	if len(desiredBytes) == 0 {
		if snap != nil && !snap.StateExisted {
			return false, nil
		}
		if exists, err := rootEnsureRegularIfExists(root, telemetryStateFile, statePath); err != nil {
			return false, err
		} else if exists {
			if err := root.Remove(telemetryStateFile); err != nil {
				return false, err
			}
			return true, nil
		}
		return false, nil
	}
	if snap != nil && snap.StateExisted && bytes.Equal(snap.StateBytes, desiredBytes) {
		return false, nil
	}
	if err := rootWriteFileAtomic(root, telemetryStateFile, statePath, desiredBytes); err != nil {
		return false, err
	}
	return true, nil
}

// applyManagedClaudeTelemetry applies (enabled=true) or reverts (enabled=false) MCore-owned
// telemetry env keys while recording and restoring pre-existing user values and persistently
// protecting manual user overrides across repeated Configure re-syncs.
func applyManagedClaudeTelemetry(envMap map[string]any, state *telemetryOwnershipState, enabled bool, preserveUserOverride bool) bool {
	if state.Managed == nil {
		state.Managed = map[string]managedEnvRecord{}
	}
	changed := false
	allowed := ClaudeTelemetryOptOutEnv()
	if enabled {
		for k, want := range allowed {
			curVal, exists := envMap[k]
			curStr, isStr := curVal.(string)
			if rec, already := state.Managed[k]; already {
				if rec.UserOverride {
					if preserveUserOverride {
						continue
					}
					if exists && isStr && curStr == want {
						delete(state.Managed, k)
						continue
					}
					state.Managed[k] = managedEnvRecord{
						HadPrev: exists,
						Prev:    curVal,
						Applied: want,
					}
					envMap[k] = want
					changed = true
					continue
				}
				if exists && isStr && curStr == want {
					continue
				}
				if preserveUserOverride {
					state.Managed[k] = managedEnvRecord{UserOverride: true}
					continue
				}
				state.Managed[k] = managedEnvRecord{
					HadPrev: exists,
					Prev:    curVal,
					Applied: want,
				}
				envMap[k] = want
				changed = true
				continue
			}
			if exists && isStr && curStr == want {
				continue
			}
			state.Managed[k] = managedEnvRecord{
				HadPrev: exists,
				Prev:    curVal,
				Applied: want,
			}
			envMap[k] = want
			changed = true
		}
		return changed
	}
	for k, rec := range state.Managed {
		if _, ok := allowed[k]; !ok {
			continue
		}
		if !rec.UserOverride && envMap != nil {
			curVal, exists := envMap[k]
			if exists {
				if curStr, ok := curVal.(string); ok && curStr == rec.Applied {
					if rec.HadPrev {
						envMap[k] = rec.Prev
					} else {
						delete(envMap, k)
					}
					changed = true
				}
			}
		}
		delete(state.Managed, k)
	}
	return changed
}

// DetectTelemetryOptOut reports whether ~/.claude/settings.json currently has
// all 6 Claude Code telemetry opt-out variables written.
func DetectTelemetryOptOut(userHome string) bool {
	if strings.TrimSpace(userHome) == "" {
		var err error
		userHome, err = os.UserHomeDir()
		if err != nil {
			return false
		}
	}
	claudeConfigMu.Lock()
	defer claudeConfigMu.Unlock()

	root, dir, _, err := openSafeClaudeRoot(userHome, false)
	if err != nil || root == nil {
		return false
	}
	defer root.Close()

	cfgPath := filepath.Join(dir, claudeSettingsFile)
	exists, raw, err := rootReadRegularFile(root, claudeSettingsFile, cfgPath)
	if err != nil || !exists || len(strings.TrimSpace(string(raw))) == 0 {
		return false
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil || parsed == nil {
		return false
	}
	envMap, err := extractStrictEnvMap(parsed, cfgPath, false)
	if err != nil || envMap == nil {
		return false
	}
	for k, want := range ClaudeTelemetryOptOutEnv() {
		if got, _ := envMap[k].(string); got != want {
			return false
		}
	}
	return true
}

// ApplyTelemetryOptOut atomically writes (enabled=true) or reverts MCore-owned (enabled=false)
// telemetry opt-out environment variables in ~/.claude/settings.json.
func ApplyTelemetryOptOut(userHome string, enabled bool) (TelemetryApplyResult, error) {
	return ApplyTelemetryOptOutWithCommit(userHome, enabled, nil)
}

// ApplyTelemetryOptOutWithCommit executes the full dual-file ~/.claude update AND optional
// caller commitFn (e.g. persisting MCore config) inside claudeConfigMu. If any step or
// commitFn fails, both ~/.claude/settings.json and its ownership state file are rolled back
// byte-for-byte from the pre-op snapshot while still holding claudeConfigMu.
func ApplyTelemetryOptOutWithCommit(userHome string, enabled bool, commitFn func() error) (TelemetryApplyResult, error) {
	if strings.TrimSpace(userHome) == "" {
		var err error
		userHome, err = os.UserHomeDir()
		if err != nil {
			return TelemetryApplyResult{Enabled: enabled}, err
		}
	}
	claudeConfigMu.Lock()
	defer claudeConfigMu.Unlock()

	res := TelemetryApplyResult{Enabled: enabled}
	root, dir, dirExisted, err := openSafeClaudeRoot(userHome, enabled)
	if err != nil {
		return res, err
	}
	if root == nil {
		if commitFn != nil {
			if cerr := commitFn(); cerr != nil {
				return res, cerr
			}
		}
		return res, nil
	}
	defer root.Close()

	snap, err := captureClaudeSnapshot(root, dir, dirExisted)
	if err != nil {
		return res, err
	}
	res.Snapshot = snap

	cfgPath := filepath.Join(dir, claudeSettingsFile)
	state, err := loadTelemetryStateFromRoot(root, dir)
	if err != nil {
		return res, err
	}

	settingsChanged := false
	var settingsOut []byte
	if snap.SettingsExisted || enabled {
		parsed := map[string]any{}
		if snap.SettingsExisted && len(strings.TrimSpace(string(snap.SettingsBytes))) > 0 {
			var obj map[string]any
			if uerr := json.Unmarshal(snap.SettingsBytes, &obj); uerr != nil || obj == nil {
				return res, fmt.Errorf("现有 %s JSON 格式损坏或非对象，已中止写入以防覆盖原配置", cfgPath)
			}
			parsed = obj
		}
		envMap, eerr := extractStrictEnvMap(parsed, cfgPath, enabled)
		if eerr != nil {
			return res, eerr
		}
		if envMap != nil {
			settingsChanged = applyManagedClaudeTelemetry(envMap, &state, enabled, false)
			if settingsChanged || !snap.SettingsExisted {
				if len(envMap) == 0 {
					delete(parsed, "env")
				} else {
					parsed["env"] = envMap
				}
				out, merr := json.MarshalIndent(parsed, "", "  ")
				if merr != nil {
					return res, merr
				}
				settingsOut = append(out, '\n')
				settingsChanged = true
			}
		} else if !enabled && len(state.Managed) > 0 {
			applyManagedClaudeTelemetry(nil, &state, false, false)
		}
	} else if !enabled && len(state.Managed) > 0 {
		applyManagedClaudeTelemetry(nil, &state, false, false)
	}

	if settingsChanged && len(settingsOut) > maxClaudeConfigBytes {
		return res, fmt.Errorf("待写入配置文件 %s 超过 4 MiB 安全上限", cfgPath)
	}
	if _, err := encodeTelemetryState(state); err != nil {
		return res, err
	}

	rollbackLocked := func(opName string, cause error) (TelemetryApplyResult, error) {
		if rbErr := restoreSnapshotInRoot(root, dir, snap); rbErr != nil {
			return res, fmt.Errorf("%s (%v)，且回滚原配置失败 (%w)", opName, cause, rbErr)
		}
		return res, fmt.Errorf("%s（已按原快照回滚）: %w", opName, cause)
	}

	if settingsChanged {
		if err := rootWriteFileAtomic(root, claudeSettingsFile, cfgPath, settingsOut); err != nil {
			return res, err
		}
		res.SettingsChanged = true
	}

	stateChanged, err := saveTelemetryStateInRoot(root, dir, snap, state)
	if err != nil {
		if res.SettingsChanged {
			return rollbackLocked("写入遥测归属状态失败", err)
		}
		return res, err
	}
	res.StateChanged = stateChanged
	res.Changed = res.SettingsChanged || res.StateChanged

	if commitFn != nil {
		if cerr := commitFn(); cerr != nil {
			if res.Changed {
				return rollbackLocked("保存 MCore 遥测开关失败", cerr)
			}
			return res, cerr
		}
	}

	if res.SettingsChanged || snap.SettingsExisted {
		res.FilePaths = append(res.FilePaths, cfgPath)
	}
	return res, nil
}
