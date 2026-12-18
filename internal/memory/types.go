package memory

const (
	SourceClaude      = "claude"
	SourceCodex       = "codex"
	SourceAgy         = "agy"
	SourceMCoreChat   = "mcore-chat"
	SourceMCoreNote   = "mcore-note"
	SourceMCoreMesh   = "mcore-mesh"
	SourceWebChatGPT  = "web-chatgpt"
	SourceWebClaude   = "web-claude"
	SourceWebDeepSeek = "web-deepseek"
	SourceWebGemini   = "web-gemini"
	SourceWebOther    = "web-other"

	ScopeWorkspace = "workspace"
	ScopeGlobal    = "global"

	CategoryRule       = "rule"
	CategoryDecision   = "decision"
	CategoryPreference = "preference"
	CategoryBugfix     = "bugfix"
	CategoryCheckpoint = "checkpoint"

	maxTurnRunes        = 5000
	maxTurnsPerConv     = 80
	maxCardTitleRunes   = 160
	maxCardContentRunes = 4000
	maxCardsTotal       = 2000
	maxPinnedCards      = 200
	maxConvsTotal       = 1200
	maxWebSyncTurns     = 80

	// Generous load caps well above max serialized UTF-8 sizes so valid libraries are never truncated on reload.
	maxCardsFileBytes    = 48 * 1024 * 1024
	maxManifestFileBytes = 32 * 1024 * 1024
	maxConvFileBytes     = 8 * 1024 * 1024
)

// Turn represents one cleaned conversational turn inside an archived conversation.
type Turn struct {
	Role      string `json:"role"`                // user | assistant
	Text      string `json:"text"`                // cleaned UTF-8 text (bounded)
	Timestamp int64  `json:"timestamp,omitempty"` // unix seconds
}

// ConversationRecord stores one normalized conversation indexed from a local CLI,
// MCore built-in workspace tool, imported archive, or Chrome extension web sync.
type ConversationRecord struct {
	ID          string `json:"id"`
	Source      string `json:"source"`
	Title       string `json:"title"`
	Workspace   string `json:"workspace,omitempty"`
	SourceURL   string `json:"source_url,omitempty"`
	Turns       []Turn `json:"turns"`
	ContentHash string `json:"content_hash"`
	MCPVisible  bool   `json:"mcp_visible"`
	UpdatedAt   int64  `json:"updated_at"`
}

// ConversationSummary is a lightweight index entry kept in manifest.json and returned in list views.
type ConversationSummary struct {
	ID         string `json:"id"`
	Source     string `json:"source"`
	Title      string `json:"title"`
	Workspace  string `json:"workspace,omitempty"`
	SourceURL  string `json:"source_url,omitempty"`
	TurnCount  int    `json:"turn_count"`
	Preview    string `json:"preview,omitempty"`
	MCPVisible bool   `json:"mcp_visible"`
	UpdatedAt  int64  `json:"updated_at"`
}

// MemoryCard stores a distilled, high-signal long-term memory item (rule, decision, preference, bugfix, checkpoint).
type MemoryCard struct {
	ID           string   `json:"id"`
	Scope        string   `json:"scope"` // workspace | global
	Workspace    string   `json:"workspace,omitempty"`
	Category     string   `json:"category"` // rule | decision | preference | bugfix | checkpoint
	Title        string   `json:"title"`
	Content      string   `json:"content"`
	Tags         []string `json:"tags,omitempty"`
	SourceConvID string   `json:"source_conv_id,omitempty"`
	CreatedBy    string   `json:"created_by,omitempty"` // user | claude | codex | agy | mcore-llm
	Pinned       bool     `json:"pinned,omitempty"`
	MCPVisible   bool     `json:"mcp_visible"`
	UpdatedAt    int64    `json:"updated_at"`
}

// SearchOptions configures hybrid keyword/BM25 retrieval across memory cards and archived conversations.
type SearchOptions struct {
	Query      string   `json:"query"`
	Scope      string   `json:"scope,omitempty"`       // all | workspace | global
	Workspace  string   `json:"workspace,omitempty"`   // active or trusted session root
	Sources    []string `json:"sources,omitempty"`     // optional filter: card, claude, codex, agy, web-*, etc.
	IncludeRaw *bool    `json:"include_raw,omitempty"` // default true
	Limit      int      `json:"limit,omitempty"`       // default 12, max 50
	ForMCP     bool     `json:"-"`                     // true enforces strict mcp_visible + SessionRoot workspace boundary
}

// SearchHit is one ranked search result returned to UI or MCP clients.
type SearchHit struct {
	Kind       string   `json:"kind"` // card | conversation
	ID         string   `json:"id"`
	Source     string   `json:"source"`
	Category   string   `json:"category,omitempty"`
	Scope      string   `json:"scope,omitempty"`
	Title      string   `json:"title"`
	Snippet    string   `json:"snippet"`
	Workspace  string   `json:"workspace,omitempty"`
	SourceURL  string   `json:"source_url,omitempty"`
	Tags       []string `json:"tags,omitempty"`
	Pinned     bool     `json:"pinned,omitempty"`
	MCPVisible bool     `json:"mcp_visible"`
	Score      float64  `json:"score"`
	UpdatedAt  int64    `json:"updated_at"`
}

// TimelineResult summarizes pinned cards and recent cross-tool conversations for rapid context handoff.
type TimelineResult struct {
	Workspace     string                `json:"workspace,omitempty"`
	PinnedCards   []MemoryCard          `json:"pinned_cards"`
	RecentCards   []MemoryCard          `json:"recent_cards"`
	Conversations []ConversationSummary `json:"conversations"`
}

// WebSyncPayload is the JSON contract accepted by MCore's isolated 127.0.0.1 Web Sync endpoint
// from the MCore Memo Chrome/Edge extension.
type WebSyncPayload struct {
	Source     string `json:"source"`                // web-chatgpt | web-claude | web-deepseek | web-gemini | web-other
	ExternalID string `json:"external_id,omitempty"` // platform conversation ID
	Title      string `json:"title"`
	URL        string `json:"url"`
	Turns      []Turn `json:"turns"`
	UpdatedAt  int64  `json:"updated_at,omitempty"`
}

// SyncStats reports how many sources were scanned and updated during an incremental local sync pass.
type SyncStats struct {
	ScannedFiles int   `json:"scanned_files"`
	UpdatedConvs int   `json:"updated_convs"`
	FailedFiles  int   `json:"failed_files,omitempty"`
	TotalCards   int   `json:"total_cards"`
	TotalConvs   int   `json:"total_convs"`
	LastSyncUnix int64 `json:"last_sync_unix"`
}

// SourceDisplayName returns a concise human-readable label for a memory source.
func SourceDisplayName(src string) string {
	switch src {
	case SourceClaude:
		return "Claude"
	case SourceCodex:
		return "Codex"
	case SourceAgy:
		return "AGY"
	case SourceMCoreChat:
		return "MCore 对话"
	case SourceMCoreNote:
		return "速记"
	case SourceMCoreMesh:
		return "CLI 互调"
	case SourceWebChatGPT:
		return "ChatGPT"
	case SourceWebClaude:
		return "Claude 网页"
	case SourceWebDeepSeek:
		return "DeepSeek"
	case SourceWebGemini:
		return "Gemini"
	case SourceWebOther:
		return "网页对话"
	default:
		return src
	}
}

// CategoryDisplayName returns a concise Chinese label for a memory card category.
func CategoryDisplayName(cat string) string {
	switch cat {
	case CategoryRule:
		return "项目规则"
	case CategoryDecision:
		return "架构决策"
	case CategoryPreference:
		return "全局偏好"
	case CategoryBugfix:
		return "踩坑记录"
	case CategoryCheckpoint:
		return "阶段交接"
	default:
		return "记忆"
	}
}
