package climesh

import (
	"fmt"
	"strings"

	"mcore/internal/memory"
)

// MemoryCallerContext carries trusted caller identity & SessionRoot extracted from
// process environment / daemon headers (never decoded from LLM tool JSON arguments).
type MemoryCallerContext struct {
	SessionRoot string
	Caller      string
	Hop         int
}

// MemorySearchRequest is the strict MCP / Daemon JSON payload for memory_search.
type MemorySearchRequest struct {
	Query      string   `json:"query"`
	Scope      string   `json:"scope,omitempty"`       // all | workspace | global
	Sources    []string `json:"sources,omitempty"`     // optional filter: card, claude, codex, agy, mcore-chat, mcore-note, web
	IncludeRaw *bool    `json:"include_raw,omitempty"` // default true
	Limit      int      `json:"limit,omitempty"`       // default 10, max 30
}

// MemorySaveRequest is the strict MCP / Daemon JSON payload for memory_save.
type MemorySaveRequest struct {
	Scope    string   `json:"scope,omitempty"`    // workspace (default) | global
	Category string   `json:"category,omitempty"` // rule | decision | preference | bugfix | checkpoint
	Title    string   `json:"title"`
	Content  string   `json:"content"`
	Tags     []string `json:"tags,omitempty"`
	Pinned   bool     `json:"pinned,omitempty"`
}

// MemoryTimelineRequest is the strict MCP / Daemon JSON payload for memory_timeline.
type MemoryTimelineRequest struct {
	Sources []string `json:"sources,omitempty"`
	Limit   int      `json:"limit,omitempty"`
}

// MemoryBridge decouples CoordinatorDaemon from concrete memory storage while enforcing
// trusted caller SessionRoot workspace isolation on every MCP call.
type MemoryBridge interface {
	SearchMemory(caller MemoryCallerContext, req MemorySearchRequest) ([]memory.SearchHit, error)
	SaveMemory(caller MemoryCallerContext, req MemorySaveRequest) (memory.MemoryCard, error)
	MemoryTimeline(caller MemoryCallerContext, req MemoryTimelineRequest) (memory.TimelineResult, error)
}

// EngineMemoryBridge adapts *memory.Engine to MemoryBridge with strict ForMCP workspace isolation.
type EngineMemoryBridge struct {
	Engine       *memory.Engine
	CrossProcess bool // true in standalone MCP mode so concurrent processes reload under file lock before writing
	OnSave       func(memory.MemoryCard)
}

// NewEngineMemoryBridge wraps a memory.Engine for authenticated MCP/daemon memory operations.
func NewEngineMemoryBridge(eng *memory.Engine, onSave func(memory.MemoryCard)) *EngineMemoryBridge {
	return &EngineMemoryBridge{Engine: eng, OnSave: onSave}
}

func (b *EngineMemoryBridge) SearchMemory(caller MemoryCallerContext, req MemorySearchRequest) ([]memory.SearchHit, error) {
	if b == nil || b.Engine == nil {
		return nil, fmt.Errorf("MCore 本地记忆引擎未初始化")
	}
	if b.CrossProcess {
		b.Engine.ReloadIfChanged()
	}
	limit := req.Limit
	if limit <= 0 {
		limit = 10
	}
	if limit > 30 {
		limit = 30
	}
	hits := b.Engine.Search(memory.SearchOptions{
		Query:      req.Query,
		Scope:      req.Scope,
		Workspace:  caller.SessionRoot,
		Sources:    req.Sources,
		IncludeRaw: req.IncludeRaw,
		Limit:      limit,
		ForMCP:     true, // Always enforce mcp_visible==true + SessionRoot workspace boundary!
	})
	return hits, nil
}

func (b *EngineMemoryBridge) SaveMemory(caller MemoryCallerContext, req MemorySaveRequest) (memory.MemoryCard, error) {
	if b == nil || b.Engine == nil {
		return memory.MemoryCard{}, fmt.Errorf("MCore 本地记忆引擎未初始化")
	}
	scope := strings.ToLower(strings.TrimSpace(req.Scope))
	if scope != memory.ScopeGlobal {
		scope = memory.ScopeWorkspace
	}
	// Background sub-agents (HOP >= 1) cannot poison global memory or pin cards across workspaces.
	pinned := req.Pinned
	if caller.Hop >= 1 {
		if scope == memory.ScopeGlobal {
			return memory.MemoryCard{}, fmt.Errorf("后台子任务（HOP>=1）禁止写入 global 全局记忆，请使用 workspace 作用域")
		}
		pinned = false
	}
	ws := ""
	if scope == memory.ScopeWorkspace {
		ws = memory.CanonicalWorkspace(caller.SessionRoot)
		if ws == "" {
			return memory.MemoryCard{}, fmt.Errorf("无法确定当前工作区路径，若要保存跨项目偏好请传 scope=\"global\"")
		}
	}
	createdBy := strings.TrimSpace(caller.Caller)
	if createdBy == "" {
		createdBy = "mcp"
	}
	inCard := memory.MemoryCard{
		Scope:      scope,
		Workspace:  ws,
		Category:   req.Category,
		Title:      req.Title,
		Content:    req.Content,
		Tags:       req.Tags,
		CreatedBy:  createdBy,
		Pinned:     pinned,
		MCPVisible: true,
	}
	var (
		card memory.MemoryCard
		err  error
	)
	if b.CrossProcess {
		card, err = b.Engine.UpsertCardCrossProcess(inCard)
	} else {
		card, err = b.Engine.UpsertCard(inCard)
	}
	if err != nil {
		return memory.MemoryCard{}, err
	}
	if b.OnSave != nil {
		b.OnSave(card)
	}
	return card, nil
}

func (b *EngineMemoryBridge) MemoryTimeline(caller MemoryCallerContext, req MemoryTimelineRequest) (memory.TimelineResult, error) {
	if b == nil || b.Engine == nil {
		return memory.TimelineResult{}, fmt.Errorf("MCore 本地记忆引擎未初始化")
	}
	if b.CrossProcess {
		b.Engine.ReloadIfChanged()
	}
	limit := req.Limit
	if limit <= 0 {
		limit = 12
	}
	if limit > 30 {
		limit = 30
	}
	return b.Engine.Timeline(caller.SessionRoot, true, limit, req.Sources), nil
}
