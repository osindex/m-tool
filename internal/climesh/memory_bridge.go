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
	Query              string   `json:"query"`
	Scope              string   `json:"scope,omitempty"`               // all | workspace | global
	Sources            []string `json:"sources,omitempty"`             // optional filter: card, claude, codex, agy, mcore-chat, mcore-note, web
	IncludeRaw         *bool    `json:"include_raw,omitempty"`         // default true
	IncludeInactive    bool     `json:"include_inactive,omitempty"`    // default false: hide outdated/archived
	IncludePreferences *bool    `json:"include_preferences,omitempty"` // default false on non-global task queries to reduce noise
	CrossProject       bool     `json:"cross_project,omitempty"`       // include other-project cards as analogy_only=true
	Limit              int      `json:"limit,omitempty"`               // default 10, max 30
}

// MemorySaveRequest is the strict MCP / Daemon JSON payload for memory_save.
type MemorySaveRequest struct {
	ID              string   `json:"id,omitempty"`               // optional existing card ID for in-place update
	Scope           string   `json:"scope,omitempty"`            // workspace (default) | global
	Category        string   `json:"category,omitempty"`         // rule | decision | preference | bugfix | checkpoint
	Status          string   `json:"status,omitempty"`           // active (default) | pending_verification | outdated | archived
	Title           string   `json:"title"`
	Content         string   `json:"content"`
	Tags            []string `json:"tags,omitempty"`
	Pinned          *bool    `json:"pinned,omitempty"`
	ExpectedSHA256  string   `json:"expected_sha256,omitempty"`  // CAS optimistic lock on updates
	CheckDuplicates *bool    `json:"check_duplicates,omitempty"` // default true: return similar_cards on new writes
}

// MemoryGetRequest is the strict MCP / Daemon JSON payload for progressive memory_get (outline -> section | full).
type MemoryGetRequest struct {
	ID             string `json:"id"`
	View           string `json:"view,omitempty"`            // outline (default) | section | full
	SectionID      string `json:"section_id,omitempty"`      // e.g. s0001
	ExpectedSHA256 string `json:"expected_sha256,omitempty"` // verifies card hash matches outline
	Offset         int    `json:"offset,omitempty"`
	Limit          int    `json:"limit,omitempty"`
	CrossProject   bool   `json:"cross_project,omitempty"`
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
	SaveMemory(caller MemoryCallerContext, req MemorySaveRequest) (memory.SaveCardOutcome, error)
	GetMemory(caller MemoryCallerContext, req MemoryGetRequest) (memory.CardReadResult, error)
	MemoryTimeline(caller MemoryCallerContext, req MemoryTimelineRequest) (memory.TimelineResult, error)
}

// EngineMemoryBridge adapts *memory.Engine to MemoryBridge with strict ForMCP workspace isolation.
type EngineMemoryBridge struct {
	Engine            *memory.Engine
	CrossProcess      bool // true in standalone MCP mode so concurrent processes reload under file lock before writing
	AllowCrossProject bool // default false: cross_project=true from LLM is denied unless explicitly opted in
	OnSave            func(memory.MemoryCard)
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
	excludePrefs := false
	if req.IncludePreferences != nil {
		excludePrefs = !*req.IncludePreferences
	}
	crossProject := req.CrossProject && b.AllowCrossProject && caller.Hop == 0 && strings.TrimSpace(caller.SessionRoot) != ""
	hits := b.Engine.Search(memory.SearchOptions{
		Query:               req.Query,
		Scope:               req.Scope,
		Workspace:           caller.SessionRoot,
		Sources:             req.Sources,
		IncludeRaw:          req.IncludeRaw,
		IncludeInactive:     req.IncludeInactive,
		ExcludePreferences:  excludePrefs,
		CrossProject:        crossProject,
		RelevanceFloorRatio: memory.DefaultAgentRelevanceFloor,
		Limit:               limit,
		ForMCP:              true, // Always enforce mcp_visible==true + SessionRoot workspace boundary!
	})
	return hits, nil
}

func (b *EngineMemoryBridge) SaveMemory(caller MemoryCallerContext, req MemorySaveRequest) (memory.SaveCardOutcome, error) {
	if b == nil || b.Engine == nil {
		return memory.SaveCardOutcome{}, fmt.Errorf("MCore 本地记忆引擎未初始化")
	}
	scope := strings.ToLower(strings.TrimSpace(req.Scope))
	if scope != memory.ScopeGlobal {
		scope = memory.ScopeWorkspace
	}
	// Background sub-agents (HOP >= 1) cannot poison global memory or change pin state.
	pinned := false
	preservePinned := req.Pinned == nil
	if req.Pinned != nil {
		pinned = *req.Pinned
	}
	if caller.Hop >= 1 {
		if scope == memory.ScopeGlobal {
			return memory.SaveCardOutcome{}, fmt.Errorf("后台子任务（HOP>=1）禁止写入 global 全局记忆，请使用 workspace 作用域")
		}
		pinned = false
		preservePinned = true
	}
	ws := ""
	if scope == memory.ScopeWorkspace {
		ws = memory.CanonicalWorkspace(caller.SessionRoot)
		if ws == "" {
			return memory.SaveCardOutcome{}, fmt.Errorf("无法确定当前工作区路径，若要保存跨项目偏好请传 scope=\"global\"")
		}
	}
	createdBy := strings.TrimSpace(caller.Caller)
	if createdBy == "" {
		createdBy = "mcp"
	}
	checkDups := true
	if req.CheckDuplicates != nil {
		checkDups = *req.CheckDuplicates
	}
	inCard := memory.MemoryCard{
		ID:         strings.TrimSpace(req.ID),
		Scope:      scope,
		Workspace:  ws,
		Category:   req.Category,
		Status:     req.Status,
		Title:      req.Title,
		Content:    req.Content,
		Tags:       req.Tags,
		CreatedBy:  createdBy,
		Pinned:     pinned,
		MCPVisible: true,
	}
	outcome, err := b.Engine.SaveCardChecked(inCard, memory.SaveCardOptions{
		ExpectedSHA256:   req.ExpectedSHA256,
		CheckDuplicates:  checkDups,
		CrossProcess:     b.CrossProcess,
		ForMCP:           true,
		CallerWorkspace:  caller.SessionRoot,
		AllowGlobalWrite: caller.Hop == 0,
		PreserveStatus:   true,
		PreserveTags:     true,
		PreserveCategory: true,
		PreservePinned:   preservePinned,
	})
	if err != nil {
		return memory.SaveCardOutcome{}, err
	}
	if b.OnSave != nil {
		b.OnSave(outcome.Card)
	}
	return outcome, nil
}

func (b *EngineMemoryBridge) GetMemory(caller MemoryCallerContext, req MemoryGetRequest) (memory.CardReadResult, error) {
	if b == nil || b.Engine == nil {
		return memory.CardReadResult{}, fmt.Errorf("MCore 本地记忆引擎未初始化")
	}
	if b.CrossProcess {
		b.Engine.ReloadIfChanged()
	}
	crossProject := req.CrossProject && b.AllowCrossProject && caller.Hop == 0 && strings.TrimSpace(caller.SessionRoot) != ""
	return b.Engine.ReadCardProgressive(
		req.ID,
		req.View,
		req.SectionID,
		req.ExpectedSHA256,
		req.Offset,
		req.Limit,
		caller.SessionRoot,
		crossProject,
		true,
	)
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
