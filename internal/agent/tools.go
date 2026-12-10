package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// BuiltinTools returns workspace-scoped pure-Go tools for the MCore AI coding & editing agent.
func BuiltinTools(workspaceDir func() string) []Tool {
	return []Tool{
		&listDirTool{ws: workspaceDir},
		&readFileTool{ws: workspaceDir},
		&grepSearchTool{ws: workspaceDir},
		&writeFileTool{ws: workspaceDir},
		&editFileTool{ws: workspaceDir},
		&runCommandTool{ws: workspaceDir},
	}
}

// safeResolve keeps file operations strictly within the configured workspace root.
func safeResolve(root, rel string) (abs string, cleanRel string, err error) {
	if strings.TrimSpace(root) == "" {
		return "", "", fmt.Errorf("未配置工作区目录")
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", "", err
	}
	if rel == "" || rel == "." {
		return absRoot, ".", nil
	}
	var candidate string
	if filepath.IsAbs(rel) {
		candidate = filepath.Clean(rel)
	} else {
		candidate = filepath.Clean(filepath.Join(absRoot, rel))
	}
	relPath, err := filepath.Rel(absRoot, candidate)
	if err != nil {
		return "", "", err
	}
	if relPath == ".." || strings.HasPrefix(relPath, ".."+string(os.PathSeparator)) {
		return "", "", fmt.Errorf("安全限制：路径 %q 超出当前工作区 %q", rel, absRoot)
	}
	return candidate, filepath.ToSlash(relPath), nil
}

// --- list_dir ---

type listDirTool struct{ ws func() string }

func (t *listDirTool) Spec() ToolSpec {
	return ToolSpec{
		Name:        "list_dir",
		Description: "列出工作区指定目录下的文件和子目录",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"path": map[string]any{"type": "string", "description": "相对工作区的路径，默认 ."},
			},
		},
		Source: "builtin",
	}
}

func (t *listDirTool) Execute(_ context.Context, args json.RawMessage) ToolOutput {
	var in struct {
		Path string `json:"path"`
	}
	_ = json.Unmarshal(args, &in)
	abs, rel, err := safeResolve(t.ws(), in.Path)
	if err != nil {
		return ToolOutput{Content: err.Error(), IsError: true}
	}
	entries, err := os.ReadDir(abs)
	if err != nil {
		return ToolOutput{Content: err.Error(), IsError: true}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "目录 %s (%d 项):\n", rel, len(entries))
	limit := 120
	for i, e := range entries {
		if i >= limit {
			fmt.Fprintf(&b, "... 另有 %d 项已省略\n", len(entries)-limit)
			break
		}
		if e.IsDir() {
			fmt.Fprintf(&b, "  [DIR]  %s/\n", e.Name())
		} else {
			info, _ := e.Info()
			var sz int64
			if info != nil {
				sz = info.Size()
			}
			fmt.Fprintf(&b, "  [FILE] %s (%d B)\n", e.Name(), sz)
		}
	}
	return ToolOutput{Content: b.String()}
}

// --- read_file ---

type readFileTool struct{ ws func() string }

func (t *readFileTool) Spec() ToolSpec {
	return ToolSpec{
		Name:        "read_file",
		Description: "读取工作区内的文本文件内容（可按行号区间截取）",
		Parameters: map[string]any{
			"type":     "object",
			"required": []string{"path"},
			"properties": map[string]any{
				"path":       map[string]any{"type": "string", "description": "相对工作区的文件路径"},
				"start_line": map[string]any{"type": "integer", "description": "起始行号（从 1 开始，可选）"},
				"end_line":   map[string]any{"type": "integer", "description": "结束行号（包含，可选）"},
			},
		},
		Source: "builtin",
	}
}

func (t *readFileTool) Execute(_ context.Context, args json.RawMessage) ToolOutput {
	var in struct {
		Path      string `json:"path"`
		StartLine int    `json:"start_line"`
		EndLine   int    `json:"end_line"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return ToolOutput{Content: "参数解析失败: " + err.Error(), IsError: true}
	}
	abs, rel, err := safeResolve(t.ws(), in.Path)
	if err != nil {
		return ToolOutput{Content: err.Error(), IsError: true}
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return ToolOutput{Content: err.Error(), IsError: true}
	}
	if len(data) > 512*1024 {
		data = data[:512*1024]
	}
	lines := strings.Split(string(data), "\n")
	start := 1
	if in.StartLine > 1 {
		start = in.StartLine
	}
	end := len(lines)
	if in.EndLine > 0 && in.EndLine < end {
		end = in.EndLine
	}
	if start > len(lines) {
		return ToolOutput{Content: fmt.Sprintf("%s 共 %d 行，start_line 超出范围", rel, len(lines)), IsError: true}
	}
	if end-start+1 > 400 {
		end = start + 399
	}
	var b strings.Builder
	fmt.Fprintf(&b, "文件 %s (第 %d-%d 行 / 共 %d 行):\n", rel, start, end, len(lines))
	for i := start; i <= end; i++ {
		fmt.Fprintf(&b, "%4d | %s\n", i, lines[i-1])
	}
	return ToolOutput{Content: b.String()}
}

// --- grep_search ---

type grepSearchTool struct{ ws func() string }

func (t *grepSearchTool) Spec() ToolSpec {
	return ToolSpec{
		Name:        "grep_search",
		Description: "在工作区文本文件中快速搜索关键词（跳过 .git / node_modules / build）",
		Parameters: map[string]any{
			"type":     "object",
			"required": []string{"query"},
			"properties": map[string]any{
				"query": map[string]any{"type": "string", "description": "要搜索的文本关键词"},
				"path":  map[string]any{"type": "string", "description": "搜索子目录，默认 ."},
			},
		},
		Source: "builtin",
	}
}

func (t *grepSearchTool) Execute(ctx context.Context, args json.RawMessage) ToolOutput {
	var in struct {
		Query string `json:"query"`
		Path  string `json:"path"`
	}
	if err := json.Unmarshal(args, &in); err != nil || strings.TrimSpace(in.Query) == "" {
		return ToolOutput{Content: "必须提供非空 query 参数", IsError: true}
	}
	abs, _, err := safeResolve(t.ws(), in.Path)
	if err != nil {
		return ToolOutput{Content: err.Error(), IsError: true}
	}
	root := t.ws()
	var matches []string
	const maxMatches = 60
	_ = filepath.WalkDir(abs, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || ctx.Err() != nil || len(matches) >= maxMatches {
			return fs.SkipAll
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "node_modules" || name == "build" || name == ".mygo" || name == "dist" {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() > 512*1024 {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil || bytes.IndexByte(data, 0) >= 0 {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		for idx, line := range strings.Split(string(data), "\n") {
			if strings.Contains(line, in.Query) {
				matches = append(matches, fmt.Sprintf("%s:%d: %s", rel, idx+1, strings.TrimSpace(line)))
				if len(matches) >= maxMatches {
					return fs.SkipAll
				}
			}
		}
		return nil
	})
	if len(matches) == 0 {
		return ToolOutput{Content: fmt.Sprintf("未找到包含 %q 的匹配项", in.Query)}
	}
	return ToolOutput{Content: strings.Join(matches, "\n")}
}

// --- write_file ---

type writeFileTool struct{ ws func() string }

func (t *writeFileTool) Spec() ToolSpec {
	return ToolSpec{
		Name:             "write_file",
		Description:      "在工作区内创建或覆写文件，并自动生成 Diff 供审阅",
		RequiresApproval: true,
		Parameters: map[string]any{
			"type":     "object",
			"required": []string{"path", "content"},
			"properties": map[string]any{
				"path":    map[string]any{"type": "string", "description": "相对工作区的文件路径"},
				"content": map[string]any{"type": "string", "description": "完整文件内容"},
			},
		},
		Source: "builtin",
	}
}

func (t *writeFileTool) Execute(_ context.Context, args json.RawMessage) ToolOutput {
	var in struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal(args, &in); err != nil || in.Path == "" {
		return ToolOutput{Content: "需要 path 和 content 参数", IsError: true}
	}
	abs, rel, err := safeResolve(t.ws(), in.Path)
	if err != nil {
		return ToolOutput{Content: err.Error(), IsError: true}
	}
	var before string
	created := false
	if old, err := os.ReadFile(abs); err == nil {
		before = string(old)
	} else if os.IsNotExist(err) {
		created = true
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return ToolOutput{Content: err.Error(), IsError: true}
	}
	if err := os.WriteFile(abs, []byte(in.Content), 0o644); err != nil {
		return ToolOutput{Content: err.Error(), IsError: true}
	}
	return ToolOutput{
		Content: fmt.Sprintf("已写入 %s (%d 字节)", rel, len(in.Content)),
		FileChange: &FileChange{
			Path:      abs,
			RelPath:   rel,
			Before:    before,
			After:     in.Content,
			Created:   created,
			Timestamp: time.Now(),
		},
	}
}

// --- edit_file ---

type editFileTool struct{ ws func() string }

func (t *editFileTool) Spec() ToolSpec {
	return ToolSpec{
		Name:             "edit_file",
		Description:      "精确替换工作区文件中的指定文本片段，并生成 Diff 供审阅",
		RequiresApproval: true,
		Parameters: map[string]any{
			"type":     "object",
			"required": []string{"path", "target", "replacement"},
			"properties": map[string]any{
				"path":        map[string]any{"type": "string"},
				"target":      map[string]any{"type": "string", "description": "要替换的精确原文本"},
				"replacement": map[string]any{"type": "string", "description": "替换后的新文本"},
			},
		},
		Source: "builtin",
	}
}

func (t *editFileTool) Execute(_ context.Context, args json.RawMessage) ToolOutput {
	var in struct {
		Path        string `json:"path"`
		Target      string `json:"target"`
		Replacement string `json:"replacement"`
	}
	if err := json.Unmarshal(args, &in); err != nil || in.Path == "" || in.Target == "" {
		return ToolOutput{Content: "需要 path、target、replacement 参数", IsError: true}
	}
	abs, rel, err := safeResolve(t.ws(), in.Path)
	if err != nil {
		return ToolOutput{Content: err.Error(), IsError: true}
	}
	oldBytes, err := os.ReadFile(abs)
	if err != nil {
		return ToolOutput{Content: err.Error(), IsError: true}
	}
	before := string(oldBytes)
	if !strings.Contains(before, in.Target) {
		return ToolOutput{Content: fmt.Sprintf("%s 中未找到精确匹配的 target 文本", rel), IsError: true}
	}
	after := strings.Replace(before, in.Target, in.Replacement, 1)
	if err := os.WriteFile(abs, []byte(after), 0o644); err != nil {
		return ToolOutput{Content: err.Error(), IsError: true}
	}
	return ToolOutput{
		Content: fmt.Sprintf("已更新 %s", rel),
		FileChange: &FileChange{
			Path:      abs,
			RelPath:   rel,
			Before:    before,
			After:     after,
			Timestamp: time.Now(),
		},
	}
}

// --- run_command ---

type runCommandTool struct{ ws func() string }

func (t *runCommandTool) Spec() ToolSpec {
	return ToolSpec{
		Name:             "run_command",
		Description:      "在当前工作区目录执行本地 Shell 命令（带超时与输出截断）",
		RequiresApproval: true,
		Parameters: map[string]any{
			"type":     "object",
			"required": []string{"command"},
			"properties": map[string]any{
				"command": map[string]any{"type": "string", "description": "要执行的命令字符串"},
			},
		},
		Source: "builtin",
	}
}

func (t *runCommandTool) Execute(ctx context.Context, args json.RawMessage) ToolOutput {
	var in struct {
		Command string `json:"command"`
	}
	if err := json.Unmarshal(args, &in); err != nil || strings.TrimSpace(in.Command) == "" {
		return ToolOutput{Content: "必须提供 command 参数", IsError: true}
	}
	runCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		shell := "pwsh"
		if _, err := exec.LookPath("pwsh"); err != nil {
			shell = "powershell"
		}
		cmd = exec.CommandContext(runCtx, shell, "-NoLogo", "-NoProfile", "-Command", in.Command)
	} else {
		cmd = exec.CommandContext(runCtx, "sh", "-c", in.Command)
	}
	cmd.Dir = t.ws()
	hideWindowIfWindows(cmd)
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	out := buf.String()
	if len(out) > 16*1024 {
		out = out[:16*1024] + "\n...（输出超过 16KB 已截断）"
	}
	if err != nil {
		return ToolOutput{Content: fmt.Sprintf("命令执行失败 (%v):\n%s", err, out), IsError: true}
	}
	if strings.TrimSpace(out) == "" {
		out = "(命令成功退出，无输出)"
	}
	return ToolOutput{Content: out}
}
