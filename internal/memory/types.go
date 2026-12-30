package memory

import "fmt"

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

	// Card lifecycle statuses (inspired by Mote):
	// - active: authoritative, discoverable, can authorize actions
	// - pending_verification: discoverable as reference-only (can_authorize_action=false)
	// - outdated / archived: hidden from default agent retrieval unless include_inactive=true
	StatusActive              = "active"
	StatusPendingVerification = "pending_verification"
	StatusOutdated            = "outdated"
	StatusArchived            = "archived"

	// DefaultAgentRelevanceFloor drops weak tail hits scoring below 50% of the top BM25 hit.
	DefaultAgentRelevanceFloor = 0.50

	maxTurnRunes        = 5000
	maxTurnsPerConv     = 80
	maxCardTitleRunes   = 160
	maxCardContentRunes = 8000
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

// MemoryCard stores a distilled, high-signal long-term memory item (rule, decision, preference, bugfix, checkpoint),
// mirrored as human-readable Markdown with YAML frontmatter in <homeDir>/memory-vault/.
type MemoryCard struct {
	ID            string   `json:"id"`
	Scope         string   `json:"scope"` // workspace | global
	Workspace     string   `json:"workspace,omitempty"`
	Category      string   `json:"category"` // rule | decision | preference | bugfix | checkpoint
	Status        string   `json:"status,omitempty"`
	Title         string   `json:"title"`
	Content       string   `json:"content"`
	Tags          []string `json:"tags,omitempty"`
	SourceConvID  string   `json:"source_conv_id,omitempty"`
	CreatedBy     string   `json:"created_by,omitempty"` // user | claude | codex | agy | mcore-llm
	Pinned        bool     `json:"pinned,omitempty"`
	MCPVisible    bool     `json:"mcp_visible"`
	Revision      int      `json:"revision,omitempty"`
	ContentSHA256 string   `json:"content_sha256,omitempty"`
	VaultPath     string   `json:"vault_path,omitempty"`
	UpdatedAt     int64    `json:"updated_at"`
}

// SearchOptions configures hybrid keyword/BM25 retrieval across memory cards and archived conversations.
type SearchOptions struct {
	Query               string   `json:"query"`
	Scope               string   `json:"scope,omitempty"`                 // all | workspace | global
	Workspace           string   `json:"workspace,omitempty"`             // active or trusted session root
	Sources             []string `json:"sources,omitempty"`               // optional filter: card, claude, codex, agy, web-*, etc.
	IncludeRaw          *bool    `json:"include_raw,omitempty"`           // default true
	IncludeInactive     bool     `json:"include_inactive,omitempty"`      // default false: hide outdated/archived cards
	ExcludePreferences  bool     `json:"exclude_preferences,omitempty"`   // exclude category=preference to reduce task query noise
	CrossProject        bool     `json:"cross_project,omitempty"`         // include other-project cards as analogy_only=true
	RelevanceFloorRatio float64  `json:"relevance_floor_ratio,omitempty"` // e.g. 0.5 drops weak hits < 50% of topScore
	Limit               int      `json:"limit,omitempty"`                 // default 12, max 50
	ForMCP              bool     `json:"-"`                               // true enforces strict mcp_visible + SessionRoot workspace boundary
}

// SearchHit is one ranked search result returned to UI or MCP clients.
type SearchHit struct {
	Kind               string   `json:"kind"` // card | conversation
	ID                 string   `json:"id"`
	Source             string   `json:"source"`
	Category           string   `json:"category,omitempty"`
	Status             string   `json:"status,omitempty"`
	Scope              string   `json:"scope,omitempty"`
	Title              string   `json:"title"`
	Snippet            string   `json:"snippet"`
	Workspace          string   `json:"workspace,omitempty"`
	SourceURL          string   `json:"source_url,omitempty"`
	VaultPath          string   `json:"vault_path,omitempty"`
	ContentSHA256      string   `json:"content_sha256,omitempty"`
	Tags               []string `json:"tags,omitempty"`
	Pinned             bool     `json:"pinned,omitempty"`
	MCPVisible         bool     `json:"mcp_visible"`
	CanAuthorizeAction bool     `json:"can_authorize_action"`
	AnalogyOnly        bool     `json:"analogy_only,omitempty"`
	Score              float64  `json:"score"`
	UpdatedAt          int64    `json:"updated_at"`
}

// SimilarCardMatch identifies an existing card similar to a pending write (prewrite reconciliation).
type SimilarCardMatch struct {
	ID            string  `json:"id"`
	Title         string  `json:"title"`
	Category      string  `json:"category"`
	Status        string  `json:"status"`
	Scope         string  `json:"scope"`
	ContentSHA256 string  `json:"content_sha256"`
	Similarity    float64 `json:"similarity"`
	Snippet       string  `json:"snippet"`
}

// SaveCardOptions controls CAS optimistic locking, prewrite deduplication, and MCP authorization on card saves.
type SaveCardOptions struct {
	ExpectedSHA256   string // When non-empty on an update (and mandatory for MCP updates), rejects writes if current ContentSHA256 differs.
	CheckDuplicates  bool   // Run prewrite reconciliation and populate SimilarCards on new card creation.
	CrossProcess     bool   // Reload cards.json under interprocess lock before mutating.
	ForMCP           bool   // Enforce MCP ownership, visibility, scope immutability, and mandatory CAS on updates.
	CallerWorkspace  string // Trusted SessionRoot for MCP boundary verification.
	AllowGlobalWrite bool   // True only for HOP==0 callers allowed to mutate ScopeGlobal cards.
	PreserveStatus   bool   // When true on an update and input Status is empty, keep existing card Status.
	PreserveTags     bool   // When true on an update and input Tags is nil, keep existing card Tags.
	PreserveCategory bool   // When true on an update and input Category is empty, keep existing card Category.
	PreservePinned   bool   // When true on an update, keep existing card Pinned state.
}

// SaveCardOutcome returns the saved card plus any prewrite reconciliation hints.
type SaveCardOutcome struct {
	Card         MemoryCard         `json:"card"`
	Created      bool               `json:"created"`
	SimilarCards []SimilarCardMatch `json:"similar_cards,omitempty"`
}

// CardConflictError is returned when an optimistic CAS write sees a stale expected_sha256.
type CardConflictError struct {
	ID              string
	ExpectedSHA256  string
	CurrentSHA256   string
	CurrentRevision int
}

func (e CardConflictError) Error() string {
	return fmt.Sprintf("记忆卡片 %s 已被其他会话修改（期望 sha256=%s，当前 sha256=%s，revision=%d）；请先重新读取最新内容再提交",
		e.ID, e.ExpectedSHA256, e.CurrentSHA256, e.CurrentRevision)
}

// OutlineSection describes one Markdown heading section inside a MemoryCard for progressive reading.
type OutlineSection struct {
	SectionID string `json:"section_id"`
	Level     int    `json:"level"`
	Title     string `json:"title"`
	LineStart int    `json:"line_start"`
	LineEnd   int    `json:"line_end"`
	CharCount int    `json:"char_count"`
}

// CardReadResult is returned by progressive outline/section/full memory reads (memory_get).
type CardReadResult struct {
	ID                 string           `json:"id"`
	Title              string           `json:"title"`
	Category           string           `json:"category"`
	Status             string           `json:"status"`
	Scope              string           `json:"scope"`
	Workspace          string           `json:"workspace,omitempty"`
	Tags               []string         `json:"tags,omitempty"`
	Pinned             bool             `json:"pinned,omitempty"`
	Revision           int              `json:"revision"`
	ContentSHA256      string           `json:"content_sha256"`
	VaultPath          string           `json:"vault_path,omitempty"`
	CanAuthorizeAction bool             `json:"can_authorize_action"`
	AnalogyOnly        bool             `json:"analogy_only,omitempty"`
	View               string           `json:"view"` // outline | section | full
	Sections           []OutlineSection `json:"sections,omitempty"`
	SectionID          string           `json:"section_id,omitempty"`
	SectionTitle       string           `json:"section_title,omitempty"`
	Content            string           `json:"content,omitempty"`
	Offset             int              `json:"offset,omitempty"`
	NextOffset         int              `json:"next_offset,omitempty"`
	TotalChars         int              `json:"total_chars"`
	Truncated          bool             `json:"truncated,omitempty"`
}

// VaultSyncStats summarizes a Markdown vault reload pass.
type VaultSyncStats struct {
	VaultDir   string `json:"vault_dir"`
	TotalFiles int    `json:"total_files"`
	Imported   int    `json:"imported"`
	Updated    int    `json:"updated"`
	Skipped    int    `json:"skipped"`
}

// MemoryHooksStatus reports whether shared MCore memory workflow rules are installed for Claude, Codex, and AGY.
type MemoryHooksStatus struct {
	Claude     bool   `json:"claude"`
	Codex      bool   `json:"codex"`
	Agy        bool   `json:"agy"`
	ClaudePath string `json:"claude_path"`
	CodexPath  string `json:"codex_path"`
	AgyPath    string `json:"agy_path"`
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

// NormalizeCardStatus validates and normalizes a card lifecycle status (defaults to active).
func NormalizeCardStatus(raw string) string {
	switch raw {
	case StatusActive, StatusPendingVerification, StatusOutdated, StatusArchived:
		return raw
	default:
		return StatusActive
	}
}

// StatusDisplayName returns a concise Chinese label for a memory card lifecycle status.
func StatusDisplayName(status string) string {
	switch NormalizeCardStatus(status) {
	case StatusPendingVerification:
		return "待验证"
	case StatusOutdated:
		return "已过时"
	case StatusArchived:
		return "已归档"
	default:
		return "生效中"
	}
}

// IsInactiveStatus reports whether a card is hidden from default agent search.
func IsInactiveStatus(status string) bool {
	s := NormalizeCardStatus(status)
	return s == StatusOutdated || s == StatusArchived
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
