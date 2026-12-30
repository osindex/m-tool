package climesh

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"mcore/internal/memory"
)

// ShouldRunMCPMode reports whether argv asks MCore to run as a headless MCP stdio server.
func ShouldRunMCPMode(args []string) bool {
	return slices.Contains(args, "--mcp-cli-mesh")
}

// RunMCPStdioFromArgs parses --home and runs the MCP JSON-RPC 2.0 server over stdin/stdout.
func RunMCPStdioFromArgs(args []string) int {
	fs := flag.NewFlagSet("mcore-cli-mesh", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var mcpFlag bool
	var homeDir string
	var userHome string
	fs.BoolVar(&mcpFlag, "mcp-cli-mesh", false, "run MCP CLI mesh server over stdio")
	fs.StringVar(&homeDir, "home", "", "MCore home data directory")
	fs.StringVar(&userHome, "user-home", "", "Real primary user home directory (for isolated account MCP hosts)")
	_ = fs.Parse(args)

	mgr := NewManager(homeDir, userHome)
	if err := ServeMCPStdio(context.Background(), mgr, os.Stdin, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "mcore-cli-mesh error: %v\n", err)
		return 1
	}
	return 0
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string    `json:"jsonrpc"`
	ID      any       `json:"id,omitempty"`
	Result  any       `json:"result,omitempty"`
	Error   *rpcError `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// ServeMCPStdio serves MCP JSON-RPC 2.0 line-delimited requests on r/w until EOF or ctx cancellation.
// Long-running tool calls run concurrently so cli_cancel / cli_status remain responsive.
func ServeMCPStdio(ctx context.Context, mgr *Manager, r io.Reader, w io.Writer) error {
	serveCtx, cancel := context.WithCancel(ctx)
	defer func() {
		cancel()
		if mgr != nil {
			mgr.Close()
		}
	}()

	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	var encMu sync.Mutex
	writeResp := func(resp rpcResponse) {
		encMu.Lock()
		_ = enc.Encode(resp)
		encMu.Unlock()
	}

	sessionRoot, _ := os.Getwd()
	if sessionRoot != "" {
		if abs, err := filepath.Abs(sessionRoot); err == nil {
			sessionRoot = abs
		}
		if resolved, err := filepath.EvalSymlinks(sessionRoot); err == nil {
			sessionRoot = resolved
		}
	}

	var standaloneMemMu sync.Mutex
	var standaloneMem *EngineMemoryBridge
	getStandaloneMem := func() *EngineMemoryBridge {
		standaloneMemMu.Lock()
		defer standaloneMemMu.Unlock()
		if standaloneMem == nil {
			b := NewEngineMemoryBridge(memory.NewEngine(mgrHome(mgr), ""), nil)
			b.CrossProcess = true
			standaloneMem = b
		}
		return standaloneMem
	}

	var wg sync.WaitGroup
	for sc.Scan() {
		if serveCtx.Err() != nil {
			break
		}
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var req rpcRequest
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			writeResp(rpcResponse{
				JSONRPC: "2.0",
				Error:   &rpcError{Code: -32700, Message: "parse error: " + err.Error()},
			})
			continue
		}
		// JSON-RPC notifications have no id and require no reply.
		if req.ID == nil && strings.HasPrefix(req.Method, "notifications/") {
			continue
		}
		// Run tools/call concurrently so cli_run/cli_wait never block cli_cancel/cli_status.
		if req.Method == "tools/call" {
			rCopy := req
			wg.Add(1)
			go func() {
				defer wg.Done()
				resp := handleRPC(serveCtx, mgr, sessionRoot, getStandaloneMem, rCopy)
				if rCopy.ID != nil {
					writeResp(resp)
				}
			}()
			continue
		}
		resp := handleRPC(serveCtx, mgr, sessionRoot, getStandaloneMem, req)
		if req.ID != nil {
			writeResp(resp)
		}
	}
	// Give already-read in-flight calls a brief window to finish cleanly after stdin EOF;
	// if any long-running call outlives the drain grace period, cancel serveCtx so shutdown never hangs.
	wgDone := make(chan struct{})
	go func() {
		wg.Wait()
		close(wgDone)
	}()
	select {
	case <-wgDone:
	case <-time.After(3 * time.Second):
		cancel()
		<-wgDone
	}
	return sc.Err()
}

func handleRPC(ctx context.Context, mgr *Manager, sessionRoot string, getStandaloneMem func() *EngineMemoryBridge, req rpcRequest) rpcResponse {
	switch req.Method {
	case "initialize":
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": "2024-11-05",
				"capabilities": map[string]any{
					"tools": map[string]any{},
				},
				"serverInfo": map[string]any{
					"name":    MCPServerName,
					"version": "2.0.0",
				},
			},
		}
	case "ping":
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}
	case "tools/list":
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"tools": mcpToolDefinitions(),
			},
		}
	case "tools/call":
		return handleToolCall(ctx, mgr, sessionRoot, getStandaloneMem, req)
	default:
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: -32601, Message: "method not found: " + req.Method},
		}
	}
}

func mcpToolDefinitions() []map[string]any {
	return []map[string]any{
		{
			"name":        "cli_run",
			"description": "Synchronously delegate a task to another local AI CLI (agy, claude, or codex) and return a structured JSON result (summary, conversation_id, changed_files, duration_ms). Protected by hop-limit & cycle guardrails.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"agent", "prompt"},
				"properties": map[string]any{
					"agent":           map[string]any{"type": "string", "description": "Target local CLI agent (agy, claude, codex, or an explicit isolated account slot such as agy2, agy3, claude2, codex2). Passing a base name (agy/claude/codex) automatically picks an account with quota and fails over to other configured slots when quota runs out (see account / failover_from in result)."},
					"prompt":          map[string]any{"type": "string", "description": "Clear task specification and acceptance criteria"},
					"cwd":             map[string]any{"type": "string", "description": "Workspace directory (must remain inside current session root)"},
					"caller":          map[string]any{"type": "string", "description": "Optional calling CLI name (e.g. codex, claude, agy)"},
					"conversation_id": map[string]any{"type": "string", "description": "Optional conversation/session ID to continue"},
					"reuse_session":   map[string]any{"type": "boolean", "description": "Default true (unless worktree=true): reuse a warm 30m persistent stream-json worker (claude) or disk-persisted session cache (agy/codex) to preserve conversation context & prompt cache; pass false to force a fresh session"},
					"session_key":     map[string]any{"type": "string", "description": "Optional logical session bucket (e.g. 'review', 'frontend') when reuse_session=true"},
					"model":           map[string]any{"type": "string", "description": "Optional model override"},
					"worktree":        map[string]any{"type": "boolean", "description": "Run in an isolated git worktree branch to avoid file conflicts"},
					"timeout_sec":     map[string]any{"type": "integer", "description": "Timeout in seconds (default 300, max 1800)"},
				},
			},
		},
		{
			"name":        "cli_dispatch",
			"description": "Asynchronously dispatch a task to agy, claude, or codex and immediately return its task_id so multiple agents can work in parallel (optionally in isolated git worktrees).",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"agent", "prompt"},
				"properties": map[string]any{
					"agent":           map[string]any{"type": "string", "description": "Target local CLI agent (agy, claude, codex, or an isolated account slot such as agy2, claude2, codex2)"},
					"prompt":          map[string]any{"type": "string"},
					"cwd":             map[string]any{"type": "string"},
					"caller":          map[string]any{"type": "string"},
					"conversation_id": map[string]any{"type": "string"},
					"reuse_session":   map[string]any{"type": "boolean"},
					"session_key":     map[string]any{"type": "string"},
					"model":           map[string]any{"type": "string"},
					"worktree":        map[string]any{"type": "boolean"},
					"timeout_sec":     map[string]any{"type": "integer"},
				},
			},
		},
		{
			"name":        "cli_status",
			"description": "Query the status/result of a specific task_id or list recent MCore CLI Mesh tasks.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"task_id": map[string]any{"type": "string", "description": "Optional specific task_id; omit to list recent tasks"},
					"limit":   map[string]any{"type": "integer", "description": "Max recent tasks to return (default 10)"},
				},
			},
		},
		{
			"name":        "cli_wait",
			"description": "Wait for one or more async task_ids to finish and return their structured TaskRecord results.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"task_ids"},
				"properties": map[string]any{
					"task_ids":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"timeout_sec": map[string]any{"type": "integer", "description": "Max wait seconds (default 300)"},
				},
			},
		},
		{
			"name":        "cli_cancel",
			"description": "Cancel a running async CLI Mesh task by task_id.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"task_id"},
				"properties": map[string]any{
					"task_id": map[string]any{"type": "string"},
				},
			},
		},
		{
			"name":        "term_list",
			"description": "List all open interactive MCore terminal tabs (ID, title, dir, running CLI such as claude/codex/agy, active/writable status, and recent preview). ALWAYS call this first when collaborating with another CLI already chatting in MCore so you preserve its live conversation context.",
			"inputSchema": map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		{
			"name":        "term_read",
			"description": "Read the live conversation screen and scrollback of an open interactive MCore terminal tab (clean text, ANSI stripped) so you can see what the user and the other CLI are currently discussing.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"target"},
				"properties": map[string]any{
					"target":     map[string]any{"type": "string", "description": "Target terminal ID (e.g. term-1), CLI name (claude/codex/agy), or title substring"},
					"tail_lines": map[string]any{"type": "integer", "description": "Recent lines to read (default 120, max 400)"},
				},
			},
		},
		{
			"name":        "term_send",
			"description": "Directly intervene in an ALREADY-RUNNING interactive MCore terminal tab (preserving its full ongoing conversation context!). Pastes a clean single-line message into the target CLI's active prompt, optionally presses Enter, and waits for its incremental reply delta. Cannot target your own terminal, tabs outside your workspace, or tabs not explicitly authorized as 🔓 可介入.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"target", "message"},
				"properties": map[string]any{
					"target":      map[string]any{"type": "string", "description": "Target terminal ID (e.g. term-2), CLI name (claude/codex/agy), or title substring"},
					"message":     map[string]any{"type": "string", "description": "Follow-up question, instruction, or context handoff to inject into the live conversation"},
					"submit":      map[string]any{"type": "boolean", "description": "Default true: press Enter to submit after pasting; set false to only pre-fill draft"},
					"wait_reply":  map[string]any{"type": "boolean", "description": "Default true: wait for the target CLI to finish replying and return the incremental reply delta"},
					"idle_sec":    map[string]any{"type": "integer", "description": "Seconds of screen stability to treat reply as settled (default 4, range 2..20)"},
					"timeout_sec": map[string]any{"type": "integer", "description": "Max seconds to wait for reply (default 120, range 5..600)"},
				},
			},
		},
		{
			"name":        "memory_search",
			"description": "Search MCore's local unified memory hub (Markdown-backed memory cards + cross-CLI history from Claude/Codex/AGY/MCore Chat/Quick Notes, plus opted-in web AI chats). Applies relevance floor & active-status filtering and enforces workspace isolation automatically.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"query"},
				"properties": map[string]any{
					"query":               map[string]any{"type": "string", "description": "Keywords, Chinese terms, symbols, or error messages to search"},
					"scope":               map[string]any{"type": "string", "enum": []string{"all", "workspace", "global"}, "description": "Optional scope filter (default all within authorized workspace + global cards)"},
					"sources":             map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional source filters (e.g. card, claude, codex, agy, mcore-chat, mcore-note, web)"},
					"include_raw":         map[string]any{"type": "boolean", "description": "Default true: include indexed raw conversations alongside distilled memory cards"},
					"include_inactive":    map[string]any{"type": "boolean", "description": "Default false: include outdated/archived cards"},
					"include_preferences": map[string]any{"type": "boolean", "description": "Set false to filter out category=preference cards on pure technical queries"},
					"cross_project":       map[string]any{"type": "boolean", "description": "Default false: expose other-project cards as analogy_only=true (can_authorize_action=false)"},
					"limit":               map[string]any{"type": "integer", "description": "Max hits to return (default 10, max 30)"},
				},
			},
		},
		{
			"name":        "memory_get",
			"description": "Progressively read a memory card from its live Markdown source (view='outline' returns H1-H6 heading tree + content_sha256; view='section' reads one bounded section with expected_sha256 verification; view='full' reads bounded full text).",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"id"},
				"properties": map[string]any{
					"id":              map[string]any{"type": "string", "description": "Memory card ID from memory_search or memory_timeline"},
					"view":            map[string]any{"type": "string", "enum": []string{"outline", "section", "full"}, "description": "Default 'outline'"},
					"section_id":      map[string]any{"type": "string", "description": "Section ID (e.g. s0001) when view='section'"},
					"expected_sha256": map[string]any{"type": "string", "description": "Optional content_sha256 from outline to verify freshness"},
					"offset":          map[string]any{"type": "integer", "description": "Optional rune offset for pagination"},
					"limit":           map[string]any{"type": "integer", "description": "Optional max runes per read (default 2400, max 8000)"},
					"cross_project":   map[string]any{"type": "boolean", "description": "Allow reading another project's card as analogy_only=true"},
				},
			},
		},
		{
			"name":        "memory_save",
			"description": "Save or CAS-update a distilled long-term memory card (mirrored to local Markdown vault) with prewrite duplicate detection (similar_cards) and optional expected_sha256 optimistic lock.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"title", "content"},
				"properties": map[string]any{
					"id":               map[string]any{"type": "string", "description": "Optional existing card ID to update in-place"},
					"title":            map[string]any{"type": "string", "description": "Concise title (<= 160 chars)"},
					"content":          map[string]any{"type": "string", "description": "Clear reusable conclusion, constraint, root cause, or handoff notes (Markdown supported)"},
					"category":         map[string]any{"type": "string", "enum": []string{"rule", "decision", "preference", "bugfix", "checkpoint"}, "description": "Memory card category (default decision)"},
					"status":           map[string]any{"type": "string", "enum": []string{"active", "pending_verification", "outdated", "archived"}, "description": "Lifecycle status (default active)"},
					"scope":            map[string]any{"type": "string", "enum": []string{"workspace", "global"}, "description": "workspace (default, bound to current session root) or global (cross-project preferences)"},
					"tags":             map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional short tags"},
					"pinned":           map[string]any{"type": "boolean", "description": "Pin high-priority rules/decisions to the top of memory_timeline"},
					"expected_sha256":  map[string]any{"type": "string", "description": "Optional CAS optimistic lock hash when updating an existing card"},
					"check_duplicates": map[string]any{"type": "boolean", "description": "Default true: return similar_cards hints when creating a new card"},
				},
			},
		},
		{
			"name":        "memory_timeline",
			"description": "Fetch pinned workspace/global memory cards and recent cross-CLI conversations (Claude/Codex/AGY) for fast context handoff when starting a new session.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"sources": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional conversation source filter"},
					"limit":   map[string]any{"type": "integer", "description": "Max recent conversations (default 12, max 30)"},
				},
			},
		},
	}
}

type mcpRunArgs struct {
	Agent          string `json:"agent"`
	Prompt         string `json:"prompt"`
	Cwd            string `json:"cwd,omitempty"`
	Caller         string `json:"caller,omitempty"`
	ConversationID string `json:"conversation_id,omitempty"`
	ReuseSession   *bool  `json:"reuse_session,omitempty"`
	SessionKey     string `json:"session_key,omitempty"`
	Model          string `json:"model,omitempty"`
	Worktree       bool   `json:"worktree,omitempty"`
	TimeoutSec     int    `json:"timeout_sec,omitempty"`
}

func effectiveReuseSession(flag *bool, worktree bool) bool {
	if worktree {
		return false
	}
	if flag != nil {
		return *flag
	}
	return true
}

type taskBrief struct {
	ID            string     `json:"id"`
	Agent         string     `json:"agent"`
	Chain         string     `json:"chain"`
	Status        TaskStatus `json:"status"`
	ExecutionPath string     `json:"execution_path,omitempty"`
	StartedAt     string     `json:"started_at"`
	FinishedAt    string     `json:"finished_at,omitempty"`
	DurationMs    int64      `json:"duration_ms"`
}

func decodeStrictJSON(raw json.RawMessage, dst any) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode(dst)
}

func validateMCPCwd(rawCwd, sessionRoot string) (string, error) {
	cwd := strings.TrimSpace(rawCwd)
	if cwd == "" {
		return sessionRoot, nil
	}
	absCwd, err := filepath.Abs(cwd)
	if err != nil {
		return "", fmt.Errorf("无效工作目录 %q: %w", cwd, err)
	}
	realCwd, err := filepath.EvalSymlinks(absCwd)
	if err != nil {
		return "", fmt.Errorf("工作目录不存在或不可访问 %q", cwd)
	}
	if sessionRoot == "" {
		return "", fmt.Errorf("无法确定 MCP 会话根目录，拒绝指定外部工作目录 %q", cwd)
	}
	rel, rerr := filepath.Rel(sessionRoot, realCwd)
	if rerr != nil || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return "", fmt.Errorf("工作目录 %q 超出当前 MCP 会话授权根目录 %q", cwd, sessionRoot)
	}
	return realCwd, nil
}

func handleToolCall(ctx context.Context, mgr *Manager, sessionRoot string, getStandaloneMem func() *EngineMemoryBridge, req rpcRequest) rpcResponse {
	var params struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return toolErrorResp(req.ID, "invalid tools/call params: "+err.Error())
	}

	// Auto-discover the running MCore Coordinator Daemon v2 (falls back seamlessly to local Manager if GUI is closed).
	var daemon *DaemonClient
	if mgr != nil {
		daemon = DiscoverDaemon(mgr.homeDir)
		if daemon != nil {
			defer daemon.Close()
		}
	}

	// Capture trusted hop/chain/caller context from THIS MCP bridge process's own environment
	// (never from LLM tool JSON arguments) so nested hops cannot bypass guardrails via the GUI daemon.
	localHop := func(callerArg string) HopPropagation {
		curHop, maxHop, curChain := currentHopContext(callerArg)
		caller := strings.TrimSpace(callerArg)
		if caller == "" {
			caller = strings.TrimSpace(os.Getenv(EnvCaller))
		}
		return HopPropagation{
			HasHop:      true,
			Hop:         curHop,
			MaxHop:      maxHop,
			Chain:       curChain,
			Caller:      caller,
			SessionRoot: sessionRoot,
		}
	}

	switch params.Name {
	case "cli_run":
		var in mcpRunArgs
		if err := decodeStrictJSON(params.Arguments, &in); err != nil {
			return toolErrorResp(req.ID, "invalid cli_run arguments: "+err.Error())
		}
		safeCwd, cerr := validateMCPCwd(in.Cwd, sessionRoot)
		if cerr != nil {
			return toolErrorResp(req.ID, cerr.Error())
		}
		in.Cwd = safeCwd
		hp := localHop(in.Caller)
		if daemon != nil {
			rec, err := daemon.RunSync(ctx, in, hp)
			if err != nil {
				return toolErrorResp(req.ID, err.Error())
			}
			return toolJSONResp(req.ID, rec, rec.Status == StatusFailed)
		}
		rec, err := mgr.RunSync(ctx, RunRequest{
			Agent:             in.Agent,
			Prompt:            in.Prompt,
			Cwd:               safeCwd,
			Caller:            in.Caller,
			ConversationID:    in.ConversationID,
			ReuseSession:      effectiveReuseSession(in.ReuseSession, in.Worktree),
			SessionKey:        in.SessionKey,
			Model:             in.Model,
			Worktree:          in.Worktree,
			TimeoutSec:        in.TimeoutSec,
			ParentSessionRoot: sessionRoot,
		})
		if err != nil {
			return toolErrorResp(req.ID, err.Error())
		}
		return toolJSONResp(req.ID, rec, rec.Status == StatusFailed)

	case "cli_dispatch":
		var in mcpRunArgs
		if err := decodeStrictJSON(params.Arguments, &in); err != nil {
			return toolErrorResp(req.ID, "invalid cli_dispatch arguments: "+err.Error())
		}
		safeCwd, cerr := validateMCPCwd(in.Cwd, sessionRoot)
		if cerr != nil {
			return toolErrorResp(req.ID, cerr.Error())
		}
		in.Cwd = safeCwd
		hp := localHop(in.Caller)
		if daemon != nil {
			rec, err := daemon.DispatchAsync(ctx, in, hp)
			if err != nil {
				return toolErrorResp(req.ID, err.Error())
			}
			return toolJSONResp(req.ID, rec, false)
		}
		rec, err := mgr.DispatchAsync(RunRequest{
			Agent:             in.Agent,
			Prompt:            in.Prompt,
			Cwd:               safeCwd,
			Caller:            in.Caller,
			ConversationID:    in.ConversationID,
			ReuseSession:      effectiveReuseSession(in.ReuseSession, in.Worktree),
			SessionKey:        in.SessionKey,
			Model:             in.Model,
			Worktree:          in.Worktree,
			TimeoutSec:        in.TimeoutSec,
			ParentSessionRoot: sessionRoot,
		})
		if err != nil {
			return toolErrorResp(req.ID, err.Error())
		}
		return toolJSONResp(req.ID, rec, false)

	case "cli_status":
		var in struct {
			TaskID string `json:"task_id"`
			Limit  int    `json:"limit"`
		}
		if err := decodeStrictJSON(params.Arguments, &in); err != nil {
			return toolErrorResp(req.ID, "invalid cli_status arguments: "+err.Error())
		}
		if tid := strings.TrimSpace(in.TaskID); tid != "" {
			if err := ValidateTaskID(tid); err != nil {
				return toolErrorResp(req.ID, "非法 task_id: "+err.Error())
			}
			if daemon != nil {
				if rec, derr := daemon.GetTask(ctx, tid); derr == nil {
					return toolJSONResp(req.ID, rec, false)
				}
			}
			rec, err := mgr.GetTask(tid)
			if err != nil {
				return toolErrorResp(req.ID, "未找到任务: "+err.Error())
			}
			return toolJSONResp(req.ID, rec, false)
		}
		if in.Limit <= 0 {
			in.Limit = 10
		}
		if daemon != nil {
			if briefs, health, derr := daemon.ListTasks(ctx, in.Limit); derr == nil {
				return toolJSONResp(req.ID, map[string]any{
					"mode":   "daemon-v2",
					"health": health,
					"tasks":  briefs,
				}, false)
			}
		}
		rawList := mgr.ListTasks(in.Limit)
		briefs := make([]taskBrief, 0, len(rawList))
		for _, t := range rawList {
			briefs = append(briefs, taskBrief{
				ID:            t.ID,
				Agent:         t.Agent,
				Chain:         t.Chain,
				Status:        t.Status,
				ExecutionPath: t.ExecutionPath,
				StartedAt:     t.StartedAt,
				FinishedAt:    t.FinishedAt,
				DurationMs:    t.DurationMs,
			})
		}
		return toolJSONResp(req.ID, map[string]any{
			"mode":   "standalone",
			"health": mgr.PoolHealth(),
			"tasks":  briefs,
		}, false)

	case "cli_wait":
		var in struct {
			TaskIDs    []string `json:"task_ids"`
			TimeoutSec int      `json:"timeout_sec"`
		}
		if err := decodeStrictJSON(params.Arguments, &in); err != nil {
			return toolErrorResp(req.ID, "必须提供有效的 task_ids 数组")
		}
		ids, derr := dedupeAndCapTaskIDs(in.TaskIDs)
		if derr != nil {
			return toolErrorResp(req.ID, derr.Error())
		}
		if daemon != nil {
			recs, derr := daemon.Wait(ctx, ids, in.TimeoutSec)
			if derr != nil {
				return toolErrorResp(req.ID, derr.Error())
			}
			return toolJSONResp(req.ID, map[string]any{"tasks": recs}, false)
		}
		timeout := time.Duration(in.TimeoutSec) * time.Second
		if timeout <= 0 {
			timeout = 5 * time.Minute
		}
		recs := mgr.Wait(ctx, ids, timeout)
		return toolJSONResp(req.ID, map[string]any{"tasks": recs}, false)

	case "cli_cancel":
		var in struct {
			TaskID string `json:"task_id"`
		}
		if err := decodeStrictJSON(params.Arguments, &in); err != nil || strings.TrimSpace(in.TaskID) == "" {
			return toolErrorResp(req.ID, "必须提供 task_id")
		}
		tid := strings.TrimSpace(in.TaskID)
		if err := ValidateTaskID(tid); err != nil {
			return toolErrorResp(req.ID, "非法 task_id: "+err.Error())
		}
		if daemon != nil {
			canceled, derr := daemon.Cancel(ctx, tid)
			if derr != nil {
				return toolErrorResp(req.ID, derr.Error())
			}
			return toolJSONResp(req.ID, map[string]any{"task_id": tid, "canceled": canceled, "via": "daemon-v2"}, false)
		}
		canceled := mgr.Cancel(tid)
		return toolJSONResp(req.ID, map[string]any{"task_id": tid, "canceled": canceled, "via": "standalone"}, false)

	case "term_list":
		var empty struct{}
		if err := decodeStrictJSON(params.Arguments, &empty); err != nil {
			return toolErrorResp(req.ID, "invalid term_list arguments: "+err.Error())
		}
		if daemon == nil {
			return toolErrorResp(req.ID, "未连接到正在运行的 MCore 桌面端守护进程，无法读取在线交互终端（请在 MCore 窗口内使用，或改用 cli_run 后台派单）")
		}
		termToken := strings.TrimSpace(os.Getenv(EnvTerminalToken))
		hp := localHop("")
		tabs, derr := daemon.ListTerminals(ctx, termToken, hp)
		if derr != nil {
			return toolErrorResp(req.ID, derr.Error())
		}
		return toolJSONResp(req.ID, map[string]any{
			"terminals": tabs,
		}, false)

	case "term_read":
		var in struct {
			Target    string `json:"target"`
			TailLines int    `json:"tail_lines,omitempty"`
		}
		if err := decodeStrictJSON(params.Arguments, &in); err != nil {
			return toolErrorResp(req.ID, "invalid term_read arguments: "+err.Error())
		}
		if daemon == nil {
			return toolErrorResp(req.ID, "未连接到正在运行的 MCore 桌面端守护进程，无法读取在线交互终端")
		}
		termToken := strings.TrimSpace(os.Getenv(EnvTerminalToken))
		hp := localHop("")
		info, content, derr := daemon.ReadTerminal(ctx, termToken, hp, in.Target, in.TailLines)
		if derr != nil {
			return toolErrorResp(req.ID, derr.Error())
		}
		return toolJSONResp(req.ID, map[string]any{
			"terminal": info,
			"content":  content,
		}, false)

	case "term_send":
		var in TermSendRequest
		if err := decodeStrictJSON(params.Arguments, &in); err != nil {
			return toolErrorResp(req.ID, "invalid term_send arguments: "+err.Error())
		}
		if daemon == nil {
			return toolErrorResp(req.ID, "未连接到正在运行的 MCore 桌面端守护进程，无法向在线交互终端发消息")
		}
		termToken := strings.TrimSpace(os.Getenv(EnvTerminalToken))
		hp := localHop("")
		res, derr := daemon.SendToTerminal(ctx, termToken, hp, in)
		if derr != nil {
			return toolErrorResp(req.ID, derr.Error())
		}
		return toolJSONResp(req.ID, res, false)

	case "memory_search":
		var in MemorySearchRequest
		if err := decodeStrictJSON(params.Arguments, &in); err != nil {
			return toolErrorResp(req.ID, "invalid memory_search arguments: "+err.Error())
		}
		hp := localHop("")
		if daemon != nil {
			hits, derr := daemon.SearchMemory(ctx, hp, in)
			if derr != nil {
				return toolErrorResp(req.ID, derr.Error())
			}
			return toolJSONResp(req.ID, map[string]any{"via": "daemon-v2", "hits": hits}, false)
		}
		hits, merr := getStandaloneMem().SearchMemory(MemoryCallerContext{SessionRoot: sessionRoot, Caller: hp.Caller, Hop: hp.Hop}, in)
		if merr != nil {
			return toolErrorResp(req.ID, merr.Error())
		}
		return toolJSONResp(req.ID, map[string]any{"via": "standalone", "hits": hits}, false)

	case "memory_get":
		var in MemoryGetRequest
		if err := decodeStrictJSON(params.Arguments, &in); err != nil {
			return toolErrorResp(req.ID, "invalid memory_get arguments: "+err.Error())
		}
		hp := localHop("")
		if daemon != nil {
			res, derr := daemon.GetMemory(ctx, hp, in)
			if derr != nil {
				return toolErrorResp(req.ID, derr.Error())
			}
			return toolJSONResp(req.ID, map[string]any{"via": "daemon-v2", "memory": res}, false)
		}
		res, merr := getStandaloneMem().GetMemory(MemoryCallerContext{SessionRoot: sessionRoot, Caller: hp.Caller, Hop: hp.Hop}, in)
		if merr != nil {
			return toolErrorResp(req.ID, merr.Error())
		}
		return toolJSONResp(req.ID, map[string]any{"via": "standalone", "memory": res}, false)

	case "memory_save":
		var in MemorySaveRequest
		if err := decodeStrictJSON(params.Arguments, &in); err != nil {
			return toolErrorResp(req.ID, "invalid memory_save arguments: "+err.Error())
		}
		hp := localHop("")
		if daemon != nil {
			out, derr := daemon.SaveMemory(ctx, hp, in)
			if derr != nil {
				return toolErrorResp(req.ID, derr.Error())
			}
			return toolJSONResp(req.ID, map[string]any{"via": "daemon-v2", "card": out.Card, "created": out.Created, "similar_cards": out.SimilarCards}, false)
		}
		out, merr := getStandaloneMem().SaveMemory(MemoryCallerContext{SessionRoot: sessionRoot, Caller: hp.Caller, Hop: hp.Hop}, in)
		if merr != nil {
			return toolErrorResp(req.ID, merr.Error())
		}
		return toolJSONResp(req.ID, map[string]any{"via": "standalone", "card": out.Card, "created": out.Created, "similar_cards": out.SimilarCards}, false)

	case "memory_timeline":
		var in MemoryTimelineRequest
		if err := decodeStrictJSON(params.Arguments, &in); err != nil {
			return toolErrorResp(req.ID, "invalid memory_timeline arguments: "+err.Error())
		}
		hp := localHop("")
		if daemon != nil {
			tl, derr := daemon.MemoryTimeline(ctx, hp, in)
			if derr != nil {
				return toolErrorResp(req.ID, derr.Error())
			}
			return toolJSONResp(req.ID, map[string]any{"via": "daemon-v2", "timeline": tl}, false)
		}
		tl, merr := getStandaloneMem().MemoryTimeline(MemoryCallerContext{SessionRoot: sessionRoot, Caller: hp.Caller, Hop: hp.Hop}, in)
		if merr != nil {
			return toolErrorResp(req.ID, merr.Error())
		}
		return toolJSONResp(req.ID, map[string]any{"via": "standalone", "timeline": tl}, false)

	default:
		return toolErrorResp(req.ID, "unknown tool: "+params.Name)
	}
}

func mgrHome(mgr *Manager) string {
	if mgr == nil {
		return ""
	}
	return mgr.homeDir
}

func toolJSONResp(id any, payload any, isErr bool) rpcResponse {
	b, _ := json.MarshalIndent(payload, "", "  ")
	return rpcResponse{
		JSONRPC: "2.0",
		ID:      id,
		Result: map[string]any{
			"content": []map[string]any{
				{"type": "text", "text": string(b)},
			},
			"isError": isErr,
		},
	}
}

func toolErrorResp(id any, msg string) rpcResponse {
	return rpcResponse{
		JSONRPC: "2.0",
		ID:      id,
		Result: map[string]any{
			"content": []map[string]any{
				{"type": "text", "text": msg},
			},
			"isError": true,
		},
	}
}
