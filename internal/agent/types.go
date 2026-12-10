package agent

import (
	"context"
	"encoding/json"
	"time"
)

// ImageAttachment holds a multimodal image attached to a user turn.
type ImageAttachment struct {
	Path    string `json:"path,omitempty"`
	Name    string `json:"name,omitempty"`
	DataURL string `json:"-"`
}

// Message represents a chat turn exchanged with the LLM.
type Message struct {
	Role       string            `json:"role"` // system | user | assistant | tool
	Content    string            `json:"content"`
	Images     []ImageAttachment `json:"images,omitempty"`
	Reasoning  string            `json:"reasoning_content,omitempty"`
	ToolCalls  []ToolCall        `json:"tool_calls,omitempty"`
	ToolCallID string            `json:"tool_call_id,omitempty"`
	ToolName   string            `json:"name,omitempty"`
}

// ToolCall is a function invocation requested by the model.
type ToolCall struct {
	ID       string           `json:"id"`
	Type     string           `json:"type"`
	Function ToolCallFunction `json:"function"`
}

// ToolCallFunction carries tool name and raw JSON arguments.
type ToolCallFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// ToolSpec describes a tool schema for OpenAI/DeepSeek/Ollama function calling.
type ToolSpec struct {
	Name             string         `json:"name"`
	Description      string         `json:"description"`
	Parameters       map[string]any `json:"parameters"`
	RequiresApproval bool           `json:"-"`
	Source           string         `json:"-"`
}

// FileChange captures before/after text of an agent file modification for live DiffView.
type FileChange struct {
	Path      string    `json:"path"`
	RelPath   string    `json:"rel_path"`
	Before    string    `json:"before"`
	After     string    `json:"after"`
	Created   bool      `json:"created"`
	Timestamp time.Time `json:"timestamp"`
}

// ToolOutput is returned by a tool execution.
type ToolOutput struct {
	Content    string
	IsError    bool
	FileChange *FileChange
}

// Tool is implemented by built-in workspace coding tools.
type Tool interface {
	Spec() ToolSpec
	Execute(ctx context.Context, args json.RawMessage) ToolOutput
}

// ApprovalRequest describes a mutating tool action awaiting user consent.
type ApprovalRequest struct {
	ToolName  string
	Source    string
	Arguments string
	Summary   string
}

// ApprovalFunc asks the UI whether to allow a mutating tool execution.
type ApprovalFunc func(ctx context.Context, req ApprovalRequest) (bool, error)

// EventKind categorizes streaming events from Runner to UI.
type EventKind int

const (
	EventAssistantStart EventKind = iota
	EventReasoningDelta
	EventTextDelta
	EventToolStart
	EventToolDone
	EventFileChanged
	EventTurnComplete
	EventError
)

// StreamEvent is delivered incrementally to the UI during a run.
type StreamEvent struct {
	Kind       EventKind
	Text       string
	ToolCall   *ToolCall
	ToolOutput *ToolOutput
	FileChange *FileChange
	Message    *Message
	Err        error
}
