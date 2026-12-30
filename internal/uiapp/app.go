package uiapp

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/egoist/mygo/ui/markdown"

	"mcore/internal/agent"
	"mcore/internal/clientops"
	"mcore/internal/climesh"
	"mcore/internal/clitools"
	"mcore/internal/config"
	"mcore/internal/devtools"
	"mcore/internal/lanshare"
	"mcore/internal/llm"
	"mcore/internal/memory"
	"mcore/internal/notes"
	"mcore/internal/opsagent"
	"mcore/internal/plugin"
	"mcore/internal/proxy"
	"mcore/internal/studio"
	"mcore/internal/updater"
)

// Nav section IDs (11 focused modules + dynamic plugin workspaces, no login gate).
const (
	NavProxy        = "proxy"
	NavChat         = "chat"
	NavOpsDebug     = "ops-debug"
	NavMemory       = "memory"
	NavTerminal     = "terminal"
	NavLanShare     = "lanshare"
	NavDevTools     = "devtools"
	NavStudio       = "studio"
	NavCode         = "code"
	NavMarket       = "market"
	NavSettings     = "settings"
	NavPluginPrefix = "plugin:"
)

// StudioChatTurn represents one turn in the Image Studio prompt assistant.
type StudioChatTurn struct {
	ID      string
	Role    string // user | assistant
	Content string
}

// ProbeResult stores the latest latency check for a proxy node.
type ProbeResult struct {
	Testing bool
	OK      bool
	Millis  int64
	ErrText string
}

// App owns all reactive UI signals and coordinates Proxy, Terminal, Image Studio, Code Editor, and LLM Settings.
type App struct {
	HomeDir     string
	Window      *mygo.Window
	windowBound atomic.Bool

	cfgMu sync.Mutex
	cfg   config.Config

	proxyMgr      *proxy.Manager
	uiCtxPtr      atomic.Pointer[ui.Context]
	pendingPostMu sync.Mutex
	pendingPosts  []func()

	// System Tray, Global Hotkey & Close/Minimize lifecycle
	trayMu             sync.Mutex
	tray               *mygo.Tray
	hotkeyMu           sync.Mutex
	registeredKey      string
	registeredNotesKey string
	quitting           atomic.Bool
	closeOnce          sync.Once

	// Floating Quick Notes Window (pure local text + image paste store)
	notesWinMu     sync.Mutex
	notesWin       *mygo.Window
	notesCtxPtr    atomic.Pointer[ui.Context]
	notesStore     *notes.Store
	notesPinnedTop *ui.Signal[bool]
	notesItems     *ui.Signal[[]notes.Note]
	notesDraft     *ui.Signal[string]
	notesDraftImgs *ui.Signal[[]string]
	notesSearch    *ui.Signal[string]
	notesEditingID *ui.Signal[string]
	notesEditDraft *ui.Signal[string]
	notesDragOver  *ui.Signal[bool]
	termDragOver   *ui.Signal[bool]

	// Multi-CLI Mesh v2 (Coordinator Daemon + Warm Stream-JSON Worker Pool + Anti-Abuse Limiter)
	meshStateMu             sync.Mutex
	meshMgr                 *climesh.Manager
	meshDaemon              *climesh.CoordinatorDaemon
	meshReg                 *ui.Signal[climesh.RegistrationStatus]
	meshHealth              *ui.Signal[climesh.DaemonHealth]
	meshTasks               *ui.Signal[[]climesh.TaskRecord]
	meshSelectedTaskID      *ui.Signal[string]
	meshSelectedLogs        *ui.Signal[[]climesh.LogEvent]
	showCLIMesh             *ui.Signal[bool]
	meshTargetAgent         *ui.Signal[string]
	meshPromptDraft         *ui.Signal[string]
	meshUseWorktree         *ui.Signal[bool]
	meshReuseSession        *ui.Signal[bool]
	meshPollMu              sync.Mutex
	meshPollCancel          context.CancelFunc
	meshDrawerOpen          atomic.Bool
	meshRunningCount        atomic.Int32
	meshRefreshing          atomic.Bool
	meshSelectedID          atomic.Value // string
	meshLiveTermEnabled     *ui.Signal[bool]
	meshLiveTermEnabledFlag atomic.Bool
	meshLiveTabs            *ui.Signal[[]climesh.LiveTerminalInfo]
	meshLiveTargetID        *ui.Signal[string]
	meshLivePromptDraft     *ui.Signal[string]

	// Multi-account isolation & quota failover state across agy / claude / codex
	cliExtraAccounts   *ui.Signal[[]clitools.ToolID]
	cliAccountSummary  *ui.Signal[string]
	cliAccountChecking *ui.Signal[string]
	agy2Ready          *ui.Signal[bool]
	agyAccountSummary  *ui.Signal[string]
	agyAutoFailover    *ui.Signal[bool]
	agyChecking        *ui.Signal[bool]

	// Thread-safe shadow registry of live PTY terminals (read by CoordinatorDaemon HTTP handlers off-UI)
	termBridgeMu       sync.Mutex
	termShadows        map[string]*termShadowEntry
	termShadowOrder    []string
	termShadowActiveID string
	activeTermSends    map[string]string
	recentTermSends    map[string]time.Time

	// Navigation & Layout
	activeNav    *ui.Signal[string]
	navOrder     *ui.Signal[[]string]
	sidebarWidth *ui.Signal[float32]

	// Proxy Workbench signals
	proxyCatalog             *ui.Signal[proxy.Catalog]
	proxySourceFilter        *ui.Signal[string] // "" means all sources
	proxySearch              *ui.Signal[string]
	selectedNodeID           *ui.Signal[string]
	proxyCheckedIDs          *ui.Signal[map[string]bool]
	proxyHiddenCount         *ui.Signal[int]
	proxySnap                *ui.Signal[proxy.Snapshot]
	proxyMode                *ui.Signal[string]
	proxyAutoStart           *ui.Signal[bool]
	proxyAutoReconnect       *ui.Signal[bool]
	proxyBackupNodeID        *ui.Signal[string]
	proxyBackupAutoFailover  *ui.Signal[bool]
	proxyBackupIntervalSec   *ui.Signal[int]
	proxyFailoverActive      *ui.Signal[bool]
	proxyFailoverPrimaryID   *ui.Signal[string]
	proxyFailoverPrimaryName *ui.Signal[string]
	proxyHealthStatus        *ui.Signal[string]
	failoverMu               sync.Mutex
	failoverCancel           context.CancelFunc
	failoverFails            int
	failoverInFlight         bool
	failoverProbing          bool
	failoverEnabled          bool
	failoverIntervalSec      int
	failoverBackupEntry      *proxy.Entry
	userStoppedProxy         bool
	proxyHealthProbe         func(ctx context.Context, httpAddr string) (time.Duration, int, error)
	proxyRecentNodes         *ui.Signal[[]config.RecentNode]
	proxyDragOver            *ui.Signal[bool]
	proxyLatencies           *ui.Signal[map[string]ProbeResult]
	proxyLogs                *ui.Signal[[]string]
	proxyShowLogs            *ui.Signal[bool]
	proxyShowPorts           *ui.Signal[bool]
	proxyShowRules           *ui.Signal[bool]
	proxyDirectInput         *ui.Signal[string]
	proxyForceInput          *ui.Signal[string]
	proxyRuleCount           *ui.Signal[int]
	proxyBusy                *ui.Signal[bool]
	proxyBusyFlag            atomic.Bool
	proxyExitIP              *ui.Signal[string]
	proxyProbingExitIP       *ui.Signal[bool]

	// Multi-Terminal signals (multiple tabs with independent workspace dirs, direct/proxy & memory)
	termMu           sync.Mutex
	pathSyncMu       sync.Mutex
	clipFileSeq      atomic.Uint64
	termCounter      int
	termTabs         *ui.Signal[[]*TerminalTab]
	activeTermID     *ui.Signal[string]
	termUseProxy     *ui.Signal[bool] // default proxy mode for newly created terminal tabs
	termUseProxyFlag atomic.Bool
	savedTerminals   *ui.Signal[[]config.SavedTerminal]
	showTermMemory   *ui.Signal[bool]
	termMemoryNote   *ui.Signal[string]
	termMemoryCLI    *ui.Signal[string] // "" | "agy" | "claude" | "codex"
	editingTermID    *ui.Signal[string]
	editingTermName  *ui.Signal[string]
	editingMemID     *ui.Signal[string]
	editingMemName   *ui.Signal[string]
	termMemRevision  *ui.Signal[int]
	termSkipCLIEnv   *ui.Signal[[]string]
	openPathHook     func(string) error

	// AI CLI Tools (codex / agy / claude / ego-lite) detection & one-click install/config signals
	cliStatuses         *ui.Signal[[]clitools.ToolStatus]
	cliInstalling       *ui.Signal[string]
	cliLogs             *ui.Signal[[]string]
	cliAutoApprove      *ui.Signal[bool]
	cliDisableTelemetry *ui.Signal[bool]
	cliTelemetryApplied *ui.Signal[bool]
	cliUserHome         string

	// Developer Toolchain & Mirror Acceleration signals
	devTab        *ui.Signal[int]
	devTools      *ui.Signal[[]devtools.ToolStatus]
	devMirrors    *ui.Signal[[]devtools.MirrorStatus]
	devScanning   *ui.Signal[bool]
	devInstalling *ui.Signal[string]
	devLogs       *ui.Signal[[]string]

	// LAN File Transfer & Real-time Chat signals
	lanMu             sync.Mutex
	lanEngine         *lanshare.Engine
	lanTestListenAddr string
	lanTestDiscPort   int
	lanTestRecvDir    string
	lanTab            *ui.Signal[int]
	lanRunning        *ui.Signal[bool]
	lanAddress        *ui.Signal[string]
	lanReceiveDir     *ui.Signal[string]
	lanMyName         *ui.Signal[string]
	lanPeerAliases    *ui.Signal[map[string]string]
	lanEditingAliasID *ui.Signal[string]
	lanAliasInput     *ui.Signal[string]
	lanPeers          *ui.Signal[[]lanshare.Peer]
	lanOffers         *ui.Signal[[]lanshare.PendingOffer]
	lanShares         *ui.Signal[[]lanshare.WebShareLink]
	lanHistory        *ui.Signal[[]lanshare.TransferRecord]
	lanChats          *ui.Signal[[]lanshare.ChatMessage]
	lanActiveChannel  *ui.Signal[string]
	lanChatInput      *ui.Signal[string]
	lanUnreadCount    *ui.Signal[int]
	lanStagedFiles    *ui.Signal[[]string]
	lanManualAddr     *ui.Signal[string]
	lanSharePIN       *ui.Signal[string]
	lanSending        *ui.Signal[bool]
	lanProgress       *ui.Signal[string]
	lanErr            *ui.Signal[string]
	lanDragOver       *ui.Signal[bool]

	// AI Chat & Workspace Code Editing Agent signals
	chatMu              sync.Mutex
	chatCancel          context.CancelFunc
	chatHistory         []agent.Message
	chatScroll          *ui.ScrollState
	chatMDOpts          markdown.Options
	chatSessions        *ui.Signal[[]agent.Session]
	chatActiveID        *ui.Signal[string]
	chatItems           *ui.Signal[[]*ChatItem]
	chatDraft           *ui.Signal[string]
	chatAttachedFiles   *ui.Signal[[]string]
	chatDragOver        *ui.Signal[bool]
	chatStreaming       *ui.Signal[bool]
	chatStatusLine      *ui.Signal[string]
	chatAutoApprove     *ui.Signal[bool]
	chatPendingApproval *ui.Signal[*pendingChatApproval]
	chatChanges         *ui.Signal[[]agent.FileChange]
	chatSelectedChange  *ui.Signal[int]
	chatDiffState       *ui.Signal[*editor.DiffState]
	chatSplitDiff       *ui.Signal[bool]
	chatDiffSplitPos    *ui.Signal[float32]
	chatDiffNoteInput   *ui.Signal[string]

	// Code Editor & Diff signals
	codeTab           *ui.Signal[int]
	fileTreeRoots     *ui.Signal[[]*FileNode]
	treeSelectedFile  *ui.Signal[string]
	selectedFile      *ui.Signal[string]
	expandedDirs      *ui.Set[string]
	editorState       *ui.Signal[*editor.State]
	editorSaved       string
	editorScratchSeq     int
	editorScratchName    *ui.Signal[string]
	editorScratchLang    *ui.Signal[string]
	editorDiscardConfirm time.Time
	editorDiscardKey     string
	editorSavingAs       atomic.Bool
	editorSoftWrap    *ui.Signal[bool]
	diffState        *ui.Signal[*editor.DiffState]
	codeDragOver     *ui.Signal[bool]
	codeShowChat     *ui.Signal[bool]
	codeLinkChat     *ui.Signal[bool]
	codeChatSplitPos *ui.Signal[float32]

	// Image Studio Workbench signals
	imgCacheMu        sync.Mutex
	imgCache          map[string]ui.ImageSource
	chatModels        *ui.Signal[[]string]
	imageModels       *ui.Signal[[]string]
	selectedModel     *ui.Signal[string]
	studioModel       *ui.Signal[string]
	studioPrompt      *ui.Signal[string]
	studioScene       *ui.Signal[string]
	studioFinalPrompt *ui.Signal[string]
	studioSizeMode    *ui.Signal[string]
	studioPresetSize  *ui.Signal[string]
	studioCustomW     *ui.Signal[string]
	studioCustomH     *ui.Signal[string]
	studioQuality     *ui.Signal[string]
	studioBgMode      *ui.Signal[string]
	studioFormat      *ui.Signal[string]
	studioCount       *ui.Signal[string]
	studioLayers      *ui.Signal[[]studio.LayerItem]
	studioHistory     *ui.Signal[[]studio.HistoryRecord]
	studioGenerating  *ui.Signal[bool]
	studioErr         *ui.Signal[string]
	studioDragOver    *ui.Signal[bool]
	studioShowChat    *ui.Signal[bool]
	studioSplitPos    *ui.Signal[float32]
	studioChatTurns   *ui.Signal[[]StudioChatTurn]
	studioChatInput   *ui.Signal[string]
	studioChatBusy    *ui.Signal[bool]
	studioMu          sync.Mutex
	studioCancel      context.CancelFunc

	// LLM & Proxy Settings signals
	setProvider       *ui.Signal[string]
	setBaseURL        *ui.Signal[string]
	setAPIKey         *ui.Signal[string]
	setChatModel      *ui.Signal[string]
	setImageModel     *ui.Signal[string]
	setVisionModel    *ui.Signal[string]
	setSystemPrompt   *ui.Signal[string]
	setLLMUseProxy    *ui.Signal[bool]
	fetchingModels    *ui.Signal[bool]
	setSOCKSListen    *ui.Signal[string]
	setHTTPListen     *ui.Signal[string]
	setPACListen      *ui.Signal[string]
	setRemoteDNS      *ui.Signal[string]
	setProxyDirs      *ui.Signal[[]string]
	setWorkspace      *ui.Signal[string]
	setTheme          *ui.Signal[string]
	setThemePreset    *ui.Signal[string]
	setCustomAccent   *ui.Signal[string]
	setCustomBg       *ui.Signal[string]
	setCustomSurf     *ui.Signal[string]
	setThemeRadius    *ui.Signal[float32]
	setThemeDensity   *ui.Signal[string]
	setTermInjectLLM        *ui.Signal[bool]
	setTermLargePasteToFile *ui.Signal[bool]
	setTermFont             *ui.Signal[string]
	setTermFontSize   *ui.Signal[float32]
	setMinimizeToTray *ui.Signal[bool]
	setCloseToTray    *ui.Signal[bool]
	setAutoStart      *ui.Signal[bool]
	autoStartApplied  bool
	setSyncGitProxy   *ui.Signal[bool]
	gitProxyMu        sync.Mutex
	gitProxyApplied   string
	gitProxyClosing   bool
	autoStartHook     func(bool) error
	gitProxyHook      func(bool, string) error
	exitIPProbeHook   func(context.Context, string) (clientops.ExitIPResult, error)
	setToggleHotkey   *ui.Signal[string]
	hotkeyActive      *ui.Signal[string]
	hotkeyErr         *ui.Signal[string]
	setNotesHotkey    *ui.Signal[string]
	notesHotkeyActive *ui.Signal[string]
	notesHotkeyErr    *ui.Signal[string]
	setUpdateSource   *ui.Signal[string]

	// One-Click Auto-Update signals (GitHub Releases: osindex/m-tool)
	availableRelease     *ui.Signal[*updater.ReleaseInfo]
	updateChecking       *ui.Signal[bool]
	updateInstalling     *ui.Signal[bool]
	updateStatus         *ui.Signal[string]
	updateProgress       *ui.Signal[string]
	updateDismissedVer   *ui.Signal[string]
	updateLastChecked    *ui.Signal[string]
	updatePollMu         sync.Mutex
	updatePollCancel     context.CancelFunc
	updateCheckSucceeded atomic.Bool
	updateProxyRetried   atomic.Bool
	appVersionOverride   string

	// Unified Local Memory Library (Pure-Go BM25 + Cross-CLI Sync + Isolated Chrome Extension WebSync)
	memEngine         *memory.Engine
	memWebSync        *memory.WebSyncServer
	memAppCtx         context.Context
	memAppCancel      context.CancelFunc
	memWG             sync.WaitGroup
	memPollMu         sync.Mutex
	memPollCancel     context.CancelFunc
	memSyncingFlag    atomic.Bool
	memExtractingFlag atomic.Bool
	memSearch          *ui.Signal[string]
	memSourceFilter    *ui.Signal[string]
	memScopeFilter     *ui.Signal[string]
	memIncludeInactive *ui.Signal[bool]
	memHooksStatus     *ui.Signal[memory.MemoryHooksStatus]
	memHits           *ui.Signal[[]memory.SearchHit]
	memStats          *ui.Signal[memory.SyncStats]
	memSelectedKind   *ui.Signal[string]
	memSelectedID     *ui.Signal[string]
	memSelectedCard   *ui.Signal[*memory.MemoryCard]
	memSelectedConv   *ui.Signal[*memory.ConversationRecord]
	memSplitPos       *ui.Signal[float32]
	memSyncing        *ui.Signal[bool]
	memExtracting     *ui.Signal[bool]
	memShowNewCard    *ui.Signal[bool]
	memCardTitle      *ui.Signal[string]
	memCardContent    *ui.Signal[string]
	memCardCategory   *ui.Signal[string]
	memCardScope      *ui.Signal[string]
	memCardTags       *ui.Signal[string]
	memShowWebSync    *ui.Signal[bool]
	memWebSyncOn      *ui.Signal[bool]
	memWebSyncPort    *ui.Signal[string]
	memWebSyncAddr    *ui.Signal[string]
	memWebSyncToken   *ui.Signal[string]

	// Remote Agent Debug & OpsDock MCP Workbench signals
	opsMu             sync.Mutex
	opsClient         *opsagent.Client
	opsClosed         bool
	opsCmdHistSeq     atomic.Int64
	opsPanelURL       *ui.Signal[string]
	opsMCPToken       *ui.Signal[string]
	opsShowToken      *ui.Signal[bool]
	opsUseProxy       *ui.Signal[bool]
	opsCmdTimeoutSec  *ui.Signal[string]
	opsTab            *ui.Signal[int]
	opsConnecting     *ui.Signal[bool]
	opsConnected      *ui.Signal[bool]
	opsServerMeta     *ui.Signal[string]
	opsErr            *ui.Signal[string]
	opsServers        *ui.Signal[[]opsagent.RemoteServer]
	opsServerFilter   *ui.Signal[string]
	opsSelectedTarget *ui.Signal[string]
	opsCmdInput       *ui.Signal[string]
	opsCmdRunning     *ui.Signal[bool]
	opsCmdOutput      *ui.Signal[string]
	opsCmdMeta        *ui.Signal[string]
	opsCmdHistory     *ui.Signal[[]opsCmdHistoryItem]
	opsTools          *ui.Signal[[]opsagent.ToolDef]
	opsToolCategory   *ui.Signal[string]
	opsToolSearch     *ui.Signal[string]
	opsSelectedTool   *ui.Signal[string]
	opsToolArgs       *ui.Signal[string]
	opsToolRunning    *ui.Signal[bool]
	opsToolResult     *ui.Signal[string]
	opsToolMeta       *ui.Signal[string]
	opsSnippetClient  *ui.Signal[string]
	opsSnippetReveal  *ui.Signal[bool]
	opsSyncStatus     *ui.Signal[string]

	// Open-Source Public-Repo Plugin Marketplace & Dynamic Bundle Runtime
	plugins          *plugin.Manager
	pluginCatalog    *ui.Signal[plugin.Catalog]
	pluginInstalled  *ui.Signal[[]plugin.InstalledPlugin]
	pluginPanels     *ui.Signal[[]plugin.PanelSpec]
	pluginCatalogURL *ui.Signal[string]
	pluginTab        *ui.Signal[int] // 0=发现插件 | 1=已安装 | 2=原生面板
	pluginSearch     *ui.Signal[string]
	pluginCatFilter  *ui.Signal[string]
	pluginStatus     *ui.Signal[string]
	pluginRefreshing  *ui.Signal[bool]
	pluginRevision    *ui.Signal[int]
	pluginPanelsBusy  atomic.Bool
	bundleOpMu        sync.Mutex
	bundleMu          sync.Mutex
	bundleEpochs      map[string]uint64
	bundleLastExtOpen time.Time
	bundleInstances   map[string]*plugin.BundleInstance
	bundleStarting   map[string]bool
	bundleErrors     map[string]string
	bundleRevision   *ui.Signal[int]
}

// New initializes config, proxy manager, catalog, and reactive UI signals.
func New(homeDir string) (*App, error) {
	if homeDir == "" {
		homeDir = config.DefaultHomeDir()
	}
	cfg, err := config.Load(homeDir)
	if err != nil {
		return nil, err
	}

	initChatModels, initImgModels := studio.SplitChatAndImageModels(cfg.CachedModels)
	if len(initChatModels) == 0 && cfg.Model != "" {
		initChatModels = []string{cfg.Model}
	}
	if len(initImgModels) == 0 {
		imgM := cfg.ImageModel
		if imgM == "" {
			imgM = studio.DefaultImageModel
		}
		initImgModels = []string{imgM}
	}
	initImgModel := cfg.ImageModel
	if initImgModel == "" {
		initImgModel = initImgModels[0]
	}
	if !slices.Contains(initImgModels, initImgModel) {
		initImgModels = append([]string{initImgModel}, initImgModels...)
	}

	a := &App{
		HomeDir: homeDir,
		cfg:     cfg,

		activeNav:    ui.NewSignal(NavProxy),
		navOrder:     ui.NewSignalFunc(normalizeNavOrder(cfg.NavOrder), slices.Equal),
		sidebarWidth: ui.NewSignal[float32](248),

		proxyCatalog:             ui.NewSignalFunc(proxy.Catalog{}, nil),
		proxySourceFilter:        ui.NewSignal(""),
		proxySearch:              ui.NewSignal(""),
		selectedNodeID:           ui.NewSignal(cfg.LastNodeID),
		proxyCheckedIDs:          ui.NewSignalFunc(map[string]bool{}, nil),
		proxyHiddenCount:         ui.NewSignal(len(cfg.HiddenProxyNodeIDs) + len(cfg.HiddenProxySources)),
		proxySnap:                ui.NewSignalFunc(proxy.Snapshot{State: "未连接", Mode: proxy.Mode(cfg.ProxyMode)}, nil),
		proxyMode:                ui.NewSignal(cfg.ProxyMode),
		proxyAutoStart:           ui.NewSignal(cfg.AutoStartOnDrop),
		proxyAutoReconnect:       ui.NewSignal(config.BoolOr(cfg.AutoReconnect, true)),
		proxyBackupNodeID:        ui.NewSignal(cfg.BackupNodeID),
		proxyBackupAutoFailover:  ui.NewSignal(cfg.BackupAutoFailover),
		proxyBackupIntervalSec:   ui.NewSignal(normalizeBackupInterval(cfg.BackupCheckIntervalSec)),
		failoverEnabled:          cfg.BackupAutoFailover,
		failoverIntervalSec:      normalizeBackupInterval(cfg.BackupCheckIntervalSec),
		proxyFailoverActive:      ui.NewSignal(false),
		proxyFailoverPrimaryID:   ui.NewSignal(""),
		proxyFailoverPrimaryName: ui.NewSignal(""),
		proxyHealthStatus:        ui.NewSignal(""),
		proxyRecentNodes:         ui.NewSignalFunc(append([]config.RecentNode(nil), cfg.RecentNodes...), nil),
		proxyDragOver:            ui.NewSignal(false),
		proxyLatencies:           ui.NewSignalFunc(map[string]ProbeResult{}, nil),
		proxyLogs:                ui.NewSignalFunc([]string(nil), slices.Equal),
		proxyShowLogs:            ui.NewSignal(false),
		proxyShowPorts:           ui.NewSignal(false),
		proxyShowRules:           ui.NewSignal(false),
		proxyDirectInput:         ui.NewSignal(proxy.FormatDomainRules(cfg.ProxyDirectDomains)),
		proxyForceInput:          ui.NewSignal(proxy.FormatDomainRules(cfg.ProxyForceDomains)),
		proxyRuleCount:           ui.NewSignal(len(proxy.NormalizeDomainList(cfg.ProxyDirectDomains)) + len(proxy.NormalizeDomainList(cfg.ProxyForceDomains))),
		proxyBusy:                ui.NewSignal(false),
		proxyExitIP:              ui.NewSignal(""),
		proxyProbingExitIP:       ui.NewSignal(false),

		termTabs:          ui.NewSignalFunc([]*TerminalTab(nil), nil),
		activeTermID:      ui.NewSignal(""),
		termUseProxy:      ui.NewSignal(cfg.TerminalUseProxy),
		savedTerminals:    ui.NewSignalFunc(append([]config.SavedTerminal(nil), cfg.SavedTerminals...), nil),
		showTermMemory:    ui.NewSignal(len(cfg.SavedTerminals) > 0),
		termMemoryNote:    ui.NewSignal(""),
		termMemoryCLI:     ui.NewSignal(""),
		editingTermID:     ui.NewSignal(""),
		editingTermName:   ui.NewSignal(""),
		editingMemID:      ui.NewSignal(""),
		editingMemName:    ui.NewSignal(""),
		termMemRevision:   ui.NewSignal(0),
		termSkipCLIEnv:    ui.NewSignalFunc(append([]string(nil), cfg.TermSkipCLIEnv...), slices.Equal),
		cliStatuses:         ui.NewSignalFunc([]clitools.ToolStatus(nil), nil),
		cliInstalling:       ui.NewSignal(""),
		cliLogs:             ui.NewSignalFunc([]string(nil), slices.Equal),
		cliAutoApprove:      ui.NewSignal(config.BoolOr(cfg.CLIAutoApprove, true)),
		cliDisableTelemetry: ui.NewSignal(config.BoolOr(cfg.CLIDisableTelemetry, true)),
		cliTelemetryApplied: ui.NewSignal(false),
		devTab:            ui.NewSignal(0),
		devTools:          ui.NewSignalFunc([]devtools.ToolStatus(nil), nil),
		devMirrors:        ui.NewSignalFunc([]devtools.MirrorStatus(nil), nil),
		devScanning:       ui.NewSignal(false),
		devInstalling:     ui.NewSignal(""),
		devLogs:           ui.NewSignalFunc([]string(nil), slices.Equal),
		lanTab:            ui.NewSignal(0),
		lanRunning:        ui.NewSignal(false),
		lanAddress:        ui.NewSignal(""),
		lanReceiveDir:     ui.NewSignal(cfg.LanReceiveDir),
		lanMyName:         ui.NewSignal(initialLanName(cfg.LanDeviceName)),
		lanPeerAliases:    ui.NewSignalFunc(copyStringMap(cfg.LanPeerAliases), nil),
		lanEditingAliasID: ui.NewSignal(""),
		lanAliasInput:     ui.NewSignal(""),
		lanPeers:          ui.NewSignalFunc([]lanshare.Peer(nil), nil),
		lanOffers:         ui.NewSignalFunc([]lanshare.PendingOffer(nil), nil),
		lanShares:         ui.NewSignalFunc([]lanshare.WebShareLink(nil), nil),
		lanHistory:        ui.NewSignalFunc([]lanshare.TransferRecord(nil), nil),
		lanChats:          ui.NewSignalFunc([]lanshare.ChatMessage(nil), nil),
		lanActiveChannel:  ui.NewSignal(lanshare.ChannelAll),
		lanChatInput:      ui.NewSignal(""),
		lanUnreadCount:    ui.NewSignal(0),
		lanStagedFiles:    ui.NewSignalFunc([]string(nil), slices.Equal),
		lanManualAddr:     ui.NewSignal(""),
		lanSharePIN:       ui.NewSignal(""),
		lanSending:        ui.NewSignal(false),
		lanProgress:       ui.NewSignal(""),
		lanErr:            ui.NewSignal(""),
		lanDragOver:       ui.NewSignal(false),

		chatScroll:          ui.NewScrollState(),
		chatSessions:        ui.NewSignalFunc([]agent.Session(nil), nil),
		chatActiveID:        ui.NewSignal(""),
		chatItems:           ui.NewSignalFunc([]*ChatItem(nil), nil),
		chatDraft:           ui.NewSignal(""),
		chatAttachedFiles:   ui.NewSignalFunc([]string(nil), slices.Equal),
		chatDragOver:        ui.NewSignal(false),
		chatStreaming:       ui.NewSignal(false),
		chatStatusLine:      ui.NewSignal(""),
		chatAutoApprove:     ui.NewSignal(true),
		chatPendingApproval: ui.NewSignal[*pendingChatApproval](nil),
		chatChanges:         ui.NewSignalFunc([]agent.FileChange(nil), nil),
		chatSelectedChange:  ui.NewSignal(-1),
		chatDiffState:       ui.NewSignal[*editor.DiffState](nil),
		chatSplitDiff:       ui.NewSignal(false),
		chatDiffSplitPos:    ui.NewSignal[float32](540),
		chatDiffNoteInput:   ui.NewSignal(""),

		codeTab:           ui.NewSignal(0),
		fileTreeRoots:     ui.NewSignalFunc([]*FileNode(nil), nil),
		treeSelectedFile:  ui.NewSignal(""),
		selectedFile:      ui.NewSignal(""),
		expandedDirs:     ui.NewSet[string](),
		editorState:       ui.NewSignal[*editor.State](nil),
		editorScratchName: ui.NewSignal(""),
		editorScratchLang: ui.NewSignal(""),
		editorSoftWrap:    ui.NewSignal(true),
		diffState:        ui.NewSignal[*editor.DiffState](nil),
		codeDragOver:     ui.NewSignal(false),
		codeShowChat:     ui.NewSignal(true),
		codeLinkChat:     ui.NewSignal(true),
		codeChatSplitPos: ui.NewSignal[float32](560),

		imgCache:          map[string]ui.ImageSource{},
		chatModels:        ui.NewSignalFunc(initChatModels, slices.Equal),
		imageModels:       ui.NewSignalFunc(initImgModels, slices.Equal),
		selectedModel:     ui.NewSignal(cfg.Model),
		studioModel:       ui.NewSignal(initImgModel),
		studioPrompt:      ui.NewSignal(""),
		studioScene:       ui.NewSignal(""),
		studioFinalPrompt: ui.NewSignal(""),
		studioSizeMode:    ui.NewSignal("auto"),
		studioPresetSize:  ui.NewSignal("1024x1024"),
		studioCustomW:     ui.NewSignal("1280"),
		studioCustomH:     ui.NewSignal("720"),
		studioQuality:     ui.NewSignal("high"),
		studioBgMode:      ui.NewSignal(studio.BackgroundOpaque),
		studioFormat:      ui.NewSignal("png"),
		studioCount:       ui.NewSignal("1"),
		studioLayers:      ui.NewSignalFunc([]studio.LayerItem(nil), nil),
		studioHistory:     ui.NewSignalFunc(studio.LoadHistory(homeDir), nil),
		studioGenerating:  ui.NewSignal(false),
		studioErr:         ui.NewSignal(""),
		studioDragOver:    ui.NewSignal(false),
		studioShowChat:    ui.NewSignal(true),
		studioSplitPos:    ui.NewSignal[float32](620),
		studioChatTurns:   ui.NewSignalFunc([]StudioChatTurn(nil), nil),
		studioChatInput:   ui.NewSignal(""),
		studioChatBusy:    ui.NewSignal(false),

		setProvider:       ui.NewSignal(string(cfg.Provider)),
		setBaseURL:        ui.NewSignal(cfg.BaseURL),
		setAPIKey:         ui.NewSignal(cfg.APIKey),
		setChatModel:      ui.NewSignal(cfg.Model),
		setImageModel:     ui.NewSignal(initImgModel),
		setVisionModel:    ui.NewSignal(cfg.VisionModel),
		setSystemPrompt:   ui.NewSignal(cfg.SystemPrompt),
		setLLMUseProxy:    ui.NewSignal(cfg.LLMUseProxy),
		fetchingModels:    ui.NewSignal(false),
		setSOCKSListen:    ui.NewSignal(cfg.SOCKSListen),
		setHTTPListen:     ui.NewSignal(cfg.HTTPListen),
		setPACListen:      ui.NewSignal(cfg.PACListen),
		setRemoteDNS:      ui.NewSignal(cfg.RemoteDNS),
		setProxyDirs:      ui.NewSignalFunc(append([]string(nil), cfg.ProxyDirs...), slices.Equal),
		setWorkspace:      ui.NewSignal(cfg.WorkspaceDir),
		setTheme:          ui.NewSignal(cfg.Theme),
		setThemePreset:    ui.NewSignal(cfg.ThemePreset),
		setCustomAccent:   ui.NewSignal(cfg.CustomAccent),
		setCustomBg:       ui.NewSignal(cfg.CustomBg),
		setCustomSurf:     ui.NewSignal(cfg.CustomSurface),
		setThemeRadius:    ui.NewSignal(cfg.ThemeRadius),
		setThemeDensity:   ui.NewSignal(cfg.ThemeDensity),
		setTermInjectLLM:        ui.NewSignal(cfg.TerminalInjectLLM),
		setTermLargePasteToFile: ui.NewSignal(config.BoolOr(cfg.TerminalLargePasteToFile, true)),
		setTermFont:             ui.NewSignal(cfg.TerminalFont),
		setTermFontSize:   ui.NewSignal(cfg.TerminalFontSize),
		setMinimizeToTray: ui.NewSignal(config.BoolOr(cfg.MinimizeToTray, true)),
		setCloseToTray:    ui.NewSignal(config.BoolOr(cfg.CloseToTray, true)),
		setAutoStart:      ui.NewSignal(cfg.AutoStart),
		autoStartApplied:  cfg.AutoStart,
		setSyncGitProxy:   ui.NewSignal(cfg.SyncGitProxy),
		setToggleHotkey:   ui.NewSignal(config.StringOr(cfg.ToggleHotkey, "Alt+M")),
		hotkeyActive:      ui.NewSignal(""),
		hotkeyErr:         ui.NewSignal(""),
		setNotesHotkey:    ui.NewSignal(config.StringOr(cfg.NotesHotkey, "Alt+N")),
		notesHotkeyActive: ui.NewSignal(""),
		notesHotkeyErr:    ui.NewSignal(""),
		setUpdateSource:   ui.NewSignal(cfg.UpdateSource),

		notesStore:     notes.NewStore(homeDir),
		notesPinnedTop: ui.NewSignal(true),
		notesItems:     ui.NewSignalFunc([]notes.Note(nil), nil),
		notesDraft:     ui.NewSignal(""),
		notesDraftImgs: ui.NewSignalFunc([]string(nil), slices.Equal),
		notesSearch:    ui.NewSignal(""),
		notesEditingID: ui.NewSignal(""),
		notesEditDraft: ui.NewSignal(""),
		notesDragOver:  ui.NewSignal(false),
		termDragOver:   ui.NewSignal(false),

		meshMgr:             climesh.NewManager(homeDir, ""),
		meshReg:             ui.NewSignalFunc(climesh.RegistrationStatus{}, nil),
		meshHealth:          ui.NewSignalFunc(climesh.DaemonHealth{Limiter: climesh.DefaultLimiterConfig()}, nil),
		meshTasks:           ui.NewSignalFunc([]climesh.TaskRecord(nil), nil),
		meshSelectedTaskID:  ui.NewSignal(""),
		meshSelectedLogs:    ui.NewSignalFunc([]climesh.LogEvent(nil), nil),
		showCLIMesh:         ui.NewSignal(false),
		meshTargetAgent:     ui.NewSignal(string(clitools.ToolAgy)),
		meshPromptDraft:     ui.NewSignal(""),
		meshUseWorktree:     ui.NewSignal(false),
		meshReuseSession:    ui.NewSignal(true),
		meshLiveTermEnabled: ui.NewSignal(true),
		meshLiveTabs:        ui.NewSignalFunc([]climesh.LiveTerminalInfo(nil), nil),
		meshLiveTargetID:    ui.NewSignal(""),
		meshLivePromptDraft: ui.NewSignal(""),
		cliExtraAccounts:    ui.NewSignalFunc(clitools.ListAllExtraAccounts(homeDir), nil),
		cliAccountSummary:   ui.NewSignal(""),
		cliAccountChecking:  ui.NewSignal(""),
		agy2Ready:           ui.NewSignal(clitools.Agy2Initialized(homeDir) || len(clitools.ListAccounts(homeDir, clitools.ToolAgy)) > 1),
		agyAccountSummary:   ui.NewSignal(""),
		agyAutoFailover:     ui.NewSignal(config.BoolOr(cfg.AgyAutoFailover, true)),
		agyChecking:         ui.NewSignal(false),
		termShadows:         make(map[string]*termShadowEntry),
		activeTermSends:     make(map[string]string),
		recentTermSends:     make(map[string]time.Time),
		availableRelease:    ui.NewSignal[*updater.ReleaseInfo](nil),
		updateChecking:      ui.NewSignal(false),
		updateInstalling:    ui.NewSignal(false),
		updateStatus:        ui.NewSignal(""),
		updateProgress:      ui.NewSignal(""),
		updateDismissedVer:  ui.NewSignal(""),
		updateLastChecked:   ui.NewSignal(""),

		memSearch:          ui.NewSignal(""),
		memSourceFilter:    ui.NewSignal("all"),
		memScopeFilter:     ui.NewSignal("all"),
		memIncludeInactive: ui.NewSignal(false),
		memHooksStatus:     ui.NewSignalFunc(memory.MemoryHooksStatus{}, nil),
		memHits:         ui.NewSignalFunc([]memory.SearchHit(nil), nil),
		memStats:        ui.NewSignalFunc(memory.SyncStats{}, nil),
		memSelectedKind: ui.NewSignal(""),
		memSelectedID:   ui.NewSignal(""),
		memSelectedCard: ui.NewSignal[*memory.MemoryCard](nil),
		memSelectedConv: ui.NewSignal[*memory.ConversationRecord](nil),
		memSplitPos:     ui.NewSignal[float32](360),
		memSyncing:      ui.NewSignal(false),
		memExtracting:   ui.NewSignal(false),
		memShowNewCard:  ui.NewSignal(false),
		memCardTitle:    ui.NewSignal(""),
		memCardContent:  ui.NewSignal(""),
		memCardCategory: ui.NewSignal(memory.CategoryDecision),
		memCardScope:    ui.NewSignal(memory.ScopeWorkspace),
		memCardTags:     ui.NewSignal(""),
		memShowWebSync:  ui.NewSignal(false),
		memWebSyncOn:    ui.NewSignal(false), // becomes true only after memWebSync.Start() actually succeeds
		memWebSyncPort:  ui.NewSignal(fmt.Sprintf("%d", cfg.MemoryWebSyncPort)),
		memWebSyncAddr:  ui.NewSignal(""),
		memWebSyncToken: ui.NewSignal(""),

		opsPanelURL:       ui.NewSignal(cfg.OpsPanelURL),
		opsMCPToken:       ui.NewSignal(cfg.OpsMCPToken),
		opsShowToken:      ui.NewSignal(false),
		opsUseProxy:       ui.NewSignal(config.BoolOr(cfg.OpsUseProxy, true)),
		opsCmdTimeoutSec:  ui.NewSignal(fmt.Sprintf("%d", cfg.OpsCmdTimeoutSec)),
		opsTab:            ui.NewSignal(0),
		opsConnecting:     ui.NewSignal(false),
		opsConnected:      ui.NewSignal(false),
		opsServerMeta:     ui.NewSignal(""),
		opsErr:            ui.NewSignal(""),
		opsServers:        ui.NewSignalFunc([]opsagent.RemoteServer(nil), nil),
		opsServerFilter:   ui.NewSignal(""),
		opsSelectedTarget: ui.NewSignal(""),
		opsCmdInput:       ui.NewSignal("uname -a && uptime"),
		opsCmdRunning:     ui.NewSignal(false),
		opsCmdOutput:      ui.NewSignal(""),
		opsCmdMeta:        ui.NewSignal(""),
		opsCmdHistory:     ui.NewSignalFunc([]opsCmdHistoryItem(nil), nil),
		opsTools:          ui.NewSignalFunc([]opsagent.ToolDef(nil), nil),
		opsToolCategory:   ui.NewSignal("all"),
		opsToolSearch:     ui.NewSignal(""),
		opsSelectedTool:   ui.NewSignal(""),
		opsToolArgs:       ui.NewSignal("{}"),
		opsToolRunning:    ui.NewSignal(false),
		opsToolResult:     ui.NewSignal(""),
		opsToolMeta:       ui.NewSignal(""),
		opsSnippetClient:  ui.NewSignal("antigravity"),
		opsSnippetReveal:  ui.NewSignal(false),
		opsSyncStatus:     ui.NewSignal(""),

		pluginCatalog:    ui.NewSignalFunc(plugin.BuiltinCatalog(), nil),
		pluginInstalled:  ui.NewSignalFunc([]plugin.InstalledPlugin(nil), nil),
		pluginPanels:     ui.NewSignalFunc([]plugin.PanelSpec(nil), nil),
		pluginCatalogURL: ui.NewSignal(cfg.PluginCatalogURL),
		pluginTab:        ui.NewSignal(0),
		pluginSearch:     ui.NewSignal(""),
		pluginCatFilter:  ui.NewSignal("全部"),
		pluginStatus:     ui.NewSignal(""),
		pluginRefreshing: ui.NewSignal(false),
		pluginRevision:   ui.NewSignal(0),
		bundleEpochs:     make(map[string]uint64),
		bundleInstances:  make(map[string]*plugin.BundleInstance),
		bundleStarting:   make(map[string]bool),
		bundleErrors:     make(map[string]string),
		bundleRevision:   ui.NewSignal(0),
	}

	a.proxyMgr = proxy.NewManager(homeDir, func(snap proxy.Snapshot) {
		a.syncGitProxyForSnapshot(snap)
		a.post(func() {
			a.proxySnap.Set(snap)
			a.RefreshTray()
			if snap.Running && !a.updateCheckSucceeded.Load() && a.updateProxyRetried.CompareAndSwap(false, true) {
				a.CheckForUpdates(false)
			}
		})
		a.handleUnexpectedProxyExit(snap)
	}, func(line string) {
		a.post(func() {
			a.appendProxyLog(line)
		})
	})
	a.proxyMgr.SetRules(proxy.RoutingRules{
		DirectDomains: cfg.ProxyDirectDomains,
		ProxyDomains:  cfg.ProxyForceDomains,
	})

	if pm, perr := plugin.NewManager(homeDir); perr == nil {
		a.plugins = pm
		a.plugins.SetProxyFunc(a.pluginProxyFunc())
		a.initPluginBundleBridge()
		a.RefreshPluginsUI()
	}

	a.memAppCtx, a.memAppCancel = context.WithCancel(context.Background())
	a.memEngine = memory.NewEngine(homeDir, a.cliUserHome)
	a.memWebSync = memory.NewWebSyncServer(a.memEngine)
	a.memWebSync.SetOnSync(func(rec memory.ConversationRecord) {
		if a.memAppCtx.Err() != nil {
			return
		}
		a.post(func() {
			a.refreshMemoryView()
			a.toast("已同步网页对话: " + rec.Title)
		})
	})
	a.memWebSyncToken.Set(a.memWebSync.Token())
	a.memHooksStatus.Set(memory.DetectMemoryHooks(a.cliUserHome))
	a.refreshMemoryView()

	a.termUseProxyFlag.Store(cfg.TerminalUseProxy)
	a.meshLiveTermEnabledFlag.Store(true)
	a.meshSelectedID.Store("")
	a.meshMgr.SetExtraEnvFunc(a.meshExtraEnv)
	a.meshMgr.SetOnChange(func() {
		// Guard early startup callbacks before UI context/window exists (eliminates off-UI Signal races).
		if a.uiCtxPtr.Load() == nil && !a.windowBound.Load() {
			return
		}
		a.refreshCLIMeshTasksOnly()
	})
	a.startCLIMeshDaemon()

	a.initChatSessions()
	a.reloadNotes()
	a.reloadProxyCatalog()
	a.syncFailoverStateLocked()
	a.reloadWorkspaceTree()
	a.refreshCLITools()
	a.meshReg.Set(climesh.DetectRegistration(a.cliUserHome))
	a.meshHealth.Set(a.currentMeshHealth())
	a.refreshDevTools()
	a.startLanShareEngine()
	a.startProxyHealthWatchdog()
	return a, nil
}

func initialLanName(saved string) string {
	if s := strings.TrimSpace(saved); s != "" {
		return s
	}
	if h, err := os.Hostname(); err == nil && strings.TrimSpace(h) != "" {
		return h
	}
	return "MCore 设备"
}

func copyStringMap(src map[string]string) map[string]string {
	out := make(map[string]string, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

// InitialTheme returns the effective initial theme ("light" | "dark" | "system").
func (a *App) InitialTheme() string {
	mode, _, _ := a.currentThemePair()
	return mode
}

// ProxyManager exposes the proxy manager for tests and integrations.
func (a *App) ProxyManager() *proxy.Manager { return a.proxyMgr }

// Plugins exposes the app plugin manager for tests and integrations.
func (a *App) Plugins() *plugin.Manager { return a.plugins }

// Close cleanly stops any running proxy (restoring system proxy), LAN engine, terminal, tray icon, and studio tasks.
func (a *App) Close() {
	a.closeOnce.Do(func() {
		a.StopChatRun()
		a.cancelStudioGenerate()
		a.stopCLIMeshPoller()
		a.stopUpdatePoller()
		a.stopMemoryBackground()
		a.meshStateMu.Lock()
		meshDaemon := a.meshDaemon
		a.meshDaemon = nil
		meshMgr := a.meshMgr
		a.meshStateMu.Unlock()
		if meshDaemon != nil {
			meshDaemon.Close()
		}
		if meshMgr != nil {
			meshMgr.Close()
		}
		a.stopProxyHealthWatchdog()
		a.stopLanShareEngine()
		if a.proxyMgr != nil {
			a.proxyMgr.Close()
		}
		a.closeGitProxy()
		a.closeOpsClient()
		if a.plugins != nil {
			a.plugins.Close()
		}
		a.closeAllTerminals()
		a.UnregisterToggleHotkey()
		a.UnregisterNotesHotkey()
		a.closeNotesWindow()
		a.destroyTray()
	})
}

// SetWindow binds the main OS window safely before starting background UI pollers.
func (a *App) SetWindow(w *mygo.Window) {
	a.Window = w
	a.windowBound.Store(w != nil)
}

func (a *App) post(fn func()) {
	if fn == nil {
		return
	}
	if ctx := a.uiCtxPtr.Load(); ctx != nil {
		ctx.Post(fn)
		return
	}
	// In windowed runtime before the first View() frame, queue callbacks instead of mutating UI Signals off-thread.
	if a.windowBound.Load() {
		a.pendingPostMu.Lock()
		if ctx := a.uiCtxPtr.Load(); ctx != nil {
			a.pendingPostMu.Unlock()
			ctx.Post(fn)
			return
		}
		if len(a.pendingPosts) < 256 {
			a.pendingPosts = append(a.pendingPosts, fn)
		}
		a.pendingPostMu.Unlock()
		return
	}
	fn()
}

func (a *App) flushPendingPosts(c *ui.Context) {
	a.pendingPostMu.Lock()
	queued := a.pendingPosts
	a.pendingPosts = nil
	a.pendingPostMu.Unlock()
	for _, fn := range queued {
		c.Post(fn)
	}
}

func (a *App) toast(msg string) {
	if ctx := a.uiCtxPtr.Load(); ctx != nil {
		ctx.Toast(msg)
	}
}

func (a *App) copyTextToClipboard(text string) {
	if ctx := a.uiCtxPtr.Load(); ctx != nil {
		ctx.Clipboard().SetText(text)
	} else if a.Window != nil {
		mygo.Clipboard.WriteText(text)
	}
	a.toast("已复制到剪贴板")
}

func (a *App) llmProxyFunc() func(*http.Request) (*url.URL, error) {
	if a.proxyMgr == nil {
		return nil
	}
	return a.proxyMgr.HTTPProxyFunc(func() bool {
		a.cfgMu.Lock()
		use := a.cfg.LLMUseProxy
		a.cfgMu.Unlock()
		return use
	})
}

func (a *App) newLLMClient() *llm.Client {
	a.cfgMu.Lock()
	baseURL := a.cfg.BaseURL
	apiKey := a.cfg.APIKey
	a.cfgMu.Unlock()
	return llm.NewClient(baseURL, apiKey, a.llmProxyFunc())
}

func (a *App) loadImageSourceCached(path string) ui.ImageSource {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil
	}
	a.imgCacheMu.Lock()
	if src, ok := a.imgCache[path]; ok {
		a.imgCacheMu.Unlock()
		return src
	}
	a.imgCacheMu.Unlock()

	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	src, err := ui.DecodeImage(raw)
	if err != nil {
		return nil
	}
	a.imgCacheMu.Lock()
	if len(a.imgCache) >= 80 {
		a.imgCache = make(map[string]ui.ImageSource, 16)
	}
	a.imgCache[path] = src
	a.imgCacheMu.Unlock()
	return src
}

// topBar renders a sleek airy draggable header aligned with window chrome (52px min height, mygo-harness rhythm).
func (a *App) topBar(title any, actions func()) {
	bar := ui.Current().TitleBar()
	ui.Row().DragWindow().Style(s.Dynamic(func() s.Attr {
		b := bar.Get()
		h := max(b.Height, 52)
		return s.Of(
			s.Width(s.Fill),
			s.Height(h),
			s.Padding(0, b.Right+20, 0, 22),
			s.Gap(10),
			s.Align(s.Center),
			s.Background(s.Palette.Background),
			s.BorderWidth(0, 0, 1, 0),
			s.BorderColor(s.Palette.Border),
		)
	})).Children(func() {
		switch v := title.(type) {
		case string:
			ui.Text(v).Style(stTitle, s.Grow(1), s.NoWrap(true))
		case func() string:
			ui.Text(v).Style(stTitle, s.Grow(1), s.NoWrap(true))
		}
		if actions != nil {
			actions()
		}
	})
}

// View renders the root MCore native GPU interface (no login required).
func (a *App) View() {
	c := ui.Current()
	a.uiCtxPtr.Store(c)
	a.flushPendingPosts(c)
	a.applyCurrentTheme()
	vibrant := c.Vibrancy()

	c.Root().Style(s.Dynamic(func() s.Attr {
		if vibrant.Get() {
			return s.Background(s.Transparent)
		}
		return s.Background(s.Palette.Background)
	}))

	// Persist proxy mode changes and sync tray menu.
	ui.Watch(a.proxyMode.Get, func(mode, prev string) {
		if mode == "" || mode == prev {
			return
		}
		a.cfgMu.Lock()
		a.cfg.ProxyMode = mode
		_ = config.Save(a.HomeDir, a.cfg)
		a.cfgMu.Unlock()
		a.RefreshTray()
	})

	// Persist drag-drop auto-start toggle.
	ui.Watch(a.proxyAutoStart.Get, func(on, prev bool) {
		if on == prev {
			return
		}
		a.cfgMu.Lock()
		a.cfg.AutoStartOnDrop = on
		_ = config.Save(a.HomeDir, a.cfg)
		a.cfgMu.Unlock()
	})

	// Persist auto-reconnect-last-proxy toggle.
	ui.Watch(a.proxyAutoReconnect.Get, func(on, prev bool) {
		if on == prev {
			return
		}
		a.cfgMu.Lock()
		a.cfg.AutoReconnect = config.BoolPtr(on)
		_ = config.Save(a.HomeDir, a.cfg)
		a.cfgMu.Unlock()
	})

	// Persist backup proxy auto-failover toggle.
	ui.Watch(a.proxyBackupAutoFailover.Get, func(on, prev bool) {
		if on == prev {
			return
		}
		a.cfgMu.Lock()
		a.cfg.BackupAutoFailover = on
		_ = config.Save(a.HomeDir, a.cfg)
		a.cfgMu.Unlock()
		a.syncFailoverStateLocked()
		a.resetFailoverCounters()
		if !on {
			a.proxyHealthStatus.Set("")
		}
		a.RefreshTray()
	})

	// Mirror CLI Mesh drawer open state & live-terminal bridge toggle for background goroutines.
	ui.Watch(a.showCLIMesh.Get, func(on, prev bool) {
		a.meshDrawerOpen.Store(on)
	})
	ui.Watch(a.meshLiveTermEnabled.Get, func(on, prev bool) {
		a.meshLiveTermEnabledFlag.Store(on)
		a.syncTerminalShadow()
	})
	ui.Watch(a.activeTermID.Get, func(_, _ string) {
		a.syncTerminalShadow()
	})

	// Persist terminal proxy injection toggle.
	ui.Watch(a.termUseProxy.Get, func(on, prev bool) {
		a.termUseProxyFlag.Store(on)
		if on == prev {
			return
		}
		a.cfgMu.Lock()
		a.cfg.TerminalUseProxy = on
		_ = config.Save(a.HomeDir, a.cfg)
		a.cfgMu.Unlock()
	})

	// Persist optional LLM API env injection toggle (OFF by default to preserve Claude Max OAuth).
	ui.Watch(a.setTermInjectLLM.Get, func(on, prev bool) {
		if on == prev {
			return
		}
		a.cfgMu.Lock()
		a.cfg.TerminalInjectLLM = on
		_ = config.Save(a.HomeDir, a.cfg)
		a.cfgMu.Unlock()
	})
	ui.Watch(a.setTermLargePasteToFile.Get, func(on, prev bool) {
		if on == prev {
			return
		}
		a.cfgMu.Lock()
		a.cfg.TerminalLargePasteToFile = config.BoolPtr(on)
		_ = config.Save(a.HomeDir, a.cfg)
		a.cfgMu.Unlock()
	})

	// Persist CLI highest-permission / auto-approve toggle.
	ui.Watch(a.cliAutoApprove.Get, func(on, prev bool) {
		if on == prev {
			return
		}
		a.cfgMu.Lock()
		a.cfg.CLIAutoApprove = config.BoolPtr(on)
		_ = config.Save(a.HomeDir, a.cfg)
		a.cfgMu.Unlock()
	})

	// Persist the agy / agy2 quota failover toggle (read from config by the CLI Mesh on each dispatch).
	ui.Watch(a.agyAutoFailover.Get, func(on, prev bool) {
		if on == prev {
			return
		}
		a.cfgMu.Lock()
		a.cfg.AgyAutoFailover = config.BoolPtr(on)
		_ = config.Save(a.HomeDir, a.cfg)
		a.cfgMu.Unlock()
	})

	// Persist selected node ID and sync tray menu.
	ui.Watch(a.selectedNodeID.Get, func(id, prev string) {
		if id == "" || id == prev {
			return
		}
		a.cfgMu.Lock()
		a.cfg.LastNodeID = id
		_ = config.Save(a.HomeDir, a.cfg)
		a.cfgMu.Unlock()
		a.RefreshTray()
	})

	// Persist tray behavior toggles immediately.
	ui.Watch(a.setMinimizeToTray.Get, func(on, prev bool) {
		if on == prev {
			return
		}
		a.cfgMu.Lock()
		a.cfg.MinimizeToTray = config.BoolPtr(on)
		_ = config.Save(a.HomeDir, a.cfg)
		a.cfgMu.Unlock()
	})
	ui.Watch(a.setCloseToTray.Get, func(on, prev bool) {
		if on == prev {
			return
		}
		a.cfgMu.Lock()
		a.cfg.CloseToTray = config.BoolPtr(on)
		_ = config.Save(a.HomeDir, a.cfg)
		a.cfgMu.Unlock()
	})
	ui.Watch(a.setAutoStart.Get, func(on, prev bool) {
		if on == prev {
			return
		}
		a.applyAutoStartChange(on)
	})
	ui.Watch(a.setSyncGitProxy.Get, func(on, prev bool) {
		if on == prev {
			return
		}
		a.applySyncGitProxyChange(on)
	})

	// Clear LAN unread badge when entering LAN tab.
	ui.Watch(a.activeNav.Get, func(nav, _ string) {
		if nav == NavLanShare {
			a.lanUnreadCount.Set(0)
		}
	})

	// Keyboard shortcuts to switch workspaces (following user's nav order).
	ui.Shortcut(ui.Cmd, ui.Key1, func() { a.activateNavAt(0) })
	ui.Shortcut(ui.Cmd, ui.Key2, func() { a.activateNavAt(1) })
	ui.Shortcut(ui.Cmd, ui.Key3, func() { a.activateNavAt(2) })
	ui.Shortcut(ui.Cmd, ui.Key4, func() { a.activateNavAt(3) })
	ui.Shortcut(ui.Cmd, ui.Key5, func() { a.activateNavAt(4) })
	ui.Shortcut(ui.Cmd, ui.Key6, func() { a.activateNavAt(5) })
	ui.Shortcut(ui.Cmd, ui.Key7, func() { a.activateNavAt(6) })
	ui.Shortcut(ui.Cmd, ui.Key8, func() { a.activateNavAt(7) })
	ui.Shortcut(ui.Cmd, ui.Key9, func() { a.activeNav.Set(NavSettings) })

	ui.Box().Style(stFill).Children(func() {
		ui.Split(a.sidebarWidth, a.sidebarView, a.mainAreaView).
			Reset(248).
			Style(stFill)
	})
}

func (a *App) mainAreaView() {
	ui.Column().Style(stFill).Children(func() {
		a.incomingLanOfferBanner()
		a.availableUpdateBanner()

		ui.Box().Style(s.Width(s.Fill), s.Grow(1)).Children(func() {
			// Keep Proxy & Terminal views mounted so scroll position, PTY session & drag state persist seamlessly.
			ui.Box().Style(stFill).Hidden(func() bool {
				return a.activeNav.Get() != NavProxy
			}).Children(func() {
				a.proxyView()
			})

			ui.Box().Style(stFill).Hidden(func() bool {
				return a.activeNav.Get() != NavTerminal
			}).Children(func() {
				a.terminalView()
			})

			ui.Box().Style(stFill).Hidden(func() bool {
				nav := a.activeNav.Get()
				return nav == NavProxy || nav == NavTerminal
			}).Children(func() {
				ui.DynamicOn(a.activeNav.Get, func(nav string) {
					switch nav {
					case NavChat:
						a.chatView()
					case NavOpsDebug:
						a.opsDebugView()
					case NavMemory:
						a.memoryView()
					case NavLanShare:
						a.lanShareView()
					case NavDevTools:
						a.devToolsView()
					case NavStudio:
						a.studioView()
					case NavCode:
						a.codeAndDiffView()
					case NavMarket:
						a.marketView()
					case NavSettings:
						a.settingsView()
					default:
						if strings.HasPrefix(nav, NavPluginPrefix) {
							a.pluginWorkspaceView(strings.TrimPrefix(nav, NavPluginPrefix))
						}
					}
				})
			})
		})
	})
}

func (a *App) activeWorkspaceDir() string {
	a.cfgMu.Lock()
	ws := strings.TrimSpace(a.cfg.WorkspaceDir)
	a.cfgMu.Unlock()
	return ws
}

func (a *App) workspaceLabel() string {
	ws := strings.TrimSpace(a.setWorkspace.Get())
	if ws == "" {
		return "选择工作区"
	}
	return filepath.Base(ws)
}

// SetWorkspaceDir switches the workspace directory and refreshes code tree & proxy discovery.
func (a *App) SetWorkspaceDir(chosen string) {
	chosen = strings.TrimSpace(chosen)
	if chosen == "" {
		return
	}
	if info, err := os.Stat(chosen); err != nil || !info.IsDir() {
		return
	}
	a.cfgMu.Lock()
	a.cfg.WorkspaceDir = chosen
	_ = config.Save(a.HomeDir, a.cfg)
	a.cfgMu.Unlock()

	a.setWorkspace.Set(chosen)
	if openPath := a.selectedFile.Peek(); openPath != "" {
		rel, rerr := filepath.Rel(chosen, openPath)
		if rerr != nil || strings.HasPrefix(rel, "..") {
			a.selectedFile.Set("")
			a.editorState.Set(nil)
			a.editorSaved = ""
		}
	}
	a.reloadWorkspaceTree()
	a.reloadProxyCatalog()
	a.refreshMemoryView()
	a.refreshPluginPanels()
}

func (a *App) pickWorkspaceDir() {
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:      a.Window,
			Title:       "选择工作区目录",
			DefaultPath: a.activeWorkspaceDir(),
			Directory:   true,
		})
		if err != nil || len(paths) == 0 {
			return
		}
		chosen := paths[0]
		if info, err := os.Stat(chosen); err != nil || !info.IsDir() {
			return
		}
		a.post(func() {
			a.SetWorkspaceDir(chosen)
			a.toast("已切换目录: " + filepath.Base(chosen))
		})
	}()
}

// HandleDroppedProxyFiles imports dropped .txt/.json files or folders and optionally auto-starts proxy.
// Exported for direct testing and UI drop handlers.
func (a *App) HandleDroppedProxyFiles(paths []string) {
	a.proxyDragOver.Set(false)
	if len(paths) == 0 {
		return
	}
	res, err := proxy.ImportPaths(a.HomeDir, paths)
	if err != nil {
		a.toast(err.Error())
		a.appendProxyLog("导入失败: " + err.Error())
		return
	}

	a.cfgMu.Lock()
	importedKeys := make(map[string]bool, len(res.ImportedFiles))
	for _, f := range res.ImportedFiles {
		if !slices.Contains(a.cfg.ImportedFiles, f) {
			a.cfg.ImportedFiles = append(a.cfg.ImportedFiles, f)
		}
		if abs, err := filepath.Abs(f); err == nil {
			importedKeys[strings.ToLower(filepath.Clean(abs))] = true
		} else {
			importedKeys[strings.ToLower(filepath.Clean(f))] = true
		}
	}
	importedEntryIDs := make(map[string]bool, len(res.Entries))
	for _, e := range res.Entries {
		importedEntryIDs[e.ID] = true
	}
	// Re-importing previously removed sources/nodes automatically restores them.
	if len(a.cfg.HiddenProxySources) > 0 {
		var keptSrc []string
		for _, hs := range a.cfg.HiddenProxySources {
			key := strings.ToLower(filepath.Clean(hs))
			if abs, err := filepath.Abs(hs); err == nil {
				key = strings.ToLower(filepath.Clean(abs))
			}
			if !importedKeys[key] {
				keptSrc = append(keptSrc, hs)
			}
		}
		a.cfg.HiddenProxySources = keptSrc
	}
	if len(a.cfg.HiddenProxyNodeIDs) > 0 {
		var keptIDs []string
		for _, hid := range a.cfg.HiddenProxyNodeIDs {
			if !importedEntryIDs[hid] {
				keptIDs = append(keptIDs, hid)
			}
		}
		a.cfg.HiddenProxyNodeIDs = keptIDs
	}
	_ = config.Save(a.HomeDir, a.cfg)
	a.cfgMu.Unlock()

	a.reloadProxyCatalog()
	if res.Preferred != nil {
		a.proxySourceFilter.Set(res.Preferred.SourcePath)
		a.selectedNodeID.Set(res.Preferred.ID)
	}

	msg := fmt.Sprintf("已导入 %d 个节点（来自 %d 个文件）", len(res.Entries), len(res.ImportedFiles))
	if a.proxyAutoStart.Peek() && res.Preferred != nil {
		a.toast(msg + "，正在自动启动…")
		a.startProxyEntry(*res.Preferred)
	} else {
		a.toast(msg)
	}
}
