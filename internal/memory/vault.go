package memory

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode"

	"mcore/internal/fsutil"
)

const (
	vaultDirname     = "memory-vault"
	maxVaultMdBytes  = 512 * 1024
)

// VaultDir returns <homeDir>/memory-vault, where distilled MemoryCards are mirrored as human-readable Markdown.
func (e *Engine) VaultDir() string {
	return filepath.Join(e.homeDir, vaultDirname)
}

// ComputeCardSHA256 returns a deterministic SHA-256 hex digest of a card's semantic content and metadata
// for CAS optimistic locking and progressive outline/section verification.
func ComputeCardSHA256(c MemoryCard) string {
	h := sha256.New()
	_, _ = io.WriteString(h, "v1\x00")
	_, _ = io.WriteString(h, strings.TrimSpace(c.Title))
	_, _ = io.WriteString(h, "\x00")
	_, _ = io.WriteString(h, strings.TrimSpace(c.Category))
	_, _ = io.WriteString(h, "\x00")
	_, _ = io.WriteString(h, NormalizeCardStatus(c.Status))
	_, _ = io.WriteString(h, "\x00")
	_, _ = io.WriteString(h, strings.TrimSpace(c.Scope))
	_, _ = io.WriteString(h, "\x00")
	_, _ = io.WriteString(h, CanonicalWorkspace(c.Workspace))
	_, _ = io.WriteString(h, "\x00")
	for _, t := range c.Tags {
		_, _ = io.WriteString(h, strings.TrimSpace(t))
		_, _ = io.WriteString(h, ",")
	}
	_, _ = io.WriteString(h, "\x00")
	if c.Pinned {
		_, _ = io.WriteString(h, "1")
	} else {
		_, _ = io.WriteString(h, "0")
	}
	_, _ = io.WriteString(h, "\x00")
	_, _ = io.WriteString(h, strings.ReplaceAll(strings.TrimSpace(c.Content), "\r\n", "\n"))
	return hex.EncodeToString(h.Sum(nil))
}

func slugifyName(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	var b strings.Builder
	prevDash := false
	count := 0
	for _, r := range s {
		if count >= maxLen {
			break
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) || isCJK(r) {
			b.WriteRune(unicode.ToLower(r))
			prevDash = false
			count++
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
			count++
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "note"
	}
	return out
}

func workspaceVaultFolder(ws string) string {
	ws = CanonicalWorkspace(ws)
	if ws == "" {
		return "default"
	}
	base := slugifyName(filepath.Base(ws), 28)
	sum := sha256.Sum256([]byte(normalizePathKeyForID(ws)))
	return fmt.Sprintf("%s-%s", base, hex.EncodeToString(sum[:4]))
}

// cardVaultRelPath computes the stable relative Markdown path inside <homeDir>/memory-vault/.
func cardVaultRelPath(c MemoryCard) string {
	fileName := fmt.Sprintf("%s-%s.md", c.ID, slugifyName(c.Title, 32))
	if c.Scope == ScopeGlobal || strings.TrimSpace(c.Workspace) == "" {
		return filepath.ToSlash(filepath.Join("global", fileName))
	}
	return filepath.ToSlash(filepath.Join("projects", workspaceVaultFolder(c.Workspace), fileName))
}

// RenderCardMarkdown formats a MemoryCard as a clean Markdown file with YAML frontmatter
// compatible with Obsidian, VS Code, and Git diff/history.
func RenderCardMarkdown(c MemoryCard) string {
	c.Status = NormalizeCardStatus(c.Status)
	if c.ContentSHA256 == "" {
		c.ContentSHA256 = ComputeCardSHA256(c)
	}
	quoteYAML := func(v string) string {
		raw, _ := json.Marshal(v)
		return string(raw)
	}
	var sb strings.Builder
	sb.WriteString("---\n")
	fmt.Fprintf(&sb, "id: %s\n", quoteYAML(c.ID))
	fmt.Fprintf(&sb, "title: %s\n", quoteYAML(c.Title))
	fmt.Fprintf(&sb, "category: %s\n", quoteYAML(c.Category))
	fmt.Fprintf(&sb, "status: %s\n", quoteYAML(c.Status))
	fmt.Fprintf(&sb, "scope: %s\n", quoteYAML(c.Scope))
	if c.Workspace != "" {
		fmt.Fprintf(&sb, "workspace: %s\n", quoteYAML(c.Workspace))
	}
	if len(c.Tags) > 0 {
		rawTags, _ := json.Marshal(c.Tags)
		fmt.Fprintf(&sb, "tags: %s\n", string(rawTags))
	}
	fmt.Fprintf(&sb, "pinned: %t\n", c.Pinned)
	fmt.Fprintf(&sb, "mcp_visible: %t\n", c.MCPVisible)
	if c.CreatedBy != "" {
		fmt.Fprintf(&sb, "created_by: %s\n", quoteYAML(c.CreatedBy))
	}
	if c.SourceConvID != "" {
		fmt.Fprintf(&sb, "source_conv_id: %s\n", quoteYAML(c.SourceConvID))
	}
	fmt.Fprintf(&sb, "revision: %d\n", max(c.Revision, 1))
	fmt.Fprintf(&sb, "content_sha256: %s\n", quoteYAML(c.ContentSHA256))
	fmt.Fprintf(&sb, "updated_at: %d\n", c.UpdatedAt)
	sb.WriteString("---\n\n")
	body := strings.TrimSpace(strings.ReplaceAll(c.Content, "\r\n", "\n"))
	sb.WriteString(body)
	sb.WriteString("\n")
	return sb.String()
}

// ParseCardMarkdown parses a YAML-frontmatter Markdown card file back into a MemoryCard.
func ParseCardMarkdown(raw string) (MemoryCard, error) {
	norm := strings.ReplaceAll(raw, "\r\n", "\n")
	if !strings.HasPrefix(norm, "---\n") {
		return MemoryCard{}, fmt.Errorf("Markdown 缺少 YAML frontmatter 起始分隔符")
	}
	rest := norm[4:]
	endIdx := strings.Index(rest, "\n---\n")
	bodyStart := endIdx + 5
	if endIdx < 0 {
		if strings.HasSuffix(rest, "\n---") {
			endIdx = len(rest) - 4
			bodyStart = len(rest)
		} else {
			return MemoryCard{}, fmt.Errorf("Markdown 缺少 YAML frontmatter 结束分隔符")
		}
	}
	frontmatter := rest[:endIdx]
	body := ""
	if bodyStart <= len(rest) {
		body = strings.TrimSpace(rest[bodyStart:])
	}

	var c MemoryCard
	c.MCPVisible = true
	c.Status = StatusActive
	inTagsList := false

	unquote := func(val string) string {
		val = strings.TrimSpace(val)
		if len(val) >= 2 && val[0] == '"' && val[len(val)-1] == '"' {
			var s string
			if err := json.Unmarshal([]byte(val), &s); err == nil {
				return s
			}
		}
		if len(val) >= 2 && val[0] == '\'' && val[len(val)-1] == '\'' {
			return strings.ReplaceAll(val[1:len(val)-1], "''", "'")
		}
		return val
	}

	for _, line := range strings.Split(frontmatter, "\n") {
		trim := strings.TrimSpace(line)
		if trim == "" || strings.HasPrefix(trim, "#") {
			continue
		}
		if inTagsList && strings.HasPrefix(trim, "- ") {
			tag := unquote(strings.TrimPrefix(trim, "- "))
			if tag != "" {
				c.Tags = append(c.Tags, tag)
			}
			continue
		}
		inTagsList = false
		k, v, ok := strings.Cut(trim, ":")
		if !ok {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(k))
		val := strings.TrimSpace(v)
		switch key {
		case "id":
			c.ID = unquote(val)
		case "title":
			c.Title = unquote(val)
		case "category":
			c.Category = strings.ToLower(unquote(val))
		case "status":
			c.Status = NormalizeCardStatus(strings.ToLower(unquote(val)))
		case "scope":
			c.Scope = strings.ToLower(unquote(val))
		case "workspace":
			c.Workspace = unquote(val)
		case "created_by":
			c.CreatedBy = unquote(val)
		case "source_conv_id":
			c.SourceConvID = unquote(val)
		case "content_sha256":
			c.ContentSHA256 = unquote(val)
		case "pinned":
			c.Pinned = strings.EqualFold(unquote(val), "true")
		case "mcp_visible":
			c.MCPVisible = !strings.EqualFold(unquote(val), "false")
		case "revision":
			if n, err := strconv.Atoi(unquote(val)); err == nil && n > 0 {
				c.Revision = n
			}
		case "updated_at":
			if ts, err := strconv.ParseInt(unquote(val), 10, 64); err == nil && ts > 0 {
				c.UpdatedAt = ts
			}
		case "tags":
			if val == "" {
				inTagsList = true
				continue
			}
			var arr []string
			if err := json.Unmarshal([]byte(val), &arr); err == nil {
				c.Tags = arr
			} else if strings.HasPrefix(val, "[") && strings.HasSuffix(val, "]") {
				inner := strings.TrimSpace(val[1 : len(val)-1])
				for _, part := range strings.Split(inner, ",") {
					t := unquote(part)
					if t != "" {
						c.Tags = append(c.Tags, t)
					}
				}
			}
		}
	}

	c.Content = body
	if strings.TrimSpace(c.ID) == "" {
		return MemoryCard{}, fmt.Errorf("Markdown frontmatter 缺少 id")
	}
	if err := ValidateRecordID(c.ID); err != nil {
		return MemoryCard{}, err
	}
	if strings.TrimSpace(c.Title) == "" && strings.TrimSpace(c.Content) == "" {
		return MemoryCard{}, fmt.Errorf("Markdown 卡片标题与正文均为空")
	}
	if c.Title == "" {
		c.Title = truncateRunes(strings.Split(c.Content, "\n")[0], 64)
	}
	if c.Scope != ScopeGlobal {
		if strings.TrimSpace(c.Workspace) != "" {
			c.Scope = ScopeWorkspace
			c.Workspace = CanonicalWorkspace(c.Workspace)
		} else {
			c.Scope = ScopeGlobal
		}
	} else {
		c.Workspace = ""
	}
	// Always recompute live hash from the actual parsed content so human edits in Obsidian/VS Code are detected!
	c.ContentSHA256 = ComputeCardSHA256(c)
	return c, nil
}

func (e *Engine) syncCardToVaultLocked(c MemoryCard, oldVaultPath string) error {
	vaultDir := e.VaultDir()
	rel := c.VaultPath
	if rel == "" {
		rel = cardVaultRelPath(c)
	}
	fullPath := filepath.Join(vaultDir, filepath.FromSlash(rel))
	if !IsPathWithinRoot(fullPath, vaultDir) {
		return fmt.Errorf("Markdown 记忆路径越界")
	}
	if err := os.MkdirAll(filepath.Dir(fullPath), 0o700); err != nil {
		return err
	}
	if err := fsutil.WriteFileAtomic(fullPath, []byte(RenderCardMarkdown(c)), 0o600); err != nil {
		return err
	}
	if oldVaultPath != "" && oldVaultPath != rel {
		oldFull := filepath.Join(vaultDir, filepath.FromSlash(oldVaultPath))
		if IsPathWithinRoot(oldFull, vaultDir) {
			_ = os.Remove(oldFull)
		}
	}
	return nil
}

func (e *Engine) removeCardFromVaultLocked(c MemoryCard) {
	if c.VaultPath == "" {
		return
	}
	vaultDir := e.VaultDir()
	full := filepath.Join(vaultDir, filepath.FromSlash(c.VaultPath))
	if IsPathWithinRoot(full, vaultDir) {
		_ = os.Remove(full)
	}
}

func (e *Engine) readLiveVaultCard(cardID, vaultRelPath string) (MemoryCard, bool) {
	if strings.TrimSpace(vaultRelPath) == "" {
		return MemoryCard{}, false
	}
	vaultDir := e.VaultDir()
	fullPath := filepath.Join(vaultDir, filepath.FromSlash(vaultRelPath))
	if !IsPathWithinRoot(fullPath, vaultDir) {
		return MemoryCard{}, false
	}
	info, err := os.Lstat(fullPath)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Size() > maxVaultMdBytes {
		return MemoryCard{}, false
	}
	raw, rerr := os.ReadFile(fullPath)
	if rerr != nil {
		return MemoryCard{}, false
	}
	parsed, perr := ParseCardMarkdown(string(raw))
	if perr != nil || parsed.ID != cardID {
		return MemoryCard{}, false
	}
	return parsed, true
}

// ExportAllCardsToVault imports any external Markdown vault edits first so user changes in Obsidian/VS Code
// are never silently overwritten, then mirrors all cards to <homeDir>/memory-vault/.
func (e *Engine) ExportAllCardsToVault() (int, error) {
	_, _ = e.SyncVaultFromDisk()

	e.saveMu.Lock()
	defer e.saveMu.Unlock()
	e.mu.RLock()
	cards := make([]MemoryCard, 0, len(e.cards))
	for _, c := range e.cards {
		cards = append(cards, c)
	}
	e.mu.RUnlock()

	written := 0
	for _, c := range cards {
		if err := e.syncCardToVaultLocked(c, ""); err != nil {
			return written, err
		}
		written++
	}
	return written, nil
}

// SyncVaultFromDisk scans <homeDir>/memory-vault/ for user-edited or newly added Markdown cards,
// updates cards.json and rebuilds affected BM25 entries (making Markdown a true bidirectional source of truth).
func (e *Engine) SyncVaultFromDisk() (VaultSyncStats, error) {
	vaultDir := e.VaultDir()
	st := VaultSyncStats{VaultDir: vaultDir}

	e.saveMu.Lock()
	defer e.saveMu.Unlock()
	if e.cardsLoadErr != nil {
		return st, e.cardsLoadErr
	}
	if _, err := os.Stat(vaultDir); os.IsNotExist(err) {
		return st, nil
	}
	memDir, err := e.ensureSafeMemoryDirLocked()
	if err != nil {
		return st, err
	}
	unlock, err := e.acquireInterprocessLockLocked(memDir)
	if err != nil {
		return st, err
	}
	defer unlock()
	e.reloadCardsIfChangedLocked()
	if e.cardsLoadErr != nil {
		return st, e.cardsLoadErr
	}

	dirty := false
	walkErr := filepath.WalkDir(vaultDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			st.Skipped++
			return nil
		}
		if !strings.EqualFold(filepath.Ext(d.Name()), ".md") {
			return nil
		}
		st.TotalFiles++
		info, ierr := d.Info()
		if ierr != nil || !info.Mode().IsRegular() || info.Size() > maxVaultMdBytes {
			st.Skipped++
			return nil
		}
		raw, rerr := os.ReadFile(p)
		if rerr != nil {
			st.Skipped++
			return nil
		}
		parsed, perr := ParseCardMarkdown(string(raw))
		if perr != nil {
			st.Skipped++
			return nil
		}
		parsed.Title = truncateRunes(parsed.Title, maxCardTitleRunes)
		parsed.Content = truncateRunes(parsed.Content, maxCardContentRunes)
		rel, _ := filepath.Rel(vaultDir, p)
		parsed.VaultPath = filepath.ToSlash(rel)
		if parsed.UpdatedAt <= 0 {
			parsed.UpdatedAt = info.ModTime().Unix()
		}

		e.mu.Lock()
		existing, exists := e.cards[parsed.ID]
		if !exists {
			if len(e.cards) >= maxCardsTotal {
				st.Skipped++
				e.mu.Unlock()
				return nil
			}
			if parsed.Pinned {
				pinnedCnt := 0
				for _, ec := range e.cards {
					if ec.Pinned {
						pinnedCnt++
					}
				}
				if pinnedCnt >= maxPinnedCards {
					parsed.Pinned = false
				}
			}
			if parsed.Revision <= 0 {
				parsed.Revision = 1
			}
			e.cards[parsed.ID] = parsed
			e.docs["card:"+parsed.ID] = cardToIndexDoc(parsed)
			st.Imported++
			dirty = true
		} else if existing.ContentSHA256 != parsed.ContentSHA256 || existing.MCPVisible != parsed.MCPVisible || existing.VaultPath != parsed.VaultPath {
			parsed.Revision = max(existing.Revision, parsed.Revision) + 1
			if info.ModTime().Unix() > existing.UpdatedAt {
				parsed.UpdatedAt = info.ModTime().Unix()
			} else {
				parsed.UpdatedAt = time.Now().Unix()
			}
			e.cards[parsed.ID] = parsed
			e.docs["card:"+parsed.ID] = cardToIndexDoc(parsed)
			st.Updated++
			dirty = true
		}
		e.mu.Unlock()
		return nil
	})
	if walkErr != nil {
		return st, walkErr
	}
	if dirty {
		if err := e.persistCardsLocked(memDir); err != nil {
			// Roll back in-memory state from cards.json if persist failed.
			e.mu.Lock()
			e.loadCardsFromDiskLocked()
			e.mu.Unlock()
			return st, err
		}
	}
	return st, nil
}

func findVaultGitBinary() string {
	if p, err := exec.LookPath("git"); err == nil {
		return p
	}
	if runtime.GOOS == "windows" {
		home, _ := os.UserHomeDir()
		for _, cand := range []string{
			filepath.Join(home, `AppData\Local\Fork\git\2.56.1\cmd\git.exe`),
			filepath.Join(home, `.workbuddy\vendor\PortableGit\cmd\git.exe`),
			`C:\Program Files\Git\cmd\git.exe`,
		} {
			if _, err := os.Stat(cand); err == nil {
				return cand
			}
		}
	}
	return ""
}

// CommitVaultSnapshot imports any external Markdown edits, exports all cards to <homeDir>/memory-vault/,
// ensures a local Git repository exists, and commits Markdown changes atomically under vaultGitMu.
func (e *Engine) CommitVaultSnapshot(message string) (string, error) {
	e.vaultGitMu.Lock()
	defer e.vaultGitMu.Unlock()

	if _, err := e.ExportAllCardsToVault(); err != nil {
		return "", err
	}
	gitBin := findVaultGitBinary()
	if gitBin == "" {
		return "", fmt.Errorf("未在本机检测到 git 可执行文件")
	}
	vaultDir := e.VaultDir()
	if err := os.MkdirAll(vaultDir, 0o700); err != nil {
		return "", err
	}
	// Ignore temp files from atomic writes so git add -A never stages partial files.
	gitignorePath := filepath.Join(vaultDir, ".gitignore")
	if _, serr := os.Stat(gitignorePath); os.IsNotExist(serr) {
		_ = fsutil.WriteFileAtomic(gitignorePath, []byte("*.tmp\n*.part\n"), 0o600)
	}
	runGit := func(args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		fullArgs := append([]string{"-c", "core.fsmonitor=false"}, args...)
		cmd := exec.CommandContext(ctx, gitBin, fullArgs...)
		hideMemoryCmdWindow(cmd)
		cmd.Dir = vaultDir
		var out bytes.Buffer
		cmd.Stdout = &out
		cmd.Stderr = &out
		err := cmd.Run()
		return strings.TrimSpace(out.String()), err
	}

	if _, err := os.Stat(filepath.Join(vaultDir, ".git")); os.IsNotExist(err) {
		if out, err := runGit("init"); err != nil {
			return "", fmt.Errorf("git init 失败: %v (%s)", err, out)
		}
		_, _ = runGit("config", "user.name", "MCore Memory")
		_, _ = runGit("config", "user.email", "memory@mcore.local")
	}

	if out, err := runGit("add", "-A"); err != nil {
		return "", fmt.Errorf("git add 失败: %v (%s)", err, out)
	}
	statusOut, err := runGit("status", "--porcelain")
	if err != nil {
		return "", fmt.Errorf("git status 失败: %v (%s)", err, statusOut)
	}
	if statusOut == "" {
		return "clean", nil
	}
	msg := strings.TrimSpace(message)
	if msg == "" {
		msg = "mcore memory snapshot " + time.Now().Format("2006-01-02 15:04:05")
	}
	if out, err := runGit("commit", "-m", msg); err != nil {
		return "", fmt.Errorf("git commit 失败: %v (%s)", err, out)
	}
	hash, _ := runGit("rev-parse", "--short", "HEAD")
	return hash, nil
}
