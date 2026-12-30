package climesh

// Constants for MCore CLI Mesh v2 Coordinator Daemon, MCP server & shared skill registration.
const (
	MCPServerName       = "mcore-cli-mesh"
	SkillName           = "cli-mesh"
	DaemonProtocolVer   = 2
	DefaultMaxHop       = 2
	MaxAllowedHop       = 5
	DefaultMaxWorkers   = 2
	MaxAllowedWorkers   = 6
	DefaultMaxPerAgent  = 1
	MaxAllowedPerAgent  = 3
	EnvHop              = "MCORE_AGENT_HOP"
	EnvMaxHop           = "MCORE_AGENT_MAX_HOP"
	EnvChain            = "MCORE_AGENT_CHAIN"
	EnvCaller           = "MCORE_AGENT_CALLER"
)

// TaskStatus represents the lifecycle state of a delegated CLI task.
type TaskStatus string

const (
	StatusQueued    TaskStatus = "queued"
	StatusRunning   TaskStatus = "running"
	StatusCompleted TaskStatus = "completed"
	StatusFailed    TaskStatus = "failed"
	StatusCanceled  TaskStatus = "canceled"
)

// LimiterConfig controls concurrency and anti-abuse pacing across CLI delegations.
type LimiterConfig struct {
	MaxConcurrent         int `json:"max_concurrent"`          // global concurrent CLI workers (default 2, range 1..6)
	MaxPerAgent           int `json:"max_per_agent"`           // max concurrent workers per CLI vendor (default 1, range 1..3)
	MinDispatchIntervalMs int `json:"min_dispatch_interval_ms"` // minimum ms between launches for the same agent (default 1500)
}

// DefaultLimiterConfig returns conservative account-safe concurrency defaults.
func DefaultLimiterConfig() LimiterConfig {
	return LimiterConfig{
		MaxConcurrent:         DefaultMaxWorkers,
		MaxPerAgent:           DefaultMaxPerAgent,
		MinDispatchIntervalMs: 1500,
	}
}

// Normalize clamps limiter parameters into safe operating bounds.
func (c LimiterConfig) Normalize() LimiterConfig {
	if c.MaxConcurrent <= 0 {
		c.MaxConcurrent = DefaultMaxWorkers
	}
	if c.MaxConcurrent > MaxAllowedWorkers {
		c.MaxConcurrent = MaxAllowedWorkers
	}
	if c.MaxPerAgent <= 0 {
		c.MaxPerAgent = DefaultMaxPerAgent
	}
	if c.MaxPerAgent > MaxAllowedPerAgent {
		c.MaxPerAgent = MaxAllowedPerAgent
	}
	if c.MaxPerAgent > c.MaxConcurrent {
		c.MaxPerAgent = c.MaxConcurrent
	}
	if c.MinDispatchIntervalMs < 0 {
		c.MinDispatchIntervalMs = 0
	}
	if c.MinDispatchIntervalMs > 30000 {
		c.MinDispatchIntervalMs = 30000
	}
	return c
}

// RunRequest describes one CLI delegation request (sync or async).
type RunRequest struct {
	Agent          string `json:"agent"`                     // agy | agy2 | claude | codex
	Prompt         string `json:"prompt"`                    // task prompt
	Cwd            string `json:"cwd,omitempty"`             // workspace directory
	Caller         string `json:"caller,omitempty"`          // optional caller label (e.g. codex / claude / agy / user)
	ConversationID string `json:"conversation_id,omitempty"` // optional resume session/conversation id
	ReuseSession   bool   `json:"reuse_session,omitempty"`   // reuse warm persistent worker / last session for (agent, cwd, session_key)
	SessionKey     string `json:"session_key,omitempty"`     // optional logical session bucket (default "default")
	Model          string `json:"model,omitempty"`           // optional model override
	Worktree       bool   `json:"worktree,omitempty"`        // isolate edits in a temporary git worktree
	TimeoutSec     int    `json:"timeout_sec,omitempty"`     // default 300s (5m)
	AllowRepeat    bool   `json:"allow_repeat,omitempty"`    // allow re-entering same agent in chain (internal only, never exposed on MCP)
	Mode           string `json:"mode,omitempty"`            // sync | async

	// Trusted internal propagation fields populated by MCP bridge / daemon headers (never decoded from LLM tool JSON).
	HasParentHop      bool   `json:"-"`
	ParentHop         int    `json:"-"`
	ParentMaxHop      int    `json:"-"`
	ParentChain       string `json:"-"`
	ParentSessionRoot string `json:"-"`
}

// TaskRecord is the durable JSON summary of a delegated CLI execution stored under <home>/mesh/tasks/<id>/result.json.
type TaskRecord struct {
	ID               string     `json:"id"`
	Agent            string     `json:"agent"`
	Account          string     `json:"account,omitempty"`       // Antigravity account that actually ran the task (agy | agy2), set once agy2 is enabled
	FailoverFrom     string     `json:"failover_from,omitempty"` // account that ran out of quota before Account took over
	Caller           string     `json:"caller,omitempty"`
	Chain            string     `json:"chain,omitempty"`
	Hop              int        `json:"hop"`
	Mode             string     `json:"mode"` // sync | async
	Cwd              string     `json:"cwd"`
	WorktreePath     string     `json:"worktree_path,omitempty"`
	WorktreeBranch   string     `json:"worktree_branch,omitempty"`
	Prompt           string     `json:"prompt"`
	Status           TaskStatus `json:"status"`
	PID              int        `json:"pid,omitempty"`
	ProcessName      string     `json:"process_name,omitempty"`
	ProcessStartTime string     `json:"process_start_time,omitempty"`
	ExecutionPath    string     `json:"execution_path,omitempty"` // warm-stream | resume | cold
	SessionKey       string     `json:"session_key,omitempty"`
	LastEvent        string     `json:"last_event,omitempty"`
	LogCount         int        `json:"log_count,omitempty"`
	Summary          string     `json:"summary,omitempty"`
	ConversationID   string     `json:"conversation_id,omitempty"`
	ChangedFiles     []string   `json:"changed_files,omitempty"`
	ExitCode         int        `json:"exit_code"`
	Error            string     `json:"error,omitempty"`
	StartedAt        string     `json:"started_at"`
	FinishedAt       string     `json:"finished_at,omitempty"`
	DurationMs       int64      `json:"duration_ms,omitempty"`
}

// DaemonHealth describes the live state of the MCore Coordinator Daemon & worker pool.
type DaemonHealth struct {
	OK              bool          `json:"ok"`
	ProtocolVersion int           `json:"protocol_version"`
	Addr            string        `json:"addr,omitempty"`
	PID             int           `json:"pid"`
	ServerProof     string        `json:"server_proof,omitempty"`
	RunningTasks    int           `json:"running_tasks"`
	QueuedTasks     int           `json:"queued_tasks"`
	WarmWorkers     int           `json:"warm_workers"`
	CachedSessions  int           `json:"cached_sessions"`
	Limiter         LimiterConfig `json:"limiter"`
	StartedAt       string        `json:"started_at,omitempty"`
}

// LogEvent represents one structured line in <taskDir>/events.jsonl.
type LogEvent struct {
	Timestamp string `json:"ts"`
	Type      string `json:"type"` // start | queued | stdout | stderr | done
	Message   string `json:"msg"`
}

// RegistrationStatus summarizes whether MCore CLI Mesh MCP & Skill are installed across all 3 CLIs.
type RegistrationStatus struct {
	AgyMCP      bool
	ClaudeMCP   bool
	CodexMCP    bool
	AgySkill    bool
	ClaudeSkill bool
	CodexSkill  bool
	Executable  string
}

// FullyRegistered reports whether all 3 CLIs have both MCP and Skill registered.
func (s RegistrationStatus) FullyRegistered() bool {
	return s.AgyMCP && s.ClaudeMCP && s.CodexMCP && s.AgySkill && s.ClaudeSkill && s.CodexSkill
}

// RegisteredMCPCount returns how many CLIs have mcore-cli-mesh registered.
func (s RegistrationStatus) RegisteredMCPCount() int {
	n := 0
	if s.AgyMCP {
		n++
	}
	if s.ClaudeMCP {
		n++
	}
	if s.CodexMCP {
		n++
	}
	return n
}
