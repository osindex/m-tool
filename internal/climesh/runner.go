package climesh

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"mcore/internal/clitools"
	"mcore/internal/config"
	"mcore/internal/fsutil"
	"mcore/internal/proxy"
)

const (
	maxCapturedStreamBytes = 4 * 1024 * 1024 // cap in-memory stdout/stderr accumulation to 4 MiB
	maxReadEventsTailBytes = 2 * 1024 * 1024 // tail-read at most last 2 MiB of events.jsonl
	maxStreamLineBytes     = 256 * 1024      // cap any single unbroken stdout/stderr line to 256 KiB
)

// Manager executes and tracks cross-CLI delegations (both sync and async) with hop/cycle guardrails,
// anti-abuse concurrency/pacing limits, warm persistent stream-json worker pooling,
// session continuity caching, and durable file-based task storage under <homeDir>/mesh/tasks/<id>/.
type Manager struct {
	homeDir  string
	userHome string

	mu                sync.Mutex
	logMu             sync.Mutex
	saveMu            sync.Mutex
	sessionSaveMu     sync.Mutex // fixed lock order: sessionSaveMu -> mu (never reversed)
	agyMu             sync.Mutex // guards the shared Antigravity account state file; never held with mu
	active            map[string]*runningTask
	extraEnvFn        func() []string
	onChangeFn        func()
	lastNotify        time.Time
	limiterCfg        LimiterConfig
	runningTotal      int
	queuedTotal       int
	runningByAgent    map[string]int
	lastLaunchByAgent map[string]time.Time
	slotNotify        chan struct{}
	warmEnabled       bool
	warmWorkers       map[sessionBucketKey]*warmWorker
	sessionCache      map[sessionBucketKey]cachedSessionEntry
	accountGen        map[string]uint64
}

type runningTask struct {
	cancel    context.CancelFunc
	done      chan struct{}
	recMu     sync.Mutex
	finalized bool
	rec       TaskRecord
}

// SetExtraEnvFunc registers a provider of extra environment variables (e.g. active MCore proxy env)
// injected into delegated CLI subprocesses.
func (m *Manager) SetExtraEnvFunc(fn func() []string) {
	m.mu.Lock()
	m.extraEnvFn = fn
	m.mu.Unlock()
}

// SetOnChange registers a live notification callback invoked when tasks queue, start, log, or finish.
func (m *Manager) SetOnChange(fn func()) {
	m.mu.Lock()
	m.onChangeFn = fn
	m.mu.Unlock()
}

func (m *Manager) notifyChange(force bool) {
	m.mu.Lock()
	fn := m.onChangeFn
	if fn == nil {
		m.mu.Unlock()
		return
	}
	if !force && time.Since(m.lastNotify) < 120*time.Millisecond {
		m.mu.Unlock()
		return
	}
	m.lastNotify = time.Now()
	m.mu.Unlock()
	go fn()
}

// SetLimiterConfig updates concurrency & anti-abuse pacing limits dynamically and wakes waiting tasks.
func (m *Manager) SetLimiterConfig(cfg LimiterConfig) {
	norm := cfg.Normalize()
	m.mu.Lock()
	m.limiterCfg = norm
	m.wakeSlotWaitersLocked()
	m.mu.Unlock()
	m.notifyChange(true)
}

// LimiterConfig returns the active normalized concurrency & pacing settings.
func (m *Manager) LimiterConfig() LimiterConfig {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.limiterCfg
}

// EnableWarmPool toggles persistent bidirectional stream-json worker reuse for agy & claude.
func (m *Manager) EnableWarmPool(on bool) {
	m.mu.Lock()
	m.warmEnabled = on
	m.mu.Unlock()
	if !on {
		m.ResetWarmPool()
	}
}

// PoolHealth returns live coordinator queue, concurrency, warm worker, and cached session metrics.
func (m *Manager) PoolHealth() DaemonHealth {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sweepIdleWarmWorkersLocked()
	warmCnt := 0
	for _, w := range m.warmWorkers {
		if w != nil && !w.isDead() {
			warmCnt++
		}
	}
	return DaemonHealth{
		OK:              true,
		ProtocolVersion: DaemonProtocolVer,
		RunningTasks:    m.runningTotal,
		QueuedTasks:     m.queuedTotal,
		WarmWorkers:     warmCnt,
		CachedSessions:  len(m.sessionCache),
		Limiter:         m.limiterCfg,
	}
}

// ResetWarmPool terminates all idle warm persistent workers and clears the session continuity cache.
func (m *Manager) ResetWarmPool() int {
	m.mu.Lock()
	var toClose []*warmWorker
	for k, w := range m.warmWorkers {
		if w != nil && !w.busy {
			toClose = append(toClose, w)
			delete(m.warmWorkers, k)
		}
	}
	m.sessionCache = map[sessionBucketKey]cachedSessionEntry{}
	m.mu.Unlock()
	m.persistSessionCache()
	for _, w := range toClose {
		w.close()
	}
	m.notifyChange(true)
	return len(toClose)
}

func (m *Manager) wakeSlotWaitersLocked() {
	if m.slotNotify != nil {
		close(m.slotNotify)
	}
	m.slotNotify = make(chan struct{})
}

func (m *Manager) sweepIdleWarmWorkersLocked() {
	now := time.Now()
	for k, w := range m.warmWorkers {
		if w == nil || w.isDead() {
			delete(m.warmWorkers, k)
			continue
		}
		if !w.busy && now.Sub(w.lastUsed) > warmWorkerIdleTTL {
			delete(m.warmWorkers, k)
			go w.close()
		}
	}
}

func (m *Manager) acquireExecutionSlot(ctx context.Context, agent string, nextHop int, onQueued func()) error {
	markedQueued := false
	defer func() {
		if markedQueued {
			m.mu.Lock()
			if m.queuedTotal > 0 {
				m.queuedTotal--
			}
			m.mu.Unlock()
		}
	}()

	for {
		m.mu.Lock()
		cfg := m.limiterCfg
		var waitDur time.Duration
		// Grant nested child hops (hop >= 2) headroom above global MaxConcurrent AND +1 per-agent headroom
		// so two independent top-level tasks (e.g. claude + codex) synchronously delegating to each other
		// never deadlock while still bounding concurrency safely.
		effectiveGlobalMax := cfg.MaxConcurrent
		effectivePerAgentMax := cfg.MaxPerAgent
		if nextHop > 1 {
			effectiveGlobalMax = cfg.MaxConcurrent + MaxAllowedHop
			effectivePerAgentMax = cfg.MaxPerAgent + 1
		}
		canRun := m.runningTotal < effectiveGlobalMax && m.runningByAgent[agent] < effectivePerAgentMax
		if canRun && cfg.MinDispatchIntervalMs > 0 {
			if last, ok := m.lastLaunchByAgent[agent]; ok {
				minGap := time.Duration(cfg.MinDispatchIntervalMs) * time.Millisecond
				if elapsed := time.Since(last); elapsed < minGap {
					canRun = false
					waitDur = minGap - elapsed
				}
			}
		}
		if canRun {
			m.runningTotal++
			m.runningByAgent[agent]++
			m.lastLaunchByAgent[agent] = time.Now()
			if markedQueued && m.queuedTotal > 0 {
				m.queuedTotal--
				markedQueued = false
			}
			m.mu.Unlock()
			return nil
		}
		if !markedQueued {
			m.queuedTotal++
			markedQueued = true
		}
		ch := m.slotNotify
		m.mu.Unlock()

		if onQueued != nil {
			onQueued()
			onQueued = nil
		}
		if waitDur > 0 {
			timer := time.NewTimer(waitDur)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			case <-ch:
				timer.Stop()
			}
		} else {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-ch:
			}
		}
	}
}

func (m *Manager) releaseExecutionSlot(agent string) {
	m.mu.Lock()
	if m.runningTotal > 0 {
		m.runningTotal--
	}
	if m.runningByAgent[agent] > 0 {
		m.runningByAgent[agent]--
	}
	m.wakeSlotWaitersLocked()
	m.mu.Unlock()
}

func (m *Manager) acquireWarmWorker(key sessionBucketKey, explicitConvID string) *warmWorker {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sweepIdleWarmWorkersLocked()
	w, ok := m.warmWorkers[key]
	if !ok || w == nil || w.isDead() || w.busy {
		return nil
	}
	if explicitConvID != "" && w.convID != explicitConvID {
		return nil
	}
	select {
	case <-w.done:
		delete(m.warmWorkers, key)
		return nil
	default:
	}
	w.busy = true
	return w
}

func (m *Manager) returnWarmWorker(w *warmWorker) {
	if w == nil {
		return
	}
	var toClose []*warmWorker
	m.mu.Lock()
	if !m.warmEnabled || w.isDead() {
		if cur, ok := m.warmWorkers[w.key]; ok && cur == w {
			delete(m.warmWorkers, w.key)
		}
		m.mu.Unlock()
		w.close()
		return
	}
	select {
	case <-w.done:
		if cur, ok := m.warmWorkers[w.key]; ok && cur == w {
			delete(m.warmWorkers, w.key)
		}
		m.mu.Unlock()
		return
	default:
	}
	// Reject workers whose account slot was evicted/recreated while the turn was in flight.
	if w.gen != m.accountGen[w.key.agent] {
		if cur, ok := m.warmWorkers[w.key]; ok && cur == w {
			delete(m.warmWorkers, w.key)
		}
		m.mu.Unlock()
		w.close()
		return
	}
	// Prevent silently overwriting and orphaning another live worker in the same bucket (e.g. MaxPerAgent >= 2).
	if prev, ok := m.warmWorkers[w.key]; ok && prev != nil && prev != w {
		if prev.busy {
			m.mu.Unlock()
			w.close()
			return
		}
		toClose = append(toClose, prev)
	}
	w.busy = false
	w.lastUsed = time.Now()
	m.warmWorkers[w.key] = w
	// Evict least-recently-used idle warm worker if pool exceeds maxWarmPoolWorkers.
	for len(m.warmWorkers) > maxWarmPoolWorkers {
		var oldestKey sessionBucketKey
		var oldest *warmWorker
		for k, cand := range m.warmWorkers {
			if cand == w || cand.busy {
				continue
			}
			if oldest == nil || cand.lastUsed.Before(oldest.lastUsed) {
				oldest = cand
				oldestKey = k
			}
		}
		if oldest == nil {
			break
		}
		delete(m.warmWorkers, oldestKey)
		toClose = append(toClose, oldest)
	}
	m.mu.Unlock()
	for _, old := range toClose {
		go old.close()
	}
}

func (m *Manager) retireWarmWorker(w *warmWorker) {
	if w == nil {
		return
	}
	m.mu.Lock()
	if cur, ok := m.warmWorkers[w.key]; ok && cur == w {
		delete(m.warmWorkers, w.key)
	}
	m.mu.Unlock()
	w.close()
}

func (m *Manager) sessionCachePathSafe() (meshDir, filePath string, err error) {
	absHome, err := filepath.Abs(m.homeDir)
	if err != nil {
		return "", "", err
	}
	if realHome, rerr := filepath.EvalSymlinks(absHome); rerr == nil {
		absHome = realHome
	}
	meshDir = filepath.Join(absHome, "mesh")
	if info, lerr := os.Lstat(meshDir); lerr == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", "", fmt.Errorf("mesh 目录不安全")
		}
	}
	filePath = filepath.Join(meshDir, sessionCacheFile)
	if info, lerr := os.Lstat(filePath); lerr == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return "", "", fmt.Errorf("sessions.json 路径不安全")
		}
	}
	return meshDir, filePath, nil
}

func (m *Manager) loadSessionCache() {
	absHome, err := filepath.Abs(m.homeDir)
	if err != nil {
		return
	}
	if realHome, rerr := filepath.EvalSymlinks(absHome); rerr == nil {
		absHome = realHome
	}
	// Open homeDir as an os.Root so kernel path resolution rejects symlinks in BOTH mesh/ and sessions.json atomically.
	root, err := os.OpenRoot(absHome)
	if err != nil {
		return
	}
	defer root.Close()
	f, err := root.Open(filepath.Join("mesh", sessionCacheFile))
	if err != nil {
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		// Reject group/world-accessible sessions.json on POSIX systems.
		return
	}
	raw, err := io.ReadAll(io.LimitReader(f, 1024*1024))
	if err != nil || len(raw) == 0 {
		return
	}
	var recs []persistedSessionRecord
	if json.Unmarshal(raw, &recs) != nil {
		return
	}
	now := time.Now()
	recTime := func(r persistedSessionRecord) time.Time {
		var ts time.Time
		if r.LastUsedUnixNano > 0 {
			ts = time.Unix(0, r.LastUsedUnixNano)
		} else if r.LastUsedUnix > 0 {
			ts = time.Unix(r.LastUsedUnix, 0)
		} else {
			return time.Time{}
		}
		// Clamp future timestamps (clock skew or tampering) so expiry/LRU can never be defeated.
		if ts.After(now) {
			ts = now
		}
		return ts
	}
	sort.Slice(recs, func(i, j int) bool { return recTime(recs[i]).After(recTime(recs[j])) })
	loaded := make(map[sessionBucketKey]cachedSessionEntry, min(len(recs), maxCachedSessions))
	for _, r := range recs {
		if len(loaded) >= maxCachedSessions {
			break
		}
		cid := strings.TrimSpace(r.ConversationID)
		if cid == "" || validateSafeFlagValue("conversation_id", cid) != nil {
			continue
		}
		lastUsed := recTime(r)
		if lastUsed.IsZero() || now.Sub(lastUsed) > sessionCacheTTL {
			continue
		}
		key := makeSessionBucketKey(r.Agent, r.Cwd, r.SessionKey, r.Model, r.AutoApprove, r.NextHop, r.MaxHop, r.NextChain)
		if _, dup := loaded[key]; dup {
			continue
		}
		loaded[key] = cachedSessionEntry{ConversationID: cid, LastUsed: lastUsed, LastPersisted: lastUsed}
	}
	m.mu.Lock()
	m.sessionCache = loaded
	m.mu.Unlock()
}

func (m *Manager) snapshotSessionCacheLocked() []persistedSessionRecord {
	out := make([]persistedSessionRecord, 0, len(m.sessionCache))
	for k, v := range m.sessionCache {
		out = append(out, persistedSessionRecord{
			Agent:            k.agent,
			Cwd:              k.cwd,
			SessionKey:       k.sessionKey,
			Model:            k.model,
			AutoApprove:      k.autoApprove,
			NextHop:          k.nextHop,
			MaxHop:           k.maxHop,
			NextChain:        k.nextChain,
			ConversationID:   v.ConversationID,
			LastUsedUnix:     v.LastUsed.Unix(),
			LastUsedUnixNano: v.LastUsed.UnixNano(),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LastUsedUnixNano > out[j].LastUsedUnixNano })
	return out
}

// persistSessionCache linearizes disk writes strictly under sessionSaveMu -> mu so concurrent
// mutations or ResetWarmPool can NEVER commit an older snapshot out of order.
func (m *Manager) persistSessionCache() {
	m.sessionSaveMu.Lock()
	defer m.sessionSaveMu.Unlock()

	_, p, err := m.sessionCachePathSafe()
	if err != nil {
		return
	}
	m.mu.Lock()
	recs := m.snapshotSessionCacheLocked()
	m.mu.Unlock()

	if len(recs) == 0 {
		_ = os.Remove(p)
		return
	}
	raw, merr := json.MarshalIndent(recs, "", "  ")
	if merr != nil {
		return
	}
	_ = fsutil.WriteSecretFileAtomic(p, raw, 0o600)
}

func (m *Manager) lookupSessionCache(key sessionBucketKey) string {
	m.mu.Lock()
	ent, ok := m.sessionCache[key]
	if !ok {
		m.mu.Unlock()
		return ""
	}
	now := time.Now()
	if now.Sub(ent.LastUsed) > sessionCacheTTL {
		delete(m.sessionCache, key)
		m.mu.Unlock()
		m.persistSessionCache()
		return ""
	}
	needPersist := now.Sub(ent.LastPersisted) >= time.Minute
	ent.LastUsed = now
	if needPersist {
		ent.LastPersisted = now
	}
	m.sessionCache[key] = ent
	cid := ent.ConversationID
	m.mu.Unlock()
	if needPersist {
		m.persistSessionCache()
	}
	return cid
}

func (m *Manager) storeSessionCache(key sessionBucketKey, convID string) {
	m.mu.Lock()
	gen := m.accountGen[key.agent]
	m.mu.Unlock()
	m.storeSessionCacheIfGen(key, convID, gen)
}

func (m *Manager) storeSessionCacheIfGen(key sessionBucketKey, convID string, expectedGen uint64) {
	convID = strings.TrimSpace(convID)
	if convID == "" || validateSafeFlagValue("conversation_id", convID) != nil {
		return
	}
	now := time.Now()
	m.mu.Lock()
	if m.accountGen[key.agent] != expectedGen {
		m.mu.Unlock()
		return
	}
	m.sessionCache[key] = cachedSessionEntry{
		ConversationID: convID,
		LastUsed:       now,
		LastPersisted:  now,
	}
	// True LRU eviction: evict only the oldest unused bucket(s) instead of wiping active sessions.
	for len(m.sessionCache) > maxCachedSessions {
		var oldestKey sessionBucketKey
		var oldestTime time.Time
		first := true
		for k, v := range m.sessionCache {
			if k == key {
				continue
			}
			if first || v.LastUsed.Before(oldestTime) {
				oldestKey = k
				oldestTime = v.LastUsed
				first = false
			}
		}
		if first {
			break
		}
		delete(m.sessionCache, oldestKey)
	}
	m.mu.Unlock()
	m.persistSessionCache()
}

// evictSessionCache performs a compare-and-delete so a failed older run can never evict a newer
// conversation ID stored by a concurrent successful run.
func (m *Manager) evictSessionCache(key sessionBucketKey, expectedConvID string) {
	expectedConvID = strings.TrimSpace(expectedConvID)
	if expectedConvID == "" {
		return
	}
	m.mu.Lock()
	ent, ok := m.sessionCache[key]
	if !ok || ent.ConversationID != expectedConvID {
		m.mu.Unlock()
		return
	}
	delete(m.sessionCache, key)
	m.mu.Unlock()
	m.persistSessionCache()
}

// NewManager creates a CLI Mesh manager anchored at homeDir with conservative anti-abuse limits,
// warm persistent worker pooling, and disk-persisted LRU session continuity cache.
func NewManager(homeDir, userHome string) *Manager {
	if strings.TrimSpace(homeDir) == "" {
		homeDir = config.DefaultHomeDir()
	}
	if strings.TrimSpace(userHome) == "" {
		userHome, _ = os.UserHomeDir()
	}
	mgr := &Manager{
		homeDir:           homeDir,
		userHome:          userHome,
		active:            map[string]*runningTask{},
		limiterCfg:        DefaultLimiterConfig(),
		runningByAgent:    map[string]int{},
		lastLaunchByAgent: map[string]time.Time{},
		slotNotify:        make(chan struct{}),
		warmEnabled:       true,
		warmWorkers:       map[sessionBucketKey]*warmWorker{},
		sessionCache:      map[sessionBucketKey]cachedSessionEntry{},
		accountGen:        map[string]uint64{},
	}
	mgr.loadSessionCache()
	return mgr
}

// TasksDir returns <homeDir>/mesh/tasks.
func (m *Manager) TasksDir() string {
	return filepath.Join(m.homeDir, "mesh", "tasks")
}

// WorktreesDir returns <homeDir>/mesh/worktrees.
func (m *Manager) WorktreesDir() string {
	return filepath.Join(m.homeDir, "mesh", "worktrees")
}

// ValidateTaskID verifies that id is a safe, single-component task identifier with no path traversal.
func ValidateTaskID(id string) error {
	id = strings.TrimSpace(id)
	if len(id) < 3 || len(id) > 96 {
		return fmt.Errorf("无效任务 ID 长度")
	}
	if strings.Contains(id, "..") || strings.ContainsAny(id, `/\:*?"<>|`) {
		return fmt.Errorf("任务 ID 含非法路径字符")
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.'
		if !ok {
			return fmt.Errorf("任务 ID 含不支持字符 %q", c)
		}
	}
	if id[0] == '.' || id[0] == '-' {
		return fmt.Errorf("任务 ID 不能以 '.' 或 '-' 开头")
	}
	return nil
}

func (m *Manager) taskDirSafe(id string) (string, error) {
	id = strings.TrimSpace(id)
	if err := ValidateTaskID(id); err != nil {
		return "", err
	}
	base, err := filepath.Abs(m.TasksDir())
	if err != nil {
		return "", err
	}
	// Reject symlinked mesh/ or tasks/ ancestors to prevent directory escape via symlink/junction.
	for _, ancestor := range []string{filepath.Dir(base), base} {
		if info, lerr := os.Lstat(ancestor); lerr == nil {
			if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
				return "", fmt.Errorf("任务根目录不安全")
			}
		}
	}
	realBase := base
	if resolved, rerr := filepath.EvalSymlinks(base); rerr == nil {
		realBase = resolved
	}
	target, err := filepath.Abs(filepath.Join(base, id))
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(base, target)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") || strings.ContainsAny(rel, `/\`) {
		return "", fmt.Errorf("任务目录越界")
	}
	if info, lerr := os.Lstat(target); lerr == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", fmt.Errorf("拒绝访问符号链接或非目录任务路径")
		}
		if realTarget, rerr := filepath.EvalSymlinks(target); rerr == nil {
			realRel, rrErr := filepath.Rel(realBase, realTarget)
			if rrErr != nil || realRel == "." || strings.HasPrefix(realRel, "..") || strings.ContainsAny(realRel, `/\`) {
				return "", fmt.Errorf("任务真实路径越界")
			}
		}
	}
	return target, nil
}

// TaskDir returns the validated durable directory (<homeDir>/mesh/tasks/<id>) for a task ID,
// or "" if id fails path-containment validation.
func (m *Manager) TaskDir(id string) string {
	dir, err := m.taskDirSafe(id)
	if err != nil {
		return ""
	}
	return dir
}

// ReadEvents reads structured log events from <taskDir>/events.jsonl (tail-bounded, newest limit entries).
func (m *Manager) ReadEvents(id string, limit int) []LogEvent {
	dir, err := m.taskDirSafe(id)
	if err != nil {
		return nil
	}
	f, err := os.Open(filepath.Join(dir, "events.jsonl"))
	if err != nil {
		return nil
	}
	defer f.Close()
	if info, serr := f.Stat(); serr == nil && info.Size() > maxReadEventsTailBytes {
		if _, seekErr := f.Seek(info.Size()-maxReadEventsTailBytes, io.SeekStart); seekErr == nil {
			br := bufio.NewReader(f)
			_, _ = br.ReadString('\n')
			return scanLogEvents(br, limit)
		}
	}
	return scanLogEvents(f, limit)
}

func scanLogEvents(r io.Reader, limit int) []LogEvent {
	var all []LogEvent
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 16*1024), 2*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var ev LogEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			continue
		}
		all = append(all, ev)
	}
	if limit > 0 && len(all) > limit {
		all = all[len(all)-limit:]
	}
	return all
}

// NormalizeAgent canonicalizes an agent or isolated account identifier
// (e.g. "agy", "agy2", "agy3", "claude", "claude2", "codex", "codex2", ...).
func NormalizeAgent(agent string) (clitools.ToolID, error) {
	raw := strings.ToLower(strings.TrimSpace(agent))
	switch {
	case strings.HasPrefix(raw, "antigravity"):
		raw = "agy" + strings.TrimPrefix(raw, "antigravity")
	case strings.HasPrefix(raw, "claude-code"):
		raw = "claude" + strings.TrimPrefix(raw, "claude-code")
	}
	if base, slot, ok := clitools.ParseAccountID(clitools.ToolID(raw)); ok {
		return clitools.FormatAccountID(base, slot), nil
	}
	return "", fmt.Errorf("不支持的目标 CLI %q（支持 agy / claude / codex 及其多账号槽位如 agy2 / claude2 / codex2）", agent)
}

// ValidateHopAndChain enforces recursion depth & cycle prevention using MCORE_AGENT_HOP / MCORE_AGENT_CHAIN.
func ValidateHopAndChain(target string, allowRepeat bool, curHop, maxHop int, curChain string) (nextHop int, nextChain string, err error) {
	if maxHop <= 0 {
		maxHop = DefaultMaxHop
	}
	if maxHop > MaxAllowedHop {
		maxHop = MaxAllowedHop
	}
	if curHop < 0 {
		curHop = 0
	}
	if curHop >= maxHop {
		return 0, "", fmt.Errorf("已达到最大 CLI 嵌套深度上限 (%d/%d)，拒绝继续向 %s 委派以防死循环（链: %s）", curHop, maxHop, target, curChain)
	}
	parts := splitChain(curChain)
	if !allowRepeat {
		normTarget := string(clitools.BaseTool(clitools.ToolID(strings.ToLower(strings.TrimSpace(target)))))
		for _, p := range parts {
			normPart := string(clitools.BaseTool(clitools.ToolID(strings.ToLower(strings.TrimSpace(p)))))
			if strings.EqualFold(normPart, normTarget) {
				return 0, "", fmt.Errorf("检测到循环委派（链 %s 已包含 %s），已拦截防止死循环", curChain, target)
			}
		}
	}
	parts = append(parts, target)
	return curHop + 1, strings.Join(parts, "->"), nil
}

func splitChain(chain string) []string {
	raw := strings.Split(strings.TrimSpace(chain), "->")
	out := make([]string, 0, len(raw))
	for _, p := range raw {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func currentHopContext(caller string) (curHop, maxHop int, chain string) {
	curHop, _ = strconv.Atoi(strings.TrimSpace(os.Getenv(EnvHop)))
	maxHop, _ = strconv.Atoi(strings.TrimSpace(os.Getenv(EnvMaxHop)))
	if maxHop <= 0 {
		maxHop = DefaultMaxHop
	}
	if maxHop > MaxAllowedHop {
		maxHop = MaxAllowedHop
	}
	chain = strings.TrimSpace(os.Getenv(EnvChain))
	if chain == "" {
		if c := strings.TrimSpace(caller); c != "" {
			chain = c
		} else if c := strings.TrimSpace(os.Getenv(EnvCaller)); c != "" {
			chain = c
		}
	}
	return curHop, maxHop, chain
}

// RunSync executes a delegated CLI task synchronously and returns its durable TaskRecord.
func (m *Manager) RunSync(ctx context.Context, req RunRequest) (TaskRecord, error) {
	req.Mode = "sync"
	rec, rt, err := m.startTask(ctx, req)
	if err != nil {
		return rec, err
	}
	<-rt.done
	if loaded, lerr := m.GetTask(rec.ID); lerr == nil {
		return loaded, nil
	}
	rt.recMu.Lock()
	defer rt.recMu.Unlock()
	return rt.rec, nil
}

// DispatchAsync starts a delegated CLI task in the background and returns immediately with its task_id.
func (m *Manager) DispatchAsync(req RunRequest) (TaskRecord, error) {
	req.Mode = "async"
	rec, _, err := m.startTask(context.Background(), req)
	return rec, err
}

// Close cancels all in-process active tasks, tears down all warm persistent workers, and waits briefly.
func (m *Manager) Close() {
	m.mu.Lock()
	tasks := make([]*runningTask, 0, len(m.active))
	for _, rt := range m.active {
		tasks = append(tasks, rt)
	}
	warm := make([]*warmWorker, 0, len(m.warmWorkers))
	for k, w := range m.warmWorkers {
		warm = append(warm, w)
		delete(m.warmWorkers, k)
	}
	m.mu.Unlock()
	for _, rt := range tasks {
		rt.cancel()
	}
	for _, w := range warm {
		w.close()
	}
	deadline := time.NewTimer(4 * time.Second)
	defer deadline.Stop()
	for _, rt := range tasks {
		select {
		case <-rt.done:
		case <-deadline.C:
			return
		}
	}
}

// Cancel terminates a running task (both in-process and verified cross-process via PID + ProcessName).
func (m *Manager) Cancel(id string) bool {
	id = strings.TrimSpace(id)
	dir, err := m.taskDirSafe(id)
	if err != nil {
		return false
	}
	m.mu.Lock()
	rt, ok := m.active[id]
	m.mu.Unlock()
	if ok && rt != nil {
		rt.cancel()
		return true
	}
	// Cross-process cancel: verify PID + expected ProcessName + kernel start time before killing.
	// If verification or termination fails, do NOT falsely overwrite the task record as canceled.
	rec, err := m.GetTask(id)
	if err != nil || rec.Status != StatusRunning || rec.PID <= 1 || rec.PID == os.Getpid() {
		return false
	}
	if kerr := verifyAndKillPIDTree(rec.PID, rec.ProcessName, rec.ProcessStartTime); kerr != nil {
		m.appendEvent(filepath.Join(dir, "events.jsonl"), "stderr", "取消中止校验未通过: "+kerr.Error())
		return false
	}
	rec.ID = id
	rec.Status = StatusCanceled
	rec.Error = "任务已手动中止"
	rec.ExitCode = -1
	rec.FinishedAt = time.Now().Format("2006-01-02 15:04:05")
	m.saveTaskRecord(rec)
	m.appendEvent(filepath.Join(dir, "events.jsonl"), "done", string(StatusCanceled))
	return true
}

// Wait blocks until all specified task IDs finish or timeout elapses, returning their latest records.
func (m *Manager) Wait(ctx context.Context, ids []string, timeout time.Duration) []TaskRecord {
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	for _, rawID := range ids {
		id := strings.TrimSpace(rawID)
		if ValidateTaskID(id) != nil {
			continue
		}
		m.mu.Lock()
		rt := m.active[id]
		m.mu.Unlock()
		if rt != nil {
			select {
			case <-rt.done:
			case <-waitCtx.Done():
			}
			continue
		}
		ticker := time.NewTicker(500 * time.Millisecond)
		for {
			rec, err := m.GetTask(id)
			if err != nil || (rec.Status != StatusRunning && rec.Status != StatusQueued) {
				break
			}
			select {
			case <-waitCtx.Done():
				goto nextID
			case <-ticker.C:
			}
		}
	nextID:
		ticker.Stop()
	}

	out := make([]TaskRecord, 0, len(ids))
	for _, id := range ids {
		if rec, err := m.GetTask(strings.TrimSpace(id)); err == nil {
			out = append(out, rec)
		}
	}
	return out
}

// GetTask loads a single task record by validated ID.
func (m *Manager) GetTask(id string) (TaskRecord, error) {
	id = strings.TrimSpace(id)
	dir, err := m.taskDirSafe(id)
	if err != nil {
		return TaskRecord{}, err
	}
	raw, err := os.ReadFile(filepath.Join(dir, "result.json"))
	if err != nil {
		return TaskRecord{}, err
	}
	var rec TaskRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return TaskRecord{}, err
	}
	rec.ID = id
	return rec, nil
}

// ListTasks returns up to limit most recent tasks sorted newest first.
func (m *Manager) ListTasks(limit int) []TaskRecord {
	if limit <= 0 {
		limit = 20
	}
	ents, err := os.ReadDir(m.TasksDir())
	if err != nil {
		return nil
	}
	var out []TaskRecord
	for _, de := range ents {
		if !de.IsDir() || ValidateTaskID(de.Name()) != nil {
			continue
		}
		if rec, err := m.GetTask(de.Name()); err == nil {
			out = append(out, rec)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].StartedAt != out[j].StartedAt {
			return out[i].StartedAt > out[j].StartedAt
		}
		return out[i].ID > out[j].ID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

func validateSafeFlagValue(label, val string) error {
	val = strings.TrimSpace(val)
	if val == "" {
		return nil
	}
	if strings.HasPrefix(val, "-") || strings.ContainsAny(val, "\r\n\x00 \t") {
		return fmt.Errorf("参数 %s 含非法前缀或空白字符", label)
	}
	return nil
}

func generateTaskID(agent string) string {
	var rnd [6]byte
	_, _ = rand.Read(rnd[:])
	return fmt.Sprintf("mesh-%s-%d-%s", agent, time.Now().Unix(), hex.EncodeToString(rnd[:]))
}

func (m *Manager) createUniqueTaskDir(agent string) (string, string, error) {
	if err := os.MkdirAll(m.TasksDir(), 0o700); err != nil {
		return "", "", err
	}
	for i := 0; i < 8; i++ {
		id := generateTaskID(agent)
		dir, err := m.taskDirSafe(id)
		if err != nil {
			return "", "", err
		}
		if err := os.Mkdir(dir, 0o700); err == nil {
			return id, dir, nil
		} else if !os.IsExist(err) {
			return "", "", err
		}
	}
	return "", "", fmt.Errorf("无法创建唯一任务目录")
}

func (m *Manager) startTask(parentCtx context.Context, req RunRequest) (TaskRecord, *runningTask, error) {
	toolID, err := NormalizeAgent(req.Agent)
	if err != nil {
		return TaskRecord{}, nil, err
	}
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		return TaskRecord{}, nil, fmt.Errorf("prompt 不能为空")
	}
	if err := validateSafeFlagValue("model", req.Model); err != nil {
		return TaskRecord{}, nil, err
	}
	if err := validateSafeFlagValue("conversation_id", req.ConversationID); err != nil {
		return TaskRecord{}, nil, err
	}
	if err := validateSafeFlagValue("session_key", req.SessionKey); err != nil {
		return TaskRecord{}, nil, err
	}

	var curHop, maxHop int
	var curChain string
	if req.HasParentHop || strings.TrimSpace(req.ParentChain) != "" {
		curHop = req.ParentHop
		if curHop < 0 {
			curHop = 0
		}
		maxHop = req.ParentMaxHop
		if maxHop <= 0 {
			maxHop = DefaultMaxHop
		}
		if maxHop > MaxAllowedHop {
			maxHop = MaxAllowedHop
		}
		curChain = strings.TrimSpace(req.ParentChain)
		if curChain == "" {
			curChain = strings.TrimSpace(req.Caller)
		}
	} else {
		curHop, maxHop, curChain = currentHopContext(req.Caller)
	}
	nextHop, nextChain, err := ValidateHopAndChain(string(toolID), req.AllowRepeat, curHop, maxHop, curChain)
	if err != nil {
		return TaskRecord{}, nil, err
	}

	// Fail closed on config read errors so corrupted config never escalates to highest-permission flags.
	autoApprove := false
	failoverOn := true
	cwd := strings.TrimSpace(req.Cwd)
	if cfg, cerr := config.Load(m.homeDir); cerr == nil {
		autoApprove = config.BoolOr(cfg.CLIAutoApprove, true)
		failoverOn = config.BoolOr(cfg.AgyAutoFailover, true)
		if cwd == "" && strings.TrimSpace(cfg.WorkspaceDir) != "" {
			cwd = cfg.WorkspaceDir
		}
	}
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	if info, serr := os.Stat(cwd); serr != nil || !info.IsDir() {
		return TaskRecord{}, nil, fmt.Errorf("无效工作目录 %q", cwd)
	}
	if req.ParentSessionRoot != "" {
		if _, cerr := validateMCPCwd(cwd, req.ParentSessionRoot); cerr != nil {
			return TaskRecord{}, nil, cerr
		}
	}

	// Pre-flight check for git repo before queueing (zero checkout yet; full worktree creation runs AFTER slot acquisition).
	if req.Worktree {
		if err := verifyGitRepo(cwd); err != nil {
			return TaskRecord{}, nil, fmt.Errorf("请求启用 git worktree 隔离，但目标目录不是有效 git 仓库（已中止执行以防修改原工作区）: %w", err)
		}
	}

	baseTool := clitools.BaseTool(toolID)
	st := clitools.DetectOne(baseTool, m.userHome, true)
	if !st.Installed || st.BinaryPath == "" {
		return TaskRecord{}, nil, fmt.Errorf("本机未检测到 %s，请先在 MCore 安装", baseTool)
	}

	// account is the isolated account lane this task runs on (primary or any initialized extra slot
	// across agy / claude / codex, with quota failover when enabled).
	account := toolID
	recordAccount := ""
	if clitools.IsMultiAccountBase(baseTool) {
		account, err = m.resolveAccount(toolID, failoverOn)
		if err != nil {
			return TaskRecord{}, nil, err
		}
		if len(clitools.ListAccounts(m.homeDir, baseTool)) > 1 || clitools.IsExtraAccount(account) {
			recordAccount = string(account)
		}
	}

	taskID, tDir, err := m.createUniqueTaskDir(string(toolID))
	if err != nil {
		return TaskRecord{}, nil, err
	}

	timeoutSec := req.TimeoutSec
	if timeoutSec <= 0 {
		timeoutSec = 300
	}
	if timeoutSec > 1800 {
		timeoutSec = 1800
	}
	mode := req.Mode
	if mode == "" {
		mode = "sync"
	}

	caller := strings.TrimSpace(req.Caller)
	if caller == "" {
		caller = strings.TrimSpace(os.Getenv(EnvCaller))
	}
	if caller == "" {
		caller = "coordinator"
	}

	sessionKey := strings.TrimSpace(req.SessionKey)
	if sessionKey == "" && req.ReuseSession {
		sessionKey = "default"
	}
	explicitConvID := strings.TrimSpace(req.ConversationID)
	// If automatic quota failover routed the request to the OTHER Antigravity account,
	// do not pass an explicit conversation_id that belonged to the original account.
	if account != toolID && explicitConvID != "" {
		explicitConvID = ""
		req.ConversationID = ""
	}
	bucketKey := makeSessionBucketKey(string(account), cwd, sessionKey, req.Model, autoApprove, nextHop, maxHop, nextChain)
	runCtx, cancel := context.WithTimeout(parentCtx, time.Duration(timeoutSec)*time.Second)

	// Atomically read account generation, look up any cached session, and register the active task
	// under one lock so EvictAccountRuntime can never slip between cache lookup and task registration.
	m.mu.Lock()
	initialGen := m.accountGen[bucketKey.agent]
	if req.ReuseSession && explicitConvID == "" && !req.Worktree {
		if ent, ok := m.sessionCache[bucketKey]; ok && time.Since(ent.LastUsed) <= sessionCacheTTL {
			req.ConversationID = ent.ConversationID
		}
	}
	rec := TaskRecord{
		ID:             taskID,
		Agent:          string(toolID),
		Account:        recordAccount,
		Caller:         caller,
		Chain:          nextChain,
		Hop:            nextHop,
		Mode:           mode,
		Cwd:            cwd,
		Prompt:         prompt,
		Status:         StatusQueued,
		SessionKey:     sessionKey,
		ConversationID: strings.TrimSpace(req.ConversationID),
		StartedAt:      time.Now().Format("2006-01-02 15:04:05"),
	}
	rt := &runningTask{
		cancel: cancel,
		done:   make(chan struct{}),
		rec:    rec,
	}
	m.active[taskID] = rt
	m.mu.Unlock()

	// Write durable spec.md + initial result.json
	spec := fmt.Sprintf("# MCore CLI Mesh Task %s\n\n- Agent: %s\n- Caller: %s\n- Chain: %s (hop %d/%d)\n- Cwd: %s\n- Worktree: %v\n- ReuseSession: %v (%s)\n- StartedAt: %s\n\n## Prompt\n\n%s\n",
		rec.ID, rec.Agent, rec.Caller, rec.Chain, rec.Hop, maxHop, rec.Cwd, req.Worktree, req.ReuseSession, sessionKey, rec.StartedAt, rec.Prompt)
	_ = os.WriteFile(filepath.Join(tDir, "spec.md"), []byte(spec), 0o600)
	m.saveTaskRecord(rec)
	m.notifyChange(true)

	go m.executeTask(runCtx, rt, baseTool, account, initialGen, failoverOn, st.BinaryPath, cwd, explicitConvID, bucketKey, req, autoApprove, nextHop, maxHop, nextChain)
	return rec, rt, nil
}

func verifyGitRepo(repoDir string) error {
	if _, err := exec.LookPath("git"); err != nil {
		return err
	}
	chk := exec.Command("git", "-C", repoDir, "rev-parse", "--is-inside-work-tree")
	hideSubprocess(chk)
	if out, err := chk.Output(); err != nil || strings.TrimSpace(string(out)) != "true" {
		return fmt.Errorf("not a git repository")
	}
	return nil
}

func (m *Manager) executeTask(
	ctx context.Context,
	rt *runningTask,
	toolID clitools.ToolID,
	account clitools.ToolID,
	initialGen uint64,
	failoverOn bool,
	binPath string,
	cwd string,
	explicitConvID string,
	bucketKey sessionBucketKey,
	req RunRequest,
	autoApprove bool,
	nextHop, maxHop int,
	nextChain string,
) {
	defer func() {
		rt.cancel()
		m.mu.Lock()
		delete(m.active, rt.rec.ID)
		m.mu.Unlock()
		close(rt.done)
		m.notifyChange(true)
	}()

	startTime := time.Now()
	tDir := m.TaskDir(rt.rec.ID)
	logPath := filepath.Join(tDir, "events.jsonl")

	// Acquire anti-abuse concurrency & pacing slot (respects ctx cancellation while queued).
	slotErr := m.acquireExecutionSlot(ctx, string(account), nextHop, func() {
		m.appendEvent(logPath, "queued", fmt.Sprintf("等待并发限流槽位 (agent=%s)", account))
		rt.recMu.Lock()
		rt.rec.Status = StatusQueued
		rt.rec.LastEvent = "排队中（并发限流保护）…"
		snap := rt.rec
		rt.recMu.Unlock()
		m.saveTaskRecordIfActive(rt, snap)
		m.notifyChange(true)
	})
	if slotErr != nil {
		rt.recMu.Lock()
		rec := rt.rec
		rec.FinishedAt = time.Now().Format("2006-01-02 15:04:05")
		rec.DurationMs = time.Since(startTime).Milliseconds()
		if ctx.Err() == context.Canceled {
			rec.Status = StatusCanceled
			rec.Error = "任务在排队期间已取消"
		} else {
			rec.Status = StatusFailed
			rec.Error = "等待并发槽位超时: " + slotErr.Error()
		}
		rec.ExitCode = -1
		rec.LastEvent = rec.Error
		rt.finalized = true
		rt.rec = rec
		rt.recMu.Unlock()
		m.saveTaskRecord(rec)
		m.appendEvent(logPath, "done", string(rec.Status))
		return
	}
	// The slot follows the account, so it is swapped when the task fails over to the other account.
	slotAccount := string(account)
	defer func() {
		if slotAccount != "" {
			m.releaseExecutionSlot(slotAccount)
		}
	}()

	// Re-verify workDir containment after queueing (prevents symlink swap while waiting in queue).
	workDir := cwd
	if req.ParentSessionRoot != "" {
		safeCwd, cerr := validateMCPCwd(cwd, req.ParentSessionRoot)
		if cerr != nil {
			rt.recMu.Lock()
			rec := rt.rec
			rec.Status = StatusFailed
			rec.Error = cerr.Error()
			rec.ExitCode = -1
			rec.FinishedAt = time.Now().Format("2006-01-02 15:04:05")
			rec.DurationMs = time.Since(startTime).Milliseconds()
			rec.LastEvent = rec.Error
			rt.finalized = true
			rt.rec = rec
			rt.recMu.Unlock()
			m.saveTaskRecord(rec)
			m.appendEvent(logPath, "done", string(rec.Status))
			return
		}
		workDir = safeCwd
		// Recompute bucketKey against final validated workDir so warm workers never cross workspaces.
		bucketKey = makeSessionBucketKey(string(account), workDir, req.SessionKey, req.Model, autoApprove, nextHop, maxHop, nextChain)
	}

	// Create git worktree AFTER acquiring execution slot so queued/canceled batches never leak disk checkouts.
	var wtBaseHead string
	if req.Worktree {
		createdPath, branch, baseHead, werr := m.createGitWorktree(workDir, rt.rec.ID)
		if werr != nil {
			rt.recMu.Lock()
			rec := rt.rec
			rec.Status = StatusFailed
			rec.Error = fmt.Sprintf("创建 git worktree 失败: %v", werr)
			rec.ExitCode = -1
			rec.FinishedAt = time.Now().Format("2006-01-02 15:04:05")
			rec.DurationMs = time.Since(startTime).Milliseconds()
			rec.LastEvent = rec.Error
			rt.finalized = true
			rt.rec = rec
			rt.recMu.Unlock()
			m.saveTaskRecord(rec)
			m.appendEvent(logPath, "done", string(rec.Status))
			return
		}
		workDir = createdPath
		wtBaseHead = baseHead
		rt.recMu.Lock()
		rt.rec.WorktreePath = createdPath
		rt.rec.WorktreeBranch = branch
		rt.recMu.Unlock()
	}

	// Transition cleanly from queued -> running.
	rt.recMu.Lock()
	rt.rec.Status = StatusRunning
	snapRunning := rt.rec
	rt.recMu.Unlock()
	m.saveTaskRecordIfActive(rt, snapRunning)
	m.notifyChange(true)

	m.mu.Lock()
	extraFn := m.extraEnvFn
	warmOn := m.warmEnabled
	m.mu.Unlock()
	var extraEnv []string
	if extraFn != nil {
		extraEnv = extraFn()
	}
	var subEnv []string
	var stdoutLines, stderrLines []string
	var capturedBytes int
	var lastFlush time.Time
	logCount := 1

	updateLive := func(kind, line string, forceSave bool) {
		m.appendEvent(logPath, kind, truncateString(line, 16*1024))
		readable := FormatStreamLine(kind, line)
		rt.recMu.Lock()
		if rt.finalized {
			rt.recMu.Unlock()
			return
		}
		logCount++
		if readable != "" {
			rt.rec.LastEvent = truncateString(readable, 240)
		}
		if cid := extractConvIDFromLine(line); cid != "" {
			rt.rec.ConversationID = cid
		}
		rt.rec.LogCount = logCount
		rt.rec.DurationMs = time.Since(startTime).Milliseconds()
		needSave := forceSave || time.Since(lastFlush) >= 300*time.Millisecond
		var snap TaskRecord
		if needSave {
			lastFlush = time.Now()
			snap = rt.rec
		}
		rt.recMu.Unlock()
		if needSave {
			m.saveTaskRecordIfActive(rt, snap)
			m.notifyChange(false)
		}
	}

	var usedWarm, warmIsErr, streamIsErr, quotaFailed bool
	var warmRawOut, warmRawErr, warmConvID string
	var rawOut, rawErr string
	var waitErr error
	runGen := initialGen
	originalPrompt := req.Prompt
	triedAccounts := map[clitools.ToolID]bool{account: true}
	// Automatic quota failover across all initialized isolated accounts of the same CLI
	// (e.g. agy -> agy2 -> agy3, claude -> claude2, codex -> codex2), capped at maxFailoverAttemptsHard.
	for attempt := 0; attempt < maxFailoverAttemptsHard; attempt++ {
		acctEnv := clitools.AccountEnv(account, m.homeDir, m.userHome)
		if len(acctEnv) == 0 {
			acctEnv = clitools.PrimaryAccountEnv(account, m.homeDir, m.userHome)
		}
		subEnv = applyEnvOverrides(
			buildMeshSubprocessEnv(m.homeDir, nextHop, maxHop, nextChain, string(account), extraEnv),
			acctEnv)
		rt.recMu.Lock()
		stdoutLines, stderrLines, capturedBytes = nil, nil, 0
		rt.recMu.Unlock()
		usedWarm, warmIsErr = false, false
		warmRawOut, warmRawErr, warmConvID = "", "", ""
		waitErr = nil

		// Fast path: Persistent bidirectional stream-json warm worker pool (claude) when reuse_session=true.
		// Never automatically retries after writing a prompt to a warm worker (prevents duplicate side effects).
		if warmOn && req.ReuseSession && !req.Worktree && supportsWarmStreamJSON(toolID) {
			w := m.acquireWarmWorker(bucketKey, explicitConvID)
			reusedExisting := w != nil
			if w == nil && explicitConvID == "" {
				spawned, serr := spawnWarmWorker(bucketKey, toolID, binPath, workDir, req, autoApprove, subEnv)
				if serr == nil {
					spawned.gen = runGen
					w = spawned
				} else {
					m.appendEvent(logPath, "stderr", "常驻流式进程启动回退至标准模式: "+serr.Error())
				}
			}
			if w != nil {
				usedWarm = true
				modeDesc := "常驻流式池(新建)"
				if reusedExisting {
					modeDesc = "常驻流式池(零冷启动复用)"
				}
				m.appendEvent(logPath, "start", fmt.Sprintf("%s [%s] (agent=%s, cwd=%s, pid=%d)", filepath.Base(binPath), modeDesc, toolID, workDir, w.pid))
				rt.recMu.Lock()
				rt.rec.PID = w.pid
				rt.rec.ProcessName = w.procName
				rt.rec.ProcessStartTime = w.procStart
				rt.rec.ExecutionPath = "warm-stream"
				rt.rec.LastEvent = fmt.Sprintf("⚡ %s (PID %d)，处理指令中…", modeDesc, w.pid)
				snapWarm := rt.rec
				rt.recMu.Unlock()
				m.saveTaskRecordIfActive(rt, snapWarm)
				m.notifyChange(true)

				warmRawOut, warmRawErr, warmConvID, warmIsErr, waitErr = w.runWarmTurn(ctx, req.Prompt, func(kind, line string) {
					updateLive(kind, line, false)
				})
				if waitErr != nil || warmIsErr || w.isDead() {
					m.retireWarmWorker(w)
				} else {
					m.returnWarmWorker(w)
				}
			}
		}

		if !usedWarm {
			execPath := "cold"
			if strings.TrimSpace(req.ConversationID) != "" {
				execPath = "resume"
			}
			rt.recMu.Lock()
			rt.rec.ExecutionPath = execPath
			rt.recMu.Unlock()

			args := buildHeadlessArgs(toolID, req, autoApprove)
			cmd := exec.Command(binPath, args...)
			cmd.Dir = workDir
			cmd.Env = subEnv
			hideSubprocess(cmd)

			m.appendEvent(logPath, "start", fmt.Sprintf("%s [%s] (agent=%s, cwd=%s, auto_approve=%v)", filepath.Base(binPath), execPath, toolID, workDir, autoApprove))

			stdoutPipe, outPipeErr := cmd.StdoutPipe()
			stderrPipe, errPipeErr := cmd.StderrPipe()
			if outPipeErr == nil && errPipeErr != nil && stdoutPipe != nil {
				_ = stdoutPipe.Close()
			}

			var startErr error
			if outPipeErr != nil {
				startErr = outPipeErr
			} else if errPipeErr != nil {
				startErr = errPipeErr
			} else {
				startErr = cmd.Start()
				if startErr != nil {
					if stdoutPipe != nil {
						_ = stdoutPipe.Close()
					}
					if stderrPipe != nil {
						_ = stderrPipe.Close()
					}
				}
			}

			if startErr == nil {
				rt.recMu.Lock()
				if cmd.Process != nil {
					rt.rec.PID = cmd.Process.Pid
					rt.rec.ProcessName = filepath.Base(binPath)
					rt.rec.ProcessStartTime = captureProcessStartTime(cmd.Process.Pid)
				}
				rt.rec.LastEvent = fmt.Sprintf("已启动 %s (PID %d)，等待输出…", filepath.Base(binPath), rt.rec.PID)
				snapStart := rt.rec
				rt.recMu.Unlock()
				m.saveTaskRecordIfActive(rt, snapStart)
				m.notifyChange(true)

				var pipeWG sync.WaitGroup
				readStream := func(r io.Reader, kind string, dst *[]string) {
					defer pipeWG.Done()
					br := bufio.NewReaderSize(r, 32*1024)
					for {
						line, rerr := readBoundedLine(br, maxStreamLineBytes)
						line = strings.TrimSpace(line)
						if line != "" {
							rt.recMu.Lock()
							if !rt.finalized && capturedBytes+len(line) <= maxCapturedStreamBytes {
								*dst = append(*dst, line)
								capturedBytes += len(line)
							}
							rt.recMu.Unlock()
							updateLive(kind, line, false)
						}
						if rerr != nil {
							break
						}
					}
				}
				pipeWG.Add(2)
				go readStream(stdoutPipe, "stdout", &stdoutLines)
				go readStream(stderrPipe, "stderr", &stderrLines)

				waitDone := make(chan error, 1)
				go func() {
					pipeWG.Wait()
					waitDone <- cmd.Wait()
				}()
				select {
				case waitErr = <-waitDone:
				case <-ctx.Done():
					killProcessTree(cmd)
					_ = stdoutPipe.Close()
					_ = stderrPipe.Close()
					select {
					case <-waitDone:
					case <-time.After(3 * time.Second):
					}
					waitErr = ctx.Err()
				}
			} else {
				waitErr = startErr
				updateLive("stderr", "启动失败: "+startErr.Error(), true)
			}
		}

		rt.recMu.Lock()
		if usedWarm {
			rawOut = warmRawOut
			rawErr = warmRawErr
		} else {
			rawOut = strings.Join(stdoutLines, "\n")
			rawErr = strings.Join(stderrLines, "\n")
		}
		prevConvID := rt.rec.ConversationID
		rt.recMu.Unlock()

		isMulti := clitools.IsMultiAccountBase(toolID)
		streamIsErr = (toolID == clitools.ToolAgy || toolID == clitools.ToolClaude) && !usedWarm && waitErr == nil && streamReportsError(rawOut)
		if !isMulti || ctx.Err() != nil || (waitErr == nil && !warmIsErr && !streamIsErr) {
			break
		}
		diag := rawErr + "\n" + tailString(rawOut, 16*1024)
		exhausted, resetIn := detectQuotaExhausted(diag)
		if !exhausted {
			if detectSignedOut(diag) {
				m.markAccountCooldown(account, signedOutCooldown, cooldownSignedOut)
			}
			break
		}
		quotaFailed = true
		m.markAccountCooldown(account, resetIn, cooldownQuota)
		if !failoverOn || attempt+1 >= maxFailoverAttemptsHard {
			updateLive("stderr", fmt.Sprintf("⚠ %s 额度已用尽（约 %s 后恢复），暂无可接手的 %s 账号", account, formatCooldown(resetIn), toolDisplayName(toolID)), true)
			break
		}
		other, ok := m.nextFailoverAccount(account, triedAccounts)
		if !ok {
			updateLive("stderr", fmt.Sprintf("⚠ %s 额度已用尽（约 %s 后恢复），暂无可接手的 %s 账号", account, formatCooldown(resetIn), toolDisplayName(toolID)), true)
			break
		}
		triedAccounts[other] = true
		updateLive("stderr", fmt.Sprintf("⚠ %s 额度已用尽（约 %s 后恢复），自动切换到 %s 重新执行", account, formatCooldown(resetIn), other), true)

		m.releaseExecutionSlot(slotAccount)
		slotAccount = ""
		if err := m.acquireExecutionSlot(ctx, string(other), nextHop, nil); err != nil {
			waitErr = err
			break
		}
		slotAccount = string(other)

		// The other account cannot resume this conversation (it lives in the first account's home),
		// so it starts fresh with a handoff note, or continues its own cached session for this bucket.
		req.Prompt = m.buildFailoverPrompt(originalPrompt, account, other, prevConvID)
		bucketKey = makeSessionBucketKey(string(other), workDir, req.SessionKey, req.Model, autoApprove, nextHop, maxHop, nextChain)
		explicitConvID = ""
		req.ConversationID = ""
		m.mu.Lock()
		runGen = m.accountGen[bucketKey.agent]
		if req.ReuseSession && !req.Worktree {
			if ent, ok := m.sessionCache[bucketKey]; ok && time.Since(ent.LastUsed) <= sessionCacheTTL {
				req.ConversationID = ent.ConversationID
			}
		}
		// Update rt.rec.Account under the same m.mu -> rt.recMu lock order as EvictAccountRuntime
		// so a concurrent eviction for the failover account can never miss this task.
		rt.recMu.Lock()
		rt.rec.Account = string(other)
		rt.rec.FailoverFrom = string(account)
		rt.rec.ConversationID = req.ConversationID
		rt.recMu.Unlock()
		m.mu.Unlock()
		quotaFailed = false
		account = other
	}

	rt.recMu.Lock()
	finalLogCount := logCount + 1
	rec := rt.rec
	rt.recMu.Unlock()

	summary, convID := ExtractStructuredOutput(toolID, rawOut, rawErr)
	if convID == "" && warmConvID != "" {
		convID = warmConvID
	}
	changed, changedErr := detectGitChangedFiles(workDir)

	rec.FinishedAt = time.Now().Format("2006-01-02 15:04:05")
	rec.DurationMs = time.Since(startTime).Milliseconds()
	rec.LogCount = finalLogCount
	rec.Summary = truncateString(summary, 6000)
	if convID != "" {
		rec.ConversationID = convID
	}
	rec.ChangedFiles = changed

	switch {
	case ctx.Err() == context.Canceled:
		rec.Status = StatusCanceled
		rec.Error = "任务已取消"
		rec.ExitCode = -1
	case ctx.Err() == context.DeadlineExceeded:
		rec.Status = StatusFailed
		rec.Error = "任务执行超时"
		rec.ExitCode = -1
	case waitErr != nil:
		rec.Status = StatusFailed
		rec.Error = waitErr.Error()
		if ee, ok := waitErr.(*exec.ExitError); ok {
			rec.ExitCode = ee.ExitCode()
		} else {
			rec.ExitCode = 1
		}
	case usedWarm && warmIsErr:
		rec.Status = StatusFailed
		if summary != "" {
			rec.Error = truncateString(summary, 300)
		} else {
			rec.Error = "常驻工作进程返回错误"
		}
		rec.ExitCode = 1
	case streamIsErr:
		rec.Status = StatusFailed
		if summary != "" {
			rec.Error = truncateString(summary, 300)
		} else {
			rec.Error = "CLI 返回错误状态"
		}
		rec.ExitCode = 1
	default:
		rec.Status = StatusCompleted
		rec.ExitCode = 0
		if !req.Worktree && rec.ConversationID != "" {
			m.storeSessionCacheIfGen(bucketKey, rec.ConversationID, runGen)
		}
	}
	// Self-heal stale persisted sessions (compare-and-delete, never on timeout/cancel so a transient
	// timeout or concurrent newer session ID is never wrongly evicted). A quota failure says nothing
	// about the session, so it is kept for when the account recovers.
	if rec.Status == StatusFailed && !quotaFailed && ctx.Err() == nil && explicitConvID == "" && strings.TrimSpace(req.ConversationID) != "" && !req.Worktree {
		m.evictSessionCache(bucketKey, req.ConversationID)
	}
	if rec.Summary != "" {
		rec.LastEvent = truncateString(strings.ReplaceAll(rec.Summary, "\n", " "), 240)
	} else if rec.Error != "" {
		rec.LastEvent = truncateString(rec.Error, 240)
	}

	// Automatically prune temporary git worktrees ONLY when status query (including ignored build outputs!)
	// succeeded with zero files AND zero new commits were made on the worktree branch.
	if rec.WorktreePath != "" && changedErr == nil && len(rec.ChangedFiles) == 0 && (rec.Status == StatusCanceled || rec.Status == StatusFailed) {
		if cleanAll, aerr := worktreeHasNoFilesAtAll(rec.WorktreePath); aerr == nil && cleanAll {
			if hasCommits, cerr := worktreeHasNewCommits(rec.WorktreePath, wtBaseHead); cerr == nil && !hasCommits {
				m.cleanupGitWorktree(rec.Cwd, rec.WorktreePath, rec.WorktreeBranch)
			}
		}
	}

	rt.recMu.Lock()
	rt.finalized = true
	rt.rec = rec
	rt.recMu.Unlock()
	m.saveTaskRecord(rec)
	m.appendEvent(logPath, "done", string(rec.Status))
}

func readBoundedLine(br *bufio.Reader, maxBytes int) (string, error) {
	var buf strings.Builder
	for {
		chunk, err := br.ReadSlice('\n')
		if len(chunk) > 0 && buf.Len() < maxBytes {
			rem := maxBytes - buf.Len()
			if len(chunk) > rem {
				buf.Write(chunk[:rem])
			} else {
				buf.Write(chunk)
			}
		}
		if err == bufio.ErrBufferFull {
			// Keep draining until newline without buffering beyond maxBytes.
			continue
		}
		return buf.String(), err
	}
}

func (m *Manager) saveTaskRecordIfActive(rt *runningTask, snap TaskRecord) {
	m.saveMu.Lock()
	defer m.saveMu.Unlock()
	rt.recMu.Lock()
	done := rt.finalized
	rt.recMu.Unlock()
	if done {
		return
	}
	m.saveTaskRecordLocked(snap)
}

func buildHeadlessArgs(id clitools.ToolID, req RunRequest, autoApprove bool) []string {
	switch id {
	case clitools.ToolAgy:
		args := []string{"-p", req.Prompt, "--output-format", "stream-json"}
		if autoApprove {
			args = append(args, "--dangerously-skip-permissions")
		}
		if cid := strings.TrimSpace(req.ConversationID); cid != "" {
			args = append(args, "--conversation", cid)
		}
		if model := strings.TrimSpace(req.Model); model != "" {
			args = append(args, "--model", model)
		}
		return args
	case clitools.ToolClaude:
		args := []string{"-p", req.Prompt, "--output-format", "stream-json", "--verbose"}
		if autoApprove {
			args = append(args, "--dangerously-skip-permissions")
		}
		if cid := strings.TrimSpace(req.ConversationID); cid != "" {
			args = append(args, "--resume", cid)
		}
		if model := strings.TrimSpace(req.Model); model != "" {
			args = append(args, "--model", model)
		}
		return args
	case clitools.ToolCodex:
		var args []string
		if cid := strings.TrimSpace(req.ConversationID); cid != "" {
			args = append(args, "exec", "resume", cid, "--json")
		} else {
			args = append(args, "exec", "--json")
		}
		if autoApprove {
			args = append(args, "--dangerously-bypass-approvals-and-sandbox")
		}
		if model := strings.TrimSpace(req.Model); model != "" {
			args = append(args, "-m", model)
		}
		args = append(args, "--", req.Prompt)
		return args
	default:
		return []string{req.Prompt}
	}
}

func buildMeshSubprocessEnv(homeDir string, nextHop, maxHop int, nextChain, selfAgent string, extraEnv []string) []string {
	env := append([]string(nil), os.Environ()...)
	sameKey := func(entry, key string) bool {
		k, _, ok := strings.Cut(entry, "=")
		if !ok {
			return false
		}
		if runtime.GOOS == "windows" {
			return strings.EqualFold(k, key)
		}
		return k == key
	}
	setKV := func(k, v string) {
		for i, e := range env {
			if sameKey(e, k) {
				env[i] = k + "=" + v
				return
			}
		}
		env = append(env, k+"="+v)
	}
	hasKey := func(k string) bool {
		for _, e := range env {
			if sameKey(e, k) {
				_, val, _ := strings.Cut(e, "=")
				return strings.TrimSpace(val) != ""
			}
		}
		return false
	}
	for _, kv := range extraEnv {
		if k, v, ok := strings.Cut(kv, "="); ok && strings.TrimSpace(k) != "" {
			setKV(k, v)
		}
	}
	// If running in standalone MCP child mode without proxy vars, inherit MCore's active local proxy
	// only when MCore's own config indicates LastConnected + loopback listener is up.
	if len(extraEnv) == 0 && !hasKey("HTTP_PROXY") && !hasKey("http_proxy") && strings.TrimSpace(homeDir) != "" {
		if cfg, err := config.Load(homeDir); err == nil && cfg.TerminalUseProxy && cfg.LastConnected {
			if addr := strings.TrimSpace(cfg.HTTPListen); addr != "" && isLoopbackHostPort(addr) {
				if conn, derr := net.DialTimeout("tcp", addr, 120*time.Millisecond); derr == nil {
					_ = conn.Close()
					httpURL := "http://" + addr
					setKV("HTTP_PROXY", httpURL)
					setKV("HTTPS_PROXY", httpURL)
					setKV("http_proxy", httpURL)
					setKV("https_proxy", httpURL)
					if sAddr := strings.TrimSpace(cfg.SOCKSListen); sAddr != "" && isLoopbackHostPort(sAddr) {
						setKV("ALL_PROXY", "socks5h://"+sAddr)
						setKV("all_proxy", "socks5h://"+sAddr)
					}
					noProxy := proxy.BuildNOProxy(cfg.ProxyDirectDomains)
					setKV("NO_PROXY", noProxy)
					setKV("no_proxy", noProxy)
				}
			}
		}
	}
	setKV(EnvHop, strconv.Itoa(nextHop))
	setKV(EnvMaxHop, strconv.Itoa(maxHop))
	setKV(EnvChain, nextChain)
	setKV(EnvCaller, selfAgent)
	setKV("AGY_CLI_DISABLE_AUTO_UPDATE", "1")
	return env
}

func isLoopbackHostPort(addr string) bool {
	host, _, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func extractConvIDFromLine(line string) string {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "{") {
		return ""
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(line), &obj); err != nil {
		return ""
	}
	flattenStreamEvent(obj)
	return firstString(obj, "conversation_id", "conversationId", "session_id", "sessionId", "thread_id")
}

// flattenStreamEvent lifts the payload of Antigravity's {"event":"result","result":{...}} envelope to
// the top level and exposes the event name as "type", so one set of key lookups covers every CLI.
func flattenStreamEvent(obj map[string]any) {
	ev, ok := obj["event"].(string)
	if !ok || ev == "" {
		return
	}
	if _, has := obj["type"]; !has {
		obj["type"] = ev
	}
	inner, ok := obj[ev].(map[string]any)
	if !ok {
		return
	}
	for k, v := range inner {
		if _, exists := obj[k]; !exists {
			obj[k] = v
		}
	}
}

// FormatStreamLine turns raw stdout/stderr/NDJSON event lines from agy, claude, or codex
// into concise human-readable progress text for live UI log viewing.
func FormatStreamLine(kind, msg string) string {
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return ""
	}
	if kind != "stdout" || !strings.HasPrefix(msg, "{") {
		return msg
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(msg), &obj); err != nil {
		return msg
	}
	flattenStreamEvent(obj)
	evType, _ := obj["type"].(string)
	if errTxt := firstString(obj, "error", "short_error"); errTxt != "" {
		return "错误: " + errTxt
	}
	if txt := firstString(obj, "text_delta"); txt != "" {
		return txt
	}
	if stepType := firstString(obj, "step_type"); stepType != "" {
		return strings.TrimSpace("[" + stepType + "] " + firstString(obj, "state"))
	}
	if txt := firstString(obj, "result", "response", "text", "output"); txt != "" {
		if evType != "" {
			return "[" + evType + "] " + txt
		}
		return txt
	}
	if delta, ok := obj["delta"].(map[string]any); ok {
		if txt := firstString(delta, "text", "thinking", "partial_json"); txt != "" {
			return txt
		}
	}
	if item, ok := obj["item"].(map[string]any); ok {
		if txt := firstString(item, "text", "content", "message", "command"); txt != "" {
			if itType, _ := item["type"].(string); itType != "" {
				return "[" + itType + "] " + txt
			}
			return txt
		}
	}
	if message, ok := obj["message"].(map[string]any); ok {
		if extracted := extractMessageContentText(message); extracted != "" {
			return extracted
		}
	}
	if toolName := firstString(obj, "tool_name", "tool", "name"); toolName != "" {
		if evType != "" {
			return fmt.Sprintf("[%s] 调用工具: %s", evType, toolName)
		}
		return "调用工具: " + toolName
	}
	if evType != "" {
		if status, _ := obj["status"].(string); status != "" {
			return fmt.Sprintf("[%s] %s", evType, status)
		}
		return "[" + evType + "]"
	}
	return msg
}

func extractMessageContentText(msg map[string]any) string {
	if s, ok := msg["content"].(string); ok && strings.TrimSpace(s) != "" {
		return strings.TrimSpace(s)
	}
	arr, ok := msg["content"].([]any)
	if !ok {
		return ""
	}
	var parts []string
	for _, el := range arr {
		m, ok := el.(map[string]any)
		if !ok {
			continue
		}
		if t := firstString(m, "text", "content"); t != "" {
			parts = append(parts, t)
		} else if name := firstString(m, "name"); name != "" {
			parts = append(parts, "调用工具: "+name)
		}
	}
	return strings.TrimSpace(strings.Join(parts, " "))
}

// ExtractStructuredOutput parses JSON / NDJSON output from agy, claude, or codex to extract a concise
// summary and optional conversation/session ID so the calling coordinator's context stays clean.
func ExtractStructuredOutput(tool clitools.ToolID, stdout, stderr string) (summary, convID string) {
	out := strings.TrimSpace(stdout)
	if out == "" {
		return strings.TrimSpace(stderr), ""
	}

	// 1. Try single JSON object (agy --output-format json / claude --output-format json)
	if strings.HasPrefix(out, "{") && !strings.Contains(out, "\n") {
		var obj map[string]any
		if err := json.Unmarshal([]byte(out), &obj); err == nil {
			flattenStreamEvent(obj)
			convID = firstString(obj, "conversation_id", "conversationId", "session_id", "sessionId", "thread_id")
			summary = firstString(obj, "result", "response", "text", "output", "message", "content")
			if summary == "" {
				if errMsg := firstString(obj, "error", "short_error"); errMsg != "" {
					summary = "错误: " + errMsg
				}
			}
			if summary != "" {
				return summary, convID
			}
		}
	}

	// 2. Scan NDJSON lines (agy/claude stream-json & codex exec --json)
	var lastText string
	var lastErr string
	var resultErr string
	var deltaBuf strings.Builder
	sc := bufio.NewScanner(strings.NewReader(out))
	sc.Buffer(make([]byte, 0, 16*1024), 2*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil {
			continue
		}
		flattenStreamEvent(obj)
		if id := firstString(obj, "conversation_id", "conversationId", "session_id", "sessionId", "thread_id"); id != "" {
			convID = id
		}
		if errMsg := firstString(obj, "error", "short_error"); errMsg != "" {
			lastErr = errMsg
			if obj["event"] == "result" {
				resultErr = errMsg
			}
		}
		if txt := firstString(obj, "result", "response", "text", "output"); txt != "" {
			lastText = txt
		}
		if txt, ok := obj["text_delta"].(string); ok {
			deltaBuf.WriteString(txt)
		}
		if delta, ok := obj["delta"].(map[string]any); ok {
			if txt := firstString(delta, "text"); txt != "" {
				deltaBuf.WriteString(txt)
			}
		}
		if message, ok := obj["message"].(map[string]any); ok {
			if txt := extractMessageContentText(message); txt != "" {
				lastText = txt
			}
		}
		// Codex exec --json emits {"type":"item.completed","item":{"type":"agent_message","text":"..."}}
		if item, ok := obj["item"].(map[string]any); ok {
			if txt := firstString(item, "text", "content", "message"); txt != "" {
				lastText = txt
			}
		}
	}
	if lastText != "" {
		return lastText, convID
	}
	// An end-of-turn error outranks whatever partial text was streamed before it.
	if resultErr != "" {
		return "错误: " + resultErr, convID
	}
	if deltaBuf.Len() > 0 {
		return strings.TrimSpace(deltaBuf.String()), convID
	}
	if lastErr != "" {
		return "错误: " + lastErr, convID
	}
	return out, convID
}

func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func (m *Manager) createGitWorktree(repoDir, taskID string) (string, string, string, error) {
	if _, err := exec.LookPath("git"); err != nil {
		return "", "", "", err
	}
	chk := exec.Command("git", "-C", repoDir, "rev-parse", "--is-inside-work-tree")
	hideSubprocess(chk)
	if out, err := chk.Output(); err != nil || strings.TrimSpace(string(out)) != "true" {
		return "", "", "", fmt.Errorf("not a git repository")
	}
	headCmd := exec.Command("git", "-C", repoDir, "rev-parse", "HEAD")
	hideSubprocess(headCmd)
	headOut, err := headCmd.Output()
	if err != nil {
		return "", "", "", fmt.Errorf("failed to resolve base HEAD: %w", err)
	}
	baseHead := strings.TrimSpace(string(headOut))
	if err := os.MkdirAll(m.WorktreesDir(), 0o700); err != nil {
		return "", "", "", err
	}
	wtPath := filepath.Join(m.WorktreesDir(), taskID)
	branch := "mcore-" + taskID
	cmd := exec.Command("git", "-C", repoDir, "worktree", "add", "-b", branch, wtPath, "HEAD")
	hideSubprocess(cmd)
	if err := cmd.Run(); err != nil {
		return "", "", "", err
	}
	return wtPath, branch, baseHead, nil
}

func detectGitChangedFiles(dir string) ([]string, error) {
	if _, err := exec.LookPath("git"); err != nil {
		return nil, err
	}
	cmd := exec.Command("git", "-C", dir, "status", "--short")
	hideSubprocess(cmd)
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	var files []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		line = strings.TrimSpace(line)
		if len(line) < 3 {
			continue
		}
		f := strings.TrimSpace(line[2:])
		if f != "" {
			files = append(files, f)
		}
	}
	if len(files) > 50 {
		files = files[:50]
	}
	return files, nil
}

func worktreeHasNoFilesAtAll(wtPath string) (bool, error) {
	if _, err := exec.LookPath("git"); err != nil {
		return false, err
	}
	cmd := exec.Command("git", "-C", wtPath, "status", "--short", "--ignored=traditional")
	hideSubprocess(cmd)
	out, err := cmd.Output()
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(string(out)) == "", nil
}

func worktreeHasNewCommits(wtPath, baseHead string) (bool, error) {
	if strings.TrimSpace(wtPath) == "" || strings.TrimSpace(baseHead) == "" {
		return true, fmt.Errorf("missing base head")
	}
	cmd := exec.Command("git", "-C", wtPath, "rev-list", "--count", baseHead+"..HEAD")
	hideSubprocess(cmd)
	out, err := cmd.Output()
	if err != nil {
		return true, err
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		return true, err
	}
	return n > 0, nil
}

func (m *Manager) cleanupGitWorktree(repoDir, wtPath, branch string) {
	if strings.TrimSpace(wtPath) == "" {
		return
	}
	if _, err := exec.LookPath("git"); err == nil && strings.TrimSpace(repoDir) != "" {
		rm := exec.Command("git", "-C", repoDir, "worktree", "remove", wtPath)
		hideSubprocess(rm)
		if rm.Run() == nil && strings.TrimSpace(branch) != "" {
			bd := exec.Command("git", "-C", repoDir, "branch", "-d", branch)
			hideSubprocess(bd)
			_ = bd.Run()
		}
	}
}

func (m *Manager) saveTaskRecord(rec TaskRecord) {
	m.saveMu.Lock()
	defer m.saveMu.Unlock()
	m.saveTaskRecordLocked(rec)
}

func (m *Manager) saveTaskRecordLocked(rec TaskRecord) {
	dir, err := m.taskDirSafe(rec.ID)
	if err != nil {
		return
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return
	}
	_ = fsutil.WriteFileAtomic(filepath.Join(dir, "result.json"), data, 0o600)
}

func (m *Manager) appendEvent(path, kind, msg string) {
	m.logMu.Lock()
	defer m.logMu.Unlock()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	line, _ := json.Marshal(map[string]string{
		"ts":   time.Now().Format(time.RFC3339),
		"type": kind,
		"msg":  msg,
	})
	_, _ = f.Write(append(line, '\n'))
}

func truncateString(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxRunes]) + "\n...(已截断)"
}
