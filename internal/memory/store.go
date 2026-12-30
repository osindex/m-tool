package memory

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"mcore/internal/config"
	"mcore/internal/fsutil"
)

const (
	cardsFilename    = "cards.json"
	manifestFilename = "manifest.json"
	convsDirname     = "convs"
	lockFilename     = ".memory.lock"
	staleLockAge     = 30 * time.Second
)

type fileCursor struct {
	MtimeNano int64  `json:"mtime_nano"`
	Size      int64  `json:"size"`
	ConvID    string `json:"conv_id"`
}

type diskManifest struct {
	Version    int                            `json:"version"`
	FileCursor map[string]fileCursor          `json:"file_cursor,omitempty"`
	Summaries  map[string]ConversationSummary `json:"summaries,omitempty"`
}

// Engine manages MCore's pure-Go local-first unified memory hub (structured cards + multi-source conversations + BM25 search).
// Fixed lock order: saveMu -> mu (never reversed). All mutating transactions acquire saveMu before mutating state and writing disk.
type Engine struct {
	homeDir  string
	userHome string

	saveMu     sync.Mutex
	vaultGitMu sync.Mutex
	mu         sync.RWMutex

	cards            map[string]MemoryCard
	convs            map[string]ConversationRecord
	corruptSummaries map[string]ConversationSummary // preserved across manifest saves so unreadable/corrupt convs are never silently dropped
	fileCursor       map[string]fileCursor
	pendingEvictions []string            // evicted conv IDs deleted ONLY after manifest.json commits durably
	manifestDirty    bool                // true if a previous batch manifest commit failed and must be retried
	docs             map[string]indexDoc // key: "card:<id>" or "conv:<id>"
	lastSync         int64
	cardsMtimeNano   int64
	cardsSize        int64
	manMtimeNano     int64
	manSize          int64
	cardsLoadErr     error // non-nil blocks destructive overwrites of a corrupted/oversized cards.json
	manifestLoadErr  error // non-nil blocks destructive overwrites of a corrupted/oversized manifest.json
}

// NewEngine initializes the unified local memory engine anchored at <homeDir>/memory/.
func NewEngine(homeDir, userHome string) *Engine {
	if strings.TrimSpace(homeDir) == "" {
		homeDir = config.DefaultHomeDir()
	}
	homeDir = CanonicalWorkspace(homeDir)
	if strings.TrimSpace(userHome) == "" {
		userHome, _ = os.UserHomeDir()
	}
	e := &Engine{
		homeDir:          homeDir,
		userHome:         userHome,
		cards:            make(map[string]MemoryCard),
		convs:            make(map[string]ConversationRecord),
		corruptSummaries: make(map[string]ConversationSummary),
		fileCursor:       make(map[string]fileCursor),
		docs:             make(map[string]indexDoc),
	}
	e.loadFromDiskLocked()
	return e
}

// ValidationError marks invalid client input (mapped to HTTP 400 in WebSyncServer),
// distinguishing it from transient persistence/storage errors (HTTP 500).
type ValidationError struct {
	Msg string
}

func (e ValidationError) Error() string { return e.Msg }

// MemoryDir returns <homeDir>/memory.
func (e *Engine) MemoryDir() string {
	return filepath.Join(e.homeDir, "memory")
}

// ValidateRecordID checks that id is a safe single-component identifier without traversal characters.
func ValidateRecordID(id string) error {
	id = strings.TrimSpace(id)
	if len(id) < 2 || len(id) > 120 {
		return fmt.Errorf("无效记忆 ID 长度")
	}
	if strings.Contains(id, "..") || strings.ContainsAny(id, `/\:*?"<>| `) {
		return fmt.Errorf("记忆 ID 包含非法字符")
	}
	if id[0] == '.' || id[0] == '-' {
		return fmt.Errorf("记忆 ID 不能以 '.' 或 '-' 开头")
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.'
		if !ok {
			return fmt.Errorf("记忆 ID 含不支持字符 %q", c)
		}
	}
	return nil
}

// CanonicalWorkspace normalizes a workspace directory path consistently across platforms:
// strips Windows \\?\ prefixes, uppercases Windows drive letters, and resolves symlinks/8.3 short paths
// (falling back to resolving the deepest existing ancestor when leaf components do not exist yet).
func CanonicalWorkspace(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if runtime.GOOS == "windows" {
		if strings.HasPrefix(p, `\\?\UNC\`) {
			p = `\\` + p[len(`\\?\UNC\`):]
		} else if strings.HasPrefix(p, `\\?\`) {
			p = p[len(`\\?\`):]
		}
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}
	resolved := resolveDeepestExistingSymlinks(abs)
	resolved = filepath.Clean(resolved)
	if runtime.GOOS == "windows" && len(resolved) >= 2 && resolved[1] == ':' && resolved[0] >= 'a' && resolved[0] <= 'z' {
		resolved = strings.ToUpper(resolved[:1]) + resolved[1:]
	}
	return resolved
}

func resolveDeepestExistingSymlinks(abs string) string {
	if realP, err := filepath.EvalSymlinks(abs); err == nil {
		return realP
	}
	// Walk up until an existing ancestor is found, resolve symlinks/short-names there, then re-join tail.
	cur := abs
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if realAnc, err := filepath.EvalSymlinks(cur); err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				realAnc = filepath.Join(realAnc, tail[i])
			}
			return realAnc
		}
	}
}

// IsPathWithinRoot reports whether target resolves inside root (symlink-safe, Windows case-insensitive).
func IsPathWithinRoot(target, root string) bool {
	return isCanonicalWithin(CanonicalWorkspace(target), CanonicalWorkspace(root))
}

// isCanonicalWithin compares two ALREADY-canonicalized workspace paths with zero filesystem syscalls,
// making hot loops in Search/Timeline/List fast even with 1,200+ indexed documents.
func isCanonicalWithin(target, root string) bool {
	if target == "" || root == "" {
		return false
	}
	if runtime.GOOS == "windows" {
		lowT := strings.ToLower(target)
		lowR := strings.ToLower(root)
		if lowT == lowR {
			return true
		}
		if !strings.HasSuffix(lowR, string(filepath.Separator)) {
			lowR += string(filepath.Separator)
		}
		return strings.HasPrefix(lowT, lowR)
	}
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel))
}

// SanitizeHTTPURL ensures rawU is either empty or a strict http/https URL with non-empty host.
func SanitizeHTTPURL(rawU string) (string, error) {
	rawU = strings.TrimSpace(rawU)
	if rawU == "" {
		return "", nil
	}
	u, err := url.Parse(rawU)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("无效网页 URL（仅允许 http/https）")
	}
	return u.String(), nil
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func deterministicID(prefix, key string) string {
	sum := sha256.Sum256([]byte(key))
	return prefix + "-" + hex.EncodeToString(sum[:8])
}

func normalizePathKeyForID(p string) string {
	c := CanonicalWorkspace(p)
	if runtime.GOOS == "windows" {
		return strings.ToLower(c)
	}
	return c
}

// externalConvID generates one canonical conversation ID shared across Chrome WebSync and JSON imports.
func externalConvID(src, extID, cleanURL, title string) string {
	extID = strings.TrimSpace(extID)
	if extID != "" {
		return deterministicID(src, src+"|"+extID)
	}
	if cleanURL != "" {
		return deterministicID(src, src+"|"+cleanURL)
	}
	return deterministicID(src, src+"|"+strings.TrimSpace(title))
}

func truncateRunes(s string, max int) string {
	s = strings.TrimSpace(s)
	if max <= 0 {
		return s
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

func computeConvHash(title string, turns []Turn) string {
	h := sha256.New()
	_, _ = io.WriteString(h, title)
	for _, t := range turns {
		_, _ = io.WriteString(h, "\x00")
		_, _ = io.WriteString(h, t.Role)
		_, _ = io.WriteString(h, "\x01")
		_, _ = io.WriteString(h, t.Text)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func cardToIndexDoc(c MemoryCard) indexDoc {
	c.Status = NormalizeCardStatus(c.Status)
	if c.ContentSHA256 == "" {
		c.ContentSHA256 = ComputeCardSHA256(c)
	}
	return buildIndexDoc(indexDoc{
		key:           "card:" + c.ID,
		kind:          "card",
		id:            c.ID,
		source:        "card",
		category:      c.Category,
		status:        c.Status,
		scope:         c.Scope,
		title:         c.Title,
		body:          c.Content,
		workspace:     c.Workspace,
		vaultPath:     c.VaultPath,
		contentSHA256: c.ContentSHA256,
		tags:          c.Tags,
		pinned:        c.Pinned,
		mcpVisible:    c.MCPVisible,
		updatedAt:     c.UpdatedAt,
	})
}

func convToIndexDoc(c ConversationRecord) indexDoc {
	var sb strings.Builder
	for _, t := range c.Turns {
		if sb.Len() > 0 {
			sb.WriteByte('\n')
		}
		sb.WriteString(t.Text)
	}
	scope := ScopeWorkspace
	if c.Workspace == "" {
		scope = ScopeGlobal
	}
	return buildIndexDoc(indexDoc{
		key:        "conv:" + c.ID,
		kind:       "conversation",
		id:         c.ID,
		source:     c.Source,
		scope:      scope,
		title:      c.Title,
		body:       sb.String(),
		workspace:  c.Workspace,
		sourceURL:  c.SourceURL,
		mcpVisible: c.MCPVisible,
		updatedAt:  c.UpdatedAt,
	})
}

func convSummary(c ConversationRecord) ConversationSummary {
	preview := ""
	for i := len(c.Turns) - 1; i >= 0; i-- {
		if txt := strings.TrimSpace(c.Turns[i].Text); txt != "" {
			preview = truncateRunes(strings.Join(strings.Fields(txt), " "), 120)
			break
		}
	}
	return ConversationSummary{
		ID:         c.ID,
		Source:     c.Source,
		Title:      c.Title,
		Workspace:  c.Workspace,
		SourceURL:  c.SourceURL,
		TurnCount:  len(c.Turns),
		Preview:    preview,
		MCPVisible: c.MCPVisible,
		UpdatedAt:  c.UpdatedAt,
	}
}

func readBoundedRegularFile(root *os.Root, relPath string, maxBytes int64) ([]byte, bool, error) {
	f, err := root.Open(relPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, true, err
	}
	if !info.Mode().IsRegular() {
		return nil, true, fmt.Errorf("%s 不是普通文件", relPath)
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, true, err
	}
	if int64(len(raw)) > maxBytes {
		return nil, true, fmt.Errorf("%s 超过最大允许大小 (%d bytes)", relPath, maxBytes)
	}
	return raw, true, nil
}

func (e *Engine) loadFromDiskLocked() {
	e.loadCardsFromDiskLocked()
	e.loadManifestFromDiskLocked()
}

func (e *Engine) loadCardsFromDiskLocked() {
	root, err := os.OpenRoot(e.homeDir)
	if err != nil {
		return
	}
	defer root.Close()

	if info, serr := os.Lstat(filepath.Join(e.MemoryDir(), cardsFilename)); serr == nil && info.Mode().IsRegular() {
		e.cardsMtimeNano = info.ModTime().UnixNano()
		e.cardsSize = info.Size()
	} else {
		e.cardsMtimeNano = 0
		e.cardsSize = 0
	}
	rawCards, exists, err := readBoundedRegularFile(root, filepath.Join("memory", cardsFilename), maxCardsFileBytes)
	if err != nil {
		e.cardsLoadErr = fmt.Errorf("加载 cards.json 失败（已阻止覆盖以保护原数据）: %w", err)
		return
	}
	if !exists {
		e.cardsLoadErr = nil
		e.cards = make(map[string]MemoryCard)
		for k := range e.docs {
			if strings.HasPrefix(k, "card:") {
				delete(e.docs, k)
			}
		}
		return
	}
	if len(strings.TrimSpace(string(rawCards))) == 0 {
		e.cardsLoadErr = nil
		return
	}
	var cards []MemoryCard
	if uerr := json.Unmarshal(rawCards, &cards); uerr != nil {
		e.cardsLoadErr = fmt.Errorf("解析 cards.json 失败（已阻止覆盖以保护原数据）: %w", uerr)
		return
	}
	e.cardsLoadErr = nil
	e.cards = make(map[string]MemoryCard, len(cards))
	for k := range e.docs {
		if strings.HasPrefix(k, "card:") {
			delete(e.docs, k)
		}
	}
	for _, c := range cards {
		if ValidateRecordID(c.ID) != nil {
			continue
		}
		c.Workspace = CanonicalWorkspace(c.Workspace)
		c.Status = NormalizeCardStatus(c.Status)
		if c.Revision <= 0 {
			c.Revision = 1
		}
		if c.ContentSHA256 == "" {
			c.ContentSHA256 = ComputeCardSHA256(c)
		}
		if c.VaultPath == "" {
			c.VaultPath = cardVaultRelPath(c)
		}
		e.cards[c.ID] = c
		e.docs["card:"+c.ID] = cardToIndexDoc(c)
	}
}

func (e *Engine) loadManifestFromDiskLocked() {
	root, err := os.OpenRoot(e.homeDir)
	if err != nil {
		return
	}
	defer root.Close()

	if info, serr := os.Lstat(filepath.Join(e.MemoryDir(), manifestFilename)); serr == nil && info.Mode().IsRegular() {
		e.manMtimeNano = info.ModTime().UnixNano()
		e.manSize = info.Size()
	} else {
		e.manMtimeNano = 0
		e.manSize = 0
	}
	rawMan, mExists, merr := readBoundedRegularFile(root, filepath.Join("memory", manifestFilename), maxManifestFileBytes)
	if merr != nil {
		e.manifestLoadErr = fmt.Errorf("加载 manifest.json 失败（已阻止覆盖以保护原数据）: %w", merr)
		return
	}
	var man diskManifest
	if mExists && len(strings.TrimSpace(string(rawMan))) > 0 {
		if uerr := json.Unmarshal(rawMan, &man); uerr != nil {
			e.manifestLoadErr = fmt.Errorf("解析 manifest.json 失败（已阻止覆盖以保护原数据）: %w", uerr)
			return
		}
	}
	e.manifestLoadErr = nil
	e.convs = make(map[string]ConversationRecord, len(man.Summaries))
	e.corruptSummaries = make(map[string]ConversationSummary)
	for k := range e.docs {
		if strings.HasPrefix(k, "conv:") {
			delete(e.docs, k)
		}
	}
	if man.FileCursor != nil {
		e.fileCursor = man.FileCursor
	} else {
		e.fileCursor = make(map[string]fileCursor)
	}
	for id, sum := range man.Summaries {
		if ValidateRecordID(id) != nil {
			continue
		}
		rawConv, cExists, cerr := readBoundedRegularFile(root, filepath.Join("memory", convsDirname, id+".json"), maxConvFileBytes)
		if cerr != nil {
			// Preserve summary of unreadable/oversized conv so subsequent manifest commits never discard it.
			e.corruptSummaries[id] = sum
			continue
		}
		if !cExists {
			continue
		}
		if len(rawConv) == 0 {
			e.corruptSummaries[id] = sum
			continue
		}
		var rec ConversationRecord
		if json.Unmarshal(rawConv, &rec) == nil && ValidateRecordID(rec.ID) == nil && rec.ID == id {
			rec.Workspace = CanonicalWorkspace(rec.Workspace)
			e.convs[rec.ID] = rec
			e.docs["conv:"+rec.ID] = convToIndexDoc(rec)
		} else {
			e.corruptSummaries[id] = sum
		}
	}
}

// ReloadIfChanged reloads cards/manifest from disk when modified externally (e.g. by desktop GUI or standalone MCP).
func (e *Engine) ReloadIfChanged() {
	e.saveMu.Lock()
	defer e.saveMu.Unlock()
	e.reloadCardsIfChangedLocked()
	e.reloadManifestIfChangedLocked()
}

func (e *Engine) reloadCardsIfChangedLocked() {
	p := filepath.Join(e.MemoryDir(), cardsFilename)
	var mtime, size int64
	if info, err := os.Lstat(p); err == nil && info.Mode().IsRegular() {
		mtime = info.ModTime().UnixNano()
		size = info.Size()
	}
	if mtime == e.cardsMtimeNano && size == e.cardsSize {
		return
	}
	e.mu.Lock()
	e.loadCardsFromDiskLocked()
	e.mu.Unlock()
}

func (e *Engine) reloadManifestIfChangedLocked() {
	p := filepath.Join(e.MemoryDir(), manifestFilename)
	var mtime, size int64
	if info, err := os.Lstat(p); err == nil && info.Mode().IsRegular() {
		mtime = info.ModTime().UnixNano()
		size = info.Size()
	}
	if mtime == e.manMtimeNano && size == e.manSize {
		return
	}
	e.mu.Lock()
	e.loadManifestFromDiskLocked()
	e.mu.Unlock()
}

func (e *Engine) ensureSafeMemoryDirLocked() (string, error) {
	memDir := e.MemoryDir()
	if info, err := os.Lstat(memDir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", fmt.Errorf("memory 目录不安全（检测到符号链接或非目录）")
		}
	} else if !os.IsNotExist(err) {
		return "", err
	}
	if err := os.MkdirAll(memDir, 0o700); err != nil {
		return "", err
	}
	convsDir := filepath.Join(memDir, convsDirname)
	if info, err := os.Lstat(convsDir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", fmt.Errorf("memory/convs 目录不安全（检测到符号链接或非目录）")
		}
	} else if !os.IsNotExist(err) {
		return "", err
	}
	if err := os.MkdirAll(convsDir, 0o700); err != nil {
		return "", err
	}
	return memDir, nil
}

// acquireInterprocessLockLocked coordinates cross-process writes (e.g. standalone MCP processes)
// via an exclusive O_CREATE|O_EXCL lockfile inside <homeDir>/memory/ with stale-lock recovery.
func (e *Engine) acquireInterprocessLockLocked(memDir string) (func(), error) {
	lockPath := filepath.Join(memDir, lockFilename)
	deadline := time.Now().Add(5 * time.Second)
	for {
		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_, _ = fmt.Fprintf(f, "%d\n", os.Getpid())
			_ = f.Close()
			return func() { _ = os.Remove(lockPath) }, nil
		}
		if info, serr := os.Lstat(lockPath); serr == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				return nil, fmt.Errorf("memory 锁文件路径不安全")
			}
			if time.Since(info.ModTime()) > staleLockAge {
				_ = os.Remove(lockPath)
				continue
			}
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("等待记忆库写入锁超时")
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func (e *Engine) persistCardsLocked(memDir string) error {
	if e.cardsLoadErr != nil {
		return e.cardsLoadErr
	}
	e.mu.RLock()
	list := make([]MemoryCard, 0, len(e.cards))
	for _, c := range e.cards {
		list = append(list, c)
	}
	e.mu.RUnlock()

	sort.Slice(list, func(i, j int) bool {
		if list[i].Pinned != list[j].Pinned {
			return list[i].Pinned
		}
		if list[i].UpdatedAt != list[j].UpdatedAt {
			return list[i].UpdatedAt > list[j].UpdatedAt
		}
		return list[i].ID < list[j].ID
	})
	raw, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	if int64(len(raw)) > maxCardsFileBytes {
		return fmt.Errorf("cards.json 体积超过上限 (%d bytes)", maxCardsFileBytes)
	}
	p := filepath.Join(memDir, cardsFilename)
	if err := fsutil.WriteSecretFileAtomic(p, raw, 0o600); err != nil {
		return err
	}
	if info, serr := os.Lstat(p); serr == nil && info.Mode().IsRegular() {
		e.cardsMtimeNano = info.ModTime().UnixNano()
		e.cardsSize = info.Size()
	}
	return nil
}

func (e *Engine) persistManifestLocked(memDir string) error {
	if e.manifestLoadErr != nil {
		return e.manifestLoadErr
	}
	e.mu.RLock()
	man := diskManifest{
		Version:    1,
		FileCursor: make(map[string]fileCursor, len(e.fileCursor)),
		Summaries:  make(map[string]ConversationSummary, len(e.convs)+len(e.corruptSummaries)),
	}
	for k, v := range e.fileCursor {
		man.FileCursor[k] = v
	}
	for id, sum := range e.corruptSummaries {
		man.Summaries[id] = sum
	}
	for id, c := range e.convs {
		man.Summaries[id] = convSummary(c)
	}
	e.mu.RUnlock()

	rawMan, err := json.MarshalIndent(man, "", "  ")
	if err != nil {
		e.manifestDirty = true
		return err
	}
	if int64(len(rawMan)) > maxManifestFileBytes {
		e.manifestDirty = true
		return fmt.Errorf("manifest.json 体积超过上限 (%d bytes)", maxManifestFileBytes)
	}
	p := filepath.Join(memDir, manifestFilename)
	if err := fsutil.WriteSecretFileAtomic(p, rawMan, 0o600); err != nil {
		e.manifestDirty = true
		return err
	}
	e.manifestDirty = false
	if info, serr := os.Lstat(p); serr == nil && info.Mode().IsRegular() {
		e.manMtimeNano = info.ModTime().UnixNano()
		e.manSize = info.Size()
	}
	// Delete evicted conversation files ONLY AFTER manifest.json has durably committed!
	if len(e.pendingEvictions) > 0 {
		toDel := e.pendingEvictions
		e.pendingEvictions = nil
		for _, delID := range toDel {
			e.mu.RLock()
			_, stillLive := e.convs[delID]
			e.mu.RUnlock()
			if !stillLive {
				_ = e.removeConvFileLocked(memDir, delID)
			}
		}
	}
	return nil
}

func (e *Engine) persistConvFileLocked(memDir string, rec ConversationRecord) error {
	if err := ValidateRecordID(rec.ID); err != nil {
		return err
	}
	rawConv, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	if int64(len(rawConv)) > maxConvFileBytes {
		return fmt.Errorf("对话文件体积超过上限 (%d bytes)", maxConvFileBytes)
	}
	return fsutil.WriteSecretFileAtomic(filepath.Join(memDir, convsDirname, rec.ID+".json"), rawConv, 0o600)
}

func (e *Engine) removeConvFileLocked(memDir, id string) error {
	if err := ValidateRecordID(id); err != nil {
		return err
	}
	err := os.Remove(filepath.Join(memDir, convsDirname, id+".json"))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// UpsertCard creates or updates a structured MemoryCard, updates BM25 index, syncs Markdown vault, and persists atomically.
func (e *Engine) UpsertCard(in MemoryCard) (MemoryCard, error) {
	out, err := e.SaveCardChecked(in, SaveCardOptions{})
	return out.Card, err
}

// UpsertCardCrossProcess reloads cards.json under an interprocess file lock before mutating,
// preventing concurrent standalone MCP processes from clobbering each other's writes.
func (e *Engine) UpsertCardCrossProcess(in MemoryCard) (MemoryCard, error) {
	out, err := e.SaveCardChecked(in, SaveCardOptions{CrossProcess: true})
	return out.Card, err
}

// FindSimilarCards detects existing active cards in the same scope/workspace that closely resemble
// a pending write (prewrite reconciliation, inspired by Mote).
func (e *Engine) FindSimilarCards(title, content, scope, workspace, excludeID string, limit int) []SimilarCardMatch {
	if limit <= 0 {
		limit = 3
	}
	e.mu.RLock()
	out := e.findSimilarCardsLocked(title, content, scope, workspace, excludeID, limit, false)
	e.mu.RUnlock()
	return out
}

func (e *Engine) findSimilarCardsLocked(title, content, scope, workspace, excludeID string, limit int, forMCP bool) []SimilarCardMatch {
	queryToks := uniqueTokens(Tokenize(title + " " + truncateRunes(content, 240)))
	if len(queryToks) == 0 {
		return nil
	}
	qSet := make(map[string]bool, len(queryToks))
	for _, tk := range queryToks {
		qSet[tk] = true
	}
	ws := CanonicalWorkspace(workspace)
	lowTitle := strings.ToLower(strings.TrimSpace(title))

	var matches []SimilarCardMatch
	for _, c := range e.cards {
		if c.ID == excludeID || IsInactiveStatus(c.Status) {
			continue
		}
		if forMCP && !c.MCPVisible {
			continue
		}
		if scope == ScopeGlobal {
			if c.Scope != ScopeGlobal {
				continue
			}
		} else if forMCP {
			if c.Scope != ScopeGlobal && (ws == "" || !isCanonicalWithin(c.Workspace, ws)) {
				continue
			}
		} else if ws != "" && c.Scope != ScopeGlobal && !isCanonicalWithin(c.Workspace, ws) && !isCanonicalWithin(ws, c.Workspace) {
			continue
		}
		candToks := uniqueTokens(Tokenize(c.Title + " " + truncateRunes(c.Content, 240)))
		if len(candToks) == 0 {
			continue
		}
		inter := 0
		for _, tk := range candToks {
			if qSet[tk] {
				inter++
			}
		}
		union := len(qSet) + len(candToks) - inter
		sim := 0.0
		if union > 0 {
			sim = float64(inter) / float64(union)
		}
		if lowTitle != "" && strings.EqualFold(strings.TrimSpace(c.Title), lowTitle) {
			sim = 1.0
		}
		if sim >= 0.35 {
			sha := c.ContentSHA256
			if sha == "" {
				sha = ComputeCardSHA256(c)
			}
			matches = append(matches, SimilarCardMatch{
				ID:            c.ID,
				Title:         c.Title,
				Category:      c.Category,
				Status:        NormalizeCardStatus(c.Status),
				Scope:         c.Scope,
				ContentSHA256: sha,
				Similarity:    float64(int(sim*100)) / 100.0,
				Snippet:       makeSnippet(c.Content, title, 120),
			})
		}
	}
	sort.Slice(matches, func(i, j int) bool {
		if matches[i].Similarity != matches[j].Similarity {
			return matches[i].Similarity > matches[j].Similarity
		}
		return matches[i].ID < matches[j].ID
	})
	if len(matches) > limit {
		matches = matches[:limit]
	}
	return matches
}

// SaveCardChecked creates or updates a MemoryCard with optional CAS optimistic locking (ExpectedSHA256),
// prewrite deduplication hints (CheckDuplicates), lifecycle Status, monotonic Revision, and Markdown Vault sync.
func (e *Engine) SaveCardChecked(in MemoryCard, opts SaveCardOptions) (SaveCardOutcome, error) {
	in.Title = truncateRunes(in.Title, maxCardTitleRunes)
	in.Content = truncateRunes(in.Content, maxCardContentRunes)
	if in.Title == "" && in.Content == "" {
		return SaveCardOutcome{}, fmt.Errorf("记忆标题和内容不能同时为空")
	}
	if in.Title == "" {
		in.Title = truncateRunes(strings.Split(in.Content, "\n")[0], 64)
	}
	if in.Content == "" {
		in.Content = in.Title
	}
	rawCategory := strings.ToLower(strings.TrimSpace(in.Category))
	switch rawCategory {
	case CategoryRule, CategoryDecision, CategoryPreference, CategoryBugfix, CategoryCheckpoint:
		in.Category = rawCategory
	default:
		in.Category = CategoryDecision
	}
	rawStatus := strings.ToLower(strings.TrimSpace(in.Status))
	rawTagsNil := in.Tags == nil
	in.Status = NormalizeCardStatus(rawStatus)
	switch strings.ToLower(strings.TrimSpace(in.Scope)) {
	case ScopeGlobal:
		in.Scope = ScopeGlobal
		in.Workspace = ""
	default:
		in.Scope = ScopeWorkspace
		in.Workspace = CanonicalWorkspace(in.Workspace)
		if in.Workspace == "" {
			in.Scope = ScopeGlobal
		}
	}
	var cleanTags []string
	for _, t := range in.Tags {
		t = strings.TrimSpace(t)
		if t != "" && !slices.Contains(cleanTags, t) && len(cleanTags) < 12 {
			cleanTags = append(cleanTags, truncateRunes(t, 32))
		}
	}
	in.Tags = cleanTags
	isNewID := strings.TrimSpace(in.ID) == ""
	if isNewID {
		in.ID = fmt.Sprintf("mem-%d-%s", time.Now().UnixMilli(), randomHex(3))
	} else if err := ValidateRecordID(in.ID); err != nil {
		return SaveCardOutcome{}, err
	}
	if in.UpdatedAt <= 0 {
		in.UpdatedAt = time.Now().Unix()
	}
	if strings.TrimSpace(in.CreatedBy) == "" {
		in.CreatedBy = "user"
	}

	e.saveMu.Lock()
	defer e.saveMu.Unlock()
	memDir, err := e.ensureSafeMemoryDirLocked()
	if err != nil {
		return SaveCardOutcome{}, err
	}
	unlock, err := e.acquireInterprocessLockLocked(memDir)
	if err != nil {
		return SaveCardOutcome{}, err
	}
	defer unlock()
	if opts.CrossProcess {
		// Only reload cards.json under lock (never clobber manifest/fileCursor owned by SyncAllLocal).
		e.mu.Lock()
		e.loadCardsFromDiskLocked()
		e.mu.Unlock()
	} else {
		e.reloadCardsIfChangedLocked()
	}
	if e.cardsLoadErr != nil {
		return SaveCardOutcome{}, e.cardsLoadErr
	}

	e.mu.Lock()
	prevCard, hadPrev := e.cards[in.ID]

	// Revalidate live Markdown vault file before CAS & authorization checks so external Obsidian/editor
	// edits are respected and memory_get -> memory_save always compare against the same live hash.
	if hadPrev && prevCard.VaultPath != "" {
		if diskCard, ok := e.readLiveVaultCard(prevCard.ID, prevCard.VaultPath); ok {
			prevCard.Title = diskCard.Title
			prevCard.Content = diskCard.Content
			prevCard.Status = diskCard.Status
			prevCard.Category = diskCard.Category
			prevCard.Scope = diskCard.Scope
			prevCard.Workspace = diskCard.Workspace
			prevCard.Tags = diskCard.Tags
			prevCard.MCPVisible = diskCard.MCPVisible
			prevCard.ContentSHA256 = diskCard.ContentSHA256
		}
	}

	// Enforce strict MCP ownership, visibility, scope immutability, and mandatory CAS on updates.
	if opts.ForMCP && hadPrev {
		if !prevCard.MCPVisible {
			e.mu.Unlock()
			return SaveCardOutcome{}, fmt.Errorf("记忆卡片 %s 未对 MCP 开放，禁止修改", in.ID)
		}
		if prevCard.Scope == ScopeGlobal {
			if !opts.AllowGlobalWrite {
				e.mu.Unlock()
				return SaveCardOutcome{}, fmt.Errorf("后台子任务（HOP>=1）禁止修改 global 全局记忆卡片 %s", in.ID)
			}
			if in.Scope != ScopeGlobal {
				e.mu.Unlock()
				return SaveCardOutcome{}, fmt.Errorf("禁止将全局记忆卡片 %s 降级修改为 workspace 作用域（请显式传 scope=\"global\"）", in.ID)
			}
		} else {
			callerWS := CanonicalWorkspace(opts.CallerWorkspace)
			if callerWS == "" || !isCanonicalWithin(prevCard.Workspace, callerWS) {
				e.mu.Unlock()
				return SaveCardOutcome{}, fmt.Errorf("记忆卡片 %s 不属于当前工作区，禁止跨项目覆盖", in.ID)
			}
			if in.Scope != ScopeWorkspace {
				e.mu.Unlock()
				return SaveCardOutcome{}, fmt.Errorf("禁止通过 MCP 将项目记忆卡片 %s 跨作用域迁移至 global", in.ID)
			}
		}
		if strings.TrimSpace(opts.ExpectedSHA256) == "" {
			e.mu.Unlock()
			return SaveCardOutcome{}, fmt.Errorf("通过 MCP 更新既有记忆卡片 %s 必须提供 expected_sha256（请先调用 memory_get 获取最新哈希）", in.ID)
		}
		if opts.PreserveStatus && rawStatus == "" {
			in.Status = NormalizeCardStatus(prevCard.Status)
		}
		if opts.PreserveTags && rawTagsNil {
			in.Tags = append([]string(nil), prevCard.Tags...)
		}
		if opts.PreserveCategory && rawCategory == "" {
			in.Category = prevCard.Category
		}
		if opts.PreservePinned {
			in.Pinned = prevCard.Pinned
		}
	}

	// Enforce CAS optimistic lock if caller supplied expected_sha256.
	if exp := strings.TrimSpace(opts.ExpectedSHA256); exp != "" {
		if !hadPrev {
			e.mu.Unlock()
			return SaveCardOutcome{}, fmt.Errorf("CAS 写入失败：未找到待更新的记忆卡片 %s", in.ID)
		}
		curSHA := prevCard.ContentSHA256
		if curSHA == "" {
			curSHA = ComputeCardSHA256(prevCard)
		}
		if !strings.EqualFold(exp, curSHA) {
			e.mu.Unlock()
			return SaveCardOutcome{}, CardConflictError{
				ID:              in.ID,
				ExpectedSHA256:  exp,
				CurrentSHA256:   curSHA,
				CurrentRevision: prevCard.Revision,
			}
		}
	}

	var similar []SimilarCardMatch
	if opts.CheckDuplicates && !hadPrev {
		similar = e.findSimilarCardsLocked(in.Title, in.Content, in.Scope, in.Workspace, in.ID, 3, opts.ForMCP)
	}

	var evictedCards []MemoryCard
	if in.Pinned {
		pinnedCount := 0
		for id, c := range e.cards {
			if id != in.ID && c.Pinned {
				pinnedCount++
			}
		}
		if pinnedCount >= maxPinnedCards {
			e.mu.Unlock()
			return SaveCardOutcome{}, fmt.Errorf("置顶记忆卡片已达上限 (%d)，请先取消部分置顶", maxPinnedCards)
		}
	}

	if hadPrev {
		in.Revision = max(prevCard.Revision, 1) + 1
	} else {
		in.Revision = 1
	}
	in.ContentSHA256 = ComputeCardSHA256(in)
	in.VaultPath = cardVaultRelPath(in)
	oldVaultPath := ""
	if hadPrev {
		oldVaultPath = prevCard.VaultPath
	}

	e.cards[in.ID] = in
	e.docs["card:"+in.ID] = cardToIndexDoc(in)
	for len(e.cards) > maxCardsTotal {
		var oldestID string
		var oldestTS int64
		for id, c := range e.cards {
			if id == in.ID || c.Pinned {
				continue
			}
			if oldestID == "" || c.UpdatedAt < oldestTS {
				oldestID = id
				oldestTS = c.UpdatedAt
			}
		}
		if oldestID == "" {
			break
		}
		evictedCards = append(evictedCards, e.cards[oldestID])
		delete(e.cards, oldestID)
		delete(e.docs, "card:"+oldestID)
	}
	e.mu.Unlock()

	if err := e.persistCardsLocked(memDir); err != nil {
		e.mu.Lock()
		if hadPrev {
			e.cards[in.ID] = prevCard
			e.docs["card:"+in.ID] = cardToIndexDoc(prevCard)
		} else {
			delete(e.cards, in.ID)
			delete(e.docs, "card:"+in.ID)
		}
		for _, ec := range evictedCards {
			e.cards[ec.ID] = ec
			e.docs["card:"+ec.ID] = cardToIndexDoc(ec)
		}
		e.mu.Unlock()
		return SaveCardOutcome{}, err
	}
	if verr := e.syncCardToVaultLocked(in, oldVaultPath); verr != nil {
		e.mu.Lock()
		if hadPrev {
			e.cards[in.ID] = prevCard
			e.docs["card:"+in.ID] = cardToIndexDoc(prevCard)
		} else {
			delete(e.cards, in.ID)
			delete(e.docs, "card:"+in.ID)
		}
		for _, ec := range evictedCards {
			e.cards[ec.ID] = ec
			e.docs["card:"+ec.ID] = cardToIndexDoc(ec)
		}
		e.mu.Unlock()
		_ = e.persistCardsLocked(memDir)
		return SaveCardOutcome{}, verr
	}
	for _, ec := range evictedCards {
		e.removeCardFromVaultLocked(ec)
	}
	return SaveCardOutcome{
		Card:         in,
		Created:      !hadPrev,
		SimilarCards: similar,
	}, nil
}

// DeleteCard removes a memory card by ID atomically.
func (e *Engine) DeleteCard(id string) error {
	if err := ValidateRecordID(id); err != nil {
		return err
	}
	e.saveMu.Lock()
	defer e.saveMu.Unlock()
	if e.cardsLoadErr != nil {
		return e.cardsLoadErr
	}
	memDir, err := e.ensureSafeMemoryDirLocked()
	if err != nil {
		return err
	}
	unlock, err := e.acquireInterprocessLockLocked(memDir)
	if err != nil {
		return err
	}
	defer unlock()
	e.reloadCardsIfChangedLocked()
	if e.cardsLoadErr != nil {
		return e.cardsLoadErr
	}

	e.mu.Lock()
	prev, had := e.cards[id]
	delete(e.cards, id)
	delete(e.docs, "card:"+id)
	e.mu.Unlock()

	if err := e.persistCardsLocked(memDir); err != nil {
		if had {
			e.mu.Lock()
			e.cards[id] = prev
			e.docs["card:"+id] = cardToIndexDoc(prev)
			e.mu.Unlock()
		}
		return err
	}
	if had {
		e.removeCardFromVaultLocked(prev)
	}
	return nil
}

// ToggleCardPin flips a card's pinned state.
func (e *Engine) ToggleCardPin(id string) (MemoryCard, error) {
	e.saveMu.Lock()
	defer e.saveMu.Unlock()
	if e.cardsLoadErr != nil {
		return MemoryCard{}, e.cardsLoadErr
	}
	memDir, err := e.ensureSafeMemoryDirLocked()
	if err != nil {
		return MemoryCard{}, err
	}
	unlock, err := e.acquireInterprocessLockLocked(memDir)
	if err != nil {
		return MemoryCard{}, err
	}
	defer unlock()
	e.reloadCardsIfChangedLocked()
	if e.cardsLoadErr != nil {
		return MemoryCard{}, e.cardsLoadErr
	}

	e.mu.Lock()
	prev, ok := e.cards[id]
	if !ok {
		e.mu.Unlock()
		return MemoryCard{}, fmt.Errorf("未找到记忆卡片 %s", id)
	}
	c := prev
	if c.VaultPath != "" {
		if diskCard, dok := e.readLiveVaultCard(c.ID, c.VaultPath); dok {
			c.Title = diskCard.Title
			c.Content = diskCard.Content
			c.Status = diskCard.Status
			c.Category = diskCard.Category
			c.Tags = diskCard.Tags
			c.MCPVisible = diskCard.MCPVisible
		}
	}
	c.Pinned = !c.Pinned
	if c.Pinned {
		pinnedCount := 0
		for cid, item := range e.cards {
			if cid != id && item.Pinned {
				pinnedCount++
			}
		}
		if pinnedCount >= maxPinnedCards {
			e.mu.Unlock()
			return MemoryCard{}, fmt.Errorf("置顶记忆卡片已达上限 (%d)", maxPinnedCards)
		}
	}
	c.UpdatedAt = time.Now().Unix()
	c.Revision = max(c.Revision, 1) + 1
	c.ContentSHA256 = ComputeCardSHA256(c)
	e.cards[id] = c
	e.docs["card:"+id] = cardToIndexDoc(c)
	e.mu.Unlock()

	if err := e.persistCardsLocked(memDir); err != nil {
		e.mu.Lock()
		e.cards[id] = prev
		e.docs["card:"+id] = cardToIndexDoc(prev)
		e.mu.Unlock()
		return MemoryCard{}, err
	}
	if err := e.syncCardToVaultLocked(c, ""); err != nil {
		e.mu.Lock()
		e.cards[id] = prev
		e.docs["card:"+id] = cardToIndexDoc(prev)
		e.mu.Unlock()
		_ = e.persistCardsLocked(memDir)
		return MemoryCard{}, err
	}
	return c, nil
}

// SetCardStatus transitions a memory card's lifecycle status (active | pending_verification | outdated | archived).
func (e *Engine) SetCardStatus(id, status string) (MemoryCard, error) {
	normStatus := NormalizeCardStatus(strings.ToLower(strings.TrimSpace(status)))
	e.saveMu.Lock()
	defer e.saveMu.Unlock()
	if e.cardsLoadErr != nil {
		return MemoryCard{}, e.cardsLoadErr
	}
	memDir, err := e.ensureSafeMemoryDirLocked()
	if err != nil {
		return MemoryCard{}, err
	}
	unlock, err := e.acquireInterprocessLockLocked(memDir)
	if err != nil {
		return MemoryCard{}, err
	}
	defer unlock()
	e.reloadCardsIfChangedLocked()
	if e.cardsLoadErr != nil {
		return MemoryCard{}, e.cardsLoadErr
	}

	e.mu.Lock()
	prev, ok := e.cards[id]
	if !ok {
		e.mu.Unlock()
		return MemoryCard{}, fmt.Errorf("未找到记忆卡片 %s", id)
	}
	c := prev
	if c.VaultPath != "" {
		if diskCard, dok := e.readLiveVaultCard(c.ID, c.VaultPath); dok {
			c.Title = diskCard.Title
			c.Content = diskCard.Content
			c.Category = diskCard.Category
			c.Tags = diskCard.Tags
			c.MCPVisible = diskCard.MCPVisible
		}
	}
	c.Status = normStatus
	if IsInactiveStatus(normStatus) {
		c.Pinned = false
	}
	c.UpdatedAt = time.Now().Unix()
	c.Revision = max(c.Revision, 1) + 1
	c.ContentSHA256 = ComputeCardSHA256(c)
	e.cards[id] = c
	e.docs["card:"+id] = cardToIndexDoc(c)
	e.mu.Unlock()

	if err := e.persistCardsLocked(memDir); err != nil {
		e.mu.Lock()
		e.cards[id] = prev
		e.docs["card:"+id] = cardToIndexDoc(prev)
		e.mu.Unlock()
		return MemoryCard{}, err
	}
	if err := e.syncCardToVaultLocked(c, ""); err != nil {
		e.mu.Lock()
		e.cards[id] = prev
		e.docs["card:"+id] = cardToIndexDoc(prev)
		e.mu.Unlock()
		_ = e.persistCardsLocked(memDir)
		return MemoryCard{}, err
	}
	return c, nil
}

// SetCardMCPVisible updates whether a memory card can be recalled via MCP.
func (e *Engine) SetCardMCPVisible(id string, vis bool) (MemoryCard, error) {
	e.saveMu.Lock()
	defer e.saveMu.Unlock()
	if e.cardsLoadErr != nil {
		return MemoryCard{}, e.cardsLoadErr
	}
	memDir, err := e.ensureSafeMemoryDirLocked()
	if err != nil {
		return MemoryCard{}, err
	}
	unlock, err := e.acquireInterprocessLockLocked(memDir)
	if err != nil {
		return MemoryCard{}, err
	}
	defer unlock()
	e.reloadCardsIfChangedLocked()
	if e.cardsLoadErr != nil {
		return MemoryCard{}, e.cardsLoadErr
	}

	e.mu.Lock()
	prev, ok := e.cards[id]
	if !ok {
		e.mu.Unlock()
		return MemoryCard{}, fmt.Errorf("未找到记忆卡片 %s", id)
	}
	c := prev
	if c.VaultPath != "" {
		if diskCard, dok := e.readLiveVaultCard(c.ID, c.VaultPath); dok {
			c.Title = diskCard.Title
			c.Content = diskCard.Content
			c.Status = diskCard.Status
			c.Category = diskCard.Category
			c.Tags = diskCard.Tags
		}
	}
	c.MCPVisible = vis
	c.UpdatedAt = time.Now().Unix()
	c.Revision = max(c.Revision, 1) + 1
	c.ContentSHA256 = ComputeCardSHA256(c)
	e.cards[id] = c
	e.docs["card:"+id] = cardToIndexDoc(c)
	e.mu.Unlock()

	if err := e.persistCardsLocked(memDir); err != nil {
		e.mu.Lock()
		e.cards[id] = prev
		e.docs["card:"+id] = cardToIndexDoc(prev)
		e.mu.Unlock()
		return MemoryCard{}, err
	}
	if err := e.syncCardToVaultLocked(c, ""); err != nil {
		e.mu.Lock()
		e.cards[id] = prev
		e.docs["card:"+id] = cardToIndexDoc(prev)
		e.mu.Unlock()
		_ = e.persistCardsLocked(memDir)
		return MemoryCard{}, err
	}
	return c, nil
}

// ListCards returns memory cards filtered by scope ("all"|"workspace"|"global") and workspace.
func (e *Engine) ListCards(scope, workspace string) []MemoryCard {
	ws := CanonicalWorkspace(workspace)
	e.mu.RLock()
	out := make([]MemoryCard, 0, len(e.cards))
	for _, c := range e.cards {
		switch scope {
		case ScopeGlobal:
			if c.Scope != ScopeGlobal {
				continue
			}
		case ScopeWorkspace:
			if c.Scope != ScopeWorkspace || (ws != "" && !isCanonicalWithin(c.Workspace, ws) && !isCanonicalWithin(ws, c.Workspace)) {
				continue
			}
		default:
			if ws != "" && c.Scope != ScopeGlobal && !isCanonicalWithin(c.Workspace, ws) && !isCanonicalWithin(ws, c.Workspace) {
				continue
			}
		}
		out = append(out, c)
	}
	e.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].Pinned != out[j].Pinned {
			return out[i].Pinned
		}
		if out[i].UpdatedAt != out[j].UpdatedAt {
			return out[i].UpdatedAt > out[j].UpdatedAt
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// UpsertConversation normalizes, deduplicates, indexes, and persists one conversation record.
// Returns (record, changed, err). Preserves user's manual MCPVisible/Workspace overrides on re-sync!
func (e *Engine) UpsertConversation(in ConversationRecord) (ConversationRecord, bool, error) {
	return e.upsertConversationInternal(in, true)
}

// upsertConversationBatch writes the individual conversation file immediately but defers manifest.json
// commit until SyncAllLocal finishes, eliminating O(N^2) manifest rewrites during full local scans.
func (e *Engine) upsertConversationBatch(in ConversationRecord) (ConversationRecord, bool, error) {
	return e.upsertConversationInternal(in, false)
}

func (e *Engine) upsertConversationInternal(in ConversationRecord, commitManifest bool) (ConversationRecord, bool, error) {
	if err := ValidateRecordID(in.ID); err != nil {
		return ConversationRecord{}, false, ValidationError{Msg: err.Error()}
	}
	if len(in.Turns) == 0 {
		return ConversationRecord{}, false, ValidationError{Msg: "对话轮次为空"}
	}
	if len(in.Turns) > maxTurnsPerConv {
		in.Turns = in.Turns[len(in.Turns)-maxTurnsPerConv:]
	}
	cleaned := make([]Turn, 0, len(in.Turns))
	for _, t := range in.Turns {
		txt := truncateRunes(t.Text, maxTurnRunes)
		if txt == "" {
			continue
		}
		role := strings.ToLower(strings.TrimSpace(t.Role))
		if role != "assistant" {
			role = "user"
		}
		cleaned = append(cleaned, Turn{Role: role, Text: txt, Timestamp: t.Timestamp})
	}
	if len(cleaned) == 0 {
		return ConversationRecord{}, false, ValidationError{Msg: "对话内容为空"}
	}
	in.Turns = cleaned
	in.Title = truncateRunes(in.Title, 140)
	if in.Title == "" {
		for _, t := range in.Turns {
			if t.Role == "user" {
				in.Title = truncateRunes(strings.Join(strings.Fields(t.Text), " "), 72)
				break
			}
		}
	}
	if in.Title == "" {
		in.Title = SourceDisplayName(in.Source) + " 对话"
	}
	if cleanURL, uerr := SanitizeHTTPURL(in.SourceURL); uerr != nil {
		return ConversationRecord{}, false, ValidationError{Msg: uerr.Error()}
	} else {
		in.SourceURL = cleanURL
	}
	in.Workspace = CanonicalWorkspace(in.Workspace)
	if in.UpdatedAt <= 0 {
		in.UpdatedAt = time.Now().Unix()
	}
	in.ContentHash = computeConvHash(in.Title, in.Turns)

	e.saveMu.Lock()
	defer e.saveMu.Unlock()
	if e.manifestLoadErr != nil {
		return ConversationRecord{}, false, e.manifestLoadErr
	}
	memDir, err := e.ensureSafeMemoryDirLocked()
	if err != nil {
		return ConversationRecord{}, false, err
	}

	e.mu.RLock()
	prev, hadPrev := e.convs[in.ID]
	e.mu.RUnlock()

	if hadPrev {
		// Reject stale out-of-order web-sync replays (e.g. delayed offline queue flush after a newer upload).
		if strings.HasPrefix(in.Source, "web-") && prev.UpdatedAt > 0 && in.UpdatedAt > 0 && in.UpdatedAt < prev.UpdatedAt {
			return prev, false, nil
		}
		// Preserve user's explicit workspace binding and MCP visibility when incrementally re-ingesting.
		if in.Workspace == "" && prev.Workspace != "" {
			in.Workspace = prev.Workspace
		}
		in.MCPVisible = prev.MCPVisible
		if prev.ContentHash == in.ContentHash && prev.Workspace == in.Workspace && prev.SourceURL == in.SourceURL {
			return prev, false, nil
		}
	}

	// Write the conversation file BEFORE mutating in-memory map & manifest so failed writes never corrupt state!
	if err := e.persistConvFileLocked(memDir, in); err != nil {
		return ConversationRecord{}, false, err
	}

	var evicted []ConversationRecord
	e.mu.Lock()
	e.convs[in.ID] = in
	delete(e.corruptSummaries, in.ID)
	e.docs["conv:"+in.ID] = convToIndexDoc(in)
	if commitManifest {
		evicted = e.evictExcessConvsLocked(in.ID)
	}
	e.mu.Unlock()

	if commitManifest {
		prevPendingLen := len(e.pendingEvictions)
		for _, ev := range evicted {
			e.pendingEvictions = append(e.pendingEvictions, ev.ID)
		}
		if err := e.persistManifestLocked(memDir); err != nil {
			// Roll back in-memory eviction & mutation if manifest commit failed; old files remain untouched on disk!
			e.pendingEvictions = e.pendingEvictions[:prevPendingLen]
			e.mu.Lock()
			if hadPrev {
				e.convs[in.ID] = prev
				e.docs["conv:"+in.ID] = convToIndexDoc(prev)
			} else {
				delete(e.convs, in.ID)
				delete(e.docs, "conv:"+in.ID)
			}
			for _, ev := range evicted {
				e.convs[ev.ID] = ev
				e.docs["conv:"+ev.ID] = convToIndexDoc(ev)
			}
			e.mu.Unlock()
			return ConversationRecord{}, false, err
		}
	} else {
		e.manifestDirty = true
	}
	return in, true, nil
}

// evictExcessConvsLocked trims conversations above maxConvsTotal (caller holds saveMu and mu.Lock).
func (e *Engine) evictExcessConvsLocked(keepID string) []ConversationRecord {
	var evicted []ConversationRecord
	for len(e.convs) > maxConvsTotal {
		var oldestID string
		var oldestTS int64
		for id, c := range e.convs {
			if id == keepID {
				continue
			}
			if oldestID == "" || c.UpdatedAt < oldestTS {
				oldestID = id
				oldestTS = c.UpdatedAt
			}
		}
		if oldestID == "" {
			break
		}
		evicted = append(evicted, e.convs[oldestID])
		delete(e.convs, oldestID)
		delete(e.docs, "conv:"+oldestID)
	}
	return evicted
}

// commitBatchManifestLocked performs LRU eviction, commits manifest.json, and rolls back evictions if commit fails.
func (e *Engine) commitBatchManifestLocked() error {
	memDir, err := e.ensureSafeMemoryDirLocked()
	if err != nil {
		e.manifestDirty = true
		return err
	}
	e.mu.Lock()
	evicted := e.evictExcessConvsLocked("")
	e.mu.Unlock()

	prevPendingLen := len(e.pendingEvictions)
	for _, ev := range evicted {
		e.pendingEvictions = append(e.pendingEvictions, ev.ID)
	}
	if err := e.persistManifestLocked(memDir); err != nil {
		e.pendingEvictions = e.pendingEvictions[:prevPendingLen]
		e.mu.Lock()
		for _, ev := range evicted {
			e.convs[ev.ID] = ev
			e.docs["conv:"+ev.ID] = convToIndexDoc(ev)
		}
		e.mu.Unlock()
		return err
	}
	return nil
}

// GetConversation returns a full archived conversation by ID.
func (e *Engine) GetConversation(id string) (ConversationRecord, bool) {
	e.mu.RLock()
	c, ok := e.convs[id]
	e.mu.RUnlock()
	return c, ok
}

// DeleteConversation deletes an archived conversation atomically under saveMu -> mu.
func (e *Engine) DeleteConversation(id string) error {
	if err := ValidateRecordID(id); err != nil {
		return err
	}
	e.saveMu.Lock()
	defer e.saveMu.Unlock()
	if e.manifestLoadErr != nil {
		return e.manifestLoadErr
	}
	memDir, err := e.ensureSafeMemoryDirLocked()
	if err != nil {
		return err
	}

	e.mu.Lock()
	prev, had := e.convs[id]
	delete(e.convs, id)
	delete(e.docs, "conv:"+id)
	e.mu.Unlock()

	if err := e.persistManifestLocked(memDir); err != nil {
		if had {
			e.mu.Lock()
			e.convs[id] = prev
			e.docs["conv:"+id] = convToIndexDoc(prev)
			e.mu.Unlock()
		}
		return err
	}
	return e.removeConvFileLocked(memDir, id)
}

// SetConversationMCPVisible toggles MCP visibility and optionally binds a workspace (e.g. for web-synced chats).
func (e *Engine) SetConversationMCPVisible(id string, vis bool, bindWorkspace string) (ConversationRecord, error) {
	e.saveMu.Lock()
	defer e.saveMu.Unlock()
	if e.manifestLoadErr != nil {
		return ConversationRecord{}, e.manifestLoadErr
	}
	memDir, err := e.ensureSafeMemoryDirLocked()
	if err != nil {
		return ConversationRecord{}, err
	}

	e.mu.RLock()
	prev, ok := e.convs[id]
	e.mu.RUnlock()
	if !ok {
		return ConversationRecord{}, fmt.Errorf("未找到对话记录 %s", id)
	}
	c := prev
	c.MCPVisible = vis
	if ws := CanonicalWorkspace(bindWorkspace); ws != "" {
		c.Workspace = ws
	}
	if err := e.persistConvFileLocked(memDir, c); err != nil {
		return ConversationRecord{}, err
	}

	e.mu.Lock()
	e.convs[id] = c
	e.docs["conv:"+id] = convToIndexDoc(c)
	e.mu.Unlock()

	if err := e.persistManifestLocked(memDir); err != nil {
		return c, err
	}
	return c, nil
}

// ListConversations returns lightweight conversation summaries filtered by source and workspace.
func (e *Engine) ListConversations(source, workspace string, limit int) []ConversationSummary {
	if limit <= 0 {
		limit = 60
	}
	ws := CanonicalWorkspace(workspace)
	e.mu.RLock()
	out := make([]ConversationSummary, 0, len(e.convs))
	for _, c := range e.convs {
		if source != "" && source != "all" {
			if source == "web" {
				if !strings.HasPrefix(c.Source, "web-") {
					continue
				}
			} else if c.Source != source {
				continue
			}
		}
		if ws != "" && c.Workspace != "" && !isCanonicalWithin(c.Workspace, ws) && !isCanonicalWithin(ws, c.Workspace) {
			continue
		}
		out = append(out, convSummary(c))
	}
	e.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].UpdatedAt != out[j].UpdatedAt {
			return out[i].UpdatedAt > out[j].UpdatedAt
		}
		return out[i].ID < out[j].ID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

// Search performs ranked BM25 + CJK bigram search across memory cards and conversations.
// When opts.ForMCP is true, strictly enforces mcp_visible==true, opts.Scope, AND workspace boundary isolation!
func (e *Engine) Search(opts SearchOptions) []SearchHit {
	includeRaw := true
	if opts.IncludeRaw != nil {
		includeRaw = *opts.IncludeRaw
	}
	ws := CanonicalWorkspace(opts.Workspace)
	srcFilter := make(map[string]bool, len(opts.Sources))
	for _, s := range opts.Sources {
		if s = strings.ToLower(strings.TrimSpace(s)); s != "" {
			srcFilter[s] = true
		}
	}

	e.mu.RLock()
	cands := make([]indexDoc, 0, len(e.docs))
	for _, d := range e.docs {
		if d.kind == "conversation" && !includeRaw {
			continue
		}
		if d.kind == "card" {
			if !opts.IncludeInactive && IsInactiveStatus(d.status) {
				continue
			}
			if opts.ExcludePreferences && d.category == CategoryPreference && opts.Scope != ScopeGlobal {
				continue
			}
		}
		if opts.ForMCP {
			if !d.mcpVisible {
				continue
			}
			if opts.Scope == ScopeGlobal && d.scope != ScopeGlobal {
				continue
			}
			if opts.Scope == ScopeWorkspace && d.scope != ScopeWorkspace {
				continue
			}
			if d.kind == "card" {
				if d.scope != ScopeGlobal && (ws == "" || !isCanonicalWithin(d.workspace, ws)) {
					if !opts.CrossProject || ws == "" {
						continue
					}
					d.analogyOnly = true
					d.contentSHA256 = ""
				}
			} else {
				if d.workspace == "" || ws == "" || !isCanonicalWithin(d.workspace, ws) {
					continue
				}
			}
		} else {
			if opts.Scope == ScopeGlobal && d.scope != ScopeGlobal {
				continue
			}
			if opts.Scope == ScopeWorkspace {
				if d.scope != ScopeWorkspace || (ws != "" && !isCanonicalWithin(d.workspace, ws) && !isCanonicalWithin(ws, d.workspace)) {
					continue
				}
			} else if ws != "" && d.workspace != "" && !isCanonicalWithin(d.workspace, ws) && !isCanonicalWithin(ws, d.workspace) {
				if !opts.CrossProject {
					continue
				}
				d.analogyOnly = true
			}
		}
		if len(srcFilter) > 0 {
			matched := srcFilter[d.source] || (srcFilter["web"] && strings.HasPrefix(d.source, "web-"))
			if !matched {
				continue
			}
		}
		cands = append(cands, d)
	}
	e.mu.RUnlock()

	return searchDocs(cands, opts.Query, opts.Limit, opts.RelevanceFloorRatio)
}

// Timeline returns pinned cards, recent cards, and recent cross-tool conversations for workspace handoff.
func (e *Engine) Timeline(workspace string, forMCP bool, limit int, sources []string) TimelineResult {
	if limit <= 0 {
		limit = 15
	}
	if limit > 50 {
		limit = 50
	}
	ws := CanonicalWorkspace(workspace)
	srcFilter := make(map[string]bool, len(sources))
	for _, s := range sources {
		if s = strings.ToLower(strings.TrimSpace(s)); s != "" {
			srcFilter[s] = true
		}
	}

	e.mu.RLock()
	var pinned, recent []MemoryCard
	for _, c := range e.cards {
		if IsInactiveStatus(c.Status) {
			continue
		}
		if forMCP {
			if !c.MCPVisible {
				continue
			}
			if c.Scope != ScopeGlobal && (ws == "" || !isCanonicalWithin(c.Workspace, ws)) {
				continue
			}
		} else if ws != "" && c.Scope != ScopeGlobal && !isCanonicalWithin(c.Workspace, ws) && !isCanonicalWithin(ws, c.Workspace) {
			continue
		}
		if c.Pinned {
			pinned = append(pinned, c)
		} else {
			recent = append(recent, c)
		}
	}
	var convs []ConversationSummary
	for _, c := range e.convs {
		if forMCP {
			if !c.MCPVisible || c.Workspace == "" || ws == "" || !isCanonicalWithin(c.Workspace, ws) {
				continue
			}
		} else if ws != "" && c.Workspace != "" && !isCanonicalWithin(c.Workspace, ws) && !isCanonicalWithin(ws, c.Workspace) {
			continue
		}
		if len(srcFilter) > 0 && !srcFilter[c.Source] && !(srcFilter["web"] && strings.HasPrefix(c.Source, "web-")) {
			continue
		}
		convs = append(convs, convSummary(c))
	}
	e.mu.RUnlock()

	sort.Slice(pinned, func(i, j int) bool { return pinned[i].UpdatedAt > pinned[j].UpdatedAt })
	sort.Slice(recent, func(i, j int) bool { return recent[i].UpdatedAt > recent[j].UpdatedAt })
	sort.Slice(convs, func(i, j int) bool { return convs[i].UpdatedAt > convs[j].UpdatedAt })
	if len(pinned) > 12 {
		pinned = pinned[:12]
	}
	if len(recent) > 10 {
		recent = recent[:10]
	}
	if len(convs) > limit {
		convs = convs[:limit]
	}
	return TimelineResult{
		Workspace:     ws,
		PinnedCards:   pinned,
		RecentCards:   recent,
		Conversations: convs,
	}
}

// IngestWebSync ingests a web AI conversation pushed by the MCore Memo Chrome/Edge extension.
// Strictly enforces http/https URLs and defaults MCPVisible=false to prevent web prompt-injection into local CLIs.
func (e *Engine) IngestWebSync(p WebSyncPayload) (ConversationRecord, bool, error) {
	if len(p.Turns) == 0 {
		return ConversationRecord{}, false, ValidationError{Msg: "网页对话轮次为空"}
	}
	if len(p.Turns) > maxWebSyncTurns {
		p.Turns = p.Turns[len(p.Turns)-maxWebSyncTurns:]
	}
	src := normalizeWebSource(p.Source, p.URL)
	cleanURL, err := SanitizeHTTPURL(p.URL)
	if err != nil {
		return ConversationRecord{}, false, ValidationError{Msg: err.Error()}
	}
	// Clamp far-future timestamps so a spoofed clock cannot permanently pin a conversation against updates/eviction.
	now := time.Now().Unix()
	if p.UpdatedAt > now+300 {
		p.UpdatedAt = now
	}
	rec := ConversationRecord{
		ID:         externalConvID(src, p.ExternalID, cleanURL, p.Title),
		Source:     src,
		Title:      strings.TrimSpace(p.Title),
		SourceURL:  cleanURL,
		Turns:      p.Turns,
		MCPVisible: false, // Security default: web conversations require explicit user opt-in before MCP recall!
		UpdatedAt:  p.UpdatedAt,
	}
	return e.UpsertConversation(rec)
}

func normalizeWebSource(rawSrc, rawURL string) string {
	s := strings.ToLower(strings.TrimSpace(rawSrc))
	switch s {
	case SourceWebChatGPT, SourceWebClaude, SourceWebDeepSeek, SourceWebGemini, SourceWebOther:
		return s
	}
	u := strings.ToLower(rawURL)
	switch {
	case strings.Contains(u, "chatgpt.com") || strings.Contains(u, "chat.openai.com"):
		return SourceWebChatGPT
	case strings.Contains(u, "claude.ai"):
		return SourceWebClaude
	case strings.Contains(u, "deepseek.com"):
		return SourceWebDeepSeek
	case strings.Contains(u, "gemini.google.com"):
		return SourceWebGemini
	default:
		return SourceWebOther
	}
}

// Stats returns counts of indexed memory cards, archived conversations, and last sync time.
func (e *Engine) Stats() SyncStats {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return SyncStats{
		TotalCards:   len(e.cards),
		TotalConvs:   len(e.convs),
		LastSyncUnix: e.lastSync,
	}
}
