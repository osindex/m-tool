package climesh

// Constants for MCore CLI Mesh MCP server & shared skill registration.
const (
	MCPServerName = "mcore-cli-mesh"
	SkillName     = "cli-mesh"
	DefaultMaxHop = 2
	MaxAllowedHop = 5
	EnvHop        = "MCORE_AGENT_HOP"
	EnvMaxHop     = "MCORE_AGENT_MAX_HOP"
	EnvChain      = "MCORE_AGENT_CHAIN"
	EnvCaller     = "MCORE_AGENT_CALLER"
)

// TaskStatus represents the lifecycle state of a delegated CLI task.
type TaskStatus string

const (
	StatusRunning   TaskStatus = "running"
	StatusCompleted TaskStatus = "completed"
	StatusFailed    TaskStatus = "failed"
	StatusCanceled  TaskStatus = "canceled"
)

// RunRequest describes one CLI delegation request (sync or async).
type RunRequest struct {
	Agent          string `json:"agent"`                     // agy | claude | codex
	Prompt         string `json:"prompt"`                    // task prompt
	Cwd            string `json:"cwd,omitempty"`             // workspace directory
	Caller         string `json:"caller,omitempty"`          // optional caller label (e.g. codex / claude / agy / user)
	ConversationID string `json:"conversation_id,omitempty"` // optional resume session/conversation id
	Model          string `json:"model,omitempty"`           // optional model override
	Worktree       bool   `json:"worktree,omitempty"`        // isolate edits in a temporary git worktree
	TimeoutSec     int    `json:"timeout_sec,omitempty"`     // default 300s (5m)
	AllowRepeat    bool   `json:"allow_repeat,omitempty"`    // allow re-entering same agent in chain
	Mode           string `json:"mode,omitempty"`            // sync | async
}

// TaskRecord is the durable JSON summary of a delegated CLI execution stored under <home>/mesh/tasks/<id>/result.json.
type TaskRecord struct {
	ID             string     `json:"id"`
	Agent          string     `json:"agent"`
	Caller         string     `json:"caller,omitempty"`
	Chain          string     `json:"chain,omitempty"`
	Hop            int        `json:"hop"`
	Mode           string     `json:"mode"` // sync | async
	Cwd            string     `json:"cwd"`
	WorktreePath   string     `json:"worktree_path,omitempty"`
	WorktreeBranch string     `json:"worktree_branch,omitempty"`
	Prompt         string     `json:"prompt"`
	Status         TaskStatus `json:"status"`
	PID              int        `json:"pid,omitempty"`
	ProcessName      string     `json:"process_name,omitempty"`
	ProcessStartTime string     `json:"process_start_time,omitempty"`
	LastEvent      string     `json:"last_event,omitempty"`
	LogCount       int        `json:"log_count,omitempty"`
	Summary        string     `json:"summary,omitempty"`
	ConversationID string     `json:"conversation_id,omitempty"`
	ChangedFiles   []string   `json:"changed_files,omitempty"`
	ExitCode       int        `json:"exit_code"`
	Error          string     `json:"error,omitempty"`
	StartedAt      string     `json:"started_at"`
	FinishedAt     string     `json:"finished_at,omitempty"`
	DurationMs     int64      `json:"duration_ms"`
}

// LogEvent represents a single structured line recorded in <taskDir>/events.jsonl.
type LogEvent struct {
	Timestamp string `json:"ts"`
	Type      string `json:"type"` // start | stdout | stderr | info | done
	Message   string `json:"msg"`
}

// RegistrationStatus reports whether mcore-cli-mesh MCP & shared cli-mesh SKILL.md are registered across the 3 CLIs.
type RegistrationStatus struct {
	AgyMCP      bool
	ClaudeMCP   bool
	CodexMCP    bool
	AgySkill    bool
	ClaudeSkill bool
	CodexSkill  bool
	Executable  string
}

// FullyRegistered reports whether all 3 CLIs have both MCP and shared skill configured.
func (s RegistrationStatus) FullyRegistered() bool {
	return s.AgyMCP && s.ClaudeMCP && s.CodexMCP && s.AgySkill && s.ClaudeSkill && s.CodexSkill
}

// RegisteredMCPCount returns how many of the 3 CLIs have mcore-cli-mesh registered.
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
