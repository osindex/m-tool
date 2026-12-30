package climesh

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"mcore/internal/fsutil"
	"mcore/internal/memory"
)

const (
	daemonInfoFilename = "daemon.json"
	maxDaemonReqBytes  = 2 * 1024 * 1024
	maxWaitTaskIDs     = 20

	hdrHop         = "X-MCore-Hop"
	hdrMaxHop      = "X-MCore-Max-Hop"
	hdrChain       = "X-MCore-Chain"
	hdrCaller      = "X-MCore-Caller"
	hdrSessionRoot = "X-MCore-Session-Root"
)

type daemonDescriptor struct {
	ProtocolVersion int    `json:"protocol_version"`
	Addr            string `json:"addr"`
	Token           string `json:"token"`
	PID             int    `json:"pid"`
	StartedAt       string `json:"started_at"`
}

// HopPropagation carries trusted parent-session hop/chain/root metadata from the local MCP bridge
// process's own environment to the CoordinatorDaemon (never decoded from LLM tool JSON arguments).
type HopPropagation struct {
	HasHop      bool
	Hop         int
	MaxHop      int
	Chain       string
	Caller      string
	SessionRoot string
}

func computeHandshakeProof(token, nonce, addr string, pid int) string {
	mac := hmac.New(sha256.New, []byte(token))
	fmt.Fprintf(mac, "mcore-handshake-v%d|%s|%s|%d", DaemonProtocolVer, nonce, addr, pid)
	return hex.EncodeToString(mac.Sum(nil))
}

// CoordinatorDaemon exposes a single authoritative in-process climesh.Manager over an
// authenticated loopback-only HTTP/JSON endpoint (127.0.0.1:0 + 256-bit bearer token + HMAC server proof).
type CoordinatorDaemon struct {
	mgr       *Manager
	homeDir   string
	addr      string
	token     string
	startedAt time.Time
	srv       *http.Server
	ln        net.Listener

	bridgeMu   sync.RWMutex
	termBridge TerminalBridge
	memBridge  MemoryBridge

	closeOnce sync.Once
}

// StartCoordinatorDaemon binds an ephemeral 127.0.0.1 listener with a 256-bit random bearer token,
// writes <homeDir>/mesh/daemon.json atomically (0600 + user-only ACL on Windows), and serves coordinator APIs.
func StartCoordinatorDaemon(mgr *Manager) (*CoordinatorDaemon, error) {
	if mgr == nil {
		return nil, fmt.Errorf("nil climesh manager")
	}
	tokBytes := make([]byte, 32)
	if _, err := rand.Read(tokBytes); err != nil {
		return nil, fmt.Errorf("生成协调器随机令牌失败: %w", err)
	}
	token := hex.EncodeToString(tokBytes)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("启动 CLI 互调协调器监听失败: %w", err)
	}
	now := time.Now()
	d := &CoordinatorDaemon{
		mgr:       mgr,
		homeDir:   mgr.homeDir,
		addr:      ln.Addr().String(),
		token:     token,
		startedAt: now,
		ln:        ln,
	}

	mux := http.NewServeMux()
	// Zero-token challenge-response handshake proves daemon owns the shared secret BEFORE clients ever transmit Bearer token!
	mux.HandleFunc("/v1/handshake", d.handleHandshake)
	mux.HandleFunc("/v1/health", d.withAuth(d.handleHealth))
	mux.HandleFunc("/v1/tasks/run", d.withAuth(d.handleRun))
	mux.HandleFunc("/v1/tasks/dispatch", d.withAuth(d.handleDispatch))
	mux.HandleFunc("/v1/tasks/wait", d.withAuth(d.handleWait))
	mux.HandleFunc("/v1/tasks", d.withAuth(d.handleListTasks))
	mux.HandleFunc("/v1/tasks/", d.withAuth(d.handleTaskSubroute))
	mux.HandleFunc("/v1/pool/reset", d.withAuth(d.handlePoolReset))
	mux.HandleFunc("/v1/terminals", d.withAuth(d.handleListTerminals))
	mux.HandleFunc("/v1/terminals/read", d.withAuth(d.handleReadTerminal))
	mux.HandleFunc("/v1/terminals/send", d.withAuth(d.handleSendTerminal))
	mux.HandleFunc("/v1/memory/search", d.withAuth(d.handleMemorySearch))
	mux.HandleFunc("/v1/memory/get", d.withAuth(d.handleMemoryGet))
	mux.HandleFunc("/v1/memory/save", d.withAuth(d.handleMemorySave))
	mux.HandleFunc("/v1/memory/timeline", d.withAuth(d.handleMemoryTimeline))

	d.srv = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       90 * time.Second,
	}

	desc := daemonDescriptor{
		ProtocolVersion: DaemonProtocolVer,
		Addr:            d.addr,
		Token:           d.token,
		PID:             os.Getpid(),
		StartedAt:       now.Format(time.RFC3339),
	}
	raw, merr := json.MarshalIndent(desc, "", "  ")
	if merr != nil {
		_ = ln.Close()
		return nil, merr
	}
	descPath, perr := d.descriptorPathSafe()
	if perr != nil {
		_ = ln.Close()
		return nil, perr
	}
	if werr := fsutil.WriteSecretFileAtomic(descPath, raw, 0o600); werr != nil {
		_ = ln.Close()
		return nil, werr
	}

	go func() {
		_ = d.srv.Serve(ln)
	}()
	return d, nil
}

// Addr returns the bound loopback host:port (e.g. "127.0.0.1:54321").
func (d *CoordinatorDaemon) Addr() string {
	if d == nil {
		return ""
	}
	return d.addr
}

// SetTerminalBridge attaches (or clears) the live in-process MCore PTY terminal bridge
// so CLIs can inspect and intervene directly in running interactive terminal conversations.
func (d *CoordinatorDaemon) SetTerminalBridge(b TerminalBridge) {
	if d == nil {
		return
	}
	d.bridgeMu.Lock()
	d.termBridge = b
	d.bridgeMu.Unlock()
}

func (d *CoordinatorDaemon) getTerminalBridge() TerminalBridge {
	if d == nil {
		return nil
	}
	d.bridgeMu.RLock()
	b := d.termBridge
	d.bridgeMu.RUnlock()
	return b
}

// SetMemoryBridge attaches (or clears) the unified local memory engine bridge so MCP clients
// share live memory cards and indexed CLI conversations with the running MCore desktop app.
func (d *CoordinatorDaemon) SetMemoryBridge(b MemoryBridge) {
	if d == nil {
		return
	}
	d.bridgeMu.Lock()
	d.memBridge = b
	d.bridgeMu.Unlock()
}

func (d *CoordinatorDaemon) getMemoryBridge() MemoryBridge {
	if d == nil {
		return nil
	}
	d.bridgeMu.RLock()
	b := d.memBridge
	d.bridgeMu.RUnlock()
	return b
}

// Health returns a local snapshot of daemon & worker pool status (including HMAC identity proof).
func (d *CoordinatorDaemon) Health() DaemonHealth {
	if d == nil || d.mgr == nil {
		return DaemonHealth{}
	}
	h := d.mgr.PoolHealth()
	h.OK = true
	h.ProtocolVersion = DaemonProtocolVer
	h.Addr = d.addr
	h.PID = os.Getpid()
	h.StartedAt = d.startedAt.Format(time.RFC3339)
	return h
}

// handleHandshake answers a loopback-only challenge-response probe WITHOUT requiring Bearer token,
// proving the listening server holds daemon.json's secret before any client reveals the Bearer token.
func (d *CoordinatorDaemon) handleHandshake(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	ip := net.ParseIP(host)
	if err != nil || ip == nil || !ip.IsLoopback() {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	nonce := strings.TrimSpace(r.URL.Query().Get("nonce"))
	if len(nonce) < 16 || len(nonce) > 128 {
		http.Error(w, "invalid nonce", http.StatusBadRequest)
		return
	}
	pid := os.Getpid()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"protocol_version": DaemonProtocolVer,
		"addr":             d.addr,
		"pid":              pid,
		"server_proof":     computeHandshakeProof(d.token, nonce, d.addr, pid),
	})
}

// Close gracefully shuts down the HTTP coordinator and removes daemon.json if still owned by this instance.
func (d *CoordinatorDaemon) Close() {
	if d == nil {
		return
	}
	d.closeOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := d.srv.Shutdown(ctx); err != nil {
			_ = d.srv.Close()
		}
		_ = d.ln.Close()

		// Remove daemon.json ONLY if it still contains this daemon's token (never clobber a newer instance).
		if p, err := d.descriptorPathSafe(); err == nil {
			if raw, rerr := os.ReadFile(p); rerr == nil {
				var cur daemonDescriptor
				if json.Unmarshal(raw, &cur) == nil && subtle.ConstantTimeCompare([]byte(cur.Token), []byte(d.token)) == 1 {
					_ = os.Remove(p)
				}
			}
		}
	})
}

func descriptorPathSafeFor(homeDir string) (string, error) {
	meshDir, err := filepath.Abs(filepath.Join(homeDir, "mesh"))
	if err != nil {
		return "", err
	}
	if info, lerr := os.Lstat(meshDir); lerr == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", fmt.Errorf("mesh 目录不安全")
		}
	}
	p := filepath.Join(meshDir, daemonInfoFilename)
	if info, lerr := os.Lstat(p); lerr == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return "", fmt.Errorf("daemon.json 路径不安全")
		}
	}
	return p, nil
}

func (d *CoordinatorDaemon) descriptorPathSafe() (string, error) {
	return descriptorPathSafeFor(d.homeDir)
}

func (d *CoordinatorDaemon) withAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		ip := net.ParseIP(host)
		if err != nil || ip == nil || !ip.IsLoopback() {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		auth := strings.TrimSpace(r.Header.Get("Authorization"))
		const prefix = "Bearer "
		if !strings.HasPrefix(auth, prefix) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		got := auth[len(prefix):]
		if subtle.ConstantTimeCompare([]byte(got), []byte(d.token)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxDaemonReqBytes)
		next(w, r)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func decodeBodyStrict(r *http.Request, dst any) error {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	return decodeStrictJSON(raw, dst)
}

func parseHopHeaders(r *http.Request) (HopPropagation, error) {
	var hp HopPropagation
	if rawHop := strings.TrimSpace(r.Header.Get(hdrHop)); rawHop != "" {
		n, err := strconv.Atoi(rawHop)
		if err != nil || n < 0 {
			return hp, fmt.Errorf("非法的 %s 头", hdrHop)
		}
		hp.HasHop = true
		hp.Hop = n
	}
	if rawMax := strings.TrimSpace(r.Header.Get(hdrMaxHop)); rawMax != "" {
		n, err := strconv.Atoi(rawMax)
		if err != nil || n < 1 {
			return hp, fmt.Errorf("非法的 %s 头", hdrMaxHop)
		}
		if n > MaxAllowedHop {
			n = MaxAllowedHop
		}
		hp.MaxHop = n
	}
	hp.Chain = strings.TrimSpace(r.Header.Get(hdrChain))
	hp.Caller = strings.TrimSpace(r.Header.Get(hdrCaller))
	hp.SessionRoot = strings.TrimSpace(r.Header.Get(hdrSessionRoot))
	return hp, nil
}

func (d *CoordinatorDaemon) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, d.Health())
}

func (d *CoordinatorDaemon) handleRun(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	hp, herr := parseHopHeaders(r)
	if herr != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": herr.Error()})
		return
	}
	var in mcpRunArgs
	if err := decodeBodyStrict(r, &in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	caller := strings.TrimSpace(in.Caller)
	if caller == "" {
		caller = hp.Caller
	}
	rec, err := d.mgr.RunSync(r.Context(), RunRequest{
		Agent:             in.Agent,
		Prompt:            in.Prompt,
		Cwd:               in.Cwd,
		Caller:            caller,
		ConversationID:    in.ConversationID,
		ReuseSession:      effectiveReuseSession(in.ReuseSession, in.Worktree),
		SessionKey:        in.SessionKey,
		Model:             in.Model,
		Worktree:          in.Worktree,
		TimeoutSec:        in.TimeoutSec,
		HasParentHop:      hp.HasHop,
		ParentHop:         hp.Hop,
		ParentMaxHop:      hp.MaxHop,
		ParentChain:       hp.Chain,
		ParentSessionRoot: hp.SessionRoot,
	})
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

func (d *CoordinatorDaemon) handleDispatch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	hp, herr := parseHopHeaders(r)
	if herr != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": herr.Error()})
		return
	}
	var in mcpRunArgs
	if err := decodeBodyStrict(r, &in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	caller := strings.TrimSpace(in.Caller)
	if caller == "" {
		caller = hp.Caller
	}
	rec, err := d.mgr.DispatchAsync(RunRequest{
		Agent:             in.Agent,
		Prompt:            in.Prompt,
		Cwd:               in.Cwd,
		Caller:            caller,
		ConversationID:    in.ConversationID,
		ReuseSession:      effectiveReuseSession(in.ReuseSession, in.Worktree),
		SessionKey:        in.SessionKey,
		Model:             in.Model,
		Worktree:          in.Worktree,
		TimeoutSec:        in.TimeoutSec,
		HasParentHop:      hp.HasHop,
		ParentHop:         hp.Hop,
		ParentMaxHop:      hp.MaxHop,
		ParentChain:       hp.Chain,
		ParentSessionRoot: hp.SessionRoot,
	})
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

func dedupeAndCapTaskIDs(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, fmt.Errorf("task_ids 不能为空")
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, min(len(raw), maxWaitTaskIDs))
	for _, id := range raw {
		id = strings.TrimSpace(id)
		if err := ValidateTaskID(id); err != nil {
			return nil, err
		}
		if _, dup := seen[id]; dup {
			continue
		}
		if len(out) >= maxWaitTaskIDs {
			return nil, fmt.Errorf("单次等待任务数量不能超过 %d 个", maxWaitTaskIDs)
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out, nil
}

func (d *CoordinatorDaemon) handleWait(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var in struct {
		TaskIDs    []string `json:"task_ids"`
		TimeoutSec int      `json:"timeout_sec"`
	}
	if err := decodeBodyStrict(r, &in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	ids, derr := dedupeAndCapTaskIDs(in.TaskIDs)
	if derr != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": derr.Error()})
		return
	}
	timeout := time.Duration(in.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	if timeout > 30*time.Minute {
		timeout = 30 * time.Minute
	}
	recs := d.mgr.Wait(r.Context(), ids, timeout)
	writeJSON(w, http.StatusOK, map[string]any{"tasks": recs})
}

func (d *CoordinatorDaemon) handleListTasks(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	limit := 10
	if q := strings.TrimSpace(r.URL.Query().Get("limit")); q != "" {
		var n int
		if _, err := fmt.Sscanf(q, "%d", &n); err == nil && n > 0 && n <= 50 {
			limit = n
		}
	}
	tasks := d.mgr.ListTasks(limit)
	briefs := make([]taskBrief, 0, len(tasks))
	for _, tk := range tasks {
		briefs = append(briefs, taskBrief{
			ID:            tk.ID,
			Agent:         tk.Agent,
			Chain:         tk.Chain,
			Status:        tk.Status,
			ExecutionPath: tk.ExecutionPath,
			StartedAt:     tk.StartedAt,
			FinishedAt:    tk.FinishedAt,
			DurationMs:    tk.DurationMs,
		})
	}
	h := d.Health()
	h.ServerProof = "" // omit internal proof from general task listings
	writeJSON(w, http.StatusOK, map[string]any{
		"tasks":  briefs,
		"health": h,
	})
}

func (d *CoordinatorDaemon) handleTaskSubroute(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/v1/tasks/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		http.NotFound(w, r)
		return
	}
	taskID := parts[0]
	if err := ValidateTaskID(taskID); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if len(parts) == 1 && r.Method == http.MethodGet {
		rec, err := d.mgr.GetTask(taskID)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, rec)
		return
	}
	if len(parts) == 2 && parts[1] == "cancel" && r.Method == http.MethodPost {
		ok := d.mgr.Cancel(taskID)
		writeJSON(w, http.StatusOK, map[string]any{"task_id": taskID, "canceled": ok})
		return
	}
	if len(parts) == 2 && parts[1] == "events" && r.Method == http.MethodGet {
		events := d.mgr.ReadEvents(taskID, 160)
		writeJSON(w, http.StatusOK, map[string]any{"task_id": taskID, "events": events})
		return
	}
	http.NotFound(w, r)
}

func (d *CoordinatorDaemon) handlePoolReset(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	closed := d.mgr.ResetWarmPool()
	writeJSON(w, http.StatusOK, map[string]any{"closed_workers": closed})
}

func (d *CoordinatorDaemon) parseTermCaller(r *http.Request) (TermCallerContext, error) {
	hp, err := parseHopHeaders(r)
	if err != nil {
		return TermCallerContext{}, err
	}
	return TermCallerContext{
		TerminalToken: strings.TrimSpace(r.Header.Get(hdrTerminalToken)),
		SessionRoot:   hp.SessionRoot,
		Hop:           hp.Hop,
		IsInternalUI:  false,
	}, nil
}

func (d *CoordinatorDaemon) handleListTerminals(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	b := d.getTerminalBridge()
	if b == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "MCore 在线终端桥接未就绪（请确保 MCore 桌面窗口处于运行状态）"})
		return
	}
	caller, herr := d.parseTermCaller(r)
	if herr != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": herr.Error()})
		return
	}
	tabs, err := b.ListTerminals(caller)
	if err != nil {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": err.Error()})
		return
	}
	if tabs == nil {
		tabs = []LiveTerminalInfo{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"terminals": tabs,
	})
}

func (d *CoordinatorDaemon) handleReadTerminal(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	b := d.getTerminalBridge()
	if b == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "MCore 在线终端桥接未就绪（请确保 MCore 桌面窗口处于运行状态）"})
		return
	}
	caller, herr := d.parseTermCaller(r)
	if herr != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": herr.Error()})
		return
	}
	var in struct {
		Target    string `json:"target"`
		TailLines int    `json:"tail_lines,omitempty"`
	}
	if err := decodeBodyStrict(r, &in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	info, content, err := b.ReadTerminal(caller, in.Target, in.TailLines)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"terminal": info,
		"content":  content,
	})
}

func (d *CoordinatorDaemon) handleSendTerminal(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	b := d.getTerminalBridge()
	if b == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "MCore 在线终端桥接未就绪（请确保 MCore 桌面窗口处于运行状态）"})
		return
	}
	caller, herr := d.parseTermCaller(r)
	if herr != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": herr.Error()})
		return
	}
	if caller.Hop >= 1 {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "禁止后台子任务（MCORE_AGENT_HOP>=1）直接向在线交互终端写入介入消息"})
		return
	}
	var in TermSendRequest
	if err := decodeBodyStrict(r, &in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	res, err := b.SendToTerminal(r.Context(), caller, in)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (d *CoordinatorDaemon) parseMemoryCaller(r *http.Request) (MemoryCallerContext, error) {
	hp, err := parseHopHeaders(r)
	if err != nil {
		return MemoryCallerContext{}, err
	}
	return MemoryCallerContext{
		SessionRoot: hp.SessionRoot,
		Caller:      hp.Caller,
		Hop:         hp.Hop,
	}, nil
}

func (d *CoordinatorDaemon) handleMemorySearch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	b := d.getMemoryBridge()
	if b == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "MCore 记忆库未就绪"})
		return
	}
	caller, herr := d.parseMemoryCaller(r)
	if herr != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": herr.Error()})
		return
	}
	var in MemorySearchRequest
	if err := decodeBodyStrict(r, &in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	hits, err := b.SearchMemory(caller, in)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if hits == nil {
		hits = []memory.SearchHit{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"hits": hits})
}

func (d *CoordinatorDaemon) handleMemoryGet(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	b := d.getMemoryBridge()
	if b == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "MCore 记忆库未就绪"})
		return
	}
	caller, herr := d.parseMemoryCaller(r)
	if herr != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": herr.Error()})
		return
	}
	var in MemoryGetRequest
	if err := decodeBodyStrict(r, &in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	res, err := b.GetMemory(caller, in)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (d *CoordinatorDaemon) handleMemorySave(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	b := d.getMemoryBridge()
	if b == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "MCore 记忆库未就绪"})
		return
	}
	caller, herr := d.parseMemoryCaller(r)
	if herr != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": herr.Error()})
		return
	}
	var in MemorySaveRequest
	if err := decodeBodyStrict(r, &in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	out, err := b.SaveMemory(caller, in)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (d *CoordinatorDaemon) handleMemoryTimeline(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	b := d.getMemoryBridge()
	if b == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "MCore 记忆库未就绪"})
		return
	}
	caller, herr := d.parseMemoryCaller(r)
	if herr != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": herr.Error()})
		return
	}
	var in MemoryTimelineRequest
	if err := decodeBodyStrict(r, &in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	tl, err := b.MemoryTimeline(caller, in)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, tl)
}

// DaemonClient connects a thin MCP stdio bridge to the running MCore Coordinator Daemon.
type DaemonClient struct {
	baseURL string
	addr    string
	pid     int
	token   string
	tr      *http.Transport
	client  *http.Client
}

// Close releases idle loopback HTTP connections held by this client.
func (c *DaemonClient) Close() {
	if c != nil && c.tr != nil {
		c.tr.CloseIdleConnections()
	}
}

// DiscoverDaemon checks <homeDir>/mesh/daemon.json and cryptographically verifies the live coordinator's
// HMAC identity proof so a rogue process reusing an orphaned port can never intercept MCP delegations.
func DiscoverDaemon(homeDir string) *DaemonClient {
	p, err := descriptorPathSafeFor(homeDir)
	if err != nil {
		return nil
	}
	raw, err := os.ReadFile(p)
	if err != nil || len(raw) == 0 {
		return nil
	}
	var desc daemonDescriptor
	if err := json.Unmarshal(raw, &desc); err != nil || desc.ProtocolVersion != DaemonProtocolVer {
		return nil
	}
	if strings.TrimSpace(desc.Token) == "" || strings.TrimSpace(desc.Addr) == "" || desc.PID <= 1 {
		return nil
	}
	host, _, err := net.SplitHostPort(desc.Addr)
	ip := net.ParseIP(host)
	if err != nil || ip == nil || !ip.IsLoopback() {
		return nil
	}
	tr := &http.Transport{
		Proxy:             nil, // NEVER route loopback coordinator calls through HTTP_PROXY!
		DisableKeepAlives: false,
	}
	dc := &DaemonClient{
		baseURL: "http://" + desc.Addr,
		addr:    desc.Addr,
		pid:     desc.PID,
		token:   desc.Token,
		tr:      tr,
		client:  &http.Client{Transport: tr},
	}
	// Zero-token challenge-response handshake BEFORE ever transmitting Bearer token over HTTP!
	// A rogue server reusing an orphaned port never receives desc.Token and cannot forge HMAC(token, nonce).
	nonceBytes := make([]byte, 16)
	if _, err := rand.Read(nonceBytes); err != nil {
		dc.Close()
		return nil
	}
	nonce := hex.EncodeToString(nonceBytes)
	ctx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
	defer cancel()
	hsReq, err := http.NewRequestWithContext(ctx, http.MethodGet, dc.baseURL+"/v1/handshake?nonce="+nonce, nil)
	if err != nil {
		dc.Close()
		return nil
	}
	hsResp, err := dc.client.Do(hsReq)
	if err != nil {
		dc.Close()
		return nil
	}
	rawHS, readErr := io.ReadAll(io.LimitReader(hsResp.Body, 16*1024))
	_ = hsResp.Body.Close()
	if readErr != nil || hsResp.StatusCode != http.StatusOK {
		dc.Close()
		return nil
	}
	var hs struct {
		OK              bool   `json:"ok"`
		ProtocolVersion int    `json:"protocol_version"`
		Addr            string `json:"addr"`
		PID             int    `json:"pid"`
		ServerProof     string `json:"server_proof"`
	}
	if json.Unmarshal(rawHS, &hs) != nil || !hs.OK || hs.ProtocolVersion != DaemonProtocolVer || hs.Addr != desc.Addr || hs.PID != desc.PID {
		dc.Close()
		return nil
	}
	expectedProof := computeHandshakeProof(desc.Token, nonce, desc.Addr, desc.PID)
	if subtle.ConstantTimeCompare([]byte(hs.ServerProof), []byte(expectedProof)) != 1 {
		dc.Close()
		return nil
	}
	return dc
}

func (c *DaemonClient) doJSON(ctx context.Context, method, path string, headers map[string]string, body any, out any) error {
	var bodyReader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		bodyReader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bodyReader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		if strings.TrimSpace(v) != "" {
			req.Header.Set(k, v)
		}
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	rawResp, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var errObj struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(rawResp, &errObj) == nil && errObj.Error != "" {
			return fmt.Errorf("%s", errObj.Error)
		}
		return fmt.Errorf("协调器返回 HTTP %d", resp.StatusCode)
	}
	if out != nil {
		if len(bytes.TrimSpace(rawResp)) == 0 {
			return fmt.Errorf("协调器返回空响应体")
		}
		return json.Unmarshal(rawResp, out)
	}
	return nil
}

func hopHeadersFromProp(hp HopPropagation) map[string]string {
	h := map[string]string{}
	if hp.HasHop {
		h[hdrHop] = strconv.Itoa(hp.Hop)
	}
	if hp.MaxHop > 0 {
		h[hdrMaxHop] = strconv.Itoa(hp.MaxHop)
	}
	if hp.Chain != "" {
		h[hdrChain] = hp.Chain
	}
	if hp.Caller != "" {
		h[hdrCaller] = hp.Caller
	}
	if hp.SessionRoot != "" {
		h[hdrSessionRoot] = hp.SessionRoot
	}
	return h
}

func (c *DaemonClient) Health(ctx context.Context) (DaemonHealth, error) {
	var h DaemonHealth
	err := c.doJSON(ctx, http.MethodGet, "/v1/health", nil, nil, &h)
	return h, err
}

func (c *DaemonClient) RunSync(ctx context.Context, in mcpRunArgs, hp HopPropagation) (TaskRecord, error) {
	var rec TaskRecord
	err := c.doJSON(ctx, http.MethodPost, "/v1/tasks/run", hopHeadersFromProp(hp), in, &rec)
	return rec, err
}

func (c *DaemonClient) DispatchAsync(ctx context.Context, in mcpRunArgs, hp HopPropagation) (TaskRecord, error) {
	var rec TaskRecord
	err := c.doJSON(ctx, http.MethodPost, "/v1/tasks/dispatch", hopHeadersFromProp(hp), in, &rec)
	return rec, err
}

func (c *DaemonClient) GetTask(ctx context.Context, id string) (TaskRecord, error) {
	var rec TaskRecord
	err := c.doJSON(ctx, http.MethodGet, "/v1/tasks/"+id, nil, nil, &rec)
	return rec, err
}

func (c *DaemonClient) ListTasks(ctx context.Context, limit int) ([]taskBrief, DaemonHealth, error) {
	var resp struct {
		Tasks  []taskBrief  `json:"tasks"`
		Health DaemonHealth `json:"health"`
	}
	err := c.doJSON(ctx, http.MethodGet, fmt.Sprintf("/v1/tasks?limit=%d", limit), nil, nil, &resp)
	return resp.Tasks, resp.Health, err
}

func (c *DaemonClient) Wait(ctx context.Context, ids []string, timeoutSec int) ([]TaskRecord, error) {
	var resp struct {
		Tasks []TaskRecord `json:"tasks"`
	}
	err := c.doJSON(ctx, http.MethodPost, "/v1/tasks/wait", nil, map[string]any{
		"task_ids":    ids,
		"timeout_sec": timeoutSec,
	}, &resp)
	return resp.Tasks, err
}

func (c *DaemonClient) Cancel(ctx context.Context, id string) (bool, error) {
	var resp struct {
		Canceled bool `json:"canceled"`
	}
	err := c.doJSON(ctx, http.MethodPost, "/v1/tasks/"+id+"/cancel", nil, nil, &resp)
	return resp.Canceled, err
}

func termHeaders(termToken string, hp HopPropagation) map[string]string {
	h := hopHeadersFromProp(hp)
	if tok := strings.TrimSpace(termToken); tok != "" {
		h[hdrTerminalToken] = tok
	}
	return h
}

func (c *DaemonClient) ListTerminals(ctx context.Context, termToken string, hp HopPropagation) ([]LiveTerminalInfo, error) {
	var resp struct {
		Terminals []LiveTerminalInfo `json:"terminals"`
	}
	err := c.doJSON(ctx, http.MethodGet, "/v1/terminals", termHeaders(termToken, hp), nil, &resp)
	return resp.Terminals, err
}

func (c *DaemonClient) ReadTerminal(ctx context.Context, termToken string, hp HopPropagation, target string, tailLines int) (LiveTerminalInfo, string, error) {
	var resp struct {
		Terminal LiveTerminalInfo `json:"terminal"`
		Content  string           `json:"content"`
	}
	err := c.doJSON(ctx, http.MethodPost, "/v1/terminals/read", termHeaders(termToken, hp), map[string]any{
		"target":     target,
		"tail_lines": tailLines,
	}, &resp)
	return resp.Terminal, resp.Content, err
}

func (c *DaemonClient) SendToTerminal(ctx context.Context, termToken string, hp HopPropagation, req TermSendRequest) (TermSendResult, error) {
	var res TermSendResult
	err := c.doJSON(ctx, http.MethodPost, "/v1/terminals/send", termHeaders(termToken, hp), req, &res)
	return res, err
}

func (c *DaemonClient) SearchMemory(ctx context.Context, hp HopPropagation, req MemorySearchRequest) ([]memory.SearchHit, error) {
	var resp struct {
		Hits []memory.SearchHit `json:"hits"`
	}
	err := c.doJSON(ctx, http.MethodPost, "/v1/memory/search", hopHeadersFromProp(hp), req, &resp)
	return resp.Hits, err
}

func (c *DaemonClient) GetMemory(ctx context.Context, hp HopPropagation, req MemoryGetRequest) (memory.CardReadResult, error) {
	var res memory.CardReadResult
	err := c.doJSON(ctx, http.MethodPost, "/v1/memory/get", hopHeadersFromProp(hp), req, &res)
	return res, err
}

func (c *DaemonClient) SaveMemory(ctx context.Context, hp HopPropagation, req MemorySaveRequest) (memory.SaveCardOutcome, error) {
	var out memory.SaveCardOutcome
	err := c.doJSON(ctx, http.MethodPost, "/v1/memory/save", hopHeadersFromProp(hp), req, &out)
	return out, err
}

func (c *DaemonClient) MemoryTimeline(ctx context.Context, hp HopPropagation, req MemoryTimelineRequest) (memory.TimelineResult, error) {
	var res memory.TimelineResult
	err := c.doJSON(ctx, http.MethodPost, "/v1/memory/timeline", hopHeadersFromProp(hp), req, &res)
	return res, err
}
