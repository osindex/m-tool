package climesh

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"mcore/internal/clitools"
)

const (
	warmWorkerIdleTTL  = 30 * time.Minute
	maxWarmPoolWorkers = 4
	maxCachedSessions  = 64
	sessionCacheFile   = "sessions.json"
	sessionCacheTTL    = 7 * 24 * time.Hour
)

type cachedSessionEntry struct {
	ConversationID string
	LastUsed       time.Time
	LastPersisted  time.Time
}

type persistedSessionRecord struct {
	Agent            string `json:"agent"`
	Cwd              string `json:"cwd"`
	SessionKey       string `json:"session_key"`
	Model            string `json:"model,omitempty"`
	AutoApprove      bool   `json:"auto_approve"`
	NextHop          int    `json:"next_hop"`
	MaxHop           int    `json:"max_hop"`
	NextChain        string `json:"next_chain"`
	ConversationID   string `json:"conversation_id"`
	LastUsedUnix     int64  `json:"last_used_unix"`
	LastUsedUnixNano int64  `json:"last_used_unix_nano,omitempty"`
}

// sessionBucketKey identifies a logical conversation/worker slot for session reuse.
// Includes exact canonical cwd (never lowercased on case-sensitive volumes) AND hop/chain context
// so a warm worker never runs a deeper hop or different caller chain with stale env vars.
type sessionBucketKey struct {
	agent       string
	cwd         string
	sessionKey  string
	model       string
	autoApprove bool
	nextHop     int
	maxHop      int
	nextChain   string
}

func makeSessionBucketKey(agent, cwd, sessionKey, model string, autoApprove bool, nextHop, maxHop int, nextChain string) sessionBucketKey {
	cleanCwd := filepath.Clean(strings.TrimSpace(cwd))
	if realCwd, err := filepath.EvalSymlinks(cleanCwd); err == nil {
		cleanCwd = realCwd
	}
	sk := strings.TrimSpace(sessionKey)
	if sk == "" {
		sk = "default"
	}
	return sessionBucketKey{
		agent:       strings.ToLower(strings.TrimSpace(agent)),
		cwd:         cleanCwd,
		sessionKey:  sk,
		model:       strings.TrimSpace(model),
		autoApprove: autoApprove,
		nextHop:     nextHop,
		maxHop:      maxHop,
		nextChain:   strings.TrimSpace(nextChain),
	}
}

// warmWorker holds a persistent bidirectional stream-json CLI process (claude or agy)
// capable of executing multiple sequential turns with zero process cold-start latency.
// Uses explicit os.Pipe() read/write ends so cmd.Wait() never races on active pipe readers,
// atomic.Bool for dead/exited state, and sync.Once for idempotent teardown without PID-reuse kills.
type warmWorker struct {
	key        sessionBucketKey
	toolID     clitools.ToolID
	binPath    string
	cmd        *exec.Cmd
	stdin      io.WriteCloser
	stdoutFile *os.File
	stdout     *bufio.Reader
	stderrFile *os.File
	stderrMu   sync.Mutex
	stderrTail []string
	pid        int
	procName   string
	procStart  string
	convID     string
	busy       bool // guarded exclusively by Manager.mu
	lastUsed   time.Time // guarded exclusively by Manager.mu
	dead       atomic.Bool
	exited     atomic.Bool
	closeOnce  sync.Once
	done       chan struct{}
}

func (w *warmWorker) isDead() bool {
	if w == nil {
		return true
	}
	return w.dead.Load() || w.exited.Load()
}

func (w *warmWorker) close() {
	if w == nil {
		return
	}
	w.closeOnce.Do(func() {
		w.dead.Store(true)
		if w.stdin != nil {
			_ = w.stdin.Close()
		}
		// Never signal a PID that has already been waited/reaped, and verify kernel start-time before killing
		// to eliminate any PID-reuse race if cmd.Wait() concurrently finishes.
		if w.cmd != nil && !w.exited.Load() {
			if w.pid > 1 && w.procName != "" && w.procStart != "" {
				_ = verifyAndKillPIDTree(w.pid, w.procName, w.procStart)
			} else if !w.exited.Load() {
				killProcessTree(w.cmd)
			}
		}
		if w.stdoutFile != nil {
			_ = w.stdoutFile.Close()
		}
		if w.stderrFile != nil {
			_ = w.stderrFile.Close()
		}
	})
}

func (w *warmWorker) appendStderr(line string) {
	w.stderrMu.Lock()
	if len(w.stderrTail) >= 40 {
		w.stderrTail = w.stderrTail[1:]
	}
	w.stderrTail = append(w.stderrTail, line)
	w.stderrMu.Unlock()
}

func (w *warmWorker) drainStderr() string {
	w.stderrMu.Lock()
	out := strings.Join(w.stderrTail, "\n")
	w.stderrTail = nil
	w.stderrMu.Unlock()
	return out
}

// supportsWarmStreamJSON reports whether toolID supports persistent bidirectional NDJSON stdin/stdout turns.
func supportsWarmStreamJSON(toolID clitools.ToolID) bool {
	return toolID == clitools.ToolClaude || toolID == clitools.ToolAgy
}

func buildWarmStreamArgs(id clitools.ToolID, req RunRequest, autoApprove bool) []string {
	switch id {
	case clitools.ToolAgy:
		args := []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json"}
		if autoApprove {
			args = append(args, "--dangerously-skip-permissions")
		}
		if cid := strings.TrimSpace(req.ConversationID); cid != "" {
			args = append(args, "--conversation", cid)
		}
		if model := strings.TrimSpace(req.Model); model != "" {
			args = append(args, "--model", model)
		}
		return args
	case clitools.ToolClaude:
		args := []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose"}
		if autoApprove {
			args = append(args, "--dangerously-skip-permissions")
		}
		if cid := strings.TrimSpace(req.ConversationID); cid != "" {
			args = append(args, "--resume", cid)
		}
		if model := strings.TrimSpace(req.Model); model != "" {
			args = append(args, "--model", model)
		}
		return args
	default:
		return nil
	}
}

func encodeStreamJSONUserTurn(prompt string) ([]byte, error) {
	payload := map[string]any{
		"type": "user",
		"message": map[string]any{
			"role": "user",
			"content": []map[string]string{
				{"type": "text", "text": prompt},
			},
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

// isTerminalStreamJSONResult detects the end-of-turn NDJSON event emitted by both Claude Code and Antigravity CLI.
// Matches ONLY explicit `type == "result"` frames, or untyped (`type == ""`) summary objects with status SUCCESS/ERROR,
// so intermediate typed frames (e.g. tool_result/system/step with status:"success") never desync multi-turn streams.
func isTerminalStreamJSONResult(line string) (terminal bool, isErr bool, resultText string, convID string) {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "{") {
		return false, false, "", ""
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(line), &obj); err != nil {
		return false, false, "", ""
	}
	convID = firstString(obj, "session_id", "conversation_id", "thread_id")
	typ := strings.TrimSpace(firstString(obj, "type"))
	status := strings.TrimSpace(firstString(obj, "status"))

	isTerm := typ == "result" || (typ == "" && (strings.EqualFold(status, "SUCCESS") || strings.EqualFold(status, "ERROR")))
	if isTerm {
		if b, ok := obj["is_error"].(bool); ok && b {
			isErr = true
		}
		if strings.EqualFold(status, "ERROR") {
			isErr = true
		}
		if txt := firstString(obj, "result", "response", "text", "output"); txt != "" {
			resultText = txt
		} else if errTxt := firstString(obj, "error", "message"); errTxt != "" {
			resultText = errTxt
		}
		return true, isErr, resultText, convID
	}
	return false, false, "", convID
}

// spawnWarmWorker starts a long-lived stream-json worker process for claude or agy using parent-owned os.Pipe FDs.
func spawnWarmWorker(
	key sessionBucketKey,
	toolID clitools.ToolID,
	binPath string,
	workDir string,
	req RunRequest,
	autoApprove bool,
	env []string,
) (*warmWorker, error) {
	args := buildWarmStreamArgs(toolID, req, autoApprove)
	if len(args) == 0 {
		return nil, fmt.Errorf("agent %s does not support warm stream-json", toolID)
	}

	outR, outW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		_ = outR.Close()
		_ = outW.Close()
		return nil, err
	}

	cmd := exec.Command(binPath, args...)
	cmd.Dir = workDir
	cmd.Env = env
	cmd.Stdout = outW
	cmd.Stderr = errW
	hideSubprocess(cmd)

	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		_ = outR.Close()
		_ = outW.Close()
		_ = errR.Close()
		_ = errW.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = stdinPipe.Close()
		_ = outR.Close()
		_ = outW.Close()
		_ = errR.Close()
		_ = errW.Close()
		return nil, err
	}
	// Close parent copies of write ends immediately so parent readers get clean EOF when child exits,
	// while cmd.Wait() never closes parent-owned read ends out from under active goroutines.
	_ = outW.Close()
	_ = errW.Close()

	w := &warmWorker{
		key:        key,
		toolID:     toolID,
		binPath:    binPath,
		cmd:        cmd,
		stdin:      stdinPipe,
		stdoutFile: outR,
		stdout:     bufio.NewReaderSize(outR, 32*1024),
		stderrFile: errR,
		pid:        cmd.Process.Pid,
		procName:   filepath.Base(binPath),
		procStart:  captureProcessStartTime(cmd.Process.Pid),
		convID:     strings.TrimSpace(req.ConversationID),
		busy:       true,
		lastUsed:   time.Now(),
		done:       make(chan struct{}),
	}

	// Drain stderr in bounded memory until child exits or stderrFile is closed.
	go func() {
		br := bufio.NewReaderSize(errR, 16*1024)
		for {
			line, rerr := readBoundedLine(br, 64*1024)
			if trimmed := strings.TrimSpace(line); trimmed != "" {
				w.appendStderr(trimmed)
			}
			if rerr != nil {
				return
			}
		}
	}()
	go func() {
		_ = cmd.Wait()
		w.exited.Store(true)
		w.dead.Store(true)
		close(w.done)
	}()
	return w, nil
}

// runWarmTurn sends one prompt turn to a warm stream-json worker and streams stdout lines until the terminal result event.
// Both stdin write AND stdout read honor ctx cancellation via immediate worker teardown.
func (w *warmWorker) runWarmTurn(
	ctx context.Context,
	prompt string,
	onLine func(kind, line string),
) (rawOut, rawErr, convID string, isErr bool, err error) {
	w.drainStderr()
	msgBytes, merr := encodeStreamJSONUserTurn(prompt)
	if merr != nil {
		return "", "", "", true, merr
	}

	// Write prompt asynchronously so a full stdin pipe can still be interrupted by ctx.Done().
	writeErrCh := make(chan error, 1)
	go func() {
		_, werr := w.stdin.Write(msgBytes)
		writeErrCh <- werr
	}()
	select {
	case werr := <-writeErrCh:
		if werr != nil {
			w.dead.Store(true)
			return "", w.drainStderr(), w.convID, true, fmt.Errorf("写入常驻工作进程失败: %w", werr)
		}
	case <-ctx.Done():
		w.close()
		select {
		case <-writeErrCh:
		case <-time.After(1 * time.Second):
		}
		return "", w.drainStderr(), w.convID, true, ctx.Err()
	}

	type turnRes struct {
		lines  []string
		convID string
		isErr  bool
		err    error
	}
	resCh := make(chan turnRes, 1)
	go func() {
		var lines []string
		var capturedBytes int
		lastConv := w.convID
		for {
			line, rerr := readBoundedLine(w.stdout, maxStreamLineBytes)
			trimmed := strings.TrimSpace(line)
			if trimmed != "" {
				if capturedBytes+len(trimmed) <= maxCapturedStreamBytes {
					lines = append(lines, trimmed)
					capturedBytes += len(trimmed)
				}
				if onLine != nil {
					onLine("stdout", trimmed)
				}
				term, errFlag, _, cid := isTerminalStreamJSONResult(trimmed)
				if cid != "" {
					lastConv = cid
				}
				if term {
					resCh <- turnRes{lines: lines, convID: lastConv, isErr: errFlag}
					return
				}
			}
			if rerr != nil {
				resCh <- turnRes{lines: lines, convID: lastConv, isErr: true, err: rerr}
				return
			}
		}
	}()

	select {
	case res := <-resCh:
		stderrOut := w.drainStderr()
		if stderrOut != "" && onLine != nil {
			onLine("stderr", stderrOut)
		}
		if res.convID != "" {
			w.convID = res.convID
		}
		if res.err != nil {
			w.dead.Store(true)
			return strings.Join(res.lines, "\n"), stderrOut, w.convID, true, res.err
		}
		return strings.Join(res.lines, "\n"), stderrOut, w.convID, res.isErr, nil
	case <-ctx.Done():
		w.close()
		select {
		case <-resCh:
		case <-time.After(2 * time.Second):
		}
		return "", w.drainStderr(), w.convID, true, ctx.Err()
	}
}
