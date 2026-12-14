package climesh

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"mcore/internal/clitools"
	"mcore/internal/config"
)

// Manager executes and tracks cross-CLI delegations (both sync and async) with hop/cycle guardrails
// and durable file-based task storage under <homeDir>/mesh/tasks/<id>/.
type Manager struct {
	homeDir  string
	userHome string

	mu     sync.Mutex
	active map[string]*runningTask
}

type runningTask struct {
	cancel context.CancelFunc
	done   chan struct{}
	rec    TaskRecord
}

// NewManager creates a CLI Mesh manager anchored at homeDir.
func NewManager(homeDir, userHome string) *Manager {
	if strings.TrimSpace(homeDir) == "" {
		homeDir = config.DefaultHomeDir()
	}
	if strings.TrimSpace(userHome) == "" {
		userHome, _ = os.UserHomeDir()
	}
	return &Manager{
		homeDir:  homeDir,
		userHome: userHome,
		active:   map[string]*runningTask{},
	}
}

// TasksDir returns <homeDir>/mesh/tasks.
func (m *Manager) TasksDir() string {
	return filepath.Join(m.homeDir, "mesh", "tasks")
}

// WorktreesDir returns <homeDir>/mesh/worktrees.
func (m *Manager) WorktreesDir() string {
	return filepath.Join(m.homeDir, "mesh", "worktrees")
}

func (m *Manager) taskDir(id string) string {
	return filepath.Join(m.TasksDir(), id)
}

// NormalizeAgent canonicalizes an agent identifier ("agy" | "claude" | "codex").
func NormalizeAgent(agent string) (clitools.ToolID, error) {
	switch strings.ToLower(strings.TrimSpace(agent)) {
	case "agy", "antigravity":
		return clitools.ToolAgy, nil
	case "claude", "claude-code":
		return clitools.ToolClaude, nil
	case "codex":
		return clitools.ToolCodex, nil
	default:
		return "", fmt.Errorf("不支持的目标 CLI %q（仅支持 agy / claude / codex）", agent)
	}
}

// ValidateHopAndChain enforces recursion depth & cycle prevention using MCORE_AGENT_HOP / MCORE_AGENT_CHAIN.
func ValidateHopAndChain(target string, allowRepeat bool, curHop, maxHop int, curChain string) (nextHop int, nextChain string, err error) {
	if maxHop <= 0 {
		maxHop = DefaultMaxHop
	}
	if curHop < 0 {
		curHop = 0
	}
	if curHop >= maxHop {
		return 0, "", fmt.Errorf("已达到最大 CLI 嵌套深度上限 (%d/%d)，拒绝继续向 %s 委派以防死循环（链: %s）", curHop, maxHop, target, curChain)
	}
	parts := splitChain(curChain)
	if !allowRepeat {
		for _, p := range parts {
			if strings.EqualFold(p, target) {
				return 0, "", fmt.Errorf("检测到循环委派（链 %s 已包含 %s），已拦截防止死循环", curChain, target)
			}
		}
	}
	parts = append(parts, target)
	return curHop + 1, strings.Join(parts, "->"), nil
}

func splitChain(chain string) []string {
	raw := strings.Split(strings.TrimSpace(chain), "->")
	out := make([]string, 0, len(raw))
	for _, p := range raw {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func currentHopContext(caller string) (curHop, maxHop int, chain string) {
	curHop, _ = strconv.Atoi(strings.TrimSpace(os.Getenv(EnvHop)))
	maxHop, _ = strconv.Atoi(strings.TrimSpace(os.Getenv(EnvMaxHop)))
	if maxHop <= 0 {
		maxHop = DefaultMaxHop
	}
	chain = strings.TrimSpace(os.Getenv(EnvChain))
	if chain == "" {
		if c := strings.TrimSpace(caller); c != "" {
			chain = c
		} else if c := strings.TrimSpace(os.Getenv(EnvCaller)); c != "" {
			chain = c
		}
	}
	return curHop, maxHop, chain
}

// RunSync executes a delegated CLI task synchronously and returns its durable TaskRecord.
func (m *Manager) RunSync(ctx context.Context, req RunRequest) (TaskRecord, error) {
	req.Mode = "sync"
	rec, rt, err := m.startTask(ctx, req)
	if err != nil {
		return rec, err
	}
	<-rt.done
	if loaded, lerr := m.GetTask(rec.ID); lerr == nil {
		return loaded, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return rt.rec, nil
}

// DispatchAsync starts a delegated CLI task in the background and returns immediately with its task_id.
func (m *Manager) DispatchAsync(req RunRequest) (TaskRecord, error) {
	req.Mode = "async"
	rec, _, err := m.startTask(context.Background(), req)
	return rec, err
}

// Cancel terminates a running async task.
func (m *Manager) Cancel(id string) bool {
	m.mu.Lock()
	rt, ok := m.active[strings.TrimSpace(id)]
	m.mu.Unlock()
	if !ok || rt == nil {
		return false
	}
	rt.cancel()
	return true
}

// Wait blocks until all specified task IDs finish or timeout elapses, returning their latest records.
func (m *Manager) Wait(ctx context.Context, ids []string, timeout time.Duration) []TaskRecord {
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	for _, id := range ids {
		m.mu.Lock()
		rt := m.active[strings.TrimSpace(id)]
		m.mu.Unlock()
		if rt == nil {
			continue
		}
		select {
		case <-rt.done:
		case <-waitCtx.Done():
		}
	}

	out := make([]TaskRecord, 0, len(ids))
	for _, id := range ids {
		if rec, err := m.GetTask(strings.TrimSpace(id)); err == nil {
			out = append(out, rec)
		}
	}
	return out
}

// GetTask loads a single task record by ID.
func (m *Manager) GetTask(id string) (TaskRecord, error) {
	raw, err := os.ReadFile(filepath.Join(m.taskDir(id), "result.json"))
	if err != nil {
		return TaskRecord{}, err
	}
	var rec TaskRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return TaskRecord{}, err
	}
	return rec, nil
}

// ListTasks returns up to limit most recent tasks sorted newest first.
func (m *Manager) ListTasks(limit int) []TaskRecord {
	if limit <= 0 {
		limit = 20
	}
	ents, err := os.ReadDir(m.TasksDir())
	if err != nil {
		return nil
	}
	var out []TaskRecord
	for _, de := range ents {
		if !de.IsDir() {
			continue
		}
		if rec, err := m.GetTask(de.Name()); err == nil {
			out = append(out, rec)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].StartedAt != out[j].StartedAt {
			return out[i].StartedAt > out[j].StartedAt
		}
		return out[i].ID > out[j].ID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

func (m *Manager) startTask(parentCtx context.Context, req RunRequest) (TaskRecord, *runningTask, error) {
	toolID, err := NormalizeAgent(req.Agent)
	if err != nil {
		return TaskRecord{}, nil, err
	}
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		return TaskRecord{}, nil, fmt.Errorf("prompt 不能为空")
	}

	curHop, maxHop, curChain := currentHopContext(req.Caller)
	nextHop, nextChain, err := ValidateHopAndChain(string(toolID), req.AllowRepeat, curHop, maxHop, curChain)
	if err != nil {
		return TaskRecord{}, nil, err
	}

	cwd := strings.TrimSpace(req.Cwd)
	if cwd == "" {
		if cfg, cerr := config.Load(m.homeDir); cerr == nil && strings.TrimSpace(cfg.WorkspaceDir) != "" {
			cwd = cfg.WorkspaceDir
		} else {
			cwd, _ = os.Getwd()
		}
	}
	if info, serr := os.Stat(cwd); serr != nil || !info.IsDir() {
		return TaskRecord{}, nil, fmt.Errorf("无效工作目录 %q", cwd)
	}

	st := clitools.DetectOne(toolID, m.userHome, true)
	if !st.Installed || st.BinaryPath == "" {
		return TaskRecord{}, nil, fmt.Errorf("本机未检测到 %s，请先在 MCore 安装", toolID)
	}

	taskID := fmt.Sprintf("mesh-%s-%d", string(toolID), time.Now().UnixNano()%1_000_000_000)
	tDir := m.taskDir(taskID)
	if err := os.MkdirAll(tDir, 0o700); err != nil {
		return TaskRecord{}, nil, err
	}

	workDir := cwd
	var wtPath, wtBranch string
	if req.Worktree {
		if createdPath, branch, werr := m.createGitWorktree(cwd, taskID); werr == nil {
			workDir = createdPath
			wtPath = createdPath
			wtBranch = branch
		}
	}

	timeoutSec := req.TimeoutSec
	if timeoutSec <= 0 {
		timeoutSec = 300
	}
	if timeoutSec > 1800 {
		timeoutSec = 1800
	}
	mode := req.Mode
	if mode == "" {
		mode = "sync"
	}

	caller := strings.TrimSpace(req.Caller)
	if caller == "" {
		caller = strings.TrimSpace(os.Getenv(EnvCaller))
	}
	if caller == "" {
		caller = "coordinator"
	}

	rec := TaskRecord{
		ID:             taskID,
		Agent:          string(toolID),
		Caller:         caller,
		Chain:          nextChain,
		Hop:            nextHop,
		Mode:           mode,
		Cwd:            cwd,
		WorktreePath:   wtPath,
		WorktreeBranch: wtBranch,
		Prompt:         prompt,
		Status:         StatusRunning,
		ConversationID: strings.TrimSpace(req.ConversationID),
		StartedAt:      time.Now().Format("2006-01-02 15:04:05"),
	}

	// Write durable spec.md + initial result.json
	spec := fmt.Sprintf("# MCore CLI Mesh Task %s\n\n- Agent: %s\n- Caller: %s\n- Chain: %s (hop %d/%d)\n- Cwd: %s\n- Worktree: %s (%s)\n- StartedAt: %s\n\n## Prompt\n\n%s\n",
		rec.ID, rec.Agent, rec.Caller, rec.Chain, rec.Hop, maxHop, rec.Cwd, rec.WorktreePath, rec.WorktreeBranch, rec.StartedAt, rec.Prompt)
	_ = os.WriteFile(filepath.Join(tDir, "spec.md"), []byte(spec), 0o600)
	m.saveTaskRecord(rec)

	runCtx, cancel := context.WithTimeout(parentCtx, time.Duration(timeoutSec)*time.Second)
	rt := &runningTask{
		cancel: cancel,
		done:   make(chan struct{}),
		rec:    rec,
	}
	m.mu.Lock()
	m.active[taskID] = rt
	m.mu.Unlock()

	go m.executeTask(runCtx, rt, toolID, st.BinaryPath, workDir, req, nextHop, maxHop, nextChain)
	return rec, rt, nil
}

func (m *Manager) executeTask(
	ctx context.Context,
	rt *runningTask,
	toolID clitools.ToolID,
	binPath string,
	workDir string,
	req RunRequest,
	nextHop, maxHop int,
	nextChain string,
) {
	defer func() {
		rt.cancel()
		close(rt.done)
		m.mu.Lock()
		delete(m.active, rt.rec.ID)
		m.mu.Unlock()
	}()

	startTime := time.Now()
	args := buildHeadlessArgs(toolID, req)
	cmd := exec.Command(binPath, args...)
	cmd.Dir = workDir
	hideSubprocess(cmd)

	env := buildMeshSubprocessEnv(m.homeDir, nextHop, maxHop, nextChain, string(toolID))
	cmd.Env = env

	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf

	logPath := filepath.Join(m.taskDir(rt.rec.ID), "events.jsonl")
	m.appendEvent(logPath, "start", fmt.Sprintf("%s %s", filepath.Base(binPath), strings.Join(args, " ")))

	err := cmd.Start()
	var waitErr error
	if err == nil {
		waitDone := make(chan error, 1)
		go func() { waitDone <- cmd.Wait() }()
		select {
		case waitErr = <-waitDone:
		case <-ctx.Done():
			killProcessTree(cmd)
			<-waitDone
			waitErr = ctx.Err()
		}
	} else {
		waitErr = err
	}

	rawOut := stdoutBuf.String()
	rawErr := stderrBuf.String()
	if rawOut != "" {
		m.appendEvent(logPath, "stdout", truncateString(rawOut, 32*1024))
	}
	if rawErr != "" {
		m.appendEvent(logPath, "stderr", truncateString(rawErr, 8*1024))
	}

	summary, convID := ExtractStructuredOutput(toolID, rawOut, rawErr)
	changed := detectGitChangedFiles(workDir)

	rec := rt.rec
	rec.FinishedAt = time.Now().Format("2006-01-02 15:04:05")
	rec.DurationMs = time.Since(startTime).Milliseconds()
	rec.Summary = truncateString(summary, 6000)
	if convID != "" {
		rec.ConversationID = convID
	}
	rec.ChangedFiles = changed

	switch {
	case ctx.Err() == context.Canceled:
		rec.Status = StatusCanceled
		rec.Error = "任务已取消"
		rec.ExitCode = -1
	case ctx.Err() == context.DeadlineExceeded:
		rec.Status = StatusFailed
		rec.Error = "任务执行超时"
		rec.ExitCode = -1
	case waitErr != nil:
		rec.Status = StatusFailed
		rec.Error = waitErr.Error()
		if ee, ok := waitErr.(*exec.ExitError); ok {
			rec.ExitCode = ee.ExitCode()
		} else {
			rec.ExitCode = 1
		}
	default:
		rec.Status = StatusCompleted
		rec.ExitCode = 0
	}

	m.mu.Lock()
	rt.rec = rec
	m.mu.Unlock()
	m.saveTaskRecord(rec)
	m.appendEvent(logPath, "done", string(rec.Status))
}

func buildHeadlessArgs(id clitools.ToolID, req RunRequest) []string {
	switch id {
	case clitools.ToolAgy:
		args := []string{"-p", req.Prompt, "--output-format", "json", "--dangerously-skip-permissions"}
		if cid := strings.TrimSpace(req.ConversationID); cid != "" {
			args = append(args, "--conversation", cid)
		}
		if model := strings.TrimSpace(req.Model); model != "" {
			args = append(args, "--model", model)
		}
		return args
	case clitools.ToolClaude:
		args := []string{"-p", req.Prompt, "--output-format", "json", "--dangerously-skip-permissions"}
		if cid := strings.TrimSpace(req.ConversationID); cid != "" {
			args = append(args, "--resume", cid)
		}
		if model := strings.TrimSpace(req.Model); model != "" {
			args = append(args, "--model", model)
		}
		return args
	case clitools.ToolCodex:
		args := []string{"exec", "--json", "--dangerously-bypass-approvals-and-sandbox"}
		if model := strings.TrimSpace(req.Model); model != "" {
			args = append(args, "-m", model)
		}
		args = append(args, req.Prompt)
		return args
	default:
		return []string{req.Prompt}
	}
}

func buildMeshSubprocessEnv(homeDir string, nextHop, maxHop int, nextChain, selfAgent string) []string {
	env := append([]string(nil), os.Environ()...)
	setKV := func(k, v string) {
		prefix := k + "="
		for i, e := range env {
			if strings.HasPrefix(strings.ToUpper(e), strings.ToUpper(prefix)) {
				env[i] = prefix + v
				return
			}
		}
		env = append(env, prefix+v)
	}
	setKV(EnvHop, strconv.Itoa(nextHop))
	setKV(EnvMaxHop, strconv.Itoa(maxHop))
	setKV(EnvChain, nextChain)
	setKV(EnvCaller, selfAgent)
	// Prevent agy background updater console flash on Windows
	setKV("AGY_CLI_DISABLE_AUTO_UPDATE", "1")
	_ = homeDir
	return env
}

// ExtractStructuredOutput parses JSON / NDJSON output from agy, claude, or codex to extract a concise
// summary and optional conversation/session ID so the calling coordinator's context stays clean.
func ExtractStructuredOutput(tool clitools.ToolID, stdout, stderr string) (summary, convID string) {
	out := strings.TrimSpace(stdout)
	if out == "" {
		return strings.TrimSpace(stderr), ""
	}

	// 1. Try single JSON object (agy --output-format json / claude --output-format json)
	if strings.HasPrefix(out, "{") {
		var obj map[string]any
		if err := json.Unmarshal([]byte(out), &obj); err == nil {
			convID = firstString(obj, "conversation_id", "conversationId", "session_id", "sessionId", "thread_id")
			summary = firstString(obj, "result", "response", "text", "output", "message", "content")
			if summary != "" {
				return summary, convID
			}
		}
	}

	// 2. Scan NDJSON lines (codex exec --json / stream-json)
	var lastText string
	sc := bufio.NewScanner(strings.NewReader(out))
	sc.Buffer(make([]byte, 0, 16*1024), 2*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil {
			continue
		}
		if id := firstString(obj, "conversation_id", "conversationId", "session_id", "sessionId", "thread_id"); id != "" {
			convID = id
		}
		if txt := firstString(obj, "result", "response", "text", "output"); txt != "" {
			lastText = txt
		}
		// Codex exec --json emits {"type":"item.completed","item":{"type":"agent_message","text":"..."}}
		if item, ok := obj["item"].(map[string]any); ok {
			if txt := firstString(item, "text", "content", "message"); txt != "" {
				lastText = txt
			}
		}
	}
	if lastText != "" {
		return lastText, convID
	}
	return out, convID
}

func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func (m *Manager) createGitWorktree(repoDir, taskID string) (string, string, error) {
	if _, err := exec.LookPath("git"); err != nil {
		return "", "", err
	}
	chk := exec.Command("git", "-C", repoDir, "rev-parse", "--is-inside-work-tree")
	hideSubprocess(chk)
	if out, err := chk.Output(); err != nil || strings.TrimSpace(string(out)) != "true" {
		return "", "", fmt.Errorf("not a git repository")
	}
	if err := os.MkdirAll(m.WorktreesDir(), 0o700); err != nil {
		return "", "", err
	}
	wtPath := filepath.Join(m.WorktreesDir(), taskID)
	branch := "mcore-" + taskID
	cmd := exec.Command("git", "-C", repoDir, "worktree", "add", "-b", branch, wtPath, "HEAD")
	hideSubprocess(cmd)
	if err := cmd.Run(); err != nil {
		return "", "", err
	}
	return wtPath, branch, nil
}

func detectGitChangedFiles(dir string) []string {
	if _, err := exec.LookPath("git"); err != nil {
		return nil
	}
	cmd := exec.Command("git", "-C", dir, "status", "--short")
	hideSubprocess(cmd)
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	var files []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		line = strings.TrimSpace(line)
		if len(line) < 3 {
			continue
		}
		f := strings.TrimSpace(line[2:])
		if f != "" {
			files = append(files, f)
		}
	}
	if len(files) > 50 {
		files = files[:50]
	}
	return files
}

func (m *Manager) saveTaskRecord(rec TaskRecord) {
	dir := m.taskDir(rec.ID)
	_ = os.MkdirAll(dir, 0o700)
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return
	}
	tmp := filepath.Join(dir, "result.json.tmp")
	dst := filepath.Join(dir, "result.json")
	if err := os.WriteFile(tmp, data, 0o600); err == nil {
		_ = os.Rename(tmp, dst)
	}
}

func (m *Manager) appendEvent(path, kind, msg string) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	line, _ := json.Marshal(map[string]string{
		"ts":   time.Now().Format(time.RFC3339),
		"type": kind,
		"msg":  msg,
	})
	_, _ = f.Write(append(line, '\n'))
}

func truncateString(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "\n...(已截断)"
}
