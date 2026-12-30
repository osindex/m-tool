package memory

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"mcore/internal/agent"
	"mcore/internal/clitools"
	"mcore/internal/notes"
)

const (
	maxAdapterFilesPerSource = 400
	maxAdapterFileBytes      = 16 * 1024 * 1024
	maxAdapterLineBytes      = 512 * 1024
)

type scannedFile struct {
	path      string
	mtimeNano int64
	size      int64
}

// SyncAllLocal incrementally scans local Claude Code, Codex CLI, Antigravity (agy),
// and MCore internal chats / quick notes / CLI mesh tasks into the unified memory index.
// Batch-commits manifest.json once at the end and only advances file cursors on successful ingestion.
func (e *Engine) SyncAllLocal(ctx context.Context) SyncStats {
	if ctx == nil {
		ctx = context.Background()
	}
	var scanned, updated, failed int
	var dirty bool
	seenKeys := make(map[string]bool)

	applyConv := func(fileKey string, fi scannedFile, rec ConversationRecord, ok bool, parseErr error) {
		if parseErr != nil {
			failed++
			return // Never advance file cursor on transient read/parse failure!
		}
		if !ok || len(rec.Turns) == 0 {
			if fileKey != "" {
				e.setFileCursor(fileKey, fileCursor{MtimeNano: fi.mtimeNano, Size: fi.size})
				dirty = true
			}
			return
		}
		saved, changed, err := e.upsertConversationBatch(rec)
		if err != nil {
			failed++
			return
		}
		if changed {
			updated++
		}
		if fileKey != "" {
			e.setFileCursor(fileKey, fileCursor{
				MtimeNano: fi.mtimeNano,
				Size:      fi.size,
				ConvID:    saved.ID,
			})
			dirty = true
		}
	}

	// 1. Claude Code: ~/.claude/projects/*/*.jsonl + all isolated claude2..N profile homes
	for _, projRoot := range e.claudeProjectsRoots() {
		if ctx.Err() != nil {
			break
		}
		claudeFiles := collectRecentFiles(projRoot, ".jsonl", 2, maxAdapterFilesPerSource)
		for _, fi := range claudeFiles {
			if ctx.Err() != nil {
				break
			}
			key := "claude:" + normalizePathKeyForID(fi.path)
			seenKeys[key] = true
			if e.cursorUnchanged(key, fi) {
				continue
			}
			scanned++
			rec, ok, perr := parseClaudeJSONL(fi.path, fi.mtimeNano)
			applyConv(key, fi, rec, ok, perr)
		}
	}

	// 2. Codex CLI: ~/.codex/sessions/**/*.jsonl + all isolated codex2..N profile homes
	for _, sessRoot := range e.codexSessionsRoots() {
		if ctx.Err() != nil {
			break
		}
		codexFiles := collectRecentFiles(sessRoot, ".jsonl", 4, maxAdapterFilesPerSource)
		for _, fi := range codexFiles {
			if ctx.Err() != nil {
				break
			}
			key := "codex:" + normalizePathKeyForID(fi.path)
			seenKeys[key] = true
			if e.cursorUnchanged(key, fi) {
				continue
			}
			scanned++
			rec, ok, perr := parseCodexJSONL(fi.path, fi.mtimeNano)
			applyConv(key, fi, rec, ok, perr)
		}
	}

	// 3. Antigravity (agy): ~/.gemini/antigravity-cli/brain/<uuid>/.system_generated/logs/transcript.jsonl,
	// plus all isolated agy2..N profile homes so every account shares one searchable history.
	for _, brainRoot := range e.agyBrainRoots() {
		if ctx.Err() != nil {
			break
		}
		agyFiles := collectAgyTranscripts(brainRoot, maxAdapterFilesPerSource)
		for _, fi := range agyFiles {
			if ctx.Err() != nil {
				break
			}
			key := "agy:" + normalizePathKeyForID(fi.path)
			seenKeys[key] = true
			if e.cursorUnchanged(key, fi) {
				continue
			}
			scanned++
			rec, ok, perr := parseAgyTranscript(fi.path, fi.mtimeNano)
			applyConv(key, fi, rec, ok, perr)
		}
	}

	// 4. MCore built-in AI Chat (<homeDir>/chat_sessions.json) — local-only by default (no workspace binding)
	if ctx.Err() == nil {
		chatPath := filepath.Join(e.homeDir, "chat_sessions.json")
		if info, err := os.Lstat(chatPath); err == nil && info.Mode()&os.ModeSymlink == 0 && info.Mode().IsRegular() {
			fi := scannedFile{path: chatPath, mtimeNano: info.ModTime().UnixNano(), size: info.Size()}
			key := "mcore-chat:" + normalizePathKeyForID(chatPath)
			seenKeys[key] = true
			if !e.cursorUnchanged(key, fi) {
				scanned++
				sessions, serr := loadChatSessionsStrict(chatPath)
				if serr != nil {
					failed++
				} else {
					allOK := true
					for _, sess := range sessions {
						var turns []Turn
						for _, m := range sess.Messages {
							role := strings.ToLower(strings.TrimSpace(m.Role))
							if role != "user" && role != "assistant" {
								continue
							}
							txt := strings.TrimSpace(m.Content)
							if txt == "" {
								continue
							}
							turns = append(turns, Turn{Role: role, Text: txt, Timestamp: sess.UpdatedAt.Unix()})
						}
						if len(turns) == 0 {
							continue
						}
						rec := ConversationRecord{
							ID:         deterministicID(SourceMCoreChat, sess.ID),
							Source:     SourceMCoreChat,
							Title:      sess.Title,
							Turns:      turns,
							MCPVisible: false, // Unbound chat defaults to local-only until workspace-bound by user
							UpdatedAt:  sess.UpdatedAt.Unix(),
						}
						if _, ch, uerr := e.upsertConversationBatch(rec); uerr != nil {
							allOK = false
							failed++
						} else if ch {
							updated++
						}
					}
					if allOK {
						e.setFileCursor(key, fileCursor{MtimeNano: fi.mtimeNano, Size: fi.size})
						dirty = true
					}
				}
			}
		}
	}

	// 5. MCore Quick Notes (<homeDir>/notes/notes.json) — local-only by default
	if ctx.Err() == nil {
		notesPath := filepath.Join(e.homeDir, "notes", "notes.json")
		if info, err := os.Lstat(notesPath); err == nil && info.Mode()&os.ModeSymlink == 0 && info.Mode().IsRegular() {
			fi := scannedFile{path: notesPath, mtimeNano: info.ModTime().UnixNano(), size: info.Size()}
			key := "mcore-note:" + normalizePathKeyForID(notesPath)
			seenKeys[key] = true
			if !e.cursorUnchanged(key, fi) {
				scanned++
				list, nerr := notes.NewStore(e.homeDir).Load()
				if nerr != nil {
					failed++
				} else {
					allOK := true
					for _, n := range list {
						txt := strings.TrimSpace(n.Text)
						if txt == "" {
							continue
						}
						ts := parseTimeFlexible(n.UpdatedAt, fi.mtimeNano)
						rec := ConversationRecord{
							ID:         deterministicID(SourceMCoreNote, n.ID),
							Source:     SourceMCoreNote,
							Title:      truncateRunes(strings.Split(txt, "\n")[0], 72),
							Turns:      []Turn{{Role: "user", Text: txt, Timestamp: ts}},
							MCPVisible: false, // Personal quick notes stay local-only until opted in
							UpdatedAt:  ts,
						}
						if _, ch, uerr := e.upsertConversationBatch(rec); uerr != nil {
							allOK = false
							failed++
						} else if ch {
							updated++
						}
					}
					if allOK {
						e.setFileCursor(key, fileCursor{MtimeNano: fi.mtimeNano, Size: fi.size})
						dirty = true
					}
				}
			}
		}
	}

	// 6. MCore CLI Mesh Tasks (<homeDir>/mesh/tasks/*/result.json)
	if ctx.Err() == nil {
		meshFiles := collectMeshTaskResults(filepath.Join(e.homeDir, "mesh", "tasks"), 200)
		for _, fi := range meshFiles {
			if ctx.Err() != nil {
				break
			}
			key := "mcore-mesh:" + normalizePathKeyForID(fi.path)
			seenKeys[key] = true
			if e.cursorUnchanged(key, fi) {
				continue
			}
			scanned++
			rec, ok, perr := parseMeshTaskResult(fi.path, fi.mtimeNano)
			applyConv(key, fi, rec, ok, perr)
		}
	}

	// Prune stale file cursors for deleted files when scan completed without cancellation.
	if ctx.Err() == nil {
		e.mu.Lock()
		for k := range e.fileCursor {
			if !seenKeys[k] {
				delete(e.fileCursor, k)
				dirty = true
			}
		}
		e.mu.Unlock()
	}

	now := time.Now().Unix()
	e.mu.Lock()
	e.lastSync = now
	totalCards := len(e.cards)
	totalConvs := len(e.convs)
	e.mu.Unlock()

	e.saveMu.Lock()
	if dirty || e.manifestDirty {
		if perr := e.commitBatchManifestLocked(); perr != nil {
			failed++
		}
	}
	e.saveMu.Unlock()
	return SyncStats{
		ScannedFiles: scanned,
		UpdatedConvs: updated,
		FailedFiles:  failed,
		TotalCards:   totalCards,
		TotalConvs:   totalConvs,
		LastSyncUnix: now,
	}
}

func loadChatSessionsStrict(path string) ([]agent.Session, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxAdapterFileBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > maxAdapterFileBytes {
		return nil, fmt.Errorf("chat_sessions.json 超过大小限制")
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, nil
	}
	var list []agent.Session
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, err
	}
	return list, nil
}

func (e *Engine) cursorUnchanged(key string, fi scannedFile) bool {
	e.mu.RLock()
	cur, ok := e.fileCursor[key]
	e.mu.RUnlock()
	return ok && cur.MtimeNano == fi.mtimeNano && cur.Size == fi.size
}

func (e *Engine) setFileCursor(key string, cur fileCursor) {
	e.mu.Lock()
	e.fileCursor[key] = cur
	e.mu.Unlock()
}

func collectRecentFiles(rootDir, ext string, maxDepth, limit int) []scannedFile {
	info, err := os.Lstat(rootDir)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil
	}
	var out []scannedFile
	var walk func(dir string, depth int)
	walk = func(dir string, depth int) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, ent := range entries {
			name := ent.Name()
			full := filepath.Join(dir, name)
			if ent.Type()&os.ModeSymlink != 0 {
				continue
			}
			if ent.IsDir() {
				if depth < maxDepth && !strings.HasPrefix(name, ".") {
					walk(full, depth+1)
				}
				continue
			}
			if !strings.HasSuffix(strings.ToLower(name), ext) {
				continue
			}
			fi, err := os.Lstat(full)
			if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() || fi.Size() <= 0 {
				continue
			}
			out = append(out, scannedFile{path: full, mtimeNano: fi.ModTime().UnixNano(), size: fi.Size()})
		}
	}
	walk(rootDir, 0)
	sort.Slice(out, func(i, j int) bool { return out[i].mtimeNano > out[j].mtimeNano })
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

func (e *Engine) claudeProjectsRoots() []string {
	var roots []string
	if e.userHome != "" {
		roots = append(roots, filepath.Join(e.userHome, ".claude", "projects"))
	}
	if e.homeDir != "" {
		for _, id := range clitools.ListAccounts(e.homeDir, clitools.ToolClaude) {
			if clitools.IsExtraAccount(id) {
				roots = append(roots, filepath.Join(clitools.AccountHome(e.homeDir, id), ".claude", "projects"))
			}
		}
	}
	return roots
}

func (e *Engine) codexSessionsRoots() []string {
	var roots []string
	if e.userHome != "" {
		roots = append(roots, filepath.Join(e.userHome, ".codex", "sessions"))
	}
	if e.homeDir != "" {
		for _, id := range clitools.ListAccounts(e.homeDir, clitools.ToolCodex) {
			if clitools.IsExtraAccount(id) {
				roots = append(roots, filepath.Join(clitools.AccountHome(e.homeDir, id), ".codex", "sessions"))
			}
		}
	}
	return roots
}

func (e *Engine) agyBrainRoots() []string {
	var roots []string
	if e.userHome != "" {
		roots = append(roots, AgyBrainRoot(e.userHome))
	}
	if e.homeDir != "" {
		for _, id := range clitools.ListAccounts(e.homeDir, clitools.ToolAgy) {
			if clitools.IsExtraAccount(id) {
				roots = append(roots, AgyBrainRoot(clitools.AccountHome(e.homeDir, id)))
			}
		}
	}
	return roots
}

// AgyBrainRoot returns the directory holding Antigravity conversation transcripts under an account home.
func AgyBrainRoot(accountHome string) string {
	return filepath.Join(accountHome, ".gemini", "antigravity-cli", "brain")
}

// AgyTranscriptExcerpt returns the most recent turns of one Antigravity conversation as plain text
// ("[用户] …" / "[助手] …" lines), bounded by maxTurns and maxChars. It returns "" when the
// conversation has no readable transcript.
func AgyTranscriptExcerpt(brainRoot, convID string, maxTurns, maxChars int) string {
	convID = strings.TrimSpace(convID)
	if convID == "" || len(convID) > 128 {
		return ""
	}
	for _, c := range convID {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return ""
		}
	}
	path := filepath.Join(brainRoot, convID, ".system_generated", "logs", "transcript.jsonl")
	rec, ok, err := parseAgyTranscript(path, time.Now().UnixNano())
	if err != nil || !ok {
		return ""
	}
	turns := rec.Turns
	if maxTurns > 0 && len(turns) > maxTurns {
		turns = turns[len(turns)-maxTurns:]
	}
	lines := make([]string, 0, len(turns))
	total := 0
	for i := len(turns) - 1; i >= 0; i-- {
		label := "[助手] "
		if turns[i].Role == "user" {
			label = "[用户] "
		}
		line := label + truncateRunes(turns[i].Text, 1200)
		if maxChars > 0 && total+len([]rune(line)) > maxChars && len(lines) > 0 {
			break
		}
		total += len([]rune(line))
		lines = append(lines, line)
	}
	for i, j := 0, len(lines)-1; i < j; i, j = i+1, j-1 {
		lines[i], lines[j] = lines[j], lines[i]
	}
	return strings.Join(lines, "\n")
}

func collectAgyTranscripts(brainRoot string, limit int) []scannedFile {
	info, err := os.Lstat(brainRoot)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil
	}
	entries, err := os.ReadDir(brainRoot)
	if err != nil {
		return nil
	}
	var out []scannedFile
	for _, ent := range entries {
		if !ent.IsDir() || ent.Type()&os.ModeSymlink != 0 {
			continue
		}
		p := filepath.Join(brainRoot, ent.Name(), ".system_generated", "logs", "transcript.jsonl")
		fi, err := os.Lstat(p)
		if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() || fi.Size() <= 0 {
			continue
		}
		out = append(out, scannedFile{path: p, mtimeNano: fi.ModTime().UnixNano(), size: fi.Size()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].mtimeNano > out[j].mtimeNano })
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

func collectMeshTaskResults(tasksRoot string, limit int) []scannedFile {
	info, err := os.Lstat(tasksRoot)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil
	}
	entries, err := os.ReadDir(tasksRoot)
	if err != nil {
		return nil
	}
	var out []scannedFile
	for _, ent := range entries {
		if !ent.IsDir() || ent.Type()&os.ModeSymlink != 0 {
			continue
		}
		p := filepath.Join(tasksRoot, ent.Name(), "result.json")
		fi, err := os.Lstat(p)
		if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() || fi.Size() <= 0 || fi.Size() > 2*1024*1024 {
			continue
		}
		out = append(out, scannedFile{path: p, mtimeNano: fi.ModTime().UnixNano(), size: fi.Size()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].mtimeNano > out[j].mtimeNano })
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

// scanJSONLLines safely reads up to maxAdapterFileBytes (tail-reading the newest 16 MiB for huge logs)
// and skips oversized (>512 KiB) lines without allocating unbounded buffers.
func scanJSONLLines(path string, fn func(line []byte)) error {
	linfo, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
		return fmt.Errorf("拒绝读取符号链接或非普通文件")
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	skipPartialFirst := false
	if linfo.Size() > maxAdapterFileBytes {
		// Read complete header lines up to maxAdapterLineBytes (512 KiB) so large Codex/Claude logs preserve session_meta!
		headReader := bufio.NewReaderSize(io.LimitReader(f, maxAdapterLineBytes), 64*1024)
		for range 16 {
			var hbuf []byte
			oversized := false
			var herr error
			for {
				chunk, rerr := headReader.ReadSlice('\n')
				if !oversized {
					if len(hbuf)+len(chunk) > maxAdapterLineBytes {
						oversized = true
						hbuf = hbuf[:0]
					} else {
						hbuf = append(hbuf, chunk...)
					}
				}
				if rerr == bufio.ErrBufferFull {
					continue
				}
				herr = rerr
				break
			}
			// Only emit complete newline-terminated lines (never truncated EOF slices).
			if herr == nil && !oversized && len(hbuf) > 0 {
				trimmed := bytes.TrimSpace(hbuf)
				if len(trimmed) > 0 && trimmed[0] == '{' {
					fn(trimmed)
				}
			}
			if herr != nil {
				break
			}
		}
		if _, serr := f.Seek(-maxAdapterFileBytes, io.SeekEnd); serr == nil {
			skipPartialFirst = true
		}
	}
	r := bufio.NewReaderSize(io.LimitReader(f, maxAdapterFileBytes), 64*1024)
	if skipPartialFirst {
		// Discard partial first line after mid-file seek
		for {
			_, err := r.ReadSlice('\n')
			if err != bufio.ErrBufferFull {
				break
			}
		}
	}

	var buf []byte
	for {
		buf = buf[:0]
		oversized := false
		for {
			chunk, err := r.ReadSlice('\n')
			if !oversized {
				if len(buf)+len(chunk) > maxAdapterLineBytes {
					oversized = true
					buf = buf[:0]
				} else {
					buf = append(buf, chunk...)
				}
			}
			if err == bufio.ErrBufferFull {
				continue
			}
			if !oversized && len(buf) > 0 {
				trimmed := bytes.TrimSpace(buf)
				if len(trimmed) > 0 && trimmed[0] == '{' {
					fn(trimmed)
				}
			}
			if err != nil {
				if err == io.EOF {
					return nil
				}
				return err
			}
			break
		}
	}
}

func extractTextFromContent(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return ""
	}
	if raw[0] == '"' {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return strings.TrimSpace(s)
		}
		return ""
	}
	if raw[0] == '[' {
		var blocks []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(raw, &blocks) == nil {
			var parts []string
			for _, b := range blocks {
				switch strings.ToLower(strings.TrimSpace(b.Type)) {
				case "", "text", "input_text", "output_text":
					if t := strings.TrimSpace(b.Text); t != "" {
						parts = append(parts, t)
					}
				}
			}
			return strings.Join(parts, "\n")
		}
	}
	return ""
}

func parseTimeFlexible(raw string, fallbackNano int64) int64 {
	raw = strings.TrimSpace(raw)
	if raw != "" {
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
			if t, err := time.Parse(layout, raw); err == nil {
				return t.Unix()
			}
		}
		// Local-wall-clock format written by internal/notes & legacy logs: parse in time.Local, NOT UTC!
		if t, err := time.ParseInLocation("2006-01-02 15:04:05", raw, time.Local); err == nil {
			return t.Unix()
		}
	}
	if fallbackNano > 0 {
		return fallbackNano / int64(time.Second)
	}
	return time.Now().Unix()
}

// parseClaudeJSONL parses ~/.claude/projects/<dir>/<session>.jsonl.
func parseClaudeJSONL(path string, mtimeNano int64) (ConversationRecord, bool, error) {
	var (
		sessionID string
		workspace string
		turns     []Turn
		lastTS    int64
	)
	err := scanJSONLLines(path, func(line []byte) {
		var row struct {
			Type              string `json:"type"`
			Cwd               string `json:"cwd"`
			SessionID         string `json:"sessionId"`
			Timestamp         string `json:"timestamp"`
			IsSidechain       bool   `json:"isSidechain"`
			IsApiErrorMessage bool   `json:"isApiErrorMessage"`
			Message           struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &row) != nil {
			return
		}
		if row.IsSidechain || row.IsApiErrorMessage {
			return
		}
		if sessionID == "" && row.SessionID != "" {
			sessionID = row.SessionID
		}
		if workspace == "" && row.Cwd != "" {
			workspace = row.Cwd
		}
		if row.Type != "user" && row.Type != "assistant" {
			return
		}
		txt := extractTextFromContent(row.Message.Content)
		if txt == "" || strings.HasPrefix(txt, "<local-command-") || strings.HasPrefix(txt, "<command-name>") {
			return
		}
		ts := parseTimeFlexible(row.Timestamp, mtimeNano)
		if ts > lastTS {
			lastTS = ts
		}
		role := row.Type
		if row.Message.Role == "user" || row.Message.Role == "assistant" {
			role = row.Message.Role
		}
		turns = append(turns, Turn{Role: role, Text: txt, Timestamp: ts})
	})
	if err != nil {
		return ConversationRecord{}, false, err
	}
	if len(turns) == 0 {
		return ConversationRecord{}, false, nil
	}
	if sessionID == "" {
		sessionID = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	}
	if lastTS == 0 {
		lastTS = mtimeNano / int64(time.Second)
	}
	return ConversationRecord{
		ID:         deterministicID(SourceClaude, sessionID+"|"+normalizePathKeyForID(path)),
		Source:     SourceClaude,
		Workspace:  workspace,
		Turns:      turns,
		MCPVisible: true,
		UpdatedAt:  lastTS,
	}, true, nil
}

// parseCodexJSONL parses ~/.codex/sessions/YYYY/MM/DD/rollout-*.jsonl with symmetric duplicate suppression.
func parseCodexJSONL(path string, mtimeNano int64) (ConversationRecord, bool, error) {
	var (
		sessionID string
		workspace string
		turns     []Turn
		lastTS    int64
	)
	appendDedup := func(role, txt string, ts int64) {
		txt = strings.TrimSpace(txt)
		if txt == "" {
			return
		}
		if len(turns) > 0 {
			last := turns[len(turns)-1]
			if last.Role == role && last.Text == txt {
				return
			}
		}
		turns = append(turns, Turn{Role: role, Text: txt, Timestamp: ts})
	}

	err := scanJSONLLines(path, func(line []byte) {
		var row struct {
			Timestamp string          `json:"timestamp"`
			Type      string          `json:"type"`
			Payload   json.RawMessage `json:"payload"`
		}
		if json.Unmarshal(line, &row) != nil {
			return
		}
		ts := parseTimeFlexible(row.Timestamp, mtimeNano)
		if ts > lastTS {
			lastTS = ts
		}
		switch row.Type {
		case "session_meta":
			var meta struct {
				ID  string `json:"id"`
				Cwd string `json:"cwd"`
			}
			if json.Unmarshal(row.Payload, &meta) == nil {
				if sessionID == "" && meta.ID != "" {
					sessionID = meta.ID
				}
				if workspace == "" && meta.Cwd != "" {
					workspace = meta.Cwd
				}
			}
		case "response_item":
			var item struct {
				Type    string          `json:"type"`
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			}
			if json.Unmarshal(row.Payload, &item) != nil || item.Type != "message" {
				return
			}
			if item.Role != "user" && item.Role != "assistant" {
				return
			}
			txt := extractTextFromContent(item.Content)
			if txt == "" || strings.HasPrefix(txt, "# AGENTS.md instructions") || strings.HasPrefix(txt, "<environment_context>") {
				return
			}
			appendDedup(item.Role, txt, ts)
		case "event_msg":
			var ev struct {
				Type    string `json:"type"`
				Message string `json:"message"`
			}
			if json.Unmarshal(row.Payload, &ev) != nil {
				return
			}
			if ev.Type == "user_message" {
				appendDedup("user", ev.Message, ts)
			} else if ev.Type == "agent_message" {
				appendDedup("assistant", ev.Message, ts)
			}
		}
	})
	if err != nil {
		return ConversationRecord{}, false, err
	}
	if len(turns) == 0 {
		return ConversationRecord{}, false, nil
	}
	if sessionID == "" {
		sessionID = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	}
	if lastTS == 0 {
		lastTS = mtimeNano / int64(time.Second)
	}
	return ConversationRecord{
		ID:         deterministicID(SourceCodex, sessionID+"|"+normalizePathKeyForID(path)),
		Source:     SourceCodex,
		Workspace:  workspace,
		Turns:      turns,
		MCPVisible: true,
		UpdatedAt:  lastTS,
	}, true, nil
}

// parseAgyTranscript parses ~/.gemini/antigravity-cli/brain/<uuid>/.system_generated/logs/transcript.jsonl.
func parseAgyTranscript(path string, mtimeNano int64) (ConversationRecord, bool, error) {
	convID := filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(path))))
	var (
		workspace string
		turns     []Turn
		lastTS    int64
	)
	err := scanJSONLLines(path, func(line []byte) {
		var row struct {
			Type      string          `json:"type"`
			Content   json.RawMessage `json:"content"`
			Response  string          `json:"response"`
			Text      string          `json:"text"`
			CreatedAt string          `json:"created_at"`
			Timestamp string          `json:"timestamp"`
			Cwd       string          `json:"cwd"`
			Workspace string          `json:"workspace"`
		}
		if json.Unmarshal(line, &row) != nil {
			return
		}
		if workspace == "" {
			if row.Workspace != "" {
				workspace = row.Workspace
			} else if row.Cwd != "" {
				workspace = row.Cwd
			}
		}
		tsRaw := row.CreatedAt
		if tsRaw == "" {
			tsRaw = row.Timestamp
		}
		ts := parseTimeFlexible(tsRaw, mtimeNano)
		if ts > lastTS {
			lastTS = ts
		}
		switch strings.ToUpper(strings.TrimSpace(row.Type)) {
		case "USER_INPUT", "USER":
			txt := extractTextFromContent(row.Content)
			if txt == "" {
				txt = strings.TrimSpace(row.Text)
			}
			if txt != "" {
				turns = append(turns, Turn{Role: "user", Text: txt, Timestamp: ts})
			}
		case "PLANNER_RESPONSE", "ASSISTANT", "MODEL_RESPONSE":
			txt := strings.TrimSpace(row.Response)
			if txt == "" {
				txt = extractTextFromContent(row.Content)
			}
			if txt == "" {
				txt = strings.TrimSpace(row.Text)
			}
			if txt != "" {
				turns = append(turns, Turn{Role: "assistant", Text: txt, Timestamp: ts})
			}
		}
	})
	if err != nil {
		return ConversationRecord{}, false, err
	}
	if len(turns) == 0 {
		return ConversationRecord{}, false, nil
	}
	if lastTS == 0 {
		lastTS = mtimeNano / int64(time.Second)
	}
	return ConversationRecord{
		ID:         deterministicID(SourceAgy, convID),
		Source:     SourceAgy,
		Workspace:  workspace,
		Turns:      turns,
		MCPVisible: true,
		UpdatedAt:  lastTS,
	}, true, nil
}

func parseMeshTaskResult(path string, mtimeNano int64) (ConversationRecord, bool, error) {
	linfo, err := os.Lstat(path)
	if err != nil {
		return ConversationRecord{}, false, err
	}
	if linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
		return ConversationRecord{}, false, fmt.Errorf("拒绝读取符号链接或非普通文件")
	}
	f, err := os.Open(path)
	if err != nil {
		return ConversationRecord{}, false, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 2*1024*1024+1))
	if err != nil {
		return ConversationRecord{}, false, err
	}
	if len(raw) == 0 || len(raw) > 2*1024*1024 {
		return ConversationRecord{}, false, fmt.Errorf("mesh result.json 为空或超过 2MB 限制")
	}
	var task struct {
		ID         string `json:"id"`
		Agent      string `json:"agent"`
		Caller     string `json:"caller"`
		Cwd        string `json:"cwd"`
		Prompt     string `json:"prompt"`
		Summary    string `json:"summary"`
		Status     string `json:"status"`
		FinishedAt string `json:"finished_at"`
		CreatedAt  string `json:"created_at"`
	}
	if err := json.Unmarshal(raw, &task); err != nil {
		return ConversationRecord{}, false, err
	}
	if strings.TrimSpace(task.Prompt) == "" {
		return ConversationRecord{}, false, nil
	}
	ts := parseTimeFlexible(task.FinishedAt, mtimeNano)
	if ts <= 0 {
		ts = parseTimeFlexible(task.CreatedAt, mtimeNano)
	}
	turns := []Turn{{Role: "user", Text: strings.TrimSpace(task.Prompt), Timestamp: ts}}
	if s := strings.TrimSpace(task.Summary); s != "" {
		turns = append(turns, Turn{Role: "assistant", Text: s, Timestamp: ts})
	}
	title := fmt.Sprintf("[%s→%s] %s", fallbackStr(task.Caller, "mcore"), fallbackStr(task.Agent, "cli"), truncateRunes(strings.Join(strings.Fields(task.Prompt), " "), 60))
	return ConversationRecord{
		ID:         deterministicID(SourceMCoreMesh, fallbackStr(task.ID, normalizePathKeyForID(path))),
		Source:     SourceMCoreMesh,
		Title:      title,
		Workspace:  task.Cwd,
		Turns:      turns,
		MCPVisible: true,
		UpdatedAt:  ts,
	}, true, nil
}

func fallbackStr(v, fb string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return fb
	}
	return v
}

// ImportFromBytes imports ChatGPT conversations.json, Claude web export JSON, Chat Memo / MCore JSON,
// or Markdown transcripts into the memory library. Imported web archives default to MCPVisible=false.
func (e *Engine) ImportFromBytes(filename string, raw []byte, workspace string) (int, error) {
	if len(raw) == 0 {
		return 0, fmt.Errorf("导入文件为空")
	}
	if len(raw) > 32*1024*1024 {
		return 0, fmt.Errorf("导入文件超过 32MB 限制")
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return 0, fmt.Errorf("导入文件内容全为空白")
	}
	ext := strings.ToLower(filepath.Ext(filename))
	if ext == ".md" || ext == ".markdown" || ext == ".txt" || (trimmed[0] != '{' && trimmed[0] != '[') {
		rec := parseMarkdownImport(filename, string(raw), workspace)
		if len(rec.Turns) == 0 {
			return 0, fmt.Errorf("未从文本/Markdown 中解析出有效内容")
		}
		if _, _, err := e.UpsertConversation(rec); err != nil {
			return 0, err
		}
		return 1, nil
	}

	// 1. Try single WebSyncPayload object
	if trimmed[0] == '{' {
		var single WebSyncPayload
		if json.Unmarshal(trimmed, &single) == nil && len(single.Turns) > 0 {
			src := normalizeWebSource(single.Source, single.URL)
			cleanURL, err := SanitizeHTTPURL(single.URL)
			if err != nil {
				return 0, err
			}
			rec := ConversationRecord{
				ID:         externalConvID(src, single.ExternalID, cleanURL, single.Title),
				Source:     src,
				Title:      strings.TrimSpace(single.Title),
				Workspace:  workspace,
				SourceURL:  cleanURL,
				Turns:      single.Turns,
				MCPVisible: false,
				UpdatedAt:  single.UpdatedAt,
			}
			if _, _, err := e.UpsertConversation(rec); err != nil {
				return 0, err
			}
			return 1, nil
		}
		// Try wrapped {"conversations": [...]} (Chat Memo / generic export)
		var wrapped struct {
			Conversations []json.RawMessage `json:"conversations"`
			Items         []json.RawMessage `json:"items"`
		}
		if json.Unmarshal(trimmed, &wrapped) == nil {
			arr := wrapped.Conversations
			if len(arr) == 0 {
				arr = wrapped.Items
			}
			if len(arr) > 0 {
				return e.importJSONArray(arr, workspace)
			}
		}
		return 0, fmt.Errorf("无法识别该 JSON 对话格式")
	}

	// 2. JSON array: ChatGPT export, Claude export, or Chat Memo array
	var arr []json.RawMessage
	if err := json.Unmarshal(trimmed, &arr); err != nil {
		return 0, fmt.Errorf("JSON 解析失败: %w", err)
	}
	return e.importJSONArray(arr, workspace)
}

func (e *Engine) importJSONArray(items []json.RawMessage, workspace string) (int, error) {
	imported := 0
	var firstErr error
	for idx, raw := range items {
		var (
			rec ConversationRecord
			ok  bool
		)
		if r, match := parseChatGPTExportItem(raw, idx); match {
			rec, ok = r, true
		} else if r, match := parseClaudeExportItem(raw, idx); match {
			rec, ok = r, true
		} else if r, match := parseGenericChatItem(raw, idx); match {
			rec, ok = r, true
		}
		if !ok {
			continue
		}
		rec.Workspace = workspace
		if _, _, err := e.upsertConversationBatch(rec); err == nil {
			imported++
		} else if firstErr == nil {
			firstErr = err
		}
	}
	if imported > 0 {
		e.saveMu.Lock()
		if merr := e.commitBatchManifestLocked(); merr != nil && firstErr == nil {
			firstErr = merr
		}
		e.saveMu.Unlock()
		return imported, firstErr
	}
	if firstErr != nil {
		return 0, firstErr
	}
	return 0, fmt.Errorf("未识别出可导入的对话条目（支持 ChatGPT / Claude / Chat Memo JSON 与 Markdown）")
}

func parseChatGPTExportItem(raw json.RawMessage, idx int) (ConversationRecord, bool) {
	type cgNode struct {
		Parent  string `json:"parent"`
		Message *struct {
			Author struct {
				Role string `json:"role"`
			} `json:"author"`
			CreateTime float64 `json:"create_time"`
			Content    struct {
				Parts []json.RawMessage `json:"parts"`
			} `json:"content"`
		} `json:"message"`
	}
	var item struct {
		ID          string            `json:"id"`
		Title       string            `json:"title"`
		CurrentNode string            `json:"current_node"`
		UpdateTime  float64           `json:"update_time"`
		CreateTime  float64           `json:"create_time"`
		Mapping     map[string]cgNode `json:"mapping"`
	}
	if json.Unmarshal(raw, &item) != nil || len(item.Mapping) == 0 {
		return ConversationRecord{}, false
	}

	extractNodeTurn := func(node cgNode) (Turn, float64, bool) {
		if node.Message == nil {
			return Turn{}, 0, false
		}
		role := strings.ToLower(strings.TrimSpace(node.Message.Author.Role))
		if role != "user" && role != "assistant" {
			return Turn{}, 0, false
		}
		var parts []string
		for _, p := range node.Message.Content.Parts {
			var s string
			if json.Unmarshal(p, &s) == nil && strings.TrimSpace(s) != "" {
				parts = append(parts, strings.TrimSpace(s))
			}
		}
		txt := strings.Join(parts, "\n")
		if txt == "" {
			return Turn{}, 0, false
		}
		return Turn{Role: role, Text: txt, Timestamp: int64(node.Message.CreateTime)}, node.Message.CreateTime, true
	}

	var turns []Turn
	// Prefer walking parent pointers from current_node to preserve the active branch without merging edits.
	if cur := strings.TrimSpace(item.CurrentNode); cur != "" {
		if _, exists := item.Mapping[cur]; exists {
			visited := make(map[string]bool, len(item.Mapping))
			var chain []Turn
			for cur != "" && !visited[cur] {
				visited[cur] = true
				node, ok := item.Mapping[cur]
				if !ok {
					break
				}
				if t, _, okT := extractNodeTurn(node); okT {
					chain = append(chain, t)
				}
				cur = strings.TrimSpace(node.Parent)
			}
			for i := len(chain) - 1; i >= 0; i-- {
				turns = append(turns, chain[i])
			}
		}
	}

	if len(turns) == 0 {
		type msgEntry struct {
			nodeID string
			ts     float64
			turn   Turn
		}
		var entries []msgEntry
		for nodeID, node := range item.Mapping {
			if t, ts, ok := extractNodeTurn(node); ok {
				entries = append(entries, msgEntry{nodeID: nodeID, ts: ts, turn: t})
			}
		}
		sort.Slice(entries, func(i, j int) bool {
			if entries[i].ts != entries[j].ts {
				return entries[i].ts < entries[j].ts
			}
			return entries[i].nodeID < entries[j].nodeID
		})
		for _, e := range entries {
			turns = append(turns, e.turn)
		}
	}
	if len(turns) == 0 {
		return ConversationRecord{}, false
	}
	updated := int64(item.UpdateTime)
	if updated <= 0 {
		updated = int64(item.CreateTime)
	}
	extID := strings.TrimSpace(item.ID)
	if extID == "" {
		extID = fmt.Sprintf("chatgpt-%d-%s", idx, item.Title)
	}
	return ConversationRecord{
		ID:         externalConvID(SourceWebChatGPT, extID, "", item.Title),
		Source:     SourceWebChatGPT,
		Title:      item.Title,
		Turns:      turns,
		MCPVisible: false,
		UpdatedAt:  updated,
	}, true
}

func parseClaudeExportItem(raw json.RawMessage, idx int) (ConversationRecord, bool) {
	var item struct {
		UUID         string `json:"uuid"`
		Name         string `json:"name"`
		UpdatedAt    string `json:"updated_at"`
		ChatMessages []struct {
			Sender    string `json:"sender"`
			Text      string `json:"text"`
			CreatedAt string `json:"created_at"`
		} `json:"chat_messages"`
	}
	if json.Unmarshal(raw, &item) != nil || len(item.ChatMessages) == 0 {
		return ConversationRecord{}, false
	}
	var turns []Turn
	for _, m := range item.ChatMessages {
		txt := strings.TrimSpace(m.Text)
		if txt == "" {
			continue
		}
		role := "user"
		if strings.EqualFold(m.Sender, "assistant") {
			role = "assistant"
		}
		turns = append(turns, Turn{Role: role, Text: txt, Timestamp: parseTimeFlexible(m.CreatedAt, 0)})
	}
	if len(turns) == 0 {
		return ConversationRecord{}, false
	}
	extID := strings.TrimSpace(item.UUID)
	if extID == "" {
		extID = fmt.Sprintf("claude-web-%d-%s", idx, item.Name)
	}
	return ConversationRecord{
		ID:         externalConvID(SourceWebClaude, extID, "", item.Name),
		Source:     SourceWebClaude,
		Title:      item.Name,
		Turns:      turns,
		MCPVisible: false,
		UpdatedAt:  parseTimeFlexible(item.UpdatedAt, 0),
	}, true
}

func parseGenericChatItem(raw json.RawMessage, idx int) (ConversationRecord, bool) {
	var item struct {
		ID         string `json:"id"`
		ExternalID string `json:"external_id"`
		Source     string `json:"source"`
		Platform   string `json:"platform"`
		Title      string `json:"title"`
		URL        string `json:"url"`
		UpdatedAt  int64  `json:"updated_at"`
		Turns      []Turn `json:"turns"`
		Messages   []struct {
			Role    string `json:"role"`
			Sender  string `json:"sender"`
			Content string `json:"content"`
			Text    string `json:"text"`
		} `json:"messages"`
	}
	if json.Unmarshal(raw, &item) != nil {
		return ConversationRecord{}, false
	}
	turns := item.Turns
	if len(turns) == 0 {
		for _, m := range item.Messages {
			txt := strings.TrimSpace(m.Content)
			if txt == "" {
				txt = strings.TrimSpace(m.Text)
			}
			if txt == "" {
				continue
			}
			role := strings.ToLower(strings.TrimSpace(m.Role))
			if role == "" {
				role = strings.ToLower(strings.TrimSpace(m.Sender))
			}
			if role != "assistant" && role != "model" && role != "ai" {
				role = "user"
			} else {
				role = "assistant"
			}
			turns = append(turns, Turn{Role: role, Text: txt})
		}
	}
	if len(turns) == 0 {
		return ConversationRecord{}, false
	}
	cleanURL, err := SanitizeHTTPURL(item.URL)
	if err != nil {
		cleanURL = "" // Drop invalid/non-http URLs on import rather than storing javascript:/file://
	}
	src := normalizeWebSource(fallbackStr(item.Source, item.Platform), cleanURL)
	extID := fallbackStr(item.ExternalID, item.ID)
	if extID == "" && cleanURL == "" {
		extID = fmt.Sprintf("%s-%d-%s", src, idx, item.Title)
	}
	return ConversationRecord{
		ID:         externalConvID(src, extID, cleanURL, item.Title),
		Source:     src,
		Title:      item.Title,
		SourceURL:  cleanURL,
		Turns:      turns,
		MCPVisible: false,
		UpdatedAt:  item.UpdatedAt,
	}, true
}

func parseMarkdownImport(filename, body, workspace string) ConversationRecord {
	title := strings.TrimSuffix(filepath.Base(filename), filepath.Ext(filename))
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	var turns []Turn
	curRole := "user"
	var curBuf strings.Builder
	flush := func() {
		if txt := strings.TrimSpace(curBuf.String()); txt != "" {
			turns = append(turns, Turn{Role: curRole, Text: txt, Timestamp: time.Now().Unix()})
		}
		curBuf.Reset()
	}
	for _, line := range lines {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "# ") && title == strings.TrimSuffix(filepath.Base(filename), filepath.Ext(filename)) {
			title = strings.TrimSpace(strings.TrimPrefix(trim, "# "))
			continue
		}
		low := strings.ToLower(trim)
		if low == "## user" || low == "### user" || low == "## 用户" || low == "**user**:" || low == "**user:**" {
			flush()
			curRole = "user"
			continue
		}
		if low == "## assistant" || low == "### assistant" || low == "## 助手" || low == "## ai" || low == "**assistant**:" || low == "**assistant:**" {
			flush()
			curRole = "assistant"
			continue
		}
		if curBuf.Len() > 0 {
			curBuf.WriteByte('\n')
		}
		curBuf.WriteString(line)
	}
	flush()
	return ConversationRecord{
		ID:         deterministicID(SourceWebOther, filename+"|"+title),
		Source:     SourceWebOther,
		Title:      title,
		Workspace:  workspace,
		Turns:      turns,
		MCPVisible: false,
		UpdatedAt:  time.Now().Unix(),
	}
}
